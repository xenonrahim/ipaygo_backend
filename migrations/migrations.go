package migrations

import (
	"context"
	"fmt"
	"sort"
	"time"

	"gorm.io/gorm"
)

// SchemaMigration tracks applied migration versions in PostgreSQL.
type SchemaMigration struct {
	ID        int64     `gorm:"primaryKey"`
	Version   string    `gorm:"size:64;uniqueIndex;not null"`
	Name      string    `gorm:"size:160;not null"`
	AppliedAt time.Time `gorm:"not null"`
}

func (SchemaMigration) TableName() string { return "schema_migrations" }

// Migration defines a reversible database schema change.
type Migration struct {
	Version string
	Name    string
	Up      func(tx *gorm.DB) error
	Down    func(tx *gorm.DB) error
}

var registry []Migration

// Register adds a migration to the global registry.
func Register(m Migration) {
	registry = append(registry, m)
}

func sortedMigrations() []Migration {
	out := make([]Migration, len(registry))
	copy(out, registry)
	sort.Slice(out, func(i, j int) bool {
		return out[i].Version < out[j].Version
	})
	return out
}

func ensureTrackingTable(db *gorm.DB) error {
	return db.AutoMigrate(&SchemaMigration{})
}

func appliedMap(db *gorm.DB) (map[string]SchemaMigration, error) {
	var rows []SchemaMigration
	if err := db.Order("version ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	m := make(map[string]SchemaMigration, len(rows))
	for _, r := range rows {
		m[r.Version] = r
	}
	return m, nil
}

// Up applies all pending migrations (or up to `steps` if steps > 0).
func Up(ctx context.Context, db *gorm.DB, steps int) ([]string, error) {
	db = db.WithContext(ctx)
	if err := ensureTrackingTable(db); err != nil {
		return nil, fmt.Errorf("ensure schema_migrations: %w", err)
	}
	applied, err := appliedMap(db)
	if err != nil {
		return nil, err
	}

	var ran []string
	for _, m := range sortedMigrations() {
		if _, ok := applied[m.Version]; ok {
			continue
		}
		if steps > 0 && len(ran) >= steps {
			break
		}
		err := db.Transaction(func(tx *gorm.DB) error {
			if m.Up != nil {
				if err := m.Up(tx); err != nil {
					return err
				}
			}
			return tx.Create(&SchemaMigration{
				Version:   m.Version,
				Name:      m.Name,
				AppliedAt: time.Now().UTC(),
			}).Error
		})
		if err != nil {
			return ran, fmt.Errorf("migration up %s (%s): %w", m.Version, m.Name, err)
		}
		ran = append(ran, m.Version+"_"+m.Name)
	}
	return ran, nil
}

// Down rolls back the most recent `steps` applied migrations (defaults to 1 if steps <= 0).
func Down(ctx context.Context, db *gorm.DB, steps int) ([]string, error) {
	if steps <= 0 {
		steps = 1
	}
	db = db.WithContext(ctx)
	if err := ensureTrackingTable(db); err != nil {
		return nil, fmt.Errorf("ensure schema_migrations: %w", err)
	}

	var appliedRows []SchemaMigration
	if err := db.Order("version DESC").Limit(steps).Find(&appliedRows).Error; err != nil {
		return nil, err
	}
	if len(appliedRows) == 0 {
		return nil, nil
	}

	byVersion := make(map[string]Migration, len(registry))
	for _, m := range registry {
		byVersion[m.Version] = m
	}

	var rolledBack []string
	for _, row := range appliedRows {
		m, ok := byVersion[row.Version]
		if !ok {
			return rolledBack, fmt.Errorf("migration %s (%s) not found in registry", row.Version, row.Name)
		}
		if m.Down == nil {
			return rolledBack, fmt.Errorf("migration %s (%s) has no Down handler", row.Version, row.Name)
		}
		err := db.Transaction(func(tx *gorm.DB) error {
			if err := m.Down(tx); err != nil {
				return err
			}
			return tx.Where("version = ?", row.Version).Delete(&SchemaMigration{}).Error
		})
		if err != nil {
			return rolledBack, fmt.Errorf("migration down %s (%s): %w", m.Version, m.Name, err)
		}
		rolledBack = append(rolledBack, row.Version+"_"+row.Name)
	}
	return rolledBack, nil
}

// StatusEntry represents a migration's state in the database.
type StatusEntry struct {
	Version   string
	Name      string
	Applied   bool
	AppliedAt *time.Time
}

// Status returns every registered migration and whether it has been applied.
func Status(ctx context.Context, db *gorm.DB) ([]StatusEntry, error) {
	db = db.WithContext(ctx)
	if err := ensureTrackingTable(db); err != nil {
		return nil, fmt.Errorf("ensure schema_migrations: %w", err)
	}
	applied, err := appliedMap(db)
	if err != nil {
		return nil, err
	}
	all := sortedMigrations()
	out := make([]StatusEntry, 0, len(all))
	for _, m := range all {
		entry := StatusEntry{Version: m.Version, Name: m.Name}
		if row, ok := applied[m.Version]; ok {
			t := row.AppliedAt
			entry.Applied = true
			entry.AppliedAt = &t
		}
		out = append(out, entry)
	}
	return out, nil
}
