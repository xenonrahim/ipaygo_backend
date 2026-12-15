package services

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log"
	"net/http"
	"strings"
	"time"

	"backend/models"
	"backend/utils"

	"gorm.io/gorm"
)

type UserService struct {
	DB *gorm.DB
}

type CreateUserInput struct {
	Name              string
	Email             string
	Password          string
	Role              string
	PartnerID         *int64
	KYCBusiness       string
	KYCPhone          string
	KYCNID            string
	KYCStatus         string
	RedirectURL       string
	CreditLimit       *float64
	IsActive          *bool
	DepositChargePct  *float64
	WithdrawChargePct *float64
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
		if partnerID != nil && *partnerID > 0 {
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
	} else {
		partnerID = nil
	}

	if input.CreditLimit != nil && *input.CreditLimit < 0 {
		return nil, NewError(http.StatusBadRequest, "credit_limit cannot be negative")
	}
	if input.DepositChargePct != nil && (*input.DepositChargePct < 0 || *input.DepositChargePct > 100) {
		return nil, NewError(http.StatusBadRequest, "deposit_charge_pct must be between 0 and 100")
	}
	if input.WithdrawChargePct != nil && (*input.WithdrawChargePct < 0 || *input.WithdrawChargePct > 100) {
		return nil, NewError(http.StatusBadRequest, "withdraw_charge_pct must be between 0 and 100")
	}
	kycStatus := strings.TrimSpace(input.KYCStatus)
	if kycStatus != "" && kycStatus != models.KYCVerified && kycStatus != models.KYCPending {
		return nil, NewError(http.StatusBadRequest, "kyc_status must be verified or pending")
	}

	opts := models.CreateUserOptions{
		KYCBusiness: strings.TrimSpace(input.KYCBusiness),
		KYCPhone:    strings.TrimSpace(input.KYCPhone),
		KYCNID:      strings.TrimSpace(input.KYCNID),
		RedirectURL: strings.TrimSpace(input.RedirectURL),
	}
	if actor.Role != models.RolePartner {
		opts.KYCStatus = kycStatus
		opts.CreditLimit = input.CreditLimit
		opts.IsActive = input.IsActive
		opts.DepositChargePct = input.DepositChargePct
		opts.WithdrawChargePct = input.WithdrawChargePct
	}

	hash, err := utils.HashPassword(input.Password)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "failed to hash password", err)
	}

	user, err := models.CreateUserWithOptions(ctx, s.DB, input.Name, strings.ToLower(input.Email), hash, input.Role, partnerID, opts)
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

func (s *UserService) DeleteUser(ctx context.Context, actor *models.User, targetID int64) error {
	if targetID == actor.ID {
		return NewError(http.StatusBadRequest, "cannot delete your own account")
	}

	target, err := models.FindUserByID(ctx, s.DB, targetID)
	if err != nil {
		return WrapError(http.StatusInternalServerError, "database error", err)
	}
	if target == nil {
		return NewError(http.StatusNotFound, "user not found")
	}

	if actor.Role == models.RolePartner {
		if target.PartnerID == nil || *target.PartnerID != actor.ID {
			return NewError(http.StatusForbidden, "you can only manage your own agents")
		}
	}

	deleted, err := models.DeleteUserPermanently(ctx, s.DB, targetID)
	if err != nil {
		return WrapError(http.StatusInternalServerError, "failed to delete user", err)
	}
	if !deleted {
		return NewError(http.StatusNotFound, "user not found")
	}
	return nil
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
		if partnerID != nil && *partnerID > 0 {
			partner, err := models.FindUserByID(ctx, s.DB, *partnerID)
			if err != nil {
				return nil, WrapError(http.StatusInternalServerError, "failed to validate partner", err)
			}
			if partner == nil || partner.Role != models.RolePartner {
				return nil, NewError(http.StatusBadRequest, "partner_id must reference a valid partner")
			}
			fields["partner_id"] = *partnerID
		} else {
			fields["partner_id"] = nil
		}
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

type ReviewKYCInput struct {
	Status      string
	Note        string
	PartnerID   *int64
	KYCPhone    *string
	KYCNID      *string
	KYCBusiness *string
	KYCPhoto    *string
	KYCDocument *string
}

func (s *UserService) ReviewKYC(ctx context.Context, actor *models.User, targetID int64, input ReviewKYCInput) (*models.User, error) {
	if actor == nil || actor.Role != models.RoleAdmin {
		return nil, NewError(http.StatusForbidden, "only admins can review KYC")
	}
	target, err := models.FindUserByID(ctx, s.DB, targetID)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "database error", err)
	}
	if target == nil {
		return nil, NewError(http.StatusNotFound, "user not found")
	}

	status := strings.ToLower(strings.TrimSpace(input.Status))
	if status != models.KYCVerified && status != models.KYCRejected && status != models.KYCPending {
		return nil, NewError(http.StatusBadRequest, "status must be verified, rejected, or pending")
	}

	fields := map[string]any{
		"kyc_status": status,
		"kyc_note":   strings.TrimSpace(input.Note),
	}
	if input.KYCPhone != nil {
		fields["kyc_phone"] = strings.TrimSpace(*input.KYCPhone)
	}
	if input.KYCNID != nil {
		fields["kyc_nid"] = strings.TrimSpace(*input.KYCNID)
	}
	if input.KYCBusiness != nil {
		fields["kyc_business"] = strings.TrimSpace(*input.KYCBusiness)
	}
	if input.KYCPhoto != nil {
		fields["kyc_photo"] = strings.TrimSpace(*input.KYCPhoto)
	}
	if input.KYCDocument != nil {
		fields["kyc_document"] = strings.TrimSpace(*input.KYCDocument)
	}
	if status == models.KYCVerified {
		now := time.Now()
		fields["kyc_verified_at"] = &now
	} else {
		fields["kyc_verified_at"] = nil
	}

	if target.Role == models.RoleAgent && input.PartnerID != nil {
		partner, err := models.FindUserByID(ctx, s.DB, *input.PartnerID)
		if err != nil {
			return nil, WrapError(http.StatusInternalServerError, "failed to validate partner", err)
		}
		if partner == nil || partner.Role != models.RolePartner {
			return nil, NewError(http.StatusBadRequest, "partner_id must reference a valid partner")
		}
		fields["partner_id"] = *input.PartnerID
	}

	// For agents, try to create their account on the upstream aggregator.
	// If upstream provisioning fails, upstream_sync_error is recorded on the user
	// without blocking local KYC approval.
	if status == models.KYCVerified && target.Role == models.RoleAgent && strings.TrimSpace(target.UpstreamMemberID) == "" {
		buf := make([]byte, 8)
		_, _ = rand.Read(buf)
		pwd := "Ag#" + hex.EncodeToString(buf)
		if err := ProvisionUpstreamAgent(ctx, s.DB, target, pwd); err != nil {
			log.Printf("[kyc] upstream agent provisioning failed for user=%d (continuing KYC approval): %v", target.ID, err)
		}
	}

	updated, err := models.UpdateUserFields(ctx, s.DB, targetID, fields)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "failed to update KYC status", err)
	}
	if updated != nil {
		switch status {
		case models.KYCVerified:
			models.NotifyUser(ctx, s.DB, updated.ID, "KYC Verified", "Your account has been verified by an administrator. All modules are now unlocked.", "success", "/overview", nil)
		case models.KYCRejected:
			msg := "Your KYC submission was rejected. Please review and resubmit your details."
			if strings.TrimSpace(input.Note) != "" {
				msg = "KYC rejected: " + strings.TrimSpace(input.Note)
			}
			models.NotifyUser(ctx, s.DB, updated.ID, "KYC Rejected", msg, "danger", "/account", nil)
		}
	}
	return updated, nil
}

func (s *UserService) SetUserPassword(ctx context.Context, actor *models.User, targetID int64, newPassword string) error {
	if actor == nil || actor.Role != models.RoleAdmin {
		return NewError(http.StatusForbidden, "only admins can change user passwords")
	}
	if len(newPassword) < 6 {
		return NewError(http.StatusBadRequest, "password must be at least 6 characters")
	}
	target, err := models.FindUserByID(ctx, s.DB, targetID)
	if err != nil {
		return WrapError(http.StatusInternalServerError, "database error", err)
	}
	if target == nil {
		return NewError(http.StatusNotFound, "user not found")
	}
	hash, err := utils.HashPassword(newPassword)
	if err != nil {
		return WrapError(http.StatusInternalServerError, "failed to hash password", err)
	}
	if _, err := models.UpdateUserFields(ctx, s.DB, targetID, map[string]any{
		"password_hash": hash,
		"token_version": gorm.Expr("token_version + 1"),
	}); err != nil {
		return WrapError(http.StatusInternalServerError, "failed to update password", err)
	}
	return nil
}
