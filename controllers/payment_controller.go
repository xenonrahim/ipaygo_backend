package controllers

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"strings"
	"time"

	"backend/middleware"
	"backend/models"
	"backend/utils"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type PaymentController struct {
	DB  *gorm.DB
	Hub *utils.WSHub
}

type initiatePaymentReq struct {
	Amount      float64 `json:"amount" binding:"required,gt=0"`
	Method      string  `json:"method" binding:"required"`
	MFSType     string  `json:"mfs_type"`
	MFSNumber   string  `json:"mfs_number"`
	Note        string  `json:"note"`
	RedirectURL string  `json:"redirect_url"`
	Draft       bool    `json:"draft"`
}

func (pc *PaymentController) isTestMode(ctx context.Context) bool {
	raw, err := models.GetPlatformSetting(ctx, pc.DB, "environment", `{"maintenance":false,"testMode":true}`)
	if err != nil || raw == "" {
		return true
	}
	var env struct {
		TestMode bool `json:"testMode"`
	}
	if json.Unmarshal([]byte(raw), &env) == nil {
		return env.TestMode
	}
	return true
}

func isWholePositiveAmount(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 1 && math.Trunc(v) == v
}

func (pc *PaymentController) Initiate(c *gin.Context) {
	u := middleware.CurrentUser(c)
	if u == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}

	var req initiatePaymentReq
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "amount and method are required"})
		return
	}
	if !isWholePositiveAmount(req.Amount) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "amount must be a positive whole number (no decimals)"})
		return
	}

	ctx := c.Request.Context()
	method := strings.ToLower(strings.TrimSpace(req.Method))
	mfsType := strings.ToLower(strings.TrimSpace(req.MFSType))
	if mfsType == "" {
		mfsType = models.MFSTypeP2P
	}

	testMode := pc.isTestMode(ctx)
	targetNumber := strings.TrimSpace(req.MFSNumber)
	var mfsAccID *int64

	if targetNumber == "" || testMode {
		acc, err := models.FindActiveMFSForChannel(ctx, pc.DB, method, mfsType)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to look up active MFS number"})
			return
		}
		if acc != nil {
			targetNumber = acc.Number
			mfsAccID = &acc.ID
		} else if targetNumber == "" {
			c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "no active MFS number is registered yet — please add an MFS number first"})
			return
		}
	}

	// Create the underlying deposit transaction so it appears in Transactions & Ledger.
	_, txnView, err := models.CreateDeposit(ctx, pc.DB, models.MoveInput{
		UserID:      u.ID,
		RequestedBy: u.ID,
		Amount:      req.Amount,
		Method:      method,
		MFSType:     mfsType,
		MFSNumber:   targetNumber,
		Note:        strings.TrimSpace(req.Note),
		AsDraft:     req.Draft,
	})
	if err != nil {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": err.Error()})
		return
	}

	redirectURL := strings.TrimSpace(req.RedirectURL)
	if redirectURL == "" {
		redirectURL = strings.TrimSpace(u.RedirectURL)
	}

	token := models.NewPaymentToken()
	now := time.Now()
	sess := models.PaymentSession{
		Token:         token,
		MerchantID:    u.ID,
		MerchantName:  u.Name,
		TransactionID: txnView.ID,
		Reference:     txnView.Reference,
		Amount:        req.Amount,
		Method:        method,
		MFSType:       mfsType,
		MFSNumber:     targetNumber,
		MFSAccountID:  mfsAccID,
		Note:          strings.TrimSpace(req.Note),
		RedirectURL:   redirectURL,
		Status:        "initiated",
		ClientIP:      middleware.ExtractClientIP(c),
		TestMode:      testMode,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if err := pc.DB.WithContext(ctx).Create(&sess).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to create payment session"})
		return
	}

	if pc.Hub != nil {
		pc.Hub.Broadcast("ledger", gin.H{"type": "txn_updated"})
	}

	mode := "live"
	if testMode {
		mode = "sandbox"
	}
	authKey := models.GetMerchantAuthorizedKey(ctx, pc.DB, u.ID, mode)

	c.JSON(http.StatusCreated, gin.H{
		"session":        sess,
		"payment_path":   "/pay/" + token,
		"transaction":    txnView,
		"authorized_key": authKey,
	})
}

// DemoInitiate creates a public sandbox PaymentSession without requiring login or touching any ledger balance.
func (pc *PaymentController) DemoInitiate(c *gin.Context) {
	var req struct {
		Amount      float64 `json:"amount"`
		Method      string  `json:"method"`
		MFSType     string  `json:"mfs_type"`
		Note        string  `json:"note"`
		RedirectURL string  `json:"redirect_url"`
	}
	_ = c.ShouldBindJSON(&req)

	amount := req.Amount
	if amount == 0 {
		amount = 1100
	} else if !isWholePositiveAmount(amount) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "amount must be a positive whole number (no decimals)"})
		return
	}

	method := strings.ToLower(strings.TrimSpace(req.Method))
	switch method {
	case "bkash", "nagad", "rocket":
	default:
		method = "bkash"
	}

	mfsType := strings.ToLower(strings.TrimSpace(req.MFSType))
	switch mfsType {
	case models.MFSTypeP2P, models.MFSTypeP2C, models.MFSTypeP2A:
	default:
		mfsType = models.MFSTypeP2A
	}

	note := strings.TrimSpace(req.Note)
	if note == "" {
		note = "Public Demo Checkout"
	}

	ctx := c.Request.Context()
	targetNumber := "01700000000"
	var mfsAccID *int64
	if acc, err := models.FindActiveMFSForChannel(ctx, pc.DB, method, mfsType); err == nil && acc != nil {
		targetNumber = acc.Number
		mfsAccID = &acc.ID
	}

	token := models.NewPaymentToken()
	now := time.Now()
	merchantID := int64(0)
	merchantName := "New Gateway Demo"
	txnID := int64(0)
	reference := "DEMO-" + strings.ToUpper(strings.TrimPrefix(token, "pay_"))
	redirectURL := strings.TrimSpace(req.RedirectURL)
	var txnView *models.TransactionView

	var merchant models.User
	if err := pc.DB.WithContext(ctx).
		Where("role = ? AND is_active = ?", models.RoleMerchant, true).
		Order("id ASC").
		First(&merchant).Error; err == nil && merchant.ID > 0 {
		if _, tv, err := models.CreateDeposit(ctx, pc.DB, models.MoveInput{
			UserID:      merchant.ID,
			RequestedBy: merchant.ID,
			Amount:      amount,
			Method:      method,
			MFSType:     mfsType,
			MFSNumber:   targetNumber,
			Note:        note,
		}); err == nil && tv != nil {
			merchantID = merchant.ID
			merchantName = merchant.Name
			txnID = tv.ID
			reference = tv.Reference
			txnView = tv
			if redirectURL == "" {
				redirectURL = strings.TrimSpace(merchant.RedirectURL)
			}
		}
	}

	sess := models.PaymentSession{
		Token:         token,
		MerchantID:    merchantID,
		MerchantName:  merchantName,
		TransactionID: txnID,
		Reference:     reference,
		Amount:        amount,
		Method:        method,
		MFSType:       mfsType,
		MFSNumber:     targetNumber,
		MFSAccountID:  mfsAccID,
		Note:          note,
		RedirectURL:   redirectURL,
		Status:        "initiated",
		ClientIP:      middleware.ExtractClientIP(c),
		TestMode:      true,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if err := pc.DB.WithContext(ctx).Create(&sess).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to create demo payment session"})
		return
	}

	if pc.Hub != nil {
		pc.Hub.Broadcast("ledger", gin.H{"type": "txn_updated"})
	}

	resp := gin.H{
		"session":      sess,
		"payment_path": "/pay/" + token,
	}
	if txnView != nil {
		resp["transaction"] = txnView
	}
	c.JSON(http.StatusCreated, resp)
}

func (pc *PaymentController) GetSession(c *gin.Context) {
	token := strings.TrimSpace(c.Param("token"))
	var sess models.PaymentSession
	if err := pc.DB.WithContext(c.Request.Context()).Where("token = ?", token).First(&sess).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "payment session not found"})
		return
	}
	mode := "live"
	if sess.TestMode {
		mode = "sandbox"
	}
	authKey := models.GetMerchantAuthorizedKey(c.Request.Context(), pc.DB, sess.MerchantID, mode)
	c.JSON(http.StatusOK, gin.H{"session": sess, "authorized_key": authKey})
}

func (pc *PaymentController) SubmitSession(c *gin.Context) {
	token := strings.TrimSpace(c.Param("token"))
	var body struct {
		TrxID string `json:"trx_id" binding:"required"`
	}
	if err := c.ShouldBindJSON(&body); err != nil || strings.TrimSpace(body.TrxID) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "transaction ID (trx_id) is required"})
		return
	}

	ctx := c.Request.Context()
	var sess models.PaymentSession
	if err := pc.DB.WithContext(ctx).Where("token = ?", token).First(&sess).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "payment session not found"})
		return
	}
	if sess.Status == "completed" {
		mode := "live"
	if sess.TestMode {
		mode = "sandbox"
	}
	authKey := models.GetMerchantAuthorizedKey(c.Request.Context(), pc.DB, sess.MerchantID, mode)
	c.JSON(http.StatusOK, gin.H{"session": sess, "authorized_key": authKey})
		return
	}

	trxID := strings.TrimSpace(body.TrxID)
	sess.TrxID = trxID
	sess.Status = "verifying"
	sess.UpdatedAt = time.Now()
	if err := pc.DB.WithContext(ctx).Save(&sess).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to submit transaction ID"})
		return
	}

	pc.Hub.Broadcast(token, gin.H{
		"type":   "status",
		"status": "verifying",
		"trx_id": trxID,
	})
	pc.Hub.Broadcast("ledger", gin.H{"type": "txn_updated"})

	// Simulate gateway verification and broadcast live completion over WebSocket.
	go func(s models.PaymentSession) {
		time.Sleep(1600 * time.Millisecond)
		bg := context.Background()

		if s.TransactionID > 0 {
			_, _, _ = models.ApproveTransaction(bg, pc.DB, s.TransactionID, s.MerchantID, "Verified TrxID: "+s.TrxID)
		}
		_ = pc.DB.WithContext(bg).Model(&models.PaymentSession{}).Where("id = ?", s.ID).Updates(map[string]any{
			"status":     "completed",
			"updated_at": time.Now(),
		}).Error

		pc.Hub.Broadcast(s.Token, gin.H{
			"type":         "status",
			"status":       "completed",
			"trx_id":       s.TrxID,
			"reference":    s.Reference,
			"redirect_url": s.RedirectURL,
		})
		pc.Hub.Broadcast("ledger", gin.H{"type": "txn_updated"})
	}(sess)

	mode := "live"
	if sess.TestMode {
		mode = "sandbox"
	}
	authKey := models.GetMerchantAuthorizedKey(c.Request.Context(), pc.DB, sess.MerchantID, mode)
	c.JSON(http.StatusOK, gin.H{"session": sess, "authorized_key": authKey})
}

func (pc *PaymentController) StreamWS(c *gin.Context) {
	token := strings.TrimSpace(c.Param("token"))
	var sess models.PaymentSession
	if err := pc.DB.WithContext(c.Request.Context()).Where("token = ?", token).First(&sess).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "payment session not found"})
		return
	}

	client, err := utils.UpgradeWebSocket(c.Writer, c.Request)
	if err != nil {
		return
	}
	pc.Hub.Add(token, client)
	_ = client.SendJSON(gin.H{
		"type":         "status",
		"status":       sess.Status,
		"trx_id":       sess.TrxID,
		"reference":    sess.Reference,
		"redirect_url": sess.RedirectURL,
	})
}
