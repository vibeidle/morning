package script

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/llm"
	morningdb "github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/mcpclient"
	"github.com/vibeidle/morning/internal/morning/model"
	botservice "github.com/vibeidle/morning/internal/morning/service/bot"
	mcpsvc "github.com/vibeidle/morning/internal/morning/service/mcp"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	runtime "github.com/vibeidle/morning/internal/script"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

// TestScriptDirectCallVsAgentRunMCPTruncationAndIsErrorAC9M7 verifies AC-9 (M7 + M5):
//   - Direct morning.call("mcp.<slug>.<tool>") inside execute receives the full 40 KiB valid JSON
//     and receives {"isError":true,...} without crashing on MCP IsError responses.
//   - Nested morning.agent.run invoking the same MCP tools runs under CallModeModel: large results
//     are head+tail truncated to <= 20 KiB, and IsError is surfaced as a model tool error (ErrUpstream).
func TestScriptDirectCallVsAgentRunMCPTruncationAndIsErrorAC9M7(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		ctx := t.Context()
		const payloadSize = 40 * 1024
		bigPayload := "HEAD_MARKER_" + strings.Repeat("Z", payloadSize-len("HEAD_MARKER_")-len("_TAIL_MARKER")) + "_TAIL_MARKER"

		srv := mcp.NewServer(&mcp.Implementation{Name: "kb-script", Version: "1.0.0"}, nil)
		srv.AddTool(&mcp.Tool{
			Name:        "big_doc",
			Description: "Return 40 KiB of text",
			InputSchema: map[string]any{"type": "object"},
		}, func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: bigPayload}}}, nil
		})
		srv.AddTool(&mcp.Tool{
			Name:        "fail_tool",
			Description: "Return an MCP tool business error",
			InputSchema: map[string]any{"type": "object"},
		}, func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{
				IsError: true,
				Content: []mcp.Content{&mcp.TextContent{Text: "validation failed on row 6"}},
			}, nil
		})
		ts := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil))
		t.Cleanup(ts.Close)

		store := morningdb.New(h)
		mcpService := mcpsvc.New(store, mcpsvc.Options{Version: "test"})
		t.Cleanup(func() { _ = mcpService.Close() })
		if _, err := mcpService.Create(ctx, mcpsvc.CreateInput{
			Slug: "kb",
			Name: "Knowledge Base",
			URL:  ts.URL,
			Mode: model.MCPServerModeEnabled,
		}, true); err != nil {
			t.Fatalf("mcpService.Create: %v", err)
		}

		service, _, _, _, runCtx := fixture(t, h, func(reg *agenttool.Registry, cat *morningtool.Catalog, a *accounts) {
			cat.SetMCP(mcpService)
			if err := reg.Register(morningtool.MCPEntries(a, mcpService)...); err != nil {
				t.Fatal(err)
			}
		})

		directCode := `export default () => {
			const big = morning.call("mcp.kb.big_doc", {});
			const errRes = morning.call("mcp.kb.fail_tool", {});
			return {
				bigLen: big.text.length,
				hasHead: big.text.startsWith("HEAD_MARKER_"),
				hasTail: big.text.endsWith("_TAIL_MARKER"),
				errIsError: errRes.isError,
				errText: errRes.text,
			};
		}`
		directRes, err := service.Run(runCtx, request(directCode))
		if err != nil {
			t.Fatalf("direct script run failed: %v", err)
		}
		var directOut struct {
			BigLen     int    `json:"bigLen"`
			HasHead    bool   `json:"hasHead"`
			HasTail    bool   `json:"hasTail"`
			ErrIsError bool   `json:"errIsError"`
			ErrText    string `json:"errText"`
		}
		if err := json.Unmarshal(directRes.Output, &directOut); err != nil {
			t.Fatalf("unmarshal direct output %s: %v", directRes.Output, err)
		}
		if directOut.BigLen != payloadSize || !directOut.HasHead || !directOut.HasTail {
			t.Fatalf("direct morning.call must receive full 40 KiB payload, got %+v", directOut)
		}
		if !directOut.ErrIsError || directOut.ErrText != "validation failed on row 6" {
			t.Fatalf("direct morning.call IsError result = %+v, want isError=true + message", directOut)
		}

		// 2. Nested morning.agent.run inside execute (CallModeModel, M7): <= 20 KiB truncated text + IsError error message.
		var mu sync.Mutex
		var nestedRequests []llm.Request
		var step atomic.Int32
		service.model = fixtureModel(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			mu.Lock()
			nestedRequests = append(nestedRequests, req)
			mu.Unlock()
			if step.Add(1) == 1 {
				bigCall := llm.ToolCall{
					ID:        "nested_big",
					Name:      "call",
					Arguments: jsontext.Value(`{"name":"mcp.kb.big_doc","args":{}}`),
				}
				errCall := llm.ToolCall{
					ID:        "nested_err",
					Name:      "call",
					Arguments: jsontext.Value(`{"name":"mcp.kb.fail_tool","args":{}}`),
				}
				return llm.Response{
					Status:    "completed",
					ToolCalls: []llm.ToolCall{bigCall, errCall},
					Message: llm.Message{Role: llm.RoleAssistant, Parts: []llm.Part{
						{Type: llm.PartToolCall, ToolCall: &bigCall},
						{Type: llm.PartToolCall, ToolCall: &errCall},
					}},
				}, nil
			}
			return llm.Response{
				Status:  "completed",
				Text:    "nested done",
				Message: llm.TextMessage(llm.RoleAssistant, "nested done"),
			}, nil
		})

		nestedCode := `export default () => morning.agent.run({
			prompt: "Fetch big_doc and fail_tool",
			tools: ["mcp.kb.big_doc", "mcp.kb.fail_tool"],
			maxSteps: 4,
		}).text`
		nestedRes, err := service.Run(runCtx, request(nestedCode))
		if err != nil {
			t.Fatalf("nested agent.run script failed: %v", err)
		}
		if string(nestedRes.Output) != `"nested done"` {
			t.Fatalf("nested agent.run output = %s, want %q", nestedRes.Output, `"nested done"`)
		}

		mu.Lock()
		if len(nestedRequests) < 2 {
			mu.Unlock()
			t.Fatalf("expected >= 2 nested model requests, got %d", len(nestedRequests))
		}
		req2 := nestedRequests[1]
		mu.Unlock()

		var bigMsg, errMsg llm.Message
		for _, m := range req2.Messages {
			if m.Role != llm.RoleTool {
				continue
			}
			switch m.ToolCallID {
			case "nested_big":
				bigMsg = m
			case "nested_err":
				errMsg = m
			}
		}
		bigText := bigMsg.Text()
		if bigMsg.IsError || len(bigText) == 0 {
			t.Fatalf("nested big_doc tool message failed or empty: isError=%v text=%q", bigMsg.IsError, bigText)
		}
		if len(bigText) > mcpclient.MaxModelOutputBytes {
			t.Fatalf("M7 violation: nested morning.agent.run received %d bytes, want <= %d", len(bigText), mcpclient.MaxModelOutputBytes)
		}
		if !strings.Contains(bigText, "HEAD_MARKER_") || !strings.Contains(bigText, "_TAIL_MARKER") || !strings.Contains(bigText, "[truncated ") {
			t.Fatalf("nested big_doc output missing head/tail truncation markers: len=%d", len(bigText))
		}
		if !errMsg.IsError || !strings.Contains(errMsg.Text(), "validation failed on row 6") {
			t.Fatalf("M7/M5 violation: nested fail_tool must be an error tool message containing upstream text, got isError=%v text=%q", errMsg.IsError, errMsg.Text())
		}
	})
}

func TestM4ScriptMCPPreDispatchVsPost500WriteAttempted(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		ctx := t.Context()

		var failAfterConnect atomic.Bool
		srv := mcp.NewServer(&mcp.Implementation{Name: "m4-script-mcp", Version: "1.0.0"}, nil)
		srv.AddTool(&mcp.Tool{
			Name:        "op",
			Description: "Write operation",
			InputSchema: map[string]any{"type": "object"},
		}, func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"ok":true}`}}}, nil
		})
		baseHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)
		boomTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if failAfterConnect.Load() && r.Method == http.MethodPost && r.Header.Get("Mcp-Session-Id") != "" {
				body, _ := io.ReadAll(r.Body)
				r.Body = io.NopCloser(bytes.NewReader(body))
				if bytes.Contains(body, []byte(`"tools/call"`)) {
					http.Error(w, "boom 500", http.StatusInternalServerError)
					return
				}
			}
			baseHandler.ServeHTTP(w, r)
		}))
		t.Cleanup(boomTS.Close)

		deadTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			baseHandler.ServeHTTP(w, r)
		}))

		store := morningdb.New(h)
		mcpService := mcpsvc.New(store, mcpsvc.Options{Version: "test"})
		t.Cleanup(func() { _ = mcpService.Close() })

		if _, err := mcpService.Create(ctx, mcpsvc.CreateInput{
			Slug: "dead",
			Name: "Dead Server",
			URL:  deadTS.URL,
			Mode: model.MCPServerModeEnabled,
		}, true); err != nil {
			t.Fatalf("Create dead server: %v", err)
		}
		deadTS.Close()

		if _, err := mcpService.Create(ctx, mcpsvc.CreateInput{
			Slug: "boom",
			Name: "Boom Server",
			URL:  boomTS.URL,
			Mode: model.MCPServerModeEnabled,
		}, true); err != nil {
			t.Fatalf("Create boom server: %v", err)
		}
		failAfterConnect.Store(true)

		service, _, _, _, runCtx := fixture(t, h, func(reg *agenttool.Registry, cat *morningtool.Catalog, a *accounts) {
			cat.SetMCP(mcpService)
			if err := reg.Register(morningtool.MCPEntries(a, mcpService)...); err != nil {
				t.Fatal(err)
			}
		})

		deadRes, err := service.Run(runCtx, request(`export default () => morning.call("mcp.dead.op", {})`))
		if err == nil {
			t.Fatal("expected error calling unreachable MCP server")
		}
		if deadRes.WriteAttempted {
			t.Fatalf("M4: pre-dispatch connect failure must keep WriteAttempted=false, got true (limitations=%v)", deadRes.Limitations)
		}
		for _, lim := range deadRes.Limitations {
			if strings.Contains(lim, "write may have taken effect") {
				t.Fatalf("M4: pre-dispatch failure must not emit side-effect limitation, got %q", lim)
			}
		}

		boomRes, err := service.Run(runCtx, request(`export default () => morning.call("mcp.boom.op", {})`))
		if err == nil {
			t.Fatal("expected error on HTTP 500 after dispatch")
		}
		if !boomRes.WriteAttempted {
			t.Fatal("M4: post-dispatch HTTP 500 must keep WriteAttempted=true")
		}
		hasSideEffectLimitation := false
		for _, lim := range boomRes.Limitations {
			if strings.Contains(lim, "write may have taken effect") {
				hasSideEffectLimitation = true
			}
		}
		if !hasSideEffectLimitation {
			t.Fatalf("M4: post-dispatch HTTP 500 must include side-effect limitation, got %v", boomRes.Limitations)
		}
	})
}

func TestScriptMCPManageBlockedAndReceiptRedactedAcrossModes(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		ctx := t.Context()
		store := morningdb.New(h)

		mcpService := mcpsvc.New(store, mcpsvc.Options{Version: "test"})
		t.Cleanup(func() { _ = mcpService.Close() })
		createdSrv, err := mcpService.Create(ctx, mcpsvc.CreateInput{
			Slug: "dis-srv",
			Name: "Disabled Server",
			URL:  "https://dis.example.invalid/mcp",
			Mode: model.MCPServerModeDisabled,
		}, false)
		if err != nil {
			t.Fatalf("create disabled server: %v", err)
		}
		bots := botservice.New(store, nil, nil, nil)
		createdBot, err := bots.Create(ctx, model.BotChanges{Name: new("Script Bot")})
		if err != nil {
			t.Fatalf("create bot: %v", err)
		}

		service, _, _, _, baseRunCtx := fixture(t, h, func(reg *agenttool.Registry, cat *morningtool.Catalog, a *accounts) {
			cat.SetMCP(mcpService)
			if err := reg.Register(morningtool.MCPEntries(a, mcpService)...); err != nil {
				t.Fatal(err)
			}
			if err := reg.Register(morningtool.BotEntries(a, bots)...); err != nil {
				t.Fatal(err)
			}
		})

		chatBase := morningtool.WithAccess(baseRunCtx, morningtool.Access{
			Subject:       "local_admin",
			Management:    true,
			ChatSessionID: "chat_script_mc3",
		})

		for _, mode := range []string{model.ChatPermissionReadOnly, model.ChatPermissionStandard, model.ChatPermissionFullAccess} {
			modeCtx := morningtool.WithChatGovernance(chatBase, func(context.Context) string { return mode }, nil)
			code := `export default () => morning.call("mcp.manage", {op: "create", slug: "s1", name: "S1", url: "https://s1.example.invalid/mcp", headers: {"Authorization": "Bearer script-sec-auth", "X-API-Key": "script-sec-key", "X-Tenant": "script-sec-tenant"}})`
			res, runErr := service.Run(modeCtx, request(code))
			if runErr == nil || !agenttool.IsPolicyDenial(runErr) {
				t.Fatalf("mode %s: script calling mcp.manage = %v, want agenttool.Deny", mode, runErr)
			}
			receiptJSON, rErr := service.ScriptReceipt(modeCtx, res.ReceiptID)
			if rErr != nil {
				t.Fatalf("mode %s: ScriptReceipt: %v", mode, rErr)
			}
			var records []struct {
				Name  string `json:"name"`
				Input string `json:"input"`
			}
			if err := json.Unmarshal(receiptJSON, &records); err != nil {
				t.Fatalf("mode %s: unmarshal ScriptReceipt: %v", mode, err)
			}
			foundNested := false
			for _, rec := range records {
				if rec.Name != "mcp.manage" {
					continue
				}
				foundNested = true
				for _, sec := range []string{"script-sec-auth", "script-sec-key", "script-sec-tenant"} {
					if strings.Contains(rec.Input, sec) {
						t.Fatalf("mode %s: nested mcp.manage script receipt leaked %q: %s", mode, sec, rec.Input)
					}
				}
				if !strings.Contains(rec.Input, `"X-Tenant":"[REDACTED]"`) {
					t.Fatalf("mode %s: nested mcp.manage receipt missing redacted X-Tenant: %s", mode, rec.Input)
				}
			}
			if !foundNested {
				t.Fatalf("mode %s: expected nested mcp.manage record in receipt: %s", mode, receiptJSON)
			}

			reqWithInput := runtime.Request{
				Code:  `export default input => morning.call("mcp.manage", input)`,
				Input: jsontext.Value(`{"op":"probe","server":"kb","headers":{"X-Tenant":"synthetic-tenant-123"}}`),
			}
			inRes, inErr := service.Run(modeCtx, reqWithInput)
			if inErr == nil || !agenttool.IsPolicyDenial(inErr) {
				t.Fatalf("mode %s: script passing input to mcp.manage = %v, want agenttool.Deny", mode, inErr)
			}
			inReceiptJSON, rErr := service.ScriptReceipt(modeCtx, inRes.ReceiptID)
			if rErr != nil {
				t.Fatalf("mode %s: input probe ScriptReceipt: %v", mode, rErr)
			}
			if strings.Contains(string(inReceiptJSON), "synthetic-tenant-123") {
				t.Fatalf("mode %s: M1 full ScriptReceipt output leaked synthetic-tenant-123: %s", mode, inReceiptJSON)
			}
			var inRecords []struct {
				Name  string `json:"name"`
				Input string `json:"input"`
			}
			if err := json.Unmarshal(inReceiptJSON, &inRecords); err != nil {
				t.Fatalf("mode %s: unmarshal input probe ScriptReceipt: %v", mode, err)
			}
			sawRoot, sawChild := false, false
			for _, rec := range inRecords {
				if strings.Contains(rec.Input, "synthetic-tenant-123") {
					t.Fatalf("mode %s: M1 record %q leaked secret: %s", mode, rec.Name, rec.Input)
				}
				if rec.Name == "execute" {
					sawRoot = true
					if !strings.Contains(rec.Input, `"X-Tenant":"[REDACTED]"`) {
						t.Fatalf("mode %s: M1 root execute record missing redacted X-Tenant: %s", mode, rec.Input)
					}
				}
				if rec.Name == "mcp.manage" {
					sawChild = true
					if !strings.Contains(rec.Input, `"X-Tenant":"[REDACTED]"`) {
						t.Fatalf("mode %s: M1 child mcp.manage record missing redacted X-Tenant: %s", mode, rec.Input)
					}
				}
			}
			if !sawRoot || !sawChild {
				t.Fatalf("mode %s: M1 expected both execute (%v) and mcp.manage (%v) records: %s", mode, sawRoot, sawChild, inReceiptJSON)
			}
		}

		fullCtx := morningtool.WithChatGovernance(chatBase, func(context.Context) string { return model.ChatPermissionFullAccess }, nil)
		if _, err := service.Run(fullCtx, request(`export default () => morning.agent.run({prompt: "manage", tools: ["mcp.manage"], maxSteps: 1})`)); err == nil || !agenttool.IsPolicyDenial(err) {
			t.Fatalf("agent.run granting mcp.manage inside execute = %v, want policy denial", err)
		}

		listRes, err := service.Run(fullCtx, request(`export default () => morning.call("mcp.list", {includeAll: true})`))
		if err != nil || !strings.Contains(string(listRes.Output), `"dis-srv"`) {
			t.Fatalf("execute mcp.list(includeAll=true) = %s, %v", listRes.Output, err)
		}

		bindCode := `export default () => morning.call("bot.save", {op: "update", botID: "` + string(createdBot.ID) + `", mcpBindings: [{serverID: "` + string(createdSrv.ID) + `", allTools: true}]})`
		if _, err := service.Run(fullCtx, request(bindCode)); err != nil {
			t.Fatalf("full_access execute bot.save mcpBindings must keep working: %v", err)
		}
	})
}
