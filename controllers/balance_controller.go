package controllers

import (
	"context"
	"net/http"
	"strconv"

	"backend/middleware"
	"backend/models"
	"backend/services"

	"github.com/gin-gonic/gin"
)

type BalanceController struct {
	Service *services.BalanceService
}

type adjustBalanceRequest struct {
	Direction string  `json:"direction" binding:"required"` // add | withdraw
	Amount    float64 `json:"amount" binding:"required,gt=0"`
	Note      string  `json:"note"`
}

type moveRequest struct {
	Amount    float64 `json:"amount" binding:"required,gt=0"`
	Method    string  `json:"method"`
	MFSType   string  `json:"mfs_type"`
	Note      string  `json:"note"`
	MFSNumber string  `json:"mfs_number"`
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

func (bc *BalanceController) AdjustBalance(c *gin.Context) {
	targetID, ok := parseID(c)
	if !ok {
		return
	}
	var req adjustBalanceRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "amount (> 0) and direction are required"})
		return
	}
	user, txn, err := bc.Service.AdjustBalance(c.Request.Context(), middleware.CurrentUser(c), targetID, req.Direction, req.Amount, req.Note)
	bc.respond(c, user, txn, err)
}

func (bc *BalanceController) RequestDeposit(c *gin.Context) {
	bc.createMove(c, bc.Service.RequestDeposit)
}

func (bc *BalanceController) RequestWithdrawal(c *gin.Context) {
	bc.createMove(c, bc.Service.RequestWithdrawal)
}

type serviceMoveFn func(ctx context.Context, actor *models.User, perms []string, input services.MoveRequestInput) (*models.User, *models.TransactionView, error)

func (bc *BalanceController) createMove(c *gin.Context, fn serviceMoveFn) {
	targetID, ok := parseID(c)
	if !ok {
		return
	}
	var req moveRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "amount (> 0) is required"})
		return
	}
	user, txn, err := fn(c.Request.Context(), middleware.CurrentUser(c), middleware.CurrentPermissions(c), services.MoveRequestInput{
		TargetID:       targetID,
		Amount:         req.Amount,
		Method:         req.Method,
		MFSType:        req.MFSType,
		Note:           req.Note,
		MFSNumber:      req.MFSNumber,
		IdempotencyKey: c.GetHeader("Idempotency-Key"),
	})
	bc.respond(c, user, txn, err)
}

func (bc *BalanceController) Approve(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		return
	}
	user, txn, err := bc.Service.ApproveTransaction(c.Request.Context(), middleware.CurrentUser(c), id)
	bc.respond(c, user, txn, err)
}

func (bc *BalanceController) Reject(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		return
	}
	var req reviewRequest
	_ = c.ShouldBindJSON(&req)
	user, txn, err := bc.Service.RejectTransaction(c.Request.Context(), middleware.CurrentUser(c), id, req.Reason)
	bc.respond(c, user, txn, err)
}

func (bc *BalanceController) Reverse(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		return
	}
	var req reviewRequest
	_ = c.ShouldBindJSON(&req)
	user, txn, err := bc.Service.ReverseTransaction(c.Request.Context(), middleware.CurrentUser(c), id, req.Note)
	bc.respond(c, user, txn, err)
}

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
	user, err := bc.Service.SetCreditLimit(c.Request.Context(), targetID, req.CreditLimit)
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}
	c.JSON(http.StatusOK, gin.H{"user": user})
}

func (bc *BalanceController) ListUserTransactions(c *gin.Context) {
	targetID, ok := parseID(c)
	if !ok {
		return
	}
	txns, err := bc.Service.ListUserTransactions(c.Request.Context(), targetID)
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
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
	txns, err := bc.Service.ListTransactions(c.Request.Context(), f)
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}
	c.JSON(http.StatusOK, gin.H{"transactions": txns})
}

func (bc *BalanceController) respond(c *gin.Context, user *models.User, txn *models.TransactionView, err error) {
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}
	c.JSON(http.StatusOK, gin.H{"user": user, "transaction": txn})
}
