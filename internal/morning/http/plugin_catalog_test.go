package http

import (
	"bytes"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/gin-gonic/gin"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	aiservice "github.com/vibeidle/morning/internal/morning/service/ai"
	pluginservice "github.com/vibeidle/morning/internal/morning/service/plugin"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	management "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
)

func TestHTTPPluginCatalogRichMetadataFailoverAndPreviewIcon(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		accounts := &catalogAccounts{}
		admin := &auth.Principal{Subject: "fixture-admin", Kind: auth.LocalAdmin, Admin: true}
		accounts.principal.Store(admin)
		registry, err := agenttool.NewRegistry(nil)
		if err != nil {
			t.Fatal(err)
		}
		catalog := management.NewCatalog(accounts, aiservice.New(store, nil, registry, nil), registry, nil)
		ws := workspace.New(store, catalog)
		plugins := pluginservice.New(store, catalog, nil, ws, t.TempDir())
		plugins.SetAutoApprove(true)
		plugins.SetBuiltinFS(fstest.MapFS{})

		primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer primary.Close()

		fallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"version": 1,
				"generated": "2026-12-31T00:00:00Z",
				"plugins": [
					{
						"name": "telegram",
						"repo": "vibeidle/morning-plugin-telegram",
						"spec": "github:vibeidle/morning-plugin-telegram",
						"title": "Telegram",
						"titles": {"zh-Hans": "Telegram 个人号"},
						"description": "Connect personal Telegram accounts.",
						"descriptions": {"zh-Hans": "接入 Telegram 个人号。"},
						"icon": {"path": "M12 2L2 7l10 5 10-5-10-5z", "mode": "fill"},
						"author": "vibeidle",
						"official": true,
						"version": "0.1.0",
						"category": "Channels"
					},
					{
						"name": "degraded-entry",
						"spec": "github:example/degraded-entry",
						"description": "Malformed icon omitted",
						"icon": {"path": "<bad>"}
					}
				]
			}`))
		}))
		defer fallback.Close()

		plugins.SetDefaultCatalogURLs([]string{primary.URL, fallback.URL})

		dir := t.TempDir()
		manifestBytes := []byte(`{
			"name": "http-icon-preview",
			"version": "1.0.0",
			"title": "Icon Demo",
			"description": "Preview icon check",
			"icon": {"path": "M4 12h16M12 4v16", "mode": "fill"},
			"skills": [{"id": "guide", "name": "Guide", "file": "SKILL.md"}]
		}`)
		if err := os.WriteFile(filepath.Join(dir, "plugin.json"), manifestBytes, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("# Guide\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		svc := &Service{
			engine:      gin.New(),
			catalog:     catalog,
			plugins:     plugins,
			pluginViews: plugins,
		}
		router := gin.New()
		api := router.Group("/api/v1", func(c *gin.Context) {
			c.Request = c.Request.WithContext(auth.WithPrincipal(c.Request.Context(), admin))
			c.Next()
		})
		api.GET("/plugins/catalog", svc.handleListPluginCatalog)
		api.POST("/plugins/resolve-source", svc.handleResolvePluginSource)
		api.POST("/plugins/validate", svc.handleValidatePlugin)

		do := func(method, path string, body any) *httptest.ResponseRecorder {
			t.Helper()
			var reader *bytes.Reader
			if body != nil {
				raw, mErr := json.Marshal(body)
				if mErr != nil {
					t.Fatal(mErr)
				}
				reader = bytes.NewReader(raw)
			} else {
				reader = bytes.NewReader(nil)
			}
			req := httptest.NewRequest(method, path, reader)
			if body != nil {
				req.Header.Set("Content-Type", "application/json")
			}
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			return rec
		}

		wCat := do(http.MethodGet, "/api/v1/plugins/catalog", nil)
		if wCat.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/plugins/catalog = HTTP %d %s", wCat.Code, wCat.Body.String())
		}
		var catEnv struct {
			Data PluginCatalogResp `json:"data"`
		}
		if err := json.Unmarshal(wCat.Body.Bytes(), &catEnv); err != nil {
			t.Fatal(err)
		}
		if len(catEnv.Data.Plugins) != 2 {
			t.Fatalf("expected 2 catalog plugins, got %+v", catEnv.Data.Plugins)
		}
		tg := catEnv.Data.Plugins[0]
		if tg.Name != "telegram" || tg.Title != "Telegram" || tg.Titles["zh-Hans"] != "Telegram 个人号" || tg.Descriptions["zh-Hans"] != "接入 Telegram 个人号。" || tg.Author != "vibeidle" || !tg.Official || tg.Category != "channels" {
			t.Fatalf("unexpected telegram catalog entry: %+v", tg)
		}
		if tg.Icon == nil || tg.Icon.Path != "M12 2L2 7l10 5 10-5-10-5z" || tg.Icon.ViewBox != "0 0 24 24" || tg.Icon.Mode != "fill" {
			t.Fatalf("unexpected telegram catalog icon: %+v", tg.Icon)
		}
		degraded := catEnv.Data.Plugins[1]
		if degraded.Name != "degraded-entry" || degraded.Icon != nil {
			t.Fatalf("expected degraded-entry kept with nil icon, got %+v", degraded)
		}

		wResolve := do(http.MethodPost, "/api/v1/plugins/resolve-source", PluginResolveSourceReq{Source: dir})
		if wResolve.Code != http.StatusOK {
			t.Fatalf("POST /api/v1/plugins/resolve-source = HTTP %d %s", wResolve.Code, wResolve.Body.String())
		}
		var resolveEnv struct {
			Data PluginResolveSourceResp `json:"data"`
		}
		if err := json.Unmarshal(wResolve.Body.Bytes(), &resolveEnv); err != nil {
			t.Fatal(err)
		}
		if resolveEnv.Data.Plugin == nil || resolveEnv.Data.Plugin.Icon == nil || resolveEnv.Data.Plugin.Icon.Path != "M4 12h16M12 4v16" || resolveEnv.Data.Plugin.Icon.Mode != "fill" {
			t.Fatalf("resolve-source missing plugin.icon: %+v", resolveEnv.Data.Plugin)
		}

		wVal := do(http.MethodPost, "/api/v1/plugins/validate", PluginValidateReq{Source: dir})
		if wVal.Code != http.StatusOK {
			t.Fatalf("POST /api/v1/plugins/validate = HTTP %d %s", wVal.Code, wVal.Body.String())
		}
		var valEnv struct {
			Data PluginPreviewResp `json:"data"`
		}
		if err := json.Unmarshal(wVal.Body.Bytes(), &valEnv); err != nil {
			t.Fatal(err)
		}
		if valEnv.Data.Icon == nil || valEnv.Data.Icon.Path != "M4 12h16M12 4v16" || valEnv.Data.Icon.Mode != "fill" {
			t.Fatalf("validate missing icon: %+v", valEnv.Data)
		}
	})
}
