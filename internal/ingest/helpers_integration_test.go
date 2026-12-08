//go:build integration

package ingest

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jacobalberty/dashmap/internal/config"
	"github.com/jacobalberty/dashmap/internal/db"
)

// Database helpers shared by the ingest integration tests.

func connectTestDB(t *testing.T) (*pgxpool.Pool, context.Context) {
	t.Helper()
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Fatal("DATABASE_URL required for integration tests")
	}
	ctx := context.Background()
	if err := db.Migrate(ctx, dsn); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	pool, err := db.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { pool.Close() })
	return pool, ctx
}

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

// rowVersions fingerprints the car's rows by their xmin, which changes
// whenever Postgres writes a row, so equal fingerprints mean nothing was
// written.
func rowVersions(t *testing.T, ctx context.Context, pool *pgxpool.Pool, carID int64) string {
	t.Helper()
	var v string
	err := pool.QueryRow(ctx, `
		SELECT concat_ws('|',
		  (SELECT string_agg(xmin::text, ',' ORDER BY id) FROM cars WHERE id = $1),
		  (SELECT string_agg(xmin::text, ',' ORDER BY id) FROM events WHERE car_id = $1),
		  (SELECT string_agg(xmin::text, ',' ORDER BY id) FROM clips WHERE car_id = $1),
		  (SELECT string_agg(s.xmin::text, ',' ORDER BY s.id) FROM segments s JOIN clips c ON c.id = s.clip_id WHERE c.car_id = $1),
		  (SELECT string_agg(xmin::text, ',' ORDER BY id) FROM track_points WHERE car_id = $1))`,
		carID).Scan(&v)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// scanCar sets up a car for root and returns the config, the car id and the
// scan state to share across the test's scans, as the worker does.
func scanCar(t *testing.T, ctx context.Context, pool *pgxpool.Pool, root string) (*config.Config, int64, *scanState) {
	t.Helper()
	cfg := &config.Config{
		CarKey: "test-car-" + t.Name(), VideoRoot: root,
		DefaultFPS: 36, SEISampleRate: 1.0, IngestConcurrency: 2,
		PruneMissing: true, PruneMaxFraction: 0.5,
	}
	cleanupCar(t, ctx, pool, cfg.CarKey)
	carID, err := upsertCar(ctx, pool, cfg.CarKey, "", "")
	if err != nil {
		t.Fatal(err)
	}
	return cfg, carID, &scanState{}
}

// carRows counts the car's events, clips, segments and track points.
func carRows(t *testing.T, ctx context.Context, pool *pgxpool.Pool, carID int64) (events, clips, segs, points int) {
	t.Helper()
	if err := pool.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM events WHERE car_id = $1),
		       (SELECT count(*) FROM clips WHERE car_id = $1),
		       (SELECT count(*) FROM segments s JOIN clips c ON c.id = s.clip_id WHERE c.car_id = $1),
		       (SELECT count(*) FROM track_points WHERE car_id = $1)`, carID).
		Scan(&events, &clips, &segs, &points); err != nil {
		t.Fatal(err)
	}
	return
}
