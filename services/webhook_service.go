package services

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"backend/models"
	"backend/utils"

	"gorm.io/gorm"
)

var webhookLogMu sync.Mutex

func randomWebhookServiceHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// DispatchMerchantWebhook sends a signed HTTP POST to every active merchant webhook
// subscribed to eventName and records the delivery in DeveloperConfig.LogsJSON.
func DispatchMerchantWebhook(db *gorm.DB, merchantID int64, eventName string, data map[string]any, testMode bool) {
	if db == nil || merchantID <= 0 || strings.TrimSpace(eventName) == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()

		var row models.DeveloperConfig
		if err := db.WithContext(ctx).Where("user_id = ?", merchantID).First(&row).Error; err != nil {
			return
		}

		type whEntry struct {
			ID     string   `json:"id"`
			URL    string   `json:"url"`
			Events []string `json:"events"`
			Secret string   `json:"secret"`
			Active bool     `json:"active"`
		}
		var webhooks []whEntry
		if err := json.Unmarshal([]byte(row.WebhooksJSON), &webhooks); err != nil || len(webhooks) == 0 {
			return
		}

		mode := "live"
		if testMode {
			mode = "sandbox"
		}
		authorizedKey := models.GetMerchantAuthorizedKey(ctx, db, merchantID, mode)

		// Merchant-supplied URLs: only public internet addresses may be reached,
		// never localhost, the private network, Docker services or cloud metadata.
		client := utils.NewPublicOnlyHTTPClient(6 * time.Second)

		var newLogs []any
		for _, w := range webhooks {
			if !w.Active || strings.TrimSpace(w.URL) == "" {
				continue
			}
			subscribed := false
			for _, ev := range w.Events {
				if strings.EqualFold(strings.TrimSpace(ev), eventName) || strings.TrimSpace(ev) == "*" {
					subscribed = true
					break
				}
			}
			if !subscribed {
				continue
			}

			deliveryID := "dl_" + randomWebhookServiceHex(6)
			eventID := "evt_" + randomWebhookServiceHex(8)
			payload := map[string]any{
				"id":             eventID,
				"event":          eventName,
				"test":           testMode,
				"mode":           mode,
				"authorized_key": authorizedKey,
				"delivered_at":   time.Now().UTC().Format(time.RFC3339),
				"data":           data,
			}
			payloadBytes, _ := json.MarshalIndent(payload, "", "  ")

			mac := hmac.New(sha256.New, []byte(w.Secret))
			mac.Write(payloadBytes)
			sig := "sha256=" + hex.EncodeToString(mac.Sum(nil))

			reqHeaders := map[string]string{
				"Content-Type":        "application/json",
				"User-Agent":          "NewGateway-Webhook/1.0",
				"X-Webhook-Event":     eventName,
				"X-Webhook-Delivery":  deliveryID,
				"X-Webhook-Signature": sig,
			}
			if strings.TrimSpace(w.Secret) != "" {
				reqHeaders["X-Webhook-Secret"] = strings.TrimSpace(w.Secret)
			}

			httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSpace(w.URL), bytes.NewReader(payloadBytes))
			if err != nil {
				continue
			}
			for k, v := range reqHeaders {
				httpReq.Header.Set(k, v)
			}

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
				statusCode = resp.StatusCode
				delivered = statusCode >= 200 && statusCode < 300
				for k, vals := range resp.Header {
					if len(vals) > 0 {
						respHeaders[k] = strings.Join(vals, ", ")
					}
				}
				bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
				responseBody = strings.TrimSpace(string(bodyBytes))
				_ = resp.Body.Close()
			}

			newLogs = append(newLogs, map[string]any{
				"id":              deliveryID,
				"webhookId":       w.ID,
				"event":           eventName,
				"url":             w.URL,
				"status":          statusCode,
				"delivered":       delivered,
				"latencyMs":       latencyMs,
				"requestHeaders":  reqHeaders,
				"requestBody":     string(payloadBytes),
				"responseHeaders": respHeaders,
				"responseBody":    responseBody,
				"error":           errMsg,
				"at":              time.Now().Format("15:04:05 · 02 Jan"),
			})
		}

		if len(newLogs) == 0 {
			return
		}

		webhookLogMu.Lock()
		defer webhookLogMu.Unlock()

		var fresh models.DeveloperConfig
		if err := db.WithContext(ctx).Where("user_id = ?", merchantID).First(&fresh).Error; err != nil {
			return
		}
		var logs []any
		_ = json.Unmarshal([]byte(fresh.LogsJSON), &logs)
		logs = append(newLogs, logs...)
		if len(logs) > 10 {
			logs = logs[:10]
		}
		lb, _ := json.Marshal(logs)
		_ = db.WithContext(ctx).Model(&models.DeveloperConfig{}).
			Where("user_id = ?", merchantID).
			Updates(map[string]any{
				"logs_json":  string(lb),
				"updated_at": time.Now(),
			}).Error
	}()
}

// HitSuccessURL sends a server-side HTTP POST notification to the session's
// success_url (when it is an absolute http/https URL) after a payment succeeds.
func HitSuccessURL(s models.PaymentSession) {
	target := strings.TrimSpace(s.SuccessURL)
	if target == "" {
		return
	}
	lower := strings.ToLower(target)
	if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		payload := map[string]any{
			"event":        "payment.completed",
			"token":        s.Token,
			"reference":    s.Reference,
			"amount":       s.Amount,
			"currency":     "BDT",
			"method":       s.Method,
			"mfs_type":     s.MFSType,
			"mfs_number":   s.MFSNumber,
			"trx_id":       s.TrxID,
			"status":       "completed",
			"test_mode":    s.TestMode,
			"completed_at": time.Now().UTC().Format(time.RFC3339),
		}
		bodyBytes, _ := json.Marshal(payload)

		req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(bodyBytes))
		if err != nil {
			log.Printf("payment %s: invalid success_url %q: %v", s.Token, target, err)
			return
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", "NewGateway-Callback/1.0")

		client := utils.NewPublicOnlyHTTPClient(8 * time.Second)
		resp, err := client.Do(req)
		if err != nil {
			log.Printf("payment %s: success_url hit failed (%s): %v", s.Token, target, err)
			return
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
		_ = resp.Body.Close()
	}()
}
