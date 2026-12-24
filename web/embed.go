// Package web holds the built web interface.
package web

import (
	"embed"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"
)

//go:embed all:dist
var dist embed.FS

// Handler serves the built interface.
func Handler() http.Handler {
	built, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err) // "dist" is a constant, valid path
	}
	return handler(built)
}

// compressed sends the .gz file that the build wrote beside a file. Over plain
// HTTP, browsers accept nothing better than gzip.
func compressed(built fs.FS, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(path.Clean(r.URL.Path), "/") + ".gz"
		if _, err := fs.Stat(built, name); err != nil {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Vary", "Accept-Encoding")
		if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Content-Type", mime.TypeByExtension(path.Ext(strings.TrimSuffix(name, ".gz"))))
		http.ServeFileFS(w, r, built, name) //nolint:gosec // fs.FS refuses names outside of it
	})
}

// handler serves files from built. Addresses that are pages and not files get
// index.html, because the interface chooses the page itself.
func handler(built fs.FS) http.Handler {
	files := compressed(built, http.FileServerFS(built))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if strings.HasPrefix(name, "assets/") {
			// Vite puts a hash of the content in these names.
			if _, err := fs.Stat(built, name); err == nil {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			}
			files.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		if info, err := fs.Stat(built, name); name != "" && err == nil && !info.IsDir() {
			files.ServeHTTP(w, r)
			return
		}
		if _, err := fs.Stat(built, "index.html"); err != nil {
			http.Error(w, "The web interface is not in this build. Run \"make build\".", http.StatusNotFound)
			return
		}
		http.ServeFileFS(w, r, built, "index.html")
	})
}
