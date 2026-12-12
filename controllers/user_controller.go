package controllers

import (
	"net/http"
	"strconv"

	"backend/middleware"
	"backend/services"

	"github.com/gin-gonic/gin"
)

type UserController struct {
	Service *services.UserService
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
		Name:      req.Name,
		Email:     req.Email,
		Password:  req.Password,
		Role:      req.Role,
		PartnerID: req.PartnerID,
	})
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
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
