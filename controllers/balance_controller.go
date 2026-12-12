package controllers

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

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
	// Draft keeps the request out of the review queue and moves no money.
	Draft bool `json:"draft"`
}

type draftPatchRequest struct {
	Amount    *float64 `json:"amount"`
	Method    *string  `json:"method"`
	MFSType   *string  `json:"mfs_type"`
	Note      *string  `json:"note"`
	MFSNumber *string  `json:"mfs_number"`
}

type transferRequest struct {
	Direction string  `json:"direction"` // add (default) | withdraw
	Amount    float64 `json:"amount" binding:"required,gt=0"`
	Note      string  `json:"note"`
	FromID    *int64  `json:"from_id"`
}

type creditLimitRequest struct {
	CreditLimit float64 `json:"credit_limit"`
}

type reviewRequest struct {
	Reason string `json:"reason"`
	Note   string `json:"note"`
}

// text returns whichever of note/reason the caller filled in.
func (r reviewRequest) text() string {
	if strings.TrimSpace(r.Note) != "" {
		return r.Note
	}
	return r.Reason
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

// -------------------------------------------------------------------------
// Requests
// -------------------------------------------------------------------------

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
	// ?draft=true works as well as "draft": true in the body.
	asDraft := req.Draft || c.Query("draft") == "true"
	user, txn, err := fn(c.Request.Context(), middleware.CurrentUser(c), middleware.CurrentPermissions(c), services.MoveRequestInput{
		TargetID:       targetID,
		Amount:         req.Amount,
		Method:         req.Method,
		MFSType:        req.MFSType,
		Note:           req.Note,
		MFSNumber:      req.MFSNumber,
		IdempotencyKey: c.GetHeader("Idempotency-Key"),
		AsDraft:        asDraft,
	})
	bc.respond(c, user, txn, err)
}

// Transfer moves balance between the caller's account and one of its agents.
func (bc *BalanceController) Transfer(c *gin.Context) {
	targetID, ok := parseID(c)
	if !ok {
		return
	}
	var req transferRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "amount (> 0) is required"})
		return
	}
	direction := req.Direction
	if direction == "" {
		direction = "add"
	}
	result, err := bc.Service.Transfer(c.Request.Context(), middleware.CurrentUser(c), middleware.CurrentPermissions(c), services.TransferInput{
		TargetID:  targetID,
		Direction: direction,
		Amount:    req.Amount,
		Note:      req.Note,
		FromID:    req.FromID,
	})
	if err != nil {
		bc.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"user":        result.To,
		"from":        result.From,
		"to":          result.To,
		"transaction": result.Txn,
	})
}

// -------------------------------------------------------------------------
// Drafts
// -------------------------------------------------------------------------

func (bc *BalanceController) UpdateDraft(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		return
	}
	var req draftPatchRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid payload"})
		return
	}
	user, txn, err := bc.Service.UpdateDraft(c.Request.Context(), middleware.CurrentUser(c), middleware.CurrentPermissions(c), id, models.DraftPatch{
		Amount:    req.Amount,
		Method:    req.Method,
		MFSType:   req.MFSType,
		MFSNumber: req.MFSNumber,
		Note:      req.Note,
	})
	bc.respond(c, user, txn, err)
}

func (bc *BalanceController) SubmitDraft(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		return
	}
	user, txn, err := bc.Service.SubmitDraft(c.Request.Context(), middleware.CurrentUser(c), middleware.CurrentPermissions(c), id)
	bc.respond(c, user, txn, err)
}

func (bc *BalanceController) DeleteDraft(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		return
	}
	if err := bc.Service.DeleteDraft(c.Request.Context(), middleware.CurrentUser(c), middleware.CurrentPermissions(c), id); err != nil {
		bc.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"deleted": id})
}

func (bc *BalanceController) Cancel(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		return
	}
	var req reviewRequest
	_ = c.ShouldBindJSON(&req)
	user, txn, err := bc.Service.CancelTransaction(c.Request.Context(), middleware.CurrentUser(c), middleware.CurrentPermissions(c), id, req.text())
	bc.respond(c, user, txn, err)
}

// -------------------------------------------------------------------------
// Review
// -------------------------------------------------------------------------

func (bc *BalanceController) Approve(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		return
	}
	var req reviewRequest
	_ = c.ShouldBindJSON(&req)
	user, txn, err := bc.Service.ApproveTransaction(c.Request.Context(), middleware.CurrentUser(c), id, req.text())
	bc.respond(c, user, txn, err)
}

func (bc *BalanceController) Reject(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		return
	}
	var req reviewRequest
	_ = c.ShouldBindJSON(&req)
	user, txn, err := bc.Service.RejectTransaction(c.Request.Context(), middleware.CurrentUser(c), id, req.text())
	bc.respond(c, user, txn, err)
}

func (bc *BalanceController) Reverse(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		return
	}
	var req reviewRequest
	_ = c.ShouldBindJSON(&req)
	user, txn, err := bc.Service.ReverseTransaction(c.Request.Context(), middleware.CurrentUser(c), id, req.text())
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
		bc.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"user": user})
}

// -------------------------------------------------------------------------
// Reads
// -------------------------------------------------------------------------

func (bc *BalanceController) ListUserTransactions(c *gin.Context) {
	targetID, ok := parseID(c)
	if !ok {
		return
	}
	page, err := bc.Service.ListUserTransactions(c.Request.Context(), middleware.CurrentUser(c), middleware.CurrentPermissions(c), targetID, txnFilterFromQuery(c))
	if err != nil {
		bc.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, page)
}

func (bc *BalanceController) ListTransactions(c *gin.Context) {
	page, err := bc.Service.ListTransactions(c.Request.Context(), middleware.CurrentUser(c), middleware.CurrentPermissions(c), txnFilterFromQuery(c))
	if err != nil {
		bc.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, page)
}

// txnFilterFromQuery reads the ledger filters off the query string. status and
// kind accept a comma-separated list.
func txnFilterFromQuery(c *gin.Context) models.TxnFilter {
	f := models.TxnFilter{
		Statuses: csv(c.Query("status")),
		Kinds:    csv(c.Query("kind")),
		Search:   c.Query("q"),
		Limit:    200,
	}
	if n, err := strconv.Atoi(c.Query("limit")); err == nil {
		f.Limit = n
	}
	if n, err := strconv.Atoi(c.Query("offset")); err == nil {
		f.Offset = n
	}
	if n, err := strconv.ParseInt(c.Query("user_id"), 10, 64); err == nil {
		f.UserID = &n
	}
	if n, err := strconv.ParseInt(c.Query("created_by"), 10, 64); err == nil {
		f.CreatedBy = &n
	}
	if t, ok := parseDate(c.Query("from")); ok {
		f.From = &t
	}
	if t, ok := parseDate(c.Query("to")); ok {
		// An end date covers the whole day.
		end := t.Add(24*time.Hour - time.Nanosecond)
		f.To = &end
	}
	return f
}

func csv(v string) []string {
	out := []string{}
	for _, part := range strings.Split(v, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// parseDate accepts a full timestamp or a plain YYYY-MM-DD date.
func parseDate(v string) (time.Time, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02"} {
		if t, err := time.Parse(layout, v); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func (bc *BalanceController) respond(c *gin.Context, user *models.User, txn *models.TransactionView, err error) {
	if err != nil {
		bc.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"user": user, "transaction": txn})
}

func (bc *BalanceController) fail(c *gin.Context, err error) {
	status, msg := services.HTTPStatusAndMessage(err)
	c.JSON(status, gin.H{"error": msg})
}
