package web

import (
	"embed"
	"io/fs"
	"net/http"
)

//go:embed assets/*
var embedded embed.FS

// Handler returns an http.Handler that serves the embedded PackDesk UI assets.
func Handler() http.Handler {
	sub, err := fs.Sub(embedded, "assets")
	if err != nil {
		panic(err)
	}
	files := http.FileServerFS(sub)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
		case "/styles.css":
			w.Header().Set("Content-Type", "text/css; charset=utf-8")
		case "/app.js":
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		case "/favicon.svg":
			w.Header().Set("Content-Type", "image/svg+xml")
		}
		files.ServeHTTP(w, r)
	})
}
