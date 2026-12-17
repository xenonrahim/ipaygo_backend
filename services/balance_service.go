package services

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"backend/models"
	"backend/utils"

	"gorm.io/gorm"
)

type BalanceService struct {
	DB  *gorm.DB
	Hub *utils.WSHub
}

var (
	payoutInFlightMu    sync.Mutex
	payoutInFlight      = make(map[int64]bool)
	payoutFailCooldown  = make(map[int64]time.Time)
	sweepWithdrawalsRun sync.Mutex
)

func tryClaimPayout(txnID int64) bool {
	payoutInFlightMu.Lock()
	defer payoutInFlightMu.Unlock()
	if payoutInFlight[txnID] {
		return false
	}
	payoutInFlight[txnID] = true
	return true
}

func releasePayoutClaim(txnID int64) {
	payoutInFlightMu.Lock()
	delete(payoutInFlight, txnID)
	payoutInFlightMu.Unlock()
}

func inPayoutCooldown(txnID int64) bool {
	payoutInFlightMu.Lock()
	defer payoutInFlightMu.Unlock()
	until, ok := payoutFailCooldown[txnID]
	return ok && time.Now().Before(until)
}

func setPayoutCooldown(txnID int64, d time.Duration) {
	payoutInFlightMu.Lock()
	payoutFailCooldown[txnID] = time.Now().Add(d)
	payoutInFlightMu.Unlock()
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

func requireBalanceKYC(actor *models.User, perms []string) error {
	if !isReviewer(perms) && actor.KYCStatus != models.KYCVerified {
		return NewError(http.StatusForbidden, "your account KYC is not verified yet — waiting for admin approval")
	}
	return nil
}

func (s *BalanceService) createMove(ctx context.Context, actor *models.User, perms []string, input MoveRequestInput, isDeposit bool) (*models.User, *models.TransactionView, error) {
	if err := requireBalanceKYC(actor, perms); err != nil {
		return nil, nil, err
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
	var withdrawalSIM *models.MFSAccount
	if !isDeposit && !input.AsDraft && models.IsValidMFSProvider(input.Method) && strings.TrimSpace(input.MFSNumber) != "" {
		if sim, simErr := (&MFSService{DB: s.DB}).SelectWithdrawalSIM(ctx, input.Method, input.MFSType, input.Amount); simErr == nil && sim != nil {
			withdrawalSIM = sim
		}
	}

	var user *models.User
	var txn *models.TransactionView
	var err error
	if isDeposit {
		user, txn, err = models.CreateDeposit(ctx, s.DB, in)
	} else {
		user, txn, err = models.CreateWithdrawal(ctx, s.DB, in)
	}
	if err == nil && isDeposit && !input.AsDraft && txn != nil && txn.Status == models.StatusProcessing {
		if bt, btErr := models.GetTransactionRow(ctx, s.DB, txn.ID); btErr == nil && bt.MFSAccountID != nil {
			receiver := strings.TrimSpace(bt.MFSNumber)
			if res, cashOutErr := (&MFSService{DB: s.DB}).TriggerDepositCashOut(ctx, *bt.MFSAccountID, bt.Amount, receiver); cashOutErr == nil && res != nil && res.Success {
				if approvedUser, approvedTxn, approveErr := models.ApproveTransaction(ctx, s.DB, txn.ID, actor.ID, "Upstream cash_out TrxID: "+res.TrxID); approveErr == nil {
					user, txn = approvedUser, approvedTxn
				}
			}
		}
	}
	if err == nil && !isDeposit && !input.AsDraft && txn != nil && txn.Status == models.StatusProcessing {
		DispatchMerchantWebhook(s.DB, txn.UserID, "withdrawal.requested", map[string]any{
			"reference":     txn.Reference,
			"amount":        txn.Amount,
			"charge_amount": txn.ChargeAmount,
			"method":        txn.Method,
			"mfs_type":      txn.MFSType,
			"mfs_number":    txn.MFSNumber,
			"status":        txn.Status,
		}, false)
		if withdrawalSIM != nil && tryClaimPayout(txn.ID) {
			_ = models.AssignTransactionMFS(ctx, s.DB, txn.ID, withdrawalSIM.ID)
			go s.processWithdrawalPayout(txn.ID, actor.ID, withdrawalSIM.ID, input.Method, input.MFSType, strings.TrimSpace(input.MFSNumber), txn.Amount, txn.Reference)
		}
	}
	return mapBalanceResult(user, txn, err)
}

func (s *BalanceService) processWithdrawalPayout(txnID, actorID, simID int64, provider, mfsType, receiver string, amount float64, reference string) {
	defer releasePayoutClaim(txnID)
	bg, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	mfsSvc := &MFSService{DB: s.DB}
	usedSIMID := simID
	var res *MFSTransferResult
	var err error

	tried := map[int64]bool{}
	trace := &UpstreamTrace{}
	traceCtx := WithUpstreamTrace(bg, trace)
	for attempt := 0; attempt < 3; attempt++ {
		tried[usedSIMID] = true
		res, err = mfsSvc.SendWithdrawalOnSIM(traceCtx, usedSIMID, mfsType, receiver, amount, reference)
		SaveTransactionUpstreamTrace(bg, s.DB, txnID, trace)
		if err == nil {
			break
		}
		// Cache for usedSIMID was invalidated on failure; try failing over to another online SIM.
		nextSIM, simErr := mfsSvc.SelectWithdrawalSIM(bg, provider, mfsType, amount)
		if simErr != nil || nextSIM == nil || tried[nextSIM.ID] {
			break
		}
		usedSIMID = nextSIM.ID
		_ = models.AssignTransactionMFS(bg, s.DB, txnID, usedSIMID)
	}

	if err != nil {
		setPayoutCooldown(txnID, 60*time.Second)
		// Keep the withdrawal held in processing/pending so an admin can retry or reject later.
		_ = s.DB.WithContext(bg).Model(&models.BalanceTransaction{}).
			Where("id = ?", txnID).
			Update("note", "Pending admin retry: "+err.Error()).Error
		if s.Hub != nil {
			s.Hub.Broadcast("ledger", map[string]any{"type": "txn_updated"})
		}
		return
	}

	InvalidateSIMCache(usedSIMID)
	trxID := strings.TrimSpace(res.TrxID)
	if trxID != "" {
		_ = s.DB.WithContext(bg).Model(&models.BalanceTransaction{}).
			Where("id = ?", txnID).
			Update("upstream_trxid", trxID).Error
	}
	if (res.Success && trxID != "") || mfsSvc.VerifyTransferInHistory(bg, usedSIMID, trxID, amount) {
		if approvedUser, approvedTxn, appErr := models.ApproveTransaction(bg, s.DB, txnID, actorID, "Auto-verified payout · TrxID: "+trxID); appErr == nil && approvedTxn != nil {
			balAfter := 0.0
			if approvedUser != nil {
				balAfter = approvedUser.Balance
			}
			DispatchMerchantWebhook(s.DB, approvedTxn.UserID, "withdrawal.completed", map[string]any{
				"reference":     approvedTxn.Reference,
				"amount":        approvedTxn.Amount,
				"charge_amount": approvedTxn.ChargeAmount,
				"method":        approvedTxn.Method,
				"mfs_type":      approvedTxn.MFSType,
				"mfs_number":    approvedTxn.MFSNumber,
				"trx_id":        trxID,
				"balance_after": balAfter,
				"status":        approvedTxn.Status,
			}, false)
		}
	} else {
		_ = s.DB.WithContext(bg).Model(&models.BalanceTransaction{}).
			Where("id = ?", txnID).
			Update("note", "Transfer sent (TrxID: "+trxID+"), awaiting history match").Error
	}

	if s.Hub != nil {
		s.Hub.Broadcast("ledger", map[string]any{"type": "txn_updated"})
	}
}

// RetryWithdrawal re-dispatches an unfinished withdrawal payout to an online Personal SIM.
func (s *BalanceService) RetryWithdrawal(ctx context.Context, actor *models.User, txnID int64) error {
	if actor == nil {
		return NewError(http.StatusUnauthorized, "unauthorized")
	}
	bt, err := models.GetTransactionRow(ctx, s.DB, txnID)
	if err != nil {
		return NewError(http.StatusNotFound, "transaction not found")
	}
	if bt.Kind != models.TxnWithdrawal {
		return NewError(http.StatusBadRequest, "only withdrawal transactions can be retried")
	}
	if bt.Status != models.StatusProcessing && bt.Status != models.StatusPending {
		return NewError(http.StatusConflict, "only pending or processing withdrawals can be retried")
	}
	if strings.TrimSpace(bt.UpstreamTrxID) != "" {
		return NewError(http.StatusConflict, "this withdrawal already has an upstream TrxID ("+bt.UpstreamTrxID+")")
	}
	receiver := strings.TrimSpace(bt.MFSNumber)
	if receiver == "" {
		return NewError(http.StatusBadRequest, "no receiver MFS number on this withdrawal")
	}
	sim, simErr := (&MFSService{DB: s.DB}).SelectWithdrawalSIM(ctx, bt.Method, bt.MFSType, bt.Amount)
	if simErr != nil {
		return simErr
	}
	if sim == nil {
		return NewError(http.StatusUnprocessableEntity, "no online MFS SIM is currently ready for "+bt.Method)
	}
	if !tryClaimPayout(bt.ID) {
		return NewError(http.StatusConflict, "this withdrawal payout is already in progress")
	}
	_ = models.AssignTransactionMFS(ctx, s.DB, bt.ID, sim.ID)
	_ = s.DB.WithContext(ctx).Model(&models.BalanceTransaction{}).
		Where("id = ?", bt.ID).
		Updates(map[string]any{
			"status": models.StatusProcessing,
			"note":   "Retrying upstream payout…",
		}).Error
	if s.Hub != nil {
		s.Hub.Broadcast("ledger", map[string]any{"type": "txn_updated"})
	}
	go s.processWithdrawalPayout(bt.ID, actor.ID, sim.ID, bt.Method, bt.MFSType, receiver, bt.Amount, bt.Reference)
	return nil
}

// findMatchingOutgoingHistory checks upstream_history_entries for an outgoing
// transfer matching the withdrawal's operator, receiver, amount, and time window
// that hasn't already been linked to another transaction.
func (s *BalanceService) findMatchingOutgoingHistory(ctx context.Context, w *models.BalanceTransaction) *models.UpstreamHistoryEntry {
	if s.DB == nil || w == nil {
		return nil
	}
	normRecv := models.NormalizeMFSNumber(w.MFSNumber)
	if normRecv == "" {
		return nil
	}
	var entries []models.UpstreamHistoryEntry
	minTS := w.CreatedAt.Add(-2 * time.Minute).Unix()
	if err := s.DB.WithContext(ctx).
		Where("LOWER(operator) = LOWER(?) AND ABS(amount - ?) < 0.01 AND upstream_created_at >= ? AND LOWER(direction) IN ?",
			w.Method, w.Amount, minTS, []string{"out", "outgoing", "debit", "dr", "sent", "send"}).
		Order("id DESC").
		Limit(20).
		Find(&entries).Error; err != nil || len(entries) == 0 {
		return nil
	}
	for i := range entries {
		e := &entries[i]
		if models.NormalizeMFSNumber(e.Counterparty) != normRecv {
			continue
		}
		var usedCount int64
		if err := s.DB.WithContext(ctx).Model(&models.BalanceTransaction{}).
			Where("UPPER(upstream_trxid) = UPPER(?) AND id <> ?", e.TxnID, w.ID).
			Count(&usedCount).Error; err == nil && usedCount > 0 {
			continue
		}
		return e
	}
	return nil
}

// SweepWaitingWithdrawals checks processing withdrawals that have no upstream_trxid yet
// and automatically dispatches them as soon as an online Personal SIM with sufficient
// balance becomes available (with strict duplicate-payout guards).
func (s *BalanceService) SweepWaitingWithdrawals(ctx context.Context) {
	if s == nil || s.DB == nil {
		return
	}
	if !sweepWithdrawalsRun.TryLock() {
		return
	}
	defer sweepWithdrawalsRun.Unlock()

	cutoff := time.Now().Add(-24 * time.Hour)
	var waiting []models.BalanceTransaction
	if err := s.DB.WithContext(ctx).
		Where("kind = ? AND status = ? AND upstream_trxid = '' AND LOWER(mfs_type) = ? AND mfs_number <> '' AND created_at >= ?",
			models.TxnWithdrawal, models.StatusProcessing, models.MFSTypePersonal, cutoff).
		Order("id ASC").
		Limit(20).
		Find(&waiting).Error; err != nil || len(waiting) == 0 {
		return
	}

	mfsSvc := &MFSService{DB: s.DB}
	for _, w := range waiting {
		if ctx.Err() != nil {
			return
		}
		if !models.IsValidMFSProvider(w.Method) || strings.TrimSpace(w.MFSNumber) == "" {
			continue
		}
		if inPayoutCooldown(w.ID) {
			continue
		}
		if !tryClaimPayout(w.ID) {
			continue
		}

		// Layer 1 guard: re-read fresh row from DB to confirm it is still waiting.
		var fresh models.BalanceTransaction
		if err := s.DB.WithContext(ctx).First(&fresh, w.ID).Error; err != nil {
			releasePayoutClaim(w.ID)
			continue
		}
		if fresh.Status != models.StatusProcessing || strings.TrimSpace(fresh.UpstreamTrxID) != "" {
			releasePayoutClaim(w.ID)
			continue
		}
		// Layer 2 guard: never re-send if upstream already returned HTTP 2xx or marked sent.
		if (fresh.UpstreamHTTPStatus >= 200 && fresh.UpstreamHTTPStatus < 300) ||
			strings.HasPrefix(fresh.Note, "Transfer sent") {
			releasePayoutClaim(w.ID)
			continue
		}

		// Layer 3 guard: check if an outgoing transfer already exists in synced history.
		if match := s.findMatchingOutgoingHistory(ctx, &fresh); match != nil {
			trxID := strings.TrimSpace(match.TxnID)
			_ = s.DB.WithContext(ctx).Model(&models.BalanceTransaction{}).
				Where("id = ?", fresh.ID).
				Update("upstream_trxid", trxID).Error
			if match.MFSAccountID > 0 {
				_ = models.AssignTransactionMFS(ctx, s.DB, fresh.ID, match.MFSAccountID)
			}
			if approvedUser, approvedTxn, appErr := models.ApproveTransaction(ctx, s.DB, fresh.ID, fresh.UserID, "Auto-verified payout · TrxID: "+trxID); appErr == nil && approvedTxn != nil {
				balAfter := 0.0
				if approvedUser != nil {
					balAfter = approvedUser.Balance
				}
				DispatchMerchantWebhook(s.DB, approvedTxn.UserID, "withdrawal.completed", map[string]any{
					"reference":     approvedTxn.Reference,
					"amount":        approvedTxn.Amount,
					"charge_amount": approvedTxn.ChargeAmount,
					"method":        approvedTxn.Method,
					"mfs_type":      approvedTxn.MFSType,
					"mfs_number":    approvedTxn.MFSNumber,
					"trx_id":        trxID,
					"balance_after": balAfter,
					"status":        approvedTxn.Status,
				}, false)
				if s.Hub != nil {
					s.Hub.Broadcast("ledger", map[string]any{"type": "txn_updated"})
				}
			}
			releasePayoutClaim(w.ID)
			continue
		}

		sim, simErr := mfsSvc.SelectWithdrawalSIM(ctx, fresh.Method, fresh.MFSType, fresh.Amount)
		if simErr != nil || sim == nil {
			releasePayoutClaim(w.ID)
			continue
		}
		_ = models.AssignTransactionMFS(ctx, s.DB, fresh.ID, sim.ID)
		_ = s.DB.WithContext(ctx).Model(&models.BalanceTransaction{}).
			Where("id = ?", fresh.ID).
			Update("note", "Auto-dispatching payout…").Error
		if s.Hub != nil {
			s.Hub.Broadcast("ledger", map[string]any{"type": "txn_updated"})
		}
		s.processWithdrawalPayout(fresh.ID, fresh.UserID, sim.ID, fresh.Method, fresh.MFSType, strings.TrimSpace(fresh.MFSNumber), fresh.Amount, fresh.Reference)
	}
}

// -------------------------------------------------------------------------
// Drafts
// -------------------------------------------------------------------------

// UpdateDraft edits a draft the actor owns (or any draft, for a reviewer).
func (s *BalanceService) UpdateDraft(ctx context.Context, actor *models.User, perms []string, txnID int64, patch models.DraftPatch) (*models.User, *models.TransactionView, error) {
	if err := requireBalanceKYC(actor, perms); err != nil {
		return nil, nil, err
	}
	if _, err := s.authorizeDraft(ctx, actor, perms, txnID); err != nil {
		return nil, nil, err
	}
	user, txn, err := models.UpdateDraft(ctx, s.DB, txnID, patch)
	return mapBalanceResult(user, txn, err)
}

// SubmitDraft sends a draft in for review; reviewers/admins auto-complete it immediately.
func (s *BalanceService) SubmitDraft(ctx context.Context, actor *models.User, perms []string, txnID int64) (*models.User, *models.TransactionView, error) {
	if err := requireBalanceKYC(actor, perms); err != nil {
		return nil, nil, err
	}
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
	if err := requireBalanceKYC(actor, perms); err != nil {
		return err
	}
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
	if err := requireBalanceKYC(actor, perms); err != nil {
		return nil, nil, err
	}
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
	if row, err := models.GetTransactionRow(ctx, s.DB, txnID); err == nil && row != nil {
		if row.Kind == models.TxnWithdrawal && models.IsValidMFSProvider(row.MFSProvider) && strings.TrimSpace(row.MFSNumber) != "" {
			mfsAccID, res, err := (&MFSService{DB: s.DB}).ExecuteWithdrawalPayout(
				ctx,
				row.MFSProvider,
				row.MFSType,
				row.MFSNumber,
				row.Amount,
				row.Reference,
			)
			if err != nil {
				return nil, nil, err
			}
			_ = models.AssignTransactionMFS(ctx, s.DB, txnID, mfsAccID)
			if res != nil && strings.TrimSpace(res.TrxID) != "" {
				trxNote := "Upstream transfer TrxID: " + strings.TrimSpace(res.TrxID)
				if strings.TrimSpace(note) != "" {
					note = strings.TrimSpace(note) + " · " + trxNote
				} else {
					note = trxNote
				}
			}
		}
	}
	user, txn, err := models.ApproveTransaction(ctx, s.DB, txnID, actor.ID, note)
	if err == nil && txn != nil {
		ev := "deposit.completed"
		if txn.Kind == models.TxnWithdrawal {
			ev = "withdrawal.completed"
		}
		balAfter := 0.0
		if user != nil {
			balAfter = user.Balance
		}
		DispatchMerchantWebhook(s.DB, txn.UserID, ev, map[string]any{
			"reference":     txn.Reference,
			"amount":        txn.Amount,
			"charge_amount": txn.ChargeAmount,
			"method":        txn.Method,
			"mfs_type":      txn.MFSType,
			"mfs_number":    txn.MFSNumber,
			"balance_after": balAfter,
			"status":        txn.Status,
		}, false)
	}
	return mapBalanceResult(user, txn, err)
}

func (s *BalanceService) RejectTransaction(ctx context.Context, actor *models.User, txnID int64, reason string) (*models.User, *models.TransactionView, error) {
	user, txn, err := models.RejectTransaction(ctx, s.DB, txnID, actor.ID, reason)
	if err == nil && txn != nil {
		ev := "deposit.failed"
		if txn.Kind == models.TxnWithdrawal {
			ev = "withdrawal.failed"
		}
		DispatchMerchantWebhook(s.DB, txn.UserID, ev, map[string]any{
			"reference": txn.Reference,
			"amount":    txn.Amount,
			"method":    txn.Method,
			"mfs_type":  txn.MFSType,
			"reason":    reason,
			"status":    txn.Status,
		}, false)
	}
	return mapBalanceResult(user, txn, err)
}

func (s *BalanceService) ReverseTransaction(ctx context.Context, actor *models.User, txnID int64, note string) (*models.User, *models.TransactionView, error) {
	user, txn, err := models.ReverseTransaction(ctx, s.DB, txnID, actor.ID, note)
	if err == nil && txn != nil {
		DispatchMerchantWebhook(s.DB, txn.UserID, "reversal.created", map[string]any{
			"reference": txn.Reference,
			"amount":    txn.Amount,
			"method":    txn.Method,
			"note":      note,
			"status":    txn.Status,
		}, false)
	}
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
	if err := requireBalanceKYC(actor, perms); err != nil {
		return nil, err
	}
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

type TransactionDetails struct {
	Transaction *models.TransactionView `json:"transaction"`
	Session     *models.PaymentSession  `json:"session,omitempty"`
	Geo         *utils.IPGeoInfo        `json:"geo,omitempty"`
	Upstream    *UpstreamTrace          `json:"upstream,omitempty"`
}

func (s *BalanceService) GetTransactionDetails(ctx context.Context, actor *models.User, perms []string, txnID int64) (*TransactionDetails, error) {
	txn, err := models.FindTransactionViewByID(ctx, s.DB, txnID)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "failed to load transaction", err)
	}
	if txn == nil {
		return nil, NewError(http.StatusNotFound, "transaction not found")
	}
	if !isReviewer(perms) {
		visible, visErr := s.visibleAccountIDs(ctx, actor)
		if visErr != nil {
			return nil, visErr
		}
		if !slices.Contains(visible, txn.UserID) {
			return nil, NewError(http.StatusForbidden, "you can only view your own transactions")
		}
		if txn.Status == models.StatusDraft && (txn.CreatedBy == nil || *txn.CreatedBy != actor.ID) {
			return nil, NewError(http.StatusForbidden, "draft is private to its creator")
		}
	}

	var sess models.PaymentSession
	sessErr := s.DB.WithContext(ctx).Where("transaction_id = ?", txn.ID).Order("id DESC").First(&sess).Error
	if sessErr != nil && txn.MirrorOf != nil {
		sessErr = s.DB.WithContext(ctx).Where("transaction_id = ?", *txn.MirrorOf).Order("id DESC").First(&sess).Error
	}
	details := &TransactionDetails{Transaction: txn}
	if txn.Kind == models.TxnWithdrawal {
		var btRow models.BalanceTransaction
		if btErr := s.DB.WithContext(ctx).
			Select("id, mirror_of, upstream_http_status, upstream_curl, upstream_request_body, upstream_response_body").
			First(&btRow, txn.ID).Error; btErr == nil {
			if btRow.UpstreamCurl == "" && btRow.UpstreamRequestBody == "" && btRow.UpstreamResponseBody == "" && btRow.MirrorOf != nil {
				var origRow models.BalanceTransaction
				if oErr := s.DB.WithContext(ctx).
					Select("id, upstream_http_status, upstream_curl, upstream_request_body, upstream_response_body").
					First(&origRow, *btRow.MirrorOf).Error; oErr == nil {
					btRow = origRow
				}
			}
			if btRow.UpstreamCurl != "" || btRow.UpstreamRequestBody != "" || btRow.UpstreamResponseBody != "" || btRow.UpstreamHTTPStatus != 0 {
				details.Upstream = &UpstreamTrace{
					HTTPStatus:   btRow.UpstreamHTTPStatus,
					Curl:         btRow.UpstreamCurl,
					RequestBody:  btRow.UpstreamRequestBody,
					ResponseBody: btRow.UpstreamResponseBody,
				}
			}
		}
		if details.Upstream == nil {
			ref := strings.TrimSpace(txn.Reference)
			trx := strings.TrimSpace(txn.TrxID)
			if txn.MirrorOf != nil {
				var orig models.BalanceTransaction
				if oErr := s.DB.WithContext(ctx).Select("id, reference, upstream_trxid").First(&orig, *txn.MirrorOf).Error; oErr == nil {
					if strings.TrimSpace(orig.Reference) != "" {
						ref = strings.TrimSpace(orig.Reference)
					}
					if trx == "" && strings.TrimSpace(orig.UpstreamTrxID) != "" {
						trx = strings.TrimSpace(orig.UpstreamTrxID)
					}
				}
			}
			var errLog models.UpstreamErrorLog
			q := s.DB.WithContext(ctx).
				Where("action IN ?", []string{"withdrawal_transfer", "withdrawal_cash_out"}).
				Order("id DESC")
			switch {
			case trx != "" && ref != "":
				q = q.Where("response_body ILIKE ? OR request_body ILIKE ?", "%"+trx+"%", "%"+ref+"%")
			case trx != "":
				q = q.Where("response_body ILIKE ?", "%"+trx+"%")
			case ref != "":
				q = q.Where("request_body ILIKE ?", "%"+ref+"%")
			default:
				q = nil
			}
			if q != nil && q.First(&errLog).Error == nil {
				curl := ""
				if errLog.URL != "" {
					curl = "curl -X " + errLog.Method + " '" + errLog.URL + "'"
					if errLog.RequestBody != "" {
						curl += " -d '" + strings.ReplaceAll(errLog.RequestBody, "'", `'\''`) + "'"
					}
				}
				details.Upstream = &UpstreamTrace{
					HTTPStatus:   errLog.HTTPStatus,
					Curl:         curl,
					RequestBody:  errLog.RequestBody,
					ResponseBody: errLog.ResponseBody,
				}
			}
		}
	}
	if sessErr == nil && sess.ID > 0 {
		var geo *utils.IPGeoInfo
		if strings.TrimSpace(sess.ClientIP) != "" {
			geo = utils.LookupIPGeo(ctx, sess.ClientIP)
			if geo != nil && sess.ClientCountry == "" && geo.CountryCode != "" {
				sess.ClientCountry = geo.CountryCode
				_ = s.DB.WithContext(ctx).Model(&models.PaymentSession{}).
					Where("id = ? AND client_country = ''", sess.ID).
					Update("client_country", geo.CountryCode).Error
			}
		}
		if geo == nil && (sess.ClientIP != "" || sess.ClientCountry != "") {
			geo = &utils.IPGeoInfo{
				IP:          sess.ClientIP,
				CountryCode: sess.ClientCountry,
			}
		}
		details.Session = &sess
		details.Geo = geo
	}
	return details, nil
}

func (s *BalanceService) page(ctx context.Context, filter models.TxnFilter) (*TransactionPage, error) {
	rows, err := models.ListTransactions(ctx, s.DB, filter)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "failed to load transactions", err)
	}
	totals, err := models.CachedTxnTotals(ctx, s.DB, filter)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "failed to total transactions", err)
	}
	return &TransactionPage{Transactions: rows, Total: totals.Count, Totals: totals}, nil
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
