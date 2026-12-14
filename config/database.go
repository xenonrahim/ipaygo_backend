package config

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"time"

	"backend/migrations"
	"backend/models"

	"golang.org/x/crypto/bcrypt"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

// ConnectDB opens a GORM connection backed by the pgx stdlib driver.
func ConnectDB(cfg *Config) (*gorm.DB, error) {
	db, err := gorm.Open(postgres.Open(cfg.DatabaseURL), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Warn),
	})
	if err != nil {
		return nil, fmt.Errorf("open gorm: %w", err)
	}

	sqlDB, err := db.DB()
	if err != nil {
		return nil, fmt.Errorf("get sql.DB: %w", err)
	}
	// Pool sizing. The old 20 open / 5 idle meant that under load most
	// connections were closed after each query and reopened for the next one
	// (an expensive Postgres handshake each time). Keep idle == open.
	maxOpen := envInt("DB_MAX_OPEN_CONNS", 50)
	sqlDB.SetMaxOpenConns(maxOpen)
	sqlDB.SetMaxIdleConns(envInt("DB_MAX_IDLE_CONNS", maxOpen))
	sqlDB.SetConnMaxLifetime(time.Hour)
	sqlDB.SetConnMaxIdleTime(10 * time.Minute)

	if err := models.RegisterCacheHooks(db); err != nil {
		return nil, fmt.Errorf("register cache hooks: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := sqlDB.PingContext(ctx); err != nil {
		return nil, fmt.Errorf("ping postgres: %w", err)
	}

	log.Printf("Connected to PostgreSQL (%s:%s/%s) via GORM", cfg.DBHost, cfg.DBPort, cfg.DBName)
	return db, nil
}

func envInt(key string, fallback int) int {
	if n, err := strconv.Atoi(strings.TrimSpace(os.Getenv(key))); err == nil && n > 0 {
		return n
	}
	return fallback
}

// supersededIndexes are indexes earlier versions created by hand on
// balance_transactions. Each is either covered by a composite index the model
// now declares, or has to be dropped so AutoMigrate can recreate it as unique.
var supersededIndexes = []string{
	"idx_bt_status",                            // prefix of idx_bt_queue
	"idx_bt_user",                              // prefix of idx_bt_user_id_desc
	"idx_balance_transactions_status",          // prefix of idx_bt_queue
	"idx_balance_transactions_user_id",         // prefix of idx_bt_user_id_desc
	"idx_bt_created",                           // listings order by id, which the primary key covers
	"idx_bt_reference",                         // replaced by a model-declared unique index
	"idx_bt_idem",                              // replaced by a model-declared unique index
	"idx_balance_transactions_reference",       // was non-unique
	"idx_balance_transactions_idempotency_key", // was non-unique
}

// dropSupersededIndexes removes them if they are still around.
func dropSupersededIndexes(db *gorm.DB) error {
	var exists bool
	if err := db.Raw("SELECT to_regclass('public.balance_transactions') IS NOT NULL").Scan(&exists).Error; err != nil {
		return fmt.Errorf("probe balance_transactions: %w", err)
	}
	if !exists {
		return nil
	}
	for _, name := range supersededIndexes {
		if err := db.Exec("DROP INDEX IF EXISTS " + name).Error; err != nil {
			return fmt.Errorf("drop index %s: %w", name, err)
		}
	}
	return nil
}

// MigrateAndSeed runs AutoMigrate for every model and seeds roles,
// permissions, their mappings and the default accounts.
func MigrateAndSeed(ctx context.Context, db *gorm.DB) error {
	db = db.WithContext(ctx)

	// Hand-written indexes from before the move to AutoMigrate are either
	// duplicated by a composite index now or need recreating as unique, so
	// clear them out before AutoMigrate lays down the current set.
	if err := dropSupersededIndexes(db); err != nil {
		return err
	}

	if _, err := migrations.Up(ctx, db, 0); err != nil {
		return fmt.Errorf("versioned migrations: %w", err)
	}

	if err := backfillUserUUIDs(db); err != nil {
		return err
	}
	if err := backfillUserPublicIDs(db); err != nil {
		return err
	}

	// --- Roles ---
	roles := []models.Role{
		{Name: "admin", Description: "Full system administration and RBAC management"},
		{Name: "accountant", Description: "Finance & ledger operator with transaction and reporting access"},
		{Name: "merchant", Description: "Merchant account with settlement and transaction visibility"},
		{Name: "partner", Description: "Partner account that can manage multiple assigned agents"},
		{Name: "agent", Description: "Agent account operating under a parent partner"},
	}
	if err := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&roles).Error; err != nil {
		return fmt.Errorf("seed roles: %w", err)
	}

	// --- Permissions ---
	permissions := []models.Permission{
		{Name: "dashboard:view", Description: "View dashboard overview"},
		{Name: "users:read", Description: "View all users"},
		{Name: "users:create", Description: "Create users of any role"},
		{Name: "users:update", Description: "Update user status and assignments"},
		{Name: "users:delete", Description: "Permanently delete user accounts"},
		{Name: "roles:read", Description: "View roles and permission matrix"},
		{Name: "roles:manage", Description: "Modify role permissions"},
		{Name: "agents:read", Description: "View agents under own partner"},
		{Name: "agents:manage", Description: "Create and manage agents under own partner"},
		{Name: "merchants:read", Description: "View merchant accounts"},
		{Name: "transactions:read", Description: "View gateway transactions"},
		{Name: "balance:manage", Description: "Add or withdraw account balance and set credit limits"},
		{Name: "transactions:create", Description: "Request deposits and withdrawals"},
		{Name: "transactions:approve", Description: "Approve, reject or reverse transactions"},
		{Name: "balance:transfer", Description: "Move own balance to or from an assigned agent"},
	}
	if err := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&permissions).Error; err != nil {
		return fmt.Errorf("seed permissions: %w", err)
	}

	// --- Ensure newer permissions are granted on already-seeded databases ---
	ensure := []models.RolePermission{
		{RoleName: "admin", PermissionName: "balance:manage"},
		{RoleName: "admin", PermissionName: "users:delete"},
		{RoleName: "admin", PermissionName: "transactions:approve"},
		{RoleName: "admin", PermissionName: "transactions:create"},
		{RoleName: "merchant", PermissionName: "transactions:create"},
		{RoleName: "partner", PermissionName: "transactions:create"},
		{RoleName: "partner", PermissionName: "balance:transfer"},
		{RoleName: "admin", PermissionName: "balance:transfer"},
		{RoleName: "agent", PermissionName: "transactions:create"},
		{RoleName: "accountant", PermissionName: "dashboard:view"},
		{RoleName: "accountant", PermissionName: "users:read"},
		{RoleName: "accountant", PermissionName: "merchants:read"},
		{RoleName: "accountant", PermissionName: "transactions:read"},
	}
	if err := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&ensure).Error; err != nil {
		return fmt.Errorf("ensure role permissions: %w", err)
	}

	// --- Default role→permission mapping (fresh databases only) ---
	var rpCount int64
	if err := db.Model(&models.RolePermission{}).Count(&rpCount).Error; err != nil {
		return fmt.Errorf("count role_permissions: %w", err)
	}
	if rpCount <= int64(len(ensure)) {
		mapping := map[string][]string{
			"admin": {
				"dashboard:view", "users:read", "users:create", "users:update", "users:delete",
				"roles:read", "roles:manage", "agents:read", "agents:manage",
				"merchants:read", "transactions:read", "balance:manage",
				"transactions:create", "transactions:approve", "balance:transfer",
			},
			"merchant": {"dashboard:view", "transactions:read", "transactions:create"},
			"partner":  {"dashboard:view", "agents:read", "agents:manage", "transactions:read", "transactions:create", "balance:transfer"},
			"agent":    {"dashboard:view", "transactions:read", "transactions:create"},
		}
		rows := []models.RolePermission{}
		for role, perms := range mapping {
			for _, p := range perms {
				rows = append(rows, models.RolePermission{RoleName: role, PermissionName: p})
			}
		}
		if err := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&rows).Error; err != nil {
			return fmt.Errorf("seed default role permissions: %w", err)
		}
	}

	// --- Default MFS providers ---
	defaultProviders := []models.MFSProviderSetting{
		{Code: "bkash", Name: "bKash", IsActive: true, PersonalEnabled: true, MerchantEnabled: true, AgentEnabled: true},
		{Code: "nagad", Name: "Nagad", IsActive: true, PersonalEnabled: true, MerchantEnabled: true, AgentEnabled: true},
		{Code: "rocket", Name: "Rocket", IsActive: true, PersonalEnabled: true, MerchantEnabled: true, AgentEnabled: true},
	}
	if err := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&defaultProviders).Error; err != nil {
		return fmt.Errorf("seed mfs providers: %w", err)
	}

	// Migrate legacy p2p/p2c/p2a type codes to personal/merchant/agent.
	for _, tbl := range []struct{ table, col string }{
		{"mfs_accounts", "account_type"},
		{"payment_sessions", "mfs_type"},
		{"balance_transactions", "mfs_type"},
		{"role_mfs_charges", "mfs_type"},
		{"user_mfs_charges", "mfs_type"},
		{"partner_agent_mfs_charges", "mfs_type"},
	} {
		db.Exec("UPDATE "+tbl.table+" SET "+tbl.col+" = CASE "+tbl.col+" WHEN 'p2p' THEN 'personal' WHEN 'p2c' THEN 'merchant' WHEN 'p2a' THEN 'agent' ELSE "+tbl.col+" END WHERE "+tbl.col+" IN ('p2p', 'p2c', 'p2a')")
	}

	// One TrxID can only back one in-flight or completed payment. Created
	// best-effort: if old data already has duplicates, the app still starts and
	// the check in the payment controller keeps protecting new submissions.
	if err := db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS ux_payment_sessions_active_trx_v2
		ON payment_sessions (UPPER(trx_id))
		WHERE trx_id <> '' AND status IN ('verifying', 'pending', 'completed')`).Error; err != nil {
		log.Printf("warning: could not create unique TrxID index (duplicate TrxIDs in existing data?): %v", err)
	}
	// Plain lookup index for the duplicate-TrxID check on submit. The partial
	// unique index above cannot be used by that query (Postgres cannot prove its
	// status predicate), which made every submit scan the whole table.
	if err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_payment_sessions_trx_upper
		ON payment_sessions (UPPER(trx_id))`).Error; err != nil {
		log.Printf("warning: could not create TrxID lookup index: %v", err)
	}
	// Trigram GIN indexes for fast substring ILIKE '%...%' searches on TrxID,
	// reference, and MFS numbers without full table scans.
	if err := db.Exec(`CREATE EXTENSION IF NOT EXISTS pg_trgm`).Error; err == nil {
		for _, idxSQL := range []string{
			`CREATE INDEX IF NOT EXISTS idx_ps_trx_trgm ON payment_sessions USING gin (trx_id gin_trgm_ops)`,
			`CREATE INDEX IF NOT EXISTS idx_bt_ref_trgm ON balance_transactions USING gin (reference gin_trgm_ops)`,
			`CREATE INDEX IF NOT EXISTS idx_bt_mfs_trgm ON balance_transactions USING gin (mfs_number gin_trgm_ops)`,
			`CREATE INDEX IF NOT EXISTS idx_bt_upstream_trx_trgm ON balance_transactions USING gin (upstream_trxid gin_trgm_ops)`,
		} {
			if ierr := db.Exec(idxSQL).Error; ierr != nil {
				log.Printf("warning: could not create trigram index: %v", ierr)
			}
		}
	}
	// Ledger listings fetch each row's latest TrxID with
	// "WHERE transaction_id = ? ORDER BY id DESC LIMIT 1". With many sessions
	// sharing transaction_id = 0 (demo checkouts) Postgres could pick a full
	// backward scan per row (seconds per page); this index always serves it.
	if err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_payment_sessions_txn_latest
		ON payment_sessions (transaction_id, id DESC)`).Error; err != nil {
		log.Printf("warning: could not create payment session txn index: %v", err)
	}

	// --- Default role charges & commissions ---
	defaultCharges := []models.RoleCharge{
		{RoleName: "merchant", DepositChargePct: 0, WithdrawChargePct: 0, DepositCommissionPct: 0, WithdrawCommissionPct: 0},
		{RoleName: "partner", DepositChargePct: 0, WithdrawChargePct: 0, DepositCommissionPct: 0, WithdrawCommissionPct: 0},
		{RoleName: "agent", DepositChargePct: 0, WithdrawChargePct: 0, DepositCommissionPct: 0, WithdrawCommissionPct: 0},
		{RoleName: "admin", DepositChargePct: 0, WithdrawChargePct: 0, DepositCommissionPct: 0, WithdrawCommissionPct: 0},
	}
	if err := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&defaultCharges).Error; err != nil {
		return fmt.Errorf("seed role charges: %w", err)
	}

	// --- Default accounts (fresh databases only) ---
	var userCount int64
	if err := db.Model(&models.User{}).Count(&userCount).Error; err != nil {
		return fmt.Errorf("count users: %w", err)
	}
	if userCount == 0 {
		// Seed accounts get SEED_PASSWORD if set, otherwise a random password that is
		// printed once to the server log. Never a fixed, well-known password.
		seedPassword := strings.TrimSpace(os.Getenv("SEED_PASSWORD"))
		if len(seedPassword) < 10 {
			b := make([]byte, 12)
			if _, err := rand.Read(b); err != nil {
				return fmt.Errorf("generate seed password: %w", err)
			}
			seedPassword = base64.RawURLEncoding.EncodeToString(b)
		}
		log.Printf("seeded default accounts (admin@gateway.local etc.) with password: %s — change it after first login", seedPassword)
		hash, err := bcrypt.GenerateFromPassword([]byte(seedPassword), bcrypt.DefaultCost)
		if err != nil {
			return fmt.Errorf("hash default password: %w", err)
		}
		pw := string(hash)

		admin := models.User{Name: "System Admin", Email: "admin@gateway.local", PasswordHash: pw, Role: "admin"}
		merchant := models.User{Name: "Acme Merchant", Email: "merchant@gateway.local", PasswordHash: pw, Role: "merchant"}
		partner := models.User{Name: "Alpha Partner", Email: "partner@gateway.local", PasswordHash: pw, Role: "partner"}
		if err := db.Create(&[]models.User{admin, merchant, partner}).Error; err != nil {
			return fmt.Errorf("seed base accounts: %w", err)
		}
		// partner.ID is populated after Create.
		var partnerRow models.User
		if err := db.Where("email = ?", "partner@gateway.local").First(&partnerRow).Error; err != nil {
			return fmt.Errorf("load seeded partner: %w", err)
		}
		agents := []models.User{
			{Name: "Agent One", Email: "agent1@gateway.local", PasswordHash: pw, Role: "agent", PartnerID: &partnerRow.ID},
			{Name: "Agent Two", Email: "agent2@gateway.local", PasswordHash: pw, Role: "agent", PartnerID: &partnerRow.ID},
		}
		if err := db.Create(&agents).Error; err != nil {
			return fmt.Errorf("seed agents: %w", err)
		}
	}

	return nil
}

// backfillUserUUIDs assigns a UUID v4 to any existing user missing one.
func backfillUserUUIDs(db *gorm.DB) error {
	var ids []int64
	if err := db.Model(&models.User{}).
		Where("uuid IS NULL OR uuid = ''").
		Pluck("id", &ids).Error; err != nil {
		return fmt.Errorf("query users without uuid: %w", err)
	}
	for _, id := range ids {
		uid, err := models.NewUUIDv4()
		if err != nil {
			return fmt.Errorf("generate uuid for user %d: %w", id, err)
		}
		if err := db.Model(&models.User{}).Where("id = ?", id).Update("uuid", uid).Error; err != nil {
			return fmt.Errorf("backfill uuid for user %d: %w", id, err)
		}
	}
	return nil
}

func backfillUserPublicIDs(db *gorm.DB) error {
	var ids []int64
	if err := db.Model(&models.User{}).
		Where("public_id IS NULL OR public_id = ''").
		Pluck("id", &ids).Error; err != nil {
		return fmt.Errorf("query users without public_id: %w", err)
	}
	for _, id := range ids {
		pid, err := models.NewPublicID(db)
		if err != nil {
			return fmt.Errorf("generate public_id for user %d: %w", id, err)
		}
		if err := db.Model(&models.User{}).Where("id = ?", id).Update("public_id", pid).Error; err != nil {
			return fmt.Errorf("backfill public_id for user %d: %w", id, err)
		}
	}
	return nil
}
