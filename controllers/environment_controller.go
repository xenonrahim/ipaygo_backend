package controllers

import (
	"context"
	"encoding/json"
	"net/http"

	"backend/models"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type EnvironmentController struct {
	DB *gorm.DB
}

const defaultEnvironmentJSON = `{"maintenance":false,"testMode":true,"gatewayAllMethods":true,"gatewayDirectMethod":true,"gatewayOptionMode":"all","h2hEnabled":true,"senderNumberPopup":true,"requireAggregatorOnline":true,"trxEditEnabled":true,"trxEditDelayMinutes":10}`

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
