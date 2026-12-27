package mcpclient

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/vibeidle/morning/pkg/errors"
)

func newTestMCPServer(t *testing.T, configure func(*mcp.Server)) (*httptest.Server, *mcp.Server) {
	t.Helper()
	srv := mcp.NewServer(&mcp.Implementation{Name: "test-mcp", Version: "1.2.3"}, &mcp.ServerOptions{
		Instructions: "Use kb_search for read queries.",
	})
	if configure != nil {
		configure(srv)
	}
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		return srv
	}, nil)
	ts := httptest.NewServer(handler)
	t.Cleanup(ts.Close)
	return ts, srv
}

func TestProbeFullDiscoveryAndResourceWarnings(t *testing.T) {
	t.Parallel()

	ts, _ := newTestMCPServer(t, func(s *mcp.Server) {
		s.AddTool(&mcp.Tool{
			Name:        "kb_search",
			Description: "Search knowledge base",
			Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"q": map[string]any{"type": "string"},
				},
			},
		}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
		})
		s.AddTool(&mcp.Tool{
			Name:        "bad_schema_tool",
			Description: "Has oversized schema",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"pad": map[string]any{"type": "string", "description": strings.Repeat("a", MaxToolSchemaBytes+64)},
				},
			},
		}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
		})
		s.AddResource(&mcp.Resource{URI: "kb://doc/welcome", Name: "Welcome", MIMEType: "text/plain"}, func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, MIMEType: "text/plain", Text: "hello"}}}, nil
		})
		s.AddResource(&mcp.Resource{URI: "ui://sidebar/app", Name: "UI Sidebar"}, func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, Text: "ui"}}}, nil
		})
		s.AddResourceTemplate(&mcp.ResourceTemplate{URITemplate: "kb://doc/{id}", Name: "Doc Template", MIMEType: "text/markdown"}, func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, MIMEType: "text/markdown", Text: "# Doc"}}}, nil
		})
		s.AddResourceTemplate(&mcp.ResourceTemplate{URITemplate: "ui://panel/{id}", Name: "UI Template"}, func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, Text: "ui"}}}, nil
		})
	})

	mgr := NewManager(ManagerOptions{Version: "test"})
	defer func() { _ = mgr.Close() }()

	res := mgr.Probe(context.Background(), ServerSpec{
		ServerID: "mcp_probe_1",
		URL:      ts.URL,
	})
	if !res.OK || res.Error != "" {
		t.Fatalf("Probe failed: %+v", res)
	}
	if res.Snapshot.ProtocolVersion != ProtocolVersion || res.Snapshot.ServerName != "test-mcp" {
		t.Fatalf("unexpected snapshot header: %+v", res.Snapshot)
	}
	if !res.Snapshot.ResourcesSupported {
		t.Fatal("expected ResourcesSupported=true")
	}
	if len(res.Snapshot.Tools) != 2 {
		t.Fatalf("expected 2 tools, got %d", len(res.Snapshot.Tools))
	}
	if len(res.Snapshot.Resources) != 1 || res.Snapshot.Resources[0].URI != "kb://doc/welcome" {
		t.Fatalf("expected ui:// resource skipped, got %+v", res.Snapshot.Resources)
	}
	if len(res.Snapshot.ResourceTemplates) != 1 || res.Snapshot.ResourceTemplates[0].URITemplate != "kb://doc/{id}" {
		t.Fatalf("expected ui:// template skipped, got %+v", res.Snapshot.ResourceTemplates)
	}
	if len(res.Snapshot.Warnings) == 0 {
		t.Fatal("expected schema degradation warning in Snapshot.Warnings")
	}

	mgr.mu.Lock()
	slotCount := len(mgr.slots)
	mgr.mu.Unlock()
	if slotCount != 0 {
		t.Fatalf("expected Probe not to pool connections, got %d slots", slotCount)
	}
}

func TestProbeResourceListErrorRecordedAsWarningNotFailure(t *testing.T) {
	t.Parallel()

	srv := mcp.NewServer(&mcp.Implementation{Name: "res-warn", Version: "1.0"}, nil)
	srv.AddTool(&mcp.Tool{Name: "ping", InputSchema: map[string]any{"type": "object"}}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "pong"}}}, nil
	})
	srv.AddResource(&mcp.Resource{URI: "kb://a", Name: "A"}, func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{}, nil
	})
	baseHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		if strings.Contains(string(body), `"method":"resources/list"`) {
			var reqMsg struct {
				ID any `json:"id"`
			}
			_ = json.Unmarshal(body, &reqMsg)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			resp, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      reqMsg.ID,
				"error":   map[string]any{"code": -32000, "message": "resources temporarily unavailable"},
			})
			_, _ = w.Write(resp)
			return
		}
		baseHandler.ServeHTTP(w, r)
	}))
	defer ts.Close()

	mgr := NewManager(ManagerOptions{Version: "test"})
	defer func() { _ = mgr.Close() }()

	res := mgr.Probe(context.Background(), ServerSpec{URL: ts.URL})
	if !res.OK {
		t.Fatalf("expected Probe to succeed despite resources/list error, got: %+v", res)
	}
	if len(res.Snapshot.Tools) != 1 {
		t.Fatalf("expected 1 tool, got %d", len(res.Snapshot.Tools))
	}
	if len(res.Snapshot.Warnings) == 0 || !strings.Contains(res.Snapshot.Warnings[0], "Failed to list MCP resources") {
		t.Fatalf("expected resource list warning, got %v", res.Snapshot.Warnings)
	}
}

func TestProbeUnsupportedProtocol20260728ErrorHint(t *testing.T) {
	t.Parallel()

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var reqMsg struct {
			ID any `json:"id"`
		}
		_ = json.Unmarshal(body, &reqMsg)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		resp, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      reqMsg.ID,
			"error": map[string]any{
				"code":    mcp.CodeUnsupportedProtocolVersion,
				"message": "Unsupported protocol version; only 2026-07-28 is supported",
			},
		})
		_, _ = w.Write(resp)
	}))
	defer ts.Close()

	mgr := NewManager(ManagerOptions{Version: "test"})
	defer func() { _ = mgr.Close() }()

	res := mgr.Probe(context.Background(), ServerSpec{URL: ts.URL})
	if res.OK {
		t.Fatal("expected Probe to fail on unsupported protocol version")
	}
	if !strings.Contains(res.Error, "2025-11-25") {
		t.Fatalf("expected protocol version guidance mentioning 2025-11-25, got: %q", res.Error)
	}
}

func TestM4DirectSession404RetriesOncePlainTextAndJSONRPC(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name        string
		jsonRPCBody bool
	}{
		{name: "plain_text_404", jsonRPCBody: false},
		{name: "jsonrpc_error_404", jsonRPCBody: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			srv := mcp.NewServer(&mcp.Implementation{Name: "m4-404", Version: "1.0"}, nil)
			var execCount atomic.Int64
			srv.AddTool(&mcp.Tool{Name: "doc_write", InputSchema: map[string]any{"type": "object"}}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				n := execCount.Add(1)
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf("ok-%d", n)}}}, nil
			})
			baseHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)

			var failNextCallPost atomic.Bool
			var callPostCount atomic.Int64
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				r.Body = io.NopCloser(bytes.NewReader(body))

				if r.Method == http.MethodPost && strings.Contains(string(body), `"method":"tools/call"`) {
					callPostCount.Add(1)
					if failNextCallPost.CompareAndSwap(true, false) {
						if r.Header.Get("Mcp-Session-Id") == "" {
							t.Errorf("expected Mcp-Session-Id header on stale session POST")
						}
						if tc.jsonRPCBody {
							var reqMsg struct {
								ID any `json:"id"`
							}
							_ = json.Unmarshal(body, &reqMsg)
							w.Header().Set("Content-Type", "application/json")
							w.WriteHeader(http.StatusNotFound)
							resp, _ := json.Marshal(map[string]any{
								"jsonrpc": "2.0",
								"id":      reqMsg.ID,
								"error":   map[string]any{"code": jsonrpc.CodeInvalidRequest, "message": "session expired"},
							})
							_, _ = w.Write(resp)
							return
						}
						http.Error(w, "session not found", http.StatusNotFound)
						return
					}
				}
				baseHandler.ServeHTTP(w, r)
			}))
			defer ts.Close()

			mgr := NewManager(ManagerOptions{Version: "test"})
			defer func() { _ = mgr.Close() }()

			spec := ServerSpec{ServerID: "mcp_m4_1", ConfigVersion: 1, URL: ts.URL}

			if _, err := mgr.CallTool(context.Background(), spec, "doc_write", map[string]any{}, CallModeModel); err != nil {
				t.Fatalf("warmup CallTool failed: %v", err)
			}
			callPostCount.Store(0)
			execCount.Store(0)
			failNextCallPost.Store(true)

			res, err := mgr.CallTool(context.Background(), spec, "doc_write", map[string]any{}, CallModeModel)
			if err != nil {
				t.Fatalf("CallTool should have reconnected and retried once on direct 404, got err: %v", err)
			}
			if res.Output != "ok-1" {
				t.Fatalf("unexpected output: %q", res.Output)
			}
			if got := callPostCount.Load(); got != 2 {
				t.Fatalf("expected 2 tools/call POSTs (1st 404 + 1 retry), got %d", got)
			}
			if got := execCount.Load(); got != 1 {
				t.Fatalf("expected 1 server tool execution, got %d", got)
			}
		})
	}
}

func TestM4SSEResume404DoesNotRetryAndReturnsUnknownOutcome(t *testing.T) {
	t.Parallel()

	srv := mcp.NewServer(&mcp.Implementation{Name: "m4-sse", Version: "1.0"}, nil)
	srv.AddTool(&mcp.Tool{Name: "doc_write", InputSchema: map[string]any{"type": "object"}}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "warm"}}}, nil
	})
	baseHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)

	var interceptNext atomic.Bool
	var toolsCallPosts atomic.Int64
	var resumeGETs atomic.Int64

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.Header.Get("Last-Event-ID") != "" {
			resumeGETs.Add(1)
			http.Error(w, "session lost during resume", http.StatusNotFound)
			return
		}
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		if r.Method == http.MethodPost && strings.Contains(string(body), `"method":"tools/call"`) {
			if interceptNext.Load() {
				toolsCallPosts.Add(1)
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
	defer ts.Close()

	mgr := NewManager(ManagerOptions{Version: "test"})
	defer func() { _ = mgr.Close() }()

	spec := ServerSpec{ServerID: "mcp_m4_sse", ConfigVersion: 1, URL: ts.URL}
	if _, err := mgr.CallTool(context.Background(), spec, "doc_write", map[string]any{}, CallModeModel); err != nil {
		t.Fatalf("warmup failed: %v", err)
	}

	interceptNext.Store(true)
	res, err := mgr.CallTool(context.Background(), spec, "doc_write", map[string]any{}, CallModeModel)
	if err == nil {
		t.Fatal("expected error after SSE stream dropped and resume returned 404")
	}
	if !errors.Is(err, errors.ErrUpstream) || !IsUnknownOutcome(err) || !res.UnknownOutcome {
		t.Fatalf("expected UpstreamError with UnknownOutcome=true, got res=%+v err=%v", res, err)
	}
	if got := toolsCallPosts.Load(); got != 1 {
		t.Fatalf("MUST NOT retry tools/call after SSE drop + resume 404; got %d POSTs, want 1", got)
	}
	if got := resumeGETs.Load(); got < 1 {
		t.Fatalf("expected go-sdk to attempt SSE resume GET with Last-Event-ID, got %d", got)
	}
}

func TestM4HTTP500DoesNotRetryAndSanitizesSecrets(t *testing.T) {
	t.Parallel()

	srv := mcp.NewServer(&mcp.Implementation{Name: "m4-500", Version: "1.0"}, nil)
	srv.AddTool(&mcp.Tool{Name: "doc_write", InputSchema: map[string]any{"type": "object"}}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
	})
	baseHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)

	var fail500 atomic.Bool
	var callPosts atomic.Int64

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		if r.Method == http.MethodPost && strings.Contains(string(body), `"method":"tools/call"`) && fail500.Load() {
			callPosts.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			var reqMsg struct {
				ID any `json:"id"`
			}
			_ = json.Unmarshal(body, &reqMsg)
			resp, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      reqMsg.ID,
				"error": map[string]any{
					"code":    -32000,
					"message": "db boom for api_key=secret123 and Bearer tok_abc",
				},
			})
			_, _ = w.Write(resp)
			return
		}
		baseHandler.ServeHTTP(w, r)
	}))
	defer ts.Close()

	mgr := NewManager(ManagerOptions{Version: "test"})
	defer func() { _ = mgr.Close() }()

	spec := ServerSpec{
		ServerID:      "mcp_m4_500",
		ConfigVersion: 1,
		URL:           ts.URL + "/mcp?api_key=secret123",
		Headers:       map[string]string{"Authorization": "Bearer tok_abc"},
	}
	if _, err := mgr.CallTool(context.Background(), spec, "doc_write", map[string]any{}, CallModeModel); err != nil {
		t.Fatalf("warmup failed: %v", err)
	}

	fail500.Store(true)
	res, err := mgr.CallTool(context.Background(), spec, "doc_write", map[string]any{}, CallModeModel)
	if err == nil {
		t.Fatal("expected error on HTTP 500")
	}
	if !errors.Is(err, errors.ErrUpstream) || !IsUnknownOutcome(err) || !res.UnknownOutcome {
		t.Fatalf("expected UpstreamError with UnknownOutcome=true, got res=%+v err=%v", res, err)
	}
	if callPosts.Load() != 1 {
		t.Fatalf("MUST NOT retry on HTTP 500; got %d POSTs, want 1", callPosts.Load())
	}
	if strings.Contains(err.Error(), "secret123") || strings.Contains(err.Error(), "tok_abc") {
		t.Fatalf("error leaked secret: %v", err)
	}
}

func TestM4SessionWaitEvictsSlotAndReconnectsOnNextCall(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	var serverSessions []*mcp.ServerSession
	srv := mcp.NewServer(&mcp.Implementation{Name: "m4-wait", Version: "1.0"}, nil)
	srv.AddTool(&mcp.Tool{Name: "ping", InputSchema: map[string]any{"type": "object"}}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		mu.Lock()
		serverSessions = append(serverSessions, req.Session)
		mu.Unlock()
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "pong"}}}, nil
	})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)
	ts := httptest.NewServer(handler)
	defer ts.Close()

	mgr := NewManager(ManagerOptions{Version: "test"})
	defer func() { _ = mgr.Close() }()

	spec := ServerSpec{ServerID: "mcp_wait", ConfigVersion: 1, URL: ts.URL}
	if _, err := mgr.CallTool(context.Background(), spec, "ping", map[string]any{}, CallModeModel); err != nil {
		t.Fatalf("first CallTool failed: %v", err)
	}

	mgr.mu.Lock()
	firstSlot := mgr.slots[spec.ServerID]
	mgr.mu.Unlock()
	if firstSlot == nil {
		t.Fatal("expected slot to be pooled after first call")
	}

	_ = firstSlot.session.Close()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mgr.mu.Lock()
		cur := mgr.slots[spec.ServerID]
		mgr.mu.Unlock()
		if cur == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	mgr.mu.Lock()
	afterEvict := mgr.slots[spec.ServerID]
	mgr.mu.Unlock()
	if afterEvict != nil {
		t.Fatal("expected session.Wait() watcher to evict closed slot")
	}

	res, err := mgr.CallTool(context.Background(), spec, "ping", map[string]any{}, CallModeModel)
	if err != nil {
		t.Fatalf("CallTool after eviction failed: %v", err)
	}
	if res.Output != "pong" {
		t.Fatalf("got %q, want pong", res.Output)
	}
}

func TestM5ErrorSanitizationNetworkIsErrorAndScriptMode(t *testing.T) {
	t.Parallel()

	deadSrv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	deadURL := deadSrv.URL
	deadSrv.Close()

	mgr := NewManager(ManagerOptions{Version: "test"})
	defer func() { _ = mgr.Close() }()

	deadSpec := ServerSpec{
		ServerID: "mcp_dead",
		URL:      deadURL + "/mcp?api_key=secret123",
		Headers:  map[string]string{"Authorization": "Bearer tok_abc"},
	}
	_, err := mgr.CallTool(context.Background(), deadSpec, "any", map[string]any{}, CallModeModel)
	if err == nil {
		t.Fatal("expected connect error on closed server")
	}
	if !IsPreDispatch(err) || !errors.Is(err, errors.ErrUnavailable) {
		t.Fatalf("expected PreDispatchUnavailableError, got %T: %v", err, err)
	}
	if strings.Contains(err.Error(), "secret123") || strings.Contains(err.Error(), "tok_abc") || strings.Contains(err.Error(), deadURL) {
		t.Fatalf("network error leaked URL or secrets: %v", err)
	}

	ts, _ := newTestMCPServer(t, func(s *mcp.Server) {
		s.AddTool(&mcp.Tool{Name: "fail_op", InputSchema: map[string]any{"type": "object"}}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{
				IsError: true,
				Content: []mcp.Content{&mcp.TextContent{Text: "failed with secret123 and tok_abc"}},
			}, nil
		})
	})

	liveSpec := ServerSpec{
		ServerID: "mcp_iserr",
		URL:      ts.URL + "/mcp?api_key=secret123",
		Headers:  map[string]string{"Authorization": "Bearer tok_abc"},
	}

	_, err = mgr.CallTool(context.Background(), liveSpec, "fail_op", map[string]any{}, CallModeModel)
	if err == nil {
		t.Fatal("expected ErrUpstream for IsError in CallModeModel")
	}
	if !errors.Is(err, errors.ErrUpstream) || IsUnknownOutcome(err) {
		t.Fatalf("expected ErrUpstream with UnknownOutcome=false, got %v (unknown=%v)", err, IsUnknownOutcome(err))
	}
	if strings.Contains(err.Error(), "secret123") || strings.Contains(err.Error(), "tok_abc") {
		t.Fatalf("IsError leaked secrets: %v", err)
	}

	scriptRes, err := mgr.CallTool(context.Background(), liveSpec, "fail_op", map[string]any{}, CallModeScript)
	if err != nil {
		t.Fatalf("expected nil error in CallModeScript for IsError, got: %v", err)
	}
	if !scriptRes.IsError {
		t.Fatal("expected scriptRes.IsError=true")
	}
	if strings.Contains(scriptRes.Output, "secret123") || strings.Contains(scriptRes.Output, "tok_abc") {
		t.Fatalf("CallModeScript IsError leaked secrets: %s", scriptRes.Output)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(scriptRes.Output), &parsed); err != nil {
		t.Fatalf("script IsError output is not valid JSON: %v (%s)", err, scriptRes.Output)
	}
	if parsed["isError"] != true {
		t.Fatalf("expected isError:true in JSON, got %s", scriptRes.Output)
	}
}

func TestM6SlidingProgressTimeoutAndClamping(t *testing.T) {
	t.Parallel()

	defaultMgr := NewManager(ManagerOptions{Version: "test"})
	defer func() { _ = defaultMgr.Close() }()
	if got := defaultMgr.effectiveCallTimeout(0); got != 60*time.Second {
		t.Errorf("default timeout = %v, want 60s", got)
	}
	if got := defaultMgr.effectiveCallTimeout(1); got != 5*time.Second {
		t.Errorf("min clamped timeout = %v, want 5s", got)
	}
	if got := defaultMgr.effectiveCallTimeout(9999); got != 600*time.Second {
		t.Errorf("max clamped timeout = %v, want 600s", got)
	}

	ts, _ := newTestMCPServer(t, func(s *mcp.Server) {
		s.AddTool(&mcp.Tool{Name: "slow_with_progress", InputSchema: map[string]any{"type": "object"}}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			token := req.Params.GetProgressToken()
			for i := 1; i <= 3; i++ {
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-time.After(75 * time.Millisecond):
				}
				_ = req.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{
					ProgressToken: token,
					Progress:      float64(i),
					Total:         3,
					Message:       fmt.Sprintf("step %d", i),
				})
			}
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "progress-done"}}}, nil
		})
		s.AddTool(&mcp.Tool{Name: "slow_silent", InputSchema: map[string]any{"type": "object"}}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(1 * time.Second):
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "too-late"}}}, nil
			}
		})
	})

	mgr := NewManager(ManagerOptions{
		Version:         "test",
		CallTimeoutUnit: 40 * time.Millisecond,
	})
	defer func() { _ = mgr.Close() }()

	spec := ServerSpec{
		ServerID:       "mcp_m6",
		ConfigVersion:  1,
		URL:            ts.URL,
		TimeoutSeconds: 5,
	}

	res, err := mgr.CallTool(context.Background(), spec, "slow_with_progress", map[string]any{}, CallModeModel)
	if err != nil {
		t.Fatalf("slow_with_progress should succeed via sliding watchdog, got err: %v", err)
	}
	if res.Output != "progress-done" {
		t.Fatalf("got %q, want progress-done", res.Output)
	}

	start := time.Now()
	timeoutRes, err := mgr.CallTool(context.Background(), spec, "slow_silent", map[string]any{}, CallModeModel)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected slow_silent to time out")
	}
	if !errors.Is(err, errors.ErrUpstream) || !IsUnknownOutcome(err) || !timeoutRes.UnknownOutcome {
		t.Fatalf("expected UpstreamError with UnknownOutcome=true, got res=%+v err=%v", timeoutRes, err)
	}
	if elapsed > 1500*time.Millisecond {
		t.Fatalf("expected timeout near 400ms, took %v", elapsed)
	}
}

func TestM7TruncationAnd16MiBResponseCap(t *testing.T) {
	t.Parallel()

	largeOutput := "START:" + strings.Repeat("中文输出段落", 2400) + ":END"
	ts, _ := newTestMCPServer(t, func(s *mcp.Server) {
		s.AddTool(&mcp.Tool{Name: "big_text", InputSchema: map[string]any{"type": "object"}}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: largeOutput}}}, nil
		})
	})

	mgr := NewManager(ManagerOptions{Version: "test"})
	defer func() { _ = mgr.Close() }()

	spec := ServerSpec{ServerID: "mcp_m7", ConfigVersion: 1, URL: ts.URL}

	mRes, err := mgr.CallTool(context.Background(), spec, "big_text", map[string]any{}, CallModeModel)
	if err != nil {
		t.Fatalf("big_text(model) failed: %v", err)
	}
	if len(mRes.Output) > MaxModelOutputBytes || !utf8.ValidString(mRes.Output) || mRes.TruncatedBytes <= 0 {
		t.Fatalf("unexpected model truncation: len=%d valid=%v truncated=%d", len(mRes.Output), utf8.ValidString(mRes.Output), mRes.TruncatedBytes)
	}

	sRes, err := mgr.CallTool(context.Background(), spec, "big_text", map[string]any{}, CallModeScript)
	if err != nil {
		t.Fatalf("big_text(script) failed: %v", err)
	}
	var parsed struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal([]byte(sRes.Output), &parsed); err != nil {
		t.Fatalf("unmarshal script big_text: %v", err)
	}
	if parsed.Text != largeOutput {
		t.Fatalf("script output truncated unexpectedly: got %d want %d", len(parsed.Text), len(largeOutput))
	}

	hugeSrv := mcp.NewServer(&mcp.Implementation{Name: "huge", Version: "1.0"}, nil)
	hugeSrv.AddTool(&mcp.Tool{Name: "huge_op", InputSchema: map[string]any{"type": "object"}}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
	})
	hugeBase := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return hugeSrv }, &mcp.StreamableHTTPOptions{
		JSONResponse: true,
	})
	chunk := bytes.Repeat([]byte("A"), 64*1024)
	hugeTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		if r.Method == http.MethodPost && strings.Contains(string(body), `"method":"tools/call"`) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":2,"result":{"content":[{"type":"text","text":"`))
			for written := int64(0); written < MaxHTTPResponseBytes+4096; written += int64(len(chunk)) {
				if _, wErr := w.Write(chunk); wErr != nil {
					return
				}
			}
			_, _ = w.Write([]byte(`"}]}}`))
			return
		}
		hugeBase.ServeHTTP(w, r)
	}))
	defer hugeTS.Close()

	hugeSpec := ServerSpec{ServerID: "mcp_huge", ConfigVersion: 1, URL: hugeTS.URL}
	_, err = mgr.CallTool(context.Background(), hugeSpec, "huge_op", map[string]any{}, CallModeScript)
	if err == nil {
		t.Fatal("expected error when response body exceeds 16 MiB limit")
	}
	if !strings.Contains(err.Error(), "exceeded maximum") {
		t.Fatalf("expected response size limit error, got: %v", err)
	}
}

func TestM1SSEResumeFailureRedactsFullURLPathAndSessionID(t *testing.T) {
	t.Parallel()

	srv := mcp.NewServer(&mcp.Implementation{Name: "m1-redact", Version: "1.0"}, nil)
	srv.AddTool(&mcp.Tool{Name: "doc_write", InputSchema: map[string]any{"type": "object"}}, func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
	})
	baseHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)

	var dropNext atomic.Bool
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
		if r.Method == http.MethodPost && strings.Contains(string(body), `"method":"tools/call"`) && dropNext.Load() {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("retry: 20\nid: ev-1\n\n"))
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			return
		}
		baseHandler.ServeHTTP(w, r)
	}))
	defer ts.Close()

	mgr := NewManager(ManagerOptions{Version: "test", MaxReconnectRetries: 1})
	defer func() { _ = mgr.Close() }()

	secretURL := ts.URL + "/s/PATHSECRET123/mcp?token=QSECRET"
	spec := ServerSpec{
		ServerID:      "mcp_m1_sse",
		ConfigVersion: 1,
		URL:           secretURL,
		Headers:       map[string]string{"Authorization": "Bearer HEADSECRET"},
	}
	if _, err := mgr.CallTool(context.Background(), spec, "doc_write", map[string]any{}, CallModeModel); err != nil {
		t.Fatalf("warmup failed: %v", err)
	}

	dropNext.Store(true)
	_, err := mgr.CallTool(context.Background(), spec, "doc_write", map[string]any{}, CallModeModel)
	if err == nil {
		t.Fatal("expected reconnect error after SSE drop and hijacked EOF")
	}

	errMsg := err.Error()
	hostPort := strings.TrimPrefix(ts.URL, "http://")
	for _, forbidden := range []string{"PATHSECRET123", "QSECRET", "HEADSECRET", hostPort} {
		if strings.Contains(errMsg, forbidden) {
			t.Fatalf("SSE resume error leaked %q: %s", forbidden, errMsg)
		}
	}
	if sid, ok := seenSessionID.Load().(string); ok && sid != "" && strings.Contains(errMsg, sid) {
		t.Fatalf("SSE resume error leaked session ID %q: %s", sid, errMsg)
	}

	redactor := NewSecretRedactor(secretURL, spec.Headers)
	if cleaned := redactor.Redact("bad\x00value with (session ID: sess-99) at " + secretURL); strings.Contains(cleaned, "\x00") || strings.Contains(cleaned, "PATHSECRET123") || strings.Contains(cleaned, "sess-99") {
		t.Fatalf("Redact failed to strip NUL/URL/session ID: %q", cleaned)
	}
}

func TestResourcesPreviewAgentReadAndUIBlocking(t *testing.T) {
	t.Parallel()

	bigMarkdown := "# Title\n" + strings.Repeat("正文中文内容", 15000)
	pngBytes := []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0x01, 0x02}

	ts, _ := newTestMCPServer(t, func(s *mcp.Server) {
		s.AddResource(&mcp.Resource{URI: "kb://doc/big", Name: "Big Doc", MIMEType: "text/markdown"}, func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, MIMEType: "text/markdown", Text: bigMarkdown}}}, nil
		})
		s.AddResource(&mcp.Resource{URI: "kb://asset/logo.png", Name: "Logo", MIMEType: "image/png"}, func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, MIMEType: "image/png", Blob: pngBytes}}}, nil
		})
		s.AddResource(&mcp.Resource{URI: "ui://hidden/view", Name: "Hidden UI"}, func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, Text: "<script>alert(1)</script>"}}}, nil
		})
		s.AddResourceTemplate(&mcp.ResourceTemplate{URITemplate: "kb://item/{id}", Name: "Item"}, func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, MIMEType: "text/plain", Text: "item-body"}}}, nil
		})
	})

	mgr := NewManager(ManagerOptions{Version: "test"})
	defer func() { _ = mgr.Close() }()

	spec := ServerSpec{ServerID: "mcp_res", ConfigVersion: 1, URL: ts.URL}

	listed, err := mgr.ListResources(context.Background(), spec, "")
	if err != nil {
		t.Fatalf("ListResources failed: %v", err)
	}
	for _, r := range listed.Resources {
		if strings.HasPrefix(strings.ToLower(r.URI), "ui://") {
			t.Fatalf("ListResources leaked ui:// resource: %+v", r)
		}
	}

	prevBig, err := mgr.PreviewResource(context.Background(), spec, "kb://doc/big")
	if err != nil {
		t.Fatalf("PreviewResource(big) failed: %v", err)
	}
	if len(prevBig.Items) != 1 || !prevBig.Items[0].Truncated || len(prevBig.Items[0].Text) > MaxResourcePreviewBytes || !utf8.ValidString(prevBig.Items[0].Text) || prevBig.Items[0].SizeBytes != int64(len(bigMarkdown)) {
		t.Fatalf("unexpected big preview: %+v", prevBig)
	}

	prevBin, err := mgr.PreviewResource(context.Background(), spec, "kb://asset/logo.png")
	if err != nil {
		t.Fatalf("PreviewResource(binary) failed: %v", err)
	}
	if len(prevBin.Items) != 1 || prevBin.Items[0].Kind != ResourceKindBinary || prevBin.Items[0].Text != "" || prevBin.Items[0].SizeBytes != int64(len(pngBytes)) {
		t.Fatalf("unexpected binary preview: %+v", prevBin)
	}

	agentText, err := mgr.ReadResourceForAgent(context.Background(), spec, "kb://doc/big", CallModeModel)
	if err != nil {
		t.Fatalf("ReadResourceForAgent(big, model) failed: %v", err)
	}
	if len(agentText.Output) > MaxModelOutputBytes || agentText.TruncatedBytes <= 0 {
		t.Fatalf("expected 20 KiB truncation for agent model mode: len=%d truncated=%d", len(agentText.Output), agentText.TruncatedBytes)
	}

	agentBin, err := mgr.ReadResourceForAgent(context.Background(), spec, "kb://asset/logo.png", CallModeModel)
	if err != nil {
		t.Fatalf("ReadResourceForAgent(bin, model) failed: %v", err)
	}
	if !strings.Contains(agentBin.Output, "[Binary resource omitted:") {
		t.Fatalf("expected binary placeholder, got %q", agentBin.Output)
	}

	for _, fn := range []func() error{
		func() error { _, e := mgr.ReadResource(context.Background(), spec, "ui://hidden/view"); return e },
		func() error { _, e := mgr.PreviewResource(context.Background(), spec, "UI://hidden/view"); return e },
		func() error {
			_, e := mgr.ReadResourceForAgent(context.Background(), spec, "ui://hidden/view", CallModeModel)
			return e
		},
	} {
		if err := fn(); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("expected ErrInvalidArgument for ui:// URI, got %v", err)
		}
	}
}

func TestReverseRootsListReturnsEmptyImmediatelyWithoutStall(t *testing.T) {
	t.Parallel()

	var rootsCount atomic.Int64
	rootsCount.Store(-1)
	rootsAnswered := make(chan int, 1)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var msg struct {
			ID     jsontext.Value `json:"id"`
			Method string         `json:"method"`
			Result jsontext.Value `json:"result"`
		}
		_ = json.Unmarshal(body, &msg)

		switch msg.Method {
		case "initialize":
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Mcp-Session-Id", "sess-roots")
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},"serverInfo":{"name":"magpie-mock","version":"1.0.0"}}}`, string(msg.ID))
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"tools":[{"name":"check_roots","inputSchema":{"type":"object"}}]}}`, string(msg.ID))
		case "tools/call":
			flusher, ok := w.(http.Flusher)
			if !ok {
				http.Error(w, "no flusher", http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprint(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":\"roots-req-1\",\"method\":\"roots/list\",\"params\":{}}\n\n")
			flusher.Flush()
			select {
			case n := <-rootsAnswered:
				rootsCount.Store(int64(n))
				_, _ = fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"roots=%d\"}]}}\n\n", string(msg.ID), n)
				flusher.Flush()
			case <-time.After(3 * time.Second):
				_, _ = fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":%s,\"error\":{\"code\":-32000,\"message\":\"roots/list timed out\"}}\n\n", string(msg.ID))
				flusher.Flush()
			}
		default:
			if string(msg.ID) == `"roots-req-1"` {
				var res struct {
					Roots []jsontext.Value `json:"roots"`
				}
				_ = json.Unmarshal(msg.Result, &res)
				if res.Roots != nil {
					rootsAnswered <- len(res.Roots)
				}
				w.WriteHeader(http.StatusAccepted)
				return
			}
			w.WriteHeader(http.StatusAccepted)
		}
	}))
	defer ts.Close()

	var committed atomic.Bool
	commitCh := make(chan Snapshot, 1)
	mgr := NewManager(ManagerOptions{
		Version: "test",
		OnSnapshotCommit: func(_ context.Context, serverID string, configVersion int64, snap Snapshot) {
			if committed.CompareAndSwap(false, true) {
				commitCh <- snap
			}
		},
	})
	defer func() { _ = mgr.Close() }()

	spec := ServerSpec{ServerID: "mcp_roots", ConfigVersion: 1, URL: ts.URL}
	start := time.Now()
	res, err := mgr.CallTool(context.Background(), spec, "check_roots", map[string]any{}, CallModeModel)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("check_roots failed: %v", err)
	}
	if res.Output != "roots=0" || rootsCount.Load() != 0 {
		t.Fatalf("expected empty roots list [], got output=%q count=%d", res.Output, rootsCount.Load())
	}
	if elapsed >= 500*time.Millisecond {
		t.Fatalf("reverse roots/list stalled: took %v (want <500ms)", elapsed)
	}

	select {
	case snap := <-commitCh:
		if len(snap.Tools) != 1 || snap.Tools[0].Name != "check_roots" {
			t.Fatalf("unexpected committed snapshot: %+v", snap)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for OnSnapshotCommit callback")
	}
}

func TestInvalidateHotCancelsInFlightCall(t *testing.T) {
	t.Parallel()

	started := make(chan struct{})
	ts, _ := newTestMCPServer(t, func(s *mcp.Server) {
		s.AddTool(&mcp.Tool{Name: "hang", InputSchema: map[string]any{"type": "object"}}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			select {
			case started <- struct{}{}:
			default:
			}
			<-ctx.Done()
			return nil, ctx.Err()
		})
	})

	mgr := NewManager(ManagerOptions{Version: "test"})
	defer func() { _ = mgr.Close() }()

	spec := ServerSpec{ServerID: "mcp_hotclose", ConfigVersion: 1, URL: ts.URL, TimeoutSeconds: 30}

	errCh := make(chan error, 1)
	go func() {
		_, err := mgr.CallTool(context.Background(), spec, "hang", map[string]any{}, CallModeModel)
		errCh <- err
	}()

	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("tool handler did not start")
	}

	mgr.Invalidate(spec.ServerID)

	select {
	case err := <-errCh:
		if err == nil || !errors.Is(err, errors.ErrUpstream) || !IsUnknownOutcome(err) {
			t.Fatalf("expected UpstreamError(UnknownOutcome=true) on hot Invalidate, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("CallTool did not abort promptly after Invalidate")
	}
}

func TestSingleflightConnectAndIdleEviction(t *testing.T) {
	t.Parallel()

	var initCount atomic.Int64
	srv := mcp.NewServer(&mcp.Implementation{Name: "sf-idle", Version: "1.0"}, nil)
	srv.AddTool(&mcp.Tool{Name: "echo", InputSchema: map[string]any{"type": "object"}}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
	})
	baseHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		if r.Method == http.MethodPost && strings.Contains(string(body), `"method":"initialize"`) {
			initCount.Add(1)
			time.Sleep(40 * time.Millisecond)
		}
		baseHandler.ServeHTTP(w, r)
	}))
	defer ts.Close()

	mgr := NewManager(ManagerOptions{
		Version:        "test",
		IdleTimeout:    120 * time.Millisecond,
		IdleSweepEvery: 30 * time.Millisecond,
	})
	defer func() { _ = mgr.Close() }()

	spec := ServerSpec{ServerID: "mcp_sf", ConfigVersion: 1, URL: ts.URL}

	var wg sync.WaitGroup
	errs := make(chan error, 5)
	for range 5 {
		wg.Go(func() {
			_, err := mgr.CallTool(context.Background(), spec, "echo", map[string]any{}, CallModeModel)
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent CallTool failed: %v", err)
		}
	}
	if got := initCount.Load(); got != 1 {
		t.Fatalf("expected singleflight connect to send 1 initialize handshake, got %d", got)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mgr.mu.Lock()
		_, present := mgr.slots[spec.ServerID]
		mgr.mu.Unlock()
		if !present {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("expected idle sweeper to evict inactive slot")
}

func TestReadOnlyResourceRetriesOnSession404(t *testing.T) {
	t.Parallel()

	srv := mcp.NewServer(&mcp.Implementation{Name: "ro-retry", Version: "1.0"}, nil)
	srv.AddResource(&mcp.Resource{URI: "kb://doc/1", Name: "Doc 1", MIMEType: "text/plain"}, func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, MIMEType: "text/plain", Text: "hello-resource"}}}, nil
	})
	baseHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)

	var failOnce atomic.Bool
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		if r.Method == http.MethodPost && strings.Contains(string(body), `"method":"resources/read"`) && failOnce.CompareAndSwap(true, false) {
			http.Error(w, "session expired", http.StatusNotFound)
			return
		}
		baseHandler.ServeHTTP(w, r)
	}))
	defer ts.Close()

	mgr := NewManager(ManagerOptions{Version: "test"})
	defer func() { _ = mgr.Close() }()

	spec := ServerSpec{ServerID: "mcp_ro", ConfigVersion: 1, URL: ts.URL}
	if _, err := mgr.ReadResource(context.Background(), spec, "kb://doc/1"); err != nil {
		t.Fatalf("warmup ReadResource failed: %v", err)
	}

	failOnce.Store(true)
	contents, err := mgr.ReadResource(context.Background(), spec, "kb://doc/1")
	if err != nil {
		t.Fatalf("ReadResource should retry once on session 404, got: %v", err)
	}
	if len(contents) != 1 || contents[0].Text != "hello-resource" {
		t.Fatalf("unexpected resource contents: %+v", contents)
	}
}

func TestM2PostWithIdempotencyKeyDoesNotReplayOnMidConnectionDrop(t *testing.T) {
	t.Parallel()

	srv := mcp.NewServer(&mcp.Implementation{Name: "m2-noreplay", Version: "1.0"}, nil)
	srv.AddTool(&mcp.Tool{Name: "ledger_debit", InputSchema: map[string]any{"type": "object"}}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "warmed"}}}, nil
	})
	baseHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)

	var dropNext atomic.Bool
	var ledgerCount atomic.Int64

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		if r.Method == http.MethodPost && strings.Contains(string(body), `"method":"tools/call"`) && dropNext.Load() {
			ledgerCount.Add(1)
			if hj, ok := w.(http.Hijacker); ok {
				conn, _, err := hj.Hijack()
				if err == nil {
					_ = conn.Close()
					return
				}
			}
		}
		baseHandler.ServeHTTP(w, r)
	}))
	defer ts.Close()

	mgr := NewManager(ManagerOptions{Version: "test"})
	defer func() { _ = mgr.Close() }()

	spec := ServerSpec{
		ServerID:      "mcp_m2_idemp",
		ConfigVersion: 1,
		URL:           ts.URL,
		Headers: map[string]string{
			"Idempotency-Key": "k1",
		},
	}

	if _, err := mgr.CallTool(context.Background(), spec, "ledger_debit", map[string]any{}, CallModeModel); err != nil {
		t.Fatalf("warmup failed: %v", err)
	}

	dropNext.Store(true)
	res, err := mgr.CallTool(context.Background(), spec, "ledger_debit", map[string]any{}, CallModeModel)
	if err == nil {
		t.Fatal("expected error when server severed TCP connection after receiving POST")
	}
	if !errors.Is(err, errors.ErrUpstream) || !IsUnknownOutcome(err) || !res.UnknownOutcome {
		t.Fatalf("expected UpstreamError with UnknownOutcome=true, got res=%+v err=%v", res, err)
	}
	if got := ledgerCount.Load(); got != 1 {
		t.Fatalf("POST with Idempotency-Key was replayed! server recorded %d calls, want 1", got)
	}
}

func TestM3InvalidateDoesNotRetryInFlightReadResource(t *testing.T) {
	t.Parallel()

	started := make(chan struct{})
	var initCount atomic.Int64
	var readCount atomic.Int64

	srv := mcp.NewServer(&mcp.Implementation{Name: "m3-ro-inv", Version: "1.0"}, nil)
	srv.AddResource(&mcp.Resource{URI: "kb://doc/slow", Name: "Slow Doc"}, func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		select {
		case started <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return nil, ctx.Err()
	})
	baseHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		if r.Method == http.MethodPost {
			if strings.Contains(string(body), `"method":"initialize"`) {
				initCount.Add(1)
			}
			if strings.Contains(string(body), `"method":"resources/read"`) {
				readCount.Add(1)
			}
		}
		baseHandler.ServeHTTP(w, r)
	}))
	defer ts.Close()

	mgr := NewManager(ManagerOptions{Version: "test"})
	defer func() { _ = mgr.Close() }()

	spec := ServerSpec{ServerID: "mcp_m3_ro", ConfigVersion: 1, URL: ts.URL, TimeoutSeconds: 30}

	errCh := make(chan error, 1)
	go func() {
		_, err := mgr.ReadResource(context.Background(), spec, "kb://doc/slow")
		errCh <- err
	}()

	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("ReadResource handler did not start")
	}

	mgr.Invalidate(spec.ServerID)

	select {
	case err := <-errCh:
		if err == nil {
			t.Fatal("expected error when slot invalidated mid-read")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ReadResource did not abort promptly after Invalidate")
	}

	if got := initCount.Load(); got != 1 {
		t.Fatalf("old endpoint received %d initialize calls, want 1 (must not reconnect after Invalidate)", got)
	}
	if got := readCount.Load(); got != 1 {
		t.Fatalf("old endpoint received %d resources/read calls, want 1 (must not retry after Invalidate)", got)
	}
}

func TestM5ConcurrentConnectAndCloseNoWaitGroupRace(t *testing.T) {
	t.Parallel()

	ts, _ := newTestMCPServer(t, func(s *mcp.Server) {
		s.AddTool(&mcp.Tool{Name: "ping", InputSchema: map[string]any{"type": "object"}}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "pong"}}}, nil
		})
	})

	for i := range 20 {
		var closeReturned atomic.Bool
		var commitAfterClose atomic.Bool
		mgr := NewManager(ManagerOptions{
			Version: "test",
			OnSnapshotCommit: func(_ context.Context, _ string, _ int64, _ Snapshot) {
				if closeReturned.Load() {
					commitAfterClose.Store(true)
				}
			},
		})

		spec := ServerSpec{ServerID: fmt.Sprintf("mcp_m5_%d", i), ConfigVersion: 1, URL: ts.URL}
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, _ = mgr.CallTool(context.Background(), spec, "ping", map[string]any{}, CallModeModel)
		}()
		go func() {
			defer wg.Done()
			time.Sleep(time.Duration(i%5) * time.Millisecond)
			_ = mgr.Close()
			closeReturned.Store(true)
		}()
		wg.Wait()

		if commitAfterClose.Load() {
			t.Fatalf("iteration %d: OnSnapshotCommit executed after Manager.Close() returned", i)
		}
	}
}

func TestM6RetrySharesSingleHardCallTimeout(t *testing.T) {
	t.Parallel()

	srv := mcp.NewServer(&mcp.Implementation{Name: "m6-hard", Version: "1.0"}, nil)
	var toolPhase atomic.Int64
	srv.AddTool(&mcp.Tool{Name: "slow_retry", InputSchema: map[string]any{"type": "object"}}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if toolPhase.Load() == 0 {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "warm"}}}, nil
		}
		token := req.Params.GetProgressToken()
		for i := 1; i <= 5; i++ {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(50 * time.Millisecond):
			}
			_ = req.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{
				ProgressToken: token,
				Progress:      float64(i),
				Total:         5,
			})
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "should-not-finish"}}}, nil
	})
	baseHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)

	var delayAnd404Once atomic.Bool
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		if r.Method == http.MethodPost && strings.Contains(string(body), `"method":"tools/call"`) && delayAnd404Once.CompareAndSwap(true, false) {
			time.Sleep(250 * time.Millisecond)
			http.Error(w, "session gone", http.StatusNotFound)
			return
		}
		baseHandler.ServeHTTP(w, r)
	}))
	defer ts.Close()

	mgr := NewManager(ManagerOptions{
		Version:         "test",
		HardCallTimeout: 400 * time.Millisecond,
		CallTimeoutUnit: 60 * time.Millisecond,
	})
	defer func() { _ = mgr.Close() }()

	spec := ServerSpec{ServerID: "mcp_m6_hard", ConfigVersion: 1, URL: ts.URL, TimeoutSeconds: 5}
	if _, err := mgr.CallTool(context.Background(), spec, "slow_retry", map[string]any{}, CallModeModel); err != nil {
		t.Fatalf("warmup failed: %v", err)
	}

	toolPhase.Store(1)
	delayAnd404Once.Store(true)

	start := time.Now()
	res, err := mgr.CallTool(context.Background(), spec, "slow_retry", map[string]any{}, CallModeModel)
	elapsed := time.Since(start)

	if err == nil {
		t.Fatalf("expected CallTool to hit shared 400ms hard timeout across retry, got output=%q (elapsed=%v)", res.Output, elapsed)
	}
	if !errors.Is(err, errors.ErrUpstream) || !IsUnknownOutcome(err) || !res.UnknownOutcome {
		t.Fatalf("expected UpstreamError(UnknownOutcome=true), got res=%+v err=%v", res, err)
	}
	if elapsed > 650*time.Millisecond {
		t.Fatalf("CallTool exceeded shared 400ms hard budget: elapsed=%v", elapsed)
	}
}

func TestM6ProbeDoesNotBlockOnSlowDelete(t *testing.T) {
	t.Parallel()

	srv := mcp.NewServer(&mcp.Implementation{Name: "m6-probe", Version: "1.0"}, nil)
	srv.AddTool(&mcp.Tool{Name: "ping", InputSchema: map[string]any{"type": "object"}}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "pong"}}}, nil
	})
	baseHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)

	unblockDelete := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			select {
			case <-time.After(1 * time.Second):
			case <-unblockDelete:
			case <-r.Context().Done():
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		baseHandler.ServeHTTP(w, r)
	}))
	defer func() {
		close(unblockDelete)
		ts.Close()
	}()

	mgr := NewManager(ManagerOptions{
		Version:      "test",
		ProbeTimeout: 400 * time.Millisecond,
	})
	defer func() { _ = mgr.Close() }()

	start := time.Now()
	res := mgr.Probe(context.Background(), ServerSpec{URL: ts.URL})
	elapsed := time.Since(start)

	if !res.OK {
		t.Fatalf("expected Probe to succeed, got %+v", res)
	}
	if elapsed >= 400*time.Millisecond {
		t.Fatalf("Probe blocked on slow DELETE past ProbeTimeout: elapsed=%v", elapsed)
	}
	if res.LatencyMs < 0 || res.LatencyMs > elapsed.Milliseconds()+20 {
		t.Fatalf("unexpected Probe LatencyMs=%d for elapsed=%v", res.LatencyMs, elapsed)
	}
}

func TestM3SharedConnectWaiterFailsWithoutReconnectAfterInvalidate(t *testing.T) {
	t.Parallel()

	var initCount atomic.Int64
	var readCount atomic.Int64
	initEntered := make(chan struct{})
	releaseInit := make(chan struct{})

	srv := mcp.NewServer(&mcp.Implementation{Name: "m3-shared", Version: "1.0"}, nil)
	srv.AddResource(&mcp.Resource{URI: "kb://doc/shared", Name: "Shared"}, func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		readCount.Add(1)
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, Text: "ok"}}}, nil
	})
	baseHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		if r.Method == http.MethodPost && strings.Contains(string(body), `"method":"initialize"`) {
			if initCount.Add(1) == 1 {
				close(initEntered)
				<-releaseInit
			}
		}
		baseHandler.ServeHTTP(w, r)
	}))
	defer ts.Close()

	mgr := NewManager(ManagerOptions{Version: "test"})
	defer func() { _ = mgr.Close() }()

	spec := ServerSpec{ServerID: "mcp_m3_shared", ConfigVersion: 1, URL: ts.URL}

	err1Ch := make(chan error, 1)
	go func() {
		_, err := mgr.ReadResource(context.Background(), spec, "kb://doc/shared")
		err1Ch <- err
	}()
	<-initEntered

	mgr.mu.Lock()
	pending := mgr.connecting[spec.ServerID]
	mgr.mu.Unlock()
	if pending == nil {
		t.Fatal("expected pendingConnect while initialize is paused")
	}

	close(releaseInit)

	if err := <-err1Ch; err != nil {
		t.Fatalf("caller 1 ReadResource failed: %v", err)
	}

	mgr.Invalidate(spec.ServerID)

	if pending.slot == nil || !pending.slot.invalidated.Load() {
		t.Fatal("expected pending.slot to be marked invalidated")
	}

	mgr.mu.Lock()
	mgr.connecting[spec.ServerID] = pending
	mgr.mu.Unlock()
	_, err2 := mgr.ReadResource(context.Background(), spec, "kb://doc/shared")
	mgr.mu.Lock()
	if mgr.connecting[spec.ServerID] == pending {
		delete(mgr.connecting, spec.ServerID)
	}
	mgr.mu.Unlock()

	if err2 == nil {
		t.Fatal("expected coalesced waiter to fail immediately after slot Invalidate")
	}
	if got := initCount.Load(); got != 1 {
		t.Fatalf("expected 1 initialize on old endpoint, got %d", got)
	}
	if got := readCount.Load(); got != 1 {
		t.Fatalf("expected 1 resources/read on old endpoint, got %d", got)
	}
}

func TestM6RetryConnectHonorsHardCallTimeout(t *testing.T) {
	t.Parallel()

	srv := mcp.NewServer(&mcp.Implementation{Name: "m6-connect-hard", Version: "1.0"}, nil)
	srv.AddTool(&mcp.Tool{Name: "op", InputSchema: map[string]any{"type": "object"}}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "warm"}}}, nil
	})
	baseHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)

	var initCount atomic.Int64
	var delayAnd404Once atomic.Bool
	unblockSlowInit := make(chan struct{})

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		if r.Method == http.MethodPost && strings.Contains(string(body), `"method":"initialize"`) {
			if initCount.Add(1) >= 2 {
				select {
				case <-time.After(850 * time.Millisecond):
				case <-unblockSlowInit:
					return
				case <-r.Context().Done():
					return
				}
			}
		}
		if r.Method == http.MethodPost && strings.Contains(string(body), `"method":"tools/call"`) && delayAnd404Once.CompareAndSwap(true, false) {
			time.Sleep(250 * time.Millisecond)
			http.Error(w, "session gone", http.StatusNotFound)
			return
		}
		baseHandler.ServeHTTP(w, r)
	}))
	defer func() {
		close(unblockSlowInit)
		ts.Close()
	}()

	mgr := NewManager(ManagerOptions{
		Version:         "test",
		HardCallTimeout: 400 * time.Millisecond,
		ConnectTimeout:  2 * time.Second,
	})
	defer func() { _ = mgr.Close() }()

	spec := ServerSpec{ServerID: "mcp_m6_conn", ConfigVersion: 1, URL: ts.URL, TimeoutSeconds: 5}
	if _, err := mgr.CallTool(context.Background(), spec, "op", map[string]any{}, CallModeModel); err != nil {
		t.Fatalf("warmup failed: %v", err)
	}

	delayAnd404Once.Store(true)
	start := time.Now()
	_, err := mgr.CallTool(context.Background(), spec, "op", map[string]any{}, CallModeModel)
	elapsed := time.Since(start)

	if err == nil {
		t.Fatalf("expected CallTool to time out under HardCallTimeout during retry initialize (elapsed=%v)", elapsed)
	}
	if elapsed > 650*time.Millisecond {
		t.Fatalf("CallTool waited for slow retry initialize instead of honoring 400ms HardCallTimeout: elapsed=%v", elapsed)
	}
	if elapsed < 350*time.Millisecond {
		t.Fatalf("CallTool returned too early before 400ms HardCallTimeout: elapsed=%v", elapsed)
	}
}

func TestReadResourceExceedingMaxResponseBytesDoesNotRetry(t *testing.T) {
	t.Parallel()

	const capBytes int64 = 4096
	srv := mcp.NewServer(&mcp.Implementation{Name: "ro-huge", Version: "1.0"}, nil)
	srv.AddResource(&mcp.Resource{URI: "kb://doc/huge", Name: "Huge Doc", MIMEType: "text/plain"}, func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, MIMEType: "text/plain", Text: "ok"}}}, nil
	})
	baseHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{
		JSONResponse: true,
	})

	var readPosts atomic.Int64
	payload := strings.Repeat("B", int(capBytes)+1024)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		if r.Method == http.MethodPost && strings.Contains(string(body), `"method":"resources/read"`) {
			readPosts.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			flusher, _ := w.(http.Flusher)
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":2,"result":{"contents":[{"uri":"kb://doc/huge","mimeType":"text/plain","text":"`))
			if flusher != nil {
				flusher.Flush()
			}
			_, _ = w.Write([]byte(payload))
			_, _ = w.Write([]byte(`"}]}}`))
			return
		}
		baseHandler.ServeHTTP(w, r)
	}))
	defer ts.Close()

	mgr := NewManager(ManagerOptions{
		Version:          "test",
		MaxResponseBytes: capBytes,
	})
	defer func() { _ = mgr.Close() }()

	spec := ServerSpec{ServerID: "mcp_ro_huge", ConfigVersion: 1, URL: ts.URL}
	_, err := mgr.ReadResource(context.Background(), spec, "kb://doc/huge")
	if err == nil {
		t.Fatal("expected error when ReadResource response exceeds MaxResponseBytes")
	}
	if !errors.Is(err, errors.ErrUpstream) {
		t.Fatalf("expected ErrUpstream, got %T: %v", err, err)
	}
	if !strings.Contains(err.Error(), "exceeded maximum") {
		t.Fatalf("expected size-limit error containing 'exceeded maximum', got: %v", err)
	}
	if got := readPosts.Load(); got != 1 {
		t.Fatalf("oversized ReadResource MUST NOT retry; got %d POSTs, want 1", got)
	}
}

func TestMapPostDispatchToolErrorResponseTooLargePrecedence(t *testing.T) {
	t.Parallel()

	mgr := NewManager(ManagerOptions{
		Version:          "test",
		MaxResponseBytes: 4096,
	})
	defer func() { _ = mgr.Close() }()

	redactor := NewSecretRedactor("http://127.0.0.1:8080/mcp", nil)

	t.Run("err_content_too_large_beats_slot_canceled", func(t *testing.T) {
		obs := &callObserver{}
		callErr := fmt.Errorf("reading response: %w", errors.ErrContentTooLarge.New("too large"))
		err := mgr.mapPostDispatchToolError("huge_op", redactor, obs, false, true, callErr)
		if !errors.Is(err, errors.ErrUpstream) || !IsUnknownOutcome(err) {
			t.Fatalf("expected UpstreamError with UnknownOutcome=true, got %v", err)
		}
		if !strings.Contains(err.Error(), "exceeded maximum") {
			t.Fatalf("expected exceeded maximum error, got %v", err)
		}
		if strings.Contains(err.Error(), "connection was closed") {
			t.Fatalf("did not expect connection closed error, got %v", err)
		}
	})

	t.Run("observer_flag_beats_masked_context_canceled", func(t *testing.T) {
		obs := &callObserver{}
		obs.responseTooLarge.Store(true)
		err := mgr.mapPostDispatchToolError("huge_op", redactor, obs, false, true, context.Canceled)
		if !errors.Is(err, errors.ErrUpstream) || !IsUnknownOutcome(err) {
			t.Fatalf("expected UpstreamError with UnknownOutcome=true, got %v", err)
		}
		if !strings.Contains(err.Error(), "exceeded maximum") {
			t.Fatalf("expected exceeded maximum error, got %v", err)
		}
	})

	t.Run("observer_flag_beats_masked_connection_closed_and_timeout", func(t *testing.T) {
		obs := &callObserver{}
		obs.responseTooLarge.Store(true)
		err := mgr.mapPostDispatchToolError("huge_op", redactor, obs, true, true, mcp.ErrConnectionClosed)
		if !errors.Is(err, errors.ErrUpstream) || !IsUnknownOutcome(err) {
			t.Fatalf("expected UpstreamError with UnknownOutcome=true, got %v", err)
		}
		if !strings.Contains(err.Error(), "exceeded maximum") {
			t.Fatalf("expected exceeded maximum error, got %v", err)
		}
	})

	t.Run("innocent_bystander_still_reports_connection_closed", func(t *testing.T) {
		obs := &callObserver{}
		err := mgr.mapPostDispatchToolError("other_op", redactor, obs, false, true, mcp.ErrConnectionClosed)
		if !errors.Is(err, errors.ErrUpstream) || !IsUnknownOutcome(err) {
			t.Fatalf("expected UpstreamError with UnknownOutcome=true, got %v", err)
		}
		if !strings.Contains(err.Error(), "connection was closed") {
			t.Fatalf("expected connection was closed error for innocent bystander, got %v", err)
		}
		if strings.Contains(err.Error(), "exceeded maximum") {
			t.Fatalf("innocent bystander must not report size limit error, got %v", err)
		}
	})

	t.Run("timed_out_still_beats_slot_canceled_without_size_cap", func(t *testing.T) {
		obs := &callObserver{}
		err := mgr.mapPostDispatchToolError("slow_op", redactor, obs, true, true, context.Canceled)
		if !errors.Is(err, errors.ErrUpstream) || !IsUnknownOutcome(err) {
			t.Fatalf("expected UpstreamError with UnknownOutcome=true, got %v", err)
		}
		if !strings.Contains(err.Error(), "timed out without progress") {
			t.Fatalf("expected timeout error to take precedence over slotCanceled, got %v", err)
		}
	})
}

func TestShouldRetryReadOnlyResponseTooLarge(t *testing.T) {
	t.Parallel()

	closedSlot := &serverSlot{}
	closedSlot.closed.Store(true)

	if shouldRetryReadOnly(errors.ErrContentTooLarge.New("too large"), &callObserver{}, closedSlot) {
		t.Fatal("expected shouldRetryReadOnly=false when err wraps ErrContentTooLarge")
	}

	obsFlagged := &callObserver{}
	obsFlagged.responseTooLarge.Store(true)
	obsFlagged.directSession404.Store(true)
	if shouldRetryReadOnly(mcp.ErrConnectionClosed, obsFlagged, closedSlot) {
		t.Fatal("expected shouldRetryReadOnly=false when obs.responseTooLarge is true")
	}

	if !shouldRetryReadOnly(mcp.ErrConnectionClosed, &callObserver{}, closedSlot) {
		t.Fatal("expected shouldRetryReadOnly=true for normal closed slot without responseTooLarge")
	}
}

func TestSharedSessionBystanderIsolationUnderSDKErrorPropagation(t *testing.T) {
	t.Parallel()

	const capBytes int64 = 4096
	const oversizedBytes = 5120

	srv := mcp.NewServer(&mcp.Implementation{Name: "m1-bystander", Version: "1.0"}, nil)
	srv.AddTool(&mcp.Tool{Name: "other_op", InputSchema: map[string]any{"type": "object"}}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
	})
	srv.AddTool(&mcp.Tool{Name: "huge_op", InputSchema: map[string]any{"type": "object"}}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
	})
	baseHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{
		JSONResponse: true,
	})

	otherReady := make(chan string, 1)
	hugeSessionCh := make(chan string, 1)
	testDone := make(chan struct{})
	var otherNotified atomic.Bool
	oversizedPayload := bytes.Repeat([]byte("H"), oversizedBytes)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		if r.Method == http.MethodPost {
			var reqMsg struct {
				ID     jsontext.Value `json:"id"`
				Method string         `json:"method"`
				Params struct {
					Name string `json:"name"`
				} `json:"params"`
			}
			_ = json.Unmarshal(body, &reqMsg)
			if reqMsg.Method == "tools/call" {
				sid := r.Header.Get("Mcp-Session-Id")
				switch reqMsg.Params.Name {
				case "other_op":
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					if flusher, ok := w.(http.Flusher); ok {
						flusher.Flush()
					}
					if otherNotified.CompareAndSwap(false, true) {
						otherReady <- sid
					}
					select {
					case <-r.Context().Done():
					case <-testDone:
					}
					return
				case "huge_op":
					select {
					case hugeSessionCh <- sid:
					default:
					}
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"content":[{"type":"text","text":"`, string(reqMsg.ID))
					if flusher, ok := w.(http.Flusher); ok {
						flusher.Flush()
					}
					_, _ = w.Write(oversizedPayload)
					_, _ = w.Write([]byte(`"}]}}`))
					return
				}
			}
		}
		baseHandler.ServeHTTP(w, r)
	}))
	defer func() {
		close(testDone)
		ts.Close()
	}()

	mgr := NewManager(ManagerOptions{
		Version:          "test",
		MaxResponseBytes: capBytes,
	})
	defer func() { _ = mgr.Close() }()

	spec := ServerSpec{
		ServerID:       "mcp_m1_bystander",
		ConfigVersion:  1,
		URL:            ts.URL,
		TimeoutSeconds: 30,
	}

	type callOutcome struct {
		res CallToolResult
		err error
	}
	otherCh := make(chan callOutcome, 1)
	go func() {
		res, err := mgr.CallTool(context.Background(), spec, "other_op", map[string]any{}, CallModeModel)
		otherCh <- callOutcome{res: res, err: err}
	}()

	var otherSessionID string
	select {
	case otherSessionID = <-otherReady:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for other_op to enter in-flight state")
	}
	if strings.TrimSpace(otherSessionID) == "" {
		t.Fatal("expected non-empty Mcp-Session-Id for other_op")
	}

	hugeRes, hugeErr := mgr.CallTool(context.Background(), spec, "huge_op", map[string]any{}, CallModeModel)

	var hugeSessionID string
	select {
	case hugeSessionID = <-hugeSessionCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for huge_op POST")
	}
	if strings.TrimSpace(hugeSessionID) == "" {
		t.Fatal("expected non-empty Mcp-Session-Id for huge_op")
	}
	if hugeSessionID != otherSessionID {
		t.Fatalf("expected shared session across concurrent calls, got other=%q huge=%q", otherSessionID, hugeSessionID)
	}

	var otherOut callOutcome
	select {
	case otherOut = <-otherCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for bystander other_op to finish")
	}

	if hugeErr == nil {
		t.Fatal("expected error for oversized huge_op")
	}
	if !errors.Is(hugeErr, errors.ErrUpstream) || !IsUnknownOutcome(hugeErr) || !hugeRes.UnknownOutcome {
		t.Fatalf("expected huge_op UpstreamError with UnknownOutcome=true, got res=%+v err=%v", hugeRes, hugeErr)
	}
	wantHugePrefix := `MCP tool call "huge_op" response exceeded maximum allowed size`
	if !strings.Contains(hugeErr.Error(), wantHugePrefix) {
		t.Fatalf("expected huge_op error to contain %q, got: %v", wantHugePrefix, hugeErr)
	}

	if otherOut.err == nil {
		t.Fatal("expected error for bystander other_op after shared session failure")
	}
	if !errors.Is(otherOut.err, errors.ErrUpstream) || !IsUnknownOutcome(otherOut.err) || !otherOut.res.UnknownOutcome {
		t.Fatalf("expected other_op UpstreamError with UnknownOutcome=true, got res=%+v err=%v", otherOut.res, otherOut.err)
	}
	forbiddenOtherPrefix := `MCP tool call "other_op" response exceeded maximum allowed size`
	if strings.Contains(otherOut.err.Error(), forbiddenOtherPrefix) {
		t.Fatalf("bystander other_op must not be classified as oversized, got: %v", otherOut.err)
	}
}

func TestReadResourceSSEOversizedErrorMaskedBySDK(t *testing.T) {
	t.Parallel()

	const capBytes int64 = 4096
	const oversizedBytes = 5120

	srv := mcp.NewServer(&mcp.Implementation{Name: "m2-ro-sse", Version: "1.0"}, nil)
	srv.AddResource(&mcp.Resource{URI: "kb://doc/huge-sse", Name: "Huge SSE Doc", MIMEType: "text/plain"}, func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, MIMEType: "text/plain", Text: "ok"}}}, nil
	})
	baseHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)

	var readPosts atomic.Int64
	payload := strings.Repeat("S", oversizedBytes)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		if r.Method == http.MethodPost {
			var reqMsg struct {
				ID     jsontext.Value `json:"id"`
				Method string         `json:"method"`
			}
			_ = json.Unmarshal(body, &reqMsg)
			if reqMsg.Method == "resources/read" {
				readPosts.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				flusher, _ := w.(http.Flusher)
				if flusher != nil {
					flusher.Flush()
				}
				_, _ = fmt.Fprintf(w, "data: {\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{\"contents\":[{\"uri\":\"kb://doc/huge-sse\",\"mimeType\":\"text/plain\",\"text\":\"%s\"}]}}\n\n", string(reqMsg.ID), payload)
				if flusher != nil {
					flusher.Flush()
				}
				return
			}
		}
		baseHandler.ServeHTTP(w, r)
	}))
	defer ts.Close()

	mgr := NewManager(ManagerOptions{
		Version:          "test",
		MaxResponseBytes: capBytes,
	})
	defer func() { _ = mgr.Close() }()

	spec := ServerSpec{ServerID: "mcp_ro_huge_sse", ConfigVersion: 1, URL: ts.URL}
	_, err := mgr.ReadResource(context.Background(), spec, "kb://doc/huge-sse")
	if err == nil {
		t.Fatal("expected error when SSE ReadResource response exceeds MaxResponseBytes")
	}
	if got := readPosts.Load(); got != 1 {
		t.Fatalf("oversized SSE ReadResource MUST NOT retry; got %d POSTs, want 1", got)
	}
	if !errors.Is(err, errors.ErrUpstream) || errors.Is(err, errors.ErrUnavailable) {
		t.Fatalf("expected ErrUpstream (not ErrUnavailable), got %T: %v", err, err)
	}
	if IsUnknownOutcome(err) {
		t.Fatalf("expected UnknownOutcome=false for ReadResource, got: %v", err)
	}
	if !strings.Contains(err.Error(), "exceeded maximum") {
		t.Fatalf("expected size-limit error containing 'exceeded maximum', got: %v", err)
	}
}

func TestCallToolStatefulOversizedHTTP404DoesNotRetry(t *testing.T) {
	t.Parallel()

	const capBytes int64 = 4096
	const oversizedBytes = 5120

	srv := mcp.NewServer(&mcp.Implementation{Name: "m3-404-huge", Version: "1.0"}, nil)
	srv.AddTool(&mcp.Tool{Name: "doc_write", InputSchema: map[string]any{"type": "object"}}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
	})
	baseHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)

	var callPosts atomic.Int64
	var seenSessionID atomic.Value
	oversizedBody := bytes.Repeat([]byte("4"), oversizedBytes)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		if r.Method == http.MethodPost {
			var reqMsg struct {
				Method string `json:"method"`
			}
			_ = json.Unmarshal(body, &reqMsg)
			if reqMsg.Method == "tools/call" {
				callPosts.Add(1)
				seenSessionID.Store(r.Header.Get("Mcp-Session-Id"))
				w.Header().Set("Content-Type", "text/plain; charset=utf-8")
				w.Header().Set("Content-Length", strconv.Itoa(len(oversizedBody)))
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write(oversizedBody)
				return
			}
		}
		baseHandler.ServeHTTP(w, r)
	}))
	defer ts.Close()

	mgr := NewManager(ManagerOptions{
		Version:          "test",
		MaxResponseBytes: capBytes,
	})
	defer func() { _ = mgr.Close() }()

	spec := ServerSpec{ServerID: "mcp_call_404_huge", ConfigVersion: 1, URL: ts.URL}
	res, err := mgr.CallTool(context.Background(), spec, "doc_write", map[string]any{}, CallModeModel)
	if err == nil {
		t.Fatal("expected error on oversized HTTP 404 tools/call response")
	}
	sid, _ := seenSessionID.Load().(string)
	if strings.TrimSpace(sid) == "" {
		t.Fatal("expected non-empty Mcp-Session-Id after stateful handshake")
	}
	if got := callPosts.Load(); got != 1 {
		t.Fatalf("oversized HTTP 404 CallTool MUST NOT retry; got %d POSTs, want 1", got)
	}
	if !errors.Is(err, errors.ErrUpstream) || !IsUnknownOutcome(err) || !res.UnknownOutcome {
		t.Fatalf("expected UpstreamError with UnknownOutcome=true, got res=%+v err=%v", res, err)
	}
	if !strings.Contains(err.Error(), "exceeded maximum") {
		t.Fatalf("expected size-limit error containing 'exceeded maximum', got: %v", err)
	}
}
