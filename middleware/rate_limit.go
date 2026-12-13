package middleware

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"backend/models"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ExtractClientIP resolves the caller's IP address, respecting reverse-proxy headers.
func ExtractClientIP(c *gin.Context) string {
	if xff := strings.TrimSpace(c.GetHeader("X-Forwarded-For")); xff != "" {
		if parts := strings.Split(xff, ","); len(parts) > 0 {
			if ip := strings.TrimSpace(parts[0]); ip != "" {
				return ip
			}
		}
	}
	if xri := strings.TrimSpace(c.GetHeader("X-Real-IP")); xri != "" {
		return xri
	}
	return strings.TrimSpace(c.ClientIP())
}

type rateLimitCfg struct {
	Enabled      bool   `json:"enabled"`
	GlobalRpm    string `json:"globalRpm"`
	WindowSec    string `json:"windowSec"`
	BurstLimit   string `json:"burstLimit"`
	AuthLimit    string `json:"authLimit"`
	PaymentLimit string `json:"paymentLimit"`
	ReadLimit    string `json:"readLimit"`
	Action       string `json:"action"`
	CooldownSec  string `json:"cooldownSec"`
	SendHeaders  bool   `json:"sendHeaders"`
}

type rlBucket struct {
	count   int
	resetAt time.Time
}

type rateLimiterState struct {
	mu      sync.Mutex
	buckets map[string]*rlBucket
	cfgAt   time.Time
	cfg     rateLimitCfg
}

var globalRL = &rateLimiterState{
	buckets: make(map[string]*rlBucket),
}

func parsePositiveInt(s string, fallback int) int {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || n <= 0 {
		return fallback
	}
	return n
}

func (s *rateLimiterState) getConfig(c *gin.Context, db *gorm.DB) rateLimitCfg {
	s.mu.Lock()
	if time.Since(s.cfgAt) < 5*time.Second && s.cfgAt != (time.Time{}) {
		cfg := s.cfg
		s.mu.Unlock()
		return cfg
	}
	s.mu.Unlock()

	cfg := rateLimitCfg{
		Enabled:      true,
		GlobalRpm:    "120",
		WindowSec:    "60",
		BurstLimit:   "20",
		AuthLimit:    "10",
		PaymentLimit: "60",
		ReadLimit:    "180",
		Action:       "http_429",
		CooldownSec:  "300",
		SendHeaders:  true,
	}
	raw, err := models.GetPlatformSetting(c.Request.Context(), db, "rate_limits", "")
	if err == nil && raw != "" {
		_ = json.Unmarshal([]byte(raw), &cfg)
	}

	s.mu.Lock()
	s.cfg = cfg
	s.cfgAt = time.Now()
	s.mu.Unlock()
	return cfg
}

// InvalidateRateLimitCache forces the next request to reload rate_limits from DB.
func InvalidateRateLimitCache() {
	globalRL.mu.Lock()
	globalRL.cfgAt = time.Time{}
	globalRL.mu.Unlock()
}

// RateLimitAndIPBlock enforces blocked IPs and per-IP rate limits, auto-blocking IPs on violation.
func RateLimitAndIPBlock(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		path := c.Request.URL.Path
		if strings.HasPrefix(path, "/api/system/") || strings.HasPrefix(path, "/api/ws/") {
			c.Next()
			return
		}

		ip := ExtractClientIP(c)
		if ip == "" {
			c.Next()
			return
		}

		now := time.Now()
		var blocked models.BlockedIP
		if err := db.WithContext(c.Request.Context()).Where("ip = ?", ip).First(&blocked).Error; err == nil {
			if blocked.ExpiresAt == nil || blocked.ExpiresAt.After(now) {
				_ = db.WithContext(c.Request.Context()).Model(&blocked).UpdateColumn("hits", gorm.Expr("hits + 1")).Error
				c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
					"error": "Your IP is blocked due to rate limit violations.",
					"ip":    ip,
				})
				return
			}
			// Expired block — clean up so the IP can proceed.
			_ = db.WithContext(c.Request.Context()).Delete(&blocked).Error
		}

		cfg := globalRL.getConfig(c, db)
		if !cfg.Enabled {
			c.Next()
			return
		}

		windowSec := parsePositiveInt(cfg.WindowSec, 60)
		bucketName := "global"
		limit := parsePositiveInt(cfg.GlobalRpm, 120) + parsePositiveInt(cfg.BurstLimit, 20)

		switch path {
		case "/api/auth/login", "/api/auth/register", "/api/auth/forgot-password", "/api/auth/reset-password":
			bucketName = "auth"
			limit = parsePositiveInt(cfg.AuthLimit, 10)
		case "/api/payments/initiate", "/api/payments/demo":
			bucketName = "payment"
			limit = parsePositiveInt(cfg.PaymentLimit, 60)
		}

		key := ip + ":" + bucketName
		globalRL.mu.Lock()
		b, ok := globalRL.buckets[key]
		if !ok || now.After(b.resetAt) {
			b = &rlBucket{
				count:   0,
				resetAt: now.Add(time.Duration(windowSec) * time.Second),
			}
			globalRL.buckets[key] = b
		}
		b.count++
		count := b.count
		resetAt := b.resetAt
		globalRL.mu.Unlock()

		remaining := limit - count
		if remaining < 0 {
			remaining = 0
		}
		if cfg.SendHeaders {
			c.Header("X-RateLimit-Limit", strconv.Itoa(limit))
			c.Header("X-RateLimit-Remaining", strconv.Itoa(remaining))
			c.Header("X-RateLimit-Reset", strconv.FormatInt(resetAt.Unix(), 10))
		}

		if count > limit {
			cooldownSec := parsePositiveInt(cfg.CooldownSec, 300)
			var expiresAt *time.Time
			if cooldownSec > 0 {
				t := now.Add(time.Duration(cooldownSec) * time.Second)
				expiresAt = &t
			}
			var userID *int64
			var userName, userEmail, userRole string
			var sess models.PaymentSession
			if err := db.WithContext(c.Request.Context()).Where("client_ip = ?", ip).Order("created_at DESC").First(&sess).Error; err == nil && sess.MerchantID > 0 {
				uid := sess.MerchantID
				userID = &uid
				userName = sess.MerchantName
				var u models.User
				if err := db.WithContext(c.Request.Context()).Select("email, role").First(&u, uid).Error; err == nil {
					userEmail = u.Email
					userRole = u.Role
				}
			}
			row := models.BlockedIP{
				IP:        ip,
				UserID:    userID,
				UserName:  userName,
				UserEmail: userEmail,
				UserRole:  userRole,
				Reason:    "Rate limit exceeded (" + bucketName + ")",
				Endpoint:  path,
				Hits:      1,
				BlockedAt: now,
				ExpiresAt: expiresAt,
			}
			_ = db.WithContext(c.Request.Context()).
				Clauses(clause.OnConflict{
					Columns: []clause.Column{{Name: "ip"}},
					DoUpdates: clause.Assignments(map[string]any{
						"user_id":    gorm.Expr("COALESCE(EXCLUDED.user_id, blocked_ips.user_id)"),
						"user_name":  gorm.Expr("CASE WHEN EXCLUDED.user_name <> '' THEN EXCLUDED.user_name ELSE blocked_ips.user_name END"),
						"user_email": gorm.Expr("CASE WHEN EXCLUDED.user_email <> '' THEN EXCLUDED.user_email ELSE blocked_ips.user_email END"),
						"user_role":  gorm.Expr("CASE WHEN EXCLUDED.user_role <> '' THEN EXCLUDED.user_role ELSE blocked_ips.user_role END"),
						"reason":     row.Reason,
						"endpoint":   row.Endpoint,
						"blocked_at": row.BlockedAt,
						"expires_at": row.ExpiresAt,
						"hits":       gorm.Expr("blocked_ips.hits + 1"),
					}),
				}).
				Create(&row).Error

			c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{
				"error": "Rate limit exceeded — your IP has been blocked.",
				"ip":    ip,
			})
			return
		}

		c.Next()
	}
}
