package api

import (
	"net/url"
	"slices"
	"testing"
)

func TestParseKinds(t *testing.T) {
	got, err := parseKinds(url.Values{"kind": {" saved, sentry ,"}})
	if err != nil || !slices.Equal(got, []string{"saved", "sentry"}) {
		t.Errorf("parseKinds = %v, %v", got, err)
	}
	if got, err := parseKinds(url.Values{}); err != nil || got != nil {
		t.Errorf("empty: %v, %v; want all kinds (nil)", got, err)
	}
	if _, err := parseKinds(url.Values{"kind": {"saved,bogus"}}); err == nil {
		t.Error("unknown kind accepted")
	}
}

func TestParsePage(t *testing.T) {
	for _, tc := range []struct {
		q             url.Values
		limit, offset int
		wantErr       bool
	}{
		{url.Values{}, 500, 0, false},
		{url.Values{"limit": {"50"}, "offset": {"100"}}, 50, 100, false},
		{url.Values{"limit": {"99999"}}, 2000, 0, false}, // capped
		{url.Values{"limit": {"0"}}, 0, 0, true},
		{url.Values{"offset": {"-1"}}, 0, 0, true},
		{url.Values{"limit": {"x"}}, 0, 0, true},
	} {
		limit, offset, err := parsePage(tc.q, 500, 2000)
		if (err != nil) != tc.wantErr || (!tc.wantErr && (limit != tc.limit || offset != tc.offset)) {
			t.Errorf("parsePage(%v) = %d, %d, %v", tc.q, limit, offset, err)
		}
	}
}
