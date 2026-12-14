package controllers

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"backend/middleware"
	"backend/models"
	"backend/utils"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type DeveloperController struct {
	DB *gorm.DB
}

func (dc *DeveloperController) GetDeveloperConfig(c *gin.Context) {
	u := middleware.CurrentUser(c)
	if u == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	row, err := models.GetOrCreateDeveloperConfig(c.Request.Context(), dc.DB, u.ID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load developer config"})
		return
	}
	var keys, webhooks, logs []any
	var ips []string
	_ = json.Unmarshal([]byte(row.KeysJSON), &keys)
	_ = json.Unmarshal([]byte(row.WebhooksJSON), &webhooks)
	_ = json.Unmarshal([]byte(row.IPWhitelistJSON), &ips)
	_ = json.Unmarshal([]byte(row.LogsJSON), &logs)

	c.JSON(http.StatusOK, gin.H{
		"config": gin.H{
			"mode":        row.Mode,
			"keys":        keys,
			"webhooks":    webhooks,
			"ipWhitelist": ips,
			"logs":        logs,
		},
	})
}

func (dc *DeveloperController) SaveDeveloperConfig(c *gin.Context) {
	u := middleware.CurrentUser(c)
	if u == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	if kycBlocksPayments(u) {
		c.JSON(http.StatusForbidden, gin.H{"error": kycNotVerifiedMsg})
		return
	}
	var body struct {
		Mode        string   `json:"mode"`
		Keys        []any    `json:"keys"`
		Webhooks    []any    `json:"webhooks"`
		IPWhitelist []string `json:"ipWhitelist"`
		Logs        []any    `json:"logs"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid developer config"})
		return
	}
	if body.Mode == "" {
		body.Mode = "live"
	}
	if len(body.Logs) > 10 {
		body.Logs = body.Logs[:10]
	}
	kb, _ := json.Marshal(body.Keys)
	wb, _ := json.Marshal(body.Webhooks)
	ib, _ := json.Marshal(body.IPWhitelist)
	lb, _ := json.Marshal(body.Logs)

	row := models.DeveloperConfig{
		UserID:          u.ID,
		Mode:            body.Mode,
		KeysJSON:        string(kb),
		WebhooksJSON:    string(wb),
		IPWhitelistJSON: string(ib),
		LogsJSON:        string(lb),
		UpdatedAt:       time.Now(),
	}
	if err := dc.DB.WithContext(c.Request.Context()).Save(&row).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to save developer config"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"config": body})
}

// VerifyKey verifies an API key (and optionally a payment reference or token) for a merchant.
func (dc *DeveloperController) VerifyKey(c *gin.Context) {
	var req struct {
		APIKey    string `json:"api_key"`
		Reference string `json:"reference"`
		Token     string `json:"token"`
	}
	_ = c.ShouldBindJSON(&req)
	apiKey := strings.TrimSpace(req.APIKey)
	if apiKey == "" {
		apiKey = strings.TrimSpace(c.GetHeader("X-API-Key"))
	}
	if apiKey == "" {
		c.JSON(http.StatusBadRequest, gin.H{"valid": false, "error": "api_key is required"})
		return
	}

	var configs []models.DeveloperConfig
	if err := dc.DB.WithContext(c.Request.Context()).Where("strpos(keys_json, ?) > 0", apiKey).Find(&configs).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"valid": false, "error": "verification lookup failed"})
		return
	}

	type keyObj struct {
		ID      string `json:"id"`
		Label   string `json:"label"`
		KeyType string `json:"keyType"`
		Mode    string `json:"mode"`
		Value   string `json:"value"`
	}

	for _, cfg := range configs {
		var keys []keyObj
		if err := json.Unmarshal([]byte(cfg.KeysJSON), &keys); err != nil {
			continue
		}
		for _, k := range keys {
			if k.Value == apiKey {
				var owner models.User
				_ = dc.DB.WithContext(c.Request.Context()).Select("id, name, email, role, is_active").First(&owner, cfg.UserID).Error

				resp := gin.H{
					"valid":         true,
					"merchant_id":   cfg.UserID,
					"merchant_name": owner.Name,
					"key_label":     k.Label,
					"key_type":      k.KeyType,
					"mode":          k.Mode,
					"is_active":     owner.IsActive,
				}

				// Publishable / authorized keys are not secrets: confirm they are valid,
				// but only the secret key may read the authorized key or payment data.
				if !models.IsSecretAPIKey(k.KeyType, k.Value) {
					c.JSON(http.StatusOK, resp)
					return
				}
				resp["authorized_key"] = models.GetMerchantAuthorizedKey(c.Request.Context(), dc.DB, cfg.UserID, k.Mode)

				ref := strings.TrimSpace(req.Reference)
				tok := strings.TrimSpace(req.Token)
				if tok != "" {
					var sess models.PaymentSession
					if err := dc.DB.WithContext(c.Request.Context()).
						Where("token = ? AND merchant_id = ?", tok, cfg.UserID).
						First(&sess).Error; err == nil {
						resp["payment"] = sess
					} else {
						resp["payment_error"] = "Payment session not found for this merchant"
					}
				} else if ref != "" {
					var txn models.BalanceTransaction
					if err := dc.DB.WithContext(c.Request.Context()).
						Where("reference = ? AND user_id = ?", ref, cfg.UserID).
						First(&txn).Error; err == nil {
						resp["transaction"] = txn
					} else {
						resp["payment_error"] = "Transaction reference not found for this merchant"
					}
				}

				c.JSON(http.StatusOK, resp)
				return
			}
		}
	}

	c.JSON(http.StatusUnauthorized, gin.H{"valid": false, "error": "Invalid API key"})
}

func randomWebhookHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// TestWebhook sends a real signed HTTP POST test event to a merchant's webhook endpoint,
// records the response status/body/latency, and keeps the top last 10 delivery logs.
func (dc *DeveloperController) TestWebhook(c *gin.Context) {
	u := middleware.CurrentUser(c)
	if u == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	if kycBlocksPayments(u) {
		c.JSON(http.StatusForbidden, gin.H{"error": kycNotVerifiedMsg})
		return
	}

	var req struct {
		WebhookID string `json:"webhook_id"`
		URL       string `json:"url"`
		Secret    string `json:"secret"`
		Event     string `json:"event"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
		return
	}

	targetURL := strings.TrimSpace(req.URL)
	parsed, err := url.ParseRequestURI(targetURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "valid http:// or https:// webhook URL is required"})
		return
	}
	hostLower := strings.ToLower(parsed.Hostname())
	if strings.Contains(hostLower, "merchant-app.com") || hostLower == "example.com" || hostLower == "example.org" || hostLower == "yoursite.com" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "placeholder webhook URL cannot be tested; please save your real endpoint first"})
		return
	}

	event := strings.TrimSpace(req.Event)
	if event == "" {
		event = "deposit.completed"
	}

	ctx := c.Request.Context()
	row, err := models.GetOrCreateDeveloperConfig(ctx, dc.DB, u.ID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load developer config"})
		return
	}

	// Verify webhook is actually saved in this merchant's config and load its secret
	secret := strings.TrimSpace(req.Secret)
	var webhooks []map[string]any
	_ = json.Unmarshal([]byte(row.WebhooksJSON), &webhooks)
	foundSaved := false
	for _, w := range webhooks {
		wID, _ := w["id"].(string)
		wURL, _ := w["url"].(string)
		if (req.WebhookID != "" && wID == req.WebhookID && wURL == targetURL) || wURL == targetURL {
			foundSaved = true
			if secret == "" {
				secret, _ = w["secret"].(string)
			}
			break
		}
	}
	if !foundSaved {
		c.JSON(http.StatusBadRequest, gin.H{"error": "webhook endpoint is not saved; please add and save the endpoint before testing"})
		return
	}

	deliveryID := "dl_" + randomWebhookHex(6)
	eventID := "evt_" + randomWebhookHex(8)
	authorizedKey := models.GetMerchantAuthorizedKey(ctx, dc.DB, u.ID, row.Mode)

	payload := map[string]any{
		"id":             eventID,
		"event":          event,
		"test":           true,
		"mode":           row.Mode,
		"authorized_key": authorizedKey,
		"data": map[string]any{
			"reference":  fmt.Sprintf("TEST-%s", strings.ToUpper(randomWebhookHex(4))),
			"amount":     500,
			"currency":   "BDT",
			"method":     "bkash",
			"status":     "completed",
			"created_at": time.Now().UTC().Format(time.RFC3339),
		},
	}
	payloadBytes, _ := json.MarshalIndent(payload, "", "  ")

	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(payloadBytes)
	sig := "sha256=" + hex.EncodeToString(mac.Sum(nil))

	reqHeaders := map[string]string{
		"Content-Type":        "application/json",
		"User-Agent":          "NewGateway-Webhook/1.0",
		"X-Webhook-Event":     event,
		"X-Webhook-Delivery":  deliveryID,
		"X-Webhook-Signature": sig,
	}
	if strings.TrimSpace(secret) != "" {
		reqHeaders["X-Webhook-Secret"] = strings.TrimSpace(secret)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(payloadBytes))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	for k, v := range reqHeaders {
		httpReq.Header.Set(k, v)
	}

	// The URL is supplied by the merchant, so only public internet addresses
	// may be reached (no localhost, private LAN, Docker network or cloud metadata).
	client := utils.NewPublicOnlyHTTPClient(5 * time.Second)
	start := time.Now()
	resp, reqErr := client.Do(httpReq)
	latencyMs := time.Since(start).Milliseconds()

	statusCode := 0
	delivered := false
	responseBody := ""
	errMsg := ""
	respHeaders := map[string]string{}

	if reqErr != nil {
		errMsg = reqErr.Error()
	} else {
		defer resp.Body.Close()
		statusCode = resp.StatusCode
		delivered = statusCode >= 200 && statusCode < 300
		for k, vals := range resp.Header {
			if len(vals) > 0 {
				respHeaders[k] = strings.Join(vals, ", ")
			}
		}
		bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		responseBody = strings.TrimSpace(string(bodyBytes))
	}

	logEntry := map[string]any{
		"id":              deliveryID,
		"webhookId":       req.WebhookID,
		"event":           event,
		"url":             targetURL,
		"status":          statusCode,
		"delivered":       delivered,
		"latencyMs":       latencyMs,
		"requestHeaders":  reqHeaders,
		"requestBody":     string(payloadBytes),
		"responseHeaders": respHeaders,
		"responseBody":    responseBody,
		"error":           errMsg,
		"at":              time.Now().Format("15:04:05 · 02 Jan"),
	}

	var logs []any
	_ = json.Unmarshal([]byte(row.LogsJSON), &logs)
	logs = append([]any{logEntry}, logs...)
	if len(logs) > 10 {
		logs = logs[:10]
	}

	lb, _ := json.Marshal(logs)
	row.LogsJSON = string(lb)
	row.UpdatedAt = time.Now()
	if err := dc.DB.WithContext(ctx).Save(&row).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to save webhook log"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"log":  logEntry,
		"logs": logs,
	})
}

// ListSandboxTransactions returns sandbox payment sessions from the last 2 hours for Developer Options.
func (dc *DeveloperController) ListSandboxTransactions(c *gin.Context) {
	u := middleware.CurrentUser(c)
	if u == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}

	ctx := c.Request.Context()
	_, _ = models.PurgeExpiredSandboxSessions(ctx, dc.DB)

	cutoff := time.Now().Add(-models.SandboxRetention)
	q := dc.DB.WithContext(ctx).
		Where("created_at >= ?", cutoff).
		Order("created_at DESC").
		Limit(100)
	if u.Role != models.RoleAdmin {
		q = q.Where("merchant_id = ?", u.ID)
	}

	var rows []models.SandboxPaymentSession
	if err := q.Find(&rows).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load sandbox transactions"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"transactions":    rows,
		"retention_hours": 2,
	})
}

// ClearSandboxTransactions deletes all sandbox payment sessions for the current merchant (or all for admin).
func (dc *DeveloperController) ClearSandboxTransactions(c *gin.Context) {
	u := middleware.CurrentUser(c)
	if u == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}

	ctx := c.Request.Context()
	q := dc.DB.WithContext(ctx)
	if u.Role != models.RoleAdmin {
		q = q.Where("merchant_id = ?", u.ID)
	}
	if err := q.Delete(&models.SandboxPaymentSession{}).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to clear sandbox transactions"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}
