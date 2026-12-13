package main

import (
	"context"
	"log"
	"time"

	"backend/config"
	"backend/models"
	"backend/routes"
)

func main() {
	cfg := config.Load()

	db, err := config.ConnectDB(cfg)
	if err != nil {
		log.Fatalf("database connection failed: %v", err)
	}
	if sqlDB, derr := db.DB(); derr == nil {
		defer sqlDB.Close()
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	if err := config.MigrateAndSeed(ctx, db); err != nil {
		cancel()
		log.Fatalf("database migration/seed failed: %v", err)
	}
	cancel()

	models.StartSandboxCleanup(db)

	router := routes.SetupRouter(cfg, db)
	if err := router.Run(":" + cfg.Port); err != nil {
		log.Fatalf("failed to start server: %v", err)
	}
}
