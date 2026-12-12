package routes

import (
	"context"
	"net/http"
	"time"

	"backend/config"
	"backend/controllers"
	"backend/middleware"
	"backend/services"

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

	authSvc := &services.AuthService{Cfg: cfg, DB: db}
	userSvc := &services.UserService{DB: db}
	roleSvc := &services.RoleService{DB: db}
	balanceSvc := &services.BalanceService{DB: db}
	mfsSvc := &services.MFSService{DB: db}
	chargeSvc := &services.ChargeService{DB: db}

	authCtrl := &controllers.AuthController{Service: authSvc}
	userCtrl := &controllers.UserController{Service: userSvc}
	roleCtrl := &controllers.RoleController{Service: roleSvc}
	balanceCtrl := &controllers.BalanceController{Service: balanceSvc}
	mfsCtrl := &controllers.MFSController{Service: mfsSvc}
	chargeCtrl := &controllers.ChargeController{Service: chargeSvc}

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

			// Deposit / withdrawal requests (merchant, partner, agent, admin).
			// Pass "draft": true (or ?draft=true) to park one without moving money.
			protected.POST("/users/:id/deposit", middleware.RequireAnyPermission("transactions:create"), balanceCtrl.RequestDeposit)
			protected.POST("/users/:id/withdraw", middleware.RequireAnyPermission("transactions:create"), balanceCtrl.RequestWithdrawal)

			// Partner funds (or claws back from) one of its own agents.
			protected.POST("/users/:id/transfer", middleware.RequireAnyPermission("balance:transfer", "balance:manage"), balanceCtrl.Transfer)

			// Draft handling (the draft's own author, or an admin)
			protected.PATCH("/transactions/:id", middleware.RequireAnyPermission("transactions:create", "transactions:approve"), balanceCtrl.UpdateDraft)
			protected.POST("/transactions/:id/submit", middleware.RequireAnyPermission("transactions:create", "transactions:approve"), balanceCtrl.SubmitDraft)
			protected.DELETE("/transactions/:id", middleware.RequireAnyPermission("transactions:create", "transactions:approve"), balanceCtrl.DeleteDraft)
			protected.POST("/transactions/:id/cancel", middleware.RequireAnyPermission("transactions:create", "transactions:approve"), balanceCtrl.Cancel)

			// Review actions (admin)
			protected.POST("/transactions/:id/approve", middleware.RequireAnyPermission("transactions:approve"), balanceCtrl.Approve)
			protected.POST("/transactions/:id/reject", middleware.RequireAnyPermission("transactions:approve"), balanceCtrl.Reject)
			protected.POST("/transactions/:id/reverse", middleware.RequireAnyPermission("transactions:approve"), balanceCtrl.Reverse)

			// Ledger reads
			protected.GET("/users/:id/transactions", middleware.RequireAnyPermission("transactions:read", "balance:manage"), balanceCtrl.ListUserTransactions)
			protected.GET("/transactions", middleware.RequireAnyPermission("transactions:read"), balanceCtrl.ListTransactions)

			// MFS cash points (agent/partner mobile-money numbers) & provider settings
			protected.GET("/mfs/providers", mfsCtrl.ListProviders)
			protected.PUT("/mfs/providers/:code", middleware.RequireAnyPermission("roles:manage", "balance:manage"), mfsCtrl.UpsertProvider)
			protected.GET("/mfs", middleware.RequireAnyPermission("users:read", "agents:read", "transactions:read"), mfsCtrl.ListAll)
			protected.GET("/users/:id/mfs", mfsCtrl.List)
			protected.POST("/users/:id/mfs", mfsCtrl.Add)
			protected.GET("/mfs/lookup", middleware.RequireAnyPermission("transactions:create", "transactions:read"), mfsCtrl.Lookup)
			protected.PATCH("/mfs/:id", mfsCtrl.Toggle)
			protected.DELETE("/mfs/:id", mfsCtrl.Delete)

			protected.GET("/roles", middleware.RequireAnyPermission("roles:read"), roleCtrl.ListRoles)
			protected.POST("/roles", middleware.RequireAnyPermission("roles:manage"), roleCtrl.CreateRole)
			protected.DELETE("/roles/:role", middleware.RequireAnyPermission("roles:manage"), roleCtrl.DeleteRole)
			protected.PUT("/roles/:role/permissions", middleware.RequireAnyPermission("roles:manage"), roleCtrl.UpdateRolePermissions)

			// Charges, commissions & admin profit
			protected.GET("/charges/defaults", middleware.RequireAnyPermission("roles:read", "balance:manage"), chargeCtrl.ListDefaults)
			protected.PUT("/charges/defaults/:role", middleware.RequireAnyPermission("roles:manage", "balance:manage"), chargeCtrl.UpdateRoleDefaults)
			protected.GET("/charges/mfs-defaults", middleware.RequireAnyPermission("roles:read", "balance:manage"), chargeCtrl.ListRoleMFSDefaults)
			protected.PUT("/charges/mfs-defaults", middleware.RequireAnyPermission("roles:manage", "balance:manage"), chargeCtrl.UpsertRoleMFSDefault)
			protected.DELETE("/charges/mfs-defaults", middleware.RequireAnyPermission("roles:manage", "balance:manage"), chargeCtrl.DeleteRoleMFSDefault)
			protected.PUT("/users/:id/charges", middleware.RequireAnyPermission("balance:manage", "users:update"), chargeCtrl.UpdateUserCharges)
			protected.GET("/users/:id/mfs-charges", middleware.RequireAnyPermission("users:read", "agents:read", "balance:manage"), chargeCtrl.ListUserMFSCharges)
			protected.PUT("/users/:id/mfs-charges", middleware.RequireAnyPermission("balance:manage", "users:update", "agents:read"), chargeCtrl.UpsertUserMFSCharge)
			protected.DELETE("/users/:id/mfs-charges", middleware.RequireAnyPermission("balance:manage", "users:update", "agents:read"), chargeCtrl.DeleteUserMFSCharge)
			protected.GET("/partners/:id/agent-mfs-charges", middleware.RequireAnyPermission("users:read", "agents:read", "balance:manage", "roles:manage"), chargeCtrl.ListPartnerAgentMFSCharges)
			protected.PUT("/partners/:id/agent-mfs-charges", middleware.RequireAnyPermission("roles:manage", "balance:manage", "users:update", "agents:read"), chargeCtrl.UpsertPartnerAgentMFSCharge)
			protected.DELETE("/partners/:id/agent-mfs-charges", middleware.RequireAnyPermission("roles:manage", "balance:manage", "users:update", "agents:read"), chargeCtrl.DeletePartnerAgentMFSCharge)
			protected.GET("/charges/profit", middleware.RequireAnyPermission("balance:manage", "transactions:read"), chargeCtrl.ProfitSummary)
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
