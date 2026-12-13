package models

import (
	"context"
	"time"

	"gorm.io/gorm"
)

type UserNotification struct {
	ID        int64     `gorm:"primaryKey;autoIncrement" json:"id"`
	UserID    int64     `gorm:"column:user_id;not null;index" json:"user_id"`
	Title     string    `gorm:"column:title;type:varchar(200);not null" json:"title"`
	Body      string    `gorm:"column:body;type:text;not null;default:''" json:"body"`
	Tone      string    `gorm:"column:tone;type:varchar(20);not null;default:'info'" json:"tone"`
	Link      string    `gorm:"column:link;type:varchar(255);not null;default:'/transactions'" json:"link"`
	TxnID     *int64    `gorm:"column:txn_id;index" json:"txn_id,omitempty"`
	IsRead    bool      `gorm:"column:is_read;not null;default:false" json:"is_read"`
	CreatedAt time.Time `gorm:"column:created_at;autoCreateTime" json:"created_at"`
}

func (UserNotification) TableName() string { return "user_notifications" }

func NotifyUser(ctx context.Context, db *gorm.DB, userID int64, title, body, tone, link string, txnID *int64) {
	if db == nil || userID <= 0 {
		return
	}
	if tone == "" {
		tone = "info"
	}
	if link == "" {
		link = "/transactions"
	}
	_ = db.WithContext(ctx).Create(&UserNotification{
		UserID: userID,
		Title:  title,
		Body:   body,
		Tone:   tone,
		Link:   link,
		TxnID:  txnID,
	}).Error
}

func NotifyAdmins(ctx context.Context, db *gorm.DB, title, body, tone, link string, txnID *int64) {
	if db == nil {
		return
	}
	var adminIDs []int64
	if err := db.WithContext(ctx).
		Model(&User{}).
		Where("role = ? AND is_active = ?", "admin", true).
		Pluck("id", &adminIDs).Error; err != nil || len(adminIDs) == 0 {
		return
	}
	if tone == "" {
		tone = "info"
	}
	if link == "" {
		link = "/transactions"
	}
	rows := make([]UserNotification, 0, len(adminIDs))
	for _, id := range adminIDs {
		rows = append(rows, UserNotification{
			UserID: id,
			Title:  title,
			Body:   body,
			Tone:   tone,
			Link:   link,
			TxnID:  txnID,
		})
	}
	_ = db.WithContext(ctx).Create(&rows).Error
}
