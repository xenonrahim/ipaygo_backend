package models

import (
	"context"

	"gorm.io/gorm"
)

// Role is the GORM model for the roles table.
type Role struct {
	Name        string `gorm:"primaryKey;size:32" json:"name"`
	Description string `gorm:"not null;default:''" json:"description"`
}

func (Role) TableName() string { return "roles" }

// Permission is the GORM model for the permissions table.
type Permission struct {
	Name        string `gorm:"primaryKey;size:64" json:"name"`
	Description string `gorm:"not null;default:''" json:"description"`
}

func (Permission) TableName() string { return "permissions" }

// RolePermission is the join table between roles and permissions.
type RolePermission struct {
	RoleName       string `gorm:"primaryKey;size:32;column:role_name" json:"role_name"`
	PermissionName string `gorm:"primaryKey;size:64;column:permission_name" json:"permission_name"`
}

func (RolePermission) TableName() string { return "role_permissions" }

type RoleWithPermissions struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Permissions []string `json:"permissions"`
}

// GetRolePermissions returns the permission names granted to a role.
func GetRolePermissions(ctx context.Context, db *gorm.DB, roleName string) ([]string, error) {
	perms := []string{}
	if err := db.WithContext(ctx).Model(&RolePermission{}).
		Where("role_name = ?", roleName).
		Order("permission_name ASC").
		Pluck("permission_name", &perms).Error; err != nil {
		return nil, err
	}
	return perms, nil
}

// ListAllPermissions returns every permission in the catalogue.
func ListAllPermissions(ctx context.Context, db *gorm.DB) ([]Permission, error) {
	perms := []Permission{}
	if err := db.WithContext(ctx).Order("name ASC").Find(&perms).Error; err != nil {
		return nil, err
	}
	return perms, nil
}

// ListRolesWithPermissions returns all roles, each with its permission list.
func ListRolesWithPermissions(ctx context.Context, db *gorm.DB) ([]RoleWithPermissions, error) {
	var roles []Role
	if err := db.WithContext(ctx).Order("name ASC").Find(&roles).Error; err != nil {
		return nil, err
	}
	out := make([]RoleWithPermissions, 0, len(roles))
	for _, r := range roles {
		perms, err := GetRolePermissions(ctx, db, r.Name)
		if err != nil {
			return nil, err
		}
		out = append(out, RoleWithPermissions{Name: r.Name, Description: r.Description, Permissions: perms})
	}
	return out, nil
}

// SetRolePermissions replaces a role's permission set atomically.
func SetRolePermissions(ctx context.Context, db *gorm.DB, roleName string, permissions []string) error {
	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("role_name = ?", roleName).Delete(&RolePermission{}).Error; err != nil {
			return err
		}
		if len(permissions) == 0 {
			return nil
		}
		rows := make([]RolePermission, 0, len(permissions))
		seen := map[string]bool{}
		for _, p := range permissions {
			if p == "" || seen[p] {
				continue
			}
			seen[p] = true
			rows = append(rows, RolePermission{RoleName: roleName, PermissionName: p})
		}
		return tx.Create(&rows).Error
	})
}
