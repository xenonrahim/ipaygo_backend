package controllers

import (
	"fmt"
	"html"
	"log"
	"net/http"
	"strconv"
	"strings"

	"backend/middleware"
	"backend/models"
	"backend/services"
	"backend/utils"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type AuthController struct {
	Service *services.AuthService
	DB      *gorm.DB
	Hub     *utils.WSHub
}

type loginRequest struct {
	Email    string `json:"email" binding:"required,email"`
	Password string `json:"password" binding:"required"`
}

type registerRequest struct {
	Name        string `json:"name" binding:"required,min=2"`
	Email       string `json:"email" binding:"required,email"`
	Password    string `json:"password" binding:"required,min=6"`
	Role        string `json:"role" binding:"required"`
	PartnerID   *int64 `json:"partner_id"`
	KYCPhone    string `json:"kyc_phone" binding:"required"`
	KYCNID      string `json:"kyc_nid"`
	KYCBusiness string `json:"kyc_business"`
	KYCPhoto    string `json:"kyc_photo"`
	KYCDocument string `json:"kyc_document"`
}

type kycSubmitRequest struct {
	KYCPhone    string `json:"kyc_phone" binding:"required"`
	KYCNID      string `json:"kyc_nid"`
	KYCBusiness string `json:"kyc_business"`
	KYCPhoto    string `json:"kyc_photo"`
	KYCDocument string `json:"kyc_document"`
}

func (ac *AuthController) Register(c *gin.Context) {
	var req registerRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "name, valid email, password (6+ chars), role, and phone are required"})
		return
	}

	session, err := ac.Service.Register(c.Request.Context(), services.RegisterInput{
		Name:        req.Name,
		Email:       req.Email,
		Password:    req.Password,
		Role:        req.Role,
		PartnerID:   req.PartnerID,
		KYCPhone:    req.KYCPhone,
		KYCNID:      req.KYCNID,
		KYCBusiness: req.KYCBusiness,
		KYCPhoto:    req.KYCPhoto,
		KYCDocument: req.KYCDocument,
	})
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}

	if ac.DB != nil {
		roleLabel := strings.ToUpper(req.Role[:1]) + strings.ToLower(req.Role[1:])
		if session != nil && session.User != nil {
			models.NotifyAdmins(
				c.Request.Context(),
				ac.DB,
				fmt.Sprintf("New %s Signup", roleLabel),
				fmt.Sprintf("%s (%s) signed up and is awaiting KYC verification", session.User.Name, session.User.Email),
				"info",
				"/kyc",
				nil,
			)
			if ac.Hub != nil {
				ac.Hub.Broadcast("ledger", gin.H{
					"type":  "notification",
					"event": "user_registered",
					"role":  session.User.Role,
				})
			}
		}
		if smtpCfg, err := utils.LoadSMTPConfig(c.Request.Context(), ac.DB); err == nil && smtpCfg.Enabled {
			to := req.Email
			name := req.Name
			role := req.Role
			go func() {
				bodyHTML := fmt.Sprintf(
					`<div style="font-family:sans-serif;max-width:520px;margin:0 auto;padding:24px;border:1px solid #e2e8f0;border-radius:12px;">
						<h2 style="margin:0 0 12px;color:#0f172a;">Welcome, %s!</h2>
						<p style="color:#475569;line-height:1.6;">Your <strong>%s</strong> account (%s) has been created. Your KYC submission is under review and you will be notified once approved.</p>
					</div>`,
					html.EscapeString(name), html.EscapeString(role), html.EscapeString(to),
				)
				_ = utils.SendEmail(smtpCfg, to, "Account Created — Welcome to Gateway", bodyHTML)
			}()
		}
	}

	c.JSON(http.StatusCreated, session)
}

func (ac *AuthController) PublicPartners(c *gin.Context) {
	partners, err := ac.Service.PublicPartners(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load partners"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"partners": partners})
}

// ClientIPInfo returns the caller's IP address and resolved GeoIP location.
func (ac *AuthController) ClientIPInfo(c *gin.Context) {
	ip := middleware.ExtractClientIP(c)
	geo := utils.LookupIPGeo(c.Request.Context(), ip)
	if geo == nil {
		geo = &utils.IPGeoInfo{
			IP:          ip,
			CountryCode: utils.ExtractClientCountry(c),
		}
	}
	c.JSON(http.StatusOK, geo)
}

func (ac *AuthController) SubmitKYC(c *gin.Context) {
	var req kycSubmitRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "phone is required"})
		return
	}
	user, err := ac.Service.SubmitKYC(c.Request.Context(), middleware.CurrentUser(c), req.KYCPhone, req.KYCNID, req.KYCBusiness, req.KYCPhoto, req.KYCDocument)
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}
	if ac.DB != nil && user != nil {
		models.NotifyAdmins(
			c.Request.Context(),
			ac.DB,
			"KYC Submitted for Review",
			fmt.Sprintf("%s (%s) submitted KYC details for approval", user.Name, user.Email),
			"info",
			"/kyc",
			nil,
		)
		if ac.Hub != nil {
			ac.Hub.Broadcast("ledger", gin.H{
				"type":    "notification",
				"event":   "kyc_submitted",
				"user_id": user.ID,
			})
		}
	}
	c.JSON(http.StatusOK, gin.H{"user": user})
}

func (ac *AuthController) Login(c *gin.Context) {
	var req loginRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "valid email and password are required"})
		return
	}

	session, err := ac.Service.Login(c.Request.Context(), req.Email, req.Password)
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}

	c.JSON(http.StatusOK, session)
}

func (ac *AuthController) Me(c *gin.Context) {
	user := middleware.CurrentUser(c)
	perms := middleware.CurrentPermissions(c)

	c.JSON(http.StatusOK, gin.H{
		"user":        user,
		"permissions": perms,
	})
}

// Refresh issues a fresh 1-hour session JWT for an active authenticated user
// so open browser sessions stay alive while closed ones expire after 1 hour.
func (ac *AuthController) Refresh(c *gin.Context) {
	session, err := ac.Service.RefreshSession(c.Request.Context(), middleware.CurrentUser(c))
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}

	c.JSON(http.StatusOK, session)
}

// Impersonate lets an admin obtain a session token for another user, so they
// can enter any panel directly from the admin console ("Login as").
func (ac *AuthController) Impersonate(c *gin.Context) {
	targetID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid user id"})
		return
	}

	session, err := ac.Service.Impersonate(c.Request.Context(), middleware.CurrentUser(c), targetID)
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}

	c.JSON(http.StatusOK, session)
}

type updateProfileRequest struct {
	Name        *string `json:"name"`
	AvatarURL   *string `json:"avatar_url"`
	RedirectURL *string `json:"redirect_url"`
	SuccessURL  *string `json:"success_url"`
}

func (ac *AuthController) UpdateProfile(c *gin.Context) {
	var req updateProfileRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid profile payload"})
		return
	}
	user, err := ac.Service.UpdateProfile(c.Request.Context(), middleware.CurrentUser(c), req.Name, req.AvatarURL, req.RedirectURL, req.SuccessURL)
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}
	if ac.DB != nil && user != nil {
		models.NotifyAdmins(
			c.Request.Context(),
			ac.DB,
			"KYC Submitted for Review",
			fmt.Sprintf("%s (%s) submitted KYC details for approval", user.Name, user.Email),
			"info",
			"/kyc",
			nil,
		)
		if ac.Hub != nil {
			ac.Hub.Broadcast("ledger", gin.H{
				"type":    "notification",
				"event":   "kyc_submitted",
				"user_id": user.ID,
			})
		}
	}
	c.JSON(http.StatusOK, gin.H{"user": user})
}

type changePasswordRequest struct {
	CurrentPassword string `json:"current_password" binding:"required"`
	NewPassword     string `json:"new_password" binding:"required,min=6"`
}

func (ac *AuthController) ChangePassword(c *gin.Context) {
	var req changePasswordRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "current_password and new_password (6+ chars) are required"})
		return
	}
	token, err := ac.Service.ChangePassword(c.Request.Context(), middleware.CurrentUser(c), req.CurrentPassword, req.NewPassword)
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "token": token})
}

type forgotPasswordRequest struct {
	Email string `json:"email" binding:"required,email"`
}

func (ac *AuthController) ForgotPassword(c *gin.Context) {
	var req forgotPasswordRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "valid email is required"})
		return
	}

	// The same answer is given whether or not the email exists, so this endpoint
	// cannot be used to discover which emails have accounts.
	generic := gin.H{
		"ok":         true,
		"email_sent": true,
		"message":    "If an account exists for this email, a reset code has been sent (valid for 15 minutes).",
	}

	smtpCfg, smtpErr := utils.LoadSMTPConfig(c.Request.Context(), ac.DB)
	smtpReady := ac.DB != nil && smtpErr == nil && smtpCfg.Enabled
	if !smtpReady {
		// The reset code is never put in the HTTP response: that would let anyone
		// reset any account. Without email delivery, an admin must reset it.
		c.JSON(http.StatusServiceUnavailable, gin.H{
			"error": "Email delivery is not configured. Please contact an administrator to reset your password.",
		})
		return
	}

	code, err := ac.Service.ForgotPassword(c.Request.Context(), req.Email)
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		if status == http.StatusNotFound || status == http.StatusForbidden {
			c.JSON(http.StatusOK, generic)
			return
		}
		c.JSON(status, gin.H{"error": msg})
		return
	}

	body := fmt.Sprintf(
		`<div style="font-family:sans-serif;max-width:520px;margin:0 auto;padding:24px;border:1px solid #e2e8f0;border-radius:12px;">
			<h2 style="margin:0 0 12px;color:#0f172a;">Password Reset Code</h2>
			<p style="color:#475569;line-height:1.6;">Use the 6-digit verification code below to reset your password (valid for 15 minutes):</p>
			<div style="margin:18px 0;padding:14px 18px;background:#f8fafc;border:1px solid #cbd5e1;border-radius:10px;font-family:monospace;font-size:24px;font-weight:700;letter-spacing:6px;text-align:center;color:#0f172a;">%s</div>
			<p style="color:#64748b;font-size:12px;">If you did not request a password reset, you can safely ignore this email.</p>
		</div>`,
		code,
	)
	if sendErr := utils.SendEmail(smtpCfg, req.Email, "Password Reset Code", body); sendErr != nil {
		log.Printf("forgot-password: failed to send reset email: %v", sendErr)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to send reset email, please try again later"})
		return
	}
	c.JSON(http.StatusOK, generic)
}

type resetPasswordRequest struct {
	Email       string `json:"email" binding:"required,email"`
	Code        string `json:"code" binding:"required"`
	NewPassword string `json:"new_password" binding:"required,min=6"`
}

func (ac *AuthController) ResetPassword(c *gin.Context) {
	var req resetPasswordRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "email, code and new_password (6+ chars) are required"})
		return
	}
	if err := ac.Service.ResetPassword(c.Request.Context(), req.Email, req.Code, req.NewPassword); err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}
