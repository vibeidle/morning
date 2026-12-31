package http

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	morningmcp "github.com/vibeidle/morning/internal/morning/mcp"
	"github.com/vibeidle/morning/pkg/errors"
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
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+"/mcp/compact", bytes.NewBufferString(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer admin-token")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatalf("POST /mcp/compact exceeded write deadline: %v", err)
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
