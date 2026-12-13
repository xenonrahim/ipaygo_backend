package models

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
)

// PaymentSession tracks a hosted checkout link initiated by a merchant.
type PaymentSession struct {
	ID            int64     `gorm:"primaryKey" json:"id"`
	Token         string    `gorm:"size:48;uniqueIndex;not null" json:"token"`
	MerchantID    int64     `gorm:"column:merchant_id;index;not null" json:"merchant_id"`
	MerchantName  string    `gorm:"column:merchant_name;size:120;not null;default:''" json:"merchant_name"`
	TransactionID int64     `gorm:"column:transaction_id;index;not null;default:0" json:"transaction_id"`
	Reference     string    `gorm:"size:48;not null;default:''" json:"reference"`
	Amount        float64   `gorm:"not null" json:"amount"`
	Method        string    `gorm:"size:24;not null" json:"method"`
	MFSType       string    `gorm:"column:mfs_type;size:16;not null;default:'p2p'" json:"mfs_type"`
	MFSNumber     string    `gorm:"column:mfs_number;size:32;not null;default:''" json:"mfs_number"`
	MFSAccountID  *int64    `gorm:"column:mfs_account_id" json:"mfs_account_id,omitempty"`
	Note          string    `gorm:"type:text;not null;default:''" json:"note"`
	RedirectURL   string    `gorm:"column:redirect_url;type:text;not null;default:''" json:"redirect_url"`
	TrxID         string    `gorm:"column:trx_id;size:64;not null;default:''" json:"trx_id"`
	Status        string    `gorm:"size:24;not null;default:'initiated'" json:"status"`
	ClientIP      string    `gorm:"column:client_ip;size:64;not null;default:''" json:"client_ip"`
	TestMode      bool      `gorm:"column:test_mode;not null;default:true" json:"test_mode"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

func (PaymentSession) TableName() string { return "payment_sessions" }

func NewPaymentToken() string {
	return "pay_" + randHex(10)
}

func FindActiveMFSForChannel(ctx context.Context, db *gorm.DB, provider, mfsType string) (*MFSAccount, error) {
	var acc MFSAccount
	q := db.WithContext(ctx).
		Where("provider = ? AND is_active = ? AND (status = ? OR status = '')", provider, true, MFSStatusApproved)
	if mfsType != "" {
		var typed MFSAccount
		if err := q.Where("account_type = ?", mfsType).Order("id ASC").First(&typed).Error; err == nil {
			return &typed, nil
		}
	}
	err := db.WithContext(ctx).
		Where("provider = ? AND is_active = ? AND (status = ? OR status = '')", provider, true, MFSStatusApproved).
		Order("id ASC").
		First(&acc).Error
	if err == nil {
		return &acc, nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}
	// Fallback to any active approved MFS account in test mode
	err = db.WithContext(ctx).
		Where("is_active = ? AND (status = ? OR status = '')", true, MFSStatusApproved).
		Order("id ASC").
		First(&acc).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	return &acc, err
}
