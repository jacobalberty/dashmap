package api

import (
	"archive/zip"
	"log/slog"
	"net/http"
	"path"

	"github.com/jacobalberty/dashmap/internal/media"
)

// serveFile streams the file at rel (looked up by the caller, with lookupErr
// its lookup error) from the video root. attachment adds a download
// Content-Disposition named after the file.
func (s *Server) serveFile(w http.ResponseWriter, r *http.Request, rel string, lookupErr error,
	notFoundMsg, contentType string, attachment bool) {
	if lookupErr != nil {
		writeQueryErr(w, lookupErr, notFoundMsg)
		return
	}
	name := ""
	if attachment {
		name = path.Base(rel)
	}
	if err := s.deps.Resolver.Serve(w, r, rel, contentType, name); err != nil {
		slog.Warn("api: file serve failed", "path", r.URL.Path, "rel", rel, "err", err)
		writeErr(w, http.StatusNotFound, codeNotFound, "file not found")
	}
}

func (s *Server) handleSegmentMedia(w http.ResponseWriter, r *http.Request) {
	if id, ok := pathID(w, r, "segment_id"); ok {
		rel, err := s.deps.Querier.SegmentRelPath(r.Context(), id)
		s.serveFile(w, r, rel, err, "segment not found", "video/mp4", false)
	}
}

func (s *Server) handleSegmentDownload(w http.ResponseWriter, r *http.Request) {
	if id, ok := pathID(w, r, "segment_id"); ok {
		rel, err := s.deps.Querier.SegmentRelPath(r.Context(), id)
		s.serveFile(w, r, rel, err, "segment not found", "video/mp4", true)
	}
}

func (s *Server) handleEventThumb(w http.ResponseWriter, r *http.Request) {
	if id, ok := pathID(w, r, "event_id"); ok {
		rel, err := s.deps.Querier.EventThumbRelPath(r.Context(), id)
		s.serveFile(w, r, rel, err, "thumbnail not found", "image/png", false)
	}
}

// zipNameLayout names a clip's zip after its timestamp, like Tesla's files.
const zipNameLayout = "2006-01-02_15-04-05"

func (s *Server) handleClipDownload(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	info, err := s.deps.Querier.ClipZip(r.Context(), id)
	if err != nil {
		writeQueryErr(w, err, "clip not found")
		return
	}

	archive := info.ClipTS.UTC().Format(zipNameLayout) + ".zip"
	entries := make([]media.ZipEntry, 0, len(info.RelPaths))
	for _, rel := range info.RelPaths {
		entries = append(entries, media.ZipEntry{RelPath: rel, Name: path.Base(rel)})
	}
	method := uint16(zip.Store)
	if s.deps.Cfg.ZipCompression == "deflate" {
		method = zip.Deflate
	}

	started, err := s.deps.Resolver.ZipClip(w, archive, entries, method)
	if err != nil {
		if !started {
			writeErr(w, http.StatusNotFound, codeNotFound, "file not found")
			return
		}
		slog.Warn("api: clip zip stream failed", "clip_id", id, "err", err)
	}
}
