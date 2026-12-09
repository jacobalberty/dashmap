package ingest

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jacobalberty/dashmap/internal/config"
)

// Run upserts the car and then keeps the database in step with the footage
// tree until ctx is cancelled. Every scan is a full scan: it walks the whole
// tree but only processes clips whose files are new or changed, so a scan
// with nothing new costs about a second.
//
// With cfg.Watch (the default) a scan runs once filesystem events have been
// quiet for cfg.WatchDebounce, plus every cfg.ScanInterval if that is set.
// Without it, or while the tree cannot be watched, it runs every
// cfg.ScanInterval. A scan that could not ingest everything is retried with
// backoff.
//
// Run returns nil once ctx is cancelled, or an error if the worker cannot
// start (the car row cannot be written), so the process can exit non-zero and
// be restarted.
func Run(ctx context.Context, cfg *config.Config, pool *pgxpool.Pool) error {
	slog.Info("ingest worker started",
		"video_root", cfg.VideoRoot,
		"watch", cfg.Watch,
		"scan_interval", cfg.ScanInterval,
		"concurrency", cfg.IngestConcurrency,
	)

	var carID int64
	err := retry(ctx, startupAttempts, func() (err error) {
		carID, err = upsertCar(ctx, pool, cfg.CarKey, cfg.CarDisplayName, "")
		if err != nil {
			slog.Warn("ingest: upsert car failed", "err", err)
		}
		return err
	})
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("upsert car: %w", err)
	}

	release, err := lockCar(ctx, pool, carID)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("lock car: %w", err)
	}
	defer release()

	go heartbeat(ctx, pool, carID)

	// What the database holds, remembered between scans so a scan with nothing
	// new costs no Postgres round trips beyond its own bookkeeping.
	st := &scanState{}
	scan := func() error {
		slog.Info("ingest: scan started")
		if err := markScanStarted(ctx, pool, carID); err != nil {
			slog.Warn("ingest: mark scan started failed", "err", err)
		}
		start := time.Now()
		n, err := runScan(ctx, cfg, pool, carID, st)
		if err != nil && n == (scanCounts{}) {
			slog.Error("ingest: scan failed", "err", err)
			return err
		}
		if err := markScanCompleted(ctx, pool, carID, n); err != nil {
			slog.Warn("ingest: mark scan completed failed", "err", err)
		}
		slog.Info("ingest: scan complete",
			"duration", time.Since(start).Round(time.Millisecond),
			"clips_processed", n.processed,
			"clips_skipped", n.skipped,
			"errored", n.errored,
			"track_points_written", n.trackPoints,
			"events_upserted", st.eventsUpserted,
		)
		return err
	}

	watchLoop(ctx, cfg, defaultSchedule, scan)
	slog.Info("ingest worker stopped")
	return nil
}

// startupAttempts is how many times Run tries to write the car row before
// giving up: enough to ride out a database that is still starting.
const startupAttempts = 5

// retry calls fn up to attempts times, waiting 1s, 2s, 4s, ... between tries,
// and returns its last error. It stops early if ctx is cancelled.
func retry(ctx context.Context, attempts int, fn func() error) error {
	wait := time.Second
	var err error
	for i := range attempts {
		if err = fn(); err == nil {
			return nil
		}
		if i == attempts-1 {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
		wait *= 2
	}
	return err
}

// heartbeat records every config.WorkerHeartbeat that the worker is alive, so
// the UI can tell a quiet worker from a dead one without a scan having run.
func heartbeat(ctx context.Context, pool *pgxpool.Pool, carID int64) {
	t := time.NewTicker(config.WorkerHeartbeat)
	defer t.Stop()
	for {
		if err := touchIngestState(ctx, pool, carID); err != nil {
			if ctx.Err() == nil {
				slog.Warn("ingest: heartbeat failed", "err", err)
			}
		} else if err := touchFile(config.WorkerHeartbeatFile()); err != nil {
			slog.Warn("ingest: cannot write the healthcheck heartbeat file", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// touchFile creates path or updates its modification time.
func touchFile(path string) error {
	now := time.Now()
	if err := os.Chtimes(path, now, now); err == nil {
		return nil
	}
	f, err := os.Create(path) //nolint:gosec // G304: fixed path under the temp directory
	if err != nil {
		return err
	}
	return f.Close()
}
