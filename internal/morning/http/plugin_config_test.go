package http

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	aiservice "github.com/vibeidle/morning/internal/morning/service/ai"
	pluginservice "github.com/vibeidle/morning/internal/morning/service/plugin"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	management "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
)

func TestPluginConfigHTTPAndCatalogTools(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		accounts := &catalogAccounts{}
		accounts.principal.Store(&auth.Principal{Subject: "fixture-key", Kind: auth.APIKey, APIKeyID: "fixture-key", Admin: true})
		registry, err := agenttool.NewRegistry(nil)
		if err != nil {
			t.Fatal(err)
		}
		catalog := management.NewCatalog(accounts, aiservice.New(store, nil, registry, nil), registry, nil)
		ws := workspace.New(store, catalog)
		plugins := pluginservice.New(store, catalog, nil, ws, t.TempDir())
		plugins.SetAutoApprove(true)
		catalog.SetInstalledFunctions(plugins)
		if err := registry.Register(append(plugins.Entries(), management.WorkspaceEntries(accounts, ws)...)...); err != nil {
			t.Fatal(err)
		}
		manager := management.WithAccess(t.Context(), management.Access{Subject: "fixture-key", Management: true})
		cfgBundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "local-cfg",
				Version:     "1.0.0",
				Description: "Configurable plugin",
				Config:      jsontext.Value(`{"endpoint":"http://default","token":""}`),
				ConfigSchema: jsontext.Value(`{
					"type": "object",
					"properties": {
						"endpoint": { "type": "string" },
						"token": { "type": "string", "writeOnly": true },
						"skip": { "type": "boolean" }
					},
					"additionalProperties": false
				}`),
				Tools: map[string]model.PluginTool{
					"read": {Description: "Read", Script: "read.js", ReadOnly: true, InputSchema: jsontext.Value(`{"type":"object"}`), OutputSchema: jsontext.Value(`{"type":"object"}`)},
				},
			},
			Files: map[string][]byte{"read.js": []byte(`export default () => ({})`)},
		}
		plainBundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "local-plain",
				Version:     "1.0.0",
				Description: "Non-configurable plugin",
				Tools: map[string]model.PluginTool{
					"read": {Description: "Read", Script: "read.js", ReadOnly: true, InputSchema: jsontext.Value(`{"type":"object"}`), OutputSchema: jsontext.Value(`{"type":"object"}`)},
				},
			},
			Files: map[string][]byte{"read.js": []byte(`export default () => ({})`)},
		}
		for _, b := range []model.PluginBundle{cfgBundle, plainBundle} {
			if _, err := plugins.Install(manager, b, ""); err != nil {
				t.Fatal(err)
			}
		}

		authentication, err := auth.New(baseconf.AuthConfig{CookieName: "plugin-cfg-fixture"}, "", auth.Verifiers{Bearer: func(ctx context.Context, _ string) (*auth.Principal, error) { return accounts.Get(ctx, "fixture-key") }})
		if err != nil {
			t.Fatal(err)
		}
		svc := &Service{plugins: plugins, catalog: catalog}
		router := gin.New()
		api := router.Group("/api/v1", authentication.Middleware(), toolCaller)
		api.GET("/plugins", svc.handleListPlugins)
		api.GET("/plugins/:name/config", svc.handleGetPluginConfig)
		api.PUT("/plugins/:name/config", svc.handleUpdatePluginConfig)
		api.POST("/call", svc.handleCallFunction)

		call := func(method, path, body string, status int) []byte {
			t.Helper()
			req := httptest.NewRequest(method, path, strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer synthetic")
			if body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			if w.Code != status {
				t.Fatalf("%s %s: status=%d want=%d body=%s", method, path, w.Code, status, w.Body.String())
			}
			return w.Body.Bytes()
		}

		const secret = "sk-secret-value-123456"
		masked := model.MaskKey(secret)

		call("GET", "/api/v1/plugins/local-missing/config", "", 404)
		call("GET", "/api/v1/plugins/local-plain/config", "", 400)
		call("PUT", "/api/v1/plugins/local-cfg/config", `{"config":{"endpoint":42}}`, 400)
		call("PUT", "/api/v1/plugins/local-cfg/config", `{"config":{"endpoint":"http://x"},"reset":true}`, 400)

		managedRaw := call("GET", "/api/v1/plugins?management=true", "", 200)
		var managed struct {
			Data PluginListResp `json:"data"`
		}
		if err := json.Unmarshal(managedRaw, &managed); err != nil {
			t.Fatal(err)
		}
		for _, item := range managed.Data.Items {
			if item.Name == "local-cfg" && !item.Configurable {
				t.Fatalf("local-cfg should be configurable=true: %s", managedRaw)
			}
			if item.Name == "local-plain" && item.Configurable {
				t.Fatalf("local-plain should be configurable=false: %s", managedRaw)
			}
		}

		putRaw := call("PUT", "/api/v1/plugins/local-cfg/config", `{"config":{"endpoint":"http://custom","token":"`+secret+`","skip":true}}`, 200)
		if strings.Contains(string(putRaw), secret) || !strings.Contains(string(putRaw), masked) {
			t.Fatalf("PUT response leaked or missed mask: %s", putRaw)
		}

		getRaw := call("GET", "/api/v1/plugins/local-cfg/config", "", 200)
		var cfgResp struct {
			Data PluginConfigResp `json:"data"`
		}
		if err := json.Unmarshal(getRaw, &cfgResp); err != nil {
			t.Fatal(err)
		}
		if !cfgResp.Data.Overridden || strings.Contains(string(getRaw), secret) || !strings.Contains(string(cfgResp.Data.Config), masked) {
			t.Fatalf("GET config unexpected: %s", getRaw)
		}

		toolGet := call("POST", "/api/v1/call", `{"name":"plugin.list","args":{"kind":"config","name":"local-cfg"}}`, 200)
		if strings.Contains(string(toolGet), secret) || !strings.Contains(string(toolGet), masked) {
			t.Fatalf("plugin.list config tool response unexpected: %s", toolGet)
		}
		toolSet := call("POST", "/api/v1/call", `{"name":"plugin.configure","args":{"name":"local-cfg","config":{"endpoint":"http://via-tool","token":"`+masked+`","skip":false}}}`, 200)
		if strings.Contains(string(toolSet), secret) || !strings.Contains(string(toolSet), "http://via-tool") || !strings.Contains(string(toolSet), masked) {
			t.Fatalf("plugin.configure tool response unexpected: %s", toolSet)
		}
		resetRaw := call("PUT", "/api/v1/plugins/local-cfg/config", `{"reset":true}`, 200)
		if err := json.Unmarshal(resetRaw, &cfgResp); err != nil {
			t.Fatal(err)
		}
		if cfgResp.Data.Overridden || !strings.Contains(string(cfgResp.Data.Config), `"endpoint":"http://default"`) {
			t.Fatalf("reset config unexpected: %s", resetRaw)
		}

		accounts.principal.Store(&auth.Principal{Subject: "fixture-key", Kind: auth.APIKey, APIKeyID: "fixture-key"})
		call("GET", "/api/v1/plugins/local-cfg/config", "", 403)
		call("PUT", "/api/v1/plugins/local-cfg/config", `{"reset":true}`, 403)
	})
}
