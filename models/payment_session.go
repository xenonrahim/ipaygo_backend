package models

import (
	"context"
	"time"

	"gorm.io/gorm"
)

const (
	DefaultPaymentTimeout    = 10 * time.Minute
	MinPaymentTimeoutSeconds = 30
	MaxPaymentTimeoutSeconds = 3600
	SandboxRetention         = 2 * time.Hour
)

// PaymentSession tracks a hosted checkout link initiated by a merchant.
type PaymentSession struct {
	ID            int64      `gorm:"primaryKey" json:"id"`
	Token         string     `gorm:"size:48;uniqueIndex;not null" json:"token"`
	MerchantID    int64      `gorm:"column:merchant_id;index;not null" json:"merchant_id"`
	MerchantName  string     `gorm:"column:merchant_name;size:120;not null;default:''" json:"merchant_name"`
	TransactionID int64      `gorm:"column:transaction_id;index;not null;default:0" json:"transaction_id"`
	Reference     string     `gorm:"size:48;not null;default:''" json:"reference"`
	Amount        float64    `gorm:"not null" json:"amount"`
	Method        string     `gorm:"size:24;not null" json:"method"`
	MFSType       string     `gorm:"column:mfs_type;size:16;not null;default:'personal'" json:"mfs_type"`
	MethodLocked  bool       `gorm:"column:method_locked;not null;default:false" json:"method_locked"`
	MFSNumber     string     `gorm:"column:mfs_number;size:32;not null;default:''" json:"mfs_number"`
	FromNumber    string     `gorm:"column:from_number;size:32;not null;default:''" json:"from_number"`
	MFSAccountID  *int64     `gorm:"column:mfs_account_id" json:"mfs_account_id,omitempty"`
	Note          string     `gorm:"type:text;not null;default:''" json:"note"`
	RedirectURL   string     `gorm:"column:redirect_url;type:text;not null;default:''" json:"redirect_url"`
	SuccessURL    string     `gorm:"column:success_url;type:text;not null;default:''" json:"success_url"`
	TrxID         string     `gorm:"column:trx_id;size:64;not null;default:''" json:"trx_id"`
	Status        string     `gorm:"size:24;not null;default:'initiated'" json:"status"`
	ClientIP      string     `gorm:"column:client_ip;size:64;not null;default:''" json:"client_ip"`
	ExpiresAt     *time.Time `gorm:"column:expires_at;index" json:"expires_at,omitempty"`
	// default:false matters: GORM skips zero-value fields on Create and lets the
	// column default apply, so default:true silently stored every live
	// (TestMode=false) session as a sandbox session.
	TestMode  bool      `gorm:"column:test_mode;not null;default:false" json:"test_mode"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func (s PaymentSession) EffectiveExpiresAt() time.Time {
	if s.ExpiresAt != nil && !s.ExpiresAt.IsZero() {
		return *s.ExpiresAt
	}
	if !s.CreatedAt.IsZero() {
		return s.CreatedAt.Add(DefaultPaymentTimeout)
	}
	return time.Time{}
}

func (PaymentSession) TableName() string { return "payment_sessions" }

func NewPaymentToken() string {
	return "pay_" + randHex(10)
}

func FindActiveMFSListForChannel(ctx context.Context, db *gorm.DB, provider, mfsType string) ([]MFSAccount, error) {
	var rows []MFSAccount
	base := db.WithContext(ctx).
		Where("provider = ? AND is_active = ? AND (status = ? OR status = '')", provider, true, MFSStatusApproved).
		Order("id ASC")

	if mfsType != "" {
		if err := base.Where("account_type = ?", mfsType).Find(&rows).Error; err != nil {
			return nil, err
		}
		if len(rows) > 0 {
			return rows, nil
		}
	}

	if err := db.WithContext(ctx).
		Where("provider = ? AND is_active = ? AND (status = ? OR status = '')", provider, true, MFSStatusApproved).
		Order("id ASC").
		Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

func FindActiveMFSForChannel(ctx context.Context, db *gorm.DB, provider, mfsType string) (*MFSAccount, error) {
	rows, err := FindActiveMFSListForChannel(ctx, db, provider, mfsType)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return &rows[0], nil
}
