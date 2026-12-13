package controllers

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"backend/middleware"
	"backend/models"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type RateLimitController struct {
	DB *gorm.DB
}

const defaultRateLimitsJSON = `{"enabled":true,"globalRpm":"120","windowSec":"60","burstLimit":"20","authLimit":"10","paymentLimit":"60","readLimit":"180","apiEnabled":true,"h2hLimit":"1200","apiWindowSec":"60","apiAction":"http_429","action":"http_429","cooldownSec":"300","sendHeaders":true}`

func (rc *RateLimitController) GetRateLimits(c *gin.Context) {
	raw, err := models.GetPlatformSetting(c.Request.Context(), rc.DB, "rate_limits", defaultRateLimitsJSON)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load rate limits"})
		return
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(raw), &obj); err != nil {
		_ = json.Unmarshal([]byte(defaultRateLimitsJSON), &obj)
	}
	c.JSON(http.StatusOK, gin.H{"rate_limits": obj})
}

func (rc *RateLimitController) SaveRateLimits(c *gin.Context) {
	var body map[string]any
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid payload"})
		return
	}
	b, _ := json.Marshal(body)
	if err := models.SetPlatformSetting(c.Request.Context(), rc.DB, "rate_limits", string(b)); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to save rate limits"})
		return
	}
	middleware.InvalidateRateLimitCache()
	c.JSON(http.StatusOK, gin.H{"rate_limits": body})
}

func (rc *RateLimitController) ListBlockedIPs(c *gin.Context) {
	rows := []models.BlockedIP{}
	if err := rc.DB.WithContext(c.Request.Context()).Order("blocked_at DESC").Find(&rows).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load blocked IPs"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"blocked_ips": rows})
}

func (rc *RateLimitController) BlockIP(c *gin.Context) {
	var req struct {
		IP          string `json:"ip" binding:"required"`
		Reason      string `json:"reason"`
		DurationSec int    `json:"duration_sec"`
		UserName    string `json:"user_name"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.IP) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "ip is required"})
		return
	}
	ip := strings.TrimSpace(req.IP)
	reason := strings.TrimSpace(req.Reason)
	if reason == "" {
		reason = "Blocked manually by admin"
	}
	var expiresAt *time.Time
	if req.DurationSec > 0 {
		t := time.Now().Add(time.Duration(req.DurationSec) * time.Second)
		expiresAt = &t
	}
	userName := strings.TrimSpace(req.UserName)
	var userID *int64
	var userEmail, userRole string
	if userName == "" {
		var sess models.PaymentSession
		if err := rc.DB.WithContext(c.Request.Context()).Where("client_ip = ?", ip).Order("created_at DESC").First(&sess).Error; err == nil && sess.MerchantID > 0 {
			uid := sess.MerchantID
			userID = &uid
			userName = sess.MerchantName
			var u models.User
			if err := rc.DB.WithContext(c.Request.Context()).Select("email, role").First(&u, uid).Error; err == nil {
				userEmail = u.Email
				userRole = u.Role
			}
		}
	}
	row := models.BlockedIP{
		IP:        ip,
		UserID:    userID,
		UserName:  userName,
		UserEmail: userEmail,
		UserRole:  userRole,
		Reason:    reason,
		Endpoint:  "manual",
		Hits:      1,
		BlockedAt: time.Now(),
		ExpiresAt: expiresAt,
	}
	if err := rc.DB.WithContext(c.Request.Context()).
		Clauses(clause.OnConflict{
			Columns: []clause.Column{{Name: "ip"}},
			DoUpdates: clause.Assignments(map[string]any{
				"user_id":    row.UserID,
				"user_name":  row.UserName,
				"user_email": row.UserEmail,
				"user_role":  row.UserRole,
				"reason":     row.Reason,
				"endpoint":   row.Endpoint,
				"blocked_at": row.BlockedAt,
				"expires_at": row.ExpiresAt,
			}),
		}).
		Create(&row).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to block IP"})
		return
	}
	_ = rc.DB.WithContext(c.Request.Context()).Where("ip = ?", ip).Delete(&models.WhitelistedIP{}).Error
	middleware.InvalidateBlockedIPCache()
	middleware.InvalidateWhitelistedIPCache()
	c.JSON(http.StatusOK, gin.H{"blocked_ip": row})
}

func (rc *RateLimitController) UnblockAllIPs(c *gin.Context) {
	q := rc.DB.WithContext(c.Request.Context())
	if c.Query("expired") == "true" {
		if err := q.Where("expires_at IS NOT NULL AND expires_at <= ?", time.Now()).Delete(&models.BlockedIP{}).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to clear expired IPs"})
			return
		}
	} else {
		if err := q.Where("1 = 1").Delete(&models.BlockedIP{}).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to unban all IPs"})
			return
		}
	}
	middleware.InvalidateBlockedIPCache()
	middleware.ResetRateLimitCounters()
	c.JSON(http.StatusOK, gin.H{"cleared": true})
}

func (rc *RateLimitController) UnblockIP(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid id"})
		return
	}
	ctx := c.Request.Context()
	permanent := c.Query("permanent") == "true"
	if permanent {
		var blocked models.BlockedIP
		if err := rc.DB.WithContext(ctx).First(&blocked, id).Error; err == nil && blocked.IP != "" {
			wl := models.WhitelistedIP{
				IP:        blocked.IP,
				Note:      "Permanently unblocked by admin",
				CreatedBy: c.GetString("userName"),
				CreatedAt: time.Now(),
			}
			_ = rc.DB.WithContext(ctx).
				Clauses(clause.OnConflict{
					Columns: []clause.Column{{Name: "ip"}},
					DoUpdates: clause.Assignments(map[string]any{
						"note":       wl.Note,
						"created_by": wl.CreatedBy,
						"created_at": wl.CreatedAt,
					}),
				}).
				Create(&wl).Error
		}
	}
	if err := rc.DB.WithContext(ctx).Delete(&models.BlockedIP{}, id).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to unblock IP"})
		return
	}
	middleware.InvalidateBlockedIPCache()
	if permanent {
		middleware.InvalidateWhitelistedIPCache()
	}
	middleware.ResetRateLimitCounters()
	c.JSON(http.StatusOK, gin.H{"unblocked": true, "permanent": permanent})
}

func (rc *RateLimitController) ListWhitelistedIPs(c *gin.Context) {
	rows := []models.WhitelistedIP{}
	if err := rc.DB.WithContext(c.Request.Context()).Order("created_at DESC").Find(&rows).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load whitelisted IPs"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"whitelisted_ips": rows})
}

func (rc *RateLimitController) WhitelistIP(c *gin.Context) {
	var req struct {
		IP   string `json:"ip" binding:"required"`
		Note string `json:"note"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.IP) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "ip is required"})
		return
	}
	ip := strings.TrimSpace(req.IP)
	note := strings.TrimSpace(req.Note)
	if note == "" {
		note = "Permanently whitelisted by admin"
	}
	row := models.WhitelistedIP{
		IP:        ip,
		Note:      note,
		CreatedBy: c.GetString("userName"),
		CreatedAt: time.Now(),
	}
	ctx := c.Request.Context()
	if err := rc.DB.WithContext(ctx).
		Clauses(clause.OnConflict{
			Columns: []clause.Column{{Name: "ip"}},
			DoUpdates: clause.Assignments(map[string]any{
				"note":       row.Note,
				"created_by": row.CreatedBy,
				"created_at": row.CreatedAt,
			}),
		}).
		Create(&row).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to whitelist IP"})
		return
	}
	_ = rc.DB.WithContext(ctx).Where("ip = ?", ip).Delete(&models.BlockedIP{}).Error
	middleware.InvalidateWhitelistedIPCache()
	middleware.InvalidateBlockedIPCache()
	middleware.ResetRateLimitCounters()
	c.JSON(http.StatusOK, gin.H{"whitelisted_ip": row})
}

func (rc *RateLimitController) RemoveWhitelistedIP(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid id"})
		return
	}
	if err := rc.DB.WithContext(c.Request.Context()).Delete(&models.WhitelistedIP{}, id).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to remove whitelisted IP"})
		return
	}
	middleware.InvalidateWhitelistedIPCache()
	c.JSON(http.StatusOK, gin.H{"removed": true})
}

func (rc *RateLimitController) ListPaymentIPs(c *gin.Context) {
	type paymentIPRow struct {
		ID           int64     `json:"id"`
		ClientIP     string    `json:"client_ip"`
		MerchantName string    `json:"merchant_name"`
		Method       string    `json:"method"`
		Amount       float64   `json:"amount"`
		Status       string    `json:"status"`
		Reference    string    `json:"reference"`
		CreatedAt    time.Time `json:"created_at"`
	}
	rows := []paymentIPRow{}
	if err := rc.DB.WithContext(c.Request.Context()).
		Model(&models.PaymentSession{}).
		Select("id, client_ip, merchant_name, method, amount, status, reference, created_at").
		Where("client_ip <> ''").
		Order("created_at DESC").
		Limit(50).
		Scan(&rows).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load payment IPs"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"payment_ips": rows})
}
