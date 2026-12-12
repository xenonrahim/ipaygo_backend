package controllers

import (
	"net/http"
	"strconv"

	"backend/middleware"
	"backend/services"

	"github.com/gin-gonic/gin"
)

type MFSController struct {
	Service *services.MFSService
}

type mfsRequest struct {
	Provider    string `json:"provider" binding:"required"`
	AccountType string `json:"account_type"`
	Number      string `json:"number" binding:"required"`
	Label       string `json:"label"`
}

type mfsToggleRequest struct {
	IsActive bool `json:"is_active"`
}

type mfsProviderRequest struct {
	Name     string `json:"name" binding:"required"`
	LogoURL  string `json:"logo_url"`
	IsActive bool   `json:"is_active"`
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
	row, err := mc.Service.UpsertProvider(c.Request.Context(), c.Param("code"), req.Name, req.LogoURL, req.IsActive)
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
	acc, err := mc.Service.Add(c.Request.Context(), middleware.CurrentUser(c), middleware.CurrentPermissions(c), targetID, req.Provider, req.AccountType, req.Number, req.Label)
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
	acc, err := mc.Service.Toggle(c.Request.Context(), middleware.CurrentUser(c), middleware.CurrentPermissions(c), id, req.IsActive)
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
