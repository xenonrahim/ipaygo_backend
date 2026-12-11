package routes

import (
	"context"
	"net/http"
	"time"

	"backend/config"
	"backend/controllers"
	"backend/middleware"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
)

func SetupRouter(cfg *config.Config, pool *pgxpool.Pool) *gin.Engine {
	router := gin.Default()
	router.Use(middleware.CORS(cfg.CORSAllowedOrigins))

	router.GET("/ping", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"message": "pong"})
	})

	router.GET("/health", func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
		defer cancel()

		if err := pool.Ping(ctx); err != nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{
				"status":   "error",
				"database": "disconnected",
				"error":    err.Error(),
			})
			return
		}
		c.JSON(http.StatusOK, gin.H{
			"status":   "ok",
			"database": "connected",
		})
	})

	authCtrl := &controllers.AuthController{Cfg: cfg, Pool: pool}
	userCtrl := &controllers.UserController{Pool: pool}
	roleCtrl := &controllers.RoleController{Pool: pool}

	api := router.Group("/api")
	{
		api.POST("/auth/login", authCtrl.Login)

		protected := api.Group("")
		protected.Use(middleware.AuthRequired(cfg, pool))
		{
			protected.GET("/auth/me", authCtrl.Me)

			protected.GET("/users", middleware.RequireAnyPermission("users:read", "agents:read"), userCtrl.ListUsers)
			protected.POST("/users", middleware.RequireAnyPermission("users:create", "agents:manage"), userCtrl.CreateUser)
			protected.PATCH("/users/:id/status", middleware.RequireAnyPermission("users:update", "agents:manage"), userCtrl.UpdateStatus)
			protected.GET("/partners/:id/agents", middleware.RequireAnyPermission("users:read", "agents:read"), userCtrl.ListPartnerAgents)

			protected.POST("/users/:id/impersonate", middleware.RequireAnyPermission("users:read"), authCtrl.Impersonate)

			protected.GET("/roles", middleware.RequireAnyPermission("roles:read"), roleCtrl.ListRoles)
			protected.PUT("/roles/:role/permissions", middleware.RequireAnyPermission("roles:manage"), roleCtrl.UpdateRolePermissions)
		}
	}

	return router
}
