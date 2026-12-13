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
	Reference      string  `json:"reference"`
	Note           string  `json:"note"`
	RedirectURL    string  `json:"redirect_url"`
	SuccessURL     string  `json:"success_url"`
	TimeoutSeconds int     `json:"timeout_seconds"`
	Draft          bool    `json:"draft"`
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

	customRef := strings.TrimSpace(req.Reference)
	if customRef != "" {
		var existingCount int64
		if err := pc.DB.WithContext(ctx).Model(&models.PaymentSession{}).Where("reference = ?", customRef).Count(&existingCount).Error; err == nil && existingCount > 0 {
			c.JSON(http.StatusConflict, gin.H{"error": "reference number already exists, must be unique"})
			return
		}
	}

	redirectURL := strings.TrimSpace(req.RedirectURL)
	if redirectURL == "" {
		redirectURL = strings.TrimSpace(u.RedirectURL)
	}
	successURL := strings.TrimSpace(req.SuccessURL)
	if successURL == "" {
		successURL = strings.TrimSpace(u.SuccessURL)
	}

	ref := customRef
	if ref == "" {
		ref = txnView.Reference
	}

	token := models.NewPaymentToken()
	now := time.Now()
	expiresAt := resolvePaymentExpiry(req.TimeoutSeconds, now)
	sess := models.PaymentSession{
		Token:         token,
		MerchantID:    u.ID,
		MerchantName:  u.Name,
		TransactionID: txnView.ID,
		Reference:     ref,
		Amount:        req.Amount,
		Method:        method,
		MFSType:       mfsType,
		MFSNumber:     targetNumber,
		MFSAccountID:  mfsAccID,
		Note:          strings.TrimSpace(req.Note),
		RedirectURL:   redirectURL,
		SuccessURL:    successURL,
		Status:        "initiated",
		ClientIP:      middleware.ExtractClientIP(c),
		ExpiresAt:     &expiresAt,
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
		if err := pc.DB.WithContext(ctx).Model(&models.PaymentSession{}).Where("reference = ?", customRef).Count(&existingCount).Error; err == nil && existingCount > 0 {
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
		MFSNumber:     targetNumber,
		MFSAccountID:  mfsAccID,
		Note:          note,
		RedirectURL:   redirectURL,
		SuccessURL:    successURL,
		Status:        "initiated",
		ClientIP:      middleware.ExtractClientIP(c),
		ExpiresAt:     &expiresAt,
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

	c.JSON(http.StatusCreated, gin.H{
		"session":      sess,
		"payment_path": "/pay/" + token,
	})
}

func (pc *PaymentController) GetSession(c *gin.Context) {
	token := strings.TrimSpace(c.Param("token"))
	var sess models.PaymentSession
	ctx := c.Request.Context()
	if err := pc.DB.WithContext(ctx).Where("token = ?", token).First(&sess).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "payment session not found"})
		return
	}
	pc.expireIfTimedOut(ctx, &sess, time.Now())
	if sess.ExpiresAt == nil {
		exp := sess.EffectiveExpiresAt()
		if !exp.IsZero() {
			sess.ExpiresAt = &exp
		}
	}
	// Public endpoint (anyone with the checkout link): never include merchant keys here.
	c.JSON(http.StatusOK, gin.H{
		"session":     sess,
		"server_time": time.Now().UTC(),
	})
}

// ExpireSession marks an unfinished payment session as pending once its timer
// has elapsed (with a 2-second grace window for network/clock jitter).
func (pc *PaymentController) ExpireSession(c *gin.Context) {
	token := strings.TrimSpace(c.Param("token"))
	ctx := c.Request.Context()
	var sess models.PaymentSession
	if err := pc.DB.WithContext(ctx).Where("token = ?", token).First(&sess).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "payment session not found"})
		return
	}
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

func (pc *PaymentController) authenticateMerchantAPIKey(c *gin.Context) (*models.User, string, bool) {
	apiKey := strings.TrimSpace(c.GetHeader("X-API-Key"))
	if apiKey == "" {
		authHeader := strings.TrimSpace(c.GetHeader("Authorization"))
		if strings.HasPrefix(authHeader, "Bearer ") {
			apiKey = strings.TrimSpace(strings.TrimPrefix(authHeader, "Bearer "))
		}
	}
	if apiKey == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"ok": false, "error": "missing X-API-Key header"})
		return nil, "", false
	}

	ctx := c.Request.Context()
	// Only rows whose stored keys contain this exact string are loaded, instead of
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
		for _, k := range keys {
			if k.Value != apiKey {
				continue
			}
			// Server-to-server calls must use the secret key. Publishable and
			// authorized keys are not secrets and must never open the H2H API.
			if !models.IsSecretAPIKey(k.KeyType, k.Value) {
				c.JSON(http.StatusUnauthorized, gin.H{"ok": false, "error": "use your secret key (sk_...) for this API"})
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
			mode := strings.ToLower(strings.TrimSpace(k.Mode))
			if mode != "sandbox" && mode != "live" {
				mode = "live"
			}
			return user, mode, true
		}
	}

	c.JSON(http.StatusUnauthorized, gin.H{"ok": false, "error": "invalid API key"})
	return nil, "", false
}

func h2hPaymentPayload(s models.PaymentSession) gin.H {
	return gin.H{
		"token":         s.Token,
		"reference":     s.Reference,
		"amount":        s.Amount,
		"method":        s.Method,
		"mfs_type":      s.MFSType,
		"mfs_number":    s.MFSNumber,
		"status":        s.Status,
		"trx_id":        s.TrxID,
		"test_mode":     s.TestMode,
		"merchant_name": s.MerchantName,
		"note":          s.Note,
		"redirect_url":  s.RedirectURL,
		"success_url":   s.SuccessURL,
		"expires_at":    s.ExpiresAt,
		"payment_path":  "/pay/" + s.Token,
		"created_at":    s.CreatedAt,
		"updated_at":    s.UpdatedAt,
	}
}

// H2HListMethods returns currently online MFS channels and their active numbers for Host-to-Host merchants.
func (pc *PaymentController) H2HListMethods(c *gin.Context) {
	if _, _, ok := pc.authenticateMerchantAPIKey(c); !ok {
		return
	}
	channels, err := (&services.MFSService{DB: pc.DB}).ListOnlineMFSChannels(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "error": "failed to load online MFS methods"})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"ok":      true,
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
		if chErr != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "error": "failed to verify online MFS number"})
			return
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
		if !foundOnline {
			c.JSON(http.StatusUnprocessableEntity, gin.H{"ok": false, "error": "requested mfs_number is not currently online for " + method + " (" + mfsType + ")"})
			return
		}
		var mfsRow models.MFSAccount
		if err := pc.DB.WithContext(ctx).Where("number = ? AND provider = ? AND is_active = ?", requestedNum, method, true).First(&mfsRow).Error; err == nil {
			acc = &mfsRow
		}
	} else {
		var err error
		acc, err = (&services.MFSService{DB: pc.DB}).SelectOnlineMFSForChannel(ctx, method, mfsType, false)
		if err != nil {
			status, msg := services.HTTPStatusAndMessage(err)
			c.JSON(status, gin.H{"ok": false, "error": msg})
			return
		}
	}
	if acc == nil || strings.TrimSpace(acc.Number) == "" {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"ok": false, "error": "no online MFS SIM is currently ready for " + method})
		return
	}

	customRef := strings.TrimSpace(req.Reference)
	if customRef != "" {
		var existingCount int64
		if err := pc.DB.WithContext(ctx).Model(&models.PaymentSession{}).Where("reference = ?", customRef).Count(&existingCount).Error; err == nil && existingCount > 0 {
			c.JSON(http.StatusConflict, gin.H{"ok": false, "error": "reference number already exists, must be unique"})
			return
		}
	}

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

	redirectURL := strings.TrimSpace(req.RedirectURL)
	if redirectURL == "" {
		redirectURL = strings.TrimSpace(u.RedirectURL)
	}
	successURL := strings.TrimSpace(req.SuccessURL)
	if successURL == "" {
		successURL = strings.TrimSpace(u.SuccessURL)
	}
	ref := customRef
	if ref == "" {
		ref = txnView.Reference
	}

	token := models.NewPaymentToken()
	now := time.Now()
	expiresAt := resolvePaymentExpiry(req.TimeoutSeconds, now)
	sess := models.PaymentSession{
		Token:         token,
		MerchantID:    u.ID,
		MerchantName:  u.Name,
		TransactionID: txnView.ID,
		Reference:     ref,
		Amount:        req.Amount,
		Method:        method,
		MFSType:       mfsType,
		MFSNumber:     acc.Number,
		MFSAccountID:  &acc.ID,
		Note:          strings.TrimSpace(req.Note),
		RedirectURL:   redirectURL,
		SuccessURL:    successURL,
		Status:        "initiated",
		ClientIP:      middleware.ExtractClientIP(c),
		ExpiresAt:     &expiresAt,
		TestMode:      keyMode == "sandbox",
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if err := pc.DB.WithContext(ctx).Create(&sess).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "error": "failed to create payment session"})
		return
	}

	if pc.Hub != nil {
		pc.Hub.Broadcast("ledger", gin.H{"type": "txn_updated"})
	}
	services.DispatchMerchantWebhook(pc.DB, sess.MerchantID, "payment.initiated", h2hPaymentPayload(sess), sess.TestMode)

	c.JSON(http.StatusCreated, gin.H{
		"ok":      true,
		"payment": h2hPaymentPayload(sess),
	})
}

// H2HGetSession returns the current status and JSON details of a merchant's H2H payment session.
func (pc *PaymentController) H2HGetSession(c *gin.Context) {
	u, _, ok := pc.authenticateMerchantAPIKey(c)
	if !ok {
		return
	}
	token := strings.TrimSpace(c.Param("token"))
	var sess models.PaymentSession
	ctx := c.Request.Context()
	if err := pc.DB.WithContext(ctx).
		Where("(token = ? OR reference = ?) AND merchant_id = ?", token, token, u.ID).
		First(&sess).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"ok": false, "error": "payment session not found"})
		return
	}
	pc.expireIfTimedOut(ctx, &sess, time.Now())
	c.JSON(http.StatusOK, gin.H{"ok": true, "payment": h2hPaymentPayload(sess)})
}
// H2HSubmit submits the customer's TrxID for an H2H payment session and triggers verification.
func (pc *PaymentController) H2HSubmit(c *gin.Context) {
	u, _, ok := pc.authenticateMerchantAPIKey(c)
	if !ok {
		return
	}
	var body struct {
		Token     string `json:"token"`
		Reference string `json:"reference"`
		TrxID     string `json:"trx_id" binding:"required"`
	}
	if err := c.ShouldBindJSON(&body); err != nil || strings.TrimSpace(body.TrxID) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": "transaction ID (trx_id) is required"})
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
	var sess models.PaymentSession
	if err := pc.DB.WithContext(ctx).
		Where("(token = ? OR reference = ?) AND merchant_id = ?", lookup, lookup, u.ID).
		First(&sess).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"ok": false, "error": "payment session not found"})
		return
	}
	if err := pc.startTrxVerification(ctx, &sess, body.TrxID); err != nil {
		c.JSON(trxClaimHTTPStatus(err), gin.H{"ok": false, "error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "payment": h2hPaymentPayload(sess)})
}

// H2HCreateWithdrawal allows a merchant (via X-API-Key) to request an MFS payout/withdrawal.
// The request starts in "processing" status while auto-payout & history verification run.
func (pc *PaymentController) H2HCreateWithdrawal(c *gin.Context) {
	u, _, ok := pc.authenticateMerchantAPIKey(c)
	if !ok {
		return
	}
	var req struct {
		Amount    float64 `json:"amount" binding:"required,gt=0"`
		Method    string  `json:"method" binding:"required"`
		MFSType   string  `json:"mfs_type"`
		MFSNumber string  `json:"mfs_number" binding:"required"`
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
	if mfsType == "" {
		mfsType = models.MFSTypePersonal
	} else if mfsType != models.MFSTypePersonal && mfsType != models.MFSTypeAgent {
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": "mfs_type must be personal or agent"})
		return
	}

	svc := pc.Balance
	if svc == nil {
		svc = &services.BalanceService{DB: pc.DB, Hub: pc.Hub}
	}
	perms, _ := models.GetRolePermissions(c.Request.Context(), pc.DB, u.Role)
	updatedUser, txn, err := svc.RequestWithdrawal(c.Request.Context(), u, perms, services.MoveRequestInput{
		TargetID:  u.ID,
		Amount:    req.Amount,
		Method:    method,
		MFSType:   mfsType,
		MFSNumber: strings.TrimSpace(req.MFSNumber),
		Note:      strings.TrimSpace(req.Note),
	})
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"ok": false, "error": msg})
		return
	}
	if pc.Hub != nil {
		pc.Hub.Broadcast("ledger", gin.H{"type": "txn_updated"})
	}
	resp := gin.H{
		"ok":          true,
		"transaction": txn,
	}
	if updatedUser != nil {
		resp["balance"] = updatedUser.Balance
		resp["held"] = updatedUser.Held
	}
	c.JSON(http.StatusCreated, resp)
}

// H2HGetTransactionStatus returns live status & details of a merchant's withdrawal or deposit by reference.
func (pc *PaymentController) H2HGetTransactionStatus(c *gin.Context) {
	u, _, ok := pc.authenticateMerchantAPIKey(c)
	if !ok {
		return
	}
	ref := strings.TrimSpace(c.Param("reference"))
	if ref == "" {
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": "reference is required"})
		return
	}
	var bt models.BalanceTransaction
	if err := pc.DB.WithContext(c.Request.Context()).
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
	if err := pc.startTrxVerification(ctx, &sess, body.TrxID); err != nil {
		c.JSON(trxClaimHTTPStatus(err), gin.H{"error": err.Error()})
		return
	}
	// Public endpoint: never include merchant keys here.
	c.JSON(http.StatusOK, gin.H{"session": sess})
}

func (pc *PaymentController) StreamWS(c *gin.Context) {
	token := strings.TrimSpace(c.Param("token"))
	var sess models.PaymentSession
	ctx := c.Request.Context()
	if err := pc.DB.WithContext(ctx).Where("token = ?", token).First(&sess).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "payment session not found"})
		return
	}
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
