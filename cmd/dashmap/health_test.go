package main

import (
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestProbeLivez(t *testing.T) {
	status := http.StatusOK
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/livez" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(status)
	}))
	defer ts.Close()
	u, _ := url.Parse(ts.URL)

	if err := probeLivez(u.Host); err != nil {
		t.Fatalf("want healthy, got %v", err)
	}
	status = http.StatusServiceUnavailable
	if err := probeLivez(u.Host); err == nil {
		t.Fatal("want error on 503")
	}
	if err := probeLivez("not-an-addr"); err == nil {
		t.Fatal("want error on bad addr")
	}
}

func TestCheckWorkerHeartbeat(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hb")
	now := time.Now()
	if err := checkWorkerHeartbeat(path, now); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("no file: err = %v, want fs.ErrNotExist so /livez is probed instead", err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkWorkerHeartbeat(path, now); err != nil {
		t.Errorf("fresh heartbeat: %v", err)
	}
	if err := checkWorkerHeartbeat(path, now.Add(workerStaleAfter+time.Minute)); err == nil {
		t.Error("stale heartbeat: want an error")
	}
}
