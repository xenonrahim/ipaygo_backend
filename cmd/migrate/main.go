package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"time"

	"backend/config"
	"backend/migrations"
	"backend/models"
)

func main() {
	steps := flag.Int("steps", 0, "number of migrations to apply (up) or roll back (down, default 1)")
	flag.Parse()

	args := flag.Args()
	if len(args) == 0 {
		fmt.Println("Usage: go run ./cmd/migrate [-steps N] <up|down|status>")
		os.Exit(1)
	}
	cmd := args[0]

	cfg := config.Load()
	db, err := config.ConnectDB(cfg)
	if err != nil {
		log.Fatalf("connect db: %v", err)
	}
	if sqlDB, derr := db.DB(); derr == nil {
		defer sqlDB.Close()
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	switch cmd {
	case "up":
		ran, err := migrations.Up(ctx, db, *steps)
		if err != nil {
			log.Fatalf("migrate up failed: %v", err)
		}
		if len(ran) == 0 {
			fmt.Println("No pending migrations.")
		} else {
			for _, name := range ran {
				fmt.Printf("APPLIED: %s\n", name)
			}
		}
	case "down":
		n := *steps
		if n <= 0 {
			n = 1
		}
		rolled, err := migrations.Down(ctx, db, n)
		if err != nil {
			log.Fatalf("migrate down failed: %v", err)
		}
		if len(rolled) == 0 {
			fmt.Println("No applied migrations to roll back.")
		} else {
			for _, name := range rolled {
				fmt.Printf("ROLLED BACK: %s\n", name)
			}
		}
	case "status":
		entries, err := migrations.Status(ctx, db)
		if err != nil {
			log.Fatalf("migrate status failed: %v", err)
		}
		for _, e := range entries {
			if e.Applied && e.AppliedAt != nil {
				fmt.Printf("[APPLIED] %s_%s (%s)\n", e.Version, e.Name, e.AppliedAt.Format(time.RFC3339))
			} else {
				fmt.Printf("[PENDING] %s_%s\n", e.Version, e.Name)
			}
		}
	case "clean-sandbox":
		// Remove legacy sandbox rows that were stored in main tables before sandbox_payment_sessions existed.
		var oldSess []models.PaymentSession
		if err := db.WithContext(ctx).Where("test_mode = ?", true).Find(&oldSess).Error; err != nil {
			log.Fatalf("query old sandbox sessions: %v", err)
		}
		var txnIDs []int64
		for _, s := range oldSess {
			if s.TransactionID > 0 {
				txnIDs = append(txnIDs, s.TransactionID)
			}
		}
		txnRes := db.WithContext(ctx).
			Where("note ILIKE ? OR review_note ILIKE ?", "%Sandbox%", "%Sandbox%").
			Or("id IN ?", append(txnIDs, -1)).
			Delete(&models.BalanceTransaction{})
		if txnRes.Error != nil {
			log.Fatalf("delete old sandbox balance_transactions: %v", txnRes.Error)
		}
		sessRes := db.WithContext(ctx).Where("test_mode = ?", true).Delete(&models.PaymentSession{})
		if sessRes.Error != nil {
			log.Fatalf("delete old sandbox payment_sessions: %v", sessRes.Error)
		}
		fmt.Printf("Cleaned %d old sandbox balance_transactions and %d old sandbox payment_sessions.\n", txnRes.RowsAffected, sessRes.RowsAffected)
	default:
		fmt.Printf("Unknown command %q. Use: up, down, status, clean-sandbox\n", cmd)
		os.Exit(1)
	}
}
