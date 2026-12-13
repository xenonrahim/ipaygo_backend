package middleware

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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

// ExtractClientIP returns the caller's IP address. Forwarding headers
// (X-Forwarded-For / X-Real-IP) are honoured only when the request came through a
// proxy listed in TRUSTED_PROXIES (see routes.SetupRouter); otherwise anyone could
// fake their IP and slip past rate limits, IP blocks and merchant IP whitelists.
func ExtractClientIP(c *gin.Context) string {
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
	// API rate limit (separate from browser rate limit)
	ApiEnabled   *bool  `json:"apiEnabled,omitempty"`
	H2HLimit     string `json:"h2hLimit"`
	ApiWindowSec string `json:"apiWindowSec,omitempty"`
	ApiAction    string `json:"apiAction,omitempty"`
	Action       string `json:"action"` // http_429 | soft_delay | temp_ban
	CooldownSec  string `json:"cooldownSec"`
	SendHeaders  bool   `json:"sendHeaders"`
}

func boolPtr(v bool) *bool { return &v }

func defaultRateLimitCfg() rateLimitCfg {
	return rateLimitCfg{
		Enabled:      true,
		GlobalRpm:    "120",
		WindowSec:    "60",
		BurstLimit:   "20",
		AuthLimit:    "10",
		PaymentLimit: "60",
		ReadLimit:    "180",
		ApiEnabled:   boolPtr(true),
		H2HLimit:     "1200",
		ApiWindowSec: "60",
		ApiAction:    "http_429",
		Action:       "http_429",
		CooldownSec:  "300",
		SendHeaders:  true,
	}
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
	cfgOK   bool // a config was loaded from the DB at least once

	// Blocked IPs are cached in memory instead of queried on every request.
	blockedMu   sync.RWMutex
	blocked     map[string]*time.Time // ip -> expiry (nil = permanent)
	blockedAt   time.Time
	blockedOK   bool
	blockedLoad sync.Mutex

	// Whitelisted IPs are permanently exempted from blocks and rate limits.
	whitelistMu   sync.RWMutex
	whitelisted   map[string]bool
	whitelistAt   time.Time
	whitelistLoad sync.Mutex

	hitsMu sync.Mutex
	hits   map[string]int // blocked-IP hit counts waiting to be written

	startOnce sync.Once
}

var globalRL = &rateLimiterState{
	buckets:     make(map[string]*rlBucket),
	blocked:     make(map[string]*time.Time),
	whitelisted: make(map[string]bool),
	hits:        make(map[string]int),
}

const (
	rlConfigTTL  = 5 * time.Second
	blockedTTL   = 5 * time.Second
	dbLoadBudget = 2 * time.Second
)

func parsePositiveInt(s string, fallback int) int {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || n <= 0 {
		return fallback
	}
	return n
}

// getConfig returns the cached rate-limit settings, reloading them every few
// seconds. A failed reload keeps the last good settings: under DB pressure the
// old code fell back to the strict defaults and started blocking real traffic.
func (s *rateLimiterState) getConfig(db *gorm.DB) rateLimitCfg {
	s.mu.Lock()
	if !s.cfgAt.IsZero() && time.Since(s.cfgAt) < rlConfigTTL {
		cfg := s.cfg
		s.mu.Unlock()
		return cfg
	}
	// Claim the refresh so concurrent requests keep using the current value.
	s.cfgAt = time.Now()
	prev, prevOK := s.cfg, s.cfgOK
	s.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), dbLoadBudget)
	defer cancel()
	raw, err := models.GetPlatformSetting(ctx, db, "rate_limits", "")

	cfg := defaultRateLimitCfg()
	ok := true
	switch {
	case err != nil:
		ok = false
		if prevOK {
			cfg = prev
		}
	case raw != "":
		_ = json.Unmarshal([]byte(raw), &cfg)
	}

	s.mu.Lock()
	if ok || !prevOK {
		s.cfg = cfg
		s.cfgOK = s.cfgOK || ok
	}
	if !ok {
		// Retry soon rather than waiting a full TTL.
		s.cfgAt = time.Now().Add(-rlConfigTTL + time.Second)
	}
	cfg = s.cfg
	s.mu.Unlock()
	return cfg
}

// InvalidateRateLimitCache forces the next request to reload rate_limits from DB.
func InvalidateRateLimitCache() {
	globalRL.mu.Lock()
	globalRL.cfgAt = time.Time{}
	globalRL.mu.Unlock()
	InvalidateBlockedIPCache()
	InvalidateWhitelistedIPCache()
}

// InvalidateBlockedIPCache makes the next request reload the blocked IP list
// (call after blocking or unblocking from the admin panel).
func InvalidateBlockedIPCache() {
	globalRL.blockedMu.Lock()
	globalRL.blockedAt = time.Time{}
	globalRL.blockedMu.Unlock()
}

// InvalidateWhitelistedIPCache makes the next request reload the whitelisted IP list.
func InvalidateWhitelistedIPCache() {
	globalRL.whitelistMu.Lock()
	globalRL.whitelistAt = time.Time{}
	globalRL.whitelistMu.Unlock()
}

// ResetRateLimitCounters clears the per-IP / per-key counters, so an IP an
// admin just unblocked is not still throttled until its window ends.
func ResetRateLimitCounters() {
	globalRL.mu.Lock()
	globalRL.buckets = make(map[string]*rlBucket)
	globalRL.mu.Unlock()
}

// isBlocked answers from the in-memory list, refreshing it from the DB at most
// every few seconds (one request refreshes; the rest use the current list).
func (s *rateLimiterState) isBlocked(db *gorm.DB, ip string, now time.Time) bool {
	s.blockedMu.RLock()
	stale := time.Since(s.blockedAt) >= blockedTTL
	s.blockedMu.RUnlock()
	if stale && s.blockedLoad.TryLock() {
		s.refreshBlocked(db)
		s.blockedLoad.Unlock()
	}

	s.blockedMu.RLock()
	exp, found := s.blocked[ip]
	s.blockedMu.RUnlock()
	if !found {
		return false
	}
	if exp != nil && !exp.After(now) {
		return false // expired; the background sweep deletes the row
	}
	s.hitsMu.Lock()
	s.hits[ip]++
	s.hitsMu.Unlock()
	return true
}

func (s *rateLimiterState) refreshBlocked(db *gorm.DB) {
	ctx, cancel := context.WithTimeout(context.Background(), dbLoadBudget)
	defer cancel()
	var rows []models.BlockedIP
	err := db.WithContext(ctx).Select("ip, expires_at").
		Where("expires_at IS NULL OR expires_at > ?", time.Now()).
		Find(&rows).Error
	s.blockedMu.Lock()
	defer s.blockedMu.Unlock()
	if err != nil {
		// Keep the current list and retry in about a second.
		s.blockedAt = time.Now().Add(-blockedTTL + time.Second)
		return
	}
	m := make(map[string]*time.Time, len(rows))
	for _, r := range rows {
		m[r.IP] = r.ExpiresAt
	}
	s.blocked = m
	s.blockedAt = time.Now()
	s.blockedOK = true
}

func (s *rateLimiterState) isWhitelisted(db *gorm.DB, ip string) bool {
	s.whitelistMu.RLock()
	stale := time.Since(s.whitelistAt) >= blockedTTL
	s.whitelistMu.RUnlock()
	if stale && s.whitelistLoad.TryLock() {
		s.refreshWhitelisted(db)
		s.whitelistLoad.Unlock()
	}

	s.whitelistMu.RLock()
	ok := s.whitelisted[ip]
	s.whitelistMu.RUnlock()
	return ok
}

func (s *rateLimiterState) refreshWhitelisted(db *gorm.DB) {
	ctx, cancel := context.WithTimeout(context.Background(), dbLoadBudget)
	defer cancel()
	var rows []models.WhitelistedIP
	err := db.WithContext(ctx).Select("ip").Find(&rows).Error
	s.whitelistMu.Lock()
	defer s.whitelistMu.Unlock()
	if err != nil {
		s.whitelistAt = time.Now().Add(-blockedTTL + time.Second)
		return
	}
	m := make(map[string]bool, len(rows))
	for _, r := range rows {
		m[r.IP] = true
	}
	s.whitelisted = m
	s.whitelistAt = time.Now()
}

func (s *rateLimiterState) markBlocked(ip string, exp *time.Time) {
	s.blockedMu.Lock()
	s.blocked[ip] = exp
	s.blockedMu.Unlock()
}

// startBackground runs housekeeping once per process: flushes blocked-IP hit
// counters in batches, deletes expired blocks and drops stale rate buckets so
// the bucket map cannot grow forever.
func (s *rateLimiterState) startBackground(db *gorm.DB) {
	s.startOnce.Do(func() {
		go func() {
			t := time.NewTicker(10 * time.Second)
			defer t.Stop()
			for range t.C {
				s.flushHits(db)
				now := time.Now()
				s.mu.Lock()
				for k, b := range s.buckets {
					if now.After(b.resetAt) {
						delete(s.buckets, k)
					}
				}
				s.mu.Unlock()
				ctx, cancel := context.WithTimeout(context.Background(), dbLoadBudget)
				_ = db.WithContext(ctx).Where("expires_at IS NOT NULL AND expires_at <= ?", now).Delete(&models.BlockedIP{}).Error
				cancel()
			}
		}()
	})
}

func (s *rateLimiterState) flushHits(db *gorm.DB) {
	s.hitsMu.Lock()
	pending := s.hits
	s.hits = make(map[string]int)
	s.hitsMu.Unlock()
	for ip, n := range pending {
		ctx, cancel := context.WithTimeout(context.Background(), dbLoadBudget)
		_ = db.WithContext(ctx).Model(&models.BlockedIP{}).Where("ip = ?", ip).
			UpdateColumn("hits", gorm.Expr("hits + ?", n)).Error
		cancel()
	}
}

// take counts one request in a bucket and reports whether it is within limit.
func (s *rateLimiterState) take(key string, limit int, window time.Duration, now time.Time) (ok bool, remaining int, resetAt time.Time) {
	s.mu.Lock()
	b, found := s.buckets[key]
	if !found || now.After(b.resetAt) {
		b = &rlBucket{resetAt: now.Add(window)}
		s.buckets[key] = b
	}
	b.count++
	count, resetAt := b.count, b.resetAt
	s.mu.Unlock()
	remaining = limit - count
	if remaining < 0 {
		remaining = 0
	}
	return count <= limit, remaining, resetAt
}

// merchantAPIKey returns the API key an H2H call presents, if any.
func merchantAPIKey(c *gin.Context) string {
	if k := strings.TrimSpace(c.GetHeader("X-API-Key")); k != "" {
		return k
	}
	if h := strings.TrimSpace(c.GetHeader("Authorization")); strings.HasPrefix(h, "Bearer ") {
		return strings.TrimSpace(strings.TrimPrefix(h, "Bearer "))
	}
	return ""
}

func keyFingerprint(k string) string {
	sum := sha256.Sum256([]byte(k))
	return hex.EncodeToString(sum[:8])
}

// RateLimitAndIPBlock enforces blocked IPs and per-IP / per-API-key rate limits.
func RateLimitAndIPBlock(db *gorm.DB) gin.HandlerFunc {
	globalRL.startBackground(db)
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

		if globalRL.isWhitelisted(db, ip) {
			c.Next()
			return
		}

		now := time.Now()
		if globalRL.isBlocked(db, ip, now) {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
				"error": "Your IP is blocked due to rate limit violations.",
				"ip":    ip,
			})
			return
		}

		cfg := globalRL.getConfig(db)
		isAPIRoute := strings.HasPrefix(path, "/api/h2h/") || strings.HasPrefix(path, "/api/gateway/webhook")
		if isAPIRoute {
			apiEnabled := cfg.Enabled
			if cfg.ApiEnabled != nil {
				apiEnabled = *cfg.ApiEnabled
			}
			if !apiEnabled {
				c.Next()
				return
			}
		} else if !cfg.Enabled {
			c.Next()
			return
		}

		winStr := cfg.WindowSec
		if isAPIRoute && strings.TrimSpace(cfg.ApiWindowSec) != "" {
			winStr = cfg.ApiWindowSec
		}
		window := time.Duration(parsePositiveInt(winStr, 60)) * time.Second
		bucketName := "global"
		limit := parsePositiveInt(cfg.GlobalRpm, 120) + parsePositiveInt(cfg.BurstLimit, 20)
		key := ip
		// Merchant server-to-server traffic is never IP-banned: a ban would take
		// down every customer of that merchant at once.
		neverBan := false

		switch {
		case strings.HasPrefix(path, "/api/h2h/"):
			h2hLimit := parsePositiveInt(cfg.H2HLimit, 1200)
			neverBan = true
			if apiKey := merchantAPIKey(c); apiKey != "" {
				// Per merchant key ...
				if ok, rem, reset := globalRL.take("h2h:key:"+keyFingerprint(apiKey), h2hLimit, window, now); !ok {
					rejectRateLimited(c, cfg, h2hLimit, rem, reset, "merchant API key")
					return
				}
			}
			// ... plus a much higher per-IP ceiling so random keys cannot be
			// used to dodge the limit.
			bucketName, limit = "h2h-ip", h2hLimit*5
		case strings.HasPrefix(path, "/api/gateway/webhook"):
			// Aggregator callbacks come from one IP in bursts; signatures are
			// checked in the handler.
			bucketName, limit, neverBan = "webhook", parsePositiveInt(cfg.H2HLimit, 1200), true
		case path == "/api/auth/login" || path == "/api/auth/register" ||
			path == "/api/auth/forgot-password" || path == "/api/auth/reset-password":
			bucketName, limit = "auth", parsePositiveInt(cfg.AuthLimit, 10)
		case path == "/api/payments/initiate" || path == "/api/payments/demo":
			bucketName, limit = "payment", parsePositiveInt(cfg.PaymentLimit, 60)
		case c.Request.Method == http.MethodGet && (path == "/api/transactions" ||
			(strings.HasPrefix(path, "/api/users/") && strings.HasSuffix(path, "/transactions"))):
			bucketName, limit = "read", parsePositiveInt(cfg.ReadLimit, 180)
		}

		ok, remaining, resetAt := globalRL.take(key+":"+bucketName, limit, window, now)
		if cfg.SendHeaders {
			c.Header("X-RateLimit-Limit", strconv.Itoa(limit))
			c.Header("X-RateLimit-Remaining", strconv.Itoa(remaining))
			c.Header("X-RateLimit-Reset", strconv.FormatInt(resetAt.Unix(), 10))
		}
		if ok {
			c.Next()
			return
		}

		if cfg.Action == "temp_ban" && !neverBan {
			banIP(c, db, cfg, ip, bucketName, path, now)
			return
		}
		rejectRateLimited(c, cfg, limit, remaining, resetAt, bucketName)
	}
}

func rejectRateLimited(c *gin.Context, cfg rateLimitCfg, limit, remaining int, resetAt time.Time, what string) {
	retry := int(time.Until(resetAt).Seconds()) + 1
	if retry < 1 {
		retry = 1
	}
	c.Header("Retry-After", strconv.Itoa(retry))
	if cfg.SendHeaders {
		c.Header("X-RateLimit-Limit", strconv.Itoa(limit))
		c.Header("X-RateLimit-Remaining", strconv.Itoa(remaining))
		c.Header("X-RateLimit-Reset", strconv.FormatInt(resetAt.Unix(), 10))
	}
	c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{
		"error":       "Rate limit exceeded (" + what + ") — please retry later.",
		"retry_after": retry,
	})
}

// banIP is the "temp_ban" action: the IP is blocked for the cooldown period.
func banIP(c *gin.Context, db *gorm.DB, cfg rateLimitCfg, ip, bucketName, path string, now time.Time) {
	cooldownSec := parsePositiveInt(cfg.CooldownSec, 300)
	t := now.Add(time.Duration(cooldownSec) * time.Second)
	expiresAt := &t
	globalRL.markBlocked(ip, expiresAt)

	ctx := c.Request.Context()
	var userID *int64
	var userName, userEmail, userRole string
	var sess models.PaymentSession
	if err := db.WithContext(ctx).Where("client_ip = ?", ip).Order("created_at DESC").First(&sess).Error; err == nil && sess.MerchantID > 0 {
		uid := sess.MerchantID
		userID = &uid
		userName = sess.MerchantName
		var u models.User
		if err := db.WithContext(ctx).Select("email, role").First(&u, uid).Error; err == nil {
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
	_ = db.WithContext(ctx).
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
}
