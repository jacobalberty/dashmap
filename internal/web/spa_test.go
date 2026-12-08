package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestSPAHandler(t *testing.T) {
	fsys := fstest.MapFS{
		"index.html":       {Data: []byte("<!doctype html><title>app</title>")},
		"assets/app-1.js":  {Data: []byte("console.log(1)")},
		"assets/app-1.css": {Data: []byte("body{}")},
	}
	h := newSPAHandler(fsys)

	tests := []struct {
		path     string
		status   int
		wantBody string
		wantType string
	}{
		{"/", http.StatusOK, "<title>app</title>", "text/html"},
		{"/clip/42", http.StatusOK, "<title>app</title>", "text/html"},
		{"/assets/app-1.js", http.StatusOK, "console.log(1)", "javascript"},
		{"/assets/app-1.css", http.StatusOK, "body{}", "text/css"},
		// A missing asset must 404, not come back as index.html.
		{"/assets/maplibre-gl-worker.mjs", http.StatusNotFound, "", ""},
		{"/favicon.ico", http.StatusNotFound, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tt.path, nil))
			if rec.Code != tt.status {
				t.Fatalf("status = %d, want %d", rec.Code, tt.status)
			}
			if strings.Contains(rec.Body.String(), "<title>app</title>") && tt.status == http.StatusNotFound {
				t.Fatalf("404 response served index.html")
			}
			if tt.wantBody != "" && !strings.Contains(rec.Body.String(), tt.wantBody) {
				t.Errorf("body = %q, want it to contain %q", rec.Body.String(), tt.wantBody)
			}
			if ct := rec.Header().Get("Content-Type"); tt.wantType != "" && !strings.Contains(ct, tt.wantType) {
				t.Errorf("Content-Type = %q, want it to contain %q", ct, tt.wantType)
			}
		})
	}
}

func TestSPAHandlerCachingAndDirectories(t *testing.T) {
	fsys := fstest.MapFS{
		"index.html":      {Data: []byte("<!doctype html><title>app</title>")},
		"assets/app-1.js": {Data: []byte("console.log(1)")},
	}
	h := newSPAHandler(fsys)
	for _, tc := range []struct {
		path, cache string
		status      int
	}{
		{"/assets/app-1.js", "public, max-age=31536000, immutable", http.StatusOK},
		{"/", "no-cache", http.StatusOK},
		{"/clip/42", "no-cache", http.StatusOK},
		{"/assets", "", http.StatusNotFound},
		{"/assets/", "", http.StatusNotFound},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if rec.Code != tc.status || rec.Header().Get("Cache-Control") != tc.cache {
			t.Errorf("%s: status %d Cache-Control %q, want %d %q",
				tc.path, rec.Code, rec.Header().Get("Cache-Control"), tc.status, tc.cache)
		}
	}
}
