package api

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/jacobalberty/dashmap/internal/config"
	"github.com/jacobalberty/dashmap/internal/db"
	"github.com/jacobalberty/dashmap/internal/media"
)

// Deps are the dependencies the HTTP server needs. Querier is an interface so
// handlers can be unit-tested with a stub; Resolver is concrete (tests use a real
// resolver over a temp directory).
type Deps struct {
	Querier  Querier
	Resolver *media.Resolver
	Pinger   db.Pinger
	Cfg      *config.Config
	// SPA serves the embedded web app for any GET not matched by an API or
	// health route. Nil when the binary is built without the SPA.
	SPA http.Handler
}

type Server struct {
	srv  *http.Server
	deps Deps
	// cancelRequests cancels every request's context; Shutdown calls it so
	// in-flight database queries stop instead of holding the pool open.
	cancelRequests context.CancelFunc
}

func NewServer(addr string, deps Deps) *Server {
	s := &Server{deps: deps}
	base, cancel := context.WithCancel(context.Background())
	s.cancelRequests = cancel
	s.srv = &http.Server{
		Addr:              addr,
		Handler:           s.handler(),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       120 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return base },
		// WriteTimeout intentionally unset: range-streaming needs unbounded writes.
	}
	return s
}

// handler is the full request chain: logging outermost, then panic recovery
// (inside logging, so panicking requests are logged), then security headers.
func (s *Server) handler() http.Handler {
	return chain(s.routes(), withLogging, withRecovery, withSecurityHeaders)
}

func (s *Server) Start() error {
	ln, err := net.Listen("tcp", s.srv.Addr)
	if err != nil {
		return err
	}
	slog.Info("listening", "addr", ln.Addr().String())
	return s.srv.Serve(ln)
}

// Shutdown stops accepting requests and waits for in-flight ones until ctx is
// done. Browsers keep video responses open for as long as a clip plays, so
// waiting alone may never finish: at the deadline the remaining connections
// are closed. Either way every request context is cancelled on return.
func (s *Server) Shutdown(ctx context.Context) error {
	defer s.cancelRequests()
	err := s.srv.Shutdown(ctx)
	if errors.Is(err, context.DeadlineExceeded) {
		slog.Warn("shutdown: closing connections still open at the deadline")
		return s.srv.Close()
	}
	return err
}
