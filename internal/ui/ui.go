// Package ui serves MiraDesk, the built-in web app: dashboards of widgets
// with linked parameters plus a docked agent chat, embedded in the binary.
package ui

import (
	"embed"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"strings"

	"github.com/Yanuk-K/miradesk/internal/store"
)

//go:embed static
var static embed.FS

const kvDashboards = "ui.dashboards"

type Server struct {
	Store      *store.Store
	AuthNeeded bool
}

// Register mounts the app. wrap applies API-key auth to data routes; the
// static shell itself carries no data and is served without auth.
func (s *Server) Register(mux *http.ServeMux, wrap func(http.HandlerFunc) http.HandlerFunc) {
	sub, _ := fs.Sub(static, "static")
	files := http.StripPrefix("/ui/static/", http.FileServer(http.FS(sub)))
	mux.HandleFunc("GET /ui/static/", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/ui/static/vendor/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		files.ServeHTTP(w, r)
	})
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		b, err := static.ReadFile("static/index.html")
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(b)
	})
	mux.HandleFunc("GET /ui/api/config", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"auth_required": s.AuthNeeded})
	})
	mux.HandleFunc("GET /ui/api/dashboards", wrap(s.getDashboards))
	mux.HandleFunc("PUT /ui/api/dashboards", wrap(s.putDashboards))
}

func (s *Server) getDashboards(w http.ResponseWriter, r *http.Request) {
	v, err := s.Store.Get(r.Context(), kvDashboards)
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, map[string]any{"dashboards": nil})
		return
	}
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"dashboards":`+v+`}`)
}

func (s *Server) putDashboards(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	var probe []json.RawMessage
	if err := json.Unmarshal(body, &probe); err != nil {
		http.Error(w, "expected a JSON array of dashboards", 400)
		return
	}
	if err := s.Store.Put(r.Context(), kvDashboards, string(body)); err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
