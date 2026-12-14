package controllers

import (
	"encoding/json"
	"net/http"

	"backend/models"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type EnvironmentController struct {
	DB *gorm.DB
}

const defaultEnvironmentJSON = `{"maintenance":false,"testMode":true,"gatewayAllMethods":true,"gatewayDirectMethod":true,"gatewayOptionMode":"all","h2hEnabled":true,"senderNumberPopup":true}`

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
