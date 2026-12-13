package controllers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"backend/models"
	"backend/utils"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type SMTPController struct {
	DB *gorm.DB
}

func (sc *SMTPController) GetSMTPSettings(c *gin.Context) {
	cfg, err := utils.LoadSMTPConfig(c.Request.Context(), sc.DB)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load SMTP settings"})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"smtp": gin.H{
			"enabled":      cfg.Enabled,
			"host":         cfg.Host,
			"port":         cfg.Port,
			"username":     cfg.Username,
			"password":     cfg.Password,
			"has_password": cfg.Password != "",
			"from_name":    cfg.FromName,
			"from_email":   cfg.FromEmail,
			"encryption":   cfg.Encryption,
		},
	})
}

func (sc *SMTPController) SaveSMTPSettings(c *gin.Context) {
	var req utils.SMTPConfig
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid SMTP configuration"})
		return
	}
	existing, _ := utils.LoadSMTPConfig(c.Request.Context(), sc.DB)
	if req.Password == "" && existing != nil {
		req.Password = existing.Password
	}
	if req.Port <= 0 {
		req.Port = 587
	}
	if req.Encryption == "" {
		req.Encryption = "tls"
	}
	req.Host = strings.TrimSpace(req.Host)
	req.Username = strings.TrimSpace(req.Username)
	req.FromName = strings.TrimSpace(req.FromName)
	req.FromEmail = strings.TrimSpace(req.FromEmail)

	if req.Enabled && (req.Host == "" || req.FromEmail == "") {
		c.JSON(http.StatusBadRequest, gin.H{"error": "SMTP host and from_email are required when enabled"})
		return
	}

	raw, _ := json.Marshal(req)
	if err := models.SetPlatformSetting(c.Request.Context(), sc.DB, "smtp_config", string(raw)); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to save SMTP settings"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"smtp": gin.H{
			"enabled":      req.Enabled,
			"host":         req.Host,
			"port":         req.Port,
			"username":     req.Username,
			"password":     req.Password,
			"has_password": req.Password != "",
			"from_name":    req.FromName,
			"from_email":   req.FromEmail,
			"encryption":   req.Encryption,
		},
	})
}

func (sc *SMTPController) TestSMTPSettings(c *gin.Context) {
	var req struct {
		ToEmail string `json:"to_email" binding:"required,email"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "valid recipient email is required"})
		return
	}
	cfg, err := utils.LoadSMTPConfig(c.Request.Context(), sc.DB)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load SMTP settings"})
		return
	}
	if !cfg.Enabled {
		c.JSON(http.StatusBadRequest, gin.H{"error": "enable and save SMTP settings first before testing"})
		return
	}

	html := fmt.Sprintf(
		`<div style="font-family:sans-serif;max-width:520px;margin:0 auto;padding:24px;border:1px solid #e2e8f0;border-radius:12px;">
			<h2 style="margin:0 0 12px;color:#0f172a;">SMTP Test Successful</h2>
			<p style="color:#475569;line-height:1.6;">Your gateway SMTP configuration (<strong>%s:%d</strong>) is working properly. Password reset and account creation emails will be delivered using this server.</p>
		</div>`,
		cfg.Host, cfg.Port,
	)
	if err := utils.SendEmail(cfg, strings.TrimSpace(req.ToEmail), "Gateway SMTP Test Email", html); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "message": "Test email sent successfully"})
}
