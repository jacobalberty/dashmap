package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/jacobalberty/dashmap/internal/config"
)

// version is stamped at build time via -ldflags "-X main.version=...".
var version = "dev"

// runHealthcheck exits non-zero if this container's process is unhealthy. The
// distroless runtime image has no shell, wget or curl, so container
// healthchecks run this subcommand instead. The image's HEALTHCHECK is shared
// by serve and worker: a worker (which serves no HTTP) leaves a heartbeat
// file, so if one exists its age is checked; otherwise /livez is probed.
func runHealthcheck() {
	err := checkWorkerHeartbeat(config.WorkerHeartbeatFile(), time.Now())
	if errors.Is(err, fs.ErrNotExist) {
		err = probeLivez(os.Getenv("HTTP_ADDR"))
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "healthcheck: %v\n", err)
		os.Exit(1)
	}
}

// workerStaleAfter is how old the worker's heartbeat file may get: a few
// missed heartbeats, as the API allows before reporting the worker stale.
const workerStaleAfter = 3 * config.WorkerHeartbeat

// checkWorkerHeartbeat returns an error wrapping fs.ErrNotExist if there is no
// heartbeat file (not a worker), or an error if it is too old.
func checkWorkerHeartbeat(path string, now time.Time) error {
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	if age := now.Sub(fi.ModTime()); age > workerStaleAfter {
		return fmt.Errorf("worker heartbeat is %s old", age.Round(time.Second))
	}
	return nil
}

func probeLivez(addr string) error {
	if addr == "" {
		addr = ":8080"
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid HTTP_ADDR %q: %w", addr, err)
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+net.JoinHostPort(host, port)+"/livez", nil) //nolint:gosec // G704: target is the operator-set HTTP_ADDR on loopback
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req) //nolint:gosec // G704: see above
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("unexpected status %s", resp.Status)
	}
	return nil
}
