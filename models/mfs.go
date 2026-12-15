package models

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"

	"gorm.io/gorm"
)

// MFS providers and account types supported for agent/partner cash points.
const (
	MFSBkash  = "bkash"
	MFSNagad  = "nagad"
	MFSRocket = "rocket"

	MFSTypePersonal = "personal"
	MFSTypeMerchant = "merchant"
	MFSTypeAgent    = "agent"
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
	case MFSTypePersonal, MFSTypeMerchant, MFSTypeAgent:
		return true
	default:
		return false
	}
}

// MFSChannelLimits holds per-SIM default limits for a single channel (Personal, Merchant, or Agent).
type MFSChannelLimits struct {
	PersonalMinAmount  float64
	PersonalMaxAmount  float64
	PersonalDailyLimit float64
	MerchantMinAmount  float64
	MerchantMaxAmount  float64
	MerchantDailyLimit float64
	AgentMinAmount     float64
	AgentMaxAmount     float64
	AgentDailyLimit    float64
}

// MFSProviderSetting stores operator metadata, custom logo, channel availability, per-channel limits, and active status.
type MFSProviderSetting struct {
	Code               string    `gorm:"primaryKey;size:16" json:"code"`
	Name               string    `gorm:"size:64;not null" json:"name"`
	LogoURL            string    `gorm:"column:logo_url;type:text;not null;default:''" json:"logo_url"`
	IsActive           bool      `gorm:"column:is_active;not null;default:true" json:"is_active"`
	PersonalEnabled    bool      `gorm:"column:p2p_enabled;not null;default:true" json:"personal_enabled"`
	MerchantEnabled    bool      `gorm:"column:p2c_enabled;not null;default:true" json:"merchant_enabled"`
	AgentEnabled       bool      `gorm:"column:p2a_enabled;not null;default:true" json:"agent_enabled"`
	MinAmount          float64   `gorm:"column:min_amount;not null;default:10" json:"min_amount"`
	MaxAmount          float64   `gorm:"column:max_amount;not null;default:25000" json:"max_amount"`
	DailyLimit         float64   `gorm:"column:daily_limit;not null;default:200000" json:"daily_limit"`
	PersonalMinAmount  float64   `gorm:"column:p2p_min_amount;not null;default:10" json:"personal_min_amount"`
	PersonalMaxAmount  float64   `gorm:"column:p2p_max_amount;not null;default:25000" json:"personal_max_amount"`
	PersonalDailyLimit float64   `gorm:"column:p2p_daily_limit;not null;default:200000" json:"personal_daily_limit"`
	MerchantMinAmount  float64   `gorm:"column:p2c_min_amount;not null;default:10" json:"merchant_min_amount"`
	MerchantMaxAmount  float64   `gorm:"column:p2c_max_amount;not null;default:25000" json:"merchant_max_amount"`
	MerchantDailyLimit float64   `gorm:"column:p2c_daily_limit;not null;default:200000" json:"merchant_daily_limit"`
	AgentMinAmount     float64   `gorm:"column:p2a_min_amount;not null;default:10" json:"agent_min_amount"`
	AgentMaxAmount     float64   `gorm:"column:p2a_max_amount;not null;default:25000" json:"agent_max_amount"`
	AgentDailyLimit    float64   `gorm:"column:p2a_daily_limit;not null;default:200000" json:"agent_daily_limit"`
	UpdatedAt          time.Time `json:"updated_at"`
}

func (MFSProviderSetting) TableName() string { return "mfs_providers" }

func normalizeLimitTriple(minV, maxV, dailyV, fbMin, fbMax, fbDaily float64) (float64, float64, float64) {
	if minV <= 0 {
		minV = fbMin
	}
	if maxV <= 0 {
		maxV = fbMax
	}
	if dailyV <= 0 {
		dailyV = fbDaily
	}
	return minV, maxV, dailyV
}

// ChannelDefaultLimits returns the per-SIM default (min, max, daily) for the given account type.
func (p MFSProviderSetting) ChannelDefaultLimits(accountType string) (float64, float64, float64) {
	fbMin, fbMax, fbDaily := normalizeLimitTriple(p.MinAmount, p.MaxAmount, p.DailyLimit, 10, 25000, 200000)
	switch strings.ToLower(strings.TrimSpace(accountType)) {
	case MFSTypeMerchant:
		return normalizeLimitTriple(p.MerchantMinAmount, p.MerchantMaxAmount, p.MerchantDailyLimit, fbMin, fbMax, fbDaily)
	case MFSTypeAgent:
		return normalizeLimitTriple(p.AgentMinAmount, p.AgentMaxAmount, p.AgentDailyLimit, fbMin, fbMax, fbDaily)
	default:
		return normalizeLimitTriple(p.PersonalMinAmount, p.PersonalMaxAmount, p.PersonalDailyLimit, fbMin, fbMax, fbDaily)
	}
}

func ListMFSProviders(ctx context.Context, db *gorm.DB) ([]MFSProviderSetting, error) {
	rows := []MFSProviderSetting{}
	if err := db.WithContext(ctx).Order("code ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

func UpsertMFSProvider(ctx context.Context, db *gorm.DB, code, name, logoURL string, isActive, personalEnabled, merchantEnabled, agentEnabled bool, minAmount, maxAmount, dailyLimit float64, ch MFSChannelLimits) (*MFSProviderSetting, error) {
	code = strings.ToLower(strings.TrimSpace(code))
	name = strings.TrimSpace(name)
	if code == "" || name == "" {
		return nil, ErrInvalidMFS
	}
	minAmount, maxAmount, dailyLimit = normalizeLimitTriple(minAmount, maxAmount, dailyLimit, 10, 25000, 200000)
	personalMin, personalMax, personalDaily := normalizeLimitTriple(ch.PersonalMinAmount, ch.PersonalMaxAmount, ch.PersonalDailyLimit, minAmount, maxAmount, dailyLimit)
	merchantMin, merchantMax, merchantDaily := normalizeLimitTriple(ch.MerchantMinAmount, ch.MerchantMaxAmount, ch.MerchantDailyLimit, minAmount, maxAmount, dailyLimit)
	agentMin, agentMax, agentDaily := normalizeLimitTriple(ch.AgentMinAmount, ch.AgentMaxAmount, ch.AgentDailyLimit, minAmount, maxAmount, dailyLimit)

	row := MFSProviderSetting{
		Code:               code,
		Name:               name,
		LogoURL:            strings.TrimSpace(logoURL),
		IsActive:           isActive,
		PersonalEnabled:    personalEnabled,
		MerchantEnabled:    merchantEnabled,
		AgentEnabled:       agentEnabled,
		MinAmount:          personalMin,
		MaxAmount:          personalMax,
		DailyLimit:         personalDaily,
		PersonalMinAmount:  personalMin,
		PersonalMaxAmount:  personalMax,
		PersonalDailyLimit: personalDaily,
		MerchantMinAmount:  merchantMin,
		MerchantMaxAmount:  merchantMax,
		MerchantDailyLimit: merchantDaily,
		AgentMinAmount:     agentMin,
		AgentMaxAmount:     agentMax,
		AgentDailyLimit:    agentDaily,
		UpdatedAt:          time.Now(),
	}
	if err := db.WithContext(ctx).Save(&row).Error; err != nil {
		return nil, err
	}
	return &row, nil
}

const (
	MFSStatusPending  = "pending"
	MFSStatusApproved = "approved"
	MFSStatusRejected = "rejected"
)

// MFSAccount is a mobile-money cash point owned by an agent or partner.
type MFSAccount struct {
	ID          int64     `gorm:"primaryKey" json:"id"`
	UserID      int64     `gorm:"column:user_id;index;not null" json:"user_id"`
	Provider    string    `gorm:"size:16;not null;uniqueIndex:idx_mfs_num_prov_type" json:"provider"`
	AccountType string    `gorm:"column:account_type;size:16;not null;default:'personal';uniqueIndex:idx_mfs_num_prov_type" json:"account_type"`
	Number      string    `gorm:"size:24;not null;uniqueIndex:idx_mfs_num_prov_type" json:"number"`
	Label       string    `gorm:"size:64;not null;default:''" json:"label"`
	Status      string    `gorm:"size:16;not null;default:'approved'" json:"status"`
	IsActive    bool      `gorm:"column:is_active;not null;default:true" json:"is_active"`
	MinAmount   float64   `gorm:"column:min_amount;not null;default:10" json:"min_amount"`
	MaxAmount   float64   `gorm:"column:max_amount;not null;default:25000" json:"max_amount"`
	DailyLimit  float64   `gorm:"column:daily_limit;not null;default:200000" json:"daily_limit"`
	CreatedAt   time.Time `json:"created_at"`

	// display-only
	OwnerName        string   `gorm:"-" json:"owner_name,omitempty"`
	OwnerRole        string   `gorm:"-" json:"owner_role,omitempty"`
	OwnerBalance     *float64 `gorm:"-" json:"owner_balance,omitempty"`
	OwnerPartnerName *string  `gorm:"-" json:"owner_partner_name,omitempty"`
}

func (MFSAccount) TableName() string { return "mfs_accounts" }

// NormalizeMFSNumber strips whitespace/dashes and normalizes +880/880 prefixes
// so equivalent phone formats map to one canonical number.
func NormalizeMFSNumber(raw string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(raw) {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	digits := b.String()
	if strings.HasPrefix(digits, "880") && len(digits) == 13 {
		digits = "0" + digits[3:]
	}
	return digits
}

var (
	reBDMobile11 = regexp.MustCompile(`^01[3-9]\d{8}$`)
	reRocketNum  = regexp.MustCompile(`^01[3-9]\d{8,9}$`)
)

// IsValidMFSNumber checks Bangladeshi mobile wallet format (11 digits for bKash/Nagad, 11-12 for Rocket).
func IsValidMFSNumber(provider, normalized string) bool {
	if provider == "rocket" {
		return reRocketNum.MatchString(normalized)
	}
	return reBDMobile11.MatchString(normalized)
}

// NormalizeBDPhone normalizes a Bangladeshi mobile number (+880/880/spaces/dashes)
// and validates that it matches 01[3-9]XXXXXXXX (11 digits).
func NormalizeBDPhone(raw string) (string, bool) {
	norm := NormalizeMFSNumber(raw)
	if !reBDMobile11.MatchString(norm) {
		return "", false
	}
	return norm, true
}

// CreateMFSAccount registers a new cash point for an agent or partner.
func CreateMFSAccount(ctx context.Context, db *gorm.DB, userID int64, provider, accountType, number, label string, autoApprove bool, minAmount, maxAmount, dailyLimit *float64) (*MFSAccount, error) {
	provider = strings.ToLower(strings.TrimSpace(provider))
	accountType = strings.ToLower(strings.TrimSpace(accountType))
	if accountType == "" {
		accountType = MFSTypePersonal
	}
	number = NormalizeMFSNumber(number)
	if !IsValidMFSProvider(provider) || !IsValidMFSType(accountType) || !IsValidMFSNumber(provider, number) {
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
	if err := db.WithContext(ctx).
		Model(&MFSAccount{}).
		Where("LOWER(provider) = LOWER(?) AND LOWER(account_type) = LOWER(?) AND (number = ? OR regexp_replace(regexp_replace(number, '[^0-9]', '', 'g'), '^880', '0') = ?)", provider, accountType, number, number).
		Count(&existing).Error; err != nil {
		return nil, err
	}
	if existing > 0 {
		return nil, ErrDuplicateMFS
	}

	status := MFSStatusPending
	isActive := false
	if autoApprove {
		status = MFSStatusApproved
		isActive = true
	}

	minVal, maxVal, dailyVal := 10.0, 25000.0, 200000.0
	var prov MFSProviderSetting
	if err := db.WithContext(ctx).Where("code = ?", provider).First(&prov).Error; err == nil {
		minVal, maxVal, dailyVal = prov.ChannelDefaultLimits(accountType)
	}
	if minAmount != nil && *minAmount >= 0 {
		minVal = *minAmount
	}
	if maxAmount != nil && *maxAmount > 0 {
		maxVal = *maxAmount
	}
	if dailyLimit != nil && *dailyLimit > 0 {
		dailyVal = *dailyLimit
	}

	acc := MFSAccount{
		UserID:      userID,
		Provider:    provider,
		AccountType: accountType,
		Number:      number,
		Label:       label,
		Status:      status,
		IsActive:    isActive,
		MinAmount:   minVal,
		MaxAmount:   maxVal,
		DailyLimit:  dailyVal,
	}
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
		Status           string    `gorm:"column:status"`
		IsActive         bool      `gorm:"column:is_active"`
		MinAmount        float64   `gorm:"column:min_amount"`
		MaxAmount        float64   `gorm:"column:max_amount"`
		DailyLimit       float64   `gorm:"column:daily_limit"`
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
			m.id, m.user_id, m.provider, m.account_type, m.number, m.label, m.status, m.is_active,
			m.min_amount::float8 AS min_amount, m.max_amount::float8 AS max_amount, m.daily_limit::float8 AS daily_limit,
			m.created_at,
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
			Status:           r.Status,
			IsActive:         r.IsActive,
			MinAmount:        r.MinAmount,
			MaxAmount:        r.MaxAmount,
			DailyLimit:       r.DailyLimit,
			CreatedAt:        r.CreatedAt,
			OwnerName:        r.OwnerName,
			OwnerRole:        r.OwnerRole,
			OwnerBalance:     &bal,
			OwnerPartnerName: r.OwnerPartnerName,
		})
	}
	return out, nil
}

// SetMFSStatus updates a cash point's active flag and optional approval status.
func SetMFSStatus(ctx context.Context, db *gorm.DB, id int64, active bool, status string) (*MFSAccount, error) {
	updates := map[string]any{"is_active": active}
	if status != "" {
		updates["status"] = status
	}
	res := db.WithContext(ctx).Model(&MFSAccount{}).Where("id = ?", id).Updates(updates)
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

// UpdateMFSLimits updates min/max/daily transaction limits for an MFS account.
func UpdateMFSLimits(ctx context.Context, db *gorm.DB, id int64, minAmount, maxAmount, dailyLimit float64) (*MFSAccount, error) {
	if minAmount < 0 || maxAmount <= 0 || dailyLimit <= 0 {
		return nil, ErrInvalidMFS
	}
	res := db.WithContext(ctx).Model(&MFSAccount{}).Where("id = ?", id).Updates(map[string]any{
		"min_amount":  minAmount,
		"max_amount":  maxAmount,
		"daily_limit": dailyLimit,
	})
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
	norm := NormalizeMFSNumber(number)
	var acc MFSAccount
	err := db.WithContext(ctx).
		Where("number = ? OR regexp_replace(regexp_replace(number, '[^0-9]', '', 'g'), '^880', '0') = ?", strings.TrimSpace(number), norm).
		First(&acc).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil, ErrMFSNotFound
	}
	if err != nil {
		return nil, nil, err
	}
	if !acc.IsActive || (acc.Status != "" && acc.Status != MFSStatusApproved) {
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
