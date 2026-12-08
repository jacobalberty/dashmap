package web

import (
	"io/fs"
	"net/http"
	"path"
	"strings"
)

// newSPAHandler serves files from fsys, falling back to index.html for
// client-side routes.
//
// Only extensionless paths fall back. A missing file such as a script, worker
// or stylesheet gets a 404 instead of index.html, so a broken asset reference
// fails loudly rather than as a confusing "non-JavaScript MIME type" error.
func newSPAHandler(fsys fs.FS) http.Handler {
	fileServer := http.FileServer(http.FS(fsys))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if name == "" {
			name = "."
		}
		if _, err := fs.Stat(fsys, name); err == nil {
			fileServer.ServeHTTP(w, r)
			return
		}
		if path.Ext(name) != "" {
			http.NotFound(w, r)
			return
		}
		r2 := r.Clone(r.Context())
		r2.URL.Path = "/"
		fileServer.ServeHTTP(w, r2)
	})
}
