package controllers

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"backend/models"
	"backend/services"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type GatewayController struct {
	DB *gorm.DB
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
		services.RecordUpstreamError(c.Request.Context(), gc.DB, agg.Code, "test_call", method, targetURL, 0, "upstream request failed: "+err.Error(), string(req.Payload), "")
		c.JSON(http.StatusBadGateway, gin.H{
			"error":       "upstream request failed: " + err.Error(),
			"duration_ms": durationMs,
			"curl":        curlCmd,
		})
		return
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if resp.StatusCode >= 400 {
		services.RecordUpstreamError(c.Request.Context(), gc.DB, agg.Code, "test_call", method, targetURL, resp.StatusCode, "HTTP "+strconv.Itoa(resp.StatusCode), string(req.Payload), string(raw))
	}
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
	var logs []models.UpstreamErrorLog
	if err := gc.DB.WithContext(c.Request.Context()).Order("id DESC").Limit(100).Find(&logs).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load error logs"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"logs": logs})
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

