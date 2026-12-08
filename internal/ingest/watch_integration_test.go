//go:build integration

package ingest

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jacobalberty/dashmap/internal/config"
)

func cleanupCar(t *testing.T, ctx context.Context, pool *pgxpool.Pool, key string) {
	t.Helper()
	t.Cleanup(func() {
		var carID int64
		if err := pool.QueryRow(ctx, `SELECT id FROM cars WHERE key=$1`, key).Scan(&carID); err != nil {
			return
		}
		_, _ = pool.Exec(ctx, `DELETE FROM ingest_state WHERE car_id=$1`, carID)
		_, _ = pool.Exec(ctx, `DELETE FROM track_points WHERE car_id=$1`, carID)
		_, _ = pool.Exec(ctx, `DELETE FROM segments WHERE clip_id IN (SELECT id FROM clips WHERE car_id=$1)`, carID)
		_, _ = pool.Exec(ctx, `DELETE FROM clips WHERE car_id=$1`, carID)
		_, _ = pool.Exec(ctx, `DELETE FROM events WHERE car_id=$1`, carID)
		_, _ = pool.Exec(ctx, `DELETE FROM cars WHERE id=$1`, carID)
	})
}

func clipCount(t *testing.T, ctx context.Context, pool *pgxpool.Pool, key string) int {
	t.Helper()
	var n int
	err := pool.QueryRow(ctx,
		`SELECT count(*) FROM clips c JOIN cars ON cars.id = c.car_id WHERE cars.key = $1`, key).Scan(&n)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// TestWatch_RunIngestsNewFootage runs the worker in watch mode and checks that
// footage landing after startup is ingested without any periodic rescan.
func TestWatch_RunIngestsNewFootage(t *testing.T) {
	pool, ctx := connectTestDB(t)
	videoRoot, _, _, _, lat, lon := buildVideoRoot(t)

	cfg := &config.Config{
		CarKey:            "test-car-" + t.Name(),
		VideoRoot:         videoRoot,
		DefaultFPS:        36,
		SEISampleRate:     1.0,
		IngestConcurrency: 2,
		Watch:             true,
		WatchDebounce:     200 * time.Millisecond,
	}
	cleanupCar(t, ctx, pool, cfg.CarKey)

	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { Run(runCtx, cfg, pool); close(done) }()
	t.Cleanup(func() { cancel(); <-done })

	waitFor(t, "initial scan", func() bool { return clipCount(t, ctx, pool, cfg.CarKey) == 2 })

	var heartbeat *time.Time
	if err := pool.QueryRow(ctx, `SELECT s.updated_at FROM ingest_state s JOIN cars ON cars.id = s.car_id
		WHERE cars.key = $1`, cfg.CarKey).Scan(&heartbeat); err != nil || heartbeat == nil {
		t.Fatalf("heartbeat: %v %v", heartbeat, err)
	}

	// A new sentry event lands the way rsync delivers it: folder first, then a
	// dot-temp file renamed into place.
	folder := filepath.Join(videoRoot, "SentryClips", "2026-01-03_08-00-00")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(folder, ".2026-01-03_07-59-00-front.mp4.Xy12")
	if err := os.WriteFile(tmp, buildSEIMP4(t, 36, lat, lon), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, filepath.Join(folder, "2026-01-03_07-59-00-front.mp4")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "new sentry clip", func() bool { return clipCount(t, ctx, pool, cfg.CarKey) == 3 })

	// RecentClips appearing later is picked up as a layout change.
	recent := filepath.Join(videoRoot, "RecentClips")
	if err := os.MkdirAll(recent, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(recent, "2026-01-03_09-00-00-front.mp4"), buildEmptyMP4(t), 0o644); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "recent clip", func() bool { return clipCount(t, ctx, pool, cfg.CarKey) == 4 })
}

// TestWatch_DirtyScanTouchesOnlyChanged checks that an incremental scan
// ingests the named RecentClips clip and leaves the others alone.
func TestWatch_DirtyScanTouchesOnlyChanged(t *testing.T) {
	pool, ctx := connectTestDB(t)
	root := t.TempDir()
	recent := filepath.Join(root, "RecentClips")
	if err := os.MkdirAll(recent, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"2026-01-03_09-00-00-front.mp4", "2026-01-03_09-01-00-front.mp4"} {
		if err := os.WriteFile(filepath.Join(recent, n), buildEmptyMP4(t), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cfg := &config.Config{
		CarKey: "test-car-" + t.Name(), VideoRoot: root,
		DefaultFPS: 36, SEISampleRate: 1.0, IngestConcurrency: 2,
	}
	cleanupCar(t, ctx, pool, cfg.CarKey)
	carID, err := upsertCar(ctx, pool, cfg.CarKey, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := runScan(ctx, cfg, pool, carID); err != nil {
		t.Fatal(err)
	}

	newName := "2026-01-03_09-02-00-front.mp4"
	if err := os.WriteFile(filepath.Join(recent, newName), buildEmptyMP4(t), 0o644); err != nil {
		t.Fatal(err)
	}
	d := newDirtySet()
	d.recentDir = recent
	d.recent[newName] = true
	n, failed, err := runDirtyScan(ctx, cfg, pool, carID, d)
	if err != nil {
		t.Fatal(err)
	}
	if !failed.empty() {
		t.Errorf("failed = %+v, want nothing", failed)
	}
	if n.processed != 1 || n.skipped != 0 || n.errored != 0 {
		t.Errorf("counts = %+v, want exactly the one new clip processed", n)
	}
	if got := clipCount(t, ctx, pool, cfg.CarKey); got != 3 {
		t.Errorf("clips = %d, want 3", got)
	}
}

// TestWatch_PartialScanNeverLowersHW checks that a scan of only some folders
// can raise the car's hardware generation but not lower it.
func TestWatch_PartialScanNeverLowersHW(t *testing.T) {
	pool, ctx := connectTestDB(t)
	key := "test-car-" + t.Name()
	cleanupCar(t, ctx, pool, key)
	carID, err := upsertCar(ctx, pool, key, "", "")
	if err != nil {
		t.Fatal(err)
	}
	hw := func() string {
		var g *string
		if err := pool.QueryRow(ctx, `SELECT hw_generation FROM cars WHERE id=$1`, carID).Scan(&g); err != nil {
			t.Fatal(err)
		}
		if g == nil {
			return ""
		}
		return *g
	}

	for _, step := range []struct{ gen, want string }{
		{"hw3", "hw3"}, // from nothing
		{"hw4", "hw4"}, // raise
		{"hw3", "hw4"}, // a folder with only front/back must not downgrade
		{"unknown", "hw4"},
	} {
		if err := raiseCarHW(ctx, pool, carID, step.gen); err != nil {
			t.Fatal(err)
		}
		if got := hw(); got != step.want {
			t.Errorf("raise to %s: hw_generation = %q, want %q", step.gen, got, step.want)
		}
	}
	// A full scan is authoritative and may lower it.
	if err := updateCarHW(ctx, pool, carID, "hw3"); err != nil {
		t.Fatal(err)
	}
	if got := hw(); got != "hw3" {
		t.Errorf("full-scan update: hw_generation = %q, want hw3", got)
	}
}

// TestWatch_UnreadableFoldersAreRetried checks that event folders which cannot
// be checked come back as failed work instead of being silently skipped.
func TestWatch_UnreadableFoldersAreRetried(t *testing.T) {
	pool, ctx := connectTestDB(t)
	root := t.TempDir()
	link := unreadableEventFolder(t, root)
	cfg := &config.Config{
		CarKey: "test-car-" + t.Name(), VideoRoot: root,
		DefaultFPS: 36, SEISampleRate: 1.0, IngestConcurrency: 2,
	}
	cleanupCar(t, ctx, pool, cfg.CarKey)
	carID, err := upsertCar(ctx, pool, cfg.CarKey, "", "")
	if err != nil {
		t.Fatal(err)
	}

	_, failed, err := runScan(ctx, cfg, pool, carID)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := failed.events[link]; !ok {
		t.Errorf("full scan failed = %+v, want %s queued for retry", failed, link)
	}

	d := newDirtySet()
	d.events[link] = newEventFolder(KindSaved, link, root)
	_, failed, err = runDirtyScan(ctx, cfg, pool, carID, d)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := failed.events[link]; !ok {
		t.Errorf("incremental scan failed = %+v, want %s queued for retry", failed, link)
	}
}
