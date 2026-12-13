package services

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"backend/models"

	"gorm.io/gorm"
)

type BalanceService struct {
	DB *gorm.DB
}

// MoveRequestInput is a requested deposit or withdrawal, possibly a draft.
type MoveRequestInput struct {
	TargetID       int64
	Amount         float64
	Method         string
	MFSType        string
	Note           string
	MFSNumber      string
	IdempotencyKey string
	AsDraft        bool
}

// TransferInput funds (or claws back from) another account from the actor's own.
type TransferInput struct {
	TargetID  int64
	Direction string // add | withdraw, seen from the target's side
	Amount    float64
	Note      string
	// FromID lets a reviewer name the funding account; empty means the actor.
	FromID *int64
}

// isReviewer reports whether the caller may act on other people's rows.
func isReviewer(perms []string) bool {
	return slices.Contains(perms, "transactions:approve") || slices.Contains(perms, "balance:manage")
}

func canTransfer(perms []string) bool {
	return slices.Contains(perms, "balance:transfer") || slices.Contains(perms, "balance:manage")
}

func (s *BalanceService) AdjustBalance(ctx context.Context, actor *models.User, targetID int64, direction string, amount float64, note string) (*models.User, *models.TransactionView, error) {
	delta := amount
	switch direction {
	case "add":
	case "withdraw":
		delta = -amount
	default:
		return nil, nil, NewError(http.StatusBadRequest, "direction must be 'add' or 'withdraw'")
	}

	user, txn, err := models.AdjustBalance(ctx, s.DB, targetID, delta, note, actor.ID)
	return mapBalanceResult(user, txn, err)
}

// -------------------------------------------------------------------------
// Requests
// -------------------------------------------------------------------------

func (s *BalanceService) RequestDeposit(ctx context.Context, actor *models.User, perms []string, input MoveRequestInput) (*models.User, *models.TransactionView, error) {
	return s.createMove(ctx, actor, perms, input, true)
}

func (s *BalanceService) RequestWithdrawal(ctx context.Context, actor *models.User, perms []string, input MoveRequestInput) (*models.User, *models.TransactionView, error) {
	return s.createMove(ctx, actor, perms, input, false)
}

func (s *BalanceService) createMove(ctx context.Context, actor *models.User, perms []string, input MoveRequestInput, isDeposit bool) (*models.User, *models.TransactionView, error) {
	if !isReviewer(perms) && actor.KYCStatus != models.KYCVerified {
		return nil, nil, NewError(http.StatusForbidden, "your account KYC is not verified yet — waiting for admin approval")
	}
	if input.TargetID != actor.ID && !isReviewer(perms) {
		// A partner may raise a request on behalf of one of its own agents.
		owned, err := s.isOwnAgent(ctx, actor, input.TargetID)
		if err != nil {
			return nil, nil, err
		}
		if !owned {
			return nil, nil, NewError(http.StatusForbidden, "you can only request for your own account")
		}
	}
	in := models.MoveInput{
		UserID:         input.TargetID,
		Amount:         input.Amount,
		Method:         input.Method,
		MFSType:        input.MFSType,
		MFSNumber:      input.MFSNumber,
		Note:           input.Note,
		RequestedBy:    actor.ID,
		IdempotencyKey: input.IdempotencyKey,
		AsDraft:        input.AsDraft,
	}
	var user *models.User
	var txn *models.TransactionView
	var err error
	if isDeposit {
		user, txn, err = models.CreateDeposit(ctx, s.DB, in)
	} else {
		user, txn, err = models.CreateWithdrawal(ctx, s.DB, in)
	}
	return mapBalanceResult(user, txn, err)
}

// -------------------------------------------------------------------------
// Drafts
// -------------------------------------------------------------------------

// UpdateDraft edits a draft the actor owns (or any draft, for a reviewer).
func (s *BalanceService) UpdateDraft(ctx context.Context, actor *models.User, perms []string, txnID int64, patch models.DraftPatch) (*models.User, *models.TransactionView, error) {
	if _, err := s.authorizeDraft(ctx, actor, perms, txnID); err != nil {
		return nil, nil, err
	}
	user, txn, err := models.UpdateDraft(ctx, s.DB, txnID, patch)
	return mapBalanceResult(user, txn, err)
}

// SubmitDraft sends a draft in for review; reviewers/admins auto-complete it immediately.
func (s *BalanceService) SubmitDraft(ctx context.Context, actor *models.User, perms []string, txnID int64) (*models.User, *models.TransactionView, error) {
	if _, err := s.authorizeDraft(ctx, actor, perms, txnID); err != nil {
		return nil, nil, err
	}
	user, txn, err := models.SubmitDraft(ctx, s.DB, txnID, actor.ID)
	if err != nil {
		return mapBalanceResult(user, txn, err)
	}
	if isReviewer(perms) {
		user, txn, err = models.ApproveTransaction(ctx, s.DB, txnID, actor.ID, "")
	}
	return mapBalanceResult(user, txn, err)
}

// DeleteDraft discards a draft.
func (s *BalanceService) DeleteDraft(ctx context.Context, actor *models.User, perms []string, txnID int64) error {
	if _, err := s.authorizeDraft(ctx, actor, perms, txnID); err != nil {
		return err
	}
	if err := models.DeleteDraft(ctx, s.DB, txnID); err != nil {
		_, _, mapped := mapBalanceResult(nil, nil, err)
		return mapped
	}
	return nil
}

// CancelTransaction withdraws a draft or pending request.
func (s *BalanceService) CancelTransaction(ctx context.Context, actor *models.User, perms []string, txnID int64, reason string) (*models.User, *models.TransactionView, error) {
	row, err := models.GetTransactionRow(ctx, s.DB, txnID)
	if err != nil {
		_, _, mapped := mapBalanceResult(nil, nil, err)
		return nil, nil, mapped
	}
	if !isReviewer(perms) && !s.ownsRow(ctx, actor, row) {
		return nil, nil, NewError(http.StatusForbidden, "you can only cancel your own requests")
	}
	user, txn, err := models.CancelTransaction(ctx, s.DB, txnID, actor.ID, reason)
	return mapBalanceResult(user, txn, err)
}

// authorizeDraft loads a draft and checks the actor may touch it.
func (s *BalanceService) authorizeDraft(ctx context.Context, actor *models.User, perms []string, txnID int64) (*models.BalanceTransaction, error) {
	row, err := models.GetTransactionRow(ctx, s.DB, txnID)
	if err != nil {
		_, _, mapped := mapBalanceResult(nil, nil, err)
		return nil, mapped
	}
	if !row.IsDraft() {
		return nil, NewError(http.StatusConflict, "transaction is not a draft")
	}
	if isReviewer(perms) {
		return row, nil
	}
	if row.CreatedBy != nil && *row.CreatedBy == actor.ID {
		return row, nil
	}
	return nil, NewError(http.StatusForbidden, "you can only change your own drafts")
}

// ownsRow reports whether the row sits on the actor's account, on one of its
// agents' accounts, or was raised by the actor.
func (s *BalanceService) ownsRow(ctx context.Context, actor *models.User, row *models.BalanceTransaction) bool {
	if row.UserID == actor.ID {
		return true
	}
	if row.CreatedBy != nil && *row.CreatedBy == actor.ID {
		return true
	}
	owned, err := s.isOwnAgent(ctx, actor, row.UserID)
	return err == nil && owned
}

// -------------------------------------------------------------------------
// Review
// -------------------------------------------------------------------------

func (s *BalanceService) ApproveTransaction(ctx context.Context, actor *models.User, txnID int64, note string) (*models.User, *models.TransactionView, error) {
	user, txn, err := models.ApproveTransaction(ctx, s.DB, txnID, actor.ID, note)
	return mapBalanceResult(user, txn, err)
}

func (s *BalanceService) RejectTransaction(ctx context.Context, actor *models.User, txnID int64, reason string) (*models.User, *models.TransactionView, error) {
	user, txn, err := models.RejectTransaction(ctx, s.DB, txnID, actor.ID, reason)
	return mapBalanceResult(user, txn, err)
}

func (s *BalanceService) ReverseTransaction(ctx context.Context, actor *models.User, txnID int64, note string) (*models.User, *models.TransactionView, error) {
	user, txn, err := models.ReverseTransaction(ctx, s.DB, txnID, actor.ID, note)
	return mapBalanceResult(user, txn, err)
}

func (s *BalanceService) SetCreditLimit(ctx context.Context, targetID int64, limit float64) (*models.User, error) {
	user, err := models.SetCreditLimit(ctx, s.DB, targetID, limit)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "failed to update credit limit", err)
	}
	if user == nil {
		return nil, NewError(http.StatusNotFound, "user not found")
	}
	return user, nil
}

// -------------------------------------------------------------------------
// Transfer — a partner funding its own agent out of its own balance
// -------------------------------------------------------------------------

// Transfer moves money between two accounts. A partner may only move money to
// and from agents assigned to it; a reviewer may name any pair.
func (s *BalanceService) Transfer(ctx context.Context, actor *models.User, perms []string, input TransferInput) (*models.TransferResult, error) {
	if !canTransfer(perms) {
		return nil, NewError(http.StatusForbidden, "you are not allowed to transfer balance")
	}
	switch input.Direction {
	case "add", "withdraw", "":
	default:
		return nil, NewError(http.StatusBadRequest, "direction must be 'add' or 'withdraw'")
	}

	fundingID := actor.ID
	if input.FromID != nil && *input.FromID != actor.ID {
		if !isReviewer(perms) {
			return nil, NewError(http.StatusForbidden, "you can only transfer from your own account")
		}
		fundingID = *input.FromID
	}
	if !isReviewer(perms) {
		owned, err := s.isOwnAgent(ctx, actor, input.TargetID)
		if err != nil {
			return nil, err
		}
		if !owned {
			return nil, NewError(http.StatusForbidden, "that account is not one of your agents")
		}
	}

	// "add" funds the target; "withdraw" pulls money back from it.
	from, to := fundingID, input.TargetID
	if input.Direction == "withdraw" {
		from, to = input.TargetID, fundingID
	}

	result, err := models.Transfer(ctx, s.DB, from, to, input.Amount, input.Note, actor.ID)
	if err != nil {
		_, _, mapped := mapBalanceResult(nil, nil, err)
		return nil, mapped
	}
	return result, nil
}

// isOwnAgent reports whether targetID is an agent assigned to the actor.
func (s *BalanceService) isOwnAgent(ctx context.Context, actor *models.User, targetID int64) (bool, error) {
	if actor.Role != models.RolePartner {
		return false, nil
	}
	target, err := models.FindUserByID(ctx, s.DB, targetID)
	if err != nil {
		return false, WrapError(http.StatusInternalServerError, "failed to load account", err)
	}
	if target == nil {
		return false, NewError(http.StatusNotFound, "user not found")
	}
	return target.Role == models.RoleAgent && target.PartnerID != nil && *target.PartnerID == actor.ID, nil
}

// -------------------------------------------------------------------------
// Reads
// -------------------------------------------------------------------------

// TransactionPage is one page of the ledger with its totals.
type TransactionPage struct {
	Transactions []models.TransactionView `json:"transactions"`
	Total        int64                    `json:"total"`
	Totals       *models.TxnTotals        `json:"totals,omitempty"`
}

func (s *BalanceService) ListUserTransactions(ctx context.Context, actor *models.User, perms []string, targetID int64, filter models.TxnFilter) (*TransactionPage, error) {
	if targetID != actor.ID && !isReviewer(perms) {
		owned, err := s.isOwnAgent(ctx, actor, targetID)
		if err != nil {
			return nil, err
		}
		if !owned {
			return nil, NewError(http.StatusForbidden, "you can only view your own transactions")
		}
	}
	filter.UserID = &targetID
	filter.OwnerIDs = nil
	if !isReviewer(perms) {
		filter.DraftsOf = &actor.ID
	}
	return s.page(ctx, filter)
}

// ListTransactions returns the ledger the caller is allowed to see: everything
// for a reviewer, own rows for a merchant or agent, own plus assigned agents'
// rows for a partner.
func (s *BalanceService) ListTransactions(ctx context.Context, actor *models.User, perms []string, filter models.TxnFilter) (*TransactionPage, error) {
	if !isReviewer(perms) {
		visible, err := s.visibleAccountIDs(ctx, actor)
		if err != nil {
			return nil, err
		}
		if filter.UserID != nil && !slices.Contains(visible, *filter.UserID) {
			return nil, NewError(http.StatusForbidden, "you can only view your own transactions")
		}
		if filter.UserID == nil {
			filter.OwnerIDs = visible
		}
		filter.DraftsOf = &actor.ID
	}
	return s.page(ctx, filter)
}

func (s *BalanceService) page(ctx context.Context, filter models.TxnFilter) (*TransactionPage, error) {
	rows, total, err := models.ListTransactions(ctx, s.DB, filter)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "failed to load transactions", err)
	}
	totals, err := models.SumTransactions(ctx, s.DB, filter)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "failed to total transactions", err)
	}
	return &TransactionPage{Transactions: rows, Total: total, Totals: totals}, nil
}

// visibleAccountIDs is the actor's own account plus, for a partner, its agents.
func (s *BalanceService) visibleAccountIDs(ctx context.Context, actor *models.User) ([]int64, error) {
	ids := []int64{actor.ID}
	if actor.Role != models.RolePartner {
		return ids, nil
	}
	agents, err := models.ListUsers(ctx, s.DB, models.RoleAgent, &actor.ID)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "failed to load agents", err)
	}
	for _, a := range agents {
		ids = append(ids, a.ID)
	}
	return ids, nil
}

func mapBalanceResult(user *models.User, txn *models.TransactionView, err error) (*models.User, *models.TransactionView, error) {
	switch {
	case errors.Is(err, models.ErrInvalidAmount):
		return nil, nil, NewError(http.StatusBadRequest, "amount must be a positive number")
	case errors.Is(err, models.ErrOverCreditLimit):
		return nil, nil, NewError(http.StatusUnprocessableEntity, "amount exceeds available balance and credit limit")
	case errors.Is(err, models.ErrNotPending):
		return nil, nil, NewError(http.StatusConflict, "transaction is no longer pending")
	case errors.Is(err, models.ErrNotDraft):
		return nil, nil, NewError(http.StatusConflict, "transaction is not a draft")
	case errors.Is(err, models.ErrNotCancellable):
		return nil, nil, NewError(http.StatusConflict, "only draft or pending transactions can be cancelled")
	case errors.Is(err, models.ErrNotReversible):
		return nil, nil, NewError(http.StatusConflict, "only completed transactions can be reversed")
	case errors.Is(err, models.ErrSelfTransfer):
		return nil, nil, NewError(http.StatusUnprocessableEntity, "cannot transfer to the same account")
	case errors.Is(err, models.ErrNotOwnAgent):
		return nil, nil, NewError(http.StatusForbidden, "that account is not one of your agents")
	case errors.Is(err, models.ErrTxnNotFound):
		return nil, nil, NewError(http.StatusNotFound, "transaction not found")
	case errors.Is(err, models.ErrMFSNotFound):
		return nil, nil, NewError(http.StatusUnprocessableEntity, "that MFS number is not registered")
	case errors.Is(err, models.ErrMFSInactive):
		return nil, nil, NewError(http.StatusUnprocessableEntity, "that MFS number is inactive")
	case errors.Is(err, models.ErrMFSOwnerRole):
		return nil, nil, NewError(http.StatusUnprocessableEntity, "MFS number must belong to a different agent or partner")
	case err != nil:
		return nil, nil, WrapError(http.StatusInternalServerError, "operation failed", err)
	case user == nil:
		return nil, nil, NewError(http.StatusNotFound, "user not found")
	default:
		return user, txn, nil
	}
}
