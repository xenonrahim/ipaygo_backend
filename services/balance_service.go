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

type MoveRequestInput struct {
	TargetID       int64
	Amount         float64
	Method         string
	MFSType        string
	Note           string
	MFSNumber      string
	IdempotencyKey string
}

func canReviewOthers(perms []string) bool {
	return slices.Contains(perms, "transactions:approve") || slices.Contains(perms, "balance:manage")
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

func (s *BalanceService) RequestDeposit(ctx context.Context, actor *models.User, perms []string, input MoveRequestInput) (*models.User, *models.TransactionView, error) {
	if input.TargetID != actor.ID && !canReviewOthers(perms) {
		return nil, nil, NewError(http.StatusForbidden, "you can only request for your own account")
	}
	user, txn, err := models.CreateDeposit(ctx, s.DB, input.TargetID, input.Amount, input.Method, input.MFSType, input.Note, input.MFSNumber, actor.ID, input.IdempotencyKey)
	return mapBalanceResult(user, txn, err)
}

func (s *BalanceService) RequestWithdrawal(ctx context.Context, actor *models.User, perms []string, input MoveRequestInput) (*models.User, *models.TransactionView, error) {
	if input.TargetID != actor.ID && !canReviewOthers(perms) {
		return nil, nil, NewError(http.StatusForbidden, "you can only request for your own account")
	}
	user, txn, err := models.CreateWithdrawal(ctx, s.DB, input.TargetID, input.Amount, input.Method, input.MFSType, input.Note, input.MFSNumber, actor.ID, input.IdempotencyKey)
	return mapBalanceResult(user, txn, err)
}

func (s *BalanceService) ApproveTransaction(ctx context.Context, actor *models.User, txnID int64) (*models.User, *models.TransactionView, error) {
	user, txn, err := models.ApproveTransaction(ctx, s.DB, txnID, actor.ID)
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

func (s *BalanceService) ListUserTransactions(ctx context.Context, targetID int64) ([]models.TransactionView, error) {
	txns, err := models.ListTransactions(ctx, s.DB, models.TxnFilter{UserID: &targetID, Limit: 200})
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "failed to load transactions", err)
	}
	return txns, nil
}

func (s *BalanceService) ListTransactions(ctx context.Context, filter models.TxnFilter) ([]models.TransactionView, error) {
	txns, err := models.ListTransactions(ctx, s.DB, filter)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "failed to load transactions", err)
	}
	return txns, nil
}

func mapBalanceResult(user *models.User, txn *models.TransactionView, err error) (*models.User, *models.TransactionView, error) {
	switch {
	case errors.Is(err, models.ErrOverCreditLimit):
		return nil, nil, NewError(http.StatusUnprocessableEntity, "amount exceeds available balance and credit limit")
	case errors.Is(err, models.ErrNotPending):
		return nil, nil, NewError(http.StatusConflict, "transaction is no longer pending")
	case errors.Is(err, models.ErrNotReversible):
		return nil, nil, NewError(http.StatusConflict, "only completed deposits, withdrawals or adjustments can be reversed")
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
