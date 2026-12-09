package ingest

import (
	"context"
	"log/slog"
	"time"

	"github.com/fsnotify/fsnotify"

	"github.com/jacobalberty/dashmap/internal/config"
)

// schedule is the scan loop's timing that is not configurable. Tests pass
// shorter values instead of changing package state.
type schedule struct {
	// poll is how often to scan when the tree cannot be watched and
	// SCAN_INTERVAL is not set.
	poll time.Duration
	// A scan that fails is retried after retryMin, doubling up to retryMax
	// while it keeps failing.
	retryMin, retryMax time.Duration
	// maxWatchDelay caps how long a steady stream of events (a long rsync)
	// can hold off a scan: whatever has landed by then is ingested while the
	// rest arrives.
	maxWatchDelay time.Duration
}

var defaultSchedule = schedule{
	poll:          5 * time.Minute,
	retryMin:      time.Minute,
	retryMax:      30 * time.Minute,
	maxWatchDelay: 5 * time.Minute,
}

// backoff doubles a wait from min up to max each time next is called, until
// reset.
type backoff struct{ min, max, cur time.Duration }

func (b *backoff) next() time.Duration {
	b.cur = min(max(2*b.cur, b.min), b.max)
	return b.cur
}

func (b *backoff) reset() { b.cur = 0 }

// nextScan returns how long after a scan the next one is due if no events
// arrive (0: not until an event). retry is the backoff after a failed scan
// (0 after a success), interval is SCAN_INTERVAL (0 if unset), and watching
// says whether the tree is watched. The soonest of the retry and the periodic
// scan wins; without a watcher, polling stands in for an unset interval.
func (s schedule) nextScan(retry, interval time.Duration, watching bool) time.Duration {
	if !watching && interval <= 0 {
		interval = s.poll
	}
	wait := retry
	if interval > 0 && (wait == 0 || interval < wait) {
		wait = interval
	}
	return wait
}

// watchLoop runs scan now and then again whenever it is due, until ctx is
// cancelled. With cfg.Watch, each run first watches the tree afresh, and a run
// is due once events have been quiet for cfg.WatchDebounce (or after
// sched.maxWatchDelay of continuous events). A run is also due every cfg.ScanInterval
// if set, every sched.poll while the tree cannot be watched, and after a
// backoff when scan fails.
func watchLoop(ctx context.Context, cfg *config.Config, sched schedule, scan func() error) {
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
	retry := backoff{min: sched.retryMin, max: sched.retryMax}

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

		var retryIn time.Duration
		if err := scan(); err != nil {
			retryIn = retry.next()
			slog.Warn("ingest: scan incomplete, will retry", "in", retryIn, "err", err)
		} else {
			retry.reset()
		}
		wait := sched.nextScan(retryIn, cfg.ScanInterval, w != nil)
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
				deadline = time.After(sched.maxWatchDelay)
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
