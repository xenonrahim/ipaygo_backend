package controllers

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"backend/middleware"
	"backend/models"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type NoticeController struct {
	DB *gorm.DB
}

func (nc *NoticeController) ListNotices(c *gin.Context) {
	u := middleware.CurrentUser(c)
	perms := middleware.CurrentPermissions(c)
	isAdmin := false
	for _, p := range perms {
		if p == "roles:manage" || p == "balance:manage" {
			isAdmin = true
			break
		}
	}

	rows := []models.Notice{}
	q := nc.DB.WithContext(c.Request.Context()).Model(&models.Notice{}).Order("created_at DESC")
	if c.Query("all") == "true" && isAdmin {
		if err := q.Find(&rows).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load notices"})
			return
		}
		c.JSON(http.StatusOK, gin.H{"notices": rows})
		return
	}

	role := ""
	if u != nil {
		role = strings.ToLower(strings.TrimSpace(u.Role))
	}
	if err := q.Where("is_active = ? AND (audience = 'all' OR audience = ?)", true, role).Find(&rows).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load notices"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"notices": rows})
}

func (nc *NoticeController) CreateNotice(c *gin.Context) {
	var req struct {
		Title    string `json:"title" binding:"required"`
		Message  string `json:"message" binding:"required"`
		Tone     string `json:"tone"`
		Audience string `json:"audience"`
		IsActive *bool  `json:"is_active"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "title and message are required"})
		return
	}
	tone := strings.ToLower(strings.TrimSpace(req.Tone))
	if !models.IsValidNoticeTone(tone) {
		tone = "info"
	}
	audience := strings.ToLower(strings.TrimSpace(req.Audience))
	if !models.IsValidNoticeAudience(audience) {
		audience = "all"
	}
	active := true
	if req.IsActive != nil {
		active = *req.IsActive
	}
	var actorID int64
	if u := middleware.CurrentUser(c); u != nil {
		actorID = u.ID
	}
	now := time.Now()
	row := models.Notice{
		Title:     strings.TrimSpace(req.Title),
		Message:   strings.TrimSpace(req.Message),
		Tone:      tone,
		Audience:  audience,
		IsActive:  active,
		CreatedBy: actorID,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := nc.DB.WithContext(c.Request.Context()).Create(&row).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to create notice"})
		return
	}
	c.JSON(http.StatusCreated, gin.H{"notice": row})
}

func (nc *NoticeController) UpdateNotice(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid notice id"})
		return
	}
	var row models.Notice
	if err := nc.DB.WithContext(c.Request.Context()).First(&row, id).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "notice not found"})
		return
	}
	var req struct {
		Title    *string `json:"title"`
		Message  *string `json:"message"`
		Tone     *string `json:"tone"`
		Audience *string `json:"audience"`
		IsActive *bool   `json:"is_active"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid payload"})
		return
	}
	if req.Title != nil && strings.TrimSpace(*req.Title) != "" {
		row.Title = strings.TrimSpace(*req.Title)
	}
	if req.Message != nil && strings.TrimSpace(*req.Message) != "" {
		row.Message = strings.TrimSpace(*req.Message)
	}
	if req.Tone != nil && models.IsValidNoticeTone(*req.Tone) {
		row.Tone = strings.ToLower(strings.TrimSpace(*req.Tone))
	}
	if req.Audience != nil && models.IsValidNoticeAudience(*req.Audience) {
		row.Audience = strings.ToLower(strings.TrimSpace(*req.Audience))
	}
	if req.IsActive != nil {
		row.IsActive = *req.IsActive
	}
	row.UpdatedAt = time.Now()
	if err := nc.DB.WithContext(c.Request.Context()).Save(&row).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to update notice"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"notice": row})
}

func (nc *NoticeController) DeleteNotice(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid notice id"})
		return
	}
	if err := nc.DB.WithContext(c.Request.Context()).Delete(&models.Notice{}, id).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to delete notice"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"deleted": id})
}
