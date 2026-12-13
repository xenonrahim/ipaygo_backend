package middleware

import (
	"net/http"
	"slices"
	"strings"

	"backend/config"
	"backend/models"
	"backend/utils"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

const (
	ContextUserKey        = "currentUser"
	ContextPermissionsKey = "currentPermissions"
)

func AuthRequired(cfg *config.Config, db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		authHeader := c.GetHeader("Authorization")
		if authHeader == "" || !strings.HasPrefix(authHeader, "Bearer ") {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "missing or invalid authorization header"})
			return
		}

		tokenStr := strings.TrimPrefix(authHeader, "Bearer ")
		claims, err := utils.ParseToken(cfg.JWTSecret, tokenStr)
		if err != nil {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "invalid or expired token"})
			return
		}

		user, err := models.FindUserByID(c.Request.Context(), db, claims.UserID)
		if err != nil || user == nil || !user.IsActive || claims.TokenVersion != user.TokenVersion {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "user not found, inactive, or session invalidated"})
			return
		}

		perms, err := models.GetRolePermissions(c.Request.Context(), db, user.Role)
		if err != nil {
			c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "failed to load permissions"})
			return
		}

		c.Set(ContextUserKey, user)
		c.Set(ContextPermissionsKey, perms)
		c.Next()
	}
}

func RequireAnyPermission(required ...string) gin.HandlerFunc {
	return func(c *gin.Context) {
		raw, exists := c.Get(ContextPermissionsKey)
		if !exists {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "permissions missing"})
			return
		}
		perms, _ := raw.([]string)
		for _, r := range required {
			if slices.Contains(perms, r) {
				c.Next()
				return
			}
		}
		c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "insufficient permissions"})
	}
}

func CurrentUser(c *gin.Context) *models.User {
	val, _ := c.Get(ContextUserKey)
	user, _ := val.(*models.User)
	return user
}

func CurrentPermissions(c *gin.Context) []string {
	val, _ := c.Get(ContextPermissionsKey)
	perms, _ := val.([]string)
	return perms
}
