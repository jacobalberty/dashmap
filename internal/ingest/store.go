package ingest

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"hash/fnv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jacobalberty/dashmap/internal/sei"
)

// knownSegment is what the database has recorded for one segment file, used
// to tell whether a clip has to be processed again.
// A NULL column loads as -1 (size, mtime) or 0 (rate, version), which no real
// file or extraction has, so it never matches.
type knownSegment struct {
	size       int64
	mtimeMicro int64   // file mtime, Unix microseconds (Postgres' precision)
	seiRateHz  float32 // 0: SEI never extracted from this file
	seiVersion int32   // 0: SEI never extracted from this file
}

// matches reports whether s is the same file the row was recorded from.
func (k knownSegment) matches(s segment) bool {
	return k.size == s.size && k.mtimeMicro == s.mtime.UnixMicro()
}

// extracted reports whether SEI was extracted from this file with the current
// extractor at rateHz. The rate is stored as REAL, so it is compared at
// float32 precision: widening the stored value back to float64 does not give
// rates like 0.1 back exactly.
func (k knownSegment) extracted(rateHz float64) bool {
	return k.seiVersion >= sei.ExtractorVersion && k.seiRateHz == float32(rateHz)
}

// loadSegments returns every segment recorded for the car, keyed by rel_path.
func loadSegments(ctx context.Context, pool *pgxpool.Pool, carID int64) (map[string]knownSegment, error) {
	rows, err := pool.Query(ctx, `
		SELECT s.rel_path,
		       COALESCE(s.size_bytes, -1),
		       COALESCE((extract(epoch FROM s.file_mtime) * 1000000)::bigint, -1),
		       COALESCE(s.sei_rate_hz, 0),
		       COALESCE(s.sei_extractor_version, 0)
		FROM segments s JOIN clips c ON c.id = s.clip_id
		WHERE c.car_id = $1`,
		carID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	known := map[string]knownSegment{}
	for rows.Next() {
		var rel string
		var k knownSegment
		if err := rows.Scan(&rel, &k.size, &k.mtimeMicro, &k.seiRateHz, &k.seiVersion); err != nil {
			return nil, err
		}
		known[rel] = k
	}
	return known, rows.Err()
}

// upsertCar upserts a car row by key and returns its id.
func upsertCar(ctx context.Context, pool *pgxpool.Pool, key, displayName, hwGen string) (int64, error) {
	var id int64
	err := pool.QueryRow(ctx, `
		INSERT INTO cars (key, display_name, hw_generation)
		VALUES ($1, NULLIF($2,''), NULLIF($3,''))
		ON CONFLICT (key) DO UPDATE
		  SET display_name  = EXCLUDED.display_name,
		      hw_generation = EXCLUDED.hw_generation
		RETURNING id`,
		key, displayName, hwGen,
	).Scan(&id)
	return id, err
}

// markScanStarted records the start of an ingest scan for a car.
// ingestLockNamespace is the first key of the per-car advisory lock, so it
// cannot collide with other users of advisory locks in the same database.
const ingestLockNamespace int32 = 0x64617368 // "dash"

// lockCar takes the per-car ingest lock on a dedicated connection and holds it
// until release is called (or the connection drops). The worker keeps its
// scan state in memory on the assumption that it is the only writer for the
// car; a second worker for the same car waits here instead of ingesting
// alongside it with a stale cache.
func lockCar(ctx context.Context, pool *pgxpool.Pool, carID int64) (release func(), err error) {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	key := int32(carID) //nolint:gosec // G115: car ids are small; a wrapped key only risks a shared lock
	var got bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1, $2)`, ingestLockNamespace, key).Scan(&got); err != nil {
		conn.Release()
		return nil, err
	}
	if !got {
		slog.Warn("ingest: another worker holds this car's ingest lock; waiting for it", "car_id", carID)
		if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1, $2)`, ingestLockNamespace, key); err != nil {
			conn.Release()
			return nil, err
		}
		slog.Info("ingest: acquired the car's ingest lock", "car_id", carID)
	}
	return func() {
		// Unlock on a fresh context: ctx is usually already cancelled here.
		uctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := conn.Exec(uctx, `SELECT pg_advisory_unlock($1, $2)`, ingestLockNamespace, key); err != nil {
			// Closing the connection releases the lock instead.
			_ = conn.Conn().Close(uctx)
		}
		conn.Release()
	}, nil
}

func markScanStarted(ctx context.Context, pool *pgxpool.Pool, carID int64) error {
	_, err := pool.Exec(ctx, `
		INSERT INTO ingest_state (car_id, last_scan_started_at, updated_at)
		VALUES ($1, now(), now())
		ON CONFLICT (car_id) DO UPDATE
		  SET last_scan_started_at = now(),
		      updated_at           = now()`,
		carID,
	)
	return err
}

// touchIngestState records that the worker is alive; the API derives liveness
// from updated_at.
func touchIngestState(ctx context.Context, pool *pgxpool.Pool, carID int64) error {
	_, err := pool.Exec(ctx, `
		INSERT INTO ingest_state (car_id, updated_at)
		VALUES ($1, now())
		ON CONFLICT (car_id) DO UPDATE
		  SET updated_at = now()`,
		carID,
	)
	return err
}

// markScanCompleted records the completion of an ingest scan and its counts.
func markScanCompleted(ctx context.Context, pool *pgxpool.Pool, carID int64, c scanCounts) error {
	_, err := pool.Exec(ctx, `
		INSERT INTO ingest_state (car_id, last_scan_completed_at, clips_processed, clips_skipped, clips_errored, track_points_written, updated_at)
		VALUES ($1, now(), $2, $3, $4, $5, now())
		ON CONFLICT (car_id) DO UPDATE
		  SET last_scan_completed_at = now(),
		      clips_processed        = EXCLUDED.clips_processed,
		      clips_skipped          = EXCLUDED.clips_skipped,
		      clips_errored          = EXCLUDED.clips_errored,
		      track_points_written   = EXCLUDED.track_points_written,
		      updated_at             = now()`,
		carID, c.processed, c.skipped, c.errored, c.trackPoints,
	)
	return err
}

// pruneMissing deletes the car's segments at paths (files no longer on disk),
// then clips left with no segments, then events whose folder is not in
// keepFolders and that have no clips left. Track points go with their segments
// (ON DELETE CASCADE). It returns what it deleted, including the folders of the
// deleted events.
func pruneMissing(ctx context.Context, pool *pgxpool.Pool, carID int64, paths, keepFolders []string) (n pruneCounts, folders []string, err error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return n, nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	tag, err := tx.Exec(ctx, `
		DELETE FROM segments s USING clips c
		WHERE s.clip_id = c.id AND c.car_id = $1 AND s.rel_path = ANY($2)`,
		carID, paths)
	if err != nil {
		return n, nil, err
	}
	n.segments = tag.RowsAffected()

	tag, err = tx.Exec(ctx, `
		DELETE FROM clips c
		WHERE c.car_id = $1 AND NOT EXISTS (SELECT 1 FROM segments s WHERE s.clip_id = c.id)`,
		carID)
	if err != nil {
		return n, nil, err
	}
	n.clips = tag.RowsAffected()

	rows, err := tx.Query(ctx, `
		DELETE FROM events e
		WHERE e.car_id = $1 AND e.folder_rel_path <> ALL($2)
		  AND NOT EXISTS (SELECT 1 FROM clips c WHERE c.event_id = e.id)
		RETURNING e.folder_rel_path`,
		carID, keepFolders)
	if err != nil {
		return n, nil, err
	}
	folders, err = pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return n, nil, err
	}
	n.events = int64(len(folders))
	return n, folders, tx.Commit(ctx)
}

type pruneCounts struct{ segments, clips, events int64 }

// updateCarHW updates only the hw_generation when it has changed.
func updateCarHW(ctx context.Context, pool *pgxpool.Pool, carID int64, hwGen string) error {
	_, err := pool.Exec(ctx, `
		UPDATE cars SET hw_generation = $2
		WHERE id = $1 AND (hw_generation IS DISTINCT FROM $2)`,
		carID, hwGen,
	)
	return err
}

// eventRow is one event folder's row, ready to upsert.
type eventRow struct {
	folder eventFolder
	ev     *parsedEvent
	thumb  *string // thumb.png rel path, if present
}

// fingerprint is a hash of the row's content, so an unchanged row need not be
// sent again.
func (r eventRow) fingerprint() uint64 {
	h := fnv.New64a()
	_, _ = fmt.Fprintf(h, // writing to a hash cannot fail
		"%s|%s|%s|%s|%s|%s|%s|%s|%s|%s",
		r.folder.kind, r.folder.folderTS.Format(time.RFC3339Nano), r.ev.EventTS.Format(time.RFC3339Nano),
		r.ev.City, optional(r.ev.EstLat), optional(r.ev.EstLon), r.ev.Reason, r.ev.Camera,
		optional(r.thumb), r.ev.Raw)
	return h.Sum64()
}

// optional formats p's value, or "-" for nil.
func optional[T any](p *T) string {
	if p == nil {
		return "-"
	}
	return fmt.Sprint(*p)
}

// loadEventIDs returns the ids of the car's event rows, keyed by folder rel
// path.
func loadEventIDs(ctx context.Context, pool *pgxpool.Pool, carID int64) (map[string]int64, error) {
	rows, err := pool.Query(ctx, `SELECT folder_rel_path, id FROM events WHERE car_id = $1`, carID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := map[string]int64{}
	for rows.Next() {
		var rel string
		var id int64
		if err := rows.Scan(&rel, &id); err != nil {
			return nil, err
		}
		ids[rel] = id
	}
	return ids, rows.Err()
}

// upsertEvents upserts rows in one round trip and records their ids in ids. A
// row whose content is unchanged is not rewritten, so its id must already be
// in ids (see loadEventIDs).
func upsertEvents(ctx context.Context, pool *pgxpool.Pool, carID int64, rows []eventRow, ids map[string]int64) error {
	if len(rows) == 0 {
		return nil
	}
	b := &pgx.Batch{}
	for _, r := range rows {
		b.Queue(`
			INSERT INTO events (car_id, event_ts, folder_ts, kind, city, est_lat, est_lon, reason, camera, folder_rel_path, thumb_rel_path, raw)
			VALUES ($1, $2, $3, $4, NULLIF($5,''), $6, $7, NULLIF($8,''), NULLIF($9,''), $10, $11, $12::jsonb)
			ON CONFLICT (folder_rel_path) DO UPDATE
			  SET event_ts       = EXCLUDED.event_ts,
			      city           = EXCLUDED.city,
			      est_lat        = EXCLUDED.est_lat,
			      est_lon        = EXCLUDED.est_lon,
			      reason         = EXCLUDED.reason,
			      camera         = EXCLUDED.camera,
			      thumb_rel_path = EXCLUDED.thumb_rel_path,
			      raw            = EXCLUDED.raw
			  WHERE (events.event_ts, events.city, events.est_lat, events.est_lon, events.reason,
			         events.camera, events.thumb_rel_path, events.raw)
			    IS DISTINCT FROM
			        (EXCLUDED.event_ts, EXCLUDED.city, EXCLUDED.est_lat, EXCLUDED.est_lon, EXCLUDED.reason,
			         EXCLUDED.camera, EXCLUDED.thumb_rel_path, EXCLUDED.raw)
			RETURNING id`,
			carID, r.ev.EventTS, r.folder.folderTS, string(r.folder.kind),
			r.ev.City, r.ev.EstLat, r.ev.EstLon, r.ev.Reason, r.ev.Camera,
			r.folder.relPath, r.thumb, string(r.ev.Raw),
		)
	}
	br := pool.SendBatch(ctx, b)
	defer func() { _ = br.Close() }()
	for _, r := range rows {
		var id int64
		err := br.QueryRow().Scan(&id)
		switch {
		case err == nil:
			ids[r.folder.relPath] = id
		case errors.Is(err, pgx.ErrNoRows):
			// Unchanged in the database, so it was there when ids was loaded.
			if _, ok := ids[r.folder.relPath]; !ok {
				return fmt.Errorf("upsert event %s: unchanged row has no known id", r.folder.relPath)
			}
		default:
			return fmt.Errorf("upsert event %s: %w", r.folder.relPath, err)
		}
	}
	return br.Close()
}

// upsertClip upserts a clip row and returns its id.
func upsertClip(ctx context.Context, tx pgx.Tx, carID int64, eventID *int64, kind ClipKind, clipTS time.Time) (int64, error) {
	var id int64
	err := tx.QueryRow(ctx, `
		INSERT INTO clips (car_id, event_id, kind, clip_ts)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (car_id, kind, event_id, clip_ts) DO UPDATE
		  SET car_id = EXCLUDED.car_id
		RETURNING id`,
		carID, eventID, string(kind), clipTS,
	).Scan(&id)
	return id, err
}

// upsertSegment upserts a segment row and returns its id.
func upsertSegment(ctx context.Context, tx pgx.Tx, clipID int64, camera, relPath string, size int64, mtime time.Time) (int64, error) {
	var id int64
	err := tx.QueryRow(ctx, `
		INSERT INTO segments (clip_id, camera, rel_path, size_bytes, file_mtime)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (rel_path) DO UPDATE
		  SET size_bytes = EXCLUDED.size_bytes,
		      file_mtime = EXCLUDED.file_mtime
		RETURNING id`,
		clipID, camera, relPath, size, mtime,
	).Scan(&id)
	return id, err
}

// updateSegmentSEI records SEI extraction provenance and has_sei on a segment.
func updateSegmentSEI(ctx context.Context, tx pgx.Tx, segID int64, hasSEI bool, rateHz float32, version int32) error {
	_, err := tx.Exec(ctx, `
		UPDATE segments
		SET has_sei               = $2,
		    sei_rate_hz           = $3,
		    sei_extractor_version = $4,
		    sei_processed_at      = now()
		WHERE id = $1`,
		segID, hasSEI, rateHz, version,
	)
	return err
}

// updateSegmentHasSEI records only the has_sei flag (for non-representative cameras).
func updateSegmentHasSEI(ctx context.Context, tx pgx.Tx, segID int64, hasSEI bool) error {
	_, err := tx.Exec(ctx, `
		UPDATE segments SET has_sei = $2 WHERE id = $1`,
		segID, hasSEI,
	)
	return err
}

// updateClipDerived sets the derived lat/lon/has_sei/duration_s on a clip.
func updateClipDerived(ctx context.Context, tx pgx.Tx, clipID int64, lat, lon *float64, hasSEI bool, durationS *float32) error {
	_, err := tx.Exec(ctx, `
		UPDATE clips
		SET lat        = $2,
		    lon        = $3,
		    has_sei    = $4,
		    duration_s = $5
		WHERE id = $1`,
		clipID, lat, lon, hasSEI, durationS,
	)
	return err
}

// replaceTrackPoints replaces a clip's track with rows (from segment segID)
// using pgx CopyFrom. A clip's track comes from one representative file, but
// which file that is can change (the back camera can land before the front
// one), so every point of the clip is deleted, not just segID's.
func replaceTrackPoints(ctx context.Context, tx pgx.Tx, carID, clipID, segID int64, rows []trackPointRow) error {
	if _, err := tx.Exec(ctx, `DELETE FROM track_points WHERE clip_id = $1`, clipID); err != nil {
		return err
	}
	if len(rows) == 0 {
		return nil
	}
	cols := []string{
		"car_id", "clip_id", "segment_id", "ts",
		"lat", "lon", "speed_mps", "heading_deg",
		"gear", "autopilot",
		"blinker_left", "blinker_right", "brake_applied",
		"accelerator_pedal_position", "steering_wheel_angle",
		"accel_x", "accel_y", "accel_z", "sei_version",
	}
	source := pgx.CopyFromSlice(len(rows), func(i int) ([]any, error) {
		r := rows[i]
		return []any{
			carID, clipID, segID, r.ts,
			r.lat, r.lon, r.speedMPS, r.headingDeg,
			r.gear, r.autopilot,
			r.blinkerLeft, r.blinkerRight, r.brakeApplied,
			r.acceleratorPedalPos, r.steeringWheelAngle,
			r.accelX, r.accelY, r.accelZ, r.seiVersion,
		}, nil
	})
	_, err := tx.CopyFrom(ctx, pgx.Identifier{"track_points"}, cols, source)
	return err
}

// trackPointRow holds one downsampled SEI sample ready for DB insertion.
type trackPointRow struct {
	ts                  time.Time
	lat                 float64
	lon                 float64
	speedMPS            float32
	headingDeg          float64
	gear                int16
	autopilot           int16
	blinkerLeft         bool
	blinkerRight        bool
	brakeApplied        bool
	acceleratorPedalPos float32
	steeringWheelAngle  float32
	accelX              float64
	accelY              float64
	accelZ              float64
	seiVersion          int32
}
