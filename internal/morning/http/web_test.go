package http

import (
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestWebConsole(t *testing.T) {
	t.Parallel()
	s := testService(t, "morning_session")
	s.web = fstest.MapFS{
		"index.html":       {Data: []byte("<!doctype html><title>Morning</title>")},
		"favicon.svg":      {Data: []byte("<svg/>")},
		"assets/app-1.js":  {Data: []byte("console.log(1)")},
		"assets/dir/x.css": {Data: []byte("body{}")},
	}
	for _, tc := range []struct {
		method, path string
		status       int
		body         string
		cache        string
	}{
		{"GET", "/", 200, "<!doctype html>", "no-cache"},
		{"GET", "/index.html", 200, "<!doctype html>", "no-cache"},
		{"GET", "/chat/ch_1/s%2F1", 200, "<!doctype html>", "no-cache"},
		{"GET", "/settings/models", 200, "<!doctype html>", "no-cache"},
		{"GET", "/chat/ch_1/room.main", 200, "<!doctype html>", "no-cache"},
		{"GET", "/runs/run_1.v2", 200, "<!doctype html>", "no-cache"},
		{"HEAD", "/automations", 200, "", "no-cache"},
		{"GET", "/favicon.svg", 200, "<svg/>", "no-cache"},
		{"GET", "/assets/app-1.js", 200, "console.log(1)", "public, max-age=31536000, immutable"},
		{"GET", "/assets/dir/x.css", 200, "body{}", "public, max-age=31536000, immutable"},
		{"GET", "/assets/missing.js", 404, "", ""},
		{"GET", "/logo.png", 404, "", ""},
		{"GET", "/assets/", 200, "<!doctype html>", "no-cache"},
		{"GET", "/api/missing", 404, "", ""},
		{"GET", "/api", 404, "", ""},
		{"GET", "/api/v1/unknown/deep", 404, "", ""},
		{"GET", "/docs/missing.js", 404, "", ""},
		{"GET", "/files", 405, "", ""},
		{"GET", "/health/extra", 404, "", ""},
		{"POST", "/chat", 404, "", ""},
		{"DELETE", "/", 404, "", ""},
	} {
		t.Run(tc.method+tc.path, func(t *testing.T) {
			w := httptest.NewRecorder()
			s.Handler().ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
			if w.Code != tc.status {
				t.Fatalf("status=%d body=%s", w.Code, w.Body)
			}
			if tc.status >= 400 {
				wantCode := `"code":"common.not_found"`
				if tc.status == 405 {
					wantCode = `"code":"common.method_not_allowed"`
				}
				if w.Header().Get("Content-Type") != "application/json" || !strings.Contains(w.Body.String(), wantCode) {
					t.Fatalf("expected JSON %d (%s), got %q %s", tc.status, wantCode, w.Header().Get("Content-Type"), w.Body)
				}
				return
			}
			if tc.method == "HEAD" && w.Body.Len() != 0 {
				t.Fatalf("HEAD body: %s", w.Body)
			}
			if !strings.HasPrefix(w.Body.String(), tc.body) {
				t.Fatalf("body=%s", w.Body)
			}
			if got := w.Header().Get("Cache-Control"); got != tc.cache {
				t.Fatalf("cache=%q", got)
			}
			if tc.body == "<!doctype html>" || tc.method == "HEAD" {
				csp := w.Header().Get("Content-Security-Policy")
				if !strings.Contains(csp, "script-src 'self'") || !strings.Contains(csp, "frame-ancestors 'none'") {
					t.Fatalf("missing console CSP: %q", csp)
				}
			}
		})
	}
}

func TestWebConsoleUnbuilt(t *testing.T) {
	t.Parallel()
	s := testService(t, "morning_session")
	s.web = fstest.MapFS{}
	for _, path := range []string{"/", "/chat"} {
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 503 || w.Header().Get("Content-Type") != "application/json" {
			t.Fatalf("%s: status=%d body=%s", path, w.Code, w.Body)
		}
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/assets/app.js", nil))
	if w.Code != 404 {
		t.Fatalf("missing asset status=%d", w.Code)
	}
}
