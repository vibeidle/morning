package http

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/pendingaction"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

type paHTTPAccounts struct{}

func (paHTTPAccounts) Get(_ context.Context, subject string) (*auth.Principal, error) {
	if subject == auth.LocalAdmin {
		return &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}, nil
	}
	return nil, errors.ErrPermissionDenied
}

type paHTTPResources struct{ reg *agenttool.Registry }

func (r paHTTPResources) Tools(context.Context, model.Page) ([]model.ToolResource, error) {
	return nil, nil
}

func (r paHTTPResources) ResolveTool(_ context.Context, id base.ToolID) (agenttool.ResolvedTool, error) {
	for _, d := range r.reg.Definitions() {
		if d.ID == string(id) {
			return agenttool.ResolvedTool{
				ID: d.ID, DefinitionID: d.ID, Name: d.Name, Description: d.Description,
				InputSchema: d.InputSchema, ReadOnly: d.ReadOnly, ManagementOnly: d.ManagementOnly, TimeoutSeconds: d.TimeoutSeconds,
			}, nil
		}
	}
	return agenttool.ResolvedTool{}, base.ErrToolNotFound
}

func TestPendingActionHTTPEndpointsAndRedaction(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		reg, err := agenttool.NewRegistry(nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := reg.Register(agenttool.Entry{
			Definition: agenttool.ToolDefinition{
				ID: "webhook.manage", Name: "External Hook", Description: "Call external hook",
				ReadOnly: false, TimeoutSeconds: 10,
				InputSchema: jsontext.Value(`{"type":"object","required":["text"],"properties":{"text":{"type":"string"},"apiKey":{"type":"string"}}}`),
			},
			Execute: func(_ context.Context, _ agenttool.ResolvedTool, _ jsontext.Value) (string, error) {
				return "", errors.ErrUpstream.New("network dropped after send")
			},
		}); err != nil {
			t.Fatal(err)
		}
		cat := morningtool.NewCatalog(paHTTPAccounts{}, paHTTPResources{reg: reg}, reg, nil)
		cat.SetApprovalSecretStore(store)
		paSvc := pendingaction.New(store, paHTTPAccounts{}, cat, nil)
		cat.SetPendingActionEnqueuer(paSvc)

		runID := base.NewRunID()
		autoID := base.NewTaskID()
		bgCtx := morningtool.WithAccess(ctx, morningtool.Access{
			Subject: auth.LocalAdmin, Management: true, ExecutionID: string(runID), RunID: runID, AutomationID: autoID,
		})
		bgCtx = morningtool.WithRunPolicy(bgCtx, morningtool.RunPolicy{
			RunID: runID, AutomationID: autoID, PermissionMode: model.ChatPermissionStandard, IsBackground: true,
		})
		raw, err := cat.Call(bgCtx, "webhook.manage", "", jsontext.Value(`{"text":"hello","apiKey":"super-secret-value"}`))
		if err != nil {
			t.Fatal(err)
		}
		var enq struct {
			ActionID string `json:"action_id"`
		}
		if err := json.Unmarshal([]byte(raw), &enq); err != nil {
			t.Fatal(err)
		}

		gin.SetMode(gin.TestMode)
		router := gin.New()
		svc := &Service{pendingActions: paSvc, callTimeout: 5 * time.Second}
		api := router.Group("/api/v1", func(c *gin.Context) {
			c.Request = c.Request.WithContext(auth.WithPrincipal(c.Request.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}))
			c.Next()
		})
		svc.initPendingActionRouter(api)

		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/pending-actions/"+enq.ActionID, nil)
		router.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("GET status = %d body = %s", w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "super-secret-value") || !strings.Contains(w.Body.String(), "[REDACTED]") {
			t.Fatalf("expected secret apiKey to be redacted, got %s", w.Body.String())
		}

		w2 := httptest.NewRecorder()
		req2 := httptest.NewRequest(http.MethodPost, "/api/v1/pending-actions/"+enq.ActionID+"/decision",
			bytes.NewBufferString(`{"decision":"approve","requestID":"http-dec-1"}`))
		req2.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(w2, req2)
		if w2.Code != http.StatusOK {
			t.Fatalf("POST decision status = %d body = %s", w2.Code, w2.Body.String())
		}
		if !strings.Contains(w2.Body.String(), `"state":"uncertain"`) {
			t.Fatalf("expected uncertain state, got %s", w2.Body.String())
		}

		w3 := httptest.NewRecorder()
		req3 := httptest.NewRequest(http.MethodPost, "/api/v1/pending-actions/"+enq.ActionID+"/resolve",
			bytes.NewBufferString(`{"action":"resolve_and_recreate","requestID":"http-res-1","note":"checked"}`))
		req3.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(w3, req3)
		if w3.Code != http.StatusOK {
			t.Fatalf("POST resolve status = %d body = %s", w3.Code, w3.Body.String())
		}
		if !strings.Contains(w3.Body.String(), `"state":"resolved"`) || !strings.Contains(w3.Body.String(), `"newAction"`) {
			t.Fatalf("unexpected resolve response: %s", w3.Body.String())
		}
	})
}
