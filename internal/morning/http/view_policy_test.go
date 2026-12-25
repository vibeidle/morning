package http

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	aiservice "github.com/vibeidle/morning/internal/morning/service/ai"
	channelservice "github.com/vibeidle/morning/internal/morning/service/channel"
	entityservice "github.com/vibeidle/morning/internal/morning/service/entity"
	outboxservice "github.com/vibeidle/morning/internal/morning/service/outbox"
	pluginservice "github.com/vibeidle/morning/internal/morning/service/plugin"
	viewservice "github.com/vibeidle/morning/internal/morning/service/view"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	management "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/xlog"
)

type stubViewFiles struct{ FileService }
type stubViewAPIKeys struct{ APIKeyService }
type stubViewJWT struct{ JWTService }

func newViewPolicyTestEnv(t *testing.T, store *db.Store, h *database.Handle) (
	svc *Service,
	accounts *catalogAccounts,
	plugins *pluginservice.Service,
	ws *workspace.Service,
	channels *channelservice.Service,
	managerCtx context.Context,
) {
	t.Helper()
	accounts = &catalogAccounts{}
	accounts.principal.Store(&auth.Principal{
		Subject:  "policy-admin",
		Kind:     auth.APIKey,
		APIKeyID: "policy-admin",
		Admin:    true,
	})
	var err error
	channels, err = channelservice.New(4, channelservice.ToolConfig{Timeout: time.Second, TimeoutMax: 3 * time.Second}, store, fileRegistrationAllowed{}, nil)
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
	ws = workspace.New(store, catalog)
	plugins = pluginservice.New(store, catalog, declaredRuntime{}, ws, t.TempDir())
	plugins.SetAutoApprove(true)
	catalog.SetInstalledFunctions(plugins)
	if err := registry.Register(append(plugins.Entries(), management.WorkspaceEntries(accounts, ws)...)...); err != nil {
		t.Fatal(err)
	}
	entities := entityservice.New(store)
	views := viewservice.New(store, channels, "")
	views.SetPluginVisibility(plugins.EffectiveVisibility)

	authentication, err := auth.New(baseconf.AuthConfig{CookieName: "view-policy-fixture"}, "", auth.Verifiers{
		Bearer: func(ctx context.Context, token string) (*auth.Principal, error) {
			if p := accounts.principal.Load(); p != nil {
				return p, nil
			}
			return accounts.Get(ctx, token)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	logs, err := xlog.Open(xlog.LogConfig{Level: "disabled"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = logs.Close() })
	svc, err = New(Deps{
		Config: baseconf.HTTPConfig{
			Addr: "127.0.0.1:0", ReadHeaderTimeoutSeconds: 5, ReadTimeoutSeconds: 30,
			WriteTimeoutSeconds: 30, IdleTimeoutSeconds: 60, ShutdownTimeoutSeconds: 5,
			MaxHeaderBytes: 1048576,
		},
		Logs:        logs,
		Auth:        authentication,
		CallTimeout: 5 * time.Second,
		Channels:    channels,
		Files:       stubViewFiles{},
		Workspace:   ws,
		Catalog:     catalog,
		Plugins:     plugins,
		PluginViews: plugins,
		Views:       views,
		Entities:    entities,
	})
	if err != nil {
		t.Fatal(err)
	}
	managerCtx = management.WithAccess(t.Context(), management.Access{Subject: "policy-admin", Management: true})
	return svc, accounts, plugins, ws, channels, managerCtx
}

func materializeRoutePath(pattern string) string {
	replacer := strings.NewReplacer(
		":channelID", "ch_01960000000070008000000000000001",
		":sessionID", "sess-1",
		":messageID", "msg-1",
		":subID", "sub-1",
		":contactID", "contact-1",
		":groupID", "group-1",
		":name", "local-ui",
		":entryID", "main",
		":sha", strings.Repeat("a", 64),
		":id", "nd_01960000000070008000000000000001",
		":fid", "fld_01960000000070008000000000000001",
		":vid", "vw_01960000000070008000000000000001",
		":apiKeyID", "key_01960000000070008000000000000001",
		":key", "theme",
		":ref", "remote-1",
		":agent", "claude",
		":callID", "call-1",
		":jobID", "01960000-0000-7000-8000-000000000001",
		":sequence", "1",
		":requestID", "01960000-0000-7000-8000-000000000001",
		":relationID", "rel_01960000000070008000000000000001",
		":runID", "run_01960000000070008000000000000001",
		":stepID", "stp_01960000000070008000000000000001",
		":taskID", "tsk_01960000000070008000000000000001",
		":botID", "bot_01960000000070008000000000000001",
		":webhookID", "whk_01960000000070008000000000000001",
		":personID", "per_01960000000070008000000000000001",
		":outboxID", "obx_01960000000070008000000000000001",
		":actionID", "act_01960000000070008000000000000001",
		":providerID", "prv_01960000000070008000000000000001",
		":skillID", "skl_01960000000070008000000000000001",
		":toolID", "tl_01960000000070008000000000000001",
		":storageID", "stg_01960000000070008000000000000001",
		":candidateID", "1",
		":attentionID", "att_01960000000070008000000000000001",
		":approvalID", "apr_01960000000070008000000000000001",
		":turnID", "trn_01960000000070008000000000000001",
		":contentID", "cnt_01960000000070008000000000000001",
		":entryID", "ent_01960000000070008000000000000001",
		":accountID", "acc-1",
	)
	out := replacer.Replace(pattern)
	parts := strings.Split(out, "/")
	for i, part := range parts {
		if strings.HasPrefix(part, ":") {
			parts[i] = "param1"
		}
	}
	return strings.Join(parts, "/")
}

// TestViewPolicyBidirectionalContract reflects over the real Gin engine.Routes() to verify:
// 1. Every rule in viewPolicyRules maps to a real registered route and has ScopeChecker != nil.
// 2. No duplicate rules exist.
// 3. Every existing bridge-required route is present in viewPolicyRules.
// 4. Every non-allowlisted /api/v1/* control-plane route returns 403 when X-Morning-View is set.
func TestViewPolicyBidirectionalContract(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		svc, _, plugins, _, _, managerCtx := newViewPolicyTestEnv(t, store, h)

		uiBundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "local-ui",
				Version:     "1.0.0",
				Description: "UI view policy fixture",
				UI:          &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "UI"}}},
			},
			Files: map[string][]byte{"index.html": []byte("<h1>UI</h1>")},
		}
		if _, err := plugins.Install(managerCtx, uiBundle, ""); err != nil {
			t.Fatal(err)
		}

		registered := map[viewPolicyKey]bool{}
		for _, r := range svc.engine.Routes() {
			registered[viewPolicyKey{Method: r.Method, Path: r.Path}] = true
		}

		seen := map[viewPolicyKey]bool{}
		for _, rule := range viewPolicyRules {
			key := viewPolicyKey{Method: rule.Method, Path: rule.Path}
			if rule.ScopeChecker == nil {
				t.Fatalf("policy rule %s %s has nil ScopeChecker", rule.Method, rule.Path)
			}
			if seen[key] {
				t.Fatalf("duplicate policy rule %s %s", rule.Method, rule.Path)
			}
			seen[key] = true
			if !registered[key] {
				t.Fatalf("dangling policy rule %s %s does not exist in Gin engine.Routes()", rule.Method, rule.Path)
			}
		}

		requiredBridgeRoutes := []viewPolicyKey{
			{http.MethodGet, "/api/v1/channels"},
			{http.MethodGet, "/api/v1/channels/:channelID"},
			{http.MethodGet, "/api/v1/channels/:channelID/sessions"},
			{http.MethodGet, "/api/v1/channels/:channelID/sessions/:sessionID"},
			{http.MethodGet, "/api/v1/channels/:channelID/sessions/:sessionID/messages"},
			{http.MethodGet, "/api/v1/channels/:channelID/sessions/:sessionID/messages/estimate"},
			{http.MethodGet, "/api/v1/channels/:channelID/sessions/:sessionID/messages/:messageID"},
			{http.MethodGet, "/api/v1/channels/:channelID/sessions/:sessionID/messages/:messageID/submessages"},
			{http.MethodGet, "/api/v1/channels/:channelID/sessions/:sessionID/subsessions/:subID"},
			{http.MethodGet, "/api/v1/channels/:channelID/messages"},
			{http.MethodGet, "/api/v1/channels/:channelID/messages/search"},
			{http.MethodGet, "/api/v1/channels/:channelID/contacts"},
			{http.MethodGet, "/api/v1/channels/:channelID/contacts/:contactID"},
			{http.MethodGet, "/api/v1/channels/:channelID/groups"},
			{http.MethodGet, "/api/v1/channels/:channelID/groups/:groupID"},
			{http.MethodGet, "/api/v1/channels/:channelID/groups/:groupID/members"},
			{http.MethodGet, "/api/v1/channels/:channelID/tools"},
			{http.MethodGet, "/api/v1/channels/:channelID/tools/:name"},
			{http.MethodGet, "/api/v1/channels/:channelID/tasks"},
			{http.MethodPost, "/api/v1/channels/:channelID/messages"},
			{http.MethodPost, "/api/v1/channels/:channelID/sync"},
			{http.MethodPost, "/api/v1/channels/:channelID/sessions/:sessionID/cancel"},
			{http.MethodPost, "/api/v1/outbox"},
			{http.MethodGet, "/api/v1/views/channel/:channelID/file"},
			{http.MethodPost, "/api/v1/views/channel/:channelID/call"},
			{http.MethodPost, "/api/v1/views/plugin/:name/call"},
			{http.MethodGet, "/api/v1/views/plugin/:name/config"},
			{http.MethodGet, "/api/v1/views/kv"},
			{http.MethodPut, "/api/v1/views/kv"},
			{http.MethodDelete, "/api/v1/views/kv"},
			{http.MethodPost, "/api/v1/fileaction/upload"},
			{http.MethodGet, "/api/v1/workspace/tables/:id"},
			{http.MethodPost, "/api/v1/workspace/tables/:id/rows/query"},
			{http.MethodPost, "/api/v1/workspace/tables/:id/rows/window"},
			{http.MethodPost, "/api/v1/workspace/tables/:id/rows"},
			{http.MethodPatch, "/api/v1/workspace/tables/:id/rows"},
			{http.MethodPost, "/api/v1/workspace/tables/:id/rows/delete"},
			{http.MethodGet, "/api/v1/workspace/files"},
			{http.MethodPost, "/api/v1/workspace/search"},
			{http.MethodGet, "/api/v1/directory"},
			{http.MethodGet, "/api/v1/directory/summary"},
			{http.MethodGet, "/api/v1/identities/detail"},
			{http.MethodPost, "/api/v1/messages/search"},
		}
		for _, want := range requiredBridgeRoutes {
			if _, ok := viewPolicyIndex[want]; !ok {
				t.Fatalf("required bridge route %s %s missing from viewPolicyRules", want.Method, want.Path)
			}
		}

		mustDeny := []viewPolicyKey{
			{http.MethodGet, "/api/v1/apikeys"},
			{http.MethodPost, "/api/v1/apikeys"},
			{http.MethodGet, "/api/v1/plugins"},
			{http.MethodGet, "/api/v1/plugins/unregistered"},
			{http.MethodDelete, "/api/v1/plugins/unregistered/:name"},
			{http.MethodPost, "/api/v1/plugins/install"},
			{http.MethodPut, "/api/v1/plugins/:name/config"},
			{http.MethodPost, "/api/v1/call"},
			{http.MethodGet, "/api/v1/system-settings"},
			{http.MethodGet, "/api/v1/lan-sharing"},
			{http.MethodGet, "/api/v1/remotes"},
			{http.MethodPut, "/api/v1/workspace/files"},
			{http.MethodDelete, "/api/v1/workspace/files/subtree"},
			{http.MethodDelete, "/api/v1/channels/:channelID/messagebackup"},
			{http.MethodPost, "/api/v1/channels/:channelID/call"},
			{http.MethodPut, "/api/v1/channels/:channelID"},
			{http.MethodDelete, "/api/v1/channels/:channelID"},
		}
		for _, denied := range mustDeny {
			if _, ok := viewPolicyIndex[denied]; ok {
				t.Fatalf("control-plane route %s %s must NOT be in viewPolicyRules", denied.Method, denied.Path)
			}
		}

		checkedDenied := 0
		for _, r := range svc.engine.Routes() {
			if !strings.HasPrefix(r.Path, "/api/v1/") {
				continue
			}
			key := viewPolicyKey{Method: r.Method, Path: r.Path}
			if _, ok := viewPolicyIndex[key]; ok {
				continue
			}
			req := httptest.NewRequest(r.Method, materializeRoutePath(r.Path), bytes.NewReader([]byte(`{}`)))
			req.Header.Set("Authorization", "Bearer synthetic")
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Morning-View", "plugin:local-ui")
			w := httptest.NewRecorder()
			svc.engine.ServeHTTP(w, req)
			if w.Code != http.StatusForbidden {
				t.Errorf("non-allowlisted route %s %s returned %d, want 403 (body=%s)", r.Method, r.Path, w.Code, w.Body.String())
			}
			checkedDenied++
		}
		if checkedDenied == 0 {
			t.Fatal("expected to verify denied control-plane routes, got 0")
		}
	})
}

func TestViewPolicyLayer2WorkspaceJoinsExpandSearchAndSlotWrite(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		svc, _, plugins, ws, _, managerCtx := newViewPolicyTestEnv(t, store, h)
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{
			Subject:  "policy-admin",
			Kind:     auth.APIKey,
			APIKeyID: "policy-admin",
			Admin:    true,
		})

		createTable := func(path string, def string) base.WorkspaceNodeID {
			t.Helper()
			res, err := ws.CreateTable(adminCtx, jsontext.Value(`{"path":`+jsonQuote(path)+`,"fields":`+def+`}`), "")
			if err != nil || len(res.Items) == 0 || res.Items[0].NodeID == "" {
				t.Fatalf("CreateTable(%s): %+v %v", path, res, err)
			}
			return res.Items[0].NodeID
		}
		secretTableID := createTable("/Secret", `[{"name":"Title","kind":"text","primary":true}]`)
		slotTableID := createTable("/SlotData", `[{"name":"Title","kind":"text","primary":true}]`)
		if _, err := ws.WriteFile(adminCtx, model.WorkspaceFileWrite{Path: "/Notes.md", Content: "private note", IfNoneMatch: "*"}); err != nil {
			t.Fatal(err)
		}

		tpl := `{"name":"Items","fields":[{"name":"Title","kind":"text","primary":true},{"name":"SecretRef","kind":"relation","config":{"table":` + jsonQuote(string(secretTableID)) + `}}]}`
		bundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "local-tasks",
				Version:     "1.0.0",
				Description: "Tasks table scope fixture",
				Templates:   []string{"items.data"},
				UI:          &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "Tasks"}}},
			},
			Files: map[string][]byte{
				"index.html": []byte("<h1>Tasks</h1>"),
				"items.data": []byte(tpl),
			},
		}
		if _, err := plugins.Install(managerCtx, bundle, ""); err != nil {
			t.Fatal(err)
		}
		pkgInfo, err := plugins.ResolveViewPackage(adminCtx, "local-tasks")
		if err != nil || len(pkgInfo.TemplateTableIDs) != 1 {
			t.Fatalf("ResolveViewPackage: %+v %v", pkgInfo, err)
		}
		var ownTableID base.WorkspaceNodeID
		for id := range pkgInfo.TemplateTableIDs {
			ownTableID = id
		}

		doReq := func(method, path, body, viewScope string) *httptest.ResponseRecorder {
			t.Helper()
			req := httptest.NewRequest(method, path, strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer synthetic")
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Morning-View", "plugin:local-tasks")
			if viewScope != "" {
				req.Header.Set("X-Morning-View-Scope", viewScope)
			}
			w := httptest.NewRecorder()
			svc.engine.ServeHTTP(w, req)
			return w
		}

		assertBindingRequired := func(t *testing.T, label string, w *httptest.ResponseRecorder, wantTable base.WorkspaceNodeID) {
			t.Helper()
			if w.Code != http.StatusForbidden {
				t.Fatalf("%s: status = %d, want 403 (body=%s)", label, w.Code, w.Body.String())
			}
			var env struct {
				Code string `json:"code"`
				Data struct {
					Code    string `json:"code"`
					TableID string `json:"tableID"`
				} `json:"data"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
				t.Fatalf("%s: decode body: %v (%s)", label, err, w.Body.String())
			}
			if env.Code != "workspace.binding_required" || env.Data.Code != "binding_required" || env.Data.TableID != string(wantTable) {
				t.Fatalf("%s: got code=%q data=%+v, want binding_required tableID=%s", label, env.Code, env.Data, wantTable)
			}
		}

		if w := doReq(http.MethodGet, "/api/v1/workspace/tables/"+string(ownTableID), "", ""); w.Code != http.StatusOK {
			t.Fatalf("own table schema = %d %s", w.Code, w.Body.String())
		}
		assertBindingRequired(t, "unbound table schema", doReq(http.MethodGet, "/api/v1/workspace/tables/"+string(secretTableID), "", ""), secretTableID)
		if w := doReq(http.MethodGet, "/api/v1/workspace/tables/"+string(slotTableID), "", "table="+string(slotTableID)+";write=0"); w.Code != http.StatusOK {
			t.Fatalf("slot table schema = %d %s", w.Code, w.Body.String())
		}

		joinBody := `{"joins":[{"alias":"sec","viaField":"SecretRef"}]}`
		assertBindingRequired(t, "rows/query join unbound", doReq(http.MethodPost, "/api/v1/workspace/tables/"+string(ownTableID)+"/rows/query", joinBody, ""), secretTableID)
		assertBindingRequired(t, "rows/window join unbound", doReq(http.MethodPost, "/api/v1/workspace/tables/"+string(ownTableID)+"/rows/window", joinBody, ""), secretTableID)
		expandBody := `{"fields":["Title","SecretRef"],"expand":["SecretRef"]}`
		assertBindingRequired(t, "rows/query expand unbound", doReq(http.MethodPost, "/api/v1/workspace/tables/"+string(ownTableID)+"/rows/query", expandBody, ""), secretTableID)

		if w := doReq(http.MethodPost, "/api/v1/workspace/search", `{"query":"hello"}`, ""); w.Code != http.StatusForbidden {
			t.Fatalf("unscoped workspace search = %d, want 403 (body=%s)", w.Code, w.Body.String())
		}
		assertBindingRequired(t, "search unbound table", doReq(http.MethodPost, "/api/v1/workspace/search", `{"query":"hello","table":{"ref":{"nodeID":`+jsonQuote(string(secretTableID))+`}}}`, ""), secretTableID)
		if w := doReq(http.MethodPost, "/api/v1/workspace/search", `{"query":"hello","table":{"ref":{"nodeID":`+jsonQuote(string(ownTableID))+`}}}`, ""); w.Code != http.StatusOK {
			t.Fatalf("search own table = %d, want 200 (body=%s)", w.Code, w.Body.String())
		}

		if w := doReq(http.MethodGet, "/api/v1/workspace/files?path=/Notes.md", "", ""); w.Code != http.StatusForbidden {
			t.Fatalf("read arbitrary doc via workspace/files = %d, want 403 (body=%s)", w.Code, w.Body.String())
		}
		assertBindingRequired(t, "read unbound table via workspace/files", doReq(http.MethodGet, "/api/v1/workspace/files?nodeID="+string(secretTableID), "", ""), secretTableID)
		if w := doReq(http.MethodGet, "/api/v1/workspace/files?nodeID="+string(ownTableID), "", ""); w.Code != http.StatusOK {
			t.Fatalf("read own table via workspace/files = %d, want 200 (body=%s)", w.Code, w.Body.String())
		}

		roScope := "table=" + string(slotTableID) + ";write=0"
		insertBody := `{"rows":[{"values":{"Title":"Row 1"}}]}`
		if w := doReq(http.MethodPost, "/api/v1/workspace/tables/"+string(ownTableID)+"/rows", insertBody, roScope); w.Code != http.StatusForbidden {
			t.Fatalf("insert own table with write=0 = %d, want 403 (body=%s)", w.Code, w.Body.String())
		}
		if w := doReq(http.MethodPatch, "/api/v1/workspace/tables/"+string(ownTableID)+"/rows", `{"updates":[]}`, roScope); w.Code != http.StatusForbidden {
			t.Fatalf("patch own table with write=0 = %d, want 403 (body=%s)", w.Code, w.Body.String())
		}
		if w := doReq(http.MethodPost, "/api/v1/workspace/tables/"+string(ownTableID)+"/rows/delete", `{"rowIDs":[]}`, roScope); w.Code != http.StatusForbidden {
			t.Fatalf("delete own table with write=0 = %d, want 403 (body=%s)", w.Code, w.Body.String())
		}
		if w := doReq(http.MethodPost, "/api/v1/workspace/tables/"+string(ownTableID)+"/rows", insertBody, ""); w.Code != http.StatusOK {
			t.Fatalf("insert own table without write=0 = %d, want 200 (body=%s)", w.Code, w.Body.String())
		}
		if w := doReq(http.MethodPost, "/api/v1/fileaction/upload", "", roScope); w.Code != http.StatusForbidden {
			t.Fatalf("upload with write=0 = %d, want 403 (body=%s)", w.Code, w.Body.String())
		}
	})
}

func TestViewPolicyVisibilityConfigCatalogAndKV(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		svc, accounts, plugins, _, _, managerCtx := newViewPolicyTestEnv(t, store, h)

		ch1, err := store.EnsureChannel(t.Context(), "mock", "ch-one")
		if err != nil {
			t.Fatal(err)
		}
		ch2, err := store.EnsureChannel(t.Context(), "mock", "ch-two")
		if err != nil {
			t.Fatal(err)
		}

		adminPluginBundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "admin-tool",
				Version:     "1.0.0",
				Description: "Admin-only sample plugin",
				Visibility:  model.PluginVisibilityAdmin,
				UI: &model.PluginUI{
					Pages: []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "Admin Tool"}},
					Server: &model.PluginUIServer{
						Entry: "server.js",
						Handlers: map[string]model.PluginUIServerHandler{
							"ping": {ReadOnly: true, ViewerCallable: true},
						},
					},
				},
			},
			Files: map[string][]byte{
				"server.js":  []byte(`export function ping() { return {ok:true}; }`),
				"index.html": []byte("<h1>Admin Tool</h1>"),
			},
		}
		if _, err := plugins.Install(managerCtx, adminPluginBundle, ""); err != nil {
			t.Fatal(err)
		}

		uiBundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "team-board",
				Version:     "1.0.0",
				Description: "Team board plugin",
				Visibility:  model.PluginVisibilityWorkspace,
				UI:          &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "Team Board"}}},
				ConfigSchema: jsontext.Value(`{
					"type": "object",
					"properties": {
						"weeklyGoal": {"type": "number", "x-morning-public": true},
						"internalNote": {"type": "string"},
						"webhookSecret": {"type": "string", "writeOnly": true, "x-morning-public": true}
					}
				}`),
				Config: jsontext.Value(`{"weeklyGoal":25,"internalNote":"admin-only","webhookSecret":"sk-super-secret"}`),
			},
			Files: map[string][]byte{"index.html": []byte("<h1>Team Board</h1>")},
		}
		if _, err := plugins.Install(managerCtx, uiBundle, ""); err != nil {
			t.Fatal(err)
		}

		adminPrincipal := &auth.Principal{Subject: "policy-admin", Kind: auth.APIKey, APIKeyID: "policy-admin", Admin: true}
		reader1Principal := &auth.Principal{
			Subject:       "key_reader1",
			Kind:          auth.APIKey,
			APIKeyID:      "key_reader1",
			Admin:         false,
			WorkspaceRead: true,
		}
		ch1ReaderPrincipal := &auth.Principal{
			Subject:            "key_ch1",
			Kind:               auth.APIKey,
			APIKeyID:           "key_ch1",
			Admin:              false,
			ChannelPermissions: []base.ChannelPermission{{ChannelID: string(ch1.ID), ReadOnly: false}},
		}

		doAs := func(p *auth.Principal, method, path, body, viewHeader string) *httptest.ResponseRecorder {
			t.Helper()
			accounts.principal.Store(p)
			req := httptest.NewRequest(method, path, strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer synthetic")
			req.Header.Set("Content-Type", "application/json")
			if viewHeader != "" {
				req.Header.Set("X-Morning-View", viewHeader)
			}
			w := httptest.NewRecorder()
			svc.engine.ServeHTTP(w, req)
			return w
		}

		w := doAs(reader1Principal, http.MethodGet, "/api/v1/views/plugins", "", "")
		if w.Code != http.StatusOK {
			t.Fatalf("non-admin /views/plugins = %d %s", w.Code, w.Body.String())
		}
		var catalogResp struct {
			Data PluginViewCatalogResp `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &catalogResp); err != nil {
			t.Fatal(err)
		}
		if len(catalogResp.Data.Items) != 1 || catalogResp.Data.Items[0].Name != "team-board" {
			t.Fatalf("non-admin catalog = %+v, want only team-board", catalogResp.Data.Items)
		}
		boardDigest := catalogResp.Data.Items[0].UI.Digest

		wAdminCat := doAs(adminPrincipal, http.MethodGet, "/api/v1/views/plugins", "", "")
		var adminCat struct {
			Data PluginViewCatalogResp `json:"data"`
		}
		if err := json.Unmarshal(wAdminCat.Body.Bytes(), &adminCat); err != nil {
			t.Fatal(err)
		}
		var adminPluginDigest string
		for _, it := range adminCat.Data.Items {
			if it.Name == "admin-tool" {
				adminPluginDigest = it.UI.Digest
			}
		}
		if adminPluginDigest == "" {
			t.Fatalf("admin catalog missing admin-tool: %+v", adminCat.Data.Items)
		}

		if w := doAs(reader1Principal, http.MethodGet, "/api/v1/views/plugin/admin-tool/main/"+adminPluginDigest, "", ""); w.Code != http.StatusForbidden {
			t.Fatalf("non-admin admin-tool document = %d, want 403", w.Code)
		}
		if w := doAs(reader1Principal, http.MethodPost, "/api/v1/views/plugin/admin-tool/call", `{"name":"ping","args":{}}`, ""); w.Code != http.StatusForbidden {
			t.Fatalf("non-admin admin-tool call = %d, want 403", w.Code)
		}
		if w := doAs(reader1Principal, http.MethodGet, "/api/v1/views/plugin/admin-tool/config", "", ""); w.Code != http.StatusForbidden {
			t.Fatalf("non-admin admin-tool config = %d, want 403", w.Code)
		}

		if w := doAs(reader1Principal, http.MethodGet, "/api/v1/views/plugin/team-board/main/"+boardDigest, "", ""); w.Code != http.StatusOK {
			t.Fatalf("non-admin team-board document = %d %s", w.Code, w.Body.String())
		}
		wCfg := doAs(reader1Principal, http.MethodGet, "/api/v1/views/plugin/team-board/config", "", "plugin:team-board")
		if wCfg.Code != http.StatusOK {
			t.Fatalf("non-admin team-board config = %d %s", wCfg.Code, wCfg.Body.String())
		}
		body := wCfg.Body.String()
		if !strings.Contains(body, `"weeklyGoal":25`) || strings.Contains(body, "internalNote") || strings.Contains(body, "webhookSecret") || strings.Contains(body, "sk-super-secret") {
			t.Fatalf("non-admin config leaked non-public or writeOnly keys: %s", body)
		}
		wAdminCfg := doAs(adminPrincipal, http.MethodGet, "/api/v1/views/plugin/team-board/config", "", "plugin:team-board")
		if wAdminCfg.Code != http.StatusOK {
			t.Fatalf("admin team-board config = %d %s", wAdminCfg.Code, wAdminCfg.Body.String())
		}
		adminBody := wAdminCfg.Body.String()
		if !strings.Contains(adminBody, "internalNote") || strings.Contains(adminBody, "webhookSecret") || strings.Contains(adminBody, "sk-super-secret") {
			t.Fatalf("admin view config must include internalNote and omit writeOnly webhookSecret: %s", adminBody)
		}

		if w := doAs(reader1Principal, http.MethodGet, "/api/v1/channels/"+string(ch1.ID), "", "plugin:team-board"); w.Code != http.StatusForbidden {
			t.Fatalf("non-admin plugin reading channel = %d, want 403", w.Code)
		}
		if w := doAs(reader1Principal, http.MethodPost, "/api/v1/messages/search", `{"keyword":"hi"}`, "plugin:team-board"); w.Code != http.StatusForbidden {
			t.Fatalf("non-admin plugin messages/search = %d, want 403", w.Code)
		}
		if w := doAs(reader1Principal, http.MethodGet, "/api/v1/directory?channelID="+string(ch1.ID), "", "plugin:team-board"); w.Code != http.StatusForbidden {
			t.Fatalf("non-admin plugin directory?channelID = %d, want 403", w.Code)
		}

		if w := doAs(ch1ReaderPrincipal, http.MethodGet, "/api/v1/channels/"+string(ch2.ID), "", "channel:"+string(ch1.ID)); w.Code != http.StatusForbidden {
			t.Fatalf("channel view reading other channel = %d, want 403", w.Code)
		}
		if w := doAs(ch1ReaderPrincipal, http.MethodGet, "/api/v1/identities/detail?uri=morning://channels/"+string(ch2.ID)+"/contacts/u1", "", "channel:"+string(ch1.ID)); w.Code != http.StatusForbidden {
			t.Fatalf("channel view reading other channel identity = %d, want 403", w.Code)
		}

		if w := doAs(adminPrincipal, http.MethodPut, "/api/v1/views/kv", `{"scope":"plugin:team-board:shared","key":"k","value":"shared-v","expectedRevision":0}`, "plugin:team-board"); w.Code != http.StatusOK {
			t.Fatalf("admin put :shared = %d %s", w.Code, w.Body.String())
		}
		if w := doAs(reader1Principal, http.MethodGet, "/api/v1/views/kv?scope=plugin:team-board:shared&key=k", "", "plugin:team-board"); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "shared-v") {
			t.Fatalf("non-admin get :shared = %d %s", w.Code, w.Body.String())
		}
		if w := doAs(reader1Principal, http.MethodPut, "/api/v1/views/kv", `{"scope":"plugin:team-board:shared","key":"k","value":"tamper","expectedRevision":1}`, "plugin:team-board"); w.Code != http.StatusForbidden {
			t.Fatalf("non-admin put :shared = %d, want 403", w.Code)
		}
		if w := doAs(reader1Principal, http.MethodPut, "/api/v1/views/kv", `{"scope":"plugin:team-board:u:key_reader1","key":"pref","value":"dark","expectedRevision":0}`, "plugin:team-board"); w.Code != http.StatusOK {
			t.Fatalf("non-admin put own :u: = %d %s", w.Code, w.Body.String())
		}
		if w := doAs(reader1Principal, http.MethodPut, "/api/v1/views/kv", `{"scope":"plugin:team-board:u:admin","key":"pref","value":"hack","expectedRevision":0}`, "plugin:team-board"); w.Code != http.StatusForbidden {
			t.Fatalf("non-admin put :u:admin = %d, want 403", w.Code)
		}
		if w := doAs(adminPrincipal, http.MethodPut, "/api/v1/views/kv", `{"scope":"plugin:team-board:u:admin","key":"pref","value":"light","expectedRevision":0}`, "plugin:team-board"); w.Code != http.StatusOK {
			t.Fatalf("admin put :u:admin = %d %s", w.Code, w.Body.String())
		}
		if w := doAs(adminPrincipal, http.MethodGet, "/api/v1/views/kv?scope=plugin:team-board:u:key_reader1&key=pref", "", "plugin:team-board"); w.Code != http.StatusForbidden {
			t.Fatalf("admin reading other key :u: = %d, want 403", w.Code)
		}

		setupBundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "needs-setup-board",
				Version:     "1.0.0",
				Description: "Needs setup plugin",
				Visibility:  model.PluginVisibilityWorkspace,
				UI:          &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "Needs Setup"}}},
				ConfigSchema: jsontext.Value(`{
					"type": "object",
					"required": ["apiKey", "workspaceURL"],
					"properties": {
						"apiKey": {"type": "string", "writeOnly": true},
						"workspaceURL": {"type": "string", "x-morning-public": true}
					}
				}`),
			},
			Files: map[string][]byte{"index.html": []byte("<h1>Setup</h1>")},
		}
		if _, err := plugins.Install(managerCtx, setupBundle, ""); err != nil {
			t.Fatal(err)
		}
		wMissing := doAs(reader1Principal, http.MethodGet, "/api/v1/views/plugin/needs-setup-board/config", "", "")
		if wMissing.Code != http.StatusOK {
			t.Fatalf("unconfigured view config = %d %s", wMissing.Code, wMissing.Body.String())
		}
		var missingCfg struct {
			Data PluginViewConfigResp `json:"data"`
		}
		if err := json.Unmarshal(wMissing.Body.Bytes(), &missingCfg); err != nil {
			t.Fatal(err)
		}
		if !missingCfg.Data.NeedsConfig {
			t.Fatalf("expected needsConfig=true before admin configures required keys, got %+v", missingCfg.Data)
		}
		if wSave := doAs(adminPrincipal, http.MethodPut, "/api/v1/plugins/needs-setup-board/config", `{"config":{"apiKey":"sk-required-secret","workspaceURL":"https://ws.example"}}`, ""); wSave.Code != http.StatusOK {
			t.Fatalf("admin PUT plugin config = %d %s", wSave.Code, wSave.Body.String())
		}
		wConfigured := doAs(reader1Principal, http.MethodGet, "/api/v1/views/plugin/needs-setup-board/config", "", "")
		if wConfigured.Code != http.StatusOK {
			t.Fatalf("configured view config = %d %s", wConfigured.Code, wConfigured.Body.String())
		}
		if strings.Contains(wConfigured.Body.String(), "sk-required-secret") {
			t.Fatalf("configured view config leaked writeOnly apiKey: %s", wConfigured.Body.String())
		}
		var configuredCfg struct {
			Data PluginViewConfigResp `json:"data"`
		}
		if err := json.Unmarshal(wConfigured.Body.Bytes(), &configuredCfg); err != nil {
			t.Fatal(err)
		}
		if configuredCfg.Data.NeedsConfig {
			t.Fatalf("expected needsConfig=false after admin configures required writeOnly + public keys, got %+v", configuredCfg.Data)
		}
	})
}

func jsonQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestViewPolicyOutboxDraftCreation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		ch, err := store.EnsureChannel(ctx, "discord", "dc-outbox-view")
		if err != nil {
			t.Fatal(err)
		}
		otherCh, err := store.EnsureChannel(ctx, "discord", "dc-outbox-other")
		if err != nil {
			t.Fatal(err)
		}

		accounts := &catalogAccounts{}
		adminPrincipal := &auth.Principal{
			Subject:  "policy-admin",
			Kind:     auth.APIKey,
			APIKeyID: "policy-admin",
			Admin:    true,
		}
		accounts.principal.Store(adminPrincipal)

		channels, err := channelservice.New(4, channelservice.ToolConfig{Timeout: time.Second, TimeoutMax: 3 * time.Second}, store, fileRegistrationAllowed{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = channels.Close() })
		registry, err := agenttool.NewRegistry(nil)
		if err != nil {
			t.Fatal(err)
		}
		catalog := management.NewCatalog(accounts, aiservice.New(store, nil, registry, nil), registry, channels)
		ws := workspace.New(store, catalog)
		plugins := pluginservice.New(store, catalog, declaredRuntime{}, ws, t.TempDir())
		plugins.SetAutoApprove(true)
		catalog.SetInstalledFunctions(plugins)
		outboxSvc := outboxservice.New(store, onlineTestChannelCaller{online: map[base.ChannelID]bool{ch.ID: true, otherCh.ID: true}}, 5*time.Second, nil)

		authentication, err := auth.New(baseconf.AuthConfig{CookieName: "view-policy-outbox"}, "", auth.Verifiers{
			Bearer: func(ctx context.Context, token string) (*auth.Principal, error) {
				return accounts.principal.Load(), nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		logs, err := xlog.Open(xlog.LogConfig{Level: "disabled"})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = logs.Close() })

		svc, err := New(Deps{
			Config: baseconf.HTTPConfig{
				Addr: "127.0.0.1:0", ReadHeaderTimeoutSeconds: 5, ReadTimeoutSeconds: 30,
				WriteTimeoutSeconds: 30, IdleTimeoutSeconds: 60, ShutdownTimeoutSeconds: 5,
				MaxHeaderBytes: 1048576,
			},
			Logs:        logs,
			Auth:        authentication,
			Accounts:    &stubAccountService{},
			Keys:        stubViewAPIKeys{},
			JWT:         stubViewJWT{},
			CallTimeout: 5 * time.Second,
			Channels:    channels,
			Files:       stubViewFiles{},
			Workspace:   ws,
			Catalog:     catalog,
			Plugins:     plugins,
			PluginViews: plugins,
			Outbox:      outboxSvc,
		})
		if err != nil {
			t.Fatal(err)
		}

		managerCtx := management.WithAccess(ctx, management.Access{Subject: "policy-admin", Management: true})
		writerBundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "reply-assist",
				Version:     "1.0.0",
				Description: "Channel aside draft saver",
				Permissions: []string{model.PluginPermChannelsWrite},
				UI:          &model.PluginUI{Panels: []model.PluginUIPanel{{ID: "aside", Slot: "channel.aside", Entry: "index.html", Title: "Reply"}}},
			},
			Files: map[string][]byte{"index.html": []byte("<h1>Reply</h1>")},
		}
		readerBundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "reply-readonly",
				Version:     "1.0.0",
				Description: "Read-only channel panel",
				Permissions: []string{model.PluginPermChannelsRead},
				UI:          &model.PluginUI{Panels: []model.PluginUIPanel{{ID: "aside", Slot: "channel.aside", Entry: "index.html", Title: "Read"}}},
			},
			Files: map[string][]byte{"index.html": []byte("<h1>Read</h1>")},
		}
		if _, err := plugins.Install(managerCtx, writerBundle, ""); err != nil {
			t.Fatal(err)
		}
		if _, err := plugins.Install(managerCtx, readerBundle, ""); err != nil {
			t.Fatal(err)
		}

		postOutbox := func(viewHeader, scopeHeader, body string) *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/outbox", strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer synthetic")
			req.Header.Set("Content-Type", "application/json")
			if viewHeader != "" {
				req.Header.Set("X-Morning-View", viewHeader)
			}
			if scopeHeader != "" {
				req.Header.Set("X-Morning-View-Scope", scopeHeader)
			}
			w := httptest.NewRecorder()
			svc.engine.ServeHTTP(w, req)
			return w
		}

		validDraftBody := `{"requested":"draft","name":"Reply suggestion","targets":[{"channelID":` + jsonQuote(string(ch.ID)) + `,"sessionID":"sess-dc-2"}],"candidates":[{"contents":[{"type":"text","content":"Thanks, I will check this shortly."}]}]}`

		wOK := postOutbox("plugin:reply-assist", "", validDraftBody)
		if wOK.Code != http.StatusAccepted {
			t.Fatalf("plugin draft POST /api/v1/outbox = %d %s, want 202", wOK.Code, wOK.Body.String())
		}
		var created struct {
			Data OutboxTaskResp `json:"data"`
		}
		if err := json.Unmarshal(wOK.Body.Bytes(), &created); err != nil {
			t.Fatal(err)
		}
		if created.Data.Status != model.OutboxStatusDraft || created.Data.Requested != model.OutboxRequestedDraft {
			t.Fatalf("unexpected created draft: %+v", created.Data)
		}

		getReq := httptest.NewRequest(http.MethodGet, "/api/v1/outbox/"+created.Data.ID, nil)
		getReq.Header.Set("Authorization", "Bearer synthetic")
		wGet := httptest.NewRecorder()
		svc.engine.ServeHTTP(wGet, getReq)
		if wGet.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/outbox/%s = %d %s", created.Data.ID, wGet.Code, wGet.Body.String())
		}
		var readback struct {
			Data OutboxTaskResp `json:"data"`
		}
		if err := json.Unmarshal(wGet.Body.Bytes(), &readback); err != nil {
			t.Fatal(err)
		}
		if len(readback.Data.Targets) != 1 || readback.Data.Targets[0].SessionID != "sess-dc-2" {
			t.Fatalf("unexpected outbox targets: %+v", readback.Data.Targets)
		}
		if len(readback.Data.Candidates) != 1 || len(readback.Data.Candidates[0].Contents) != 1 || readback.Data.Candidates[0].Contents[0].Content != "Thanks, I will check this shortly." {
			t.Fatalf("unexpected outbox candidates: %+v", readback.Data.Candidates)
		}

		badDTO := `{"requested":"draft","targets":[{"channelID":` + jsonQuote(string(ch.ID)) + `,"sessionID":"sess-dc-2"}],"contents":[{"type":"text","content":"bad"}]}`
		if wBad := postOutbox("plugin:reply-assist", "", badDTO); wBad.Code != http.StatusBadRequest {
			t.Fatalf("bad DTO = %d, want 400 (body=%s)", wBad.Code, wBad.Body.String())
		}

		sendBody := strings.Replace(validDraftBody, `"requested":"draft"`, `"requested":"send"`, 1)
		if wSend := postOutbox("plugin:reply-assist", "", sendBody); wSend.Code != http.StatusForbidden {
			t.Fatalf("requested=send from view = %d, want 403 (body=%s)", wSend.Code, wSend.Body.String())
		}

		if wRO := postOutbox("plugin:reply-assist", "write=0", validDraftBody); wRO.Code != http.StatusForbidden {
			t.Fatalf("write=0 slot = %d, want 403 (body=%s)", wRO.Code, wRO.Body.String())
		}

		if wNoPerm := postOutbox("plugin:reply-readonly", "", validDraftBody); wNoPerm.Code != http.StatusForbidden {
			t.Fatalf("plugin without channels.write = %d, want 403 (body=%s)", wNoPerm.Code, wNoPerm.Body.String())
		}

		if wCh := postOutbox("channel:"+string(ch.ID), "", validDraftBody); wCh.Code != http.StatusForbidden {
			t.Fatalf("channel view /api/v1/outbox = %d, want 403 (body=%s)", wCh.Code, wCh.Body.String())
		}
	})
}
