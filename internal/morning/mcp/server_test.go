package mcp

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rs/zerolog"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

type stubCatalog struct {
	defs     []agenttool.ToolDefinition
	aliases  map[string]string
	reverse  map[string]string
	searchFn func(context.Context, model.ToolQuery) (model.ToolSearch, error)
	callFn   func(context.Context, string, string, jsontext.Value) (string, error)
}

func (c *stubCatalog) Search(ctx context.Context, q model.ToolQuery) (model.ToolSearch, error) {
	if c.searchFn != nil {
		return c.searchFn(ctx, q)
	}
	return model.ToolSearch{Items: []model.CatalogTool{}}, nil
}

func (c *stubCatalog) Call(ctx context.Context, name, channel string, args jsontext.Value) (string, error) {
	if c.callFn != nil {
		return c.callFn(ctx, name, channel, args)
	}
	return `{"ok":true}`, nil
}

func (c *stubCatalog) BuiltinDefinitions() []agenttool.ToolDefinition {
	return c.defs
}

func (c *stubCatalog) NormalizeBuiltinName(name string) string {
	if internal, ok := c.reverse[name]; ok {
		return internal
	}
	return name
}

func (c *stubCatalog) BuiltinAlias(internal string) (string, bool) {
	alias, ok := c.aliases[internal]
	return alias, ok
}

func connectInMemory(t *testing.T, server *sdkmcp.Server) *sdkmcp.ClientSession {
	t.Helper()
	clientTransport, serverTransport := sdkmcp.NewInMemoryTransports()
	done := make(chan error, 1)
	go func() {
		done <- server.Run(t.Context(), serverTransport)
	}()
	client := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "test-client", Version: "1.0.0"}, nil)
	session, err := client.Connect(t.Context(), clientTransport, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() {
		_ = session.Close()
		<-done
	})
	return session
}

func extractText(res *sdkmcp.CallToolResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*sdkmcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}

func TestInstructionsBudgetAndURIRoundTrip(t *testing.T) {
	t.Parallel()
	if len(Instructions) == 0 || len(Instructions) > 2000 {
		t.Fatalf("Instructions length = %d, want 1..2000", len(Instructions))
	}
	for _, want := range []string{"/mcp", "/mcp?tools=on-demand", "search", "call", "execute", "morning://"} {
		if !strings.Contains(Instructions, want) {
			t.Fatalf("Instructions missing %q", want)
		}
	}
	if strings.Contains(Instructions, "Morning") {
		t.Fatal("Instructions must use lowercase brand name morning, found uppercase Morning")
	}
	if strings.Contains(SkillMarkdown(), "Morning") {
		t.Fatal("SKILL.md must use lowercase brand name morning, found uppercase Morning")
	}
	if strings.Contains(SkillMarkdown(), "Compact mode") {
		t.Fatal("SKILL.md must not reference obsolete Compact mode")
	}
	if !strings.Contains(SkillMarkdown(), "/SKILL.md") {
		t.Fatal("SKILL.md must mention GET <base-url>/SKILL.md")
	}
	chID := string(base.NewChannelID())
	rawURI := FormatMessageURI(chID, "room/main", "msg/1?v=2")
	parsed, err := ParseMessageURI(rawURI)
	if err != nil {
		t.Fatalf("ParseMessageURI(%q): %v", rawURI, err)
	}
	if parsed.ChannelID != chID || parsed.SessionID != "room/main" || parsed.MessageID != "msg/1?v=2" {
		t.Fatalf("parsed URI = %+v", parsed)
	}
	if _, err := ParseMessageURI("https://example.invalid/not-morning"); err == nil {
		t.Fatal("expected ParseMessageURI to reject non-morning URI")
	}
}

func TestServerModesCacheScopeBadSchemaAndPartialOutput(t *testing.T) {
	t.Parallel()
	var logBuf bytes.Buffer
	logger := zerolog.New(&logBuf)

	cat := &stubCatalog{
		defs: []agenttool.ToolDefinition{
			{ID: "message.search", Name: "Search messages", Description: "Search", ReadOnly: true, InputSchema: jsontext.Value(`{"type":"object","properties":{"q":{"type":"string"}}}`)},
			{ID: "doc.write", Name: "Write doc", Description: "Write", ReadOnly: false, InputSchema: jsontext.Value(`{"type":"object","properties":{"content":{"type":"string"}}}`)},
			{ID: "ask_user", Name: "Ask user", Description: "Ask", ReadOnly: true, InputSchema: jsontext.Value(`{"type":"object"}`)},
			{ID: "mcp.list", Name: "List MCP", Description: "List", ReadOnly: true, InputSchema: jsontext.Value(`{"type":"object"}`)},
			{ID: "mcp.resource_read", Name: "Read MCP resource", Description: "Read", ReadOnly: true, InputSchema: jsontext.Value(`{"type":"object"}`)},
			{ID: "broken.schema", Name: "Broken", Description: "Non-object schema", ReadOnly: true, InputSchema: jsontext.Value(`{"type":"string"}`)},
		},
		aliases: map[string]string{
			"message.search":    "message_search",
			"doc.write":         "doc_write",
			"ask_user":          "ask_user",
			"mcp.list":          "mcp_list",
			"mcp.resource_read": "mcp_resource_read",
			"broken.schema":     "broken_schema",
		},
		reverse: map[string]string{
			"message_search": "message.search",
			"doc_write":      "doc.write",
		},
		callFn: func(_ context.Context, name, _ string, _ jsontext.Value) (string, error) {
			if name == "doc.write" {
				return `{"committed":1,"failed":1}`, errors.ErrUpstream.New("downstream partial failure")
			}
			return `{"tool":"` + name + `"}`, nil
		},
	}

	fullServer := NewServer(Config{
		Mode:    ModeFull,
		Version: "test",
		Catalog: cat,
		Logger:  &logger,
		Messages: func(_ context.Context, channelID base.ChannelID, sessionID, messageID string) (any, error) {
			if messageID == "missing" {
				return nil, errors.ErrNotFound
			}
			return map[string]any{
				"channelID": string(channelID),
				"sessionID": sessionID,
				"id":        messageID,
				"uri":       FormatMessageURI(string(channelID), sessionID, messageID),
			}, nil
		},
	})
	if !strings.Contains(logBuf.String(), "broken.schema") {
		t.Fatalf("expected warn log for broken.schema, got %q", logBuf.String())
	}

	fullSession := connectInMemory(t, fullServer)
	if initRes := fullSession.InitializeResult(); initRes == nil || initRes.Instructions != Instructions {
		t.Fatalf("InitializeResult instructions mismatch: %+v", initRes)
	}
	listed, err := fullSession.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatalf("ListTools full: %v", err)
	}
	if listed.CacheScope != "private" {
		t.Fatalf("full tools/list CacheScope = %q, want private", listed.CacheScope)
	}
	byName := map[string]*sdkmcp.Tool{}
	for _, tool := range listed.Tools {
		byName[tool.Name] = tool
	}
	for _, want := range []string{"message_search", "doc_write", "search", "call", "execute"} {
		if _, ok := byName[want]; !ok {
			t.Fatalf("full tools/list missing %q (got %v)", want, listed.Tools)
		}
	}
	for _, forbidden := range []string{"ask_user", "mcp_list", "mcp_resource_read", "broken_schema"} {
		if _, ok := byName[forbidden]; ok {
			t.Fatalf("full tools/list must exclude %q", forbidden)
		}
	}
	if !byName["message_search"].Annotations.ReadOnlyHint {
		t.Fatal("message_search should have ReadOnlyHint=true")
	}
	if byName["doc_write"].Annotations.ReadOnlyHint {
		t.Fatal("doc_write should have ReadOnlyHint=false")
	}
	if byName["doc_write"].Annotations.DestructiveHint != nil || byName["doc_write"].Annotations.OpenWorldHint != nil {
		t.Fatalf("unexpected non-default annotations: %+v", byName["doc_write"].Annotations)
	}

	partialRes, err := fullSession.CallTool(t.Context(), &sdkmcp.CallToolParams{
		Name:      "doc_write",
		Arguments: map[string]any{"content": "hello"},
	})
	if err != nil {
		t.Fatalf("CallTool doc_write transport err: %v", err)
	}
	if !partialRes.IsError {
		t.Fatal("doc_write partial failure must set IsError=true")
	}
	partialText := extractText(partialRes)
	if !strings.Contains(partialText, "downstream partial failure") || !strings.Contains(partialText, `{"committed":1,"failed":1}`) {
		t.Fatalf("partial output lost on error: %q", partialText)
	}

	oversizedMsgRes, err := fullSession.CallTool(t.Context(), &sdkmcp.CallToolParams{
		Name:      "message_search",
		Arguments: map[string]any{"q": strings.Repeat("a", 1<<20+1024)},
	})
	if err != nil || !oversizedMsgRes.IsError || !strings.Contains(extractText(oversizedMsgRes), "transport budget") {
		t.Fatalf("expected transport budget rejection for >1MiB message_search: err=%v res=%+v", err, oversizedMsgRes)
	}

	chID := string(base.NewChannelID())
	msgURI := FormatMessageURI(chID, "s/1", "m/1")
	resRead, err := fullSession.ReadResource(t.Context(), &sdkmcp.ReadResourceParams{URI: msgURI})
	if err != nil {
		t.Fatalf("ReadResource(%q): %v", msgURI, err)
	}
	if len(resRead.Contents) != 1 || resRead.Contents[0].MIMEType != "application/json" {
		t.Fatalf("ReadResource contents = %+v", resRead.Contents)
	}
	var msgObj map[string]any
	if err := json.Unmarshal([]byte(resRead.Contents[0].Text), &msgObj); err != nil || msgObj["id"] != "m/1" || msgObj["sessionID"] != "s/1" {
		t.Fatalf("ReadResource payload = %s err=%v", resRead.Contents[0].Text, err)
	}
	if _, err := fullSession.ReadResource(t.Context(), &sdkmcp.ReadResourceParams{URI: FormatMessageURI(chID, "s/1", "missing")}); err == nil {
		t.Fatal("expected error for missing message resource")
	}
	if _, err := fullSession.ReadResource(t.Context(), &sdkmcp.ReadResourceParams{URI: "morning://bad"}); err == nil {
		t.Fatal("expected error for invalid message URI")
	}

	compactServer := NewServer(Config{Mode: ModeCompact, Version: "test", Catalog: cat})
	compactSession := connectInMemory(t, compactServer)
	compactListed, err := compactSession.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatalf("ListTools compact: %v", err)
	}
	if compactListed.CacheScope != "private" {
		t.Fatalf("compact tools/list CacheScope = %q, want private", compactListed.CacheScope)
	}
	names := make([]string, 0, len(compactListed.Tools))
	for _, tool := range compactListed.Tools {
		names = append(names, tool.Name)
		switch tool.Name {
		case "search":
			if !tool.Annotations.ReadOnlyHint {
				t.Fatal("compact search ReadOnlyHint must be true")
			}
		case "call", "execute":
			if tool.Annotations.ReadOnlyHint {
				t.Fatalf("compact %s ReadOnlyHint must be false", tool.Name)
			}
		}
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"call", "execute", "search"}) {
		t.Fatalf("compact tools/list = %v, want [call execute search]", names)
	}
}

func TestStreamableHTTPHandlerAllowsReverseProxyHostAndLargePayload(t *testing.T) {
	t.Parallel()
	var capturedLen int
	cat := &stubCatalog{
		defs: []agenttool.ToolDefinition{
			{ID: "doc.write", Name: "Write doc", Description: "Write", ReadOnly: false, InputSchema: jsontext.Value(`{"type":"object","properties":{"content":{"type":"string"}}}`)},
		},
		aliases: map[string]string{"doc.write": "doc_write"},
		reverse: map[string]string{"doc_write": "doc.write"},
		callFn: func(_ context.Context, _ string, _ string, args jsontext.Value) (string, error) {
			capturedLen = len(args)
			return `{"status":"committed"}`, nil
		},
	}
	server := NewServer(Config{Mode: ModeFull, Version: "test", Catalog: cat})
	handler := NewHTTPHandler(func(*http.Request) *sdkmcp.Server { return server })
	ts := httptest.NewServer(handler)
	t.Cleanup(ts.Close)

	largeContent := strings.Repeat("x", 5<<20)
	payload, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "doc_write",
			"arguments": map[string]any{"content": largeContent},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL, bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "morning.internal.example"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("large payload with reverse-proxy Host status = %d, want 200", resp.StatusCode)
	}
	if capturedLen < 5<<20 {
		t.Fatalf("captured doc_write args len = %d, want >= 5 MiB", capturedLen)
	}
}

func TestStreamableHTTPHandlerPropagatesCancellationOnLegacyProtocols(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		mode     Mode
		version  string
		body     string
		resource bool
	}{
		{
			name:    "full-2025-06-18-tool",
			mode:    ModeFull,
			version: "2025-06-18",
			body:    `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"execute","arguments":{"code":"export default () => 1"}}}`,
		},
		{
			name:    "compact-2025-03-26-tool",
			mode:    ModeCompact,
			version: "2025-03-26",
			body:    `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"execute","arguments":{"code":"export default () => 1"}}}`,
		},
		{
			name:     "full-2025-06-18-resource",
			mode:     ModeFull,
			version:  "2025-06-18",
			body:     `{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"uri":"morning://channels/ch_1/sessions/s_1/messages/m_1"}}`,
			resource: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			started := make(chan struct{})
			canceled := make(chan error, 1)
			cat := &stubCatalog{
				callFn: func(ctx context.Context, _ string, _ string, _ jsontext.Value) (string, error) {
					close(started)
					<-ctx.Done()
					canceled <- ctx.Err()
					return "", ctx.Err()
				},
			}
			var messages MessageReader
			if tc.resource {
				messages = func(ctx context.Context, _ base.ChannelID, _, _ string) (any, error) {
					close(started)
					<-ctx.Done()
					canceled <- ctx.Err()
					return nil, ctx.Err()
				}
			}
			server := NewServer(Config{Mode: tc.mode, Version: "test", Catalog: cat, Messages: messages})
			handler := NewHTTPHandler(func(*http.Request) *sdkmcp.Server { return server })

			reqCtx, cancelReq := context.WithCancel(t.Context())
			req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(tc.body)).WithContext(reqCtx)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			req.Header.Set("MCP-Protocol-Version", tc.version)
			rec := httptest.NewRecorder()

			done := make(chan struct{})
			go func() {
				defer close(done)
				handler.ServeHTTP(rec, req)
			}()

			<-started
			cancelReq()

			select {
			case err := <-canceled:
				if err == nil {
					t.Fatal("expected non-nil cancellation error")
				}
			case <-time.After(3 * time.Second):
				t.Fatalf("%s: tool ctx.Done() did not close after HTTP request cancellation", tc.name)
			}
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				t.Fatalf("%s: HTTP handler did not return after cancellation", tc.name)
			}
		})
	}
}
