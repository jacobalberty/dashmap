package config

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// WorkerHeartbeat is how often the ingest worker records that it is alive. The
// API reports the worker as live while the last heartbeat is recent.
const WorkerHeartbeat = time.Minute

// WorkerHeartbeatFile is touched by the worker on every successful heartbeat.
// The container healthcheck checks its age, since the worker serves no HTTP.
// Each container has its own temp directory, so serve never sees it.
func WorkerHeartbeatFile() string {
	return filepath.Join(os.TempDir(), "dashmap-worker.heartbeat")
}

type Config struct {
	HTTPAddr          string
	DatabaseURL       string
	VideoRoot         string
	DefaultFPS        float64
	ScanInterval      time.Duration // periodic full rescan; 0 = never (watch mode only)
	Watch             bool          // re-ingest on filesystem events instead of polling
	WatchDebounce     time.Duration // quiet period after the last event before ingesting
	LogLevel          string
	LogFormat         string
	AutoMigrate       bool
	CarKey            string
	CarDisplayName    string
	SEISampleRate     float64
	IngestConcurrency int

	// Basemap
	BasemapPMTiles string // absolute path to a .pmtiles file; empty = disabled

	// API
	ZipCompression    string        // "store" | "deflate"
	TrackGap          time.Duration // gap that starts a new track run
	TrackSimplifyM    float64       // Douglas–Peucker tolerance, metres
	TrackMaxPoints    int           // hard cap on /api/track points
	TrackMaxRows      int           // most track points /api/track loads before sampling
	ClipMarkersMax    int           // hard cap on /api/clip-markers rows
	ClipsDefaultLimit int           // default /api/clips page size
	ClipsMaxLimit     int           // max /api/clips page size
	StreamIdleTimeout time.Duration // longest a client may stall a video/zip stream
	PruneMissing      bool          // delete rows for footage no longer on disk
	PruneMaxFraction  float64       // refuse to prune more than this share of a car's segments in one scan
}

// Load reads the configuration from the environment.
func Load() (*Config, error) { return load(os.Getenv) }

// Defaults returns the configuration with every setting at its default, as
// Load would with an empty environment. Tests use it instead of copying the
// defaults by hand.
func Defaults() *Config {
	c, err := load(func(string) string { return "" })
	if err != nil {
		panic("config: defaults do not validate: " + err.Error())
	}
	return c
}

func load(getenv func(string) string) (*Config, error) {
	e := env(getenv)
	c := &Config{
		HTTPAddr:       e.str("HTTP_ADDR", ":8080"),
		DatabaseURL:    e("DATABASE_URL"),
		VideoRoot:      e("VIDEO_ROOT"),
		LogLevel:       e.str("LOG_LEVEL", "info"),
		LogFormat:      e.str("LOG_FORMAT", "json"),
		CarKey:         e.str("CAR_KEY", "default"),
		CarDisplayName: e("CAR_DISPLAY_NAME"),
		BasemapPMTiles: e("BASEMAP_PMTILES"),
		ZipCompression: e.str("ZIP_COMPRESSION", "store"),
	}

	var err error
	if c.AutoMigrate, err = e.bool("AUTO_MIGRATE", true); err != nil {
		return nil, err
	}

	fps, err := strconv.ParseFloat(e.str("DEFAULT_FPS", "36"), 64)
	if err != nil {
		return nil, fmt.Errorf("invalid DEFAULT_FPS: %w", err)
	}
	if !(fps > 0) { // also rejects NaN
		return nil, fmt.Errorf("invalid DEFAULT_FPS %v: must be > 0", fps)
	}
	c.DefaultFPS = fps

	if c.Watch, err = e.bool("WATCH", true); err != nil {
		return nil, err
	}

	// With watching on, a periodic full rescan is only a safety net, so it is off
	// unless asked for; when polling it is the only way new footage is found.
	defInterval := "5m"
	if c.Watch {
		defInterval = "0"
	}
	interval, err := time.ParseDuration(e.str("SCAN_INTERVAL", defInterval))
	if err != nil {
		return nil, fmt.Errorf("invalid SCAN_INTERVAL: %w", err)
	}
	if interval < 0 || (interval == 0 && !c.Watch) {
		return nil, fmt.Errorf("invalid SCAN_INTERVAL %q: must be > 0 (or 0 to disable when WATCH=true)", interval)
	}
	c.ScanInterval = interval

	debounce, err := time.ParseDuration(e.str("WATCH_DEBOUNCE", "30s"))
	if err != nil {
		return nil, fmt.Errorf("invalid WATCH_DEBOUNCE: %w", err)
	}
	if debounce <= 0 {
		return nil, fmt.Errorf("invalid WATCH_DEBOUNCE %q: must be > 0", debounce)
	}
	c.WatchDebounce = debounce

	seiRate, err := strconv.ParseFloat(e.str("SEI_SAMPLE_RATE", "1.0"), 64)
	if err != nil {
		return nil, fmt.Errorf("invalid SEI_SAMPLE_RATE: %w", err)
	}
	if !(seiRate > 0) { // a rate of 0 would silently drop every track point
		return nil, fmt.Errorf("invalid SEI_SAMPLE_RATE %v: must be > 0", seiRate)
	}
	c.SEISampleRate = seiRate

	if c.IngestConcurrency, err = e.posInt("INGEST_CONCURRENCY", runtime.NumCPU()); err != nil {
		return nil, err
	}

	if c.ZipCompression != "store" && c.ZipCompression != "deflate" {
		return nil, fmt.Errorf("invalid ZIP_COMPRESSION %q: want store or deflate", c.ZipCompression)
	}

	trackGap, err := time.ParseDuration(e.str("TRACK_GAP", "2m"))
	if err != nil {
		return nil, fmt.Errorf("invalid TRACK_GAP: %w", err)
	}
	c.TrackGap = trackGap

	simplify, err := strconv.ParseFloat(e.str("TRACK_SIMPLIFY_M", "5"), 64)
	if err != nil {
		return nil, fmt.Errorf("invalid TRACK_SIMPLIFY_M: %w", err)
	}
	if !(simplify >= 0) {
		return nil, fmt.Errorf("invalid TRACK_SIMPLIFY_M %v: must be >= 0", simplify)
	}
	c.TrackSimplifyM = simplify

	c.TrackMaxPoints, err = e.posInt("TRACK_MAX_POINTS", 10000)
	if err != nil {
		return nil, err
	}
	c.TrackMaxRows, err = e.posInt("TRACK_MAX_ROWS", 250000)
	if err != nil {
		return nil, err
	}
	c.ClipMarkersMax, err = e.posInt("CLIP_MARKERS_MAX", 10000)
	if err != nil {
		return nil, err
	}
	c.ClipsDefaultLimit, err = e.posInt("CLIPS_DEFAULT_LIMIT", 500)
	if err != nil {
		return nil, err
	}
	c.ClipsMaxLimit, err = e.posInt("CLIPS_MAX_LIMIT", 2000)
	if err != nil {
		return nil, err
	}
	idle, err := time.ParseDuration(e.str("STREAM_IDLE_TIMEOUT", "2m"))
	if err != nil || idle <= 0 {
		return nil, fmt.Errorf("invalid STREAM_IDLE_TIMEOUT %q: want a positive duration", e.str("STREAM_IDLE_TIMEOUT", ""))
	}
	c.StreamIdleTimeout = idle
	if c.PruneMissing, err = e.bool("PRUNE_MISSING", true); err != nil {
		return nil, err
	}
	frac, err := strconv.ParseFloat(e.str("PRUNE_MAX_FRACTION", "0.5"), 64)
	if err != nil || !(frac > 0 && frac <= 1) {
		return nil, fmt.Errorf("invalid PRUNE_MAX_FRACTION %q: want a number in (0, 1]", e.str("PRUNE_MAX_FRACTION", ""))
	}
	c.PruneMaxFraction = frac
	if c.ClipsDefaultLimit > c.ClipsMaxLimit {
		return nil, fmt.Errorf("CLIPS_DEFAULT_LIMIT (%d) must not exceed CLIPS_MAX_LIMIT (%d)",
			c.ClipsDefaultLimit, c.ClipsMaxLimit)
	}

	return c, nil
}

// env looks settings up by name; Load uses os.Getenv.
type env func(string) string

func (e env) str(key, def string) string {
	if v := e(key); v != "" {
		return v
	}
	return def
}

// bool parses a boolean setting. A value that does not parse is an error
// rather than the default: AUTO_MIGRATE=flase must not mean "migrate".
func (e env) bool(key string, def bool) (bool, error) {
	v := e(key)
	if v == "" {
		return def, nil
	}
	b, err := strconv.ParseBool(strings.TrimSpace(v))
	if err != nil {
		return false, fmt.Errorf("invalid %s %q: want true or false", key, v)
	}
	return b, nil
}

func (e env) posInt(key string, def int) (int, error) {
	n, err := strconv.Atoi(e.str(key, strconv.Itoa(def)))
	if err != nil || n < 1 {
		return 0, fmt.Errorf("invalid %s: want a positive integer", key)
	}
	return n, nil
}

// Require returns an error naming the first of the given settings that is
// empty. Which settings are required depends on the command being run.
func (c *Config) Require(names ...string) error {
	values := map[string]string{
		"DATABASE_URL": c.DatabaseURL,
		"VIDEO_ROOT":   c.VideoRoot,
	}
	for _, n := range names {
		v, known := values[n]
		if !known {
			return fmt.Errorf("config: Require(%q): unknown setting", n)
		}
		if v == "" {
			return fmt.Errorf("%s is required", n)
		}
	}
	return nil
}
