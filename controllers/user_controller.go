package controllers

import (
	"net/http"
	"strconv"
	"strings"

	"backend/middleware"
	"backend/models"
	"backend/utils"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type UserController struct {
	DB *gorm.DB
}

type createUserRequest struct {
	Name      string `json:"name" binding:"required"`
	Email     string `json:"email" binding:"required,email"`
	Password  string `json:"password" binding:"required,min=6"`
	Role      string `json:"role" binding:"required"`
	PartnerID *int64 `json:"partner_id"`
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
	currentUser := middleware.CurrentUser(c)
	roleFilter := c.Query("role")
	var partnerID *int64

	if currentUser.Role == models.RolePartner {
		// Partners can only list their own agents.
		pid := currentUser.ID
		partnerID = &pid
		roleFilter = models.RoleAgent
	} else if pidStr := c.Query("partner_id"); pidStr != "" {
		pid, err := strconv.ParseInt(pidStr, 10, 64)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid partner_id"})
			return
		}
		partnerID = &pid
	}

	users, err := models.ListUsers(c.Request.Context(), uc.DB, roleFilter, partnerID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to fetch users"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"users": users})
}

func (uc *UserController) CreateUser(c *gin.Context) {
	currentUser := middleware.CurrentUser(c)
	var req createUserRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	if !models.IsValidRole(req.Role) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid role"})
		return
	}

	partnerID := req.PartnerID
	if currentUser.Role == models.RolePartner {
		if req.Role != models.RoleAgent {
			c.JSON(http.StatusForbidden, gin.H{"error": "partners can only create agent accounts"})
			return
		}
		pid := currentUser.ID
		partnerID = &pid
	} else if req.Role == models.RoleAgent {
		if partnerID == nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "partner_id is required when creating an agent"})
			return
		}
		partner, err := models.FindUserByID(c.Request.Context(), uc.DB, *partnerID)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to validate partner"})
			return
		}
		if partner == nil || partner.Role != models.RolePartner {
			c.JSON(http.StatusBadRequest, gin.H{"error": "partner_id must reference a valid partner"})
			return
		}
	} else {
		partnerID = nil
	}

	hash, err := utils.HashPassword(req.Password)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to hash password"})
		return
	}

	user, err := models.CreateUser(c.Request.Context(), uc.DB, req.Name, strings.ToLower(req.Email), hash, req.Role, partnerID)
	if err != nil {
		if strings.Contains(err.Error(), "duplicate key") {
			c.JSON(http.StatusConflict, gin.H{"error": "email already exists"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to create user"})
		return
	}

	c.JSON(http.StatusCreated, gin.H{"user": user})
}

func (uc *UserController) UpdateStatus(c *gin.Context) {
	currentUser := middleware.CurrentUser(c)
	targetID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid user id"})
		return
	}

	if targetID == currentUser.ID {
		c.JSON(http.StatusBadRequest, gin.H{"error": "cannot change your own active status"})
		return
	}

	target, err := models.FindUserByID(c.Request.Context(), uc.DB, targetID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	if target == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "user not found"})
		return
	}

	if currentUser.Role == models.RolePartner {
		if target.PartnerID == nil || *target.PartnerID != currentUser.ID {
			c.JSON(http.StatusForbidden, gin.H{"error": "you can only manage your own agents"})
			return
		}
	}

	var req updateStatusRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
		return
	}

	updated, err := models.UpdateUserStatus(c.Request.Context(), uc.DB, targetID, req.IsActive)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to update user status"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"user": updated})
}

// GetUser returns a single account by id (scoped for partners to their agents).
func (uc *UserController) GetUser(c *gin.Context) {
	currentUser := middleware.CurrentUser(c)
	targetID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid user id"})
		return
	}
	target, err := models.FindUserByID(c.Request.Context(), uc.DB, targetID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	if target == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "user not found"})
		return
	}
	if currentUser.Role == models.RolePartner {
		if target.ID != currentUser.ID && (target.PartnerID == nil || *target.PartnerID != currentUser.ID) {
			c.JSON(http.StatusForbidden, gin.H{"error": "you can only view your own agents"})
			return
		}
	}
	c.JSON(http.StatusOK, gin.H{"user": target})
}

// UpdateUser applies a partial profile update (name, role, partner, status).
func (uc *UserController) UpdateUser(c *gin.Context) {
	currentUser := middleware.CurrentUser(c)
	targetID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid user id"})
		return
	}

	target, err := models.FindUserByID(c.Request.Context(), uc.DB, targetID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	if target == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "user not found"})
		return
	}

	// Partners may only edit their own agents.
	if currentUser.Role == models.RolePartner {
		if target.PartnerID == nil || *target.PartnerID != currentUser.ID {
			c.JSON(http.StatusForbidden, gin.H{"error": "you can only manage your own agents"})
			return
		}
	}

	var req updateUserRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
		return
	}

	fields := map[string]any{}
	if req.Name != nil {
		name := strings.TrimSpace(*req.Name)
		if name == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "name cannot be empty"})
			return
		}
		fields["name"] = name
	}

	// Role / partner changes are admin-only.
	newRole := target.Role
	if req.Role != nil && *req.Role != target.Role {
		if currentUser.Role != models.RoleAdmin {
			c.JSON(http.StatusForbidden, gin.H{"error": "only admins can change a role"})
			return
		}
		if !models.IsValidRole(*req.Role) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid role"})
			return
		}
		newRole = *req.Role
		fields["role"] = newRole
	}

	if req.PartnerID != nil && currentUser.Role != models.RoleAdmin {
		c.JSON(http.StatusForbidden, gin.H{"error": "only admins can reassign a partner"})
		return
	}

	// Resolve the effective partner assignment.
	if newRole == models.RoleAgent {
		var partnerID *int64
		if req.PartnerID != nil {
			partnerID = req.PartnerID
		} else {
			partnerID = target.PartnerID
		}
		if partnerID == nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "an agent must have a partner"})
			return
		}
		partner, err := models.FindUserByID(c.Request.Context(), uc.DB, *partnerID)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to validate partner"})
			return
		}
		if partner == nil || partner.Role != models.RolePartner {
			c.JSON(http.StatusBadRequest, gin.H{"error": "partner_id must reference a valid partner"})
			return
		}
		fields["partner_id"] = *partnerID
	} else if req.Role != nil || req.PartnerID != nil {
		// Non-agent roles never carry a partner.
		fields["partner_id"] = nil
	}

	if req.IsActive != nil {
		if targetID == currentUser.ID {
			c.JSON(http.StatusBadRequest, gin.H{"error": "cannot change your own active status"})
			return
		}
		fields["is_active"] = *req.IsActive
	}

	updated, err := models.UpdateUserFields(c.Request.Context(), uc.DB, targetID, fields)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to update user"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"user": updated})
}

func (uc *UserController) ListPartnerAgents(c *gin.Context) {
	currentUser := middleware.CurrentUser(c)
	partnerID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid partner id"})
		return
	}

	if currentUser.Role == models.RolePartner && currentUser.ID != partnerID {
		c.JSON(http.StatusForbidden, gin.H{"error": "cannot view agents of another partner"})
		return
	}

	agents, err := models.ListUsers(c.Request.Context(), uc.DB, models.RoleAgent, &partnerID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to fetch partner agents"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"agents": agents})
}
