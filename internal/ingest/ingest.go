package ingest

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jacobalberty/dashmap/internal/config"
	"github.com/jacobalberty/dashmap/internal/pb"
	"github.com/jacobalberty/dashmap/internal/sei"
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
func Run(ctx context.Context, cfg *config.Config, pool *pgxpool.Pool) {
	slog.Info("ingest worker started",
		"video_root", cfg.VideoRoot,
		"watch", cfg.Watch,
		"scan_interval", cfg.ScanInterval,
		"concurrency", cfg.IngestConcurrency,
	)

	carID, err := upsertCar(ctx, pool, cfg.CarKey, cfg.CarDisplayName, "")
	if err != nil {
		slog.Error("ingest: upsert car failed", "err", err)
		return
	}

	go heartbeat(ctx, pool, carID)

	scan := func() error {
		slog.Info("ingest: scan started")
		if err := markScanStarted(ctx, pool, carID); err != nil {
			slog.Warn("ingest: mark scan started failed", "err", err)
		}
		start := time.Now()
		n, err := runScan(ctx, cfg, pool, carID)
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
		)
		return err
	}

	watchLoop(ctx, cfg, scan)
	slog.Info("ingest worker stopped")
}

// heartbeat records every config.WorkerHeartbeat that the worker is alive, so
// the UI can tell a quiet worker from a dead one without a scan having run.
func heartbeat(ctx context.Context, pool *pgxpool.Pool, carID int64) {
	t := time.NewTicker(config.WorkerHeartbeat)
	defer t.Stop()
	for {
		if err := touchIngestState(ctx, pool, carID); err != nil && ctx.Err() == nil {
			slog.Warn("ingest: heartbeat failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

type scanCounts struct {
	processed   int64 // clips whose files were (re)processed
	skipped     int64 // clips already up to date
	errored     int64 // folders or clips that failed
	trackPoints int64
}

// clipJob is one clip found by a scan.
type clipJob struct {
	kind   ClipKind
	folder string // event folder rel path; "" for RecentClips
	cl     clip
}

// runScan walks the whole footage tree and brings the database up to date
// with it. Only clips whose files are new or changed, or whose SEI was
// extracted by an older extractor, are processed; the rest cost no writes.
// It returns an error if anything could not be ingested, so the caller can
// retry.
func runScan(ctx context.Context, cfg *config.Config, pool *pgxpool.Pool, carID int64) (scanCounts, error) {
	root := detectRoot(cfg.VideoRoot)
	events, recentAbs, err := walkFolders(root, cfg.VideoRoot)
	if err != nil {
		return scanCounts{}, err
	}
	known, err := loadSegments(ctx, pool, carID)
	if err != nil {
		return scanCounts{}, err
	}

	var counts scanCounts
	cameras := map[string]bool{}
	var jobs []clipJob
	var eventRows []eventRow
	for _, ef := range events {
		segs, cams, err := readSegments(ef.absPath, cfg.VideoRoot)
		if err != nil {
			slog.Warn("ingest: cannot read event folder", "folder", ef.relPath, "err", err)
			counts.errored++
			continue
		}
		maps.Copy(cameras, cams)
		eventRows = append(eventRows, readEventRow(ef, cfg.VideoRoot))
		for _, cl := range groupClips(segs) {
			jobs = append(jobs, clipJob{kind: ef.kind, folder: ef.relPath, cl: cl})
		}
	}
	if recentAbs != "" {
		segs, cams, err := readSegments(recentAbs, cfg.VideoRoot)
		if err != nil {
			slog.Warn("ingest: cannot read RecentClips", "err", err)
			counts.errored++
		} else {
			maps.Copy(cameras, cams)
			for _, cl := range groupClips(segs) {
				jobs = append(jobs, clipJob{kind: KindRecent, cl: cl})
			}
		}
	}

	eventIDs, err := upsertEvents(ctx, pool, carID, eventRows)
	if err != nil {
		return counts, err
	}

	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(cfg.IngestConcurrency)
	for _, j := range jobs {
		if clipUpToDate(j.cl, known, cfg.SEISampleRate) {
			atomic.AddInt64(&counts.skipped, 1)
			continue
		}
		var eventID *int64
		if j.folder != "" {
			id, ok := eventIDs[j.folder]
			if !ok {
				slog.Warn("ingest: no event row for folder", "folder", j.folder)
				atomic.AddInt64(&counts.errored, 1)
				continue
			}
			eventID = &id
		}
		g.Go(func() error {
			tp, err := processClip(gctx, cfg, pool, carID, j.kind, eventID, j.cl)
			if err != nil {
				slog.Warn("ingest: clip error", "folder", j.folder, "clip_ts", j.cl.ts, "err", err)
				atomic.AddInt64(&counts.errored, 1)
				return nil // log-and-continue
			}
			atomic.AddInt64(&counts.trackPoints, int64(tp))
			atomic.AddInt64(&counts.processed, 1)
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return counts, err
	}

	// The camera set is only complete if every folder could be read.
	if counts.errored == 0 && len(cameras) > 0 {
		if err := updateCarHW(ctx, pool, carID, hwGeneration(cameras)); err != nil {
			slog.Warn("ingest: updateCarHW error", "err", err)
		}
	}
	if counts.errored > 0 {
		return counts, fmt.Errorf("%d folders or clips failed", counts.errored)
	}
	return counts, nil
}

// clipUpToDate reports whether the database already holds cl as it is on disk:
// every file is recorded with the same size and mtime, and the representative
// file's SEI was extracted by the current extractor at rateHz.
func clipUpToDate(cl clip, known map[string]knownSegment, rateHz float64) bool {
	rep := preferredCamera(cl.segments)
	for _, s := range cl.segments {
		k, ok := known[s.relPath]
		if !ok || !k.matches(s) {
			return false
		}
		if s.camera == rep && !k.extracted(rateHz) {
			return false
		}
	}
	return true
}

// readEventRow builds an event folder's row from its event.json and thumb.png.
// A missing or unreadable event.json gives a minimal row, so every folder has
// one.
func readEventRow(ef eventFolder, videoRoot string) eventRow {
	r := eventRow{folder: ef}
	evPath := filepath.Join(ef.absPath, "event.json")
	//nolint:gosec // G304: path is inside the operator-configured VIDEO_ROOT
	if data, err := os.ReadFile(evPath); err == nil {
		if r.ev, err = parseEventJSON(data); err != nil {
			slog.Warn("ingest: bad event.json", "path", evPath, "err", err)
			r.ev = nil
		}
	}
	if r.ev == nil {
		r.ev = &parsedEvent{EventTS: ef.folderTS, Raw: []byte("{}")}
	}
	thumbAbs := filepath.Join(ef.absPath, "thumb.png")
	if _, err := os.Stat(thumbAbs); err == nil {
		rel, _ := filepath.Rel(videoRoot, thumbAbs)
		s := filepath.ToSlash(rel)
		r.thumb = &s
	}
	return r
}

// processClip records one clip (all its camera segments) and extracts its
// track. Files are read first, so the transaction only covers the writes.
func processClip(ctx context.Context, cfg *config.Config, pool *pgxpool.Pool, carID int64, kind ClipKind, eventID *int64, cl clip) (int, error) {
	repCamera := preferredCamera(cl.segments)

	// Extract SEI from the representative camera file. A file that cannot be
	// parsed (truncated or corrupt) is recorded as having no SEI: that will
	// not change unless the file does, and a changed file is processed again.
	var result *sei.Result
	var rep *segment
	for i := range cl.segments {
		if cl.segments[i].camera == repCamera {
			rep = &cl.segments[i]
		}
	}
	if rep != nil {
		f, err := os.Open(rep.absPath)
		if err != nil {
			return 0, err
		}
		result, err = sei.Extract(f, cfg.DefaultFPS)
		_ = f.Close()
		if err != nil {
			slog.Warn("ingest: SEI extract error; recording the file as having no SEI",
				"path", rep.relPath, "err", err)
			result = nil
		}
	}

	// Probe has_sei for the other cameras.
	probed := map[string]bool{}
	for _, s := range cl.segments {
		if s.camera == repCamera {
			continue
		}
		f, err := os.Open(s.absPath)
		if err != nil {
			return 0, err
		}
		probed[s.relPath], _ = sei.Probe(f)
		_ = f.Close()
	}

	var rows []trackPointRow
	var clipLat, clipLon *float64
	var clipDur *float32
	clipHasSEI := false
	if result != nil {
		if result.DurationS > 0 {
			d := float32(result.DurationS)
			clipDur = &d
		}
		if result.HasSEI {
			rows = downsample(result.Samples, cl.ts, result.FPS, cfg.SEISampleRate)
			clipHasSEI = len(rows) > 0
			if clipHasSEI {
				clipLat = &rows[0].lat
				clipLon = &rows[0].lon
			}
		}
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	clipID, err := upsertClip(ctx, tx, carID, eventID, kind, cl.ts)
	if err != nil {
		return 0, err
	}
	var repID int64
	for _, s := range cl.segments {
		id, err := upsertSegment(ctx, tx, clipID, s.camera, s.relPath, s.size, s.mtime)
		if err != nil {
			return 0, err
		}
		if s.camera == repCamera {
			repID = id
			err = updateSegmentSEI(ctx, tx, id, result != nil && result.HasSEI,
				float32(cfg.SEISampleRate), sei.ExtractorVersion)
		} else {
			err = updateSegmentHasSEI(ctx, tx, id, probed[s.relPath])
		}
		if err != nil {
			return 0, err
		}
	}
	if rep != nil {
		if err := replaceTrackPoints(ctx, tx, carID, clipID, repID, rows); err != nil {
			return 0, err
		}
	}
	if err := updateClipDerived(ctx, tx, clipID, clipLat, clipLon, clipHasSEI, clipDur); err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return len(rows), nil
}

// downsample converts a slice of pb.SeiMetadata (in file order) into
// track_point rows at ~1/rateHz samples per second.  It uses the first sample
// in each 1/rateHz bucket that has a valid GPS fix (lat≠0 || lon≠0).
// Wall-clock = clipTS + (frame_seq_no − firstSeq) / fps.
func downsample(samples []*pb.SeiMetadata, clipTS time.Time, fps, rateHz float64) []trackPointRow {
	if len(samples) == 0 || fps <= 0 || rateHz <= 0 {
		return nil
	}
	firstSeq := samples[0].GetFrameSeqNo()
	bucketDur := 1.0 / rateHz

	seen := map[int64]bool{}
	var rows []trackPointRow
	for _, m := range samples {
		lat := m.GetLatitudeDeg()
		lon := m.GetLongitudeDeg()
		if lat == 0 && lon == 0 {
			continue
		}
		relSec := float64(m.GetFrameSeqNo()-firstSeq) / fps
		bucket := int64(math.Floor(relSec / bucketDur))
		if seen[bucket] {
			continue
		}
		seen[bucket] = true

		ts := clipTS.Add(time.Duration(relSec * float64(time.Second)))
		rows = append(rows, trackPointRow{
			ts:                  ts,
			lat:                 lat,
			lon:                 lon,
			speedMPS:            m.GetVehicleSpeedMps(),
			headingDeg:          m.GetHeadingDeg(),
			gear:                int16(m.GetGearState().Number()),      //nolint:gosec // G115: small protobuf enum/version value
			autopilot:           int16(m.GetAutopilotState().Number()), //nolint:gosec // G115: small protobuf enum/version value
			blinkerLeft:         m.GetBlinkerOnLeft(),
			blinkerRight:        m.GetBlinkerOnRight(),
			brakeApplied:        m.GetBrakeApplied(),
			acceleratorPedalPos: m.GetAcceleratorPedalPosition(),
			steeringWheelAngle:  m.GetSteeringWheelAngle(),
			accelX:              m.GetLinearAccelerationMps2X(),
			accelY:              m.GetLinearAccelerationMps2Y(),
			accelZ:              m.GetLinearAccelerationMps2Z(),
			seiVersion:          int32(m.GetVersion()), //nolint:gosec // G115: small protobuf enum/version value
		})
	}
	return rows
}
