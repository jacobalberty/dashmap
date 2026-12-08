package ingest

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"os"
	"path/filepath"
	"sync"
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

	watchLoop(ctx, cfg, scan)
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

type scanCounts struct {
	processed   int64 // clips whose files were (re)processed
	skipped     int64 // clips already up to date
	errored     int64 // folders or clips that failed
	trackPoints int64
	pruned      pruneCounts
}

// clipJob is one clip found by a scan.
type clipJob struct {
	kind   ClipKind
	folder string // event folder rel path; "" for RecentClips
	cl     clip
}

// scanState is what the worker remembers between scans: what the database
// holds for each segment and event, so a scan with nothing new reads and
// writes nothing in Postgres. The worker is the only writer, so it stays
// accurate; it is reloaded after a failed scan, in case a write went through
// that it does not know about.
type scanState struct {
	loaded    bool
	segments  map[string]knownSegment // by rel path
	eventIDs  map[string]int64        // by folder rel path
	eventSent map[string]uint64       // folder rel path -> fingerprint of the row last upserted
	hwGen     string                  // hardware generation last written

	loads          int // times the state was loaded from Postgres
	eventsUpserted int // event rows sent by the last scan
}

func (st *scanState) load(ctx context.Context, pool *pgxpool.Pool, carID int64) error {
	if st.loaded {
		return nil
	}
	segs, err := loadSegments(ctx, pool, carID)
	if err != nil {
		return err
	}
	ids, err := loadEventIDs(ctx, pool, carID)
	if err != nil {
		return err
	}
	st.segments, st.eventIDs, st.eventSent, st.hwGen = segs, ids, map[string]uint64{}, ""
	st.loaded = true
	st.loads++
	return nil
}

// runScan walks the whole footage tree and brings the database up to date
// with it, using and updating st. Only clips whose files are new or changed,
// or whose SEI was extracted by an older extractor, are processed; the rest
// cost nothing. It returns an error if anything could not be ingested, so the
// caller can retry.
func runScan(ctx context.Context, cfg *config.Config, pool *pgxpool.Pool, carID int64, st *scanState) (counts scanCounts, err error) {
	// After a failed database write the state may not match the database (a
	// commit can succeed yet report an error), so it is reloaded next time.
	// Filesystem errors leave it valid: reloading would only cost a full read
	// of the segments table on every retry of an unreadable folder.
	var dbFailed atomic.Bool
	defer func() {
		if dbFailed.Load() {
			st.loaded = false
		}
	}()
	if err := st.load(ctx, pool, carID); err != nil {
		return scanCounts{}, err
	}
	// A missing root (an unmounted drive) must not look like a library with
	// no footage in it.
	if ok, err := statDir(cfg.VideoRoot); err != nil || !ok {
		return scanCounts{}, fmt.Errorf("video root %q is not a readable directory (err: %v)", cfg.VideoRoot, err)
	}
	root := detectRoot(cfg.VideoRoot)
	events, recentAbs, err := walkFolders(root, cfg.VideoRoot)
	if err != nil {
		return scanCounts{}, err
	}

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

	// Walking a large tree takes a while; don't start writing if the worker
	// is shutting down.
	if err := ctx.Err(); err != nil {
		return counts, err
	}

	// Send only event rows that differ from what was last sent.
	var send []eventRow
	sent := map[string]uint64{}
	for _, r := range eventRows {
		if fp := r.fingerprint(); st.eventSent[r.folder.relPath] != fp {
			send = append(send, r)
			sent[r.folder.relPath] = fp
		}
	}
	if err := upsertEvents(ctx, pool, carID, send, st.eventIDs); err != nil && ctx.Err() == nil {
		// The batch fails as a whole, so retry row by row: one bad row must not
		// stop the clips of every other event from being ingested. Clips whose
		// event row is missing are counted as errors below.
		slog.Warn("ingest: event batch failed, retrying rows one by one", "err", err)
		for _, r := range send {
			if err := upsertEvents(ctx, pool, carID, []eventRow{r}, st.eventIDs); err != nil {
				slog.Warn("ingest: cannot upsert event", "folder", r.folder.relPath, "err", err)
				dbFailed.Store(true)
				delete(sent, r.folder.relPath)
				counts.errored++
			}
		}
	}
	maps.Copy(st.eventSent, sent)
	st.eventsUpserted = len(send)

	// Decide what needs work before starting any, so the goroutines below
	// never read st.segments while others update it.
	type work struct {
		job     clipJob
		eventID *int64
		prev    map[string]knownSegment
	}
	var todo []work
	for _, j := range jobs {
		if clipUpToDate(j.cl, st.segments, cfg.SEISampleRate) {
			counts.skipped++
			continue
		}
		w := work{job: j, prev: map[string]knownSegment{}}
		if j.folder != "" {
			id, ok := st.eventIDs[j.folder]
			if !ok {
				slog.Warn("ingest: no event row for folder", "folder", j.folder)
				counts.errored++
				continue
			}
			w.eventID = &id
		}
		for _, s := range j.cl.segments {
			if k, ok := st.segments[s.relPath]; ok {
				w.prev[s.relPath] = k
			}
		}
		todo = append(todo, w)
	}

	var mu sync.Mutex
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(cfg.IngestConcurrency)
	for _, w := range todo {
		if gctx.Err() != nil {
			break // shutting down: don't start the rest only to fail them
		}
		g.Go(func() error {
			written, tp, err := processClip(gctx, cfg, pool, carID, w.job.kind, w.eventID, w.job.cl, w.prev)
			if err != nil && gctx.Err() != nil {
				return nil // cancelled mid-clip; not a clip error
			}
			if err != nil {
				if errors.As(err, new(dbError)) {
					dbFailed.Store(true)
				}
				slog.Warn("ingest: clip error", "folder", w.job.folder, "clip_ts", w.job.cl.ts, "err", err)
				atomic.AddInt64(&counts.errored, 1)
				return nil // log-and-continue
			}
			mu.Lock()
			maps.Copy(st.segments, written)
			mu.Unlock()
			atomic.AddInt64(&counts.trackPoints, int64(tp))
			atomic.AddInt64(&counts.processed, 1)
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return counts, err
	}
	if err := ctx.Err(); err != nil {
		return counts, err
	}

	// The camera set is only complete if every folder could be read.
	if counts.errored == 0 && len(cameras) > 0 {
		if gen := hwGeneration(cameras); gen != st.hwGen {
			if err := updateCarHW(ctx, pool, carID, gen); err != nil {
				slog.Warn("ingest: updateCarHW error", "err", err)
			} else {
				st.hwGen = gen
			}
		}
	}
	if counts.errored > 0 {
		return counts, fmt.Errorf("%d folders or clips failed", counts.errored)
	}
	if cfg.PruneMissing {
		folders := make([]string, len(events))
		for i, ef := range events {
			folders[i] = ef.relPath
		}
		if err := prune(ctx, cfg, pool, carID, st, jobs, folders, &counts); err != nil {
			dbFailed.Store(true)
			return counts, fmt.Errorf("prune: %w", err)
		}
	}
	return counts, nil
}

// prune deletes the rows of footage that is no longer on disk. It runs only
// after a scan in which every folder and clip was read, so a file it does not
// see is really gone rather than unreadable. As a guard against a drive that
// is unmounted, empty or half-synced, it does nothing when the tree holds no
// footage at all, or when more than cfg.PruneMaxFraction of the car's
// segments would go.
func prune(ctx context.Context, cfg *config.Config, pool *pgxpool.Pool, carID int64, st *scanState,
	jobs []clipJob, folders []string, counts *scanCounts) error {
	seen := map[string]bool{}
	for _, j := range jobs {
		for _, s := range j.cl.segments {
			seen[s.relPath] = true
		}
	}
	var missing []string
	for p := range st.segments {
		if !seen[p] {
			missing = append(missing, p)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	if len(seen) == 0 {
		slog.Warn("ingest: footage tree is empty; not pruning", "would_prune", len(missing))
		return nil
	}
	if frac := float64(len(missing)) / float64(len(st.segments)); frac > cfg.PruneMaxFraction {
		slog.Warn("ingest: too much footage missing at once; not pruning "+
			"(raise PRUNE_MAX_FRACTION if this deletion is intended)",
			"missing", len(missing), "known", len(st.segments), "max_fraction", cfg.PruneMaxFraction)
		return nil
	}
	n, gone, err := pruneMissing(ctx, pool, carID, missing, folders)
	if err != nil {
		return err
	}
	for _, p := range missing {
		delete(st.segments, p)
	}
	for _, f := range gone {
		delete(st.eventIDs, f)
		delete(st.eventSent, f)
	}
	counts.pruned = n
	slog.Info("ingest: pruned footage no longer on disk",
		"segments", n.segments, "clips", n.clips, "events", n.events)
	return nil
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

// processClip records what is new or changed in clip cl since prev (the
// recorded state of its files) and returns the new recorded state of the files
// it wrote. The representative camera's SEI is extracted again only if that
// file is new, changed, or was extracted by an older extractor: when only
// another camera's file arrives, that file is recorded and probed and the
// clip's track is left alone. Files are read first, so the transaction only
// covers the writes.
func processClip(ctx context.Context, cfg *config.Config, pool *pgxpool.Pool, carID int64, kind ClipKind, eventID *int64,
	cl clip, prev map[string]knownSegment) (written map[string]knownSegment, trackPoints int, _ error) {
	repCamera := preferredCamera(cl.segments)
	changed := func(s segment) bool {
		k, ok := prev[s.relPath]
		return !ok || !k.matches(s)
	}
	var rep *segment
	for i := range cl.segments {
		if cl.segments[i].camera == repCamera {
			rep = &cl.segments[i]
		}
	}
	extract := rep != nil && (changed(*rep) || !prev[rep.relPath].extracted(cfg.SEISampleRate))

	// Extract SEI from the representative camera file. A file that cannot be
	// parsed (truncated or corrupt) is recorded as having no SEI: that will
	// not change unless the file does, and a changed file is processed again.
	var result *sei.Result
	if extract {
		f, err := os.Open(rep.absPath)
		if err != nil {
			return nil, 0, err
		}
		result, err = sei.Extract(f, cfg.DefaultFPS)
		_ = f.Close()
		if err != nil {
			slog.Warn("ingest: SEI extract error; recording the file as having no SEI",
				"path", rep.relPath, "err", err)
			result = nil
		}
	}

	// Probe has_sei for the other cameras' new or changed files.
	probed := map[string]bool{}
	for _, s := range cl.segments {
		if s.camera == repCamera || !changed(s) {
			continue
		}
		f, err := os.Open(s.absPath)
		if err != nil {
			return nil, 0, err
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
		return nil, 0, dbError{err}
	}
	defer func() { _ = tx.Rollback(ctx) }()

	clipID, err := upsertClip(ctx, tx, carID, eventID, kind, cl.ts)
	if err != nil {
		return nil, 0, dbError{err}
	}
	written = map[string]knownSegment{}
	rate := float32(cfg.SEISampleRate)
	version := int32(sei.ExtractorVersion)
	var repID int64
	for _, s := range cl.segments {
		isRep := s.camera == repCamera
		if (isRep && !extract) || (!isRep && !changed(s)) {
			continue // recorded as it is
		}
		id, err := upsertSegment(ctx, tx, clipID, s.camera, s.relPath, s.size, s.mtime)
		if err != nil {
			return nil, 0, dbError{err}
		}
		k := prev[s.relPath] // probing leaves the extraction provenance as it was
		k.size, k.mtimeMicro = s.size, s.mtime.UnixMicro()
		if isRep {
			repID = id
			err = updateSegmentSEI(ctx, tx, id, result != nil && result.HasSEI, rate, version)
			k.seiRateHz, k.seiVersion = rate, version
		} else {
			err = updateSegmentHasSEI(ctx, tx, id, probed[s.relPath])
		}
		if err != nil {
			return nil, 0, dbError{err}
		}
		written[s.relPath] = k
	}
	if extract {
		if err := replaceTrackPoints(ctx, tx, carID, clipID, repID, rows); err != nil {
			return nil, 0, dbError{err}
		}
		if err := updateClipDerived(ctx, tx, clipID, clipLat, clipLon, clipHasSEI, clipDur); err != nil {
			return nil, 0, dbError{err}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, 0, dbError{err}
	}
	return written, len(rows), nil
}

// validFix reports whether lat/lon is a usable GPS position. (0, 0) is what
// the car reports without a fix; NaN or out-of-range values would be stored
// and then break JSON encoding of the track in the API.
func validFix(lat, lon float64) bool {
	if lat == 0 && lon == 0 {
		return false
	}
	return math.Abs(lat) <= 90 && math.Abs(lon) <= 180 // false for NaN
}

// dbError marks a processClip failure that happened writing to the database,
// as opposed to reading the clip's files.
type dbError struct{ error }

func (e dbError) Unwrap() error { return e.error }

// maxSampleOffset bounds how far into a clip a sample's frame number may put
// it. Tesla clips are about a minute long; a sample claiming to be further in
// has a corrupt frame number, and its timestamp would be nonsense.
const maxSampleOffset = time.Hour

// downsample converts a slice of pb.SeiMetadata (in file order) into
// track_point rows at ~1/rateHz samples per second.  It uses the first sample
// in each 1/rateHz bucket that has a valid GPS fix: finite, in range, and not
// (0, 0). Wall-clock = clipTS + (frame_seq_no − firstSeq) / fps; samples whose
// frame number is before the first sample's or implausibly far after it are
// dropped.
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
		if !validFix(lat, lon) {
			continue
		}
		seq := m.GetFrameSeqNo()
		if seq < firstSeq {
			continue // unsigned subtraction would wrap to a huge offset
		}
		relSec := float64(seq-firstSeq) / fps
		if relSec > maxSampleOffset.Seconds() {
			continue
		}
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
