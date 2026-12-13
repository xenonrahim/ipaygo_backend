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
	Name               string  `json:"name" binding:"required"`
	LogoURL            string  `json:"logo_url"`
	IsActive           bool    `json:"is_active"`
	PersonalEnabled    *bool   `json:"personal_enabled"`
	MerchantEnabled    *bool   `json:"merchant_enabled"`
	AgentEnabled       *bool   `json:"agent_enabled"`
	MinAmount          float64 `json:"min_amount"`
	MaxAmount          float64 `json:"max_amount"`
	DailyLimit         float64 `json:"daily_limit"`
	PersonalMinAmount  float64 `json:"personal_min_amount"`
	PersonalMaxAmount  float64 `json:"personal_max_amount"`
	PersonalDailyLimit float64 `json:"personal_daily_limit"`
	MerchantMinAmount  float64 `json:"merchant_min_amount"`
	MerchantMaxAmount  float64 `json:"merchant_max_amount"`
	MerchantDailyLimit float64 `json:"merchant_daily_limit"`
	AgentMinAmount     float64 `json:"agent_min_amount"`
	AgentMaxAmount     float64 `json:"agent_max_amount"`
	AgentDailyLimit    float64 `json:"agent_daily_limit"`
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
	personal := req.PersonalEnabled == nil || *req.PersonalEnabled
	merchant := req.MerchantEnabled == nil || *req.MerchantEnabled
	agent := req.AgentEnabled == nil || *req.AgentEnabled
	row, err := mc.Service.UpsertProvider(c.Request.Context(), c.Param("code"), req.Name, req.LogoURL, req.IsActive, personal, merchant, agent, req.MinAmount, req.MaxAmount, req.DailyLimit, models.MFSChannelLimits{
		PersonalMinAmount:  req.PersonalMinAmount,
		PersonalMaxAmount:  req.PersonalMaxAmount,
		PersonalDailyLimit: req.PersonalDailyLimit,
		MerchantMinAmount:  req.MerchantMinAmount,
		MerchantMaxAmount:  req.MerchantMaxAmount,
		MerchantDailyLimit: req.MerchantDailyLimit,
		AgentMinAmount:     req.AgentMinAmount,
		AgentMaxAmount:     req.AgentMaxAmount,
		AgentDailyLimit:    req.AgentDailyLimit,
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

// CheckBalance queries the live upstream balance for a registered MFS number.
func (mc *MFSController) CheckBalance(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid id"})
		return
	}
	res, err := mc.Service.CheckBalance(c.Request.Context(), middleware.CurrentUser(c), middleware.CurrentPermissions(c), id)
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}
	c.JSON(http.StatusOK, res)
}

// GetHistory queries the upstream transaction history for a registered MFS number.
func (mc *MFSController) GetHistory(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid id"})
		return
	}
	limit, _ := strconv.Atoi(c.Query("limit"))
	res, err := mc.Service.GetHistory(c.Request.Context(), middleware.CurrentUser(c), middleware.CurrentPermissions(c), id, limit, c.Query("trxid"))
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}
	c.JSON(http.StatusOK, res)
}

// TransferTransaction executes a Send Money (personal) / Cash In (agent) transaction via upstream aggregator.
func (mc *MFSController) TransferTransaction(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid id"})
		return
	}
	var req services.MFSTransferRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid transfer payload"})
		return
	}
	res, err := mc.Service.TransferTransaction(c.Request.Context(), middleware.CurrentUser(c), middleware.CurrentPermissions(c), id, req)
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}
	c.JSON(http.StatusOK, res)
}

// CashOut executes a Cash Out (personal SIM) transaction via upstream aggregator.
func (mc *MFSController) CashOut(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid id"})
		return
	}
	var req services.MFSCashOutRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid cash out payload"})
		return
	}
	res, err := mc.Service.CashOut(c.Request.Context(), middleware.CurrentUser(c), middleware.CurrentPermissions(c), id, req)
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}
	c.JSON(http.StatusOK, res)
}

// CheckStatus queries the live upstream SIM/service status for a registered MFS number.
func (mc *MFSController) CheckStatus(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid id"})
		return
	}
	res, err := mc.Service.CheckStatus(c.Request.Context(), middleware.CurrentUser(c), middleware.CurrentPermissions(c), id)
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}
	c.JSON(http.StatusOK, res)
}
