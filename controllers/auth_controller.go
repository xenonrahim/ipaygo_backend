package controllers

import (
	"net/http"
	"strconv"

	"backend/config"
	"backend/middleware"
	"backend/models"
	"backend/utils"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
)

type AuthController struct {
	Cfg  *config.Config
	Pool *pgxpool.Pool
}

type loginRequest struct {
	Email    string `json:"email" binding:"required,email"`
	Password string `json:"password" binding:"required"`
}

func (ac *AuthController) Login(c *gin.Context) {
	var req loginRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "valid email and password are required"})
		return
	}

	user, err := models.FindUserByEmail(c.Request.Context(), ac.Pool, req.Email)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	if user == nil || !utils.CheckPassword(user.PasswordHash, req.Password) {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid email or password"})
		return
	}
	if !user.IsActive {
		c.JSON(http.StatusForbidden, gin.H{"error": "account is inactive"})
		return
	}

	perms, err := models.GetRolePermissions(c.Request.Context(), ac.Pool, user.Role)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load permissions"})
		return
	}

	token, err := utils.GenerateToken(ac.Cfg.JWTSecret, user.ID, user.Email, user.Role)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to generate token"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"token":       token,
		"user":        user,
		"permissions": perms,
	})
}

func (ac *AuthController) Me(c *gin.Context) {
	user := middleware.CurrentUser(c)
	perms := middleware.CurrentPermissions(c)

	c.JSON(http.StatusOK, gin.H{
		"user":        user,
		"permissions": perms,
	})
}

// Impersonate lets an admin obtain a session token for another user, so they
// can enter any panel directly from the admin console ("Login as").
func (ac *AuthController) Impersonate(c *gin.Context) {
	actor := middleware.CurrentUser(c)
	if actor == nil || actor.Role != models.RoleAdmin {
		c.JSON(http.StatusForbidden, gin.H{"error": "only admins can sign in as another user"})
		return
	}

	targetID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid user id"})
		return
	}

	target, err := models.FindUserByID(c.Request.Context(), ac.Pool, targetID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	if target == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "user not found"})
		return
	}
	if !target.IsActive {
		c.JSON(http.StatusForbidden, gin.H{"error": "account is inactive"})
		return
	}

	perms, err := models.GetRolePermissions(c.Request.Context(), ac.Pool, target.Role)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load permissions"})
		return
	}

	token, err := utils.GenerateToken(ac.Cfg.JWTSecret, target.ID, target.Email, target.Role)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to generate token"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"token":       token,
		"user":        target,
		"permissions": perms,
	})
}
