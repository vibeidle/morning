package desktop

import (
	"context"
	"encoding/base64"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWebSchemeDoesNotForwardUnlistedRequests(t *testing.T) {
	for _, sample := range []struct{ method, target string }{
		{"GET", "mygo://localhost/api/v1/me"},
		{"POST", "mygo://localhost/api/v1/logout"},
		{"POST", "mygo://localhost/workspace"},
		{"OPTIONS", "mygo://localhost/files/example"},
		{"OPTIONS", "mygo://localhost/"},
		{"GET", "mygo://other/workspace"},
		{"GET", "mygo://localhost:80/workspace"},
		{"GET", "http://localhost/workspace"},
		{"GET", "mygo://localhost/not-a-web-page.js"},
		{"GET", "mygo://localhost/unknown.png"},
		{"GET", "mygo://localhost/health"},
		{"GET", "mygo://localhost/health/live"},
		{"GET", "mygo://localhost/api"},
		{"GET", "mygo://localhost/assets"},
		{"GET", "mygo://localhost/assets/"},
		{"GET", "mygo://localhost/assets/view-kit"},
		{"GET", "mygo://localhost/assets/view-kit/"},
		{"GET", "mygo://localhost/assets/view-kit/01234567/"},
		{"GET", "mygo://localhost/assets/view-kit/01234567/other.js"},
		{"GET", "mygo://localhost/assets/view-kit/01234567/kit.js"},
		{"GET", "mygo://localhost/assets/view-kit/0123456/runtime.js"},
		{"GET", "mygo://localhost/assets/view-kit/012345678/runtime.js"},
		{"GET", "mygo://localhost/assets/view-kit/ABCDEF01/runtime.js"},
		{"POST", "mygo://localhost/assets/view-kit/01234567/runtime.js"},
		{"GET", "mygo://localhost/files"},
		{"GET", "mygo://localhost/files/"},
		{"GET", "mygo://localhost/docs/unknown.js"},
		{"GET", "mygo://localhost/assets/../api/v1/me"},
		{"GET", "mygo://localhost/assets%2Fconsole.js"},
		{"GET", "mygo://localhost/api/v1/plugin-views/x/document"},
		{"GET", "mygo://localhost/api/v1/views/plugin/x/call"},
		{"POST", "mygo://localhost/api/v1/views/plugin/x/main/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
		{"GET", "mygo://localhost/api/v1/views/plugin/x/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
		{"GET", "mygo://localhost/api/v1/views/plugin/x/y/z/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
		{"GET", "mygo://localhost/api/v1/views/plugin/x/main/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
		{"GET", "mygo://localhost/api/v1/views/plugin/x/main/AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"},
		{"GET", "mygo://localhost/api/v1/views/channel/ch_1/file"},
		{"GET", "mygo://localhost/api/v1/views/kv"},
		{"GET", "mygo://localhost/api/v1/views/other/x/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
	} {
		t.Run(sample.method+" "+sample.target, func(t *testing.T) {
			handler := webScheme(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				t.Errorf("socket received forbidden %s %s", r.Method, r.URL)
				w.WriteHeader(http.StatusOK)
			}))
			req := httptest.NewRequest(sample.method, sample.target, nil)
			req.Header.Set("Origin", "null")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, req)
			if response.Code != http.StatusNotFound {
				t.Errorf("scheme status = %d, want 404", response.Code)
			}
		})
	}
}

func TestWebSchemeForwardsOnlyPageAssetFileAndPluginDocument(t *testing.T) {
	for _, sample := range []struct{ method, path, wantUpstream string }{
		{"GET", "/", "/"},
		{"GET", "/workspace?nodeID=example", "/?nodeID=example"},
		{"GET", "/assistant/session.1", "/"},
		{"GET", "/chat/ch_1/room.main", "/"},
		{"GET", "/channels/ch_1/sessions/ses_1", "/"},
		{"GET", "/channels/ch_1/sessions/room.main", "/"},
		{"GET", "/channels/c1/tools", "/"},
		{"GET", "/bots", "/"},
		{"GET", "/bots/new", "/"},
		{"GET", "/attention", "/"},
		{"GET", "/admin/system", "/"},
		{"GET", "/admin/network", "/"},
		{"GET", "/admin/about", "/"},
		{"GET", "/admin/missing.png", "/"},
		{"GET", "/unknown/page.js", "/"},
		{"GET", "/automations/a1/edit", "/"},
		{"GET", "/plugins/example/main", "/"},
		{"GET", "/favicon.svg", "/favicon.svg"},
		{"GET", "/favicon.ico", "/favicon.ico"},
		{"GET", "/apple-touch-icon.png", "/apple-touch-icon.png"},
		{"GET", "/icon-192.png", "/icon-192.png"},
		{"GET", "/icon-512.png", "/icon-512.png"},
		{"GET", "/manifest.webmanifest", "/manifest.webmanifest"},
		{"GET", "/assets/page.js", "/assets/page.js"},
		{"HEAD", "/assets/page.js", "/assets/page.js"},
		{"GET", "/assets/view-kit/01234567/runtime.js", "/assets/view-kit/01234567/runtime.js"},
		{"HEAD", "/assets/view-kit/01234567/runtime.js", "/assets/view-kit/01234567/runtime.js"},
		{"GET", "/assets/view-kit/01234567/kit.css", "/assets/view-kit/01234567/kit.css"},
		{"HEAD", "/assets/view-kit/01234567/kit.css", "/assets/view-kit/01234567/kit.css"},
		{"GET", "/docs", "/docs"},
		{"GET", "/docs/", "/docs/"},
		{"GET", "/docs/openapi.json", "/docs/openapi.json"},
		{"GET", "/docs/scalar-reference.js", "/docs/scalar-reference.js"},
		{"GET", "/api/v1/views/plugin/example/main/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "/api/v1/views/plugin/example/main/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
		{"HEAD", "/api/v1/views/plugin/example/main/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "/api/v1/views/plugin/example/main/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
		{"GET", "/api/v1/views/channel/ch_1/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "/api/v1/views/channel/ch_1/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
		{"HEAD", "/api/v1/views/channel/ch_1/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "/api/v1/views/channel/ch_1/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
		{"GET", "/files/example", "/files/example"},
		{"HEAD", "/files/example", "/files/example"},
	} {
		t.Run(sample.method+" "+sample.path, func(t *testing.T) {
			handler := webScheme(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != sample.method || r.URL.RequestURI() != sample.wantUpstream || r.Header.Get("Range") != "bytes=0-4" || r.ContentLength != 0 {
					t.Errorf("forwarded %s %s (want %s) with headers %v and length %d", r.Method, r.URL.RequestURI(), sample.wantUpstream, r.Header, r.ContentLength)
				}
				w.Header().Set("Content-Type", "text/plain")
				w.WriteHeader(http.StatusPartialContent)
				if r.Method != http.MethodHead {
					_, _ = io.WriteString(w, "hello")
				}
			}))
			req := httptest.NewRequest(sample.method, webPreviewOrigin+sample.path, strings.NewReader("discard me"))
			req.Header.Set("Range", "bytes=0-4")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, req)
			want := "hello"
			if sample.method == http.MethodHead {
				want = ""
			}
			if response.Code != http.StatusPartialContent || response.Body.String() != want {
				t.Errorf("scheme response = %d %q, want 206 %q", response.Code, response.Body, want)
			}
		})
	}
}

func TestWebBridgeSetsContentLengthFromBody(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "w2-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if err := os.Mkdir(filepath.Join(dir, "run"), 0700); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(dir, "run", "channel.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/system-settings" || r.ContentLength != int64(len(`{"test":true}`)) {
			t.Errorf("upstream received %s %s with Content-Length %d", r.Method, r.URL.Path, r.ContentLength)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"code":"ok"}`)
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Shutdown(context.Background()) })
	bridge := WebBridge{client: socketClient(dir)}
	response, err := bridge.Request(t.Context(), http.MethodPost, "/api/v1/system-settings", map[string]string{"Content-Type": "application/json"}, base64.StdEncoding.EncodeToString([]byte(`{"test":true}`)))
	if err != nil {
		t.Fatal(err)
	}
	body, err := base64.StdEncoding.DecodeString(response.Body)
	if err != nil || response.Status != http.StatusCreated || string(body) != `{"code":"ok"}` {
		t.Errorf("bridge response = %+v, body %q, decode error %v", response, body, err)
	}
}

func TestWebSchemeShowsFallbackWhenServerIsUnavailable(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "w2-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	handler := webSchemeProxy(socketClient(dir))
	request := httptest.NewRequest(http.MethodGet, webPreviewOrigin+"/workspace", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusBadGateway || !strings.Contains(response.Body.String(), "When the service is running again") || !strings.Contains(response.Body.String(), "WebBridge.OpenLogs") {
		t.Errorf("unavailable server returned %d %q, want 502 fallback page", response.Code, response.Body)
	}
}

func TestWebSchemeForwardsLocaleToDocs(t *testing.T) {
	for _, locale := range []string{"en", "zh-Hans"} {
		t.Run(locale, func(t *testing.T) {
			var gotAccept string
			client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				gotAccept = r.Header.Get("Accept-Language")
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"text/html; charset=utf-8"}},
					Body:       io.NopCloser(strings.NewReader("ok")),
				}, nil
			})}
			handler := webSchemeProxyLocale(client, func() string { return locale })
			req := httptest.NewRequest(http.MethodGet, webPreviewOrigin+"/docs", nil)
			req.Header.Set("Accept-Language", "fr-FR")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK || gotAccept != locale {
				t.Fatalf("docs Accept-Language = %q (status %d), want %q", gotAccept, rec.Code, locale)
			}
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func TestWebSchemeWaitsForStartupBeforeOfflineFallback(t *testing.T) {
	t.Run("serves real page once startup finishes within grace", func(t *testing.T) {
		dir, err := os.MkdirTemp("/tmp", "w2-start-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
		if err := os.Mkdir(filepath.Join(dir, "run"), 0755); err != nil {
			t.Fatal(err)
		}
		startupDone := make(chan struct{})
		handler := webSchemeProxyWithStartup(socketClient(dir), func() string { return "zh-Hans" }, startupDone, 2*time.Second)
		serverErr := make(chan error, 1)
		go func() {
			time.Sleep(40 * time.Millisecond)
			listener, err := net.Listen("unix", filepath.Join(dir, "run", "channel.sock"))
			if err != nil {
				serverErr <- err
				close(startupDone)
				return
			}
			server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				_, _ = io.WriteString(w, "<html><body>morning app</body></html>")
			})}
			go func() { _ = server.Serve(listener) }()
			t.Cleanup(func() {
				_ = server.Shutdown(context.Background())
				_ = listener.Close()
			})
			serverErr <- nil
			close(startupDone)
		}()
		req := httptest.NewRequest(http.MethodGet, webPreviewOrigin+"/", nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if err := <-serverErr; err != nil {
			t.Fatal(err)
		}
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "morning app") {
			t.Fatalf("cold startup returned %d %q, want 200 real page without offline flash", rec.Code, rec.Body.String())
		}
	})

	t.Run("returns offline page immediately when startup fails", func(t *testing.T) {
		dir, err := os.MkdirTemp("/tmp", "w2-fail-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
		startupDone := make(chan struct{})
		go func() {
			time.Sleep(20 * time.Millisecond)
			close(startupDone)
		}()
		handler := webSchemeProxyWithStartup(socketClient(dir), func() string { return "zh-Hans" }, startupDone, 3*time.Second)
		started := time.Now()
		req := httptest.NewRequest(http.MethodGet, webPreviewOrigin+"/", nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		elapsed := time.Since(started)
		if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "morning 暂不可用") {
			t.Fatalf("failed startup returned %d %q, want 502 offline page", rec.Code, rec.Body.String())
		}
		if elapsed >= time.Second {
			t.Fatalf("failed startup waited %s, want immediate unblock on close", elapsed)
		}
	})

	t.Run("returns offline page after grace expires if startup stalls", func(t *testing.T) {
		dir, err := os.MkdirTemp("/tmp", "w2-stall-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
		startupDone := make(chan struct{})
		handler := webSchemeProxyWithStartup(socketClient(dir), func() string { return "en" }, startupDone, 40*time.Millisecond)
		req := httptest.NewRequest(http.MethodGet, webPreviewOrigin+"/", nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "When the service is running again") {
			t.Fatalf("stalled startup returned %d %q, want 502 offline page after grace", rec.Code, rec.Body.String())
		}
	})

	t.Run("returns offline page without waiting after startup already completed", func(t *testing.T) {
		dir, err := os.MkdirTemp("/tmp", "w2-post-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
		startupDone := make(chan struct{})
		close(startupDone)
		handler := webSchemeProxyWithStartup(socketClient(dir), func() string { return "en" }, startupDone, 3*time.Second)
		started := time.Now()
		req := httptest.NewRequest(http.MethodGet, webPreviewOrigin+"/workspace", nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadGateway || time.Since(started) >= 500*time.Millisecond {
			t.Fatalf("post-startup offline returned %d in %s, want immediate 502", rec.Code, time.Since(started))
		}
	})

	t.Run("unblocks immediately when request context cancels during grace", func(t *testing.T) {
		startupDone := make(chan struct{})
		ctx, cancel := context.WithCancel(t.Context())
		go func() {
			time.Sleep(20 * time.Millisecond)
			cancel()
		}()
		started := time.Now()
		waitForStartup(ctx, startupDone, 5*time.Second)
		if elapsed := time.Since(started); elapsed >= time.Second {
			t.Fatalf("cancelled wait took %s, want immediate exit", elapsed)
		}
	})
}

func TestWebSchemeProxyAppendsMygoOnlyToViewDocumentImgAndMediaCSP(t *testing.T) {
	const rawViewCSP = "sandbox allow-scripts; default-src * data: blob:; script-src 'nonce-TESTNONCE' 'wasm-unsafe-eval'; style-src * 'unsafe-inline' data: blob:; img-src * data: blob:; media-src * data: blob:; font-src * data: blob:; connect-src * data: blob:; worker-src blob:; object-src 'none'; form-action 'none'; frame-src 'none'; base-uri 'none'; frame-ancestors 'self'"
	const wantViewCSP = "sandbox allow-scripts; default-src * data: blob:; script-src 'nonce-TESTNONCE' 'wasm-unsafe-eval'; style-src * 'unsafe-inline' data: blob: mygo://localhost/assets/view-kit/; img-src * data: blob: mygo://localhost/files/; media-src * data: blob: mygo://localhost/files/; font-src * data: blob:; connect-src * data: blob:; worker-src blob:; object-src 'none'; form-action 'none'; frame-src 'none'; base-uri 'none'; frame-ancestors 'self'"
	const sha = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

	dir, err := os.MkdirTemp("/tmp", "morning-csp-proxy-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	runDir := filepath.Join(dir, "run")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", filepath.Join(runDir, "channel.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })

	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", rawViewCSP)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, "ok")
	})}
	go func() { _ = srv.Serve(listener) }()
	t.Cleanup(func() { _ = srv.Close() })

	proxy := webSchemeProxy(socketClient(dir))

	cases := []struct {
		name    string
		target  string
		wantCSP string
	}{
		{
			name:    "channel view document over mygo gets img-src and media-src mygo://localhost/files/",
			target:  "mygo://localhost/api/v1/views/channel/ch_1/" + sha + "?scheme=dark",
			wantCSP: wantViewCSP,
		},
		{
			name:    "plugin view document over mygo gets img-src and media-src mygo://localhost/files/",
			target:  "mygo://localhost/api/v1/views/plugin/demo/main/" + sha,
			wantCSP: wantViewCSP,
		},
		{
			name:    "channel view document over http://mygo.localhost stays unchanged",
			target:  "http://mygo.localhost/api/v1/views/channel/ch_1/" + sha,
			wantCSP: rawViewCSP,
		},
		{
			name:    "host console page over mygo stays unchanged",
			target:  "mygo://localhost/",
			wantCSP: rawViewCSP,
		},
		{
			name:    "files route over mygo stays unchanged",
			target:  "mygo://localhost/files/file_0000000000e008000000000000",
			wantCSP: rawViewCSP,
		},
		{
			name:    "docs route over mygo stays unchanged",
			target:  "mygo://localhost/docs",
			wantCSP: rawViewCSP,
		},
		{
			name:    "view-kit asset route over mygo stays unchanged",
			target:  "mygo://localhost/assets/view-kit/01234567/kit.css",
			wantCSP: rawViewCSP,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tc.target, nil)
			rec := httptest.NewRecorder()
			proxy.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", rec.Code)
			}
			got := rec.Header().Get("Content-Security-Policy")
			if got != tc.wantCSP {
				t.Fatalf("CSP mismatch:\ngot:  %s\nwant: %s", got, tc.wantCSP)
			}
			for directive := range strings.SplitSeq(got, ";") {
				d := strings.TrimSpace(directive)
				if (strings.HasPrefix(d, "script-src ") || strings.HasPrefix(d, "connect-src ") || strings.HasPrefix(d, "default-src ")) && strings.Contains(d, "mygo:") {
					t.Fatalf("forbidden mygo: added to directive %q", d)
				}
				if strings.HasPrefix(d, "style-src ") && strings.Contains(d, "'nonce-") {
					t.Fatalf("style-src must never carry a nonce: %q", d)
				}
			}
		})
	}

	if got := appendMygoMediaCSP(wantViewCSP); got != wantViewCSP {
		t.Fatalf("appendMygoMediaCSP is not idempotent:\ngot:  %s\nwant: %s", got, wantViewCSP)
	}
}

func TestWebPreviewPageMatchesSPARoutesAndRejectsReservedPaths(t *testing.T) {
	for _, allowed := range []string{
		"mygo://localhost/",
		"mygo://localhost/bots",
		"mygo://localhost/bots/new",
		"mygo://localhost/attention",
		"mygo://localhost/admin/network",
		"mygo://localhost/admin/about",
		"mygo://localhost/automations/a1/edit",
		"mygo://localhost/channels/c1/tools",
		"mygo://localhost/assistant/session.1",
		"mygo://localhost/chat/ch_1/room.main",
		"mygo://localhost/channels/ch_1/sessions/room.main",
		"mygo://localhost/admin/missing.png",
		"mygo://localhost/unknown/page.js",
		"mygo://localhost/docs",
		"mygo://localhost/docs/",
	} {
		parsed, err := url.Parse(allowed)
		if err != nil {
			t.Fatal(err)
		}
		if !webPreviewPage(parsed) {
			t.Errorf("webPreviewPage(%q) = false, want true", allowed)
		}
	}
	for _, rejected := range []string{
		"mygo://localhost/api/v1/me",
		"mygo://localhost/health",
		"mygo://localhost/files/example",
		"mygo://localhost/assets/page.js",
		"mygo://localhost/not-a-web-page.js",
		"mygo://localhost/assets/../api/v1/me",
		"http://localhost/bots",
	} {
		parsed, err := url.Parse(rejected)
		if err != nil {
			t.Fatal(err)
		}
		if webPreviewPage(parsed) {
			t.Errorf("webPreviewPage(%q) = true, want false", rejected)
		}
	}
}
