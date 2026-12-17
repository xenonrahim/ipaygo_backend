package controllers

import (
	"context"
	"net/http"
	"time"

	"backend/services"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type CronController struct {
	DB      *gorm.DB
	Payment *PaymentController
}

func (cc *CronController) ListCronJobs(c *gin.Context) {
	jobs := services.ListCronJobs(c.Request.Context(), cc.DB)
	c.JSON(http.StatusOK, gin.H{"cron_jobs": jobs})
}

func (cc *CronController) UpdateCronJob(c *gin.Context) {
	id := c.Param("id")
	var req struct {
		IntervalSeconds *int  `json:"interval_seconds"`
		Enabled         *bool `json:"enabled"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid payload"})
		return
	}
	job, err := services.UpdateCronJob(c.Request.Context(), cc.DB, id, req.IntervalSeconds, req.Enabled)
	if err != nil {
		status, msg := services.HTTPStatusAndMessage(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}
	c.JSON(http.StatusOK, gin.H{"cron_job": job})
}

func (cc *CronController) RunCronJob(c *gin.Context) {
	id := c.Param("id")
	ctx, cancel := context.WithTimeout(c.Request.Context(), 45*time.Second)
	defer cancel()

	start := time.Now()
	switch id {
	case "panel_history_sync":
		if cc.Payment != nil {
			cc.Payment.syncAllActivePanelHistory(ctx)
		}
		services.RecordCronRun(ctx, cc.DB, id, time.Since(start), "Manual run")
	case "waiting_withdrawal_payout":
		balSvc := &services.BalanceService{DB: cc.DB}
		if cc.Payment != nil && cc.Payment.Balance != nil {
			balSvc = cc.Payment.Balance
		} else if cc.Payment != nil {
			balSvc.Hub = cc.Payment.Hub
		}
		balSvc.SweepWaitingWithdrawals(ctx)
		services.RecordCronRun(ctx, cc.DB, id, time.Since(start), "Manual run")
	case "expiry_session_sweeper":
		if cc.Payment != nil {
			cc.Payment.runExpirySweepOnce(ctx, time.Now())
		}
		services.RecordCronRun(ctx, cc.DB, id, time.Since(start), "Manual run")
	default:
		c.JSON(http.StatusBadRequest, gin.H{"error": "this cron job cannot be triggered manually"})
		return
	}

	for _, j := range services.ListCronJobs(ctx, cc.DB) {
		if j.ID == id {
			c.JSON(http.StatusOK, gin.H{"cron_job": j})
			return
		}
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}
