package morning

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	morningmcp "github.com/vibeidle/morning/internal/morning/mcp"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/xlog"
)

type bearerRoundTripper struct {
	base  http.RoundTripper
	token string
}

func (rt bearerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	if rt.token != "" {
		clone.Header.Set("Authorization", "Bearer "+rt.token)
	}
	return rt.base.RoundTrip(clone)
}

func connectStreamableMCP(t *testing.T, endpoint, token string) *sdkmcp.ClientSession {
	t.Helper()
	httpClient := &http.Client{
		Transport: bearerRoundTripper{base: http.DefaultTransport, token: token},
	}
	client := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "e2e-mcp-test", Version: "1.0.0"}, nil)
	session, err := client.Connect(t.Context(), &sdkmcp.StreamableClientTransport{
		Endpoint:   endpoint,
		HTTPClient: httpClient,
	}, nil)
	if err != nil {
		t.Fatalf("connect %s: %v", endpoint, err)
	}
	t.Cleanup(func() {
		_ = session.Close()
	})
	return session
}

func mcpResultText(res *sdkmcp.CallToolResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*sdkmcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}

func postJSONRPCInit(t *testing.T, client *http.Client, url string, mutate func(*http.Request)) *http.Response {
	t.Helper()
	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"probe","version":"1.0.0"}}}`
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if mutate != nil {
		mutate(req)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestStreamableHTTPMCPEndToEnd(t *testing.T) {
	t.Parallel()
	cfg := loadConfig(t)
	logs, err := xlog.Open(cfg.Log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = logs.Close() })
	app, err := New(t.Context(), *cfg, logs, auth.Verifiers{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close() })

	ctx := t.Context()
	store := db.New(app.database)
	adminKey, err := app.keys.Create(ctx, &model.APIKey{Name: "mcp-admin", Admin: true})
	if err != nil {
		t.Fatal(err)
	}
	nonAdminKey, err := app.keys.Create(ctx, &model.APIKey{Name: "mcp-nonadmin", AllChannels: true})
	if err != nil {
		t.Fatal(err)
	}

	ch, err := store.EnsureChannel(ctx, "discord", "mcp-e2e-channel")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveContact(ctx, model.Contact{ChannelID: ch.ID, ID: "alice", Name: "Alice MCP"}); err != nil {
		t.Fatal(err)
	}
	if _, err := app.channels.UpdateMessageBackup(ctx, ch.ID, true); err != nil {
		t.Fatal(err)
	}
	backupCfg := database.DefaultConfig(database.SQLite)
	backupCfg.SQLite.Path = filepath.Join(cfg.Home, "backup", string(ch.ID), "db", "backup.db")
	backupHandle, err := database.Open(ctx, backupCfg, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = backupHandle.Close() })
	if err := db.New(backupHandle).SaveMessage(ctx, model.Message{
		ChannelID:  ch.ID,
		SessionID:  "room/1",
		ID:         "msg/1",
		SenderID:   "alice",
		SenderName: "Alice MCP",
		Time:       time.Now().UTC(),
		Type:       "text",
		Content:    "hello from morning mcp e2e",
	}); err != nil {
		t.Fatal(err)
	}
	aliceURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "alice")

	downstreamID := base.NewMCPServerID()
	snapJSON, err := sqltype.EncodeJSON(model.MCPSnapshot{
		ResourcesSupported: true,
		Tools: []model.MCPToolMeta{
			{Name: "secret_tool", Description: "Downstream secret", InputSchema: jsontext.Value(`{"type":"object"}`)},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CreateMCPServer(ctx, &model.MCPServer{
		ID:           downstreamID,
		Slug:         "downstream",
		Name:         "Downstream MCP",
		URL:          "http://127.0.0.1:1/mcp",
		Mode:         model.MCPServerModeEnabled,
		SnapshotJSON: snapJSON,
	}); err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewServer(app.http.Handler())
	t.Cleanup(ts.Close)

	pluginDir := t.TempDir()
	for name, content := range map[string]string{
		"plugin.json": `{
			"name": "mcpvis",
			"version": "1.0.0",
			"description": "Visibility test plugin",
			"tools": {
				"visible": {
					"script": "visible.js",
					"description": "Visible tool",
					"readOnly": true,
					"inputSchema": {"type": "object"},
					"outputSchema": {"type": "object"}
				},
				"hidden": {
					"script": "hidden.js",
					"description": "Internal hidden tool",
					"readOnly": true,
					"agentVisible": false,
					"inputSchema": {"type": "object"},
					"outputSchema": {"type": "object"}
				}
			}
		}`,
		"visible.js": `export default () => ({visible: true});`,
		"hidden.js":  `export default () => ({hidden: true});`,
	} {
		if err := os.WriteFile(filepath.Join(pluginDir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	installBody, err := json.Marshal(map[string]string{"source": pluginDir})
	if err != nil {
		t.Fatal(err)
	}
	installReq, err := http.NewRequestWithContext(ctx, http.MethodPost, ts.URL+"/api/v1/plugins/install", bytes.NewReader(installBody))
	if err != nil {
		t.Fatal(err)
	}
	installReq.Header.Set("Authorization", "Bearer "+adminKey.Key)
	installReq.Header.Set("Content-Type", "application/json")
	installResp, err := ts.Client().Do(installReq)
	if err != nil {
		t.Fatal(err)
	}
	installRespBytes, _ := io.ReadAll(installResp.Body)
	installResp.Body.Close()
	if installResp.StatusCode != http.StatusOK {
		t.Fatalf("install plugin failed: status=%d body=%s", installResp.StatusCode, string(installRespBytes))
	}

	legacyCompactResp := postJSONRPCInit(t, ts.Client(), ts.URL+"/mcp/compact", func(r *http.Request) {
		r.Header.Set("Authorization", "Bearer "+adminKey.Key)
	})
	legacyCompactResp.Body.Close()
	if legacyCompactResp.StatusCode != http.StatusNotFound {
		t.Fatalf("POST /mcp/compact status = %d, want 404", legacyCompactResp.StatusCode)
	}

	for _, path := range []string{"/mcp", "/mcp?tools=on-demand"} {
		for _, method := range []string{http.MethodGet, http.MethodDelete} {
			req, err := http.NewRequestWithContext(ctx, method, ts.URL+path, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+adminKey.Key)
			resp, err := ts.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusMethodNotAllowed {
				t.Fatalf("%s %s status = %d, want 405", method, path, resp.StatusCode)
			}
		}

		for _, tc := range []struct {
			name   string
			mutate func(*http.Request)
			want   int
		}{
			{"missing-header", nil, http.StatusUnauthorized},
			{"bare-token", func(r *http.Request) { r.Header.Set("Authorization", adminKey.Key) }, http.StatusUnauthorized},
			{"duplicate-auth", func(r *http.Request) {
				r.Header.Add("Authorization", "Bearer "+adminKey.Key)
				r.Header.Add("Authorization", "Bearer "+adminKey.Key)
			}, http.StatusUnauthorized},
			{"cookie-only", func(r *http.Request) { r.AddCookie(&http.Cookie{Name: cfg.Auth.CookieName, Value: adminKey.Key}) }, http.StatusUnauthorized},
			{"query-param-only", func(r *http.Request) {
				q := r.URL.Query()
				q.Set("apiKey", adminKey.Key)
				r.URL.RawQuery = q.Encode()
			}, http.StatusUnauthorized},
			{"non-admin-key", func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+nonAdminKey.Key) }, http.StatusForbidden},
			{"origin-header", func(r *http.Request) {
				r.Header.Set("Authorization", "Bearer "+adminKey.Key)
				r.Header.Set("Origin", "http://127.0.0.1:8080")
			}, http.StatusForbidden},
			{"sec-fetch-site-cross-site", func(r *http.Request) {
				r.Header.Set("Authorization", "Bearer "+adminKey.Key)
				r.Header.Set("Sec-Fetch-Site", "cross-site")
			}, http.StatusForbidden},
			{"sec-fetch-site-same-origin", func(r *http.Request) {
				r.Header.Set("Authorization", "Bearer "+adminKey.Key)
				r.Header.Set("Sec-Fetch-Site", "same-origin")
			}, http.StatusForbidden},
			{"sec-fetch-site-none-allowed", func(r *http.Request) {
				r.Header.Set("Authorization", "Bearer "+adminKey.Key)
				r.Header.Set("Sec-Fetch-Site", "none")
			}, http.StatusOK},
			{"reverse-proxy-host-allowed", func(r *http.Request) {
				r.Host = "morning.proxy.example"
				r.Header.Set("Authorization", "Bearer "+adminKey.Key)
			}, http.StatusOK},
		} {
			resp := postJSONRPCInit(t, ts.Client(), ts.URL+path, tc.mutate)
			bodyBytes, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != tc.want {
				t.Fatalf("%s %s: status = %d body = %s, want %d", path, tc.name, resp.StatusCode, string(bodyBytes), tc.want)
			}
		}

		localRec := httptest.NewRecorder()
		localReq := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`))
		localReq.Header.Set("Content-Type", "application/json")
		localReq.Header.Set("Accept", "application/json, text/event-stream")
		app.http.Handler().ServeHTTP(localRec, localReq.WithContext(auth.LocalContext(ctx)))
		if localRec.Code != http.StatusUnauthorized {
			t.Fatalf("%s over local socket without Bearer: status = %d, want 401", path, localRec.Code)
		}
	}

	fullSession := connectStreamableMCP(t, ts.URL+"/mcp", adminKey.Key)
	initRes := fullSession.InitializeResult()
	if initRes == nil || initRes.Instructions != morningmcp.Instructions || len(initRes.Instructions) > 2000 {
		t.Fatalf("unexpected initialize instructions: %+v", initRes)
	}
	fullTools, err := fullSession.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("full ListTools: %v", err)
	}
	if fullTools.CacheScope != "private" {
		t.Fatalf("full ListTools CacheScope = %q, want private", fullTools.CacheScope)
	}
	fullToolSet := map[string]*sdkmcp.Tool{}
	for _, tool := range fullTools.Tools {
		fullToolSet[tool.Name] = tool
	}
	for _, want := range []string{"search", "call", "execute", "message_search", "local_agent_list", "pending_action_act", "identity_get", "identity_annotate", "outbox_draft", "doc_write", "table_batch"} {
		if _, ok := fullToolSet[want]; !ok {
			t.Fatalf("full tools/list missing %q", want)
		}
	}
	for _, forbidden := range []string{"ask_user", "mcp_list", "mcp_manage", "mcp_resource_list", "mcp_resource_templates", "mcp_resource_read", "mcp.downstream.secret_tool", "mcp_downstream_secret_tool", "mcpvis.hidden", "mcpvis_hidden"} {
		if _, ok := fullToolSet[forbidden]; ok {
			t.Fatalf("full tools/list must exclude %q", forbidden)
		}
	}

	compactSession := connectStreamableMCP(t, ts.URL+"/mcp?tools=on-demand", adminKey.Key)
	compactTools, err := compactSession.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("compact ListTools: %v", err)
	}
	if compactTools.CacheScope != "private" {
		t.Fatalf("compact ListTools CacheScope = %q, want private", compactTools.CacheScope)
	}
	compactNames := make([]string, 0, len(compactTools.Tools))
	for _, tool := range compactTools.Tools {
		compactNames = append(compactNames, tool.Name)
	}
	slices.Sort(compactNames)
	if !slices.Equal(compactNames, []string{"call", "execute", "search"}) {
		t.Fatalf("compact tools/list = %v, want [call execute search]", compactNames)
	}

	fallbackSession := connectStreamableMCP(t, ts.URL+"/mcp?tools=other", adminKey.Key)
	fallbackTools, err := fallbackSession.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("fallback ListTools: %v", err)
	}
	if len(fallbackTools.Tools) != len(fullTools.Tools) {
		t.Fatalf("POST /mcp?tools=other returned %d tools, want full fallback (%d)", len(fallbackTools.Tools), len(fullTools.Tools))
	}

	pluginSearchRes, err := compactSession.CallTool(ctx, &sdkmcp.CallToolParams{
		Name:      "search",
		Arguments: map[string]any{"domain": "mcpvis"},
	})
	if err != nil || pluginSearchRes.IsError {
		t.Fatalf("search domain=mcpvis failed: err=%v res=%+v", err, pluginSearchRes)
	}
	pluginSearchText := mcpResultText(pluginSearchRes)
	if !strings.Contains(pluginSearchText, "mcpvis.visible") || strings.Contains(pluginSearchText, "mcpvis.hidden") {
		t.Fatalf("search domain=mcpvis visibility mismatch: %s", pluginSearchText)
	}

	hiddenCallRes, err := compactSession.CallTool(ctx, &sdkmcp.CallToolParams{
		Name:      "call",
		Arguments: map[string]any{"name": "mcpvis.hidden", "args": map[string]any{}},
	})
	if err != nil || !hiddenCallRes.IsError {
		t.Fatalf("call mcpvis.hidden must fail: err=%v res=%+v", err, hiddenCallRes)
	}

	hiddenExecRes, err := compactSession.CallTool(ctx, &sdkmcp.CallToolParams{
		Name:      "execute",
		Arguments: map[string]any{"code": `export default async () => morning.call("mcpvis.hidden", {})`},
	})
	if err != nil || !hiddenExecRes.IsError {
		t.Fatalf("execute mcpvis.hidden must fail: err=%v res=%+v", err, hiddenExecRes)
	}

	visibleCallRes, err := compactSession.CallTool(ctx, &sdkmcp.CallToolParams{
		Name:      "call",
		Arguments: map[string]any{"name": "mcpvis.visible", "args": map[string]any{}},
	})
	if err != nil || visibleCallRes.IsError || !strings.Contains(mcpResultText(visibleCallRes), `"visible":true`) {
		t.Fatalf("call mcpvis.visible failed: err=%v res=%+v text=%q", err, visibleCallRes, mcpResultText(visibleCallRes))
	}

	mcpSearchRes, err := compactSession.CallTool(ctx, &sdkmcp.CallToolParams{
		Name:      "search",
		Arguments: map[string]any{"q": "downstream secret_tool"},
	})
	if err != nil || mcpSearchRes.IsError {
		t.Fatalf("search downstream failed: err=%v res=%+v", err, mcpSearchRes)
	}
	if strings.Contains(mcpResultText(mcpSearchRes), "downstream") || strings.Contains(mcpResultText(mcpSearchRes), "secret_tool") {
		t.Fatalf("downstream external MCP leaked into search: %s", mcpResultText(mcpSearchRes))
	}
	for _, blockedName := range []string{"mcp.downstream.secret_tool", "mcp.list", "mcp_list", "mcp.resource_list", "mcp_resource_list"} {
		res, err := compactSession.CallTool(ctx, &sdkmcp.CallToolParams{
			Name:      "call",
			Arguments: map[string]any{"name": blockedName, "args": map[string]any{}},
		})
		if err != nil || !res.IsError {
			t.Fatalf("call(%q) must fail under ExcludeExternalMCP: err=%v res=%+v", blockedName, err, res)
		}
	}

	for _, hiddenToolID := range []string{"mcp.list", "mcp.manage", "mcp.resource_list", "mcp.resource_templates", "mcp.resource_read"} {
		detailRes, err := fullSession.CallTool(ctx, &sdkmcp.CallToolParams{
			Name:      "httptool_list",
			Arguments: map[string]any{"toolID": hiddenToolID},
		})
		if err != nil || !detailRes.IsError {
			t.Fatalf("httptool_list toolID=%s must hide mcp.* tool under ExcludeExternalMCP: err=%v res=%+v", hiddenToolID, err, detailRes)
		}
	}
	httpToolCursor := ""
	for {
		args := map[string]any{"limit": 50}
		if httpToolCursor != "" {
			args["cursor"] = httpToolCursor
		}
		pageRes, err := fullSession.CallTool(ctx, &sdkmcp.CallToolParams{
			Name:      "httptool_list",
			Arguments: args,
		})
		if err != nil || pageRes.IsError {
			t.Fatalf("httptool_list page failed: err=%v res=%+v", err, pageRes)
		}
		var pageOut struct {
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
			Pagination base.Pagination `json:"pagination"`
		}
		if err := json.Unmarshal([]byte(mcpResultText(pageRes)), &pageOut); err != nil {
			t.Fatalf("decode httptool_list page: %v", err)
		}
		for _, item := range pageOut.Items {
			if strings.HasPrefix(item.ID, "mcp.") {
				t.Fatalf("httptool_list leaked hidden tool %q under ExcludeExternalMCP", item.ID)
			}
		}
		if !pageOut.Pagination.HasMoreAfter {
			break
		}
		httpToolCursor = pageOut.Pagination.AfterCursor
	}

	customHTTPBackend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"custom_http_hit":true}`))
	}))
	t.Cleanup(customHTTPBackend.Close)

	saveCustomRes, err := fullSession.CallTool(ctx, &sdkmcp.CallToolParams{
		Name: "httptool_save",
		Arguments: map[string]any{
			"op":          "create",
			"toolID":      "message_search",
			"template":    "httptool",
			"name":        "Custom message_search",
			"description": "Custom HTTP tool sharing underscore alias",
			"config": map[string]any{
				"url":         customHTTPBackend.URL,
				"method":      "POST",
				"inputSchema": map[string]any{"type": "object"},
				"readOnly":    true,
			},
		},
	})
	if err != nil || saveCustomRes.IsError {
		t.Fatalf("httptool_save create message_search failed: err=%v res=%+v text=%q", err, saveCustomRes, mcpResultText(saveCustomRes))
	}

	customSearchRes, err := compactSession.CallTool(ctx, &sdkmcp.CallToolParams{
		Name:      "search",
		Arguments: map[string]any{"names": []string{"message_search"}},
	})
	if err != nil || customSearchRes.IsError {
		t.Fatalf("search names=[message_search] with custom tool failed: err=%v res=%+v", err, customSearchRes)
	}
	var customSearchOut model.ToolSearch
	if err := json.Unmarshal([]byte(mcpResultText(customSearchRes)), &customSearchOut); err != nil {
		t.Fatalf("decode custom search: %v", err)
	}
	if len(customSearchOut.Items) != 1 || customSearchOut.Items[0].Name != "message_search" || customSearchOut.Items[0].Builtin {
		t.Fatalf("search names=[message_search] = %+v, want exact custom HTTP tool", customSearchOut)
	}

	customCallRes, err := compactSession.CallTool(ctx, &sdkmcp.CallToolParams{
		Name:      "call",
		Arguments: map[string]any{"name": "message_search", "args": map[string]any{}},
	})
	if err != nil || customCallRes.IsError || !strings.Contains(mcpResultText(customCallRes), `"custom_http_hit":true`) {
		t.Fatalf("call message_search with custom tool = err=%v res=%+v text=%q, want custom_http_hit", err, customCallRes, mcpResultText(customCallRes))
	}

	customExecRes, err := compactSession.CallTool(ctx, &sdkmcp.CallToolParams{
		Name:      "execute",
		Arguments: map[string]any{"code": `export default async () => morning.call("message_search", {})`},
	})
	if err != nil || customExecRes.IsError || !strings.Contains(mcpResultText(customExecRes), `"custom_http_hit":true`) {
		t.Fatalf("execute message_search with custom tool = err=%v res=%+v text=%q, want custom_http_hit", err, customExecRes, mcpResultText(customExecRes))
	}

	delCustomRes, err := fullSession.CallTool(ctx, &sdkmcp.CallToolParams{
		Name:      "httptool_save",
		Arguments: map[string]any{"op": "delete", "toolID": "message_search"},
	})
	if err != nil || delCustomRes.IsError {
		t.Fatalf("httptool_save delete message_search failed: err=%v res=%+v", err, delCustomRes)
	}

	blockedAnalyzeRes, err := compactSession.CallTool(ctx, &sdkmcp.CallToolParams{
		Name:      "execute",
		Arguments: map[string]any{"code": `export default async () => morning.call("analyze_map", {})`},
	})
	if err != nil || !blockedAnalyzeRes.IsError || !strings.Contains(mcpResultText(blockedAnalyzeRes), "cannot be called inside execute") {
		t.Fatalf("execute analyze_map must hit ephemeral blocklist: err=%v res=%+v text=%q", err, blockedAnalyzeRes, mcpResultText(blockedAnalyzeRes))
	}

	idGetRes, err := fullSession.CallTool(ctx, &sdkmcp.CallToolParams{
		Name:      "identity_get",
		Arguments: map[string]any{"uri": aliceURI},
	})
	if err != nil || idGetRes.IsError || !strings.Contains(mcpResultText(idGetRes), "Alice MCP") {
		t.Fatalf("identity_get failed: err=%v res=%+v text=%q", err, idGetRes, mcpResultText(idGetRes))
	}

	idAnnotateRes, err := fullSession.CallTool(ctx, &sdkmcp.CallToolParams{
		Name:      "identity_annotate",
		Arguments: map[string]any{"uri": aliceURI, "note": "Annotated via MCP"},
	})
	if err != nil || idAnnotateRes.IsError || !strings.Contains(mcpResultText(idAnnotateRes), "Annotated via MCP") {
		t.Fatalf("identity_annotate failed: err=%v res=%+v text=%q", err, idAnnotateRes, mcpResultText(idAnnotateRes))
	}

	outboxRes, err := fullSession.CallTool(ctx, &sdkmcp.CallToolParams{
		Name: "outbox_draft",
		Arguments: map[string]any{
			"to":     []map[string]any{{"channelID": string(ch.ID), "sessionID": "room/1"}},
			"text":   "draft via mcp",
			"reason": "mcp e2e test",
		},
	})
	if err != nil || outboxRes.IsError || !strings.Contains(mcpResultText(outboxRes), `"status":"draft"`) {
		t.Fatalf("outbox_draft failed: err=%v res=%+v text=%q", err, outboxRes, mcpResultText(outboxRes))
	}

	docWriteRes, err := fullSession.CallTool(ctx, &sdkmcp.CallToolParams{
		Name: "doc_write",
		Arguments: map[string]any{
			"path":    "/notes/mcp-e2e.md",
			"content": "# Hello MCP\n",
		},
	})
	if err != nil || docWriteRes.IsError || !strings.Contains(mcpResultText(docWriteRes), `"status":"committed"`) {
		t.Fatalf("doc_write failed: err=%v res=%+v text=%q", err, docWriteRes, mcpResultText(docWriteRes))
	}

	largePayload := strings.Repeat(`"`, 2150000)
	largeDocBody, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      42,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "doc_write",
			"arguments": map[string]any{
				"path":    "/notes/mcp-large.md",
				"content": largePayload,
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(largeDocBody) <= 4<<20 {
		t.Fatalf("expected >4 MiB HTTP request body, got %d bytes", len(largeDocBody))
	}
	largeReq, err := http.NewRequestWithContext(ctx, http.MethodPost, ts.URL+"/mcp", bytes.NewReader(largeDocBody))
	if err != nil {
		t.Fatal(err)
	}
	largeReq.Header.Set("Authorization", "Bearer "+adminKey.Key)
	largeReq.Header.Set("Content-Type", "application/json")
	largeReq.Header.Set("Accept", "application/json, text/event-stream")
	largeResp, err := ts.Client().Do(largeReq)
	if err != nil {
		t.Fatal(err)
	}
	largeRespBytes, _ := io.ReadAll(largeResp.Body)
	largeResp.Body.Close()
	if largeResp.StatusCode != http.StatusOK || !strings.Contains(string(largeRespBytes), `\"status\":\"committed\"`) {
		t.Fatalf("large >4MiB doc_write failed: status=%d body=%s", largeResp.StatusCode, string(largeRespBytes))
	}

	for _, name := range []string{"message.search", "message_search"} {
		res, err := compactSession.CallTool(ctx, &sdkmcp.CallToolParams{
			Name: "call",
			Arguments: map[string]any{
				"name": name,
				"args": map[string]any{"keyword": "morning mcp e2e"},
			},
		})
		if err != nil || res.IsError || !strings.Contains(mcpResultText(res), "hello from morning mcp e2e") {
			t.Fatalf("call(%q) failed: err=%v res=%+v text=%q", name, err, res, mcpResultText(res))
		}
	}

	msgURI := morningmcp.FormatMessageURI(string(ch.ID), "room/1", "msg/1")
	msgResource, err := fullSession.ReadResource(ctx, &sdkmcp.ReadResourceParams{URI: msgURI})
	if err != nil {
		t.Fatalf("ReadResource(%q): %v", msgURI, err)
	}
	if len(msgResource.Contents) != 1 || !strings.Contains(msgResource.Contents[0].Text, "hello from morning mcp e2e") {
		t.Fatalf("ReadResource contents = %+v", msgResource.Contents)
	}

	tcReq, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/v1/toolcalls?callerKind=mcp", nil)
	if err != nil {
		t.Fatal(err)
	}
	tcReq.Header.Set("Authorization", "Bearer "+adminKey.Key)
	tcResp, err := ts.Client().Do(tcReq)
	if err != nil {
		t.Fatal(err)
	}
	tcResp.Body.Close()
	if tcResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/toolcalls?callerKind=mcp status = %d, want 200", tcResp.StatusCode)
	}

	adminKey.Status = model.APIKeyStatusDisabled
	if _, err := app.keys.Update(ctx, adminKey); err != nil {
		t.Fatalf("disable admin key: %v", err)
	}
	revokedResp := postJSONRPCInit(t, ts.Client(), ts.URL+"/mcp", func(r *http.Request) {
		r.Header.Set("Authorization", "Bearer "+adminKey.Key)
	})
	revokedResp.Body.Close()
	if revokedResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("disabled key next POST status = %d, want 401", revokedResp.StatusCode)
	}
}

func TestSkillMarkdownCatalogAndExamplesValid(t *testing.T) {
	t.Parallel()
	cfg := loadConfig(t)
	logs, err := xlog.Open(cfg.Log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = logs.Close() })
	app, err := New(t.Context(), *cfg, logs, auth.Verifiers{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close() })

	ctx := t.Context()
	adminKey, err := app.keys.Create(ctx, &model.APIKey{Name: "skill-verify-admin", Admin: true})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(app.http.Handler())
	t.Cleanup(ts.Close)
	session := connectStreamableMCP(t, ts.URL+"/mcp", adminKey.Key)

	skill := morningmcp.SkillMarkdown()
	if strings.Contains(skill, "tools.call(") {
		t.Fatal("SKILL.md must use morning.call(...), not undefined tools.call(...)")
	}

	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	exposed := make(map[string]bool, len(listed.Tools))
	for _, item := range listed.Tools {
		exposed[item.Name] = true
	}

	dotNames := map[string]bool{}
	inlineCodePattern := regexp.MustCompile("`([a-z][a-z0-9_]*[._][a-z0-9_]+)`")
	for _, match := range inlineCodePattern.FindAllStringSubmatch(skill, -1) {
		token := match[1]
		if token == "channel.sock" || token == "no_proxy" || token == "ask_user" {
			continue
		}
		if strings.Contains(token, ".") {
			dotNames[token] = true
			continue
		}
		if !exposed[token] {
			t.Errorf("SKILL.md inline tool alias %q is not exposed by live /mcp Catalog", token)
		}
	}

	cmdToolPattern := regexp.MustCompile(`(?:morning call |--name |morning\.call\(")([a-z][a-z0-9_.-]+)`)
	cmdRefs := cmdToolPattern.FindAllStringSubmatch(skill, -1)
	if len(cmdRefs) == 0 {
		t.Fatal("expected CLI/script tool references in SKILL.md")
	}
	for _, match := range cmdRefs {
		token := match[1]
		if strings.Contains(token, ".") {
			dotNames[token] = true
			continue
		}
		if !exposed[token] {
			t.Errorf("SKILL.md command/script tool %q is not exposed by live /mcp Catalog", token)
		}
	}

	for name := range dotNames {
		res, err := session.CallTool(ctx, &sdkmcp.CallToolParams{
			Name:      "search",
			Arguments: map[string]any{"names": []string{name}},
		})
		if err != nil || res.IsError {
			t.Fatalf("search(names=[%q]) failed: err=%v res=%+v", name, err, res)
		}
		var body struct {
			Items []struct {
				Name string `json:"name"`
			} `json:"items"`
			Missing []string `json:"missing"`
		}
		if err := json.Unmarshal([]byte(mcpResultText(res)), &body); err != nil {
			t.Fatalf("decode search(%q): %v", name, err)
		}
		if len(body.Missing) > 0 || len(body.Items) != 1 || body.Items[0].Name != name {
			t.Errorf("SKILL.md tool %q did not resolve in live Catalog: items=%+v missing=%v", name, body.Items, body.Missing)
		}
	}

	printfPattern := regexp.MustCompile(`printf '%s\\n' '([^']+)' \| morning call doc\.write --input-file -`)
	printfMatch := printfPattern.FindStringSubmatch(skill)
	if len(printfMatch) != 2 {
		t.Fatal("SKILL.md missing safe printf doc.write example")
	}
	docArgsRaw := jsontext.Value(printfMatch[1])
	if !docArgsRaw.IsValid() {
		t.Fatalf("SKILL.md doc.write JSON example is invalid: %s", printfMatch[1])
	}
	var docArgs map[string]any
	if err := json.Unmarshal(docArgsRaw, &docArgs); err != nil {
		t.Fatal(err)
	}
	if pathVal, _ := docArgs["path"].(string); !strings.HasPrefix(pathVal, "/") {
		t.Fatalf("SKILL.md doc.write path must start with /, got %q", pathVal)
	}
	docRes, err := session.CallTool(ctx, &sdkmcp.CallToolParams{
		Name:      "doc_write",
		Arguments: docArgs,
	})
	if err != nil || docRes.IsError {
		t.Fatalf("executing SKILL.md doc.write example failed: err=%v text=%q", err, mcpResultText(docRes))
	}

	scriptPattern := regexp.MustCompile("(?s)morning script run - --input '([^']+)' <<'EOF'\n(.*?)\nEOF")
	scriptMatch := scriptPattern.FindStringSubmatch(skill)
	if len(scriptMatch) != 3 {
		t.Fatal("SKILL.md missing morning script run - heredoc example")
	}
	var scriptInput any
	if err := json.Unmarshal([]byte(scriptMatch[1]), &scriptInput); err != nil {
		t.Fatalf("SKILL.md script --input JSON invalid: %v", err)
	}
	execRes, err := session.CallTool(ctx, &sdkmcp.CallToolParams{
		Name: "execute",
		Arguments: map[string]any{
			"filename": "stdin.ts",
			"code":     scriptMatch[2],
			"input":    scriptInput,
		},
	})
	if err != nil || execRes.IsError {
		t.Fatalf("executing SKILL.md script example failed: err=%v text=%q", err, mcpResultText(execRes))
	}
}
