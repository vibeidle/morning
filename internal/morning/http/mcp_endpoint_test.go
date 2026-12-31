package http

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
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
