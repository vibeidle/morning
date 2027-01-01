package http

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	morningmcp "github.com/vibeidle/morning/internal/morning/mcp"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

func TestMCPEndpointClearsFixedHTTPWriteDeadline(t *testing.T) {
	t.Parallel()
	admin := auth.NewAPIKeyPrincipal(auth.APIKeyGrant{ID: "key_admin_slow", Admin: true})
	authentication, err := auth.New(baseconf.AuthConfig{CookieName: "mcp-slow-test"}, "", auth.Verifiers{
		Bearer: func(_ context.Context, token string) (*auth.Principal, error) {
			if token == "admin-token" {
				return admin, nil
			}
			return nil, errors.ErrUnauthenticated
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	svc := &Service{
		engine:  gin.New(),
		auth:    authentication,
		catalog: slowCatalogService{delay: 250 * time.Millisecond},
	}
	svc.initMCPEndpointRouter()

	ts := httptest.NewUnstartedServer(svc.engine)
	ts.Config.WriteTimeout = 80 * time.Millisecond
	ts.Start()
	t.Cleanup(ts.Close)

	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"execute","arguments":{"code":"export default () => 1"}}}`
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+"/mcp?tools=on-demand", bytes.NewBufferString(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer admin-token")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatalf("POST /mcp?tools=on-demand exceeded write deadline: %v", err)
	}
	respBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(respBody), `\"ok\":true`) {
		t.Fatalf("slow MCP call status=%d body=%s", resp.StatusCode, string(respBody))
	}
}

func TestGetMCPSkillEndpointAuthAndParity(t *testing.T) {
	t.Parallel()
	admin := auth.NewAPIKeyPrincipal(auth.APIKeyGrant{ID: "key_admin_skill", Admin: true})
	member := auth.NewAPIKeyPrincipal(auth.APIKeyGrant{ID: "key_member_skill", Admin: false})
	authentication, err := auth.New(baseconf.AuthConfig{CookieName: "mcp-skill-test"}, "", auth.Verifiers{
		Bearer: func(_ context.Context, token string) (*auth.Principal, error) {
			switch token {
			case "admin-token":
				return admin, nil
			case "member-token":
				return member, nil
			default:
				return nil, errors.ErrUnauthenticated
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	svc := &Service{engine: gin.New(), auth: authentication}
	svc.initAPIRouter()

	unauth := httptest.NewRecorder()
	svc.engine.ServeHTTP(unauth, httptest.NewRequest(http.MethodGet, "/api/v1/mcp/skill", nil))
	if unauth.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status=%d want 401", unauth.Code)
	}

	nonAdminReq := httptest.NewRequest(http.MethodGet, "/api/v1/mcp/skill", nil)
	nonAdminReq.Header.Set("Authorization", "Bearer member-token")
	nonAdmin := httptest.NewRecorder()
	svc.engine.ServeHTTP(nonAdmin, nonAdminReq)
	if nonAdmin.Code != http.StatusForbidden {
		t.Fatalf("non-admin status=%d want 403", nonAdmin.Code)
	}

	adminReq := httptest.NewRequest(http.MethodGet, "/api/v1/mcp/skill", nil)
	adminReq.Header.Set("Authorization", "Bearer admin-token")
	adminRec := httptest.NewRecorder()
	svc.engine.ServeHTTP(adminRec, adminReq)
	if adminRec.Code != http.StatusOK {
		t.Fatalf("admin status=%d body=%s", adminRec.Code, adminRec.Body.String())
	}
	if adminRec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control=%q want no-store", adminRec.Header().Get("Cache-Control"))
	}
	var payload struct {
		Code string       `json:"code"`
		Data MCPSkillResp `json:"data"`
	}
	if err := json.Unmarshal(adminRec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Code != "ok" || payload.Data.Content != morningmcp.SkillMarkdown() || strings.TrimSpace(payload.Data.Content) == "" {
		t.Fatalf("skill response mismatch: code=%q len=%d want=%d", payload.Code, len(payload.Data.Content), len(morningmcp.SkillMarkdown()))
	}
}

type blockingCancelCatalog struct {
	started  chan struct{}
	canceled chan error
}

func (c blockingCancelCatalog) Search(context.Context, model.ToolQuery) (model.ToolSearch, error) {
	return model.ToolSearch{}, nil
}

func (c blockingCancelCatalog) Call(ctx context.Context, _, _ string, _ jsontext.Value) (string, error) {
	close(c.started)
	<-ctx.Done()
	c.canceled <- ctx.Err()
	return "", ctx.Err()
}

func TestMCPEndpointsPropagateShutdownAndRequestCancellationOnLegacyProtocols(t *testing.T) {
	t.Parallel()
	admin := auth.NewAPIKeyPrincipal(auth.APIKeyGrant{ID: "key_admin_cancel", Admin: true})
	authentication, err := auth.New(baseconf.AuthConfig{CookieName: "mcp-cancel-test"}, "", auth.Verifiers{
		Bearer: func(_ context.Context, token string) (*auth.Principal, error) {
			if token == "admin-token" {
				return admin, nil
			}
			return nil, errors.ErrUnauthenticated
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		endpoint string
		version  string
	}{
		{"/mcp", "2025-06-18"},
		{"/mcp?tools=on-demand", "2025-06-18"},
		{"/mcp", "2025-03-26"},
		{"/mcp?tools=on-demand", "2025-03-26"},
	} {
		t.Run(tc.endpoint+"-"+tc.version, func(t *testing.T) {
			t.Parallel()
			cat := blockingCancelCatalog{
				started:  make(chan struct{}),
				canceled: make(chan error, 1),
			}
			svc := &Service{
				engine:  gin.New(),
				auth:    authentication,
				catalog: cat,
			}
			svc.initMCPEndpointRouter()

			reqCtx, cancelReq := context.WithCancel(t.Context())
			body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"execute","arguments":{"code":"export default () => 1"}}}`
			req := httptest.NewRequest(http.MethodPost, tc.endpoint, strings.NewReader(body)).WithContext(reqCtx)
			req.Header.Set("Authorization", "Bearer admin-token")
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			req.Header.Set("MCP-Protocol-Version", tc.version)
			rec := httptest.NewRecorder()

			handlerDone := make(chan struct{})
			go func() {
				defer close(handlerDone)
				svc.engine.ServeHTTP(rec, req)
			}()

			<-cat.started
			cancelReq()

			select {
			case err := <-cat.canceled:
				if err == nil {
					t.Fatal("expected cancellation error in tool ctx")
				}
			case <-time.After(3 * time.Second):
				t.Fatalf("%s (%s): tool ctx.Done() was not closed when request context canceled", tc.endpoint, tc.version)
			}
			select {
			case <-handlerDone:
			case <-time.After(3 * time.Second):
				t.Fatalf("%s (%s): HTTP handler did not return promptly after cancellation", tc.endpoint, tc.version)
			}
		})
	}
}

func TestMCPServeShutdownCancelsInFlightLegacyProtocolTool(t *testing.T) {
	t.Parallel()
	admin := auth.NewAPIKeyPrincipal(auth.APIKeyGrant{ID: "key_admin_shutdown", Admin: true})
	authentication, err := auth.New(baseconf.AuthConfig{CookieName: "mcp-shutdown-test"}, "", auth.Verifiers{
		Bearer: func(_ context.Context, token string) (*auth.Principal, error) {
			if token == "admin-token" {
				return admin, nil
			}
			return nil, errors.ErrUnauthenticated
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	for _, endpoint := range []string{"/mcp", "/mcp?tools=on-demand"} {
		t.Run(endpoint, func(t *testing.T) {
			t.Parallel()
			cat := blockingCancelCatalog{
				started:  make(chan struct{}),
				canceled: make(chan error, 1),
			}
			svc := &Service{
				engine:  gin.New(),
				auth:    authentication,
				catalog: cat,
			}
			svc.initMCPEndpointRouter()

			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			serveCtx, cancelServe := context.WithCancel(t.Context())
			serveDone := make(chan error, 1)
			go func() {
				serveDone <- serve(serveCtx, newServer(baseconf.HTTPConfig{ShutdownTimeoutSeconds: 1}, svc.engine, zerolog.Nop()), ln, 50*time.Millisecond, zerolog.Nop())
			}()

			reqDone := make(chan error, 1)
			httpClient := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
			go func() {
				body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"execute","arguments":{"code":"export default () => 1"}}}`
				req, reqErr := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+ln.Addr().String()+endpoint, strings.NewReader(body))
				if reqErr != nil {
					reqDone <- reqErr
					return
				}
				req.Header.Set("Authorization", "Bearer admin-token")
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Accept", "application/json, text/event-stream")
				req.Header.Set("MCP-Protocol-Version", "2025-06-18")
				resp, doErr := httpClient.Do(req)
				if doErr == nil {
					_, _ = io.Copy(io.Discard, resp.Body)
					resp.Body.Close()
				}
				reqDone <- doErr
			}()

			<-cat.started
			cancelServe()

			select {
			case err := <-cat.canceled:
				if err == nil {
					t.Fatal("expected non-nil cancellation error during serve shutdown")
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("in-flight %s (2025-06-18) tool ctx was not canceled during serve shutdown", endpoint)
			}
			select {
			case <-serveDone:
			case <-time.After(5 * time.Second):
				t.Fatalf("serve() did not exit after canceling in-flight %s request", endpoint)
			}
			select {
			case <-reqDone:
			case <-time.After(5 * time.Second):
				t.Fatalf("HTTP client call for %s did not complete after serve shutdown", endpoint)
			}
		})
	}
}

type modeDispatchCatalog struct {
	defs []agenttool.ToolDefinition
}

func (modeDispatchCatalog) Search(context.Context, model.ToolQuery) (model.ToolSearch, error) {
	return model.ToolSearch{}, nil
}
func (modeDispatchCatalog) Call(context.Context, string, string, jsontext.Value) (string, error) {
	return `{"ok":true}`, nil
}
func (c modeDispatchCatalog) BuiltinDefinitions() []agenttool.ToolDefinition { return c.defs }
func (modeDispatchCatalog) NormalizeBuiltinName(name string) string          { return name }
func (modeDispatchCatalog) BuiltinAlias(id string) (string, bool) {
	return strings.ReplaceAll(id, ".", "_"), true
}

func TestMCPSingleEndpointRoutingAndModeDispatch(t *testing.T) {
	t.Parallel()
	admin := auth.NewAPIKeyPrincipal(auth.APIKeyGrant{ID: "key_admin_mode", Admin: true})
	member := auth.NewAPIKeyPrincipal(auth.APIKeyGrant{ID: "key_member_mode", Admin: false})
	authentication, err := auth.New(baseconf.AuthConfig{CookieName: "mcp-mode-test"}, "", auth.Verifiers{
		Bearer: func(_ context.Context, token string) (*auth.Principal, error) {
			switch token {
			case "admin-token":
				return admin, nil
			case "member-token":
				return member, nil
			default:
				return nil, errors.ErrUnauthenticated
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	engine := newEngine(&xlog.Loggers{Service: zerolog.Nop()}, nil)
	svc := &Service{
		engine: engine,
		auth:   authentication,
		catalog: modeDispatchCatalog{defs: []agenttool.ToolDefinition{
			{ID: "message.search", Name: "Search messages", Description: "Search", ReadOnly: true, InputSchema: jsontext.Value(`{"type":"object"}`)},
		}},
	}
	svc.initMCPEndpointRouter()
	svc.initFallbackRouter()

	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, "/mcp", nil)
		req.Header.Set("Authorization", "Bearer admin-token")
		svc.engine.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s /mcp status=%d want 405", method, rec.Code)
		}
	}

	legacyRec := httptest.NewRecorder()
	legacyReq := httptest.NewRequest(http.MethodPost, "/mcp/compact", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	legacyReq.Header.Set("Authorization", "Bearer admin-token")
	legacyReq.Header.Set("Content-Type", "application/json")
	legacyReq.Header.Set("Accept", "application/json, text/event-stream")
	svc.engine.ServeHTTP(legacyRec, legacyReq)
	if legacyRec.Code != http.StatusNotFound {
		t.Fatalf("POST /mcp/compact status=%d want 404", legacyRec.Code)
	}

	unauthRec := httptest.NewRecorder()
	svc.engine.ServeHTTP(unauthRec, httptest.NewRequest(http.MethodPost, "/mcp?tools=on-demand", nil))
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth POST /mcp?tools=on-demand status=%d want 401", unauthRec.Code)
	}

	nonAdminRec := httptest.NewRecorder()
	nonAdminReq := httptest.NewRequest(http.MethodPost, "/mcp?tools=on-demand", nil)
	nonAdminReq.Header.Set("Authorization", "Bearer member-token")
	svc.engine.ServeHTTP(nonAdminRec, nonAdminReq)
	if nonAdminRec.Code != http.StatusForbidden {
		t.Fatalf("non-admin POST /mcp?tools=on-demand status=%d want 403", nonAdminRec.Code)
	}

	listToolNames := func(target string) []string {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		req.Header.Set("Authorization", "Bearer admin-token")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		svc.engine.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST %s status=%d body=%s", target, rec.Code, rec.Body.String())
		}
		var payload string
		for line := range strings.SplitSeq(rec.Body.String(), "\n") {
			if data, ok := strings.CutPrefix(line, "data: "); ok {
				payload = data
			}
		}
		if payload == "" {
			payload = rec.Body.String()
		}
		var resp struct {
			Result struct {
				Tools []struct {
					Name string `json:"name"`
				} `json:"tools"`
			} `json:"result"`
		}
		if err := json.Unmarshal([]byte(payload), &resp); err != nil {
			t.Fatalf("decode %s (%s): %v", target, payload, err)
		}
		names := make([]string, 0, len(resp.Result.Tools))
		for _, tool := range resp.Result.Tools {
			names = append(names, tool.Name)
		}
		slices.Sort(names)
		return names
	}

	wantFull := []string{"call", "execute", "message_search", "search"}
	wantCompact := []string{"call", "execute", "search"}
	if got := listToolNames("/mcp"); !slices.Equal(got, wantFull) {
		t.Fatalf("POST /mcp tools = %v, want %v", got, wantFull)
	}
	if got := listToolNames("/mcp?tools=on-demand"); !slices.Equal(got, wantCompact) {
		t.Fatalf("POST /mcp?tools=on-demand tools = %v, want %v", got, wantCompact)
	}
	if got := listToolNames("/mcp?tools=other"); !slices.Equal(got, wantFull) {
		t.Fatalf("POST /mcp?tools=other tools = %v, want fallback %v", got, wantFull)
	}
}
