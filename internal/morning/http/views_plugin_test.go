package http

import (
	"context"
	"encoding/json/jsontext"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	aiservice "github.com/vibeidle/morning/internal/morning/service/ai"
	channelservice "github.com/vibeidle/morning/internal/morning/service/channel"
	pluginservice "github.com/vibeidle/morning/internal/morning/service/plugin"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	management "github.com/vibeidle/morning/internal/morning/tool"
	runtime "github.com/vibeidle/morning/internal/script"
	"github.com/vibeidle/morning/pkg/database"
)

// declaredRuntime stands in for the script host; reaching it means the view call was admitted.
type declaredRuntime struct{}

func (declaredRuntime) Run(context.Context, runtime.Request) (runtime.Result, error) {
	return runtime.Result{Output: jsontext.Value(`{"declared":true}`)}, nil
}

// An administrator's view runs only the functions whose surfaces explicitly include "view"; catalog operations,
// undeclared package functions and other packages' functions are refused before anything runs.
func TestPluginViewCallRunsOnlyDeclaredFunctions(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		accounts := &catalogAccounts{}
		accounts.principal.Store(&auth.Principal{Subject: "view-admin", Kind: auth.APIKey, APIKeyID: "view-admin", Admin: true})
		channels, err := channelservice.New(4, channelservice.ToolConfig{Timeout: time.Second, TimeoutMax: 3 * time.Second}, store, fileRegistrationAllowed{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := channels.Close(); err != nil {
				t.Error(err)
			}
		})
		registry, err := agenttool.NewRegistry(nil)
		if err != nil {
			t.Fatal(err)
		}
		catalog := management.NewCatalog(accounts, aiservice.New(store, nil, registry, nil), registry, channels)
		ws := workspace.New(store, catalog)
		plugins := pluginservice.New(store, catalog, declaredRuntime{}, ws, t.TempDir())
		plugins.SetAutoApprove(true)
		catalog.SetInstalledFunctions(plugins)
		if err := registry.Register(append(plugins.Entries(), management.WorkspaceEntries(accounts, ws)...)...); err != nil {
			t.Fatal(err)
		}
		manager := management.WithAccess(t.Context(), management.Access{Subject: "view-admin", Management: true})
		bundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "local-board",
				Version:     "1.0.0",
				Description: "Board",
				Templates:   []string{"items.data"},
				Tools: map[string]model.PluginTool{
					"hidden": {Description: "Fixture", Script: "hidden.js", ReadOnly: true, InputSchema: jsontext.Value(`{"type":"object"}`), OutputSchema: jsontext.Value(`{"type":"object"}`)},
				},
				UI: &model.PluginUI{
					Pages: []model.PluginUIPage{{ID: "main", Entry: "index.html", Assets: []string{}, Title: "Board"}},
					Server: &model.PluginUIServer{
						Entry: "server.js",
						Handlers: map[string]model.PluginUIServerHandler{
							"read": {ReadOnly: true},
						},
					},
				},
			},
			Files: map[string][]byte{
				"server.js":  []byte(`export function read() { return {declared: true}; }`),
				"hidden.js":  []byte(`export default () => ({hidden: true})`),
				"index.html": []byte("<h1>Board</h1>"),
				"items.data": []byte(`{"name":"Items","fields":[{"name":"Text","kind":"text","primary":true}]}`),
			},
		}
		other := model.PluginBundle{Manifest: model.PluginManifest{Name: "local-other", Version: "1.0.0", Description: "Other", Tools: map[string]model.PluginTool{"read": {Description: "Fixture", Script: "read.js", ReadOnly: true, InputSchema: jsontext.Value(`{"type":"object"}`), OutputSchema: jsontext.Value(`{"type":"object"}`)}}}, Files: map[string][]byte{"read.js": []byte(`export default () => ({other: true})`)}}
		for _, b := range []model.PluginBundle{bundle, other} {
			if _, err := plugins.Install(manager, b, ""); err != nil {
				t.Fatal(err)
			}
		}
		authentication, err := auth.New(baseconf.AuthConfig{CookieName: "plugin-view-fixture"}, "", auth.Verifiers{Bearer: func(ctx context.Context, _ string) (*auth.Principal, error) { return accounts.Get(ctx, "view-admin") }})
		if err != nil {
			t.Fatal(err)
		}
		svc := &Service{plugins: plugins, pluginViews: plugins, catalog: catalog}
		router := gin.New()
		router.Group("/api/v1", authentication.Middleware(), toolCaller).POST("/views/plugin/:name/call", svc.handlePluginViewCall)
		call := func(body string) *httptest.ResponseRecorder {
			t.Helper()
			req := httptest.NewRequest("POST", "/api/v1/views/plugin/local-board/call", strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer synthetic")
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			return w
		}
		if w := call(`{"name":"read","args":{}}`); w.Code != 200 || !strings.Contains(w.Body.String(), "declared") {
			t.Fatalf("declared view function: %d %s", w.Code, w.Body)
		}
		for _, tc := range []struct {
			body string
			want int
		}{
			{`{"name":"table.query","args":{"table":"/local-board/items.data"}}`, 400},
			{`{"name":"channel.list","args":{}}`, 400},
			{`{"name":"plugin.list","args":{"kind":"docs","name":"local-board"}}`, 400},
			{`{"name":"hidden","args":{}}`, 404},
			{`{"name":"local-other.read","args":{}}`, 400},
		} {
			if w := call(tc.body); w.Code != tc.want {
				t.Errorf("undeclared view operation %s: got %d want %d %s", tc.body, w.Code, tc.want, w.Body)
			}
		}
	})
}

func TestMorningViewHeaderPluginEnabledRecheck(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		accounts := &catalogAccounts{}
		accounts.principal.Store(&auth.Principal{Subject: "view-admin", Kind: auth.APIKey, APIKeyID: "view-admin", Admin: true})
		channels, err := channelservice.New(4, channelservice.ToolConfig{Timeout: time.Second, TimeoutMax: 3 * time.Second}, store, fileRegistrationAllowed{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := channels.Close(); err != nil {
				t.Error(err)
			}
		})
		registry, err := agenttool.NewRegistry(nil)
		if err != nil {
			t.Fatal(err)
		}
		catalog := management.NewCatalog(accounts, aiservice.New(store, nil, registry, nil), registry, channels)
		ws := workspace.New(store, catalog)
		plugins := pluginservice.New(store, catalog, declaredRuntime{}, ws, t.TempDir())
		plugins.SetAutoApprove(true)
		catalog.SetInstalledFunctions(plugins)
		manager := management.WithAccess(t.Context(), management.Access{Subject: "view-admin", Management: true})
		bundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "local-gated",
				Version:     "1.0.0",
				Description: "Gated view plugin",
				Permissions: []string{model.PluginPermChannelsRead},
				UI:          &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "Gated"}}},
			},
			Files: map[string][]byte{"index.html": []byte("<h1>Gated</h1>")},
		}
		if _, err := plugins.Install(manager, bundle, ""); err != nil {
			t.Fatal(err)
		}
		authentication, err := auth.New(baseconf.AuthConfig{CookieName: "view-header-fixture"}, "", auth.Verifiers{
			Bearer: func(ctx context.Context, _ string) (*auth.Principal, error) { return accounts.Get(ctx, "view-admin") },
		})
		if err != nil {
			t.Fatal(err)
		}
		svc := &Service{plugins: plugins, pluginViews: plugins, catalog: catalog}
		router := gin.New()
		router.Group("/api/v1", authentication.Middleware(), svc.enforceViewPolicy).GET("/channels", func(c *gin.Context) {
			c.Status(200)
		})

		do := func(header string) int {
			req := httptest.NewRequest("GET", "/api/v1/channels", nil)
			req.Header.Set("Authorization", "Bearer synthetic")
			if header != "" {
				req.Header.Set("X-Morning-View", header)
			}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			return w.Code
		}

		if code := do(""); code != 200 {
			t.Fatalf("no header = %d, want 200", code)
		}
		for _, bad := range []string{"invalid", "plugin:", "plugin:../etc", "channel:not-a-valid-channel", "plugin:BAD_CAPS"} {
			if code := do(bad); code != 400 {
				t.Fatalf("malformed header %q = %d, want 400", bad, code)
			}
		}
		if code := do("plugin:local-gated"); code != 200 {
			t.Fatalf("enabled plugin header = %d, want 200", code)
		}
		accounts.principal.Store(&auth.Principal{Subject: "view-admin", Kind: auth.APIKey, APIKeyID: "view-admin", Admin: false})
		if code := do("plugin:local-gated"); code != 403 {
			t.Fatalf("non-admin plugin header = %d, want 403", code)
		}
		accounts.principal.Store(&auth.Principal{Subject: "view-admin", Kind: auth.APIKey, APIKeyID: "view-admin", Admin: true})
		if err := plugins.SetEnabled(manager, "local-gated", false); err != nil {
			t.Fatal(err)
		}
		if code := do("plugin:local-gated"); code != 403 {
			t.Fatalf("disabled plugin header = %d, want 403", code)
		}
		if err := plugins.Uninstall(manager, "local-gated"); err != nil {
			t.Fatal(err)
		}
		if code := do("plugin:local-gated"); code != 404 {
			t.Fatalf("uninstalled plugin header = %d, want 404", code)
		}
	})
}
