package controllers

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"backend/models"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type EnvironmentController struct {
	DB *gorm.DB
}

const defaultEnvironmentJSON = `{"maintenance":false,"testMode":true,"gatewayAllMethods":true,"gatewayDirectMethod":true,"gatewayOptionMode":"all","h2hEnabled":true,"senderNumberPopup":true,"requireAggregatorOnline":true,"trxEditEnabled":true,"trxEditDelayMinutes":10,"panelHistorySyncIntervalSeconds":60,"trxVerifyDelaySeconds":10}`

func applyEnvironmentDefaults(obj map[string]any) {
	if obj == nil {
		return
	}
	if _, ok := obj["requireAggregatorOnline"]; !ok {
		obj["requireAggregatorOnline"] = true
	}
	if _, ok := obj["trxEditEnabled"]; !ok {
		obj["trxEditEnabled"] = true
	}
	if _, ok := obj["trxEditDelayMinutes"]; !ok {
		obj["trxEditDelayMinutes"] = 10
	}
	if _, ok := obj["panelHistorySyncIntervalSeconds"]; !ok {
		obj["panelHistorySyncIntervalSeconds"] = 60
	}
	if _, ok := obj["trxVerifyDelaySeconds"]; !ok {
		obj["trxVerifyDelaySeconds"] = 10
	}
}

// LoadTrxEditSettings reads the admin TrxID edit toggle and processing delay (minutes) from platform settings.
func LoadTrxEditSettings(ctx context.Context, db *gorm.DB) (bool, int) {
	enabled := true
	delayMinutes := 10
	if db == nil {
		return enabled, delayMinutes
	}
	raw, err := models.GetPlatformSetting(ctx, db, "environment", defaultEnvironmentJSON)
	if err != nil {
		return enabled, delayMinutes
	}
	var obj struct {
		TrxEditEnabled      *bool    `json:"trxEditEnabled"`
		TrxEditDelayMinutes *float64 `json:"trxEditDelayMinutes"`
	}
	if err := json.Unmarshal([]byte(raw), &obj); err != nil {
		return enabled, delayMinutes
	}
	if obj.TrxEditEnabled != nil {
		enabled = *obj.TrxEditEnabled
	}
	if obj.TrxEditDelayMinutes != nil {
		d := int(*obj.TrxEditDelayMinutes)
		if d < 0 {
			d = 0
		}
		delayMinutes = d
	}
	return enabled, delayMinutes
}

// LoadHistorySyncSettings reads the background panel-history sync interval and the
// per-submission TrxID verification delay from platform settings (no .env needed).
func LoadHistorySyncSettings(ctx context.Context, db *gorm.DB) (syncInterval time.Duration, verifyDelay time.Duration) {
	syncInterval = 60 * time.Second
	verifyDelay = 10 * time.Second
	if db == nil {
		return syncInterval, verifyDelay
	}
	raw, err := models.GetPlatformSetting(ctx, db, "environment", defaultEnvironmentJSON)
	if err != nil {
		return syncInterval, verifyDelay
	}
	var obj struct {
		PanelHistorySyncIntervalSeconds *float64 `json:"panelHistorySyncIntervalSeconds"`
		TrxVerifyDelaySeconds           *float64 `json:"trxVerifyDelaySeconds"`
	}
	if err := json.Unmarshal([]byte(raw), &obj); err != nil {
		return syncInterval, verifyDelay
	}
	if obj.PanelHistorySyncIntervalSeconds != nil {
		secs := int(*obj.PanelHistorySyncIntervalSeconds)
		if secs < 15 {
			secs = 15
		} else if secs > 3600 {
			secs = 3600
		}
		syncInterval = time.Duration(secs) * time.Second
	}
	if obj.TrxVerifyDelaySeconds != nil {
		secs := int(*obj.TrxVerifyDelaySeconds)
		if secs < 0 {
			secs = 0
		} else if secs > 120 {
			secs = 120
		}
		verifyDelay = time.Duration(secs) * time.Second
	}
	return syncInterval, verifyDelay
}

func (ec *EnvironmentController) GetEnvironment(c *gin.Context) {
	raw, err := models.GetPlatformSetting(c.Request.Context(), ec.DB, "environment", defaultEnvironmentJSON)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load environment"})
		return
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(raw), &obj); err != nil {
		_ = json.Unmarshal([]byte(defaultEnvironmentJSON), &obj)
	}
	applyEnvironmentDefaults(obj)
	c.JSON(http.StatusOK, gin.H{"environment": obj})
}

func (ec *EnvironmentController) SaveEnvironment(c *gin.Context) {
	var body map[string]any
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid payload"})
		return
	}
	b, _ := json.Marshal(body)
	if err := models.SetPlatformSetting(c.Request.Context(), ec.DB, "environment", string(b)); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to save environment"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"environment": body})
}
