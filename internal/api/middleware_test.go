package api

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSecurityHeaders(t *testing.T) {
	srv := NewServer(":0", Deps{Pinger: &stubPinger{}})
	for _, path := range []string{"/livez", "/api/does-not-exist"} {
		rec := httptest.NewRecorder()
		srv.srv.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		h := rec.Header()
		if got := h.Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("%s: X-Content-Type-Options = %q", path, got)
		}
		if got := h.Get("X-Frame-Options"); got != "DENY" {
			t.Errorf("%s: X-Frame-Options = %q", path, got)
		}
		csp := h.Get("Content-Security-Policy")
		for _, want := range []string{"frame-ancestors 'none'", "script-src 'self'", "object-src 'none'"} {
			if !strings.Contains(csp, want) {
				t.Errorf("%s: CSP %q missing %q", path, csp, want)
			}
		}
	}
}

func TestRecovery(t *testing.T) {
	h := chain(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/mid-stream" {
			_, _ = w.Write([]byte("partial video bytes"))
		}
		panic("boom")
	}), withLogging, withRecovery)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/before-write", nil))
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), `"code":"internal"`) {
		t.Errorf("before write: status %d body %q, want a JSON 500", rec.Code, rec.Body)
	}

	// Once bytes are out, the handler must abort rather than append an error.
	rec = httptest.NewRecorder()
	func() {
		defer func() {
			if p := recover(); p != http.ErrAbortHandler {
				t.Errorf("mid-stream panic = %v, want http.ErrAbortHandler", p)
			}
		}()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/mid-stream", nil))
	}()
	if body := rec.Body.String(); body != "partial video bytes" {
		t.Errorf("mid-stream body = %q, want only the streamed bytes", body)
	}
}

type readFromRecorder struct {
	*httptest.ResponseRecorder
	readFromCalled bool
}

func (r *readFromRecorder) ReadFrom(src io.Reader) (int64, error) {
	r.readFromCalled = true
	return io.Copy(r.ResponseRecorder, src)
}

// Wrapping the writer for logging must not hide ReadFrom (sendfile for media)
// or the underlying writer from http.ResponseController.
func TestStatusRecorderPassesThrough(t *testing.T) {
	inner := &readFromRecorder{ResponseRecorder: httptest.NewRecorder()}
	rec := &statusRecorder{ResponseWriter: inner, status: http.StatusOK}
	// A LimitReader, as http.ServeContent passes: no WriteTo, so ReadFrom is used.
	if n, err := io.Copy(rec, io.LimitReader(strings.NewReader("video bytes"), 11)); err != nil || n != 11 {
		t.Fatalf("copy = %d, %v", n, err)
	}
	if !inner.readFromCalled || rec.bytes != 11 || !rec.HeaderWritten() {
		t.Errorf("readFrom=%v bytes=%d written=%v", inner.readFromCalled, rec.bytes, rec.HeaderWritten())
	}
	if err := http.NewResponseController(rec).Flush(); err != nil {
		t.Errorf("ResponseController.Flush through the recorder: %v", err)
	}
}

// A client that stops reading must not hold a media stream open forever.
func TestStreamDeadlineCutsStalledReader(t *testing.T) {
	body := strings.Repeat("x", 64<<20) // far more than socket buffers hold
	h := withStreamDeadline(200*time.Millisecond, func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(body))
	})
	srv := httptest.NewServer(h)
	defer srv.Close()

	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_, _ = conn.Write([]byte("GET / HTTP/1.1\r\nHost: x\r\n\r\n"))
	time.Sleep(time.Second) // read nothing: the server's writes block

	// The server should have given up and closed: draining now ends quickly
	// with far less than the whole body.
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	n, _ := io.Copy(io.Discard, conn)
	if n >= int64(len(body)) {
		t.Fatalf("read %d bytes: the stalled stream was not cut", n)
	}
}

func TestStreamWriterDeliversEverything(t *testing.T) {
	body := strings.Repeat("abcdefgh", 400_000) // ~3 MiB: several chunks
	h := withStreamDeadline(time.Minute, func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(body))
	})
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Body.String() != body {
		t.Fatalf("got %d bytes, want %d", rec.Body.Len(), len(body))
	}
	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Range", "bytes=8-15")
	h(rec, req)
	if rec.Code != http.StatusPartialContent || rec.Body.String() != "abcdefgh" {
		t.Fatalf("range: %d %q", rec.Code, rec.Body)
	}
}
