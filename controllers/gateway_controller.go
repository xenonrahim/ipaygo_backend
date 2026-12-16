package controllers

import (
	"log"
	"errors"
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"backend/middleware"
	"backend/models"
	"backend/services"
	"backend/utils"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type GatewayController struct {
	DB  *gorm.DB
	Hub *utils.WSHub
}

const defaultRoutingJSON = `{"autoForward":true,"routingMode":"primary_failover"}`

func (gc *GatewayController) GetGatewayState(c *gin.Context) {
	ctx := c.Request.Context()
	routingRaw, err := models.GetPlatformSetting(ctx, gc.DB, "gateway_routing", defaultRoutingJSON)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load routing"})
		return
	}
	var routing map[string]any
	_ = json.Unmarshal([]byte(routingRaw), &routing)

	var aggs []models.Aggregator
	if err := gc.DB.WithContext(ctx).Order("id DESC").Find(&aggs).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load aggregators"})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"routing":     routing,
		"aggregators": aggs,
	})
}

func (gc *GatewayController) SaveGatewayRouting(c *gin.Context) {
	var body map[string]any
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid routing payload"})
		return
	}
	b, _ := json.Marshal(body)
	if err := models.SetPlatformSetting(c.Request.Context(), gc.DB, "gateway_routing", string(b)); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to save routing"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"routing": body})
}

type aggregatorReq struct {
	Name          string   `json:"name" binding:"required"`
	Code          string   `json:"code" binding:"required"`
	BaseURL       string   `json:"base_url" binding:"required"`
	MemberID      string   `json:"member_id"`
	SimNumber     string   `json:"sim_number"`
	APIKey        string   `json:"api_key"`
	APISecret     string   `json:"api_secret"`
	WebhookSecret string   `json:"webhook_secret"`
	Channels      []string `json:"channels"`
	Priority      string   `json:"priority"`
	Active        *bool    `json:"active"`
}

func (gc *GatewayController) CreateAggregator(c *gin.Context) {
	var req aggregatorReq
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "name, code and base_url are required"})
		return
	}
	ctx := c.Request.Context()
	prio := req.Priority
	if prio == "" {
		prio = "backup"
	}
	if prio == "primary" {
		_ = gc.DB.WithContext(ctx).Model(&models.Aggregator{}).Where("priority = ?", "primary").Update("priority", "backup").Error
	}
	ch := req.Channels
	if len(ch) == 0 {
		ch = []string{"bkash", "nagad", "rocket"}
	}
	chJSON, _ := json.Marshal(ch)
	active := req.Active == nil || *req.Active

	agg := models.Aggregator{
		Name:          strings.TrimSpace(req.Name),
		Code:          models.NormalizeCode(req.Code),
		BaseURL:       strings.TrimRight(strings.TrimSpace(req.BaseURL), "/"),
		MemberID:      strings.TrimSpace(req.MemberID),
		SimNumber:     strings.TrimSpace(req.SimNumber),
		APIKey:        strings.TrimSpace(req.APIKey),
		APISecret:     strings.TrimSpace(req.APISecret),
		WebhookSecret: strings.TrimSpace(req.WebhookSecret),
		ChannelsJSON:  string(chJSON),
		Channels:      ch,
		Priority:      prio,
		Active:        active,
		UpdatedAt:     time.Now(),
	}
	if err := gc.DB.WithContext(ctx).Create(&agg).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to create aggregator"})
		return
	}
	c.JSON(http.StatusCreated, gin.H{"aggregator": agg})
}

func (gc *GatewayController) UpdateAggregator(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid id"})
		return
	}
	var existing models.Aggregator
	ctx := c.Request.Context()
	if err := gc.DB.WithContext(ctx).First(&existing, id).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "aggregator not found"})
		return
	}

	var body struct {
		Name          *string  `json:"name"`
		Code          *string  `json:"code"`
		BaseURL       *string  `json:"base_url"`
		MemberID      *string  `json:"member_id"`
		SimNumber     *string  `json:"sim_number"`
		APIKey        *string  `json:"api_key"`
		APISecret     *string  `json:"api_secret"`
		WebhookSecret *string  `json:"webhook_secret"`
		Channels      []string `json:"channels"`
		Priority      *string  `json:"priority"`
		Active        *bool    `json:"active"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid payload"})
		return
	}

	if body.Name != nil {
		existing.Name = strings.TrimSpace(*body.Name)
	}
	if body.Code != nil {
		existing.Code = models.NormalizeCode(*body.Code)
	}
	if body.BaseURL != nil {
		existing.BaseURL = strings.TrimRight(strings.TrimSpace(*body.BaseURL), "/")
	}
	if body.MemberID != nil {
		existing.MemberID = strings.TrimSpace(*body.MemberID)
	}
	if body.SimNumber != nil {
		existing.SimNumber = strings.TrimSpace(*body.SimNumber)
	}
	if body.APIKey != nil {
		existing.APIKey = strings.TrimSpace(*body.APIKey)
	}
	if body.APISecret != nil {
		existing.APISecret = strings.TrimSpace(*body.APISecret)
	}
	if body.WebhookSecret != nil {
		existing.WebhookSecret = strings.TrimSpace(*body.WebhookSecret)
	}
	if len(body.Channels) > 0 {
		chJSON, _ := json.Marshal(body.Channels)
		existing.ChannelsJSON = string(chJSON)
		existing.Channels = body.Channels
	}
	if body.Priority != nil {
		if *body.Priority == "primary" {
			_ = gc.DB.WithContext(ctx).Model(&models.Aggregator{}).Where("priority = ? AND id <> ?", "primary", id).Update("priority", "backup").Error
		}
		existing.Priority = *body.Priority
	}
	if body.Active != nil {
		existing.Active = *body.Active
	}
	existing.UpdatedAt = time.Now()

	if err := gc.DB.WithContext(ctx).Save(&existing).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to update aggregator"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"aggregator": existing})
}

func (gc *GatewayController) DeleteAggregator(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid id"})
		return
	}
	if err := gc.DB.WithContext(c.Request.Context()).Delete(&models.Aggregator{}, id).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to delete aggregator"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

type testAggregatorReq struct {
	Method  string            `json:"method"`
	Path    string            `json:"path" binding:"required"`
	Headers map[string]string `json:"headers"`
	Payload json.RawMessage   `json:"payload"`
}

// TestAggregator proxies an admin test call to the configured upstream aggregator.
func (gc *GatewayController) TestAggregator(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid aggregator id"})
		return
	}
	var agg models.Aggregator
	if err := gc.DB.WithContext(c.Request.Context()).First(&agg, id).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "aggregator not found"})
		return
	}

	var req testAggregatorReq
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "path is required"})
		return
	}

	method := strings.ToUpper(strings.TrimSpace(req.Method))
	if method == "" {
		method = http.MethodGet
	}
	switch method {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
	default:
		c.JSON(http.StatusBadRequest, gin.H{"error": "unsupported HTTP method"})
		return
	}

	path := strings.TrimSpace(req.Path)
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	targetURL := strings.TrimRight(agg.BaseURL, "/") + path

	var bodyReader io.Reader
	if len(req.Payload) > 0 && string(bytes.TrimSpace(req.Payload)) != "null" {
		bodyReader = bytes.NewReader(req.Payload)
	}

	upReq, err := http.NewRequestWithContext(c.Request.Context(), method, targetURL, bodyReader)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid upstream url: " + err.Error()})
		return
	}
	headerMap := map[string]string{
		"Accept": "application/json, text/html, */*",
	}
	upReq.Header.Set("Accept", "application/json, text/html, */*")
	if bodyReader != nil {
		upReq.Header.Set("Content-Type", "application/json")
		headerMap["Content-Type"] = "application/json"
	}
	if agg.MemberID != "" {
		upReq.Header.Set("member-id", agg.MemberID)
		headerMap["member-id"] = agg.MemberID
	}
	if agg.APISecret != "" {
		upReq.Header.Set("access-key", agg.APISecret)
		headerMap["access-key"] = agg.APISecret
	}
	if agg.APIKey != "" {
		upReq.Header.Set("public-key", agg.APIKey)
		headerMap["public-key"] = agg.APIKey
	}
	if agg.SimNumber != "" {
		upReq.Header.Set("sim-number", agg.SimNumber)
		headerMap["sim-number"] = agg.SimNumber
	}
	for k, v := range req.Headers {
		if strings.TrimSpace(k) != "" && strings.TrimSpace(v) != "" {
			key := strings.TrimSpace(k)
			val := strings.TrimSpace(v)
			upReq.Header.Set(key, val)
			headerMap[key] = val
		}
	}

	var bodyStr string
	if bodyReader != nil {
		bodyStr = string(bytes.TrimSpace(req.Payload))
	}
	curlCmd := buildCurlCommand(method, targetURL, headerMap, bodyStr)

	started := time.Now()
	client := &http.Client{Timeout: 20 * time.Second}
	resp, err := client.Do(upReq)
	durationMs := time.Since(started).Milliseconds()
	if err != nil {
		services.RecordUpstreamLog(c.Request.Context(), gc.DB, agg.Code, "test_call", method, targetURL, 0, "upstream request failed: "+err.Error(), upReq.Header, string(req.Payload), "")
		c.JSON(http.StatusBadGateway, gin.H{
			"error":       "upstream request failed: " + err.Error(),
			"duration_ms": durationMs,
			"curl":        curlCmd,
		})
		return
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	errMsg := ""
	if resp.StatusCode >= 400 {
		errMsg = "HTTP " + strconv.Itoa(resp.StatusCode)
	}
	services.RecordUpstreamLog(c.Request.Context(), gc.DB, agg.Code, "test_call", method, targetURL, resp.StatusCode, errMsg, upReq.Header, string(req.Payload), string(raw))
	var parsed any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		parsed = string(raw)
	}

	c.JSON(http.StatusOK, gin.H{
		"ok":           resp.StatusCode >= 200 && resp.StatusCode < 300,
		"http_status":  resp.StatusCode,
		"content_type": resp.Header.Get("Content-Type"),
		"method":       method,
		"url":          targetURL,
		"duration_ms":  durationMs,
		"curl":         curlCmd,
		"response":     parsed,
	})
}

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func buildCurlCommand(method, targetURL string, headers map[string]string, body string) string {
	lines := []string{"curl -X " + method + " " + shellSingleQuote(targetURL)}
	keys := make([]string, 0, len(headers))
	for k := range headers {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		lines = append(lines, "  -H "+shellSingleQuote(k+": "+headers[k]))
	}
	if body != "" {
		lines = append(lines, "  -d "+shellSingleQuote(body))
	}
	return strings.Join(lines, " \\\n")
}

func (gc *GatewayController) ListUpstreamErrorLogs(c *gin.Context) {
	ctx := c.Request.Context()
	services.PruneOldUpstreamLogs(ctx, gc.DB, true)

	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	if page < 1 {
		page = 1
	}
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "20"))
	if limit <= 0 {
		limit = 20
	} else if limit > 100 {
		limit = 100
	}

	var total int64
	if err := gc.DB.WithContext(ctx).Model(&models.UpstreamErrorLog{}).Count(&total).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to count error logs"})
		return
	}

	var logs []models.UpstreamErrorLog
	if err := gc.DB.WithContext(ctx).Order("id DESC").Offset((page - 1) * limit).Limit(limit).Find(&logs).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load error logs"})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"logs":  logs,
		"total": total,
		"page":  page,
		"limit": limit,
	})
}

func (gc *GatewayController) DeleteUpstreamErrorLog(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid log id"})
		return
	}
	if err := gc.DB.WithContext(c.Request.Context()).Delete(&models.UpstreamErrorLog{}, id).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to delete error log"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func (gc *GatewayController) ClearUpstreamErrorLogs(c *gin.Context) {
	if err := gc.DB.WithContext(c.Request.Context()).Where("1 = 1").Delete(&models.UpstreamErrorLog{}).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to clear error logs"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

type configureWebhookReq struct {
	WebhookURL    string   `json:"webhook_url"`
	WebhookEvents []string `json:"webhook_events"`
}

// ConfigureAggregatorWebhook pushes webhook_url + webhook_events to the upstream aggregator
// via POST /api/user/webhook and saves the settings on the aggregator record.
func (gc *GatewayController) ConfigureAggregatorWebhook(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid aggregator id"})
		return
	}
	var agg models.Aggregator
	if err := gc.DB.WithContext(c.Request.Context()).First(&agg, id).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "aggregator not found"})
		return
	}

	var req configureWebhookReq
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid webhook payload"})
		return
	}

	webhookURL := strings.TrimSpace(req.WebhookURL)
	events := make([]string, 0, len(req.WebhookEvents))
	for _, ev := range req.WebhookEvents {
		ev = strings.TrimSpace(ev)
		if ev != "" {
			events = append(events, ev)
		}
	}
	if len(events) == 0 {
		events = []string{"txn_success"}
	}

	bodyBytes, _ := json.Marshal(map[string]any{
		"webhook_url":    webhookURL,
		"webhook_events": events,
	})
	endpoint := strings.TrimRight(agg.BaseURL, "/") + "/api/user/webhook"
	upReq, err := http.NewRequestWithContext(c.Request.Context(), http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid aggregator url: " + err.Error()})
		return
	}
	upReq.Header.Set("Content-Type", "application/json")
	upReq.Header.Set("Accept", "application/json")
	if agg.MemberID != "" {
		upReq.Header.Set("member-id", agg.MemberID)
	}
	if agg.APISecret != "" {
		upReq.Header.Set("access-key", agg.APISecret)
	}
	if agg.APIKey != "" {
		upReq.Header.Set("public-key", agg.APIKey)
	}

	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(upReq)
	if err != nil {
		services.RecordUpstreamLog(c.Request.Context(), gc.DB, agg.Code, "configure_webhook", http.MethodPost, endpoint, 0, err.Error(), upReq.Header, string(bodyBytes), "")
		c.JSON(http.StatusBadGateway, gin.H{"error": "upstream request failed: " + err.Error()})
		return
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var parsed any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		parsed = string(raw)
	}
	if resp.StatusCode >= 400 {
		services.RecordUpstreamLog(c.Request.Context(), gc.DB, agg.Code, "configure_webhook", http.MethodPost, endpoint, resp.StatusCode, fmt.Sprintf("HTTP %d", resp.StatusCode), upReq.Header, string(bodyBytes), string(raw))
		c.JSON(http.StatusBadGateway, gin.H{
			"error":       fmt.Sprintf("upstream rejected webhook configuration (HTTP %d)", resp.StatusCode),
			"http_status": resp.StatusCode,
			"response":    parsed,
		})
		return
	}
	services.RecordUpstreamLog(c.Request.Context(), gc.DB, agg.Code, "configure_webhook", http.MethodPost, endpoint, resp.StatusCode, "", upReq.Header, string(bodyBytes), string(raw))

	eventsJSON, _ := json.Marshal(events)
	agg.WebhookURL = webhookURL
	agg.WebhookEventsJSON = string(eventsJSON)
	agg.WebhookEvents = events
	agg.UpdatedAt = time.Now()
	if err := gc.DB.WithContext(c.Request.Context()).Save(&agg).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "configured upstream, but failed to save locally"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"ok":         true,
		"aggregator": agg,
		"response":   parsed,
	})
}

func verifyHMACSHA256Signature(secret string, rawBody []byte, sigHeader string) bool {
	if secret == "" || sigHeader == "" {
		return false
	}
	sigHex := strings.TrimPrefix(strings.TrimSpace(sigHeader), "sha256=")
	got, err := hex.DecodeString(sigHex)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(rawBody)
	expected := mac.Sum(nil)
	return hmac.Equal(got, expected)
}

// ReceiveAggregatorWebhook handles incoming event-driven callbacks from upstream aggregators.
func (gc *GatewayController) ReceiveAggregatorWebhook(c *gin.Context) {
	rawBody, err := io.ReadAll(io.LimitReader(c.Request.Body, 2<<20))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "failed to read body"})
		return
	}

	code := models.NormalizeCode(c.Param("code"))
	sigHeader := c.GetHeader("X-Signature")

	var aggs []models.Aggregator
	if code != "" {
		_ = gc.DB.WithContext(c.Request.Context()).Where("LOWER(code) = ?", code).Find(&aggs).Error
	} else {
		_ = gc.DB.WithContext(c.Request.Context()).Where("active = ?", true).Find(&aggs).Error
	}

	sigValid := false
	matchedCode := code
	for _, a := range aggs {
		if verifyHMACSHA256Signature(a.APISecret, rawBody, sigHeader) {
			sigValid = true
			if matchedCode == "" {
				matchedCode = a.Code
			}
			break
		}
	}
	if matchedCode == "" && len(aggs) > 0 {
		matchedCode = aggs[0].Code
	}

	var payload struct {
		Event     string  `json:"event"`
		Status    string  `json:"status"`
		TrxID     string  `json:"trxid"`
		Reference string  `json:"reference"`
		OrderID   string  `json:"order_id"`
		MSISDN    string  `json:"msisdn"`
		SimNumber string  `json:"sim_number"`
		Amount    float64 `json:"amount"`
	}
	_ = json.Unmarshal(rawBody, &payload)
	msisdn := strings.TrimSpace(payload.MSISDN)
	if msisdn == "" {
		msisdn = strings.TrimSpace(payload.SimNumber)
	}
	orderRef := strings.TrimSpace(payload.OrderID)
	if orderRef == "" {
		orderRef = strings.TrimSpace(payload.Reference)
	}

	ctx := c.Request.Context()
	logEntry := models.UpstreamWebhookLog{
		AggregatorCode: matchedCode,
		Event:          strings.TrimSpace(payload.Event),
		SignatureValid: sigValid,
		TrxID:          strings.TrimSpace(payload.TrxID),
		OrderID:        orderRef,
		MSISDN:         msisdn,
		Amount:         payload.Amount,
		SourceIP:       middleware.ExtractClientIP(c),
		Payload:        string(rawBody),
		CreatedAt:      time.Now(),
	}
	_ = gc.DB.WithContext(ctx).Create(&logEntry).Error

	// Complete matching PaymentSession when aggregator reports success/approval,
	// broadcast live completion over WebSocket to the gateway page, and dispatch merchant webhook.
	evLower := strings.ToLower(strings.TrimSpace(payload.Event))
	stLower := strings.ToLower(strings.TrimSpace(payload.Status))
	isFailure := strings.Contains(evLower, "fail") || strings.Contains(evLower, "reject") ||
		stLower == "failed" || stLower == "rejected"
	isSuccess := !isFailure && (strings.Contains(evLower, "success") ||
		strings.Contains(evLower, "complet") ||
		strings.Contains(evLower, "approv") ||
		strings.Contains(evLower, "deposit") ||
		strings.Contains(evLower, "cash_in") ||
		strings.Contains(evLower, "payment") ||
		stLower == "completed" || stLower == "success" || stLower == "approved")

	// Only a correctly signed callback from a configured aggregator may complete a
	// payment; otherwise anyone could POST a fake "success" and credit a merchant.
	if sigValid && isSuccess {
		if logEntry.TrxID != "" && payload.Amount > 0 {
			now := time.Now()
			normMSISDN := models.NormalizeMFSNumber(msisdn)
			var mfsAccID int64
			if normMSISDN != "" {
				var acc models.MFSAccount
				if err := gc.DB.WithContext(ctx).Select("id").Where("number = ?", normMSISDN).First(&acc).Error; err == nil {
					mfsAccID = acc.ID
				}
			}
			cacheEntry := models.UpstreamHistoryEntry{
				MFSAccountID:      mfsAccID,
				AggregatorCode:    matchedCode,
				MSISDN:            normMSISDN,
				TxnID:             strings.ToUpper(strings.TrimSpace(logEntry.TrxID)),
				Direction:         "in",
				TxnType:           strings.TrimSpace(payload.Event),
				Amount:            payload.Amount,
				Source:            "webhook",
				UpstreamCreatedAt: now.Unix(),
				CreatedAt:         now,
				UpdatedAt:         now,
			}
			_ = gc.DB.WithContext(ctx).Clauses(clause.OnConflict{
				Columns:   []clause.Column{{Name: "txn_id"}},
				DoUpdates: clause.AssignmentColumns([]string{"aggregator_code", "msisdn", "amount", "source", "updated_at"}),
			}).Create(&cacheEntry).Error
		}
		var sess models.PaymentSession
		matched := false
		q := gc.DB.WithContext(ctx).Where("status IN ?", []string{"initiated", "verifying"})
		if orderRef != "" {
			if err := q.Where("reference = ? OR token = ?", orderRef, orderRef).First(&sess).Error; err == nil {
				matched = true
			}
		}
		if !matched && logEntry.TrxID != "" {
			if err := gc.DB.WithContext(ctx).
				Where("status IN ? AND trx_id = ?", []string{"initiated", "verifying"}, logEntry.TrxID).
				First(&sess).Error; err == nil {
				matched = true
			}
		}
		if !matched && msisdn != "" && payload.Amount > 0 {
			if err := gc.DB.WithContext(ctx).
				Where("status IN ? AND mfs_number = ? AND amount = ?", []string{"initiated", "verifying"}, msisdn, payload.Amount).
				Order("id DESC").
				First(&sess).Error; err == nil {
				matched = true
			}
		}

		trxID := logEntry.TrxID
		if trxID == "" {
			trxID = sess.TrxID
		}
		if matched {
			if sess.TransactionID > 0 {
				note := "Aggregator webhook verified"
				if trxID != "" {
					note += " · TrxID: " + trxID
				}
				if _, _, err := models.ApproveTransaction(ctx, gc.DB, sess.TransactionID, sess.MerchantID, note); err != nil {
					// Only treat it as completed if the ledger row really is completed
					// (e.g. an admin approved it already); never on a failed approval.
					var bt models.BalanceTransaction
					if !errors.Is(err, models.ErrNotPending) ||
						gc.DB.WithContext(ctx).Select("id, status").First(&bt, sess.TransactionID).Error != nil ||
						bt.Status != models.StatusCompleted {
						log.Printf("aggregator webhook: could not settle txn %d for session %s: %v", sess.TransactionID, sess.Token, err)
						matched = false
					}
				}
			}
		}

		if matched {
			_ = gc.DB.WithContext(ctx).Model(&models.PaymentSession{}).
				Where("id = ?", sess.ID).
				Updates(map[string]any{
					"status":     "completed",
					"trx_id":     trxID,
					"updated_at": time.Now(),
				}).Error

			if gc.Hub != nil {
				gc.Hub.Broadcast(sess.Token, gin.H{
					"type":         "status",
					"status":       "completed",
					"trx_id":       trxID,
					"reference":    sess.Reference,
					"redirect_url": sess.RedirectURL,
					"success_url":  sess.SuccessURL,
				})
				gc.Hub.Broadcast("ledger", gin.H{"type": "txn_updated"})
			}

			sess.TrxID = trxID
			sess.Status = "completed"
			services.HitSuccessURL(sess)

			services.DispatchMerchantWebhook(gc.DB, sess.MerchantID, "deposit.completed", map[string]any{
				"token":      sess.Token,
				"reference":  sess.Reference,
				"amount":     sess.Amount,
				"currency":   "BDT",
				"method":     sess.Method,
				"mfs_type":   sess.MFSType,
				"mfs_number": sess.MFSNumber,
				"trx_id":     trxID,
				"status":     "completed",
			}, sess.TestMode)
		}
	}

	// Logged either way for debugging, but an unsigned/forged callback is refused
	// so nothing downstream can ever treat it as a genuine upstream event.
	if !sigValid {
		c.JSON(http.StatusUnauthorized, gin.H{"ok": false, "error": "invalid signature"})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"ok":              true,
		"event":           logEntry.Event,
		"signature_valid": sigValid,
	})
}

func (gc *GatewayController) ListUpstreamWebhookLogs(c *gin.Context) {
	var logs []models.UpstreamWebhookLog
	if err := gc.DB.WithContext(c.Request.Context()).Order("id DESC").Limit(100).Find(&logs).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load webhook logs"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"logs": logs})
}

func (gc *GatewayController) ClearUpstreamWebhookLogs(c *gin.Context) {
	if err := gc.DB.WithContext(c.Request.Context()).Where("1 = 1").Delete(&models.UpstreamWebhookLog{}).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to clear webhook logs"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// ListUpstreamHistoryEntries returns cached aggregator panel history entries stored by txn_id.
func (gc *GatewayController) ListUpstreamHistoryEntries(c *gin.Context) {
	ctx := c.Request.Context()
	search := strings.TrimSpace(c.Query("search"))
	operator := strings.ToLower(strings.TrimSpace(c.Query("operator")))
	direction := strings.ToLower(strings.TrimSpace(c.Query("direction")))
	mfsIDStr := strings.TrimSpace(c.Query("mfs_account_id"))

	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	if page < 1 {
		page = 1
	}
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "50"))
	if limit <= 0 {
		limit = 50
	} else if limit > 200 {
		limit = 200
	}

	q := gc.DB.WithContext(ctx).Model(&models.UpstreamHistoryEntry{})
	if search != "" {
		like := "%" + search + "%"
		q = q.Where("txn_id ILIKE ? OR msisdn ILIKE ? OR counterparty ILIKE ? OR operator ILIKE ?", like, like, like, like)
	}
	if operator != "" {
		q = q.Where("LOWER(operator) = ?", operator)
	}
	if direction == "in" {
		q = q.Where("LOWER(direction) NOT IN ?", []string{"out", "outgoing", "debit", "dr", "sent", "send"})
	} else if direction == "out" {
		q = q.Where("LOWER(direction) IN ?", []string{"out", "outgoing", "debit", "dr", "sent", "send"})
	}
	if mfsIDStr != "" {
		if mfsID, err := strconv.ParseInt(mfsIDStr, 10, 64); err == nil && mfsID > 0 {
			q = q.Where("mfs_account_id = ?", mfsID)
		}
	}

	var total int64
	if err := q.Count(&total).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to count panel history"})
		return
	}

	var entries []models.UpstreamHistoryEntry
	if err := q.Order("upstream_created_at DESC, id DESC").
		Offset((page - 1) * limit).
		Limit(limit).
		Find(&entries).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load panel history"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"entries": entries,
		"total":   total,
		"page":    page,
		"limit":   limit,
	})
}

// SyncUpstreamHistoryEntries fetches fresh history from the upstream aggregator panel
// for one MFS account (or all active accounts) and saves them into upstream_history_entries.
func (gc *GatewayController) SyncUpstreamHistoryEntries(c *gin.Context) {
	var req struct {
		MFSAccountID int64  `json:"mfs_account_id"`
		Provider     string `json:"provider"`
		TrxID        string `json:"trxid"`
		Limit        int    `json:"limit"`
	}
	_ = c.ShouldBindJSON(&req)
	if req.Limit <= 0 || req.Limit > 200 {
		req.Limit = 50
	}

	ctx := c.Request.Context()
	mfsSvc := &services.MFSService{DB: gc.DB}
	trxID := strings.TrimSpace(req.TrxID)

	if trxID != "" {
		var localCount int64
		q := gc.DB.WithContext(ctx).Model(&models.UpstreamHistoryEntry{}).Where("UPPER(txn_id) = UPPER(?)", trxID)
		if req.MFSAccountID > 0 {
			q = q.Where("mfs_account_id = ?", req.MFSAccountID)
		}
		if cErr := q.Count(&localCount).Error; cErr == nil && localCount > 0 {
			c.JSON(http.StatusOK, gin.H{"ok": true, "synced_count": localCount, "accounts_synced": 0, "cached": true})
			return
		}
	}

	syncAccount := func(accID int64) (*services.MFSHistoryResult, error) {
		limit := req.Limit
		if limit <= 0 {
			limit = 50
		}
		return mfsSvc.GetHistoryByID(ctx, accID, limit, "")
	}

	if req.MFSAccountID > 0 {
		res, err := syncAccount(req.MFSAccountID)
		if err != nil {
			if trxID != "" {
				var localCount int64
				if cErr := gc.DB.WithContext(ctx).Model(&models.UpstreamHistoryEntry{}).
					Where("UPPER(txn_id) = UPPER(?)", trxID).Count(&localCount).Error; cErr == nil && localCount > 0 {
					c.JSON(http.StatusOK, gin.H{"ok": true, "synced_count": localCount, "accounts_synced": 0, "cached": true})
					return
				}
			}
			status, msg := services.HTTPStatusAndMessage(err)
			c.JSON(status, gin.H{"error": msg})
			return
		}
		count := 0
		if res != nil {
			count = len(res.History)
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "synced_count": count, "accounts_synced": 1})
		return
	}

	var accounts []models.MFSAccount
	accQ := gc.DB.WithContext(ctx).
		Where("status = ? AND is_active = ?", "approved", true)
	if prov := strings.ToLower(strings.TrimSpace(req.Provider)); prov != "" {
		accQ = accQ.Where("LOWER(provider) = ?", prov)
	}
	if err := accQ.
		Order("id ASC").
		Limit(20).
		Find(&accounts).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load MFS accounts"})
		return
	}
	if len(accounts) == 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": "no active approved SIMs found"})
		return
	}

	syncedCount := 0
	accountsSynced := 0
	var lastErr error
	for _, acc := range accounts {
		res, err := syncAccount(acc.ID)
		if err != nil {
			lastErr = err
			continue
		}
		accountsSynced++
		if res != nil {
			syncedCount += len(res.History)
		}
	}
	if accountsSynced == 0 && lastErr != nil {
		// If the TrxID is already in our local cache, return success so search can show it.
		if trxID != "" {
			var localCount int64
			if err := gc.DB.WithContext(ctx).Model(&models.UpstreamHistoryEntry{}).
				Where("UPPER(txn_id) = UPPER(?)", trxID).Count(&localCount).Error; err == nil && localCount > 0 {
				c.JSON(http.StatusOK, gin.H{"ok": true, "synced_count": localCount, "accounts_synced": 0, "cached": true})
				return
			}
		}
		status, msg := services.HTTPStatusAndMessage(lastErr)
		c.JSON(status, gin.H{"error": msg})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"ok":              true,
		"synced_count":    syncedCount,
		"accounts_synced": accountsSynced,
	})
}

