package http

import (
	"bytes"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
)

func TestPluginLogsEndpointAdminOnlyAndViewDenied(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		svc, accounts, plugins, _, _, managerCtx := newViewPolicyTestEnv(t, store, h)

		uiBundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "demo-logs",
				Version:     "1.0.0",
				Description: "Demo logs plugin",
				UI:          &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "Demo"}}},
			},
			Files: map[string][]byte{"index.html": []byte("<h1>Demo</h1>")},
		}
		if _, err := plugins.Install(managerCtx, uiBundle, ""); err != nil {
			t.Fatal(err)
		}

		plugins.RecordLog("demo-logs", model.PluginLogEntry{
			Source:   "function",
			Level:    "error",
			Frame:    "sync",
			Location: "src/sync.ts:12:4",
			Message:  "src/sync.ts:12:4: unexpected token",
		})
		for range 2 {
			postReq := httptest.NewRequest(http.MethodPost, "/api/v1/plugins/demo-logs/logs", strings.NewReader(`{"level":"error","frame":"main","location":"src/app.tsx:4:2","message":"src/app.tsx:4:2 boom"}`))
			postReq.Header.Set("Authorization", "Bearer admin")
			postReq.Header.Set("Content-Type", "application/json")
			wPost := httptest.NewRecorder()
			svc.Handler().ServeHTTP(wPost, postReq)
			if wPost.Code != http.StatusOK {
				t.Fatalf("admin POST /plugins/:name/logs status=%d body=%s", wPost.Code, wPost.Body.String())
			}
		}

		req := httptest.NewRequest(http.MethodGet, "/api/v1/plugins/demo-logs/logs?limit=10", nil)
		req.Header.Set("Authorization", "Bearer admin")
		w := httptest.NewRecorder()
		svc.Handler().ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("admin GET /plugins/:name/logs status=%d body=%s", w.Code, w.Body.String())
		}
		var env struct {
			Code string         `json:"code"`
			Data PluginLogsResp `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
			t.Fatalf("unmarshal response: %v", err)
		}
		if env.Code != "ok" || env.Data.Name != "demo-logs" || len(env.Data.Items) != 3 {
			t.Fatalf("unexpected logs response: %+v", env)
		}
		if env.Data.Items[0].Frame != "sync" || env.Data.Items[1].Source != "view" || env.Data.Items[2].Location != "src/app.tsx:4:2" {
			t.Fatalf("unexpected log entries: %+v", env.Data.Items)
		}

		reqSince := httptest.NewRequest(http.MethodGet, "/api/v1/plugins/demo-logs/logs?since=1", nil)
		reqSince.Header.Set("Authorization", "Bearer admin")
		wSince := httptest.NewRecorder()
		svc.Handler().ServeHTTP(wSince, reqSince)
		if wSince.Code != http.StatusOK {
			t.Fatalf("since query status=%d body=%s", wSince.Code, wSince.Body.String())
		}
		var envSince struct {
			Data PluginLogsResp `json:"data"`
		}
		if err := json.Unmarshal(wSince.Body.Bytes(), &envSince); err != nil {
			t.Fatal(err)
		}
		if len(envSince.Data.Items) != 2 || envSince.Data.Items[0].Seq != 2 || envSince.Data.Items[1].Seq != 3 {
			t.Fatalf("unexpected since=1 response: %+v", envSince.Data.Items)
		}

		viewReq := httptest.NewRequest(http.MethodGet, "/api/v1/plugins/demo-logs/logs", nil)
		viewReq.Header.Set("Authorization", "Bearer admin")
		viewReq.Header.Set("X-Morning-View", "plugin:demo-logs")
		wView := httptest.NewRecorder()
		svc.Handler().ServeHTTP(wView, viewReq)
		if wView.Code != http.StatusForbidden {
			t.Fatalf("view must be denied GET /plugins/:name/logs; got status=%d body=%s", wView.Code, wView.Body.String())
		}

		viewPostReq := httptest.NewRequest(http.MethodPost, "/api/v1/plugins/demo-logs/logs", strings.NewReader(`{"message":"forged"}`))
		viewPostReq.Header.Set("Authorization", "Bearer admin")
		viewPostReq.Header.Set("Content-Type", "application/json")
		viewPostReq.Header.Set("X-Morning-View", "plugin:demo-logs")
		wViewPost := httptest.NewRecorder()
		svc.Handler().ServeHTTP(wViewPost, viewPostReq)
		if wViewPost.Code != http.StatusForbidden {
			t.Fatalf("view must be denied POST /plugins/:name/logs; got status=%d body=%s", wViewPost.Code, wViewPost.Body.String())
		}

		accounts.principal.Store(&auth.Principal{
			Subject:       "viewer-key",
			Kind:          auth.APIKey,
			APIKeyID:      "viewer-key",
			WorkspaceRead: true,
		})
		nonAdminReq := httptest.NewRequest(http.MethodGet, "/api/v1/plugins/demo-logs/logs", nil)
		nonAdminReq.Header.Set("Authorization", "Bearer viewer")
		wNonAdmin := httptest.NewRecorder()
		svc.Handler().ServeHTTP(wNonAdmin, nonAdminReq)
		if wNonAdmin.Code != http.StatusForbidden {
			t.Fatalf("non-admin must get 403 on GET /plugins/:name/logs; got status=%d body=%s", wNonAdmin.Code, wNonAdmin.Body.String())
		}
		nonAdminPost := httptest.NewRequest(http.MethodPost, "/api/v1/plugins/demo-logs/logs", strings.NewReader(`{"message":"nope"}`))
		nonAdminPost.Header.Set("Authorization", "Bearer viewer")
		nonAdminPost.Header.Set("Content-Type", "application/json")
		wNonAdminPost := httptest.NewRecorder()
		svc.Handler().ServeHTTP(wNonAdminPost, nonAdminPost)
		if wNonAdminPost.Code != http.StatusForbidden {
			t.Fatalf("non-admin must get 403 on POST /plugins/:name/logs; got status=%d body=%s", wNonAdminPost.Code, wNonAdminPost.Body.String())
		}
	})
}

func TestPhase3DM1ReadOnlyViewScopeRejectsNonReadOnlyFunctionBeforeExecution(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		svc, _, plugins, _, _, managerCtx := newViewPolicyTestEnv(t, store, h)
		bundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "ro-server-check",
				Version:     "1.0.0",
				Description: "Server read-only function check",
				UI: &model.PluginUI{
					Pages: []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "Main"}},
					Server: &model.PluginUIServer{
						Entry: "server.js",
						Handlers: map[string]model.PluginUIServerHandler{
							"mutate": {ReadOnly: false},
							"peek":   {ReadOnly: true},
						},
					},
				},
			},
			Files: map[string][]byte{
				"index.html": []byte("<h1>Check</h1>"),
				"server.js":  []byte("export function mutate() { return { ok: true }; }\nexport function peek() { return { ok: true }; }\n"),
			},
		}
		if _, err := plugins.Install(managerCtx, bundle, ""); err != nil {
			t.Fatal(err)
		}

		postCall := func(fnName, viewScopeHeader string) *httptest.ResponseRecorder {
			body := bytes.NewBufferString(`{"name":"` + fnName + `","args":{}}`)
			req := httptest.NewRequest(http.MethodPost, "/api/v1/views/plugin/ro-server-check/call", body)
			req.Header.Set("Authorization", "Bearer admin")
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Morning-View", "plugin:ro-server-check")
			if viewScopeHeader != "" {
				req.Header.Set("X-Morning-View-Scope", viewScopeHeader)
			}
			w := httptest.NewRecorder()
			svc.Handler().ServeHTTP(w, req)
			return w
		}

		wBlocked := postCall("mutate", "write=0")
		if wBlocked.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for non-read-only function under write=0, got status=%d body=%s", wBlocked.Code, wBlocked.Body.String())
		}

		wAllowed := postCall("peek", "write=0")
		if wAllowed.Code != http.StatusOK {
			t.Fatalf("expected 200 for read-only function under write=0, got status=%d body=%s", wAllowed.Code, wAllowed.Body.String())
		}

		wWritable := postCall("mutate", "")
		if wWritable.Code != http.StatusOK {
			t.Fatalf("expected 200 for non-read-only function when write is allowed, got status=%d body=%s", wWritable.Code, wWritable.Body.String())
		}
	})
}
