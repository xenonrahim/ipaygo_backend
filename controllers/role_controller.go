package controllers

import (
	"net/http"

	"backend/services"

	"github.com/gin-gonic/gin"
)

type RoleController struct {
	Service *services.RoleService
}

type updateRolePermissionsRequest struct {
	Permissions []string `json:"permissions" binding:"required"`
}

type createRoleRequest struct {
	Name        string   `json:"name" binding:"required"`
	Description string   `json:"description"`
	Permissions []string `json:"permissions"`
}

type updateRoleRequest struct {
	Name        *string `json:"name"`
	Description *string `json:"description"`
}

func (rc *RoleController) CreateRole(c *gin.Context) {
	var req createRoleRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "role name is required"})
		return
	}
	role, err := rc.Service.CreateRole(c.Request.Context(), req.Name, req.Description, req.Permissions)
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}
	c.JSON(http.StatusCreated, gin.H{"role": role})
}

func (rc *RoleController) UpdateRole(c *gin.Context) {
	var req updateRoleRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
		return
	}
	role, err := rc.Service.UpdateRole(c.Request.Context(), c.Param("role"), req.Name, req.Description)
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}
	c.JSON(http.StatusOK, gin.H{"role": role})
}

func (rc *RoleController) DeleteRole(c *gin.Context) {
	if err := rc.Service.DeleteRole(c.Request.Context(), c.Param("role")); err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func (rc *RoleController) ListRoles(c *gin.Context) {
	roles, permissions, err := rc.Service.ListRoles(c.Request.Context())
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"roles":       roles,
		"permissions": permissions,
	})
}

func (rc *RoleController) UpdateRolePermissions(c *gin.Context) {
	var req updateRolePermissionsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "permissions array is required"})
		return
	}

	roleName := c.Param("role")
	perms, err := rc.Service.UpdateRolePermissions(c.Request.Context(), roleName, req.Permissions)
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"role":        roleName,
		"permissions": perms,
	})
}
