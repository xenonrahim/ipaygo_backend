package routes

import (
	"context"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"backend/config"
	"backend/controllers"
	"backend/middleware"
	"backend/services"
	"backend/utils"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func SetupRouter(cfg *config.Config, db *gorm.DB) *gin.Engine {
	// GIN_MODE may come from .env (loaded after gin's own init), so apply it here.
	switch m := strings.ToLower(strings.TrimSpace(os.Getenv("GIN_MODE"))); m {
	case gin.ReleaseMode, gin.DebugMode, gin.TestMode:
		gin.SetMode(m)
	}
	router := gin.Default()
	// gin trusts every proxy by default, which lets any client spoof its IP via
	// X-Forwarded-For. Only the proxies configured in TRUSTED_PROXIES are trusted.
	if err := router.SetTrustedProxies(cfg.TrustedProxies); err != nil {
		log.Fatalf("invalid TRUSTED_PROXIES: %v", err)
	}
	if cfg.TrustedPlatform == "cloudflare" {
		router.TrustedPlatform = gin.PlatformCloudflare
	}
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

	wsHub := utils.NewWSHub()
	authSvc := &services.AuthService{Cfg: cfg, DB: db}
	userSvc := &services.UserService{DB: db}
	roleSvc := &services.RoleService{DB: db}
	balanceSvc := &services.BalanceService{DB: db, Hub: wsHub}
	mfsSvc := &services.MFSService{DB: db}
	chargeSvc := &services.ChargeService{DB: db}

	authCtrl := &controllers.AuthController{Service: authSvc, DB: db, Hub: wsHub}
	userCtrl := &controllers.UserController{Service: userSvc, DB: db, Hub: wsHub}
	roleCtrl := &controllers.RoleController{Service: roleSvc}
	balanceCtrl := &controllers.BalanceController{Service: balanceSvc, DB: db, Hub: wsHub, Cfg: cfg}
	mfsCtrl := &controllers.MFSController{Service: mfsSvc}
	chargeCtrl := &controllers.ChargeController{Service: chargeSvc}
	rateLimitCtrl := &controllers.RateLimitController{DB: db}
	envCtrl := &controllers.EnvironmentController{DB: db}
	gatewayCtrl := &controllers.GatewayController{DB: db, Hub: wsHub}
	brandCtrl := &controllers.BrandController{DB: db}
	noticeCtrl := &controllers.NoticeController{DB: db}
	userNotifCtrl := &controllers.UserNotificationController{DB: db}
	smtpCtrl := &controllers.SMTPController{DB: db}
	developerCtrl := &controllers.DeveloperController{DB: db}
	paymentCtrl := &controllers.PaymentController{DB: db, Hub: wsHub, Balance: balanceSvc}
	cronCtrl := &controllers.CronController{DB: db, Payment: paymentCtrl}
	paymentCtrl.StartExpirySweeper(context.Background())

	api := router.Group("/api")
	api.Use(func(c *gin.Context) {
		c.Header("Cache-Control", "no-store, no-cache, must-revalidate")
		c.Next()
	})
	api.Use(middleware.RateLimitAndIPBlock(db))
	{
		api.POST("/auth/login", authCtrl.Login)
		api.POST("/auth/register", authCtrl.Register)
		api.POST("/auth/forgot-password", authCtrl.ForgotPassword)
		api.POST("/auth/reset-password", authCtrl.ResetPassword)
		api.GET("/auth/partners", authCtrl.PublicPartners)
		api.GET("/auth/ip-info", authCtrl.ClientIPInfo)
		api.GET("/brand-settings", brandCtrl.GetBrandSettings)
		api.GET("/environment", envCtrl.GetEnvironment)

		// Public hosted checkout session & WebSocket status stream
		api.POST("/payments/demo", paymentCtrl.DemoInitiate)
		api.GET("/payments/session/:token", paymentCtrl.GetSession)
		api.POST("/payments/session/:token/select", paymentCtrl.SelectSessionChannel)
		api.POST("/payments/session/:token/sender", paymentCtrl.UpdateSessionSender)
		api.POST("/payments/session/:token/submit", paymentCtrl.SubmitSession)
		api.POST("/payments/session/:token/cancel", paymentCtrl.CancelSession)
		api.POST("/payments/session/:token/expire", paymentCtrl.ExpireSession)
		api.POST("/developers/verify", developerCtrl.VerifyKey)
		api.GET("/ws/payments/:token", paymentCtrl.StreamWS)

		// Host-to-Host (H2H) Merchant Payment API (authenticated via X-API-Key)
		h2h := api.Group("/h2h")
		{
			h2h.GET("/methods", paymentCtrl.H2HListMethods)
			h2h.GET("/balance", paymentCtrl.H2HGetBalance)
			h2h.GET("/rate-limits", rateLimitCtrl.GetRateLimits)
			h2h.GET("/transactions", paymentCtrl.H2HListTransactions)
			h2h.POST("/payments/initiate", paymentCtrl.H2HInitiate)
			h2h.POST("/checkout/create", paymentCtrl.H2HCreateCheckoutLink)
			h2h.POST("/gateway/create", paymentCtrl.H2HCreateCheckoutLink)
			h2h.POST("/payments/update", paymentCtrl.H2HSubmit)
			h2h.PATCH("/payments/update", paymentCtrl.H2HSubmit)
			h2h.POST("/payments/:token/update", paymentCtrl.H2HSubmit)
			h2h.POST("/payments/submit", paymentCtrl.H2HSubmit)
			h2h.POST("/payments/:token/submit", paymentCtrl.H2HSubmit)
			h2h.GET("/payments/:token", paymentCtrl.H2HGetSession)
			h2h.POST("/withdrawals", paymentCtrl.H2HCreateWithdrawal)
			h2h.GET("/transactions/:reference", paymentCtrl.H2HGetTransactionStatus)
		}
		api.GET("/ws/transactions", balanceCtrl.StreamTransactionsWS)
		api.POST("/gateway/webhook", gatewayCtrl.ReceiveAggregatorWebhook)
		api.POST("/gateway/webhook/:code", gatewayCtrl.ReceiveAggregatorWebhook)

		protected := api.Group("")
		protected.Use(middleware.AuthRequired(cfg, db))
		{
			protected.GET("/auth/me", authCtrl.Me)
			protected.POST("/auth/refresh", authCtrl.Refresh)
			protected.GET("/auth/my-charges", chargeCtrl.ListMyEffectiveCharges)
			protected.PATCH("/auth/profile", authCtrl.UpdateProfile)
			protected.POST("/auth/change-password", authCtrl.ChangePassword)
			protected.PUT("/auth/kyc", authCtrl.SubmitKYC)

			protected.GET("/users", middleware.RequireAnyPermission("users:read", "agents:read"), userCtrl.ListUsers)
			protected.POST("/users", middleware.RequireAnyPermission("users:create", "agents:manage"), userCtrl.CreateUser)
			protected.GET("/users/:id", middleware.RequireAnyPermission("users:read", "agents:read"), userCtrl.GetUser)
			protected.PATCH("/users/:id", middleware.RequireAnyPermission("users:update", "agents:manage"), userCtrl.UpdateUser)
			protected.PATCH("/users/:id/status", middleware.RequireAnyPermission("users:update", "agents:manage"), userCtrl.UpdateStatus)
			protected.PATCH("/users/:id/kyc", middleware.RequireAnyPermission("users:update"), userCtrl.ReviewKYC)
			protected.PUT("/users/:id/password", middleware.RequireAnyPermission("users:update"), userCtrl.SetPassword)
			protected.GET("/users/:id/upstream", middleware.RequireAnyPermission("roles:manage", "balance:manage"), userCtrl.GetUserUpstream)
			protected.POST("/users/:id/sync-upstream", middleware.RequireAnyPermission("users:update", "agents:manage"), userCtrl.SyncUserUpstream)
			protected.DELETE("/users/:id", middleware.RequireAnyPermission("users:delete"), userCtrl.DeleteUser)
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
			protected.POST("/transactions/bulk-reject", middleware.RequireAnyPermission("transactions:approve"), balanceCtrl.BulkReject)
			protected.POST("/transactions/:id/reverse", middleware.RequireAnyPermission("transactions:approve"), balanceCtrl.Reverse)
			protected.PATCH("/transactions/:id/trx-id", middleware.RequireAnyPermission("transactions:approve"), balanceCtrl.UpdateTrxID)
			protected.POST("/transactions/:id/reverify", middleware.RequireAnyPermission("transactions:approve"), balanceCtrl.ReverifyTransaction)
			protected.POST("/transactions/:id/retry", middleware.RequireAnyPermission("transactions:approve"), balanceCtrl.RetryWithdrawal)

			// Ledger reads
			protected.GET("/users/:id/transactions", middleware.RequireAnyPermission("transactions:read", "balance:manage"), balanceCtrl.ListUserTransactions)
			protected.GET("/transactions", middleware.RequireAnyPermission("transactions:read"), balanceCtrl.ListTransactions)
			protected.GET("/transactions/:id/details", middleware.RequireAnyPermission("transactions:read"), balanceCtrl.GetTransactionDetails)

			// MFS cash points (agent/partner mobile-money numbers) & provider settings
			protected.GET("/mfs/providers", mfsCtrl.ListProviders)
			protected.PUT("/mfs/providers/:code", middleware.RequireAnyPermission("roles:manage", "balance:manage"), mfsCtrl.UpsertProvider)
			protected.GET("/mfs", middleware.RequireAnyPermission("users:read", "agents:read", "transactions:read"), mfsCtrl.ListAll)
			protected.GET("/users/:id/mfs", mfsCtrl.List)
			protected.POST("/users/:id/mfs", mfsCtrl.Add)
			protected.GET("/mfs/lookup", middleware.RequireAnyPermission("transactions:create", "transactions:read"), mfsCtrl.Lookup)
			protected.GET("/mfs/:id/balance", mfsCtrl.CheckBalance)
			protected.GET("/mfs/:id/status", mfsCtrl.CheckStatus)
			protected.GET("/mfs/:id/history", mfsCtrl.GetHistory)
			protected.POST("/mfs/:id/transfer", middleware.RequireAnyPermission("balance:manage", "roles:manage", "transactions:approve"), mfsCtrl.TransferTransaction)
			protected.POST("/mfs/:id/cash-out", middleware.RequireAnyPermission("balance:manage", "roles:manage", "transactions:approve"), mfsCtrl.CashOut)
			protected.PATCH("/mfs/:id", mfsCtrl.Toggle)
			protected.PATCH("/mfs/:id/limits", mfsCtrl.UpdateLimits)
			protected.DELETE("/mfs/:id", mfsCtrl.Delete)

			// System Rate Limiting & Environment (Admin)
			protected.GET("/system/rate-limits", middleware.RequireAnyPermission("roles:manage", "balance:manage"), rateLimitCtrl.GetRateLimits)
			protected.PUT("/system/rate-limits", middleware.RequireAnyPermission("roles:manage", "balance:manage"), rateLimitCtrl.SaveRateLimits)
			protected.GET("/system/blocked-ips", middleware.RequireAnyPermission("roles:manage", "balance:manage"), rateLimitCtrl.ListBlockedIPs)
			protected.POST("/system/blocked-ips", middleware.RequireAnyPermission("roles:manage", "balance:manage"), rateLimitCtrl.BlockIP)
			protected.DELETE("/system/blocked-ips", middleware.RequireAnyPermission("roles:manage", "balance:manage"), rateLimitCtrl.UnblockAllIPs)
			protected.DELETE("/system/blocked-ips/:id", middleware.RequireAnyPermission("roles:manage", "balance:manage"), rateLimitCtrl.UnblockIP)
			protected.GET("/system/whitelisted-ips", middleware.RequireAnyPermission("roles:manage", "balance:manage"), rateLimitCtrl.ListWhitelistedIPs)
			protected.POST("/system/whitelisted-ips", middleware.RequireAnyPermission("roles:manage", "balance:manage"), rateLimitCtrl.WhitelistIP)
			protected.DELETE("/system/whitelisted-ips/:id", middleware.RequireAnyPermission("roles:manage", "balance:manage"), rateLimitCtrl.RemoveWhitelistedIP)
			protected.GET("/system/payment-ips", middleware.RequireAnyPermission("roles:manage", "balance:manage"), rateLimitCtrl.ListPaymentIPs)
			protected.GET("/system/environment", envCtrl.GetEnvironment)
			protected.PUT("/system/environment", middleware.RequireAnyPermission("roles:manage", "balance:manage"), envCtrl.SaveEnvironment)
			protected.GET("/system/cron-jobs", middleware.RequireAnyPermission("roles:manage", "balance:manage"), cronCtrl.ListCronJobs)
			protected.PUT("/system/cron-jobs/:id", middleware.RequireAnyPermission("roles:manage", "balance:manage"), cronCtrl.UpdateCronJob)
			protected.POST("/system/cron-jobs/:id/run", middleware.RequireAnyPermission("roles:manage", "balance:manage"), cronCtrl.RunCronJob)
			protected.GET("/system/smtp", middleware.RequireAnyPermission("roles:manage", "balance:manage"), smtpCtrl.GetSMTPSettings)
			protected.PUT("/system/smtp", middleware.RequireAnyPermission("roles:manage", "balance:manage"), smtpCtrl.SaveSMTPSettings)
			protected.POST("/system/smtp/test", middleware.RequireAnyPermission("roles:manage", "balance:manage"), smtpCtrl.TestSMTPSettings)

			// Gateway & Aggregators (Admin)
			protected.GET("/gateway/aggregators", middleware.RequireAnyPermission("roles:manage", "balance:manage"), gatewayCtrl.GetGatewayState)
			protected.POST("/gateway/aggregators", middleware.RequireAnyPermission("roles:manage", "balance:manage"), gatewayCtrl.CreateAggregator)
			protected.PATCH("/gateway/aggregators/:id", middleware.RequireAnyPermission("roles:manage", "balance:manage"), gatewayCtrl.UpdateAggregator)
			protected.DELETE("/gateway/aggregators/:id", middleware.RequireAnyPermission("roles:manage", "balance:manage"), gatewayCtrl.DeleteAggregator)
			protected.POST("/gateway/aggregators/:id/test", middleware.RequireAnyPermission("roles:manage", "balance:manage"), gatewayCtrl.TestAggregator)
			protected.POST("/gateway/aggregators/:id/webhook", middleware.RequireAnyPermission("roles:manage", "balance:manage"), gatewayCtrl.ConfigureAggregatorWebhook)
			protected.GET("/gateway/webhook-logs", middleware.RequireAnyPermission("roles:manage", "balance:manage"), gatewayCtrl.ListUpstreamWebhookLogs)
			protected.DELETE("/gateway/webhook-logs", middleware.RequireAnyPermission("roles:manage", "balance:manage"), gatewayCtrl.ClearUpstreamWebhookLogs)
			protected.GET("/gateway/error-logs", middleware.RequireAnyPermission("roles:manage", "balance:manage"), gatewayCtrl.ListUpstreamErrorLogs)
			protected.DELETE("/gateway/error-logs/:id", middleware.RequireAnyPermission("roles:manage", "balance:manage"), gatewayCtrl.DeleteUpstreamErrorLog)
			protected.DELETE("/gateway/error-logs", middleware.RequireAnyPermission("roles:manage", "balance:manage"), gatewayCtrl.ClearUpstreamErrorLogs)
			protected.GET("/gateway/history-entries", middleware.RequireAnyPermission("roles:manage", "balance:manage"), gatewayCtrl.ListUpstreamHistoryEntries)
			protected.POST("/gateway/history-entries/sync", middleware.RequireAnyPermission("roles:manage", "balance:manage"), gatewayCtrl.SyncUpstreamHistoryEntries)
			protected.PUT("/gateway/routing", middleware.RequireAnyPermission("roles:manage", "balance:manage"), gatewayCtrl.SaveGatewayRouting)
			protected.PUT("/brand-settings", middleware.RequireAnyPermission("roles:manage", "balance:manage"), brandCtrl.SaveBrandSettings)

			// Admin Notices / Announcements
			protected.GET("/notices", noticeCtrl.ListNotices)
			protected.POST("/notices", middleware.RequireAnyPermission("roles:manage", "balance:manage"), noticeCtrl.CreateNotice)
			protected.PATCH("/notices/:id", middleware.RequireAnyPermission("roles:manage", "balance:manage"), noticeCtrl.UpdateNotice)
			protected.DELETE("/notices/:id", middleware.RequireAnyPermission("roles:manage", "balance:manage"), noticeCtrl.DeleteNotice)

			// Per-user real-time notifications (admin approval alerts, merchant updates)
			protected.GET("/user-notifications", userNotifCtrl.List)
			protected.POST("/user-notifications/:id/read", userNotifCtrl.MarkRead)
			protected.POST("/user-notifications/read-all", userNotifCtrl.MarkAllRead)
			protected.DELETE("/user-notifications", userNotifCtrl.ClearAll)

			// Merchant / User Developer Config & Payment Initiation
			protected.GET("/developers/config", developerCtrl.GetDeveloperConfig)
			protected.PUT("/developers/config", developerCtrl.SaveDeveloperConfig)
			protected.POST("/developers/webhooks/test", developerCtrl.TestWebhook)
			protected.GET("/developers/rate-limits", rateLimitCtrl.GetRateLimits)
			protected.GET("/developers/sandbox-transactions", developerCtrl.ListSandboxTransactions)
			protected.DELETE("/developers/sandbox-transactions", developerCtrl.ClearSandboxTransactions)
			protected.POST("/payments/initiate", middleware.RequireAnyPermission("transactions:create"), paymentCtrl.Initiate)

			protected.GET("/roles", middleware.RequireAnyPermission("roles:read"), roleCtrl.ListRoles)
			protected.POST("/roles", middleware.RequireAnyPermission("roles:manage"), roleCtrl.CreateRole)
			protected.PATCH("/roles/:role", middleware.RequireAnyPermission("roles:manage"), roleCtrl.UpdateRole)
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
			protected.GET("/charges/profit", middleware.RequireAnyPermission("balance:manage", "roles:manage"), chargeCtrl.ProfitSummary)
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
