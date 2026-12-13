package controllers

import (
	"net/http"
	"strconv"

	"backend/middleware"
	"backend/models"
	"backend/services"

	"github.com/gin-gonic/gin"
)

type ChargeController struct {
	Service *services.ChargeService
}

func (cc *ChargeController) ListMyEffectiveCharges(c *gin.Context) {
	rows, err := cc.Service.ListMyEffectiveCharges(c.Request.Context(), middleware.CurrentUser(c))
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}
	c.JSON(http.StatusOK, gin.H{"charges": rows})
}

func (cc *ChargeController) ListDefaults(c *gin.Context) {
	rows, err := cc.Service.ListDefaults(c.Request.Context())
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}
	c.JSON(http.StatusOK, gin.H{"charges": rows})
}

func (cc *ChargeController) UpdateRoleDefaults(c *gin.Context) {
	var req models.ChargeRates
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid charge rates"})
		return
	}
	rc, err := cc.Service.UpdateRoleDefaults(c.Request.Context(), c.Param("role"), req)
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}
	c.JSON(http.StatusOK, gin.H{"charge": rc})
}

func (cc *ChargeController) UpdateUserCharges(c *gin.Context) {
	targetID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid user id"})
		return
	}
	var req models.ChargeRates
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid charge rates"})
		return
	}
	u, err := cc.Service.UpdateUserCharges(c.Request.Context(), targetID, req)
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}
	c.JSON(http.StatusOK, gin.H{"user": u})
}

func (cc *ChargeController) ProfitSummary(c *gin.Context) {
	summary, err := cc.Service.GetProfitSummary(c.Request.Context())
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}
	c.JSON(http.StatusOK, summary)
}

type roleMFSChargeRequest struct {
	RoleName string `json:"role_name" binding:"required"`
	Provider string `json:"provider" binding:"required"`
	MFSType  string `json:"mfs_type" binding:"required"`
	models.ChargeRates
}

type userMFSChargeRequest struct {
	Provider string `json:"provider" binding:"required"`
	MFSType  string `json:"mfs_type" binding:"required"`
	models.ChargeRates
}

func (cc *ChargeController) ListRoleMFSDefaults(c *gin.Context) {
	rows, err := cc.Service.ListRoleMFSDefaults(c.Request.Context(), c.Query("role"))
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}
	c.JSON(http.StatusOK, gin.H{"charges": rows})
}

func (cc *ChargeController) UpsertRoleMFSDefault(c *gin.Context) {
	var req roleMFSChargeRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "role_name, provider and mfs_type are required"})
		return
	}
	row, err := cc.Service.UpsertRoleMFSDefault(c.Request.Context(), req.RoleName, req.Provider, req.MFSType, req.ChargeRates)
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}
	c.JSON(http.StatusOK, gin.H{"charge": row})
}

func (cc *ChargeController) DeleteRoleMFSDefault(c *gin.Context) {
	if err := cc.Service.DeleteRoleMFSDefault(c.Request.Context(), c.Query("role_name"), c.Query("provider"), c.Query("mfs_type")); err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func (cc *ChargeController) ListUserMFSCharges(c *gin.Context) {
	targetID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid user id"})
		return
	}
	res, err := cc.Service.ListUserMFSCharges(c.Request.Context(), targetID)
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}
	c.JSON(http.StatusOK, res)
}

func (cc *ChargeController) UpsertUserMFSCharge(c *gin.Context) {
	targetID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid user id"})
		return
	}
	var req userMFSChargeRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "provider and mfs_type are required"})
		return
	}
	row, err := cc.Service.UpsertUserMFSCharge(
		c.Request.Context(),
		middleware.CurrentUser(c),
		middleware.CurrentPermissions(c),
		targetID,
		req.Provider,
		req.MFSType,
		req.ChargeRates,
	)
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}
	c.JSON(http.StatusOK, gin.H{"charge": row})
}

func (cc *ChargeController) DeleteUserMFSCharge(c *gin.Context) {
	targetID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid user id"})
		return
	}
	if err := cc.Service.DeleteUserMFSCharge(
		c.Request.Context(),
		middleware.CurrentUser(c),
		middleware.CurrentPermissions(c),
		targetID,
		c.Query("provider"),
		c.Query("mfs_type"),
	); err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func (cc *ChargeController) ListPartnerAgentMFSCharges(c *gin.Context) {
	partnerID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid partner id"})
		return
	}
	res, err := cc.Service.ListPartnerAgentMFSCharges(
		c.Request.Context(),
		middleware.CurrentUser(c),
		middleware.CurrentPermissions(c),
		partnerID,
	)
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}
	c.JSON(http.StatusOK, res)
}

func (cc *ChargeController) UpsertPartnerAgentMFSCharge(c *gin.Context) {
	partnerID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid partner id"})
		return
	}
	var req userMFSChargeRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "provider and mfs_type are required"})
		return
	}
	row, err := cc.Service.UpsertPartnerAgentMFSCharge(
		c.Request.Context(),
		middleware.CurrentUser(c),
		middleware.CurrentPermissions(c),
		partnerID,
		req.Provider,
		req.MFSType,
		req.ChargeRates,
	)
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}
	c.JSON(http.StatusOK, gin.H{"charge": row})
}

func (cc *ChargeController) DeletePartnerAgentMFSCharge(c *gin.Context) {
	partnerID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid partner id"})
		return
	}
	if err := cc.Service.DeletePartnerAgentMFSCharge(
		c.Request.Context(),
		middleware.CurrentUser(c),
		middleware.CurrentPermissions(c),
		partnerID,
		c.Query("provider"),
		c.Query("mfs_type"),
	); err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}
