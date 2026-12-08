package ingest

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
)

// collect drains tw's events into a dirty set until none arrive for a moment.
func collect(t *testing.T, tw *treeWatcher) *dirtySet {
	t.Helper()
	d := newDirtySet()
	for {
		select {
		case ev := <-tw.w.Events:
			tw.classify(ev, d)
		case err := <-tw.w.Errors:
			t.Fatalf("watch error: %v", err)
		case <-time.After(200 * time.Millisecond):
			return d
		}
	}
}

func mkdir(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
}

func write(t *testing.T, p string) {
	t.Helper()
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func newTestWatcher(t *testing.T, videoRoot string) *treeWatcher {
	t.Helper()
	tw, err := newTreeWatcher(videoRoot)
	if err != nil {
		t.Fatalf("newTreeWatcher: %v", err)
	}
	t.Cleanup(func() { _ = tw.close() })
	return tw
}

func TestWatch_NewEventFolder(t *testing.T) {
	root := t.TempDir()
	mkdir(t, filepath.Join(root, "SentryClips"))
	tw := newTestWatcher(t, root)

	folder := filepath.Join(root, "SentryClips", "2026-01-02_12-00-00")
	mkdir(t, folder)
	// Give the watcher a chance to add its watch on the new folder, then land
	// files the way rsync does: write a dot-temp file and rename it into place.
	d := collect(t, tw)
	tmp := filepath.Join(folder, ".2026-01-02_11-59-00-front.mp4.abc123")
	write(t, tmp)
	if err := os.Rename(tmp, filepath.Join(folder, "2026-01-02_11-59-00-front.mp4")); err != nil {
		t.Fatal(err)
	}
	d2 := collect(t, tw)

	for _, set := range []*dirtySet{d, d2} {
		if set.full {
			t.Error("full = true, want an incremental scan")
		}
		ef, ok := set.events[folder]
		if !ok {
			t.Fatalf("events = %v, want %s", set.events, folder)
		}
		if ef.kind != KindSentry || ef.relPath != "SentryClips/2026-01-02_12-00-00" {
			t.Errorf("event folder = %+v", ef)
		}
		if len(set.events) != 1 || len(set.recent) != 0 {
			t.Errorf("dirty set = %+v, want just the one folder", set)
		}
	}
}

func TestWatch_ExistingEventFolderIsWatched(t *testing.T) {
	root := t.TempDir()
	folder := filepath.Join(root, "TeslaCam", "SavedClips", "2026-01-02_12-00-00")
	mkdir(t, folder)
	tw := newTestWatcher(t, root)

	write(t, filepath.Join(folder, "event.json"))
	d := collect(t, tw)
	if _, ok := d.events[folder]; !ok || d.full {
		t.Fatalf("dirty set = %+v, want %s", d, folder)
	}
}

func TestWatch_RecentClips(t *testing.T) {
	root := t.TempDir()
	recent := filepath.Join(root, "RecentClips")
	mkdir(t, recent)
	tw := newTestWatcher(t, root)

	write(t, filepath.Join(recent, "2026-01-02_11-59-00-front.mp4"))
	write(t, filepath.Join(recent, ".2026-01-02_12-00-00-back.mp4.tmp")) // rsync temp: ignored
	d := collect(t, tw)

	if d.full || len(d.events) != 0 {
		t.Errorf("dirty set = %+v, want only recent files", d)
	}
	if d.recentDir != recent || len(d.recent) != 1 || !d.recent["2026-01-02_11-59-00-front.mp4"] {
		t.Errorf("recent = %v in %q", d.recent, d.recentDir)
	}
}

func TestWatch_LayoutAppears(t *testing.T) {
	root := t.TempDir()
	tw := newTestWatcher(t, root)

	// TeslaCam and then its clip directory appear after the worker started.
	mkdir(t, filepath.Join(root, "TeslaCam"))
	d := collect(t, tw)
	if !d.full {
		t.Error("TeslaCam appearing: full = false, want true")
	}
	mkdir(t, filepath.Join(root, "TeslaCam", "SavedClips"))
	d = collect(t, tw)
	if !d.full {
		t.Error("SavedClips appearing: full = false, want true")
	}
	if want := filepath.Join(root, "TeslaCam"); tw.root != want {
		t.Errorf("root = %q, want %q", tw.root, want)
	}

	// The new SavedClips directory is now watched too.
	folder := filepath.Join(root, "TeslaCam", "SavedClips", "2026-01-02_12-00-00")
	mkdir(t, folder)
	d = collect(t, tw)
	if _, ok := d.events[folder]; !ok || d.full {
		t.Errorf("dirty set = %+v, want %s", d, folder)
	}
}

func TestWatch_IgnoresRemovals(t *testing.T) {
	root := t.TempDir()
	recent := filepath.Join(root, "RecentClips")
	mkdir(t, recent)
	f := filepath.Join(recent, "2026-01-02_11-59-00-front.mp4")
	write(t, f)
	tw := newTestWatcher(t, root)

	if err := os.Remove(f); err != nil {
		t.Fatal(err)
	}
	if d := collect(t, tw); !d.empty() {
		t.Errorf("dirty set after removal = %+v, want empty", d)
	}
}

func TestDirtySet_ClassifyIgnoresChmod(t *testing.T) {
	root := t.TempDir()
	mkdir(t, filepath.Join(root, "RecentClips"))
	tw := newTestWatcher(t, root)
	d := newDirtySet()
	ev := fsnotify.Event{Name: filepath.Join(root, "RecentClips", "a-front.mp4"), Op: fsnotify.Chmod}
	if tw.classify(ev, d) || !d.empty() {
		t.Errorf("chmod classified as relevant: %+v", d)
	}
}
