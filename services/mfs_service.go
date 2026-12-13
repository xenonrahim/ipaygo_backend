package services

import (
	"context"
	"errors"
	"net/http"

	"backend/models"

	"gorm.io/gorm"
)

type MFSService struct {
	DB *gorm.DB
}

type MFSLookupResult struct {
	Number      string `json:"number"`
	Provider    string `json:"provider"`
	AccountType string `json:"account_type"`
	OwnerID     int64  `json:"owner_id"`
	OwnerName   string `json:"owner_name"`
	OwnerRole   string `json:"owner_role"`
}

func canManageMFSFor(actor *models.User, perms []string, targetID int64) bool {
	if actor != nil && actor.ID == targetID {
		return true
	}
	for _, p := range perms {
		if p == "balance:manage" || p == "users:update" || p == "agents:manage" {
			return true
		}
	}
	return false
}

func (s *MFSService) ListProviders(ctx context.Context) ([]models.MFSProviderSetting, error) {
	rows, err := models.ListMFSProviders(ctx, s.DB)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "failed to load MFS providers", err)
	}
	return rows, nil
}

func (s *MFSService) UpsertProvider(ctx context.Context, code, name, logoURL string, isActive, p2pEnabled, p2cEnabled, p2aEnabled bool, minAmount, maxAmount, dailyLimit float64, ch models.MFSChannelLimits) (*models.MFSProviderSetting, error) {
	row, err := models.UpsertMFSProvider(ctx, s.DB, code, name, logoURL, isActive, p2pEnabled, p2cEnabled, p2aEnabled, minAmount, maxAmount, dailyLimit, ch)
	if errors.Is(err, models.ErrInvalidMFS) {
		return nil, NewError(http.StatusBadRequest, "provider code and name are required")
	}
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "failed to save MFS provider", err)
	}
	return row, nil
}

func (s *MFSService) ListAll(ctx context.Context, actor *models.User, provider string) ([]models.MFSAccount, error) {
	var partnerID *int64
	if actor != nil && actor.Role == models.RolePartner {
		pid := actor.ID
		partnerID = &pid
	}
	accounts, err := models.ListAllMFSAccounts(ctx, s.DB, provider, partnerID)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "failed to load MFS numbers", err)
	}
	return accounts, nil
}

func (s *MFSService) List(ctx context.Context, actor *models.User, perms []string, targetID int64) ([]models.MFSAccount, error) {
	if !canManageMFSFor(actor, perms, targetID) {
		return nil, NewError(http.StatusForbidden, "not allowed")
	}
	accounts, err := models.ListMFSAccounts(ctx, s.DB, targetID)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "failed to load cash points", err)
	}
	return accounts, nil
}

func (s *MFSService) Add(ctx context.Context, actor *models.User, perms []string, targetID int64, provider, accountType, number, label string, minAmount, maxAmount, dailyLimit *float64) (*models.MFSAccount, error) {
	if actor != nil && actor.Role != models.RoleAdmin && actor.KYCStatus != models.KYCVerified {
		return nil, NewError(http.StatusForbidden, "your account KYC is not verified yet — waiting for admin approval")
	}
	if !canManageMFSFor(actor, perms, targetID) {
		return nil, NewError(http.StatusForbidden, "not allowed")
	}
	autoApprove := actor != nil && actor.Role == models.RoleAdmin
	acc, err := models.CreateMFSAccount(ctx, s.DB, targetID, provider, accountType, number, label, autoApprove, minAmount, maxAmount, dailyLimit)
	switch {
	case errors.Is(err, models.ErrInvalidMFS):
		return nil, NewError(http.StatusBadRequest, "provider (bkash/nagad/rocket), type (p2p/p2c/p2a) and number are required")
	case errors.Is(err, models.ErrMFSOwnerRole):
		return nil, NewError(http.StatusUnprocessableEntity, "only agents and partners can hold MFS numbers")
	case errors.Is(err, models.ErrDuplicateMFS):
		return nil, NewError(http.StatusConflict, "this MFS number is already registered to an account")
	case errors.Is(err, models.ErrMFSNotFound):
		return nil, NewError(http.StatusNotFound, "user not found")
	case err != nil:
		return nil, WrapError(http.StatusInternalServerError, "failed to add cash point", err)
	default:
		return acc, nil
	}
}

func (s *MFSService) loadMFS(ctx context.Context, id int64) (*models.MFSAccount, error) {
	var acc models.MFSAccount
	if err := s.DB.WithContext(ctx).First(&acc, id).Error; err != nil {
		return nil, err
	}
	return &acc, nil
}

func (s *MFSService) Toggle(ctx context.Context, actor *models.User, perms []string, id int64, active bool, status string) (*models.MFSAccount, error) {
	existing, err := s.loadMFS(ctx, id)
	if err != nil {
		return nil, NewError(http.StatusNotFound, "cash point not found")
	}
	if !canManageMFSFor(actor, perms, existing.UserID) {
		return nil, NewError(http.StatusForbidden, "not allowed")
	}

	isAdmin := actor != nil && actor.Role == models.RoleAdmin
	if !isAdmin && existing.Status != "" && existing.Status != models.MFSStatusApproved {
		return nil, NewError(http.StatusForbidden, "this number is waiting for admin approval")
	}

	nextStatus := ""
	if isAdmin {
		switch status {
		case models.MFSStatusApproved:
			nextStatus = models.MFSStatusApproved
			active = true
		case models.MFSStatusRejected:
			nextStatus = models.MFSStatusRejected
			active = false
		default:
			if active && existing.Status != models.MFSStatusApproved {
				nextStatus = models.MFSStatusApproved
			}
		}
	}

	acc, err := models.SetMFSStatus(ctx, s.DB, id, active, nextStatus)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "failed to update cash point", err)
	}
	return acc, nil
}

func (s *MFSService) UpdateLimits(ctx context.Context, actor *models.User, perms []string, id int64, minAmount, maxAmount, dailyLimit float64) (*models.MFSAccount, error) {
	existing, err := s.loadMFS(ctx, id)
	if err != nil {
		return nil, NewError(http.StatusNotFound, "cash point not found")
	}
	if !canManageMFSFor(actor, perms, existing.UserID) {
		return nil, NewError(http.StatusForbidden, "not allowed")
	}
	acc, err := models.UpdateMFSLimits(ctx, s.DB, id, minAmount, maxAmount, dailyLimit)
	if errors.Is(err, models.ErrInvalidMFS) {
		return nil, NewError(http.StatusBadRequest, "invalid limits (min >= 0, max > 0, daily > 0)")
	}
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "failed to update limits", err)
	}
	return acc, nil
}

func (s *MFSService) Delete(ctx context.Context, actor *models.User, perms []string, id int64) error {
	existing, err := s.loadMFS(ctx, id)
	if err != nil {
		return NewError(http.StatusNotFound, "cash point not found")
	}
	if !canManageMFSFor(actor, perms, existing.UserID) {
		return NewError(http.StatusForbidden, "not allowed")
	}
	if err := models.DeleteMFSAccount(ctx, s.DB, id); err != nil {
		return WrapError(http.StatusInternalServerError, "failed to remove cash point", err)
	}
	return nil
}

func (s *MFSService) Lookup(ctx context.Context, number string) (*MFSLookupResult, error) {
	if number == "" {
		return nil, NewError(http.StatusBadRequest, "number is required")
	}
	acc, owner, err := models.FindMFSByNumber(ctx, s.DB, number)
	switch {
	case errors.Is(err, models.ErrMFSNotFound):
		return nil, NewError(http.StatusNotFound, "number not registered")
	case errors.Is(err, models.ErrMFSInactive):
		return nil, NewError(http.StatusUnprocessableEntity, "number is inactive")
	case err != nil:
		return nil, WrapError(http.StatusInternalServerError, "lookup failed", err)
	default:
		return &MFSLookupResult{
			Number:      acc.Number,
			Provider:    acc.Provider,
			AccountType: acc.AccountType,
			OwnerID:     owner.ID,
			OwnerName:   owner.Name,
			OwnerRole:   owner.Role,
		}, nil
	}
}
