package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/jacobalberty/dashmap/internal/api"
	"github.com/jacobalberty/dashmap/internal/config"
	"github.com/jacobalberty/dashmap/internal/db"
	"github.com/jacobalberty/dashmap/internal/media"
	"github.com/jacobalberty/dashmap/internal/query"
	"github.com/jacobalberty/dashmap/internal/web"
)

// shutdownTimeout is how long serve waits for in-flight requests on SIGTERM
// before closing their connections. It stays under Docker's default 10s stop
// grace period, so the process exits on its own instead of being killed.
const shutdownTimeout = 7 * time.Second

// runServe runs the HTTP server until ctx is cancelled.
func runServe(ctx context.Context, cfg *config.Config) error {
	if err := cfg.Require("DATABASE_URL", "VIDEO_ROOT"); err != nil {
		return err
	}
	resolver, err := media.NewResolver(cfg.VideoRoot)
	if err != nil {
		return fmt.Errorf("open video root %q: %w", cfg.VideoRoot, err)
	}
	defer func() { _ = resolver.Close() }()

	if cfg.AutoMigrate {
		slog.Info("running migrations")
		if err := db.Migrate(ctx, cfg.DatabaseURL); err != nil {
			return fmt.Errorf("migrate: %w", err)
		}
	}

	pool, err := db.Connect(ctx, cfg.DatabaseURL)
	if err != nil {
		return fmt.Errorf("db connect: %w", err)
	}
	defer pool.Close()

	srv := api.NewServer(cfg.HTTPAddr, api.Deps{
		Querier:  query.New(pool),
		Resolver: resolver,
		Pinger:   db.NewPinger(pool),
		Cfg:      cfg,
		SPA:      web.Handler(),
	})

	errCh := make(chan error, 1)
	go func() {
		if err := srv.Start(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case <-ctx.Done():
		slog.Info("shutting down")
	case err := <-errCh:
		return fmt.Errorf("server: %w", err)
	}

	shutCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutCtx); err != nil {
		slog.Error("shutdown error", "err", err)
	}
	return nil
}
