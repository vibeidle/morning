package http

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/mcpclient"
	"github.com/vibeidle/morning/internal/morning/model"
	mcpsvc "github.com/vibeidle/morning/internal/morning/service/mcp"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

type stubMCPTestChannels struct {
	ChannelService
}

func (stubMCPTestChannels) SetHandler(http.Handler) {}

type testMCPAdapter struct {
	svc *mcpsvc.Service
}

func testMCPViewToResp(v mcpsvc.MCPServerView) MCPServerResp {
	headers := v.Headers
	if headers == nil {
		headers = map[string]string{}
	}
	var lastSyncedAt time.Time
	if !v.LastSyncedAt.IsZero() {
		lastSyncedAt = v.LastSyncedAt.Local()
	}
	return MCPServerResp{
		ID:                    string(v.ID),
		Slug:                  v.Slug,
		Name:                  v.Name,
		Description:           v.Description,
		URL:                   v.URL,
		Mode:                  v.Mode,
		Headers:               headers,
		TimeoutSeconds:        v.TimeoutSeconds,
		ConfigVersion:         v.ConfigVersion,
		ProtocolVersion:       v.ProtocolVersion,
		ServerName:            v.ServerName,
		ServerVersion:         v.ServerVersion,
		ToolCount:             v.ToolCount,
		OnDemandToolCount:     v.OnDemandToolCount,
		ToolOverrideCount:     v.ToolOverrideCount,
		ResourceCount:         v.ResourceCount,
		ResourceTemplateCount: v.ResourceTemplateCount,
		ResourcesSupported:    v.ResourcesSupported,
		ReferenceCount:        v.ReferenceCount,
		SnapshotWarnings:      slices.Clone(v.SnapshotWarnings),
		LastError:             v.LastError,
		LastSyncedAt:          lastSyncedAt,
		CreatedAt:             v.CreatedAt.Local(),
		UpdatedAt:             v.UpdatedAt.Local(),
	}
}

func testMCPDetailToResp(d mcpsvc.MCPServerDetail) MCPServerDetailResp {
	baseResp := testMCPViewToResp(d.MCPServerView)
	toolModes := d.ToolModes
	if toolModes == nil {
		toolModes = map[string]string{}
	}
	tools := make([]MCPToolResp, 0, len(d.Tools))
	for _, t := range d.Tools {
		tools = append(tools, MCPToolResp{
			Name:          t.Name,
			Title:         t.Title,
			Description:   t.Description,
			InputSchema:   t.InputSchema,
			OutputSchema:  t.OutputSchema,
			ReadOnlyHint:  t.ReadOnlyHint,
			EffectiveMode: t.EffectiveMode,
			OverrideMode:  t.OverrideMode,
		})
	}
	resources := make([]MCPResourceResp, 0, len(d.Resources))
	for _, r := range d.Resources {
		resources = append(resources, MCPResourceResp{
			URI:         r.URI,
			Name:        r.Name,
			Title:       r.Title,
			Description: r.Description,
			MIMEType:    r.MIMEType,
		})
	}
	templates := make([]MCPResourceTemplateResp, 0, len(d.ResourceTemplates))
	for _, rt := range d.ResourceTemplates {
		templates = append(templates, MCPResourceTemplateResp{
			URITemplate: rt.URITemplate,
			Name:        rt.Name,
			Title:       rt.Title,
			Description: rt.Description,
			MIMEType:    rt.MIMEType,
		})
	}
	return MCPServerDetailResp{
		ID:                    baseResp.ID,
		Slug:                  baseResp.Slug,
		Name:                  baseResp.Name,
		Description:           baseResp.Description,
		URL:                   baseResp.URL,
		Mode:                  baseResp.Mode,
		Headers:               baseResp.Headers,
		TimeoutSeconds:        baseResp.TimeoutSeconds,
		ConfigVersion:         baseResp.ConfigVersion,
		ProtocolVersion:       baseResp.ProtocolVersion,
		ServerName:            baseResp.ServerName,
		ServerVersion:         baseResp.ServerVersion,
		ToolCount:             baseResp.ToolCount,
		OnDemandToolCount:     baseResp.OnDemandToolCount,
		ToolOverrideCount:     baseResp.ToolOverrideCount,
		ResourceCount:         baseResp.ResourceCount,
		ResourceTemplateCount: baseResp.ResourceTemplateCount,
		ResourcesSupported:    baseResp.ResourcesSupported,
		ReferenceCount:        baseResp.ReferenceCount,
		SnapshotWarnings:      baseResp.SnapshotWarnings,
		LastError:             baseResp.LastError,
		LastSyncedAt:          baseResp.LastSyncedAt,
		CreatedAt:             baseResp.CreatedAt,
		UpdatedAt:             baseResp.UpdatedAt,
		ToolModes:             toolModes,
		Instructions:          d.Instructions,
		Tools:                 tools,
		Resources:             resources,
		ResourceTemplates:     templates,
		Bots:                  mcpBindingReferenceResps(d.Bots),
		Automations:           mcpBindingReferenceResps(d.Automations),
	}
}

func (a testMCPAdapter) List(ctx context.Context) ([]MCPServerResp, error) {
	items, err := a.svc.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]MCPServerResp, 0, len(items))
	for _, item := range items {
		out = append(out, testMCPViewToResp(item))
	}
	return out, nil
}

func (a testMCPAdapter) Get(ctx context.Context, id base.MCPServerID) (MCPServerDetailResp, error) {
	d, err := a.svc.Get(ctx, id)
	if err != nil {
		return MCPServerDetailResp{}, err
	}
	return testMCPDetailToResp(d), nil
}

func (a testMCPAdapter) Create(ctx context.Context, in MCPCreateInput, syncNow bool) (MCPServerDetailResp, error) {
	d, err := a.svc.Create(ctx, mcpsvc.CreateInput{
		Slug:           in.Slug,
		Name:           in.Name,
		Description:    in.Description,
		URL:            in.URL,
		Mode:           in.Mode,
		ToolModes:      in.ToolModes,
		Headers:        in.Headers,
		TimeoutSeconds: in.TimeoutSeconds,
	}, syncNow)
	if err != nil {
		return MCPServerDetailResp{}, err
	}
	return testMCPDetailToResp(d), nil
}

func (a testMCPAdapter) Update(ctx context.Context, id base.MCPServerID, changes model.MCPServerChanges) (MCPServerDetailResp, error) {
	d, err := a.svc.Update(ctx, id, changes)
	if err != nil {
		return MCPServerDetailResp{}, err
	}
	return testMCPDetailToResp(d), nil
}

func (a testMCPAdapter) Delete(ctx context.Context, id base.MCPServerID, force bool) ([]model.MCPBindingReference, []model.MCPBindingReference, error) {
	return a.svc.Delete(ctx, id, force)
}

func (a testMCPAdapter) Probe(ctx context.Context, in MCPProbeInput) (mcpclient.ProbeResult, error) {
	return a.svc.Probe(ctx, mcpsvc.ProbeInput{
		ID:             in.ID,
		URL:            in.URL,
		Headers:        in.Headers,
		TimeoutSeconds: in.TimeoutSeconds,
	})
}

func (a testMCPAdapter) Sync(ctx context.Context, id base.MCPServerID) (MCPServerDetailResp, error) {
	d, err := a.svc.Sync(ctx, id)
	if err != nil {
		return MCPServerDetailResp{}, err
	}
	return testMCPDetailToResp(d), nil
}

func (a testMCPAdapter) PreviewResource(ctx context.Context, id base.MCPServerID, uri string) (mcpclient.ResourcePreviewResult, error) {
	return a.svc.PreviewResource(ctx, id, uri)
}

func (a testMCPAdapter) DiscoverMagpie(ctx context.Context, baseURL, apiKey string) (mcpclient.MagpieDiscoverResult, error) {
	return a.svc.DiscoverMagpie(ctx, baseURL, apiKey)
}

const (
	mcpTestAdminToken    = "admin-secret-key"
	mcpTestNonAdminToken = "viewer-secret-key"
)

func newMCPHTTPTestHarness(t *testing.T, store *db.Store) (*Service, *mcpsvc.Service) {
	t.Helper()
	logs, err := xlog.Open(xlog.LogConfig{Level: "disabled"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = logs.Close() })

	authentication, err := auth.New(baseconf.AuthConfig{CookieName: "test_mcp_session"}, "", auth.Verifiers{
		Bearer: func(_ context.Context, key string) (*auth.Principal, error) {
			switch key {
			case mcpTestAdminToken:
				return &auth.Principal{Kind: auth.APIKey, Subject: "admin-key", APIKeyID: "ak_admin", Admin: true}, nil
			case mcpTestNonAdminToken:
				return &auth.Principal{Kind: auth.APIKey, Subject: "viewer-key", APIKeyID: "ak_viewer", Admin: false, WorkspaceRead: true}, nil
			default:
				return nil, errors.ErrUnauthenticated.New("invalid key")
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	mcpSvc := mcpsvc.New(store, mcpsvc.Options{Version: "test-http"})
	t.Cleanup(func() { _ = mcpSvc.Close() })

	httpSvc, err := New(Deps{
		Config: baseconf.HTTPConfig{
			Addr: "127.0.0.1:0", ReadHeaderTimeoutSeconds: 5, ReadTimeoutSeconds: 30,
			WriteTimeoutSeconds: 30, IdleTimeoutSeconds: 60, ShutdownTimeoutSeconds: 5,
			MaxHeaderBytes: 1048576,
		},
		Logs:        logs,
		Auth:        authentication,
		Channels:    stubMCPTestChannels{},
		CallTimeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	httpSvc.SetMCP(testMCPAdapter{svc: mcpSvc})
	return httpSvc, mcpSvc
}

func doMCPReq(t *testing.T, handler http.Handler, token, method, path, body string) (int, map[string]any, string) {
	t.Helper()
	var req *http.Request
	if body != "" {
		req = httptest.NewRequest(method, path, bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
	} else {
		req = httptest.NewRequest(method, path, nil)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	raw := rec.Body.String()
	var env map[string]any
	if len(rec.Body.Bytes()) > 0 {
		_ = json.Unmarshal(rec.Body.Bytes(), &env)
	}
	return rec.Code, env, raw
}

func newTestGoSDKMCPServer(t *testing.T, authCheck func(*http.Request) bool, failUpstream *atomic.Bool, largeText string, binaryBlob []byte) *httptest.Server {
	t.Helper()
	srv := mcp.NewServer(&mcp.Implementation{Name: "kb-http-server", Version: "3.2.1"}, &mcp.ServerOptions{
		Instructions: "Read kb_search before mutating documents.",
	})
	srv.AddTool(&mcp.Tool{
		Name:        "kb_search",
		Title:       "KB Search",
		Description: "Search knowledge base entries",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		InputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{"q": map[string]any{"type": "string"}},
		},
	}, func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"hits":["doc-1"]}`}}}, nil
	})
	srv.AddTool(&mcp.Tool{
		Name:        "doc_write",
		Description: "Write a knowledge base document",
		InputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{"title": map[string]any{"type": "string"}},
		},
	}, func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "written"}}}, nil
	})
	srv.AddTool(&mcp.Tool{
		Name:        "oversized_schema_op",
		Description: "Triggers non-fatal snapshot schema warning",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"pad": map[string]any{"type": "string", "description": strings.Repeat("p", mcpclient.MaxToolSchemaBytes+64)},
			},
		},
	}, func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
	})

	srv.AddResource(&mcp.Resource{URI: "kb://doc/big", Name: "Big Doc", MIMEType: "text/plain"}, func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, MIMEType: "text/plain", Text: largeText}}}, nil
	})
	srv.AddResource(&mcp.Resource{URI: "kb://asset/logo.png", Name: "Logo", MIMEType: "image/png"}, func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, MIMEType: "image/png", Blob: binaryBlob}}}, nil
	})
	srv.AddResource(&mcp.Resource{URI: "ui://sidebar/panel", Name: "UI Panel"}, func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, Text: "<html/>"}}}, nil
	})
	srv.AddResourceTemplate(&mcp.ResourceTemplate{URITemplate: "kb://doc/{id}", Name: "Doc Template", MIMEType: "text/markdown"}, func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, MIMEType: "text/markdown", Text: "# Expanded " + req.Params.URI}}}, nil
	})

	baseHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failUpstream != nil && failUpstream.Load() {
			http.Error(w, "upstream failure", http.StatusInternalServerError)
			return
		}
		if authCheck != nil && !authCheck(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		baseHandler.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	return ts
}

func TestMCPHTTPAdminAuthOnly(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		httpSvc, _ := newMCPHTTPTestHarness(t, store)
		handler := httpSvc.Handler()
		dummyID := string(base.NewMCPServerID())

		endpoints := []struct {
			method, path, body string
		}{
			{http.MethodGet, "/api/v1/mcp-servers", ""},
			{http.MethodPost, "/api/v1/mcp-servers", `{"slug":"kb","name":"KB","url":"http://127.0.0.1:9999/mcp"}`},
			{http.MethodPost, "/api/v1/mcp-servers/probe", `{"url":"http://127.0.0.1:9999/mcp"}`},
			{http.MethodPost, "/api/v1/mcp-servers/discover-magpie", `{}`},
			{http.MethodGet, "/api/v1/mcp-servers/" + dummyID, ""},
			{http.MethodPut, "/api/v1/mcp-servers/" + dummyID, `{"mode":"enabled"}`},
			{http.MethodDelete, "/api/v1/mcp-servers/" + dummyID, ""},
			{http.MethodPost, "/api/v1/mcp-servers/" + dummyID + "/sync", ""},
			{http.MethodPost, "/api/v1/mcp-servers/" + dummyID + "/resources/read", `{"uri":"kb://doc/1"}`},
		}

		for _, ep := range endpoints {
			code, _, raw := doMCPReq(t, handler, "", ep.method, ep.path, ep.body)
			if code != http.StatusUnauthorized {
				t.Errorf("unauthenticated %s %s = %d, want 401: %s", ep.method, ep.path, code, raw)
			}
			code, _, raw = doMCPReq(t, handler, mcpTestNonAdminToken, ep.method, ep.path, ep.body)
			if code != http.StatusForbidden {
				t.Errorf("non-admin %s %s = %d, want 403: %s", ep.method, ep.path, code, raw)
			}
		}
	})
}

func TestMCPHTTPCrudProbeSyncResourcesAndDeleteConflict(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		httpSvc, _ := newMCPHTTPTestHarness(t, store)
		handler := httpSvc.Handler()

		secretToken := "Bearer sk-mcp-http-secret-0123456789"
		newToken := "Bearer sk-mcp-http-rotated-9876543210"
		largeText := strings.Repeat("Z", mcpclient.MaxResourcePreviewBytes+2048)
		binaryBlob := []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0xde, 0xad, 0xbe, 0xef}

		var failPrimary atomic.Bool
		primarySrv := newTestGoSDKMCPServer(t, func(r *http.Request) bool {
			return r.Header.Get("Authorization") == secretToken
		}, &failPrimary, largeText, binaryBlob)

		secondarySrv := newTestGoSDKMCPServer(t, func(r *http.Request) bool {
			return r.Header.Get("Authorization") == newToken
		}, nil, "small secondary", binaryBlob)

		probeBody := fmt.Sprintf(`{"url":%q,"headers":{"Authorization":%q}}`, primarySrv.URL, secretToken)
		code, env, raw := doMCPReq(t, handler, mcpTestAdminToken, http.MethodPost, "/api/v1/mcp-servers/probe", probeBody)
		if code != http.StatusOK {
			t.Fatalf("POST /probe unsaved = %d: %s", code, raw)
		}
		probeData := env["data"].(map[string]any)
		if probeData["ok"] != true || probeData["serverName"] != "kb-http-server" || probeData["resourcesSupported"] != true {
			t.Fatalf("unexpected probe response: %s", raw)
		}
		if len(probeData["tools"].([]any)) != 3 || len(probeData["resources"].([]any)) != 2 || len(probeData["resourceTemplates"].([]any)) != 1 {
			t.Fatalf("unexpected probe capabilities (ui:// must be filtered): %s", raw)
		}
		if warnings, ok := probeData["warnings"].([]any); !ok || len(warnings) == 0 {
			t.Fatalf("expected non-fatal schema warning in probe response: %s", raw)
		}

		createBody := fmt.Sprintf(`{
			"slug": "kb",
			"name": "Knowledge Base",
			"description": "Internal KB MCP",
			"url": %q,
			"mode": "on_demand",
			"toolModes": {"kb_search": "enabled", "oversized_schema_op": "disabled", "stale_tool": "disabled"},
			"headers": {"Authorization": %q}
		}`, primarySrv.URL, secretToken)
		code, env, raw = doMCPReq(t, handler, mcpTestAdminToken, http.MethodPost, "/api/v1/mcp-servers", createBody)
		if code != http.StatusCreated {
			t.Fatalf("POST /mcp-servers = %d, want 201: %s", code, raw)
		}
		if strings.Contains(raw, secretToken) {
			t.Fatalf("POST /mcp-servers leaked raw secret token: %s", raw)
		}
		created := env["data"].(map[string]any)
		serverID := created["id"].(string)
		maskedAuth := created["headers"].(map[string]any)["Authorization"].(string)
		if maskedAuth != model.MaskKey(secretToken) {
			t.Fatalf("masked Authorization = %q, want %q", maskedAuth, model.MaskKey(secretToken))
		}
		if created["toolCount"].(float64) != 3 || created["onDemandToolCount"].(float64) != 1 || created["toolOverrideCount"].(float64) != 3 {
			t.Fatalf("unexpected tool counts on create: %s", raw)
		}
		if created["resourceCount"].(float64) != 2 || created["resourceTemplateCount"].(float64) != 1 {
			t.Fatalf("unexpected resource counts on create: %s", raw)
		}

		code, _, raw = doMCPReq(t, handler, mcpTestAdminToken, http.MethodPost, "/api/v1/mcp-servers", createBody)
		if code != http.StatusConflict {
			t.Fatalf("duplicate slug POST /mcp-servers = %d, want 409: %s", code, raw)
		}

		code, env, raw = doMCPReq(t, handler, mcpTestAdminToken, http.MethodPost, "/api/v1/mcp-servers/probe", fmt.Sprintf(`{"id":%q,"timeoutSeconds":30}`, serverID))
		if code != http.StatusOK || env["data"].(map[string]any)["ok"] != true {
			t.Fatalf("POST /probe by id = %d: %s", code, raw)
		}
		beforeCode, beforeEnv, beforeRaw := doMCPReq(t, handler, mcpTestAdminToken, http.MethodGet, "/api/v1/mcp-servers/"+serverID, "")
		if beforeCode != http.StatusOK {
			t.Fatalf("GET before probe with name = %d: %s", beforeCode, beforeRaw)
		}
		beforeDetail := beforeEnv["data"].(map[string]any)
		code, env, raw = doMCPReq(t, handler, mcpTestAdminToken, http.MethodPost, "/api/v1/mcp-servers/probe", fmt.Sprintf(`{"id":%q,"name":"新显示名"}`, serverID))
		if code != http.StatusOK || env["data"].(map[string]any)["ok"] != true {
			t.Fatalf("POST /probe by id with name = %d: %s", code, raw)
		}
		afterCode, afterEnv, afterRaw := doMCPReq(t, handler, mcpTestAdminToken, http.MethodGet, "/api/v1/mcp-servers/"+serverID, "")
		if afterCode != http.StatusOK {
			t.Fatalf("GET after probe with name = %d: %s", afterCode, afterRaw)
		}
		afterDetail := afterEnv["data"].(map[string]any)
		if afterDetail["name"] != "Knowledge Base" ||
			afterDetail["configVersion"] != beforeDetail["configVersion"] ||
			afterDetail["lastSyncedAt"] != beforeDetail["lastSyncedAt"] ||
			afterDetail["toolCount"] != beforeDetail["toolCount"] {
			t.Fatalf("POST /probe with name mutated stored server or snapshot: before=%s after=%s", beforeRaw, afterRaw)
		}
		code, _, raw = doMCPReq(t, handler, mcpTestAdminToken, http.MethodPost, "/api/v1/mcp-servers/probe", fmt.Sprintf(`{"id":%q,"url":%q,"headers":{"Authorization":%q}}`, serverID, secondarySrv.URL, maskedAuth))
		if code != http.StatusBadRequest {
			t.Fatalf("POST /probe changed URL with mask = %d, want 400: %s", code, raw)
		}
		code, _, raw = doMCPReq(t, handler, mcpTestAdminToken, http.MethodPost, "/api/v1/mcp-servers/probe", fmt.Sprintf(`{"id":%q,"url":%q}`, serverID, secondarySrv.URL))
		if code != http.StatusBadRequest {
			t.Fatalf("POST /probe changed URL omitting headers = %d, want 400: %s", code, raw)
		}
		code, env, raw = doMCPReq(t, handler, mcpTestAdminToken, http.MethodPost, "/api/v1/mcp-servers/probe", fmt.Sprintf(`{"id":%q,"url":%q,"headers":{"Authorization":%q}}`, serverID, secondarySrv.URL, newToken))
		if code != http.StatusOK || env["data"].(map[string]any)["ok"] != true {
			t.Fatalf("POST /probe changed URL with fresh token = %d: %s", code, raw)
		}

		botBindings, err := sqltype.EncodeJSON([]model.MCPBinding{{ServerID: base.MCPServerID(serverID), Tools: []string{"doc_write"}}})
		if err != nil {
			t.Fatal(err)
		}
		bot := model.Bot{ID: base.NewBotID(), Slug: "kb-bot", Name: "KB Bot", Enabled: true, MCPBindings: botBindings}
		if err := store.CreateBot(ctx, &bot); err != nil {
			t.Fatal(err)
		}
		autoBindings, err := sqltype.EncodeJSON([]model.MCPBinding{{ServerID: base.MCPServerID(serverID), AllTools: true}})
		if err != nil {
			t.Fatal(err)
		}
		emptyArr, _ := sqltype.ParseJSON([]byte(`[]`))
		auto := model.Automation{
			ID:             base.NewTaskID(),
			Subject:        auth.LocalAdmin,
			Name:           "KB Nightly Sync",
			Trigger:        "manual",
			SessionRules:   emptyArr,
			MessageFilters: emptyArr,
			MCPBindings:    autoBindings,
		}
		if err := store.CreateAutomation(ctx, &auto); err != nil {
			t.Fatal(err)
		}

		code, env, raw = doMCPReq(t, handler, mcpTestAdminToken, http.MethodGet, "/api/v1/mcp-servers", "")
		if code != http.StatusOK {
			t.Fatalf("GET /mcp-servers = %d: %s", code, raw)
		}
		items := env["data"].(map[string]any)["items"].([]any)
		if len(items) != 1 {
			t.Fatalf("GET /mcp-servers len = %d, want 1", len(items))
		}
		listItem := items[0].(map[string]any)
		if listItem["onDemandToolCount"].(float64) != 1 || listItem["resourceCount"].(float64) != 2 || listItem["resourceTemplateCount"].(float64) != 1 || listItem["referenceCount"].(float64) != 2 {
			t.Fatalf("unexpected list counts: %s", raw)
		}
		if _, hasLastErr := listItem["lastError"]; hasLastErr {
			t.Fatalf("lastError must be empty/omitted when only snapshotWarnings exist (B-1): %s", raw)
		}
		if warnings, ok := listItem["snapshotWarnings"].([]any); !ok || len(warnings) == 0 {
			t.Fatalf("expected snapshotWarnings in list item (B-1): %s", raw)
		}

		code, env, raw = doMCPReq(t, handler, mcpTestAdminToken, http.MethodGet, "/api/v1/mcp-servers/"+serverID, "")
		if code != http.StatusOK {
			t.Fatalf("GET /mcp-servers/:id = %d: %s", code, raw)
		}
		detail := env["data"].(map[string]any)
		rawToolModes := detail["toolModes"].(map[string]any)
		if rawToolModes["stale_tool"] != "disabled" || rawToolModes["kb_search"] != "enabled" {
			t.Fatalf("raw toolModes missing expected entries (C-1): %v", rawToolModes)
		}
		bots := detail["bots"].([]any)
		autos := detail["automations"].([]any)
		if len(bots) != 1 || bots[0].(map[string]any)["name"] != "KB Bot" || len(autos) != 1 || autos[0].(map[string]any)["allTools"] != true {
			t.Fatalf("unexpected references in GET detail (B-6): %s", raw)
		}

		code, env, raw = doMCPReq(t, handler, mcpTestAdminToken, http.MethodPut, "/api/v1/mcp-servers/"+serverID, `{"mode":"enabled"}`)
		if code != http.StatusOK {
			t.Fatalf("PUT mode only = %d: %s", code, raw)
		}
		updated := env["data"].(map[string]any)
		if updated["mode"] != "enabled" || updated["headers"].(map[string]any)["Authorization"] != maskedAuth {
			t.Fatalf("PUT mode-only must preserve headers (B-2): %s", raw)
		}
		if updated["onDemandToolCount"].(float64) != 0 {
			t.Fatalf("expected onDemandToolCount=0 when server mode is enabled: %s", raw)
		}
		code, env, raw = doMCPReq(t, handler, mcpTestAdminToken, http.MethodPost, "/api/v1/mcp-servers/"+serverID+"/sync", "")
		if code != http.StatusOK || env["data"].(map[string]any)["lastError"] != nil {
			t.Fatalf("sync after mode-only PUT failed (headers were lost?): %d %s", code, raw)
		}

		code, env, raw = doMCPReq(t, handler, mcpTestAdminToken, http.MethodPut, "/api/v1/mcp-servers/"+serverID, `{"mode":"on_demand","toolModes":{"doc_write":"enabled"}}`)
		if code != http.StatusOK {
			t.Fatalf("PUT toolModes = %d: %s", code, raw)
		}
		if env["data"].(map[string]any)["toolOverrideCount"].(float64) != 1 || env["data"].(map[string]any)["onDemandToolCount"].(float64) != 2 {
			t.Fatalf("unexpected counts after PUT toolModes: %s", raw)
		}

		code, _, raw = doMCPReq(t, handler, mcpTestAdminToken, http.MethodPut, "/api/v1/mcp-servers/"+serverID, fmt.Sprintf(`{"url":%q,"headers":{"Authorization":%q}}`, secondarySrv.URL, maskedAuth))
		if code != http.StatusBadRequest {
			t.Fatalf("PUT URL change with masked headers = %d, want 400: %s", code, raw)
		}

		code, env, raw = doMCPReq(t, handler, mcpTestAdminToken, http.MethodPost, "/api/v1/mcp-servers/"+serverID+"/resources/read", `{"uri":"kb://doc/big"}`)
		if code != http.StatusOK {
			t.Fatalf("POST /resources/read text = %d: %s", code, raw)
		}
		readItems := env["data"].(map[string]any)["items"].([]any)
		if len(readItems) != 1 {
			t.Fatalf("expected 1 text preview item: %s", raw)
		}
		textItem := readItems[0].(map[string]any)
		if textItem["kind"] != "text" || textItem["truncated"] != true || textItem["truncatedBytes"].(float64) != 2048 || textItem["sizeBytes"].(float64) != float64(len(largeText)) || len(textItem["text"].(string)) != mcpclient.MaxResourcePreviewBytes {
			t.Fatalf("unexpected truncated text preview: %v", textItem)
		}

		code, env, raw = doMCPReq(t, handler, mcpTestAdminToken, http.MethodPost, "/api/v1/mcp-servers/"+serverID+"/resources/read", `{"uri":"kb://asset/logo.png"}`)
		if code != http.StatusOK {
			t.Fatalf("POST /resources/read binary = %d: %s", code, raw)
		}
		if strings.Contains(raw, base64.StdEncoding.EncodeToString(binaryBlob)) {
			t.Fatalf("binary resource preview must not leak raw base64: %s", raw)
		}
		binItem := env["data"].(map[string]any)["items"].([]any)[0].(map[string]any)
		if binItem["kind"] != "binary" || binItem["sizeBytes"].(float64) != float64(len(binaryBlob)) {
			t.Fatalf("unexpected binary preview item: %v", binItem)
		}
		if _, hasText := binItem["text"]; hasText {
			t.Fatalf("binary preview item must not include text: %v", binItem)
		}

		code, env, raw = doMCPReq(t, handler, mcpTestAdminToken, http.MethodPost, "/api/v1/mcp-servers/"+serverID+"/resources/read", `{"uri":"kb://doc/42"}`)
		if code != http.StatusOK {
			t.Fatalf("POST /resources/read template = %d: %s", code, raw)
		}
		tmplItem := env["data"].(map[string]any)["items"].([]any)[0].(map[string]any)
		if tmplItem["text"] != "# Expanded kb://doc/42" {
			t.Fatalf("unexpected template preview: %v", tmplItem)
		}

		code, _, raw = doMCPReq(t, handler, mcpTestAdminToken, http.MethodPost, "/api/v1/mcp-servers/"+serverID+"/resources/read", `{"uri":"ui://sidebar/panel"}`)
		if code != http.StatusBadRequest {
			t.Fatalf("POST /resources/read ui:// = %d, want 400: %s", code, raw)
		}

		failPrimary.Store(true)
		code, env, raw = doMCPReq(t, handler, mcpTestAdminToken, http.MethodPost, "/api/v1/mcp-servers/"+serverID+"/sync", "")
		if code != http.StatusOK {
			t.Fatalf("POST /sync on upstream failure = %d: %s", code, raw)
		}
		syncFailData := env["data"].(map[string]any)
		if syncFailData["toolCount"].(float64) != 3 || syncFailData["lastError"] == nil || syncFailData["lastError"].(string) == "" {
			t.Fatalf("sync failure must preserve snapshot and set lastError: %s", raw)
		}
		if strings.Contains(syncFailData["lastError"].(string), secretToken) {
			t.Fatalf("sync lastError leaked secret: %s", raw)
		}
		failPrimary.Store(false)

		code, _, raw = doMCPReq(t, handler, mcpTestAdminToken, http.MethodPut, "/api/v1/mcp-servers/"+serverID, `{"mode":"disabled"}`)
		if code != http.StatusOK {
			t.Fatalf("PUT mode=disabled = %d: %s", code, raw)
		}
		code, _, raw = doMCPReq(t, handler, mcpTestAdminToken, http.MethodPost, "/api/v1/mcp-servers/"+serverID+"/resources/read", `{"uri":"kb://doc/42"}`)
		if code != http.StatusConflict {
			t.Fatalf("POST /resources/read on disabled server = %d, want 409: %s", code, raw)
		}

		code, env, raw = doMCPReq(t, handler, mcpTestAdminToken, http.MethodDelete, "/api/v1/mcp-servers/"+serverID, "")
		if code != http.StatusConflict {
			t.Fatalf("DELETE referenced server = %d, want 409: %s", code, raw)
		}
		conflict := env["data"].(map[string]any)
		if len(conflict["botIDs"].([]any)) != 1 || conflict["botIDs"].([]any)[0] != string(bot.ID) {
			t.Fatalf("conflict botIDs mismatch: %s", raw)
		}
		if len(conflict["automationIDs"].([]any)) != 1 || conflict["automationIDs"].([]any)[0] != string(auto.ID) {
			t.Fatalf("conflict automationIDs mismatch: %s", raw)
		}
		if conflict["bots"].([]any)[0].(map[string]any)["name"] != "KB Bot" || conflict["automations"].([]any)[0].(map[string]any)["name"] != "KB Nightly Sync" {
			t.Fatalf("conflict reference details mismatch: %s", raw)
		}

		code, _, raw = doMCPReq(t, handler, mcpTestAdminToken, http.MethodDelete, "/api/v1/mcp-servers/"+serverID+"?force=true", "")
		if code != http.StatusOK {
			t.Fatalf("DELETE ?force=true = %d: %s", code, raw)
		}
		code, _, _ = doMCPReq(t, handler, mcpTestAdminToken, http.MethodGet, "/api/v1/mcp-servers/"+serverID, "")
		if code != http.StatusNotFound {
			t.Fatalf("GET after force delete = %d, want 404", code)
		}
		gotBot, err := store.Bot(ctx, bot.ID)
		if err != nil || len(gotBot.DecodeMCPBindings()) != 0 {
			t.Fatalf("bot bindings not stripped after force delete: %+v, %v", gotBot.DecodeMCPBindings(), err)
		}
		gotAuto, err := store.Automation(ctx, auto.ID)
		if err != nil || len(gotAuto.DecodeMCPBindings()) != 0 {
			t.Fatalf("automation bindings not stripped after force delete: %+v, %v", gotAuto.DecodeMCPBindings(), err)
		}
	})
}

func TestMCPHTTPDiscoverMagpie(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		httpSvc, _ := newMCPHTTPTestHarness(t, store)
		handler := httpSvc.Handler()

		const expectedKey = "magpie-local-api-key"
		var requireAuth atomic.Bool

		magpieSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v1":
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"name":"magpie","version":"0.9.4","mcp_hub":true}`))
			case "/v1/magpie/mcp":
				if requireAuth.Load() && r.Header.Get("Authorization") != "Bearer "+expectedKey {
					http.Error(w, "unauthorized", http.StatusUnauthorized)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{
					"servers": [
						{"slug": "obsidian", "name": "Obsidian Vault", "path": "/mcp/obsidian", "description": "Local vault"}
					],
					"signedIn": [
						{"slug": "feishu", "name": "Feishu Bitable", "path": "/mcp/feishu"}
					]
				}`))
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(magpieSrv.Close)

		existingSrv := model.MCPServer{
			ID:   base.NewMCPServerID(),
			Slug: "obsidian-existing",
			Name: "Existing Obsidian",
			URL:  magpieSrv.URL + "/mcp/obsidian",
			Mode: model.MCPServerModeOnDemand,
		}
		if err := store.CreateMCPServer(t.Context(), &existingSrv); err != nil {
			t.Fatal(err)
		}

		code, env, raw := doMCPReq(t, handler, mcpTestAdminToken, http.MethodPost, "/api/v1/mcp-servers/discover-magpie", fmt.Sprintf(`{"baseURL":%q}`, magpieSrv.URL))
		if code != http.StatusOK {
			t.Fatalf("POST /discover-magpie success = %d: %s", code, raw)
		}
		data := env["data"].(map[string]any)
		if data["found"] != true || data["version"] != "0.9.4" || data["mcpHub"] != true {
			t.Fatalf("unexpected discover-magpie metadata: %s", raw)
		}
		servers := data["servers"].([]any)
		if len(servers) != 1 || servers[0].(map[string]any)["existingServerID"] != string(existingSrv.ID) {
			t.Fatalf("expected obsidian server annotated with existingServerID: %s", raw)
		}
		signedIn := data["signedIn"].([]any)
		if len(signedIn) != 1 || signedIn[0].(map[string]any)["url"] != magpieSrv.URL+"/mcp/feishu" {
			t.Fatalf("unexpected signedIn endpoints: %s", raw)
		}
		hub := data["hub"].(map[string]any)
		wantHubURL := magpieSrv.URL + "/mcp/magpie/hub"
		if hub["url"] != wantHubURL || strings.Contains(hub["url"].(string), "?tools=on-demand") || hub["suggestedMode"] != "on_demand" {
			t.Fatalf("unexpected hub endpoint (must not append ?tools=on-demand): %s", raw)
		}

		requireAuth.Store(true)
		code, env, raw = doMCPReq(t, handler, mcpTestAdminToken, http.MethodPost, "/api/v1/mcp-servers/discover-magpie", fmt.Sprintf(`{"baseURL":%q}`, magpieSrv.URL))
		if code != http.StatusOK {
			t.Fatalf("POST /discover-magpie 401 = %d: %s", code, raw)
		}
		data = env["data"].(map[string]any)
		if data["found"] != true || data["requiresKey"] != true {
			t.Fatalf("expected found=true requiresKey=true on 401: %s", raw)
		}
		code, env, raw = doMCPReq(t, handler, mcpTestAdminToken, http.MethodPost, "/api/v1/mcp-servers/discover-magpie", fmt.Sprintf(`{"baseURL":%q,"apiKey":%q}`, magpieSrv.URL, expectedKey))
		if code != http.StatusOK || env["data"].(map[string]any)["found"] != true || env["data"].(map[string]any)["requiresKey"] != nil || len(env["data"].(map[string]any)["servers"].([]any)) != 1 {
			t.Fatalf("POST /discover-magpie with apiKey = %d: %s", code, raw)
		}

		deadSrv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		deadURL := deadSrv.URL
		deadSrv.Close()
		code, env, raw = doMCPReq(t, handler, mcpTestAdminToken, http.MethodPost, "/api/v1/mcp-servers/discover-magpie", fmt.Sprintf(`{"baseURL":%q}`, deadURL))
		if code != http.StatusOK {
			t.Fatalf("POST /discover-magpie unreachable = %d, want 200: %s", code, raw)
		}
		data = env["data"].(map[string]any)
		if data["found"] != false || data["baseURL"] != deadURL {
			t.Fatalf("expected found=false for unreachable gateway: %s", raw)
		}
	})
}
