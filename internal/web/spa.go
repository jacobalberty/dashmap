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
//
// Caching: embedded files have no modification time, so http.FileServer sends
// no validators and browsers re-downloaded the bundles (MapLibre alone is
// ~1.8 MB) on every load. Vite content-hashes everything under assets/, so
// those are cached as immutable; index.html, which names the current hashes,
// is always revalidated.
func newSPAHandler(fsys fs.FS) http.Handler {
	fileServer := http.FileServer(http.FS(fsys))
	serve := func(w http.ResponseWriter, r *http.Request, name string) {
		if strings.HasPrefix(name, "assets/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		fileServer.ServeHTTP(w, r)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if name == "" {
			name = "."
		}
		if fi, err := fs.Stat(fsys, name); err == nil {
			// No directory listings (e.g. GET /assets); "." serves index.html.
			if fi.IsDir() && name != "." {
				http.NotFound(w, r)
				return
			}
			serve(w, r, name)
			return
		}
		if path.Ext(name) != "" {
			http.NotFound(w, r)
			return
		}
		r2 := r.Clone(r.Context())
		r2.URL.Path = "/"
		serve(w, r2, ".")
	})
}
