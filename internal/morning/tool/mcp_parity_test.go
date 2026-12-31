package tool

import (
	"context"
	"encoding/json/jsontext"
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
