package http

import (
	"bytes"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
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

func TestOpenSourceHTTPResolveSourceDocsAndI18n(t *testing.T) {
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

		dir := t.TempDir()
		manifestBytes := []byte(`{
			"name": "http-i18n",
			"version": "1.0.0",
			"title": "Demo",
			"titles": {"zh-Hans": "示例"},
			"description": "Demo plugin",
			"descriptions": {"zh-Hans": "示例插件"},
			"ui": {"pages": [{"id": "main", "title": "Main", "entry": "index.html"}]}
		}`)
		if err := os.WriteFile(filepath.Join(dir, "plugin.json"), manifestBytes, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<h1>Hi</h1>"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# EN\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "README.zh-CN.md"), []byte("# ZH\n"), 0o600); err != nil {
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
		api.POST("/plugins/resolve-source", svc.handleResolvePluginSource)
		api.POST("/plugins/validate", svc.handleValidatePlugin)
		api.POST("/plugins/install", svc.handleInstallPluginSource)
		api.GET("/plugins", svc.handleListPlugins)
		api.GET("/plugins/:name", svc.handleGetPluginDetail)
		api.GET("/plugins/:name/docs", svc.handleGetPluginDocs)
		api.GET("/views/plugins", svc.handleListPluginViews)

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

		wResolve := do(http.MethodPost, "/api/v1/plugins/resolve-source", PluginResolveSourceReq{Source: dir})
		if wResolve.Code != http.StatusOK {
			t.Fatalf("resolve-source: HTTP %d %s", wResolve.Code, wResolve.Body.String())
		}
		var resolvedEnv struct {
			Data PluginResolveSourceResp `json:"data"`
		}
		if err := json.Unmarshal(wResolve.Body.Bytes(), &resolvedEnv); err != nil {
			t.Fatal(err)
		}
		if resolvedEnv.Data.Kind != "plugin" || resolvedEnv.Data.Plugin == nil || resolvedEnv.Data.Plugin.Titles["zh-Hans"] != "示例" || resolvedEnv.Data.Plugin.Readmes["zh-CN"] != "# ZH\n" {
			t.Fatalf("unexpected resolve-source response: %+v", resolvedEnv.Data)
		}

		wInstall := do(http.MethodPost, "/api/v1/plugins/install", PluginInstallSourceReq{Source: dir})
		if wInstall.Code != http.StatusOK {
			t.Fatalf("install: HTTP %d %s", wInstall.Code, wInstall.Body.String())
		}

		wDocs := do(http.MethodGet, "/api/v1/plugins/http-i18n/docs", nil)
		if wDocs.Code != http.StatusOK {
			t.Fatalf("docs: HTTP %d %s", wDocs.Code, wDocs.Body.String())
		}
		var docsEnv struct {
			Data PluginDocsResp `json:"data"`
		}
		if err := json.Unmarshal(wDocs.Body.Bytes(), &docsEnv); err != nil {
			t.Fatal(err)
		}
		var docPaths []string
		for _, d := range docsEnv.Data.Documents {
			docPaths = append(docPaths, d.Path)
		}
		if !slices.Contains(docPaths, "README.zh-CN.md") {
			t.Fatalf("GET /plugins/{name}/docs must include README.zh-CN.md, got %v", docPaths)
		}

		wDetail := do(http.MethodGet, "/api/v1/plugins/http-i18n", nil)
		if wDetail.Code != http.StatusOK {
			t.Fatalf("detail: HTTP %d %s", wDetail.Code, wDetail.Body.String())
		}
		var detailEnv struct {
			Data PluginDetailResp `json:"data"`
		}
		if err := json.Unmarshal(wDetail.Body.Bytes(), &detailEnv); err != nil {
			t.Fatal(err)
		}
		if detailEnv.Data.Titles["zh-Hans"] != "示例" || detailEnv.Data.Descriptions["zh-Hans"] != "示例插件" {
			t.Fatalf("detail missing localized titles/descriptions: %+v", detailEnv.Data)
		}
		if slices.Contains(detailEnv.Data.Documents, "README.zh-CN.md") {
			t.Fatalf("Summary.Documents must remain unchanged, got %v", detailEnv.Data.Documents)
		}

		wViews := do(http.MethodGet, "/api/v1/views/plugins", nil)
		if wViews.Code != http.StatusOK {
			t.Fatalf("views: HTTP %d %s", wViews.Code, wViews.Body.String())
		}
		var viewsEnv struct {
			Data PluginViewCatalogResp `json:"data"`
		}
		if err := json.Unmarshal(wViews.Body.Bytes(), &viewsEnv); err != nil {
			t.Fatal(err)
		}
		if len(viewsEnv.Data.Items) != 1 || viewsEnv.Data.Items[0].Titles["zh-Hans"] != "示例" || viewsEnv.Data.Items[0].Descriptions["zh-Hans"] != "示例插件" {
			t.Fatalf("views catalog missing localized metadata: %+v", viewsEnv.Data.Items)
		}
	})
}
