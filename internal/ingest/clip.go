package ingest

import (
	"context"
	"log/slog"
	"os"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jacobalberty/dashmap/internal/config"
	"github.com/jacobalberty/dashmap/internal/sei"
)

// Processing one clip happens in three steps:
//
//  1. planClip decides what the clip needs from what the database already
//     records for its files. It is pure: no disk or database access.
//  2. readClip does all the file I/O the plan calls for (SEI extraction and
//     probing), outside any transaction.
//  3. writeClip writes the results in one short transaction.

// clipPlan is what a scan has to do for one clip.
type clipPlan struct {
	// rep is the representative camera's file, whose SEI is the clip's track
	// (front if present); nil only for a clip with no files.
	rep *segment
	// extract is set when rep must be (re)extracted: it is new, changed, or
	// was extracted by an older extractor or at another sample rate.
	extract bool
	// probe holds the other cameras' new or changed files. They are recorded
	// and probed for SEI, and the clip's track is left alone.
	probe []segment
}

// upToDate reports whether the database already holds the clip as it is on
// disk, so the scan can skip it.
func (p clipPlan) upToDate() bool { return !p.extract && len(p.probe) == 0 }

// planClip decides what cl needs, given known, the recorded state of files by
// rel path, and the configured SEI sample rate.
func planClip(cl clip, known map[string]knownSegment, rateHz float64) clipPlan {
	repCamera := preferredCamera(cl.segments)
	var p clipPlan
	for i := range cl.segments {
		s := &cl.segments[i]
		k, ok := known[s.relPath]
		changed := !ok || !k.matches(*s)
		switch {
		case s.camera == repCamera:
			p.rep = s
			p.extract = changed || !k.extracted(rateHz)
		case changed:
			p.probe = append(p.probe, *s)
		}
	}
	return p
}

// clipData is what readClip found in a clip's files.
type clipData struct {
	sei    *sei.Result     // rep's SEI; nil if not extracted or unparseable
	track  []trackPointRow // rep's SEI downsampled to track points
	probed map[string]bool // has_sei of each probed file, by rel path
}

// readClip does the file I/O plan calls for. A representative file that cannot
// be parsed (truncated or corrupt) is recorded as having no SEI: that will not
// change unless the file does, and a changed file is planned again.
func readClip(cfg *config.Config, cl clip, plan clipPlan) (clipData, error) {
	d := clipData{probed: map[string]bool{}}
	if plan.extract {
		f, err := os.Open(plan.rep.absPath)
		if err != nil {
			return d, err
		}
		d.sei, err = sei.Extract(f, cfg.DefaultFPS)
		_ = f.Close()
		if err != nil {
			slog.Warn("ingest: SEI extract error; recording the file as having no SEI",
				"path", plan.rep.relPath, "err", err)
			d.sei = nil
		}
		if d.sei != nil && d.sei.HasSEI {
			d.track = downsample(d.sei.Samples, cl.ts, d.sei.FPS, cfg.SEISampleRate)
		}
	}
	for _, s := range plan.probe {
		f, err := os.Open(s.absPath)
		if err != nil {
			return d, err
		}
		d.probed[s.relPath], _ = sei.Probe(f)
		_ = f.Close()
	}
	return d, nil
}

// writeClip records what readClip found in one transaction and returns the
// new recorded state of the files it wrote. prev is the files' previous
// recorded state; probing a file leaves its extraction provenance as it was.
// Every failure is a dbError.
func writeClip(ctx context.Context, cfg *config.Config, pool *pgxpool.Pool, carID int64, kind ClipKind,
	eventID *int64, cl clip, plan clipPlan, data clipData, prev map[string]knownSegment) (map[string]knownSegment, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return nil, dbError{err}
	}
	defer func() { _ = tx.Rollback(ctx) }()

	clipID, err := upsertClip(ctx, tx, carID, eventID, kind, cl.ts)
	if err != nil {
		return nil, dbError{err}
	}
	written := map[string]knownSegment{}
	record := func(s segment, hasSEI bool, extracted bool) (int64, error) {
		id, err := upsertSegment(ctx, tx, clipID, s.camera, s.relPath, s.size, s.mtime)
		if err != nil {
			return 0, err
		}
		k := prev[s.relPath]
		k.size, k.mtimeMicro = s.size, s.mtime.UnixMicro()
		if extracted {
			rate, version := float32(cfg.SEISampleRate), int32(sei.ExtractorVersion)
			err = updateSegmentSEI(ctx, tx, id, hasSEI, rate, version)
			k.seiRateHz, k.seiVersion = rate, version
		} else {
			err = updateSegmentHasSEI(ctx, tx, id, hasSEI)
		}
		written[s.relPath] = k
		return id, err
	}

	for _, s := range plan.probe {
		if _, err := record(s, data.probed[s.relPath], false); err != nil {
			return nil, dbError{err}
		}
	}
	if plan.extract {
		repID, err := record(*plan.rep, data.sei != nil && data.sei.HasSEI, true)
		if err != nil {
			return nil, dbError{err}
		}
		if err := replaceTrackPoints(ctx, tx, carID, clipID, repID, data.track); err != nil {
			return nil, dbError{err}
		}
		lat, lon, hasSEI, dur := data.derived()
		if err := updateClipDerived(ctx, tx, clipID, lat, lon, hasSEI, dur); err != nil {
			return nil, dbError{err}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, dbError{err}
	}
	return written, nil
}

// derived returns the clip-level fields taken from its track: the first
// point's position, whether it has any track, and the video duration.
func (d clipData) derived() (lat, lon *float64, hasSEI bool, durationS *float32) {
	if d.sei != nil && d.sei.DurationS > 0 {
		v := float32(d.sei.DurationS)
		durationS = &v
	}
	if len(d.track) > 0 {
		lat, lon, hasSEI = &d.track[0].lat, &d.track[0].lon, true
	}
	return lat, lon, hasSEI, durationS
}

// processClip plans, reads and writes clip cl, returning the new recorded
// state of the files it wrote and the number of track points.
func processClip(ctx context.Context, cfg *config.Config, pool *pgxpool.Pool, carID int64, kind ClipKind, eventID *int64,
	cl clip, plan clipPlan, prev map[string]knownSegment) (map[string]knownSegment, int, error) {
	data, err := readClip(cfg, cl, plan)
	if err != nil {
		return nil, 0, err
	}
	written, err := writeClip(ctx, cfg, pool, carID, kind, eventID, cl, plan, data, prev)
	return written, len(data.track), err
}
