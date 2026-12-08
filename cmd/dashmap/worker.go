package main

import (
	"context"
	"fmt"

	"github.com/jacobalberty/dashmap/internal/config"
	"github.com/jacobalberty/dashmap/internal/db"
	"github.com/jacobalberty/dashmap/internal/ingest"
)

// runWorker runs the ingest worker until ctx is cancelled.
func runWorker(ctx context.Context, cfg *config.Config) error {
	if err := cfg.Require("DATABASE_URL", "VIDEO_ROOT"); err != nil {
		return err
	}
	pool, err := db.Connect(ctx, cfg.DatabaseURL)
	if err != nil {
		return fmt.Errorf("db connect: %w", err)
	}
	defer pool.Close()
	return ingest.Run(ctx, cfg, pool)
}
