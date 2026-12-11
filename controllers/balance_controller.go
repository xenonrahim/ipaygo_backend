package controllers

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"

	"backend/middleware"
	"backend/models"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type BalanceController struct {
	DB *gorm.DB
}

type adjustBalanceRequest struct {
	Direction string  `json:"direction" binding:"required"` // add | withdraw
	Amount    float64 `json:"amount" binding:"required,gt=0"`
	Note      string  `json:"note"`
}

type moveRequest struct {
	Amount float64 `json:"amount" binding:"required,gt=0"`
	Method string  `json:"method"`
	Note   string  `json:"note"`
}

type creditLimitRequest struct {
	CreditLimit float64 `json:"credit_limit"`
}

type reviewRequest struct {
	Reason string `json:"reason"`
	Note   string `json:"note"`
}

func parseID(c *gin.Context) (int64, bool) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid id"})
		return 0, false
	}
	return id, true
}

// canReviewOthers reports whether the actor may act on accounts other than their own.
func canReviewOthers(c *gin.Context) bool {
	perms := middleware.CurrentPermissions(c)
	return slices.Contains(perms, "transactions:approve") || slices.Contains(perms, "balance:manage")
}

// -------------------------------------------------------------------------
// Instant admin adjustment
// -------------------------------------------------------------------------

func (bc *BalanceController) AdjustBalance(c *gin.Context) {
	actor := middleware.CurrentUser(c)
	targetID, ok := parseID(c)
	if !ok {
		return
	}
	var req adjustBalanceRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "amount (> 0) and direction are required"})
		return
	}
	delta := req.Amount
	if req.Direction == "withdraw" {
		delta = -req.Amount
	} else if req.Direction != "add" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "direction must be 'add' or 'withdraw'"})
		return
	}
	user, txn, err := models.AdjustBalance(c.Request.Context(), bc.DB, targetID, delta, req.Note, actor.ID)
	bc.respond(c, user, txn, err)
}

// -------------------------------------------------------------------------
// Deposit / withdrawal requests (user-initiated; admin can act on anyone)
// -------------------------------------------------------------------------

func (bc *BalanceController) RequestDeposit(c *gin.Context) {
	bc.createMove(c, models.CreateDeposit)
}

func (bc *BalanceController) RequestWithdrawal(c *gin.Context) {
	bc.createMove(c, models.CreateWithdrawal)
}

type moveFn func(ctx context.Context, db *gorm.DB, userID int64, amount float64, method, note string, requestedBy int64, idemKey string) (*models.User, *models.TransactionView, error)

func (bc *BalanceController) createMove(c *gin.Context, fn moveFn) {
	actor := middleware.CurrentUser(c)
	targetID, ok := parseID(c)
	if !ok {
		return
	}
	if targetID != actor.ID && !canReviewOthers(c) {
		c.JSON(http.StatusForbidden, gin.H{"error": "you can only request for your own account"})
		return
	}
	var req moveRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "amount (> 0) is required"})
		return
	}
	idem := c.GetHeader("Idempotency-Key")
	user, txn, err := fn(c.Request.Context(), bc.DB, targetID, req.Amount, req.Method, req.Note, actor.ID, idem)
	bc.respond(c, user, txn, err)
}

// -------------------------------------------------------------------------
// Review actions
// -------------------------------------------------------------------------

func (bc *BalanceController) Approve(c *gin.Context) {
	actor := middleware.CurrentUser(c)
	id, ok := parseID(c)
	if !ok {
		return
	}
	user, txn, err := models.ApproveTransaction(c.Request.Context(), bc.DB, id, actor.ID)
	bc.respond(c, user, txn, err)
}

func (bc *BalanceController) Reject(c *gin.Context) {
	actor := middleware.CurrentUser(c)
	id, ok := parseID(c)
	if !ok {
		return
	}
	var req reviewRequest
	_ = c.ShouldBindJSON(&req)
	user, txn, err := models.RejectTransaction(c.Request.Context(), bc.DB, id, actor.ID, req.Reason)
	bc.respond(c, user, txn, err)
}

func (bc *BalanceController) Reverse(c *gin.Context) {
	actor := middleware.CurrentUser(c)
	id, ok := parseID(c)
	if !ok {
		return
	}
	var req reviewRequest
	_ = c.ShouldBindJSON(&req)
	user, txn, err := models.ReverseTransaction(c.Request.Context(), bc.DB, id, actor.ID, req.Note)
	bc.respond(c, user, txn, err)
}

// -------------------------------------------------------------------------
// Credit limit + listings
// -------------------------------------------------------------------------

func (bc *BalanceController) SetCreditLimit(c *gin.Context) {
	targetID, ok := parseID(c)
	if !ok {
		return
	}
	var req creditLimitRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "credit_limit is required"})
		return
	}
	user, err := models.SetCreditLimit(c.Request.Context(), bc.DB, targetID, req.CreditLimit)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to update credit limit"})
		return
	}
	if user == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "user not found"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"user": user})
}

func (bc *BalanceController) ListUserTransactions(c *gin.Context) {
	targetID, ok := parseID(c)
	if !ok {
		return
	}
	txns, err := models.ListTransactions(c.Request.Context(), bc.DB, models.TxnFilter{UserID: &targetID, Limit: 200})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load transactions"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"transactions": txns})
}

func (bc *BalanceController) ListTransactions(c *gin.Context) {
	f := models.TxnFilter{Status: c.Query("status"), Kind: c.Query("kind"), Limit: 200}
	if l := c.Query("limit"); l != "" {
		if n, err := strconv.Atoi(l); err == nil {
			f.Limit = n
		}
	}
	if uid := c.Query("user_id"); uid != "" {
		if n, err := strconv.ParseInt(uid, 10, 64); err == nil {
			f.UserID = &n
		}
	}
	txns, err := models.ListTransactions(c.Request.Context(), bc.DB, f)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load transactions"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"transactions": txns})
}

// respond maps model results/errors to HTTP responses.
func (bc *BalanceController) respond(c *gin.Context, user *models.User, txn *models.TransactionView, err error) {
	switch {
	case errors.Is(err, models.ErrOverCreditLimit):
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "amount exceeds available balance and credit limit"})
	case errors.Is(err, models.ErrNotPending):
		c.JSON(http.StatusConflict, gin.H{"error": "transaction is no longer pending"})
	case errors.Is(err, models.ErrNotReversible):
		c.JSON(http.StatusConflict, gin.H{"error": "only completed deposits, withdrawals or adjustments can be reversed"})
	case errors.Is(err, models.ErrTxnNotFound):
		c.JSON(http.StatusNotFound, gin.H{"error": "transaction not found"})
	case err != nil:
		c.JSON(http.StatusInternalServerError, gin.H{"error": "operation failed"})
	case user == nil:
		c.JSON(http.StatusNotFound, gin.H{"error": "user not found"})
	default:
		c.JSON(http.StatusOK, gin.H{"user": user, "transaction": txn})
	}
}
