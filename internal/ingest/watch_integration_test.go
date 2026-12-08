//go:build integration

package ingest

import (
	"context"
	"errors"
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
	go func() {
		if err := Run(runCtx, cfg, pool); err != nil {
			t.Errorf("Run: %v", err)
		}
		close(done)
	}()
	t.Cleanup(func() { cancel(); <-done })

	waitFor(t, "initial scan", func() bool { return clipCount(t, ctx, pool, cfg.CarKey) == 2 })

	var heartbeat *time.Time
	if err := pool.QueryRow(ctx, `SELECT s.updated_at FROM ingest_state s JOIN cars ON cars.id = s.car_id
		WHERE cars.key = $1`, cfg.CarKey).Scan(&heartbeat); err != nil || heartbeat == nil {
		t.Fatalf("heartbeat: %v %v", heartbeat, err)
	}
	if _, err := os.Stat(config.WorkerHeartbeatFile()); err != nil {
		t.Errorf("healthcheck heartbeat file: %v", err)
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

// TestScan_UnchangedTreeWritesNothing checks that a scan of a tree that has
// not changed skips every clip and writes no rows at all.
func TestScan_UnchangedTreeWritesNothing(t *testing.T) {
	pool, ctx := connectTestDB(t)
	root, _, _, _, _, _ := buildVideoRoot(t)
	cfg, carID, st := scanCar(t, ctx, pool, root)

	if _, err := runScan(ctx, cfg, pool, carID, st); err != nil {
		t.Fatal(err)
	}
	before := rowVersions(t, ctx, pool, carID)
	n, err := runScan(ctx, cfg, pool, carID, st)
	if err != nil {
		t.Fatal(err)
	}
	if n.processed != 0 || n.skipped != 2 || n.errored != 0 {
		t.Errorf("counts = %+v, want both clips skipped", n)
	}
	if after := rowVersions(t, ctx, pool, carID); after != before {
		t.Errorf("rows were rewritten:\nbefore %s\nafter  %s", before, after)
	}
	if st.loads != 1 || st.eventsUpserted != 0 {
		t.Errorf("loads = %d, events upserted = %d; want the cached state reused and no events sent",
			st.loads, st.eventsUpserted)
	}

	// A worker that just started has no cache: it sends every event, and the
	// database still rewrites nothing.
	fresh := &scanState{}
	if _, err := runScan(ctx, cfg, pool, carID, fresh); err != nil {
		t.Fatal(err)
	}
	if fresh.eventsUpserted != 1 {
		t.Errorf("fresh state: events upserted = %d, want 1", fresh.eventsUpserted)
	}
	if after := rowVersions(t, ctx, pool, carID); after != before {
		t.Errorf("fresh state rewrote rows:\nbefore %s\nafter  %s", before, after)
	}
}

// TestScan_ChangedFileIsReprocessed checks that a file replaced with new
// content is extracted again, which the old skip check missed.
func TestScan_ChangedFileIsReprocessed(t *testing.T) {
	pool, ctx := connectTestDB(t)
	root, folderTS, _, clip2TS, lat, lon := buildVideoRoot(t)
	cfg, carID, st := scanCar(t, ctx, pool, root)
	if _, err := runScan(ctx, cfg, pool, carID, st); err != nil {
		t.Fatal(err)
	}

	// clip2 had no SEI; replace its front file with one that has.
	name := clip2TS.Format(folderTSLayout) + "-front.mp4"
	p := filepath.Join(root, "SavedClips", folderTS.Format(folderTSLayout), name)
	if err := os.WriteFile(p, buildSEIMP4(t, 36, lat, lon), 0o644); err != nil {
		t.Fatal(err)
	}
	n, err := runScan(ctx, cfg, pool, carID, st)
	if err != nil {
		t.Fatal(err)
	}
	if n.processed != 1 || n.skipped != 1 {
		t.Errorf("counts = %+v, want only the changed clip processed", n)
	}
	var hasSEI bool
	if err := pool.QueryRow(ctx, `SELECT has_sei FROM clips WHERE car_id=$1 AND clip_ts=$2`, carID, clip2TS).
		Scan(&hasSEI); err != nil {
		t.Fatal(err)
	}
	if !hasSEI {
		t.Error("changed clip: has_sei = false, want its new SEI extracted")
	}
}

// TestScan_CorruptFileRecordedOnce checks that a file whose SEI cannot be
// parsed is recorded and then left alone until it changes.
func TestScan_CorruptFileRecordedOnce(t *testing.T) {
	pool, ctx := connectTestDB(t)
	root := t.TempDir()
	mkdir(t, filepath.Join(root, "RecentClips"))
	if err := os.WriteFile(filepath.Join(root, "RecentClips", "2026-01-03_09-00-00-front.mp4"), []byte("truncated"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, carID, st := scanCar(t, ctx, pool, root)

	n, err := runScan(ctx, cfg, pool, carID, st)
	if err != nil || n.processed != 1 {
		t.Fatalf("first scan: counts %+v, err %v; want the clip processed without an error", n, err)
	}
	n, err = runScan(ctx, cfg, pool, carID, st)
	if err != nil || n.processed != 0 || n.skipped != 1 {
		t.Errorf("second scan: counts %+v, err %v; want the unchanged corrupt clip skipped", n, err)
	}
}

// TestScan_LateEventJSONUpdatesEvent checks that an event.json arriving after
// the videos updates the event even though no clip changed.
func TestScan_LateEventJSONUpdatesEvent(t *testing.T) {
	pool, ctx := connectTestDB(t)
	root, folderTS, _, _, _, _ := buildVideoRoot(t)
	folder := filepath.Join(root, "SavedClips", folderTS.Format(folderTSLayout))
	evJSON, err := os.ReadFile(filepath.Join(folder, "event.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(folder, "event.json")); err != nil {
		t.Fatal(err)
	}
	cfg, carID, st := scanCar(t, ctx, pool, root)
	if _, err := runScan(ctx, cfg, pool, carID, st); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(folder, "event.json"), evJSON, 0o644); err != nil {
		t.Fatal(err)
	}
	n, err := runScan(ctx, cfg, pool, carID, st)
	if err != nil || n.processed != 0 {
		t.Fatalf("counts %+v, err %v; want no clip processed", n, err)
	}
	var city *string
	if err := pool.QueryRow(ctx, `SELECT city FROM events WHERE car_id=$1`, carID).Scan(&city); err != nil {
		t.Fatal(err)
	}
	if city == nil || *city != "Test City" {
		t.Errorf("city = %v, want the late event.json applied", city)
	}
}

// TestScan_UnstorableEventJSONDoesNotBlockIngest checks that an event.json
// Postgres cannot store (a \u0000 escape) gives that folder a minimal event
// row instead of failing the event batch and, with it, every clip.
func TestScan_UnstorableEventJSONDoesNotBlockIngest(t *testing.T) {
	pool, ctx := connectTestDB(t)
	root, folderTS, _, _, _, _ := buildVideoRoot(t)
	bad := filepath.Join(root, "SentryClips", folderTS.Add(time.Hour).Format(folderTSLayout))
	mkdir(t, bad)
	if err := os.WriteFile(filepath.Join(bad, "event.json"),
		[]byte(`{"timestamp":"2026-01-02T13:00:00","city":"bad\u0000city"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bad, folderTS.Add(59*time.Minute).Format(folderTSLayout)+"-front.mp4"),
		buildEmptyMP4(t), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, carID, st := scanCar(t, ctx, pool, root)
	n, err := runScan(ctx, cfg, pool, carID, st)
	if err != nil || n.processed != 3 {
		t.Fatalf("counts %+v, err %v; want all 3 clips processed", n, err)
	}
	var events int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM events WHERE car_id=$1`, carID).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if events != 2 {
		t.Errorf("events = %d, want 2", events)
	}
}

// TestScan_UnreadableFolderFailsTheScan checks that a folder that cannot be
// read makes the scan report an error, so it is retried, without dropping the
// cached state.
func TestScan_UnreadableFolderFailsTheScan(t *testing.T) {
	pool, ctx := connectTestDB(t)
	root := t.TempDir()
	unreadableEventFolder(t, root)
	cfg, carID, st := scanCar(t, ctx, pool, root)
	n, err := runScan(ctx, cfg, pool, carID, st)
	if err == nil || n.errored != 1 {
		t.Errorf("counts %+v, err %v; want one failure reported", n, err)
	}
	// A filesystem failure leaves the cached state valid, so retrying the
	// unreadable folder must not reload the segments table every time.
	if _, err := runScan(ctx, cfg, pool, carID, st); err == nil {
		t.Error("second scan: want the unreadable folder to fail again")
	}
	if !st.loaded || st.loads != 1 {
		t.Errorf("loaded = %v, loads = %d; want the state kept across filesystem failures", st.loaded, st.loads)
	}
}

// TestScan_NewCameraDoesNotReextract lands a clip's front camera, scans, then
// lands its back camera and checks that the second scan records the back file
// without extracting the front file's SEI again.
func TestScan_NewCameraDoesNotReextract(t *testing.T) {
	pool, ctx := connectTestDB(t)
	root := t.TempDir()
	recent := filepath.Join(root, "RecentClips")
	mkdir(t, recent)
	if err := os.WriteFile(filepath.Join(recent, "2026-01-03_09-00-00-front.mp4"), buildSEIMP4(t, 72, 30.4, -91.1), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, carID, st := scanCar(t, ctx, pool, root)
	if n, err := runScan(ctx, cfg, pool, carID, st); err != nil || n.trackPoints != 2 {
		t.Fatalf("first scan: counts %+v, err %v; want the front file extracted", n, err)
	}
	trackBefore := func() string {
		var v string
		if err := pool.QueryRow(ctx, `
			SELECT concat_ws('|',
			  (SELECT string_agg(xmin::text, ',' ORDER BY id) FROM track_points WHERE car_id = $1),
			  (SELECT s.xmin::text FROM segments s WHERE s.rel_path = 'RecentClips/2026-01-03_09-00-00-front.mp4'))`,
			carID).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	before := trackBefore()

	if err := os.WriteFile(filepath.Join(recent, "2026-01-03_09-00-00-back.mp4"), buildEmptyMP4(t), 0o644); err != nil {
		t.Fatal(err)
	}
	n, err := runScan(ctx, cfg, pool, carID, st)
	if err != nil || n.processed != 1 || n.trackPoints != 0 {
		t.Fatalf("second scan: counts %+v, err %v; want the clip processed without new track points", n, err)
	}
	if after := trackBefore(); after != before {
		t.Errorf("front file's segment or track points were rewritten:\nbefore %s\nafter  %s", before, after)
	}
	var segs int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM segments s JOIN clips c ON c.id = s.clip_id WHERE c.car_id = $1`,
		carID).Scan(&segs); err != nil {
		t.Fatal(err)
	}
	if segs != 2 {
		t.Errorf("segments = %d, want the back file recorded too", segs)
	}

	// And with both files recorded, a third scan has nothing to do.
	if n, err := runScan(ctx, cfg, pool, carID, st); err != nil || n.processed != 0 || n.skipped != 1 {
		t.Errorf("third scan: counts %+v, err %v; want the clip skipped", n, err)
	}
}

// TestScan_FrontAfterBackReplacesTrack lands a clip's back camera first (the
// order rsync copies them in), scans, then lands the front camera. The front
// file becomes the representative and its track must replace the back file's,
// not be added alongside it.
func TestScan_FrontAfterBackReplacesTrack(t *testing.T) {
	pool, ctx := connectTestDB(t)
	root := t.TempDir()
	recent := filepath.Join(root, "RecentClips")
	mkdir(t, recent)
	if err := os.WriteFile(filepath.Join(recent, "2026-01-03_09-00-00-back.mp4"), buildSEIMP4(t, 72, 30.4, -91.1), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, carID, st := scanCar(t, ctx, pool, root)
	if n, err := runScan(ctx, cfg, pool, carID, st); err != nil || n.trackPoints != 2 {
		t.Fatalf("first scan: counts %+v, err %v; want the back file extracted", n, err)
	}

	if err := os.WriteFile(filepath.Join(recent, "2026-01-03_09-00-00-front.mp4"), buildSEIMP4(t, 108, 30.5, -91.2), 0o644); err != nil {
		t.Fatal(err)
	}
	if n, err := runScan(ctx, cfg, pool, carID, st); err != nil || n.trackPoints != 3 {
		t.Fatalf("second scan: counts %+v, err %v; want the front file extracted", n, err)
	}
	var points int
	var lat float64
	if err := pool.QueryRow(ctx, `SELECT count(*), max(lat) FROM track_points WHERE car_id = $1`, carID).
		Scan(&points, &lat); err != nil {
		t.Fatal(err)
	}
	if points != 3 || lat != 30.5 {
		t.Errorf("track = %d points (max lat %v), want only the front file's 3", points, lat)
	}
}

// TestScan_CancelledScanStopsQuietly checks that a scan whose context is
// already cancelled starts no clip work and reports the cancellation rather
// than a clip error per queued clip.
func TestScan_CancelledScanStopsQuietly(t *testing.T) {
	pool, ctx := connectTestDB(t)
	root, _, _, _, _, _ := buildVideoRoot(t)
	cfg, carID, st := scanCar(t, ctx, pool, root)
	if err := st.load(ctx, pool, carID); err != nil {
		t.Fatal(err)
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	n, err := runScan(cctx, cfg, pool, carID, st)
	if !errors.Is(err, context.Canceled) || n.processed != 0 || n.errored != 0 {
		t.Errorf("counts %+v, err %v; want no work, no clip errors, context.Canceled", n, err)
	}
}

// TestScan_MissingRootFails checks that a VIDEO_ROOT that does not exist (an
// unmounted drive) fails the scan instead of looking like an empty library.
func TestScan_MissingRootFails(t *testing.T) {
	pool, ctx := connectTestDB(t)
	cfg, carID, st := scanCar(t, ctx, pool, filepath.Join(t.TempDir(), "not-mounted"))
	if _, err := runScan(ctx, cfg, pool, carID, st); err == nil {
		t.Fatal("runScan succeeded on a missing video root")
	}
}

// TestRun_WaitsForCarLock checks that a worker started while another holds
// the car's ingest lock does not scan until the lock is released.
func TestRun_WaitsForCarLock(t *testing.T) {
	pool, ctx := connectTestDB(t)
	videoRoot, _, _, _, _, _ := buildVideoRoot(t)
	cfg := &config.Config{
		CarKey: "test-car-" + t.Name(), VideoRoot: videoRoot,
		DefaultFPS: 36, SEISampleRate: 1.0, IngestConcurrency: 2, ScanInterval: time.Hour,
	}
	cleanupCar(t, ctx, pool, cfg.CarKey)
	carID, err := upsertCar(ctx, pool, cfg.CarKey, "", "")
	if err != nil {
		t.Fatal(err)
	}
	release, err := lockCar(ctx, pool, carID) // the "other" worker
	if err != nil {
		t.Fatal(err)
	}

	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		if err := Run(runCtx, cfg, pool); err != nil {
			t.Errorf("Run: %v", err)
		}
		close(done)
	}()
	t.Cleanup(func() { cancel(); <-done })

	time.Sleep(time.Second)
	if n := clipCount(t, ctx, pool, cfg.CarKey); n != 0 {
		t.Fatalf("clips = %d while another worker held the lock, want 0", n)
	}
	release()
	waitFor(t, "scan after the lock is released", func() bool { return clipCount(t, ctx, pool, cfg.CarKey) == 2 })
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

// TestScan_PrunesDeletedFootage deletes one clip's file and checks the next
// scan removes its clip and segment rows, and nothing else.
func TestScan_PrunesDeletedFootage(t *testing.T) {
	pool, ctx := connectTestDB(t)
	root, folderTS, clipTS, clip2TS, _, _ := buildVideoRoot(t)
	cfg, carID, st := scanCar(t, ctx, pool, root)
	if _, err := runScan(ctx, cfg, pool, carID, st); err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(root, "SavedClips", folderTS.Format(folderTSLayout))
	if err := os.Remove(filepath.Join(folder, clip2TS.Format(folderTSLayout)+"-front.mp4")); err != nil {
		t.Fatal(err)
	}
	n, err := runScan(ctx, cfg, pool, carID, st)
	if err != nil || n.pruned != (pruneCounts{segments: 1, clips: 1}) {
		t.Fatalf("counts %+v, err %v; want one segment and its clip pruned", n, err)
	}
	if e, c, s, p := carRows(t, ctx, pool, carID); e != 1 || c != 1 || s != 2 || p != 2 {
		t.Errorf("rows = %d events, %d clips, %d segments, %d points; want 1, 1, 2, 2", e, c, s, p)
	}
	// The cache forgot the file, so a third scan has nothing to do.
	if n, err := runScan(ctx, cfg, pool, carID, st); err != nil || n.processed != 0 || n.pruned != (pruneCounts{}) {
		t.Errorf("third scan: counts %+v, err %v", n, err)
	}

	// Deleting the representative (front) file of the remaining clip drops its
	// track, and the next scan rebuilds it from the back file (no SEI here).
	if err := os.Remove(filepath.Join(folder, clipTS.Format(folderTSLayout)+"-front.mp4")); err != nil {
		t.Fatal(err)
	}
	cfg.PruneMaxFraction = 1 // one of two files
	if _, err := runScan(ctx, cfg, pool, carID, st); err != nil {
		t.Fatal(err)
	}
	if _, c, s, p := carRows(t, ctx, pool, carID); c != 1 || s != 1 || p != 0 {
		t.Errorf("after deleting front: %d clips, %d segments, %d points; want 1, 1, 0", c, s, p)
	}
}

// TestScan_PruneGuards checks pruning does nothing when the whole tree looks
// gone (an unmounted or empty drive) or when it is disabled, and that a
// deleted event folder is pruned once the fraction allows it.
func TestScan_PruneGuards(t *testing.T) {
	pool, ctx := connectTestDB(t)
	root, folderTS, _, _, _, _ := buildVideoRoot(t)
	cfg, carID, st := scanCar(t, ctx, pool, root)
	if _, err := runScan(ctx, cfg, pool, carID, st); err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(root, "SavedClips", folderTS.Format(folderTSLayout))
	if err := os.RemoveAll(folder); err != nil {
		t.Fatal(err)
	}

	// Everything is missing: the empty-tree guard holds.
	if n, err := runScan(ctx, cfg, pool, carID, st); err != nil || n.pruned != (pruneCounts{}) {
		t.Fatalf("empty tree: counts %+v, err %v; want nothing pruned", n, err)
	}

	// With other footage present, losing all of this folder (3 of 4 files) is
	// over the 0.5 fraction.
	recent := filepath.Join(root, "RecentClips")
	mkdir(t, recent)
	if err := os.WriteFile(filepath.Join(recent, "2026-01-03_09-00-00-front.mp4"), buildEmptyMP4(t), 0o644); err != nil {
		t.Fatal(err)
	}
	if n, err := runScan(ctx, cfg, pool, carID, st); err != nil || n.pruned != (pruneCounts{}) {
		t.Fatalf("over fraction: counts %+v, err %v; want nothing pruned", n, err)
	}

	cfg.PruneMissing = false
	cfg.PruneMaxFraction = 1
	if n, err := runScan(ctx, cfg, pool, carID, st); err != nil || n.pruned != (pruneCounts{}) {
		t.Fatalf("disabled: counts %+v, err %v; want nothing pruned", n, err)
	}

	cfg.PruneMissing = true
	n, err := runScan(ctx, cfg, pool, carID, st)
	if err != nil || n.pruned != (pruneCounts{segments: 3, clips: 2, events: 1}) {
		t.Fatalf("allowed: counts %+v, err %v; want the folder's 3 segments, 2 clips and event pruned", n, err)
	}
	if e, c, s, p := carRows(t, ctx, pool, carID); e != 0 || c != 1 || s != 1 || p != 0 {
		t.Errorf("rows = %d events, %d clips, %d segments, %d points; want only the recent clip", e, c, s, p)
	}
}
