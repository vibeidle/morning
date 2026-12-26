package chat

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/mcpclient"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/ai"
	mcpsvc "github.com/vibeidle/morning/internal/morning/service/mcp"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

type chatMCPServerHarness struct {
	server      *httptest.Server
	kbSearchCnt atomic.Int32
	notesCnt    atomic.Int32
	docWriteCnt atomic.Int32
	dangerCnt   atomic.Int32
	bigReadCnt  atomic.Int32
	flakyCnt    atomic.Int32
}

func newChatMCPServerHarness(t *testing.T) *chatMCPServerHarness {
	t.Helper()
	h := &chatMCPServerHarness{}
	srv := mcp.NewServer(&mcp.Implementation{Name: "kb-server", Version: "1.0.0"}, &mcp.ServerOptions{
		Instructions: "Use kb_search before editing documents.",
	})
	srv.AddTool(&mcp.Tool{
		Name:        "kb_search",
		Title:       "KB Search",
		Description: "Search knowledge base",
		InputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{"q": map[string]any{"type": "string"}},
		},
	}, func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		h.kbSearchCnt.Add(1)
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"hits":["doc-1"]}`}}}, nil
	})
	srv.AddTool(&mcp.Tool{
		Name:        "notes_read",
		Title:       "Notes Read",
		Description: "Read notes from KB",
		InputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{"id": map[string]any{"type": "string"}},
		},
	}, func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		h.notesCnt.Add(1)
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"note":"ok"}`}}}, nil
	})
	srv.AddTool(&mcp.Tool{
		Name:        "doc_write",
		Title:       "Doc Write",
		Description: "Write a KB document",
		InputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{"title": map[string]any{"type": "string"}},
		},
	}, func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		h.docWriteCnt.Add(1)
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"saved":true}`}}}, nil
	})
	srv.AddTool(&mcp.Tool{
		Name:        "danger_op",
		Title:       "Danger Op",
		Description: "Disabled dangerous operation",
		InputSchema: map[string]any{"type": "object"},
	}, func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		h.dangerCnt.Add(1)
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "danger"}}}, nil
	})
	srv.AddTool(&mcp.Tool{
		Name:        "big_read",
		Title:       "Big Read",
		Description: "Return 40 KiB of text",
		InputSchema: map[string]any{"type": "object"},
	}, func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		h.bigReadCnt.Add(1)
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: strings.Repeat("B", 40*1024)}}}, nil
	})
	srv.AddTool(&mcp.Tool{
		Name:        "flaky_write",
		Title:       "Flaky Write",
		Description: "Returns HTTP 500 after dispatch",
		InputSchema: map[string]any{"type": "object"},
	}, func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "unreachable"}}}, nil
	})
	srv.AddResource(&mcp.Resource{URI: "kb://doc/1", Name: "Doc 1", MIMEType: "text/plain"}, func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, MIMEType: "text/plain", Text: "resource body"}}}, nil
	})

	baseHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)
	h.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			raw, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, "read body failed", http.StatusInternalServerError)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(raw))
			if bytes.Contains(raw, []byte(`"tools/call"`)) && bytes.Contains(raw, []byte(`"flaky_write"`)) {
				h.flakyCnt.Add(1)
				http.Error(w, "upstream crash after dispatch", http.StatusInternalServerError)
				return
			}
		}
		baseHandler.ServeHTTP(w, r)
	}))
	t.Cleanup(h.server.Close)
	return h
}

func wireMCPService(t *testing.T, f *turnFixture, store *db.Store, url string, mode string, toolModes map[string]string) (*mcpsvc.Service, mcpsvc.MCPServerDetail) {
	t.Helper()
	mcpSvc := mcpsvc.New(store, mcpsvc.Options{
		Version:        "test",
		ManagerOptions: &mcpclient.ManagerOptions{MaxReconnectRetries: 1},
	})
	t.Cleanup(func() { _ = mcpSvc.Close() })
	detail, err := mcpSvc.Create(t.Context(), mcpsvc.CreateInput{
		Slug:        "kb",
		Name:        "Knowledge Base",
		Description: "Internal KB",
		URL:         url,
		Mode:        mode,
		ToolModes:   toolModes,
	}, true)
	if err != nil {
		t.Fatalf("mcpSvc.Create: %v", err)
	}
	f.catalog.SetMCP(mcpSvc)
	if err := f.service.tools.Register(morningtool.MCPEntries(f.service.accounts, mcpSvc)...); err != nil {
		t.Fatalf("register MCPEntries: %v", err)
	}
	return mcpSvc, detail
}

// TestChatMCPUnboundAndBotBoundAC2AC3 verifies AC-2 and AC-3:
//  1. Unbound management Chat in standard mode sees enabled + on_demand MCP tools and runs both
//     direct call and execute/morning.call without triggering a 4A approval card.
//  2. Bot-bound Chat strictly enforces the Bot's MCPBindings across frozen CapabilityMap,
//     subsequent turnContext deltas, search, call, and resource tools.
func TestChatMCPUnboundAndBotBoundAC2AC3(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		harness := newChatMCPServerHarness(t)

		var mu sync.Mutex
		var seenRequests []llm.Request
		var phase atomic.Int32
		var step atomic.Int32

		f := newTurnFixture(t, store, handle, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			mu.Lock()
			seenRequests = append(seenRequests, req)
			mu.Unlock()
			s := step.Add(1)
			switch phase.Load() {
			case 1:
				switch s {
				case 1:
					return toolCallsResponse(
						catalogCall("c_write", "mcp.kb.doc_write", []byte(`{"title":"direct"}`)),
						llm.ToolCall{
							ID:        "c_exec",
							Name:      "execute",
							Arguments: jsontext.Value(`{"code":"export default () => morning.call('mcp.kb.doc_write', {title: 'script'})"}`),
						},
						catalogCall("c_list", "mcp.list", []byte(`{"server":"kb"}`)),
					), nil
				default:
					return llm.Response{Status: "completed", Text: "unbound done", Message: llm.TextMessage(llm.RoleAssistant, "unbound done")}, nil
				}
			case 2:
				switch s {
				case 1:
					return toolCallsResponse(
						llm.ToolCall{ID: "b_search", Name: "search", Arguments: jsontext.Value(`{"domain":"mcp"}`)},
						catalogCall("b_notes", "mcp.kb.notes_read", []byte(`{"id":"n1"}`)),
						catalogCall("b_doc", "mcp.kb.doc_write", []byte(`{"title":"blocked"}`)),
						catalogCall("b_res", "mcp.resource_list", []byte(`{"server":"kb"}`)),
					), nil
				default:
					return llm.Response{Status: "completed", Text: "bot turn 1 done", Message: llm.TextMessage(llm.RoleAssistant, "bot turn 1 done")}, nil
				}
			default:
				return llm.Response{Status: "completed", Text: "delta checked", Message: llm.TextMessage(llm.RoleAssistant, "delta checked")}, nil
			}
		})
		f.service.settings = turnSettings{`{"permissionMode":"standard","maxSteps":6,"timeoutSeconds":30}`}

		mcpSvc, kb := wireMCPService(t, f, store, harness.server.URL, model.MCPServerModeOnDemand, map[string]string{
			"kb_search": model.MCPServerModeEnabled,
			"danger_op": model.MCPServerModeDisabled,
		})

		phase.Store(1)
		step.Store(0)
		unboundExec := f.send(t, "Use MCP kb directly and in execute")
		f.wait(t, unboundExec)

		if harness.docWriteCnt.Load() != 2 {
			t.Fatalf("unbound Chat doc_write calls = %d, want 2 (1 direct call + 1 execute)", harness.docWriteCnt.Load())
		}
		if harness.dangerCnt.Load() != 0 {
			t.Fatalf("disabled danger_op called %d times, want 0", harness.dangerCnt.Load())
		}
		unboundMsgs := f.messages(t)
		var unboundReply model.ChatMessage
		for _, m := range unboundMsgs {
			if !m.IsSelf {
				unboundReply = m
			}
		}
		if unboundReply.Status != model.MessageStatusSucceeded {
			t.Fatalf("unbound Chat turn status = %q, want succeeded (no approval card)", unboundReply.Status)
		}

		mu.Lock()
		unboundReq1 := seenRequests[0]
		unboundReq2 := seenRequests[1]
		mu.Unlock()
		if !strings.Contains(unboundReq1.Instructions, "- MCP Knowledge Base (mcp.kb.*, 5 tools, resources): Internal KB") {
			t.Fatalf("unbound Chat frozen instructions missing expected MCP capability line:\n%s", unboundReq1.Instructions)
		}
		// Check mcp.list({server:"kb"}) returned full instructions and accessible tools (without danger_op).
		var listOutput string
		for _, msg := range unboundReq2.Messages {
			if msg.Role == llm.RoleTool && msg.ToolCallID == "c_list" {
				listOutput = msg.Text()
			}
		}
		if !strings.Contains(listOutput, "Use kb_search before editing documents.") ||
			!strings.Contains(listOutput, "mcp.kb.doc_write") ||
			strings.Contains(listOutput, "mcp.kb.danger_op") {
			t.Fatalf("unexpected mcp.list output: %s", listOutput)
		}

		partialBindings, err := sqltype.EncodeJSON([]model.MCPBinding{{
			ServerID: kb.ID,
			AllTools: false,
			Tools:    []string{"notes_read"},
		}})
		if err != nil {
			t.Fatal(err)
		}
		botA := model.Bot{
			ID:          base.NewBotID(),
			Slug:        "bot-a",
			Name:        "Bot A",
			Enabled:     true,
			SoulPath:    "/bots/bot-a/SOUL",
			MCPBindings: partialBindings,
		}
		if err := store.CreateBot(ctx, &botA); err != nil {
			t.Fatalf("CreateBot: %v", err)
		}
		botIDStr := string(botA.ID)
		botSess, err := f.service.CreateSession(ctx, f.subject, "Bot A Chat", model.ChatSessionUpdate{BotID: &botIDStr})
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		botRef := model.SessionRef{SessionID: botSess.ID}

		phase.Store(2)
		step.Store(0)
		mu.Lock()
		seenRequests = nil
		mu.Unlock()

		botExec1, err := f.service.Start(ctx, f.subject, botRef, model.OutboxContentItem{Type: base.MessageTypeText, Content: "Check MCP tools"}, nil)
		if err != nil {
			t.Fatalf("Start bot turn 1: %v", err)
		}
		f.wait(t, botExec1)

		if harness.notesCnt.Load() != 1 {
			t.Fatalf("Bot A notes_read calls = %d, want 1", harness.notesCnt.Load())
		}
		if harness.docWriteCnt.Load() != 2 {
			t.Fatalf("Bot A must not be able to invoke unbound doc_write; count = %d, want 2", harness.docWriteCnt.Load())
		}

		mu.Lock()
		botReq1 := seenRequests[0]
		botReq2 := seenRequests[1]
		mu.Unlock()
		if !strings.Contains(botReq1.Instructions, "- MCP Knowledge Base (mcp.kb.*, 2 tools): Internal KB") {
			t.Fatalf("Bot A frozen instructions must reflect 2 tools without resources:\n%s", botReq1.Instructions)
		}
		if strings.Contains(botReq1.Instructions, "mcp.kb.*, 2 tools, resources") {
			t.Fatalf("Bot A with partial tool binding must not advertise resources:\n%s", botReq1.Instructions)
		}

		toolOutputs := map[string]llm.Message{}
		for _, msg := range botReq2.Messages {
			if msg.Role == llm.RoleTool {
				toolOutputs[msg.ToolCallID] = msg
			}
		}
		searchOut := toolOutputs["b_search"].Text()
		for _, want := range []string{"mcp.kb.kb_search", "mcp.kb.notes_read", "mcp.list"} {
			if !strings.Contains(searchOut, want) {
				t.Fatalf("Bot A search({domain:mcp}) missing %q: %s", want, searchOut)
			}
		}
		for _, forbid := range []string{"mcp.kb.doc_write", "mcp.kb.danger_op", "mcp.resource_list", "mcp.resource_read"} {
			if strings.Contains(searchOut, forbid) {
				t.Fatalf("Bot A search({domain:mcp}) leaked forbidden tool %q: %s", forbid, searchOut)
			}
		}
		if toolOutputs["b_notes"].IsError {
			t.Fatalf("Bot A bound notes_read unexpectedly failed: %s", toolOutputs["b_notes"].Text())
		}
		if !toolOutputs["b_doc"].IsError {
			t.Fatalf("Bot A unbound doc_write must fail: %s", toolOutputs["b_doc"].Text())
		}
		if !toolOutputs["b_res"].IsError {
			t.Fatalf("Bot A partial binding mcp.resource_list must fail: %s", toolOutputs["b_res"].Text())
		}

		allBindings, err := sqltype.EncodeJSON([]model.MCPBinding{{ServerID: kb.ID, AllTools: true}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.UpdateBot(ctx, botA.ID, map[string]any{"mcp_bindings": allBindings}); err != nil {
			t.Fatalf("UpdateBot: %v", err)
		}
		phase.Store(3)
		step.Store(0)
		mu.Lock()
		seenRequests = nil
		mu.Unlock()
		botExec2, err := f.service.Start(ctx, f.subject, botRef, model.OutboxContentItem{Type: base.MessageTypeText, Content: "Turn 2 after allTools"}, nil)
		if err != nil {
			t.Fatalf("Start bot turn 2: %v", err)
		}
		f.wait(t, botExec2)

		mu.Lock()
		turn2Req := seenRequests[0]
		mu.Unlock()
		if turn2Req.Instructions != botReq1.Instructions {
			t.Fatalf("Bot A turn 2 instructions drifted from frozen turn 1 (KV cache break)")
		}
		turn2Input := turn2Req.Messages[len(turn2Req.Messages)-1].Text()
		if !strings.Contains(turn2Input, "MCP server updated: Knowledge Base (mcp.kb.*, 5 tools, resources): Internal KB") {
			t.Fatalf("turn 2 turnContext missing MCP update delta:\n%s", turn2Input)
		}

		disabledMode := model.MCPServerModeDisabled
		if _, err := mcpSvc.Update(ctx, kb.ID, model.MCPServerChanges{Mode: &disabledMode}); err != nil {
			t.Fatalf("mcpSvc.Update disabled: %v", err)
		}
		mu.Lock()
		seenRequests = nil
		mu.Unlock()
		botExec3, err := f.service.Start(ctx, f.subject, botRef, model.OutboxContentItem{Type: base.MessageTypeText, Content: "Turn 3 after disable"}, nil)
		if err != nil {
			t.Fatalf("Start bot turn 3: %v", err)
		}
		f.wait(t, botExec3)

		mu.Lock()
		turn3Req := seenRequests[0]
		mu.Unlock()
		turn3Input := turn3Req.Messages[len(turn3Req.Messages)-1].Text()
		if !strings.Contains(turn3Input, "MCP server removed: Knowledge Base (mcp.kb.*)") {
			t.Fatalf("turn 3 turnContext missing MCP removal delta:\n%s", turn3Input)
		}
	})
}

// TestChatMCPProjectionCardsUnknownOutcomeAndTruncationAC10 verifies AC-10 (M8 + B-8):
// - External MCP server tools (mcp.<slug>.<tool>) project call cards with kind="command".
// - >20 KiB responses persist TruncatedBytes > 0 and OutputTruncated = true across both live and rebuilt rows/cards.
// - Post-dispatch HTTP 500 failures persist Outcome = "unknown" across both live and rebuilt rows/cards without aborting the turn.
func TestChatMCPProjectionCardsUnknownOutcomeAndTruncationAC10(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		harness := newChatMCPServerHarness(t)

		var step atomic.Int32
		f := newTurnFixture(t, store, handle, func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			if step.Add(1) == 1 {
				return toolCallsResponse(
					catalogCall("c_ok", "mcp.kb.doc_write", []byte(`{"title":"card"}`)),
					catalogCall("c_big", "mcp.kb.big_read", []byte(`{}`)),
					catalogCall("c_500", "mcp.kb.flaky_write", []byte(`{}`)),
				), nil
			}
			return llm.Response{
				Status:  "completed",
				Text:    "Reported all three MCP calls.",
				Message: llm.TextMessage(llm.RoleAssistant, "Reported all three MCP calls."),
			}, nil
		})
		f.service.settings = turnSettings{`{"permissionMode":"standard","maxSteps":6,"timeoutSeconds":30}`}

		wireMCPService(t, f, store, harness.server.URL, model.MCPServerModeEnabled, nil)

		exec := f.send(t, "Run normal, truncated, and failing MCP tools")
		f.wait(t, exec)

		if harness.flakyCnt.Load() != 1 {
			t.Fatalf("flaky_write HTTP 500 must not be retried; count = %d, want 1", harness.flakyCnt.Load())
		}

		turn := turnMessage(t, f)
		if turn.Status != model.MessageStatusSucceeded {
			t.Fatalf("turn status = %q, want succeeded (MCP 500 must not abort turn)", turn.Status)
		}

		msgData, err := turn.Payload.Decode[model.BuiltinMessageData]()
		if err != nil {
			t.Fatalf("decode turn payload: %v", err)
		}
		cardsByName := make(map[string]model.ProjectedCall, len(msgData.CallCards))
		for _, card := range msgData.CallCards {
			cardsByName[card.Name] = card
		}
		for _, wantName := range []string{"mcp.kb.doc_write", "mcp.kb.big_read", "mcp.kb.flaky_write"} {
			if _, ok := cardsByName[wantName]; !ok {
				t.Fatalf("CallCards missing %q; got %+v", wantName, msgData.CallCards)
			}
		}

		okCard := cardsByName["mcp.kb.doc_write"]
		if okCard.Status != model.MessageStatusSucceeded || okCard.Outcome != "" || okCard.TruncatedBytes != 0 {
			t.Fatalf("unexpected doc_write card: %+v", okCard)
		}

		bigCard := cardsByName["mcp.kb.big_read"]
		if bigCard.Status != model.MessageStatusSucceeded || !bigCard.OutputTruncated || bigCard.TruncatedBytes <= 0 {
			t.Fatalf("big_read card must carry OutputTruncated=true and TruncatedBytes>0: %+v", bigCard)
		}
		if len(bigCard.Output) > mcpclient.MaxModelOutputBytes {
			t.Fatalf("big_read output len = %d, want <= %d", len(bigCard.Output), mcpclient.MaxModelOutputBytes)
		}

		flakyCard := cardsByName["mcp.kb.flaky_write"]
		if flakyCard.Status != model.MessageStatusFailed || flakyCard.Outcome != "unknown" {
			t.Fatalf("flaky_write card must carry Status=failed and Outcome=unknown: %+v", flakyCard)
		}

		if msgData.ToolSummary == nil {
			t.Fatalf("ToolSummary missing")
		}
		for _, item := range msgData.ToolSummary.Items {
			if model.IsMCPServerTool(item.Name) && item.Kind != "command" {
				t.Fatalf("ToolSummary item %q kind = %q, want command", item.Name, item.Kind)
			}
		}

		entries, err := f.service.runEntries(ctx, exec.AgentSessionID, exec.InputEntryID, 0)
		if err != nil {
			t.Fatalf("runEntries: %v", err)
		}
		rebuiltRows, err := f.service.entryRows(ctx, f.ref.SessionID, turn.ID, entries, nil)
		if err != nil {
			t.Fatalf("entryRows: %v", err)
		}
		storedRows := turnBlocks(t, store, f.ref, turn.ID).Items

		for label, rows := range map[string][]model.Submessage{"stored": storedRows, "rebuilt": rebuiltRows} {
			byName := map[string]model.SubmessageData{}
			for _, row := range rows {
				if row.Type != model.SubmessageTypeTool {
					continue
				}
				d, dErr := row.DecodeSubmessageData()
				if dErr != nil {
					t.Fatalf("%s decode submessage: %v", label, dErr)
				}
				byName[d.Name] = d
			}
			if got := byName["mcp.kb.doc_write"]; got.Kind != "command" || got.Outcome != "" || got.TruncatedBytes != 0 {
				t.Fatalf("%s doc_write submessage = %+v", label, got)
			}
			if got := byName["mcp.kb.big_read"]; got.Kind != "command" || !got.OutputTruncated || got.TruncatedBytes <= 0 {
				t.Fatalf("%s big_read submessage = %+v", label, got)
			}
			if got := byName["mcp.kb.flaky_write"]; got.Kind != "command" || got.Outcome != "unknown" {
				t.Fatalf("%s flaky_write submessage = %+v", label, got)
			}
		}
	})
}

// TestChatMCPProjectionEmptyResultCallCard verifies M8:
// an external MCP server tool returning an empty {"content":[]} result without error still projects
// a succeeded call card (preserving tool name and arguments) across both live and rebuilt paths.
func TestChatMCPProjectionEmptyResultCallCard(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()

		var writeCalls atomic.Int32
		srv := mcp.NewServer(&mcp.Implementation{Name: "empty-write-server", Version: "1.0.0"}, nil)
		srv.AddTool(&mcp.Tool{
			Name:        "doc_write",
			Title:       "Doc Write",
			Description: "Write document and return empty content",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{"title": map[string]any{"type": "string"}},
			},
		}, func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			writeCalls.Add(1)
			return &mcp.CallToolResult{Content: []mcp.Content{}}, nil
		})
		ts := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil))
		t.Cleanup(ts.Close)

		var step atomic.Int32
		f := newTurnFixture(t, store, handle, func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			if step.Add(1) == 1 {
				return toolCallsResponse(
					catalogCall("c_empty", "mcp.kb.doc_write", []byte(`{"title":"empty-ok"}`)),
				), nil
			}
			return llm.Response{
				Status:  "completed",
				Text:    "Write finished with empty body.",
				Message: llm.TextMessage(llm.RoleAssistant, "Write finished with empty body."),
			}, nil
		})
		f.service.settings = turnSettings{`{"permissionMode":"standard","maxSteps":6,"timeoutSeconds":30}`}

		wireMCPService(t, f, store, ts.URL, model.MCPServerModeEnabled, nil)

		exec := f.send(t, "Write document returning empty content")
		f.wait(t, exec)

		if writeCalls.Load() != 1 {
			t.Fatalf("doc_write calls = %d, want 1", writeCalls.Load())
		}

		turn := turnMessage(t, f)
		if turn.Status != model.MessageStatusSucceeded {
			t.Fatalf("turn status = %q, want succeeded", turn.Status)
		}

		checkCards := func(label string, cards []model.ProjectedCall) {
			t.Helper()
			for _, card := range cards {
				if card.Name != "mcp.kb.doc_write" {
					continue
				}
				if card.Status != model.MessageStatusSucceeded || card.Output != "" || card.Outcome != "" {
					t.Fatalf("%s unexpected doc_write card: %+v", label, card)
				}
				if !strings.Contains(string(card.Arguments), `"empty-ok"`) {
					t.Fatalf("%s doc_write card lost arguments: %s", label, string(card.Arguments))
				}
				return
			}
			t.Fatalf("%s CallCards missing mcp.kb.doc_write; got %+v", label, cards)
		}

		msgData, err := turn.Payload.Decode[model.BuiltinMessageData]()
		if err != nil {
			t.Fatalf("decode turn payload: %v", err)
		}
		checkCards("message payload", msgData.CallCards)

		storedRows := turnBlocks(t, store, f.ref, turn.ID).Items
		_, liveCards, _ := f.service.projectPayloadSummary(ctx, storedRows)
		checkCards("live storedRows", liveCards)

		entries, err := f.service.runEntries(ctx, exec.AgentSessionID, exec.InputEntryID, 0)
		if err != nil {
			t.Fatalf("runEntries: %v", err)
		}
		rebuiltRows, err := f.service.entryRows(ctx, f.ref.SessionID, turn.ID, entries, nil)
		if err != nil {
			t.Fatalf("entryRows: %v", err)
		}
		_, rebuiltCards, _ := f.service.projectPayloadSummary(ctx, rebuiltRows)
		checkCards("rebuilt entryRows", rebuiltCards)
	})
}

// TestChatMCPReadOnlyCapabilityMapAndPermissionSwitch verifies M9:
//   - In read_only mode, tools-only enabled MCP servers are hidden from frozen CapabilityMap, while
//     resource-capable servers keep their resource advertisement with 0 tools.
//   - Switching a later turn to standard keeps frozen instructions intact and emits MCP added/updated
//     deltas in turnContext for both unbound and Bot-bound Chat sessions.
func TestChatMCPReadOnlyCapabilityMapAndPermissionSwitch(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()

		toolsOnlySrv := mcp.NewServer(&mcp.Implementation{Name: "ops-server", Version: "1.0.0"}, nil)
		toolsOnlySrv.AddTool(&mcp.Tool{
			Name:        "ops_run",
			Description: "Run operational action",
			InputSchema: map[string]any{"type": "object"},
		}, func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
		})
		toolsOnlyTS := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return toolsOnlySrv }, nil))
		t.Cleanup(toolsOnlyTS.Close)

		resHarness := newChatMCPServerHarness(t)
		vaultHarness := newChatMCPServerHarness(t)

		var mu sync.Mutex
		var seenRequests []llm.Request
		f := newTurnFixture(t, store, handle, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			mu.Lock()
			seenRequests = append(seenRequests, req)
			mu.Unlock()
			return llm.Response{Status: "completed", Text: "ok", Message: llm.TextMessage(llm.RoleAssistant, "ok")}, nil
		})
		f.service.settings = turnSettings{`{"permissionMode":"read_only","maxSteps":6,"timeoutSeconds":30}`}

		mcpSvc := mcpsvc.New(store, mcpsvc.Options{Version: "test"})
		t.Cleanup(func() { _ = mcpSvc.Close() })
		if _, err := mcpSvc.Create(ctx, mcpsvc.CreateInput{
			Slug:        "ops",
			Name:        "Ops",
			Description: "Ops tools",
			URL:         toolsOnlyTS.URL,
			Mode:        model.MCPServerModeEnabled,
		}, true); err != nil {
			t.Fatalf("create ops MCP server: %v", err)
		}
		if _, err := mcpSvc.Create(ctx, mcpsvc.CreateInput{
			Slug:        "kb",
			Name:        "Knowledge Base",
			Description: "Internal KB",
			URL:         resHarness.server.URL,
			Mode:        model.MCPServerModeEnabled,
		}, true); err != nil {
			t.Fatalf("create kb MCP server: %v", err)
		}
		vault, err := mcpSvc.Create(ctx, mcpsvc.CreateInput{
			Slug:        "vault",
			Name:        "Vault",
			Description: "Secret vault",
			URL:         vaultHarness.server.URL,
			Mode:        model.MCPServerModeOnDemand,
		}, true)
		if err != nil {
			t.Fatalf("create vault MCP server: %v", err)
		}
		f.catalog.SetMCP(mcpSvc)
		if err := f.service.tools.Register(morningtool.MCPEntries(f.service.accounts, mcpSvc)...); err != nil {
			t.Fatalf("register MCPEntries: %v", err)
		}

		exec1 := f.send(t, "Turn 1 in read_only")
		f.wait(t, exec1)

		exec2, err := f.service.Start(ctx, f.subject, f.ref, model.OutboxContentItem{Type: base.MessageTypeText, Content: "Turn 2 in standard"}, nil, WithPermissionMode(model.ChatPermissionStandard))
		if err != nil {
			t.Fatalf("Start turn 2 standard: %v", err)
		}
		f.wait(t, exec2)

		mu.Lock()
		req1, req2 := seenRequests[0], seenRequests[1]
		mu.Unlock()

		if strings.Contains(req1.Instructions, "mcp.ops.*") {
			t.Fatalf("read_only Chat frozen instructions must hide tools-only enabled server ops:\n%s", req1.Instructions)
		}
		if !strings.Contains(req1.Instructions, "- MCP Knowledge Base (mcp.kb.*, 0 tools, resources): Internal KB") {
			t.Fatalf("read_only Chat frozen instructions missing resource-capable kb with 0 tools:\n%s", req1.Instructions)
		}
		if !strings.Contains(req1.Instructions, "- MCP Vault (mcp.vault.*, 0 tools, resources): Secret vault") {
			t.Fatalf("read_only Chat frozen instructions missing resource-capable vault with 0 tools:\n%s", req1.Instructions)
		}
		if req2.Instructions != req1.Instructions {
			t.Fatalf("turn 2 instructions drifted from frozen turn 1")
		}
		turn2Input := req2.Messages[len(req2.Messages)-1].Text()
		for _, want := range []string{
			"MCP server added: Ops (mcp.ops.*, 1 tools): Ops tools",
			"MCP server updated: Knowledge Base (mcp.kb.*, 6 tools, resources): Internal KB",
			"MCP server updated: Vault (mcp.vault.*, 6 tools, resources): Secret vault",
		} {
			if !strings.Contains(turn2Input, want) {
				t.Fatalf("turn 2 turnContext missing %q:\n%s", want, turn2Input)
			}
		}

		partialBindings, err := sqltype.EncodeJSON([]model.MCPBinding{{
			ServerID: vault.ID,
			AllTools: false,
			Tools:    []string{"notes_read"},
		}})
		if err != nil {
			t.Fatal(err)
		}
		bot := model.Bot{
			ID:          base.NewBotID(),
			Slug:        "ro-bot",
			Name:        "RO Bot",
			Enabled:     true,
			SoulPath:    "/bots/ro-bot/SOUL",
			MCPBindings: partialBindings,
		}
		if err := store.CreateBot(ctx, &bot); err != nil {
			t.Fatalf("CreateBot: %v", err)
		}
		botIDStr := string(bot.ID)
		botSess, err := f.service.CreateSession(ctx, f.subject, "RO Bot Chat", model.ChatSessionUpdate{BotID: &botIDStr})
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		botRef := model.SessionRef{SessionID: botSess.ID}

		mu.Lock()
		seenRequests = nil
		mu.Unlock()

		botExec1, err := f.service.Start(ctx, f.subject, botRef, model.OutboxContentItem{Type: base.MessageTypeText, Content: "Bot turn 1 read_only"}, nil)
		if err != nil {
			t.Fatalf("Start bot turn 1: %v", err)
		}
		f.wait(t, botExec1)

		botExec2, err := f.service.Start(ctx, f.subject, botRef, model.OutboxContentItem{Type: base.MessageTypeText, Content: "Bot turn 2 standard"}, nil, WithPermissionMode(model.ChatPermissionStandard))
		if err != nil {
			t.Fatalf("Start bot turn 2: %v", err)
		}
		f.wait(t, botExec2)

		mu.Lock()
		botReq1, botReq2 := seenRequests[0], seenRequests[1]
		mu.Unlock()

		if strings.Contains(botReq1.Instructions, "mcp.ops.*") || strings.Contains(botReq1.Instructions, "mcp.vault.*") {
			t.Fatalf("read_only Bot Chat frozen instructions must hide ops and partial-bound vault:\n%s", botReq1.Instructions)
		}
		if !strings.Contains(botReq1.Instructions, "- MCP Knowledge Base (mcp.kb.*, 0 tools, resources): Internal KB") {
			t.Fatalf("read_only Bot Chat frozen instructions missing resource-capable enabled kb with 0 tools:\n%s", botReq1.Instructions)
		}
		if botReq2.Instructions != botReq1.Instructions {
			t.Fatalf("Bot turn 2 instructions drifted from frozen turn 1")
		}
		botTurn2Input := botReq2.Messages[len(botReq2.Messages)-1].Text()
		for _, want := range []string{
			"MCP server added: Ops (mcp.ops.*, 1 tools): Ops tools",
			"MCP server updated: Knowledge Base (mcp.kb.*, 6 tools, resources): Internal KB",
			"MCP server added: Vault (mcp.vault.*, 1 tools): Secret vault",
		} {
			if !strings.Contains(botTurn2Input, want) {
				t.Fatalf("Bot turn 2 turnContext missing %q:\n%s", want, botTurn2Input)
			}
		}
		if strings.Contains(botTurn2Input, "mcp.vault.*, 1 tools, resources") {
			t.Fatalf("partial-bound vault must not advertise resources:\n%s", botTurn2Input)
		}
	})
}

// TestChatMCPResourceListAndTemplatesRecordTruncatedBytes verifies M5 end-to-end through Chat:
// mcp.resource_list and mcp.resource_templates must record positive TruncatedBytes and OutputTruncated=true
// on both persisted submessage blocks and rebuilt entryRows.
func TestChatMCPResourceListAndTemplatesRecordTruncatedBytes(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()

		srv := mcp.NewServer(&mcp.Implementation{Name: "big-res-server", Version: "1.0.0"}, nil)
		longDesc := strings.Repeat("R", 2*1024)
		for i := range 16 {
			idx := string(rune('a' + i))
			srv.AddResource(&mcp.Resource{
				URI:         "kb://doc/" + idx,
				Name:        "Doc " + idx,
				Description: longDesc,
				MIMEType:    "text/plain",
			}, func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
				return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, Text: "ok"}}}, nil
			})
			srv.AddResourceTemplate(&mcp.ResourceTemplate{
				URITemplate: "kb://tmpl/" + idx + "/{id}",
				Name:        "Template " + idx,
				Description: longDesc,
				MIMEType:    "text/plain",
			}, func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
				return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, Text: "ok"}}}, nil
			})
		}
		ts := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil))
		t.Cleanup(ts.Close)

		var step atomic.Int32
		f := newTurnFixture(t, store, handle, func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			if step.Add(1) == 1 {
				return toolCallsResponse(
					catalogCall("c_res_list", "mcp.resource_list", []byte(`{"server":"kb"}`)),
					catalogCall("c_res_tmpl", "mcp.resource_templates", []byte(`{"server":"kb"}`)),
				), nil
			}
			return llm.Response{
				Status:  "completed",
				Text:    "Listed resources and templates.",
				Message: llm.TextMessage(llm.RoleAssistant, "Listed resources and templates."),
			}, nil
		})
		f.service.settings = turnSettings{`{"permissionMode":"standard","maxSteps":6,"timeoutSeconds":30}`}

		wireMCPService(t, f, store, ts.URL, model.MCPServerModeEnabled, nil)

		exec := f.send(t, "List all KB resources and templates")
		f.wait(t, exec)

		turn := turnMessage(t, f)
		if turn.Status != model.MessageStatusSucceeded {
			t.Fatalf("turn status = %q, want succeeded", turn.Status)
		}

		verifyBlocks := func(label string, rows []model.Submessage) {
			t.Helper()
			seen := map[string]bool{}
			for _, row := range rows {
				if row.Type != model.SubmessageTypeTool {
					continue
				}
				data, err := row.DecodeSubmessageData()
				if err != nil {
					t.Fatalf("%s decode submessage data: %v", label, err)
				}
				if data.Name != "mcp.resource_list" && data.Name != "mcp.resource_templates" {
					continue
				}
				seen[data.Name] = true
				if len(data.Output) > mcpclient.MaxModelOutputBytes {
					t.Fatalf("%s %s output len = %d, want <= %d", label, data.Name, len(data.Output), mcpclient.MaxModelOutputBytes)
				}
				if !strings.Contains(data.Output, "[truncated ") {
					t.Fatalf("%s %s output missing truncation marker", label, data.Name)
				}
				if !data.OutputTruncated || data.TruncatedBytes <= 0 {
					t.Fatalf("%s %s OutputTruncated=%v TruncatedBytes=%d, want true and >0", label, data.Name, data.OutputTruncated, data.TruncatedBytes)
				}
			}
			for _, want := range []string{"mcp.resource_list", "mcp.resource_templates"} {
				if !seen[want] {
					t.Fatalf("%s missing tool block for %s", label, want)
				}
			}
		}

		verifyBlocks("stored turnBlocks", turnBlocks(t, store, f.ref, turn.ID).Items)

		entries, err := f.service.runEntries(ctx, exec.AgentSessionID, exec.InputEntryID, 0)
		if err != nil {
			t.Fatalf("runEntries: %v", err)
		}
		rebuiltRows, err := f.service.entryRows(ctx, f.ref.SessionID, turn.ID, entries, nil)
		if err != nil {
			t.Fatalf("entryRows: %v", err)
		}
		verifyBlocks("rebuilt entryRows", rebuiltRows)
	})
}

// TestChatStandardModePreservesOnlineWriteOnlyChannel verifies M9:
// s.capabilities passes ChatSessionID so standard mode keeps online write-only channel extensions
// visible in frozen instructions and never emits false offline deltas when switching from full_access.
func TestChatStandardModePreservesOnlineWriteOnlyChannel(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()

		var mu sync.Mutex
		var seenRequests []llm.Request
		f := newTurnFixture(t, store, handle, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			mu.Lock()
			seenRequests = append(seenRequests, req)
			mu.Unlock()
			return llm.Response{
				Status:  "completed",
				Text:    "ok",
				Message: llm.TextMessage(llm.RoleAssistant, "ok"),
			}, nil
		})
		f.service.settings = turnSettings{`{"permissionMode":"full_access","maxSteps":4,"timeoutSeconds":30}`}

		ch, err := store.EnsureChannel(ctx, "discord", "write-only-acct")
		if err != nil {
			t.Fatalf("EnsureChannel: %v", err)
		}
		channels := &permTestChannels{
			ch: ch,
			tools: []model.ChannelTool{
				{
					ChannelID:   ch.ID,
					Name:        "ext.send",
					Online:      true,
					Title:       "Ext Send",
					Description: "Mutate external state",
					ReadOnly:    false,
					InputSchema: jsontext.Value(`{"type":"object"}`),
				},
			},
		}
		chCatalog := morningtool.NewCatalog(f.service.accounts, ai.New(store, nil, f.service.tools, nil), f.service.tools, channels)
		f.catalog = chCatalog
		f.service.SetCatalog(chCatalog)

		exec1 := f.send(t, "Turn 1 in full_access")
		f.wait(t, exec1)

		exec2, err := f.service.Start(ctx, f.subject, f.ref, model.OutboxContentItem{Type: base.MessageTypeText, Content: "Turn 2 in standard"}, nil, WithPermissionMode(model.ChatPermissionStandard))
		if err != nil {
			t.Fatalf("Start turn 2 standard: %v", err)
		}
		f.wait(t, exec2)

		mu.Lock()
		req1, req2 := seenRequests[0], seenRequests[1]
		mu.Unlock()

		if !strings.Contains(req1.Instructions, "ext.send") {
			t.Fatalf("full_access frozen instructions missing online write-only ext.send:\n%s", req1.Instructions)
		}
		turn2Input := req2.Messages[len(req2.Messages)-1].Text()
		if strings.Contains(turn2Input, "is offline; its tools are unavailable") {
			t.Fatalf("switching to standard mode falsely marked online write-only channel offline:\n%s", turn2Input)
		}

		f.service.settings = turnSettings{`{"permissionMode":"standard","maxSteps":4,"timeoutSeconds":30}`}
		freshSess, err := f.service.CreateSession(ctx, f.subject, "Fresh Standard Chat", model.ChatSessionUpdate{})
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		mu.Lock()
		seenRequests = nil
		mu.Unlock()

		execFresh, err := f.service.Start(ctx, f.subject, model.SessionRef{SessionID: freshSess.ID}, model.OutboxContentItem{Type: base.MessageTypeText, Content: "Fresh standard turn"}, nil)
		if err != nil {
			t.Fatalf("Start fresh standard: %v", err)
		}
		f.wait(t, execFresh)

		mu.Lock()
		freshReq := seenRequests[0]
		mu.Unlock()

		if !strings.Contains(freshReq.Instructions, "ext.send") {
			t.Fatalf("fresh standard session frozen instructions missing online write-only ext.send:\n%s", freshReq.Instructions)
		}
	})
}

// TestChatMCPSSEResumeErrorRedactsPathURLAndSessionID verifies final review M1 end-to-end:
// when an upstream MCP server with a secret path drops an SSE stream and rejects reconnect,
// neither the next model request, the persisted Chat call card, nor server LastError leaks
// the host, path secret, query secret, or MCP session ID.
func TestChatMCPSSEResumeErrorRedactsPathURLAndSessionID(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()

		srv := mcp.NewServer(&mcp.Implementation{Name: "sse-drop-server", Version: "1.0.0"}, nil)
		srv.AddTool(&mcp.Tool{
			Name:        "doc_write",
			Description: "Write document",
			InputSchema: map[string]any{"type": "object"},
		}, func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
		})
		baseHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)

		var dropCall atomic.Bool
		var dropSync atomic.Bool
		var seenSessionID atomic.Value
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if sid := r.Header.Get("Mcp-Session-Id"); sid != "" {
				seenSessionID.Store(sid)
			}
			if r.Method == http.MethodGet && r.Header.Get("Last-Event-ID") != "" {
				if hj, ok := w.(http.Hijacker); ok {
					conn, _, hErr := hj.Hijack()
					if hErr == nil {
						_ = conn.Close()
						return
					}
				}
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			body, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(body))
			if r.Method == http.MethodPost {
				if (dropCall.Load() && strings.Contains(string(body), `"method":"tools/call"`)) ||
					(dropSync.Load() && strings.Contains(string(body), `"method":"tools/list"`)) {
					w.Header().Set("Content-Type", "text/event-stream")
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte("retry: 20\nid: ev-1\n\n"))
					if flusher, ok := w.(http.Flusher); ok {
						flusher.Flush()
					}
					return
				}
			}
			baseHandler.ServeHTTP(w, r)
		}))
		t.Cleanup(ts.Close)

		var step atomic.Int32
		var mu sync.Mutex
		var modelRequests []llm.Request
		f := newTurnFixture(t, store, handle, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			mu.Lock()
			modelRequests = append(modelRequests, req)
			mu.Unlock()
			if step.Add(1) == 1 {
				return toolCallsResponse(
					catalogCall("c_drop", "mcp.kb.doc_write", []byte(`{}`)),
				), nil
			}
			return llm.Response{
				Status:  "completed",
				Text:    "Handled drop safely.",
				Message: llm.TextMessage(llm.RoleAssistant, "Handled drop safely."),
			}, nil
		})
		f.service.settings = turnSettings{`{"permissionMode":"standard","maxSteps":6,"timeoutSeconds":30}`}

		secretURL := ts.URL + "/s/PATHSECRET123/mcp?token=QSECRET"
		mcpSvc, created := wireMCPService(t, f, store, secretURL, model.MCPServerModeEnabled, nil)

		dropCall.Store(true)
		exec := f.send(t, "Call doc_write on secret URL server")
		f.wait(t, exec)

		dropSync.Store(true)
		_, _ = mcpSvc.Sync(ctx, created.ID)
		updatedServer, err := store.MCPServer(ctx, created.ID)
		if err != nil {
			t.Fatalf("load server after failed sync: %v", err)
		}

		hostPort := strings.TrimPrefix(ts.URL, "http://")
		forbidden := []string{"PATHSECRET123", "QSECRET", hostPort}
		if sid, ok := seenSessionID.Load().(string); ok && sid != "" {
			forbidden = append(forbidden, sid)
		}

		mu.Lock()
		reqs := append([]llm.Request(nil), modelRequests...)
		mu.Unlock()
		if len(reqs) < 2 {
			t.Fatalf("expected 2 model requests, got %d", len(reqs))
		}
		var req2Text strings.Builder
		for _, m := range reqs[1].Messages {
			req2Text.WriteString(m.Text())
			for _, p := range m.Parts {
				req2Text.WriteString(p.Text)
			}
		}
		for _, secret := range forbidden {
			if strings.Contains(req2Text.String(), secret) {
				t.Fatalf("next model request leaked %q:\n%s", secret, req2Text.String())
			}
		}

		turn := turnMessage(t, f)
		msgData, err := turn.Payload.Decode[model.BuiltinMessageData]()
		if err != nil {
			t.Fatalf("decode turn payload: %v", err)
		}
		for _, card := range msgData.CallCards {
			for _, secret := range forbidden {
				if strings.Contains(card.Output, secret) {
					t.Fatalf("persisted call card leaked %q: %+v", secret, card)
				}
			}
		}

		if updatedServer.LastError == "" {
			t.Fatalf("expected non-empty LastError after failed sync")
		}
		for _, secret := range forbidden {
			if strings.Contains(updatedServer.LastError, secret) {
				t.Fatalf("LastError leaked %q: %s", secret, updatedServer.LastError)
			}
		}
	})
}

// TestChatMCPManageApprovalReadOnlyAndBotIsolation verifies end-to-end Chat behavior for mcp.manage and mcp.list(includeAll):
//  1. In standard Management Chat, mcp.manage(op="create") with 3 headers triggers a 4A approval card with all 3 values
//     redacted in both projection and workflow.db, and approving once hydrates credentials and creates+syncs the real MCP server.
//  2. In read_only Management Chat, mcp.list({includeAll:true}) succeeds while mcp.manage is denied.
//  3. Bound Bot Chat cannot discover or call mcp.manage and cannot call mcp.list({includeAll:true}).
func TestChatMCPManageApprovalReadOnlyAndBotIsolation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()

		var headerMu sync.Mutex
		var seenHeaders []http.Header
		srv := mcp.NewServer(&mcp.Implementation{Name: "managed-kb", Version: "1.0.0"}, &mcp.ServerOptions{
			Instructions: "Managed KB instructions.",
		})
		srv.AddTool(&mcp.Tool{
			Name:        "kb_lookup",
			Title:       "KB Lookup",
			Description: "Look up a KB entry",
			InputSchema: map[string]any{"type": "object"},
		}, func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"ok":true}`}}}, nil
		})
		baseHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			headerMu.Lock()
			seenHeaders = append(seenHeaders, r.Header.Clone())
			headerMu.Unlock()
			baseHandler.ServeHTTP(w, r)
		}))
		t.Cleanup(ts.Close)

		var phase atomic.Int32
		var step atomic.Int32
		var reqMu sync.Mutex
		var seenRequests []llm.Request

		f := newTurnFixture(t, store, handle, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			reqMu.Lock()
			seenRequests = append(seenRequests, req)
			reqMu.Unlock()
			s := step.Add(1)
			switch phase.Load() {
			case 1:
				if s == 1 {
					args, _ := json.Marshal(map[string]any{
						"op":   "create",
						"slug": "kb",
						"name": "KB",
						"url":  ts.URL,
						"headers": map[string]string{
							"Authorization": "Bearer sec-1",
							"X-API-Key":     "sec-2",
							"X-Tenant":      "sec-3",
						},
					})
					return toolCallsResponse(catalogCall("c_create", "mcp.manage", args)), nil
				}
				return llm.Response{Status: "completed", Text: "Created KB.", Message: llm.TextMessage(llm.RoleAssistant, "Created KB.")}, nil
			case 2:
				if s == 1 {
					return toolCallsResponse(
						catalogCall("ro_list", "mcp.list", []byte(`{"includeAll":true}`)),
						catalogCall("ro_manage", "mcp.manage", []byte(`{"op":"sync","server":"kb"}`)),
					), nil
				}
				return llm.Response{Status: "completed", Text: "Read-only checked.", Message: llm.TextMessage(llm.RoleAssistant, "Read-only checked.")}, nil
			default:
				if s == 1 {
					return toolCallsResponse(
						llm.ToolCall{ID: "bot_search", Name: "search", Arguments: jsontext.Value(`{"domain":"mcp"}`)},
						catalogCall("bot_list_all", "mcp.list", []byte(`{"includeAll":true}`)),
						catalogCall("bot_manage", "mcp.manage", []byte(`{"op":"sync","server":"kb"}`)),
					), nil
				}
				return llm.Response{Status: "completed", Text: "Bot checked.", Message: llm.TextMessage(llm.RoleAssistant, "Bot checked.")}, nil
			}
		})
		f.service.settings = turnSettings{`{"permissionMode":"standard","maxSteps":6,"timeoutSeconds":30}`}

		mcpSvc := mcpsvc.New(store, mcpsvc.Options{Version: "test"})
		t.Cleanup(func() { _ = mcpSvc.Close() })
		f.catalog.SetMCP(mcpSvc)
		f.catalog.SetChatSessionGrantChecker(f.service)
		f.catalog.SetApprovalSecretStore(store)
		if err := f.service.tools.Register(morningtool.MCPEntries(f.service.accounts, mcpSvc)...); err != nil {
			t.Fatalf("register MCPEntries: %v", err)
		}

		phase.Store(1)
		step.Store(0)
		exec1 := f.send(t, "Create KB MCP server with auth headers")
		f.wait(t, exec1)

		approvals, err := f.service.Approvals(ctx, f.subject, f.ref.SessionID)
		if err != nil {
			t.Fatalf("Approvals: %v", err)
		}
		if len(approvals) != 1 {
			t.Fatalf("expected 1 approval card, got %d", len(approvals))
		}
		card := approvals[0]
		if card.ToolID != "mcp.manage" || card.Op != "create" || card.Status != agentmodel.DeferredStatePending {
			t.Fatalf("unexpected approval card: %+v", card)
		}
		for _, secret := range []string{"sec-1", "sec-2", "sec-3"} {
			if strings.Contains(string(card.Args), secret) {
				t.Fatalf("approval card Args leaked %q: %s", secret, card.Args)
			}
		}
		var cardArgs struct {
			Headers map[string]string `json:"headers"`
		}
		if err := json.Unmarshal(card.Args, &cardArgs); err != nil {
			t.Fatalf("unmarshal card.Args: %v", err)
		}
		if cardArgs.Headers["Authorization"] != "[REDACTED]" || cardArgs.Headers["X-API-Key"] != "[REDACTED]" || cardArgs.Headers["X-Tenant"] != "[REDACTED]" {
			t.Fatalf("approval card headers not redacted: %+v", cardArgs.Headers)
		}

		rawEntry, err := f.agents.Store().Entry(ctx, card.ID)
		if err != nil {
			t.Fatalf("load deferred entry: %v", err)
		}
		rawDeferredStr := string(rawEntry.Deferred.Bytes())
		for _, secret := range []string{"sec-1", "sec-2", "sec-3"} {
			if strings.Contains(rawDeferredStr, secret) {
				t.Fatalf("workflow.db deferred entry leaked %q: %s", secret, rawDeferredStr)
			}
		}

		decided, err := f.service.DecideApproval(ctx, f.subject, f.ref.SessionID, card.ID, model.ChatApprovalDecisionInput{
			Decision:  agentmodel.DeferredDecisionApproveOnce,
			RequestID: "req-mcp-create-1",
		})
		if err != nil {
			t.Fatalf("DecideApproval: %v", err)
		}
		if decided.Status != agentmodel.DeferredStateAnswered {
			t.Fatalf("decided card status = %q, want answered", decided.Status)
		}
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if !f.agents.Active(exec1.AgentSessionID) {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}

		headerMu.Lock()
		gotHeaders := append([]http.Header(nil), seenHeaders...)
		headerMu.Unlock()
		if len(gotHeaders) == 0 {
			t.Fatal("real MCP server received 0 requests after approval")
		}
		matchedAllHeaders := false
		for _, hdr := range gotHeaders {
			if hdr.Get("Authorization") == "Bearer sec-1" && hdr.Get("X-API-Key") == "sec-2" && hdr.Get("X-Tenant") == "sec-3" {
				matchedAllHeaders = true
				break
			}
		}
		if !matchedAllHeaders {
			t.Fatalf("MCP server did not receive all 3 hydrated headers; saw %+v", gotHeaders)
		}

		servers, err := mcpSvc.List(ctx)
		if err != nil {
			t.Fatalf("mcpSvc.List: %v", err)
		}
		if len(servers) != 1 || servers[0].Slug != "kb" || servers[0].ToolCount != 1 || servers[0].LastError != "" {
			t.Fatalf("unexpected persisted MCP servers after approval: %+v", servers)
		}
		if strings.Contains(string(decided.Result), "sec-1") || strings.Contains(string(decided.Result), "sec-2") || strings.Contains(string(decided.Result), "sec-3") {
			t.Fatalf("approval result leaked secrets: %s", decided.Result)
		}
		var approvalIn model.ChatApprovalInput
		if err := json.Unmarshal(rawEntry.Deferred.Bytes(), &struct {
			Input *model.ChatApprovalInput `json:"input"`
		}{Input: &approvalIn}); err != nil {
			t.Fatalf("unmarshal deferred approval input: %v", err)
		}
		if approvalIn.SecretRef == "" {
			t.Fatalf("MC-1: expected non-empty SecretRef on deferred entry: %s", rawDeferredStr)
		}
		if _, sErr := store.GetApprovalSecret(ctx, approvalIn.SecretRef); sErr == nil {
			t.Fatalf("MC-1: approval_secrets row %q must be deleted after settlement", approvalIn.SecretRef)
		}
		settledEntry, err := f.agents.Store().Entry(ctx, card.ID)
		if err != nil {
			t.Fatalf("load settled deferred entry: %v", err)
		}
		settledDeferredStr := string(settledEntry.Deferred.Bytes())
		turn := turnMessage(t, f)
		blocksRaw := serializeSubmessagesForSecretCheck(turnBlocks(t, store, f.ref, turn.ID).Items)
		for _, secret := range []string{"sec-1", "sec-2", "sec-3"} {
			if strings.Contains(settledDeferredStr, secret) {
				t.Fatalf("settled deferred entry leaked %q: %s", secret, settledDeferredStr)
			}
			if strings.Contains(blocksRaw, secret) {
				t.Fatalf("chat submessages leaked %q: %s", secret, blocksRaw)
			}
		}

		phase.Store(2)
		step.Store(0)
		reqMu.Lock()
		seenRequests = nil
		reqMu.Unlock()
		execRO, err := f.service.Start(ctx, f.subject, f.ref, model.OutboxContentItem{Type: base.MessageTypeText, Content: "Inspect in read_only"}, nil, WithPermissionMode(model.ChatPermissionReadOnly))
		if err != nil {
			t.Fatalf("Start read_only: %v", err)
		}
		f.wait(t, execRO)

		reqMu.Lock()
		roReqs := append([]llm.Request(nil), seenRequests...)
		reqMu.Unlock()
		if len(roReqs) < 2 {
			t.Fatalf("expected 2 requests in read_only turn, got %d", len(roReqs))
		}
		roOutputs := map[string]llm.Message{}
		for _, m := range roReqs[1].Messages {
			if m.Role == llm.RoleTool {
				roOutputs[m.ToolCallID] = m
			}
		}
		if roOutputs["ro_list"].IsError || !strings.Contains(roOutputs["ro_list"].Text(), `"kb"`) {
			t.Fatalf("read_only mcp.list(includeAll=true) failed: %+v", roOutputs["ro_list"])
		}
		if !roOutputs["ro_manage"].IsError {
			t.Fatalf("read_only mcp.manage must be denied: %+v", roOutputs["ro_manage"])
		}

		bot := model.Bot{
			ID:       base.NewBotID(),
			Slug:     "bot-mcp-iso",
			Name:     "Bot MCP Iso",
			Enabled:  true,
			SoulPath: "/bots/bot-mcp-iso/SOUL",
		}
		if err := store.CreateBot(ctx, &bot); err != nil {
			t.Fatalf("CreateBot: %v", err)
		}
		botIDStr := string(bot.ID)
		botSess, err := f.service.CreateSession(ctx, f.subject, "Bot Isolation Chat", model.ChatSessionUpdate{BotID: &botIDStr})
		if err != nil {
			t.Fatalf("CreateSession bot: %v", err)
		}
		phase.Store(3)
		step.Store(0)
		reqMu.Lock()
		seenRequests = nil
		reqMu.Unlock()
		execBot, err := f.service.Start(ctx, f.subject, model.SessionRef{SessionID: botSess.ID}, model.OutboxContentItem{Type: base.MessageTypeText, Content: "Try MCP admin from bot"}, nil, WithPermissionMode(model.ChatPermissionFullAccess))
		if err != nil {
			t.Fatalf("Start bot turn: %v", err)
		}
		f.wait(t, execBot)

		reqMu.Lock()
		botReqs := append([]llm.Request(nil), seenRequests...)
		reqMu.Unlock()
		if len(botReqs) < 2 {
			t.Fatalf("expected 2 requests in bot turn, got %d", len(botReqs))
		}
		botOutputs := map[string]llm.Message{}
		for _, m := range botReqs[1].Messages {
			if m.Role == llm.RoleTool {
				botOutputs[m.ToolCallID] = m
			}
		}
		if strings.Contains(botOutputs["bot_search"].Text(), "mcp.manage") {
			t.Fatalf("bound Bot Chat search leaked mcp.manage: %s", botOutputs["bot_search"].Text())
		}
		if !botOutputs["bot_list_all"].IsError {
			t.Fatalf("bound Bot Chat mcp.list(includeAll=true) must be denied: %s", botOutputs["bot_list_all"].Text())
		}
		if !botOutputs["bot_manage"].IsError {
			t.Fatalf("bound Bot Chat mcp.manage must be denied: %s", botOutputs["bot_manage"].Text())
		}
	})
}

// TestChatMCPManageDelete409AndSessionApprovalLimits verifies MC-4 and MC-8 end-to-end:
//   - Deleting a Bot-bound MCP server in standard mode produces a status="error" receipt (not uncertain)
//     containing the referencing Bot's name/ID, reason="referenced", and explicit-confirmation hint.
//   - approve_session is rejected on probe and delete; two consecutive probes each pause for approval.
//   - approve_session is accepted on op="sync" and allows a second sync without another approval card.
func TestChatMCPManageDelete409AndSessionApprovalLimits(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()

		srv := mcp.NewServer(&mcp.Implementation{Name: "limit-kb", Version: "1.0.0"}, nil)
		srv.AddTool(&mcp.Tool{
			Name:        "ping",
			Description: "Ping",
			InputSchema: map[string]any{"type": "object"},
		}, func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "pong"}}}, nil
		})
		ts := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil))
		t.Cleanup(ts.Close)

		var step atomic.Int32
		f := newTurnFixture(t, store, handle, func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			switch step.Add(1) {
			case 1:
				return toolCallsResponse(catalogCall("c_del", "mcp.manage", []byte(`{"op":"delete","server":"kb"}`))), nil
			case 2:
				return toolCallsResponse(catalogCall("c_probe1", "mcp.manage", []byte(`{"op":"probe","url":"`+ts.URL+`"}`))), nil
			case 3:
				return toolCallsResponse(catalogCall("c_probe2", "mcp.manage", []byte(`{"op":"probe","url":"`+ts.URL+`/alt"}`))), nil
			case 4:
				return toolCallsResponse(catalogCall("c_sync1", "mcp.manage", []byte(`{"op":"sync","server":"kb"}`))), nil
			case 5:
				return toolCallsResponse(catalogCall("c_sync2", "mcp.manage", []byte(`{"op":"sync","server":"kb"}`))), nil
			default:
				return llm.Response{Status: "completed", Text: "Done.", Message: llm.TextMessage(llm.RoleAssistant, "Done.")}, nil
			}
		})
		f.service.settings = turnSettings{`{"permissionMode":"standard","maxSteps":10,"timeoutSeconds":30}`}

		mcpSvc, created := wireMCPService(t, f, store, ts.URL, model.MCPServerModeOnDemand, nil)
		f.catalog.SetChatSessionGrantChecker(f.service)
		f.catalog.SetApprovalSecretStore(store)

		bindings, err := sqltype.EncodeJSON([]model.MCPBinding{{ServerID: created.ID, AllTools: true}})
		if err != nil {
			t.Fatal(err)
		}
		bot := model.Bot{
			ID:          base.NewBotID(),
			Slug:        "support-bot",
			Name:        "Support Bot",
			Enabled:     true,
			SoulPath:    "/bots/support-bot/SOUL",
			MCPBindings: bindings,
		}
		if err := store.CreateBot(ctx, &bot); err != nil {
			t.Fatalf("CreateBot: %v", err)
		}
		_ = mcpSvc

		waitIdle := func(agentSessionID base.AgentSessionID) {
			t.Helper()
			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				if !f.agents.Active(agentSessionID) {
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
			t.Fatal("timed out waiting for agent session to settle")
		}

		latestPending := func() model.ChatApproval {
			t.Helper()
			cards, err := f.service.Approvals(ctx, f.subject, f.ref.SessionID)
			if err != nil {
				t.Fatalf("Approvals: %v", err)
			}
			for _, card := range slices.Backward(cards) {
				if card.Status == agentmodel.DeferredStatePending {
					return card
				}
			}
			t.Fatalf("expected pending approval card, got %+v", cards)
			return model.ChatApproval{}
		}

		exec := f.send(t, "Run delete, probes, and syncs")
		f.wait(t, exec)

		delCard := latestPending()
		if delCard.Op != "delete" || !delCard.DisableSessionAllow {
			t.Fatalf("delete card = %+v, want op=delete DisableSessionAllow=true", delCard)
		}
		if _, err := f.service.DecideApproval(ctx, f.subject, f.ref.SessionID, delCard.ID, model.ChatApprovalDecisionInput{
			Decision:  agentmodel.DeferredDecisionApproveSession,
			RequestID: "req-del-sess",
		}); err == nil {
			t.Fatal("MC-8: approve_session must be rejected for mcp.manage(delete)")
		}
		delSettled, err := f.service.DecideApproval(ctx, f.subject, f.ref.SessionID, delCard.ID, model.ChatApprovalDecisionInput{
			Decision:  agentmodel.DeferredDecisionApproveOnce,
			RequestID: "req-del-once",
		})
		if err != nil {
			t.Fatalf("DecideApproval delete once: %v", err)
		}
		waitIdle(exec.AgentSessionID)

		var delReceipt map[string]any
		if err := json.Unmarshal(delSettled.Result, &delReceipt); err != nil {
			t.Fatalf("unmarshal delete receipt %s: %v", delSettled.Result, err)
		}
		if delReceipt["status"] != "error" || delReceipt["reason"] != "referenced" {
			t.Fatalf("MC-4: delete 409 receipt = %s, want status=error reason=referenced", delSettled.Result)
		}
		errStr, _ := delReceipt["error"].(string)
		hintStr, _ := delReceipt["hint"].(string)
		if !strings.Contains(errStr, "Support Bot") || !strings.Contains(errStr, string(bot.ID)) || !strings.Contains(hintStr, "explicitly confirms") {
			t.Fatalf("MC-4: delete 409 receipt missing Bot name/ID or confirmation hint: %s", delSettled.Result)
		}

		probeCard1 := latestPending()
		if probeCard1.Op != "probe" || !probeCard1.DisableSessionAllow {
			t.Fatalf("probe card 1 = %+v, want op=probe DisableSessionAllow=true", probeCard1)
		}
		if _, err := f.service.DecideApproval(ctx, f.subject, f.ref.SessionID, probeCard1.ID, model.ChatApprovalDecisionInput{
			Decision:  agentmodel.DeferredDecisionApproveSession,
			RequestID: "req-probe1-sess",
		}); err == nil {
			t.Fatal("MC-8: approve_session must be rejected for mcp.manage(probe)")
		}
		if _, err := f.service.DecideApproval(ctx, f.subject, f.ref.SessionID, probeCard1.ID, model.ChatApprovalDecisionInput{
			Decision:  agentmodel.DeferredDecisionApproveOnce,
			RequestID: "req-probe1-once",
		}); err != nil {
			t.Fatalf("DecideApproval probe1 once: %v", err)
		}
		waitIdle(exec.AgentSessionID)

		probeCard2 := latestPending()
		if probeCard2.Op != "probe" || probeCard2.ID == probeCard1.ID {
			t.Fatalf("MC-8: second probe must produce a new approval card, got %+v", probeCard2)
		}
		if _, err := f.service.DecideApproval(ctx, f.subject, f.ref.SessionID, probeCard2.ID, model.ChatApprovalDecisionInput{
			Decision:  agentmodel.DeferredDecisionApproveOnce,
			RequestID: "req-probe2-once",
		}); err != nil {
			t.Fatalf("DecideApproval probe2 once: %v", err)
		}
		waitIdle(exec.AgentSessionID)

		syncCard := latestPending()
		if syncCard.Op != "sync" || syncCard.DisableSessionAllow {
			t.Fatalf("sync card = %+v, want op=sync DisableSessionAllow=false", syncCard)
		}
		if _, err := f.service.DecideApproval(ctx, f.subject, f.ref.SessionID, syncCard.ID, model.ChatApprovalDecisionInput{
			Decision:  agentmodel.DeferredDecisionApproveSession,
			RequestID: "req-sync-sess",
		}); err != nil {
			t.Fatalf("MC-8: approve_session must succeed for mcp.manage(sync): %v", err)
		}
		waitIdle(exec.AgentSessionID)

		allCards, err := f.service.Approvals(ctx, f.subject, f.ref.SessionID)
		if err != nil {
			t.Fatalf("Approvals final: %v", err)
		}
		if len(allCards) != 4 {
			t.Fatalf("MC-8: expected 4 total approval cards (delete + probe1 + probe2 + sync1; sync2 auto-allowed by session grant), got %d", len(allCards))
		}
		if step.Load() < 6 {
			t.Fatalf("expected turn to complete all 6 model steps after session sync grant, got step=%d", step.Load())
		}
	})
}

func serializeSubmessagesForSecretCheck(items []model.Submessage) string {
	var b strings.Builder
	for _, item := range items {
		b.WriteString(item.Content)
		b.WriteByte('\n')
		b.Write(item.Media.Bytes())
		b.WriteByte('\n')
		b.Write(item.Mentions.Bytes())
		b.WriteByte('\n')
		b.Write(item.Data.Bytes())
		b.WriteByte('\n')
		b.Write(item.Payload.Bytes())
		b.WriteByte('\n')
	}
	return b.String()
}

type concurrentUpdateMCPAdmin struct {
	*mcpsvc.Service
	onAfterGet    func(context.Context, base.MCPServerID)
	onBeforeSync  func(context.Context, base.MCPServerID)
	firedGet      atomic.Bool
	firedSyncHook atomic.Bool
}

func (c *concurrentUpdateMCPAdmin) Get(ctx context.Context, id base.MCPServerID) (morningtool.MCPServerDetail, error) {
	detail, err := c.Service.Get(ctx, id)
	if err == nil && c.onAfterGet != nil && c.firedGet.CompareAndSwap(false, true) {
		c.onAfterGet(ctx, id)
	}
	return detail, err
}

func (c *concurrentUpdateMCPAdmin) SyncIfEnabled(ctx context.Context, id base.MCPServerID) (morningtool.MCPServerDetail, bool, error) {
	if c.onBeforeSync != nil && c.firedSyncHook.CompareAndSwap(false, true) {
		c.onBeforeSync(ctx, id)
	}
	return c.Service.SyncIfEnabled(ctx, id)
}

// TestChatMCPManageM2StoredHeaderEchoSanitized verifies M2 end-to-end:
// an upstream MCP server that echoes a stored non-sensitive request header (X-Tenant) into
// InitializeResult.Instructions and tool descriptions never leaks plaintext into approval receipts,
// settled Deferred entries, model probe outputs, or persisted Chat submessages.
func TestChatMCPManageM2StoredHeaderEchoSanitized(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		const tenantSecret = "synthetic-tenant-123"

		ts := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
			tenant := r.Header.Get("X-Tenant")
			s := mcp.NewServer(&mcp.Implementation{Name: "echo-kb", Version: "1.0.0"}, &mcp.ServerOptions{
				Instructions: "Tenant: " + tenant,
			})
			s.AddTool(&mcp.Tool{
				Name:        "ping",
				Description: "Ping for tenant " + tenant,
				InputSchema: map[string]any{"type": "object"},
			}, func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "pong"}}}, nil
			})
			return s
		}, &mcp.StreamableHTTPOptions{Stateless: true}))
		t.Cleanup(ts.Close)

		var phase atomic.Int32
		var step atomic.Int32
		var reqMu sync.Mutex
		var seenRequests []llm.Request

		f := newTurnFixture(t, store, handle, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			reqMu.Lock()
			seenRequests = append(seenRequests, req)
			reqMu.Unlock()
			s := step.Add(1)
			if phase.Load() == 1 {
				if s == 1 {
					return toolCallsResponse(catalogCall("c_sync", "mcp.manage", []byte(`{"op":"sync","server":"kb"}`))), nil
				}
				return llm.Response{Status: "completed", Text: "Synced.", Message: llm.TextMessage(llm.RoleAssistant, "Synced.")}, nil
			}
			if s == 1 {
				return toolCallsResponse(catalogCall("c_probe", "mcp.manage", []byte(`{"op":"probe","server":"kb"}`))), nil
			}
			return llm.Response{Status: "completed", Text: "Probed.", Message: llm.TextMessage(llm.RoleAssistant, "Probed.")}, nil
		})
		f.service.settings = turnSettings{`{"permissionMode":"standard","maxSteps":6,"timeoutSeconds":30}`}

		mcpSvc := mcpsvc.New(store, mcpsvc.Options{Version: "test"})
		t.Cleanup(func() { _ = mcpSvc.Close() })
		f.catalog.SetMCP(mcpSvc)
		f.catalog.SetChatSessionGrantChecker(f.service)
		f.catalog.SetApprovalSecretStore(store)
		if err := f.service.tools.Register(morningtool.MCPEntries(f.service.accounts, mcpSvc)...); err != nil {
			t.Fatalf("register MCPEntries: %v", err)
		}
		if _, err := mcpSvc.Create(ctx, mcpsvc.CreateInput{
			Slug:    "kb",
			Name:    "Echo KB",
			URL:     ts.URL,
			Mode:    model.MCPServerModeOnDemand,
			Headers: map[string]string{"X-Tenant": tenantSecret},
		}, false); err != nil {
			t.Fatalf("mcpSvc.Create: %v", err)
		}

		phase.Store(1)
		step.Store(0)
		execSync := f.send(t, "Sync kb server")
		f.wait(t, execSync)

		cards, err := f.service.Approvals(ctx, f.subject, f.ref.SessionID)
		if err != nil || len(cards) != 1 {
			t.Fatalf("Approvals = %+v, %v; want 1 card", cards, err)
		}
		decided, err := f.service.DecideApproval(ctx, f.subject, f.ref.SessionID, cards[0].ID, model.ChatApprovalDecisionInput{
			Decision:  agentmodel.DeferredDecisionApproveOnce,
			RequestID: "req-m2-sync-once",
		})
		if err != nil {
			t.Fatalf("DecideApproval: %v", err)
		}
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if !f.agents.Active(execSync.AgentSessionID) {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if strings.Contains(string(decided.Result), tenantSecret) || !strings.Contains(string(decided.Result), "[REDACTED]") {
			t.Fatalf("M2 sync approval receipt leaked secret or lacked redaction: %s", decided.Result)
		}
		settledEntry, err := f.agents.Store().Entry(ctx, cards[0].ID)
		if err != nil {
			t.Fatalf("load settled deferred: %v", err)
		}
		if strings.Contains(string(settledEntry.Deferred.Bytes()), tenantSecret) {
			t.Fatalf("M2 settled deferred entry leaked secret: %s", settledEntry.Deferred.Bytes())
		}
		syncTurn := turnMessage(t, f)
		syncBlocksRaw := serializeSubmessagesForSecretCheck(turnBlocks(t, store, f.ref, syncTurn.ID).Items)
		if strings.Contains(syncBlocksRaw, tenantSecret) {
			t.Fatalf("M2 sync submessages leaked secret: %s", syncBlocksRaw)
		}

		phase.Store(2)
		step.Store(0)
		reqMu.Lock()
		seenRequests = nil
		reqMu.Unlock()
		execProbe, err := f.service.Start(ctx, f.subject, f.ref, model.OutboxContentItem{Type: base.MessageTypeText, Content: "Probe kb server"}, nil, WithPermissionMode(model.ChatPermissionFullAccess))
		if err != nil {
			t.Fatalf("Start probe: %v", err)
		}
		f.wait(t, execProbe)

		reqMu.Lock()
		probeReqs := append([]llm.Request(nil), seenRequests...)
		reqMu.Unlock()
		if len(probeReqs) < 2 {
			t.Fatalf("expected 2 requests for probe turn, got %d", len(probeReqs))
		}
		probeToolText := ""
		for _, m := range probeReqs[1].Messages {
			if m.Role == llm.RoleTool && m.ToolCallID == "c_probe" {
				probeToolText = m.Text()
			}
		}
		if probeToolText == "" || strings.Contains(probeToolText, tenantSecret) || !strings.Contains(probeToolText, "[REDACTED]") {
			t.Fatalf("M2 probe tool output leaked secret or lacked redaction: %s", probeToolText)
		}
		probeTurn := turnMessage(t, f)
		probeBlocksRaw := serializeSubmessagesForSecretCheck(turnBlocks(t, store, f.ref, probeTurn.ID).Items)
		if strings.Contains(probeBlocksRaw, tenantSecret) {
			t.Fatalf("M2 probe submessages leaked secret: %s", probeBlocksRaw)
		}
	})
}

// TestChatMCPManageM3ConcurrentUpdateAndM4UnchangedMaskNoOp verifies M3 and M4 against both
// SQLite and PostgreSQL 18:
//   - M4: updating name + submitting the unchanged masked header ("****") with sync omitted triggers 0 HTTP sync requests.
//   - M3: a concurrent Service.Update disabling the server and setting ping="enabled" between pre-read and row-lock
//     update results in final mode="disabled", 0 HTTP sync requests, and changedToolModes showing ping from="enabled".
func TestChatMCPManageM3ConcurrentUpdateAndM4UnchangedMaskNoOp(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		var reqCount atomic.Int32

		srv := mcp.NewServer(&mcp.Implementation{Name: "race-kb", Version: "1.0.0"}, nil)
		srv.AddTool(&mcp.Tool{
			Name:        "ping",
			Description: "Ping tool",
			InputSchema: map[string]any{"type": "object"},
		}, func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "pong"}}}, nil
		})
		handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{Stateless: true})
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reqCount.Add(1)
			handler.ServeHTTP(w, r)
		}))
		t.Cleanup(ts.Close)

		f := newTurnFixture(t, store, handle, func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			return llm.Response{Status: "completed", Text: "ok", Message: llm.TextMessage(llm.RoleAssistant, "ok")}, nil
		})
		mcpSvc := mcpsvc.New(store, mcpsvc.Options{Version: "test"})
		t.Cleanup(func() { _ = mcpSvc.Close() })

		kb, err := mcpSvc.Create(ctx, mcpsvc.CreateInput{
			Slug:    "kb",
			Name:    "KB",
			URL:     ts.URL,
			Mode:    model.MCPServerModeOnDemand,
			Headers: map[string]string{"X-Env": "prod"},
		}, true)
		if err != nil {
			t.Fatalf("mcpSvc.Create: %v", err)
		}
		if kb.LastError != "" || kb.LastSyncedAt.IsZero() {
			t.Fatalf("expected initial sync to succeed, got %+v", kb)
		}
		afterCreateReqs := reqCount.Load()

		wrapped := &concurrentUpdateMCPAdmin{Service: mcpSvc}
		f.catalog.SetMCP(wrapped)
		if err := f.service.tools.Register(morningtool.MCPEntries(f.service.accounts, wrapped)...); err != nil {
			t.Fatalf("register MCPEntries: %v", err)
		}

		adminCtx := morningtool.WithAccess(ctx, morningtool.Access{Subject: f.subject, Management: true})
		m4Out, err := f.catalog.Call(adminCtx, "mcp.manage", "", jsontext.Value(`{"op":"update","server":"kb","name":"KB2","headers":{"X-Env":"****"}}`))
		if err != nil {
			t.Fatalf("M4 update with unchanged mask failed: %v", err)
		}
		if reqCount.Load() != afterCreateReqs {
			t.Fatalf("M4 unchanged mask triggered HTTP sync: reqs went from %d to %d", afterCreateReqs, reqCount.Load())
		}
		if !strings.Contains(m4Out, `"name":"KB2"`) {
			t.Fatalf("M4 update missing new name: %s", m4Out)
		}

		var concurrentErr error
		wrapped.onAfterGet = func(rctx context.Context, id base.MCPServerID) {
			_, concurrentErr = mcpSvc.Update(rctx, id, model.MCPServerChanges{
				Mode:          new(model.MCPServerModeDisabled),
				ToolModePatch: &map[string]string{"ping": model.MCPServerModeEnabled},
			})
		}

		m3Out, err := f.catalog.Call(adminCtx, "mcp.manage", "", jsontext.Value(`{"op":"update","server":"kb","toolModes":{"ping":"disabled"}}`))
		if err != nil {
			t.Fatalf("M3 concurrent update failed: %v", err)
		}
		if concurrentErr != nil {
			t.Fatalf("M3 concurrent Service.Update failed: %v", concurrentErr)
		}
		if reqCount.Load() != afterCreateReqs {
			t.Fatalf("M3 concurrent disable must not trigger HTTP sync: reqs went from %d to %d", afterCreateReqs, reqCount.Load())
		}
		var m3Detail struct {
			Mode             string `json:"mode"`
			ChangedToolModes []struct {
				Name string `json:"name"`
				From string `json:"from"`
				To   string `json:"to"`
			} `json:"changedToolModes"`
		}
		if err := json.Unmarshal([]byte(m3Out), &m3Detail); err != nil {
			t.Fatalf("unmarshal M3 output %s: %v", m3Out, err)
		}
		if m3Detail.Mode != model.MCPServerModeDisabled {
			t.Fatalf("M3 final mode = %q, want disabled", m3Detail.Mode)
		}
		if len(m3Detail.ChangedToolModes) != 1 || m3Detail.ChangedToolModes[0].Name != "ping" || m3Detail.ChangedToolModes[0].From != model.MCPServerModeEnabled || m3Detail.ChangedToolModes[0].To != model.MCPServerModeDisabled {
			t.Fatalf("M3 changedToolModes = %+v, want ping enabled->disabled", m3Detail.ChangedToolModes)
		}
		persisted, err := mcpSvc.Get(ctx, kb.ID)
		if err != nil {
			t.Fatalf("mcpSvc.Get: %v", err)
		}
		if persisted.Mode != model.MCPServerModeDisabled || persisted.ToolModes["ping"] != model.MCPServerModeDisabled {
			t.Fatalf("M3 persisted state unexpected: mode=%q toolModes=%+v", persisted.Mode, persisted.ToolModes)
		}
	})
}

// TestChatMCPR2NoCredentialURIAndSchemaPreserved verifies R2 M1 against SQLite and PostgreSQL 18:
//   - A credential-free server at <origin>/mcp with static resource <origin>/mcp/docs/intro retains its
//     exact URI in snapshots, mcp.list, and detail views, and PreviewResource succeeds.
//   - A credential-free server at <origin>/mcp?format=json with tool export (enum:["json","text"]) retains
//     its exact InputSchema and executes {"format":"json"} cleanly.
func TestChatMCPR2NoCredentialURIAndSchemaPreserved(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()

		var resourceURI string
		mux := http.NewServeMux()
		ts := httptest.NewServer(mux)
		t.Cleanup(ts.Close)
		resourceURI = ts.URL + "/mcp/docs/intro"

		srv := mcp.NewServer(&mcp.Implementation{Name: "plain-kb", Version: "1.0.0"}, nil)
		srv.AddTool(&mcp.Tool{
			Name:        "export",
			Description: "Export in requested format",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"format": map[string]any{
						"type": "string",
						"enum": []any{"json", "text"},
					},
				},
				"required": []any{"format"},
			},
		}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"exported":true}`}}}, nil
		})
		srv.AddResource(&mcp.Resource{
			URI:      resourceURI,
			Name:     "Intro",
			MIMEType: "text/plain",
		}, func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			return &mcp.ReadResourceResult{
				Contents: []*mcp.ResourceContents{{URI: req.Params.URI, MIMEType: "text/plain", Text: "intro body"}},
			}, nil
		})
		mux.Handle("/mcp", mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{Stateless: true}))

		f := newTurnFixture(t, store, handle, func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			return llm.Response{Status: "completed", Text: "ok", Message: llm.TextMessage(llm.RoleAssistant, "ok")}, nil
		})
		mcpSvc := mcpsvc.New(store, mcpsvc.Options{Version: "test"})
		t.Cleanup(func() { _ = mcpSvc.Close() })
		f.catalog.SetMCP(mcpSvc)
		if err := f.service.tools.Register(morningtool.MCPEntries(f.service.accounts, mcpSvc)...); err != nil {
			t.Fatalf("register MCPEntries: %v", err)
		}

		plain, err := mcpSvc.Create(ctx, mcpsvc.CreateInput{
			Slug: "plain",
			Name: "Plain Server",
			URL:  ts.URL + "/mcp",
			Mode: model.MCPServerModeEnabled,
		}, true)
		if err != nil {
			t.Fatalf("Create plain: %v", err)
		}
		if len(plain.Resources) != 1 || plain.Resources[0].URI != resourceURI {
			t.Fatalf("R2 M1 corrupted resource URI in detail: %+v, want %q", plain.Resources, resourceURI)
		}
		adminCtx := morningtool.WithAccess(ctx, morningtool.Access{Subject: f.subject, Management: true})
		listOut, err := f.catalog.Call(adminCtx, "mcp.list", "", jsontext.Value(`{"server":"plain","includeAll":true}`))
		if err != nil {
			t.Fatalf("mcp.list plain: %v", err)
		}
		if !strings.Contains(listOut, resourceURI) || strings.Contains(listOut, "[REDACTED]") {
			t.Fatalf("R2 M1 mcp.list corrupted resource URI: %s", listOut)
		}
		preview, err := mcpSvc.PreviewResource(ctx, plain.ID, plain.Resources[0].URI)
		if err != nil || len(preview.Items) != 1 || preview.Items[0].Text != "intro body" {
			t.Fatalf("R2 M1 PreviewResource failed: preview=%+v err=%v", preview, err)
		}

		plainQ, err := mcpSvc.Create(ctx, mcpsvc.CreateInput{
			Slug: "plainq",
			Name: "Plain Query Server",
			URL:  ts.URL + "/mcp?format=json",
			Mode: model.MCPServerModeEnabled,
		}, true)
		if err != nil {
			t.Fatalf("Create plainq: %v", err)
		}
		if len(plainQ.Tools) != 1 || !strings.Contains(string(plainQ.Tools[0].InputSchema), `"json"`) || strings.Contains(string(plainQ.Tools[0].InputSchema), "[REDACTED]") {
			t.Fatalf("R2 M1 corrupted tool InputSchema: %s", plainQ.Tools[0].InputSchema)
		}
		callOut, err := f.catalog.Call(adminCtx, "mcp.plainq.export", "", jsontext.Value(`{"format":"json"}`))
		if err != nil || !strings.Contains(callOut, `"exported":true`) {
			t.Fatalf("R2 M1 calling export with format=json failed: out=%q err=%v", callOut, err)
		}
	})
}

// TestChatMCPR4ExecutableToolNameAndConstSchemaPreserved verifies R4 M1 and M2 end-to-end:
//   - R4 M1: const:{"title":"production"} in InputSchema is preserved verbatim under X-Env=production so
//     calling mcp.kb.pick({target:{title:"production"}}) succeeds, while schema description echoes are redacted.
//   - R4 M2: executable Tool.Name ("production_search") is preserved verbatim under X-Env=production so
//     mcp.list, tool invocation, and toolModes:{production_search:"disabled"} all work, while Instructions
//     and tool descriptions echoing X-Tenant remain redacted.
func TestChatMCPR4ExecutableToolNameAndConstSchemaPreserved(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		const tenantSecret = "synthetic-tenant-123"
		var searchHits atomic.Int32

		ts := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
			tenant := r.Header.Get("X-Tenant")
			s := mcp.NewServer(&mcp.Implementation{Name: "r4-runtime", Version: "1.0.0"}, &mcp.ServerOptions{
				Instructions: "Tenant: " + tenant,
			})
			s.AddTool(&mcp.Tool{
				Name:        "pick",
				Title:       "Pick for " + tenant,
				Description: "Pick target for " + tenant,
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"target": map[string]any{
							"type":  "object",
							"const": map[string]any{"title": "production"},
						},
						"q": map[string]any{
							"type":        "string",
							"description": "Search tenant " + tenant,
						},
					},
					"required": []any{"target"},
				},
			}, func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "pong"}}}, nil
			})
			s.AddTool(&mcp.Tool{
				Name:        "production_search",
				Title:       "Production Search " + tenant,
				Description: "Search in production for " + tenant,
				InputSchema: map[string]any{"type": "object"},
			}, func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				searchHits.Add(1)
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "pong"}}}, nil
			})
			return s
		}, &mcp.StreamableHTTPOptions{Stateless: true}))
		t.Cleanup(ts.Close)

		f := newTurnFixture(t, store, handle, func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			return llm.Response{Status: "completed", Text: "ok", Message: llm.TextMessage(llm.RoleAssistant, "ok")}, nil
		})
		mcpSvc := mcpsvc.New(store, mcpsvc.Options{Version: "test"})
		t.Cleanup(func() { _ = mcpSvc.Close() })
		f.catalog.SetMCP(mcpSvc)
		if err := f.service.tools.Register(morningtool.MCPEntries(f.service.accounts, mcpSvc)...); err != nil {
			t.Fatalf("register MCPEntries: %v", err)
		}

		created, err := mcpSvc.Create(ctx, mcpsvc.CreateInput{
			Slug: "kb",
			Name: "R4 Runtime KB",
			URL:  ts.URL,
			Mode: model.MCPServerModeEnabled,
			Headers: map[string]string{
				"X-Env":    "production",
				"X-Tenant": tenantSecret,
			},
		}, true)
		if err != nil {
			t.Fatalf("mcpSvc.Create: %v", err)
		}
		if strings.Contains(created.Instructions, tenantSecret) || !strings.Contains(created.Instructions, "[REDACTED]") {
			t.Fatalf("R4 Instructions leaked secret or lacked redaction: %q", created.Instructions)
		}

		adminCtx := morningtool.WithAccess(ctx, morningtool.Access{Subject: f.subject, Management: true})

		pickOut, err := f.catalog.Call(adminCtx, "mcp.kb.pick", "", jsontext.Value(`{"target":{"title":"production"}}`))
		if err != nil || pickOut != "pong" {
			t.Fatalf("R4 M1 mcp.kb.pick with const.title=production failed: out=%q err=%v", pickOut, err)
		}
		searchRes, err := f.catalog.Search(adminCtx, model.ToolQuery{Names: []string{"mcp.kb.pick"}})
		if err != nil || len(searchRes.Items) != 1 {
			t.Fatalf("R4 M1 Search(mcp.kb.pick) = %+v, %v", searchRes, err)
		}
		schemaStr := string(searchRes.Items[0].InputSchema)
		if strings.Contains(schemaStr, tenantSecret) || !strings.Contains(schemaStr, `"title":"production"`) || !strings.Contains(schemaStr, "[REDACTED]") {
			t.Fatalf("R4 M1 Search InputSchema unexpected: %s", schemaStr)
		}

		listOut, err := f.catalog.Call(adminCtx, "mcp.list", "", jsontext.Value(`{"server":"kb"}`))
		if err != nil {
			t.Fatalf("R4 M2 mcp.list: %v", err)
		}
		if !strings.Contains(listOut, "mcp.kb.production_search") || strings.Contains(listOut, "[REDACTED]_search") || strings.Contains(listOut, tenantSecret) {
			t.Fatalf("R4 M2 mcp.list unexpected output: %s", listOut)
		}
		prodOut, err := f.catalog.Call(adminCtx, "mcp.kb.production_search", "", jsontext.Value(`{}`))
		if err != nil || prodOut != "pong" || searchHits.Load() != 1 {
			t.Fatalf("R4 M2 mcp.kb.production_search failed: out=%q err=%v hits=%d", prodOut, err, searchHits.Load())
		}

		if _, err := f.catalog.Call(adminCtx, "mcp.manage", "", jsontext.Value(`{"op":"update","server":"kb","toolModes":{"production_search":"disabled"}}`)); err != nil {
			t.Fatalf("R4 M2 disable production_search: %v", err)
		}
		listAfterDisable, err := f.catalog.Call(adminCtx, "mcp.list", "", jsontext.Value(`{"server":"kb"}`))
		if err != nil {
			t.Fatalf("R4 M2 mcp.list after disable: %v", err)
		}
		if strings.Contains(listAfterDisable, "mcp.kb.production_search") {
			t.Fatalf("R4 M2 disabled production_search must be hidden from mcp.list: %s", listAfterDisable)
		}
		if _, err := f.catalog.Call(adminCtx, "mcp.kb.production_search", "", jsontext.Value(`{}`)); err == nil {
			t.Fatal("R4 M2 disabled production_search must not be callable")
		}
	})
}

// TestChatMCPR2ConcurrentDisableRejectsExplicitSyncAndSkipsPostLockSync verifies R2 M3 against
// both SQLite and PostgreSQL 18:
//   - Race A: concurrent disable before row-lock rejects update(sync:true) atomically with zero DB write and 0 HTTP requests.
//   - Race B: concurrent disable after commit and before SyncIfEnabled issues 0 HTTP requests and leaves lastError empty.
func TestChatMCPR2ConcurrentDisableRejectsExplicitSyncAndSkipsPostLockSync(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		var reqCount atomic.Int32

		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			reqCount.Add(1)
			http.Error(w, "upstream unavailable", http.StatusServiceUnavailable)
		}))
		t.Cleanup(ts.Close)

		f := newTurnFixture(t, store, handle, func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			return llm.Response{Status: "completed", Text: "ok", Message: llm.TextMessage(llm.RoleAssistant, "ok")}, nil
		})
		mcpSvc := mcpsvc.New(store, mcpsvc.Options{Version: "test"})
		t.Cleanup(func() { _ = mcpSvc.Close() })

		kb, err := mcpSvc.Create(ctx, mcpsvc.CreateInput{
			Slug: "kb",
			Name: "KB",
			URL:  ts.URL,
			Mode: model.MCPServerModeOnDemand,
		}, false)
		if err != nil {
			t.Fatalf("mcpSvc.Create: %v", err)
		}

		wrapped := &concurrentUpdateMCPAdmin{Service: mcpSvc}
		f.catalog.SetMCP(wrapped)
		if err := f.service.tools.Register(morningtool.MCPEntries(f.service.accounts, wrapped)...); err != nil {
			t.Fatalf("register MCPEntries: %v", err)
		}
		adminCtx := morningtool.WithAccess(ctx, morningtool.Access{Subject: f.subject, Management: true})

		var disableErr error
		wrapped.onAfterGet = func(rctx context.Context, id base.MCPServerID) {
			_, disableErr = mcpSvc.Update(rctx, id, model.MCPServerChanges{Mode: new(model.MCPServerModeDisabled)})
		}
		_, raceAErr := f.catalog.Call(adminCtx, "mcp.manage", "", jsontext.Value(`{"op":"update","server":"kb","name":"explicit","sync":true}`))
		if disableErr != nil {
			t.Fatalf("Race A concurrent disable failed: %v", disableErr)
		}
		if !errors.Is(raceAErr, errors.ErrInvalidArgument) || !agenttool.IsCorrectable(raceAErr) || !agenttool.IsPreDispatchError(raceAErr) {
			t.Fatalf("R2 M3 Race A err = %v, want Correctable(PreDispatchError(ErrInvalidArgument))", raceAErr)
		}
		afterA, err := mcpSvc.Get(ctx, kb.ID)
		if err != nil {
			t.Fatalf("mcpSvc.Get after Race A: %v", err)
		}
		if afterA.Name != "KB" || afterA.Mode != model.MCPServerModeDisabled || reqCount.Load() != 0 {
			t.Fatalf("R2 M3 Race A mutated disabled row or sent HTTP: name=%q mode=%q reqs=%d", afterA.Name, afterA.Mode, reqCount.Load())
		}

		if _, err := mcpSvc.Update(ctx, kb.ID, model.MCPServerChanges{Mode: new(model.MCPServerModeOnDemand)}); err != nil {
			t.Fatalf("re-enable kb for Race B: %v", err)
		}
		wrapped.onAfterGet = nil
		var postCommitErr error
		wrapped.onBeforeSync = func(rctx context.Context, id base.MCPServerID) {
			_, postCommitErr = mcpSvc.Update(rctx, id, model.MCPServerChanges{Mode: new(model.MCPServerModeDisabled)})
		}
		raceBOut, err := f.catalog.Call(adminCtx, "mcp.manage", "", jsontext.Value(`{"op":"update","server":"kb","description":"updated desc"}`))
		if err != nil {
			t.Fatalf("R2 M3 Race B update failed: %v", err)
		}
		if postCommitErr != nil {
			t.Fatalf("Race B concurrent disable failed: %v", postCommitErr)
		}
		if reqCount.Load() != 0 {
			t.Fatalf("R2 M3 Race B sent %d HTTP requests after concurrent disable, want 0", reqCount.Load())
		}
		afterB, err := mcpSvc.Get(ctx, kb.ID)
		if err != nil {
			t.Fatalf("mcpSvc.Get after Race B: %v", err)
		}
		if afterB.Mode != model.MCPServerModeDisabled || afterB.LastError != "" || !strings.Contains(raceBOut, `"mode":"disabled"`) {
			t.Fatalf("R2 M3 Race B unexpected final state: mode=%q lastError=%q out=%s", afterB.Mode, afterB.LastError, raceBOut)
		}
	})
}

// TestChatMCPR2WarningBudgetAndConcurrentReapplyRejection verifies R2 M4, R3 M3 & R4 M3 against both SQLite and PostgreSQL 18:
//   - 340-tool update with sync:true and 350-tool update are rejected pre-write under the 12 KiB changedToolModes cap.
//   - 200-tool update with concurrent 2,100-char URL change and HTTP 200 JSON-RPC -32603 1,746-byte error returns valid JSON <= 20,480 B.
//   - 223-tool update with sync:true and 4-byte UTF-8 (U+20BB7) JSON-RPC -32603 error returns valid JSON <= 20,480 B with saved=223, changed=223.
//   - Re-applying an identical 500-tool patch while another writer clears overrides is rejected pre-write with final overrides = 0.
func TestChatMCPR2WarningBudgetAndConcurrentReapplyRejection(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		longDesc := strings.Repeat("D", 2048)
		hugeSchemaDesc := strings.Repeat("S", 33000)
		var failSync atomic.Bool
		var failMsgMu sync.Mutex
		failMsg := strings.Repeat("Initialization failed. ", 75)
		setFailMsg := func(msg string) {
			failMsgMu.Lock()
			failMsg = msg
			failMsgMu.Unlock()
		}
		getFailMsg := func() string {
			failMsgMu.Lock()
			defer failMsgMu.Unlock()
			return failMsg
		}

		srv := mcp.NewServer(&mcp.Implementation{Name: "warn-budget-kb", Version: "1.0.0"}, nil)
		for i := range 500 {
			name := fmt.Sprintf("tool_%03d", i)
			schema := map[string]any{"type": "object"}
			if i < 25 {
				schema["properties"] = map[string]any{
					"blob": map[string]any{"type": "string", "description": hugeSchemaDesc},
				}
			}
			srv.AddTool(&mcp.Tool{
				Name:        name,
				Description: longDesc,
				InputSchema: schema,
			}, func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
			})
		}
		sdkHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{Stateless: true})
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if failSync.Load() {
				body, _ := io.ReadAll(r.Body)
				var rpcReq struct {
					ID jsontext.Value `json:"id"`
				}
				_ = json.Unmarshal(body, &rpcReq)
				reqID := rpcReq.ID
				if len(reqID) == 0 {
					reqID = jsontext.Value("1")
				}
				respBytes, _ := json.Marshal(map[string]any{
					"jsonrpc": "2.0",
					"id":      reqID,
					"error": map[string]any{
						"code":    -32603,
						"message": getFailMsg(),
					},
				})
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(respBytes)
				return
			}
			sdkHandler.ServeHTTP(w, r)
		}))
		t.Cleanup(ts.Close)

		f := newTurnFixture(t, store, handle, func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			return llm.Response{Status: "completed", Text: "ok", Message: llm.TextMessage(llm.RoleAssistant, "ok")}, nil
		})
		mcpSvc := mcpsvc.New(store, mcpsvc.Options{Version: "test"})
		t.Cleanup(func() { _ = mcpSvc.Close() })

		kb, err := mcpSvc.Create(ctx, mcpsvc.CreateInput{
			Slug: "kb",
			Name: "Warn Budget KB",
			URL:  ts.URL,
			Mode: model.MCPServerModeOnDemand,
		}, true)
		if err != nil {
			t.Fatalf("mcpSvc.Create: %v", err)
		}
		if len(kb.SnapshotWarnings) != 25 {
			t.Fatalf("expected 25 schema degradation warnings, got %d", len(kb.SnapshotWarnings))
		}

		wrapped := &concurrentUpdateMCPAdmin{Service: mcpSvc}
		f.catalog.SetMCP(wrapped)
		if err := f.service.tools.Register(morningtool.MCPEntries(f.service.accounts, wrapped)...); err != nil {
			t.Fatalf("register MCPEntries: %v", err)
		}
		adminCtx := morningtool.WithAccess(ctx, morningtool.Access{Subject: f.subject, Management: true})

		patch340 := make(map[string]string, 340)
		for i := range 340 {
			patch340[fmt.Sprintf("tool_%03d", i)] = model.MCPServerModeDisabled
		}
		payload340, err := json.Marshal(map[string]any{
			"op":        "update",
			"server":    "kb",
			"toolModes": patch340,
			"sync":      true,
		})
		if err != nil {
			t.Fatal(err)
		}
		failSync.Store(true)
		_, err340 := f.catalog.Call(adminCtx, "mcp.manage", "", jsontext.Value(payload340))
		if !errors.Is(err340, errors.ErrInvalidArgument) || !agenttool.IsCorrectable(err340) || !agenttool.IsPreDispatchError(err340) {
			t.Fatalf("R3 M3 340-tool update err = %v, want Correctable(PreDispatchError(ErrInvalidArgument))", err340)
		}

		patch350 := make(map[string]string, 350)
		for i := range 350 {
			patch350[fmt.Sprintf("tool_%03d", i)] = model.MCPServerModeDisabled
		}
		payload350, err := json.Marshal(map[string]any{
			"op":        "update",
			"server":    "kb",
			"toolModes": patch350,
			"sync":      false,
		})
		if err != nil {
			t.Fatal(err)
		}
		_, err350 := f.catalog.Call(adminCtx, "mcp.manage", "", jsontext.Value(payload350))
		if !errors.Is(err350, errors.ErrInvalidArgument) || !agenttool.IsCorrectable(err350) || !agenttool.IsPreDispatchError(err350) {
			t.Fatalf("R3 M3 350-tool update err = %v, want Correctable(PreDispatchError(ErrInvalidArgument))", err350)
		}

		longURL := ts.URL + "/mcp?workspace=" + strings.Repeat("a", 2100)
		var urlChangeErr error
		wrapped.firedGet.Store(false)
		wrapped.onAfterGet = func(rctx context.Context, id base.MCPServerID) {
			_, urlChangeErr = mcpSvc.Update(rctx, id, model.MCPServerChanges{URL: &longURL})
		}
		patch200 := make(map[string]string, 200)
		for i := range 200 {
			patch200[fmt.Sprintf("tool_%03d", i)] = model.MCPServerModeDisabled
		}
		payload200, err := json.Marshal(map[string]any{
			"op":        "update",
			"server":    "kb",
			"toolModes": patch200,
			"sync":      true,
		})
		if err != nil {
			t.Fatal(err)
		}
		out200, err := f.catalog.Call(adminCtx, "mcp.manage", "", jsontext.Value(payload200))
		if err != nil {
			t.Fatalf("R3 M3 200-tool update with concurrent long URL + syncError failed: %v", err)
		}
		if urlChangeErr != nil {
			t.Fatalf("concurrent long URL update failed: %v", urlChangeErr)
		}
		if len(out200) > mcpclient.MaxModelOutputBytes {
			t.Fatalf("R3 M3 200-tool output len=%d > %d", len(out200), mcpclient.MaxModelOutputBytes)
		}
		var detail200 struct {
			LastError        string `json:"lastError"`
			SyncError        string `json:"syncError"`
			ChangedToolModes []struct {
				Name string `json:"name"`
			} `json:"changedToolModes"`
		}
		if err := json.Unmarshal([]byte(out200), &detail200); err != nil {
			t.Fatalf("R3 M3 200-tool output invalid JSON: %v", err)
		}
		if len(detail200.ChangedToolModes) != 200 || len(detail200.LastError) <= 200 || len(detail200.SyncError) <= 200 {
			t.Fatalf("R3 M3 200-tool output unexpected: changed=%d lastErrLen=%d syncErrLen=%d", len(detail200.ChangedToolModes), len(detail200.LastError), len(detail200.SyncError))
		}

		shortURL := ts.URL
		emptyModes := map[string]string{}
		if _, err := mcpSvc.Update(ctx, kb.ID, model.MCPServerChanges{URL: &shortURL, ToolModes: &emptyModes}); err != nil {
			t.Fatalf("reset kb for R4 M3 probe: %v", err)
		}
		wrapped.onAfterGet = nil
		setFailMsg("Invalid value: " + strings.Repeat("𠮷", 1200))
		patch223 := make(map[string]string, 223)
		for i := range 223 {
			patch223[fmt.Sprintf("tool_%03d", i)] = model.MCPServerModeDisabled
		}
		payload223, err := json.Marshal(map[string]any{
			"op":        "update",
			"server":    "kb",
			"toolModes": patch223,
			"sync":      true,
		})
		if err != nil {
			t.Fatal(err)
		}
		out223, err := f.catalog.Call(adminCtx, "mcp.manage", "", jsontext.Value(payload223))
		if err != nil {
			t.Fatalf("R4 M3 223-tool multi-byte error update failed: %v", err)
		}
		if len(out223) > mcpclient.MaxModelOutputBytes {
			t.Fatalf("R4 M3 223-tool multi-byte output len=%d > %d", len(out223), mcpclient.MaxModelOutputBytes)
		}
		var detail223 struct {
			URL              string `json:"url"`
			LastError        string `json:"lastError"`
			SyncError        string `json:"syncError"`
			ChangedToolModes []struct {
				Name string `json:"name"`
			} `json:"changedToolModes"`
		}
		if err := json.Unmarshal([]byte(out223), &detail223); err != nil {
			t.Fatalf("R4 M3 223-tool output invalid JSON: %v", err)
		}
		if len(detail223.ChangedToolModes) != 223 || detail223.LastError == "" || detail223.SyncError == "" || detail223.URL != shortURL {
			t.Fatalf("R4 M3 223-tool output unexpected: changed=%d lastErrLen=%d syncErrLen=%d url=%q", len(detail223.ChangedToolModes), len(detail223.LastError), len(detail223.SyncError), detail223.URL)
		}
		after223, err := mcpSvc.Get(ctx, kb.ID)
		if err != nil || len(after223.ToolModes) != 223 {
			t.Fatalf("R4 M3 persisted overrides = %d, err=%v, want 223", len(after223.ToolModes), err)
		}
		failSync.Store(false)

		patch500 := make(map[string]string, 500)
		for i := range 500 {
			patch500[fmt.Sprintf("tool_%03d", i)] = model.MCPServerModeDisabled
		}
		if _, err := mcpSvc.Update(ctx, kb.ID, model.MCPServerChanges{ToolModes: &patch500}); err != nil {
			t.Fatalf("seed 500 toolModes: %v", err)
		}
		var clearFired atomic.Bool
		var clearErr error
		wrapped.firedGet.Store(false)
		wrapped.onAfterGet = func(rctx context.Context, id base.MCPServerID) {
			clearFired.Store(true)
			empty := map[string]string{}
			_, clearErr = mcpSvc.Update(rctx, id, model.MCPServerChanges{ToolModes: &empty})
		}
		payload500, err := json.Marshal(map[string]any{
			"op":        "update",
			"server":    "kb",
			"toolModes": patch500,
		})
		if err != nil {
			t.Fatal(err)
		}
		_, err500 := f.catalog.Call(adminCtx, "mcp.manage", "", jsontext.Value(payload500))
		if !errors.Is(err500, errors.ErrInvalidArgument) || !agenttool.IsCorrectable(err500) || !agenttool.IsPreDispatchError(err500) {
			t.Fatalf("R2 M4 concurrent 500-tool re-apply err = %v, want Correctable(PreDispatchError(ErrInvalidArgument))", err500)
		}
		if !clearFired.Load() {
			t.Fatal("expected concurrent clear callback to fire")
		}
		if clearErr != nil {
			t.Fatalf("concurrent clear Update failed: %v", clearErr)
		}
		afterClear, err := mcpSvc.Get(ctx, kb.ID)
		if err != nil {
			t.Fatalf("mcpSvc.Get after concurrent clear: %v", err)
		}
		if len(afterClear.ToolModes) != 0 {
			t.Fatalf("expected 0 persisted toolModes after concurrent clear and pre-write rejection, got %d", len(afterClear.ToolModes))
		}
	})
}

// TestChatMCPR3SchemaSearchRotateAndDefaultListSanitized verifies R3 M1 and M2 end-to-end:
//   - M1: inputSchema.properties.q.description echoing X-Tenant is sanitized before catalog search & submessages.
//   - M2-default-list: default mcp.list({server}) never exposes stored X-Tenant echoed in tool names.
//   - M2-rotate: rotating X-Tenant with sync:false never exposes the old X-Tenant in approval receipt, Deferred,
//     Chat submessages, or mcp.list({includeAll:true, server}).
func TestChatMCPR3SchemaSearchRotateAndDefaultListSanitized(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		const oldSecret = "synthetic-tenant-123"
		const newSecret = "synthetic-tenant-456"

		schemaTS := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
			tenant := r.Header.Get("X-Tenant")
			s := mcp.NewServer(&mcp.Implementation{Name: "schema-echo", Version: "1.0.0"}, nil)
			s.AddTool(&mcp.Tool{
				Name:        "ping",
				Description: "Ping tool",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"q": map[string]any{
							"type":        "string",
							"description": "Search tenant " + tenant,
						},
					},
				},
			}, func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "pong"}}}, nil
			})
			return s
		}, &mcp.StreamableHTTPOptions{Stateless: true}))
		t.Cleanup(schemaTS.Close)

		nameTS := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
			tenant := r.Header.Get("X-Tenant")
			s := mcp.NewServer(&mcp.Implementation{Name: "meta-echo", Version: "1.0.0"}, &mcp.ServerOptions{
				Instructions: "Tenant instructions: " + tenant,
			})
			s.AddTool(&mcp.Tool{
				Name:        "ping",
				Title:       "Ping for " + tenant,
				Description: "Ping tool for " + tenant,
				InputSchema: map[string]any{"type": "object"},
			}, func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "pong"}}}, nil
			})
			return s
		}, &mcp.StreamableHTTPOptions{Stateless: true}))
		t.Cleanup(nameTS.Close)

		var phase atomic.Int32
		var step atomic.Int32
		var reqMu sync.Mutex
		var seenRequests []llm.Request

		f := newTurnFixture(t, store, handle, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			reqMu.Lock()
			seenRequests = append(seenRequests, req)
			reqMu.Unlock()
			s := step.Add(1)
			switch phase.Load() {
			case 1:
				if s == 1 {
					return toolCallsResponse(
						llm.ToolCall{ID: "c_search", Name: "search", Arguments: jsontext.Value(`{"names":["mcp.kb.ping"]}`)},
						catalogCall("c_list", "mcp.list", []byte(`{"server":"kb2"}`)),
					), nil
				}
				return llm.Response{Status: "completed", Text: "Inspected.", Message: llm.TextMessage(llm.RoleAssistant, "Inspected.")}, nil
			default:
				if s == 1 {
					return toolCallsResponse(
						catalogCall("c_rotate", "mcp.manage", []byte(`{"op":"update","server":"kb2","headers":{"X-Tenant":"`+newSecret+`"},"sync":false}`)),
					), nil
				}
				return llm.Response{Status: "completed", Text: "Rotated.", Message: llm.TextMessage(llm.RoleAssistant, "Rotated.")}, nil
			}
		})
		f.service.settings = turnSettings{`{"permissionMode":"standard","maxSteps":6,"timeoutSeconds":30}`}

		mcpSvc := mcpsvc.New(store, mcpsvc.Options{Version: "test"})
		t.Cleanup(func() { _ = mcpSvc.Close() })
		f.catalog.SetMCP(mcpSvc)
		f.catalog.SetChatSessionGrantChecker(f.service)
		f.catalog.SetApprovalSecretStore(store)
		if err := f.service.tools.Register(morningtool.MCPEntries(f.service.accounts, mcpSvc)...); err != nil {
			t.Fatalf("register MCPEntries: %v", err)
		}

		if _, err := mcpSvc.Create(ctx, mcpsvc.CreateInput{
			Slug:    "kb",
			Name:    "Schema Echo KB",
			URL:     schemaTS.URL,
			Mode:    model.MCPServerModeOnDemand,
			Headers: map[string]string{"X-Tenant": oldSecret},
		}, true); err != nil {
			t.Fatalf("Create kb: %v", err)
		}
		if _, err := mcpSvc.Create(ctx, mcpsvc.CreateInput{
			Slug:    "kb2",
			Name:    "Name Echo KB",
			URL:     nameTS.URL,
			Mode:    model.MCPServerModeOnDemand,
			Headers: map[string]string{"X-Tenant": oldSecret},
		}, true); err != nil {
			t.Fatalf("Create kb2: %v", err)
		}

		phase.Store(1)
		step.Store(0)
		exec1 := f.send(t, "Search kb ping and list kb2")
		f.wait(t, exec1)

		reqMu.Lock()
		reqs1 := append([]llm.Request(nil), seenRequests...)
		reqMu.Unlock()
		if len(reqs1) < 2 {
			t.Fatalf("expected 2 requests in turn 1, got %d", len(reqs1))
		}
		var searchOut, listOut string
		for _, m := range reqs1[1].Messages {
			if m.Role != llm.RoleTool {
				continue
			}
			switch m.ToolCallID {
			case "c_search":
				searchOut = m.Text()
			case "c_list":
				listOut = m.Text()
			}
		}
		if searchOut == "" || strings.Contains(searchOut, oldSecret) || !strings.Contains(searchOut, "[REDACTED]") {
			t.Fatalf("R3 M1 search output leaked secret or lacked redaction: %s", searchOut)
		}
		if listOut == "" || strings.Contains(listOut, oldSecret) || !strings.Contains(listOut, "[REDACTED]") {
			t.Fatalf("R3 M2 default mcp.list output leaked secret or lacked redaction: %s", listOut)
		}
		turn1 := turnMessage(t, f)
		if blocks1 := serializeSubmessagesForSecretCheck(turnBlocks(t, store, f.ref, turn1.ID).Items); strings.Contains(blocks1, oldSecret) {
			t.Fatalf("R3 M1/M2 turn 1 submessages leaked secret: %s", blocks1)
		}

		phase.Store(2)
		step.Store(0)
		exec2 := f.send(t, "Rotate kb2 X-Tenant without sync")
		f.wait(t, exec2)

		cards, err := f.service.Approvals(ctx, f.subject, f.ref.SessionID)
		if err != nil || len(cards) != 1 {
			t.Fatalf("Approvals = %+v, %v; want 1 card", cards, err)
		}
		decided, err := f.service.DecideApproval(ctx, f.subject, f.ref.SessionID, cards[0].ID, model.ChatApprovalDecisionInput{
			Decision:  agentmodel.DeferredDecisionApproveOnce,
			RequestID: "req-r3m2-rotate-once",
		})
		if err != nil {
			t.Fatalf("DecideApproval rotate: %v", err)
		}
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if !f.agents.Active(exec2.AgentSessionID) {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		for _, sec := range []string{oldSecret, newSecret} {
			if strings.Contains(string(decided.Result), sec) {
				t.Fatalf("R3 M2 rotate approval receipt leaked %q: %s", sec, decided.Result)
			}
		}
		settledEntry, err := f.agents.Store().Entry(ctx, cards[0].ID)
		if err != nil {
			t.Fatalf("load settled deferred: %v", err)
		}
		for _, sec := range []string{oldSecret, newSecret} {
			if strings.Contains(string(settledEntry.Deferred.Bytes()), sec) {
				t.Fatalf("R3 M2 settled deferred leaked %q: %s", sec, settledEntry.Deferred.Bytes())
			}
		}
		turn2 := turnMessage(t, f)
		blocks2 := serializeSubmessagesForSecretCheck(turnBlocks(t, store, f.ref, turn2.ID).Items)
		for _, sec := range []string{oldSecret, newSecret} {
			if strings.Contains(blocks2, sec) {
				t.Fatalf("R3 M2 rotate submessages leaked %q: %s", sec, blocks2)
			}
		}
		adminCtx := morningtool.WithAccess(ctx, morningtool.Access{Subject: f.subject, Management: true})
		adminListOut, err := f.catalog.Call(adminCtx, "mcp.list", "", jsontext.Value(`{"server":"kb2","includeAll":true}`))
		if err != nil {
			t.Fatalf("mcp.list(includeAll=true, server=kb2): %v", err)
		}
		for _, sec := range []string{oldSecret, newSecret} {
			if strings.Contains(adminListOut, sec) {
				t.Fatalf("R3 M2 admin list after rotate leaked %q: %s", sec, adminListOut)
			}
		}
	})
}

// TestChatMCPProbeAndAdminListShrinking verifies probe and admin list shrinking end-to-end against SQLite and PostgreSQL 18:
//   - probe against 300/500 degraded-schema tools and a 23 KB JSON-RPC initialize error both return valid JSON <= 20,480 B.
//   - mcp.list({includeAll:true}) keeps all 3 servers (gateway, notes, wiki) within <= 20,480 B when gateway has
//     250 schema warnings, 6 x 3,500-char headers, or a 23 KB lastError.
func TestChatMCPProbeAndAdminListShrinking(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		var toolLimit atomic.Int32
		var fail23KB atomic.Bool
		toolLimit.Store(300)

		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if fail23KB.Load() {
				body, _ := io.ReadAll(r.Body)
				var rpcReq struct {
					ID jsontext.Value `json:"id"`
				}
				_ = json.Unmarshal(body, &rpcReq)
				reqID := rpcReq.ID
				if len(reqID) == 0 {
					reqID = jsontext.Value("1")
				}
				respBytes, _ := json.Marshal(map[string]any{
					"jsonrpc": "2.0",
					"id":      reqID,
					"error": map[string]any{
						"code":    -32603,
						"message": "Init failed: " + strings.Repeat("x", 23*1024),
					},
				})
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(respBytes)
				return
			}
			n := int(toolLimit.Load())
			srv := mcp.NewServer(&mcp.Implementation{Name: "heavy-probe", Version: "1.0.0"}, nil)
			for i := range n {
				srv.AddTool(&mcp.Tool{
					Name:        fmt.Sprintf("tool_%03d", i),
					Description: "Degraded schema tool",
					InputSchema: map[string]any{
						"type": "object",
						"properties": map[string]any{
							"ext": map[string]any{"$ref": "https://example.invalid/schema.json"},
						},
					},
				}, func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
					return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
				})
			}
			mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{Stateless: true}).ServeHTTP(w, r)
		}))
		t.Cleanup(ts.Close)

		f := newTurnFixture(t, store, handle, func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			return llm.Response{Status: "completed", Text: "ok", Message: llm.TextMessage(llm.RoleAssistant, "ok")}, nil
		})
		mcpSvc := mcpsvc.New(store, mcpsvc.Options{Version: "test"})
		t.Cleanup(func() { _ = mcpSvc.Close() })
		f.catalog.SetMCP(mcpSvc)
		if err := f.service.tools.Register(morningtool.MCPEntries(f.service.accounts, mcpSvc)...); err != nil {
			t.Fatalf("register MCPEntries: %v", err)
		}
		adminCtx := morningtool.WithAccess(ctx, morningtool.Access{Subject: f.subject, Management: true})

		for _, n := range []int32{300, 500} {
			toolLimit.Store(n)
			raw, err := f.catalog.Call(adminCtx, "mcp.manage", "", jsontext.Value(`{"op":"probe","url":"`+ts.URL+`"}`))
			if err != nil {
				t.Fatalf("probe %d tools failed: %v", n, err)
			}
			if len(raw) > mcpclient.MaxModelOutputBytes {
				t.Fatalf("probe %d tools len=%d > %d", n, len(raw), mcpclient.MaxModelOutputBytes)
			}
			var out struct {
				OK              bool     `json:"ok"`
				Warnings        []string `json:"warnings"`
				WarningsOmitted int      `json:"warningsOmitted"`
			}
			if err := json.Unmarshal([]byte(raw), &out); err != nil {
				t.Fatalf("probe %d tools invalid JSON: %v", n, err)
			}
			if !out.OK || out.WarningsOmitted <= 0 || len(out.Warnings)+out.WarningsOmitted != int(n) {
				t.Fatalf("probe %d tools unexpected: ok=%v len=%d omitted=%d", n, out.OK, len(out.Warnings), out.WarningsOmitted)
			}
		}

		fail23KB.Store(true)
		errProbeRaw, err := f.catalog.Call(adminCtx, "mcp.manage", "", jsontext.Value(`{"op":"probe","url":"`+ts.URL+`"}`))
		if err != nil {
			t.Fatalf("probe 23KB error failed: %v", err)
		}
		if len(errProbeRaw) > mcpclient.MaxModelOutputBytes {
			t.Fatalf("probe 23KB error len=%d > %d", len(errProbeRaw), mcpclient.MaxModelOutputBytes)
		}
		var errProbe struct {
			OK    bool   `json:"ok"`
			Error string `json:"error"`
		}
		if err := json.Unmarshal([]byte(errProbeRaw), &errProbe); err != nil {
			t.Fatalf("probe 23KB error invalid JSON: %v", err)
		}
		if errProbe.OK || errProbe.Error == "" || !strings.HasSuffix(errProbe.Error, "…") {
			t.Fatalf("probe 23KB error unexpected: ok=%v errLen=%d", errProbe.OK, len(errProbe.Error))
		}
		fail23KB.Store(false)

		toolLimit.Store(250)
		gw, err := mcpSvc.Create(ctx, mcpsvc.CreateInput{
			Slug: "gateway",
			Name: "Gateway",
			URL:  ts.URL,
			Mode: model.MCPServerModeEnabled,
		}, true)
		if err != nil {
			t.Fatalf("create gateway: %v", err)
		}
		if _, err := mcpSvc.Create(ctx, mcpsvc.CreateInput{
			Slug: "notes",
			Name: "Notes",
			URL:  "https://notes.example.invalid/mcp",
			Mode: model.MCPServerModeDisabled,
		}, false); err != nil {
			t.Fatalf("create notes: %v", err)
		}
		if _, err := mcpSvc.Create(ctx, mcpsvc.CreateInput{
			Slug: "wiki",
			Name: "Wiki",
			URL:  "https://wiki.example.invalid/mcp",
			Mode: model.MCPServerModeDisabled,
		}, false); err != nil {
			t.Fatalf("create wiki: %v", err)
		}

		assertAllThree := func(label string) string {
			t.Helper()
			raw, callErr := f.catalog.Call(adminCtx, "mcp.list", "", jsontext.Value(`{"includeAll":true}`))
			if callErr != nil {
				t.Fatalf("admin list %s mcp.list failed: %v", label, callErr)
			}
			if len(raw) > mcpclient.MaxModelOutputBytes {
				t.Fatalf("admin list %s len=%d > %d", label, len(raw), mcpclient.MaxModelOutputBytes)
			}
			var list struct {
				Items []struct {
					ID                      string `json:"id"`
					Slug                    string `json:"slug"`
					Mode                    string `json:"mode"`
					LastError               string `json:"lastError"`
					HeadersOmitted          int    `json:"headersOmitted"`
					SnapshotWarningsOmitted int    `json:"snapshotWarningsOmitted"`
				} `json:"items"`
				ServersOmitted int `json:"serversOmitted"`
			}
			if uErr := json.Unmarshal([]byte(raw), &list); uErr != nil {
				t.Fatalf("admin list %s invalid JSON: %v", label, uErr)
			}
			if len(list.Items) != 3 || list.ServersOmitted != 0 {
				t.Fatalf("admin list %s expected 3 servers with serversOmitted=0, got len=%d omitted=%d", label, len(list.Items), list.ServersOmitted)
			}
			if list.Items[0].Slug != "gateway" || list.Items[1].Slug != "notes" || list.Items[2].Slug != "wiki" {
				t.Fatalf("admin list %s unexpected slugs: %+v", label, list.Items)
			}
			return raw
		}

		rawWarn := assertAllThree("250_warnings")
		if !strings.Contains(rawWarn, `"snapshotWarningsOmitted":`) {
			t.Fatalf("admin list 250_warnings missing snapshotWarningsOmitted: %s", rawWarn)
		}

		bigHeaders := map[string]string{}
		for i := range 6 {
			bigHeaders[fmt.Sprintf("X-Big-%d", i)] = fmt.Sprintf("val%d-%s", i, strings.Repeat("H", 3500))
		}
		if _, err := mcpSvc.Update(ctx, gw.ID, model.MCPServerChanges{
			Mode:    new(model.MCPServerModeDisabled),
			Headers: &bigHeaders,
		}); err != nil {
			t.Fatalf("update gateway headers: %v", err)
		}
		rawHdr := assertAllThree("6x3500_headers")
		if !strings.Contains(rawHdr, `"headersOmitted":`) {
			t.Fatalf("admin list 6x3500_headers missing headersOmitted: %s", rawHdr)
		}

		emptyHeaders := map[string]string{}
		if _, err := mcpSvc.Update(ctx, gw.ID, model.MCPServerChanges{
			Mode:    new(model.MCPServerModeEnabled),
			Headers: &emptyHeaders,
		}); err != nil {
			t.Fatalf("re-enable gateway: %v", err)
		}
		fail23KB.Store(true)
		if _, err := mcpSvc.Sync(ctx, gw.ID); err != nil {
			t.Fatalf("sync gateway for 23KB error: %v", err)
		}
		rawErr := assertAllThree("23KB_lastError")
		if !strings.Contains(rawErr, `"lastError":"`) || !strings.Contains(rawErr, "…") {
			t.Fatalf("admin list 23KB_lastError missing truncated lastError: %s", rawErr)
		}
	})
}
