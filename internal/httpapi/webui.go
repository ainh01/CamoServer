package httpapi

import (
	"embed"
	"io/fs"
	"net/http"
	"strings"
)

// webFiles holds the small control-panel UI. It is plain HTML/CSS/JS with no
// build step so the server binary stays self-contained.
//
//go:embed web
var webFiles embed.FS

func webUI() http.Handler {
	sub, err := fs.Sub(webFiles, "web")
	if err != nil {
		panic(err)
	}
	files := http.FileServer(http.FS(sub))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			writeError(w, http.StatusNotFound, "not_found", "no such API route")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		files.ServeHTTP(w, r)
	})
}
