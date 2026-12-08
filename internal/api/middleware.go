package api

import (
	"io"
	"log/slog"
	"net/http"
	"runtime/debug"
	"slices"
	"strings"
	"time"
)

// statusRecorder records a response's status and size for the request log.
// It forwards ReadFrom so http.ServeContent can still use sendfile for video,
// and Unwrap so http.ResponseController reaches the real writer (deadlines,
// flushing).
type statusRecorder struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
	bytes       int64
}

func (r *statusRecorder) WriteHeader(code int) {
	if !r.wroteHeader {
		r.status = code
		r.wroteHeader = true
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	r.wroteHeader = true
	n, err := r.ResponseWriter.Write(b)
	r.bytes += int64(n)
	return n, err
}

func (r *statusRecorder) ReadFrom(src io.Reader) (int64, error) {
	r.wroteHeader = true
	var n int64
	var err error
	if rf, ok := r.ResponseWriter.(io.ReaderFrom); ok {
		n, err = rf.ReadFrom(src)
	} else {
		n, err = io.Copy(struct{ io.Writer }{r.ResponseWriter}, src)
	}
	r.bytes += n
	return n, err
}

func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// HeaderWritten reports whether the response has started, for withRecovery.
func (r *statusRecorder) HeaderWritten() bool { return r.wroteHeader }

// contentSecurityPolicy limits what the SPA can load. MapLibre runs its worker
// from a same-origin asset (blob: is kept for its fallback), and the basemap
// style fetches sprites and glyphs from protomaps.github.io. Inline styles are
// allowed because Vue and MapLibre set element styles at runtime; scripts are
// same-origin only.
const contentSecurityPolicy = "default-src 'self'; " +
	"script-src 'self'; " +
	"worker-src 'self' blob:; " +
	"style-src 'self' 'unsafe-inline'; " +
	"img-src 'self' data: blob: https://protomaps.github.io; " +
	"connect-src 'self' https://protomaps.github.io; " +
	"media-src 'self' blob:; " +
	"object-src 'none'; " +
	"base-uri 'self'; " +
	"form-action 'self'; " +
	"frame-ancestors 'none'"

// withSecurityHeaders sets headers that stop the app being framed by another
// site, stop browsers from guessing content types, and limit what a page can
// load. dashmap has no authentication and exposes location history, so it must
// not be embeddable by third-party pages.
func withSecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", contentSecurityPolicy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

// withRecovery turns a handler panic into a JSON 500. It must run inside
// withLogging, whose writer tells it whether the response has started: once
// it has (mid-stream), a 500 can no longer be sent and writing an error body
// would corrupt the video or zip being streamed, so the connection is aborted
// instead. http.ErrAbortHandler is net/http's own "abort quietly" signal and is
// passed through untouched.
func withRecovery(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			rec := recover()
			if rec == nil {
				return
			}
			if rec == http.ErrAbortHandler {
				panic(rec)
			}
			slog.Error("panic recovered", "panic", rec, "stack", string(debug.Stack()))
			if hw, ok := w.(interface{ HeaderWritten() bool }); ok && hw.HeaderWritten() {
				panic(http.ErrAbortHandler)
			}
			writeErr(w, http.StatusInternalServerError, codeInternal, "internal server error")
		}()
		next.ServeHTTP(w, r)
	})
}

func withLogging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		safePath := strings.ReplaceAll(r.URL.Path, "\n", "")
		safePath = strings.ReplaceAll(safePath, "\r", "")
		slog.Info("request",
			"method", r.Method,
			"path", safePath,
			"status", rec.status,
			"bytes", rec.bytes,
			"duration_ms", time.Since(start).Milliseconds(),
		)
	})
}

func chain(h http.Handler, middlewares ...func(http.Handler) http.Handler) http.Handler {
	for _, middleware := range slices.Backward(middlewares) {
		h = middleware(h)
	}
	return h
}
