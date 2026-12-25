package testsource

import (
	"bytes"
	"net/http"
	"strings"
	"time"
)

// fileServer serves a fixed file and a synthetic image that fails initially and recovers on retry.
type fileServer struct{}

func (fileServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if fileID(r.URL.Path) == RecoveryImageFileID {
		w.Header().Set("Cache-Control", "no-store")
		if !r.URL.Query().Has("r") {
			http.Error(w, "fixture temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "image/svg+xml")
		http.ServeContent(w, r, "recovered.svg", time.Unix(0, 0), strings.NewReader(`<svg xmlns="http://www.w3.org/2000/svg" width="16" height="16"><rect width="16" height="16" fill="green"/></svg>`))
		return
	}
	if fileID(r.URL.Path) != FixtureFileID {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, "fixture.bin", time.Unix(0, 0), bytes.NewReader(FixtureFile))
}

func fileID(path string) string {
	rest, ok := strings.CutPrefix(path, "/files/")
	if !ok || rest == "" {
		return ""
	}
	segment, _, _ := strings.Cut(rest, "/")
	if before, _, found := strings.Cut(segment, "."); found {
		return before
	}
	return segment
}
