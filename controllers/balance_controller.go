package controllers

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"backend/config"
	"backend/middleware"
	"backend/models"
	"backend/services"
	"backend/utils"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type BalanceController struct {
	Service *services.BalanceService
	DB      *gorm.DB
	Hub     *utils.WSHub
	Cfg     *config.Config
}

func (bc *BalanceController) notifyAdminsForRequest(ctx context.Context, user *models.User, txn *models.TransactionView) {
	if bc.DB == nil || txn == nil {
		return
	}
	kindLabel, tone := "Deposit", "info"
	if txn.Kind == models.TxnWithdrawal {
		kindLabel, tone = "Withdrawal", "warning"
	}
	who := "Merchant"
	if user != nil && user.Name != "" {
		who = user.Name
	}
	tid := txn.ID
	models.NotifyAdmins(
		ctx,
		bc.DB,
		fmt.Sprintf("New %s Request", kindLabel),
		fmt.Sprintf("%s requested ৳%.0f (%s) · %s", who, txn.Amount, txn.Method, txn.Reference),
		tone,
		"/transactions",
		&tid,
	)
}

func (bc *BalanceController) syncPaymentSession(ctx context.Context, txnID int64, status string) {
	if bc.DB == nil {
		return
	}
	var sess models.PaymentSession
	if err := bc.DB.WithContext(ctx).Where("transaction_id = ?", txnID).Order("id DESC").First(&sess).Error; err != nil {
		return
	}
	_ = bc.DB.WithContext(ctx).Model(&models.PaymentSession{}).Where("id = ?", sess.ID).Updates(map[string]any{
		"status":     status,
		"updated_at": time.Now(),
	}).Error
	if bc.Hub != nil {
		bc.Hub.Broadcast(sess.Token, gin.H{
			"type":         "status",
			"status":       status,
			"trx_id":       sess.TrxID,
			"reference":    sess.Reference,
			"redirect_url": sess.RedirectURL,
			"success_url":  sess.SuccessURL,
		})
	}
	if status == "completed" {
		services.HitSuccessURL(sess)
	}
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
	if !isWholePositiveAmount(req.Amount) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "amount must be a positive whole number (no decimals)"})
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
	if !isWholePositiveAmount(req.Amount) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "amount must be a positive whole number (no decimals)"})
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
	if err == nil && txn != nil && (txn.Status == models.StatusPending || txn.Status == models.StatusProcessing) {
		bc.notifyAdminsForRequest(c.Request.Context(), user, txn)
	}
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
	if !isWholePositiveAmount(req.Amount) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "amount must be a positive whole number (no decimals)"})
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
	if req.Amount != nil && !isWholePositiveAmount(*req.Amount) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "amount must be a positive whole number (no decimals)"})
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
	if err == nil && txn != nil && (txn.Status == models.StatusPending || txn.Status == models.StatusProcessing) {
		bc.notifyAdminsForRequest(c.Request.Context(), user, txn)
	}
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
	var req struct {
		reviewRequest
		FromNumber string `json:"from_number"`
		TrxID      string `json:"trx_id"`
	}
	_ = c.ShouldBindJSON(&req)
	updates := map[string]any{}
	if fn := strings.TrimSpace(req.FromNumber); fn != "" {
		updates["from_number"] = fn
	}
	if trx := strings.TrimSpace(req.TrxID); trx != "" {
		updates["upstream_trxid"] = trx
	}
	if len(updates) > 0 {
		_ = bc.DB.WithContext(c.Request.Context()).Model(&models.BalanceTransaction{}).
			Where("id = ?", id).
			Updates(updates).Error
	}
	user, txn, err := bc.Service.ApproveTransaction(c.Request.Context(), middleware.CurrentUser(c), id, req.text())
	if err == nil {
		bc.syncPaymentSession(c.Request.Context(), id, "completed")
		if txn != nil && user != nil {
			kindLabel := "Deposit"
			if txn.Kind == models.TxnWithdrawal {
				kindLabel = "Withdrawal"
			}
			tid := txn.ID
			models.NotifyUser(
				c.Request.Context(),
				bc.DB,
				txn.UserID,
				fmt.Sprintf("%s Approved", kindLabel),
				fmt.Sprintf("%s · ৳%.0f completed. Balance: ৳%.2f", txn.Reference, txn.Amount, user.Balance),
				"success",
				"/transactions",
				&tid,
			)
		}
	}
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
	if err == nil {
		bc.syncPaymentSession(c.Request.Context(), id, "failed")
		if txn != nil {
			kindLabel := "Deposit"
			if txn.Kind == models.TxnWithdrawal {
				kindLabel = "Withdrawal"
			}
			msg := fmt.Sprintf("%s · ৳%.0f rejected", txn.Reference, txn.Amount)
			if reason := strings.TrimSpace(req.text()); reason != "" {
				msg += ": " + reason
			}
			tid := txn.ID
			models.NotifyUser(
				c.Request.Context(),
				bc.DB,
				txn.UserID,
				fmt.Sprintf("%s Rejected", kindLabel),
				msg,
				"danger",
				"/transactions",
				&tid,
			)
		}
	}
	bc.respond(c, user, txn, err)
}

type bulkRejectRequest struct {
	IDs    []int64 `json:"ids" binding:"required"`
	Reason string  `json:"reason"`
	Note   string  `json:"note"`
}

func (bc *BalanceController) BulkReject(c *gin.Context) {
	var req bulkRejectRequest
	if err := c.ShouldBindJSON(&req); err != nil || len(req.IDs) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "ids array is required"})
		return
	}
	if len(req.IDs) > 200 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "cannot reject more than 200 transactions at once"})
		return
	}

	reason := strings.TrimSpace(req.Reason)
	if reason == "" {
		reason = strings.TrimSpace(req.Note)
	}
	reviewer := middleware.CurrentUser(c)
	ctx := c.Request.Context()

	seen := make(map[int64]bool, len(req.IDs))
	rejected := 0
	skipped := 0
	for _, id := range req.IDs {
		if id <= 0 || seen[id] {
			continue
		}
		seen[id] = true
		_, txn, err := bc.Service.RejectTransaction(ctx, reviewer, id, reason)
		if err != nil {
			skipped++
			continue
		}
		rejected++
		bc.syncPaymentSession(ctx, id, "failed")
		if txn != nil {
			kindLabel := "Deposit"
			if txn.Kind == models.TxnWithdrawal {
				kindLabel = "Withdrawal"
			}
			msg := fmt.Sprintf("%s · ৳%.0f rejected", txn.Reference, txn.Amount)
			if reason != "" {
				msg += ": " + reason
			}
			tid := txn.ID
			models.NotifyUser(ctx, bc.DB, txn.UserID, fmt.Sprintf("%s Rejected", kindLabel), msg, "danger", "/transactions", &tid)
		}
	}
	if rejected > 0 && bc.Hub != nil {
		bc.Hub.Broadcast("ledger", gin.H{"type": "txn_updated"})
	}
	c.JSON(http.StatusOK, gin.H{
		"ok":       true,
		"rejected": rejected,
		"skipped":  skipped,
	})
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

type updateTrxIDRequest struct {
	TrxID string `json:"trx_id" binding:"required"`
}

// UpdateTrxID lets an admin update the TrxID on a rejected or sufficiently-aged processing transaction
// and re-queues it for upstream history verification.
func (bc *BalanceController) UpdateTrxID(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		return
	}
	var req updateTrxIDRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "trx_id is required"})
		return
	}
	newTrxID := strings.TrimSpace(req.TrxID)
	if newTrxID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "trx_id is required"})
		return
	}

	ctx := c.Request.Context()
	enabled, delayMinutes := LoadTrxEditSettings(ctx, bc.DB)
	if !enabled {
		c.JSON(http.StatusForbidden, gin.H{"error": "admin TrxID editing is disabled in System Settings"})
		return
	}

	var bt models.BalanceTransaction
	if err := bc.DB.WithContext(ctx).First(&bt, id).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "transaction not found"})
		return
	}
	if bt.Status != models.StatusFailed && bt.Status != models.StatusProcessing {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "TrxID can only be edited for rejected or processing transactions"})
		return
	}
	if bt.Status == models.StatusProcessing && delayMinutes > 0 {
		if time.Since(bt.CreatedAt) < time.Duration(delayMinutes)*time.Minute {
			c.JSON(http.StatusUnprocessableEntity, gin.H{
				"error": fmt.Sprintf("processing transactions can only be edited after %d minutes", delayMinutes),
			})
			return
		}
	}

	now := time.Now()
	if err := bc.DB.WithContext(ctx).Model(&models.BalanceTransaction{}).Where("id = ?", bt.ID).Updates(map[string]any{
		"status":         models.StatusProcessing,
		"upstream_trxid": newTrxID,
		"note":           "Admin updated TrxID " + newTrxID + " (awaiting verification)",
		"review_note":    "",
	}).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to update transaction: " + err.Error()})
		return
	}

	var sess models.PaymentSession
	hasSess := bc.DB.WithContext(ctx).Where("transaction_id = ?", bt.ID).Order("id DESC").First(&sess).Error == nil
	if hasSess {
		_ = bc.DB.WithContext(ctx).Model(&models.PaymentSession{}).Where("id = ?", sess.ID).Updates(map[string]any{
			"trx_id":     newTrxID,
			"status":     "verifying",
			"updated_at": now,
		}).Error
		sess.TrxID = newTrxID
		sess.Status = "verifying"
		if bc.Hub != nil {
			bc.Hub.Broadcast(sess.Token, gin.H{
				"type":         "status",
				"status":       "verifying",
				"trx_id":       newTrxID,
				"reference":    sess.Reference,
				"redirect_url": sess.RedirectURL,
				"success_url":  sess.SuccessURL,
			})
		}
	}

	if bc.Hub != nil {
		bc.Hub.Broadcast("ledger", gin.H{"type": "txn_updated"})
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "trx_id": newTrxID, "status": models.StatusProcessing})
}

// ReverifyTransaction manually checks upstream aggregator history once for a processing transaction
// and approves it if a matching incoming payment is found.
func (bc *BalanceController) ReverifyTransaction(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	var bt models.BalanceTransaction
	if err := bc.DB.WithContext(ctx).First(&bt, id).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "transaction not found"})
		return
	}
	if bt.Status != models.StatusProcessing && bt.Status != models.StatusPending && bt.Status != models.StatusFailed {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "only pending, processing, or rejected transactions can be verified"})
		return
	}

	var sess models.PaymentSession
	if err := bc.DB.WithContext(ctx).Where("transaction_id = ?", bt.ID).Order("id DESC").First(&sess).Error; err != nil {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "no payment session linked to this transaction"})
		return
	}
	trxID := strings.TrimSpace(sess.TrxID)
	if trxID == "" {
		trxID = strings.TrimSpace(bt.UpstreamTrxID)
	}
	if trxID == "" {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "no TrxID on this transaction"})
		return
	}
	if sess.TestMode {
		c.JSON(http.StatusOK, gin.H{"ok": true, "verified": false, "message": "Sandbox session cannot be verified against live upstream history"})
		return
	}
	if sess.MFSAccountID == nil || *sess.MFSAccountID <= 0 {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "no receiving MFS SIM linked to this transaction"})
		return
	}

	mfs := &services.MFSService{DB: bc.DB}
	found := mfs.CheckIncomingPaymentCachedOnly(ctx, *sess.MFSAccountID, trxID, sess.Amount)
	if !found {
		c.JSON(http.StatusOK, gin.H{
			"ok":       true,
			"verified": false,
			"message":  "TrxID not found in Panel History yet (still processing)",
		})
		return
	}

	actor := middleware.CurrentUser(c)
	reviewerID := int64(0)
	if actor != nil {
		reviewerID = actor.ID
	}
	if bt.Status == models.StatusFailed {
		_ = bc.DB.WithContext(ctx).Model(&models.BalanceTransaction{}).
			Where("id = ? AND status = ?", bt.ID, models.StatusFailed).
			Update("status", models.StatusProcessing).Error
	}
	if _, _, appErr := models.ApproveTransaction(ctx, bc.DB, bt.ID, reviewerID, "Manually verified TrxID "+trxID+" via Panel History"); appErr != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "TrxID matched, but failed to approve: " + appErr.Error()})
		return
	}
	bc.syncPaymentSession(ctx, bt.ID, "completed")
	if bc.Hub != nil {
		bc.Hub.Broadcast("ledger", gin.H{"type": "txn_updated"})
	}
	c.JSON(http.StatusOK, gin.H{
		"ok":       true,
		"verified": true,
		"message":  "TrxID verified and transaction approved",
	})
}

func (bc *BalanceController) RetryWithdrawal(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		return
	}
	if err := bc.Service.RetryWithdrawal(c.Request.Context(), middleware.CurrentUser(c), id); err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"ok":      true,
		"message": "Withdrawal payout retry started",
	})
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

func (bc *BalanceController) GetTransactionDetails(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		return
	}
	details, err := bc.Service.GetTransactionDetails(c.Request.Context(), middleware.CurrentUser(c), middleware.CurrentPermissions(c), id)
	if err != nil {
		bc.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, details)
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

func (bc *BalanceController) StreamTransactionsWS(c *gin.Context) {
	if bc.Hub == nil {
		c.Status(http.StatusServiceUnavailable)
		return
	}
	// Ledger events are for signed-in staff only. The browser sends its session
	// token as the WebSocket subprotocol: new WebSocket(url, ["bearer", token]).
	token := utils.BearerTokenFromWSProtocol(c.Request)
	if token == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "missing session token"})
		return
	}
	user, perms, status, msg := middleware.AuthenticateToken(c.Request.Context(), bc.Cfg, bc.DB, token)
	if user == nil {
		c.JSON(status, gin.H{"error": msg})
		return
	}
	if !slices.Contains(perms, "transactions:read") {
		c.JSON(http.StatusForbidden, gin.H{"error": "insufficient permissions"})
		return
	}
	client, err := utils.UpgradeWebSocketWithProtocol(c.Writer, c.Request, "bearer")
	if err != nil {
		return
	}
	bc.Hub.Add("ledger", client)
	_ = client.SendJSON(gin.H{"type": "connected"})
}

func (bc *BalanceController) respond(c *gin.Context, user *models.User, txn *models.TransactionView, err error) {
	if err != nil {
		bc.fail(c, err)
		return
	}
	if bc.Hub != nil {
		bc.Hub.Broadcast("ledger", gin.H{"type": "txn_updated"})
	}
	c.JSON(http.StatusOK, gin.H{"user": user, "transaction": txn})
}

func (bc *BalanceController) fail(c *gin.Context, err error) {
	status, msg := services.HTTPStatusAndMessage(err)
	c.JSON(status, gin.H{"error": msg})
}
