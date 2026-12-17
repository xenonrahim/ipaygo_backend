package services

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"backend/models"

	"gorm.io/gorm"
)

const cronJobsSettingKey = "cron_jobs"

// CronJobInfo describes a background job, its configurable schedule, and live runtime metrics.
type CronJobInfo struct {
	ID              string     `json:"id"`
	Name            string     `json:"name"`
	Description     string     `json:"description"`
	IntervalSeconds int        `json:"interval_seconds"`
	MinSeconds      int        `json:"min_seconds"`
	MaxSeconds      int        `json:"max_seconds"`
	Enabled         bool       `json:"enabled"`
	Editable        bool       `json:"editable"`
	Runnable        bool       `json:"runnable"`
	LastRunAt       *time.Time `json:"last_run_at,omitempty"`
	NextRunAt       *time.Time `json:"next_run_at,omitempty"`
	LastDurationMs  int64      `json:"last_duration_ms"`
	RunCount        int64      `json:"run_count"`
	LastNote        string     `json:"last_note,omitempty"`
}

type cronOverride struct {
	IntervalSeconds int  `json:"interval_seconds"`
	Enabled         bool `json:"enabled"`
}

type cronRuntime struct {
	LastRunAt      *time.Time
	NextRunAt      *time.Time
	LastDurationMs int64
	RunCount       int64
	LastNote       string
}

var defaultCronJobs = []CronJobInfo{
	{
		ID:              "panel_history_sync",
		Name:            "Panel History Syncer",
		Description:     "Syncs latest 50 upstream transactions for active approved SIMs into local history cache and prunes old logs.",
		IntervalSeconds: 60,
		MinSeconds:      15,
		MaxSeconds:      3600,
		Enabled:         true,
		Editable:        true,
		Runnable:        true,
	},
	{
		ID:              "waiting_withdrawal_payout",
		Name:            "Auto Withdrawal Payout Sweeper",
		Description:     "Checks processing personal withdrawals and auto-dispatches payouts when an online SIM with sufficient balance is ready.",
		IntervalSeconds: 15,
		MinSeconds:      5,
		MaxSeconds:      3600,
		Enabled:         true,
		Editable:        true,
		Runnable:        true,
	},
	{
		ID:              "expiry_session_sweeper",
		Name:            "Checkout Expiry & Session Sweeper",
		Description:     "Marks timed-out checkout sessions as pending, verifies TrxIDs against synced history, and completes sent withdrawals.",
		IntervalSeconds: 15,
		MinSeconds:      5,
		MaxSeconds:      3600,
		Enabled:         true,
		Editable:        true,
		Runnable:        true,
	},
	{
		ID:              "rate_limit_cleanup",
		Name:            "Rate-Limit & IP Block Cleanup",
		Description:     "Purges expired in-memory rate-limit counters and temporary IP block entries.",
		IntervalSeconds: 10,
		MinSeconds:      10,
		MaxSeconds:      10,
		Enabled:         true,
		Editable:        false,
		Runnable:        false,
	},
	{
		ID:              "sandbox_session_cleanup",
		Name:            "Sandbox Session Cleanup",
		Description:     "Cleans up expired sandbox checkout test sessions from memory.",
		IntervalSeconds: 600,
		MinSeconds:      600,
		MaxSeconds:      600,
		Enabled:         true,
		Editable:        false,
		Runnable:        false,
	},
}

var (
	cronMu        sync.RWMutex
	cronOverrides = make(map[string]cronOverride)
	cronRuntimes  = make(map[string]*cronRuntime)
	cronLoaded    bool
)

func loadCronOverridesLocked(ctx context.Context, db *gorm.DB) {
	if cronLoaded || db == nil {
		return
	}
	raw, err := models.GetPlatformSetting(ctx, db, cronJobsSettingKey, "{}")
	if err == nil && raw != "" {
		var parsed map[string]cronOverride
		if jerr := json.Unmarshal([]byte(raw), &parsed); jerr == nil && parsed != nil {
			for k, v := range parsed {
				cronOverrides[k] = v
			}
		}
	}
	cronLoaded = true
}

func clampCronSeconds(def CronJobInfo, secs int) int {
	if secs < def.MinSeconds {
		return def.MinSeconds
	}
	if secs > def.MaxSeconds {
		return def.MaxSeconds
	}
	return secs
}

func findCronDef(id string) (CronJobInfo, bool) {
	for _, d := range defaultCronJobs {
		if d.ID == id {
			return d, true
		}
	}
	return CronJobInfo{}, false
}

// GetCronConfig returns the effective interval and enabled state for a cron job.
func GetCronConfig(ctx context.Context, db *gorm.DB, id string) (time.Duration, bool) {
	def, ok := findCronDef(id)
	if !ok {
		return 15 * time.Second, true
	}
	cronMu.Lock()
	loadCronOverridesLocked(ctx, db)
	ov, hasOv := cronOverrides[id]
	cronMu.Unlock()

	secs := def.IntervalSeconds
	enabled := def.Enabled
	if hasOv {
		secs = clampCronSeconds(def, ov.IntervalSeconds)
		enabled = ov.Enabled
	}
	return time.Duration(secs) * time.Second, enabled
}

// RecordCronRun records the execution timestamp, duration, and next scheduled run for a job.
func RecordCronRun(ctx context.Context, db *gorm.DB, id string, duration time.Duration, note string) {
	interval, enabled := GetCronConfig(ctx, db, id)
	now := time.Now()
	var next *time.Time
	if enabled {
		n := now.Add(interval)
		next = &n
	}
	cronMu.Lock()
	rt := cronRuntimes[id]
	if rt == nil {
		rt = &cronRuntime{}
		cronRuntimes[id] = rt
	}
	rt.LastRunAt = &now
	rt.NextRunAt = next
	rt.LastDurationMs = duration.Milliseconds()
	rt.RunCount++
	if note != "" {
		rt.LastNote = note
	}
	cronMu.Unlock()
}

// ListCronJobs returns all registered cron jobs with their configured intervals and live runtime metrics.
func ListCronJobs(ctx context.Context, db *gorm.DB) []CronJobInfo {
	cronMu.Lock()
	loadCronOverridesLocked(ctx, db)
	out := make([]CronJobInfo, 0, len(defaultCronJobs))
	for _, def := range defaultCronJobs {
		item := def
		if ov, ok := cronOverrides[def.ID]; ok {
			item.IntervalSeconds = clampCronSeconds(def, ov.IntervalSeconds)
			item.Enabled = ov.Enabled
		}
		if rt := cronRuntimes[def.ID]; rt != nil {
			item.LastRunAt = rt.LastRunAt
			item.NextRunAt = rt.NextRunAt
			item.LastDurationMs = rt.LastDurationMs
			item.RunCount = rt.RunCount
			item.LastNote = rt.LastNote
		}
		out = append(out, item)
	}
	cronMu.Unlock()
	return out
}

// UpdateCronJob updates an editable cron job's interval and/or enabled flag and persists it to platform_settings.
func UpdateCronJob(ctx context.Context, db *gorm.DB, id string, intervalSeconds *int, enabled *bool) (*CronJobInfo, error) {
	def, ok := findCronDef(id)
	if !ok {
		return nil, NewError(404, "cron job not found")
	}
	if !def.Editable {
		return nil, NewError(400, "this system cron job schedule cannot be modified")
	}

	cronMu.Lock()
	loadCronOverridesLocked(ctx, db)
	cur := cronOverride{
		IntervalSeconds: def.IntervalSeconds,
		Enabled:         def.Enabled,
	}
	if ov, exists := cronOverrides[id]; exists {
		cur = ov
	}
	if intervalSeconds != nil {
		cur.IntervalSeconds = clampCronSeconds(def, *intervalSeconds)
	}
	if enabled != nil {
		cur.Enabled = *enabled
	}
	cronOverrides[id] = cur

	if rt := cronRuntimes[id]; rt != nil && rt.LastRunAt != nil {
		if cur.Enabled {
			n := rt.LastRunAt.Add(time.Duration(cur.IntervalSeconds) * time.Second)
			rt.NextRunAt = &n
		} else {
			rt.NextRunAt = nil
		}
	}

	payload, _ := json.Marshal(cronOverrides)
	cronMu.Unlock()

	if db != nil {
		if err := models.SetPlatformSetting(ctx, db, cronJobsSettingKey, string(payload)); err != nil {
			return nil, WrapError(500, "failed to save cron job settings", err)
		}
		// Keep environment.panelHistorySyncIntervalSeconds in sync when panel_history_sync is updated.
		if id == "panel_history_sync" {
			raw, err := models.GetPlatformSetting(ctx, db, "environment", "{}")
			if err == nil {
				var envObj map[string]any
				if json.Unmarshal([]byte(raw), &envObj) == nil && envObj != nil {
					envObj["panelHistorySyncIntervalSeconds"] = cur.IntervalSeconds
					if b, merr := json.Marshal(envObj); merr == nil {
						_ = models.SetPlatformSetting(ctx, db, "environment", string(b))
					}
				}
			}
		}
	}

	for _, item := range ListCronJobs(ctx, db) {
		if item.ID == id {
			copyItem := item
			return &copyItem, nil
		}
	}
	return nil, NewError(404, "cron job not found")
}
