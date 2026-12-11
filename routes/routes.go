package routes

import (
	"context"
	"net/http"
	"time"

	"backend/config"
	"backend/controllers"
	"backend/middleware"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func SetupRouter(cfg *config.Config, db *gorm.DB) *gin.Engine {
	router := gin.Default()
	router.Use(middleware.CORS(cfg.CORSAllowedOrigins))

	router.GET("/ping", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"message": "pong"})
	})

	router.GET("/health", func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
		defer cancel()

		if err := sqlPing(ctx, db); err != nil {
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

	authCtrl := &controllers.AuthController{Cfg: cfg, DB: db}
	userCtrl := &controllers.UserController{DB: db}
	roleCtrl := &controllers.RoleController{DB: db}
	balanceCtrl := &controllers.BalanceController{DB: db}

	api := router.Group("/api")
	{
		api.POST("/auth/login", authCtrl.Login)

		protected := api.Group("")
		protected.Use(middleware.AuthRequired(cfg, db))
		{
			protected.GET("/auth/me", authCtrl.Me)

			protected.GET("/users", middleware.RequireAnyPermission("users:read", "agents:read"), userCtrl.ListUsers)
			protected.POST("/users", middleware.RequireAnyPermission("users:create", "agents:manage"), userCtrl.CreateUser)
			protected.GET("/users/:id", middleware.RequireAnyPermission("users:read", "agents:read"), userCtrl.GetUser)
			protected.PATCH("/users/:id", middleware.RequireAnyPermission("users:update", "agents:manage"), userCtrl.UpdateUser)
			protected.PATCH("/users/:id/status", middleware.RequireAnyPermission("users:update", "agents:manage"), userCtrl.UpdateStatus)
			protected.GET("/partners/:id/agents", middleware.RequireAnyPermission("users:read", "agents:read"), userCtrl.ListPartnerAgents)

			protected.POST("/users/:id/impersonate", middleware.RequireAnyPermission("users:read"), authCtrl.Impersonate)

			// Instant admin adjustment + credit limit
			protected.POST("/users/:id/balance", middleware.RequireAnyPermission("balance:manage"), balanceCtrl.AdjustBalance)
			protected.PUT("/users/:id/credit-limit", middleware.RequireAnyPermission("balance:manage"), balanceCtrl.SetCreditLimit)

			// Deposit / withdrawal requests (merchant, partner, agent, admin)
			protected.POST("/users/:id/deposit", middleware.RequireAnyPermission("transactions:create"), balanceCtrl.RequestDeposit)
			protected.POST("/users/:id/withdraw", middleware.RequireAnyPermission("transactions:create"), balanceCtrl.RequestWithdrawal)

			// Review actions (admin)
			protected.POST("/transactions/:id/approve", middleware.RequireAnyPermission("transactions:approve"), balanceCtrl.Approve)
			protected.POST("/transactions/:id/reject", middleware.RequireAnyPermission("transactions:approve"), balanceCtrl.Reject)
			protected.POST("/transactions/:id/reverse", middleware.RequireAnyPermission("transactions:approve"), balanceCtrl.Reverse)

			// Ledger reads
			protected.GET("/users/:id/transactions", middleware.RequireAnyPermission("transactions:read", "balance:manage"), balanceCtrl.ListUserTransactions)
			protected.GET("/transactions", middleware.RequireAnyPermission("transactions:read"), balanceCtrl.ListTransactions)

			protected.GET("/roles", middleware.RequireAnyPermission("roles:read"), roleCtrl.ListRoles)
			protected.PUT("/roles/:role/permissions", middleware.RequireAnyPermission("roles:manage"), roleCtrl.UpdateRolePermissions)
		}
	}

	return router
}

// sqlPing checks the underlying database connection for health probes.
func sqlPing(ctx context.Context, db *gorm.DB) error {
	sqlDB, err := db.DB()
	if err != nil {
		return err
	}
	return sqlDB.PingContext(ctx)
}
