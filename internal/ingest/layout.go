package ingest

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// ClipKind mirrors the DB check constraint values.
type ClipKind string

const (
	KindRecent ClipKind = "recent"
	KindSaved  ClipKind = "saved"
	KindSentry ClipKind = "sentry"
)

// eventFolder represents one SavedClips or SentryClips event subfolder.
type eventFolder struct {
	kind    ClipKind
	absPath string
	relPath string // relative to videoRoot
}

func newEventFolder(kind ClipKind, absPath, videoRoot string) eventFolder {
	rel, err := filepath.Rel(videoRoot, absPath)
	if err != nil {
		rel = absPath
	}
	return eventFolder{kind: kind, absPath: absPath, relPath: filepath.ToSlash(rel)}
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

// folders is what walkFolders found under the layout root.
type folders struct {
	events    []eventFolder
	recentAbs string // the RecentClips directory, "" if absent
	// unreadable are SavedClips/SentryClips entries that could not be checked
	// (permission or I/O errors). They may be event folders, so callers retry
	// or watch them rather than skip them.
	unreadable []eventFolder
}

// walkFolders yields all event folders and the RecentClips directory (if
// present) under root. Missing subdirectories are skipped; ones that cannot be
// read are an error, or for single event folders, listed as unreadable.
func walkFolders(root, videoRoot string) (folders, error) {
	var f folders

	recent := filepath.Join(root, "RecentClips")
	ok, err := statDir(recent)
	if err != nil {
		return folders{}, err
	}
	if ok {
		f.recentAbs = recent
	}

	for _, pair := range []struct {
		dir  string
		kind ClipKind
	}{
		{filepath.Join(root, "SavedClips"), KindSaved},
		{filepath.Join(root, "SentryClips"), KindSentry},
	} {
		entries, err := os.ReadDir(pair.dir)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return folders{}, err
		}
		for _, e := range entries {
			// Hidden entries (e.g. a ".staging" dir) are never event folders:
			// their names are not timestamps, and the watcher ignores them.
			if strings.HasPrefix(e.Name(), ".") {
				continue
			}
			abs := filepath.Join(pair.dir, e.Name())
			// statDir follows symlinks, so symlinked dirs are included.
			ok, err := statDir(abs)
			if err != nil {
				f.unreadable = append(f.unreadable, newEventFolder(pair.kind, abs, videoRoot))
				continue
			}
			if ok {
				f.events = append(f.events, newEventFolder(pair.kind, abs, videoRoot))
			}
		}
	}
	return f, nil
}
