package ingest

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"sync"
	"sync/atomic"

	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/errgroup"

	"github.com/jacobalberty/dashmap/internal/config"
)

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

// dbError marks a processClip failure that happened writing to the database,
// as opposed to reading the clip's files.
type dbError struct{ error }

func (e dbError) Unwrap() error { return e.error }

// scanTree is what a scan found on disk.
type scanTree struct {
	events    []eventFolder
	eventRows []eventRow      // one per readable event folder
	jobs      []clipJob       // every clip, up to date or not
	cameras   map[string]bool // camera names seen, for the hardware generation
	errored   int64           // folders that could not be read
}

// clipWork is one clip that needs processing, with what it needs.
type clipWork struct {
	job     clipJob
	plan    clipPlan
	eventID *int64
	prev    map[string]knownSegment // the files' recorded state
}

// runScan walks the whole footage tree and brings the database up to date
// with it, using and updating st. Only clips whose files are new or changed,
// or whose SEI was extracted by an older extractor, are processed; the rest
// cost nothing. It returns an error if anything could not be ingested, so the
// caller can retry.
//
// A scan runs in stages: discover what is on disk, sync the event rows, plan
// which clips need work, process them in parallel, then record the hardware
// generation and prune what is gone.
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
	tree, err := discover(cfg.VideoRoot)
	if err != nil {
		return scanCounts{}, err
	}
	counts.errored = tree.errored

	// Walking a large tree takes a while; don't start writing if the worker
	// is shutting down.
	if err := ctx.Err(); err != nil {
		return counts, err
	}
	if n := syncEvents(ctx, pool, carID, st, tree.eventRows); n > 0 {
		dbFailed.Store(true)
		counts.errored += n
	}
	todo := planWork(cfg, st, tree.jobs, &counts)
	if processAll(ctx, cfg, pool, carID, st, todo, &counts) {
		dbFailed.Store(true)
	}
	if err := ctx.Err(); err != nil {
		return counts, err
	}

	// The camera set is only complete if every folder could be read.
	if counts.errored == 0 && len(tree.cameras) > 0 {
		if gen := hwGeneration(tree.cameras); gen != st.hwGen {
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
		folders := make([]string, len(tree.events))
		for i, ef := range tree.events {
			folders[i] = ef.relPath
		}
		if err := prune(ctx, cfg, pool, carID, st, tree.jobs, folders, &counts); err != nil {
			dbFailed.Store(true)
			return counts, fmt.Errorf("prune: %w", err)
		}
	}
	return counts, nil
}

// discover walks the footage tree under videoRoot: every event folder (with
// its event row) and RecentClips, grouped into clips. A folder that cannot be
// read is logged and counted, and the walk goes on.
func discover(videoRoot string) (scanTree, error) {
	t := scanTree{cameras: map[string]bool{}}
	var err error
	var recentAbs string
	t.events, recentAbs, err = walkFolders(detectRoot(videoRoot), videoRoot)
	if err != nil {
		return t, err
	}
	for _, ef := range t.events {
		segs, cams, err := readSegments(ef.absPath, videoRoot)
		if err != nil {
			slog.Warn("ingest: cannot read event folder", "folder", ef.relPath, "err", err)
			t.errored++
			continue
		}
		maps.Copy(t.cameras, cams)
		t.eventRows = append(t.eventRows, readEventRow(ef, videoRoot))
		for _, cl := range groupClips(segs) {
			t.jobs = append(t.jobs, clipJob{kind: ef.kind, folder: ef.relPath, cl: cl})
		}
	}
	if recentAbs != "" {
		segs, cams, err := readSegments(recentAbs, videoRoot)
		if err != nil {
			slog.Warn("ingest: cannot read RecentClips", "err", err)
			t.errored++
		} else {
			maps.Copy(t.cameras, cams)
			for _, cl := range groupClips(segs) {
				t.jobs = append(t.jobs, clipJob{kind: KindRecent, cl: cl})
			}
		}
	}
	return t, nil
}

// syncEvents upserts the event rows that differ from what was last sent, and
// records their ids in st. It returns how many rows could not be written.
func syncEvents(ctx context.Context, pool *pgxpool.Pool, carID int64, st *scanState, rows []eventRow) (failed int64) {
	var send []eventRow
	sent := map[string]uint64{}
	for _, r := range rows {
		if fp := r.fingerprint(); st.eventSent[r.folder.relPath] != fp {
			send = append(send, r)
			sent[r.folder.relPath] = fp
		}
	}
	if err := upsertEvents(ctx, pool, carID, send, st.eventIDs); err != nil && ctx.Err() == nil {
		// The batch fails as a whole, so retry row by row: one bad row must not
		// stop the clips of every other event from being ingested. Clips whose
		// event row is missing are counted as errors by planWork.
		slog.Warn("ingest: event batch failed, retrying rows one by one", "err", err)
		for _, r := range send {
			if err := upsertEvents(ctx, pool, carID, []eventRow{r}, st.eventIDs); err != nil {
				slog.Warn("ingest: cannot upsert event", "folder", r.folder.relPath, "err", err)
				delete(sent, r.folder.relPath)
				failed++
			}
		}
	}
	maps.Copy(st.eventSent, sent)
	st.eventsUpserted = len(send)
	return failed
}

// planWork plans every clip and returns those that need processing, counting
// the skipped ones and those whose event row is missing. Everything is
// decided before processing starts, so the workers never read st.segments
// while others update it.
func planWork(cfg *config.Config, st *scanState, jobs []clipJob, counts *scanCounts) []clipWork {
	var todo []clipWork
	for _, j := range jobs {
		plan := planClip(j.cl, st.segments, cfg.SEISampleRate)
		if plan.upToDate() {
			counts.skipped++
			continue
		}
		w := clipWork{job: j, plan: plan, prev: map[string]knownSegment{}}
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
	return todo
}

// processAll processes todo with cfg.IngestConcurrency workers, merging what
// each wrote into st.segments. A clip that fails is logged and counted, and
// the rest go on. It reports whether any failure was a database write.
func processAll(ctx context.Context, cfg *config.Config, pool *pgxpool.Pool, carID int64, st *scanState,
	todo []clipWork, counts *scanCounts) (dbFailed bool) {
	var mu sync.Mutex
	var anyDBFailure atomic.Bool
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(cfg.IngestConcurrency)
	for _, w := range todo {
		if gctx.Err() != nil {
			break // shutting down: don't start the rest only to fail them
		}
		g.Go(func() error {
			written, tp, err := processClip(gctx, cfg, pool, carID, w.job.kind, w.eventID, w.job.cl, w.plan, w.prev)
			if err != nil && gctx.Err() != nil {
				return nil // cancelled mid-clip; not a clip error
			}
			if err != nil {
				if errors.As(err, new(dbError)) {
					anyDBFailure.Store(true)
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
	_ = g.Wait() // the workers never return an error
	return anyDBFailure.Load()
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
