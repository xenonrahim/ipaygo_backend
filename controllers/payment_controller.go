package controllers

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"backend/middleware"
	"backend/models"
	"backend/services"
	"backend/utils"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type PaymentController struct {
	DB      *gorm.DB
	Hub     *utils.WSHub
	Balance *services.BalanceService
}

type initiatePaymentReq struct {
	Amount         float64 `json:"amount" binding:"required,gt=0"`
	Method         string  `json:"method" binding:"required"`
	MFSType        string  `json:"mfs_type"`
	MFSNumber      string  `json:"mfs_number"`
	FromNumber     string  `json:"from_number"`
	TrxID          string  `json:"trx_id"`
	TransactionID  string  `json:"transaction_id"`
	Reference      string  `json:"reference"`
	Note           string  `json:"note"`
	RedirectURL    string  `json:"redirect_url"`
	SuccessURL     string  `json:"success_url"`
	TimeoutSeconds int     `json:"timeout_seconds"`
	Draft          bool    `json:"draft"`
}

func extractUserAgent(c *gin.Context) string {
	if c == nil || c.Request == nil {
		return ""
	}
	ua := strings.TrimSpace(c.Request.UserAgent())
	if len(ua) > 255 {
		return ua[:255]
	}
	return ua
}

func resolvePaymentExpiry(timeoutSeconds int, now time.Time) time.Time {
	if timeoutSeconds <= 0 {
		return now.Add(models.DefaultPaymentTimeout)
	}
	if timeoutSeconds < models.MinPaymentTimeoutSeconds {
		timeoutSeconds = models.MinPaymentTimeoutSeconds
	} else if timeoutSeconds > models.MaxPaymentTimeoutSeconds {
		timeoutSeconds = models.MaxPaymentTimeoutSeconds
	}
	return now.Add(time.Duration(timeoutSeconds) * time.Second)
}

func (pc *PaymentController) sessionModel(testMode bool) any {
	if testMode {
		return &models.SandboxPaymentSession{}
	}
	return &models.PaymentSession{}
}

func (pc *PaymentController) createSessionRecord(ctx context.Context, sess *models.PaymentSession) error {
	if sess.TestMode {
		sbx := models.SandboxPaymentSessionFromSession(*sess)
		if err := pc.DB.WithContext(ctx).Create(&sbx).Error; err != nil {
			return err
		}
		*sess = sbx.ToPaymentSession()
		return nil
	}
	return pc.DB.WithContext(ctx).Create(sess).Error
}

func (pc *PaymentController) findSessionByToken(ctx context.Context, token string) (*models.PaymentSession, error) {
	var sess models.PaymentSession
	if err := pc.DB.WithContext(ctx).Where("token = ?", token).First(&sess).Error; err == nil {
		return &sess, nil
	}
	var sbx models.SandboxPaymentSession
	if err := pc.DB.WithContext(ctx).Where("token = ?", token).First(&sbx).Error; err != nil {
		return nil, err
	}
	conv := sbx.ToPaymentSession()
	return &conv, nil
}

func (pc *PaymentController) findMerchantSession(ctx context.Context, lookup string, merchantID int64, testMode bool) (*models.PaymentSession, error) {
	if testMode {
		var sbx models.SandboxPaymentSession
		if err := pc.DB.WithContext(ctx).
			Where("(token = ? OR reference = ? OR UPPER(trx_id) = UPPER(?)) AND merchant_id = ?", lookup, lookup, lookup, merchantID).
			Order("id DESC").
			First(&sbx).Error; err != nil {
			return nil, err
		}
		conv := sbx.ToPaymentSession()
		return &conv, nil
	}
	var sess models.PaymentSession
	if err := pc.DB.WithContext(ctx).
		Where("(token = ? OR reference = ? OR UPPER(trx_id) = UPPER(?)) AND merchant_id = ?", lookup, lookup, lookup, merchantID).
		Order("id DESC").
		First(&sess).Error; err != nil {
		return nil, err
	}
	return &sess, nil
}

func (pc *PaymentController) isTestMode(ctx context.Context) bool {
	raw, err := models.GetPlatformSetting(ctx, pc.DB, "environment", `{"maintenance":false,"testMode":true,"gatewayAllMethods":true}`)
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

func (pc *PaymentController) isH2HEnabled(ctx context.Context) bool {
	raw, err := models.GetPlatformSetting(ctx, pc.DB, "environment", `{"maintenance":false,"testMode":true,"gatewayAllMethods":true,"gatewayDirectMethod":true,"gatewayOptionMode":"all","h2hEnabled":true}`)
	if err != nil || raw == "" {
		return true
	}
	var env struct {
		H2HEnabled *bool `json:"h2hEnabled"`
	}
	if json.Unmarshal([]byte(raw), &env) == nil && env.H2HEnabled != nil {
		return *env.H2HEnabled
	}
	return true
}

func (pc *PaymentController) gatewayOptionFlags(ctx context.Context) (bool, bool) {
	raw, err := models.GetPlatformSetting(ctx, pc.DB, "environment", `{"maintenance":false,"testMode":true,"gatewayAllMethods":true,"gatewayDirectMethod":true,"gatewayOptionMode":"all"}`)
	if err != nil || raw == "" {
		return true, true
	}
	var env struct {
		GatewayOptionMode   string `json:"gatewayOptionMode"`
		GatewayAllMethods   *bool  `json:"gatewayAllMethods"`
		GatewayDirectMethod *bool  `json:"gatewayDirectMethod"`
	}
	if json.Unmarshal([]byte(raw), &env) == nil {
		switch strings.ToLower(strings.TrimSpace(env.GatewayOptionMode)) {
		case "option1":
			return true, false
		case "option2":
			return false, true
		case "all":
			return true, true
		}
		opt1 := env.GatewayAllMethods == nil || *env.GatewayAllMethods
		opt2 := env.GatewayDirectMethod == nil || *env.GatewayDirectMethod
		return opt1, opt2
	}
	return true, true
}

// kycBlocksPayments reports whether a user may not take payments yet because
// their KYC has not been approved. Admins are exempt.
func kycBlocksPayments(u *models.User) bool {
	return u == nil || (u.Role != models.RoleAdmin && u.KYCStatus != models.KYCVerified)
}

const kycNotVerifiedMsg = "your account KYC is not verified yet — waiting for admin approval"

func isWholePositiveAmount(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 1 && math.Trunc(v) == v
}

func (pc *PaymentController) Initiate(c *gin.Context) {
	u := middleware.CurrentUser(c)
	if u == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	if kycBlocksPayments(u) {
		c.JSON(http.StatusForbidden, gin.H{"error": kycNotVerifiedMsg})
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
		mfsType = models.MFSTypePersonal
	}

	testMode := pc.isTestMode(ctx)
	targetNumber := strings.TrimSpace(req.MFSNumber)
	var mfsAccID *int64

	if targetNumber == "" || testMode {
		acc, err := (&services.MFSService{DB: pc.DB}).SelectOnlineMFSForChannel(ctx, method, mfsType, testMode)
		if err != nil {
			status, msg := services.HTTPStatusAndMessage(err)
			c.JSON(status, gin.H{"error": msg})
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

	customRef := strings.TrimSpace(req.Reference)
	if customRef != "" {
		var existingCount int64
		if err := pc.DB.WithContext(ctx).Model(pc.sessionModel(testMode)).Where("reference = ?", customRef).Count(&existingCount).Error; err == nil && existingCount > 0 {
			c.JSON(http.StatusConflict, gin.H{"error": "reference number already exists, must be unique"})
			return
		}
	}

	var txnID int64
	var txnView *models.TransactionView
	// Sandbox sessions stay isolated in payment_sessions and never touch the main ledger table.
	if !testMode {
		_, tv, err := models.CreateDeposit(ctx, pc.DB, models.MoveInput{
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
		txnView = tv
		txnID = tv.ID
	}

	redirectURL := strings.TrimSpace(req.RedirectURL)
	if redirectURL == "" {
		redirectURL = strings.TrimSpace(u.RedirectURL)
	}
	successURL := strings.TrimSpace(req.SuccessURL)
	if successURL == "" {
		successURL = strings.TrimSpace(u.SuccessURL)
	}

	token := models.NewPaymentToken()
	ref := customRef
	if ref == "" {
		if txnView != nil {
			ref = txnView.Reference
		} else {
			ref = "SBX-" + strings.ToUpper(strings.TrimPrefix(token, "pay_"))
		}
	}

	now := time.Now()
	expiresAt := resolvePaymentExpiry(req.TimeoutSeconds, now)
	sess := models.PaymentSession{
		Token:         token,
		MerchantID:    u.ID,
		MerchantName:  u.Name,
		TransactionID: txnID,
		Reference:     ref,
		Amount:        req.Amount,
		Method:        method,
		MFSType:       mfsType,
		MethodLocked:  true,
		MFSNumber:     targetNumber,
		MFSAccountID:  mfsAccID,
		Note:          strings.TrimSpace(req.Note),
		RedirectURL:   redirectURL,
		SuccessURL:    successURL,
		Status:        "initiated",
		ClientIP:      middleware.ExtractClientIP(c),
		ClientCountry: utils.ExtractClientCountry(c),
		UserAgent:     extractUserAgent(c),
		ExpiresAt:     &expiresAt,
		TestMode:      testMode,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if err := pc.createSessionRecord(ctx, &sess); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to create payment session"})
		return
	}

	if pc.Hub != nil {
		pc.Hub.Broadcast("ledger", gin.H{"type": "txn_updated"})
	}
	services.DispatchMerchantWebhook(pc.DB, sess.MerchantID, "payment.initiated", h2hPaymentPayload(sess), sess.TestMode)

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
		Amount         float64 `json:"amount"`
		Method         string  `json:"method"`
		MFSType        string  `json:"mfs_type"`
		Reference      string  `json:"reference"`
		Note           string  `json:"note"`
		RedirectURL    string  `json:"redirect_url"`
		SuccessURL     string  `json:"success_url"`
		TimeoutSeconds int     `json:"timeout_seconds"`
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
	case models.MFSTypePersonal, models.MFSTypeMerchant, models.MFSTypeAgent:
	default:
		mfsType = models.MFSTypeAgent
	}

	note := strings.TrimSpace(req.Note)
	if note == "" {
		note = "Public Demo Checkout"
	}

	ctx := c.Request.Context()
	testMode := pc.isTestMode(ctx)
	acc, err := (&services.MFSService{DB: pc.DB}).SelectOnlineMFSForChannel(ctx, method, mfsType, true)
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}
	if acc == nil || strings.TrimSpace(acc.Number) == "" {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "no online MFS number is available for " + method})
		return
	}
	targetNumber := acc.Number
	mfsAccID := &acc.ID

	customRef := strings.TrimSpace(req.Reference)
	if customRef != "" {
		var existingCount int64
		if err := pc.DB.WithContext(ctx).Model(pc.sessionModel(testMode)).Where("reference = ?", customRef).Count(&existingCount).Error; err == nil && existingCount > 0 {
			c.JSON(http.StatusConflict, gin.H{"error": "reference number already exists, must be unique"})
			return
		}
	}

	token := models.NewPaymentToken()
	now := time.Now()
	merchantID := int64(0)
	merchantName := "New Gateway Demo"
	txnID := int64(0)
	reference := customRef
	if !testMode {
		var admin models.User
		if err := pc.DB.WithContext(ctx).Where("role = ? AND is_active = ?", models.RoleAdmin, true).Order("id ASC").First(&admin).Error; err != nil || admin.ID == 0 {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "no active admin account available for live demo transaction"})
			return
		}
		_, tv, depErr := models.CreateDeposit(ctx, pc.DB, models.MoveInput{
			UserID:      admin.ID,
			RequestedBy: admin.ID,
			Amount:      amount,
			Method:      method,
			MFSType:     mfsType,
			MFSNumber:   targetNumber,
			Note:        note,
		})
		if depErr != nil || tv == nil {
			msg := "failed to create live transaction"
			if depErr != nil {
				msg = depErr.Error()
			}
			c.JSON(http.StatusUnprocessableEntity, gin.H{"error": msg})
			return
		}
		merchantID = admin.ID
		txnID = tv.ID
		if reference == "" {
			reference = tv.Reference
		}
	}
	if reference == "" {
		reference = "DEMO-" + strings.ToUpper(strings.TrimPrefix(token, "pay_"))
	}
	redirectURL := strings.TrimSpace(req.RedirectURL)
	successURL := strings.TrimSpace(req.SuccessURL)
	expiresAt := resolvePaymentExpiry(req.TimeoutSeconds, now)

	// The public demo is unauthenticated, so it must never create a real ledger
	// deposit on any merchant account (anyone on the internet can call it).

	sess := models.PaymentSession{
		Token:         token,
		MerchantID:    merchantID,
		MerchantName:  merchantName,
		TransactionID: txnID,
		Reference:     reference,
		Amount:        amount,
		Method:        method,
		MFSType:       mfsType,
		MethodLocked:  true,
		MFSNumber:     targetNumber,
		MFSAccountID:  mfsAccID,
		Note:          note,
		RedirectURL:   redirectURL,
		SuccessURL:    successURL,
		Status:        "initiated",
		ClientIP:      middleware.ExtractClientIP(c),
		ClientCountry: utils.ExtractClientCountry(c),
		UserAgent:     extractUserAgent(c),
		ExpiresAt:     &expiresAt,
		TestMode:      testMode,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if err := pc.createSessionRecord(ctx, &sess); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to create demo payment session"})
		return
	}

	if pc.Hub != nil {
		pc.Hub.Broadcast("ledger", gin.H{"type": "txn_updated"})
	}

	c.JSON(http.StatusCreated, gin.H{
		"session":      sess,
		"payment_path": "/pay/" + token,
	})
}

func (pc *PaymentController) GetSession(c *gin.Context) {
	token := strings.TrimSpace(c.Param("token"))
	ctx := c.Request.Context()
	sessPtr, err := pc.findSessionByToken(ctx, token)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "payment session not found"})
		return
	}
	sess := *sessPtr
	pc.expireIfTimedOut(ctx, &sess, time.Now())
	if sess.ExpiresAt == nil {
		exp := sess.EffectiveExpiresAt()
		if !exp.IsZero() {
			sess.ExpiresAt = &exp
		}
	}
	if (sess.RedirectURL == "" || sess.SuccessURL == "") && sess.MerchantID > 0 {
		if m, merr := models.FindUserByID(ctx, pc.DB, sess.MerchantID); merr == nil && m != nil {
			if sess.RedirectURL == "" {
				sess.RedirectURL = strings.TrimSpace(m.RedirectURL)
			}
			if sess.SuccessURL == "" {
				sess.SuccessURL = strings.TrimSpace(m.SuccessURL)
			}
		}
	}
	// Public endpoint (anyone with the checkout link): never include merchant keys here.
	var availableChannels []services.OnlineMFSChannel
	if !sess.MethodLocked && (sess.Status == sessInitiated || sess.Status == sessFailed) {
		chans, _ := (&services.MFSService{DB: pc.DB}).ListOnlineMFSChannels(ctx)
		if sess.TestMode && len(chans) == 0 {
			chans = sandboxMockChannels()
		}
		availableChannels = chans
	}
	c.JSON(http.StatusOK, gin.H{
		"session":            sess,
		"available_channels": availableChannels,
		"server_time":        time.Now().UTC(),
	})
}

// SelectSessionChannel assigns a payment method & mfs_type (using round-robin + SIM status)
// when a customer picks a channel on the Payment Gateway page.
func (pc *PaymentController) SelectSessionChannel(c *gin.Context) {
	token := strings.TrimSpace(c.Param("token"))
	var body struct {
		Method  string `json:"method" binding:"required"`
		MFSType string `json:"mfs_type"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "method is required"})
		return
	}

	method := strings.ToLower(strings.TrimSpace(body.Method))
	switch method {
	case "bkash", "nagad", "rocket":
	default:
		c.JSON(http.StatusBadRequest, gin.H{"error": "method must be bkash, nagad, or rocket"})
		return
	}

	mfsType := strings.ToLower(strings.TrimSpace(body.MFSType))
	switch mfsType {
	case models.MFSTypePersonal, models.MFSTypeMerchant, models.MFSTypeAgent:
	case "":
		mfsType = models.MFSTypeAgent
	default:
		c.JSON(http.StatusBadRequest, gin.H{"error": "mfs_type must be personal, merchant, or agent"})
		return
	}

	ctx := c.Request.Context()
	sessPtr, err := pc.findSessionByToken(ctx, token)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "payment session not found"})
		return
	}
	sess := *sessPtr
	if pc.expireIfTimedOut(ctx, &sess, time.Now()) {
		c.JSON(http.StatusGone, gin.H{"error": errSessExpired.Error()})
		return
	}
	if sess.Status != sessInitiated {
		c.JSON(http.StatusConflict, gin.H{"error": "cannot change method after TrxID submission"})
		return
	}

	acc, err := (&services.MFSService{DB: pc.DB}).SelectOnlineMFSForChannel(ctx, method, mfsType, sess.TestMode)
	if err != nil || acc == nil || strings.TrimSpace(acc.Number) == "" {
		if sess.TestMode {
			acc = &models.MFSAccount{
				Provider:    method,
				AccountType: mfsType,
				Number:      sandboxFallbackNumber(method, mfsType),
			}
		} else {
			if err != nil {
				status, msg := services.HTTPStatusAndMessage(err)
				c.JSON(status, gin.H{"error": msg})
			} else {
				c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "no online MFS SIM is currently ready for " + method})
			}
			return
		}
	}

	var mfsAccountID *int64
	if acc.ID > 0 {
		id := acc.ID
		mfsAccountID = &id
	}

	txnID := sess.TransactionID
	if !sess.TestMode && txnID == 0 && sess.MerchantID > 0 {
		_, txnView, depErr := models.CreateDeposit(ctx, pc.DB, models.MoveInput{
			UserID:      sess.MerchantID,
			RequestedBy: sess.MerchantID,
			Amount:      sess.Amount,
			Method:      method,
			MFSType:     mfsType,
			MFSNumber:   acc.Number,
			Note:        sess.Note,
		})
		if depErr != nil {
			c.JSON(http.StatusUnprocessableEntity, gin.H{"error": depErr.Error()})
			return
		}
		txnID = txnView.ID
	} else if !sess.TestMode && txnID > 0 {
		_ = pc.DB.WithContext(ctx).Model(&models.BalanceTransaction{}).
			Where("id = ? AND status = ?", txnID, models.StatusPending).
			Updates(map[string]any{"method": method, "mfs_type": mfsType, "mfs_number": acc.Number}).Error
	}

	now := time.Now()
	if err := pc.DB.WithContext(ctx).Model(pc.sessionModel(sess.TestMode)).
		Where("id = ?", sess.ID).
		Updates(map[string]any{
			"method":         method,
			"mfs_type":       mfsType,
			"mfs_number":     acc.Number,
			"mfs_account_id": mfsAccountID,
			"transaction_id": txnID,
			"updated_at":     now,
		}).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to select payment channel"})
		return
	}

	sess.Method = method
	sess.MFSType = mfsType
	sess.MFSNumber = acc.Number
	sess.MFSAccountID = mfsAccountID
	sess.TransactionID = txnID
	sess.UpdatedAt = now

	c.JSON(http.StatusOK, gin.H{"session": sess})
}

// ExpireSession marks an unfinished payment session as pending once its timer
// has elapsed (with a 2-second grace window for network/clock jitter).
func (pc *PaymentController) ExpireSession(c *gin.Context) {
	token := strings.TrimSpace(c.Param("token"))
	ctx := c.Request.Context()
	sessPtr, err := pc.findSessionByToken(ctx, token)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "payment session not found"})
		return
	}
	sess := *sessPtr
	pc.expireIfTimedOut(ctx, &sess, time.Now().Add(2*time.Second))
	if sess.ExpiresAt == nil {
		exp := sess.EffectiveExpiresAt()
		if !exp.IsZero() {
			sess.ExpiresAt = &exp
		}
	}
	c.JSON(http.StatusOK, gin.H{
		"session":     sess,
		"server_time": time.Now().UTC(),
	})
}

// CancelSession marks an unsubmitted payment session (initiated/failed) as cancelled.
// If a TrxID was already submitted (verifying/pending), it stays pending instead of cancelled.
func (pc *PaymentController) CancelSession(c *gin.Context) {
	token := strings.TrimSpace(c.Param("token"))
	ctx := c.Request.Context()
	sessPtr, err := pc.findSessionByToken(ctx, token)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "payment session not found"})
		return
	}
	sess := *sessPtr
	if sess.RedirectURL == "" && sess.MerchantID > 0 {
		if m, merr := models.FindUserByID(ctx, pc.DB, sess.MerchantID); merr == nil && m != nil {
			sess.RedirectURL = strings.TrimSpace(m.RedirectURL)
		}
	}
	if sess.Status == sessCompleted {
		c.JSON(http.StatusConflict, gin.H{"error": "payment is already completed"})
		return
	}
	if sess.Status == sessVerifying || sess.Status == sessPending {
		if sess.Status == sessVerifying {
			pc.setSessionStatus(ctx, sess, sessPending)
			sess.Status = sessPending
		}
		c.JSON(http.StatusOK, gin.H{
			"session":      sess,
			"redirect_url": sess.RedirectURL,
		})
		return
	}
	if sess.Status != sessCancelled {
		pc.setSessionStatus(ctx, sess, sessCancelled)
		sess.Status = sessCancelled
	}
	c.JSON(http.StatusOK, gin.H{
		"session":      sess,
		"redirect_url": sess.RedirectURL,
	})
}

func (pc *PaymentController) authenticateMerchantAPIKey(c *gin.Context) (*models.User, string, bool) {
	apiKey := strings.TrimSpace(c.GetHeader("X-API-Key"))
	if apiKey == "" {
		apiKey = strings.TrimSpace(c.GetHeader("X-Secret-Key"))
	}
	if apiKey == "" {
		authHeader := strings.TrimSpace(c.GetHeader("Authorization"))
		if strings.HasPrefix(authHeader, "Bearer ") {
			apiKey = strings.TrimSpace(strings.TrimPrefix(authHeader, "Bearer "))
		}
	}
	if apiKey == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"ok": false, "error": "missing X-API-Key (secret key) header"})
		return nil, "", false
	}

	pubKey := strings.TrimSpace(c.GetHeader("X-Public-Key"))
	if pubKey == "" {
		pubKey = strings.TrimSpace(c.GetHeader("X-Publishable-Key"))
	}
	if pubKey == "" {
		pubKey = strings.TrimSpace(c.GetHeader("X-Client-Key"))
	}
	if pubKey == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"ok": false, "error": "missing X-Public-Key (publishable key) header"})
		return nil, "", false
	}

	ctx := c.Request.Context()
	// Only rows whose stored keys contain this exact secret key are loaded, instead of
	// every merchant's config on every request.
	var configs []models.DeveloperConfig
	if err := pc.DB.WithContext(ctx).Where("strpos(keys_json, ?) > 0", apiKey).Find(&configs).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "error": "failed to verify API key"})
		return nil, "", false
	}

	type keyObj struct {
		KeyType string `json:"keyType"`
		Mode    string `json:"mode"`
		Value   string `json:"value"`
	}

	clientIP := middleware.ExtractClientIP(c)
	for _, cfg := range configs {
		var keys []keyObj
		if err := json.Unmarshal([]byte(cfg.KeysJSON), &keys); err != nil {
			continue
		}
		var secretMatch, pubMatch *keyObj
		for i := range keys {
			if keys[i].Value == apiKey {
				secretMatch = &keys[i]
			}
			if keys[i].Value == pubKey {
				pubMatch = &keys[i]
			}
		}
		if secretMatch == nil {
			continue
		}
		// Server-to-server calls must use the secret key. Publishable and
		// authorized keys are not secrets and must never open the H2H API.
		if !models.IsSecretAPIKey(secretMatch.KeyType, secretMatch.Value) {
			c.JSON(http.StatusUnauthorized, gin.H{"ok": false, "error": "use your secret key (sk_...) in X-API-Key"})
			return nil, "", false
		}
		if pubMatch == nil || !models.IsPublishableAPIKey(pubMatch.KeyType, pubMatch.Value) {
			c.JSON(http.StatusUnauthorized, gin.H{"ok": false, "error": "invalid X-Public-Key (use your publishable key pk_...)"})
			return nil, "", false
		}

		secMode := strings.ToLower(strings.TrimSpace(secretMatch.Mode))
		if secMode != "sandbox" && secMode != "live" {
			secMode = "live"
		}
		pubMode := strings.ToLower(strings.TrimSpace(pubMatch.Mode))
		if pubMode != "sandbox" && pubMode != "live" {
			pubMode = "live"
		}
		if secMode != pubMode {
			c.JSON(http.StatusUnauthorized, gin.H{"ok": false, "error": "public key and secret key mode mismatch (both must be live or both sandbox)"})
			return nil, "", false
		}

		var whitelist []string
		if err := json.Unmarshal([]byte(cfg.IPWhitelistJSON), &whitelist); err == nil && len(whitelist) > 0 {
			allowed := false
			for _, ip := range whitelist {
				if strings.TrimSpace(ip) == clientIP {
					allowed = true
					break
				}
			}
			if !allowed {
				c.JSON(http.StatusForbidden, gin.H{"ok": false, "error": "client IP is not whitelisted"})
				return nil, "", false
			}
		}
		user, err := models.FindUserByID(ctx, pc.DB, cfg.UserID)
		if err != nil || user == nil || !user.IsActive {
			c.JSON(http.StatusUnauthorized, gin.H{"ok": false, "error": "merchant account not found or inactive"})
			return nil, "", false
		}
		return user, secMode, true
	}

	c.JSON(http.StatusUnauthorized, gin.H{"ok": false, "error": "invalid API key"})
	return nil, "", false
}

func h2hPaymentPayload(s models.PaymentSession) gin.H {
	out := gin.H{
		"token":      s.Token,
		"reference":  s.Reference,
		"amount":     s.Amount,
		"status":     s.Status,
		"test_mode":  s.TestMode,
		"created_at": s.CreatedAt,
	}
	if s.Method != "" {
		out["method"] = s.Method
		if s.MFSType != "" {
			out["mfs_type"] = s.MFSType
		}
	}
	if s.MFSNumber != "" {
		out["mfs_number"] = s.MFSNumber
	}
	if s.FromNumber != "" {
		out["from_number"] = s.FromNumber
	}
	if s.TrxID != "" {
		out["trx_id"] = s.TrxID
	}
	if s.Note != "" {
		out["note"] = s.Note
	}
	return out
}

func sandboxMockChannels() []services.OnlineMFSChannel {
	return []services.OnlineMFSChannel{
		{Method: "bkash", MFSType: models.MFSTypeAgent, Numbers: []string{"01700000001"}, Available: 1},
		{Method: "bkash", MFSType: models.MFSTypePersonal, Numbers: []string{"01700000002"}, Available: 1},
		{Method: "bkash", MFSType: models.MFSTypeMerchant, Numbers: []string{"01700000003"}, Available: 1},
		{Method: "nagad", MFSType: models.MFSTypeAgent, Numbers: []string{"01800000001"}, Available: 1},
		{Method: "nagad", MFSType: models.MFSTypePersonal, Numbers: []string{"01800000002"}, Available: 1},
		{Method: "nagad", MFSType: models.MFSTypeMerchant, Numbers: []string{"01800000003"}, Available: 1},
		{Method: "rocket", MFSType: models.MFSTypeAgent, Numbers: []string{"01900000001"}, Available: 1},
		{Method: "rocket", MFSType: models.MFSTypePersonal, Numbers: []string{"01900000002"}, Available: 1},
	}
}

func sandboxFallbackNumber(method, mfsType string) string {
	for _, ch := range sandboxMockChannels() {
		if ch.Method == method && ch.MFSType == mfsType && len(ch.Numbers) > 0 {
			return ch.Numbers[0]
		}
	}
	for _, ch := range sandboxMockChannels() {
		if ch.Method == method && len(ch.Numbers) > 0 {
			return ch.Numbers[0]
		}
	}
	return "01700000001"
}

// H2HListMethods returns currently online MFS channels and their active numbers for Host-to-Host merchants.
// In sandbox mode, returns simulated test channels when no live SIM is online.
func (pc *PaymentController) H2HListMethods(c *gin.Context) {
	_, keyMode, ok := pc.authenticateMerchantAPIKey(c)
	if !ok {
		return
	}
	channels, err := (&services.MFSService{DB: pc.DB}).ListOnlineMFSChannels(c.Request.Context())
	if err != nil {
		if keyMode != "sandbox" {
			c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "error": "failed to load online MFS methods"})
			return
		}
		channels = nil
	}
	if keyMode == "sandbox" && len(channels) == 0 {
		channels = sandboxMockChannels()
	}
	c.JSON(http.StatusOK, gin.H{
		"ok":      true,
		"mode":    keyMode,
		"methods": channels,
	})
}

// H2HInitiate creates a Host-to-Host payment session and returns JSON data (including the assigned MFS number)
// so the merchant can render their own checkout UI and submit the TrxID via H2HSubmit.
func (pc *PaymentController) H2HInitiate(c *gin.Context) {
	u, keyMode, ok := pc.authenticateMerchantAPIKey(c)
	if !ok {
		return
	}
	if !pc.isH2HEnabled(c.Request.Context()) {
		c.JSON(http.StatusForbidden, gin.H{"ok": false, "error": "H2H direct payment initiation is disabled by admin"})
		return
	}
	if kycBlocksPayments(u) {
		c.JSON(http.StatusForbidden, gin.H{"ok": false, "error": kycNotVerifiedMsg})
		return
	}

	var req initiatePaymentReq
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": "amount and method are required"})
		return
	}
	if !isWholePositiveAmount(req.Amount) {
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": "amount must be a positive whole number (no decimals)"})
		return
	}

	trxID := strings.TrimSpace(req.TrxID)
	if trxID == "" {
		trxID = strings.TrimSpace(req.TransactionID)
	}
	if trxID != "" && !trxIDPattern.MatchString(trxID) {
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": errTrxInvalid.Error()})
		return
	}

	ctx := c.Request.Context()
	method := strings.ToLower(strings.TrimSpace(req.Method))
	switch method {
	case "bkash", "nagad", "rocket":
	default:
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": "method must be bkash, nagad, or rocket"})
		return
	}

	mfsType := strings.ToLower(strings.TrimSpace(req.MFSType))
	switch mfsType {
	case models.MFSTypePersonal, models.MFSTypeMerchant, models.MFSTypeAgent:
	case "":
		mfsType = models.MFSTypePersonal
	default:
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": "mfs_type must be personal, merchant, or agent"})
		return
	}

	var acc *models.MFSAccount
	requestedNum := strings.TrimSpace(req.MFSNumber)
	if requestedNum != "" {
		channels, chErr := (&services.MFSService{DB: pc.DB}).ListOnlineMFSChannels(ctx)
		if chErr != nil && keyMode != "sandbox" {
			c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "error": "failed to verify online MFS number"})
			return
		}
		if keyMode == "sandbox" && len(channels) == 0 {
			channels = sandboxMockChannels()
		}
		foundOnline := false
		for _, ch := range channels {
			if ch.Method == method && ch.MFSType == mfsType {
				for _, n := range ch.Numbers {
					if n == requestedNum {
						foundOnline = true
						break
					}
				}
			}
		}
		if !foundOnline && keyMode != "sandbox" {
			c.JSON(http.StatusUnprocessableEntity, gin.H{"ok": false, "error": "requested mfs_number is not currently online for " + method + " (" + mfsType + ")"})
			return
		}
		var mfsRow models.MFSAccount
		if err := pc.DB.WithContext(ctx).Where("number = ? AND provider = ? AND is_active = ?", requestedNum, method, true).First(&mfsRow).Error; err == nil {
			acc = &mfsRow
		} else if keyMode == "sandbox" {
			acc = &models.MFSAccount{Provider: method, AccountType: mfsType, Number: requestedNum}
		}
	} else {
		var err error
		acc, err = (&services.MFSService{DB: pc.DB}).SelectOnlineMFSForChannel(ctx, method, mfsType, keyMode == "sandbox")
		if err != nil {
			if keyMode == "sandbox" {
				acc = &models.MFSAccount{
					Provider:    method,
					AccountType: mfsType,
					Number:      sandboxFallbackNumber(method, mfsType),
				}
			} else {
				status, msg := services.HTTPStatusAndMessage(err)
				c.JSON(status, gin.H{"ok": false, "error": msg})
				return
			}
		}
	}
	if acc == nil || strings.TrimSpace(acc.Number) == "" {
		if keyMode == "sandbox" {
			acc = &models.MFSAccount{
				Provider:    method,
				AccountType: mfsType,
				Number:      sandboxFallbackNumber(method, mfsType),
			}
		} else {
			c.JSON(http.StatusUnprocessableEntity, gin.H{"ok": false, "error": "no online MFS SIM is currently ready for " + method})
			return
		}
	}

	customRef := strings.TrimSpace(req.Reference)
	if customRef != "" {
		var existingCount int64
		if err := pc.DB.WithContext(ctx).Model(pc.sessionModel(keyMode == "sandbox")).Where("reference = ?", customRef).Count(&existingCount).Error; err == nil && existingCount > 0 {
			c.JSON(http.StatusConflict, gin.H{"ok": false, "error": "reference number already exists, must be unique"})
			return
		}
	}

	var txnID int64
	var txnRef string
	// Sandbox sessions stay isolated in payment_sessions and never touch the main ledger table.
	if keyMode != "sandbox" {
		_, txnView, err := models.CreateDeposit(ctx, pc.DB, models.MoveInput{
			UserID:      u.ID,
			RequestedBy: u.ID,
			Amount:      req.Amount,
			Method:      method,
			MFSType:     mfsType,
			MFSNumber:   acc.Number,
			Note:        strings.TrimSpace(req.Note),
			AsDraft:     req.Draft,
		})
		if err != nil {
			c.JSON(http.StatusUnprocessableEntity, gin.H{"ok": false, "error": err.Error()})
			return
		}
		txnID = txnView.ID
		txnRef = txnView.Reference
	}

	redirectURL := strings.TrimSpace(req.RedirectURL)
	if redirectURL == "" {
		redirectURL = strings.TrimSpace(u.RedirectURL)
	}
	successURL := strings.TrimSpace(req.SuccessURL)
	if successURL == "" {
		successURL = strings.TrimSpace(u.SuccessURL)
	}

	var mfsAccountID *int64
	if acc.ID > 0 {
		id := acc.ID
		mfsAccountID = &id
	}

	token := models.NewPaymentToken()
	ref := customRef
	if ref == "" {
		if txnRef != "" {
			ref = txnRef
		} else if keyMode == "sandbox" {
			ref = "SBX-" + strings.ToUpper(strings.TrimPrefix(token, "pay_"))
		} else {
			ref = "GW-" + strings.ToUpper(strings.TrimPrefix(token, "pay_"))
		}
	}

	now := time.Now()
	expiresAt := resolvePaymentExpiry(req.TimeoutSeconds, now)
	sess := models.PaymentSession{
		Token:         token,
		MerchantID:    u.ID,
		MerchantName:  u.Name,
		TransactionID: txnID,
		Reference:     ref,
		Amount:        req.Amount,
		Method:        method,
		MFSType:       mfsType,
		MFSNumber:     acc.Number,
		FromNumber:    strings.TrimSpace(req.FromNumber),
		MFSAccountID:  mfsAccountID,
		Note:          strings.TrimSpace(req.Note),
		RedirectURL:   redirectURL,
		SuccessURL:    successURL,
		Status:        "initiated",
		ClientIP:      middleware.ExtractClientIP(c),
		ClientCountry: utils.ExtractClientCountry(c),
		UserAgent:     extractUserAgent(c),
		ExpiresAt:     &expiresAt,
		TestMode:      keyMode == "sandbox",
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if err := pc.createSessionRecord(ctx, &sess); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "error": "failed to create payment session"})
		return
	}

	if pc.Hub != nil {
		pc.Hub.Broadcast("ledger", gin.H{"type": "txn_updated"})
	}
	services.DispatchMerchantWebhook(pc.DB, sess.MerchantID, "payment.initiated", h2hPaymentPayload(sess), sess.TestMode)

	if trxID != "" {
		if err := pc.startTrxVerification(ctx, &sess, trxID); err != nil {
			c.JSON(trxClaimHTTPStatus(err), gin.H{"ok": false, "error": err.Error()})
			return
		}
	}

	c.JSON(http.StatusCreated, gin.H{
		"ok":      true,
		"payment": h2hPaymentPayload(sess),
	})
}

func resolveFrontendBaseURL(c *gin.Context) string {
	if u := strings.TrimSpace(os.Getenv("FRONTEND_URL")); u != "" {
		return strings.TrimRight(u, "/")
	}
	if origin := strings.TrimSpace(c.GetHeader("Origin")); origin != "" && !strings.Contains(origin, ":8080") && !strings.Contains(origin, ":8081") {
		return strings.TrimRight(origin, "/")
	}
	host := strings.TrimSpace(c.GetHeader("X-Forwarded-Host"))
	if host == "" && c.Request != nil {
		host = strings.TrimSpace(c.Request.Host)
	}
	if idx := strings.Index(host, ","); idx != -1 {
		host = strings.TrimSpace(host[:idx])
	}
	if host != "" && !strings.HasPrefix(host, "localhost") && !strings.HasPrefix(host, "127.0.0.1") {
		scheme := "http"
		if proto := strings.TrimSpace(c.GetHeader("X-Forwarded-Proto")); proto != "" {
			if idx := strings.Index(proto, ","); idx != -1 {
				proto = strings.TrimSpace(proto[:idx])
			}
			scheme = proto
		} else if (c.Request != nil && c.Request.TLS != nil) || !strings.Contains(host, ":") {
			scheme = "https"
		}
		return scheme + "://" + host
	}
	return "http://localhost:3000"
}

// H2HCreateCheckoutLink creates a hosted gateway payment session and returns a clickable
// payment_url (/pay/{token}) that opens the Gateway Checkout page (just like /demo).
func (pc *PaymentController) H2HCreateCheckoutLink(c *gin.Context) {
	u, keyMode, ok := pc.authenticateMerchantAPIKey(c)
	if !ok {
		return
	}
	if kycBlocksPayments(u) {
		c.JSON(http.StatusForbidden, gin.H{"ok": false, "error": kycNotVerifiedMsg})
		return
	}

	var req struct {
		Amount         float64 `json:"amount" binding:"required,gt=0"`
		Method         string  `json:"method"`
		MFSType        string  `json:"mfs_type"`
		MFSNumber      string  `json:"mfs_number"`
		FromNumber     string  `json:"from_number"`
		Reference      string  `json:"reference"`
		Note           string  `json:"note"`
		RedirectURL    string  `json:"redirect_url"`
		SuccessURL     string  `json:"success_url"`
		TimeoutSeconds int     `json:"timeout_seconds"`
		Draft          bool    `json:"draft"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": "amount is required"})
		return
	}
	if !isWholePositiveAmount(req.Amount) {
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": "amount must be a positive whole number (no decimals)"})
		return
	}

	ctx := c.Request.Context()
	allowOpt1, allowOpt2 := pc.gatewayOptionFlags(ctx)
	method := strings.ToLower(strings.TrimSpace(req.Method))
	if method == "all" || method == "any" {
		method = ""
	}
	if method == "" && !allowOpt1 {
		c.JSON(http.StatusForbidden, gin.H{"ok": false, "error": "Option 1 (All Methods) gateway checkout is disabled by admin; please specify method (bkash, nagad, or rocket)"})
		return
	}
	if method != "" && !allowOpt2 {
		c.JSON(http.StatusForbidden, gin.H{"ok": false, "error": "Option 2 (Direct Method) gateway checkout is disabled by admin; please omit method to use All-Methods checkout"})
		return
	}
	mfsType := strings.ToLower(strings.TrimSpace(req.MFSType))

	isSandbox := keyMode == "sandbox"
	var acc *models.MFSAccount
	if method != "" {
		switch method {
		case "bkash", "nagad", "rocket":
		default:
			c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": "method must be bkash, nagad, or rocket"})
			return
		}
		switch mfsType {
		case models.MFSTypePersonal, models.MFSTypeMerchant, models.MFSTypeAgent:
		case "":
			c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": "mfs_type is required when method is specified (personal, merchant, or agent)"})
			return
		default:
			c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": "mfs_type must be personal, merchant, or agent"})
			return
		}

		var err error
		acc, err = (&services.MFSService{DB: pc.DB}).SelectOnlineMFSForChannel(ctx, method, mfsType, isSandbox)
		if err != nil || acc == nil || strings.TrimSpace(acc.Number) == "" {
			if isSandbox {
				acc = &models.MFSAccount{
					Provider:    method,
					AccountType: mfsType,
					Number:      sandboxFallbackNumber(method, mfsType),
				}
			} else {
				if err != nil {
					status, msg := services.HTTPStatusAndMessage(err)
					c.JSON(status, gin.H{"ok": false, "error": msg})
				} else {
					c.JSON(http.StatusUnprocessableEntity, gin.H{"ok": false, "error": "no online MFS SIM is currently ready for " + method})
				}
				return
			}
		}
	}

	customRef := strings.TrimSpace(req.Reference)
	if customRef == "" {
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": "reference is required and must be unique"})
		return
	}
	var existingCount int64
	if err := pc.DB.WithContext(ctx).Model(pc.sessionModel(isSandbox)).Where("reference = ?", customRef).Count(&existingCount).Error; err == nil && existingCount > 0 {
		c.JSON(http.StatusConflict, gin.H{"ok": false, "error": "reference number already exists, must be unique"})
		return
	}

	var txnID int64
	var txnRef string
	var mfsNumber string
	var mfsAccountID *int64
	if acc != nil {
		mfsNumber = acc.Number
		if acc.ID > 0 {
			id := acc.ID
			mfsAccountID = &id
		}
	}
	if !isSandbox && method != "" && mfsNumber != "" {
		_, txnView, err := models.CreateDeposit(ctx, pc.DB, models.MoveInput{
			UserID:      u.ID,
			RequestedBy: u.ID,
			Amount:      req.Amount,
			Method:      method,
			MFSType:     mfsType,
			MFSNumber:   mfsNumber,
			Note:        strings.TrimSpace(req.Note),
			AsDraft:     req.Draft,
		})
		if err != nil {
			c.JSON(http.StatusUnprocessableEntity, gin.H{"ok": false, "error": err.Error()})
			return
		}
		txnID = txnView.ID
		txnRef = txnView.Reference
	}

	redirectURL := strings.TrimSpace(req.RedirectURL)
	if redirectURL == "" {
		redirectURL = strings.TrimSpace(u.RedirectURL)
	}
	successURL := strings.TrimSpace(req.SuccessURL)
	if successURL == "" {
		successURL = strings.TrimSpace(u.SuccessURL)
	}

	token := models.NewPaymentToken()
	ref := customRef
	if ref == "" {
		if txnRef != "" {
			ref = txnRef
		} else if keyMode == "sandbox" {
			ref = "SBX-" + strings.ToUpper(strings.TrimPrefix(token, "pay_"))
		} else {
			ref = "GW-" + strings.ToUpper(strings.TrimPrefix(token, "pay_"))
		}
	}

	now := time.Now()
	expiresAt := resolvePaymentExpiry(req.TimeoutSeconds, now)
	sess := models.PaymentSession{
		Token:         token,
		MerchantID:    u.ID,
		MerchantName:  u.Name,
		TransactionID: txnID,
		Reference:     ref,
		Amount:        req.Amount,
		Method:        method,
		MFSType:       mfsType,
		MethodLocked:  method != "",
		MFSNumber:     mfsNumber,
		FromNumber:    strings.TrimSpace(req.FromNumber),
		MFSAccountID:  mfsAccountID,
		Note:          strings.TrimSpace(req.Note),
		RedirectURL:   redirectURL,
		SuccessURL:    successURL,
		Status:        "initiated",
		ClientIP:      middleware.ExtractClientIP(c),
		ClientCountry: utils.ExtractClientCountry(c),
		UserAgent:     extractUserAgent(c),
		ExpiresAt:     &expiresAt,
		TestMode:      isSandbox,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if err := pc.createSessionRecord(ctx, &sess); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "error": "failed to create checkout session"})
		return
	}

	if pc.Hub != nil {
		pc.Hub.Broadcast("ledger", gin.H{"type": "txn_updated"})
	}
	services.DispatchMerchantWebhook(pc.DB, sess.MerchantID, "payment.initiated", h2hPaymentPayload(sess), sess.TestMode)

	paymentPath := "/pay/" + token
	paymentURL := resolveFrontendBaseURL(c) + paymentPath
	c.JSON(http.StatusCreated, gin.H{
		"ok":          true,
		"payment_url": paymentURL,
		"payment":     h2hPaymentPayload(sess),
	})
}

// H2HGetSession returns the current status and JSON details of a merchant's H2H payment session.
func (pc *PaymentController) H2HGetSession(c *gin.Context) {
	u, keyMode, ok := pc.authenticateMerchantAPIKey(c)
	if !ok {
		return
	}
	token := strings.TrimSpace(c.Param("token"))
	ctx := c.Request.Context()
	sessPtr, err := pc.findMerchantSession(ctx, token, u.ID, keyMode == "sandbox")
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"ok": false, "error": "payment session not found"})
		return
	}
	sess := *sessPtr
	pc.expireIfTimedOut(ctx, &sess, time.Now())
	c.JSON(http.StatusOK, gin.H{"ok": true, "payment": h2hPaymentPayload(sess)})
}
// H2HSubmit submits or updates the customer's TrxID (and optionally amount / from_number)
// for a non-completed H2H payment session and triggers verification.
func (pc *PaymentController) H2HSubmit(c *gin.Context) {
	u, keyMode, ok := pc.authenticateMerchantAPIKey(c)
	if !ok {
		return
	}
	var body struct {
		Token         string   `json:"token"`
		Reference     string   `json:"reference"`
		TrxID         string   `json:"trx_id"`
		TransactionID string   `json:"transaction_id"`
		Amount        *float64 `json:"amount"`
		FromNumber    string   `json:"from_number"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": "invalid request body"})
		return
	}
	if body.Amount != nil && !isWholePositiveAmount(*body.Amount) {
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": "amount must be a positive whole number (no decimals)"})
		return
	}

	lookup := strings.TrimSpace(c.Param("token"))
	if lookup == "" {
		lookup = strings.TrimSpace(body.Token)
	}
	if lookup == "" {
		lookup = strings.TrimSpace(body.Reference)
	}
	if lookup == "" {
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": "payment token or reference is required"})
		return
	}

	ctx := c.Request.Context()
	sessPtr, err := pc.findMerchantSession(ctx, lookup, u.ID, keyMode == "sandbox")
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"ok": false, "error": "payment session not found"})
		return
	}
	sess := *sessPtr
	if sess.RedirectURL == "" && sess.MerchantID > 0 {
		if m, merr := models.FindUserByID(ctx, pc.DB, sess.MerchantID); merr == nil && m != nil {
			sess.RedirectURL = strings.TrimSpace(m.RedirectURL)
		}
	}
	if sess.Status == sessCompleted {
		c.JSON(http.StatusConflict, gin.H{"ok": false, "error": "payment is already completed and cannot be updated"})
		return
	}

	trxID := strings.TrimSpace(body.TrxID)
	if trxID == "" {
		trxID = strings.TrimSpace(body.TransactionID)
	}
	if strings.TrimSpace(body.FromNumber) != "" {
		normFN, ok := models.NormalizeBDPhone(body.FromNumber)
		if !ok {
			c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": "from_number must be a valid Bangladeshi mobile number (e.g. 017XXXXXXXX)"})
			return
		}
		body.FromNumber = normFN
	}
	if trxID == "" && sess.TrxID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": "transaction ID (trx_id) is required"})
		return
	}

	if err := pc.updateAndVerifyH2HSession(ctx, &sess, trxID, body.Amount, body.FromNumber); err != nil {
		status := trxClaimHTTPStatus(err)
		if status == http.StatusInternalServerError && strings.Contains(err.Error(), "already completed") {
			status = http.StatusConflict
		}
		c.JSON(status, gin.H{"ok": false, "error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "payment": h2hPaymentPayload(sess)})
}

// H2HCreateWithdrawal allows a merchant (via X-API-Key) to request an MFS payout/withdrawal.
// The request starts in "processing" status while auto-payout & history verification run.
func (pc *PaymentController) H2HCreateWithdrawal(c *gin.Context) {
	u, keyMode, ok := pc.authenticateMerchantAPIKey(c)
	if !ok {
		return
	}
	if kycBlocksPayments(u) {
		c.JSON(http.StatusForbidden, gin.H{"ok": false, "error": kycNotVerifiedMsg})
		return
	}
	var req struct {
		Amount    float64 `json:"amount" binding:"required,gt=0"`
		Method    string  `json:"method" binding:"required"`
		MFSType   string  `json:"mfs_type"`
		MFSNumber string  `json:"mfs_number" binding:"required"`
		Reference string  `json:"reference"`
		Note      string  `json:"note"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": "amount, method, and mfs_number are required"})
		return
	}
	if !isWholePositiveAmount(req.Amount) {
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": "amount must be a positive whole number (no decimals)"})
		return
	}
	method := strings.ToLower(strings.TrimSpace(req.Method))
	switch method {
	case "bkash", "nagad", "rocket":
	default:
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": "method must be bkash, nagad, or rocket"})
		return
	}
	mfsType := strings.ToLower(strings.TrimSpace(req.MFSType))
	if mfsType != models.MFSTypePersonal {
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": "withdrawals are only supported for personal numbers (mfs_type must be personal)"})
		return
	}

	normMFS, ok := models.NormalizeBDPhone(req.MFSNumber)
	if !ok {
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": "mfs_number must be a valid Bangladeshi mobile number (e.g. 017XXXXXXXX)"})
		return
	}

	customRef := strings.TrimSpace(req.Reference)
	ctx := c.Request.Context()
	token := models.NewPaymentToken()

	if keyMode == "sandbox" {
		if customRef != "" {
			var existing int64
			if err := pc.DB.WithContext(ctx).Model(&models.SandboxPaymentSession{}).Where("reference = ?", customRef).Count(&existing).Error; err == nil && existing > 0 {
				c.JSON(http.StatusConflict, gin.H{"ok": false, "error": "reference number already exists, must be unique"})
				return
			}
		}
		now := time.Now().UTC()
		ref := customRef
		if ref == "" {
			ref = "WDL-SANDBOX-" + strings.ToUpper(strings.TrimPrefix(token, "pay_"))
		}
		if u.SandboxBalance <= 0 || u.SandboxBalance < req.Amount {
			c.JSON(http.StatusUnprocessableEntity, gin.H{"ok": false, "error": "insufficient sandbox balance"})
			return
		}
		newSandboxBal := u.SandboxBalance - req.Amount
		_ = pc.DB.WithContext(ctx).Model(&models.User{}).
			Where("id = ?", u.ID).
			Update("sandbox_balance", newSandboxBal).Error
		sbx := models.SandboxPaymentSession{
			Token:        token,
			MerchantID:   u.ID,
			MerchantName: u.Name,
			Kind:         "withdrawal",
			Reference:    ref,
			Amount:       req.Amount,
			Method:       method,
			MFSType:      mfsType,
			MFSNumber:    normMFS,
			Note:         strings.TrimSpace(req.Note),
			Status:       "completed",
			ClientIP:     middleware.ExtractClientIP(c),
			TestMode:     true,
			CreatedAt:    now,
			UpdatedAt:    now,
		}
		if err := pc.DB.WithContext(ctx).Create(&sbx).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "error": "failed to record sandbox withdrawal"})
			return
		}
		c.JSON(http.StatusCreated, gin.H{
			"ok":        true,
			"test_mode": true,
			"balance":   newSandboxBal,
			"transaction": gin.H{
				"id":          sbx.ID,
				"token":       sbx.Token,
				"reference":   ref,
				"kind":        "withdrawal",
				"status":      "completed",
				"amount":      req.Amount,
				"method":      method,
				"mfs_type":    mfsType,
				"mfs_number":  sbx.MFSNumber,
				"note":        sbx.Note,
				"review_note": "Sandbox payout — simulated, no real funds moved",
				"created_at":  now,
				"settled_at":  now,
			},
		})
		return
	}

	if customRef != "" {
		var existing int64
		if err := pc.DB.WithContext(ctx).Model(&models.BalanceTransaction{}).Where("reference = ?", customRef).Count(&existing).Error; err == nil && existing > 0 {
			c.JSON(http.StatusConflict, gin.H{"ok": false, "error": "reference number already exists, must be unique"})
			return
		}
	}

	svc := pc.Balance
	if svc == nil {
		svc = &services.BalanceService{DB: pc.DB, Hub: pc.Hub}
	}
	perms, _ := models.GetRolePermissions(ctx, pc.DB, u.Role)
	updatedUser, txn, err := svc.RequestWithdrawal(ctx, u, perms, services.MoveRequestInput{
		TargetID:  u.ID,
		Amount:    req.Amount,
		Method:    method,
		MFSType:   mfsType,
		MFSNumber: normMFS,
		Note:      strings.TrimSpace(req.Note),
	})
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"ok": false, "error": msg})
		return
	}
	if customRef != "" && txn != nil && txn.ID > 0 {
		if uerr := pc.DB.WithContext(ctx).Model(&models.BalanceTransaction{}).Where("id = ?", txn.ID).Update("reference", customRef).Error; uerr == nil {
			txn.Reference = customRef
		}
	}
	if pc.Hub != nil {
		pc.Hub.Broadcast("ledger", gin.H{"type": "txn_updated"})
	}
	resp := gin.H{
		"ok": true,
		"transaction": gin.H{
			"id":         txn.ID,
			"token":      token,
			"reference":  txn.Reference,
			"kind":       txn.Kind,
			"status":     txn.Status,
			"amount":     txn.Amount,
			"method":     txn.Method,
			"mfs_type":   txn.MFSType,
			"mfs_number": txn.MFSNumber,
			"note":       txn.Note,
			"created_at": txn.CreatedAt,
		},
	}
	if updatedUser != nil {
		resp["balance"] = updatedUser.Balance
	}
	c.JSON(http.StatusCreated, resp)
}

// H2HGetTransactionStatus returns live status & details of a merchant's withdrawal or deposit by reference.
func (pc *PaymentController) H2HGetTransactionStatus(c *gin.Context) {
	u, mode, ok := pc.authenticateMerchantAPIKey(c)
	if !ok {
		return
	}
	ref := strings.TrimSpace(c.Param("reference"))
	if ref == "" {
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": "reference is required"})
		return
	}
	ctx := c.Request.Context()
	if mode == "sandbox" {
		var sbx models.SandboxPaymentSession
		if err := pc.DB.WithContext(ctx).
			Where("(reference = ? OR token = ? OR UPPER(trx_id) = UPPER(?)) AND merchant_id = ?", ref, ref, ref, u.ID).
			Order("id DESC").
			First(&sbx).Error; err != nil {
			c.JSON(http.StatusNotFound, gin.H{"ok": false, "error": "transaction not found"})
			return
		}
		kind := sbx.Kind
		if kind == "" {
			kind = "deposit"
		}
		c.JSON(http.StatusOK, gin.H{
			"ok":        true,
			"test_mode": true,
			"transaction": gin.H{
				"id":          sbx.ID,
				"token":       sbx.Token,
				"reference":   sbx.Reference,
				"kind":        kind,
				"status":      sbx.Status,
				"amount":      sbx.Amount,
				"method":      sbx.Method,
				"mfs_type":    sbx.MFSType,
				"mfs_number":  sbx.MFSNumber,
				"from_number": sbx.FromNumber,
				"trx_id":      sbx.TrxID,
				"note":        sbx.Note,
				"created_at":  sbx.CreatedAt,
			},
		})
		return
	}
	var bt models.BalanceTransaction
	if err := pc.DB.WithContext(ctx).
		Where("reference = ? AND user_id = ?", ref, u.ID).
		First(&bt).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"ok": false, "error": "transaction not found"})
		return
	}
	txnView, err := models.GetTransaction(c.Request.Context(), pc.DB, bt.ID)
	if err != nil || txnView == nil {
		c.JSON(http.StatusNotFound, gin.H{"ok": false, "error": "transaction not found"})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"ok":          true,
		"transaction": txnView,
	})
}

// H2HGetBalance returns the authenticated merchant's balance and profile via X-API-Key.
func (pc *PaymentController) H2HGetBalance(c *gin.Context) {
	u, mode, ok := pc.authenticateMerchantAPIKey(c)
	if !ok {
		return
	}
	bal := u.Balance
	credit := u.CreditLimit
	avail := u.Balance + u.CreditLimit
	if mode == "sandbox" {
		bal = u.SandboxBalance
		credit = 0
		avail = u.SandboxBalance
	}
	c.JSON(http.StatusOK, gin.H{
		"ok":   true,
		"mode": mode,
		"merchant": gin.H{
			"id":              u.ID,
			"public_id":       u.PublicID,
			"name":            u.Name,
			"email":           u.Email,
			"balance":         bal,
			"sandbox_balance": u.SandboxBalance,
			"credit_limit":    credit,
			"available":       avail,
			"is_active":       u.IsActive,
		},
	})
}

// H2HListTransactions returns the authenticated merchant's recent transactions via X-API-Key.
func (pc *PaymentController) H2HListTransactions(c *gin.Context) {
	u, mode, ok := pc.authenticateMerchantAPIKey(c)
	if !ok {
		return
	}
	limit := 50
	if l, err := strconv.Atoi(strings.TrimSpace(c.Query("limit"))); err == nil && l > 0 && l <= 200 {
		limit = l
	}
	if mode == "sandbox" {
		ctx := c.Request.Context()
		_, _ = models.PurgeExpiredSandboxSessions(ctx, pc.DB)
		cutoff := time.Now().Add(-models.SandboxRetention)
		var rows []models.SandboxPaymentSession
		if err := pc.DB.WithContext(ctx).
			Where("merchant_id = ? AND created_at >= ?", u.ID, cutoff).
			Order("created_at DESC").
			Limit(limit).
			Find(&rows).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "error": "failed to load sandbox transactions"})
			return
		}
		out := make([]gin.H, 0, len(rows))
		for _, sbx := range rows {
			kind := sbx.Kind
			if kind == "" {
				kind = "deposit"
			}
			out = append(out, gin.H{
				"id":          sbx.ID,
				"token":       sbx.Token,
				"reference":   sbx.Reference,
				"kind":        kind,
				"status":      sbx.Status,
				"amount":      sbx.Amount,
				"method":      sbx.Method,
				"mfs_type":    sbx.MFSType,
				"mfs_number":  sbx.MFSNumber,
				"from_number": sbx.FromNumber,
				"trx_id":      sbx.TrxID,
				"note":        sbx.Note,
				"test_mode":   true,
				"created_at":  sbx.CreatedAt,
			})
		}
		c.JSON(http.StatusOK, gin.H{
			"ok":           true,
			"mode":         mode,
			"transactions": out,
		})
		return
	}
	var statuses, kinds []string
	if st := strings.TrimSpace(c.Query("status")); st != "" {
		statuses = []string{st}
	}
	if kd := strings.TrimSpace(c.Query("kind")); kd != "" {
		kinds = []string{kd}
	}
	rows, err := models.ListTransactions(c.Request.Context(), pc.DB, models.TxnFilter{
		UserID:   &u.ID,
		Statuses: statuses,
		Kinds:    kinds,
		Limit:    limit,
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "error": "failed to load transactions"})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"ok":           true,
		"mode":         mode,
		"transactions": rows,
	})
}

func (pc *PaymentController) UpdateSessionSender(c *gin.Context) {
	token := strings.TrimSpace(c.Param("token"))
	var body struct {
		FromNumber string `json:"from_number" binding:"required"`
	}
	if err := c.ShouldBindJSON(&body); err != nil || strings.TrimSpace(body.FromNumber) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "from_number is required"})
		return
	}
	fn, ok := models.NormalizeBDPhone(body.FromNumber)
	if !ok {
		c.JSON(http.StatusBadRequest, gin.H{"error": "from_number must be a valid Bangladeshi mobile number (e.g. 017XXXXXXXX)"})
		return
	}
	ctx := c.Request.Context()
	sessPtr, err := pc.findSessionByToken(ctx, token)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "payment session not found"})
		return
	}
	sess := *sessPtr
	if err := pc.DB.WithContext(ctx).Model(pc.sessionModel(sess.TestMode)).
		Where("id = ?", sess.ID).
		Updates(map[string]any{"from_number": fn, "updated_at": time.Now()}).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to save sender number"})
		return
	}
	sess.FromNumber = fn
	if pc.Hub != nil {
		pc.Hub.Broadcast("ledger", gin.H{"type": "txn_updated"})
	}
	c.JSON(http.StatusOK, gin.H{"session": sess})
}

func (pc *PaymentController) SubmitSession(c *gin.Context) {
	token := strings.TrimSpace(c.Param("token"))
	var body struct {
		TrxID      string `json:"trx_id" binding:"required"`
		FromNumber string `json:"from_number"`
	}
	if err := c.ShouldBindJSON(&body); err != nil || strings.TrimSpace(body.TrxID) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "transaction ID (trx_id) is required"})
		return
	}

	ctx := c.Request.Context()
	sessPtr, err := pc.findSessionByToken(ctx, token)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "payment session not found"})
		return
	}
	sess := *sessPtr
	if strings.TrimSpace(body.FromNumber) != "" {
		fn, ok := models.NormalizeBDPhone(body.FromNumber)
		if !ok {
			c.JSON(http.StatusBadRequest, gin.H{"error": "from_number must be a valid Bangladeshi mobile number (e.g. 017XXXXXXXX)"})
			return
		}
		_ = pc.DB.WithContext(ctx).Model(pc.sessionModel(sess.TestMode)).
			Where("id = ?", sess.ID).
			Update("from_number", fn).Error
		sess.FromNumber = fn
	}
	if err := pc.startTrxVerification(ctx, &sess, body.TrxID); err != nil {
		c.JSON(trxClaimHTTPStatus(err), gin.H{"error": err.Error()})
		return
	}
	// Public endpoint: never include merchant keys here.
	c.JSON(http.StatusOK, gin.H{"session": sess})
}

func (pc *PaymentController) StreamWS(c *gin.Context) {
	token := strings.TrimSpace(c.Param("token"))
	ctx := c.Request.Context()
	sessPtr, err := pc.findSessionByToken(ctx, token)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "payment session not found"})
		return
	}
	sess := *sessPtr
	pc.expireIfTimedOut(ctx, &sess, time.Now())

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
		"success_url":  sess.SuccessURL,
		"expires_at":   sess.ExpiresAt,
	})
}
