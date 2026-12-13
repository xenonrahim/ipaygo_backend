package services

import (
	"context"
	"fmt"
	"net/http"
	"slices"

	"backend/models"

	"gorm.io/gorm"
)

var (
	allMFSProviders = []string{"bkash", "nagad", "rocket"}
	allMFSTypes     = []string{"personal", "merchant", "agent"}
)

type PartnerLimitItem struct {
	Provider              string  `json:"provider"`
	MFSType               string  `json:"mfs_type"`
	DepositCommissionPct  float64 `json:"deposit_commission_pct"`
	WithdrawCommissionPct float64 `json:"withdraw_commission_pct"`
}

type UserMFSChargeListResult struct {
	Charges       []models.UserMFSCharge `json:"charges"`
	PartnerLimits []PartnerLimitItem     `json:"partner_limits,omitempty"`
}

type PartnerAgentMFSChargeListResult struct {
	Charges       []models.RoleMFSCharge `json:"charges"`
	PartnerLimits []PartnerLimitItem     `json:"partner_limits"`
}

type ChargeService struct {
	DB *gorm.DB
}

type EffectiveMFSChargeRow struct {
	Provider string `json:"provider"`
	MFSType  string `json:"mfs_type"`
	models.ChargeRates
}

func (s *ChargeService) ListMyEffectiveCharges(ctx context.Context, actor *models.User) ([]EffectiveMFSChargeRow, error) {
	if actor == nil {
		return nil, NewError(http.StatusUnauthorized, "unauthorized")
	}
	rows := make([]EffectiveMFSChargeRow, 0, len(allMFSProviders)*len(allMFSTypes))
	for _, p := range allMFSProviders {
		for _, t := range allMFSTypes {
			r, err := models.ResolveEffectiveRates(ctx, s.DB, *actor, p, t)
			if err != nil {
				return nil, WrapError(http.StatusInternalServerError, "failed to resolve charges", err)
			}
			rows = append(rows, EffectiveMFSChargeRow{
				Provider:    p,
				MFSType:     t,
				ChargeRates: r,
			})
		}
	}
	return rows, nil
}

func (s *ChargeService) ListDefaults(ctx context.Context) ([]models.RoleCharge, error) {
	rows, err := models.ListRoleCharges(ctx, s.DB)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "failed to load default charges", err)
	}
	return rows, nil
}

func (s *ChargeService) UpdateRoleDefaults(ctx context.Context, roleName string, rates models.ChargeRates) (*models.RoleCharge, error) {
	exists, err := models.RoleExists(ctx, s.DB, roleName)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "failed to validate role", err)
	}
	if !exists {
		return nil, NewError(http.StatusNotFound, "role not found")
	}
	rc, err := models.UpsertRoleCharge(ctx, s.DB, roleName, rates)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "failed to save default charges", err)
	}
	return rc, nil
}

func (s *ChargeService) UpdateUserCharges(ctx context.Context, userID int64, rates models.ChargeRates) (*models.User, error) {
	u, err := models.UpdateUserCharges(ctx, s.DB, userID, rates)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "failed to update user charges", err)
	}
	if u == nil {
		return nil, NewError(http.StatusNotFound, "user not found")
	}
	return u, nil
}

func (s *ChargeService) GetProfitSummary(ctx context.Context) (*models.ProfitSummary, error) {
	summary, err := models.GetProfitSummary(ctx, s.DB)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "failed to load profit summary", err)
	}
	return summary, nil
}

func (s *ChargeService) ListRoleMFSDefaults(ctx context.Context, roleFilter string) ([]models.RoleMFSCharge, error) {
	rows, err := models.ListRoleMFSCharges(ctx, s.DB, roleFilter)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "failed to load role MFS charges", err)
	}
	return rows, nil
}

func (s *ChargeService) UpsertRoleMFSDefault(ctx context.Context, roleName, provider, mfsType string, rates models.ChargeRates) (*models.RoleMFSCharge, error) {
	if roleName != "default" {
		exists, err := models.RoleExists(ctx, s.DB, roleName)
		if err != nil {
			return nil, WrapError(http.StatusInternalServerError, "failed to validate role", err)
		}
		if !exists {
			return nil, NewError(http.StatusNotFound, "role not found")
		}
	}
	row, err := models.UpsertRoleMFSCharge(ctx, s.DB, roleName, provider, mfsType, rates)
	if err != nil {
		if err == models.ErrInvalidMFS {
			return nil, NewError(http.StatusBadRequest, "invalid provider or MFS type (personal/merchant/agent)")
		}
		return nil, WrapError(http.StatusInternalServerError, "failed to save role MFS charge", err)
	}
	return row, nil
}

func (s *ChargeService) DeleteRoleMFSDefault(ctx context.Context, roleName, provider, mfsType string) error {
	if err := models.DeleteRoleMFSCharge(ctx, s.DB, roleName, provider, mfsType); err != nil {
		return WrapError(http.StatusInternalServerError, "failed to delete role MFS charge", err)
	}
	return nil
}

func hasAnyPerm(perms []string, wanted ...string) bool {
	for _, w := range wanted {
		if slices.Contains(perms, w) {
			return true
		}
	}
	return false
}

func canManageUserMFS(actor *models.User, perms []string, target *models.User) bool {
	if actor == nil || target == nil {
		return false
	}
	if actor.Role == models.RolePartner {
		return target.Role == models.RoleAgent && target.PartnerID != nil && *target.PartnerID == actor.ID
	}
	return hasAnyPerm(perms, "balance:manage", "users:update")
}

func canManagePartnerAgentDefaults(actor *models.User, perms []string, partnerID int64) bool {
	if actor == nil {
		return false
	}
	if actor.Role == models.RolePartner {
		return actor.ID == partnerID
	}
	return hasAnyPerm(perms, "roles:manage", "balance:manage", "users:update")
}

func (s *ChargeService) getPartnerLimits(ctx context.Context, partnerID int64) ([]PartnerLimitItem, error) {
	partner, err := models.FindUserByID(ctx, s.DB, partnerID)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "database error", err)
	}
	if partner == nil || partner.Role != models.RolePartner {
		return nil, NewError(http.StatusNotFound, "partner not found")
	}
	limits := make([]PartnerLimitItem, 0, len(allMFSProviders)*len(allMFSTypes))
	for _, p := range allMFSProviders {
		for _, t := range allMFSTypes {
			r, err := models.ResolveEffectiveRates(ctx, s.DB, *partner, p, t)
			if err != nil {
				return nil, WrapError(http.StatusInternalServerError, "failed to resolve partner commission", err)
			}
			limits = append(limits, PartnerLimitItem{
				Provider:              p,
				MFSType:               t,
				DepositCommissionPct:  r.DepositCommissionPct,
				WithdrawCommissionPct: r.WithdrawCommissionPct,
			})
		}
	}
	return limits, nil
}

func (s *ChargeService) validateAgentCommissionCap(ctx context.Context, partnerID int64, provider, mfsType string, rates models.ChargeRates) error {
	partner, err := models.FindUserByID(ctx, s.DB, partnerID)
	if err != nil {
		return WrapError(http.StatusInternalServerError, "database error", err)
	}
	if partner == nil {
		return NewError(http.StatusNotFound, "partner not found")
	}
	partnerRates, err := models.ResolveEffectiveRates(ctx, s.DB, *partner, provider, mfsType)
	if err != nil {
		return WrapError(http.StatusInternalServerError, "failed to resolve partner commission", err)
	}
	if rates.DepositCommissionPct > partnerRates.DepositCommissionPct {
		return NewError(
			http.StatusBadRequest,
			fmt.Sprintf("deposit commission (%.2f%%) cannot exceed partner's commission (%.2f%%)", rates.DepositCommissionPct, partnerRates.DepositCommissionPct),
		)
	}
	if rates.WithdrawCommissionPct > partnerRates.WithdrawCommissionPct {
		return NewError(
			http.StatusBadRequest,
			fmt.Sprintf("withdraw commission (%.2f%%) cannot exceed partner's commission (%.2f%%)", rates.WithdrawCommissionPct, partnerRates.WithdrawCommissionPct),
		)
	}
	return nil
}

func (s *ChargeService) ListUserMFSCharges(ctx context.Context, userID int64) (*UserMFSChargeListResult, error) {
	u, err := models.FindUserByID(ctx, s.DB, userID)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "database error", err)
	}
	if u == nil {
		return nil, NewError(http.StatusNotFound, "user not found")
	}
	rows, err := models.ListUserMFSCharges(ctx, s.DB, userID)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "failed to load user MFS charges", err)
	}
	res := &UserMFSChargeListResult{Charges: rows}
	if u.Role == models.RoleAgent && u.PartnerID != nil {
		limits, err := s.getPartnerLimits(ctx, *u.PartnerID)
		if err != nil {
			return nil, err
		}
		res.PartnerLimits = limits
	}
	return res, nil
}

func (s *ChargeService) UpsertUserMFSCharge(ctx context.Context, actor *models.User, perms []string, userID int64, provider, mfsType string, rates models.ChargeRates) (*models.UserMFSCharge, error) {
	u, err := models.FindUserByID(ctx, s.DB, userID)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "database error", err)
	}
	if u == nil {
		return nil, NewError(http.StatusNotFound, "user not found")
	}
	if !canManageUserMFS(actor, perms, u) {
		return nil, NewError(http.StatusForbidden, "not allowed to modify this user's rates")
	}
	if u.Role == models.RoleAgent && u.PartnerID != nil {
		if err := s.validateAgentCommissionCap(ctx, *u.PartnerID, provider, mfsType, rates); err != nil {
			return nil, err
		}
	}
	row, err := models.UpsertUserMFSCharge(ctx, s.DB, userID, provider, mfsType, rates)
	if err != nil {
		if err == models.ErrInvalidMFS {
			return nil, NewError(http.StatusBadRequest, "invalid provider or MFS type (personal/merchant/agent)")
		}
		return nil, WrapError(http.StatusInternalServerError, "failed to save user MFS charge", err)
	}
	return row, nil
}

func (s *ChargeService) DeleteUserMFSCharge(ctx context.Context, actor *models.User, perms []string, userID int64, provider, mfsType string) error {
	u, err := models.FindUserByID(ctx, s.DB, userID)
	if err != nil {
		return WrapError(http.StatusInternalServerError, "database error", err)
	}
	if u == nil {
		return NewError(http.StatusNotFound, "user not found")
	}
	if !canManageUserMFS(actor, perms, u) {
		return NewError(http.StatusForbidden, "not allowed to modify this user's rates")
	}
	if err := models.DeleteUserMFSCharge(ctx, s.DB, userID, provider, mfsType); err != nil {
		return WrapError(http.StatusInternalServerError, "failed to delete user MFS charge", err)
	}
	return nil
}

func (s *ChargeService) ListPartnerAgentMFSCharges(ctx context.Context, actor *models.User, perms []string, partnerID int64) (*PartnerAgentMFSChargeListResult, error) {
	if !canManagePartnerAgentDefaults(actor, perms, partnerID) {
		return nil, NewError(http.StatusForbidden, "not allowed to view this partner's agent rates")
	}
	limits, err := s.getPartnerLimits(ctx, partnerID)
	if err != nil {
		return nil, err
	}
	rows, err := models.ListRoleMFSCharges(ctx, s.DB, models.PartnerAgentRoleKey(partnerID))
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "failed to load partner agent MFS charges", err)
	}
	return &PartnerAgentMFSChargeListResult{
		Charges:       rows,
		PartnerLimits: limits,
	}, nil
}

func (s *ChargeService) UpsertPartnerAgentMFSCharge(ctx context.Context, actor *models.User, perms []string, partnerID int64, provider, mfsType string, rates models.ChargeRates) (*models.RoleMFSCharge, error) {
	if !canManagePartnerAgentDefaults(actor, perms, partnerID) {
		return nil, NewError(http.StatusForbidden, "not allowed to modify this partner's agent rates")
	}
	partner, err := models.FindUserByID(ctx, s.DB, partnerID)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "database error", err)
	}
	if partner == nil || partner.Role != models.RolePartner {
		return nil, NewError(http.StatusNotFound, "partner not found")
	}
	if err := s.validateAgentCommissionCap(ctx, partnerID, provider, mfsType, rates); err != nil {
		return nil, err
	}
	row, err := models.UpsertRoleMFSCharge(ctx, s.DB, models.PartnerAgentRoleKey(partnerID), provider, mfsType, rates)
	if err != nil {
		if err == models.ErrInvalidMFS {
			return nil, NewError(http.StatusBadRequest, "invalid provider or MFS type (personal/merchant/agent)")
		}
		return nil, WrapError(http.StatusInternalServerError, "failed to save partner agent MFS charge", err)
	}
	return row, nil
}

func (s *ChargeService) DeletePartnerAgentMFSCharge(ctx context.Context, actor *models.User, perms []string, partnerID int64, provider, mfsType string) error {
	if !canManagePartnerAgentDefaults(actor, perms, partnerID) {
		return NewError(http.StatusForbidden, "not allowed to modify this partner's agent rates")
	}
	if err := models.DeleteRoleMFSCharge(ctx, s.DB, models.PartnerAgentRoleKey(partnerID), provider, mfsType); err != nil {
		return WrapError(http.StatusInternalServerError, "failed to delete partner agent MFS charge", err)
	}
	return nil
}
