package controllers

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"backend/models"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type GatewayController struct {
	DB *gorm.DB
}

const defaultRoutingJSON = `{"autoForward":true,"routingMode":"primary_failover"}`

func (gc *GatewayController) GetGatewayState(c *gin.Context) {
	ctx := c.Request.Context()
	routingRaw, err := models.GetPlatformSetting(ctx, gc.DB, "gateway_routing", defaultRoutingJSON)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load routing"})
		return
	}
	var routing map[string]any
	_ = json.Unmarshal([]byte(routingRaw), &routing)

	var aggs []models.Aggregator
	if err := gc.DB.WithContext(ctx).Order("id DESC").Find(&aggs).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load aggregators"})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"routing":     routing,
		"aggregators": aggs,
	})
}

func (gc *GatewayController) SaveGatewayRouting(c *gin.Context) {
	var body map[string]any
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid routing payload"})
		return
	}
	b, _ := json.Marshal(body)
	if err := models.SetPlatformSetting(c.Request.Context(), gc.DB, "gateway_routing", string(b)); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to save routing"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"routing": body})
}

type aggregatorReq struct {
	Name          string   `json:"name" binding:"required"`
	Code          string   `json:"code" binding:"required"`
	BaseURL       string   `json:"base_url" binding:"required"`
	APIKey        string   `json:"api_key"`
	APISecret     string   `json:"api_secret"`
	WebhookSecret string   `json:"webhook_secret"`
	Channels      []string `json:"channels"`
	Priority      string   `json:"priority"`
	Active        *bool    `json:"active"`
}

func (gc *GatewayController) CreateAggregator(c *gin.Context) {
	var req aggregatorReq
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "name, code and base_url are required"})
		return
	}
	ctx := c.Request.Context()
	prio := req.Priority
	if prio == "" {
		prio = "backup"
	}
	if prio == "primary" {
		_ = gc.DB.WithContext(ctx).Model(&models.Aggregator{}).Where("priority = ?", "primary").Update("priority", "backup").Error
	}
	ch := req.Channels
	if len(ch) == 0 {
		ch = []string{"bkash", "nagad", "rocket"}
	}
	chJSON, _ := json.Marshal(ch)
	active := req.Active == nil || *req.Active

	agg := models.Aggregator{
		Name:          strings.TrimSpace(req.Name),
		Code:          models.NormalizeCode(req.Code),
		BaseURL:       strings.TrimRight(strings.TrimSpace(req.BaseURL), "/"),
		APIKey:        strings.TrimSpace(req.APIKey),
		APISecret:     strings.TrimSpace(req.APISecret),
		WebhookSecret: strings.TrimSpace(req.WebhookSecret),
		ChannelsJSON:  string(chJSON),
		Channels:      ch,
		Priority:      prio,
		Active:        active,
		UpdatedAt:     time.Now(),
	}
	if err := gc.DB.WithContext(ctx).Create(&agg).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to create aggregator"})
		return
	}
	c.JSON(http.StatusCreated, gin.H{"aggregator": agg})
}

func (gc *GatewayController) UpdateAggregator(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid id"})
		return
	}
	var existing models.Aggregator
	ctx := c.Request.Context()
	if err := gc.DB.WithContext(ctx).First(&existing, id).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "aggregator not found"})
		return
	}

	var body struct {
		Name          *string  `json:"name"`
		Code          *string  `json:"code"`
		BaseURL       *string  `json:"base_url"`
		APIKey        *string  `json:"api_key"`
		APISecret     *string  `json:"api_secret"`
		WebhookSecret *string  `json:"webhook_secret"`
		Channels      []string `json:"channels"`
		Priority      *string  `json:"priority"`
		Active        *bool    `json:"active"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid payload"})
		return
	}

	if body.Name != nil {
		existing.Name = strings.TrimSpace(*body.Name)
	}
	if body.Code != nil {
		existing.Code = models.NormalizeCode(*body.Code)
	}
	if body.BaseURL != nil {
		existing.BaseURL = strings.TrimRight(strings.TrimSpace(*body.BaseURL), "/")
	}
	if body.APIKey != nil {
		existing.APIKey = strings.TrimSpace(*body.APIKey)
	}
	if body.APISecret != nil {
		existing.APISecret = strings.TrimSpace(*body.APISecret)
	}
	if body.WebhookSecret != nil {
		existing.WebhookSecret = strings.TrimSpace(*body.WebhookSecret)
	}
	if len(body.Channels) > 0 {
		chJSON, _ := json.Marshal(body.Channels)
		existing.ChannelsJSON = string(chJSON)
		existing.Channels = body.Channels
	}
	if body.Priority != nil {
		if *body.Priority == "primary" {
			_ = gc.DB.WithContext(ctx).Model(&models.Aggregator{}).Where("priority = ? AND id <> ?", "primary", id).Update("priority", "backup").Error
		}
		existing.Priority = *body.Priority
	}
	if body.Active != nil {
		existing.Active = *body.Active
	}
	existing.UpdatedAt = time.Now()

	if err := gc.DB.WithContext(ctx).Save(&existing).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to update aggregator"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"aggregator": existing})
}

func (gc *GatewayController) DeleteAggregator(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid id"})
		return
	}
	if err := gc.DB.WithContext(c.Request.Context()).Delete(&models.Aggregator{}, id).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to delete aggregator"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}
