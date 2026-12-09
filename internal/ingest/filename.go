package ingest

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// CameraPriority is the canonical display/order precedence for Tesla dashcam
// cameras (front, then back, repeaters, pillars). It drives SEI representative
// selection and segment/camera ordering in API responses. Cameras not
// in this list sort after these, alphabetically.
var CameraPriority = []string{
	"front",
	"back",
	"left_repeater",
	"right_repeater",
	"left_pillar",
	"right_pillar",
}

// CameraRank returns the sort rank of a camera per CameraPriority; unknown
// cameras get len(CameraPriority) so they sort after all known cameras.
func CameraRank(camera string) int {
	for i, c := range CameraPriority {
		if c == camera {
			return i
		}
	}
	return len(CameraPriority)
}

// knownCameras is the set of valid Tesla dashcam camera suffixes, derived from
// CameraPriority so there is a single source of truth.
var knownCameras = func() map[string]bool {
	m := make(map[string]bool, len(CameraPriority))
	for _, c := range CameraPriority {
		m[c] = true
	}
	return m
}()

// segment represents one camera file parsed from a Tesla segment filename.
type segment struct {
	ts      time.Time
	camera  string
	absPath string
	relPath string // relative to videoRoot
	size    int64
	mtime   time.Time
}

// clip is a group of camera segments sharing the same timestamp.
type clip struct {
	ts       time.Time
	segments []segment
}

// parseSegment parses a Tesla dashcam filename of the form
// YYYY-MM-DD_HH-MM-SS-<camera>.mp4 and returns the timestamp (UTC) and camera.
func parseSegment(name string) (ts time.Time, camera string, ok bool) {
	if !strings.HasSuffix(name, ".mp4") {
		return
	}
	base := strings.TrimSuffix(name, ".mp4")
	// Expected: 2026-05-29_09-49-34-front
	// Split at last occurrence of '-' that precedes the camera name.
	for cam := range knownCameras {
		suffix := "-" + cam
		if tsStr, ok2 := strings.CutSuffix(base, suffix); ok2 {
			t, err := time.Parse("2006-01-02_15-04-05", tsStr)
			if err != nil {
				return
			}
			// All Tesla timestamps are naive wall-clock — treat as UTC.
			return time.Date(t.Year(), t.Month(), t.Day(),
				t.Hour(), t.Minute(), t.Second(), 0, time.UTC), cam, true
		}
	}
	return
}

// readSegments reads all segment files from dirAbs and returns them along with
// the set of camera names observed (used for hw_generation detection).
func readSegments(dirAbs, videoRoot string) ([]segment, map[string]bool, error) {
	entries, err := os.ReadDir(dirAbs)
	if err != nil {
		return nil, nil, err
	}
	var segs []segment
	cameras := map[string]bool{}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		ts, camera, ok := parseSegment(e.Name())
		if !ok {
			continue
		}
		abs := filepath.Join(dirAbs, e.Name())
		rel, err := filepath.Rel(videoRoot, abs)
		if err != nil {
			rel = abs
		}
		// DirEntry.Info is an lstat: for a symlinked file it describes the
		// link, so a change to the target would never be noticed.
		// The directory itself was checked by walkFolders, so only a symlinked
		// file can lead outside VIDEO_ROOT.
		fi, err := e.Info()
		if err == nil && fi.Mode()&os.ModeSymlink != 0 {
			if escapesRoot(videoRoot, abs) {
				continue
			}
			fi, err = os.Stat(abs)
		}
		if errors.Is(err, fs.ErrNotExist) {
			continue // removed since the directory was listed
		}
		if err != nil {
			return nil, nil, fmt.Errorf("stat %s: %w", e.Name(), err)
		}
		segs = append(segs, segment{
			ts:      ts,
			camera:  camera,
			absPath: abs,
			relPath: filepath.ToSlash(rel),
			size:    fi.Size(),
			// Postgres keeps microseconds, so compare at that precision.
			mtime: fi.ModTime().UTC().Truncate(time.Microsecond),
		})
		cameras[camera] = true
	}
	return segs, cameras, nil
}

// groupClips groups a slice of segments by timestamp into clips, sorted by
// ascending clip timestamp.
func groupClips(segs []segment) []clip {
	byTS := map[time.Time][]segment{}
	for _, s := range segs {
		byTS[s.ts] = append(byTS[s.ts], s)
	}
	clips := make([]clip, 0, len(byTS))
	for ts, ss := range byTS {
		clips = append(clips, clip{ts: ts, segments: ss})
	}
	sort.Slice(clips, func(i, j int) bool {
		return clips[i].ts.Before(clips[j].ts)
	})
	return clips
}

// hwGeneration returns the hw_generation string for a set of observed camera names.
func hwGeneration(cameras map[string]bool) string {
	if cameras["left_pillar"] || cameras["right_pillar"] {
		return "hw4"
	}
	if cameras["front"] || cameras["back"] || cameras["left_repeater"] || cameras["right_repeater"] {
		return "hw3"
	}
	return "unknown"
}

// preferredCamera returns the camera whose file is a clip's representative:
// the highest-ranked present camera per CameraPriority (front, then back, ...),
// with unknown cameras last in alphabetical order. It used to take whichever
// file ReadDir listed first after front, contrary to CameraPriority's doc.
func preferredCamera(segs []segment) string {
	best := ""
	for _, s := range segs {
		if best == "" || CameraRank(s.camera) < CameraRank(best) ||
			(CameraRank(s.camera) == CameraRank(best) && s.camera < best) {
			best = s.camera
		}
	}
	return best
}
