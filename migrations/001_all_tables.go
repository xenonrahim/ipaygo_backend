package migrations

import (
	"backend/models"

	"gorm.io/gorm"
)

func init() {
	Register(Migration{
		Version: "20261214_000",
		Name:    "create_auth_rbac_tables",
		Up: func(tx *gorm.DB) error {
			return tx.AutoMigrate(
				&models.Role{},
				&models.Permission{},
				&models.User{},
				&models.PasswordResetToken{},
				&models.RolePermission{},
			)
		},
		Down: func(tx *gorm.DB) error {
			return tx.Migrator().DropTable(
				&models.RolePermission{},
				&models.PasswordResetToken{},
				&models.User{},
				&models.Permission{},
				&models.Role{},
			)
		},
	})

	Register(Migration{
		Version: "20261214_001",
		Name:    "create_ledger_mfs_tables",
		Up: func(tx *gorm.DB) error {
			return tx.AutoMigrate(
				&models.BalanceTransaction{},
				&models.MFSAccount{},
				&models.MFSProviderSetting{},
			)
		},
		Down: func(tx *gorm.DB) error {
			return tx.Migrator().DropTable(
				&models.MFSProviderSetting{},
				&models.MFSAccount{},
				&models.BalanceTransaction{},
			)
		},
	})

	Register(Migration{
		Version: "20261214_002",
		Name:    "create_charges_settings_tables",
		Up: func(tx *gorm.DB) error {
			return tx.AutoMigrate(
				&models.RoleCharge{},
				&models.RoleMFSCharge{},
				&models.UserMFSCharge{},
				&models.PlatformSetting{},
			)
		},
		Down: func(tx *gorm.DB) error {
			return tx.Migrator().DropTable(
				&models.PlatformSetting{},
				&models.UserMFSCharge{},
				&models.RoleMFSCharge{},
				&models.RoleCharge{},
			)
		},
	})

	Register(Migration{
		Version: "20261214_003",
		Name:    "create_security_notices_tables",
		Up: func(tx *gorm.DB) error {
			return tx.AutoMigrate(
				&models.BlockedIP{},
				&models.WhitelistedIP{},
				&models.Notice{},
				&models.UserNotification{},
			)
		},
		Down: func(tx *gorm.DB) error {
			return tx.Migrator().DropTable(
				&models.UserNotification{},
				&models.Notice{},
				&models.WhitelistedIP{},
				&models.BlockedIP{},
			)
		},
	})

	Register(Migration{
		Version: "20261214_004",
		Name:    "create_aggregator_developer_tables",
		Up: func(tx *gorm.DB) error {
			return tx.AutoMigrate(
				&models.Aggregator{},
				&models.UpstreamErrorLog{},
				&models.UpstreamWebhookLog{},
				&models.DeveloperConfig{},
			)
		},
		Down: func(tx *gorm.DB) error {
			return tx.Migrator().DropTable(
				&models.DeveloperConfig{},
				&models.UpstreamWebhookLog{},
				&models.UpstreamErrorLog{},
				&models.Aggregator{},
			)
		},
	})

	Register(Migration{
		Version: "20261214_005",
		Name:    "create_payment_sessions_table",
		Up: func(tx *gorm.DB) error {
			return tx.AutoMigrate(&models.PaymentSession{})
		},
		Down: func(tx *gorm.DB) error {
			return tx.Migrator().DropTable(&models.PaymentSession{})
		},
	})

	Register(Migration{
		Version: "20261214_006",
		Name:    "add_from_number_to_payment_sessions",
		Up: func(tx *gorm.DB) error {
			if !tx.Migrator().HasColumn(&models.PaymentSession{}, "from_number") {
				return tx.Migrator().AddColumn(&models.PaymentSession{}, "from_number")
			}
			return nil
		},
		Down: func(tx *gorm.DB) error {
			if tx.Migrator().HasColumn(&models.PaymentSession{}, "from_number") {
				return tx.Migrator().DropColumn(&models.PaymentSession{}, "from_number")
			}
			return nil
		},
	})

	Register(Migration{
		Version: "20261214_007",
		Name:    "create_sandbox_payment_sessions",
		Up: func(tx *gorm.DB) error {
			if !tx.Migrator().HasTable(&models.SandboxPaymentSession{}) {
				return tx.Migrator().CreateTable(&models.SandboxPaymentSession{})
			}
			return nil
		},
		Down: func(tx *gorm.DB) error {
			return tx.Migrator().DropTable(&models.SandboxPaymentSession{})
		},
	})

	Register(Migration{
		Version: "20261214_008",
		Name:    "add_kind_to_sandbox_payment_sessions",
		Up: func(tx *gorm.DB) error {
			if !tx.Migrator().HasColumn(&models.SandboxPaymentSession{}, "kind") {
				return tx.Migrator().AddColumn(&models.SandboxPaymentSession{}, "kind")
			}
			return nil
		},
		Down: func(tx *gorm.DB) error {
			if tx.Migrator().HasColumn(&models.SandboxPaymentSession{}, "kind") {
				return tx.Migrator().DropColumn(&models.SandboxPaymentSession{}, "kind")
			}
			return nil
		},
	})

	Register(Migration{
		Version: "20261214_009",
		Name:    "add_sandbox_balance_to_users",
		Up: func(tx *gorm.DB) error {
			if !tx.Migrator().HasColumn(&models.User{}, "sandbox_balance") {
				return tx.Migrator().AddColumn(&models.User{}, "sandbox_balance")
			}
			return nil
		},
		Down: func(tx *gorm.DB) error {
			if tx.Migrator().HasColumn(&models.User{}, "sandbox_balance") {
				return tx.Migrator().DropColumn(&models.User{}, "sandbox_balance")
			}
			return nil
		},
	})

	Register(Migration{
		Version: "20261215_001",
		Name:    "add_request_headers_to_upstream_error_logs",
		Up: func(tx *gorm.DB) error {
			if !tx.Migrator().HasColumn(&models.UpstreamErrorLog{}, "request_headers") {
				return tx.Migrator().AddColumn(&models.UpstreamErrorLog{}, "request_headers")
			}
			return nil
		},
		Down: func(tx *gorm.DB) error {
			if tx.Migrator().HasColumn(&models.UpstreamErrorLog{}, "request_headers") {
				return tx.Migrator().DropColumn(&models.UpstreamErrorLog{}, "request_headers")
			}
			return nil
		},
	})

	Register(Migration{
		Version: "20261215_002",
		Name:    "create_upstream_history_entries",
		Up: func(tx *gorm.DB) error {
			return tx.AutoMigrate(&models.UpstreamHistoryEntry{})
		},
		Down: func(tx *gorm.DB) error {
			return tx.Migrator().DropTable(&models.UpstreamHistoryEntry{})
		},
	})

	Register(Migration{
		Version: "20261215_003",
		Name:    "add_method_locked_to_payment_sessions",
		Up: func(tx *gorm.DB) error {
			if !tx.Migrator().HasColumn(&models.PaymentSession{}, "method_locked") {
				if err := tx.Migrator().AddColumn(&models.PaymentSession{}, "method_locked"); err != nil {
					return err
				}
			}
			if !tx.Migrator().HasColumn(&models.SandboxPaymentSession{}, "method_locked") {
				return tx.Migrator().AddColumn(&models.SandboxPaymentSession{}, "method_locked")
			}
			return nil
		},
		Down: func(tx *gorm.DB) error {
			if tx.Migrator().HasColumn(&models.PaymentSession{}, "method_locked") {
				_ = tx.Migrator().DropColumn(&models.PaymentSession{}, "method_locked")
			}
			if tx.Migrator().HasColumn(&models.SandboxPaymentSession{}, "method_locked") {
				_ = tx.Migrator().DropColumn(&models.SandboxPaymentSession{}, "method_locked")
			}
			return nil
		},
	})

	Register(Migration{
		Version: "20261215_004",
		Name:    "mfs_unique_number_provider_type",
		Up: func(tx *gorm.DB) error {
			_ = tx.Exec("DROP INDEX IF EXISTS idx_mfs_accounts_number").Error
			_ = tx.Exec("ALTER TABLE mfs_accounts DROP CONSTRAINT IF EXISTS uni_mfs_accounts_number").Error
			return tx.Exec("CREATE UNIQUE INDEX IF NOT EXISTS idx_mfs_num_prov_type ON mfs_accounts (number, provider, account_type)").Error
		},
		Down: func(tx *gorm.DB) error {
			return tx.Exec("DROP INDEX IF EXISTS idx_mfs_num_prov_type").Error
		},
	})

	Register(Migration{
		Version: "20261216_001",
		Name:    "add_client_country_and_ua_to_payment_sessions",
		Up: func(tx *gorm.DB) error {
			for _, col := range []string{"client_country", "user_agent"} {
				if !tx.Migrator().HasColumn(&models.PaymentSession{}, col) {
					if err := tx.Migrator().AddColumn(&models.PaymentSession{}, col); err != nil {
						return err
					}
				}
				if !tx.Migrator().HasColumn(&models.SandboxPaymentSession{}, col) {
					if err := tx.Migrator().AddColumn(&models.SandboxPaymentSession{}, col); err != nil {
						return err
					}
				}
			}
			return nil
		},
		Down: func(tx *gorm.DB) error {
			for _, col := range []string{"client_country", "user_agent"} {
				if tx.Migrator().HasColumn(&models.PaymentSession{}, col) {
					_ = tx.Migrator().DropColumn(&models.PaymentSession{}, col)
				}
				if tx.Migrator().HasColumn(&models.SandboxPaymentSession{}, col) {
					_ = tx.Migrator().DropColumn(&models.SandboxPaymentSession{}, col)
				}
			}
			return nil
		},
	})

	Register(Migration{
		Version: "20261216_002",
		Name:    "add_upstream_trace_and_from_number_to_balance_transactions",
		Up: func(tx *gorm.DB) error {
			for _, col := range []string{
				"from_number",
				"upstream_http_status",
				"upstream_curl",
				"upstream_request_body",
				"upstream_response_body",
			} {
				if !tx.Migrator().HasColumn(&models.BalanceTransaction{}, col) {
					if err := tx.Migrator().AddColumn(&models.BalanceTransaction{}, col); err != nil {
						return err
					}
				}
			}
			return nil
		},
		Down: func(tx *gorm.DB) error {
			for _, col := range []string{
				"from_number",
				"upstream_http_status",
				"upstream_curl",
				"upstream_request_body",
				"upstream_response_body",
			} {
				if tx.Migrator().HasColumn(&models.BalanceTransaction{}, col) {
					_ = tx.Migrator().DropColumn(&models.BalanceTransaction{}, col)
				}
			}
			return nil
		},
	})
}
