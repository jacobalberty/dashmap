package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jacobalberty/dashmap/internal/api"
	"github.com/jacobalberty/dashmap/internal/config"
	"github.com/jacobalberty/dashmap/internal/db"
	"github.com/jacobalberty/dashmap/internal/ingest"
	"github.com/jacobalberty/dashmap/internal/media"
	"github.com/jacobalberty/dashmap/internal/query"
	"github.com/jacobalberty/dashmap/internal/web"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: dashmap <serve|worker|migrate|healthcheck|version>")
		os.Exit(1)
	}

	cmd := os.Args[1]

	// These need no configuration.
	switch cmd {
	case "version", "-v", "--version":
		fmt.Println("dashmap", version)
		return
	case "healthcheck":
		runHealthcheck()
		return
	}

	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "config: %v\n", err)
		os.Exit(1)
	}

	setupLogger(cfg)
	slog.Info("starting", "cmd", cmd, "version", version)

	switch cmd {
	case "serve":
		runServe(cfg)
	case "worker":
		runWorker(cfg)
	case "migrate":
		runMigrate(cfg)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q; use serve, worker, migrate, healthcheck, or version\n", cmd)
		os.Exit(1)
	}
}

func setupLogger(cfg *config.Config) {
	level := slog.LevelInfo
	switch cfg.LogLevel {
	case "debug":
		level = slog.LevelDebug
	case "warn":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	}
	opts := &slog.HandlerOptions{Level: level}
	var h slog.Handler
	if cfg.LogFormat == "text" {
		h = slog.NewTextHandler(os.Stdout, opts)
	} else {
		h = slog.NewJSONHandler(os.Stdout, opts)
	}
	slog.SetDefault(slog.New(h))
}

// shutdownTimeout is how long serve waits for in-flight requests on SIGTERM
// before closing their connections. It stays under Docker's default 10s stop
// grace period, so the process exits on its own instead of being killed.
const shutdownTimeout = 7 * time.Second

func runServe(cfg *config.Config) {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if cfg.DatabaseURL == "" {
		slog.Error("DATABASE_URL is required")
		os.Exit(1)
	}
	if cfg.VideoRoot == "" {
		slog.Error("VIDEO_ROOT is required")
		os.Exit(1)
	}

	resolver, err := media.NewResolver(cfg.VideoRoot)
	if err != nil {
		slog.Error("video root open failed", "video_root", cfg.VideoRoot, "err", err)
		os.Exit(1)
	}
	defer func() { _ = resolver.Close() }()

	if cfg.AutoMigrate {
		slog.Info("running migrations")
		if err := db.Migrate(ctx, cfg.DatabaseURL); err != nil {
			slog.Error("migration failed", "err", err)
			os.Exit(1)
		}
	}

	pool, err := db.Connect(ctx, cfg.DatabaseURL)
	if err != nil {
		slog.Error("db connect failed", "err", err)
		os.Exit(1)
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
		slog.Error("server error", "err", err)
		os.Exit(1)
	}

	shutCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutCtx); err != nil {
		slog.Error("shutdown error", "err", err)
	}
}

func runWorker(cfg *config.Config) {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if cfg.DatabaseURL == "" {
		slog.Error("DATABASE_URL is required")
		os.Exit(1)
	}
	if cfg.VideoRoot == "" {
		slog.Error("VIDEO_ROOT is required")
		os.Exit(1)
	}

	pool, err := db.Connect(ctx, cfg.DatabaseURL)
	if err != nil {
		slog.Error("db connect failed", "err", err)
		os.Exit(1)
	}

	err = ingest.Run(ctx, cfg, pool)
	pool.Close()
	if err != nil {
		slog.Error("worker failed", "err", err)
		os.Exit(1)
	}
}

func runMigrate(cfg *config.Config) {
	if cfg.DatabaseURL == "" {
		slog.Error("DATABASE_URL is required")
		os.Exit(1)
	}
	ctx := context.Background()
	if err := db.Migrate(ctx, cfg.DatabaseURL); err != nil {
		slog.Error("migration failed", "err", err)
		os.Exit(1)
	}
	slog.Info("migrations applied")
}
