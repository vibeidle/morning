package http

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"

	"github.com/gin-gonic/gin"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	aiservice "github.com/vibeidle/morning/internal/morning/service/ai"
	pluginservice "github.com/vibeidle/morning/internal/morning/service/plugin"
	taskservice "github.com/vibeidle/morning/internal/morning/service/task"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	management "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
)

func TestPluginAutomationHTTPOwnerPluginAndToggleBoundary(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		accounts := &catalogAccounts{}
		accounts.principal.Store(&auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true})
		registry, err := agenttool.NewRegistry(nil)
		if err != nil {
			t.Fatal(err)
		}
		catalog := management.NewCatalog(accounts, aiservice.New(store, nil, registry, nil), registry, nil)
		ws := workspace.New(store, catalog)
		plugins := pluginservice.New(store, catalog, nil, ws, t.TempDir())
		plugins.SetAutoApprove(true)
		plugins.SetBuiltinFS(fstest.MapFS{})
		catalog.SetInstalledFunctions(plugins)

		tasks := taskservice.New(store, accounts, nil, nil, nil, nil, 0)
		tasks.SetInstalledFunctions(plugins)
		t.Cleanup(tasks.Close)

		bundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "http-auto-pkg",
				Version:     "1.0.0",
				Description: "HTTP automation test",
				Automation: &model.PluginAutomationBundle{Rules: []model.PluginAutomationRule{{
					Key:            "daily_check",
					Name:           "Daily Check",
					Trigger:        "cron",
					Cron:           "0 9 * * *",
					PermissionMode: model.ChatPermissionStandard,
					Action:         model.PluginAutomationAction{Kind: "tool", Tool: "check", Input: jsontext.Value(`{}`)},
				}}},
				Tools: map[string]model.PluginTool{
					"check": {
						Description:  "Check",
						Script:       "check.js",
						ReadOnly:     true,
						InputSchema:  jsontext.Value(`{"type":"object"}`),
						OutputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
			},
			Files: map[string][]byte{
				"check.js": []byte(`export default () => ({ ok: true })`),
			},
		}
		managerCtx := management.WithAccess(t.Context(), management.Access{Subject: auth.LocalAdmin, Management: true})
		if _, err := plugins.Install(managerCtx, bundle, ""); err != nil {
			t.Fatalf("Install: %v", err)
		}

		authentication, err := auth.New(baseconf.AuthConfig{CookieName: "auto-fixture"}, "", auth.Verifiers{
			Bearer: func(ctx context.Context, _ string) (*auth.Principal, error) {
				return accounts.Get(ctx, auth.LocalAdmin)
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		svc := &Service{plugins: plugins, catalog: catalog, automations: tasks}
		router := gin.New()
		api := router.Group("/api/v1", authentication.Middleware(), toolCaller)
		svc.initAutomationRouter(api)

		doReq := func(method, path, body string) *httptest.ResponseRecorder {
			req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
			req.Header.Set("Authorization", "Bearer synthetic")
			if body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			return rec
		}

		rec := doReq(http.MethodGet, "/api/v1/automations", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/automations status=%d body=%s", rec.Code, rec.Body.String())
		}
		var listResp SuccessResp[AutomationsResp]
		if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
			t.Fatalf("decode list: %v", err)
		}
		if len(listResp.Data.Items) != 1 {
			t.Fatalf("items = %d, want 1", len(listResp.Data.Items))
		}
		item := listResp.Data.Items[0]
		if item.OwnerPlugin != "http-auto-pkg" || item.DedupKey != "plugin:http-auto-pkg:daily_check" || !item.Enabled {
			t.Fatalf("unexpected automation resp: %+v", item)
		}

		toggleRec := doReq(http.MethodPut, "/api/v1/automations/"+item.ID, `{"enabled":false}`)
		if toggleRec.Code != http.StatusOK {
			t.Fatalf("PUT enabled=false status=%d body=%s", toggleRec.Code, toggleRec.Body.String())
		}

		tamperRec := doReq(http.MethodPut, "/api/v1/automations/"+item.ID, `{"permissionMode":"full_access"}`)
		if tamperRec.Code != http.StatusForbidden {
			t.Fatalf("PUT permissionMode tamper status=%d, want 403 body=%s", tamperRec.Code, tamperRec.Body.String())
		}

		delRec := doReq(http.MethodDelete, "/api/v1/automations/"+item.ID, "")
		if delRec.Code != http.StatusForbidden {
			t.Fatalf("DELETE plugin automation status=%d, want 403 body=%s", delRec.Code, delRec.Body.String())
		}
	})
}
