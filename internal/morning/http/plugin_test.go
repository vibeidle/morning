package http

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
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
	taskservice "github.com/vibeidle/morning/internal/morning/service/task"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	management "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestPluginListHTTPAuthorityAndDocuments(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		accounts := &catalogAccounts{}
		accounts.principal.Store(&auth.Principal{Subject: "fixture-key", Kind: auth.APIKey, APIKeyID: "fixture-key", Admin: true})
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
		plugins := pluginservice.New(store, catalog, nil, ws, t.TempDir())
		plugins.SetAutoApprove(true)
		plugins.SetBuiltinFS(fstest.MapFS{})
		catalog.SetInstalledFunctions(plugins)
		if err := registry.Register(append(plugins.Entries(), management.WorkspaceEntries(accounts, ws)...)...); err != nil {
			t.Fatal(err)
		}
		manager := management.WithAccess(t.Context(), management.Access{Subject: "fixture-key", Management: true})
		bundle := func(name string, capabilities []string) model.PluginBundle {
			return model.PluginBundle{Manifest: model.PluginManifest{Name: name, Version: "1.2.0", Description: name + " description" + strings.Join(capabilities, " "), Config: jsontext.Value(`{"secret":"config-secret"}`), Docs: []string{"guide.md"}, Tools: map[string]model.PluginTool{"read": {Description: "Read", Script: "read.js", ReadOnly: true, InputSchema: jsontext.Value(`{"type":"object"}`), OutputSchema: jsontext.Value(`{"type":"object"}`)}}}, Files: map[string][]byte{"read.js": []byte(`export default () => ({})`), "guide.md": []byte("Declared guide text"), "private.md": []byte("private-file-secret")}}
		}
		withView := bundle("local-allowed", nil)
		withView.Manifest.UI = &model.PluginUI{
			Pages: []model.PluginUIPage{{ID: "board", Entry: "index.html", Assets: []string{}, Title: "Alpha Board", Icon: &model.PluginIcon{Name: "layout-dashboard"}}},
		}
		withView.Files["index.html"] = []byte("<h1>View fixture</h1>")
		for _, b := range []model.PluginBundle{withView, bundle("local-restricted", []string{"table.schema"}), bundle("local-disabled", nil)} {
			if _, err := plugins.Install(manager, b, ""); err != nil {
				t.Fatal(err)
			}
		}

		dev := bundle("local-restricted", []string{"table.schema"})
		dev.Manifest.Docs = []string{"restricted-only-guide.md"}
		dev.Files["restricted-only-guide.md"] = dev.Files["guide.md"]
		delete(dev.Files, "guide.md")
		dir := t.TempDir()
		manifest, err := json.Marshal(dev.Manifest)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "plugin.json"), manifest, 0600); err != nil {
			t.Fatal(err)
		}
		for name, data := range dev.Files {
			if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
				t.Fatal(err)
			}
		}
		accounts.principal.Store(&auth.Principal{Subject: "fixture-key", Kind: auth.LocalAdmin})
		if err := plugins.Uninstall(manager, "local-restricted"); err != nil {
			t.Fatal(err)
		}
		if _, err := plugins.Install(manager, model.PluginBundle{}, dir); err != nil {
			t.Fatal(err)
		}
		accounts.principal.Store(&auth.Principal{Subject: "fixture-key", Kind: auth.APIKey, APIKeyID: "fixture-key", Admin: true})

		if err := plugins.SetEnabled(manager, "local-disabled", false); err != nil {
			t.Fatal(err)
		}
		accounts.principal.Store(&auth.Principal{Subject: "fixture-key", Kind: auth.APIKey, APIKeyID: "fixture-key"})
		authentication, err := auth.New(baseconf.AuthConfig{CookieName: "plugin-fixture"}, "", auth.Verifiers{Bearer: func(ctx context.Context, _ string) (*auth.Principal, error) { return accounts.Get(ctx, "fixture-key") }})
		if err != nil {
			t.Fatal(err)
		}
		svc := &Service{plugins: plugins, pluginViews: plugins, catalog: catalog}
		router := gin.New()
		api := router.Group("/api/v1", authentication.Middleware(), toolCaller)
		api.GET("/plugins", svc.handleListPlugins)
		api.GET("/views/plugin/:name/:entryID/:sha", svc.handlePluginViewDocument)
		api.POST("/views/plugin/:name/call", svc.handlePluginViewCall)
		api.POST("/call", svc.handleCallFunction)
		call := func(method, path, body string, authenticated bool, status int) []byte {
			t.Helper()
			req := httptest.NewRequest(method, path, strings.NewReader(body))
			if authenticated {
				req.Header.Set("Authorization", "Bearer synthetic")
			}
			if body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			if w.Code != status {
				t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body.String())
			}
			return w.Body.Bytes()
		}
		call("GET", "/api/v1/plugins", "", false, 401)
		call("GET", "/api/v1/plugins", "", true, 403)
		call("GET", "/api/v1/plugins?management=true", "", true, 403)
		call("GET", "/api/v1/views/plugin/local-allowed/board/"+strings.Repeat("0", 64), "", true, 403)
		call("POST", "/api/v1/views/plugin/local-allowed/call", `{"name":"read","args":{}}`, true, 403)
		call("POST", "/api/v1/call", `{"name":"plugin.list","args":{"kind":"docs","name":"local-disabled"}}`, true, 403)
		accounts.principal.Store(&auth.Principal{Subject: "fixture-key", Kind: auth.APIKey, APIKeyID: "fixture-key", Admin: true})
		call("GET", "/api/v1/views/plugin/local-allowed/board/"+strings.Repeat("0", 64), "", true, 409)
		call("GET", "/api/v1/views/plugin/local-allowed/board/"+strings.Repeat("A", 64), "", true, 400)
		call("GET", "/api/v1/views/plugin/local-allowed/missing/"+strings.Repeat("0", 64), "", true, 404)
		managed := call("GET", "/api/v1/plugins?management=true", "", true, 200)
		var managementList struct {
			Data PluginListResp `json:"data"`
		}
		if err := json.Unmarshal(managed, &managementList); err != nil {
			t.Fatal(err)
		}
		digest := ""
		if len(managementList.Data.Items) != 3 {
			t.Fatalf("management list: %s", managed)
		}
		for _, row := range managementList.Data.Items {
			if row.Name == "local-disabled" && row.Enabled {
				t.Fatal("disabled package reported enabled")
			}
			if row.Builtin {
				t.Fatalf("installed fixture reported as built-in: %s", row.Name)
			}
			if row.Name == "local-allowed" && (row.UI == nil || len(row.UI.Pages) != 1 || row.UI.Pages[0].ID != "board" || row.UI.Pages[0].Title != "Alpha Board" || row.UI.Pages[0].Icon == nil || row.UI.Pages[0].Icon.Name != "layout-dashboard" || len(row.UI.Digest) != 64) {
				t.Fatalf("management ui declaration: %s", managed)
			}
			if row.Name == "local-allowed" {
				digest = row.UI.Digest
			}
		}
		document := "/api/v1/views/plugin/local-allowed/board/" + digest
		if page := call("GET", document, "", true, 200); !strings.Contains(string(page), "View fixture") {
			t.Fatalf("view document: %s", page)
		}
		call("POST", "/api/v1/views/plugin/local-allowed/call", `{"name":"plugin.list","args":{"kind":"docs","name":"local-allowed"}}`, true, 400)
		call("POST", "/api/v1/views/plugin/local-allowed/call", `{"name":"local-allowed.read","args":{}}`, true, 400)
		call("POST", "/api/v1/views/plugin/local-restricted/call", `{"name":"read","args":{}}`, true, 404)
		accounts.principal.Store(&auth.Principal{Subject: "fixture-key", Kind: auth.APIKey, APIKeyID: "fixture-key"})
		call("GET", document, "", true, 403)
		call("POST", "/api/v1/views/plugin/local-allowed/call", `{"name":"read","args":{}}`, true, 403)
		accounts.principal.Store(&auth.Principal{Subject: "fixture-key", Kind: auth.APIKey, APIKeyID: "fixture-key", Admin: true})
		var executable struct {
			Data struct {
				Items []map[string]jsontext.Value `json:"items"`
			} `json:"data"`
		}
		wire := call("GET", "/api/v1/plugins", "", true, 200)
		if err := json.Unmarshal(wire, &executable); err != nil {
			t.Fatal(err)
		}
		views := map[string]jsontext.Value{}
		for _, item := range executable.Data.Items {
			views[string(item["name"])] = item["ui"]
		}
		withoutView, found := views[`"local-restricted"`]
		if string(views[`"local-allowed"`]) != `{}` || !found || withoutView != nil {
			t.Fatalf("executable catalog should project only view presence: %s", wire)
		}
		disabledDoc := call("POST", "/api/v1/call", `{"name":"plugin.list","args":{"kind":"docs","name":"local-disabled"}}`, true, 200)
		if !strings.Contains(string(disabledDoc), "Declared guide text") {
			t.Fatalf("disabled docs: %s", disabledDoc)
		}
		call("POST", "/api/v1/call", `{"name":"local-disabled.read","args":{}}`, true, 503)
		accounts.principal.Store(&auth.Principal{Subject: "fixture-key", Kind: auth.APIKey, APIKeyID: "fixture-key"})
		reader := management.WithAccess(t.Context(), management.Access{Subject: "fixture-key"})
		if _, err := catalog.Resolve(reader, "local-allowed.read"); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatal(err)
		}
		if _, err := catalog.Resolve(reader, "local-restricted.read"); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("restricted execution: %v", err)
		}
		raw := call("GET", "/api/v1/plugins", "", true, 403)
		for _, secret := range []string{"local-allowed", "local-restricted", "local-disabled", "recap", "extract", "read.js", "private.md", "config-secret", "private-file-secret"} {
			if strings.Contains(string(raw), secret) {
				t.Fatalf("public list leaked %s: %s", secret, raw)
			}
		}
		call("POST", "/api/v1/call", `{"name":"plugin.list","args":{"kind":"docs","name":"local-allowed"}}`, true, 403)
		call("POST", "/api/v1/call", `{"name":"plugin.list","args":{"kind":"docs","name":"local-restricted"}}`, true, 403)
		call("POST", "/api/v1/call", `{"name":"recap.analyze","args":{}}`, true, 403)
		call("POST", "/api/v1/call", `{"name":"extract.fill","args":{}}`, true, 403)

		if err := os.Remove(filepath.Join(dir, "restricted-only-guide.md")); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("GET", "/api/v1/plugins", nil)
		req.Header.Set("Authorization", "Bearer synthetic")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if strings.Contains(w.Body.String(), "restricted-only-guide.md") || strings.Contains(w.Body.String(), "local-restricted") {
			t.Fatalf("restricted package details leaked to non-admin caller: status=%d body=%s", w.Code, w.Body.String())
		}
		if w.Code != 403 {
			t.Fatalf("non-admin dev catalog status: %d %s", w.Code, w.Body.String())
		}
		accounts.principal.Store(&auth.Principal{Subject: "fixture-key", Kind: auth.APIKey, APIKeyID: "fixture-key", Admin: true})
		listError := call("GET", "/api/v1/plugins", "", true, 400)
		docsError := call("POST", "/api/v1/call", `{"name":"plugin.list","args":{"kind":"docs","name":"local-restricted"}}`, true, 400)
		if string(listError) != string(docsError) || !strings.Contains(string(listError), "restricted-only-guide.md") {
			t.Fatalf("executable package validation differs from plugin.list docs: list=%s docs=%s", listError, docsError)
		}

		accounts.principal.Store(&auth.Principal{Subject: "fixture-key", Kind: auth.APIKey, APIKeyID: "fixture-key", Admin: true})
		if err := plugins.SetEnabled(manager, "local-allowed", false); err != nil {
			t.Fatal(err)
		}
		accounts.principal.Store(&auth.Principal{Subject: "fixture-key", Kind: auth.APIKey, APIKeyID: "fixture-key"})
		call("GET", "/api/v1/plugins", "", true, 403)
	})
}

func TestFunctionPickerActionMatchesManualHTTP(t *testing.T) {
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
		plugins.SetBuiltinFS(fstest.MapFS{})
		catalog.SetInstalledFunctions(plugins)
		ctx := management.WithAccess(t.Context(), management.Access{Subject: "fixture-key", Management: true})
		schema := jsontext.Value(`{"type":"object","required":["text","mode","tags"],"properties":{"text":{"type":"string"},"count":{"type":"integer"},"mode":{"enum":["one","two"]},"tags":{"type":"array","items":{"type":"string"}}},"additionalProperties":false}`)
		bundle := model.PluginBundle{Manifest: model.PluginManifest{Name: "local-form", Version: "1.0.0", Description: "Fictional form", Tools: map[string]model.PluginTool{"run": {Description: "Run fictional input", Script: "run.js", InputSchema: schema, OutputSchema: jsontext.Value(`{}`)}}}, Files: map[string][]byte{"run.js": []byte(`export default input => input`)}}
		if _, err := plugins.Install(ctx, bundle, ""); err != nil {
			t.Fatal(err)
		}
		tasks := taskservice.New(store, accounts, nil, nil, nil, nil, 0)
		tasks.SetInstalledFunctions(plugins)
		authentication, err := auth.New(baseconf.AuthConfig{CookieName: "form-fixture"}, "", auth.Verifiers{Bearer: func(ctx context.Context, _ string) (*auth.Principal, error) { return accounts.Get(ctx, "fixture-key") }})
		if err != nil {
			t.Fatal(err)
		}
		svc := &Service{plugins: plugins, catalog: catalog, automations: tasks}
		router := gin.New()
		api := router.Group("/api/v1", authentication.Middleware(), toolCaller)
		api.GET("/plugins", svc.handleListPlugins)
		api.POST("/automations", svc.handleCreateAutomation)
		api.GET("/automations/:automationID", svc.handleAutomation)
		call := func(method, path, body string) []byte {
			t.Helper()
			r := httptest.NewRequest(method, path, strings.NewReader(body))
			r.Header.Set("Authorization", "Bearer synthetic")
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, r)
			if w.Code != 200 {
				t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body.String())
			}
			return w.Body.Bytes()
		}
		var list struct {
			Data PluginListResp `json:"data"`
		}
		if err := json.Unmarshal(call("GET", "/api/v1/plugins", ""), &list); err != nil {
			t.Fatal(err)
		}
		if len(list.Data.Items) != 1 || list.Data.Items[0].Name != "local-form" || len(list.Data.Items[0].Tools) != 1 {
			t.Fatalf("list: %+v", list)
		}
		input := jsontext.Value(`{"text":"fictional","count":3,"mode":"two","tags":["alpha","beta"]}`)
		var saved []AutomationResp
		for _, name := range []string{"local-form.run", list.Data.Items[0].Tools[0].Name} {
			request := map[string]any{"name": "Fictional form", "action": AutomationAction{Kind: "tool", Tool: name, Input: input}}
			raw, err := json.Marshal(request)
			if err != nil {
				t.Fatal(err)
			}
			var response struct {
				Data AutomationResp `json:"data"`
			}
			if err := json.Unmarshal(call("POST", "/api/v1/automations", string(raw)), &response); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(call("GET", "/api/v1/automations/"+response.Data.ID, ""), &response); err != nil {
				t.Fatal(err)
			}
			saved = append(saved, response.Data)
		}
		if !reflect.DeepEqual(saved[0].Action, saved[1].Action) {
			t.Fatalf("picker changed stored action: %+v versus %+v", saved[0].Action, saved[1].Action)
		}
		var values map[string]any
		if err := json.Unmarshal(saved[1].Action.Input, &values); err != nil {
			t.Fatal(err)
		}
		if values["text"] != "fictional" || values["count"] != float64(3) || values["mode"] != "two" || !reflect.DeepEqual(values["tags"], []any{"alpha", "beta"}) {
			t.Fatalf("stored input: %+v", values)
		}
	})
}

func TestPluginValidateHTTPPreviewAdminOnlyAndZeroSideEffects(t *testing.T) {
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
		pluginRoot := t.TempDir()
		plugins := pluginservice.New(store, catalog, nil, ws, pluginRoot)
		plugins.SetBuiltinFS(fstest.MapFS{})
		catalog.SetInstalledFunctions(plugins)

		authentication, err := auth.New(baseconf.AuthConfig{CookieName: "preview-fixture"}, "", auth.Verifiers{
			Bearer: func(ctx context.Context, _ string) (*auth.Principal, error) { return accounts.Get(ctx, "fixture-key") },
		})
		if err != nil {
			t.Fatal(err)
		}
		svc := &Service{plugins: plugins, catalog: catalog}
		router := gin.New()
		api := router.Group("/api/v1", authentication.Middleware(), toolCaller)
		api.GET("/plugins", svc.handleListPlugins)
		api.POST("/plugins/validate", svc.handleValidatePlugin)

		pkgDir := t.TempDir()
		bundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "local-preview-demo",
				Version:     "2.1.0",
				Description: "Capability preview fixture",
				Permissions: []string{model.PluginPermExec},
				Templates:   []string{"items.data"},
				Tools: map[string]model.PluginTool{
					"ping": {
						Description:  "Ping",
						Script:       "ping.js",
						InputSchema:  jsontext.Value(`{"type":"object"}`),
						OutputSchema: jsontext.Value(`{"type":"object"}`),
						ReadOnly:     true,
					},
				},
				Hooks: map[string]model.PluginHook{
					model.HookBeforeSend: {Script: "guard.js", Order: 10, OnError: "deny", TimeoutMs: new(1000)},
				},
				UI: &model.PluginUI{
					Pages:   []model.PluginUIPage{{ID: "main", Entry: "page.html", Title: "Discord Pro", Replaces: "channel:discord"}},
					Panels:  []model.PluginUIPanel{{ID: "copilot", Slot: "channel.aside", Entry: "panel.html", Title: "Copilot", ChannelTypes: []string{"discord"}}},
					Actions: []model.PluginUIAction{{ID: "open-copilot", Placement: "channel.header", Title: "Ask Copilot", Open: "copilot"}},
				},
			},
			Files: map[string][]byte{
				"ping.js":    []byte(`export default () => ({ ok: true })`),
				"guard.js":   []byte(`export default () => null`),
				"page.html":  []byte(`<!doctype html><html><body>Page</body></html>`),
				"panel.html": []byte(`<!doctype html><html><body>Panel</body></html>`),
				"items.data": []byte(`{"name":"Items","fields":[{"name":"Title","kind":"text","primary":true}],"initialView":{"name":"List","fieldOrder":["Title"]}}`),
			},
		}
		manifestRaw, err := json.Marshal(bundle.Manifest)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pkgDir, "plugin.json"), manifestRaw, 0o600); err != nil {
			t.Fatal(err)
		}
		for name, content := range bundle.Files {
			if err := os.WriteFile(filepath.Join(pkgDir, name), content, 0o600); err != nil {
				t.Fatal(err)
			}
		}

		doReq := func(method, path, body string, authenticated bool, wantStatus int) []byte {
			t.Helper()
			req := httptest.NewRequest(method, path, strings.NewReader(body))
			if authenticated {
				req.Header.Set("Authorization", "Bearer synthetic")
			}
			if body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			if w.Code != wantStatus {
				t.Fatalf("%s %s: status=%d want=%d body=%s", method, path, w.Code, wantStatus, w.Body.String())
			}
			return w.Body.Bytes()
		}

		sourceBody, _ := json.Marshal(map[string]any{"source": pkgDir})
		doReq("POST", "/api/v1/plugins/validate", string(sourceBody), false, 401)
		accounts.principal.Store(&auth.Principal{Subject: "fixture-key", Kind: auth.APIKey, APIKeyID: "fixture-key", Admin: false})
		doReq("POST", "/api/v1/plugins/validate", string(sourceBody), true, 403)

		accounts.principal.Store(&auth.Principal{Subject: "fixture-key", Kind: auth.APIKey, APIKeyID: "fixture-key", Admin: true})
		doReq("POST", "/api/v1/plugins/validate", `{}`, true, 400)
		bothBody, _ := json.Marshal(map[string]any{"source": pkgDir, "bundle": bundle})
		doReq("POST", "/api/v1/plugins/validate", string(bothBody), true, 400)

		rawPreview := doReq("POST", "/api/v1/plugins/validate", string(sourceBody), true, 200)
		var resp struct {
			Data PluginPreviewResp `json:"data"`
		}
		if err := json.Unmarshal(rawPreview, &resp); err != nil {
			t.Fatal(err)
		}
		p := resp.Data
		if p.Name != "local-preview-demo" || p.Version != "2.1.0" || !slices.Contains(p.Permissions, model.PluginPermExec) {
			t.Fatalf("unexpected preview header: %+v", p)
		}
		wantCaps := []string{"exec", "hooks", "replaces", "templates", "tools", "view"}
		if !reflect.DeepEqual(p.Capabilities, wantCaps) {
			t.Fatalf("capabilities = %v, want %v", p.Capabilities, wantCaps)
		}

		badBundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "local-bad-template",
				Version:     "1.0.0",
				Description: "Invalid template fixture",
				Templates:   []string{"broken.data"},
				Tools: map[string]model.PluginTool{
					"ping": {
						Description:  "Ping",
						Script:       "ping.js",
						InputSchema:  jsontext.Value(`{"type":"object"}`),
						OutputSchema: jsontext.Value(`{"type":"object"}`),
						ReadOnly:     true,
					},
				},
			},
			Files: map[string][]byte{
				"ping.js":     []byte(`export default () => ({ ok: true })`),
				"broken.data": []byte(`{"name":"Broken","fields":[]}`),
			},
		}
		badBody, _ := json.Marshal(map[string]any{"bundle": badBundle})
		badRespRaw := doReq("POST", "/api/v1/plugins/validate", string(badBody), true, 400)
		var badEnv struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		if err := json.Unmarshal(badRespRaw, &badEnv); err != nil {
			t.Fatal(err)
		}
		if badEnv.Code != "common.invalid_argument" || !strings.Contains(badEnv.Message, "Invalid template: broken.data") {
			t.Fatalf("invalid template response = %+v, want 400 common.invalid_argument with template name", badEnv)
		}
		if len(p.Hooks) != 1 || p.Hooks[0].Point != model.HookBeforeSend || p.Hooks[0].Order != 10 || p.Hooks[0].OnError != "deny" {
			t.Fatalf("hooks = %+v", p.Hooks)
		}
		if len(p.Pages) != 1 || p.Pages[0].ID != "main" || p.Pages[0].Replaces != "channel:discord" {
			t.Fatalf("pages = %+v", p.Pages)
		}
		if len(p.Panels) != 1 || p.Panels[0].Slot != "channel.aside" || !reflect.DeepEqual(p.Panels[0].ChannelTypes, []string{"discord"}) {
			t.Fatalf("panels = %+v", p.Panels)
		}
		if len(p.Actions) != 1 || p.Actions[0].Placement != "channel.header" || p.Actions[0].Open != "copilot" {
			t.Fatalf("actions = %+v", p.Actions)
		}
		if len(p.Tools) != 1 || p.Tools[0].Name != "ping" {
			t.Fatalf("tools = %+v", p.Tools)
		}
		if p.Source == nil || p.Source.Spec != pkgDir || p.Source.Revision == "" {
			t.Fatalf("source = %+v", p.Source)
		}

		bundleBody, _ := json.Marshal(map[string]any{"bundle": bundle})
		rawBundlePreview := doReq("POST", "/api/v1/plugins/validate", string(bundleBody), true, 200)
		var bundleResp struct {
			Data PluginPreviewResp `json:"data"`
		}
		if err := json.Unmarshal(rawBundlePreview, &bundleResp); err != nil {
			t.Fatal(err)
		}
		if bundleResp.Data.Name != "local-preview-demo" || !slices.Contains(bundleResp.Data.Permissions, model.PluginPermExec) || bundleResp.Data.Source != nil {
			t.Fatalf("bundle preview = %+v", bundleResp.Data)
		}

		listRaw := doReq("GET", "/api/v1/plugins?management=true", "", true, 200)
		var listResp struct {
			Data PluginListResp `json:"data"`
		}
		if err := json.Unmarshal(listRaw, &listResp); err != nil {
			t.Fatal(err)
		}
		if len(listResp.Data.Items) != 0 {
			t.Fatalf("validate mutated DB: installed items = %+v", listResp.Data.Items)
		}
		entries, err := os.ReadDir(pluginRoot)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Fatalf("validate mutated plugin dir: entries = %v", entries)
		}
	})
}
