package models

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"
)

var (
	ErrRoleExists   = errors.New("role already exists")
	ErrRoleNotFound = errors.New("role not found")
	ErrInvalidRole  = errors.New("invalid role name")
	ErrSystemRole   = errors.New("system role cannot be deleted")
	ErrRoleInUse    = errors.New("role is assigned to existing users")
	roleNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{1,30}$`)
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
// Role permissions are read on every authenticated request, so they are kept
// in memory for a few seconds. Any write to role_permissions (through GORM)
// clears the cache at once — see RegisterCacheHooks.
const permCacheTTL = 5 * time.Second

type permEntry struct {
	at    time.Time
	perms []string
}

var permCache sync.Map // role name -> permEntry

// InvalidatePermissionCache drops all cached role permissions.
func InvalidatePermissionCache() {
	permCache.Range(func(k, _ any) bool { permCache.Delete(k); return true })
}

// RegisterCacheHooks clears in-memory caches whenever their tables change.
func RegisterCacheHooks(db *gorm.DB) error {
	hook := func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Table == "role_permissions" {
			InvalidatePermissionCache()
		}
	}
	if err := db.Callback().Create().After("gorm:create").Register("ng:perm_cache_create", hook); err != nil {
		return err
	}
	if err := db.Callback().Update().After("gorm:update").Register("ng:perm_cache_update", hook); err != nil {
		return err
	}
	if err := db.Callback().Delete().After("gorm:delete").Register("ng:perm_cache_delete", hook); err != nil {
		return err
	}
	return db.Callback().Raw().After("gorm:raw").Register("ng:perm_cache_raw", func(tx *gorm.DB) {
		if strings.Contains(strings.ToLower(tx.Statement.SQL.String()), "role_permissions") {
			InvalidatePermissionCache()
		}
	})
}

func GetRolePermissions(ctx context.Context, db *gorm.DB, roleName string) ([]string, error) {
	if v, ok := permCache.Load(roleName); ok {
		e := v.(permEntry)
		if time.Since(e.at) < permCacheTTL {
			return slices.Clone(e.perms), nil
		}
	}
	perms := []string{}
	if err := db.WithContext(ctx).Model(&RolePermission{}).
		Where("role_name = ?", roleName).
		Order("permission_name ASC").
		Pluck("permission_name", &perms).Error; err != nil {
		return nil, err
	}
	permCache.Store(roleName, permEntry{at: time.Now(), perms: perms})
	return slices.Clone(perms), nil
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

// RoleExists reports whether a role name exists in the roles table.
func RoleExists(ctx context.Context, db *gorm.DB, roleName string) (bool, error) {
	var count int64
	if err := db.WithContext(ctx).Model(&Role{}).Where("name = ?", roleName).Count(&count).Error; err != nil {
		return false, err
	}
	return count > 0, nil
}

// CreateRole inserts a new custom role and optionally seeds its permissions.
func CreateRole(ctx context.Context, db *gorm.DB, name, description string, permissions []string) (*RoleWithPermissions, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if !roleNamePattern.MatchString(name) {
		return nil, ErrInvalidRole
	}
	exists, err := RoleExists(ctx, db, name)
	if err != nil {
		return nil, err
	}
	if exists {
		return nil, ErrRoleExists
	}
	role := Role{Name: name, Description: strings.TrimSpace(description)}
	if err := db.WithContext(ctx).Create(&role).Error; err != nil {
		return nil, err
	}
	if len(permissions) > 0 {
		if err := SetRolePermissions(ctx, db, name, permissions); err != nil {
			return nil, err
		}
	}
	perms, err := GetRolePermissions(ctx, db, name)
	if err != nil {
		return nil, err
	}
	return &RoleWithPermissions{Name: role.Name, Description: role.Description, Permissions: perms}, nil
}

// UpdateRole updates a role's description and (for custom roles) optionally renames it.
func UpdateRole(ctx context.Context, db *gorm.DB, currentName string, newName *string, description *string) (*RoleWithPermissions, error) {
	exists, err := RoleExists(ctx, db, currentName)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, ErrRoleNotFound
	}

	targetName := currentName
	if newName != nil {
		clean := strings.ToLower(strings.TrimSpace(*newName))
		if clean != currentName {
			switch currentName {
			case RoleAdmin, RoleMerchant, RolePartner, RoleAgent:
				return nil, ErrSystemRole
			}
			if !roleNamePattern.MatchString(clean) {
				return nil, ErrInvalidRole
			}
			taken, err := RoleExists(ctx, db, clean)
			if err != nil {
				return nil, err
			}
			if taken {
				return nil, ErrRoleExists
			}
			targetName = clean
		}
	}

	if err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if description != nil {
			if err := tx.Model(&Role{}).Where("name = ?", currentName).Update("description", strings.TrimSpace(*description)).Error; err != nil {
				return err
			}
		}
		if targetName != currentName {
			if err := tx.Model(&Role{}).Where("name = ?", currentName).Update("name", targetName).Error; err != nil {
				return err
			}
			if err := tx.Model(&RolePermission{}).Where("role_name = ?", currentName).Update("role_name", targetName).Error; err != nil {
				return err
			}
			if err := tx.Model(&User{}).Where("role = ?", currentName).Update("role", targetName).Error; err != nil {
				return err
			}
			if err := tx.Model(&RoleCharge{}).Where("role_name = ?", currentName).Update("role_name", targetName).Error; err != nil {
				return err
			}
			if err := tx.Model(&RoleMFSCharge{}).Where("role_name = ?", currentName).Update("role_name", targetName).Error; err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}

	var updated Role
	if err := db.WithContext(ctx).Where("name = ?", targetName).First(&updated).Error; err != nil {
		return nil, err
	}
	perms, err := GetRolePermissions(ctx, db, targetName)
	if err != nil {
		return nil, err
	}
	return &RoleWithPermissions{Name: updated.Name, Description: updated.Description, Permissions: perms}, nil
}

// DeleteRole removes a custom role if it is not a core role and has no assigned users.
func DeleteRole(ctx context.Context, db *gorm.DB, name string) error {
	switch name {
	case RoleAdmin, RoleMerchant, RolePartner, RoleAgent:
		return ErrSystemRole
	}
	exists, err := RoleExists(ctx, db, name)
	if err != nil {
		return err
	}
	if !exists {
		return ErrRoleNotFound
	}
	var userCount int64
	if err := db.WithContext(ctx).Model(&User{}).Where("role = ?", name).Count(&userCount).Error; err != nil {
		return err
	}
	if userCount > 0 {
		return ErrRoleInUse
	}
	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("role_name = ?", name).Delete(&RolePermission{}).Error; err != nil {
			return err
		}
		return tx.Where("name = ?", name).Delete(&Role{}).Error
	})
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
