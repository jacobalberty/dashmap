package ingest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"time"
	"unicode/utf8"
)

// eventJSON holds the fields we care about from event.json.  All values are
// strings in the actual files; unknown extra fields (e.g. "street") are stored
// only in the raw bytes.
type eventJSON struct {
	Timestamp string `json:"timestamp"`
	City      string `json:"city"`
	EstLat    string `json:"est_lat"`
	EstLon    string `json:"est_lon"`
	Reason    string `json:"reason"`
	Camera    string `json:"camera"`
}

// parsedEvent is the result of parsing one event.json.
type parsedEvent struct {
	EventTS time.Time
	City    string
	EstLat  *float64
	EstLon  *float64
	Reason  string
	Camera  string
	Raw     []byte // verbatim bytes for events.raw JSONB
}

// errUnstorableEvent is returned for an event.json that Go can parse but
// Postgres would reject: invalid UTF-8, or a NUL character (as a raw byte or
// a \u0000 escape), neither of which TEXT or JSONB columns accept.
var errUnstorableEvent = errors.New("event.json contains invalid UTF-8 or NUL characters")

// parseEventJSON parses the bytes of one event.json file. It rejects content
// that the events row could not store, so one corrupt file cannot fail the
// batch that upserts every event row.
func parseEventJSON(data []byte) (*parsedEvent, error) {
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 || bytes.Contains(data, []byte(`\u0000`)) {
		return nil, errUnstorableEvent
	}
	var ej eventJSON
	if err := json.Unmarshal(data, &ej); err != nil {
		return nil, fmt.Errorf("event.json unmarshal: %w", err)
	}

	var eventTS time.Time
	if ej.Timestamp != "" {
		t, err := time.Parse("2006-01-02T15:04:05", ej.Timestamp)
		if err != nil {
			return nil, fmt.Errorf("event.json timestamp %q: %w", ej.Timestamp, err)
		}
		// Tesla timestamps are naive wall-clock — treat as UTC.
		eventTS = time.Date(t.Year(), t.Month(), t.Day(),
			t.Hour(), t.Minute(), t.Second(), 0, time.UTC)
	}

	pe := &parsedEvent{
		EventTS: eventTS,
		City:    ej.City,
		Reason:  ej.Reason,
		Camera:  ej.Camera,
		Raw:     data,
	}
	pe.EstLat = parseCoord(ej.EstLat, 90)
	pe.EstLon = parseCoord(ej.EstLon, 180)
	return pe, nil
}

// parseCoord parses a coordinate string, returning nil unless it is a finite
// number within ±limit. ParseFloat accepts "NaN" and "Inf", which would be
// stored and then break JSON encoding of the event in the API.
func parseCoord(s string, limit float64) *float64 {
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.Abs(v) > limit {
		return nil
	}
	return &v
}

// readEventRow builds an event folder's row from its event.json and thumb.png.
// A missing or unreadable event.json gives a minimal row, so every folder has
// one.
func readEventRow(ef eventFolder, videoRoot string) eventRow {
	r := eventRow{folder: ef}
	evPath := filepath.Join(ef.absPath, "event.json")
	//nolint:gosec // G304: path is inside the operator-configured VIDEO_ROOT
	if data, err := os.ReadFile(evPath); err == nil {
		if r.ev, err = parseEventJSON(data); err != nil {
			slog.Warn("ingest: bad event.json", "path", evPath, "err", err)
			r.ev = nil
		}
	}
	if r.ev == nil {
		r.ev = &parsedEvent{EventTS: ef.folderTS, Raw: []byte("{}")}
	}
	thumbAbs := filepath.Join(ef.absPath, "thumb.png")
	if _, err := os.Stat(thumbAbs); err == nil {
		rel, _ := filepath.Rel(videoRoot, thumbAbs)
		s := filepath.ToSlash(rel)
		r.thumb = &s
	}
	return r
}
