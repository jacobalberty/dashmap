package main

import (
	"context"
	"log/slog"

	"github.com/jacobalberty/dashmap/internal/config"
	"github.com/jacobalberty/dashmap/internal/db"
)

// runMigrate applies pending database migrations and exits.
func runMigrate(ctx context.Context, cfg *config.Config) error {
	if err := cfg.Require("DATABASE_URL"); err != nil {
		return err
	}
	if err := db.Migrate(ctx, cfg.DatabaseURL); err != nil {
		return err
	}
	slog.Info("migrations applied")
	return nil
}
