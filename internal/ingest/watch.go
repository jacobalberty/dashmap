package ingest

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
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

// runDirtyScan ingests only the event folders and RecentClips clips in d.
func runDirtyScan(ctx context.Context, cfg *config.Config, pool *pgxpool.Pool, carID int64, d *dirtySet) (scanCounts, error) {
	events := make([]eventFolder, 0, len(d.events))
	for _, ef := range d.events {
		if isDir(ef.absPath) { // it may have been removed again since the event
			events = append(events, ef)
		}
	}
	sort.Slice(events, func(i, j int) bool { return events[i].absPath < events[j].absPath })

	var recentAbs string
	var filter func(clip) bool
	if len(d.recent) > 0 {
		recentAbs = d.recentDir
		filter = func(cl clip) bool {
			for _, s := range cl.segments {
				if d.recent[filepath.Base(s.absPath)] {
					return true
				}
			}
			return false
		}
	}
	return ingestFolders(ctx, cfg, pool, carID, events, recentAbs, filter)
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
	tw := &treeWatcher{w: w, videoRoot: videoRoot}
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
func (tw *treeWatcher) watchAll() error {
	tw.root = detectRoot(tw.videoRoot)
	dirs := []string{tw.videoRoot}
	if p := filepath.Join(tw.videoRoot, "TeslaCam"); isDir(p) {
		dirs = append(dirs, p)
	}
	for name := range layoutDirs {
		if p := filepath.Join(tw.root, name); isDir(p) {
			dirs = append(dirs, p)
		}
	}
	events, _, err := walkFolders(tw.root, tw.videoRoot)
	if err != nil {
		return err
	}
	for _, ef := range events {
		dirs = append(dirs, ef.absPath)
	}
	for _, d := range dirs {
		if err := tw.w.Add(d); err != nil {
			return fmt.Errorf("watch %s: %w", d, err)
		}
	}
	slog.Info("ingest: watching footage tree", "root", tw.root, "dirs", len(dirs))
	return nil
}

// classify records what ev means for ingest in d, and reports whether it was
// relevant at all (so irrelevant events do not hold off a pending scan).
func (tw *treeWatcher) classify(ev fsnotify.Event, d *dirtySet) bool {
	// Removals and renames away are ignored: ingest never prunes rows.
	if !ev.Has(fsnotify.Create) && !ev.Has(fsnotify.Write) {
		return false
	}
	name := filepath.Base(ev.Name)
	if strings.HasPrefix(name, ".") {
		return false // rsync's in-progress temp files; the final rename is a Create
	}

	// A clip directory or TeslaCam appearing at the top can change the layout:
	// watch whatever is there now and rescan everything.
	parent := filepath.Dir(ev.Name)
	if parent == tw.videoRoot || parent == filepath.Join(tw.videoRoot, "TeslaCam") {
		if _, ok := layoutDirs[name]; ok || name == "TeslaCam" {
			if !ev.Has(fsnotify.Create) {
				return false
			}
			if err := tw.watchAll(); err != nil {
				slog.Warn("ingest: re-watch after layout change failed", "err", err)
			}
			d.full = true
			return true
		}
	}

	rel, err := filepath.Rel(tw.root, ev.Name)
	if err != nil {
		return false
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if len(parts) < 2 || len(parts) > 3 {
		return false
	}
	kind, ok := layoutDirs[parts[0]]
	if !ok {
		return false
	}

	if kind == KindRecent {
		if len(parts) != 2 {
			return false
		}
		d.recentDir = filepath.Join(tw.root, parts[0])
		d.recent[parts[1]] = true
		return true
	}

	folder := filepath.Join(tw.root, parts[0], parts[1])
	if len(parts) == 2 {
		if !ev.Has(fsnotify.Create) || !isDir(folder) {
			return false
		}
		// A new event folder: watch it for the files still to come. Any that
		// landed before the watch was added are found by scanning the folder.
		if err := tw.w.Add(folder); err != nil {
			slog.Warn("ingest: watch event folder failed", "folder", folder, "err", err)
		}
	}
	d.events[folder] = newEventFolder(kind, folder, tw.videoRoot)
	return true
}

// watchLoop runs an initial full scan, then scans whatever changed once events
// have been quiet for cfg.WatchDebounce (or after maxWatchDelay of continuous
// events), plus a full rescan every cfg.ScanInterval when that is non-zero.
func watchLoop(ctx context.Context, cfg *config.Config, tw *treeWatcher, scan func(*dirtySet)) {
	var mu sync.Mutex
	pending := newDirtySet()
	kick := make(chan struct{}, 1)
	notify := func() {
		select {
		case kick <- struct{}{}:
		default:
		}
	}

	// Drain events on their own goroutine so a long scan never backs up the
	// kernel's inotify queue.
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case ev, ok := <-tw.w.Events:
				if !ok {
					return
				}
				mu.Lock()
				relevant := tw.classify(ev, pending)
				mu.Unlock()
				if relevant {
					slog.Debug("ingest: footage changed", "path", ev.Name, "op", ev.Op.String())
					notify()
				}
			case err, ok := <-tw.w.Errors:
				if !ok {
					return
				}
				slog.Warn("ingest: watch error", "err", err)
				if errors.Is(err, fsnotify.ErrEventOverflow) {
					// Events were dropped, so only a full rescan is safe.
					mu.Lock()
					pending.full = true
					mu.Unlock()
					notify()
				}
			}
		}
	}()

	scan(fullScan())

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

	flush := func() {
		quiet.Stop()
		deadline = nil
		mu.Lock()
		d := pending
		pending = newDirtySet()
		mu.Unlock()
		if !d.empty() {
			scan(d)
		}
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-kick:
			quiet.Reset(cfg.WatchDebounce)
			if deadline == nil {
				deadline = time.After(maxWatchDelay)
			}
		case <-quiet.C:
			flush()
		case <-deadline:
			flush()
		case <-periodic:
			mu.Lock()
			pending.full = true
			mu.Unlock()
			flush()
		}
	}
}

func isDir(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}
