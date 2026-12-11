package models

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	RoleAdmin    = "admin"
	RoleMerchant = "merchant"
	RolePartner  = "partner"
	RoleAgent    = "agent"
)

type User struct {
	ID           int64     `json:"id"`
	Name         string    `json:"name"`
	Email        string    `json:"email"`
	PasswordHash string    `json:"-"`
	Role         string    `json:"role"`
	PartnerID    *int64    `json:"partner_id,omitempty"`
	PartnerName  *string   `json:"partner_name,omitempty"`
	AgentCount   int       `json:"agent_count"`
	IsActive     bool      `json:"is_active"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

func IsValidRole(role string) bool {
	switch role {
	case RoleAdmin, RoleMerchant, RolePartner, RoleAgent:
		return true
	default:
		return false
	}
}

const userSelectColumns = `
	SELECT
		u.id,
		u.name,
		u.email,
		u.password_hash,
		u.role,
		u.partner_id,
		p.name AS partner_name,
		(SELECT COUNT(*) FROM users a WHERE a.partner_id = u.id) AS agent_count,
		u.is_active,
		u.created_at,
		u.updated_at
	FROM users u
	LEFT JOIN users p ON p.id = u.partner_id
`

func scanUser(row pgx.Row) (*User, error) {
	var u User
	err := row.Scan(
		&u.ID,
		&u.Name,
		&u.Email,
		&u.PasswordHash,
		&u.Role,
		&u.PartnerID,
		&u.PartnerName,
		&u.AgentCount,
		&u.IsActive,
		&u.CreatedAt,
		&u.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	return &u, nil
}

func FindUserByEmail(ctx context.Context, pool *pgxpool.Pool, email string) (*User, error) {
	row := pool.QueryRow(ctx, userSelectColumns+` WHERE u.email = $1`, email)
	u, err := scanUser(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return u, err
}

func FindUserByID(ctx context.Context, pool *pgxpool.Pool, id int64) (*User, error) {
	row := pool.QueryRow(ctx, userSelectColumns+` WHERE u.id = $1`, id)
	u, err := scanUser(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return u, err
}

func ListUsers(ctx context.Context, pool *pgxpool.Pool, roleFilter string, partnerID *int64) ([]User, error) {
	query := userSelectColumns + ` WHERE 1=1`
	args := []any{}
	argIdx := 1

	if roleFilter != "" {
		query += fmt.Sprintf(` AND u.role = $%d`, argIdx)
		args = append(args, roleFilter)
		argIdx++
	}
	if partnerID != nil {
		query += fmt.Sprintf(` AND u.partner_id = $%d`, argIdx)
		args = append(args, *partnerID)
		argIdx++
	}
	query += ` ORDER BY u.id ASC`

	rows, err := pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	users := []User{}
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		users = append(users, *u)
	}
	return users, rows.Err()
}

func CreateUser(ctx context.Context, pool *pgxpool.Pool, name, email, passwordHash, role string, partnerID *int64) (*User, error) {
	var id int64
	err := pool.QueryRow(ctx,
		`INSERT INTO users (name, email, password_hash, role, partner_id)
		 VALUES ($1, $2, $3, $4, $5)
		 RETURNING id`,
		name, email, passwordHash, role, partnerID,
	).Scan(&id)
	if err != nil {
		return nil, err
	}
	return FindUserByID(ctx, pool, id)
}

func UpdateUserStatus(ctx context.Context, pool *pgxpool.Pool, id int64, isActive bool) (*User, error) {
	tag, err := pool.Exec(ctx,
		`UPDATE users SET is_active = $1, updated_at = NOW() WHERE id = $2`,
		isActive, id,
	)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, nil
	}
	return FindUserByID(ctx, pool, id)
}
