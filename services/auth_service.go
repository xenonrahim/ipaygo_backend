package services

import (
	"context"
	"net/http"

	"backend/config"
	"backend/models"
	"backend/utils"

	"gorm.io/gorm"
)

type AuthService struct {
	Cfg *config.Config
	DB  *gorm.DB
}

type AuthSession struct {
	Token       string       `json:"token"`
	User        *models.User `json:"user"`
	Permissions []string     `json:"permissions"`
}

func (s *AuthService) Login(ctx context.Context, email, password string) (*AuthSession, error) {
	user, err := models.FindUserByEmail(ctx, s.DB, email)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "database error", err)
	}
	if user == nil || !utils.CheckPassword(user.PasswordHash, password) {
		return nil, NewError(http.StatusUnauthorized, "invalid email or password")
	}
	if !user.IsActive {
		return nil, NewError(http.StatusForbidden, "account is inactive")
	}

	return s.buildSession(ctx, user)
}

func (s *AuthService) Impersonate(ctx context.Context, actor *models.User, targetID int64) (*AuthSession, error) {
	if actor == nil || actor.Role != models.RoleAdmin {
		return nil, NewError(http.StatusForbidden, "only admins can sign in as another user")
	}

	target, err := models.FindUserByID(ctx, s.DB, targetID)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "database error", err)
	}
	if target == nil {
		return nil, NewError(http.StatusNotFound, "user not found")
	}
	if !target.IsActive {
		return nil, NewError(http.StatusForbidden, "account is inactive")
	}

	return s.buildSession(ctx, target)
}

func (s *AuthService) buildSession(ctx context.Context, user *models.User) (*AuthSession, error) {
	perms, err := models.GetRolePermissions(ctx, s.DB, user.Role)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "failed to load permissions", err)
	}

	token, err := utils.GenerateToken(s.Cfg.JWTSecret, user.ID, user.Email, user.Role)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "failed to generate token", err)
	}

	return &AuthSession{
		Token:       token,
		User:        user,
		Permissions: perms,
	}, nil
}
