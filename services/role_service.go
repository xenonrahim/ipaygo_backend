package services

import (
	"context"
	"errors"
	"net/http"

	"backend/models"

	"gorm.io/gorm"
)

type RoleService struct {
	DB *gorm.DB
}

func (s *RoleService) ListRoles(ctx context.Context) ([]models.RoleWithPermissions, []models.Permission, error) {
	roles, err := models.ListRolesWithPermissions(ctx, s.DB)
	if err != nil {
		return nil, nil, WrapError(http.StatusInternalServerError, "failed to fetch roles", err)
	}

	permissions, err := models.ListAllPermissions(ctx, s.DB)
	if err != nil {
		return nil, nil, WrapError(http.StatusInternalServerError, "failed to fetch permissions", err)
	}

	return roles, permissions, nil
}

func (s *RoleService) CreateRole(ctx context.Context, name, description string, permissions []string) (*models.RoleWithPermissions, error) {
	role, err := models.CreateRole(ctx, s.DB, name, description, permissions)
	switch {
	case errors.Is(err, models.ErrInvalidRole):
		return nil, NewError(http.StatusBadRequest, "role name must be 2-31 lowercase letters, digits, '-' or '_'")
	case errors.Is(err, models.ErrRoleExists):
		return nil, NewError(http.StatusConflict, "role already exists")
	case err != nil:
		return nil, WrapError(http.StatusInternalServerError, "failed to create role", err)
	default:
		return role, nil
	}
}

func (s *RoleService) UpdateRole(ctx context.Context, currentName string, newName *string, description *string) (*models.RoleWithPermissions, error) {
	role, err := models.UpdateRole(ctx, s.DB, currentName, newName, description)
	switch {
	case errors.Is(err, models.ErrRoleNotFound):
		return nil, NewError(http.StatusNotFound, "role not found")
	case errors.Is(err, models.ErrSystemRole):
		return nil, NewError(http.StatusBadRequest, "core system roles cannot be renamed")
	case errors.Is(err, models.ErrInvalidRole):
		return nil, NewError(http.StatusBadRequest, "role name must be 2-31 lowercase letters, digits, '-' or '_'")
	case errors.Is(err, models.ErrRoleExists):
		return nil, NewError(http.StatusConflict, "role already exists")
	case err != nil:
		return nil, WrapError(http.StatusInternalServerError, "failed to update role", err)
	default:
		return role, nil
	}
}

func (s *RoleService) DeleteRole(ctx context.Context, name string) error {
	err := models.DeleteRole(ctx, s.DB, name)
	switch {
	case errors.Is(err, models.ErrSystemRole):
		return NewError(http.StatusBadRequest, "core system roles cannot be deleted")
	case errors.Is(err, models.ErrRoleNotFound):
		return NewError(http.StatusNotFound, "role not found")
	case errors.Is(err, models.ErrRoleInUse):
		return NewError(http.StatusConflict, "cannot delete a role that still has users assigned")
	case err != nil:
		return WrapError(http.StatusInternalServerError, "failed to delete role", err)
	default:
		return nil
	}
}

func (s *RoleService) UpdateRolePermissions(ctx context.Context, roleName string, permissions []string) ([]string, error) {
	exists, err := models.RoleExists(ctx, s.DB, roleName)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "failed to validate role", err)
	}
	if !exists {
		return nil, NewError(http.StatusNotFound, "role not found")
	}

	if err := models.SetRolePermissions(ctx, s.DB, roleName, permissions); err != nil {
		return nil, WrapError(http.StatusInternalServerError, "failed to update role permissions", err)
	}

	perms, err := models.GetRolePermissions(ctx, s.DB, roleName)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "failed to fetch updated permissions", err)
	}

	return perms, nil
}
