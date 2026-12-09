package ingest

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ClipKind mirrors the DB check constraint values.
type ClipKind string

const (
	KindRecent ClipKind = "recent"
	KindSaved  ClipKind = "saved"
	KindSentry ClipKind = "sentry"
)

// folderTSLayout is the name format of event folders and of segment timestamps.
const folderTSLayout = "2006-01-02_15-04-05"

// eventFolder represents one SavedClips or SentryClips event subfolder.
type eventFolder struct {
	kind     ClipKind
	absPath  string
	relPath  string    // relative to videoRoot
	folderTS time.Time // parsed from the folder name, as UTC
}

// detectRoot returns whichever of videoRoot or videoRoot/TeslaCam contains at
// least one of RecentClips, SavedClips, or SentryClips.  Returns videoRoot
// itself when neither check succeeds (walk will just find no subdirs).
func detectRoot(videoRoot string) string {
	candidates := []string{videoRoot, filepath.Join(videoRoot, "TeslaCam")}
	targets := []string{"RecentClips", "SavedClips", "SentryClips"}
	for _, c := range candidates {
		for _, t := range targets {
			if fi, err := os.Stat(filepath.Join(c, t)); err == nil && fi.IsDir() {
				return c
			}
		}
	}
	return videoRoot
}

// statDir reports whether p is a directory. A path that does not exist is not
// an error; any other failure to stat it is, because then nobody can tell
// whether footage is there.
func statDir(p string) (bool, error) {
	fi, err := os.Stat(p)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return fi.IsDir(), nil
}

// escapesRoot reports whether path, with every symlink resolved, lies outside
// videoRoot. Footage is served through an os.Root, which refuses anything a
// symlink points outside VIDEO_ROOT, so ingesting such footage would only put
// clips on the map that can never play. Escaping paths are logged and
// skipped.
//
// A path that cannot be resolved for any other reason is reported as inside,
// so reading it fails and the scan is retried rather than the path skipped;
// a dangling link is caught the same way (its target does not exist).
func escapesRoot(videoRoot, path string) bool {
	root, err := filepath.EvalSymlinks(videoRoot)
	if err != nil {
		return false
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(root, real)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		slog.Warn("ingest: skipping a symlink that points outside VIDEO_ROOT", "path", path, "target", real)
		return true
	}
	return false
}

// walkFolders lists the event folders and the RecentClips directory (if
// present) under root. Only entries named like an event folder (a timestamp)
// count, which also leaves out hidden staging directories. An entry that
// cannot be checked is still listed, so that reading it fails and the scan is
// retried rather than the folder silently skipped.
func walkFolders(root, videoRoot string) (events []eventFolder, recentAbs string, _ error) {
	recent := filepath.Join(root, "RecentClips")
	ok, err := statDir(recent)
	if err != nil {
		return nil, "", err
	}
	if ok && !escapesRoot(videoRoot, recent) {
		recentAbs = recent
	}

	for _, pair := range []struct {
		dir  string
		kind ClipKind
	}{
		{filepath.Join(root, "SavedClips"), KindSaved},
		{filepath.Join(root, "SentryClips"), KindSentry},
	} {
		entries, err := os.ReadDir(pair.dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err == nil && escapesRoot(videoRoot, pair.dir) {
			continue
		}
		if err != nil {
			return nil, "", err
		}
		for _, e := range entries {
			ts, err := time.Parse(folderTSLayout, e.Name())
			if err != nil {
				continue
			}
			abs := filepath.Join(pair.dir, e.Name())
			// statDir follows symlinks, so symlinked folders are included as
			// long as they stay inside VIDEO_ROOT.
			if ok, err := statDir(abs); !ok && err == nil {
				continue
			}
			if e.Type()&os.ModeSymlink != 0 && escapesRoot(videoRoot, abs) {
				continue
			}
			rel, err := filepath.Rel(videoRoot, abs)
			if err != nil {
				rel = abs
			}
			events = append(events, eventFolder{
				kind:     pair.kind,
				absPath:  abs,
				relPath:  filepath.ToSlash(rel),
				folderTS: ts.UTC(),
			})
		}
	}
	return events, recentAbs, nil
}
