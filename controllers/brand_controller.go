package controllers

import (
	"encoding/json"
	"net/http"

	"backend/models"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type BrandController struct {
	DB *gorm.DB
}

const defaultBrandSettingsJSON = `{
	"brand_name": "New Gateway",
	"tagline": "Control Console",
	"logo_url": "",
	"default_currency": "BDT",
	"accent_color": "#6366f1",
	"support_email": "support@newgateway.com",
	"support_phone": "+880 1700-000000",
	"website_url": "https://newgateway.com",
	"address": "Dhaka, Bangladesh",
	"footer_text": "Powered by New Gateway"
}`

func (bc *BrandController) GetBrandSettings(c *gin.Context) {
	raw, err := models.GetPlatformSetting(c.Request.Context(), bc.DB, "brand_settings", defaultBrandSettingsJSON)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load brand settings"})
		return
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(raw), &obj); err != nil {
		_ = json.Unmarshal([]byte(defaultBrandSettingsJSON), &obj)
	}
	c.JSON(http.StatusOK, gin.H{"brand": obj})
}

func (bc *BrandController) SaveBrandSettings(c *gin.Context) {
	var body map[string]any
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid payload"})
		return
	}
	b, _ := json.Marshal(body)
	if err := models.SetPlatformSetting(c.Request.Context(), bc.DB, "brand_settings", string(b)); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to save brand settings"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"brand": body})
}
