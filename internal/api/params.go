package api

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// parseTimeParam accepts a bare date (YYYY-MM-DD), full RFC3339, or a naive
// datetime (treated as UTC). isDate reports whether the input was a bare date,
// so callers can expand an end bound to next-midnight.
func parseTimeParam(s string) (t time.Time, isDate bool, err error) {
	if d, e := time.Parse("2006-01-02", s); e == nil {
		return time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, time.UTC), true, nil
	}
	if d, e := time.Parse(time.RFC3339, s); e == nil {
		return d.UTC(), false, nil
	}
	if d, e := time.Parse("2006-01-02T15:04:05", s); e == nil {
		return time.Date(d.Year(), d.Month(), d.Day(), d.Hour(), d.Minute(), d.Second(), d.Nanosecond(), time.UTC), false, nil
	}
	return time.Time{}, false, fmt.Errorf("invalid time %q", s)
}

// parseRange reads the required from/to params and returns a half-open [from, to)
// UTC range. A bare-date `to` expands to the next midnight (whole day included).
func parseRange(r *http.Request) (from, to time.Time, err error) {
	fromStr := r.URL.Query().Get("from")
	toStr := r.URL.Query().Get("to")
	if fromStr == "" || toStr == "" {
		return time.Time{}, time.Time{}, fmt.Errorf("from and to are required")
	}
	from, _, err = parseTimeParam(fromStr)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	var toIsDate bool
	to, toIsDate, err = parseTimeParam(toStr)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	if toIsDate {
		to = to.AddDate(0, 0, 1)
	}
	if !to.After(from) {
		return time.Time{}, time.Time{}, fmt.Errorf("to must be after from")
	}
	return from, to, nil
}

// currentMonthUTC returns [first-of-this-month, first-of-next-month) in UTC.
func currentMonthUTC(now time.Time) (from, to time.Time) {
	y, m, _ := now.UTC().Date()
	from = time.Date(y, m, 1, 0, 0, 0, 0, time.UTC)
	to = from.AddDate(0, 1, 0)
	return from, to
}

// parseID parses a positive int64 path value.
func parseID(s string) (int64, error) {
	id, err := strconv.ParseInt(s, 10, 64)
	if err != nil || id < 1 {
		return 0, fmt.Errorf("invalid id %q", s)
	}
	return id, nil
}

// pathID reads a positive int64 path value. On failure it writes a 400 and
// returns ok=false.
func pathID(w http.ResponseWriter, r *http.Request, name string) (int64, bool) {
	id, err := parseID(r.PathValue(name))
	if err != nil {
		writeErr(w, http.StatusBadRequest, codeBadRequest, err.Error())
		return 0, false
	}
	return id, true
}

// rangeParam reads the required from/to range (see parseRange). On failure it
// writes a 400 and returns ok=false.
func rangeParam(w http.ResponseWriter, r *http.Request) (from, to time.Time, ok bool) {
	from, to, err := parseRange(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, codeBadRequest, err.Error())
		return time.Time{}, time.Time{}, false
	}
	return from, to, true
}

var validKinds = map[string]bool{"recent": true, "saved": true, "sentry": true}

// parseKinds parses a comma-separated ?kind= filter. Empty means all kinds.
func parseKinds(q url.Values) ([]string, error) {
	var kinds []string
	for part := range strings.SplitSeq(q.Get("kind"), ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if !validKinds[part] {
			return nil, fmt.Errorf("invalid kind %q", part)
		}
		kinds = append(kinds, part)
	}
	return kinds, nil
}

// parsePage parses ?limit= (default def, capped at maxLimit) and ?offset=.
func parsePage(q url.Values, def, maxLimit int) (limit, offset int, err error) {
	limit = def
	if v := q.Get("limit"); v != "" {
		if limit, err = strconv.Atoi(v); err != nil || limit < 1 {
			return 0, 0, errors.New("invalid limit")
		}
	}
	limit = min(limit, maxLimit)
	if v := q.Get("offset"); v != "" {
		if offset, err = strconv.Atoi(v); err != nil || offset < 0 {
			return 0, 0, errors.New("invalid offset")
		}
	}
	return limit, offset, nil
}
