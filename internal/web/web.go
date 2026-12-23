// Package web holds the web app, built from /ui and compiled into the binary.
package web

import (
	"bytes"
	"compress/gzip"
	"embed"
	"io"
	"mime"
	"net/http"
	"path"
	"strings"
)

// Files are stored compressed: browsers read them as they are.
//
//go:embed all:dist
var dist embed.FS

const policy = "default-src 'self'; img-src 'self' https: data: blob:; media-src 'self' https: blob:; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'"

// Handler serves the app. Every address that is not a file opens it.
func Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "Nothing takes this here.", http.StatusMethodNotAllowed)
			return
		}
		name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		body, err := dist.ReadFile("dist/" + name + ".gz")
		h := w.Header()
		switch {
		case err == nil && name != "index.html":
			if strings.HasPrefix(name, "assets/") { // the name changes with the content
				h.Set("Cache-Control", "public, max-age=31536000, immutable")
			} else {
				h.Set("Cache-Control", "public, max-age=3600")
			}
			h.Set("Content-Type", mime.TypeByExtension(path.Ext(name)))
		case path.Ext(name) != "" && name != "index.html":
			http.NotFound(w, r)
			return
		default:
			if body, err = dist.ReadFile("dist/index.html.gz"); err != nil {
				http.Error(w, "The web app is not part of this build. Run make ui first.", http.StatusNotFound)
				return
			}
			h.Set("Content-Type", "text/html; charset=utf-8")
			h.Set("Cache-Control", "no-cache")
			h.Set("Content-Security-Policy", policy)
		}
		h.Set("Vary", "Accept-Encoding")
		if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			h.Set("Content-Encoding", "gzip")
			_, _ = w.Write(body)
			return
		}
		z, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			http.Error(w, "damaged build", http.StatusInternalServerError)
			return
		}
		_, _ = io.Copy(w, z)
	})
}
