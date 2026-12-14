package ui

import (
	"embed"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

//go:embed all:dist
var distFS embed.FS

// Handler serves the embedded UI. Only client-side routes fall back to the
// shell. A missing bundle after an upgrade must return 404, never HTML.
func Handler() http.Handler {
	sub, err := fs.Sub(distFS, "dist")
	if err != nil {
		return http.NotFoundHandler()
	}
	files := http.FileServer(http.FS(sub))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		clean := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		// Never pin the HTML of an older binary in the browser cache.
		w.Header().Set("Cache-Control", "no-cache")
		if clean != "" && clean != "." {
			info, err := fs.Stat(sub, clean)
			if err == nil && !info.IsDir() {
				if strings.HasPrefix(clean, "assets/") {
					// Vite includes a content hash in every generated asset name.
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				}
				files.ServeHTTP(w, r)
				return
			}
			dir, _, _ := strings.Cut(clean, "/")
			if dir == "assets" || dir == "images" || dir == "api" {
				http.NotFound(w, r)
				return
			}
		}
		root := r.Clone(r.Context())
		root.URL.Path = "/"
		files.ServeHTTP(w, root)
	})
}
