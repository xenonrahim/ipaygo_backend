package services

import (
	"context"
	"net/http"
	"strings"

	"backend/models"
	"backend/utils"

	"gorm.io/gorm"
)

type UserService struct {
	DB *gorm.DB
}

type CreateUserInput struct {
	Name      string
	Email     string
	Password  string
	Role      string
	PartnerID *int64
}

type UpdateUserInput struct {
	Name      *string
	Role      *string
	PartnerID *int64
	IsActive  *bool
}

func (s *UserService) ListUsers(ctx context.Context, actor *models.User, roleFilter string, partnerID *int64) ([]models.User, error) {
	if actor.Role == models.RolePartner {
		pid := actor.ID
		partnerID = &pid
		roleFilter = models.RoleAgent
	}

	users, err := models.ListUsers(ctx, s.DB, roleFilter, partnerID)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "failed to fetch users", err)
	}
	return users, nil
}

func (s *UserService) CreateUser(ctx context.Context, actor *models.User, input CreateUserInput) (*models.User, error) {
	exists, err := models.RoleExists(ctx, s.DB, input.Role)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "failed to validate role", err)
	}
	if !exists {
		return nil, NewError(http.StatusBadRequest, "invalid role")
	}

	partnerID := input.PartnerID
	if actor.Role == models.RolePartner {
		if input.Role != models.RoleAgent {
			return nil, NewError(http.StatusForbidden, "partners can only create agent accounts")
		}
		pid := actor.ID
		partnerID = &pid
	} else if input.Role == models.RoleAgent {
		if partnerID == nil {
			return nil, NewError(http.StatusBadRequest, "partner_id is required when creating an agent")
		}
		partner, err := models.FindUserByID(ctx, s.DB, *partnerID)
		if err != nil {
			return nil, WrapError(http.StatusInternalServerError, "failed to validate partner", err)
		}
		if partner == nil || partner.Role != models.RolePartner {
			return nil, NewError(http.StatusBadRequest, "partner_id must reference a valid partner")
		}
	} else {
		partnerID = nil
	}

	hash, err := utils.HashPassword(input.Password)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "failed to hash password", err)
	}

	user, err := models.CreateUser(ctx, s.DB, input.Name, strings.ToLower(input.Email), hash, input.Role, partnerID)
	if err != nil {
		if strings.Contains(err.Error(), "duplicate key") {
			return nil, NewError(http.StatusConflict, "email already exists")
		}
		return nil, WrapError(http.StatusInternalServerError, "failed to create user", err)
	}
	return user, nil
}

func (s *UserService) UpdateStatus(ctx context.Context, actor *models.User, targetID int64, isActive bool) (*models.User, error) {
	if targetID == actor.ID {
		return nil, NewError(http.StatusBadRequest, "cannot change your own active status")
	}

	target, err := models.FindUserByID(ctx, s.DB, targetID)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "database error", err)
	}
	if target == nil {
		return nil, NewError(http.StatusNotFound, "user not found")
	}

	if actor.Role == models.RolePartner {
		if target.PartnerID == nil || *target.PartnerID != actor.ID {
			return nil, NewError(http.StatusForbidden, "you can only manage your own agents")
		}
	}

	updated, err := models.UpdateUserStatus(ctx, s.DB, targetID, isActive)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "failed to update user status", err)
	}
	return updated, nil
}

func (s *UserService) GetUser(ctx context.Context, actor *models.User, targetID int64) (*models.User, error) {
	target, err := models.FindUserByID(ctx, s.DB, targetID)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "database error", err)
	}
	if target == nil {
		return nil, NewError(http.StatusNotFound, "user not found")
	}
	if actor.Role == models.RolePartner {
		if target.ID != actor.ID && (target.PartnerID == nil || *target.PartnerID != actor.ID) {
			return nil, NewError(http.StatusForbidden, "you can only view your own agents")
		}
	}
	return target, nil
}

func (s *UserService) UpdateUser(ctx context.Context, actor *models.User, targetID int64, input UpdateUserInput) (*models.User, error) {
	target, err := models.FindUserByID(ctx, s.DB, targetID)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "database error", err)
	}
	if target == nil {
		return nil, NewError(http.StatusNotFound, "user not found")
	}

	if actor.Role == models.RolePartner {
		if target.PartnerID == nil || *target.PartnerID != actor.ID {
			return nil, NewError(http.StatusForbidden, "you can only manage your own agents")
		}
	}

	fields := map[string]any{}
	if input.Name != nil {
		name := strings.TrimSpace(*input.Name)
		if name == "" {
			return nil, NewError(http.StatusBadRequest, "name cannot be empty")
		}
		fields["name"] = name
	}

	newRole := target.Role
	if input.Role != nil && *input.Role != target.Role {
		if actor.Role != models.RoleAdmin {
			return nil, NewError(http.StatusForbidden, "only admins can change a role")
		}
		exists, err := models.RoleExists(ctx, s.DB, *input.Role)
		if err != nil {
			return nil, WrapError(http.StatusInternalServerError, "failed to validate role", err)
		}
		if !exists {
			return nil, NewError(http.StatusBadRequest, "invalid role")
		}
		newRole = *input.Role
		fields["role"] = newRole
	}

	if input.PartnerID != nil && actor.Role != models.RoleAdmin {
		return nil, NewError(http.StatusForbidden, "only admins can reassign a partner")
	}

	if newRole == models.RoleAgent {
		partnerID := target.PartnerID
		if input.PartnerID != nil {
			partnerID = input.PartnerID
		}
		if partnerID == nil {
			return nil, NewError(http.StatusBadRequest, "an agent must have a partner")
		}
		partner, err := models.FindUserByID(ctx, s.DB, *partnerID)
		if err != nil {
			return nil, WrapError(http.StatusInternalServerError, "failed to validate partner", err)
		}
		if partner == nil || partner.Role != models.RolePartner {
			return nil, NewError(http.StatusBadRequest, "partner_id must reference a valid partner")
		}
		fields["partner_id"] = *partnerID
	} else if input.Role != nil || input.PartnerID != nil {
		fields["partner_id"] = nil
	}

	if input.IsActive != nil {
		if targetID == actor.ID {
			return nil, NewError(http.StatusBadRequest, "cannot change your own active status")
		}
		fields["is_active"] = *input.IsActive
	}

	updated, err := models.UpdateUserFields(ctx, s.DB, targetID, fields)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "failed to update user", err)
	}
	return updated, nil
}

func (s *UserService) ListPartnerAgents(ctx context.Context, actor *models.User, partnerID int64) ([]models.User, error) {
	if actor.Role == models.RolePartner && actor.ID != partnerID {
		return nil, NewError(http.StatusForbidden, "cannot view agents of another partner")
	}

	agents, err := models.ListUsers(ctx, s.DB, models.RoleAgent, &partnerID)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "failed to fetch partner agents", err)
	}
	return agents, nil
}
