package ingest

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"

	"github.com/jacobalberty/dashmap/internal/config"
)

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

// unreadableEventFolder creates an event folder behind a directory with no
// permissions and returns a symlink to it in videoRoot/SavedClips, so stat'ing
// the link fails with EACCES rather than ENOENT.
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

func TestWalkFolders(t *testing.T) {
	root := t.TempDir()
	saved := filepath.Join(root, "SavedClips", "2026-01-02_12-00-00")
	sentry := filepath.Join(root, "SentryClips", "2026-01-03_08-00-00")
	mkdir(t, saved)
	mkdir(t, sentry)
	mkdir(t, filepath.Join(root, "SavedClips", ".staging"))     // hidden
	mkdir(t, filepath.Join(root, "SavedClips", "not-a-folder")) // not a timestamp
	write(t, filepath.Join(root, "SavedClips", "2026-01-04_08-00-00"))
	mkdir(t, filepath.Join(root, "RecentClips"))

	events, recent, err := walkFolders(root, root)
	if err != nil {
		t.Fatal(err)
	}
	if recent != filepath.Join(root, "RecentClips") {
		t.Errorf("recent = %q", recent)
	}
	if len(events) != 2 || events[0].absPath != saved || events[1].absPath != sentry {
		t.Fatalf("events = %+v, want just %s and %s", events, saved, sentry)
	}
	want := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	if e := events[0]; e.kind != KindSaved || e.relPath != "SavedClips/2026-01-02_12-00-00" || !e.folderTS.Equal(want) {
		t.Errorf("events[0] = %+v", e)
	}
}

func TestWalkFolders_ListsUnreadable(t *testing.T) {
	root := t.TempDir()
	link := unreadableEventFolder(t, root)
	events, _, err := walkFolders(root, root)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].absPath != link {
		t.Errorf("events = %+v, want the unreadable %s listed so reading it fails", events, link)
	}
}

func TestWatchTree(t *testing.T) {
	root := t.TempDir()
	folder := filepath.Join(root, "TeslaCam", "SavedClips", "2026-01-02_12-00-00")
	mkdir(t, folder)
	w, err := watchTree(root + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = w.Close() }()
	got := map[string]bool{}
	for _, p := range w.WatchList() {
		got[filepath.Clean(p)] = true
	}
	for _, p := range []string{root, filepath.Join(root, "TeslaCam"), filepath.Dir(folder), folder} {
		if !got[p] {
			t.Errorf("not watching %s; watching %v", p, w.WatchList())
		}
	}

	if _, err := watchTree(filepath.Join(root, "missing")); err == nil {
		t.Error("missing VIDEO_ROOT: error = nil, want one so the worker polls")
	}
}

func TestWatchTree_UnreadableFolderIsAnError(t *testing.T) {
	root := t.TempDir()
	unreadableEventFolder(t, root)
	if w, err := watchTree(root); err == nil {
		_ = w.Close()
		t.Fatal("error = nil, want one: a folder it cannot watch means incomplete coverage")
	}
}

func TestRelevant(t *testing.T) {
	for _, c := range []struct {
		ev   fsnotify.Event
		want bool
	}{
		{fsnotify.Event{Name: "/v/SavedClips/2026-01-02_12-00-00", Op: fsnotify.Create}, true},
		{fsnotify.Event{Name: "/v/RecentClips/a-front.mp4", Op: fsnotify.Write}, true},
		{fsnotify.Event{Name: "/v/SavedClips", Op: fsnotify.Remove}, true},
		{fsnotify.Event{Name: "/v/SavedClips/x", Op: fsnotify.Rename}, true},
		{fsnotify.Event{Name: "/v/RecentClips/a-front.mp4", Op: fsnotify.Chmod}, false},
		{fsnotify.Event{Name: "/v/RecentClips/.a-front.mp4.Xy12", Op: fsnotify.Write}, false},
	} {
		if got := relevant(c.ev); got != c.want {
			t.Errorf("relevant(%v) = %v, want %v", c.ev, got, c.want)
		}
	}
}

// loop runs watchLoop on root with a scan that reports each call on scans and
// returns whatever fail says.
type loop struct {
	scans chan struct{}
	sched schedule // zero: defaultSchedule
	fail  func(call int) error
	calls int
}

func (l *loop) scan() error {
	l.calls++
	l.scans <- struct{}{}
	if l.fail != nil {
		return l.fail(l.calls)
	}
	return nil
}

// next waits for a scan.
func (l *loop) next(t *testing.T, what string) {
	t.Helper()
	select {
	case <-l.scans:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for a scan: %s", what)
	}
}

// settle waits until no scan has happened for a moment.
func (l *loop) settle() {
	for {
		select {
		case <-l.scans:
		case <-time.After(300 * time.Millisecond):
			return
		}
	}
}

// none checks that no scan happens for a moment.
func (l *loop) none(t *testing.T, what string) {
	t.Helper()
	select {
	case <-l.scans:
		t.Fatalf("unexpected scan: %s", what)
	case <-time.After(300 * time.Millisecond):
	}
}

func startLoop(t *testing.T, cfg *config.Config, l *loop) {
	t.Helper()
	if cfg.WatchDebounce == 0 {
		cfg.WatchDebounce = 50 * time.Millisecond
	}
	l.scans = make(chan struct{}, 100)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	sched := l.sched
	if sched == (schedule{}) {
		sched = defaultSchedule
	}
	go func() { watchLoop(ctx, cfg, sched, l.scan); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	l.next(t, "the initial scan")
}

func watching(root string) *config.Config {
	return &config.Config{VideoRoot: root, Watch: true}
}

func TestWatchLoop_ScansOnNewFootage(t *testing.T) {
	root := t.TempDir()
	mkdir(t, filepath.Join(root, "SentryClips"))
	l := &loop{}
	startLoop(t, watching(root), l)
	l.none(t, "nothing changed after the initial scan")

	// A new event folder lands the way rsync delivers it.
	folder := filepath.Join(root, "SentryClips", "2026-01-02_12-00-00")
	mkdir(t, folder)
	l.next(t, "new event folder")
	l.settle()

	// The scan re-watched the tree, so the new folder is now watched.
	tmp := filepath.Join(folder, ".2026-01-02_11-59-00-front.mp4.abc123")
	write(t, tmp)
	if err := os.Rename(tmp, filepath.Join(folder, "2026-01-02_11-59-00-front.mp4")); err != nil {
		t.Fatal(err)
	}
	l.next(t, "file renamed into the new folder")
}

func TestWatchLoop_IgnoresTempFiles(t *testing.T) {
	root := t.TempDir()
	mkdir(t, filepath.Join(root, "RecentClips"))
	l := &loop{}
	startLoop(t, watching(root), l)
	write(t, filepath.Join(root, "RecentClips", ".2026-01-02_11-59-00-front.mp4.tmp"))
	l.none(t, "rsync temp file")
}

// The layout changes below used to need special handling; now any event leads
// to a scan that re-watches the tree as it is.
func TestWatchLoop_LayoutChanges(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(t *testing.T, root string) (folder string)
	}{
		{"SavedClips moved into TeslaCam", func(t *testing.T, root string) string {
			mkdir(t, filepath.Join(root, "TeslaCam"))
			if err := os.Rename(filepath.Join(root, "SavedClips"), filepath.Join(root, "TeslaCam", "SavedClips")); err != nil {
				t.Fatal(err)
			}
			return filepath.Join(root, "TeslaCam", "SavedClips", "2026-01-02_12-00-00")
		}},
		{"SavedClips copied into TeslaCam, original deleted", func(t *testing.T, root string) string {
			folder := filepath.Join(root, "TeslaCam", "SavedClips", "2026-01-03_12-00-00")
			mkdir(t, folder)
			time.Sleep(100 * time.Millisecond)
			if err := os.RemoveAll(filepath.Join(root, "SavedClips")); err != nil {
				t.Fatal(err)
			}
			return folder
		}},
		{"hidden staging folder renamed into place", func(t *testing.T, root string) string {
			folder := filepath.Join(root, "SavedClips", "2026-01-04_12-00-00")
			if err := os.Rename(filepath.Join(root, "SavedClips", ".staging"), folder); err != nil {
				t.Fatal(err)
			}
			return folder
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			mkdir(t, filepath.Join(root, "SavedClips", "2026-01-02_12-00-00"))
			mkdir(t, filepath.Join(root, "SavedClips", ".staging"))
			l := &loop{}
			startLoop(t, watching(root), l)

			folder := c.change(t, root)
			l.next(t, "layout change")
			l.settle()
			write(t, filepath.Join(folder, "2026-01-02_11-59-00-front.mp4"))
			l.next(t, "footage landing after the change")
		})
	}
}

func TestWatchLoop_RetriesFailedScan(t *testing.T) {
	sched := defaultSchedule
	sched.retryMin = 50 * time.Millisecond
	l := &loop{sched: sched, fail: func(call int) error {
		if call <= 2 {
			return errors.New("database down")
		}
		return nil
	}}
	startLoop(t, watching(t.TempDir()), l)
	l.next(t, "first retry")
	l.next(t, "second retry")
	l.none(t, "retry after a successful scan")
}

func TestWatchLoop_PollsUntilTheTreeCanBeWatched(t *testing.T) {
	root := filepath.Join(t.TempDir(), "footage")
	l := &loop{sched: fastPoll()}
	startLoop(t, watching(root), l)
	l.next(t, "poll while VIDEO_ROOT is missing")

	mkdir(t, filepath.Join(root, "RecentClips"))
	l.next(t, "poll that finds VIDEO_ROOT and watches it")
	// Once watching, polling stops: only an event triggers the next scan.
	l.settle()
	l.none(t, "poll while the tree is watched")
	write(t, filepath.Join(root, "RecentClips", "2026-01-02_11-59-00-front.mp4"))
	l.next(t, "event once watching")
}

func TestWatchLoop_RootRemovedFallsBackToPolling(t *testing.T) {
	root := filepath.Join(t.TempDir(), "footage")
	mkdir(t, filepath.Join(root, "SavedClips"))
	l := &loop{sched: fastPoll()}
	startLoop(t, watching(root), l)
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	l.next(t, "scan triggered by the removal")
	l.next(t, "poll while VIDEO_ROOT is gone")
	l.next(t, "another poll")
}

func TestWatchLoop_PollsWithoutWatch(t *testing.T) {
	cfg := &config.Config{VideoRoot: t.TempDir(), ScanInterval: 100 * time.Millisecond}
	l := &loop{}
	startLoop(t, cfg, l)
	l.next(t, "first poll")
	l.next(t, "second poll")
}

// fastPoll is the default schedule with polling shortened for tests.
func fastPoll() schedule {
	s := defaultSchedule
	s.poll = 100 * time.Millisecond
	return s
}

func TestScheduleNextScan(t *testing.T) {
	s := schedule{poll: 5 * time.Minute}
	for _, tc := range []struct {
		retry, interval time.Duration
		watching        bool
		want            time.Duration
	}{
		{0, 0, true, 0},                             // watched, no interval: events only
		{0, 0, false, 5 * time.Minute},              // not watched: poll
		{0, time.Hour, true, time.Hour},             // periodic safety net
		{time.Minute, time.Hour, true, time.Minute}, // retry sooner than the interval
		{time.Hour, time.Minute, true, time.Minute}, // interval sooner than the retry
		{time.Minute, 0, false, time.Minute},        // retry sooner than polling
	} {
		if got := s.nextScan(tc.retry, tc.interval, tc.watching); got != tc.want {
			t.Errorf("nextScan(%v, %v, %v) = %v, want %v", tc.retry, tc.interval, tc.watching, got, tc.want)
		}
	}
}

func TestBackoff(t *testing.T) {
	b := backoff{min: time.Minute, max: 3 * time.Minute}
	for i, want := range []time.Duration{time.Minute, 2 * time.Minute, 3 * time.Minute, 3 * time.Minute} {
		if got := b.next(); got != want {
			t.Errorf("next #%d = %v, want %v", i+1, got, want)
		}
	}
	b.reset()
	if got := b.next(); got != time.Minute {
		t.Errorf("after reset: %v", got)
	}
}
