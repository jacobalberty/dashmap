package ingest

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path/filepath"
	"strings"
	"time"

	"github.com/fsnotify/fsnotify"

	"github.com/jacobalberty/dashmap/internal/config"
)

// The watcher is only a trigger: any change in the footage tree leads to a
// full scan, which is cheap because unchanged clips cost no writes. It never
// works out what changed from event paths, so moves and layout changes need no
// special handling, and deletions are picked up by the scan's pruning step. Each scan watches the tree afresh before
// walking it, so the watches always match what is on disk.

// maxWatchDelay caps how long a steady stream of events (a long rsync) can hold
// off a scan: whatever has landed by then is ingested while the rest arrives.
const maxWatchDelay = 5 * time.Minute

// Variables so tests can shorten them.
var (
	// pollInterval is how often to scan when the tree cannot be watched and
	// SCAN_INTERVAL is not set.
	pollInterval = 5 * time.Minute

	// A scan that fails is retried after retryMin, doubling up to retryMax
	// while it keeps failing.
	retryMin = time.Minute
	retryMax = 30 * time.Minute
)

// watchTree returns a watcher on every directory footage can land in:
// VIDEO_ROOT, its TeslaCam subdirectory, the clip directories and every event
// folder. Each directory is watched before its children are listed, so a child
// created in between is either listed or reported as an event, never neither.
func watchTree(videoRoot string) (*fsnotify.Watcher, error) {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	n := 0
	add := func(dir string) error {
		if err := w.Add(dir); err != nil {
			return fmt.Errorf("watch %s: %w", dir, err)
		}
		n++
		return nil
	}
	addIfDir := func(dir string) error {
		ok, err := statDir(dir)
		if err != nil {
			return fmt.Errorf("check %s: %w", dir, err)
		}
		if !ok {
			return nil
		}
		return add(dir)
	}

	err = func() error {
		if err := add(videoRoot); err != nil {
			return err
		}
		if err := addIfDir(filepath.Join(videoRoot, "TeslaCam")); err != nil {
			return err
		}
		root := detectRoot(videoRoot)
		for _, name := range []string{"RecentClips", "SavedClips", "SentryClips"} {
			if err := addIfDir(filepath.Join(root, name)); err != nil {
				return err
			}
		}
		events, _, err := walkFolders(root, videoRoot)
		if err != nil {
			return err
		}
		for _, ef := range events {
			// A folder deleted since it was listed needs no watch; its parent
			// is watched, so the deletion itself triggers a scan.
			if err := add(ef.absPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
		return nil
	}()
	if err != nil {
		_ = w.Close()
		return nil, err
	}
	slog.Debug("ingest: watching footage tree", "dirs", n)
	return w, nil
}

// relevant reports whether ev could mean new or changed footage.
func relevant(ev fsnotify.Event) bool {
	if ev.Op == fsnotify.Chmod {
		return false
	}
	// rsync writes dot-prefixed temp files and renames them into place; the
	// rename shows up as a Create of the real name.
	return !strings.HasPrefix(filepath.Base(ev.Name), ".")
}

// forward turns w's events into kicks until w is closed. Errors kick too: an
// overflow means events were dropped, and a scan catches up on them.
func forward(w *fsnotify.Watcher, kick func()) {
	for {
		select {
		case ev, ok := <-w.Events:
			if !ok {
				return
			}
			if relevant(ev) {
				slog.Debug("ingest: footage changed", "path", ev.Name, "op", ev.Op.String())
				kick()
			}
		case err, ok := <-w.Errors:
			if !ok {
				return
			}
			slog.Warn("ingest: watch error; rescanning", "err", err)
			kick()
		}
	}
}

// watchLoop runs scan now and then again whenever it is due, until ctx is
// cancelled. With cfg.Watch, each run first watches the tree afresh, and a run
// is due once events have been quiet for cfg.WatchDebounce (or after
// maxWatchDelay of continuous events). A run is also due every cfg.ScanInterval
// if set, every pollInterval while the tree cannot be watched, and after a
// backoff when scan fails.
func watchLoop(ctx context.Context, cfg *config.Config, scan func() error) {
	kicks := make(chan struct{}, 1)
	kick := func() {
		select {
		case kicks <- struct{}{}:
		default:
		}
	}

	var w *fsnotify.Watcher
	defer func() {
		if w != nil {
			_ = w.Close()
		}
	}()
	quiet := time.NewTimer(cfg.WatchDebounce)
	quiet.Stop()
	defer quiet.Stop()
	var deadline <-chan time.Time
	var backoff time.Duration

	// run scans once and returns when the next scan is due without events.
	run := func() <-chan time.Time {
		quiet.Stop()
		deadline = nil

		if cfg.Watch {
			// Watch the new tree before dropping the old watches, so there is
			// no moment when nothing is watched.
			nw, err := watchTree(cfg.VideoRoot)
			if err != nil {
				slog.Warn("ingest: cannot watch footage tree, polling until it can be "+
					"(if this is ENOSPC, raise fs.inotify.max_user_watches)", "err", err)
			} else {
				go forward(nw, kick)
			}
			if w != nil {
				_ = w.Close()
			}
			w = nw
		}

		var wait time.Duration
		if err := scan(); err != nil {
			backoff = min(max(2*backoff, retryMin), retryMax)
			wait = backoff
			slog.Warn("ingest: scan incomplete, will retry", "in", backoff, "err", err)
		} else {
			backoff = 0
		}
		interval := cfg.ScanInterval
		if w == nil && interval <= 0 {
			interval = pollInterval
		}
		if interval > 0 && (wait == 0 || interval < wait) {
			wait = interval
		}
		if wait == 0 {
			return nil
		}
		return time.After(wait)
	}

	due := run()
	for {
		select {
		case <-ctx.Done():
			return
		case <-kicks:
			quiet.Reset(cfg.WatchDebounce)
			if deadline == nil {
				deadline = time.After(maxWatchDelay)
			}
		case <-quiet.C:
			due = run()
		case <-deadline:
			due = run()
		case <-due:
			due = run()
		}
	}
}
