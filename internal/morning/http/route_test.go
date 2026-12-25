package http

import (
	"encoding/json/v2"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	basehttp "github.com/vibeidle/morning/internal/base/http"
	"github.com/vibeidle/morning/pkg/xlog"
)

func testService(t *testing.T, cookieName string) *Service {
	t.Helper()
	logs, err := xlog.Open(xlog.LogConfig{Level: "disabled"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { logs.Close() })
	authentication, err := auth.New(baseconf.AuthConfig{CookieName: cookieName}, "", auth.Verifiers{})
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(Deps{
		Config: baseconf.HTTPConfig{
			Addr: "127.0.0.1:0", ReadHeaderTimeoutSeconds: 5, ReadTimeoutSeconds: 30,
			WriteTimeoutSeconds: 30, IdleTimeoutSeconds: 60, ShutdownTimeoutSeconds: 10,
			MaxHeaderBytes: 1048576,
		},
		Logs: logs, Auth: authentication, CallTimeout: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestRoutes(t *testing.T) {
	t.Parallel()
	s := testService(t, "morning_session")
	s.web = nil
	handler := s.Handler()
	for _, tc := range []struct {
		method, path string
		status       int
	}{
		{"GET", "/health", 200}, {"HEAD", "/health", 200},
		{"POST", "/health", 405}, {"OPTIONS", "/health", 405},
		{"GET", "/api/health", 404}, {"HEAD", "/api/health", 404},
		{"GET", "/", 404}, {"GET", "/api/missing", 404},
		{"HEAD", "/missing", 404}, {"GET", "/api/v1/unknown/deep", 404}, {"GET", "/api/channel/unknown", 404}, {"GET", "/assets/missing.js", 404}, {"GET", "/health/extra", 404},
	} {
		t.Run(tc.method+tc.path, func(t *testing.T) {
			r := httptest.NewRequest(tc.method, tc.path, nil)
			r.Header.Set(xlog.HeaderReqID, "forged")
			r.Header.Set("Origin", "https://untrusted.example")
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			res := w.Result()
			if res.StatusCode != tc.status || !strings.HasPrefix(res.Header.Get(xlog.HeaderReqID), "req_") || res.Header.Get(xlog.HeaderReqID) == "forged" {
				t.Fatalf("status=%d headers=%v", res.StatusCode, res.Header)
			}
			if res.Header.Get("Access-Control-Allow-Origin") != "" {
				t.Fatalf("trusted external headers: %v", res.Header)
			}
			if tc.method == "HEAD" {
				if w.Body.Len() != 0 {
					t.Fatalf("HEAD body: %s", w.Body)
				}
				return
			}
			if tc.status == 200 {
				if w.Body.String() != `{"code":"ok","data":{"status":"ok"}}` {
					t.Fatalf("health body: %s", w.Body)
				}
				return
			}
			var p basehttp.Response
			wantCode := "common.not_found"
			if tc.status == 405 {
				wantCode = "common.method_not_allowed"
			}
			if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil || p.Code != wantCode || p.Message == "" || w.Header().Get("Content-Type") != "application/json" {
				t.Fatalf("problem: %+v wantCode=%q, %v", p, wantCode, err)
			}
			if tc.status == 405 && w.Header().Get("Allow") != "GET, HEAD" {
				t.Fatal("missing Allow header")
			}
		})
	}
}

func TestAgentSessionReadOnlyRoutes(t *testing.T) {
	t.Parallel()
	handler := testService(t, "morning_session").Handler()
	const root = "/api/v1/agentsessions/as_00000000000000000000000000"
	for _, tc := range []struct {
		method, path string
		status       int
	}{
		{"GET", root, 401},
		{"POST", root + "/steer", 404},
		{"POST", root + "/cancel", 404},
		{"DELETE", root, 405},
	} {
		t.Run(tc.method+tc.path, func(t *testing.T) {
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
			if w.Code != tc.status {
				t.Fatalf("%s %s: status=%d, want %d: %s", tc.method, tc.path, w.Code, tc.status, w.Body)
			}
		})
	}
}
