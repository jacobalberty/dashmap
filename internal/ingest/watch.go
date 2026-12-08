package ingest

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jacobalberty/dashmap/internal/config"
)

// maxWatchDelay caps how long a steady stream of events (a long rsync) can hold
// off ingest: whatever has landed by then is ingested while the rest arrives.
const maxWatchDelay = 5 * time.Minute

// Failed work is retried after retryMin, doubling up to retryMax while it keeps
// failing. Without a periodic rescan nothing else would pick it up again.
// Variables so tests can shorten them.
var (
	retryMin = time.Minute
	retryMax = 30 * time.Minute
)

var errWatcherClosed = errors.New("file watcher closed")

// errNeedsRebuild means the watcher's idea of the tree's paths may be stale (a
// watched directory moved, or events were dropped), so it must be rebuilt.
var errNeedsRebuild = errors.New("watched directory moved")

// layoutDirs are the TeslaCam directories footage lands in.
var layoutDirs = map[string]ClipKind{
	"RecentClips": KindRecent,
	"SavedClips":  KindSaved,
	"SentryClips": KindSentry,
}

// dirtySet is what has changed in the footage tree since the last scan.
type dirtySet struct {
	full      bool                   // rescan the whole tree
	events    map[string]eventFolder // event folders to re-ingest, keyed by absPath
	recentDir string                 // the RecentClips directory, set along with recent
	recent    map[string]bool        // RecentClips file names that appeared or changed
}

func newDirtySet() *dirtySet {
	return &dirtySet{events: map[string]eventFolder{}, recent: map[string]bool{}}
}

func fullScan() *dirtySet {
	d := newDirtySet()
	d.full = true
	return d
}

// merge adds o's work to d.
func (d *dirtySet) merge(o *dirtySet) {
	d.full = d.full || o.full
	maps.Copy(d.events, o.events)
	for name := range o.recent {
		d.addRecent(o.recentDir, name)
	}
}

// addRecent records a RecentClips file name. Names only mean something in
// one directory, so if the set already names files in another (the layout
// moved, e.g. RecentClips into TeslaCam/), it falls back to a full scan
// rather than looking for one directory's files in the other.
func (d *dirtySet) addRecent(dir, name string) {
	if len(d.recent) > 0 && d.recentDir != dir {
		d.full = true
	}
	d.recentDir = dir
	d.recent[name] = true
}

func (d *dirtySet) empty() bool {
	return !d.full && len(d.events) == 0 && len(d.recent) == 0
}

// scope describes the set for logs.
func (d *dirtySet) scope() string {
	if d.full {
		return "full"
	}
	return fmt.Sprintf("%d event folders, %d recent files", len(d.events), len(d.recent))
}

// runDirtyScan ingests only the event folders and RecentClips clips in d, and
// returns the part of d that failed.
func runDirtyScan(ctx context.Context, cfg *config.Config, pool *pgxpool.Pool, carID int64, d *dirtySet) (scanCounts, *dirtySet, error) {
	events := make([]eventFolder, 0, len(d.events))
	for _, ef := range d.events {
		// Drop folders removed again since the event. One that cannot be
		// checked is kept: ingesting it fails and so queues a retry.
		if ok, err := statDir(ef.absPath); ok || err != nil {
			events = append(events, ef)
		}
	}
	sort.Slice(events, func(i, j int) bool { return events[i].absPath < events[j].absPath })

	t := scanTarget{events: events}
	if len(d.recent) > 0 {
		t.recentAbs = d.recentDir
		t.recentNames = d.recent
	}
	return ingestFolders(ctx, cfg, pool, carID, t)
}

// treeWatcher watches every directory footage can land in. inotify is not
// recursive, so each level of the tree needs its own watch.
type treeWatcher struct {
	w         *fsnotify.Watcher
	videoRoot string
	root      string // detectRoot(videoRoot) as of the last watchAll
}

func newTreeWatcher(videoRoot string) (*treeWatcher, error) {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	// Event paths come back cleaned, so a trailing slash on VIDEO_ROOT would
	// stop them matching it.
	tw := &treeWatcher{w: w, videoRoot: filepath.Clean(videoRoot)}
	if err := tw.watchAll(); err != nil {
		_ = w.Close()
		return nil, err
	}
	return tw, nil
}

func (tw *treeWatcher) close() error { return tw.w.Close() }

// watchAll (re)detects the layout root and watches VIDEO_ROOT, its TeslaCam
// subdirectory, the clip directories and every event folder. Adding a watch
// that already exists is harmless.
//
// Each directory is watched before its children are listed, so a child created
// in between is either listed here or reported as an event, never neither.
func (tw *treeWatcher) watchAll() error {
	// VIDEO_ROOT itself must be watchable: without that watch nothing would
	// notice the footage tree appearing later.
	if err := tw.w.Add(tw.videoRoot); err != nil {
		return fmt.Errorf("watch %s: %w", tw.videoRoot, err)
	}
	n := 1
	addIfDir := func(p string) error {
		ok, err := statDir(p)
		if err != nil {
			return fmt.Errorf("check %s: %w", p, err)
		}
		if !ok {
			return nil
		}
		n++
		return tw.add(p)
	}
	if err := addIfDir(filepath.Join(tw.videoRoot, "TeslaCam")); err != nil {
		return err
	}
	tw.root = detectRoot(tw.videoRoot)
	for name := range layoutDirs {
		if err := addIfDir(filepath.Join(tw.root, name)); err != nil {
			return err
		}
	}
	f, err := walkFolders(tw.root, tw.videoRoot)
	if err != nil {
		return err
	}
	// Entries that could not be checked may be event folders, so try to watch
	// them too: if that fails as well, coverage is incomplete.
	for _, ef := range append(f.events, f.unreadable...) {
		n++
		if err := tw.add(ef.absPath); err != nil {
			return err
		}
	}
	slog.Info("ingest: watching footage tree", "root", tw.root, "dirs", n)
	return nil
}

// add watches dir. A directory that is already gone again is not an error:
// there is nothing left in it to miss.
func (tw *treeWatcher) add(dir string) error {
	if err := tw.w.Add(dir); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("watch %s: %w", dir, err)
	}
	return nil
}

// classify records what ev means for ingest in d, and reports whether it was
// relevant at all (so irrelevant events do not hold off a pending scan). An
// error means a directory could not be watched, so coverage is incomplete.
func (tw *treeWatcher) classify(ev fsnotify.Event, d *dirtySet) (bool, error) {
	// VIDEO_ROOT going away takes its watch with it, and nothing above it is
	// watched to notice a replacement.
	if ev.Name == tw.videoRoot && (ev.Has(fsnotify.Remove) || ev.Has(fsnotify.Rename)) {
		return false, fmt.Errorf("%s was removed or renamed", tw.videoRoot)
	}
	name := filepath.Base(ev.Name)
	if strings.HasPrefix(name, ".") {
		return false, nil // rsync's in-progress temp files; the final rename is a Create
	}
	// fsnotify keeps a moved directory's descendant watches under their old
	// paths, even when they are added again at the new one, so their events
	// would no longer match the tree.
	// The caller queues the full rescan once the rebuild has succeeded, so a
	// scan cannot run in the gap before the new watches exist.
	if ev.Has(fsnotify.Rename) && tw.watchesDir(ev.Name) {
		return true, errNeedsRebuild
	}

	// A clip directory or TeslaCam appearing or disappearing at the top can
	// change the layout root (e.g. SavedClips copied into TeslaCam/ and the
	// original deleted): watch whatever is there now and rescan everything.
	parent := filepath.Dir(ev.Name)
	if parent == tw.videoRoot || parent == filepath.Join(tw.videoRoot, "TeslaCam") {
		if _, ok := layoutDirs[name]; ok || name == "TeslaCam" {
			if !ev.Has(fsnotify.Create) && !ev.Has(fsnotify.Remove) {
				return false, nil
			}
			d.full = true
			return true, tw.watchAll()
		}
	}

	// Other removals and renames away are ignored: ingest never prunes rows.
	if !ev.Has(fsnotify.Create) && !ev.Has(fsnotify.Write) {
		return false, nil
	}

	rel, err := filepath.Rel(tw.root, ev.Name)
	if err != nil {
		return false, nil
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if len(parts) < 2 || len(parts) > 3 {
		return false, nil
	}
	kind, ok := layoutDirs[parts[0]]
	if !ok {
		return false, nil
	}

	if kind == KindRecent {
		if len(parts) != 2 {
			return false, nil
		}
		d.addRecent(filepath.Join(tw.root, parts[0]), parts[1])
		return true, nil
	}

	folder := filepath.Join(tw.root, parts[0], parts[1])
	d.events[folder] = newEventFolder(kind, folder, tw.videoRoot)
	if len(parts) == 2 {
		ok, err := statDir(folder)
		if !ev.Has(fsnotify.Create) || (!ok && err == nil) {
			delete(d.events, folder)
			return false, nil
		}
		// A new event folder: watch it for the files still to come. Any that
		// landed before the watch was added are found by scanning the folder.
		// One that cannot be checked yet is treated as a folder too: if the
		// watch fails, coverage is lost; if not, its scan fails and is retried.
		return true, tw.add(folder)
	}
	return true, nil
}

// watchesDir reports whether p is (by its place in the tree) one of the
// directories watchAll watches below VIDEO_ROOT.
func (tw *treeWatcher) watchesDir(p string) bool {
	name := filepath.Base(p)
	parent := filepath.Dir(p)
	if parent == tw.videoRoot || parent == filepath.Join(tw.videoRoot, "TeslaCam") {
		if _, ok := layoutDirs[name]; ok || name == "TeslaCam" {
			return true
		}
	}
	rel, err := filepath.Rel(tw.root, p)
	if err != nil {
		return false
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	kind, ok := layoutDirs[parts[0]]
	return ok && kind != KindRecent && len(parts) == 2
}

// rebuild replaces the watcher with a fresh one and watches the tree again, so
// every watch is registered under its current path.
func (tw *treeWatcher) rebuild() error {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	old := tw.w
	tw.w = w
	_ = old.Close()
	slog.Info("ingest: rebuilding footage tree watches")
	return tw.watchAll()
}

// watchLoop runs an initial full scan, then scans whatever changed once events
// have been quiet for cfg.WatchDebounce (or after maxWatchDelay of continuous
// events), plus a full rescan every cfg.ScanInterval when that is non-zero.
// Work that fails is retried with backoff. It returns when ctx is cancelled,
// or with an error once the tree can no longer be fully watched, in which case
// the caller must fall back to polling.
func watchLoop(ctx context.Context, cfg *config.Config, tw *treeWatcher, scan func(*dirtySet) *dirtySet) error {
	var mu sync.Mutex
	pending := newDirtySet()
	kick := make(chan struct{}, 1)
	notify := func() {
		select {
		case kick <- struct{}{}:
		default:
		}
	}
	lost := make(chan error, 1)
	fail := func(err error) {
		select {
		case lost <- err:
		default:
		}
	}

	// Drain events on their own goroutine so a long scan never backs up the
	// kernel's inotify queue. This goroutine owns tw's mutable state.
	collectorCtx, stopCollector := context.WithCancel(ctx)
	collectorDone := make(chan struct{})
	defer func() {
		// The collector may replace tw.w, so it must be gone before the caller
		// closes tw.
		stopCollector()
		<-collectorDone
	}()
	go func() {
		defer close(collectorDone)
		for {
			select {
			case <-collectorCtx.Done():
				return
			case ev, ok := <-tw.w.Events:
				if !ok {
					fail(errWatcherClosed)
					return
				}
				mu.Lock()
				relevant, err := tw.classify(ev, pending)
				if errors.Is(err, errNeedsRebuild) {
					// Rebuild under the lock and only then ask for the rescan, so
					// no scan can run before the new watches are in place.
					err = tw.rebuild()
					if err == nil {
						pending.full = true
					}
				}
				mu.Unlock()
				if err != nil {
					fail(err)
					return
				}
				if relevant {
					slog.Debug("ingest: footage changed", "path", ev.Name, "op", ev.Op.String())
					notify()
				}
			case err, ok := <-tw.w.Errors:
				if !ok {
					fail(errWatcherClosed)
					return
				}
				slog.Warn("ingest: watch error", "err", err)
				if errors.Is(err, fsnotify.ErrEventOverflow) {
					// Dropped events may include new directories that still need
					// a watch, or moves that left stale paths, so rebuild the
					// watches and rescan everything.
					mu.Lock()
					err := tw.rebuild()
					if err == nil {
						pending.full = true
					}
					mu.Unlock()
					if err != nil {
						fail(err)
						return
					}
					notify()
				}
			}
		}
	}()

	retry := newRetryQueue(time.After)
	run := func(d *dirtySet, isRetry bool) {
		failed := scan(d)
		if failed == nil {
			failed = newDirtySet()
		}
		if isRetry {
			retry.retried(failed)
		} else {
			retry.add(failed)
		}
	}

	run(fullScan(), false)

	var periodic <-chan time.Time
	if cfg.ScanInterval > 0 {
		t := time.NewTicker(cfg.ScanInterval)
		defer t.Stop()
		periodic = t.C
	}

	quiet := time.NewTimer(cfg.WatchDebounce)
	quiet.Stop()
	defer quiet.Stop()
	var deadline <-chan time.Time

	flush := func(isRetry bool) {
		quiet.Stop()
		deadline = nil
		mu.Lock()
		d := pending
		pending = newDirtySet()
		mu.Unlock()
		if !d.empty() {
			run(d, isRetry)
		}
	}

	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-lost:
			return err
		case <-kick:
			quiet.Reset(cfg.WatchDebounce)
			if deadline == nil {
				deadline = time.After(maxWatchDelay)
			}
		case <-quiet.C:
			flush(false)
		case <-deadline:
			flush(false)
		case <-retry.due:
			mu.Lock()
			pending.merge(retry.take())
			mu.Unlock()
			flush(true)
		case <-periodic:
			mu.Lock()
			pending.full = true
			mu.Unlock()
			flush(false)
		}
	}
}

// retryQueue holds failed work until its retry is due. A retry that is already
// scheduled keeps its deadline when more work fails, so a stream of fresh
// failures cannot keep postponing older ones. The delay doubles each time a
// retry itself fails and resets once the queue drains.
type retryQueue struct {
	work    *dirtySet
	backoff time.Duration
	due     <-chan time.Time // nil while nothing is scheduled
	after   func(time.Duration) <-chan time.Time
}

func newRetryQueue(after func(time.Duration) <-chan time.Time) *retryQueue {
	return &retryQueue{work: newDirtySet(), after: after}
}

// add queues work that failed outside a retry.
func (q *retryQueue) add(failed *dirtySet) {
	if failed.empty() {
		if q.work.empty() && q.due == nil {
			q.backoff = 0
		}
		return
	}
	q.work.merge(failed)
	if q.due == nil {
		q.schedule(max(q.backoff, retryMin))
	}
}

// take hands over the queued work when its retry is due.
func (q *retryQueue) take() *dirtySet {
	w := q.work
	q.work = newDirtySet()
	q.due = nil
	return w
}

// retried records the outcome of a retry: what failed again is queued with
// twice the delay.
func (q *retryQueue) retried(failed *dirtySet) {
	if failed.empty() {
		q.add(failed)
		return
	}
	q.work.merge(failed)
	q.schedule(min(max(2*q.backoff, retryMin), retryMax))
}

func (q *retryQueue) schedule(d time.Duration) {
	q.backoff = d
	q.due = q.after(d)
	slog.Warn("ingest: will retry failed work", "scope", q.work.scope(), "in", d)
}
