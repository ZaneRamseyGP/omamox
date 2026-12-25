package web

import (
	"embed"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"
)

//go:embed static/*
var staticFiles embed.FS

// Handler serves the embedded Omamox Web UI with SPA fallback to index.html.
func Handler() http.Handler {
	sub, err := fs.Sub(staticFiles, "static")
	if err != nil {
		panic("web: failed to load embedded static assets: " + err.Error())
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		cleanPath := path.Clean("/" + r.URL.Path)
		if strings.HasPrefix(cleanPath, "/api/") || cleanPath == "/api" {
			http.NotFound(w, r)
			return
		}

		rel := strings.TrimPrefix(cleanPath, "/")
		if rel == "" {
			rel = "index.html"
		}

		data, err := fs.ReadFile(sub, rel)
		if err != nil {
			// SPA fallback for client-side routes; return 404 for missing asset extensions.
			if strings.Contains(path.Base(rel), ".") {
				http.NotFound(w, r)
				return
			}
			rel = "index.html"
			data, err = fs.ReadFile(sub, rel)
			if err != nil {
				http.Error(w, "index.html missing", http.StatusInternalServerError)
				return
			}
		}

		if ct := contentTypeFor(rel); ct != "" {
			w.Header().Set("Content-Type", ct)
		}
		if rel == "index.html" {
			w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_, _ = w.Write(data)
		}
	})
}

func contentTypeFor(filename string) string {
	switch strings.ToLower(path.Ext(filename)) {
	case ".html":
		return "text/html; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".js", ".mjs":
		return "application/javascript; charset=utf-8"
	case ".json":
		return "application/json; charset=utf-8"
	case ".svg":
		return "image/svg+xml"
	case ".png":
		return "image/png"
	case ".ico":
		return "image/x-icon"
	default:
		if ct := mime.TypeByExtension(path.Ext(filename)); ct != "" {
			return ct
		}
		return "application/octet-stream"
	}
}
