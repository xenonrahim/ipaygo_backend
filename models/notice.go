package models

import (
	"strings"
	"time"
)

// Notice represents an admin broadcast announcement targeted to all users or a specific role.
type Notice struct {
	ID        int64     `gorm:"primaryKey" json:"id"`
	Title     string    `gorm:"size:160;not null" json:"title"`
	Message   string    `gorm:"type:text;not null" json:"message"`
	Tone      string    `gorm:"size:24;not null;default:'info'" json:"tone"`
	Audience  string    `gorm:"size:24;not null;default:'all'" json:"audience"`
	IsActive  bool      `gorm:"column:is_active;not null;default:true" json:"is_active"`
	CreatedBy int64     `gorm:"column:created_by;not null;default:0" json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func (Notice) TableName() string { return "notices" }

func IsValidNoticeAudience(a string) bool {
	switch strings.ToLower(strings.TrimSpace(a)) {
	case "all", "merchant", "partner", "agent":
		return true
	default:
		return false
	}
}

func IsValidNoticeTone(t string) bool {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "info", "warning", "success", "danger":
		return true
	default:
		return false
	}
}
