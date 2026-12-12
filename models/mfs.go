package models

import (
	"context"
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"
)

// MFS providers and account types supported for agent/partner cash points.
const (
	MFSBkash  = "bkash"
	MFSNagad  = "nagad"
	MFSRocket = "rocket"

	MFSTypeP2P = "p2p"
	MFSTypeP2C = "p2c"
	MFSTypeP2A = "p2a"
)

var (
	ErrMFSNotFound  = errors.New("mfs number not found")
	ErrMFSInactive  = errors.New("mfs number is inactive")
	ErrMFSOwnerRole = errors.New("mfs number does not belong to an agent or partner")
	ErrInvalidMFS   = errors.New("invalid mfs provider or number")
	ErrDuplicateMFS = errors.New("mfs number already exists")
)

func IsValidMFSProvider(p string) bool {
	switch p {
	case MFSBkash, MFSNagad, MFSRocket:
		return true
	default:
		return false
	}
}

func IsValidMFSType(t string) bool {
	switch t {
	case MFSTypeP2P, MFSTypeP2C, MFSTypeP2A:
		return true
	default:
		return false
	}
}

// MFSProviderSetting stores operator metadata, custom logo, and active status.
type MFSProviderSetting struct {
	Code      string    `gorm:"primaryKey;size:16" json:"code"`
	Name      string    `gorm:"size:64;not null" json:"name"`
	LogoURL   string    `gorm:"column:logo_url;type:text;not null;default:''" json:"logo_url"`
	IsActive  bool      `gorm:"column:is_active;not null;default:true" json:"is_active"`
	UpdatedAt time.Time `json:"updated_at"`
}

func (MFSProviderSetting) TableName() string { return "mfs_providers" }

func ListMFSProviders(ctx context.Context, db *gorm.DB) ([]MFSProviderSetting, error) {
	rows := []MFSProviderSetting{}
	if err := db.WithContext(ctx).Order("code ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

func UpsertMFSProvider(ctx context.Context, db *gorm.DB, code, name, logoURL string, isActive bool) (*MFSProviderSetting, error) {
	code = strings.ToLower(strings.TrimSpace(code))
	name = strings.TrimSpace(name)
	if code == "" || name == "" {
		return nil, ErrInvalidMFS
	}
	row := MFSProviderSetting{
		Code:      code,
		Name:      name,
		LogoURL:   strings.TrimSpace(logoURL),
		IsActive:  isActive,
		UpdatedAt: time.Now(),
	}
	if err := db.WithContext(ctx).Save(&row).Error; err != nil {
		return nil, err
	}
	return &row, nil
}

// MFSAccount is a mobile-money cash point owned by an agent or partner.
type MFSAccount struct {
	ID          int64     `gorm:"primaryKey" json:"id"`
	UserID      int64     `gorm:"column:user_id;index;not null" json:"user_id"`
	Provider    string    `gorm:"size:16;not null" json:"provider"`
	AccountType string    `gorm:"column:account_type;size:16;not null;default:'p2p'" json:"account_type"`
	Number      string    `gorm:"size:24;uniqueIndex;not null" json:"number"`
	Label       string    `gorm:"size:64;not null;default:''" json:"label"`
	IsActive    bool      `gorm:"column:is_active;not null;default:true" json:"is_active"`
	CreatedAt   time.Time `json:"created_at"`

	// display-only
	OwnerName        string   `gorm:"-" json:"owner_name,omitempty"`
	OwnerRole        string   `gorm:"-" json:"owner_role,omitempty"`
	OwnerBalance     *float64 `gorm:"-" json:"owner_balance,omitempty"`
	OwnerPartnerName *string  `gorm:"-" json:"owner_partner_name,omitempty"`
}

func (MFSAccount) TableName() string { return "mfs_accounts" }

// CreateMFSAccount registers a new cash point for an agent or partner.
func CreateMFSAccount(ctx context.Context, db *gorm.DB, userID int64, provider, accountType, number, label string) (*MFSAccount, error) {
	provider = strings.ToLower(strings.TrimSpace(provider))
	accountType = strings.ToLower(strings.TrimSpace(accountType))
	if accountType == "" {
		accountType = MFSTypeP2P
	}
	number = strings.TrimSpace(number)
	if !IsValidMFSProvider(provider) || !IsValidMFSType(accountType) || number == "" {
		return nil, ErrInvalidMFS
	}

	owner, err := FindUserByID(ctx, db, userID)
	if err != nil {
		return nil, err
	}
	if owner == nil {
		return nil, ErrMFSNotFound
	}
	if owner.Role != RoleAgent && owner.Role != RolePartner {
		return nil, ErrMFSOwnerRole
	}

	var existing int64
	if err := db.WithContext(ctx).Model(&MFSAccount{}).Where("number = ?", number).Count(&existing).Error; err != nil {
		return nil, err
	}
	if existing > 0 {
		return nil, ErrDuplicateMFS
	}

	acc := MFSAccount{UserID: userID, Provider: provider, AccountType: accountType, Number: number, Label: label, IsActive: true}
	if err := db.WithContext(ctx).Create(&acc).Error; err != nil {
		return nil, err
	}
	acc.OwnerName, acc.OwnerRole = owner.Name, owner.Role
	return &acc, nil
}

// ListMFSAccounts returns the cash points owned by a user.
func ListMFSAccounts(ctx context.Context, db *gorm.DB, userID int64) ([]MFSAccount, error) {
	accounts := []MFSAccount{}
	if err := db.WithContext(ctx).Where("user_id = ?", userID).Order("id DESC").Find(&accounts).Error; err != nil {
		return nil, err
	}
	return accounts, nil
}

// ListAllMFSAccounts returns all MFS cash points enriched with owner details.
// If partnerID is non-nil, results are scoped to that partner and their agents.
func ListAllMFSAccounts(ctx context.Context, db *gorm.DB, provider string, partnerID *int64) ([]MFSAccount, error) {
	type row struct {
		ID               int64     `gorm:"column:id"`
		UserID           int64     `gorm:"column:user_id"`
		Provider         string    `gorm:"column:provider"`
		AccountType      string    `gorm:"column:account_type"`
		Number           string    `gorm:"column:number"`
		Label            string    `gorm:"column:label"`
		IsActive         bool      `gorm:"column:is_active"`
		CreatedAt        time.Time `gorm:"column:created_at"`
		OwnerName        string    `gorm:"column:owner_name"`
		OwnerRole        string    `gorm:"column:owner_role"`
		OwnerBalance     float64   `gorm:"column:owner_balance"`
		OwnerPartnerName *string   `gorm:"column:owner_partner_name"`
	}

	q := db.WithContext(ctx).
		Table("mfs_accounts AS m").
		Joins("JOIN users u ON u.id = m.user_id").
		Joins("LEFT JOIN users p ON p.id = u.partner_id").
		Select(`
			m.id, m.user_id, m.provider, m.account_type, m.number, m.label, m.is_active, m.created_at,
			u.name AS owner_name, u.role AS owner_role, u.balance::float8 AS owner_balance,
			p.name AS owner_partner_name
		`).
		Order("m.id DESC")

	if provider != "" {
		q = q.Where("m.provider = ?", strings.ToLower(strings.TrimSpace(provider)))
	}
	if partnerID != nil {
		q = q.Where("(u.id = ? OR u.partner_id = ?)", *partnerID, *partnerID)
	}

	var rows []row
	if err := q.Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]MFSAccount, 0, len(rows))
	for _, r := range rows {
		bal := r.OwnerBalance
		out = append(out, MFSAccount{
			ID:               r.ID,
			UserID:           r.UserID,
			Provider:         r.Provider,
			AccountType:      r.AccountType,
			Number:           r.Number,
			Label:            r.Label,
			IsActive:         r.IsActive,
			CreatedAt:        r.CreatedAt,
			OwnerName:        r.OwnerName,
			OwnerRole:        r.OwnerRole,
			OwnerBalance:     &bal,
			OwnerPartnerName: r.OwnerPartnerName,
		})
	}
	return out, nil
}

// SetMFSActive toggles a cash point on or off.
func SetMFSActive(ctx context.Context, db *gorm.DB, id int64, active bool) (*MFSAccount, error) {
	res := db.WithContext(ctx).Model(&MFSAccount{}).Where("id = ?", id).Update("is_active", active)
	if res.Error != nil {
		return nil, res.Error
	}
	if res.RowsAffected == 0 {
		return nil, ErrMFSNotFound
	}
	var acc MFSAccount
	if err := db.WithContext(ctx).First(&acc, id).Error; err != nil {
		return nil, err
	}
	return &acc, nil
}

// DeleteMFSAccount removes a cash point.
func DeleteMFSAccount(ctx context.Context, db *gorm.DB, id int64) error {
	return db.WithContext(ctx).Delete(&MFSAccount{}, id).Error
}

// FindMFSByNumber resolves an active cash point and its owner by number.
func FindMFSByNumber(ctx context.Context, db *gorm.DB, number string) (*MFSAccount, *User, error) {
	number = strings.TrimSpace(number)
	var acc MFSAccount
	err := db.WithContext(ctx).Where("number = ?", number).First(&acc).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil, ErrMFSNotFound
	}
	if err != nil {
		return nil, nil, err
	}
	if !acc.IsActive {
		return nil, nil, ErrMFSInactive
	}
	owner, err := FindUserByID(ctx, db, acc.UserID)
	if err != nil {
		return nil, nil, err
	}
	if owner == nil {
		return nil, nil, ErrMFSNotFound
	}
	return &acc, owner, nil
}
