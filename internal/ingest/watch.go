package ingest

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path/filepath"
	"strings"

	"github.com/fsnotify/fsnotify"
)

// The watcher is only a trigger: any change in the footage tree leads to a
// full scan, which is cheap because unchanged clips cost no writes. It never
// works out what changed from event paths, so moves and layout changes need no
// special handling, and deletions are picked up by the scan's pruning step. Each scan watches the tree afresh before
// walking it, so the watches always match what is on disk.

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
