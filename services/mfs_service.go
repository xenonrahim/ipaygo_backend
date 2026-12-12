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

func (s *MFSService) UpsertProvider(ctx context.Context, code, name, logoURL string, isActive bool) (*models.MFSProviderSetting, error) {
	row, err := models.UpsertMFSProvider(ctx, s.DB, code, name, logoURL, isActive)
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

func (s *MFSService) Add(ctx context.Context, actor *models.User, perms []string, targetID int64, provider, accountType, number, label string) (*models.MFSAccount, error) {
	if !canManageMFSFor(actor, perms, targetID) {
		return nil, NewError(http.StatusForbidden, "not allowed")
	}
	acc, err := models.CreateMFSAccount(ctx, s.DB, targetID, provider, accountType, number, label)
	switch {
	case errors.Is(err, models.ErrInvalidMFS):
		return nil, NewError(http.StatusBadRequest, "provider (bkash/nagad/rocket), type (p2p/p2c/p2a) and number are required")
	case errors.Is(err, models.ErrMFSOwnerRole):
		return nil, NewError(http.StatusUnprocessableEntity, "only agents and partners can hold MFS numbers")
	case errors.Is(err, models.ErrDuplicateMFS):
		return nil, NewError(http.StatusConflict, "that number is already registered")
	case errors.Is(err, models.ErrMFSNotFound):
		return nil, NewError(http.StatusNotFound, "user not found")
	case err != nil:
		return nil, WrapError(http.StatusInternalServerError, "failed to add cash point", err)
	default:
		return acc, nil
	}
}

func (s *MFSService) loadOwnerID(ctx context.Context, id int64) (int64, error) {
	var acc models.MFSAccount
	if err := s.DB.WithContext(ctx).First(&acc, id).Error; err != nil {
		return 0, err
	}
	return acc.UserID, nil
}

func (s *MFSService) Toggle(ctx context.Context, actor *models.User, perms []string, id int64, active bool) (*models.MFSAccount, error) {
	ownerID, err := s.loadOwnerID(ctx, id)
	if err != nil {
		return nil, NewError(http.StatusNotFound, "cash point not found")
	}
	if !canManageMFSFor(actor, perms, ownerID) {
		return nil, NewError(http.StatusForbidden, "not allowed")
	}
	acc, err := models.SetMFSActive(ctx, s.DB, id, active)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "failed to update cash point", err)
	}
	return acc, nil
}

func (s *MFSService) Delete(ctx context.Context, actor *models.User, perms []string, id int64) error {
	ownerID, err := s.loadOwnerID(ctx, id)
	if err != nil {
		return NewError(http.StatusNotFound, "cash point not found")
	}
	if !canManageMFSFor(actor, perms, ownerID) {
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
