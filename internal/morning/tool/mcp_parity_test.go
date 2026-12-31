package tool

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"testing"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/mcpclient"
	"github.com/vibeidle/morning/internal/morning/model"
	entityservice "github.com/vibeidle/morning/internal/morning/service/entity"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

type missingChannelLookup struct{}

func (missingChannelLookup) GetChannel(context.Context, string) (model.Channel, error) {
	return model.Channel{}, errors.ErrNotFound
}

func TestAdminAPIKeyParityEntityAndSession(t *testing.T) {
	t.Parallel()
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch, err := store.EnsureChannel(ctx, "discord", "admin-key-parity")
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{ChannelID: ch.ID, ID: "alice", Name: "Alice"}); err != nil {
			t.Fatal(err)
		}
		aliceURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "alice")

		adminKeyPrincipal := auth.NewAPIKeyPrincipal(auth.APIKeyGrant{
			ID:    "key_admin_parity",
			Admin: true,
		})
		accounts := &testAccounts{user: *adminKeyPrincipal}
		entities := entityservice.New(store)
		entries := EntityEntries(accounts, entities)
		getOp := findEntry(t, entries, "identity.get")
		annotateOp := findEntry(t, entries, "identity.annotate")

		callCtx := WithAccess(ctx, Access{
			Subject:     adminKeyPrincipal.Subject,
			Management:  true,
			ExecutionID: adminKeyPrincipal.Subject,
		})

		if _, err := getOp.Execute(callCtx, agenttool.ResolvedTool{}, jsontext.Value(`{"uri":"`+aliceURI+`"}`)); err != nil {
			t.Fatalf("admin APIKey identity.get failed: %v", err)
		}
		if _, err := annotateOp.Execute(callCtx, agenttool.ResolvedTool{}, jsontext.Value(`{"uri":"`+aliceURI+`","note":"vip"}`)); err != nil {
			t.Fatalf("admin APIKey identity.annotate failed: %v", err)
		}

		accounts.user = *auth.NewAPIKeyPrincipal(auth.APIKeyGrant{ID: "key_non_admin", AllChannels: true})
		if _, err := getOp.Execute(callCtx, agenttool.ResolvedTool{}, jsontext.Value(`{"uri":"`+aliceURI+`"}`)); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("non-admin APIKey identity.get err = %v, want ErrPermissionDenied", err)
		}
		accounts.user = auth.Principal{Subject: "link_peer", Kind: auth.InstanceLink, Admin: true}
		if _, err := getOp.Execute(callCtx, agenttool.ResolvedTool{}, jsontext.Value(`{"uri":"`+aliceURI+`"}`)); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("instance link identity.get err = %v, want ErrPermissionDenied", err)
		}

		a := Access{
			Subject:    adminKeyPrincipal.Subject,
			Management: true,
			principal:  adminKeyPrincipal,
		}
		if err := a.session(ctx, missingChannelLookup{}, model.SessionRef{ChannelID: ch.ID, SessionID: "s1"}); err != nil {
			t.Fatalf("admin APIKey Access.session failed: %v", err)
		}

		nonAdmin := auth.NewAPIKeyPrincipal(auth.APIKeyGrant{ID: "key_non_admin", AllChannels: true})
		nonAdminAccess := Access{Subject: nonAdmin.Subject, Management: true, principal: nonAdmin}
		if err := nonAdminAccess.session(ctx, missingChannelLookup{}, model.SessionRef{ChannelID: ch.ID, SessionID: "s1"}); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("non-admin APIKey Access.session err = %v, want ErrNotFound", err)
		}
	})
}

type stubMCPProvider struct {
	servers []MCPResolvedServer
}

func (stubMCPProvider) Bot(context.Context, base.BotID) (model.Bot, error) {
	return model.Bot{}, errors.ErrNotFound
}

func (stubMCPProvider) Automation(context.Context, base.TaskID) (model.Automation, error) {
	return model.Automation{}, errors.ErrNotFound
}

func (p stubMCPProvider) ListActiveServers(context.Context) ([]MCPResolvedServer, error) {
	return p.servers, nil
}

func (stubMCPProvider) CallTool(context.Context, base.MCPServerID, int64, string, jsontext.Value, mcpclient.CallMode) (mcpclient.CallToolResult, error) {
	return mcpclient.CallToolResult{Output: `{"ok":true}`}, nil
}

func (stubMCPProvider) ListResources(context.Context, base.MCPServerID, int64, string) (mcpclient.ListResourcesResult, error) {
	return mcpclient.ListResourcesResult{}, nil
}

func (stubMCPProvider) ListResourceTemplates(context.Context, base.MCPServerID, int64, string) (mcpclient.ListResourceTemplatesResult, error) {
	return mcpclient.ListResourceTemplatesResult{}, nil
}

func (stubMCPProvider) ReadResource(context.Context, base.MCPServerID, int64, string, mcpclient.CallMode) (mcpclient.CallToolResult, error) {
	return mcpclient.CallToolResult{}, nil
}

func TestBuiltinAliasCollisionAndCatalogNormalization(t *testing.T) {
	t.Parallel()
	noop := func(context.Context, agenttool.ResolvedTool, jsontext.Value) (string, error) {
		return `{"ok":true}`, nil
	}
	reg, err := agenttool.NewRegistry([]agenttool.Entry{
		{Definition: agenttool.ToolDefinition{ID: "message.search", Name: "Search messages", Description: "Search", ReadOnly: true, TimeoutSeconds: 10, InputSchema: jsontext.Value(`{"type":"object"}`)}, Execute: noop},
		{Definition: agenttool.ToolDefinition{ID: "local_agent.list", Name: "List local agents", Description: "List", ReadOnly: true, TimeoutSeconds: 10, InputSchema: jsontext.Value(`{"type":"object"}`)}, Execute: noop},
		{Definition: agenttool.ToolDefinition{ID: "pending_action.act", Name: "Act on pending action", Description: "Act", ReadOnly: false, TimeoutSeconds: 10, InputSchema: jsontext.Value(`{"type":"object"}`)}, Execute: noop},
		{Definition: agenttool.ToolDefinition{ID: "identity.relations.list", Name: "List relations", Description: "Relations", ReadOnly: true, TimeoutSeconds: 10, InputSchema: jsontext.Value(`{"type":"object"}`)}, Execute: noop},
	})
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	if err := reg.Register(agenttool.Entry{
		Definition: agenttool.ToolDefinition{ID: "message_search", Name: "Collision", Description: "Collision", ReadOnly: true, TimeoutSeconds: 10, InputSchema: jsontext.Value(`{"type":"object"}`)},
		Execute:    noop,
	}); err == nil {
		t.Fatal("expected alias collision error for message_search vs message.search")
	}

	for internal, wantAlias := range map[string]string{
		"message.search":          "message_search",
		"local_agent.list":        "local_agent_list",
		"pending_action.act":      "pending_action_act",
		"identity.relations.list": "identity_relations_list",
	} {
		gotAlias, ok := reg.BuiltinAlias(internal)
		if !ok || gotAlias != wantAlias {
			t.Fatalf("BuiltinAlias(%q) = (%q, %v), want (%q, true)", internal, gotAlias, ok, wantAlias)
		}
		if got := reg.NormalizeBuiltinName(wantAlias); got != internal {
			t.Fatalf("NormalizeBuiltinName(%q) = %q, want %q", wantAlias, got, internal)
		}
		if got := reg.NormalizeBuiltinName(internal); got != internal {
			t.Fatalf("NormalizeBuiltinName(%q) = %q, want exact %q", internal, got, internal)
		}
	}

	adminPrincipal := auth.NewAPIKeyPrincipal(auth.APIKeyGrant{ID: "key_admin", Admin: true})
	accounts := &testAccounts{user: *adminPrincipal}
	cat := NewCatalog(accounts, parityCatalogResources{reg}, reg, nil)
	ctx := WithAccess(t.Context(), Access{Subject: adminPrincipal.Subject, Management: true, ExecutionID: adminPrincipal.Subject})

	searchRes, err := cat.Search(ctx, model.ToolQuery{Names: []string{"local_agent_list", "pending_action_act"}})
	if err != nil {
		t.Fatalf("Catalog.Search underscore names: %v", err)
	}
	if len(searchRes.Items) != 2 || len(searchRes.Missing) != 0 {
		t.Fatalf("Catalog.Search underscore names = %+v, want 2 items and 0 missing", searchRes)
	}

	out, err := cat.Call(ctx, "local_agent_list", "", jsontext.Value(`{}`))
	if err != nil || out != `{"ok":true}` {
		t.Fatalf("Catalog.Call underscore alias = (%q, %v), want ok", out, err)
	}
	out, err = cat.Call(ctx, "local_agent.list", "", jsontext.Value(`{}`))
	if err != nil || out != `{"ok":true}` {
		t.Fatalf("Catalog.Call dotted internal name = (%q, %v), want ok", out, err)
	}
}

type parityCatalogResources struct {
	reg *agenttool.Registry
}

func (r parityCatalogResources) ResolveTool(_ context.Context, id base.ToolID) (agenttool.ResolvedTool, error) {
	return r.reg.Resolve(string(id), string(id), "", "", nil)
}

func (r parityCatalogResources) Tools(_ context.Context, page model.Page) ([]model.ToolResource, error) {
	defs := r.reg.Definitions()
	out := make([]model.ToolResource, 0, len(defs))
	for _, d := range defs {
		if !d.RequiresConfig && d.ID > page.After {
			out = append(out, model.ToolResource{
				Tool:           model.Tool{ID: base.ToolID(d.ID), Name: d.Name, Description: d.Description},
				Builtin:        true,
				Domain:         d.Domain,
				ReadOnly:       d.ReadOnly,
				ManagementOnly: d.ManagementOnly,
				InputSchema:    d.InputSchema,
				Kind:           d.Kind,
			})
		}
	}
	return out, nil
}

func TestExcludeExternalMCPBlocksScopeSearchAndCalls(t *testing.T) {
	t.Parallel()
	adminPrincipal := auth.NewAPIKeyPrincipal(auth.APIKeyGrant{ID: "key_admin_mcp", Admin: true})
	accounts := &testAccounts{user: *adminPrincipal}
	srvID := base.NewMCPServerID()
	provider := stubMCPProvider{
		servers: []MCPResolvedServer{
			{
				Server: model.MCPServer{
					ID:   srvID,
					Slug: "down",
					Name: "Downstream",
					Mode: model.MCPServerModeEnabled,
				},
				Snapshot: model.MCPSnapshot{
					ResourcesSupported: true,
					Tools: []model.MCPToolMeta{
						{Name: "ping", Description: "Ping downstream", InputSchema: jsontext.Value(`{"type":"object"}`)},
					},
				},
			},
		},
	}
	reg, err := agenttool.NewRegistry(MCPEntries(accounts, provider))
	if err != nil {
		t.Fatal(err)
	}
	cat := NewCatalog(accounts, parityCatalogResources{reg}, reg, nil)
	cat.SetMCP(provider)

	normalCtx := WithAccess(t.Context(), Access{Subject: adminPrincipal.Subject, Management: true, ExecutionID: adminPrincipal.Subject})
	normalScope, err := ResolveMCPScope(normalCtx, Access{Subject: adminPrincipal.Subject, Management: true, principal: adminPrincipal}, provider)
	if err != nil || len(normalScope.Servers) != 1 {
		t.Fatalf("normal ResolveMCPScope = (%+v, %v), want 1 server", normalScope, err)
	}

	excludedCtx := WithAccess(t.Context(), Access{
		Subject:            adminPrincipal.Subject,
		Management:         true,
		ExecutionID:        adminPrincipal.Subject,
		ExcludeExternalMCP: true,
	})
	excludedScope, err := ResolveMCPScope(excludedCtx, Access{
		Subject:            adminPrincipal.Subject,
		Management:         true,
		ExcludeExternalMCP: true,
		principal:          adminPrincipal,
	}, provider)
	if err != nil || len(excludedScope.Servers) != 0 || excludedScope.HasResourceAccess {
		t.Fatalf("excluded ResolveMCPScope = (%+v, %v), want empty scope", excludedScope, err)
	}

	searchRes, err := cat.Search(excludedCtx, model.ToolQuery{Q: "mcp"})
	if err != nil {
		t.Fatalf("excluded Search: %v", err)
	}
	if len(searchRes.Items) != 0 || len(searchRes.More) != 0 {
		t.Fatalf("excluded Search returned MCP tools: %+v", searchRes)
	}

	for _, name := range []string{"mcp.down.ping", "mcp.list", "mcp_list", "mcp.manage", "mcp_manage", "mcp.resource_list", "mcp_resource_list", "mcp.resource_read", "mcp_resource_read"} {
		if _, err := cat.Call(excludedCtx, name, "", jsontext.Value(`{}`)); err == nil {
			t.Fatalf("excluded Call(%q) succeeded, want error", name)
		}
	}
}

type customPrecedenceResources struct {
	reg        *agenttool.Registry
	customTool agenttool.ResolvedTool
	customRow  model.ToolResource
}

func (r customPrecedenceResources) ResolveTool(_ context.Context, id base.ToolID) (agenttool.ResolvedTool, error) {
	if r.reg.Contains(string(id)) {
		return r.reg.Resolve(string(id), string(id), "", "", nil)
	}
	if string(id) == r.customTool.ID {
		return r.customTool, nil
	}
	return agenttool.ResolvedTool{}, errors.ErrNotFound
}

func (r customPrecedenceResources) Tools(_ context.Context, page model.Page) ([]model.ToolResource, error) {
	out := []model.ToolResource{}
	for _, d := range r.reg.Definitions() {
		if !d.RequiresConfig && d.ID > page.After {
			out = append(out, model.ToolResource{
				Tool:           model.Tool{ID: base.ToolID(d.ID), Name: d.Name, Description: d.Description},
				Builtin:        true,
				Domain:         d.Domain,
				ReadOnly:       d.ReadOnly,
				ManagementOnly: d.ManagementOnly,
				InputSchema:    d.InputSchema,
				Kind:           d.Kind,
			})
		}
	}
	if r.customRow.Tool.ID != "" && string(r.customRow.Tool.ID) > page.After {
		out = append(out, r.customRow)
	}
	return out, nil
}

func TestExactCustomHTTPToolWinsOverBuiltinUnderscoreAlias(t *testing.T) {
	t.Parallel()
	reg, err := agenttool.NewRegistry([]agenttool.Entry{
		{
			Definition: agenttool.ToolDefinition{ID: "message.search", Name: "Search messages", Description: "Built-in", ReadOnly: true, TimeoutSeconds: 10, InputSchema: jsontext.Value(`{"type":"object"}`)},
			Execute: func(context.Context, agenttool.ResolvedTool, jsontext.Value) (string, error) {
				return `{"source":"builtin"}`, nil
			},
		},
		{
			Definition: agenttool.ToolDefinition{ID: "httptool", Name: "HTTP endpoint", Description: "Template", RequiresConfig: true, TimeoutSeconds: 10, ConfigSchema: jsontext.Value(`{"type":"object"}`)},
			Resolve: func(id, name, desc string, _ jsontext.Value) (agenttool.ResolvedTool, error) {
				return agenttool.ResolvedTool{ID: id, DefinitionID: "httptool", Name: name, Description: desc, InputSchema: jsontext.Value(`{"type":"object"}`), ReadOnly: true, TimeoutSeconds: 10}, nil
			},
			Execute: func(context.Context, agenttool.ResolvedTool, jsontext.Value) (string, error) {
				return `{"source":"custom_http"}`, nil
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	adminPrincipal := auth.NewAPIKeyPrincipal(auth.APIKeyGrant{ID: "key_admin_m2", Admin: true})
	accounts := &testAccounts{user: *adminPrincipal}
	resStore := customPrecedenceResources{
		reg: reg,
		customTool: agenttool.ResolvedTool{
			ID:             "message_search",
			DefinitionID:   "httptool",
			Name:           "Custom HTTP message_search",
			Description:    "Custom HTTP tool",
			InputSchema:    jsontext.Value(`{"type":"object"}`),
			ReadOnly:       true,
			TimeoutSeconds: 10,
			Config:         jsontext.Value(`{}`),
		},
		customRow: model.ToolResource{
			Tool:        model.Tool{ID: "message_search", Name: "Custom HTTP message_search", Description: "Custom HTTP tool"},
			Builtin:     false,
			ReadOnly:    true,
			InputSchema: jsontext.Value(`{"type":"object"}`),
		},
	}
	cat := NewCatalog(accounts, resStore, reg, nil)
	ctx := WithAccess(t.Context(), Access{Subject: adminPrincipal.Subject, Management: true, ExecutionID: adminPrincipal.Subject})

	searchRes, err := cat.Search(ctx, model.ToolQuery{Names: []string{"message_search"}})
	if err != nil {
		t.Fatalf("Catalog.Search(names=[message_search]): %v", err)
	}
	if len(searchRes.Items) != 1 || searchRes.Items[0].Name != "message_search" || searchRes.Items[0].Builtin {
		t.Fatalf("Catalog.Search(names=[message_search]) = %+v, want exact custom HTTP tool message_search", searchRes)
	}

	out, err := cat.Call(ctx, "message_search", "", jsontext.Value(`{}`))
	if err != nil || out != `{"source":"custom_http"}` {
		t.Fatalf("Catalog.Call(message_search) = (%q, %v), want custom_http", out, err)
	}

	outBuiltin, err := cat.Call(ctx, "message.search", "", jsontext.Value(`{}`))
	if err != nil || outBuiltin != `{"source":"builtin"}` {
		t.Fatalf("Catalog.Call(message.search) = (%q, %v), want builtin", outBuiltin, err)
	}
}

type stubToolResources struct {
	rows []model.ToolResource
}

func (s stubToolResources) Templates() []agenttool.ToolDefinition { return nil }

func (s stubToolResources) Tools(_ context.Context, page model.Page) ([]model.ToolResource, error) {
	limit, err := page.PageSize()
	if err != nil {
		return nil, err
	}
	out := []model.ToolResource{}
	for _, r := range s.rows {
		id := string(r.Tool.ID)
		if id > page.After && (page.Before == "" || id < page.Before) {
			out = append(out, r)
		}
	}
	if page.Before != "" {
		return out[max(0, len(out)-limit):], nil
	}
	return out[:min(len(out), limit)], nil
}

func (s stubToolResources) Tool(_ context.Context, id base.ToolID) (model.ToolResource, error) {
	for _, r := range s.rows {
		if r.Tool.ID == id {
			return r, nil
		}
	}
	return model.ToolResource{}, errors.ErrNotFound
}

func (stubToolResources) CreateTool(context.Context, *model.Tool) error { return nil }
func (stubToolResources) UpdateTool(context.Context, base.ToolID, *string, *string, *jsontext.Value) (model.Tool, error) {
	return model.Tool{}, nil
}
func (stubToolResources) DeleteTool(context.Context, base.ToolID) error { return nil }

func TestHTTPToolListExcludesMCPToolsWhenExcludeExternalMCP(t *testing.T) {
	t.Parallel()
	adminPrincipal := auth.NewAPIKeyPrincipal(auth.APIKeyGrant{ID: "key_admin_m3", Admin: true})
	accounts := &testAccounts{user: *adminPrincipal}
	resStore := stubToolResources{
		rows: []model.ToolResource{
			{Tool: model.Tool{ID: "doc.read", Name: "Read doc"}, Builtin: true, InputSchema: jsontext.Value(`{"type":"object"}`)},
			{Tool: model.Tool{ID: "mcp.list", Name: "List MCP"}, Builtin: true, InputSchema: jsontext.Value(`{"type":"object"}`)},
			{Tool: model.Tool{ID: "mcp.manage", Name: "Manage MCP"}, Builtin: true, InputSchema: jsontext.Value(`{"type":"object"}`)},
			{Tool: model.Tool{ID: "mcp.resource_read", Name: "Read MCP resource"}, Builtin: true, InputSchema: jsontext.Value(`{"type":"object"}`)},
			{Tool: model.Tool{ID: "message.search", Name: "Search messages"}, Builtin: true, InputSchema: jsontext.Value(`{"type":"object"}`)},
		},
	}
	listOp := findEntry(t, HTTPToolEntries(accounts, resStore), "httptool.list")

	excludedCtx := WithAccess(t.Context(), Access{
		Subject:            adminPrincipal.Subject,
		Management:         true,
		ExecutionID:        adminPrincipal.Subject,
		ExcludeExternalMCP: true,
	})

	for _, hiddenID := range []string{"mcp.list", "mcp.manage", "mcp.resource_read"} {
		if _, err := listOp.Execute(excludedCtx, agenttool.ResolvedTool{}, jsontext.Value(`{"toolID":"`+hiddenID+`"}`)); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("httptool.list toolID=%s under ExcludeExternalMCP err = %v, want ErrNotFound", hiddenID, err)
		}
	}

	var seen []string
	cursor := ""
	for {
		args := `{"limit":1}`
		if cursor != "" {
			args = `{"limit":1,"cursor":"` + cursor + `"}`
		}
		raw, err := listOp.Execute(excludedCtx, agenttool.ResolvedTool{}, jsontext.Value(args))
		if err != nil {
			t.Fatalf("httptool.list page failed: %v", err)
		}
		var pageResp struct {
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
			Pagination base.Pagination `json:"pagination"`
		}
		if err := json.Unmarshal([]byte(raw), &pageResp); err != nil {
			t.Fatalf("unmarshal httptool.list: %v", err)
		}
		for _, item := range pageResp.Items {
			seen = append(seen, item.ID)
		}
		if !pageResp.Pagination.HasMoreAfter {
			break
		}
		cursor = pageResp.Pagination.AfterCursor
	}
	if len(seen) != 2 || seen[0] != "doc.read" || seen[1] != "message.search" {
		t.Fatalf("httptool.list paginated items under ExcludeExternalMCP = %v, want [doc.read message.search]", seen)
	}

	normalCtx := WithAccess(t.Context(), Access{
		Subject:     adminPrincipal.Subject,
		Management:  true,
		ExecutionID: adminPrincipal.Subject,
	})
	if _, err := listOp.Execute(normalCtx, agenttool.ResolvedTool{}, jsontext.Value(`{"toolID":"mcp.resource_read"}`)); err != nil {
		t.Fatalf("httptool.list toolID=mcp.resource_read without ExcludeExternalMCP failed: %v", err)
	}
}

func TestCatalogSearchExactPrecedenceBeforeKindAndDomainFilter(t *testing.T) {
	t.Parallel()
	noop := func(context.Context, agenttool.ResolvedTool, jsontext.Value) (string, error) {
		return `{"ok":true}`, nil
	}
	reg, err := agenttool.NewRegistry([]agenttool.Entry{
		{
			Definition: agenttool.ToolDefinition{ID: "message.search", Domain: "message", Name: "Search messages", Description: "Built-in read-only", ReadOnly: true, TimeoutSeconds: 10, InputSchema: jsontext.Value(`{"type":"object"}`)},
			Execute:    noop,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	adminPrincipal := auth.NewAPIKeyPrincipal(auth.APIKeyGrant{ID: "key_admin_filter", Admin: true})
	accounts := &testAccounts{user: *adminPrincipal}
	resStore := customPrecedenceResources{
		reg: reg,
		customTool: agenttool.ResolvedTool{
			ID:             "message_search",
			DefinitionID:   "httptool",
			Name:           "Writable custom message_search",
			InputSchema:    jsontext.Value(`{"type":"object"}`),
			ReadOnly:       false,
			TimeoutSeconds: 10,
		},
		customRow: model.ToolResource{
			Tool:        model.Tool{ID: "message_search", Name: "Writable custom message_search", Description: "Custom writable HTTP tool"},
			Builtin:     false,
			Domain:      "",
			ReadOnly:    false,
			InputSchema: jsontext.Value(`{"type":"object"}`),
		},
	}
	cat := NewCatalog(accounts, resStore, reg, nil)
	ctx := WithAccess(t.Context(), Access{Subject: adminPrincipal.Subject, Management: true, ExecutionID: adminPrincipal.Subject})

	readFiltered, err := cat.Search(ctx, model.ToolQuery{Names: []string{"message_search"}, Kind: "read"})
	if err != nil {
		t.Fatalf("Search(names=[message_search], kind=read): %v", err)
	}
	if len(readFiltered.Items) != 0 || len(readFiltered.Missing) != 1 || readFiltered.Missing[0] != "message_search" {
		t.Fatalf("Search(names=[message_search], kind=read) = %+v, want empty items + missing=[message_search] (must not fall back to built-in message.search)", readFiltered)
	}

	domainFiltered, err := cat.Search(ctx, model.ToolQuery{Names: []string{"message_search"}, Domain: "message"})
	if err != nil {
		t.Fatalf("Search(names=[message_search], domain=message): %v", err)
	}
	if len(domainFiltered.Items) != 0 || len(domainFiltered.Missing) != 1 || domainFiltered.Missing[0] != "message_search" {
		t.Fatalf("Search(names=[message_search], domain=message) = %+v, want empty items + missing=[message_search]", domainFiltered)
	}

	writeFiltered, err := cat.Search(ctx, model.ToolQuery{Names: []string{"message_search"}, Kind: "write"})
	if err != nil {
		t.Fatalf("Search(names=[message_search], kind=write): %v", err)
	}
	if len(writeFiltered.Items) != 1 || writeFiltered.Items[0].Name != "message_search" || writeFiltered.Items[0].Builtin {
		t.Fatalf("Search(names=[message_search], kind=write) = %+v, want custom message_search", writeFiltered)
	}

	builtinExact, err := cat.Search(ctx, model.ToolQuery{Names: []string{"message.search"}, Kind: "read"})
	if err != nil {
		t.Fatalf("Search(names=[message.search], kind=read): %v", err)
	}
	if len(builtinExact.Items) != 1 || builtinExact.Items[0].Name != "message.search" || !builtinExact.Items[0].Builtin {
		t.Fatalf("Search(names=[message.search], kind=read) = %+v, want built-in message.search", builtinExact)
	}
}
