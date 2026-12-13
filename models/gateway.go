package models

import (
	"encoding/json"
	"strings"
	"time"

	"gorm.io/gorm"
)

// Aggregator stores upstream gateway aggregator connection settings.
type Aggregator struct {
	ID            int64     `gorm:"primaryKey" json:"id"`
	Name          string    `gorm:"size:80;not null" json:"name"`
	Code          string    `gorm:"size:48;not null" json:"code"`
	BaseURL       string    `gorm:"column:base_url;type:text;not null" json:"base_url"`
	APIKey        string    `gorm:"column:api_key;type:text;not null;default:''" json:"api_key"`
	APISecret     string    `gorm:"column:api_secret;type:text;not null;default:''" json:"api_secret"`
	WebhookSecret string    `gorm:"column:webhook_secret;type:text;not null;default:''" json:"webhook_secret"`
	ChannelsJSON  string    `gorm:"column:channels_json;type:text;not null;default:'[\"bkash\",\"nagad\",\"rocket\"]'" json:"-"`
	Channels      []string  `gorm:"-" json:"channels"`
	Priority      string    `gorm:"size:16;not null;default:'backup'" json:"priority"`
	Active        bool      `gorm:"not null;default:true" json:"active"`
	UpdatedAt     time.Time `json:"updated_at"`
}

func (Aggregator) TableName() string { return "gateway_aggregators" }

func (a *Aggregator) AfterFind(tx *gorm.DB) error {
	if a.ChannelsJSON != "" {
		_ = json.Unmarshal([]byte(a.ChannelsJSON), &a.Channels)
	}
	if len(a.Channels) == 0 {
		a.Channels = []string{"bkash", "nagad", "rocket"}
	}
	return nil
}

func NormalizeCode(raw string) string {
	return strings.ToLower(strings.TrimSpace(raw))
}
