package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/jacobalberty/dashmap/internal/config"
	"github.com/jacobalberty/dashmap/internal/media"
	"github.com/jacobalberty/dashmap/internal/query"
)

// stubQuerier is a controllable Querier for handler tests.
type stubQuerier struct {
	carID        int64
	carErr       error
	cars         []query.Car
	clips        []query.ClipListItem
	clipsMore    bool
	markers      []query.ClipMarker
	track        []query.TrackPoint
	trackSampled bool
	trackMaxRows int
	detail       *query.ClipDetail
	detailErr    error
	clipTrack    []query.ClipTrackPoint
	clipTrackErr error
	calendarErr  error
	segRel       string
	segErr       error
	thumbRel     string
	thumbErr     error
	zip          *query.ClipZipInfo
	zipErr       error
	status       *query.Status
}

func (s *stubQuerier) CarIDByKey(context.Context, string) (int64, error) { return s.carID, s.carErr }
func (s *stubQuerier) ListCars(context.Context) ([]query.Car, error)     { return s.cars, nil }
func (s *stubQuerier) Calendar(context.Context, int64, time.Time, time.Time, string) ([]query.CalendarDay, error) {
	return []query.CalendarDay{}, s.calendarErr
}
func (s *stubQuerier) ListClips(context.Context, int64, time.Time, time.Time, []string, int, int) ([]query.ClipListItem, bool, error) {
	return s.clips, s.clipsMore, nil
}
func (s *stubQuerier) ClipMarkers(context.Context, int64, time.Time, time.Time, int) ([]query.ClipMarker, bool, error) {
	return s.markers, false, nil
}
func (s *stubQuerier) Track(_ context.Context, _ int64, _, _ time.Time, maxRows int) ([]query.TrackPoint, bool, error) {
	s.trackMaxRows = maxRows
	return s.track, s.trackSampled, nil
}
func (s *stubQuerier) ClipDetail(context.Context, int64) (*query.ClipDetail, error) {
	return s.detail, s.detailErr
}
func (s *stubQuerier) ClipTrack(context.Context, int64) ([]query.ClipTrackPoint, error) {
	if s.clipTrackErr != nil {
		return nil, s.clipTrackErr
	}
	if s.clipTrack == nil {
		return []query.ClipTrackPoint{}, nil
	}
	return s.clipTrack, nil
}
func (s *stubQuerier) SegmentRelPath(context.Context, int64) (string, error) {
	return s.segRel, s.segErr
}
func (s *stubQuerier) ClipZip(context.Context, int64) (*query.ClipZipInfo, error) {
	return s.zip, s.zipErr
}
func (s *stubQuerier) EventThumbRelPath(context.Context, int64) (string, error) {
	return s.thumbRel, s.thumbErr
}
func (s *stubQuerier) Status(context.Context, int64, string, time.Duration) (*query.Status, error) {
	return s.status, nil
}

func testServer(t *testing.T, q Querier, res *media.Resolver) *Server {
	t.Helper()
	return NewServer(":0", Deps{
		Querier:  q,
		Resolver: res,
		Pinger:   &stubPinger{},
		Cfg:      config.Defaults(),
	})
}

func do(srv *Server, method, target string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	rec := httptest.NewRecorder()
	srv.srv.Handler.ServeHTTP(rec, req) // the full middleware chain, as served
	return rec
}

func decodeEnvelope(t *testing.T, rec *httptest.ResponseRecorder) envelope {
	t.Helper()
	var e envelope
	if err := json.NewDecoder(rec.Body).Decode(&e); err != nil {
		t.Fatalf("decode envelope: %v", err)
	}
	return e
}

func TestHandleCars(t *testing.T) {
	q := &stubQuerier{cars: []query.Car{{ID: 1, Key: "default"}}}
	rec := do(testServer(t, q, nil), http.MethodGet, "/api/cars")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	e := decodeEnvelope(t, rec)
	if e.Error != nil {
		t.Fatalf("error = %+v, want nil", e.Error)
	}
}

func TestHandleClipsMissingRange(t *testing.T) {
	rec := do(testServer(t, &stubQuerier{}, nil), http.MethodGet, "/api/clips")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	e := decodeEnvelope(t, rec)
	if e.Error == nil || e.Error.Code != codeBadRequest {
		t.Fatalf("error = %+v, want bad_request", e.Error)
	}
}

func TestHandleClipsPaginationMeta(t *testing.T) {
	q := &stubQuerier{clips: []query.ClipListItem{{ID: 1}}, clipsMore: true}
	rec := do(testServer(t, q, nil), http.MethodGet, "/api/clips?from=2026-05-01&to=2026-05-31")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	e := decodeEnvelope(t, rec)
	meta, ok := e.Meta.(map[string]any)
	if !ok {
		t.Fatalf("meta type = %T, want object", e.Meta)
	}
	if meta["has_more"] != true {
		t.Errorf("has_more = %v, want true", meta["has_more"])
	}
}

func TestHandleClipsInvalidKind(t *testing.T) {
	rec := do(testServer(t, &stubQuerier{}, nil), http.MethodGet, "/api/clips?from=2026-05-01&to=2026-05-31&kind=bogus")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

func TestHandleUnknownCar(t *testing.T) {
	q := &stubQuerier{carErr: pgx.ErrNoRows}
	rec := do(testServer(t, q, nil), http.MethodGet, "/api/clips?from=2026-05-01&to=2026-05-31&car=nope")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
	e := decodeEnvelope(t, rec)
	if e.Error == nil || e.Error.Code != codeCarNotFound {
		t.Fatalf("error = %+v, want car_not_found", e.Error)
	}
}

func TestHandleClipDetailNotFound(t *testing.T) {
	q := &stubQuerier{detailErr: pgx.ErrNoRows}
	rec := do(testServer(t, q, nil), http.MethodGet, "/api/clips/5")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
}

func TestHandleClipDetailBadID(t *testing.T) {
	rec := do(testServer(t, &stubQuerier{}, nil), http.MethodGet, "/api/clips/abc")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

func TestHandleClipDetailNeighbors(t *testing.T) {
	prev, next := int64(41), int64(43)
	q := &stubQuerier{detail: &query.ClipDetail{
		ID: 42, Segments: []query.ClipSegment{},
		PrevClipID: &prev, NextClipID: &next,
	}}
	rec := do(testServer(t, q, nil), http.MethodGet, "/api/clips/42")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var env struct {
		Data struct {
			PrevClipID *int64 `json:"prev_clip_id"`
			NextClipID *int64 `json:"next_clip_id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&env); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if env.Data.PrevClipID == nil || *env.Data.PrevClipID != 41 {
		t.Errorf("prev_clip_id = %v, want 41", env.Data.PrevClipID)
	}
	if env.Data.NextClipID == nil || *env.Data.NextClipID != 43 {
		t.Errorf("next_clip_id = %v, want 43", env.Data.NextClipID)
	}
}

func TestHandleClipTrackEmpty(t *testing.T) {
	rec := do(testServer(t, &stubQuerier{}, nil), http.MethodGet, "/api/clips/7/track")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var env struct {
		Data []any `json:"data"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&env); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(env.Data) != 0 {
		t.Errorf("len(data) = %d, want 0", len(env.Data))
	}
}

func TestHandleClipTrackPoints(t *testing.T) {
	gear := int16(1)
	q := &stubQuerier{clipTrack: []query.ClipTrackPoint{
		{TS: time.Date(2026, 5, 30, 12, 0, 0, 0, time.UTC), Lat: 37.77, Lon: -122.41, Gear: &gear},
	}}
	rec := do(testServer(t, q, nil), http.MethodGet, "/api/clips/7/track")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var env struct {
		Data []struct {
			Lat  float64 `json:"lat"`
			Gear *int16  `json:"gear"`
		} `json:"data"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&env); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(env.Data) != 1 {
		t.Fatalf("len(data) = %d, want 1", len(env.Data))
	}
	if env.Data[0].Lat != 37.77 {
		t.Errorf("lat = %v, want 37.77", env.Data[0].Lat)
	}
	if env.Data[0].Gear == nil || *env.Data[0].Gear != 1 {
		t.Errorf("gear = %v, want 1", env.Data[0].Gear)
	}
}

func TestHandleClipTrackBadID(t *testing.T) {
	rec := do(testServer(t, &stubQuerier{}, nil), http.MethodGet, "/api/clips/bad/track")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

func TestHandleAPINotFound(t *testing.T) {
	rec := do(testServer(t, &stubQuerier{}, nil), http.MethodGet, "/api/nonexistent")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
	e := decodeEnvelope(t, rec)
	if e.Error == nil || e.Error.Code != codeNotFound {
		t.Fatalf("error = %+v, want not_found", e.Error)
	}
}

func TestHandleClipsMethodNotAllowed(t *testing.T) {
	rec := do(testServer(t, &stubQuerier{}, nil), http.MethodPost, "/api/clips")
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
}

// With the SPA embedded, non-GET requests to API paths must still be
// rejected rather than answered with index.html, while GETs of unknown
// non-API paths fall through to the SPA.
func TestSPAFallbackIsGETOnly(t *testing.T) {
	srv := testServer(t, &stubQuerier{}, nil)
	srv.deps.SPA = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("<!doctype html>spa"))
	})
	srv.srv.Handler = srv.handler()
	for _, tc := range []struct {
		method, path string
		want         int
		spa          bool
	}{
		{http.MethodPost, "/api/clips", http.StatusMethodNotAllowed, false},
		{http.MethodDelete, "/api/clips/1", http.StatusMethodNotAllowed, false},
		{http.MethodPost, "/api/nope", http.StatusMethodNotAllowed, false},
		{http.MethodGet, "/api/nope", http.StatusNotFound, false},
		{http.MethodGet, "/clip/42", http.StatusOK, true},
		{http.MethodHead, "/", http.StatusOK, true},
	} {
		rec := do(srv, tc.method, tc.path)
		gotSPA := strings.Contains(rec.Body.String(), "spa")
		if rec.Code != tc.want || gotSPA != tc.spa {
			t.Errorf("%s %s = %d spa=%v, want %d spa=%v", tc.method, tc.path, rec.Code, gotSPA, tc.want, tc.spa)
		}
	}
}

// --- media handlers (real resolver over a temp dir) ---

func tempResolver(t *testing.T) (*media.Resolver, string) {
	t.Helper()
	dir := t.TempDir()
	clipDir := filepath.Join(dir, "SavedClips", "2026-05-30_12-00-00")
	if err := os.MkdirAll(clipDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(clipDir, "2026-05-30_12-00-00-front.mp4"), []byte("0123456789abcdef"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := media.NewResolver(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = res.Close() })
	return res, "SavedClips/2026-05-30_12-00-00/2026-05-30_12-00-00-front.mp4"
}

func TestHandleMediaRange(t *testing.T) {
	res, rel := tempResolver(t)
	srv := testServer(t, &stubQuerier{segRel: rel}, res)

	req := httptest.NewRequest(http.MethodGet, "/api/media/1", nil)
	req.Header.Set("Range", "bytes=0-3")
	rec := httptest.NewRecorder()
	srv.routes().ServeHTTP(rec, req)

	if rec.Code != http.StatusPartialContent {
		t.Fatalf("status = %d, want 206", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "video/mp4" {
		t.Errorf("content-type = %q, want video/mp4", ct)
	}
	if body := rec.Body.String(); body != "0123" {
		t.Errorf("body = %q, want 0123", body)
	}
}

func TestHandleMediaTraversalRejected(t *testing.T) {
	res, _ := tempResolver(t)
	srv := testServer(t, &stubQuerier{segRel: "../escape.mp4"}, res)
	rec := do(srv, http.MethodGet, "/api/media/1")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
}

func TestHandleMediaMissingSegment(t *testing.T) {
	res, _ := tempResolver(t)
	srv := testServer(t, &stubQuerier{segErr: pgx.ErrNoRows}, res)
	rec := do(srv, http.MethodGet, "/api/media/1")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
}

func TestHandleDownloadSegment(t *testing.T) {
	res, rel := tempResolver(t)
	srv := testServer(t, &stubQuerier{segRel: rel}, res)
	rec := do(srv, http.MethodGet, "/api/download/1")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	cd := rec.Header().Get("Content-Disposition")
	if cd != `attachment; filename="2026-05-30_12-00-00-front.mp4"` {
		t.Errorf("content-disposition = %q", cd)
	}
}

func TestHandleDownloadClipZip(t *testing.T) {
	res, rel := tempResolver(t)
	q := &stubQuerier{zip: &query.ClipZipInfo{
		ClipTS:   time.Date(2026, 5, 30, 12, 0, 0, 0, time.UTC),
		RelPaths: []string{rel},
	}}
	srv := testServer(t, q, res)
	rec := do(srv, http.MethodGet, "/api/download/clip/1")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/zip" {
		t.Errorf("content-type = %q, want application/zip", ct)
	}
	if cd := rec.Header().Get("Content-Disposition"); cd != `attachment; filename="2026-05-30_12-00-00.zip"` {
		t.Errorf("content-disposition = %q", cd)
	}
}

func TestHandleThumbMissing(t *testing.T) {
	res, _ := tempResolver(t)
	srv := testServer(t, &stubQuerier{thumbErr: pgx.ErrNoRows}, res)
	rec := do(srv, http.MethodGet, "/api/thumb/1")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
}

func TestHandleTrack(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	q := &stubQuerier{carID: 1, track: []query.TrackPoint{
		{TS: t0, Lat: 30, Lon: -91, ClipID: 1},
		{TS: t0.Add(time.Second), Lat: 30.001, Lon: -91, ClipID: 1},
	}}
	srv := testServer(t, q, nil)

	rec := do(srv, http.MethodGet, "/api/track?from=2026-01-01&to=2026-01-01")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body)
	}
	if q.trackMaxRows != srv.deps.Cfg.TrackMaxRows {
		t.Errorf("Track maxRows = %d, want TrackMaxRows %d", q.trackMaxRows, srv.deps.Cfg.TrackMaxRows)
	}
	var env struct {
		Data [][]query.TrackPoint `json:"data"`
		Meta map[string]any       `json:"meta"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&env); err != nil {
		t.Fatal(err)
	}
	if len(env.Data) != 1 || env.Meta["sampled"] != false || env.Meta["thinned"] != false || env.Meta["total"] != float64(2) {
		t.Errorf("data=%v meta=%v", env.Data, env.Meta)
	}

	q.trackSampled = true
	rec = do(srv, http.MethodGet, "/api/track?from=2026-01-01&to=2026-01-01")
	if err := json.NewDecoder(rec.Body).Decode(&env); err != nil {
		t.Fatal(err)
	}
	if env.Meta["sampled"] != true || env.Meta["simplified"] != true || env.Meta["thinned"] != true {
		t.Errorf("sampled meta = %v", env.Meta)
	}

	if rec := do(srv, http.MethodGet, "/api/track?from=2026-01-02&to=2026-01-01"); rec.Code != http.StatusBadRequest {
		t.Errorf("reversed range status = %d, want 400", rec.Code)
	}
}

func TestHandleCalendarTimeZones(t *testing.T) {
	q := &stubQuerier{carID: 1}
	srv := testServer(t, q, nil)
	if rec := do(srv, http.MethodGet, "/api/calendar?tz=Local"); rec.Code != http.StatusBadRequest {
		t.Errorf("tz=Local: status %d, want 400 (Postgres has no Local zone)", rec.Code)
	}
	q.calendarErr = &pgconn.PgError{Code: "22023", Message: `time zone "X" not recognized`}
	if rec := do(srv, http.MethodGet, "/api/calendar?tz=UTC"); rec.Code != http.StatusBadRequest {
		t.Errorf("zone rejected by Postgres: status %d, want 400", rec.Code)
	}
}

func TestHandleClipTrackMissingClip(t *testing.T) {
	srv := testServer(t, &stubQuerier{clipTrackErr: pgx.ErrNoRows}, nil)
	if rec := do(srv, http.MethodGet, "/api/clips/42/track"); rec.Code != http.StatusNotFound {
		t.Errorf("status %d, want 404", rec.Code)
	}
}

func TestHandleCalendarInvalidTZ(t *testing.T) {
	rec := do(testServer(t, &stubQuerier{carID: 1}, nil), http.MethodGet, "/api/calendar?tz=Not/AReal_Zone")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	e := decodeEnvelope(t, rec)
	if e.Error == nil || e.Error.Code != codeBadRequest {
		t.Fatalf("error = %+v, want bad_request", e.Error)
	}
}

func TestHandleCalendarValidTZ(t *testing.T) {
	rec := do(testServer(t, &stubQuerier{carID: 1}, nil), http.MethodGet, "/api/calendar?tz=America/Los_Angeles")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
}
