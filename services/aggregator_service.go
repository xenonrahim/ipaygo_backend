package services

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"backend/models"

	"gorm.io/gorm"
)

// FindPrimaryActiveAggregator returns the highest-priority active aggregator
// that has base URL and admin credentials configured.
func FindPrimaryActiveAggregator(ctx context.Context, db *gorm.DB) (*models.Aggregator, error) {
	var agg models.Aggregator
	err := db.WithContext(ctx).
		Where("active = ? AND base_url <> '' AND member_id <> '' AND api_secret <> '' AND api_key <> ''", true).
		Order("CASE WHEN priority = 'primary' THEN 0 WHEN priority = 'backup' THEN 1 ELSE 2 END, id DESC").
		First(&agg).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, err
	}
	if strings.TrimSpace(agg.ChannelsJSON) != "" {
		_ = json.Unmarshal([]byte(agg.ChannelsJSON), &agg.Channels)
	}
	return &agg, nil
}

// FindAggregatorForProvider returns the highest-priority active aggregator that
// supports the given MFS provider channel (e.g. "bkash", "nagad", "rocket").
// If provider is empty, it falls back to FindPrimaryActiveAggregator.
func FindAggregatorForProvider(ctx context.Context, db *gorm.DB, provider string) (*models.Aggregator, error) {
	want := strings.ToLower(strings.TrimSpace(provider))
	if want == "" {
		return FindPrimaryActiveAggregator(ctx, db)
	}
	var aggs []models.Aggregator
	err := db.WithContext(ctx).
		Where("active = ? AND base_url <> '' AND member_id <> '' AND api_secret <> '' AND api_key <> ''", true).
		Order("CASE WHEN priority = 'primary' THEN 0 WHEN priority = 'backup' THEN 1 ELSE 2 END, id DESC").
		Find(&aggs).Error
	if err != nil {
		return nil, err
	}
	for i := range aggs {
		if strings.TrimSpace(aggs[i].ChannelsJSON) != "" {
			_ = json.Unmarshal([]byte(aggs[i].ChannelsJSON), &aggs[i].Channels)
		}
		if len(aggs[i].Channels) == 0 {
			return &aggs[i], nil
		}
		for _, ch := range aggs[i].Channels {
			if strings.EqualFold(strings.TrimSpace(ch), want) {
				return &aggs[i], nil
			}
		}
	}
	return nil, nil
}

// ProvisionUpstreamAgent creates a matching member account on the active upstream
// aggregator panel via POST /api/gateway/create_user and stores the returned
// one-time credentials on the local agent user record.
func ProvisionUpstreamAgent(ctx context.Context, db *gorm.DB, user *models.User, rawPassword string) error {
	if db == nil || user == nil || user.Role != models.RoleAgent {
		return nil
	}

	agg, err := FindPrimaryActiveAggregator(ctx, db)
	if err != nil {
		log.Printf("[aggregator] lookup failed while provisioning agent %d: %v", user.ID, err)
		return WrapError(http.StatusInternalServerError, "failed to lookup active aggregator", err)
	}
	if agg == nil {
		msg := "no active upstream aggregator configured"
		saveUpstreamSyncError(ctx, db, user, msg)
		return NewError(http.StatusUnprocessableEntity, msg)
	}

	bodyBytes, _ := json.Marshal(map[string]any{
		"password":            rawPassword,
		"name":                user.Name,
		"service_fee_percent": 0,
		"service_fee_flat":    0,
	})
	redactedReq, _ := json.Marshal(map[string]any{
		"password":            "***",
		"name":                user.Name,
		"service_fee_percent": 0,
		"service_fee_flat":    0,
	})

	endpoint := strings.TrimRight(agg.BaseURL, "/") + "/api/gateway/create_user"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		msg := fmt.Sprintf("invalid aggregator URL: %v", err)
		saveUpstreamSyncError(ctx, db, user, msg)
		RecordUpstreamError(ctx, db, agg.Code, "create_user", http.MethodPost, endpoint, 0, msg, string(redactedReq), "")
		return NewError(http.StatusBadGateway, msg)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("member-id", agg.MemberID)
	req.Header.Set("access-key", agg.APISecret)
	req.Header.Set("public-key", agg.APIKey)

	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		log.Printf("[aggregator] create_user network error for agent=%d: %v", user.ID, err)
		msg := "upstream request failed: " + err.Error()
		saveUpstreamSyncError(ctx, db, user, msg)
		RecordUpstreamError(ctx, db, agg.Code, "create_user", http.MethodPost, endpoint, 0, msg, string(redactedReq), "")
		return NewError(http.StatusBadGateway, msg)
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	rawStr := string(raw)
	if len(rawStr) > 32768 {
		rawStr = rawStr[:32768] + "\n...[truncated]"
	}
	var parsed struct {
		Success   bool   `json:"success"`
		Error     string `json:"error"`
		MemberID  string `json:"member_id"`
		Username  string `json:"username"`
		AccessKey string `json:"access_key"`
		PublicKey string `json:"public_key"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		msg := fmt.Sprintf("upstream returned non-JSON (HTTP %d)", resp.StatusCode)
		log.Printf("[aggregator] create_user parse error for agent=%d: %s", user.ID, msg)
		saveUpstreamSyncError(ctx, db, user, msg, rawStr)
		RecordUpstreamLog(ctx, db, agg.Code, "create_user", http.MethodPost, endpoint, resp.StatusCode, msg, req.Header, string(redactedReq), rawStr)
		return NewError(http.StatusBadGateway, msg)
	}

	if resp.StatusCode != http.StatusOK || !parsed.Success {
		msg := strings.TrimSpace(parsed.Error)
		if msg == "" {
			msg = fmt.Sprintf("upstream rejected create_user (HTTP %d)", resp.StatusCode)
		}
		log.Printf("[aggregator] create_user failed for agent=%d: %s", user.ID, msg)
		saveUpstreamSyncError(ctx, db, user, msg, rawStr)
		RecordUpstreamLog(ctx, db, agg.Code, "create_user", http.MethodPost, endpoint, resp.StatusCode, msg, req.Header, string(redactedReq), rawStr)
		return NewError(http.StatusBadGateway, msg)
	}

	updates := map[string]any{
		"upstream_member_id":  parsed.MemberID,
		"upstream_username":   parsed.Username,
		"upstream_public_key": parsed.PublicKey,
		"upstream_access_key": parsed.AccessKey,
		"upstream_sync_error": "",
		"upstream_response":   rawStr,
	}
	if err := db.WithContext(ctx).Model(&models.User{}).Where("id = ?", user.ID).Updates(updates).Error; err != nil {
		log.Printf("[aggregator] failed to save upstream credentials for agent=%d: %v", user.ID, err)
		return WrapError(http.StatusInternalServerError, "failed to save upstream credentials", err)
	}

	user.UpstreamMemberID = parsed.MemberID
	user.UpstreamUsername = parsed.Username
	user.UpstreamPublicKey = parsed.PublicKey
	user.UpstreamAccessKey = parsed.AccessKey
	user.UpstreamSyncError = ""
	user.UpstreamResponse = rawStr
	RecordUpstreamLog(ctx, db, agg.Code, "create_user", http.MethodPost, endpoint, resp.StatusCode, "", req.Header, string(redactedReq), rawStr)
	return nil
}

func saveUpstreamSyncError(ctx context.Context, db *gorm.DB, user *models.User, msg string, rawResp ...string) {
	user.UpstreamSyncError = msg
	updates := map[string]any{"upstream_sync_error": msg}
	if len(rawResp) > 0 {
		user.UpstreamResponse = rawResp[0]
		updates["upstream_response"] = rawResp[0]
	}
	_ = db.WithContext(ctx).Model(&models.User{}).Where("id = ?", user.ID).Updates(updates).Error
}

var (
	outboundIPMu      sync.Mutex
	cachedOutboundIP  string
	cachedOutboundExp time.Time
)

func resolveOutboundIP() string {
	outboundIPMu.Lock()
	if cachedOutboundIP != "" && time.Now().Before(cachedOutboundExp) {
		ip := cachedOutboundIP
		outboundIPMu.Unlock()
		return ip
	}
	outboundIPMu.Unlock()

	client := &http.Client{Timeout: 1500 * time.Millisecond}
	resp, err := client.Get("https://api.ipify.org")
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64))
	ip := strings.TrimSpace(string(raw))
	if ip != "" {
		outboundIPMu.Lock()
		cachedOutboundIP = ip
		cachedOutboundExp = time.Now().Add(5 * time.Minute)
		outboundIPMu.Unlock()
	}
	return ip
}

// maskHeaderSecret partially masks sensitive header values while preserving prefix/suffix for debugging.
func maskHeaderSecret(v string) string {
	v = strings.TrimSpace(v)
	if len(v) <= 12 {
		if v == "" {
			return ""
		}
		return "***"
	}
	return v[:6] + "..." + v[len(v)-4:]
}

// formatUpstreamHeaders serializes outgoing HTTP headers as pretty JSON with access-key masked.
func formatUpstreamHeaders(h http.Header) string {
	if len(h) == 0 {
		return ""
	}
	keys := make([]string, 0, len(h))
	for k := range h {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		val := strings.Join(h.Values(k), ", ")
		if strings.EqualFold(k, "access-key") || strings.EqualFold(k, "authorization") {
			val = maskHeaderSecret(val)
		}
		out[strings.ToLower(k)] = val
	}
	b, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return ""
	}
	return string(b)
}

var (
	lastUpstreamLogPruneMu sync.Mutex
	lastUpstreamLogPruneAt time.Time
)

// PruneOldUpstreamLogs deletes upstream call logs older than 30 minutes.
// When force is false, it runs at most once per minute to avoid extra DB writes.
func PruneOldUpstreamLogs(ctx context.Context, db *gorm.DB, force bool) {
	if db == nil {
		return
	}
	if !force {
		lastUpstreamLogPruneMu.Lock()
		if time.Since(lastUpstreamLogPruneAt) < time.Minute {
			lastUpstreamLogPruneMu.Unlock()
			return
		}
		lastUpstreamLogPruneAt = time.Now()
		lastUpstreamLogPruneMu.Unlock()
	}
	cutoff := time.Now().Add(-30 * time.Minute)
	_ = db.WithContext(ctx).Where("created_at < ?", cutoff).Delete(&models.UpstreamErrorLog{}).Error
}

type UpstreamTrace struct {
	HTTPStatus   int    `json:"http_status"`
	Curl         string `json:"curl"`
	RequestBody  string `json:"request_body"`
	ResponseBody string `json:"response_body"`
}

type upstreamTraceCtxKey struct{}

// WithUpstreamTrace attaches an UpstreamTrace pointer to ctx so RecordUpstreamLog
// captures the HTTP status, cURL command, request body, and response body.
func WithUpstreamTrace(ctx context.Context, trace *UpstreamTrace) context.Context {
	return context.WithValue(ctx, upstreamTraceCtxKey{}, trace)
}

func buildUpstreamCurl(method, targetURL string, reqHeaders http.Header, body string) string {
	quote := func(v string) string {
		return "'" + strings.ReplaceAll(v, "'", `'\''`) + "'"
	}
	lines := []string{"curl -X " + method + " " + quote(targetURL)}
	if reqHeaders != nil {
		keys := make([]string, 0, len(reqHeaders))
		for k := range reqHeaders {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			val := reqHeaders.Get(k)
			if strings.EqualFold(k, "access-key") && len(val) > 10 {
				val = val[:6] + "..." + val[len(val)-4:]
			}
			lines = append(lines, "  -H "+quote(strings.ToLower(k)+": "+val))
		}
	}
	if body != "" {
		lines = append(lines, "  -d "+quote(body))
	}
	return strings.Join(lines, " \\\n")
}

// SaveTransactionUpstreamTrace persists the captured upstream cURL, request body,
// and response body onto a BalanceTransaction row.
func SaveTransactionUpstreamTrace(ctx context.Context, db *gorm.DB, txnID int64, trace *UpstreamTrace) {
	if db == nil || txnID <= 0 || trace == nil {
		return
	}
	if trace.Curl == "" && trace.RequestBody == "" && trace.ResponseBody == "" && trace.HTTPStatus == 0 {
		return
	}
	_ = db.WithContext(ctx).Model(&models.BalanceTransaction{}).
		Where("id = ?", txnID).
		Updates(map[string]any{
			"upstream_http_status":   trace.HTTPStatus,
			"upstream_curl":          trace.Curl,
			"upstream_request_body":  trace.RequestBody,
			"upstream_response_body": trace.ResponseBody,
		}).Error
}

// RecordUpstreamLog stores an upstream aggregator API call (request headers/body and response) for admin inspection.
func RecordUpstreamLog(ctx context.Context, db *gorm.DB, aggCode, action, method, url string, httpStatus int, errMsg string, reqHeaders http.Header, reqBody, respBody string) {
	const maxLen = 32768
	if len(respBody) > maxLen {
		respBody = respBody[:maxLen] + "\n...[truncated]"
	}
	if len(reqBody) > maxLen {
		reqBody = reqBody[:maxLen] + "\n...[truncated]"
	}
	if trace, ok := ctx.Value(upstreamTraceCtxKey{}).(*UpstreamTrace); ok && trace != nil {
		trace.HTTPStatus = httpStatus
		trace.Curl = buildUpstreamCurl(method, url, reqHeaders, reqBody)
		trace.RequestBody = reqBody
		trace.ResponseBody = respBody
	}
	if db == nil {
		return
	}
	PruneOldUpstreamLogs(ctx, db, false)
	row := models.UpstreamErrorLog{
		AggregatorCode: aggCode,
		Action:         action,
		Method:         method,
		URL:            url,
		HTTPStatus:     httpStatus,
		SourceIP:       resolveOutboundIP(),
		ErrorMessage:   errMsg,
		RequestHeaders: formatUpstreamHeaders(reqHeaders),
		RequestBody:    reqBody,
		ResponseBody:   respBody,
		CreatedAt:      time.Now(),
	}
	_ = db.WithContext(ctx).Create(&row).Error
}

// RecordUpstreamError stores a failed upstream aggregator call for admin inspection.
func RecordUpstreamError(ctx context.Context, db *gorm.DB, aggCode, action, method, url string, httpStatus int, errMsg, reqBody, respBody string) {
	RecordUpstreamLog(ctx, db, aggCode, action, method, url, httpStatus, errMsg, nil, reqBody, respBody)
}
