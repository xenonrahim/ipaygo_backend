package config

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"
)

func ConnectDB(cfg *Config) (*pgxpool.Pool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	pool, err := pgxpool.New(ctx, cfg.DatabaseURL)
	if err != nil {
		return nil, fmt.Errorf("create pgx pool: %w", err)
	}

	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping postgres: %w", err)
	}

	log.Printf("Connected to PostgreSQL (%s:%s/%s)", cfg.DBHost, cfg.DBPort, cfg.DBName)
	return pool, nil
}

func MigrateAndSeed(ctx context.Context, pool *pgxpool.Pool) error {
	schema := `
	CREATE TABLE IF NOT EXISTS roles (
		name VARCHAR(32) PRIMARY KEY,
		description TEXT NOT NULL DEFAULT ''
	);

	CREATE TABLE IF NOT EXISTS permissions (
		name VARCHAR(64) PRIMARY KEY,
		description TEXT NOT NULL DEFAULT ''
	);

	CREATE TABLE IF NOT EXISTS role_permissions (
		role_name VARCHAR(32) NOT NULL REFERENCES roles(name) ON DELETE CASCADE,
		permission_name VARCHAR(64) NOT NULL REFERENCES permissions(name) ON DELETE CASCADE,
		PRIMARY KEY (role_name, permission_name)
	);

	CREATE TABLE IF NOT EXISTS users (
		id BIGSERIAL PRIMARY KEY,
		name VARCHAR(120) NOT NULL,
		email VARCHAR(160) UNIQUE NOT NULL,
		password_hash TEXT NOT NULL,
		role VARCHAR(32) NOT NULL REFERENCES roles(name),
		partner_id BIGINT REFERENCES users(id) ON DELETE SET NULL,
		is_active BOOLEAN NOT NULL DEFAULT TRUE,
		created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
		updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
	);

	CREATE INDEX IF NOT EXISTS idx_users_role ON users(role);
	CREATE INDEX IF NOT EXISTS idx_users_partner_id ON users(partner_id);
	`
	if _, err := pool.Exec(ctx, schema); err != nil {
		return fmt.Errorf("run schema migration: %w", err)
	}

	roles := []struct {
		name string
		desc string
	}{
		{"admin", "Full system administration and RBAC management"},
		{"merchant", "Merchant account with settlement and transaction visibility"},
		{"partner", "Partner account that can manage multiple assigned agents"},
		{"agent", "Agent account operating under a parent partner"},
	}
	for _, r := range roles {
		if _, err := pool.Exec(ctx,
			`INSERT INTO roles (name, description) VALUES ($1, $2) ON CONFLICT (name) DO NOTHING`,
			r.name, r.desc,
		); err != nil {
			return fmt.Errorf("seed role %s: %w", r.name, err)
		}
	}

	permissions := []struct {
		name string
		desc string
	}{
		{"dashboard:view", "View dashboard overview"},
		{"users:read", "View all users"},
		{"users:create", "Create users of any role"},
		{"users:update", "Update user status and assignments"},
		{"roles:read", "View roles and permission matrix"},
		{"roles:manage", "Modify role permissions"},
		{"agents:read", "View agents under own partner"},
		{"agents:manage", "Create and manage agents under own partner"},
		{"merchants:read", "View merchant accounts"},
		{"transactions:read", "View gateway transactions"},
	}
	for _, p := range permissions {
		if _, err := pool.Exec(ctx,
			`INSERT INTO permissions (name, description) VALUES ($1, $2) ON CONFLICT (name) DO NOTHING`,
			p.name, p.desc,
		); err != nil {
			return fmt.Errorf("seed permission %s: %w", p.name, err)
		}
	}

	var rpCount int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM role_permissions`).Scan(&rpCount); err != nil {
		return fmt.Errorf("count role_permissions: %w", err)
	}
	if rpCount == 0 {
		defaultMapping := map[string][]string{
			"admin": {
				"dashboard:view", "users:read", "users:create", "users:update",
				"roles:read", "roles:manage", "agents:read", "agents:manage",
				"merchants:read", "transactions:read",
			},
			"merchant": {"dashboard:view", "transactions:read"},
			"partner":  {"dashboard:view", "agents:read", "agents:manage", "transactions:read"},
			"agent":    {"dashboard:view", "transactions:read"},
		}
		for role, perms := range defaultMapping {
			for _, perm := range perms {
				if _, err := pool.Exec(ctx,
					`INSERT INTO role_permissions (role_name, permission_name) VALUES ($1, $2) ON CONFLICT DO NOTHING`,
					role, perm,
				); err != nil {
					return fmt.Errorf("seed role_permission %s/%s: %w", role, perm, err)
				}
			}
		}
	}

	var userCount int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM users`).Scan(&userCount); err != nil {
		return fmt.Errorf("count users: %w", err)
	}
	if userCount == 0 {
		hash, err := bcrypt.GenerateFromPassword([]byte("password123"), bcrypt.DefaultCost)
		if err != nil {
			return fmt.Errorf("hash default password: %w", err)
		}
		passwordHash := string(hash)

		if _, err := pool.Exec(ctx,
			`INSERT INTO users (name, email, password_hash, role) VALUES
			('System Admin', 'admin@gateway.local', $1, 'admin'),
			('Acme Merchant', 'merchant@gateway.local', $1, 'merchant')`,
			passwordHash,
		); err != nil {
			return fmt.Errorf("seed admin/merchant: %w", err)
		}

		var partnerID int64
		if err := pool.QueryRow(ctx,
			`INSERT INTO users (name, email, password_hash, role)
			 VALUES ('Alpha Partner', 'partner@gateway.local', $1, 'partner')
			 RETURNING id`,
			passwordHash,
		).Scan(&partnerID); err != nil {
			return fmt.Errorf("seed partner: %w", err)
		}

		if _, err := pool.Exec(ctx,
			`INSERT INTO users (name, email, password_hash, role, partner_id) VALUES
			('Agent One', 'agent1@gateway.local', $1, 'agent', $2),
			('Agent Two', 'agent2@gateway.local', $1, 'agent', $2)`,
			passwordHash, partnerID,
		); err != nil {
			return fmt.Errorf("seed agents: %w", err)
		}
	}

	return nil
}
