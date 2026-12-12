package controllers

import (
	"net/http"
	"strconv"

	"backend/middleware"
	"backend/services"

	"github.com/gin-gonic/gin"
)

type AuthController struct {
	Service *services.AuthService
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
