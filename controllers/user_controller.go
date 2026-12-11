package controllers

import (
	"net/http"
	"strconv"
	"strings"

	"backend/middleware"
	"backend/models"
	"backend/utils"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
)

type UserController struct {
	Pool *pgxpool.Pool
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

	users, err := models.ListUsers(c.Request.Context(), uc.Pool, roleFilter, partnerID)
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
		partner, err := models.FindUserByID(c.Request.Context(), uc.Pool, *partnerID)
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

	user, err := models.CreateUser(c.Request.Context(), uc.Pool, req.Name, strings.ToLower(req.Email), hash, req.Role, partnerID)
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

	target, err := models.FindUserByID(c.Request.Context(), uc.Pool, targetID)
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

	updated, err := models.UpdateUserStatus(c.Request.Context(), uc.Pool, targetID, req.IsActive)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to update user status"})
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

	agents, err := models.ListUsers(c.Request.Context(), uc.Pool, models.RoleAgent, &partnerID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to fetch partner agents"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"agents": agents})
}
