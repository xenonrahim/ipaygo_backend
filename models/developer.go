package models

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
)

// DeveloperConfig stores per-user API keys, webhook endpoints, IP whitelist and delivery logs.
type DeveloperConfig struct {
	UserID          int64     `gorm:"primaryKey;column:user_id" json:"user_id"`
	Mode            string    `gorm:"size:16;not null;default:'live'" json:"mode"`
	KeysJSON        string    `gorm:"column:keys_json;type:text;not null;default:'[]'" json:"-"`
	WebhooksJSON    string    `gorm:"column:webhooks_json;type:text;not null;default:'[]'" json:"-"`
	IPWhitelistJSON string    `gorm:"column:ip_whitelist_json;type:text;not null;default:'[]'" json:"-"`
	LogsJSON        string    `gorm:"column:logs_json;type:text;not null;default:'[]'" json:"-"`
	UpdatedAt       time.Time `json:"updated_at"`
}

func (DeveloperConfig) TableName() string { return "developer_configs" }

func randHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func GetOrCreateDeveloperConfig(ctx context.Context, db *gorm.DB, userID int64) (*DeveloperConfig, error) {
	var row DeveloperConfig
	err := db.WithContext(ctx).Where("user_id = ?", userID).First(&row).Error
	if err == nil {
		return &row, nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}

	today := time.Now().Format("2006-01-02")
	seed := fmt.Sprintf("%04d", userID)
	keys := []map[string]any{
		{"id": "pk_live", "label": "Live Publishable Key", "keyType": "publishable", "mode": "live", "value": "pk_live_" + seed + randHex(8), "created": today},
		{"id": "sk_live", "label": "Live Secret Key", "keyType": "secret", "mode": "live", "value": "sk_live_" + seed + randHex(12), "created": today},
		{"id": "ak_live", "label": "Live Authorized Key", "keyType": "authorized", "mode": "live", "value": "auth_live_" + seed + randHex(12), "created": today},
		{"id": "pk_test", "label": "Sandbox Publishable Key", "keyType": "publishable", "mode": "sandbox", "value": "pk_test_" + seed + randHex(8), "created": today},
		{"id": "sk_test", "label": "Sandbox Secret Key", "keyType": "secret", "mode": "sandbox", "value": "sk_test_" + seed + randHex(12), "created": today},
		{"id": "ak_test", "label": "Sandbox Authorized Key", "keyType": "authorized", "mode": "sandbox", "value": "auth_test_" + seed + randHex(12), "created": today},
	}
	webhooks := []map[string]any{}
	kb, _ := json.Marshal(keys)
	wb, _ := json.Marshal(webhooks)

	row = DeveloperConfig{
		UserID:          userID,
		Mode:            "live",
		KeysJSON:        string(kb),
		WebhooksJSON:    string(wb),
		IPWhitelistJSON: "[]",
		LogsJSON:        "[]",
		UpdatedAt:       time.Now(),
	}
	if err := db.WithContext(ctx).Create(&row).Error; err != nil {
		return nil, err
	}
	return &row, nil
}

// IsSecretAPIKey reports whether a stored key is a secret (server-side) key.
// Older rows without a keyType are recognised by their sk_ prefix.
func IsSecretAPIKey(keyType, value string) bool {
	if keyType != "" {
		return keyType == "secret"
	}
	return strings.HasPrefix(value, "sk_")
}

// IsPublishableAPIKey reports whether a stored key is a public/publishable key.
// Older rows without a keyType are recognised by their pk_ prefix.
func IsPublishableAPIKey(keyType, value string) bool {
	if keyType != "" {
		return keyType == "publishable"
	}
	return strings.HasPrefix(value, "pk_")
}

// GetMerchantAuthorizedKey returns the merchant's authorized key for the given mode (or active mode).
func GetMerchantAuthorizedKey(ctx context.Context, db *gorm.DB, userID int64, mode string) string {
	row, err := GetOrCreateDeveloperConfig(ctx, db, userID)
	if err != nil {
		return ""
	}
	if mode == "" {
		mode = row.Mode
	}
	var keys []map[string]any
	if err := json.Unmarshal([]byte(row.KeysJSON), &keys); err != nil {
		return ""
	}
	for _, k := range keys {
		kt, _ := k["keyType"].(string)
		km, _ := k["mode"].(string)
		val, _ := k["value"].(string)
		if kt == "authorized" && km == mode && val != "" {
			return val
		}
	}
	// Backfill an authorized key if this merchant's config was created before authorized keys existed.
	seed := fmt.Sprintf("%04d", userID)
	prefix := "auth_live_"
	id := "ak_live"
	label := "Live Authorized Key"
	if mode == "sandbox" {
		prefix = "auth_test_"
		id = "ak_test"
		label = "Sandbox Authorized Key"
	}
	newVal := prefix + seed + randHex(12)
	keys = append(keys, map[string]any{
		"id":      id,
		"label":   label,
		"keyType": "authorized",
		"mode":    mode,
		"value":   newVal,
		"created": time.Now().Format("2006-01-02"),
	})
	if kb, err := json.Marshal(keys); err == nil {
		_ = db.WithContext(ctx).Model(&DeveloperConfig{}).Where("user_id = ?", userID).Update("keys_json", string(kb)).Error
	}
	return newVal
}
