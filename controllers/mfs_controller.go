package controllers

import (
	"net/http"
	"strconv"

	"backend/middleware"
	"backend/models"
	"backend/services"

	"github.com/gin-gonic/gin"
)

type MFSController struct {
	Service *services.MFSService
}

type mfsRequest struct {
	Provider    string   `json:"provider" binding:"required"`
	AccountType string   `json:"account_type"`
	Number      string   `json:"number" binding:"required"`
	Label       string   `json:"label"`
	MinAmount   *float64 `json:"min_amount"`
	MaxAmount   *float64 `json:"max_amount"`
	DailyLimit  *float64 `json:"daily_limit"`
}

type mfsToggleRequest struct {
	IsActive bool   `json:"is_active"`
	Status   string `json:"status"`
}

type mfsLimitsRequest struct {
	MinAmount  float64 `json:"min_amount"`
	MaxAmount  float64 `json:"max_amount"`
	DailyLimit float64 `json:"daily_limit"`
}

type mfsProviderRequest struct {
	Name          string  `json:"name" binding:"required"`
	LogoURL       string  `json:"logo_url"`
	IsActive      bool    `json:"is_active"`
	P2PEnabled    *bool   `json:"p2p_enabled"`
	P2CEnabled    *bool   `json:"p2c_enabled"`
	P2AEnabled    *bool   `json:"p2a_enabled"`
	MinAmount     float64 `json:"min_amount"`
	MaxAmount     float64 `json:"max_amount"`
	DailyLimit    float64 `json:"daily_limit"`
	P2PMinAmount  float64 `json:"p2p_min_amount"`
	P2PMaxAmount  float64 `json:"p2p_max_amount"`
	P2PDailyLimit float64 `json:"p2p_daily_limit"`
	P2CMinAmount  float64 `json:"p2c_min_amount"`
	P2CMaxAmount  float64 `json:"p2c_max_amount"`
	P2CDailyLimit float64 `json:"p2c_daily_limit"`
	P2AMinAmount  float64 `json:"p2a_min_amount"`
	P2AMaxAmount  float64 `json:"p2a_max_amount"`
	P2ADailyLimit float64 `json:"p2a_daily_limit"`
}

func (mc *MFSController) ListProviders(c *gin.Context) {
	rows, err := mc.Service.ListProviders(c.Request.Context())
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}
	c.JSON(http.StatusOK, gin.H{"providers": rows})
}

func (mc *MFSController) UpsertProvider(c *gin.Context) {
	var req mfsProviderRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "name is required"})
		return
	}
	p2p := req.P2PEnabled == nil || *req.P2PEnabled
	p2c := req.P2CEnabled == nil || *req.P2CEnabled
	p2a := req.P2AEnabled == nil || *req.P2AEnabled
	row, err := mc.Service.UpsertProvider(c.Request.Context(), c.Param("code"), req.Name, req.LogoURL, req.IsActive, p2p, p2c, p2a, req.MinAmount, req.MaxAmount, req.DailyLimit, models.MFSChannelLimits{
		P2PMinAmount:  req.P2PMinAmount,
		P2PMaxAmount:  req.P2PMaxAmount,
		P2PDailyLimit: req.P2PDailyLimit,
		P2CMinAmount:  req.P2CMinAmount,
		P2CMaxAmount:  req.P2CMaxAmount,
		P2CDailyLimit: req.P2CDailyLimit,
		P2AMinAmount:  req.P2AMinAmount,
		P2AMaxAmount:  req.P2AMaxAmount,
		P2ADailyLimit: req.P2ADailyLimit,
	})
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}
	c.JSON(http.StatusOK, gin.H{"provider": row})
}

func (mc *MFSController) ListAll(c *gin.Context) {
	accounts, err := mc.Service.ListAll(c.Request.Context(), middleware.CurrentUser(c), c.Query("provider"))
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}
	c.JSON(http.StatusOK, gin.H{"accounts": accounts})
}

func (mc *MFSController) List(c *gin.Context) {
	targetID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid user id"})
		return
	}
	accounts, err := mc.Service.List(c.Request.Context(), middleware.CurrentUser(c), middleware.CurrentPermissions(c), targetID)
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}
	c.JSON(http.StatusOK, gin.H{"accounts": accounts})
}

func (mc *MFSController) Add(c *gin.Context) {
	targetID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid user id"})
		return
	}
	var req mfsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "provider and number are required"})
		return
	}
	acc, err := mc.Service.Add(c.Request.Context(), middleware.CurrentUser(c), middleware.CurrentPermissions(c), targetID, req.Provider, req.AccountType, req.Number, req.Label, req.MinAmount, req.MaxAmount, req.DailyLimit)
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}
	c.JSON(http.StatusCreated, gin.H{"account": acc})
}

func (mc *MFSController) Toggle(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid id"})
		return
	}
	var req mfsToggleRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "is_active is required"})
		return
	}
	acc, err := mc.Service.Toggle(c.Request.Context(), middleware.CurrentUser(c), middleware.CurrentPermissions(c), id, req.IsActive, req.Status)
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}
	c.JSON(http.StatusOK, gin.H{"account": acc})
}

func (mc *MFSController) UpdateLimits(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid id"})
		return
	}
	var req mfsLimitsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid limits payload"})
		return
	}
	acc, err := mc.Service.UpdateLimits(c.Request.Context(), middleware.CurrentUser(c), middleware.CurrentPermissions(c), id, req.MinAmount, req.MaxAmount, req.DailyLimit)
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}
	c.JSON(http.StatusOK, gin.H{"account": acc})
}

func (mc *MFSController) Delete(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid id"})
		return
	}
	if err := mc.Service.Delete(c.Request.Context(), middleware.CurrentUser(c), middleware.CurrentPermissions(c), id); err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// Lookup resolves an MFS number to its owner so requesters can confirm it.
func (mc *MFSController) Lookup(c *gin.Context) {
	res, err := mc.Service.Lookup(c.Request.Context(), c.Query("number"))
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}
	c.JSON(http.StatusOK, res)
}
