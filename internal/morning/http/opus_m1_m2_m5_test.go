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
	"github.com/vibeidle/morning/internal/base/event"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	aiservice "github.com/vibeidle/morning/internal/morning/service/ai"
	channelservice "github.com/vibeidle/morning/internal/morning/service/channel"
	entityservice "github.com/vibeidle/morning/internal/morning/service/entity"
	pluginservice "github.com/vibeidle/morning/internal/morning/service/plugin"
	viewservice "github.com/vibeidle/morning/internal/morning/service/view"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	management "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/xlog"
)

type spyKVEventSink struct {
	events []event.Event
}

func (s *spyKVEventSink) Publish(_ context.Context, ev event.Event) (event.PublishResult, error) {
	s.events = append(s.events, ev)
	return event.Accepted, nil
}

func TestM1ChannelViewCallWriteToolEnforcesViewScopeForAdmin(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		accounts := &catalogAccounts{}
		adminPrincipal := &auth.Principal{
			Subject:  "m1-admin",
			Kind:     auth.APIKey,
			APIKeyID: "m1-admin",
			Admin:    true,
		}
		accounts.principal.Store(adminPrincipal)

		ch, err := store.EnsureChannel(t.Context(), "mock", "m1-ch")
		if err != nil {
			t.Fatal(err)
		}
		baseChannels, err := channelservice.New(4, channelservice.ToolConfig{Timeout: time.Second, TimeoutMax: 3 * time.Second}, store, fileRegistrationAllowed{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := baseChannels.Close(); err != nil {
				t.Error(err)
			}
		})
		fakeCh := &viewChannels{ChannelService: baseChannels, id: ch.ID}

		registry, err := agenttool.NewRegistry(nil)
		if err != nil {
			t.Fatal(err)
		}
		catalog := management.NewCatalog(accounts, aiservice.New(store, nil, registry, nil), registry, nil)
		ws := workspace.New(store, catalog)
		plugins := pluginservice.New(store, catalog, declaredRuntime{}, ws, t.TempDir())
		plugins.SetAutoApprove(true)
		views := viewservice.New(store, fakeCh, "")
		views.SetPluginVisibility(plugins.EffectiveVisibility)

		authentication, err := auth.New(baseconf.AuthConfig{CookieName: "m1-fixture"}, "", auth.Verifiers{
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
			CallTimeout: 5 * time.Second,
			Channels:    fakeCh,
			Files:       stubViewFiles{},
			Workspace:   ws,
			Catalog:     catalog,
			Plugins:     plugins,
			PluginViews: plugins,
			Views:       views,
		})
		if err != nil {
			t.Fatal(err)
		}

		managerCtx := management.WithAccess(t.Context(), management.Access{Subject: "m1-admin", Management: true})

		readPlugin := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "m1-ro-plugin",
				Version:     "1.0.0",
				Description: "Read-only channel plugin",
				Permissions: []string{model.PluginPermChannelsRead},
				UI:          &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "RO"}}},
				ConfigSchema: jsontext.Value(`{
					"type": "object",
					"properties": {
						"targetChannel": {"type": "string", "format": "morning-channel", "x-morning-access": "read"}
					}
				}`),
			},
			Files: map[string][]byte{"index.html": []byte("<h1>RO</h1>")},
		}
		if _, err := plugins.Install(managerCtx, readPlugin, ""); err != nil {
			t.Fatal(err)
		}
		if _, err := plugins.PatchConfig(managerCtx, "m1-ro-plugin", model.PluginConfigPatch{
			Config: jsontext.Value(`{"targetChannel":` + jsonQuote(string(ch.ID)) + `}`),
		}); err != nil {
			t.Fatal(err)
		}

		writePlugin := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "m1-rw-plugin",
				Version:     "1.0.0",
				Description: "Read-write channel plugin",
				Permissions: []string{model.PluginPermChannelsWrite},
				UI:          &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "RW"}}},
				ConfigSchema: jsontext.Value(`{
					"type": "object",
					"properties": {
						"targetChannel": {"type": "string", "format": "morning-channel", "x-morning-access": "write"}
					}
				}`),
			},
			Files: map[string][]byte{"index.html": []byte("<h1>RW</h1>")},
		}
		if _, err := plugins.Install(managerCtx, writePlugin, ""); err != nil {
			t.Fatal(err)
		}
		if _, err := plugins.PatchConfig(managerCtx, "m1-rw-plugin", model.PluginConfigPatch{
			Config: jsontext.Value(`{"targetChannel":` + jsonQuote(string(ch.ID)) + `}`),
		}); err != nil {
			t.Fatal(err)
		}

		callTool := func(viewHeader, scopeHeader, toolName string) *httptest.ResponseRecorder {
			t.Helper()
			body := `{"name":` + jsonQuote(toolName) + `,"args":{}}`
			req := httptest.NewRequest(http.MethodPost, "/api/v1/views/channel/"+string(ch.ID)+"/call", bytes.NewReader([]byte(body)))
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

		if w := callTool("plugin:m1-ro-plugin", "", "board.write"); w.Code != http.StatusForbidden {
			t.Fatalf("read-only plugin calling board.write = %d %s, want 403", w.Code, w.Body.String())
		}
		if w := callTool("plugin:m1-rw-plugin", "write=0", "board.write"); w.Code != http.StatusForbidden {
			t.Fatalf("write=0 plugin calling board.write = %d %s, want 403", w.Code, w.Body.String())
		}
		if w := callTool("channel:"+string(ch.ID), "write=0", "board.write"); w.Code != http.StatusForbidden {
			t.Fatalf("write=0 channel view calling board.write = %d %s, want 403", w.Code, w.Body.String())
		}
		if len(fakeCh.calls) != 0 {
			t.Fatalf("forbidden write tool calls must not execute, got %+v", fakeCh.calls)
		}

		if w := callTool("plugin:m1-ro-plugin", "", "board.read"); w.Code != http.StatusOK {
			t.Fatalf("read-only plugin calling board.read = %d %s, want 200", w.Code, w.Body.String())
		}
		if w := callTool("plugin:m1-rw-plugin", "", "board.write"); w.Code != http.StatusOK {
			t.Fatalf("write-bound plugin calling board.write = %d %s, want 200", w.Code, w.Body.String())
		}
		if len(fakeCh.calls) != 2 || fakeCh.calls[0].Name != "board.read" || fakeCh.calls[1].Name != "board.write" {
			t.Fatalf("unexpected executed tool calls: %+v", fakeCh.calls)
		}
	})
}

func TestM5ApprovedPrivilegedWorkspacePluginAccessibleToNonAdmin(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		svc, accounts, plugins, _, _, managerCtx := newViewPolicyTestEnv(t, store, h)
		plugins.SetAutoApprove(false)
		sink := &spyKVEventSink{}
		svc.views.(*viewservice.Service).SetPublisher(sink)

		adminPrincipal := &auth.Principal{
			Subject:  "policy-admin",
			Kind:     auth.APIKey,
			APIKeyID: "policy-admin",
			Admin:    true,
		}
		viewerPrincipal := &auth.Principal{
			Subject:       "m5-viewer",
			Kind:          auth.APIKey,
			APIKeyID:      "key_m5viewer",
			WorkspaceRead: true,
		}

		bundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "m5-priv-ws",
				Version:     "1.0.0",
				Description: "Privileged workspace plugin",
				Permissions: []string{model.PluginPermLibraryRead},
				Visibility:  model.PluginVisibilityWorkspace,
				UI: &model.PluginUI{
					Pages: []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "PrivWS"}},
					Server: &model.PluginUIServer{
						Entry: "server.js",
						Handlers: map[string]model.PluginUIServerHandler{
							"ping": {ReadOnly: true, ViewerCallable: true},
						},
					},
				},
			},
			Files: map[string][]byte{
				"index.html": []byte("<h1>PrivWS</h1>"),
				"server.js":  []byte("export async function ping() { return { ok: true }; }"),
			},
		}
		if _, err := plugins.Install(managerCtx, bundle, ""); err != nil {
			t.Fatal(err)
		}

		doAs := func(p *auth.Principal, method, path, body, viewHeader string) *httptest.ResponseRecorder {
			t.Helper()
			accounts.principal.Store(p)
			req := httptest.NewRequest(method, path, bytes.NewReader([]byte(body)))
			req.Header.Set("Authorization", "Bearer synthetic")
			req.Header.Set("Content-Type", "application/json")
			if viewHeader != "" {
				req.Header.Set("X-Morning-View", viewHeader)
			}
			w := httptest.NewRecorder()
			svc.engine.ServeHTTP(w, req)
			return w
		}

		if w := doAs(viewerPrincipal, http.MethodPost, "/api/v1/views/plugin/m5-priv-ws/call", `{"name":"ping","args":{}}`, "plugin:m5-priv-ws"); w.Code != http.StatusForbidden {
			t.Fatalf("unapproved privileged workspace plugin call = %d %s, want 403", w.Code, w.Body.String())
		}
		if w := doAs(viewerPrincipal, http.MethodPut, "/api/v1/views/kv", `{"scope":"plugin:m5-priv-ws:u:key_m5viewer","key":"pref","value":"1","expectedRevision":0}`, "plugin:m5-priv-ws"); w.Code != http.StatusForbidden {
			t.Fatalf("unapproved privileged workspace plugin :u: KV = %d %s, want 403", w.Code, w.Body.String())
		}

		accounts.principal.Store(adminPrincipal)
		if _, err := plugins.Approve(managerCtx, "m5-priv-ws", "", true); err != nil {
			t.Fatalf("Approve: %v", err)
		}

		if w := doAs(viewerPrincipal, http.MethodGet, "/api/v1/views/plugins", "", ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"m5-priv-ws"`) {
			t.Fatalf("approved catalog = %d %s", w.Code, w.Body.String())
		}
		if w := doAs(viewerPrincipal, http.MethodGet, "/api/v1/views/plugin/m5-priv-ws/config", "", "plugin:m5-priv-ws"); w.Code != http.StatusOK {
			t.Fatalf("approved config = %d %s", w.Code, w.Body.String())
		}
		if w := doAs(viewerPrincipal, http.MethodPost, "/api/v1/views/plugin/m5-priv-ws/call", `{"name":"ping","args":{}}`, "plugin:m5-priv-ws"); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `declared`) {
			t.Fatalf("approved viewerCallable call = %d %s, want 200", w.Code, w.Body.String())
		}
		if w := doAs(viewerPrincipal, http.MethodPut, "/api/v1/views/kv", `{"scope":"plugin:m5-priv-ws:u:key_m5viewer","key":"pref","value":"dark","expectedRevision":0}`, "plugin:m5-priv-ws"); w.Code != http.StatusOK {
			t.Fatalf("approved viewer put :u: KV with view header = %d %s, want 200", w.Code, w.Body.String())
		}
		if w := doAs(viewerPrincipal, http.MethodGet, "/api/v1/views/kv?scope=plugin:m5-priv-ws:u:key_m5viewer&key=pref", "", "plugin:m5-priv-ws"); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"dark"`) {
			t.Fatalf("approved viewer get :u: KV with view header = %d %s, want 200", w.Code, w.Body.String())
		}

		sink.events = nil
		if w := doAs(adminPrincipal, http.MethodPut, "/api/v1/views/kv", `{"scope":"plugin:m5-priv-ws:shared","key":"banner","value":"hello","expectedRevision":0}`, "plugin:m5-priv-ws"); w.Code != http.StatusOK {
			t.Fatalf("admin put :shared KV with view header = %d %s, want 200", w.Code, w.Body.String())
		}
		if len(sink.events) != 1 || sink.events[0].Visibility != model.PluginVisibilityWorkspace {
			t.Fatalf("expected :shared KV event to have workspace visibility for approved privileged plugin, got %+v", sink.events)
		}
		if w := doAs(viewerPrincipal, http.MethodGet, "/api/v1/views/kv?scope=plugin:m5-priv-ws:shared&key=banner", "", "plugin:m5-priv-ws"); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"hello"`) {
			t.Fatalf("approved viewer get :shared KV with view header = %d %s, want 200", w.Code, w.Body.String())
		}

		fallbackViews := viewservice.New(store, nil, "")
		viewerCtx := auth.WithPrincipal(t.Context(), viewerPrincipal)
		if entry, err := fallbackViews.GetKV(viewerCtx, "plugin:m5-priv-ws:shared", "banner"); err != nil || entry.Value != "hello" {
			t.Fatalf("fallback store resolvePluginVisibility GetKV = %+v, %v", entry, err)
		}
	})
}

func TestM2IdentityDetailAndContentHTTPViewScopeIsolation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		svc, accounts, _, ws, _, _ := newViewPolicyTestEnv(t, store, h)
		adminPrincipal := &auth.Principal{
			Subject:  "m2-admin",
			Kind:     auth.APIKey,
			APIKeyID: "m2-admin",
			Admin:    true,
		}
		accounts.principal.Store(adminPrincipal)

		chA, err := store.EnsureChannel(t.Context(), "mock", "m2-ch-a")
		if err != nil {
			t.Fatal(err)
		}
		chB, err := store.EnsureChannel(t.Context(), "mock", "m2-ch-b")
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(t.Context(), model.Contact{ChannelID: chA.ID, ID: "u-a", Name: "Alice ChannelA", IsContact: true}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(t.Context(), model.Contact{ChannelID: chB.ID, ID: "u-b", Name: "Alice SecretChannelB", IsContact: true}); err != nil {
			t.Fatal(err)
		}
		uriA := "morning://channels/" + string(chA.ID) + "/contacts/u-a"
		uriB := "morning://channels/" + string(chB.ID) + "/contacts/u-b"
		if _, _, err := store.LinkPersonAccounts(t.Context(), []string{uriA, uriB}, "Alice Merged Person"); err != nil {
			t.Fatal(err)
		}

		entSvc := svc.entities.(*entityservice.Service)
		entSvc.SetWorkspaceContentReader(ws)

		req := httptest.NewRequest(http.MethodGet, "/api/v1/identities/detail?uri="+uriA+"&scope=all", nil)
		req.Header.Set("Authorization", "Bearer synthetic")
		req.Header.Set("X-Morning-View", "channel:"+string(chA.ID))
		w := httptest.NewRecorder()
		svc.engine.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("GET /identities/detail under channel:A = %d %s", w.Code, w.Body.String())
		}
		body := w.Body.String()
		if strings.Contains(body, string(chB.ID)) || strings.Contains(body, "u-b") || strings.Contains(body, "SecretChannelB") {
			t.Fatalf("channel:A view leaked channel B data in /identities/detail: %s", body)
		}
		var detailResp struct {
			Data struct {
				Accounts []struct {
					ChannelID string `json:"channelID"`
				} `json:"accounts"`
				Person any `json:"person"`
			} `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &detailResp); err != nil {
			t.Fatal(err)
		}
		if len(detailResp.Data.Accounts) != 1 || detailResp.Data.Accounts[0].ChannelID != string(chA.ID) {
			t.Fatalf("expected only channel A account, got %+v", detailResp.Data.Accounts)
		}
		if detailResp.Data.Person != nil {
			t.Fatalf("expected person=nil when only 1 account is visible in view scope, got %+v", detailResp.Data.Person)
		}
	})
}

func TestM7ChatApprovalRespPreservesInUse(t *testing.T) {
	t.Parallel()
	resp := chatApprovalResp(model.ChatApproval{
		ID:        "ae_01960000000070008000000000000001",
		SessionID: "chat-1",
		MessageID: "msg-1",
		ToolID:    "plugin.control",
		ToolTitle: "Control plugin",
		Op:        "disable",
		InUse:     jsontext.Value(`{"activeAutomations":2,"pinnedPages":1,"acceptedMounts":0,"ownTables":3}`),
		Status:    "pending",
		CreatedAt: time.Now().UTC(),
	})
	raw, err := json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"inUse":{"activeAutomations":2`) {
		t.Fatalf("ChatApprovalResp missing inUse field: %s", string(raw))
	}
}
