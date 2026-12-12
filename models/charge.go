package models

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// RoleCharge stores the default deposit/withdrawal charge and commission percentages for a role.
type RoleCharge struct {
	RoleName              string    `gorm:"primaryKey;size:32;column:role_name" json:"role_name"`
	DepositChargePct      float64   `gorm:"column:deposit_charge_pct;type:numeric(6,2);not null;default:0" json:"deposit_charge_pct"`
	WithdrawChargePct     float64   `gorm:"column:withdraw_charge_pct;type:numeric(6,2);not null;default:0" json:"withdraw_charge_pct"`
	DepositCommissionPct  float64   `gorm:"column:deposit_commission_pct;type:numeric(6,2);not null;default:0" json:"deposit_commission_pct"`
	WithdrawCommissionPct float64   `gorm:"column:withdraw_commission_pct;type:numeric(6,2);not null;default:0" json:"withdraw_commission_pct"`
	UpdatedAt             time.Time `json:"updated_at"`
}

func (RoleCharge) TableName() string { return "role_charges" }

type ChargeRates struct {
	DepositChargePct      float64 `json:"deposit_charge_pct"`
	WithdrawChargePct     float64 `json:"withdraw_charge_pct"`
	DepositCommissionPct  float64 `json:"deposit_commission_pct"`
	WithdrawCommissionPct float64 `json:"withdraw_commission_pct"`
}

// GetRoleCharge returns the default charge/commission rates for a role (0s if not configured).
func GetRoleCharge(ctx context.Context, db *gorm.DB, roleName string) (RoleCharge, error) {
	var rc RoleCharge
	err := db.WithContext(ctx).Where("role_name = ?", roleName).First(&rc).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return RoleCharge{RoleName: roleName}, nil
	}
	return rc, err
}

// ListRoleCharges returns all configured role default charges.
func ListRoleCharges(ctx context.Context, db *gorm.DB) ([]RoleCharge, error) {
	rows := []RoleCharge{}
	if err := db.WithContext(ctx).Order("role_name ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

// UpsertRoleCharge saves default charge and commission rates for a role.
func UpsertRoleCharge(ctx context.Context, db *gorm.DB, roleName string, rates ChargeRates) (*RoleCharge, error) {
	rc := RoleCharge{
		RoleName:              roleName,
		DepositChargePct:      clampPct(rates.DepositChargePct),
		WithdrawChargePct:     clampPct(rates.WithdrawChargePct),
		DepositCommissionPct:  clampPct(rates.DepositCommissionPct),
		WithdrawCommissionPct: clampPct(rates.WithdrawCommissionPct),
		UpdatedAt:             time.Now(),
	}
	if err := db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "role_name"}},
		DoUpdates: clause.AssignmentColumns([]string{"deposit_charge_pct", "withdraw_charge_pct", "deposit_commission_pct", "withdraw_commission_pct", "updated_at"}),
	}).Create(&rc).Error; err != nil {
		return nil, err
	}
	return &rc, nil
}

// UpdateUserCharges updates per-user charge and commission percentages.
func UpdateUserCharges(ctx context.Context, db *gorm.DB, userID int64, rates ChargeRates) (*User, error) {
	res := db.WithContext(ctx).Model(&User{}).Where("id = ?", userID).Updates(map[string]any{
		"deposit_charge_pct":      clampPct(rates.DepositChargePct),
		"withdraw_charge_pct":     clampPct(rates.WithdrawChargePct),
		"deposit_commission_pct":  clampPct(rates.DepositCommissionPct),
		"withdraw_commission_pct": clampPct(rates.WithdrawCommissionPct),
	})
	if res.Error != nil {
		return nil, res.Error
	}
	if res.RowsAffected == 0 {
		return nil, nil
	}
	return FindUserByID(ctx, db, userID)
}

type ProviderProfitRow struct {
	Provider    string  `gorm:"column:provider" json:"provider"`
	MFSType     string  `gorm:"column:mfs_type" json:"mfs_type"`
	Count       int64   `gorm:"column:count" json:"count"`
	Volume      float64 `gorm:"column:volume" json:"volume"`
	Charges     float64 `gorm:"column:charges" json:"charges"`
	Commissions float64 `gorm:"column:commissions" json:"commissions"`
	Profit      float64 `gorm:"column:profit" json:"profit"`
}

type ProfitSummary struct {
	TotalVolume      float64             `json:"total_volume"`
	TotalCharges     float64             `json:"total_charges"`
	TotalCommissions float64             `json:"total_commissions"`
	NetAdminProfit   float64             `json:"net_admin_profit"`
	TransactionCount int64               `json:"transaction_count"`
	Breakdown        []ProviderProfitRow `json:"breakdown"`
	Recent           []TransactionView   `json:"recent"`
}

// GetProfitSummary aggregates charges, commissions, and net admin profit across completed primary transactions.
func GetProfitSummary(ctx context.Context, db *gorm.DB) (*ProfitSummary, error) {
	var totals struct {
		Count       int64   `gorm:"column:count"`
		Volume      float64 `gorm:"column:volume"`
		Charges     float64 `gorm:"column:charges"`
		Commissions float64 `gorm:"column:commissions"`
		Profit      float64 `gorm:"column:profit"`
	}
	if err := db.WithContext(ctx).
		Table("balance_transactions").
		Where("status = ? AND mirror_of IS NULL AND kind IN ?", StatusCompleted, []string{TxnDeposit, TxnWithdrawal}).
		Select(`
			COUNT(*) AS count,
			COALESCE(SUM(amount), 0)::float8 AS volume,
			COALESCE(SUM(charge_amount), 0)::float8 AS charges,
			COALESCE(SUM(commission_amount), 0)::float8 AS commissions,
			COALESCE(SUM(admin_profit), 0)::float8 AS profit
		`).
		Scan(&totals).Error; err != nil {
		return nil, err
	}

	breakdown := []ProviderProfitRow{}
	if err := db.WithContext(ctx).
		Table("balance_transactions").
		Where("status = ? AND mirror_of IS NULL AND kind IN ?", StatusCompleted, []string{TxnDeposit, TxnWithdrawal}).
		Select(`
			COALESCE(NULLIF(mfs_provider, ''), method) AS provider,
			COALESCE(NULLIF(mfs_type, ''), 'standard') AS mfs_type,
			COUNT(*) AS count,
			COALESCE(SUM(amount), 0)::float8 AS volume,
			COALESCE(SUM(charge_amount), 0)::float8 AS charges,
			COALESCE(SUM(commission_amount), 0)::float8 AS commissions,
			COALESCE(SUM(admin_profit), 0)::float8 AS profit
		`).
		Group("provider, mfs_type").
		Order("profit DESC, volume DESC").
		Scan(&breakdown).Error; err != nil {
		return nil, err
	}

	recent := []TransactionView{}
	if err := viewQuery(ctx, db).
		Where("t.status = ? AND t.mirror_of IS NULL AND (t.charge_amount > 0 OR t.commission_amount > 0 OR t.admin_profit <> 0)", StatusCompleted).
		Order("t.id DESC").
		Limit(30).
		Scan(&recent).Error; err != nil {
		return nil, err
	}

	return &ProfitSummary{
		TotalVolume:      round2(totals.Volume),
		TotalCharges:     round2(totals.Charges),
		TotalCommissions: round2(totals.Commissions),
		NetAdminProfit:   round2(totals.Profit),
		TransactionCount: totals.Count,
		Breakdown:        breakdown,
		Recent:           recent,
	}, nil
}

func clampPct(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return round2(v)
}

// RoleMFSCharge stores default charge & commission rates for a (role, provider, mfs_type) tuple.
type RoleMFSCharge struct {
	RoleName              string    `gorm:"primaryKey;size:32;column:role_name" json:"role_name"`
	Provider              string    `gorm:"primaryKey;size:16;column:provider" json:"provider"`
	MFSType               string    `gorm:"primaryKey;size:16;column:mfs_type" json:"mfs_type"`
	DepositChargePct      float64   `gorm:"column:deposit_charge_pct;type:numeric(6,2);not null;default:0" json:"deposit_charge_pct"`
	WithdrawChargePct     float64   `gorm:"column:withdraw_charge_pct;type:numeric(6,2);not null;default:0" json:"withdraw_charge_pct"`
	DepositCommissionPct  float64   `gorm:"column:deposit_commission_pct;type:numeric(6,2);not null;default:0" json:"deposit_commission_pct"`
	WithdrawCommissionPct float64   `gorm:"column:withdraw_commission_pct;type:numeric(6,2);not null;default:0" json:"withdraw_commission_pct"`
	UpdatedAt             time.Time `json:"updated_at"`
}

func (RoleMFSCharge) TableName() string { return "role_mfs_charges" }

// UserMFSCharge stores per-user charge & commission overrides for a (user_id, provider, mfs_type) tuple.
type UserMFSCharge struct {
	UserID                int64     `gorm:"primaryKey;column:user_id" json:"user_id"`
	Provider              string    `gorm:"primaryKey;size:16;column:provider" json:"provider"`
	MFSType               string    `gorm:"primaryKey;size:16;column:mfs_type" json:"mfs_type"`
	DepositChargePct      float64   `gorm:"column:deposit_charge_pct;type:numeric(6,2);not null;default:0" json:"deposit_charge_pct"`
	WithdrawChargePct     float64   `gorm:"column:withdraw_charge_pct;type:numeric(6,2);not null;default:0" json:"withdraw_charge_pct"`
	DepositCommissionPct  float64   `gorm:"column:deposit_commission_pct;type:numeric(6,2);not null;default:0" json:"deposit_commission_pct"`
	WithdrawCommissionPct float64   `gorm:"column:withdraw_commission_pct;type:numeric(6,2);not null;default:0" json:"withdraw_commission_pct"`
	UpdatedAt             time.Time `json:"updated_at"`
}

func (UserMFSCharge) TableName() string { return "user_mfs_charges" }

func ListRoleMFSCharges(ctx context.Context, db *gorm.DB, roleFilter string) ([]RoleMFSCharge, error) {
	rows := []RoleMFSCharge{}
	q := db.WithContext(ctx).Order("role_name ASC, provider ASC, mfs_type ASC")
	if strings.TrimSpace(roleFilter) != "" {
		q = q.Where("role_name = ?", strings.TrimSpace(roleFilter))
	}
	if err := q.Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

func UpsertRoleMFSCharge(ctx context.Context, db *gorm.DB, roleName, provider, mfsType string, rates ChargeRates) (*RoleMFSCharge, error) {
	provider = strings.ToLower(strings.TrimSpace(provider))
	mfsType = strings.ToLower(strings.TrimSpace(mfsType))
	if !IsValidMFSProvider(provider) || !IsValidMFSType(mfsType) {
		return nil, ErrInvalidMFS
	}
	row := RoleMFSCharge{
		RoleName:              roleName,
		Provider:              provider,
		MFSType:               mfsType,
		DepositChargePct:      clampPct(rates.DepositChargePct),
		WithdrawChargePct:     clampPct(rates.WithdrawChargePct),
		DepositCommissionPct:  clampPct(rates.DepositCommissionPct),
		WithdrawCommissionPct: clampPct(rates.WithdrawCommissionPct),
		UpdatedAt:             time.Now(),
	}
	if err := db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "role_name"}, {Name: "provider"}, {Name: "mfs_type"}},
		DoUpdates: clause.AssignmentColumns([]string{"deposit_charge_pct", "withdraw_charge_pct", "deposit_commission_pct", "withdraw_commission_pct", "updated_at"}),
	}).Create(&row).Error; err != nil {
		return nil, err
	}
	return &row, nil
}

func DeleteRoleMFSCharge(ctx context.Context, db *gorm.DB, roleName, provider, mfsType string) error {
	return db.WithContext(ctx).
		Where("role_name = ? AND provider = ? AND mfs_type = ?", roleName, strings.ToLower(provider), strings.ToLower(mfsType)).
		Delete(&RoleMFSCharge{}).Error
}

func ListUserMFSCharges(ctx context.Context, db *gorm.DB, userID int64) ([]UserMFSCharge, error) {
	rows := []UserMFSCharge{}
	if err := db.WithContext(ctx).Where("user_id = ?", userID).Order("provider ASC, mfs_type ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

func UpsertUserMFSCharge(ctx context.Context, db *gorm.DB, userID int64, provider, mfsType string, rates ChargeRates) (*UserMFSCharge, error) {
	provider = strings.ToLower(strings.TrimSpace(provider))
	mfsType = strings.ToLower(strings.TrimSpace(mfsType))
	if !IsValidMFSProvider(provider) || !IsValidMFSType(mfsType) {
		return nil, ErrInvalidMFS
	}
	row := UserMFSCharge{
		UserID:                userID,
		Provider:              provider,
		MFSType:               mfsType,
		DepositChargePct:      clampPct(rates.DepositChargePct),
		WithdrawChargePct:     clampPct(rates.WithdrawChargePct),
		DepositCommissionPct:  clampPct(rates.DepositCommissionPct),
		WithdrawCommissionPct: clampPct(rates.WithdrawCommissionPct),
		UpdatedAt:             time.Now(),
	}
	if err := db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "user_id"}, {Name: "provider"}, {Name: "mfs_type"}},
		DoUpdates: clause.AssignmentColumns([]string{"deposit_charge_pct", "withdraw_charge_pct", "deposit_commission_pct", "withdraw_commission_pct", "updated_at"}),
	}).Create(&row).Error; err != nil {
		return nil, err
	}
	return &row, nil
}

func DeleteUserMFSCharge(ctx context.Context, db *gorm.DB, userID int64, provider, mfsType string) error {
	return db.WithContext(ctx).
		Where("user_id = ? AND provider = ? AND mfs_type = ?", userID, strings.ToLower(provider), strings.ToLower(mfsType)).
		Delete(&UserMFSCharge{}).Error
}

// PartnerAgentRoleKey returns the role_name key used in role_mfs_charges
// for a partner's default agent rate matrix.
func PartnerAgentRoleKey(partnerID int64) string {
	return fmt.Sprintf("partner:%d:agent", partnerID)
}

// ResolveEffectiveRates resolves charge/commission rates for a user + (provider, mfs_type):
// 1. User-specific (provider, mfs_type) override
// 2. Partner-level agent default (when user is an agent under a partner)
// 3. Role-level (provider, mfs_type) default
// 4. Global "default" (provider, mfs_type) fallback
// 5. User's flat default rates
func ResolveEffectiveRates(ctx context.Context, db *gorm.DB, u User, provider, mfsType string) (ChargeRates, error) {
	provider = strings.ToLower(strings.TrimSpace(provider))
	mfsType = strings.ToLower(strings.TrimSpace(mfsType))
	if provider != "" && mfsType != "" {
		var umc UserMFSCharge
		err := db.WithContext(ctx).
			Where("user_id = ? AND provider = ? AND mfs_type = ?", u.ID, provider, mfsType).
			First(&umc).Error
		if err == nil {
			return ChargeRates{
				DepositChargePct:      umc.DepositChargePct,
				WithdrawChargePct:     umc.WithdrawChargePct,
				DepositCommissionPct:  umc.DepositCommissionPct,
				WithdrawCommissionPct: umc.WithdrawCommissionPct,
			}, nil
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return ChargeRates{}, err
		}

		// Partner-level agent default (partner:<id>:agent)
		if u.Role == RoleAgent && u.PartnerID != nil {
			var pmc RoleMFSCharge
			err = db.WithContext(ctx).
				Where("role_name = ? AND provider = ? AND mfs_type = ?", PartnerAgentRoleKey(*u.PartnerID), provider, mfsType).
				First(&pmc).Error
			if err == nil {
				return ChargeRates{
					DepositChargePct:      pmc.DepositChargePct,
					WithdrawChargePct:     pmc.WithdrawChargePct,
					DepositCommissionPct:  pmc.DepositCommissionPct,
					WithdrawCommissionPct: pmc.WithdrawCommissionPct,
				}, nil
			}
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				return ChargeRates{}, err
			}
		}

		var rmc RoleMFSCharge
		err = db.WithContext(ctx).
			Where("role_name = ? AND provider = ? AND mfs_type = ?", u.Role, provider, mfsType).
			First(&rmc).Error
		if err == nil {
			return ChargeRates{
				DepositChargePct:      rmc.DepositChargePct,
				WithdrawChargePct:     rmc.WithdrawChargePct,
				DepositCommissionPct:  rmc.DepositCommissionPct,
				WithdrawCommissionPct: rmc.WithdrawCommissionPct,
			}, nil
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return ChargeRates{}, err
		}

		// Global MFS + Type default fallback ("default" role_name)
		var gmc RoleMFSCharge
		err = db.WithContext(ctx).
			Where("role_name = ? AND provider = ? AND mfs_type = ?", "default", provider, mfsType).
			First(&gmc).Error
		if err == nil {
			return ChargeRates{
				DepositChargePct:      gmc.DepositChargePct,
				WithdrawChargePct:     gmc.WithdrawChargePct,
				DepositCommissionPct:  gmc.DepositCommissionPct,
				WithdrawCommissionPct: gmc.WithdrawCommissionPct,
			}, nil
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return ChargeRates{}, err
		}
	}
	return ChargeRates{
		DepositChargePct:      u.DepositChargePct,
		WithdrawChargePct:     u.WithdrawChargePct,
		DepositCommissionPct:  u.DepositCommissionPct,
		WithdrawCommissionPct: u.WithdrawCommissionPct,
	}, nil
}
