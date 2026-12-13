package models

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
)

// PlatformSetting stores JSON configuration blobs keyed by setting name.
type PlatformSetting struct {
	Key       string    `gorm:"primaryKey;size:64" json:"key"`
	Value     string    `gorm:"type:text;not null" json:"value"`
	UpdatedAt time.Time `json:"updated_at"`
}

func (PlatformSetting) TableName() string { return "platform_settings" }

func GetPlatformSetting(ctx context.Context, db *gorm.DB, key string, defaultVal string) (string, error) {
	var row PlatformSetting
	err := db.WithContext(ctx).Where("key = ?", key).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return defaultVal, nil
	}
	if err != nil {
		return "", err
	}
	return row.Value, nil
}

func SetPlatformSetting(ctx context.Context, db *gorm.DB, key, value string) error {
	row := PlatformSetting{
		Key:       key,
		Value:     value,
		UpdatedAt: time.Now(),
	}
	return db.WithContext(ctx).Save(&row).Error
}

// BlockedIP records IPs blocked automatically on rate-limit errors or manually by an admin.
type BlockedIP struct {
	ID        int64      `gorm:"primaryKey" json:"id"`
	IP        string     `gorm:"size:64;uniqueIndex;not null" json:"ip"`
	UserID    *int64     `gorm:"column:user_id" json:"user_id,omitempty"`
	UserName  string     `gorm:"column:user_name;size:120;not null;default:''" json:"user_name"`
	UserEmail string     `gorm:"column:user_email;size:160;not null;default:''" json:"user_email"`
	UserRole  string     `gorm:"column:user_role;size:32;not null;default:''" json:"user_role"`
	Reason    string     `gorm:"size:255;not null;default:''" json:"reason"`
	Endpoint  string     `gorm:"size:128;not null;default:''" json:"endpoint"`
	Hits      int        `gorm:"not null;default:1" json:"hits"`
	BlockedAt time.Time  `gorm:"column:blocked_at;not null" json:"blocked_at"`
	ExpiresAt *time.Time `gorm:"column:expires_at" json:"expires_at,omitempty"`
}

func (BlockedIP) TableName() string { return "blocked_ips" }

// WhitelistedIP records IPs permanently exempted from rate limiting and IP blocking.
type WhitelistedIP struct {
	ID        int64     `gorm:"primaryKey" json:"id"`
	IP        string    `gorm:"size:64;uniqueIndex;not null" json:"ip"`
	Note      string    `gorm:"size:255;not null;default:''" json:"note"`
	CreatedBy string    `gorm:"column:created_by;size:120;not null;default:''" json:"created_by"`
	CreatedAt time.Time `gorm:"column:created_at;not null" json:"created_at"`
}

func (WhitelistedIP) TableName() string { return "whitelisted_ips" }
