package api

import (
	"io"
	"net/http"
	"time"
)

// streamChunk is how much of a stream may be written per write deadline.
const streamChunk = 1 << 20

// withStreamDeadline gives a streaming response a rolling write deadline: each
// chunk of at most streamChunk bytes must be accepted by the client within
// idle. The server has no overall WriteTimeout (a video may legitimately
// stream for minutes), so without this a client that stops reading holds a
// goroutine and open files forever.
//
// A paused video stops reading too, so its connection is closed once it has
// been paused for idle; browsers re-request the range when playback resumes.
func withStreamDeadline(idle time.Duration, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		next(&streamWriter{ResponseWriter: w, rc: http.NewResponseController(w), idle: idle}, r)
	}
}

type streamWriter struct {
	http.ResponseWriter
	rc   *http.ResponseController
	idle time.Duration
}

func (s *streamWriter) extend() { _ = s.rc.SetWriteDeadline(time.Now().Add(s.idle)) }

func (s *streamWriter) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func (s *streamWriter) Write(b []byte) (int, error) {
	var written int
	for len(b) > 0 {
		s.extend()
		n, err := s.ResponseWriter.Write(b[:min(len(b), streamChunk)])
		written += n
		if err != nil {
			return written, err
		}
		b = b[n:]
	}
	return written, nil
}

// ReadFrom copies src in chunks, extending the deadline before each. A
// *io.LimitedReader (what http.ServeContent passes) is re-sliced rather than
// wrapped again, so the underlying *os.File still reaches sendfile.
func (s *streamWriter) ReadFrom(src io.Reader) (int64, error) {
	lr, ok := src.(*io.LimitedReader)
	if !ok {
		lr = &io.LimitedReader{R: src, N: 1<<63 - 1}
	}
	var total int64
	for lr.N > 0 {
		s.extend()
		chunk := &io.LimitedReader{R: lr.R, N: min(lr.N, streamChunk)}
		want := chunk.N
		n, err := io.Copy(s.ResponseWriter, chunk)
		total += n
		lr.N -= n
		if err != nil || n < want {
			return total, err // error, or EOF
		}
	}
	return total, nil
}
