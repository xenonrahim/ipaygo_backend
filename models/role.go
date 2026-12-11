package models

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
)

type Permission struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

type RoleWithPermissions struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Permissions []string `json:"permissions"`
}

func GetRolePermissions(ctx context.Context, pool *pgxpool.Pool, roleName string) ([]string, error) {
	rows, err := pool.Query(ctx,
		`SELECT permission_name FROM role_permissions WHERE role_name = $1 ORDER BY permission_name ASC`,
		roleName,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	perms := []string{}
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		perms = append(perms, p)
	}
	return perms, rows.Err()
}

func ListAllPermissions(ctx context.Context, pool *pgxpool.Pool) ([]Permission, error) {
	rows, err := pool.Query(ctx, `SELECT name, description FROM permissions ORDER BY name ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	perms := []Permission{}
	for rows.Next() {
		var p Permission
		if err := rows.Scan(&p.Name, &p.Description); err != nil {
			return nil, err
		}
		perms = append(perms, p)
	}
	return perms, rows.Err()
}

func ListRolesWithPermissions(ctx context.Context, pool *pgxpool.Pool) ([]RoleWithPermissions, error) {
	rows, err := pool.Query(ctx, `SELECT name, description FROM roles ORDER BY name ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var roles []RoleWithPermissions
	for rows.Next() {
		var r RoleWithPermissions
		if err := rows.Scan(&r.Name, &r.Description); err != nil {
			return nil, err
		}
		perms, err := GetRolePermissions(ctx, pool, r.Name)
		if err != nil {
			return nil, err
		}
		r.Permissions = perms
		roles = append(roles, r)
	}
	return roles, rows.Err()
}

func SetRolePermissions(ctx context.Context, pool *pgxpool.Pool, roleName string, permissions []string) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	if _, err := tx.Exec(ctx, `DELETE FROM role_permissions WHERE role_name = $1`, roleName); err != nil {
		return err
	}

	for _, perm := range permissions {
		if _, err := tx.Exec(ctx,
			`INSERT INTO role_permissions (role_name, permission_name) VALUES ($1, $2) ON CONFLICT DO NOTHING`,
			roleName, perm,
		); err != nil {
			return err
		}
	}

	return tx.Commit(ctx)
}
