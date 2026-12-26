package tool

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	stderrors "errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/mcpclient"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

type fakeMCPProvider struct {
	servers     []MCPResolvedServer
	bots        map[base.BotID]model.Bot
	automations map[base.TaskID]model.Automation

	callFn     func(ctx context.Context, serverID base.MCPServerID, expectedConfigVersion int64, toolName string, args jsontext.Value, mode mcpclient.CallMode) (mcpclient.CallToolResult, error)
	listResFn  func(ctx context.Context, serverID base.MCPServerID, expectedConfigVersion int64, cursor string) (mcpclient.ListResourcesResult, error)
	listTmplFn func(ctx context.Context, serverID base.MCPServerID, expectedConfigVersion int64, cursor string) (mcpclient.ListResourceTemplatesResult, error)
	readResFn  func(ctx context.Context, serverID base.MCPServerID, expectedConfigVersion int64, uri string, mode mcpclient.CallMode) (mcpclient.CallToolResult, error)
}

func (f *fakeMCPProvider) Bot(_ context.Context, id base.BotID) (model.Bot, error) {
	if b, ok := f.bots[id]; ok {
		return b, nil
	}
	return model.Bot{}, errors.ErrNotFound
}

func (f *fakeMCPProvider) Automation(_ context.Context, id base.TaskID) (model.Automation, error) {
	if a, ok := f.automations[id]; ok {
		return a, nil
	}
	return model.Automation{}, errors.ErrNotFound
}

func (f *fakeMCPProvider) ListActiveServers(_ context.Context) ([]MCPResolvedServer, error) {
	out := make([]MCPResolvedServer, 0, len(f.servers))
	for _, s := range f.servers {
		if s.Server.Mode != model.MCPServerModeDisabled {
			out = append(out, s)
		}
	}
	return out, nil
}

func (f *fakeMCPProvider) CallTool(ctx context.Context, serverID base.MCPServerID, expectedConfigVersion int64, toolName string, args jsontext.Value, mode mcpclient.CallMode) (mcpclient.CallToolResult, error) {
	if f.callFn != nil {
		return f.callFn(ctx, serverID, expectedConfigVersion, toolName, args, mode)
	}
	return mcpclient.CallToolResult{Output: `{"ok":true}`}, nil
}

func (f *fakeMCPProvider) ListResources(ctx context.Context, serverID base.MCPServerID, expectedConfigVersion int64, cursor string) (mcpclient.ListResourcesResult, error) {
	if f.listResFn != nil {
		return f.listResFn(ctx, serverID, expectedConfigVersion, cursor)
	}
	return mcpclient.ListResourcesResult{
		Resources: []mcpclient.ResourceMeta{{URI: "kb://doc/1", Name: "Doc 1"}},
	}, nil
}

func (f *fakeMCPProvider) ListResourceTemplates(ctx context.Context, serverID base.MCPServerID, expectedConfigVersion int64, cursor string) (mcpclient.ListResourceTemplatesResult, error) {
	if f.listTmplFn != nil {
		return f.listTmplFn(ctx, serverID, expectedConfigVersion, cursor)
	}
	return mcpclient.ListResourceTemplatesResult{
		ResourceTemplates: []mcpclient.ResourceTemplateMeta{{URITemplate: "kb://doc/{id}", Name: "Doc"}},
	}, nil
}

func (f *fakeMCPProvider) ReadResource(ctx context.Context, serverID base.MCPServerID, expectedConfigVersion int64, uri string, mode mcpclient.CallMode) (mcpclient.CallToolResult, error) {
	if f.readResFn != nil {
		return f.readResFn(ctx, serverID, expectedConfigVersion, uri, mode)
	}
	if mode == mcpclient.CallModeScript {
		return mcpclient.CallToolResult{Output: `{"uri":"` + uri + `","items":[{"uri":"` + uri + `","kind":"text","text":"body","sizeBytes":4}]}`}, nil
	}
	return mcpclient.CallToolResult{Output: "body"}, nil
}

func encodeBindingsJSON(t *testing.T, bindings []model.MCPBinding) sqltype.JSON {
	t.Helper()
	b, err := sqltype.EncodeJSON(bindings)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

type fakeAccounts struct {
	principal *auth.Principal
}

func (f fakeAccounts) Get(_ context.Context, _ string) (*auth.Principal, error) {
	return f.principal, nil
}

type registryCatalogResources struct {
	reg *agenttool.Registry
}

func (r registryCatalogResources) Tools(_ context.Context, page model.Page) ([]model.ToolResource, error) {
	defs := r.reg.Definitions()
	slices.SortFunc(defs, func(a, b agenttool.ToolDefinition) int { return strings.Compare(a.ID, b.ID) })
	out := make([]model.ToolResource, 0, len(defs))
	for _, d := range defs {
		if page.After != "" && d.ID <= page.After {
			continue
		}
		out = append(out, model.ToolResource{
			Tool:           model.Tool{ID: base.ToolID(d.ID), Description: d.Description},
			Domain:         d.Domain,
			Builtin:        true,
			ManagementOnly: d.ManagementOnly,
			ReadOnly:       d.ReadOnly,
			InputSchema:    d.InputSchema,
		})
	}
	return out, nil
}

func (r registryCatalogResources) ResolveTool(_ context.Context, id base.ToolID) (agenttool.ResolvedTool, error) {
	return r.reg.Resolve(string(id), string(id), "", "", nil)
}

func newTestMCPCatalog(t *testing.T, provider MCPProvider, extraEntries ...agenttool.Entry) *Catalog {
	t.Helper()
	reg, err := agenttool.NewRegistry(nil)
	if err != nil {
		t.Fatal(err)
	}
	accounts := fakeAccounts{principal: &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}}
	cat := NewCatalog(accounts, registryCatalogResources{reg: reg}, reg, nil)
	cat.SetMCP(provider)
	if err := reg.Register(MCPEntries(accounts, provider)...); err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(cat.Entries()...); err != nil {
		t.Fatal(err)
	}
	if len(extraEntries) > 0 {
		if err := reg.Register(extraEntries...); err != nil {
			t.Fatal(err)
		}
	}
	return cat
}

func sampleKBProvider(t *testing.T) (*fakeMCPProvider, base.MCPServerID, base.BotID, base.BotID, base.BotID, base.TaskID) {
	t.Helper()
	kbID := base.NewMCPServerID()
	botAllID := base.NewBotID()
	botPartialID := base.NewBotID()
	botUnboundID := base.NewBotID()
	autoID := base.NewTaskID()

	p := &fakeMCPProvider{
		servers: []MCPResolvedServer{
			{
				Server: model.MCPServer{
					ID:          kbID,
					Slug:        "kb",
					Name:        "Knowledge Base",
					Description: "Company docs",
					URL:         "https://kb.example.com/mcp",
					Mode:        model.MCPServerModeOnDemand,
				},
				Snapshot: model.MCPSnapshot{
					ProtocolVersion:    "2025-11-25",
					Instructions:       "Use kb_search before editing.",
					ResourcesSupported: true,
					Tools: []model.MCPToolMeta{
						{Name: "kb_search", Description: "Search KB", InputSchema: jsontext.Value(`{"type":"object"}`)},
						{Name: "doc_write", Description: "Write KB doc", InputSchema: jsontext.Value(`{"type":"object"}`)},
						{Name: "danger_op", Description: "Dangerous op", InputSchema: jsontext.Value(`{"type":"object"}`)},
					},
				},
				ToolModes: map[string]string{
					"kb_search": model.MCPServerModeEnabled,
					"danger_op": model.MCPServerModeDisabled,
				},
			},
		},
		bots: map[base.BotID]model.Bot{
			botAllID: {
				ID:          botAllID,
				Name:        "Bot All",
				Enabled:     true,
				MCPBindings: encodeBindingsJSON(t, []model.MCPBinding{{ServerID: kbID, AllTools: true}}),
			},
			botPartialID: {
				ID:          botPartialID,
				Name:        "Bot Partial",
				Enabled:     true,
				MCPBindings: encodeBindingsJSON(t, []model.MCPBinding{{ServerID: kbID, Tools: []string{"kb_search"}}}),
			},
			botUnboundID: {
				ID:      botUnboundID,
				Name:    "Bot Unbound",
				Enabled: true,
			},
		},
		automations: map[base.TaskID]model.Automation{
			autoID: {
				ID:          autoID,
				Name:        "Auto Doc Write",
				MCPBindings: encodeBindingsJSON(t, []model.MCPBinding{{ServerID: kbID, Tools: []string{"doc_write"}}}),
			},
		},
	}
	return p, kbID, botAllID, botPartialID, botUnboundID, autoID
}

func adminAccess(a Access) Access {
	a.Subject = auth.LocalAdmin
	a.Management = true
	a.principal = &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}
	return a
}

func toolNames(srv *MCPScopedServer) []string {
	if srv == nil {
		return nil
	}
	out := make([]string, len(srv.Tools))
	for i, t := range srv.Tools {
		out[i] = t.Name
	}
	return out
}

func TestResolveMCPScopeInheritanceBindingsM1IntersectionAndPlugins(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, kbID, botAllID, botPartialID, botUnboundID, autoID := sampleKBProvider(t)

	scope, err := ResolveMCPScope(ctx, adminAccess(Access{ChatSessionID: "chat_1"}), p)
	if err != nil {
		t.Fatal(err)
	}
	kb := scope.BySlug["kb"]
	if !slices.Equal(toolNames(kb), []string{"kb_search", "doc_write"}) || !kb.CanReadResources || !scope.HasResourceAccess {
		t.Fatalf("unbound chat scope = tools:%v res:%v", toolNames(kb), kb != nil && kb.CanReadResources)
	}

	scope, err = ResolveMCPScope(ctx, adminAccess(Access{}), p)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(toolNames(scope.BySlug["kb"]), []string{"kb_search", "doc_write"}) || !scope.HasResourceAccess {
		t.Fatalf("admin API scope = tools:%v res:%v", toolNames(scope.BySlug["kb"]), scope.HasResourceAccess)
	}

	scope, err = ResolveMCPScope(ctx, adminAccess(Access{ChatSessionID: "chat_b", BotID: botUnboundID}), p)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(toolNames(scope.BySlug["kb"]), []string{"kb_search"}) || scope.HasResourceAccess {
		t.Fatalf("unbound bot scope = tools:%v res:%v", toolNames(scope.BySlug["kb"]), scope.HasResourceAccess)
	}

	scope, err = ResolveMCPScope(ctx, adminAccess(Access{ChatSessionID: "chat_all", BotID: botAllID}), p)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(toolNames(scope.BySlug["kb"]), []string{"kb_search", "doc_write"}) || !scope.BySlug["kb"].CanReadResources {
		t.Fatalf("allTools bot scope = tools:%v res:%v", toolNames(scope.BySlug["kb"]), scope.HasResourceAccess)
	}

	scope, err = ResolveMCPScope(ctx, adminAccess(Access{ChatSessionID: "chat_p", BotID: botPartialID}), p)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(toolNames(scope.BySlug["kb"]), []string{"kb_search"}) || scope.HasResourceAccess {
		t.Fatalf("partial bot scope = tools:%v res:%v", toolNames(scope.BySlug["kb"]), scope.HasResourceAccess)
	}

	scope, err = ResolveMCPScope(ctx, adminAccess(Access{RunID: base.NewRunID()}), p)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(toolNames(scope.BySlug["kb"]), []string{"kb_search"}) || scope.HasResourceAccess {
		t.Fatalf("identity-less background Run leaked on_demand! tools=%v res=%v", toolNames(scope.BySlug["kb"]), scope.HasResourceAccess)
	}

	runCtx := WithBackgroundGovernance(ctx, RunPolicy{AutomationID: autoID, BotID: botPartialID, PermissionMode: model.ChatPermissionStandard})
	scope, err = ResolveMCPScope(runCtx, adminAccess(Access{RunID: base.NewRunID(), AutomationID: autoID, BotID: botPartialID}), p)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(toolNames(scope.BySlug["kb"]), []string{"kb_search", "doc_write"}) || scope.HasResourceAccess {
		t.Fatalf("automation union scope = tools:%v res:%v", toolNames(scope.BySlug["kb"]), scope.HasResourceAccess)
	}

	nestedCtx := WithRunPolicy(ctx, RunPolicy{BotID: botAllID})
	nestedCtx = WithRunPolicy(nestedCtx, RunPolicy{BotID: botPartialID})
	scope, err = ResolveMCPScope(nestedCtx, adminAccess(Access{ChatSessionID: "chat_nested"}), p)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(toolNames(scope.BySlug["kb"]), []string{"kb_search"}) || scope.HasResourceAccess {
		t.Fatalf("nested RunPolicy intersection failed: tools=%v res=%v", toolNames(scope.BySlug["kb"]), scope.HasResourceAccess)
	}

	pluginGuardCtx := WithPluginCallGuard(ctx, func(context.Context, string, bool) error { return nil })
	scope, _ = ResolveMCPScope(pluginGuardCtx, adminAccess(Access{}), p)
	if len(scope.Servers) != 0 {
		t.Fatalf("pluginCallGuard context must have empty MCP scope, got %+v", scope.Servers)
	}
	pluginFnCtx := WithPluginFunctionContext(ctx)
	scope, _ = ResolveMCPScope(pluginFnCtx, adminAccess(Access{}), p)
	if len(scope.Servers) != 0 {
		t.Fatalf("plugin function context must have empty MCP scope, got %+v", scope.Servers)
	}
	pluginPolicyCtx := WithBackgroundGovernance(ctx, RunPolicy{OwnerPlugin: "todo", PermissionMode: model.ChatPermissionFullAccess})
	scope, _ = ResolveMCPScope(pluginPolicyCtx, adminAccess(Access{}), p)
	if len(scope.Servers) != 0 {
		t.Fatalf("plugin-owned RunPolicy must have empty MCP scope, got %+v", scope.Servers)
	}
	nonAdmin := Access{Subject: "key_1", principal: &auth.Principal{Subject: "key_1", Kind: auth.APIKey}}
	scope, _ = ResolveMCPScope(ctx, nonAdmin, p)
	if len(scope.Servers) != 0 {
		t.Fatalf("non-admin must have empty MCP scope")
	}
	viewer := adminAccess(Access{})
	viewer.viewerCallable = true
	scope, _ = ResolveMCPScope(ctx, viewer, p)
	if len(scope.Servers) != 0 {
		t.Fatalf("viewerCallable must have empty MCP scope")
	}

	p.servers[0].Server.Mode = model.MCPServerModeDisabled
	scope, err = ResolveMCPScope(ctx, adminAccess(Access{}), p)
	if err != nil {
		t.Fatal(err)
	}
	if len(scope.Servers) != 0 || scope.HasResourceAccess {
		t.Fatalf("disabled parent server must hide all tools including child enabled overrides, got %+v", scope.Servers)
	}
	_ = kbID
}

type stubBots struct {
	Bots
	updated atomic.Int32
}

func (s *stubBots) Update(_ context.Context, id base.BotID, _ model.BotChanges) (model.Bot, error) {
	s.updated.Add(1)
	return model.Bot{ID: id, Name: "Updated"}, nil
}

func (s *stubBots) AutomationCount(_ context.Context, _ base.BotID) (int64, error) { return 0, nil }

type stubAutomations struct {
	Automations
	updated atomic.Int32
}

func (s *stubAutomations) Update(_ context.Context, _ string, id base.TaskID, _ model.AutomationChanges) (model.Automation, error) {
	s.updated.Add(1)
	return model.Automation{ID: id, Name: "Updated"}, nil
}

func TestM2WriteProtectionBlocksMCPBindingsFromBotsAndBackgroundRuns(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	accounts := fakeAccounts{principal: &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}}
	bots := &stubBots{}
	autos := &stubAutomations{}

	reg, err := agenttool.NewRegistry(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(BotEntries(accounts, bots)...); err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(AutomationEntries(accounts, autos, nil)...); err != nil {
		t.Fatal(err)
	}
	cat := NewCatalog(accounts, registryCatalogResources{reg: reg}, reg, nil)

	botID := base.NewBotID()
	autoID := base.NewTaskID()
	srvID := base.NewMCPServerID()

	botBindArgs, _ := json.Marshal(map[string]any{
		"op":          "update",
		"botID":       botID,
		"mcpBindings": []model.MCPBinding{{ServerID: srvID, AllTools: true}},
	})
	autoBindArgs, _ := json.Marshal(map[string]any{
		"op":           "update",
		"automationID": autoID,
		"mcpBindings":  []model.MCPBinding{{ServerID: srvID, AllTools: true}},
	})

	bgBotCtx := WithAccess(ctx, Access{Subject: auth.LocalAdmin, Management: true, RunID: base.NewRunID(), BotID: botID})
	bgBotCtx = WithBackgroundGovernance(bgBotCtx, RunPolicy{BotID: botID, PermissionMode: model.ChatPermissionFullAccess})

	if _, err := cat.Call(bgBotCtx, "bot.save", "", botBindArgs); !agenttool.IsPolicyDenial(err) {
		t.Fatalf("full_access background bot writing bot.save mcpBindings = %v, want agenttool.Deny", err)
	}
	if _, err := cat.Call(bgBotCtx, "automation.save", "", autoBindArgs); !agenttool.IsPolicyDenial(err) {
		t.Fatalf("full_access background bot writing automation.save mcpBindings = %v, want agenttool.Deny", err)
	}
	if bots.updated.Load() != 0 || autos.updated.Load() != 0 {
		t.Fatal("denied mcpBindings mutations must not reach Bot/Automation services")
	}

	boundChatCtx := WithAccess(ctx, Access{Subject: auth.LocalAdmin, Management: true, ChatSessionID: "chat_bound", BotID: botID})
	boundChatCtx = WithChatGovernance(boundChatCtx, func(context.Context) string { return model.ChatPermissionFullAccess }, &RunPolicy{BotID: botID})
	if _, err := cat.Call(boundChatCtx, "bot.save", "", botBindArgs); !agenttool.IsPolicyDenial(err) {
		t.Fatalf("bound Bot chat writing mcpBindings = %v, want agenttool.Deny", err)
	}

	nameOnlyArgs, _ := json.Marshal(map[string]any{"op": "update", "botID": botID, "name": "Renamed"})
	if _, err := cat.Call(bgBotCtx, "bot.save", "", nameOnlyArgs); err != nil {
		t.Fatalf("full_access background bot updating name without mcpBindings should succeed: %v", err)
	}

	adminAPICtx := WithAccess(ctx, Access{Subject: auth.LocalAdmin, Management: true})
	if _, err := cat.Call(adminAPICtx, "bot.save", "", botBindArgs); err != nil {
		t.Fatalf("direct Admin API writing bot.save mcpBindings: %v", err)
	}
	if _, err := cat.Call(adminAPICtx, "automation.save", "", autoBindArgs); err != nil {
		t.Fatalf("direct Admin API writing automation.save mcpBindings: %v", err)
	}
}

func TestM3PermissionsApprovalCardExecuteAndTrial(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	if isChatApprovableLeafTool("mcp.kb.doc_write") {
		t.Fatal("M3: isChatApprovableLeafTool must return false for MCP Server tools")
	}
	if !isChatApprovableLeafTool("bot.save") {
		t.Fatal("existing non-allowlisted write tools must remain chat-approvable")
	}
	if err := CheckChatPermission(model.ChatPermissionReadOnly, "mcp.kb.doc_write", false); !agenttool.IsPolicyDenial(err) {
		t.Fatalf("read_only must deny MCP server tool, got %v", err)
	}
	if err := CheckChatPermission(model.ChatPermissionStandard, "mcp.kb.doc_write", false); err != nil {
		t.Fatalf("standard must allow MCP server tool, got %v", err)
	}
	if err := CheckChatPermission(model.ChatPermissionFullAccess, "mcp.kb.doc_write", false); err != nil {
		t.Fatalf("full_access must allow MCP server tool, got %v", err)
	}
	if got := BackgroundPermissionDecision(model.ChatPermissionReadOnly, "mcp.kb.doc_write", false); got != BackgroundDecisionDeny {
		t.Fatalf("bg read_only = %v, want deny", got)
	}
	if got := BackgroundPermissionDecision(model.ChatPermissionStandard, "mcp.kb.doc_write", false); got != BackgroundDecisionAllow {
		t.Fatalf("bg standard = %v, want allow", got)
	}
	if got := BackgroundPermissionDecision(model.ChatPermissionFullAccess, "mcp.kb.doc_write", false); got != BackgroundDecisionAllow {
		t.Fatalf("bg full_access = %v, want allow", got)
	}

	p, _, _, _, _, autoID := sampleKBProvider(t)
	var remoteCalls atomic.Int32
	p.callFn = func(_ context.Context, _ base.MCPServerID, _ int64, _ string, _ jsontext.Value, _ mcpclient.CallMode) (mcpclient.CallToolResult, error) {
		remoteCalls.Add(1)
		return mcpclient.CallToolResult{Output: `{"written":true}`}, nil
	}
	cat := newTestMCPCatalog(t, p)

	chatStdCtx := WithAccess(ctx, Access{Subject: auth.LocalAdmin, Management: true, ChatSessionID: "chat_std"})
	chatStdCtx = WithChatGovernance(chatStdCtx, func(context.Context) string { return model.ChatPermissionStandard }, nil)

	out, err := cat.Call(chatStdCtx, "mcp.kb.doc_write", "", jsontext.Value(`{}`))
	if err != nil || out != `{"written":true}` {
		t.Fatalf("standard chat call mcp.kb.doc_write = %q, %v", out, err)
	}
	rtCtx, _, err := cat.RuntimeContext(chatStdCtx)
	if err != nil {
		t.Fatal(err)
	}
	out, err = cat.Call(rtCtx, "mcp.kb.doc_write", "", jsontext.Value(`{}`))
	if err != nil || out != `{"written":true}` {
		t.Fatalf("standard chat execute-script call mcp.kb.doc_write = %q, %v", out, err)
	}

	chatROCtx := WithAccess(ctx, Access{Subject: auth.LocalAdmin, Management: true, ChatSessionID: "chat_ro"})
	chatROCtx = WithChatGovernance(chatROCtx, func(context.Context) string { return model.ChatPermissionReadOnly }, nil)
	if _, err := cat.Call(chatROCtx, "mcp.kb.doc_write", "", jsontext.Value(`{}`)); !agenttool.IsPolicyDenial(err) {
		t.Fatalf("read_only chat call mcp.kb.doc_write = %v, want policy denial", err)
	}

	remoteCalls.Store(0)
	recorder := &TrialRecorder{}
	trialCtx := WithAccess(ctx, Access{Subject: auth.LocalAdmin, Management: true, RunID: base.NewRunID(), AutomationID: autoID})
	trialCtx = WithBackgroundGovernance(trialCtx, RunPolicy{
		AutomationID:   autoID,
		PermissionMode: model.ChatPermissionStandard,
		DryRun:         true,
		DryRunRecorder: recorder,
	})
	trialOut, err := cat.Call(trialCtx, "mcp.kb.doc_write", "", jsontext.Value(`{"x":1}`))
	if err != nil || !strings.Contains(trialOut, `"dryRun":true`) {
		t.Fatalf("trial call = %q, %v", trialOut, err)
	}
	if remoteCalls.Load() != 0 {
		t.Fatalf("trial must not send remote tools/call, got %d", remoteCalls.Load())
	}
	if actions := recorder.Actions(); len(actions) != 1 || actions[0].Tool != "mcp.kb.doc_write" {
		t.Fatalf("expected ProposedAction for mcp.kb.doc_write, got %+v", actions)
	}

	realRunCtx := WithAccess(ctx, Access{Subject: auth.LocalAdmin, Management: true, RunID: base.NewRunID(), AutomationID: autoID})
	realRunCtx = WithBackgroundGovernance(realRunCtx, RunPolicy{
		AutomationID:   autoID,
		PermissionMode: model.ChatPermissionStandard,
	})
	if _, err := cat.Call(realRunCtx, "mcp.kb.doc_write", "", jsontext.Value(`{"x":1}`)); err != nil {
		t.Fatalf("standard background Automation call failed: %v", err)
	}
	if remoteCalls.Load() != 1 {
		t.Fatalf("expected 1 remote call in non-trial Automation, got %d", remoteCalls.Load())
	}
}

func TestCatalogVisibilityCapabilityMapAndBuiltinMCPTools(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, _, botAllID, botPartialID, _, _ := sampleKBProvider(t)
	cat := newTestMCPCatalog(t, p)

	adminCtx := WithAccess(ctx, Access{Subject: auth.LocalAdmin, Management: true, ChatSessionID: "chat_1"})
	capMap, err := cat.CapabilityMap(adminCtx)
	if err != nil {
		t.Fatal(err)
	}
	if len(capMap.MCP) != 1 || capMap.MCP[0].Slug != "kb" || capMap.MCP[0].ToolCount != 2 || !capMap.MCP[0].HasResources {
		t.Fatalf("unexpected CapabilityMap.MCP: %+v", capMap.MCP)
	}

	searchRes, err := cat.Search(adminCtx, model.ToolQuery{Domain: "mcp"})
	if err != nil {
		t.Fatal(err)
	}
	foundNames := map[string]bool{}
	for _, it := range searchRes.Items {
		foundNames[it.Name] = true
	}
	for _, m := range searchRes.More {
		foundNames[m.Name] = true
	}
	for _, want := range []string{"mcp.list", "mcp.resource_list", "mcp.resource_templates", "mcp.resource_read", "mcp.kb.kb_search", "mcp.kb.doc_write"} {
		if !foundNames[want] {
			t.Errorf("expected %q in admin Search(domain=mcp), got %v", want, foundNames)
		}
	}
	if foundNames["mcp.kb.danger_op"] {
		t.Error("disabled danger_op must not appear in Search")
	}

	resolved, err := cat.Resolve(adminCtx, "mcp.kb.doc_write")
	if err != nil {
		t.Fatal(err)
	}
	if resolved.TimeoutSeconds != MCPResolvedToolTimeoutSeconds || resolved.ReadOnly || resolved.DefinitionID != "mcp" {
		t.Fatalf("unexpected resolved MCP tool: %+v", resolved)
	}

	partialCtx := WithAccess(ctx, Access{Subject: auth.LocalAdmin, Management: true, ChatSessionID: "chat_p", BotID: botPartialID})
	partialSearch, err := cat.Search(partialCtx, model.ToolQuery{Domain: "mcp"})
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range partialSearch.Items {
		if isMCPResourceBuiltin(it.Name) {
			t.Fatalf("mcp.resource_* must be hidden when caller has no resource access, saw %q", it.Name)
		}
	}
	if _, err := cat.Call(partialCtx, "mcp.resource_list", "", jsontext.Value(`{"server":"kb"}`)); !errors.Is(err, errors.ErrPermissionDenied) {
		t.Fatalf("partial bot calling mcp.resource_list = %v, want ErrPermissionDenied", err)
	}

	listDetailOut, err := cat.Call(adminCtx, "mcp.list", "", jsontext.Value(`{"server":"kb"}`))
	if err != nil {
		t.Fatalf("mcp.list(server=kb): %v", err)
	}
	var detail struct {
		Instructions string   `json:"instructions"`
		Tools        []string `json:"tools"`
	}
	if err := json.Unmarshal([]byte(listDetailOut), &detail); err != nil {
		t.Fatal(err)
	}
	if detail.Instructions != "Use kb_search before editing." || !slices.Equal(detail.Tools, []string{"mcp.kb.kb_search", "mcp.kb.doc_write"}) {
		t.Fatalf("unexpected mcp.list detail: %+v", detail)
	}

	allCtx := WithAccess(ctx, Access{Subject: auth.LocalAdmin, Management: true, ChatSessionID: "chat_all", BotID: botAllID})
	if out, err := cat.Call(allCtx, "mcp.resource_list", "", jsontext.Value(`{"server":"kb"}`)); err != nil || !strings.Contains(out, "kb://doc/1") {
		t.Fatalf("mcp.resource_list = %q, %v", out, err)
	}
	if out, err := cat.Call(allCtx, "mcp.resource_read", "", jsontext.Value(`{"server":"kb","uri":"kb://doc/1"}`)); err != nil || out != "body" {
		t.Fatalf("mcp.resource_read (model mode) = %q, %v (want raw unquoted body)", out, err)
	}
	rtAllCtx, _, err := cat.RuntimeContext(allCtx)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := cat.Call(rtAllCtx, "mcp.resource_read", "", jsontext.Value(`{"server":"kb","uri":"kb://doc/1"}`)); err != nil || !strings.HasPrefix(out, `{"uri":"kb://doc/1"`) {
		t.Fatalf("mcp.resource_read (script mode) = %q, %v (want valid JSON)", out, err)
	}
}

func TestM5M7B8PreDispatchUnknownOutcomeTruncationAndModelToolCallMode(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	// Spin up a real go-sdk MCP server to test real Manager error types, truncation, and IsError behavior through Catalog!
	var modeSwitch atomic.Int32 // 0 = large output, 1 = IsError, 2 = 500 error (unknown outcome)
	srv := mcp.NewServer(&mcp.Implementation{Name: "real-mcp", Version: "1.0"}, nil)
	srv.AddTool(&mcp.Tool{
		Name:        "op",
		InputSchema: map[string]any{"type": "object"},
	}, func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		switch modeSwitch.Load() {
		case 0:
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: strings.Repeat("Z", 40*1024)}},
			}, nil
		case 1:
			return &mcp.CallToolResult{
				IsError: true,
				Content: []mcp.Content{&mcp.TextContent{Text: "row 6 failed"}},
			}, nil
		default:
			return &mcp.CallToolResult{}, nil
		}
	})
	baseHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if modeSwitch.Load() == 2 && r.Method == http.MethodPost && r.Header.Get("Mcp-Session-Id") != "" {
			http.Error(w, "boom 500", http.StatusInternalServerError)
			return
		}
		baseHandler.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)

	closedTS := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	deadURL := closedTS.URL
	closedTS.Close()

	mgr := mcpclient.NewManager(mcpclient.ManagerOptions{Version: "test"})
	t.Cleanup(func() { _ = mgr.Close() })

	liveID := base.NewMCPServerID()
	deadID := base.NewMCPServerID()
	specByID := map[base.MCPServerID]mcpclient.ServerSpec{
		liveID: {ServerID: string(liveID), ConfigVersion: 1, URL: ts.URL, TimeoutSeconds: 10},
		deadID: {ServerID: string(deadID), ConfigVersion: 1, URL: deadURL, TimeoutSeconds: 10},
	}

	p := &fakeMCPProvider{
		servers: []MCPResolvedServer{
			{
				Server:   model.MCPServer{ID: liveID, Slug: "live", Name: "Live", URL: ts.URL, Mode: model.MCPServerModeEnabled},
				Snapshot: model.MCPSnapshot{Tools: []model.MCPToolMeta{{Name: "op", InputSchema: jsontext.Value(`{"type":"object"}`)}}},
			},
			{
				Server:   model.MCPServer{ID: deadID, Slug: "dead", Name: "Dead", URL: deadURL, Mode: model.MCPServerModeEnabled},
				Snapshot: model.MCPSnapshot{Tools: []model.MCPToolMeta{{Name: "op", InputSchema: jsontext.Value(`{"type":"object"}`)}}},
			},
		},
		callFn: func(c context.Context, serverID base.MCPServerID, _ int64, toolName string, _ jsontext.Value, mode mcpclient.CallMode) (mcpclient.CallToolResult, error) {
			return mgr.CallTool(c, specByID[serverID], toolName, map[string]any{}, mode)
		},
	}
	cat := newTestMCPCatalog(t, p)
	baseCtx := WithAccess(ctx, Access{Subject: auth.LocalAdmin, Management: true, ChatSessionID: "chat_m5"})

	preCtx, cursor := agenttool.TrackWrite(baseCtx)
	preCtx, meta := WithMCPCallMeta(preCtx)
	_, err := cat.Call(preCtx, "mcp.dead.op", "", jsontext.Value(`{}`))
	if !agenttool.IsPreDispatchError(err) || !errors.Is(err, errors.ErrUnavailable) {
		t.Fatalf("dead server err = %v, want PreDispatchError(Unavailable)", err)
	}
	if !cursor.BeforeWrite() {
		t.Fatal("M5: pre-dispatch failure must NOT mark write started")
	}
	if meta.Outcome != "" {
		t.Fatalf("pre-dispatch failure must not set Outcome=unknown, got %q", meta.Outcome)
	}

	modeSwitch.Store(0)
	modelCtx, meta := WithMCPCallMeta(baseCtx)
	out, err := cat.Call(modelCtx, "mcp.live.op", "", jsontext.Value(`{}`))
	if err != nil {
		t.Fatalf("CallModeModel large output err: %v", err)
	}
	if len(out) > mcpclient.MaxModelOutputBytes || meta.TruncatedBytes <= 0 {
		t.Fatalf("expected <=20KiB truncation with meta.TruncatedBytes>0, got len=%d truncated=%d", len(out), meta.TruncatedBytes)
	}

	rtCtx, _, err := cat.RuntimeContext(baseCtx)
	if err != nil {
		t.Fatal(err)
	}
	scriptCtx, meta := WithMCPCallMeta(rtCtx)
	scriptOut, err := cat.Call(scriptCtx, "mcp.live.op", "", jsontext.Value(`{}`))
	if err != nil {
		t.Fatalf("CallModeScript large output err: %v", err)
	}
	if len(scriptOut) < 40*1024 || meta.TruncatedBytes != 0 {
		t.Fatalf("script morning.call must return full untruncated JSON, got len=%d truncated=%d", len(scriptOut), meta.TruncatedBytes)
	}
	var scriptObj struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal([]byte(scriptOut), &scriptObj); err != nil || len(scriptObj.Text) != 40*1024 {
		t.Fatalf("script output is not valid full JSON: err=%v len=%d", err, len(scriptObj.Text))
	}

	agentRunCtx, meta := WithMCPCallMeta(WithModelToolCallMode(rtCtx))
	agentRunOut, err := cat.Call(agentRunCtx, "mcp.live.op", "", jsontext.Value(`{}`))
	if err != nil {
		t.Fatalf("WithModelToolCallMode err: %v", err)
	}
	if len(agentRunOut) > mcpclient.MaxModelOutputBytes || meta.TruncatedBytes <= 0 {
		t.Fatalf("M7: agentHost.Execute (WithModelToolCallMode) must truncate <=20KiB, got len=%d truncated=%d", len(agentRunOut), meta.TruncatedBytes)
	}

	modeSwitch.Store(1)
	errScriptOut, err := cat.Call(rtCtx, "mcp.live.op", "", jsontext.Value(`{}`))
	if err != nil || !strings.Contains(errScriptOut, `"isError":true`) || !strings.Contains(errScriptOut, `row 6 failed`) {
		t.Fatalf("M5: CallModeScript IsError = %q, %v", errScriptOut, err)
	}

	isErrCtx, cursor := agenttool.TrackWrite(baseCtx)
	isErrCtx, meta = WithMCPCallMeta(isErrCtx)
	_, err = cat.Call(isErrCtx, "mcp.live.op", "", jsontext.Value(`{}`))
	if !errors.Is(err, errors.ErrUpstream) || agenttool.IsCorrectable(err) {
		t.Fatalf("M5: CallModeModel IsError = %v, want non-correctable ErrUpstream", err)
	}
	if cursor.BeforeWrite() {
		t.Fatal("M5: IsError after dispatch must mark write started")
	}
	if meta.Outcome != "" {
		t.Fatalf("business IsError must not set Outcome=unknown, got %q", meta.Outcome)
	}

	modeSwitch.Store(2)
	unkCtx, cursor := agenttool.TrackWrite(baseCtx)
	unkCtx, meta = WithMCPCallMeta(unkCtx)
	_, err = cat.Call(unkCtx, "mcp.live.op", "", jsontext.Value(`{}`))
	if !errors.Is(err, errors.ErrUpstream) || agenttool.IsCorrectable(err) {
		t.Fatalf("M5: 500 after POST = %v, want non-correctable ErrUpstream", err)
	}
	if cursor.BeforeWrite() {
		t.Fatal("M5: 500 after POST must mark write started")
	}
	if meta.Outcome != "unknown" {
		t.Fatalf("B-8: expected meta.Outcome=unknown, got %q", meta.Outcome)
	}
}

func TestM1NoBotAutomationRunDoesNotInheritUpdatedBotID(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, _, botAllID, _, _, _ := sampleKBProvider(t)

	noBotAutoID := base.NewTaskID()
	p.automations[noBotAutoID] = model.Automation{
		ID:   noBotAutoID,
		Name: "Auto Without Bot",
	}

	origRunID := base.NewRunID()
	origRunPolicy := RunPolicy{
		RunID:          origRunID,
		AutomationID:   noBotAutoID,
		PermissionMode: model.ChatPermissionStandard,
		IsBackground:   true,
	}
	origRunCtx := WithBackgroundGovernance(ctx, origRunPolicy)
	origAccess := adminAccess(Access{
		RunID:        origRunID,
		AutomationID: noBotAutoID,
	})

	scopeBefore, err := ResolveMCPScope(origRunCtx, origAccess, p)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(toolNames(scopeBefore.BySlug["kb"]), []string{"kb_search"}) || scopeBefore.HasResourceAccess {
		t.Fatalf("initial no-bot Run scope = tools:%v res:%v, want only enabled kb_search and no resources", toolNames(scopeBefore.BySlug["kb"]), scopeBefore.HasResourceAccess)
	}

	updatedAuto := p.automations[noBotAutoID]
	updatedAuto.BotID = botAllID
	p.automations[noBotAutoID] = updatedAuto

	scopeStillRunning, err := ResolveMCPScope(origRunCtx, origAccess, p)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(toolNames(scopeStillRunning.BySlug["kb"]), []string{"kb_search"}) || scopeStillRunning.HasResourceAccess {
		t.Fatalf("M1 violation: in-flight no-bot Run inherited newly attached Bot B! tools=%v res=%v", toolNames(scopeStillRunning.BySlug["kb"]), scopeStillRunning.HasResourceAccess)
	}

	newRunID := base.NewRunID()
	newRunPolicy := RunPolicy{
		RunID:          newRunID,
		AutomationID:   noBotAutoID,
		BotID:          botAllID,
		PermissionMode: model.ChatPermissionStandard,
		IsBackground:   true,
	}
	newRunCtx := WithBackgroundGovernance(ctx, newRunPolicy)
	newAccess := adminAccess(Access{
		RunID:        newRunID,
		AutomationID: noBotAutoID,
		BotID:        botAllID,
	})
	scopeNewRun, err := ResolveMCPScope(newRunCtx, newAccess, p)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(toolNames(scopeNewRun.BySlug["kb"]), []string{"kb_search", "doc_write"}) || !scopeNewRun.HasResourceAccess || !scopeNewRun.BySlug["kb"].CanReadResources {
		t.Fatalf("new Run with frozen Bot B should see Bot B tools & resources, got tools=%v res=%v", toolNames(scopeNewRun.BySlug["kb"]), scopeNewRun.HasResourceAccess)
	}
}

func TestM5ResourceListAndTemplatesTruncateInModelModeAndStayCompleteInScriptMode(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, _, _, _, _, _ := sampleKBProvider(t)

	const itemCount = 16
	longDesc := strings.Repeat("D", 2*1024)
	bigResources := make([]mcpclient.ResourceMeta, 0, itemCount)
	bigTemplates := make([]mcpclient.ResourceTemplateMeta, 0, itemCount)
	for i := range itemCount {
		idx := string(rune('a' + i))
		bigResources = append(bigResources, mcpclient.ResourceMeta{
			URI:         "kb://doc/" + idx,
			Name:        "Doc " + idx,
			Description: longDesc,
		})
		bigTemplates = append(bigTemplates, mcpclient.ResourceTemplateMeta{
			URITemplate: "kb://tmpl/" + idx + "/{id}",
			Name:        "Template " + idx,
			Description: longDesc,
		})
	}
	p.listResFn = func(_ context.Context, _ base.MCPServerID, _ int64, _ string) (mcpclient.ListResourcesResult, error) {
		return mcpclient.ListResourcesResult{
			Resources:  bigResources,
			NextCursor: "cursor-page-2",
		}, nil
	}
	p.listTmplFn = func(_ context.Context, _ base.MCPServerID, _ int64, _ string) (mcpclient.ListResourceTemplatesResult, error) {
		return mcpclient.ListResourceTemplatesResult{
			ResourceTemplates: bigTemplates,
			NextCursor:        "tmpl-cursor-2",
		}, nil
	}

	cat := newTestMCPCatalog(t, p)
	adminCtx := WithAccess(ctx, Access{Subject: auth.LocalAdmin, Management: true, ChatSessionID: "chat_m5_res"})
	rtCtx, _, err := cat.RuntimeContext(adminCtx)
	if err != nil {
		t.Fatal(err)
	}

	modelResCtx, modelResMeta := WithMCPCallMeta(adminCtx)
	modelListOut, err := cat.Call(modelResCtx, "mcp.resource_list", "", jsontext.Value(`{"server":"kb"}`))
	if err != nil {
		t.Fatalf("mcp.resource_list (model): %v", err)
	}
	if len(modelListOut) > mcpclient.MaxModelOutputBytes || modelResMeta.TruncatedBytes <= 0 {
		t.Fatalf("M5: mcp.resource_list (model) len=%d truncated=%d, want <=%d and >0", len(modelListOut), modelResMeta.TruncatedBytes, mcpclient.MaxModelOutputBytes)
	}
	if !strings.Contains(modelListOut, "[truncated ") {
		t.Fatalf("M5: mcp.resource_list (model) missing truncation marker")
	}

	scriptResCtx, scriptResMeta := WithMCPCallMeta(rtCtx)
	scriptListOut, err := cat.Call(scriptResCtx, "mcp.resource_list", "", jsontext.Value(`{"server":"kb"}`))
	if err != nil {
		t.Fatalf("mcp.resource_list (script): %v", err)
	}
	if scriptResMeta.TruncatedBytes != 0 || !jsontext.Value(scriptListOut).IsValid() {
		t.Fatalf("M5: mcp.resource_list (script) truncated=%d validJSON=%v", scriptResMeta.TruncatedBytes, jsontext.Value(scriptListOut).IsValid())
	}
	var decodedRes mcpclient.ListResourcesResult
	if err := json.Unmarshal([]byte(scriptListOut), &decodedRes); err != nil {
		t.Fatalf("unmarshal script resource_list: %v", err)
	}
	if len(decodedRes.Resources) != itemCount || decodedRes.NextCursor != "cursor-page-2" {
		t.Fatalf("M5: script resource_list count=%d cursor=%q, want %d and cursor-page-2", len(decodedRes.Resources), decodedRes.NextCursor, itemCount)
	}

	modelTmplCtx, modelTmplMeta := WithMCPCallMeta(adminCtx)
	modelTmplOut, err := cat.Call(modelTmplCtx, "mcp.resource_templates", "", jsontext.Value(`{"server":"kb"}`))
	if err != nil {
		t.Fatalf("mcp.resource_templates (model): %v", err)
	}
	if len(modelTmplOut) > mcpclient.MaxModelOutputBytes || modelTmplMeta.TruncatedBytes <= 0 {
		t.Fatalf("M5: mcp.resource_templates (model) len=%d truncated=%d, want <=%d and >0", len(modelTmplOut), modelTmplMeta.TruncatedBytes, mcpclient.MaxModelOutputBytes)
	}
	if !strings.Contains(modelTmplOut, "[truncated ") {
		t.Fatalf("M5: mcp.resource_templates (model) missing truncation marker")
	}

	scriptTmplCtx, scriptTmplMeta := WithMCPCallMeta(rtCtx)
	scriptTmplOut, err := cat.Call(scriptTmplCtx, "mcp.resource_templates", "", jsontext.Value(`{"server":"kb"}`))
	if err != nil {
		t.Fatalf("mcp.resource_templates (script): %v", err)
	}
	if scriptTmplMeta.TruncatedBytes != 0 || !jsontext.Value(scriptTmplOut).IsValid() {
		t.Fatalf("M5: mcp.resource_templates (script) truncated=%d validJSON=%v", scriptTmplMeta.TruncatedBytes, jsontext.Value(scriptTmplOut).IsValid())
	}
	var decodedTmpl mcpclient.ListResourceTemplatesResult
	if err := json.Unmarshal([]byte(scriptTmplOut), &decodedTmpl); err != nil {
		t.Fatalf("unmarshal script resource_templates: %v", err)
	}
	if len(decodedTmpl.ResourceTemplates) != itemCount || decodedTmpl.NextCursor != "tmpl-cursor-2" {
		t.Fatalf("M5: script resource_templates count=%d cursor=%q, want %d and tmpl-cursor-2", len(decodedTmpl.ResourceTemplates), decodedTmpl.NextCursor, itemCount)
	}
}

type fakeApprovalSecretStore struct {
	data map[string]string
}

func (s *fakeApprovalSecretStore) PutApprovalSecret(_ context.Context, id, payloadJSON string) error {
	if s.data == nil {
		s.data = map[string]string{}
	}
	s.data[id] = payloadJSON
	return nil
}

func (s *fakeApprovalSecretStore) GetApprovalSecret(_ context.Context, id string) (string, error) {
	v, ok := s.data[id]
	if !ok {
		return "", errors.ErrNotFound
	}
	return v, nil
}

func (s *fakeApprovalSecretStore) DeleteApprovalSecret(_ context.Context, id string) error {
	delete(s.data, id)
	return nil
}

type fakeMCPAdminProvider struct {
	fakeMCPProvider
	allServers  map[base.MCPServerID]MCPServerDetail
	rawHeaders  map[base.MCPServerID]map[string]string
	syncCalls   map[base.MCPServerID]int
	syncErrMsg  string
	probeFn     func(ctx context.Context, in MCPServerProbeInput) (mcpclient.ProbeResult, error)
	magpieFn    func(ctx context.Context, baseURL, apiKey string) (mcpclient.MagpieDiscoverResult, error)
	createErrFn func(in MCPServerCreateInput) error
}

func newFakeMCPAdminProvider(t *testing.T) (*fakeMCPAdminProvider, base.MCPServerID, base.MCPServerID) {
	t.Helper()
	baseP, kbID, botAllID, _, _, autoID := sampleKBProvider(t)
	disabledID := base.NewMCPServerID()
	p := &fakeMCPAdminProvider{
		fakeMCPProvider: *baseP,
		allServers:      map[base.MCPServerID]MCPServerDetail{},
		rawHeaders:      map[base.MCPServerID]map[string]string{},
		syncCalls:       map[base.MCPServerID]int{},
	}
	kbHeaders := map[string]string{"Authorization": "Bearer kb-orig-secret", "X-Tenant": "tenant-alpha"}
	p.rawHeaders[kbID] = maps.Clone(kbHeaders)
	p.allServers[kbID] = MCPServerDetail{
		ID:                 kbID,
		Slug:               "kb",
		Name:               "Knowledge Base",
		Description:        "Company docs",
		URL:                "https://kb.example.com/mcp",
		Mode:               model.MCPServerModeOnDemand,
		Headers:            model.MaskMCPHeaders(kbHeaders),
		TimeoutSeconds:     60,
		ConfigVersion:      1,
		ToolCount:          3,
		OnDemandToolCount:  1,
		ToolOverrideCount:  2,
		ResourcesSupported: true,
		ReferenceCount:     2,
		Instructions:       "Use kb_search before editing.",
		ToolModes: map[string]string{
			"kb_search": model.MCPServerModeEnabled,
			"danger_op": model.MCPServerModeDisabled,
		},
		Tools: []MCPServerToolView{
			{Name: "kb_search", Description: "Search KB", InputSchema: jsontext.Value(`{"type":"object","properties":{"q":{"type":"string"}}}`), EffectiveMode: model.MCPServerModeEnabled, OverrideMode: model.MCPServerModeEnabled},
			{Name: "doc_write", Description: "Write KB doc", InputSchema: jsontext.Value(`{"type":"object"}`), EffectiveMode: model.MCPServerModeOnDemand},
			{Name: "danger_op", Description: "Dangerous op", InputSchema: jsontext.Value(`{"type":"object"}`), EffectiveMode: model.MCPServerModeDisabled, OverrideMode: model.MCPServerModeDisabled},
		},
		Bots:        []model.MCPBindingReference{{ID: string(botAllID), Name: "Bot All", AllTools: true}},
		Automations: []model.MCPBindingReference{{ID: string(autoID), Name: "Auto Doc Write", Tools: []string{"doc_write"}}},
	}
	p.allServers[disabledID] = MCPServerDetail{
		ID:             disabledID,
		Slug:           "broken",
		Name:           "Broken Server",
		URL:            "https://broken.example.com/mcp",
		Mode:           model.MCPServerModeDisabled,
		Headers:        map[string]string{},
		TimeoutSeconds: 60,
		ConfigVersion:  1,
		LastError:      "connection refused",
		ToolModes:      map[string]string{},
		Tools:          []MCPServerToolView{},
	}
	return p, kbID, disabledID
}

func (f *fakeMCPAdminProvider) ResolveServerID(_ context.Context, ref string) (base.MCPServerID, error) {
	ref = strings.TrimSpace(ref)
	if srv, ok := f.allServers[base.MCPServerID(ref)]; ok {
		return srv.ID, nil
	}
	for id, srv := range f.allServers {
		if srv.Slug == ref {
			return id, nil
		}
	}
	return "", errors.ErrNotFound.Newf("MCP server %q not found.", ref)
}

func (f *fakeMCPAdminProvider) List(_ context.Context) ([]MCPServerView, error) {
	out := make([]MCPServerView, 0, len(f.allServers))
	for _, d := range f.allServers {
		out = append(out, d.MCPServerView)
	}
	slices.SortFunc(out, func(a, b MCPServerView) int { return strings.Compare(a.Slug, b.Slug) })
	return out, nil
}

func (f *fakeMCPAdminProvider) Get(_ context.Context, id base.MCPServerID) (MCPServerDetail, error) {
	d, ok := f.allServers[id]
	if !ok {
		return MCPServerDetail{}, errors.ErrNotFound.New("MCP server not found.")
	}
	d.ToolModes = maps.Clone(d.ToolModes)
	d.Headers = maps.Clone(d.Headers)
	return d, nil
}

func (f *fakeMCPAdminProvider) Create(_ context.Context, in MCPServerCreateInput, syncNow bool) (MCPServerDetail, error) {
	if f.createErrFn != nil {
		if err := f.createErrFn(in); err != nil {
			return MCPServerDetail{}, err
		}
	}
	for _, existing := range f.allServers {
		if existing.Slug == in.Slug {
			return MCPServerDetail{}, errors.ErrConflict.New("An MCP server with this slug already exists.")
		}
	}
	if err := model.ValidateMCPURL(in.URL); err != nil {
		return MCPServerDetail{}, err
	}
	if err := model.ValidateMCPHeaders(in.Headers); err != nil {
		return MCPServerDetail{}, err
	}
	mode := in.Mode
	if mode == "" {
		mode = model.MCPServerModeOnDemand
	}
	timeout := in.TimeoutSeconds
	if timeout == 0 {
		timeout = model.MCPServerDefaultTimeoutSeconds
	}
	id := base.NewMCPServerID()
	f.rawHeaders[id] = maps.Clone(in.Headers)
	detail := MCPServerDetail{
		ID:             id,
		Slug:           in.Slug,
		Name:           in.Name,
		Description:    in.Description,
		URL:            in.URL,
		Mode:           mode,
		Headers:        model.MaskMCPHeaders(in.Headers),
		TimeoutSeconds: timeout,
		ConfigVersion:  1,
		ToolModes:      maps.Clone(in.ToolModes),
		Tools:          []MCPServerToolView{},
	}
	if syncNow {
		f.syncCalls[id]++
		if f.syncErrMsg != "" {
			detail.LastError = f.syncErrMsg
		} else {
			detail.LastSyncedAt = time.Now()
			detail.ToolCount = 1
			detail.Tools = []MCPServerToolView{{Name: "ping", Description: "Ping", EffectiveMode: mode}}
		}
	}
	f.allServers[id] = detail
	return detail, nil
}

func (f *fakeMCPAdminProvider) Update(ctx context.Context, id base.MCPServerID, changes model.MCPServerChanges) (MCPServerDetail, error) {
	res, err := f.UpdateWithDiff(ctx, id, changes)
	if err != nil {
		return MCPServerDetail{}, err
	}
	return res.Detail, nil
}

func (f *fakeMCPAdminProvider) UpdateWithDiff(_ context.Context, id base.MCPServerID, changes model.MCPServerChanges) (MCPServerUpdateResult, error) {
	d, ok := f.allServers[id]
	if !ok {
		return MCPServerUpdateResult{}, errors.ErrNotFound.New("MCP server not found.")
	}
	if err := model.ValidateMCPServerChanges(changes); err != nil {
		return MCPServerUpdateResult{}, err
	}
	beforeMode := d.Mode
	beforeToolModes := maps.Clone(d.ToolModes)
	beforeLastSyncedAt := d.LastSyncedAt
	beforeLastError := d.LastError
	beforeHeaders := maps.Clone(f.rawHeaders[id])

	finalMode := d.Mode
	if changes.Mode != nil {
		finalMode = *changes.Mode
	}
	if changes.RejectIfDisabled && finalMode == model.MCPServerModeDisabled {
		return MCPServerUpdateResult{}, errors.ErrInvalidArgument.New("Cannot sync a disabled MCP server; set mode to enabled or on_demand first.")
	}

	if changes.Name != nil {
		d.Name = strings.TrimSpace(*changes.Name)
	}
	if changes.Description != nil {
		d.Description = *changes.Description
	}
	if changes.Mode != nil {
		d.Mode = *changes.Mode
	}
	if changes.ToolModes != nil {
		d.ToolModes = maps.Clone(*changes.ToolModes)
		d.ToolOverrideCount = len(d.ToolModes)
	} else if changes.ToolModePatch != nil {
		if d.ToolModes == nil {
			d.ToolModes = map[string]string{}
		}
		for k, v := range *changes.ToolModePatch {
			if v == model.MCPToolModeInherit {
				delete(d.ToolModes, k)
			} else {
				d.ToolModes[k] = v
			}
		}
		d.ToolOverrideCount = len(d.ToolModes)
	}
	urlChanged := false
	if changes.URL != nil && strings.TrimSpace(*changes.URL) != d.URL {
		urlChanged = true
		d.URL = strings.TrimSpace(*changes.URL)
	}
	existingHeaders := f.rawHeaders[id]
	if changes.Headers != nil {
		merged, err := model.MergeMCPHeaders(existingHeaders, *changes.Headers, urlChanged)
		if err != nil {
			return MCPServerUpdateResult{}, err
		}
		f.rawHeaders[id] = merged
		d.Headers = model.MaskMCPHeaders(merged)
	} else if urlChanged {
		for _, v := range existingHeaders {
			if v != "" {
				return MCPServerUpdateResult{}, errors.ErrInvalidArgument.New("Existing headers must be re-entered or cleared when changing the MCP server URL.")
			}
		}
	}
	headersChanged := !maps.Equal(beforeHeaders, f.rawHeaders[id])
	if changes.TimeoutSeconds != nil {
		d.TimeoutSeconds = *changes.TimeoutSeconds
	}
	d.ConfigVersion++
	f.allServers[id] = d
	return MCPServerUpdateResult{
		Detail:             d,
		BeforeMode:         beforeMode,
		AfterMode:          d.Mode,
		BeforeToolModes:    beforeToolModes,
		AfterToolModes:     maps.Clone(d.ToolModes),
		BeforeLastSyncedAt: beforeLastSyncedAt,
		BeforeLastError:    beforeLastError,
		URLChanged:         urlChanged,
		HeadersChanged:     headersChanged,
	}, nil
}

func (f *fakeMCPAdminProvider) Sync(_ context.Context, id base.MCPServerID) (MCPServerDetail, error) {
	d, ok := f.allServers[id]
	if !ok {
		return MCPServerDetail{}, errors.ErrNotFound.New("MCP server not found.")
	}
	f.syncCalls[id]++
	if f.syncErrMsg != "" {
		d.LastError = f.syncErrMsg
	} else {
		d.LastError = ""
		d.LastSyncedAt = time.Now()
	}
	f.allServers[id] = d
	return d, nil
}

func (f *fakeMCPAdminProvider) SyncIfEnabled(ctx context.Context, id base.MCPServerID) (MCPServerDetail, bool, error) {
	d, ok := f.allServers[id]
	if !ok {
		return MCPServerDetail{}, false, errors.ErrNotFound.New("MCP server not found.")
	}
	if d.Mode == model.MCPServerModeDisabled {
		return d, false, nil
	}
	synced, err := f.Sync(ctx, id)
	if err != nil {
		return MCPServerDetail{}, false, err
	}
	return synced, true, nil
}

func (f *fakeMCPAdminProvider) ServerTextRedactor(_ context.Context, id base.MCPServerID) func(string) string {
	d, ok := f.allServers[id]
	if !ok {
		return nil
	}
	return mcpclient.NewMetadataSecretRedactor(d.URL, f.rawHeaders[id]).Redact
}

func (f *fakeMCPAdminProvider) Delete(_ context.Context, id base.MCPServerID, force bool) ([]model.MCPBindingReference, []model.MCPBindingReference, error) {
	d, ok := f.allServers[id]
	if !ok {
		return nil, nil, errors.ErrNotFound.New("MCP server not found.")
	}
	if !force && (len(d.Bots) > 0 || len(d.Automations) > 0) {
		return d.Bots, d.Automations, errors.ErrConflict.New("MCP server is still referenced.")
	}
	delete(f.allServers, id)
	delete(f.rawHeaders, id)
	return d.Bots, d.Automations, nil
}

func (f *fakeMCPAdminProvider) Probe(ctx context.Context, in MCPServerProbeInput) (mcpclient.ProbeResult, error) {
	if f.probeFn != nil {
		return f.probeFn(ctx, in)
	}
	return mcpclient.ProbeResult{
		OK:        true,
		LatencyMs: 12,
		Snapshot: mcpclient.Snapshot{
			ProtocolVersion:    "2025-11-25",
			ServerName:         "probed",
			ServerVersion:      "1.0",
			ResourcesSupported: true,
			Tools: []mcpclient.ToolMeta{
				{Name: "echo", Title: "Echo", Description: "Echo text", InputSchema: jsontext.Value(`{"type":"object","properties":{"big":{"type":"string"}}}`)},
			},
		},
	}, nil
}

func (f *fakeMCPAdminProvider) DiscoverMagpie(ctx context.Context, baseURL, apiKey string) (mcpclient.MagpieDiscoverResult, error) {
	if f.magpieFn != nil {
		return f.magpieFn(ctx, baseURL, apiKey)
	}
	return mcpclient.MagpieDiscoverResult{
		Found:   true,
		BaseURL: baseURL,
		Version: "0.2.0",
		MCPHub:  true,
		Servers: []mcpclient.MagpieEndpoint{{Kind: "server", Slug: "linear", Name: "Linear", URL: baseURL + "/mcp/linear", SuggestedMode: "on_demand"}},
	}, nil
}

func TestSecretIsolationAndRedactionHeadersAndKeys(t *testing.T) {
	t.Parallel()

	rawArgs := jsontext.Value(`{` +
		`"op":"create",` +
		`"slug":"kb",` +
		`"name":"KB",` +
		`"url":"https://mcp.example.invalid/mcp",` +
		`"headers":{"Authorization":"Bearer sk-live-abcdef","X-API-Key":"sec2","X-Tenant":"tenant-long-sec3","X-Env":"prod","X-Num":42,"Empty":""},` +
		`"toolModes":{"get_access_token":"enabled","rotate_api_key":"disabled"},` +
		`"apiKey":"magpie-sec4"` +
		`}`)

	sanitized, secretsJSON, hasSecrets, err := IsolateSensitiveArgs(rawArgs)
	if err != nil || !hasSecrets {
		t.Fatalf("IsolateSensitiveArgs = (hasSecrets=%v, err=%v), want true, nil", hasSecrets, err)
	}
	for _, secret := range []string{"sk-live-abcdef", "sec2", "tenant-long-sec3", "prod", "42", "magpie-sec4"} {
		if strings.Contains(string(sanitized), secret) {
			t.Fatalf("sanitized leaked %q: %s", secret, sanitized)
		}
	}
	var sanObj struct {
		APIKey    string            `json:"apiKey"`
		Headers   map[string]string `json:"headers"`
		ToolModes map[string]string `json:"toolModes"`
	}
	if err := json.Unmarshal(sanitized, &sanObj); err != nil {
		t.Fatalf("unmarshal sanitized: %v", err)
	}
	if sanObj.APIKey != "[REDACTED]" {
		t.Fatalf("sanitized apiKey = %q, want [REDACTED]", sanObj.APIKey)
	}
	wantHeaders := map[string]string{
		"Authorization": "[REDACTED]",
		"X-API-Key":     "[REDACTED]",
		"X-Tenant":      "[REDACTED]",
		"X-Env":         "[REDACTED]",
		"X-Num":         "[REDACTED]",
		"Empty":         "",
	}
	if !maps.Equal(sanObj.Headers, wantHeaders) {
		t.Fatalf("sanitized headers = %#v, want %#v", sanObj.Headers, wantHeaders)
	}
	if sanObj.ToolModes["get_access_token"] != "enabled" || sanObj.ToolModes["rotate_api_key"] != "disabled" {
		t.Fatalf("toolModes exception failed: %#v", sanObj.ToolModes)
	}

	var secMap map[string]jsontext.Value
	if err := json.Unmarshal(secretsJSON, &secMap); err != nil {
		t.Fatalf("unmarshal secretsJSON: %v", err)
	}
	for _, ptr := range []string{"/apiKey", "/headers/Authorization", "/headers/X-API-Key", "/headers/X-Tenant", "/headers/X-Env", "/headers/X-Num"} {
		if _, ok := secMap[ptr]; !ok {
			t.Fatalf("secretsJSON missing pointer %q: %s", ptr, secretsJSON)
		}
	}
	if _, leaked := secMap["/toolModes/get_access_token"]; leaked {
		t.Fatalf("toolModes literal must not be isolated into secretsJSON: %s", secretsJSON)
	}

	restored, err := RestoreSensitiveArgs(sanitized, secretsJSON)
	if err != nil {
		t.Fatalf("RestoreSensitiveArgs: %v", err)
	}
	if !strings.Contains(string(restored), `"X-Env":"prod"`) || !strings.Contains(string(restored), `"X-Num":42`) || !strings.Contains(string(restored), `"Authorization":"Bearer sk-live-abcdef"`) {
		t.Fatalf("RestoreSensitiveArgs mismatch: %s", restored)
	}

	extracted := ExtractSecretStrings(secretsJSON)
	for _, want := range []string{"Bearer sk-live-abcdef", "sk-live-abcdef", "magpie-sec4", "sec2", "tenant-long-sec3"} {
		if !slices.Contains(extracted, want) {
			t.Fatalf("ExtractSecretStrings missing %q: %v", want, extracted)
		}
	}
	if slices.Contains(extracted, "prod") {
		t.Fatalf("short non-sensitive header value X-Env=prod must not enter ExtractSecretStrings: %v", extracted)
	}

	arrSan, arrSec, arrHas, err := IsolateSensitiveArgs(jsontext.Value(`{"headers":[{"name":"X-Custom","value":"arr-sec-123"}]}`))
	if err != nil || !arrHas || strings.Contains(string(arrSan), "arr-sec-123") || !slices.Contains(ExtractSecretStrings(arrSec), "arr-sec-123") {
		t.Fatalf("array headers isolation failed: san=%s sec=%s has=%v err=%v", arrSan, arrSec, arrHas, err)
	}
	arrRestored, err := RestoreSensitiveArgs(arrSan, arrSec)
	if err != nil || !strings.Contains(string(arrRestored), `"value":"arr-sec-123"`) {
		t.Fatalf("array headers restore failed: %s err=%v", arrRestored, err)
	}
	colSan, _, colHas, err := IsolateSensitiveArgs(jsontext.Value(`{"headers":["ColA","ColB"]}`))
	if err != nil || colHas || string(colSan) != `{"headers":["ColA","ColB"]}` {
		t.Fatalf("table column headers array must remain untouched: san=%s has=%v err=%v", colSan, colHas, err)
	}
	strSan, strSec, strHas, err := IsolateSensitiveArgs(jsontext.Value(`{"headers":"raw-header-secret"}`))
	if err != nil || !strHas || string(strSan) != `{"headers":"[REDACTED]"}` || !slices.Contains(ExtractSecretStrings(strSec), "raw-header-secret") {
		t.Fatalf("string headers isolation failed: san=%s sec=%s has=%v err=%v", strSan, strSec, strHas, err)
	}

	redacted := RedactSensitiveJSON(jsontext.Value(`{` +
		`"headers":{"Authorization":"Bearer sec1","X-API-Key":"sec2","X-Tenant":"sec3","Empty":""},` +
		`"issue":{"key":"PROJ-123"},` +
		`"toolModes":{"get_access_token":"enabled"},` +
		`"private-key":"pk-1",` +
		`"access-key":"ak-1",` +
		`"api-key":"apikey-1",` +
		`"x-auth-token":"xat-1",` +
		`"x-custom-auth":"xca-1",` +
		`"dedupKey":"keep-dedup",` +
		`"keyID":"key_keep",` +
		`"keys":["k1"],` +
		`"keyword":"keep-kw",` +
		`"author":"Alice"` +
		`}`))
	var redObj map[string]any
	if err := json.Unmarshal(redacted, &redObj); err != nil {
		t.Fatalf("unmarshal redacted: %v", err)
	}
	for _, k := range []string{"private-key", "access-key", "api-key", "x-auth-token", "x-custom-auth"} {
		if redObj[k] != "[REDACTED]" {
			t.Fatalf("RedactSensitiveJSON %q = %v, want [REDACTED]", k, redObj[k])
		}
	}
	issueObj, _ := redObj["issue"].(map[string]any)
	if issueObj["key"] != "PROJ-123" {
		t.Fatalf("bare key (Jira issue.key) must NOT be redacted: %s", redacted)
	}
	tmObj, _ := redObj["toolModes"].(map[string]any)
	if tmObj["get_access_token"] != "enabled" {
		t.Fatalf("toolModes literal must NOT be redacted: %s", redacted)
	}
	if redObj["dedupKey"] != "keep-dedup" || redObj["keyID"] != "key_keep" || redObj["keyword"] != "keep-kw" || redObj["author"] != "Alice" {
		t.Fatalf("RedactSensitiveJSON misclassified non-sensitive key: %s", redacted)
	}
	hdrMap, ok := redObj["headers"].(map[string]any)
	if !ok || hdrMap["Authorization"] != "[REDACTED]" || hdrMap["X-API-Key"] != "[REDACTED]" || hdrMap["X-Tenant"] != "[REDACTED]" || hdrMap["Empty"] != "" {
		t.Fatalf("RedactSensitiveJSON headers = %#v", redObj["headers"])
	}

	if !containsSensitiveKey(map[string]any{"headers": map[string]any{"X-Tenant": "v"}}) {
		t.Fatal("containsSensitiveKey must treat headers as a sensitive container")
	}
	if _, err := MergeAndValidateEditedArgs(agenttool.ResolvedTool{}, rawArgs, jsontext.Value(`{"headers":{"X-Tenant":"tampered"}}`)); err == nil {
		t.Fatal("MergeAndValidateEditedArgs must reject editing headers")
	}
}

func TestMCPManageAllOpsAndPreDispatchErrors(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, kbID, brokenID := newFakeMCPAdminProvider(t)
	cat := newTestMCPCatalog(t, p)
	adminCtx := WithAccess(ctx, Access{Subject: auth.LocalAdmin, Management: true})

	if _, err := cat.Call(adminCtx, "mcp.manage", "", jsontext.Value(`{"op":"create","slug":"bad","name":"Bad","url":"https://bad.example.com/mcp","toolModes":{"ping":"inherit"}}`)); !errors.Is(err, errors.ErrInvalidArgument) {
		t.Fatalf("create with toolModes=inherit err = %v, want ErrInvalidArgument", err)
	}
	if _, err := cat.Call(adminCtx, "mcp.manage", "", jsontext.Value(`{"op":"create","slug":"bad","name":"Bad","url":"https://bad.example.com/mcp","headers":{"Authorization":"[REDACTED]"}}`)); !errors.Is(err, errors.ErrInvalidArgument) {
		t.Fatalf("create with [REDACTED] header err = %v, want ErrInvalidArgument", err)
	}
	if _, err := cat.Call(adminCtx, "mcp.manage", "", jsontext.Value(`{"op":"create","slug":"dis","name":"Dis","url":"https://dis.example.com/mcp","mode":"disabled","sync":true}`)); !errors.Is(err, errors.ErrInvalidArgument) || !agenttool.IsPreDispatchError(err) || !agenttool.IsCorrectable(err) {
		t.Fatalf("create disabled with sync=true err = %v, want Correctable(PreDispatchError(ErrInvalidArgument))", err)
	}

	createOut, err := cat.Call(adminCtx, "mcp.manage", "", jsontext.Value(`{`+
		`"op":"create",`+
		`"slug":"docs",`+
		`"name":"Docs",`+
		`"url":"https://docs.example.com/mcp",`+
		`"toolModes":{"tool_a":"disabled","tool_b":"disabled"},`+
		`"headers":{"Authorization":"Bearer docs-sec","X-Tenant":"tenant-docs-secret"}`+
		`}`))
	if err != nil {
		t.Fatalf("create failed: %v", err)
	}
	var created mcpAdminDetail
	if err := json.Unmarshal([]byte(createOut), &created); err != nil {
		t.Fatalf("unmarshal createOut: %v", err)
	}
	if created.Slug != "docs" || created.Mode != model.MCPServerModeOnDemand || created.ToolCount != 1 || p.syncCalls[created.ID] != 1 {
		t.Fatalf("unexpected create output: %+v syncCalls=%d", created, p.syncCalls[created.ID])
	}
	if strings.Contains(createOut, "docs-sec") || strings.Contains(createOut, "tenant-docs-secret") {
		t.Fatalf("create output leaked raw header secret: %s", createOut)
	}

	_, dupErr := cat.Call(adminCtx, "mcp.manage", "", jsontext.Value(`{"op":"create","slug":"docs","name":"Dup","url":"https://dup.example.com/mcp"}`))
	if !errors.Is(dupErr, errors.ErrConflict) || !agenttool.IsPreDispatchError(dupErr) || !agenttool.IsCorrectable(dupErr) {
		t.Fatalf("duplicate slug create err = %v, want Correctable(PreDispatchError(ErrConflict))", dupErr)
	}

	updateOut, err := cat.Call(adminCtx, "mcp.manage", "", jsontext.Value(`{`+
		`"op":"update",`+
		`"server":"docs",`+
		`"mode":"enabled",`+
		`"toolModes":{"tool_c":"disabled","tool_a":"inherit"}`+
		`}`))
	if err != nil {
		t.Fatalf("update mode/toolModes failed: %v", err)
	}
	var updated mcpAdminDetail
	if err := json.Unmarshal([]byte(updateOut), &updated); err != nil {
		t.Fatalf("unmarshal updateOut: %v", err)
	}
	if updated.Mode != model.MCPServerModeEnabled || updated.ToolModes["tool_b"] != model.MCPServerModeDisabled || updated.ToolModes["tool_c"] != model.MCPServerModeDisabled || p.syncCalls[created.ID] != 1 {
		t.Fatalf("update key-merge failed: %+v syncCalls=%d", updated, p.syncCalls[created.ID])
	}
	if _, stillHasA := updated.ToolModes["tool_a"]; stillHasA {
		t.Fatalf("inherit must delete tool_a override: %#v", updated.ToolModes)
	}
	if len(updated.ChangedToolModes) != 2 || updated.ChangedToolModes[0].Name != "tool_a" || updated.ChangedToolModes[0].To != "inherit" || updated.ChangedToolModes[1].Name != "tool_c" || updated.ChangedToolModes[1].From != "inherit" {
		t.Fatalf("unexpected changedToolModes: %+v", updated.ChangedToolModes)
	}

	if _, err := cat.Call(adminCtx, "mcp.manage", "", jsontext.Value(`{"op":"sync","server":"broken"}`)); !errors.Is(err, errors.ErrInvalidArgument) || !agenttool.IsPreDispatchError(err) || !agenttool.IsCorrectable(err) {
		t.Fatalf("op=sync on disabled server err = %v, want Correctable(PreDispatchError(ErrInvalidArgument))", err)
	}
	if _, err := cat.Call(adminCtx, "mcp.manage", "", jsontext.Value(`{"op":"probe","server":"broken"}`)); err != nil {
		t.Fatalf("probe on disabled server must be allowed: %v", err)
	}
	if _, err := cat.Call(adminCtx, "mcp.manage", "", jsontext.Value(`{"op":"update","server":"broken","mode":"on_demand"}`)); err != nil {
		t.Fatalf("re-enabling disabled server failed: %v", err)
	}
	if p.syncCalls[brokenID] != 1 {
		t.Fatalf("re-enabling disabled server with empty snapshot must auto-sync, syncCalls=%d", p.syncCalls[brokenID])
	}

	p.syncErrMsg = "dial tcp refused"
	failSyncOut, err := cat.Call(adminCtx, "mcp.manage", "", jsontext.Value(`{"op":"create","slug":"unreach","name":"Unreach","url":"https://unreach.example.com/mcp"}`))
	if err != nil {
		t.Fatalf("create with unreachable upstream must succeed with syncError, got err: %v", err)
	}
	if !strings.Contains(failSyncOut, `"syncError":"dial tcp refused"`) {
		t.Fatalf("create with failed sync missing syncError: %s", failSyncOut)
	}
	p.syncErrMsg = ""

	_, urlNoHeadersErr := cat.Call(adminCtx, "mcp.manage", "", jsontext.Value(`{"op":"update","server":"docs","url":"https://docs2.example.com/mcp"}`))
	if !errors.Is(urlNoHeadersErr, errors.ErrInvalidArgument) || !agenttool.IsPreDispatchError(urlNoHeadersErr) || !agenttool.IsCorrectable(urlNoHeadersErr) {
		t.Fatalf("url change without headers err = %v, want Correctable(PreDispatchError(ErrInvalidArgument))", urlNoHeadersErr)
	}

	_, err = cat.Call(adminCtx, "mcp.manage", "", jsontext.Value(`{"op":"update","server":"docs","url":"https://docs2.example.com/mcp","headers":{"Authorization":"Bearer fresh-sec"}}`))
	if err != nil {
		t.Fatalf("url change with fresh headers failed: %v", err)
	}
	if p.syncCalls[created.ID] != 2 {
		t.Fatalf("expected auto-sync on URL+headers update, syncCalls = %d, want 2", p.syncCalls[created.ID])
	}

	if _, err := cat.Call(adminCtx, "mcp.manage", "", jsontext.Value(`{"op":"sync","server":"docs"}`)); err != nil {
		t.Fatalf("sync failed: %v", err)
	}
	if p.syncCalls[created.ID] != 3 {
		t.Fatalf("syncCalls = %d, want 3", p.syncCalls[created.ID])
	}

	_, delConflictErr := cat.Call(adminCtx, "mcp.manage", "", jsontext.Value(`{"op":"delete","server":"kb"}`))
	if !errors.Is(delConflictErr, errors.ErrConflict) || !agenttool.IsPreDispatchError(delConflictErr) || !agenttool.IsCorrectable(delConflictErr) {
		t.Fatalf("delete bound kb err = %v, want Correctable(PreDispatchError(ErrConflict))", delConflictErr)
	}
	if !strings.Contains(errors.Describe(delConflictErr).Detail, "Bot All") || !strings.Contains(errors.Describe(delConflictErr).Detail, "Auto Doc Write") {
		t.Fatalf("delete 409 Detail missing referencing Bot/Automation names: %q", errors.Describe(delConflictErr).Detail)
	}
	hinted, ok := stderrors.AsType[interface {
		error
		Data() map[string]any
	}](delConflictErr)
	if !ok || hinted == nil {
		t.Fatalf("delete 409 conflict missing structured data: %v", delConflictErr)
	}
	dataMap := hinted.Data()
	if dataMap["serverID"] != kbID || dataMap["reason"] != "referenced" || !strings.Contains(fmt.Sprint(dataMap["hint"]), "explicitly confirms") {
		t.Fatalf("delete 409 conflict missing expected fields: %#v", dataMap)
	}

	delForceOut, err := cat.Call(adminCtx, "mcp.manage", "", jsontext.Value(`{"op":"delete","server":"kb","force":true}`))
	if err != nil {
		t.Fatalf("delete force failed: %v", err)
	}
	if !strings.Contains(delForceOut, `"deleted":true`) || !strings.Contains(delForceOut, `"slug":"kb"`) || !strings.Contains(delForceOut, `"removedBots"`) || !strings.Contains(delForceOut, `"removedAutomations"`) {
		t.Fatalf("unexpected force delete output: %s", delForceOut)
	}

	probeOut, err := cat.Call(adminCtx, "mcp.manage", "", jsontext.Value(`{"op":"probe","url":"https://probe.example.com/mcp","headers":{"X-API-Key":"probe-sec"}}`))
	if err != nil {
		t.Fatalf("probe failed: %v", err)
	}
	if !strings.Contains(probeOut, `"ok":true`) || !strings.Contains(probeOut, `"echo"`) || strings.Contains(probeOut, `"inputSchema"`) {
		t.Fatalf("unexpected probe output: %s", probeOut)
	}

	p.magpieFn = func(_ context.Context, baseURL, apiKey string) (mcpclient.MagpieDiscoverResult, error) {
		return mcpclient.MagpieDiscoverResult{
			Found:   false,
			BaseURL: baseURL,
			Error:   "upstream rejected " + apiKey,
		}, nil
	}
	magpieOut, err := cat.Call(adminCtx, "mcp.manage", "", jsontext.Value(`{"op":"discover_magpie","baseURL":"http://127.0.0.1:3425","apiKey":"magpie-secret-999"}`))
	if err != nil {
		t.Fatalf("discover_magpie failed: %v", err)
	}
	if strings.Contains(magpieOut, "magpie-secret-999") {
		t.Fatalf("discover_magpie leaked apiKey: %s", magpieOut)
	}
}

func TestMCPListIncludeAllAndCanManageMCPBoundaries(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, _, _ := newFakeMCPAdminProvider(t)
	_, _, botAllID, _, _, autoID := sampleKBProvider(t)
	cat := newTestMCPCatalog(t, p)
	secretStore := &fakeApprovalSecretStore{}
	cat.SetApprovalSecretStore(secretStore)

	if got := BackgroundPermissionDecision(model.ChatPermissionFullAccess, "mcp.manage", false); got != BackgroundDecisionDeny {
		t.Fatalf("BackgroundPermissionDecision(full_access, mcp.manage) = %v, want deny", got)
	}
	if !isChatApprovableLeafTool("mcp.manage") {
		t.Fatal("mcp.manage must be a Chat 4A approvable leaf tool in standard mode")
	}

	adminChatCtx := WithAccess(ctx, Access{Subject: auth.LocalAdmin, Management: true, ChatSessionID: "chat_admin"})
	adminStdCtx := WithChatGovernance(adminChatCtx, func(context.Context) string { return model.ChatPermissionStandard }, nil)
	adminROCtx := WithChatGovernance(adminChatCtx, func(context.Context) string { return model.ChatPermissionReadOnly }, nil)
	adminFullCtx := WithChatGovernance(adminChatCtx, func(context.Context) string { return model.ChatPermissionFullAccess }, nil)

	defListOut, err := cat.Call(adminStdCtx, "mcp.list", "", jsontext.Value(`{}`))
	if err != nil {
		t.Fatalf("default mcp.list: %v", err)
	}
	if !strings.Contains(defListOut, `"hiddenServerCount":1`) || !strings.Contains(defListOut, "includeAll: true") || strings.Contains(defListOut, `"broken"`) {
		t.Fatalf("admin default mcp.list should hide disabled server and emit hint: %s", defListOut)
	}
	_, disabledRefErr := cat.Call(adminStdCtx, "mcp.list", "", jsontext.Value(`{"server":"broken"}`))
	if !errors.Is(disabledRefErr, errors.ErrNotFound) || !agenttool.IsCorrectable(disabledRefErr) || !strings.Contains(disabledRefErr.Error(), "includeAll: true") {
		t.Fatalf("admin default mcp.list(server=broken) = %v, want correctable hint", disabledRefErr)
	}

	allListOut, err := cat.Call(adminROCtx, "mcp.list", "", jsontext.Value(`{"includeAll":true}`))
	if err != nil {
		t.Fatalf("read_only mcp.list(includeAll=true): %v", err)
	}
	if !strings.Contains(allListOut, `"broken"`) || !strings.Contains(allListOut, `"connection refused"`) || !strings.Contains(allListOut, `"kb"`) {
		t.Fatalf("includeAll list missing disabled/failed server: %s", allListOut)
	}
	allDetailOut, err := cat.Call(adminROCtx, "mcp.list", "", jsontext.Value(`{"server":"kb","includeAll":true}`))
	if err != nil {
		t.Fatalf("read_only mcp.list(server=kb, includeAll=true): %v", err)
	}
	if !strings.Contains(allDetailOut, `"toolModes"`) || !strings.Contains(allDetailOut, `"danger_op"`) || !strings.Contains(allDetailOut, `"callable":false`) || !strings.Contains(allDetailOut, `"bots"`) || strings.Contains(allDetailOut, `"inputSchema"`) {
		t.Fatalf("includeAll detail unexpected: %s", allDetailOut)
	}

	roSearch, err := cat.Search(adminROCtx, model.ToolQuery{Domain: "mcp"})
	if err != nil {
		t.Fatalf("read_only Search: %v", err)
	}
	for _, it := range roSearch.Items {
		if it.Name == "mcp.manage" {
			t.Fatal("read_only Search must hide mcp.manage")
		}
	}
	if _, err := cat.Call(adminROCtx, "mcp.manage", "", jsontext.Value(`{"op":"sync","server":"kb"}`)); !agenttool.IsPolicyDenial(err) {
		t.Fatalf("read_only mcp.manage = %v, want policy denial", err)
	}

	rtFullCtx, _, err := cat.RuntimeContext(adminFullCtx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cat.Call(rtFullCtx, "mcp.manage", "", jsontext.Value(`{"op":"sync","server":"kb"}`)); !agenttool.IsPolicyDenial(err) {
		t.Fatalf("execute runtime full_access calling mcp.manage = %v, want policy denial", err)
	}
	if out, err := cat.Call(rtFullCtx, "mcp.list", "", jsontext.Value(`{"includeAll":true}`)); err != nil || !strings.Contains(out, `"broken"`) {
		t.Fatalf("execute runtime unbound management Chat mcp.list(includeAll=true) = %q, %v", out, err)
	}

	_, redactedErr := cat.Call(adminStdCtx, "mcp.manage", "", jsontext.Value(`{"op":"create","slug":"bad","name":"Bad","url":"https://bad.example.com/mcp","headers":{"Authorization":"[REDACTED]"}}`))
	if _, isDef := stderrors.AsType[*agenttool.Deferred](redactedErr); isDef || !errors.Is(redactedErr, errors.ErrInvalidArgument) {
		t.Fatalf("[REDACTED] header must fail schema validation before creating approval card, got: %v", redactedErr)
	}

	_, defErr := cat.Call(adminStdCtx, "mcp.manage", "", jsontext.Value(`{`+
		`"op":"create",`+
		`"slug":"newmcp",`+
		`"name":"New MCP",`+
		`"url":"https://new.example.com/mcp",`+
		`"headers":{"Authorization":"Bearer std-sec1","X-API-Key":"std-sec2","X-Tenant":"std-sec3"}`+
		`}`))
	deferred, ok := stderrors.AsType[*agenttool.Deferred](defErr)
	if !ok || deferred.Kind != "tool_approval" || deferred.ToolID != "mcp.manage" || !deferred.DisableSessionAllow {
		t.Fatalf("standard Chat mcp.manage(create) = %v, want Deferred with DisableSessionAllow=true", defErr)
	}
	for _, sec := range []string{"std-sec1", "std-sec2", "std-sec3"} {
		if strings.Contains(string(deferred.Input), sec) {
			t.Fatalf("approval card Deferred.Input leaked %q: %s", sec, deferred.Input)
		}
	}
	if !strings.Contains(string(deferred.Input), `"X-Tenant":"[REDACTED]"`) {
		t.Fatalf("approval card Deferred.Input missing redacted X-Tenant header: %s", deferred.Input)
	}

	_, syncDefErr := cat.Call(adminStdCtx, "mcp.manage", "", jsontext.Value(`{"op":"sync","server":"kb"}`))
	syncDeferred, ok := stderrors.AsType[*agenttool.Deferred](syncDefErr)
	if !ok || syncDeferred.DisableSessionAllow {
		t.Fatalf("standard Chat mcp.manage(sync) = %v, want Deferred with DisableSessionAllow=false", syncDefErr)
	}

	botCtx := WithAccess(ctx, Access{Subject: auth.LocalAdmin, Management: true, ChatSessionID: "chat_bot", BotID: botAllID})
	botCtx = WithChatGovernance(botCtx, func(context.Context) string { return model.ChatPermissionFullAccess }, &RunPolicy{BotID: botAllID})

	bgRunCtx := WithAccess(ctx, Access{Subject: auth.LocalAdmin, Management: true, RunID: base.NewRunID(), AutomationID: autoID})
	bgRunCtx = WithBackgroundGovernance(bgRunCtx, RunPolicy{AutomationID: autoID, PermissionMode: model.ChatPermissionFullAccess})

	pluginCtx := WithPluginFunctionContext(WithAccess(ctx, Access{Subject: auth.LocalAdmin, Management: true}))

	for label, blockedCtx := range map[string]context.Context{
		"bound_bot_chat":      botCtx,
		"full_access_bg_run":  bgRunCtx,
		"plugin_function_ctx": pluginCtx,
	} {
		searchRes, err := cat.Search(blockedCtx, model.ToolQuery{Domain: "mcp"})
		if err != nil {
			t.Fatalf("%s Search err: %v", label, err)
		}
		for _, it := range searchRes.Items {
			if it.Name == "mcp.manage" {
				t.Fatalf("%s must not see mcp.manage in Search", label)
			}
		}
		if _, err := cat.Call(blockedCtx, "mcp.manage", "", jsontext.Value(`{"op":"sync","server":"kb"}`)); !agenttool.IsPolicyDenial(err) {
			t.Fatalf("%s calling mcp.manage = %v, want policy denial", label, err)
		}
		if _, err := cat.Call(blockedCtx, "mcp.list", "", jsontext.Value(`{"includeAll":true}`)); !agenttool.IsPolicyDenial(err) {
			t.Fatalf("%s calling mcp.list(includeAll=true) = %v, want policy denial", label, err)
		}
	}

	botDefList, err := cat.Call(botCtx, "mcp.list", "", jsontext.Value(`{}`))
	if err != nil {
		t.Fatalf("bot default mcp.list: %v", err)
	}
	if strings.Contains(botDefList, "hiddenServerCount") || strings.Contains(botDefList, "includeAll") {
		t.Fatalf("bot default mcp.list must not leak hiddenServerCount or admin hint: %s", botDefList)
	}
	_, botBrokenErr := cat.Call(botCtx, "mcp.list", "", jsontext.Value(`{"server":"broken"}`))
	if strings.Contains(botBrokenErr.Error(), "includeAll") {
		t.Fatalf("bot default mcp.list(server=broken) must not leak existence hint: %v", botBrokenErr)
	}
}

func TestMCPOutputShrinking20KiB(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, kbID, _ := newFakeMCPAdminProvider(t)
	longDesc := strings.Repeat("X", 2048)
	manyTools := make([]MCPServerToolView, 0, 500)
	for i := range 500 {
		ov := ""
		eff := model.MCPServerModeOnDemand
		if i == 498 {
			ov = model.MCPServerModeDisabled
			eff = model.MCPServerModeDisabled
		}
		if i == 499 {
			ov = model.MCPServerModeEnabled
			eff = model.MCPServerModeEnabled
		}
		manyTools = append(manyTools, MCPServerToolView{
			Name:          fmt.Sprintf("tool_%03d", i),
			Title:         fmt.Sprintf("Tool %03d", i),
			Description:   longDesc,
			EffectiveMode: eff,
			OverrideMode:  ov,
		})
	}
	srv := p.allServers[kbID]
	srv.ToolCount = len(manyTools)
	srv.Tools = manyTools
	srv.ToolModes = map[string]string{
		"tool_498": model.MCPServerModeDisabled,
		"tool_499": model.MCPServerModeEnabled,
	}
	p.allServers[kbID] = srv

	cat := newTestMCPCatalog(t, p)
	adminCtx := WithAccess(ctx, Access{Subject: auth.LocalAdmin, Management: true})
	rawOut, err := cat.Call(adminCtx, "mcp.list", "", jsontext.Value(`{"server":"kb","includeAll":true}`))
	if err != nil {
		t.Fatalf("mcp.list large server: %v", err)
	}
	if len(rawOut) > mcpclient.MaxModelOutputBytes {
		t.Fatalf("output len = %d, want <= %d", len(rawOut), mcpclient.MaxModelOutputBytes)
	}
	var decoded mcpAdminDetail
	if err := json.Unmarshal([]byte(rawOut), &decoded); err != nil {
		t.Fatalf("shrunk output is not valid JSON: %v", err)
	}
	if decoded.ID != kbID || decoded.Slug != "kb" || decoded.ToolCount != 500 {
		t.Fatalf("core fields lost during shrinking: id=%q slug=%q toolCount=%d", decoded.ID, decoded.Slug, decoded.ToolCount)
	}
	if decoded.ToolsOmitted <= 0 || len(decoded.Tools)+decoded.ToolsOmitted != 500 {
		t.Fatalf("inaccurate toolsOmitted: len=%d omitted=%d", len(decoded.Tools), decoded.ToolsOmitted)
	}
	if len(decoded.Tools) < 2 || decoded.Tools[0].Name != "tool_498" || decoded.Tools[1].Name != "tool_499" {
		t.Fatalf("overridden tools were not prioritized first: %+v", decoded.Tools[:min(5, len(decoded.Tools))])
	}
}

func TestMCPManageM5BatchBudgetAndOversizedHeaders(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, kbID, _ := newFakeMCPAdminProvider(t)
	longDesc := strings.Repeat("D", 2048)
	manyTools := make([]MCPServerToolView, 0, 500)
	patch := make(map[string]string, 500)
	for i := range 500 {
		name := fmt.Sprintf("tool_%03d", i)
		manyTools = append(manyTools, MCPServerToolView{
			Name:          name,
			Title:         "Tool " + name,
			Description:   longDesc,
			EffectiveMode: model.MCPServerModeOnDemand,
		})
		patch[name] = model.MCPServerModeDisabled
	}
	srv := p.allServers[kbID]
	srv.ToolCount = len(manyTools)
	srv.Tools = manyTools
	srv.ToolModes = map[string]string{}
	p.allServers[kbID] = srv
	origVersion := srv.ConfigVersion

	cat := newTestMCPCatalog(t, p)
	adminCtx := WithAccess(ctx, Access{Subject: auth.LocalAdmin, Management: true})

	patchPayload, err := json.Marshal(map[string]any{
		"op":        "update",
		"server":    "kb",
		"toolModes": patch,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, batchErr := cat.Call(adminCtx, "mcp.manage", "", jsontext.Value(patchPayload))
	if !errors.Is(batchErr, errors.ErrInvalidArgument) || !agenttool.IsCorrectable(batchErr) || !agenttool.IsPreDispatchError(batchErr) {
		t.Fatalf("M5 500-tool update err = %v, want Correctable(PreDispatchError(ErrInvalidArgument))", batchErr)
	}
	if p.allServers[kbID].ConfigVersion != origVersion || len(p.allServers[kbID].ToolModes) != 0 {
		t.Fatalf("M5 rejected batch must not mutate stored server: ver=%d modes=%d", p.allServers[kbID].ConfigVersion, len(p.allServers[kbID].ToolModes))
	}

	preSeeded := p.allServers[kbID]
	preSeeded.ToolModes = maps.Clone(patch)
	p.allServers[kbID] = preSeeded
	_, samePatchErr := cat.Call(adminCtx, "mcp.manage", "", jsontext.Value(patchPayload))
	if !errors.Is(samePatchErr, errors.ErrInvalidArgument) || !agenttool.IsCorrectable(samePatchErr) || !agenttool.IsPreDispatchError(samePatchErr) {
		t.Fatalf("R2 M4 500-tool re-apply patch must be rejected pre-write regardless of existing toolModes, got: %v", samePatchErr)
	}
	if p.allServers[kbID].ConfigVersion != origVersion {
		t.Fatalf("R2 M4 rejected re-apply mutated ConfigVersion: got %d want %d", p.allServers[kbID].ConfigVersion, origVersion)
	}

	warnSrv := p.allServers[kbID]
	warnSrv.ToolModes = map[string]string{}
	warnSrv.LastSyncedAt = time.Now()
	warnSrv.SnapshotWarnings = make([]string, 0, 25)
	for i := range 25 {
		warnSrv.SnapshotWarnings = append(warnSrv.SnapshotWarnings, fmt.Sprintf("Tool \"tool_%03d\" inputSchema exceeded 32768 bytes (33100 bytes); degraded to generic object schema %s", i, strings.Repeat("W", 300)))
	}
	p.allServers[kbID] = warnSrv

	patch340 := make(map[string]string, 340)
	for i := range 340 {
		patch340[fmt.Sprintf("tool_%03d", i)] = model.MCPServerModeDisabled
	}
	patch340Payload, err := json.Marshal(map[string]any{
		"op":        "update",
		"server":    "kb",
		"toolModes": patch340,
		"sync":      true,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err340 := cat.Call(adminCtx, "mcp.manage", "", jsontext.Value(patch340Payload))
	if !errors.Is(err340, errors.ErrInvalidArgument) || !agenttool.IsCorrectable(err340) || !agenttool.IsPreDispatchError(err340) {
		t.Fatalf("R3 M3 340-tool update must be rejected pre-write under 12 KiB changedToolModes cap, got: %v", err340)
	}

	patch200 := make(map[string]string, 200)
	for i := range 200 {
		patch200[fmt.Sprintf("tool_%03d", i)] = model.MCPServerModeDisabled
	}
	patch200Payload, err := json.Marshal(map[string]any{
		"op":        "update",
		"server":    "kb",
		"toolModes": patch200,
	})
	if err != nil {
		t.Fatal(err)
	}
	warnOut, err := cat.Call(adminCtx, "mcp.manage", "", jsontext.Value(patch200Payload))
	if err != nil {
		t.Fatalf("R3 M3 200-tool update with 25 warnings failed: %v", err)
	}
	if len(warnOut) > mcpclient.MaxModelOutputBytes {
		t.Fatalf("R3 M3 200-tool update len=%d, want <= %d", len(warnOut), mcpclient.MaxModelOutputBytes)
	}
	var warnDetail mcpAdminDetail
	if err := json.Unmarshal([]byte(warnOut), &warnDetail); err != nil {
		t.Fatalf("R3 M3 output invalid JSON: %v", err)
	}
	if len(warnDetail.ChangedToolModes) != 200 || warnDetail.SnapshotWarningsOmitted <= 0 {
		t.Fatalf("R3 M3 expected 200 changedToolModes and snapshotWarningsOmitted>0, got changed=%d omitted=%d", len(warnDetail.ChangedToolModes), warnDetail.SnapshotWarningsOmitted)
	}

	valve := shrinkMCPAdminDetail(mcpAdminDetail{
		ID:               kbID,
		Slug:             "kb",
		Name:             "KB",
		URL:              "https://kb.example.com/mcp?workspace=" + strings.Repeat("a", 3000),
		Mode:             model.MCPServerModeOnDemand,
		LastError:        strings.Repeat("Initialization failed. ", 200),
		SyncError:        strings.Repeat("Initialization failed. ", 200),
		ChangedToolModes: warnDetail.ChangedToolModes,
	})
	if sz := mcpEncodedSize(valve); sz > mcpclient.MaxModelOutputBytes {
		t.Fatalf("R3 M3 safety valve output len=%d > %d", sz, mcpclient.MaxModelOutputBytes)
	}
	if valve.LastError == "" || valve.SyncError == "" || len(valve.ChangedToolModes) != 200 || len([]rune(valve.URL)) > 256 {
		t.Fatalf("R3 M3 safety valve unexpected truncation: urlRunes=%d lastErrLen=%d syncErrLen=%d changed=%d", len([]rune(valve.URL)), len(valve.LastError), len(valve.SyncError), len(valve.ChangedToolModes))
	}

	changes223 := make([]mcpToolModeChange, 0, 223)
	for i := range 223 {
		changes223 = append(changes223, mcpToolModeChange{Name: fmt.Sprintf("tool_%03d", i), From: model.MCPServerModeOnDemand, To: model.MCPServerModeDisabled})
	}
	multiByteErr := "Invalid value: " + strings.Repeat("𠮷", 1200)
	mbValve := shrinkMCPAdminDetail(mcpAdminDetail{
		ID:               kbID,
		Slug:             "kb",
		Name:             "KB",
		URL:              "https://kb.example.com/mcp",
		Mode:             model.MCPServerModeOnDemand,
		LastError:        multiByteErr,
		SyncError:        multiByteErr,
		ChangedToolModes: changes223,
	})
	if sz := mcpEncodedSize(mbValve); sz > mcpclient.MaxModelOutputBytes {
		t.Fatalf("R4 M3 multi-byte safety valve len=%d > %d", sz, mcpclient.MaxModelOutputBytes)
	}
	if mbValve.URL != "https://kb.example.com/mcp" || mbValve.LastError == "" || mbValve.SyncError == "" || len(mbValve.ChangedToolModes) != 223 {
		t.Fatalf("R4 M3 multi-byte valve unexpected state: url=%q lastErrLen=%d syncErrLen=%d changed=%d", mbValve.URL, len(mbValve.LastError), len(mbValve.SyncError), len(mbValve.ChangedToolModes))
	}

	bigHeaders := map[string]string{
		"X-Short": "keepme",
	}
	for i := range 6 {
		bigHeaders[fmt.Sprintf("X-Large-%d", i)] = fmt.Sprintf("val%d-%s", i, strings.Repeat("A", 3500))
	}
	createPayload, err := json.Marshal(map[string]any{
		"op":      "create",
		"slug":    "large",
		"name":    "Large Headers Server",
		"url":     "https://large.example.com/mcp",
		"mode":    "disabled",
		"headers": bigHeaders,
	})
	if err != nil {
		t.Fatal(err)
	}
	createOut, err := cat.Call(adminCtx, "mcp.manage", "", jsontext.Value(createPayload))
	if err != nil {
		t.Fatalf("M5 create large headers failed: %v", err)
	}
	if len(createOut) > mcpclient.MaxModelOutputBytes {
		t.Fatalf("M5 create output len=%d, want <= %d", len(createOut), mcpclient.MaxModelOutputBytes)
	}
	var createdDetail mcpAdminDetail
	if err := json.Unmarshal([]byte(createOut), &createdDetail); err != nil {
		t.Fatalf("M5 create output invalid JSON: %v", err)
	}
	if createdDetail.ID == "" || createdDetail.Slug != "large" || createdDetail.Mode != model.MCPServerModeDisabled || createdDetail.HeadersOmitted <= 0 {
		t.Fatalf("M5 create output missing core fields or headersOmitted: %+v", createdDetail)
	}
	if createdDetail.Headers["X-Short"] == "" {
		t.Fatalf("M5 create output dropped short header: %+v", createdDetail.Headers)
	}

	listOut, err := cat.Call(adminCtx, "mcp.list", "", jsontext.Value(`{"server":"large","includeAll":true}`))
	if err != nil {
		t.Fatalf("M5 mcp.list large server failed: %v", err)
	}
	if len(listOut) > mcpclient.MaxModelOutputBytes {
		t.Fatalf("M5 mcp.list output len=%d, want <= %d", len(listOut), mcpclient.MaxModelOutputBytes)
	}
	var listedDetail mcpAdminDetail
	if err := json.Unmarshal([]byte(listOut), &listedDetail); err != nil {
		t.Fatalf("M5 mcp.list output invalid JSON: %v", err)
	}
	if listedDetail.ID != createdDetail.ID || listedDetail.Slug != "large" || listedDetail.Mode != model.MCPServerModeDisabled || listedDetail.HeadersOmitted <= 0 {
		t.Fatalf("M5 mcp.list detail missing core fields or headersOmitted: %+v", listedDetail)
	}
}

func TestMCPManageM6PreApprovalValidationAndPreDispatchError(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, _, _ := newFakeMCPAdminProvider(t)
	cat := newTestMCPCatalog(t, p)
	cat.SetApprovalSecretStore(&fakeApprovalSecretStore{})

	adminChatCtx := WithAccess(ctx, Access{Subject: auth.LocalAdmin, Management: true, ChatSessionID: "chat_m6"})
	adminStdCtx := WithChatGovernance(adminChatCtx, func(context.Context) string { return model.ChatPermissionStandard }, nil)

	cases := []struct {
		name string
		args string
	}{
		{"update_sync_only", `{"op":"update","server":"kb","sync":true}`},
		{"probe_with_force", `{"op":"probe","server":"kb","force":true}`},
		{"discover_magpie_with_server", `{"op":"discover_magpie","server":"kb"}`},
		{"update_reserved_host_header", `{"op":"update","server":"kb","headers":{"Host":"evil.example"}}`},
		{"create_file_url", `{"op":"create","slug":"bad","name":"Bad","url":"file:///a"}`},
		{"create_userinfo_url", `{"op":"create","slug":"bad","name":"Bad","url":"https://user:pass@bad.example.com/mcp"}`},
		{"create_redacted_header", `{"op":"create","slug":"bad","name":"Bad","url":"https://bad.example.com/mcp","headers":{"Authorization":"[REDACTED]"}}`},
		{"create_inherit_tool_mode", `{"op":"create","slug":"bad","name":"Bad","url":"https://bad.example.com/mcp","toolModes":{"ping":"inherit"}}`},
		{"create_disabled_sync_true", `{"op":"create","slug":"bad","name":"Bad","url":"https://bad.example.com/mcp","mode":"disabled","sync":true}`},
		{"probe_blank_server", `{"op":"probe","server":" "}`},
		{"update_blank_name", `{"op":"update","server":"kb","name":" "}`},
		{"update_empty_tool_mode_key", `{"op":"update","server":"kb","toolModes":{"":"disabled"}}`},
		{"update_blank_tool_mode_key", `{"op":"update","server":"kb","toolModes":{" ":"disabled"}}`},
		{"sync_blank_server", `{"op":"sync","server":" "}`},
	}

	for _, tc := range cases {
		_, err := cat.Call(adminStdCtx, "mcp.manage", "", jsontext.Value(tc.args))
		if err == nil {
			t.Fatalf("M6 %s: expected validation error, got nil", tc.name)
		}
		if _, isDef := stderrors.AsType[*agenttool.Deferred](err); isDef {
			t.Fatalf("M6 %s: invalid args must not produce Deferred approval card", tc.name)
		}
		if !agenttool.IsCorrectable(err) || !agenttool.IsPreDispatchError(err) {
			t.Fatalf("M6 %s: err = %v, want IsCorrectable=true && IsPreDispatchError=true (correctable=%v preDispatch=%v)", tc.name, err, agenttool.IsCorrectable(err), agenttool.IsPreDispatchError(err))
		}
	}
}

func TestMCPProbeAndMagpieShrinkingAndRedaction(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, _, _ := newFakeMCPAdminProvider(t)
	cat := newTestMCPCatalog(t, p)
	adminCtx := WithAccess(ctx, Access{Subject: auth.LocalAdmin, Management: true})

	for _, warnCount := range []int{300, 500} {
		tools := make([]mcpclient.ToolMeta, 0, warnCount)
		warnings := make([]string, 0, warnCount)
		for i := range warnCount {
			tools = append(tools, mcpclient.ToolMeta{Name: fmt.Sprintf("tool_%03d", i), Description: "Tool"})
			warnings = append(warnings, fmt.Sprintf("Tool \"tool_%03d\" inputSchema failed validation; degraded to generic object schema", i))
		}
		p.probeFn = func(context.Context, MCPServerProbeInput) (mcpclient.ProbeResult, error) {
			return mcpclient.ProbeResult{
				OK:        true,
				LatencyMs: 9,
				Snapshot: mcpclient.Snapshot{
					ProtocolVersion: "2025-11-25",
					ServerName:      "heavy-probe",
					ServerVersion:   "1.0.0",
					Tools:           tools,
					Warnings:        warnings,
				},
			}, nil
		}
		raw, err := cat.Call(adminCtx, "mcp.manage", "", jsontext.Value(`{"op":"probe","url":"https://heavy.example.com/mcp"}`))
		if err != nil {
			t.Fatalf("probe %d warnings failed: %v", warnCount, err)
		}
		if len(raw) > mcpclient.MaxModelOutputBytes {
			t.Fatalf("probe %d warnings len=%d > %d", warnCount, len(raw), mcpclient.MaxModelOutputBytes)
		}
		var out mcpProbeOutput
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			t.Fatalf("probe %d warnings invalid JSON: %v", warnCount, err)
		}
		if !out.OK || out.WarningsOmitted <= 0 || len(out.Warnings)+out.WarningsOmitted != warnCount {
			t.Fatalf("probe %d warnings unexpected: ok=%v len=%d omitted=%d", warnCount, out.OK, len(out.Warnings), out.WarningsOmitted)
		}
	}

	p.probeFn = func(context.Context, MCPServerProbeInput) (mcpclient.ProbeResult, error) {
		return mcpclient.ProbeResult{
			OK:        false,
			LatencyMs: 5,
			Error:     "JSON-RPC initialize error: " + strings.Repeat("boom-detail-", 2000),
		}, nil
	}
	errRaw, err := cat.Call(adminCtx, "mcp.manage", "", jsontext.Value(`{"op":"probe","url":"https://err.example.com/mcp"}`))
	if err != nil {
		t.Fatalf("probe 23KB error failed: %v", err)
	}
	if len(errRaw) > mcpclient.MaxModelOutputBytes {
		t.Fatalf("probe 23KB error len=%d > %d", len(errRaw), mcpclient.MaxModelOutputBytes)
	}
	var errOut mcpProbeOutput
	if err := json.Unmarshal([]byte(errRaw), &errOut); err != nil {
		t.Fatalf("probe error invalid JSON: %v", err)
	}
	if errOut.OK || errOut.Error == "" || !strings.HasSuffix(errOut.Error, "…") {
		t.Fatalf("probe error output unexpected: ok=%v errLen=%d suffix=%q", errOut.OK, len(errOut.Error), errOut.Error[max(0, len(errOut.Error)-6):])
	}

	p.magpieFn = func(_ context.Context, baseURL, apiKey string) (mcpclient.MagpieDiscoverResult, error) {
		return mcpclient.MagpieDiscoverResult{
			Found:   true,
			BaseURL: baseURL,
			Version: "0.9.0-" + apiKey,
			MCPHub:  true,
			Hub:     &mcpclient.MagpieEndpoint{Kind: "hub", Slug: "hub", Name: "Hub " + apiKey, URL: baseURL + "/mcp", Description: "Desc " + apiKey},
			Servers: []mcpclient.MagpieEndpoint{{Kind: "server", Slug: "s1", Name: "Srv " + apiKey, URL: baseURL + "/mcp/s1", Description: "For " + apiKey}},
			Error:   strings.Repeat("magpie-err-", 2500),
		}, nil
	}
	magRaw, err := cat.Call(adminCtx, "mcp.manage", "", jsontext.Value(`{"op":"discover_magpie","baseURL":"http://127.0.0.1:3425","apiKey":"magpie-key-777"}`))
	if err != nil {
		t.Fatalf("discover_magpie failed: %v", err)
	}
	if len(magRaw) > mcpclient.MaxModelOutputBytes {
		t.Fatalf("discover_magpie len=%d > %d", len(magRaw), mcpclient.MaxModelOutputBytes)
	}
	if strings.Contains(magRaw, "magpie-key-777") {
		t.Fatalf("discover_magpie leaked apiKey in success metadata: %s", magRaw)
	}
}

func TestMCPAdminListPerServerShrinking(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, _, _ := newFakeMCPAdminProvider(t)
	p.allServers = map[base.MCPServerID]MCPServerDetail{}
	p.rawHeaders = map[base.MCPServerID]map[string]string{}

	gwID := base.NewMCPServerID()
	notesID := base.NewMCPServerID()
	wikiID := base.NewMCPServerID()

	p.allServers[notesID] = MCPServerDetail{
		ID:             notesID,
		Slug:           "notes",
		Name:           "Notes",
		URL:            "https://notes.example.com/mcp",
		Mode:           model.MCPServerModeDisabled,
		Headers:        map[string]string{"X-Env": "****"},
		TimeoutSeconds: 60,
		ConfigVersion:  1,
	}
	p.allServers[wikiID] = MCPServerDetail{
		ID:             wikiID,
		Slug:           "wiki",
		Name:           "Wiki",
		URL:            "https://wiki.example.com/mcp",
		Mode:           model.MCPServerModeDisabled,
		Headers:        map[string]string{},
		TimeoutSeconds: 60,
		ConfigVersion:  1,
	}

	cat := newTestMCPCatalog(t, p)
	adminCtx := WithAccess(ctx, Access{Subject: auth.LocalAdmin, Management: true})

	warnings250 := make([]string, 0, 250)
	for i := range 250 {
		warnings250 = append(warnings250, fmt.Sprintf("Tool \"tool_%03d\" inputSchema failed validation; degraded to generic object schema", i))
	}
	bigHeaders := map[string]string{}
	for i := range 6 {
		bigHeaders[fmt.Sprintf("X-Big-%d", i)] = fmt.Sprintf("val%d-%s", i, strings.Repeat("H", 3500))
	}

	cases := []struct {
		name  string
		setup func() MCPServerDetail
		check func(t *testing.T, gw mcpAdminListItem)
	}{
		{
			name: "250_schema_warnings",
			setup: func() MCPServerDetail {
				return MCPServerDetail{
					ID:               gwID,
					Slug:             "gateway",
					Name:             "Gateway",
					URL:              "https://gateway.example.com/mcp",
					Mode:             model.MCPServerModeEnabled,
					Headers:          map[string]string{},
					TimeoutSeconds:   60,
					ConfigVersion:    1,
					ToolCount:        250,
					SnapshotWarnings: warnings250,
				}
			},
			check: func(t *testing.T, gw mcpAdminListItem) {
				if gw.SnapshotWarningsOmitted <= 0 {
					t.Fatalf("expected gateway snapshotWarningsOmitted > 0, got %+v", gw)
				}
			},
		},
		{
			name: "6x3500_headers",
			setup: func() MCPServerDetail {
				return MCPServerDetail{
					ID:             gwID,
					Slug:           "gateway",
					Name:           "Gateway",
					URL:            "https://gateway.example.com/mcp",
					Mode:           model.MCPServerModeDisabled,
					Headers:        model.MaskMCPHeaders(bigHeaders),
					TimeoutSeconds: 60,
					ConfigVersion:  1,
				}
			},
			check: func(t *testing.T, gw mcpAdminListItem) {
				if gw.HeadersOmitted <= 0 {
					t.Fatalf("expected gateway headersOmitted > 0, got %+v", gw)
				}
			},
		},
		{
			name: "23KB_lastError",
			setup: func() MCPServerDetail {
				return MCPServerDetail{
					ID:             gwID,
					Slug:           "gateway",
					Name:           "Gateway",
					URL:            "https://gateway.example.com/mcp",
					Mode:           model.MCPServerModeEnabled,
					Headers:        map[string]string{},
					TimeoutSeconds: 60,
					ConfigVersion:  1,
					LastError:      "JSON-RPC initialize error: " + strings.Repeat("err-payload-", 2000),
				}
			},
			check: func(t *testing.T, gw mcpAdminListItem) {
				if gw.LastError == "" || !strings.HasSuffix(gw.LastError, "…") {
					t.Fatalf("expected truncated non-empty gateway lastError, got len=%d", len(gw.LastError))
				}
			},
		},
	}

	for _, tc := range cases {
		p.allServers[gwID] = tc.setup()
		raw, err := cat.Call(adminCtx, "mcp.list", "", jsontext.Value(`{"includeAll":true}`))
		if err != nil {
			t.Fatalf("admin list %s mcp.list(includeAll=true) failed: %v", tc.name, err)
		}
		if len(raw) > mcpclient.MaxModelOutputBytes {
			t.Fatalf("admin list %s len=%d > %d", tc.name, len(raw), mcpclient.MaxModelOutputBytes)
		}
		var out mcpAdminListOutput
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			t.Fatalf("admin list %s invalid JSON: %v", tc.name, err)
		}
		if len(out.Items) != 3 || out.ServersOmitted != 0 {
			t.Fatalf("admin list %s expected all 3 servers with serversOmitted=0, got len=%d omitted=%d", tc.name, len(out.Items), out.ServersOmitted)
		}
		slugs := []string{out.Items[0].Slug, out.Items[1].Slug, out.Items[2].Slug}
		if !slices.Equal(slugs, []string{"gateway", "notes", "wiki"}) {
			t.Fatalf("admin list %s unexpected server slugs: %v", tc.name, slugs)
		}
		if out.Items[1].Headers["X-Env"] != "****" {
			t.Fatalf("admin list %s disturbed short header on notes server: %+v", tc.name, out.Items[1].Headers)
		}
		tc.check(t, out.Items[0])
	}
}

func TestMCPAdminListManyOrdinaryServers(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	for _, count := range []int{32, 40, 60} {
		p, _, _ := newFakeMCPAdminProvider(t)
		p.allServers = map[base.MCPServerID]MCPServerDetail{}
		p.rawHeaders = map[base.MCPServerID]map[string]string{}

		expectedURLs := make(map[string]string, count)
		expectedErrs := make(map[string]string, count)
		for i := range count {
			id := base.NewMCPServerID()
			slug := fmt.Sprintf("srv-%02d", i)
			u := fmt.Sprintf("https://mcp-%02d.internal.example/v1/mcp", i)
			lastErr := ""
			if i%10 == 0 {
				lastErr = fmt.Sprintf("connection refused dialing upstream %s: timeout after 15s", slug)
			}
			expectedURLs[slug] = u
			expectedErrs[slug] = lastErr
			p.allServers[id] = MCPServerDetail{
				ID:             id,
				Slug:           slug,
				Name:           fmt.Sprintf("Server %02d", i),
				URL:            u,
				Mode:           model.MCPServerModeOnDemand,
				Headers:        map[string]string{"Authorization": "Bearer ********"},
				TimeoutSeconds: 60,
				ConfigVersion:  1,
				LastError:      lastErr,
			}
		}

		cat := newTestMCPCatalog(t, p)
		adminCtx := WithAccess(ctx, Access{Subject: auth.LocalAdmin, Management: true})
		raw, err := cat.Call(adminCtx, "mcp.list", "", jsontext.Value(`{"includeAll":true}`))
		if err != nil {
			t.Fatalf("count=%d mcp.list(includeAll=true) failed: %v", count, err)
		}
		if len(raw) > mcpclient.MaxModelOutputBytes {
			t.Fatalf("count=%d len=%d > %d", count, len(raw), mcpclient.MaxModelOutputBytes)
		}
		if strings.Contains(raw, `"headersOmitted":0`) || strings.Contains(raw, `"snapshotWarningsOmitted":0`) {
			t.Fatalf("count=%d emitted zero omitted counters in JSON: %s", count, raw)
		}
		var out mcpAdminListOutput
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			t.Fatalf("count=%d invalid JSON: %v", count, err)
		}
		if len(out.Items)+out.ServersOmitted != count {
			t.Fatalf("count=%d len(items)=%d + omitted=%d != %d", count, len(out.Items), out.ServersOmitted, count)
		}
		if count == 32 && (len(out.Items) != 32 || out.ServersOmitted != 0) {
			t.Fatalf("count=32 expected all 32 full items, got len=%d omitted=%d", len(out.Items), out.ServersOmitted)
		}
		if len(out.Items) < 32 {
			t.Fatalf("count=%d expected at least 32 full items, got %d", count, len(out.Items))
		}
		for _, item := range out.Items {
			if item.URL != expectedURLs[item.Slug] {
				t.Fatalf("count=%d slug=%s url truncated: got %q want %q", count, item.Slug, item.URL, expectedURLs[item.Slug])
			}
			if item.LastError != expectedErrs[item.Slug] {
				t.Fatalf("count=%d slug=%s lastError truncated: got %q want %q", count, item.Slug, item.LastError, expectedErrs[item.Slug])
			}
			if item.Headers["Authorization"] != "Bearer ********" {
				t.Fatalf("count=%d slug=%s short header lost: %+v", count, item.Slug, item.Headers)
			}
		}
	}
}
