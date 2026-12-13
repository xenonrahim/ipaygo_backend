package controllers

import (
	"net/http"
	"strconv"

	"backend/middleware"
	"backend/models"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type UserNotificationController struct {
	DB *gorm.DB
}

func (nc *UserNotificationController) List(c *gin.Context) {
	u := middleware.CurrentUser(c)
	if u == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	var items []models.UserNotification
	if err := nc.DB.WithContext(c.Request.Context()).
		Where("user_id = ?", u.ID).
		Order("id DESC").
		Limit(30).
		Find(&items).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load notifications"})
		return
	}
	var unread int64
	_ = nc.DB.WithContext(c.Request.Context()).
		Model(&models.UserNotification{}).
		Where("user_id = ? AND is_read = ?", u.ID, false).
		Count(&unread).Error

	c.JSON(http.StatusOK, gin.H{
		"notifications": items,
		"unread_count":  unread,
	})
}

func (nc *UserNotificationController) MarkRead(c *gin.Context) {
	u := middleware.CurrentUser(c)
	if u == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid notification id"})
		return
	}
	_ = nc.DB.WithContext(c.Request.Context()).
		Model(&models.UserNotification{}).
		Where("id = ? AND user_id = ?", id, u.ID).
		Update("is_read", true).Error
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func (nc *UserNotificationController) MarkAllRead(c *gin.Context) {
	u := middleware.CurrentUser(c)
	if u == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	_ = nc.DB.WithContext(c.Request.Context()).
		Model(&models.UserNotification{}).
		Where("user_id = ? AND is_read = ?", u.ID, false).
		Update("is_read", true).Error
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func (nc *UserNotificationController) ClearAll(c *gin.Context) {
	u := middleware.CurrentUser(c)
	if u == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	_ = nc.DB.WithContext(c.Request.Context()).
		Where("user_id = ?", u.ID).
		Delete(&models.UserNotification{}).Error
	c.JSON(http.StatusOK, gin.H{"ok": true})
}
