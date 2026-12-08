// Package query is the read-side data layer for the HTTP API. It is
// the counterpart to internal/ingest's write-side store: typed methods returning
// DTOs, raw pgx, no ORM.
package query

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jacobalberty/dashmap/internal/ingest"
)

// Store runs read queries against the pool.
type Store struct {
	pool *pgxpool.Pool

	countsMu sync.Mutex
	counts   map[int64]cachedCounts // by car id
}

// statusCountsTTL is how long Status reuses its row counts. They are full
// count(*)s over tables that grow by millions of track points, and every open
// tab polls /api/status, while nothing in the UI needs them to the second.
const statusCountsTTL = 30 * time.Second

type cachedCounts struct {
	counts StatusCounts
	at     time.Time
}

// New returns a Store backed by pool.
func New(pool *pgxpool.Pool) *Store { return &Store{pool: pool, counts: map[int64]cachedCounts{}} }

// cameraRank returns a SQL "CASE <col> WHEN … END" expression ranking cameras
// in the canonical order, so the DB sorts cameras and segments the same way
// ingest does. col is a fixed column reference from this file and the camera
// literals are fixed identifiers, so nothing here comes from user input.
func cameraRank(col string) string {
	var b strings.Builder
	b.WriteString("CASE " + col)
	for i, c := range ingest.CameraPriority {
		fmt.Fprintf(&b, " WHEN '%s' THEN %d", c, i)
	}
	fmt.Fprintf(&b, " ELSE %d END", len(ingest.CameraPriority))
	return b.String()
}

// queryAll runs sql and scans every row into a T with scan. It always returns
// a non-nil slice on success (so JSON encodes [] rather than null), and closes
// the rows and checks their error, which hand-written loops can forget.
func queryAll[T any](ctx context.Context, pool *pgxpool.Pool, sql string, args []any,
	scan func(row pgx.CollectableRow, v *T) error) ([]T, error) {
	rows, err := pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	out, err := pgx.AppendRows([]T{}, rows, func(row pgx.CollectableRow) (T, error) {
		var v T
		err := scan(row, &v)
		return v, err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func mediaURL(segmentID int64) string    { return fmt.Sprintf("/api/media/%d", segmentID) }
func downloadURL(segmentID int64) string { return fmt.Sprintf("/api/download/%d", segmentID) }
func clipZipURL(clipID int64) string     { return fmt.Sprintf("/api/download/clip/%d", clipID) }
func thumbURL(eventID int64) string      { return fmt.Sprintf("/api/thumb/%d", eventID) }

// ---- DTOs --------------------------------------------------------------------

type Car struct {
	ID           int64   `json:"id"`
	Key          string  `json:"key"`
	DisplayName  *string `json:"display_name"`
	HWGeneration *string `json:"hw_generation"`
}

type CalendarDay struct {
	Date   string `json:"date"` // YYYY-MM-DD (UTC)
	Total  int64  `json:"total"`
	Recent int64  `json:"recent"`
	Saved  int64  `json:"saved"`
	Sentry int64  `json:"sentry"`
}

type ClipListItem struct {
	ID        int64     `json:"id"`
	CarID     int64     `json:"car_id"`
	ClipTS    time.Time `json:"clip_ts"`
	Kind      string    `json:"kind"`
	Lat       *float64  `json:"lat"`
	Lon       *float64  `json:"lon"`
	HasSEI    bool      `json:"has_sei"`
	DurationS *float32  `json:"duration_s"`
	Reason    *string   `json:"reason"`
	City      *string   `json:"city"`
	ThumbURL  *string   `json:"thumb_url"`
	EventID   *int64    `json:"event_id"` // groups clips of one Saved/Sentry event
	Cameras   []string  `json:"cameras"`
}

type ClipMarker struct {
	ID     int64     `json:"id"`
	ClipTS time.Time `json:"clip_ts"`
	Lat    float64   `json:"lat"`
	Lon    float64   `json:"lon"`
	Kind   string    `json:"kind"`
	HasSEI bool      `json:"has_sei"`
}

type TrackPoint struct {
	TS     time.Time `json:"ts"`
	Lat    float64   `json:"lat"`
	Lon    float64   `json:"lon"`
	ClipID int64     `json:"clip_id"`
}

type ClipSegment struct {
	SegmentID   int64  `json:"segment_id"`
	Camera      string `json:"camera"`
	MediaURL    string `json:"media_url"`
	DownloadURL string `json:"download_url"`
	HasSEI      bool   `json:"has_sei"`
	SizeBytes   *int64 `json:"size_bytes"`
}

type ClipTrackPoint struct {
	TS                       time.Time `json:"ts"`
	Lat                      float64   `json:"lat"`
	Lon                      float64   `json:"lon"`
	SpeedMPS                 *float32  `json:"speed_mps"`
	HeadingDeg               *float64  `json:"heading_deg"`
	Gear                     *int16    `json:"gear"`
	Autopilot                *int16    `json:"autopilot"`
	BlinkerLeft              *bool     `json:"blinker_left"`
	BlinkerRight             *bool     `json:"blinker_right"`
	BrakeApplied             *bool     `json:"brake_applied"`
	AcceleratorPedalPosition *float32  `json:"accelerator_pedal_position"`
	SteeringWheelAngle       *float32  `json:"steering_wheel_angle"`
	AccelX                   *float64  `json:"accel_x"`
	AccelY                   *float64  `json:"accel_y"`
	AccelZ                   *float64  `json:"accel_z"`
	SeiVersion               *int32    `json:"sei_version"`
}

type ClipEvent struct {
	EventTS time.Time `json:"event_ts"`
	Reason  *string   `json:"reason"`
	City    *string   `json:"city"`
	Camera  *string   `json:"camera"`
}

type ClipDetail struct {
	ID          int64         `json:"id"`
	CarID       int64         `json:"car_id"`
	ClipTS      time.Time     `json:"clip_ts"`
	Kind        string        `json:"kind"`
	Lat         *float64      `json:"lat"`
	Lon         *float64      `json:"lon"`
	HasSEI      bool          `json:"has_sei"`
	DurationS   *float32      `json:"duration_s"`
	ThumbURL    *string       `json:"thumb_url"`
	DownloadURL string        `json:"download_url"` // zip of all cameras
	Event       *ClipEvent    `json:"event"`
	Segments    []ClipSegment `json:"segments"`
	PrevClipID  *int64        `json:"prev_clip_id"`
	NextClipID  *int64        `json:"next_clip_id"`
}

type StatusCounts struct {
	Cars        int64 `json:"cars"`
	Events      int64 `json:"events"`
	Clips       int64 `json:"clips"`
	Segments    int64 `json:"segments"`
	TrackPoints int64 `json:"track_points"`
}

type ScanCounts struct {
	Processed   int64 `json:"processed"`
	Skipped     int64 `json:"skipped"`
	Errored     int64 `json:"errored"`
	TrackPoints int64 `json:"track_points"`
}

type CarStatus struct {
	CarID               int64      `json:"car_id"`
	Key                 string     `json:"key"`
	LastScanStartedAt   *time.Time `json:"last_scan_started_at"`
	LastScanCompletedAt *time.Time `json:"last_scan_completed_at"`
	Live                bool       `json:"live"`
	LastScan            ScanCounts `json:"last_scan"`
}

type Status struct {
	DBReachable bool         `json:"db_reachable"`
	Counts      StatusCounts `json:"counts"`
	Car         CarStatus    `json:"car"`
}

// ClipZipInfo is the data needed to build a clip download zip.
type ClipZipInfo struct {
	ClipTS   time.Time
	RelPaths []string
}

// ---- Queries -----------------------------------------------------------------

// CarIDByKey returns the id of the car with the given key, or pgx.ErrNoRows.
func (s *Store) CarIDByKey(ctx context.Context, key string) (int64, error) {
	var id int64
	err := s.pool.QueryRow(ctx, `SELECT id FROM cars WHERE key = $1`, key).Scan(&id)
	return id, err
}

// ListCars returns all cars ordered for a selector.
func (s *Store) ListCars(ctx context.Context) ([]Car, error) {
	return queryAll(ctx, s.pool,
		`SELECT id, key, display_name, hw_generation FROM cars ORDER BY display_name NULLS LAST, key`, nil,
		func(row pgx.CollectableRow, c *Car) error {
			return row.Scan(&c.ID, &c.Key, &c.DisplayName, &c.HWGeneration)
		})
}

// Calendar returns per-day clip counts bucketed by tz (e.g. "America/Los_Angeles") in [from, to).
// tz defaults to "UTC" when empty.
func (s *Store) Calendar(ctx context.Context, carID int64, from, to time.Time, tz string) ([]CalendarDay, error) {
	if tz == "" {
		tz = "UTC"
	}
	return queryAll(ctx, s.pool, `
		SELECT (clip_ts AT TIME ZONE $4)::date AS d,
		       count(*)                              AS total,
		       count(*) FILTER (WHERE kind='recent') AS recent,
		       count(*) FILTER (WHERE kind='saved')  AS saved,
		       count(*) FILTER (WHERE kind='sentry') AS sentry
		FROM clips
		WHERE car_id = $1 AND clip_ts >= $2 AND clip_ts < $3
		GROUP BY d
		ORDER BY d`,
		[]any{carID, from, to, tz},
		func(row pgx.CollectableRow, day *CalendarDay) error {
			var d time.Time
			if err := row.Scan(&d, &day.Total, &day.Recent, &day.Saved, &day.Sentry); err != nil {
				return err
			}
			day.Date = d.Format(time.DateOnly)
			return nil
		})
}

// sqlListClips selects a page of a car's clips in [$2, $3), newest first.
// $4 is an optional kind filter (NULL for all kinds).
var sqlListClips = `
	SELECT c.id, c.car_id, c.clip_ts, c.kind, c.lat, c.lon, c.has_sei, c.duration_s,
	       e.reason, e.city, c.event_id, e.thumb_rel_path,
	       COALESCE((SELECT array_agg(camera ORDER BY ` + cameraRank("camera") + `, camera)
	                 FROM segments WHERE clip_id = c.id), '{}') AS cameras
	FROM clips c
	LEFT JOIN events e ON e.id = c.event_id
	WHERE c.car_id = $1 AND c.clip_ts >= $2 AND c.clip_ts < $3
	  AND ($4::text[] IS NULL OR c.kind = ANY($4))
	ORDER BY c.clip_ts DESC, c.id DESC
	LIMIT $5 OFFSET $6`

// ListClips returns a page of clips (newest first) in [from, to), optionally
// filtered by kinds (nil for all). It fetches limit+1 rows to report hasMore.
func (s *Store) ListClips(ctx context.Context, carID int64, from, to time.Time, kinds []string, limit, offset int) (items []ClipListItem, hasMore bool, err error) {
	items, err = queryAll(ctx, s.pool, sqlListClips, []any{carID, from, to, kinds, limit + 1, offset},
		func(row pgx.CollectableRow, it *ClipListItem) error {
			var thumbRel *string
			if err := row.Scan(&it.ID, &it.CarID, &it.ClipTS, &it.Kind, &it.Lat, &it.Lon,
				&it.HasSEI, &it.DurationS, &it.Reason, &it.City, &it.EventID, &thumbRel, &it.Cameras); err != nil {
				return err
			}
			if it.EventID != nil && thumbRel != nil {
				u := thumbURL(*it.EventID)
				it.ThumbURL = &u
			}
			return nil
		})
	if err != nil {
		return nil, false, err
	}
	if len(items) > limit {
		hasMore = true
		items = items[:limit]
	}
	return items, hasMore, nil
}

// ClipMarkers returns up to maxMarkers clips with GPS in [from, to), oldest
// first. It fetches one more to report whether the result was capped.
func (s *Store) ClipMarkers(ctx context.Context, carID int64, from, to time.Time, maxMarkers int) (markers []ClipMarker, capped bool, err error) {
	markers, err = queryAll(ctx, s.pool, `
		SELECT id, clip_ts, lat, lon, kind, has_sei
		FROM clips
		WHERE car_id = $1 AND clip_ts >= $2 AND clip_ts < $3
		  AND lat IS NOT NULL AND lon IS NOT NULL
		ORDER BY clip_ts ASC
		LIMIT $4`,
		[]any{carID, from, to, maxMarkers + 1},
		func(row pgx.CollectableRow, m *ClipMarker) error {
			return row.Scan(&m.ID, &m.ClipTS, &m.Lat, &m.Lon, &m.Kind, &m.HasSEI)
		})
	if err != nil {
		return nil, false, err
	}
	if len(markers) > maxMarkers {
		capped = true
		markers = markers[:maxMarkers]
	}
	return markers, capped, nil
}

// Track returns the GPS points in [from, to) ordered by time, reading at most
// maxRows of them. When the range holds more, it instead returns one point per
// equal-width time bucket (about maxRows in total) and sampled=true, so a wide
// range costs the API bounded memory however much driving it covers.
// Run-splitting and simplification happen in the API layer.
func (s *Store) Track(ctx context.Context, carID int64, from, to time.Time, maxRows int) (pts []TrackPoint, sampled bool, err error) {
	pts, err = s.scanTrack(ctx, `
		SELECT ts, lat, lon, clip_id
		FROM track_points
		WHERE car_id = $1 AND ts >= $2 AND ts < $3
		ORDER BY ts ASC
		LIMIT $4`,
		carID, from, to, maxRows+1)
	if err != nil || len(pts) <= maxRows {
		return pts, false, err
	}
	bucketS := max(to.Sub(from).Seconds()/float64(maxRows), 1)
	pts, err = s.scanTrack(ctx, `
		SELECT DISTINCT ON (floor(extract(epoch FROM ts) / $4)) ts, lat, lon, clip_id
		FROM track_points
		WHERE car_id = $1 AND ts >= $2 AND ts < $3
		ORDER BY floor(extract(epoch FROM ts) / $4), ts`,
		carID, from, to, bucketS)
	return pts, true, err
}

func (s *Store) scanTrack(ctx context.Context, sql string, args ...any) ([]TrackPoint, error) {
	return queryAll(ctx, s.pool, sql, args, func(row pgx.CollectableRow, p *TrackPoint) error {
		return row.Scan(&p.TS, &p.Lat, &p.Lon, &p.ClipID)
	})
}

// ClipDetail returns a clip with its event meta and ordered segments. Returns
// pgx.ErrNoRows if the clip does not exist.
func (s *Store) ClipDetail(ctx context.Context, clipID int64) (*ClipDetail, error) {
	var d ClipDetail
	var eventID *int64
	var thumbRel *string
	var ev ClipEvent
	var evTS *time.Time
	err := s.pool.QueryRow(ctx, `
		SELECT c.id, c.car_id, c.clip_ts, c.kind, c.lat, c.lon, c.has_sei, c.duration_s,
		       c.event_id, e.event_ts, e.reason, e.city, e.camera, e.thumb_rel_path,
		       (SELECT id FROM clips WHERE car_id = c.car_id
		        AND (clip_ts, id) < (c.clip_ts, c.id)
		        ORDER BY clip_ts DESC, id DESC LIMIT 1),
		       (SELECT id FROM clips WHERE car_id = c.car_id
		        AND (clip_ts, id) > (c.clip_ts, c.id)
		        ORDER BY clip_ts ASC, id ASC LIMIT 1)
		FROM clips c
		LEFT JOIN events e ON e.id = c.event_id
		WHERE c.id = $1`,
		clipID,
	).Scan(&d.ID, &d.CarID, &d.ClipTS, &d.Kind, &d.Lat, &d.Lon, &d.HasSEI, &d.DurationS,
		&eventID, &evTS, &ev.Reason, &ev.City, &ev.Camera, &thumbRel,
		&d.PrevClipID, &d.NextClipID)
	if err != nil {
		return nil, err
	}
	d.DownloadURL = clipZipURL(d.ID)
	if eventID != nil {
		if evTS != nil {
			ev.EventTS = *evTS
		}
		d.Event = &ev
		if thumbRel != nil {
			u := thumbURL(*eventID)
			d.ThumbURL = &u
		}
	}

	d.Segments, err = queryAll(ctx, s.pool, `
		SELECT id, camera, has_sei, size_bytes
		FROM segments WHERE clip_id = $1
		ORDER BY `+cameraRank("camera")+`, camera`,
		[]any{clipID},
		func(row pgx.CollectableRow, seg *ClipSegment) error {
			if err := row.Scan(&seg.SegmentID, &seg.Camera, &seg.HasSEI, &seg.SizeBytes); err != nil {
				return err
			}
			seg.MediaURL = mediaURL(seg.SegmentID)
			seg.DownloadURL = downloadURL(seg.SegmentID)
			return nil
		})
	if err != nil {
		return nil, err
	}
	return &d, nil
}

// SegmentRelPath returns the root-relative file path for a segment, or
// pgx.ErrNoRows.
func (s *Store) SegmentRelPath(ctx context.Context, segmentID int64) (string, error) {
	var rel string
	err := s.pool.QueryRow(ctx, `SELECT rel_path FROM segments WHERE id = $1`, segmentID).Scan(&rel)
	return rel, err
}

// ClipZip returns the clip timestamp and the ordered segment paths for a zip
// download. Returns pgx.ErrNoRows if the clip has no segments (or doesn't exist).
func (s *Store) ClipZip(ctx context.Context, clipID int64) (*ClipZipInfo, error) {
	type row struct {
		ts  time.Time
		rel string
	}
	rows, err := queryAll(ctx, s.pool, `
		SELECT c.clip_ts, s.rel_path
		FROM clips c
		JOIN segments s ON s.clip_id = c.id
		WHERE c.id = $1
		ORDER BY `+cameraRank("s.camera")+`, s.camera`,
		[]any{clipID},
		func(r pgx.CollectableRow, v *row) error { return r.Scan(&v.ts, &v.rel) })
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, pgx.ErrNoRows
	}
	info := &ClipZipInfo{ClipTS: rows[0].ts}
	for _, r := range rows {
		info.RelPaths = append(info.RelPaths, r.rel)
	}
	return info, nil
}

// ClipTrack returns all telemetry points for a clip in ascending time order.
// Returns an empty slice (not an error) when the clip has no SEI data, and
// pgx.ErrNoRows when the clip does not exist.
func (s *Store) ClipTrack(ctx context.Context, clipID int64) ([]ClipTrackPoint, error) {
	pts, err := queryAll(ctx, s.pool, `
		SELECT ts, lat, lon, speed_mps, heading_deg, gear, autopilot,
		       blinker_left, blinker_right, brake_applied,
		       accelerator_pedal_position, steering_wheel_angle,
		       accel_x, accel_y, accel_z, sei_version
		FROM track_points WHERE clip_id = $1 ORDER BY ts ASC`,
		[]any{clipID},
		func(row pgx.CollectableRow, p *ClipTrackPoint) error {
			return row.Scan(&p.TS, &p.Lat, &p.Lon, &p.SpeedMPS, &p.HeadingDeg,
				&p.Gear, &p.Autopilot, &p.BlinkerLeft, &p.BlinkerRight, &p.BrakeApplied,
				&p.AcceleratorPedalPosition, &p.SteeringWheelAngle,
				&p.AccelX, &p.AccelY, &p.AccelZ, &p.SeiVersion)
		})
	if err != nil {
		return nil, err
	}
	if len(pts) == 0 {
		var exists bool
		if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM clips WHERE id = $1)`, clipID).Scan(&exists); err != nil {
			return nil, err
		}
		if !exists {
			return nil, pgx.ErrNoRows
		}
	}
	return pts, nil
}

// EventThumbRelPath returns the thumb path for an event, or pgx.ErrNoRows when
// the event does not exist or has no thumbnail.
func (s *Store) EventThumbRelPath(ctx context.Context, eventID int64) (string, error) {
	var rel *string
	err := s.pool.QueryRow(ctx, `SELECT thumb_rel_path FROM events WHERE id = $1`, eventID).Scan(&rel)
	if err != nil {
		return "", err
	}
	if rel == nil {
		return "", pgx.ErrNoRows
	}
	return *rel, nil
}

// statusCounts returns the row counts for Status, cached per car for
// statusCountsTTL.
func (s *Store) statusCounts(ctx context.Context, carID int64) (StatusCounts, error) {
	s.countsMu.Lock()
	c, ok := s.counts[carID]
	s.countsMu.Unlock()
	if ok && time.Since(c.at) < statusCountsTTL {
		return c.counts, nil
	}
	var n StatusCounts
	err := s.pool.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM cars),
		       (SELECT count(*) FROM events WHERE car_id = $1),
		       (SELECT count(*) FROM clips  WHERE car_id = $1),
		       (SELECT count(*) FROM segments s JOIN clips c ON c.id = s.clip_id WHERE c.car_id = $1),
		       (SELECT count(*) FROM track_points WHERE car_id = $1)`,
		carID,
	).Scan(&n.Cars, &n.Events, &n.Clips, &n.Segments, &n.TrackPoints)
	if err != nil {
		return StatusCounts{}, err
	}
	s.countsMu.Lock()
	s.counts[carID] = cachedCounts{counts: n, at: time.Now()}
	s.countsMu.Unlock()
	return n, nil
}

// Status returns per-car counts and the worker scan-state. The car is live while
// the worker's last heartbeat (ingest_state.updated_at) is within liveWindow.
func (s *Store) Status(ctx context.Context, carID int64, key string, liveWindow time.Duration) (*Status, error) {
	st := &Status{DBReachable: true, Car: CarStatus{CarID: carID, Key: key}}
	counts, err := s.statusCounts(ctx, carID)
	if err != nil {
		return nil, err
	}
	st.Counts = counts

	var heartbeat *time.Time
	err = s.pool.QueryRow(ctx, `
		SELECT last_scan_started_at, last_scan_completed_at,
		       clips_processed, clips_skipped, clips_errored, track_points_written,
		       updated_at
		FROM ingest_state WHERE car_id = $1`,
		carID,
	).Scan(&st.Car.LastScanStartedAt, &st.Car.LastScanCompletedAt,
		&st.Car.LastScan.Processed, &st.Car.LastScan.Skipped, &st.Car.LastScan.Errored, &st.Car.LastScan.TrackPoints,
		&heartbeat)
	if err != nil && err != pgx.ErrNoRows {
		return nil, err
	}
	if heartbeat != nil {
		st.Car.Live = time.Since(*heartbeat) < liveWindow
	}
	return st, nil
}
