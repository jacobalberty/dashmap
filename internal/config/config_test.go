package config

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestLoadDefaults(t *testing.T) {
	// Clear relevant env vars so defaults apply.
	for _, k := range []string{
		"HTTP_ADDR", "DATABASE_URL", "VIDEO_ROOT", "DEFAULT_FPS", "SCAN_INTERVAL", "WATCH", "WATCH_DEBOUNCE", "LOG_LEVEL", "LOG_FORMAT", "AUTO_MIGRATE",
		"ZIP_COMPRESSION", "TRACK_GAP", "TRACK_SIMPLIFY_M", "TRACK_MAX_POINTS", "TRACK_MAX_ROWS", "CLIP_MARKERS_MAX", "CLIPS_DEFAULT_LIMIT", "CLIPS_MAX_LIMIT",
	} {
		_ = os.Unsetenv(k)
	}

	c, err := Load()
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}

	if c.HTTPAddr != ":8080" {
		t.Errorf("HTTPAddr = %q, want :8080", c.HTTPAddr)
	}
	if c.DefaultFPS != 36 {
		t.Errorf("DefaultFPS = %v, want 36", c.DefaultFPS)
	}
	if !c.Watch {
		t.Error("Watch = false, want true")
	}
	if c.ScanInterval != 0 {
		t.Errorf("ScanInterval = %v, want 0 (no periodic rescan while watching)", c.ScanInterval)
	}
	if c.WatchDebounce != 30*time.Second {
		t.Errorf("WatchDebounce = %v, want 30s", c.WatchDebounce)
	}
	if c.LogLevel != "info" {
		t.Errorf("LogLevel = %q, want info", c.LogLevel)
	}
	if c.LogFormat != "json" {
		t.Errorf("LogFormat = %q, want json", c.LogFormat)
	}
	if !c.AutoMigrate {
		t.Error("AutoMigrate = false, want true")
	}
	if c.ZipCompression != "store" {
		t.Errorf("ZipCompression = %q, want store", c.ZipCompression)
	}
	if c.TrackGap != 2*time.Minute {
		t.Errorf("TrackGap = %v, want 2m", c.TrackGap)
	}
	if c.TrackSimplifyM != 5 {
		t.Errorf("TrackSimplifyM = %v, want 5", c.TrackSimplifyM)
	}
	if c.TrackMaxPoints != 10000 {
		t.Errorf("TrackMaxPoints = %d, want 10000", c.TrackMaxPoints)
	}
	if c.TrackMaxRows != 250000 {
		t.Errorf("TrackMaxRows = %d, want 250000", c.TrackMaxRows)
	}
	if c.ClipMarkersMax != 10000 {
		t.Errorf("ClipMarkersMax = %d, want 10000", c.ClipMarkersMax)
	}
	if c.ClipsDefaultLimit != 500 {
		t.Errorf("ClipsDefaultLimit = %d, want 500", c.ClipsDefaultLimit)
	}
	if c.ClipsMaxLimit != 2000 {
		t.Errorf("ClipsMaxLimit = %d, want 2000", c.ClipsMaxLimit)
	}
}

func TestLoadAPIEnvOverride(t *testing.T) {
	t.Setenv("ZIP_COMPRESSION", "deflate")
	t.Setenv("TRACK_GAP", "90s")
	t.Setenv("TRACK_SIMPLIFY_M", "10")
	t.Setenv("TRACK_MAX_POINTS", "5000")
	t.Setenv("CLIPS_DEFAULT_LIMIT", "100")

	c, err := Load()
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}
	if c.ZipCompression != "deflate" {
		t.Errorf("ZipCompression = %q, want deflate", c.ZipCompression)
	}
	if c.TrackGap != 90*time.Second {
		t.Errorf("TrackGap = %v, want 90s", c.TrackGap)
	}
	if c.TrackSimplifyM != 10 {
		t.Errorf("TrackSimplifyM = %v, want 10", c.TrackSimplifyM)
	}
	if c.TrackMaxPoints != 5000 {
		t.Errorf("TrackMaxPoints = %d, want 5000", c.TrackMaxPoints)
	}
	if c.ClipsDefaultLimit != 100 {
		t.Errorf("ClipsDefaultLimit = %d, want 100", c.ClipsDefaultLimit)
	}
}

func TestLoadInvalidZipCompression(t *testing.T) {
	t.Setenv("ZIP_COMPRESSION", "gzip")
	if _, err := Load(); err == nil {
		t.Fatal("Load() error = nil, want error for invalid ZIP_COMPRESSION")
	}
}

func TestLoadInvalidTrackMaxPoints(t *testing.T) {
	t.Setenv("TRACK_MAX_POINTS", "0")
	if _, err := Load(); err == nil {
		t.Fatal("Load() error = nil, want error for non-positive TRACK_MAX_POINTS")
	}
}

func TestLoadScanIntervalWithoutWatch(t *testing.T) {
	t.Setenv("WATCH", "false")
	t.Setenv("SCAN_INTERVAL", "")
	c, err := Load()
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}
	if c.ScanInterval != 5*time.Minute {
		t.Errorf("ScanInterval = %v, want 5m when polling", c.ScanInterval)
	}

	t.Setenv("SCAN_INTERVAL", "0")
	if _, err := Load(); err == nil {
		t.Fatal("Load() error = nil, want error for SCAN_INTERVAL=0 with WATCH=false")
	}
}

func TestLoadEnvOverride(t *testing.T) {
	t.Setenv("HTTP_ADDR", ":9090")
	t.Setenv("DEFAULT_FPS", "30")
	t.Setenv("SCAN_INTERVAL", "10m")
	t.Setenv("AUTO_MIGRATE", "false")
	t.Setenv("LOG_FORMAT", "text")

	c, err := Load()
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}

	if c.HTTPAddr != ":9090" {
		t.Errorf("HTTPAddr = %q, want :9090", c.HTTPAddr)
	}
	if c.DefaultFPS != 30 {
		t.Errorf("DefaultFPS = %v, want 30", c.DefaultFPS)
	}
	if c.ScanInterval != 10*time.Minute {
		t.Errorf("ScanInterval = %v, want 10m", c.ScanInterval)
	}
	if c.AutoMigrate {
		t.Error("AutoMigrate = true, want false")
	}
	if c.LogFormat != "text" {
		t.Errorf("LogFormat = %q, want text", c.LogFormat)
	}
}

func TestLoadRejectsBadValues(t *testing.T) {
	for _, tc := range []struct{ key, val, want string }{
		{"AUTO_MIGRATE", "flase", "AUTO_MIGRATE"},
		{"WATCH", "nope", "WATCH"},
		{"DEFAULT_FPS", "0", "DEFAULT_FPS"},
		{"SEI_SAMPLE_RATE", "0", "SEI_SAMPLE_RATE"},
		{"INGEST_CONCURRENCY", "0", "INGEST_CONCURRENCY"},
		{"TRACK_SIMPLIFY_M", "-1", "TRACK_SIMPLIFY_M"},
		{"CLIPS_DEFAULT_LIMIT", "5000", "CLIPS_DEFAULT_LIMIT"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			t.Setenv(tc.key, tc.val)
			_, err := Load()
			if err == nil {
				t.Fatalf("%s=%s: Load() succeeded", tc.key, tc.val)
			}
			if msg := err.Error(); !strings.Contains(msg, tc.want) || strings.Contains(msg, "%!") {
				t.Errorf("%s=%s: error %q", tc.key, tc.val, msg)
			}
		})
	}
}

func TestLoadPruneSettings(t *testing.T) {
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !c.PruneMissing || c.PruneMaxFraction != 0.5 {
		t.Errorf("defaults: PruneMissing=%v PruneMaxFraction=%v", c.PruneMissing, c.PruneMaxFraction)
	}
	for _, v := range []string{"0", "1.5", "x"} {
		t.Setenv("PRUNE_MAX_FRACTION", v)
		if _, err := Load(); err == nil {
			t.Errorf("PRUNE_MAX_FRACTION=%s accepted", v)
		}
	}
}

func TestRequire(t *testing.T) {
	c := &Config{DatabaseURL: "postgres://x"}
	if err := c.Require("DATABASE_URL"); err != nil {
		t.Errorf("Require(DATABASE_URL) = %v", err)
	}
	if err := c.Require("DATABASE_URL", "VIDEO_ROOT"); err == nil || !strings.Contains(err.Error(), "VIDEO_ROOT") {
		t.Errorf("Require(VIDEO_ROOT) = %v, want it named", err)
	}
	if err := c.Require("NOPE"); err == nil {
		t.Error("Require of an unknown setting succeeded")
	}
}
