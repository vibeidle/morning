package task

import (
	"context"
	"encoding/json/jsontext"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/vibeidle/morning/internal/agent"
	agentdb "github.com/vibeidle/morning/internal/agent/db"
	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/admin"
	"github.com/vibeidle/morning/internal/morning/service/ai"
	"github.com/vibeidle/morning/internal/morning/service/apikey"
	mcpsvc "github.com/vibeidle/morning/internal/morning/service/mcp"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

type spyPendingActionEnqueuer struct {
	mu    sync.Mutex
	items []morningtool.PendingActionEnqueueInput
}

func (s *spyPendingActionEnqueuer) EnqueuePendingAction(_ context.Context, in morningtool.PendingActionEnqueueInput) (model.PendingAction, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.items = append(s.items, in)
	return model.PendingAction{ID: base.NewPendingActionID(), ToolID: in.ToolID}, true, nil
}

func (s *spyPendingActionEnqueuer) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.items)
}

func newTaskMCPServer(t *testing.T) (url string, kbSearchCnt, docWriteCnt *atomic.Int32) {
	t.Helper()
	kbSearchCnt = &atomic.Int32{}
	docWriteCnt = &atomic.Int32{}

	srv := mcp.NewServer(&mcp.Implementation{Name: "kb-server", Version: "1.0.0"}, &mcp.ServerOptions{
		Instructions: "Search before writing.",
	})
	srv.AddTool(&mcp.Tool{
		Name:        "kb_search",
		Title:       "KB Search",
		Description: "Search KB articles",
		InputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{"q": map[string]any{"type": "string"}},
		},
	}, func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		kbSearchCnt.Add(1)
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"hits":["doc-1"]}`}}}, nil
	})
	srv.AddTool(&mcp.Tool{
		Name:        "doc_write",
		Title:       "Doc Write",
		Description: "Write KB document",
		InputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{"title": map[string]any{"type": "string"}},
		},
	}, func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		docWriteCnt.Add(1)
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"written":true}`}}}, nil
	})
	srv.AddResource(&mcp.Resource{URI: "kb://doc/1", Name: "Doc 1", MIMEType: "text/plain"}, func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, Text: "doc body"}}}, nil
	})

	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)
	ts := httptest.NewServer(handler)
	t.Cleanup(ts.Close)
	return ts.URL, kbSearchCnt, docWriteCnt
}

// TestBackgroundAgentMCPInstructionsTrialLiveAndReadOnlyAC6 verifies AC-6:
// - Background standard Automation instructions include [available MCP servers] summary.
// - /trial intercepts mcp.kb.doc_write as ProposedAction without dispatching remote tools/call.
// - Live run executes mcp.kb.doc_write directly without queueing a PendingAction.
// - read_only Automation rejects MCP server tools even when the tool mode is enabled.
func TestBackgroundAgentMCPInstructionsTrialLiveAndReadOnlyAC6(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		mcpURL, kbSearchCnt, docWriteCnt := newTaskMCPServer(t)

		mcpSvc := mcpsvc.New(store, mcpsvc.Options{Version: "test"})
		t.Cleanup(func() { _ = mcpSvc.Close() })
		kb, err := mcpSvc.Create(ctx, mcpsvc.CreateInput{
			Slug:        "kb",
			Name:        "Knowledge Base",
			Description: "Shared docs",
			URL:         mcpURL,
			Mode:        model.MCPServerModeOnDemand,
			ToolModes: map[string]string{
				"kb_search": model.MCPServerModeEnabled,
			},
		}, true)
		if err != nil {
			t.Fatalf("mcpSvc.Create: %v", err)
		}

		agentStore := agentdb.New(h)
		agents := agent.NewService(agentStore)
		t.Cleanup(agents.Close)

		keys := apikey.New(store)
		accounts, err := admin.New(ctx, store, nil, keys, "", "")
		if err != nil {
			t.Fatal(err)
		}
		reg, err := agenttool.NewRegistry(morningtool.MCPEntries(accounts, mcpSvc))
		if err != nil {
			t.Fatal(err)
		}
		aiSvc := ai.New(store, nil, reg, nil)
		cat := morningtool.NewCatalog(accounts, aiSvc, reg, nil)
		cat.SetBotChecker(store)
		cat.SetMCP(mcpSvc)
		spyPA := &spyPendingActionEnqueuer{}
		cat.SetPendingActionEnqueuer(spyPA)
		if err := reg.Register(cat.Entries()...); err != nil {
			t.Fatal(err)
		}

		var mu sync.Mutex
		var seenReqs []llm.Request
		var mode atomic.Int32 // 1 = doc_write (trial/live), 2 = read_only search + kb_search
		var step atomic.Int32
		modelFn := historyModelFunc(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			mu.Lock()
			seenReqs = append(seenReqs, req)
			mu.Unlock()
			if step.Add(1) == 1 {
				switch mode.Load() {
				case 1:
					call := llm.ToolCall{
						ID:        "tc_doc_write",
						Name:      "call",
						Arguments: jsontext.Value(`{"name":"mcp.kb.doc_write","args":{"title":"auto-doc"}}`),
					}
					return llm.Response{
						Status:    "completed",
						ToolCalls: []llm.ToolCall{call},
						Message:   llm.Message{Role: llm.RoleAssistant, Parts: []llm.Part{{Type: llm.PartToolCall, ToolCall: &call}}},
					}, nil
				case 2:
					searchCall := llm.ToolCall{
						ID:        "tc_ro_search",
						Name:      "search",
						Arguments: jsontext.Value(`{"domain":"mcp"}`),
					}
					kbCall := llm.ToolCall{
						ID:        "tc_ro_kb",
						Name:      "call",
						Arguments: jsontext.Value(`{"name":"mcp.kb.kb_search","args":{"q":"policy"}}`),
					}
					return llm.Response{
						Status:    "completed",
						ToolCalls: []llm.ToolCall{searchCall, kbCall},
						Message: llm.Message{Role: llm.RoleAssistant, Parts: []llm.Part{
							{Type: llm.PartToolCall, ToolCall: &searchCall},
							{Type: llm.PartToolCall, ToolCall: &kbCall},
						}},
					}, nil
				}
			}
			return llm.Response{
				Status:  "completed",
				Text:    "Done.",
				Message: llm.TextMessage(llm.RoleAssistant, "Done."),
			}, nil
		})
		fixedModel := llm.ResolvedModel{
			ModelID:   "fixture",
			Protocol:  "openai-responses",
			ForwardID: "fixture",
			Info:      llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, ToolCalling: true},
		}

		service := windowFixture(t, h, store, emptyChannels{}, nil, &recordingPublisher{})
		service.accounts = accounts
		service.SetSkills(aiSvc)
		service.SetAgentRuntime(cat, fixedResources{model: fixedModel}, modelFn, agents, nil)

		stdBindings := []model.MCPBinding{{ServerID: kb.ID, Tools: []string{"doc_write"}}}
		stdRule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:           new("KB Sync Standard"),
			Trigger:        new("manual"),
			PermissionMode: new(model.ChatPermissionStandard),
			MCPBindings:    &stdBindings,
			Action:         &model.AutomationAction{Kind: "agent", Prompt: "Update KB document", MaxSteps: 4},
		})
		if err != nil {
			t.Fatalf("Create standard rule: %v", err)
		}

		mode.Store(1)
		step.Store(0)
		trialRes, err := service.Trial(ctx, auth.LocalAdmin, stdRule.ID, model.TrialInput{})
		if err != nil {
			t.Fatalf("Trial: %v", err)
		}
		if !trialRes.Executed {
			t.Fatalf("expected trial to execute agent loop: %+v", trialRes)
		}
		if docWriteCnt.Load() != 0 {
			t.Fatalf("trial must not dispatch remote tools/call; docWriteCnt = %d", docWriteCnt.Load())
		}
		if len(trialRes.ProposedActions) != 1 || trialRes.ProposedActions[0].Tool != "mcp.kb.doc_write" {
			t.Fatalf("expected ProposedAction for mcp.kb.doc_write, got %+v", trialRes.ProposedActions)
		}
		mu.Lock()
		trialInst := seenReqs[0].Instructions
		mu.Unlock()
		for _, want := range []string{
			"[available MCP servers]",
			"search({domain:\"mcp\"})",
			"mcp.list",
			"- MCP Knowledge Base (mcp.kb.*, 2 tools): Shared docs",
		} {
			if !strings.Contains(trialInst, want) {
				t.Fatalf("background agent instructions missing %q:\n%s", want, trialInst)
			}
		}
		if strings.Contains(trialInst, "2 tools, resources") {
			t.Fatalf("partial tool binding must not advertise resources in agent instructions:\n%s", trialInst)
		}

		step.Store(0)
		mu.Lock()
		seenReqs = nil
		mu.Unlock()
		liveRun, err := service.Start(ctx, auth.LocalAdmin, stdRule.ID)
		if err != nil {
			t.Fatalf("Start standard rule: %v", err)
		}
		if err := service.engine.Wait(ctx, liveRun.ID); err != nil {
			t.Fatalf("Wait liveRun: %v", err)
		}
		finished, err := service.records.Run(ctx, liveRun.ID)
		if err != nil || finished.Status != "succeeded" {
			t.Fatalf("live standard run = %+v err=%v", finished, err)
		}
		if docWriteCnt.Load() != 1 {
			t.Fatalf("live standard run docWriteCnt = %d, want 1", docWriteCnt.Load())
		}
		if spyPA.count() != 0 {
			t.Fatalf("live standard MCP call must not enqueue PendingAction; got %d", spyPA.count())
		}

		roBindings := []model.MCPBinding{{ServerID: kb.ID, AllTools: true}}
		roRule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:           new("KB ReadOnly Rule"),
			Trigger:        new("manual"),
			PermissionMode: new(model.ChatPermissionReadOnly),
			MCPBindings:    &roBindings,
			Action:         &model.AutomationAction{Kind: "agent", Prompt: "Try reading KB via MCP", MaxSteps: 4},
		})
		if err != nil {
			t.Fatalf("Create read_only rule: %v", err)
		}
		mode.Store(2)
		step.Store(0)
		mu.Lock()
		seenReqs = nil
		mu.Unlock()
		roRun, err := service.Start(ctx, auth.LocalAdmin, roRule.ID)
		if err != nil {
			t.Fatalf("Start read_only rule: %v", err)
		}
		if err := service.engine.Wait(ctx, roRun.ID); err != nil {
			t.Fatalf("Wait roRun: %v", err)
		}
		if kbSearchCnt.Load() != 0 {
			t.Fatalf("read_only automation must block mcp.kb.kb_search; kbSearchCnt = %d", kbSearchCnt.Load())
		}
		mu.Lock()
		roReq2 := seenReqs[1]
		mu.Unlock()
		var roSearchOut string
		var roCallMsg llm.Message
		for _, m := range roReq2.Messages {
			if m.Role == llm.RoleTool && m.ToolCallID == "tc_ro_search" {
				roSearchOut = m.Text()
			}
			if m.Role == llm.RoleTool && m.ToolCallID == "tc_ro_kb" {
				roCallMsg = m
			}
		}
		if strings.Contains(roSearchOut, "mcp.kb.kb_search") || strings.Contains(roSearchOut, "mcp.kb.doc_write") {
			t.Fatalf("read_only search({domain:mcp}) leaked MCP server tools: %s", roSearchOut)
		}
		if !roCallMsg.IsError {
			t.Fatalf("read_only call to mcp.kb.kb_search must return error, got: %s", roCallMsg.Text())
		}
	})
}

// TestAnonymousBackgroundRunRestrictsToEnabledOnlyAC4M1 verifies AC-4 (M1):
// An analyze.summarize-style one-off background Run (PermissionMode=standard, RunID!=empty,
// BotID==empty, AutomationID==empty, Governance==nil) sees ONLY enabled MCP tools and cannot
// see or invoke on_demand tools.
func TestAnonymousBackgroundRunRestrictsToEnabledOnlyAC4M1(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		mcpURL, kbSearchCnt, docWriteCnt := newTaskMCPServer(t)

		mcpSvc := mcpsvc.New(store, mcpsvc.Options{Version: "test"})
		t.Cleanup(func() { _ = mcpSvc.Close() })
		kb, err := mcpSvc.Create(ctx, mcpsvc.CreateInput{
			Slug:        "kb",
			Name:        "Knowledge Base",
			Description: "Shared docs",
			URL:         mcpURL,
			Mode:        model.MCPServerModeOnDemand,
			ToolModes: map[string]string{
				"kb_search": model.MCPServerModeEnabled,
			},
		}, true)
		if err != nil {
			t.Fatalf("mcpSvc.Create: %v", err)
		}

		bindings, err := sqltype.EncodeJSON([]model.MCPBinding{{ServerID: kb.ID, Tools: []string{"kb_search"}}})
		if err != nil {
			t.Fatal(err)
		}
		botA := model.Bot{ID: base.NewBotID(), Slug: "bot-m1", Name: "Bot M1", Enabled: true, MCPBindings: bindings}
		if err := store.CreateBot(ctx, &botA); err != nil {
			t.Fatal(err)
		}

		agentStore := agentdb.New(h)
		agents := agent.NewService(agentStore)
		t.Cleanup(agents.Close)

		keys := apikey.New(store)
		accounts, err := admin.New(ctx, store, nil, keys, "", "")
		if err != nil {
			t.Fatal(err)
		}
		reg, err := agenttool.NewRegistry(morningtool.MCPEntries(accounts, mcpSvc))
		if err != nil {
			t.Fatal(err)
		}
		aiSvc := ai.New(store, nil, reg, nil)
		cat := morningtool.NewCatalog(accounts, aiSvc, reg, nil)
		cat.SetBotChecker(store)
		cat.SetMCP(mcpSvc)
		if err := reg.Register(cat.Entries()...); err != nil {
			t.Fatal(err)
		}

		var mu sync.Mutex
		var seenReqs []llm.Request
		var step atomic.Int32
		modelFn := historyModelFunc(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			mu.Lock()
			seenReqs = append(seenReqs, req)
			mu.Unlock()
			if step.Add(1) == 1 {
				searchCall := llm.ToolCall{ID: "m1_search", Name: "search", Arguments: jsontext.Value(`{"domain":"mcp"}`)}
				enabledCall := llm.ToolCall{ID: "m1_enabled", Name: "call", Arguments: jsontext.Value(`{"name":"mcp.kb.kb_search","args":{"q":"summary"}}`)}
				onDemandCall := llm.ToolCall{ID: "m1_ondemand", Name: "call", Arguments: jsontext.Value(`{"name":"mcp.kb.doc_write","args":{"title":"escape"}}`)}
				return llm.Response{
					Status:    "completed",
					ToolCalls: []llm.ToolCall{searchCall, enabledCall, onDemandCall},
					Message: llm.Message{Role: llm.RoleAssistant, Parts: []llm.Part{
						{Type: llm.PartToolCall, ToolCall: &searchCall},
						{Type: llm.PartToolCall, ToolCall: &enabledCall},
						{Type: llm.PartToolCall, ToolCall: &onDemandCall},
					}},
				}, nil
			}
			return llm.Response{Status: "completed", Text: "Summary finished.", Message: llm.TextMessage(llm.RoleAssistant, "Summary finished.")}, nil
		})
		fixedModel := llm.ResolvedModel{
			ModelID:   "fixture",
			Protocol:  "openai-responses",
			ForwardID: "fixture",
			Info:      llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, ToolCalling: true},
		}

		service := windowFixture(t, h, store, emptyChannels{}, nil, &recordingPublisher{})
		service.accounts = accounts
		service.SetSkills(aiSvc)
		service.SetAgentRuntime(cat, fixedResources{model: fixedModel}, modelFn, agents, nil)

		runID := base.NewRunID()
		cfg := model.RunConfig{
			Name:           "Analyze Summary · test",
			Subject:        auth.LocalAdmin,
			Origin:         model.RunOrigin{Kind: model.RunOriginChat},
			RunKind:        model.RunKindAnalysis,
			PermissionMode: model.ChatPermissionStandard,
			Action:         &model.AutomationAction{Kind: "agent", Prompt: "Summarize session", MaxSteps: 4},
			MaxSteps:       4,
			EndAt:          time.Now().UTC(),
		}
		rawCfg, err := sqltype.EncodeJSON(cfg)
		if err != nil {
			t.Fatal(err)
		}
		admitted, err := service.AdmitOneOff(ctx, model.RunAssignment{
			ID:         runID,
			Lane:       string(runID),
			Subject:    auth.LocalAdmin,
			OriginKind: model.RunOriginChat,
			Config:     rawCfg,
		}, nil)
		if err != nil {
			t.Fatalf("AdmitOneOff: %v", err)
		}
		if err := service.engine.Wait(ctx, admitted.Run().ID); err != nil {
			t.Fatalf("Wait anonymous run: %v", err)
		}

		if kbSearchCnt.Load() != 1 {
			t.Fatalf("anonymous background run should execute enabled kb_search; count = %d, want 1", kbSearchCnt.Load())
		}
		if docWriteCnt.Load() != 0 {
			t.Fatalf("M1 violation: anonymous background run executed on_demand doc_write (%d times)", docWriteCnt.Load())
		}

		mu.Lock()
		req1 := seenReqs[0]
		req2 := seenReqs[1]
		mu.Unlock()
		if !strings.Contains(req1.Instructions, "- MCP Knowledge Base (mcp.kb.*, 1 tools): Shared docs") {
			t.Fatalf("anonymous background run instructions must only count the 1 enabled tool:\n%s", req1.Instructions)
		}
		var searchOut string
		var enabledMsg, onDemandMsg llm.Message
		for _, m := range req2.Messages {
			if m.Role != llm.RoleTool {
				continue
			}
			switch m.ToolCallID {
			case "m1_search":
				searchOut = m.Text()
			case "m1_enabled":
				enabledMsg = m
			case "m1_ondemand":
				onDemandMsg = m
			}
		}
		if !strings.Contains(searchOut, "mcp.kb.kb_search") || strings.Contains(searchOut, "mcp.kb.doc_write") {
			t.Fatalf("anonymous run search({domain:mcp}) = %s", searchOut)
		}
		if enabledMsg.IsError {
			t.Fatalf("enabled kb_search failed unexpectedly: %s", enabledMsg.Text())
		}
		if !onDemandMsg.IsError {
			t.Fatalf("M1 violation: on_demand doc_write did not fail: %s", onDemandMsg.Text())
		}
	})
}
