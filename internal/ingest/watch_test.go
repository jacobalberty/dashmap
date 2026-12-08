package ingest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"

	"github.com/jacobalberty/dashmap/internal/config"
)

// collect drains tw's events into a dirty set until none arrive for a moment.
func collect(t *testing.T, tw *treeWatcher) *dirtySet {
	t.Helper()
	d := newDirtySet()
	for {
		select {
		case ev := <-tw.w.Events:
			if _, err := tw.classify(ev, d); err != nil {
				t.Fatalf("classify: %v", err)
			}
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
	tw := newTestWatcher(t, root+"/") // a trailing slash on VIDEO_ROOT must not matter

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
	if relevant, err := tw.classify(ev, d); relevant || err != nil || !d.empty() {
		t.Errorf("chmod classified as relevant: %+v", d)
	}
}

func TestWatch_ClassifyReportsWatchFailure(t *testing.T) {
	root := t.TempDir()
	mkdir(t, filepath.Join(root, "SavedClips"))
	tw := newTestWatcher(t, root)
	_ = tw.w.Close() // any further Add fails

	folder := filepath.Join(root, "SavedClips", "2026-01-02_12-00-00")
	mkdir(t, folder)
	d := newDirtySet()
	_, err := tw.classify(fsnotify.Event{Name: folder, Op: fsnotify.Create}, d)
	if err == nil {
		t.Fatal("classify error = nil, want the failed watch reported")
	}
	if _, ok := d.events[folder]; !ok {
		t.Error("folder not marked dirty despite the failed watch")
	}
}

// fakeScan records each dirty set watchLoop hands it and fails the ones fail
// says to.
type fakeScan struct {
	calls chan *dirtySet
	fail  func(*dirtySet) bool
}

func (f *fakeScan) scan(d *dirtySet) *dirtySet {
	f.calls <- d
	if f.fail != nil && f.fail(d) {
		return d
	}
	return newDirtySet()
}

func (f *fakeScan) next(t *testing.T) *dirtySet {
	t.Helper()
	select {
	case d := <-f.calls:
		return d
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for a scan")
		return nil
	}
}

func startWatchLoop(t *testing.T, root string, f *fakeScan) (stop func() error) {
	t.Helper()
	tw := newTestWatcher(t, root)
	cfg := &config.Config{WatchDebounce: 50 * time.Millisecond}
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() { errc <- watchLoop(ctx, cfg, tw, f.scan) }()
	t.Cleanup(cancel)
	return func() error {
		cancel()
		return <-errc
	}
}

func TestWatchLoop_RetriesFailedWork(t *testing.T) {
	oldMin, oldMax := retryMin, retryMax
	retryMin, retryMax = 50*time.Millisecond, 200*time.Millisecond
	t.Cleanup(func() { retryMin, retryMax = oldMin, oldMax })

	root := t.TempDir()
	mkdir(t, filepath.Join(root, "SentryClips"))
	failures := 1
	f := &fakeScan{calls: make(chan *dirtySet, 10), fail: func(d *dirtySet) bool {
		if d.full || failures == 0 {
			return false
		}
		failures--
		return true
	}}
	stop := startWatchLoop(t, root, f)

	if d := f.next(t); !d.full {
		t.Fatalf("first scan = %s, want the initial full scan", d.scope())
	}
	folder := filepath.Join(root, "SentryClips", "2026-01-02_12-00-00")
	mkdir(t, folder)
	for i, what := range []string{"first attempt", "retry"} {
		d := f.next(t)
		if d.full {
			t.Fatalf("%s: got a full scan, want only the initial one", what)
		}
		if _, ok := d.events[folder]; !ok {
			t.Fatalf("%s (%d): events = %v, want %s", what, i, d.events, folder)
		}
	}
	select {
	case d := <-f.calls:
		t.Fatalf("unexpected extra scan %s after a successful retry", d.scope())
	case <-time.After(300 * time.Millisecond):
	}
	if err := stop(); err != nil {
		t.Errorf("watchLoop error on cancel = %v, want nil", err)
	}
}

func TestWatchLoop_ReturnsWhenWatchIsLost(t *testing.T) {
	root := t.TempDir()
	mkdir(t, filepath.Join(root, "SavedClips"))
	tw := newTestWatcher(t, root)
	f := &fakeScan{calls: make(chan *dirtySet, 10)}
	errc := make(chan error, 1)
	go func() {
		errc <- watchLoop(context.Background(), &config.Config{WatchDebounce: time.Second}, tw, f.scan)
	}()
	f.next(t) // initial scan
	_ = tw.w.Close()
	select {
	case err := <-errc:
		if err == nil {
			t.Fatal("watchLoop error = nil, want one so the worker falls back to polling")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("watchLoop kept running after its watcher closed")
	}
}

func TestWatch_MissingRootIsAnError(t *testing.T) {
	tw, err := newTreeWatcher(filepath.Join(t.TempDir(), "not-there-yet"))
	if err == nil {
		_ = tw.close()
		t.Fatal("newTreeWatcher error = nil, want one so the worker polls until the tree exists")
	}
}

func TestWatchLoop_ReturnsWhenRootIsRemoved(t *testing.T) {
	root := filepath.Join(t.TempDir(), "footage")
	mkdir(t, filepath.Join(root, "SavedClips"))
	tw := newTestWatcher(t, root)
	f := &fakeScan{calls: make(chan *dirtySet, 10)}
	errc := make(chan error, 1)
	go func() {
		errc <- watchLoop(context.Background(), &config.Config{WatchDebounce: time.Second}, tw, f.scan)
	}()
	f.next(t) // initial scan
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-errc:
		if err == nil {
			t.Fatal("watchLoop error = nil, want one so the worker falls back to polling")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("watchLoop kept running after VIDEO_ROOT was removed")
	}
}

func TestRetryQueue(t *testing.T) {
	oldMin, oldMax := retryMin, retryMax
	retryMin, retryMax = time.Minute, 4*time.Minute
	t.Cleanup(func() { retryMin, retryMax = oldMin, oldMax })

	var scheduled []time.Duration
	q := newRetryQueue(func(d time.Duration) <-chan time.Time {
		scheduled = append(scheduled, d)
		return make(chan time.Time)
	})
	folder := func(name string) *dirtySet {
		d := newDirtySet()
		d.events[name] = eventFolder{absPath: name}
		return d
	}
	want := func(step string, delays ...time.Duration) {
		t.Helper()
		if fmt.Sprint(scheduled) != fmt.Sprint(delays) {
			t.Fatalf("%s: scheduled %v, want %v", step, scheduled, delays)
		}
	}

	q.add(newDirtySet())
	want("success schedules nothing")

	q.add(folder("a"))
	want("first failure", time.Minute)
	q.add(folder("b"))
	want("a later failure keeps the outstanding deadline", time.Minute)

	w := q.take()
	if len(w.events) != 2 || q.due != nil {
		t.Fatalf("take = %v (due %v), want both folders and nothing scheduled", w.events, q.due)
	}
	q.retried(folder("a"))
	want("failed retry doubles", time.Minute, 2*time.Minute)
	q.take()
	q.retried(folder("a"))
	q.take()
	q.retried(folder("a"))
	want("capped at retryMax", time.Minute, 2*time.Minute, 4*time.Minute, 4*time.Minute)

	q.take()
	q.retried(newDirtySet())
	q.add(folder("c"))
	want("backoff resets once the queue drains",
		time.Minute, 2*time.Minute, 4*time.Minute, 4*time.Minute, time.Minute)
}

// unreadableEventFolder creates an event folder behind a directory with no
// permissions and returns a symlink path in videoRoot/SavedClips that points to
// it, so stat'ing the link fails with EACCES rather than ENOENT.
func unreadableEventFolder(t *testing.T, videoRoot string) string {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	locked := filepath.Join(t.TempDir(), "locked")
	target := filepath.Join(locked, "2026-01-02_12-00-00")
	mkdir(t, target)
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	mkdir(t, filepath.Join(videoRoot, "SavedClips"))
	link := filepath.Join(videoRoot, "SavedClips", "2026-01-02_12-00-00")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	return link
}

func TestStatDir(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "file"))
	for _, c := range []struct {
		path string
		want bool
	}{
		{root, true},
		{filepath.Join(root, "file"), false},
		{filepath.Join(root, "missing"), false},
	} {
		if got, err := statDir(c.path); got != c.want || err != nil {
			t.Errorf("statDir(%s) = %v, %v; want %v, nil", c.path, got, err, c.want)
		}
	}
	if _, err := statDir(unreadableEventFolder(t, root)); err == nil {
		t.Error("statDir on an unreadable path: error = nil, want it reported")
	}
}

func TestWalkFolders_ListsUnreadable(t *testing.T) {
	root := t.TempDir()
	link := unreadableEventFolder(t, root)
	ok := filepath.Join(root, "SavedClips", "2026-01-03_12-00-00")
	mkdir(t, ok)

	f, err := walkFolders(root, root)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.events) != 1 || f.events[0].absPath != ok {
		t.Errorf("events = %+v, want just %s", f.events, ok)
	}
	if len(f.unreadable) != 1 || f.unreadable[0].absPath != link || f.unreadable[0].kind != KindSaved {
		t.Errorf("unreadable = %+v, want %s", f.unreadable, link)
	}
}

func TestWatch_UnreadableFolderAtStartIsAnError(t *testing.T) {
	root := t.TempDir()
	unreadableEventFolder(t, root)
	if tw, err := newTreeWatcher(root); err == nil {
		_ = tw.close()
		t.Fatal("newTreeWatcher error = nil, want one: a folder it cannot watch means incomplete coverage")
	}
}

func TestWatch_UnreadableNewFolderIsLostCoverage(t *testing.T) {
	root := t.TempDir()
	mkdir(t, filepath.Join(root, "SavedClips"))
	tw := newTestWatcher(t, root)
	link := unreadableEventFolder(t, root)

	d := newDirtySet()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev := <-tw.w.Events:
			if ev.Name != link {
				continue
			}
			if _, err := tw.classify(ev, d); err == nil {
				t.Fatal("classify error = nil, want the failed watch reported")
			}
			if _, ok := d.events[link]; !ok {
				t.Errorf("events = %v, want %s queued", d.events, link)
			}
			return
		case <-deadline:
			t.Fatal("no event for the new folder")
		}
	}
}

func TestWatch_ClassifyRenames(t *testing.T) {
	root := t.TempDir()
	mkdir(t, filepath.Join(root, "SavedClips", "2026-01-02_12-00-00"))
	mkdir(t, filepath.Join(root, "RecentClips"))
	tw := newTestWatcher(t, root)

	for _, c := range []struct {
		path    string
		rebuild bool
	}{
		{filepath.Join(root, "SavedClips", "2026-01-02_12-00-00"), true},
		{filepath.Join(root, "SavedClips"), true},
		{filepath.Join(root, "TeslaCam"), true},
		{filepath.Join(root, "RecentClips", "2026-01-02_11-59-00-front.mp4"), false},
		{filepath.Join(root, "SavedClips", "2026-01-02_12-00-00", "event.json"), false},
		{filepath.Join(root, "SavedClips", ".tmp-dir"), false},
	} {
		d := newDirtySet()
		_, err := tw.classify(fsnotify.Event{Name: c.path, Op: fsnotify.Rename}, d)
		if got := errors.Is(err, errNeedsRebuild); got != c.rebuild {
			t.Errorf("rename %s: rebuild = %v (err %v), want %v", c.path, got, err, c.rebuild)
		}
		if d.full {
			t.Errorf("rename %s: full = true, want it left to the caller until the rebuild succeeds", c.path)
		}
	}
}

// TestWatchLoop_RebuildsAfterDirectoryMove moves an existing SavedClips tree
// into TeslaCam/ and checks that footage landing in it afterwards is still
// reported under its new path.
func TestWatchLoop_RebuildsAfterDirectoryMove(t *testing.T) {
	root := t.TempDir()
	mkdir(t, filepath.Join(root, "SavedClips", "2026-01-02_12-00-00"))
	f := &fakeScan{calls: make(chan *dirtySet, 20)}
	stop := startWatchLoop(t, root, f)
	if d := f.next(t); !d.full {
		t.Fatalf("first scan = %s, want the initial full scan", d.scope())
	}

	mkdir(t, filepath.Join(root, "TeslaCam"))
	if err := os.Rename(filepath.Join(root, "SavedClips"), filepath.Join(root, "TeslaCam", "SavedClips")); err != nil {
		t.Fatal(err)
	}
	// Wait for the rescan the move triggers before landing new footage.
	for d := f.next(t); !d.full; d = f.next(t) {
	}
	time.Sleep(200 * time.Millisecond) // let any further layout events settle
	for len(f.calls) > 0 {
		<-f.calls
	}

	folder := filepath.Join(root, "TeslaCam", "SavedClips", "2026-01-02_12-00-00")
	write(t, filepath.Join(folder, "2026-01-02_11-59-00-front.mp4"))
	d := f.next(t)
	if _, ok := d.events[folder]; !ok {
		t.Fatalf("after the move: scan = %s with events %v, want %s", d.scope(), d.events, folder)
	}
	if err := stop(); err != nil {
		t.Errorf("watchLoop error = %v, want nil", err)
	}
}

// TestWatchLoop_LayoutDirectoryRemoved copies SavedClips into TeslaCam/ while
// the original exists, deletes the original, and checks that footage landing
// in the copy afterwards is seen: the removal must switch the root.
func TestWatchLoop_LayoutDirectoryRemoved(t *testing.T) {
	root := t.TempDir()
	mkdir(t, filepath.Join(root, "SavedClips", "2026-01-02_12-00-00"))
	f := &fakeScan{calls: make(chan *dirtySet, 20)}
	stop := startWatchLoop(t, root, f)
	if d := f.next(t); !d.full {
		t.Fatalf("first scan = %s, want the initial full scan", d.scope())
	}

	folder := filepath.Join(root, "TeslaCam", "SavedClips", "2026-01-03_12-00-00")
	mkdir(t, folder) // the copy; the root stays VIDEO_ROOT while the original exists
	time.Sleep(200 * time.Millisecond)
	if err := os.RemoveAll(filepath.Join(root, "SavedClips")); err != nil {
		t.Fatal(err)
	}
	waitQuiet := func() {
		for {
			select {
			case <-f.calls:
			case <-time.After(300 * time.Millisecond):
				return
			}
		}
	}
	waitQuiet()

	write(t, filepath.Join(folder, "2026-01-03_11-59-00-front.mp4"))
	d := f.next(t)
	if _, ok := d.events[folder]; !ok {
		t.Fatalf("after removing the original: scan = %s with events %v, want %s", d.scope(), d.events, folder)
	}
	if err := stop(); err != nil {
		t.Errorf("watchLoop error = %v, want nil", err)
	}
}

func TestDirtySet_MergeRecentFromAnotherDir(t *testing.T) {
	recent := func(dir, name string) *dirtySet {
		d := newDirtySet()
		d.addRecent(dir, name)
		return d
	}
	same := recent("/v/RecentClips", "a-front.mp4")
	same.merge(recent("/v/RecentClips", "b-front.mp4"))
	if same.full || len(same.recent) != 2 {
		t.Errorf("same dir: full = %v, recent = %v; want an incremental set of both", same.full, same.recent)
	}

	// A failed batch from before RecentClips moved into TeslaCam/ meets one
	// from after: the names cannot be read from either directory alone.
	moved := recent("/v/RecentClips", "a-front.mp4")
	moved.merge(recent("/v/TeslaCam/RecentClips", "b-front.mp4"))
	if !moved.full {
		t.Error("different dirs: full = false, want a full scan")
	}
}

func TestWalkFolders_SkipsHidden(t *testing.T) {
	root := t.TempDir()
	mkdir(t, filepath.Join(root, "SavedClips", ".staging"))
	ok := filepath.Join(root, "SavedClips", "2026-01-02_12-00-00")
	mkdir(t, ok)
	f, err := walkFolders(root, root)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.events) != 1 || f.events[0].absPath != ok || len(f.unreadable) != 0 {
		t.Errorf("folders = %+v, want just %s", f, ok)
	}
}

// TestWatchLoop_HiddenDirRenamed renames a pre-existing hidden staging folder
// to its final name and checks that files landing in it afterwards are
// reported under that name.
func TestWatchLoop_HiddenDirRenamed(t *testing.T) {
	root := t.TempDir()
	staging := filepath.Join(root, "SavedClips", ".staging")
	mkdir(t, staging)
	f := &fakeScan{calls: make(chan *dirtySet, 20)}
	stop := startWatchLoop(t, root, f)
	if d := f.next(t); !d.full {
		t.Fatalf("first scan = %s, want the initial full scan", d.scope())
	}

	folder := filepath.Join(root, "SavedClips", "2026-01-02_12-00-00")
	if err := os.Rename(staging, folder); err != nil {
		t.Fatal(err)
	}
	if d := f.next(t); d.full {
		t.Fatalf("after the rename: got a full scan, want the new folder")
	} else if _, ok := d.events[folder]; !ok {
		t.Fatalf("after the rename: events = %v, want %s", d.events, folder)
	}

	write(t, filepath.Join(folder, "2026-01-02_11-59-00-front.mp4"))
	d := f.next(t)
	if _, ok := d.events[folder]; !ok || len(d.events) != 1 {
		t.Fatalf("file in renamed folder: events = %v, want just %s", d.events, folder)
	}
	if err := stop(); err != nil {
		t.Errorf("watchLoop error = %v, want nil", err)
	}
}
