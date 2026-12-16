package models

import (
	"context"
	"time"

	"gorm.io/gorm"
)

// SandboxPaymentSession stores isolated sandbox/test payment sessions in its own
// table so test data and custom references never conflict with live payment_sessions.
type SandboxPaymentSession struct {
	ID            int64      `gorm:"primaryKey" json:"id"`
	Token         string     `gorm:"size:48;uniqueIndex;not null" json:"token"`
	MerchantID    int64      `gorm:"column:merchant_id;index;not null" json:"merchant_id"`
	MerchantName  string     `gorm:"column:merchant_name;size:120;not null;default:''" json:"merchant_name"`
	TransactionID int64      `gorm:"column:transaction_id;not null;default:0" json:"transaction_id"`
	Kind          string     `gorm:"size:24;not null;default:'deposit'" json:"kind"`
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
	ClientCountry string     `gorm:"column:client_country;size:64;not null;default:''" json:"client_country"`
	UserAgent     string     `gorm:"column:user_agent;size:255;not null;default:''" json:"user_agent"`
	ExpiresAt     *time.Time `gorm:"column:expires_at;index" json:"expires_at,omitempty"`
	TestMode      bool       `gorm:"column:test_mode;not null;default:true" json:"test_mode"`
	CreatedAt     time.Time  `gorm:"index" json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

func (SandboxPaymentSession) TableName() string { return "sandbox_payment_sessions" }

// ToPaymentSession converts a SandboxPaymentSession into the shared PaymentSession view struct.
func (s SandboxPaymentSession) ToPaymentSession() PaymentSession {
	return PaymentSession{
		ID:            s.ID,
		Token:         s.Token,
		MerchantID:    s.MerchantID,
		MerchantName:  s.MerchantName,
		TransactionID: s.TransactionID,
		Reference:     s.Reference,
		Amount:        s.Amount,
		Method:        s.Method,
		MFSType:       s.MFSType,
		MethodLocked:  s.MethodLocked,
		MFSNumber:     s.MFSNumber,
		FromNumber:    s.FromNumber,
		MFSAccountID:  s.MFSAccountID,
		Note:          s.Note,
		RedirectURL:   s.RedirectURL,
		SuccessURL:    s.SuccessURL,
		TrxID:         s.TrxID,
		Status:        s.Status,
		ClientIP:      s.ClientIP,
		ClientCountry: s.ClientCountry,
		UserAgent:     s.UserAgent,
		ExpiresAt:     s.ExpiresAt,
		TestMode:      true,
		CreatedAt:     s.CreatedAt,
		UpdatedAt:     s.UpdatedAt,
	}
}

// SandboxPaymentSessionFromSession builds a SandboxPaymentSession row from a PaymentSession.
func SandboxPaymentSessionFromSession(s PaymentSession) SandboxPaymentSession {
	return SandboxPaymentSession{
		ID:            s.ID,
		Token:         s.Token,
		MerchantID:    s.MerchantID,
		MerchantName:  s.MerchantName,
		TransactionID: s.TransactionID,
		Reference:     s.Reference,
		Amount:        s.Amount,
		Method:        s.Method,
		MFSType:       s.MFSType,
		MethodLocked:  s.MethodLocked,
		MFSNumber:     s.MFSNumber,
		FromNumber:    s.FromNumber,
		MFSAccountID:  s.MFSAccountID,
		Note:          s.Note,
		RedirectURL:   s.RedirectURL,
		SuccessURL:    s.SuccessURL,
		TrxID:         s.TrxID,
		Status:        s.Status,
		ClientIP:      s.ClientIP,
		ClientCountry: s.ClientCountry,
		UserAgent:     s.UserAgent,
		ExpiresAt:     s.ExpiresAt,
		TestMode:      true,
		CreatedAt:     s.CreatedAt,
		UpdatedAt:     s.UpdatedAt,
	}
}

// PurgeExpiredSandboxSessions removes sandbox payment sessions older than SandboxRetention (2 hours).
func PurgeExpiredSandboxSessions(ctx context.Context, db *gorm.DB) (int64, error) {
	cutoff := time.Now().Add(-SandboxRetention)
	res := db.WithContext(ctx).
		Where("created_at < ?", cutoff).
		Delete(&SandboxPaymentSession{})
	return res.RowsAffected, res.Error
}

// StartSandboxCleanup periodically deletes sandbox payment sessions older than 2 hours.
func StartSandboxCleanup(db *gorm.DB) {
	if db == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		_, _ = PurgeExpiredSandboxSessions(ctx, db)
		cancel()

		ticker := time.NewTicker(10 * time.Minute)
		defer ticker.Stop()
		for range ticker.C {
			tctx, tcancel := context.WithTimeout(context.Background(), 15*time.Second)
			_, _ = PurgeExpiredSandboxSessions(tctx, db)
			tcancel()
		}
	}()
}
