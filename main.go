package main

import (
	"context"
	"log"
	"time"

	"backend/config"
	"backend/routes"
)

func main() {
	cfg := config.Load()

	pool, err := config.ConnectDB(cfg)
	if err != nil {
		log.Fatalf("database connection failed: %v", err)
	}
	defer pool.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	if err := config.MigrateAndSeed(ctx, pool); err != nil {
		cancel()
		log.Fatalf("database migration/seed failed: %v", err)
	}
	cancel()

	router := routes.SetupRouter(cfg, pool)
	if err := router.Run(":" + cfg.Port); err != nil {
		log.Fatalf("failed to start server: %v", err)
	}
}
