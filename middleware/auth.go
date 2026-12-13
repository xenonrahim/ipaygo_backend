package middleware

import (
	"context"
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
		user, perms, status, msg := AuthenticateToken(c.Request.Context(), cfg, db, tokenStr)
		if user == nil {
			c.AbortWithStatusJSON(status, gin.H{"error": msg})
			return
		}

		c.Set(ContextUserKey, user)
		c.Set(ContextPermissionsKey, perms)
		c.Next()
	}
}

// AuthenticateToken validates a session JWT and returns the live user and its
// permissions. On failure user is nil and status/msg describe the error.
func AuthenticateToken(ctx context.Context, cfg *config.Config, db *gorm.DB, tokenStr string) (*models.User, []string, int, string) {
	claims, err := utils.ParseToken(cfg.JWTSecret, strings.TrimSpace(tokenStr))
	if err != nil {
		return nil, nil, http.StatusUnauthorized, "invalid or expired token"
	}
	user, err := models.FindUserByID(ctx, db, claims.UserID)
	if err != nil || user == nil || !user.IsActive || claims.TokenVersion != user.TokenVersion {
		return nil, nil, http.StatusUnauthorized, "user not found, inactive, or session invalidated"
	}
	perms, err := models.GetRolePermissions(ctx, db, user.Role)
	if err != nil {
		return nil, nil, http.StatusInternalServerError, "failed to load permissions"
	}
	return user, perms, http.StatusOK, ""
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
