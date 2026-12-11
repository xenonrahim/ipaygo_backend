package controllers

import (
	"net/http"

	"backend/models"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
)

type RoleController struct {
	Pool *pgxpool.Pool
}

type updateRolePermissionsRequest struct {
	Permissions []string `json:"permissions" binding:"required"`
}

func (rc *RoleController) ListRoles(c *gin.Context) {
	roles, err := models.ListRolesWithPermissions(c.Request.Context(), rc.Pool)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to fetch roles"})
		return
	}

	permissions, err := models.ListAllPermissions(c.Request.Context(), rc.Pool)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to fetch permissions"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"roles":       roles,
		"permissions": permissions,
	})
}

func (rc *RoleController) UpdateRolePermissions(c *gin.Context) {
	roleName := c.Param("role")
	if !models.IsValidRole(roleName) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid role"})
		return
	}

	var req updateRolePermissionsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "permissions array is required"})
		return
	}

	if err := models.SetRolePermissions(c.Request.Context(), rc.Pool, roleName, req.Permissions); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to update role permissions"})
		return
	}

	perms, err := models.GetRolePermissions(c.Request.Context(), rc.Pool, roleName)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to fetch updated permissions"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"role":        roleName,
		"permissions": perms,
	})
}
