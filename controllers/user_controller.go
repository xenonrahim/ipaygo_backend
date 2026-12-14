package controllers

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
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

type UserController struct {
	Service *services.UserService
	DB      *gorm.DB
	Hub     *utils.WSHub
}

type createUserRequest struct {
	Name              string   `json:"name" binding:"required"`
	Email             string   `json:"email" binding:"required,email"`
	Password          string   `json:"password" binding:"required,min=6"`
	Role              string   `json:"role" binding:"required"`
	PartnerID         *int64   `json:"partner_id"`
	KYCBusiness       string   `json:"kyc_business"`
	KYCPhone          string   `json:"kyc_phone"`
	KYCNID            string   `json:"kyc_nid"`
	KYCStatus         string   `json:"kyc_status"`
	RedirectURL       string   `json:"redirect_url"`
	CreditLimit       *float64 `json:"credit_limit"`
	IsActive          *bool    `json:"is_active"`
	DepositChargePct  *float64 `json:"deposit_charge_pct"`
	WithdrawChargePct *float64 `json:"withdraw_charge_pct"`
}

type updateStatusRequest struct {
	IsActive bool `json:"is_active"`
}

type updateUserRequest struct {
	Name      *string `json:"name"`
	Role      *string `json:"role"`
	PartnerID *int64  `json:"partner_id"`
	IsActive  *bool   `json:"is_active"`
}

func (uc *UserController) ListUsers(c *gin.Context) {
	var partnerID *int64
	if pidStr := c.Query("partner_id"); pidStr != "" {
		pid, err := strconv.ParseInt(pidStr, 10, 64)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid partner_id"})
			return
		}
		partnerID = &pid
	}

	users, err := uc.Service.ListUsers(c.Request.Context(), middleware.CurrentUser(c), c.Query("role"), partnerID)
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}

	c.JSON(http.StatusOK, gin.H{"users": users})
}

func (uc *UserController) CreateUser(c *gin.Context) {
	var req createUserRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	user, err := uc.Service.CreateUser(c.Request.Context(), middleware.CurrentUser(c), services.CreateUserInput{
		Name:              req.Name,
		Email:             req.Email,
		Password:          req.Password,
		Role:              req.Role,
		PartnerID:         req.PartnerID,
		KYCBusiness:       req.KYCBusiness,
		KYCPhone:          req.KYCPhone,
		KYCNID:            req.KYCNID,
		KYCStatus:         req.KYCStatus,
		RedirectURL:       req.RedirectURL,
		CreditLimit:       req.CreditLimit,
		IsActive:          req.IsActive,
		DepositChargePct:  req.DepositChargePct,
		WithdrawChargePct: req.WithdrawChargePct,
	})
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}

	if uc.DB != nil && user.Role == models.RoleAgent && user.KYCStatus == models.KYCVerified {
		_ = services.ProvisionUpstreamAgent(c.Request.Context(), uc.DB, user, req.Password)
	}

	if uc.DB != nil {
		if smtpCfg, err := utils.LoadSMTPConfig(c.Request.Context(), uc.DB); err == nil && smtpCfg.Enabled {
			to := user.Email
			name := user.Name
			role := user.Role
			pwd := req.Password
			go func() {
				html := fmt.Sprintf(
					`<div style="font-family:sans-serif;max-width:520px;margin:0 auto;padding:24px;border:1px solid #e2e8f0;border-radius:12px;">
						<h2 style="margin:0 0 12px;color:#0f172a;">Your Account is Ready</h2>
						<p style="color:#475569;line-height:1.6;">Hello <strong>%s</strong>, an administrator created your <strong>%s</strong> account.</p>
						<div style="margin:14px 0;padding:12px 14px;background:#f8fafc;border:1px solid #cbd5e1;border-radius:8px;font-size:13px;color:#0f172a;">
							<div><strong>Email:</strong> %s</div>
							<div><strong>Temporary Password:</strong> %s</div>
						</div>
						<p style="color:#64748b;font-size:12px;">Please sign in and change your password from Account Settings.</p>
					</div>`,
					name, role, to, pwd,
				)
				_ = utils.SendEmail(smtpCfg, to, "Account Created — Login Credentials", html)
			}()
		}
	}

	c.JSON(http.StatusCreated, gin.H{"user": user})
}

func (uc *UserController) UpdateStatus(c *gin.Context) {
	targetID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid user id"})
		return
	}

	var req updateStatusRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
		return
	}

	updated, err := uc.Service.UpdateStatus(c.Request.Context(), middleware.CurrentUser(c), targetID, req.IsActive)
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}

	c.JSON(http.StatusOK, gin.H{"user": updated})
}

// GetUser returns a single account by id (scoped for partners to their agents).
func (uc *UserController) GetUser(c *gin.Context) {
	targetID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid user id"})
		return
	}

	target, err := uc.Service.GetUser(c.Request.Context(), middleware.CurrentUser(c), targetID)
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}

	c.JSON(http.StatusOK, gin.H{"user": target})
}

// UpdateUser applies a partial profile update (name, role, partner, status).
func (uc *UserController) UpdateUser(c *gin.Context) {
	targetID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid user id"})
		return
	}

	var req updateUserRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
		return
	}

	updated, err := uc.Service.UpdateUser(c.Request.Context(), middleware.CurrentUser(c), targetID, services.UpdateUserInput{
		Name:      req.Name,
		Role:      req.Role,
		PartnerID: req.PartnerID,
		IsActive:  req.IsActive,
	})
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}

	c.JSON(http.StatusOK, gin.H{"user": updated})
}

func (uc *UserController) ListPartnerAgents(c *gin.Context) {
	partnerID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid partner id"})
		return
	}

	agents, err := uc.Service.ListPartnerAgents(c.Request.Context(), middleware.CurrentUser(c), partnerID)
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}

	c.JSON(http.StatusOK, gin.H{"agents": agents})
}

type reviewKYCRequest struct {
	Status      string  `json:"status" binding:"required"`
	Note        string  `json:"note"`
	PartnerID   *int64  `json:"partner_id"`
	KYCPhone    *string `json:"kyc_phone"`
	KYCNID      *string `json:"kyc_nid"`
	KYCBusiness *string `json:"kyc_business"`
	KYCPhoto    *string `json:"kyc_photo"`
	KYCDocument *string `json:"kyc_document"`
}

func (uc *UserController) ReviewKYC(c *gin.Context) {
	targetID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid user id"})
		return
	}
	var req reviewKYCRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "status is required"})
		return
	}
	updated, err := uc.Service.ReviewKYC(c.Request.Context(), middleware.CurrentUser(c), targetID, services.ReviewKYCInput{
		Status:      req.Status,
		Note:        req.Note,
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
	if uc.Hub != nil && updated != nil {
		uc.Hub.Broadcast("ledger", gin.H{
			"type":    "notification",
			"event":   "kyc_reviewed",
			"user_id": updated.ID,
			"status":  updated.KYCStatus,
		})
	}
	c.JSON(http.StatusOK, gin.H{"user": updated})
}

// SyncUserUpstream retries creating an existing agent account on the active
// upstream aggregator panel via POST /api/gateway/create_user.
func (uc *UserController) SyncUserUpstream(c *gin.Context) {
	if uc.DB == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database not configured"})
		return
	}
	targetID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid user id"})
		return
	}

	user, err := models.FindUserByID(c.Request.Context(), uc.DB, targetID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load user"})
		return
	}
	if user == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "user not found"})
		return
	}
	if user.Role != models.RoleAgent {
		c.JSON(http.StatusBadRequest, gin.H{"error": "only agent accounts can be synced to upstream panel"})
		return
	}
	if user.KYCStatus != models.KYCVerified {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "verify agent KYC before syncing to upstream panel"})
		return
	}
	if user.UpstreamMemberID != "" {
		c.JSON(http.StatusOK, gin.H{"user": user, "synced": true})
		return
	}

	var req struct {
		Password string `json:"password"`
	}
	_ = c.ShouldBindJSON(&req)
	pwd := strings.TrimSpace(req.Password)
	if pwd == "" {
		buf := make([]byte, 8)
		_, _ = rand.Read(buf)
		pwd = "Ag#" + hex.EncodeToString(buf)
	}

	_ = services.ProvisionUpstreamAgent(c.Request.Context(), uc.DB, user, pwd)
	c.JSON(http.StatusOK, gin.H{
		"user":   user,
		"synced": user.UpstreamMemberID != "",
		"error":  user.UpstreamSyncError,
	})
}

// GetUserUpstream returns the stored upstream aggregator provisioning response
// and credentials for an agent account (admin-only).
func (uc *UserController) GetUserUpstream(c *gin.Context) {
	if uc.DB == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database not configured"})
		return
	}
	targetID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid user id"})
		return
	}

	user, err := models.FindUserByID(c.Request.Context(), uc.DB, targetID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load user"})
		return
	}
	if user == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "user not found"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"user_id":             user.ID,
		"name":                user.Name,
		"synced":              user.UpstreamMemberID != "",
		"upstream_member_id":  user.UpstreamMemberID,
		"upstream_username":   user.UpstreamUsername,
		"upstream_public_key": user.UpstreamPublicKey,
		"upstream_access_key": user.UpstreamAccessKey,
		"upstream_sync_error": user.UpstreamSyncError,
		"upstream_response":   user.UpstreamResponse,
	})
}

func (uc *UserController) DeleteUser(c *gin.Context) {
	targetID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid user id"})
		return
	}

	if err := uc.Service.DeleteUser(c.Request.Context(), middleware.CurrentUser(c), targetID); err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}

	c.JSON(http.StatusOK, gin.H{"deleted": true, "id": targetID})
}

type setUserPasswordRequest struct {
	Password string `json:"password" binding:"required,min=6"`
}

func (uc *UserController) SetPassword(c *gin.Context) {
	targetID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid user id"})
		return
	}
	var req setUserPasswordRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "password must be at least 6 characters"})
		return
	}
	if err := uc.Service.SetUserPassword(c.Request.Context(), middleware.CurrentUser(c), targetID, req.Password); err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "message": "password updated"})
}
