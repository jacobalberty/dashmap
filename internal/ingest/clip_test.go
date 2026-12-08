package ingest

import (
	"testing"
	"time"

	"github.com/jacobalberty/dashmap/internal/sei"
)

func TestPlanClip(t *testing.T) {
	ts := time.Date(2026, 1, 3, 9, 0, 0, 0, time.UTC)
	mtime := ts.Add(time.Minute)
	seg := func(cam string) segment {
		return segment{ts: ts, camera: cam, relPath: "RecentClips/" + cam + ".mp4", size: 100, mtime: mtime}
	}
	front, back := seg("front"), seg("back")
	recorded := func(s segment, extracted bool) knownSegment {
		k := knownSegment{size: s.size, mtimeMicro: s.mtime.UnixMicro()}
		if extracted {
			k.seiVersion, k.seiRateHz = sei.ExtractorVersion, 1
		}
		return k
	}
	cl := clip{ts: ts, segments: []segment{back, front}}

	tests := []struct {
		name         string
		cl           clip
		known        map[string]knownSegment
		rep          string
		extract      bool
		probe        int
		wantUpToDate bool
	}{
		{"new clip", cl, nil, "front", true, 1, false},
		{"all recorded", cl, map[string]knownSegment{
			front.relPath: recorded(front, true), back.relPath: recorded(back, false)}, "front", false, 0, true},
		{"new back file only", cl, map[string]knownSegment{
			front.relPath: recorded(front, true)}, "front", false, 1, false},
		{"front extracted at another rate", cl, map[string]knownSegment{
			front.relPath: {size: 100, mtimeMicro: mtime.UnixMicro(), seiVersion: sei.ExtractorVersion, seiRateHz: 0.5},
			back.relPath:  recorded(back, false)}, "front", true, 0, false},
		{"front file changed", cl, map[string]knownSegment{
			front.relPath: {size: 99, mtimeMicro: mtime.UnixMicro(), seiVersion: sei.ExtractorVersion, seiRateHz: 1},
			back.relPath:  recorded(back, false)}, "front", true, 0, false},
		{"only a back file", clip{ts: ts, segments: []segment{back}}, nil, "back", true, 0, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := planClip(tc.cl, tc.known, 1)
			if p.rep == nil || p.rep.camera != tc.rep || p.extract != tc.extract || len(p.probe) != tc.probe ||
				p.upToDate() != tc.wantUpToDate {
				t.Errorf("plan = rep %v extract %v probe %d upToDate %v", p.rep, p.extract, len(p.probe), p.upToDate())
			}
		})
	}
}
