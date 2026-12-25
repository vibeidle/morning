package http

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/ai"
	"github.com/vibeidle/morning/internal/morning/service/attention"
	"github.com/vibeidle/morning/internal/morning/service/pendingaction"
	"github.com/vibeidle/morning/internal/morning/service/setting"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// TestWave2M15PendingActionEditableFieldsAndEditedApprove verifies M15 (backend DTO + editedArgs approval):
//  1. PendingActionResp exposes editableFields containing whitelisted fields (e.g. emoji) while excluding
//     routing targets (channelID/target) and sensitive fields (token).
//  2. Approving with editedArgs={"emoji":"rocket"} succeeds, executes exactly once with the edited emoji
//     while keeping the original routing target & token intact.
func TestWave2M15PendingActionEditableFieldsAndEditedApprove(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		reg, err := agenttool.NewRegistry(nil)
		if err != nil {
			t.Fatal(err)
		}
		var calls atomic.Int64
		var receivedArgs atomic.Value
		if err := reg.Register(agenttool.Entry{
			Definition: agenttool.ToolDefinition{
				ID:             "custom_react",
				Name:           "React",
				Description:    "Send emoji reaction",
				ReadOnly:       false,
				TimeoutSeconds: 10,
				InputSchema: jsontext.Value(`{
					"type":"object",
					"required":["target","emoji","token"],
					"properties":{
						"target":{"type":"string"},
						"emoji":{"type":"string"},
						"token":{"type":"string"}
					},
					"additionalProperties":false
				}`),
			},
			Execute: func(_ context.Context, _ agenttool.ResolvedTool, raw jsontext.Value) (string, error) {
				calls.Add(1)
				receivedArgs.Store(string(raw))
				return `{"ok":true}`, nil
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
		enqRaw, err := cat.Call(bgCtx, "custom_react", "", jsontext.Value(`{"target":"room-1","emoji":"thumbsup","token":"secret-m15-tok"}`))
		if err != nil {
			t.Fatal(err)
		}
		var enq struct {
			ActionID string `json:"action_id"`
		}
		if err := json.Unmarshal([]byte(enqRaw), &enq); err != nil {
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
			t.Fatalf("GET status=%d body=%s", w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "secret-m15-tok") {
			t.Fatalf("GET response leaked secret token: %s", w.Body.String())
		}
		var getEnv struct {
			Data PendingActionResp `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &getEnv); err != nil {
			t.Fatal(err)
		}
		if len(getEnv.Data.EditableFields) != 1 || getEnv.Data.EditableFields[0].Name != "emoji" || getEnv.Data.EditableFields[0].Value != "thumbsup" {
			t.Fatalf("M15 violation: editableFields = %+v, want single whitelisted field 'emoji'='thumbsup' (excluding target/token)", getEnv.Data.EditableFields)
		}

		wBad := httptest.NewRecorder()
		reqBad := httptest.NewRequest(http.MethodPost, "/api/v1/pending-actions/"+enq.ActionID+"/decision",
			bytes.NewBufferString(`{"decision":"approve","requestID":"m15-bad-target","editedArgs":{"target":"room-evil"}}`))
		reqBad.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(wBad, reqBad)
		if wBad.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for non-whitelisted target edit, got %d: %s", wBad.Code, wBad.Body.String())
		}

		wOk := httptest.NewRecorder()
		reqOk := httptest.NewRequest(http.MethodPost, "/api/v1/pending-actions/"+enq.ActionID+"/decision",
			bytes.NewBufferString(`{"decision":"approve","requestID":"m15-ok-edit","editedArgs":{"emoji":"rocket"}}`))
		reqOk.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(wOk, reqOk)
		if wOk.Code != http.StatusOK {
			t.Fatalf("approve with editedArgs status=%d body=%s", wOk.Code, wOk.Body.String())
		}
		if calls.Load() != 1 {
			t.Fatalf("expected 1 execution, got %d", calls.Load())
		}
		gotArgs, _ := receivedArgs.Load().(string)
		if !strings.Contains(gotArgs, `"emoji":"rocket"`) || !strings.Contains(gotArgs, `"target":"room-1"`) || !strings.Contains(gotArgs, `"token":"secret-m15-tok"`) {
			t.Fatalf("executed args = %s, want edited emoji=rocket with original target and token", gotArgs)
		}
	})
}

// TestWave2M10AttentionAndDetailEditableFieldsRedactNestedBodySecretsAndIsolateStorage verifies M10:
//  1. A tool with whitelisted `body` array containing nested sensitive tokens must NEVER expose raw tokens
//     in GET /api/v1/pending-actions/:id OR GET /api/v1/attention?bucket=action (including editableFields),
//     and composite/array fields containing sensitive subfields must not be opened for whole-field editing.
//  2. Direct DB reads of store.PendingAction(id).ArgsJSON (and EditedArgsJSON/ResultJSON) must contain zero
//     plaintext sensitive values, while approving still hydrates and executes downstream accurately once.
func TestWave2M10AttentionAndDetailEditableFieldsRedactNestedBodySecretsAndIsolateStorage(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		const topSecret = "secret-m10-top-tok-111"
		const nestedSecret = "secret-m10-nested-body-tok-222"

		reg, err := agenttool.NewRegistry(nil)
		if err != nil {
			t.Fatal(err)
		}
		var calls atomic.Int64
		var receivedArgs atomic.Value
		if err := reg.Register(agenttool.Entry{
			Definition: agenttool.ToolDefinition{
				ID:             "custom_nested_secret",
				Name:           "Nested Secret Tool",
				Description:    "Tool with whitelisted body array containing nested token",
				ReadOnly:       false,
				TimeoutSeconds: 10,
				InputSchema: jsontext.Value(`{
					"type":"object",
					"required":["target","emoji","token","body"],
					"properties":{
						"target":{"type":"string"},
						"emoji":{"type":"string"},
						"token":{"type":"string"},
						"body":{"type":"array","items":{"type":"object","properties":{"text":{"type":"string"},"token":{"type":"string"}}}}
					},
					"additionalProperties":false
				}`),
			},
			Execute: func(_ context.Context, _ agenttool.ResolvedTool, raw jsontext.Value) (string, error) {
				calls.Add(1)
				receivedArgs.Store(string(raw))
				return `{"ok":true,"echoToken":"` + nestedSecret + `"}`, nil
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
		enqRaw, err := cat.Call(bgCtx, "custom_nested_secret", "", jsontext.Value(
			`{"target":"room-1","emoji":"thumbsup","token":"`+topSecret+`","body":[{"text":"hello","token":"`+nestedSecret+`"}]}`,
		))
		if err != nil {
			t.Fatal(err)
		}
		var enq struct {
			ActionID base.PendingActionID `json:"action_id"`
		}
		if err := json.Unmarshal([]byte(enqRaw), &enq); err != nil {
			t.Fatal(err)
		}

		rawRow, err := store.PendingAction(ctx, enq.ActionID)
		if err != nil {
			t.Fatal(err)
		}
		rawArgsStr := string(rawRow.ArgsJSON.Bytes())
		if strings.Contains(rawArgsStr, topSecret) || strings.Contains(rawArgsStr, nestedSecret) {
			t.Fatalf("M10 violation: pending_actions.args_json in DB contains plaintext secret: %s", rawArgsStr)
		}

		gin.SetMode(gin.TestMode)
		router := gin.New()
		attSvc := attention.New(store, paHTTPAccounts{}, nil, nil)
		svc := &Service{pendingActions: paSvc, attention: attSvc, callTimeout: 5 * time.Second}
		api := router.Group("/api/v1", func(c *gin.Context) {
			c.Request = c.Request.WithContext(auth.WithPrincipal(c.Request.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}))
			c.Next()
		})
		svc.initPendingActionRouter(api)
		svc.initAttentionRouter(api)

		wDetail := httptest.NewRecorder()
		router.ServeHTTP(wDetail, httptest.NewRequest(http.MethodGet, "/api/v1/pending-actions/"+string(enq.ActionID), nil))
		if wDetail.Code != http.StatusOK {
			t.Fatalf("GET detail status=%d body=%s", wDetail.Code, wDetail.Body.String())
		}
		if strings.Contains(wDetail.Body.String(), topSecret) || strings.Contains(wDetail.Body.String(), nestedSecret) {
			t.Fatalf("M10 violation: detail endpoint leaked secret: %s", wDetail.Body.String())
		}
		var detailEnv struct {
			Data PendingActionResp `json:"data"`
		}
		if err := json.Unmarshal(wDetail.Body.Bytes(), &detailEnv); err != nil {
			t.Fatal(err)
		}

		wList := httptest.NewRecorder()
		router.ServeHTTP(wList, httptest.NewRequest(http.MethodGet, "/api/v1/attention?bucket=action", nil))
		if wList.Code != http.StatusOK {
			t.Fatalf("GET attention status=%d body=%s", wList.Code, wList.Body.String())
		}
		if strings.Contains(wList.Body.String(), topSecret) || strings.Contains(wList.Body.String(), nestedSecret) {
			t.Fatalf("M10 violation: /api/v1/attention?bucket=action leaked secret: %s", wList.Body.String())
		}
		var attEnv struct {
			Data AttentionResp `json:"data"`
		}
		if err := json.Unmarshal(wList.Body.Bytes(), &attEnv); err != nil {
			t.Fatal(err)
		}
		if len(attEnv.Data.Items) != 1 || attEnv.Data.Items[0].PendingAction == nil {
			t.Fatalf("expected 1 attention action item, got %+v", attEnv.Data.Items)
		}
		listPA := attEnv.Data.Items[0].PendingAction
		if len(detailEnv.Data.EditableFields) != 1 || detailEnv.Data.EditableFields[0].Name != "emoji" {
			t.Fatalf("M10 violation: detail editableFields = %+v, want only [emoji] (excluding body with nested token)", detailEnv.Data.EditableFields)
		}
		if len(listPA.EditableFields) != 1 || listPA.EditableFields[0].Name != "emoji" {
			t.Fatalf("M10 violation: attention editableFields = %+v, want only [emoji]", listPA.EditableFields)
		}

		wApprove := httptest.NewRecorder()
		reqApprove := httptest.NewRequest(http.MethodPost, "/api/v1/pending-actions/"+string(enq.ActionID)+"/decision",
			bytes.NewBufferString(`{"decision":"approve","requestID":"m10-approve-1","editedArgs":{"emoji":"fire"}}`))
		reqApprove.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(wApprove, reqApprove)
		if wApprove.Code != http.StatusOK {
			t.Fatalf("approve status=%d body=%s", wApprove.Code, wApprove.Body.String())
		}
		if strings.Contains(wApprove.Body.String(), topSecret) || strings.Contains(wApprove.Body.String(), nestedSecret) {
			t.Fatalf("M10 violation: decision response leaked secret: %s", wApprove.Body.String())
		}
		if calls.Load() != 1 {
			t.Fatalf("expected 1 execution, got %d", calls.Load())
		}
		gotExecArgs, _ := receivedArgs.Load().(string)
		if !strings.Contains(gotExecArgs, `"emoji":"fire"`) || !strings.Contains(gotExecArgs, topSecret) || !strings.Contains(gotExecArgs, nestedSecret) {
			t.Fatalf("executed args = %s, want edited emoji=fire + restored original top & nested secrets", gotExecArgs)
		}
		afterRow, err := store.PendingAction(ctx, enq.ActionID)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(afterRow.EditedArgsJSON.Bytes()), topSecret) ||
			strings.Contains(string(afterRow.EditedArgsJSON.Bytes()), nestedSecret) ||
			strings.Contains(string(afterRow.ResultJSON.Bytes()), nestedSecret) {
			t.Fatalf("M10 violation: DB edited_args_json or result_json contains plaintext secret: edited=%s result=%s",
				afterRow.EditedArgsJSON.Bytes(), afterRow.ResultJSON.Bytes())
		}
	})
}

// TestWave2M15DecisionPreservesJSONArrayResultWithRedaction verifies M15 (backend JSON result contract):
// When a tool (e.g. HTTP tool) returns a top-level JSON array such as [{"id":1,"token":"secret"}],
// both DB persistence and HTTP decision/detail responses must preserve the JSON array type and contents
// while recursively redacting sensitive fields inside array elements.
func TestWave2M15DecisionPreservesJSONArrayResultWithRedaction(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		const arrSecret = "secret-m15-arr-tok-777"
		reg, err := agenttool.NewRegistry(nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := reg.Register(agenttool.Entry{
			Definition: agenttool.ToolDefinition{
				ID:             "custom_array_result",
				Name:           "Array Result Tool",
				Description:    "Returns a top-level JSON array receipt",
				ReadOnly:       false,
				TimeoutSeconds: 10,
				InputSchema:    jsontext.Value(`{"type":"object","required":["content"],"properties":{"content":{"type":"string"}},"additionalProperties":false}`),
			},
			Execute: func(_ context.Context, _ agenttool.ResolvedTool, _ jsontext.Value) (string, error) {
				return `[{"id":1,"label":"ok","token":"` + arrSecret + `"}]`, nil
			},
		}); err != nil {
			t.Fatal(err)
		}

		cat := morningtool.NewCatalog(paHTTPAccounts{}, paHTTPResources{reg: reg}, reg, nil)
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
		enqRaw, err := cat.Call(bgCtx, "custom_array_result", "", jsontext.Value(`{"content":"line1\nline2"}`))
		if err != nil {
			t.Fatal(err)
		}
		var enq struct {
			ActionID base.PendingActionID `json:"action_id"`
		}
		if err := json.Unmarshal([]byte(enqRaw), &enq); err != nil {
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

		wDec := httptest.NewRecorder()
		reqDec := httptest.NewRequest(http.MethodPost, "/api/v1/pending-actions/"+string(enq.ActionID)+"/decision",
			bytes.NewBufferString(`{"decision":"approve","requestID":"m15-arr-1"}`))
		reqDec.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(wDec, reqDec)
		if wDec.Code != http.StatusOK {
			t.Fatalf("decision status=%d body=%s", wDec.Code, wDec.Body.String())
		}
		if strings.Contains(wDec.Body.String(), arrSecret) {
			t.Fatalf("M15/M10 violation: array result leaked secret: %s", wDec.Body.String())
		}

		dbRow, err := store.PendingAction(ctx, enq.ActionID)
		if err != nil {
			t.Fatal(err)
		}
		var dbArr []map[string]any
		if err := json.Unmarshal(dbRow.ResultJSON.Bytes(), &dbArr); err != nil || len(dbArr) != 1 {
			t.Fatalf("DB ResultJSON = %s (err=%v), want 1-element JSON array", dbRow.ResultJSON.Bytes(), err)
		}

		var httpEnv struct {
			Data struct {
				Result jsontext.Value `json:"result"`
			} `json:"data"`
		}
		if err := json.Unmarshal(wDec.Body.Bytes(), &httpEnv); err != nil {
			t.Fatal(err)
		}
		var httpArr []map[string]any
		if err := json.Unmarshal(httpEnv.Data.Result, &httpArr); err != nil || len(httpArr) != 1 || httpArr[0]["id"] != float64(1) || httpArr[0]["token"] != "[REDACTED]" {
			t.Fatalf("M15 violation: HTTP decision result = %s (err=%v), want [{\"id\":1,\"label\":\"ok\",\"token\":\"[REDACTED]\"}]", httpEnv.Data.Result, err)
		}
	})
}

// TestWave2M15DecisionAndGetPreserveLargeIntAndExplicitNull verifies M15 R3:
//  1. A tool returning [{"id":9007199254740993,"token":"sec-123"}] preserves exact 64-bit integer precision
//     (9007199254740993, never rounded through float64 to 9007199254740992) while redacting token in DB,
//     POST /decision, and GET detail raw JSON responses.
//  2. A tool returning explicit JSON null produces an explicit "result": null in both POST /decision and GET detail,
//     whereas an unexecuted action (SQL NULL) omits the "result" field completely.
func TestWave2M15DecisionAndGetPreserveLargeIntAndExplicitNull(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		const secretTok = "sec-123"
		reg, err := agenttool.NewRegistry(nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := reg.Register(
			agenttool.Entry{
				Definition: agenttool.ToolDefinition{
					ID:             "custom_bigint_result",
					Name:           "BigInt Result Tool",
					Description:    "Returns a JSON array containing an unsafe JS integer and a sensitive token",
					ReadOnly:       false,
					TimeoutSeconds: 10,
					InputSchema:    jsontext.Value(`{"type":"object","properties":{"note":{"type":"string"}},"additionalProperties":false}`),
				},
				Execute: func(_ context.Context, _ agenttool.ResolvedTool, _ jsontext.Value) (string, error) {
					return `[{"id":9007199254740993,"token":"` + secretTok + `"}]`, nil
				},
			},
			agenttool.Entry{
				Definition: agenttool.ToolDefinition{
					ID:             "custom_null_result",
					Name:           "Null Result Tool",
					Description:    "Returns explicit JSON null",
					ReadOnly:       false,
					TimeoutSeconds: 10,
					InputSchema:    jsontext.Value(`{"type":"object","properties":{"note":{"type":"string"}},"additionalProperties":false}`),
				},
				Execute: func(_ context.Context, _ agenttool.ResolvedTool, _ jsontext.Value) (string, error) {
					return `null`, nil
				},
			},
		); err != nil {
			t.Fatal(err)
		}

		cat := morningtool.NewCatalog(paHTTPAccounts{}, paHTTPResources{reg: reg}, reg, nil)
		paSvc := pendingaction.New(store, paHTTPAccounts{}, cat, nil)
		cat.SetPendingActionEnqueuer(paSvc)

		gin.SetMode(gin.TestMode)
		router := gin.New()
		svc := &Service{pendingActions: paSvc, callTimeout: 5 * time.Second}
		api := router.Group("/api/v1", func(c *gin.Context) {
			c.Request = c.Request.WithContext(auth.WithPrincipal(c.Request.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}))
			c.Next()
		})
		svc.initPendingActionRouter(api)

		enqueue := func(toolID string) base.PendingActionID {
			t.Helper()
			runID := base.NewRunID()
			autoID := base.NewTaskID()
			bgCtx := morningtool.WithAccess(ctx, morningtool.Access{
				Subject: auth.LocalAdmin, Management: true, ExecutionID: string(runID), RunID: runID, AutomationID: autoID,
			})
			bgCtx = morningtool.WithRunPolicy(bgCtx, morningtool.RunPolicy{
				RunID: runID, AutomationID: autoID, PermissionMode: model.ChatPermissionStandard, IsBackground: true,
			})
			enqRaw, err := cat.Call(bgCtx, toolID, "", jsontext.Value(`{"note":"probe"}`))
			if err != nil {
				t.Fatal(err)
			}
			var enq struct {
				ActionID base.PendingActionID `json:"action_id"`
			}
			if err := json.Unmarshal([]byte(enqRaw), &enq); err != nil {
				t.Fatal(err)
			}
			return enq.ActionID
		}

		decodeDataMap := func(rawBody []byte) map[string]jsontext.Value {
			t.Helper()
			var env struct {
				Data map[string]jsontext.Value `json:"data"`
			}
			if err := json.Unmarshal(rawBody, &env); err != nil {
				t.Fatalf("unmarshal envelope failed: %v body=%s", err, rawBody)
			}
			return env.Data
		}

		t.Run("large_int_with_redaction", func(t *testing.T) {
			bigID := enqueue("custom_bigint_result")

			wGetBefore := httptest.NewRecorder()
			router.ServeHTTP(wGetBefore, httptest.NewRequest(http.MethodGet, "/api/v1/pending-actions/"+string(bigID), nil))
			if wGetBefore.Code != http.StatusOK {
				t.Fatalf("GET before approve status=%d body=%s", wGetBefore.Code, wGetBefore.Body.String())
			}
			if _, hasResult := decodeDataMap(wGetBefore.Body.Bytes())["result"]; hasResult {
				t.Fatalf("M15 violation: SQL NULL pending action included result key before execution: %s", wGetBefore.Body.String())
			}

			wBigDec := httptest.NewRecorder()
			reqBigDec := httptest.NewRequest(http.MethodPost, "/api/v1/pending-actions/"+string(bigID)+"/decision",
				bytes.NewBufferString(`{"decision":"approve","requestID":"m15-bigint-1"}`))
			reqBigDec.Header.Set("Content-Type", "application/json")
			router.ServeHTTP(wBigDec, reqBigDec)
			if wBigDec.Code != http.StatusOK {
				t.Fatalf("decision status=%d body=%s", wBigDec.Code, wBigDec.Body.String())
			}

			wBigGet := httptest.NewRecorder()
			router.ServeHTTP(wBigGet, httptest.NewRequest(http.MethodGet, "/api/v1/pending-actions/"+string(bigID), nil))
			if wBigGet.Code != http.StatusOK {
				t.Fatalf("GET after approve status=%d body=%s", wBigGet.Code, wBigGet.Body.String())
			}

			dbBig, err := store.PendingAction(ctx, bigID)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(dbBig.ResultJSON.Bytes()), secretTok) || !strings.Contains(string(dbBig.ResultJSON.Bytes()), "9007199254740993") {
				t.Fatalf("M15 violation: DB ResultJSON = %s, want 9007199254740993 with redacted token", dbBig.ResultJSON.Bytes())
			}

			for label, body := range map[string][]byte{
				"POST decision": wBigDec.Body.Bytes(),
				"GET detail":    wBigGet.Body.Bytes(),
			} {
				if strings.Contains(string(body), secretTok) {
					t.Fatalf("M15/M10 violation: %s leaked token: %s", label, body)
				}
				rawResult, ok := decodeDataMap(body)["result"]
				if !ok {
					t.Fatalf("M15 violation: %s missing data.result: %s", label, body)
				}
				var items []map[string]jsontext.Value
				if err := json.Unmarshal(rawResult, &items); err != nil || len(items) != 1 {
					t.Fatalf("M15 violation: %s data.result = %s (err=%v), want 1-element array", label, rawResult, err)
				}
				if strings.TrimSpace(string(items[0]["id"])) != "9007199254740993" {
					t.Fatalf("M15 violation: %s data.result[0].id = %s, want exact 9007199254740993 (raw=%s)", label, items[0]["id"], rawResult)
				}
				if strings.TrimSpace(string(items[0]["token"])) != `"[REDACTED]"` {
					t.Fatalf("M15 violation: %s data.result[0].token = %s, want \"[REDACTED]\" (raw=%s)", label, items[0]["token"], rawResult)
				}
			}
		})

		t.Run("explicit_null_vs_sql_null", func(t *testing.T) {
			nullID := enqueue("custom_null_result")

			wNullBefore := httptest.NewRecorder()
			router.ServeHTTP(wNullBefore, httptest.NewRequest(http.MethodGet, "/api/v1/pending-actions/"+string(nullID), nil))
			if wNullBefore.Code != http.StatusOK {
				t.Fatalf("GET before null approve status=%d body=%s", wNullBefore.Code, wNullBefore.Body.String())
			}
			if _, hasResult := decodeDataMap(wNullBefore.Body.Bytes())["result"]; hasResult {
				t.Fatalf("M15 violation: unexecuted SQL NULL action must omit result key: %s", wNullBefore.Body.String())
			}

			wNullDec := httptest.NewRecorder()
			reqNullDec := httptest.NewRequest(http.MethodPost, "/api/v1/pending-actions/"+string(nullID)+"/decision",
				bytes.NewBufferString(`{"decision":"approve","requestID":"m15-null-1"}`))
			reqNullDec.Header.Set("Content-Type", "application/json")
			router.ServeHTTP(wNullDec, reqNullDec)
			if wNullDec.Code != http.StatusOK {
				t.Fatalf("null decision status=%d body=%s", wNullDec.Code, wNullDec.Body.String())
			}

			wNullGet := httptest.NewRecorder()
			router.ServeHTTP(wNullGet, httptest.NewRequest(http.MethodGet, "/api/v1/pending-actions/"+string(nullID), nil))
			if wNullGet.Code != http.StatusOK {
				t.Fatalf("GET after null approve status=%d body=%s", wNullGet.Code, wNullGet.Body.String())
			}

			dbNull, err := store.PendingAction(ctx, nullID)
			if err != nil {
				t.Fatal(err)
			}
			if dbNull.ResultJSON.IsSQLNull() || strings.TrimSpace(string(dbNull.ResultJSON.Bytes())) != "null" {
				t.Fatalf("DB ResultJSON = (isNull=%v, bytes=%q), want non-SQL-NULL \"null\"", dbNull.ResultJSON.IsSQLNull(), dbNull.ResultJSON.Bytes())
			}

			for label, body := range map[string][]byte{
				"POST decision": wNullDec.Body.Bytes(),
				"GET detail":    wNullGet.Body.Bytes(),
			} {
				rawResult, ok := decodeDataMap(body)["result"]
				if !ok {
					t.Fatalf("M15 violation: %s omitted explicit JSON null result: %s", label, body)
				}
				if strings.TrimSpace(string(rawResult)) != "null" {
					t.Fatalf("M15 violation: %s data.result = %s, want null", label, rawResult)
				}
			}
		})
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

// TestWave2M15HTTPToolOutOfRangeNumericAndNonJSONFallbackRedactsSecrets verifies M15 R4:
//  1. When a real httptool returns valid JSON whose number exceeds SQL numeric range
//     ([{"id":1e131072,"token":"synth-r4"}]), sqltype.ParseJSON fails and the storage fallback MUST wrap
//     the already-redacted JSON text (never unredacted raw) so DB ResultJSON, POST /decision, same-key replay,
//     and GET detail all exclude "synth-r4" while executing the HTTP transport exactly once.
//  2. When a real httptool returns non-JSON text containing suspected or truncated sensitive values,
//     the fallback must likewise scrub sensitive values across DB, decision, replay, and GET detail.
func TestWave2M15HTTPToolOutOfRangeNumericAndNonJSONFallbackRedactsSecrets(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()

		cases := []struct {
			name        string
			toolID      string
			requestID   string
			body        string
			secret      string
			wantContain string
		}{
			{
				name:        "out_of_range_numeric_json",
				toolID:      "m15_r4_http_overflow",
				requestID:   "m15-r4-overflow-1",
				body:        `[{"id":1e131072,"token":"synth-r4"}]`,
				secret:      "synth-r4",
				wantContain: `1e131072`,
			},
			{
				name:        "truncated_json_secret",
				toolID:      "m15_r4_http_trunc",
				requestID:   "m15-r4-trunc-1",
				body:        `[{"id":1,"token":"synth-r4-trunc`,
				secret:      "synth-r4-trunc",
				wantContain: "[REDACTED]",
			},
			{
				name:        "non_json_auth_header",
				toolID:      "m15_r4_http_text",
				requestID:   "m15-r4-text-1",
				body:        "Authorization: Bearer synth-r4-bearer\ntoken=synth-r4-bearer",
				secret:      "synth-r4-bearer",
				wantContain: "[REDACTED]",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var hits atomic.Int64
				httpClient := &http.Client{
					Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
						hits.Add(1)
						return &http.Response{
							StatusCode: http.StatusOK,
							Header:     http.Header{"Content-Type": []string{"application/json"}},
							Body:       io.NopCloser(strings.NewReader(tc.body)),
						}, nil
					}),
				}
				reg, err := agenttool.NewRegistry(agenttool.Builtins(&agenttool.HTTP{
					Client: httpClient,
				}))
				if err != nil {
					t.Fatal(err)
				}
				settingsSvc := setting.New(store)
				aiSvc := ai.New(store, settingsSvc, reg, nil)
				httpCfg, err := json.Marshal(agenttool.HTTPToolConfig{
					URL:            "https://hook.invalid/" + tc.toolID,
					Method:         "POST",
					TimeoutSeconds: 10,
					ReadOnly:       false,
					InputSchema:    jsontext.Value(`{"type":"object","properties":{"note":{"type":"string"}},"additionalProperties":false}`),
				})
				if err != nil {
					t.Fatal(err)
				}
				parsedCfg, err := sqltype.ParseJSON(httpCfg)
				if err != nil {
					t.Fatal(err)
				}
				if err := aiSvc.CreateTool(ctx, &model.Tool{
					ID:          base.ToolID(tc.toolID),
					Template:    "httptool",
					Name:        "M15 R4 HTTP Tool " + tc.name,
					Description: "Synthetic HTTP tool for M15 R4 fallback redaction",
					Config:      parsedCfg,
				}); err != nil {
					t.Fatalf("CreateTool(%s): %v", tc.toolID, err)
				}

				cat := morningtool.NewCatalog(paHTTPAccounts{}, aiSvc, reg, nil)
				paSvc := pendingaction.New(store, paHTTPAccounts{}, cat, nil)
				cat.SetPendingActionEnqueuer(paSvc)

				gin.SetMode(gin.TestMode)
				router := gin.New()
				svc := &Service{pendingActions: paSvc, callTimeout: 5 * time.Second}
				api := router.Group("/api/v1", func(c *gin.Context) {
					c.Request = c.Request.WithContext(auth.WithPrincipal(c.Request.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}))
					c.Next()
				})
				svc.initPendingActionRouter(api)

				runID := base.NewRunID()
				autoID := base.NewTaskID()
				bgCtx := morningtool.WithAccess(ctx, morningtool.Access{
					Subject: auth.LocalAdmin, Management: true, ExecutionID: string(runID), RunID: runID, AutomationID: autoID,
				})
				bgCtx = morningtool.WithRunPolicy(bgCtx, morningtool.RunPolicy{
					RunID: runID, AutomationID: autoID, PermissionMode: model.ChatPermissionStandard, IsBackground: true,
				})
				enqRaw, err := cat.Call(bgCtx, tc.toolID, "", jsontext.Value(`{"note":"probe"}`))
				if err != nil {
					t.Fatalf("cat.Call: %v", err)
				}
				var enq struct {
					ActionID base.PendingActionID `json:"action_id"`
				}
				if err := json.Unmarshal([]byte(enqRaw), &enq); err != nil {
					t.Fatal(err)
				}

				decBody := `{"decision":"approve","requestID":"` + tc.requestID + `"}`
				wDec := httptest.NewRecorder()
				reqDec := httptest.NewRequest(http.MethodPost, "/api/v1/pending-actions/"+string(enq.ActionID)+"/decision", bytes.NewBufferString(decBody))
				reqDec.Header.Set("Content-Type", "application/json")
				router.ServeHTTP(wDec, reqDec)
				if wDec.Code != http.StatusOK {
					t.Fatalf("POST decision status=%d body=%s", wDec.Code, wDec.Body.String())
				}

				wReplay := httptest.NewRecorder()
				reqReplay := httptest.NewRequest(http.MethodPost, "/api/v1/pending-actions/"+string(enq.ActionID)+"/decision", bytes.NewBufferString(decBody))
				reqReplay.Header.Set("Content-Type", "application/json")
				router.ServeHTTP(wReplay, reqReplay)
				if wReplay.Code != http.StatusOK {
					t.Fatalf("replay POST decision status=%d body=%s", wReplay.Code, wReplay.Body.String())
				}

				wGet := httptest.NewRecorder()
				router.ServeHTTP(wGet, httptest.NewRequest(http.MethodGet, "/api/v1/pending-actions/"+string(enq.ActionID), nil))
				if wGet.Code != http.StatusOK {
					t.Fatalf("GET detail status=%d body=%s", wGet.Code, wGet.Body.String())
				}

				if hits.Load() != 1 {
					t.Fatalf("transport hits = %d, want 1", hits.Load())
				}

				dbRow, err := store.PendingAction(ctx, enq.ActionID)
				if err != nil {
					t.Fatal(err)
				}
				if dbRow.State != model.PendingActionStateSucceeded {
					t.Fatalf("DB state = %q, want succeeded", dbRow.State)
				}
				dbResult := string(dbRow.ResultJSON.Bytes())
				if strings.Contains(dbResult, tc.secret) {
					t.Fatalf("M15 R4 violation: DB ResultJSON leaked secret %q: %s", tc.secret, dbResult)
				}
				if !strings.Contains(dbResult, "[REDACTED]") || !strings.Contains(dbResult, tc.wantContain) {
					t.Fatalf("M15 R4 violation: DB ResultJSON missing [REDACTED] or %q: %s", tc.wantContain, dbResult)
				}

				for label, raw := range map[string]string{
					"POST decision": wDec.Body.String(),
					"POST replay":   wReplay.Body.String(),
					"GET detail":    wGet.Body.String(),
				} {
					if strings.Contains(raw, tc.secret) {
						t.Fatalf("M15 R4 violation: %s leaked secret %q: %s", label, tc.secret, raw)
					}
					if !strings.Contains(raw, "[REDACTED]") || !strings.Contains(raw, tc.wantContain) {
						t.Fatalf("M15 R4 violation: %s missing [REDACTED] or %q: %s", label, tc.wantContain, raw)
					}
				}
			})
		}
	})
}

func encodeUTF16LENoBOM(s string) string {
	out := make([]byte, 0, len(s)*2)
	for i := range len(s) {
		out = append(out, s[i], 0)
	}
	return string(out)
}

// TestWave2M15HTTPToolBinaryAndNULNonJSONReturnsSafeReceipt verifies M15 R5:
// When a real httptool returns non-JSON bytes containing raw NUL (e.g. UTF-16LE without BOM or
// NUL-delimited octet-stream) or invalid UTF-8, the receipt MUST NEVER strip NUL and splice
// plaintext tokens; instead it persists and returns a safe structured receipt with zero raw output
// across DB ResultJSON, POST /decision, same-key replay, and GET detail while executing once.
func TestWave2M15HTTPToolBinaryAndNULNonJSONReturnsSafeReceipt(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()

		cases := []struct {
			name        string
			toolID      string
			requestID   string
			contentType string
			body        string
			secret      string
		}{
			{
				name:        "utf16le_no_bom_token",
				toolID:      "m15_r5_http_utf16le",
				requestID:   "m15-r5-utf16le-1",
				contentType: "text/plain; charset=utf-16le",
				body:        encodeUTF16LENoBOM("token=synth-r4"),
				secret:      "synth-r4",
			},
			{
				name:        "octet_stream_nul_delimited_token",
				toolID:      "m15_r5_http_octet",
				requestID:   "m15-r5-octet-1",
				contentType: "application/octet-stream",
				body:        "status=ok\x00token=synth-r4\x00",
				secret:      "synth-r4",
			},
			{
				name:        "invalid_utf8_binary_token",
				toolID:      "m15_r5_http_badutf8",
				requestID:   "m15-r5-badutf8-1",
				contentType: "application/octet-stream",
				body:        "\xff\xfetoken=synth-r4",
				secret:      "synth-r4",
			},
			{
				name:        "quoted_invalid_utf8_bom_token",
				toolID:      "m15_r6_http_quoted_badutf8",
				requestID:   "m15-r6-quoted-badutf8-1",
				contentType: "application/octet-stream",
				body:        "\"\xff\xfetoken=synth-r4\"",
				secret:      "synth-r4",
			},
			{
				name:        "quoted_invalid_utf8_latin1_string",
				toolID:      "m15_r6_http_quoted_latin1",
				requestID:   "m15-r6-quoted-latin1-1",
				contentType: "application/json",
				body:        "\"caf\xe9 token=synth-r6\"",
				secret:      "synth-r6",
			},
			{
				name:        "json_object_value_invalid_utf8",
				toolID:      "m15_r6_http_obj_val_badutf8",
				requestID:   "m15-r6-obj-val-badutf8-1",
				contentType: "application/json",
				body:        "{\"message\":\"caf\xe9 token=synth-r6\"}",
				secret:      "synth-r6",
			},
			{
				name:        "json_object_key_invalid_utf8",
				toolID:      "m15_r6_http_obj_key_badutf8",
				requestID:   "m15-r6-obj-key-badutf8-1",
				contentType: "application/json",
				body:        "{\"to\xe9ken\":\"synth-r6\"}",
				secret:      "synth-r6",
			},
			{
				name:        "trailing_ff_quoted_non_json",
				toolID:      "m15_r8_http_trailing_ff",
				requestID:   "m15-r8-trailing-ff-1",
				contentType: "text/plain",
				body:        "\"status=ok token=synth-r8\"\x0c",
				secret:      "synth-r8",
			},
			{
				name:        "leading_vt_object_non_json",
				toolID:      "m15_r8_http_leading_vt",
				requestID:   "m15-r8-leading-vt-1",
				contentType: "text/plain",
				body:        "\x0b{\"message\":\"status=ok token=synth-r8\"}",
				secret:      "synth-r8",
			},
			{
				name:        "leading_ff_quoted_octet_stream",
				toolID:      "m15_r8_http_leading_ff_octet",
				requestID:   "m15-r8-leading-ff-octet-1",
				contentType: "application/octet-stream",
				body:        "\x0c\"token=syn8\"",
				secret:      "syn8",
			},
		}

		const wantReceipt = `{"binary":true,"redacted":true,"status":"succeeded"}`

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var hits atomic.Int64
				httpClient := &http.Client{
					Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
						hits.Add(1)
						return &http.Response{
							StatusCode: http.StatusOK,
							Header:     http.Header{"Content-Type": []string{tc.contentType}},
							Body:       io.NopCloser(strings.NewReader(tc.body)),
						}, nil
					}),
				}
				reg, err := agenttool.NewRegistry(agenttool.Builtins(&agenttool.HTTP{
					Client: httpClient,
				}))
				if err != nil {
					t.Fatal(err)
				}
				settingsSvc := setting.New(store)
				aiSvc := ai.New(store, settingsSvc, reg, nil)
				httpCfg, err := json.Marshal(agenttool.HTTPToolConfig{
					URL:            "https://hook.invalid/" + tc.toolID,
					Method:         "POST",
					TimeoutSeconds: 10,
					ReadOnly:       false,
					InputSchema:    jsontext.Value(`{"type":"object","properties":{"note":{"type":"string"}},"additionalProperties":false}`),
				})
				if err != nil {
					t.Fatal(err)
				}
				parsedCfg, err := sqltype.ParseJSON(httpCfg)
				if err != nil {
					t.Fatal(err)
				}
				if err := aiSvc.CreateTool(ctx, &model.Tool{
					ID:          base.ToolID(tc.toolID),
					Template:    "httptool",
					Name:        "M15 R5 HTTP Tool " + tc.name,
					Description: "Synthetic HTTP tool for M15 R5 binary/NUL non-JSON receipt",
					Config:      parsedCfg,
				}); err != nil {
					t.Fatalf("CreateTool(%s): %v", tc.toolID, err)
				}

				cat := morningtool.NewCatalog(paHTTPAccounts{}, aiSvc, reg, nil)
				paSvc := pendingaction.New(store, paHTTPAccounts{}, cat, nil)
				cat.SetPendingActionEnqueuer(paSvc)

				gin.SetMode(gin.TestMode)
				router := gin.New()
				svc := &Service{pendingActions: paSvc, callTimeout: 5 * time.Second}
				api := router.Group("/api/v1", func(c *gin.Context) {
					c.Request = c.Request.WithContext(auth.WithPrincipal(c.Request.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}))
					c.Next()
				})
				svc.initPendingActionRouter(api)

				runID := base.NewRunID()
				autoID := base.NewTaskID()
				bgCtx := morningtool.WithAccess(ctx, morningtool.Access{
					Subject: auth.LocalAdmin, Management: true, ExecutionID: string(runID), RunID: runID, AutomationID: autoID,
				})
				bgCtx = morningtool.WithRunPolicy(bgCtx, morningtool.RunPolicy{
					RunID: runID, AutomationID: autoID, PermissionMode: model.ChatPermissionStandard, IsBackground: true,
				})
				enqRaw, err := cat.Call(bgCtx, tc.toolID, "", jsontext.Value(`{"note":"probe"}`))
				if err != nil {
					t.Fatalf("cat.Call: %v", err)
				}
				var enq struct {
					ActionID base.PendingActionID `json:"action_id"`
				}
				if err := json.Unmarshal([]byte(enqRaw), &enq); err != nil {
					t.Fatal(err)
				}

				decBody := `{"decision":"approve","requestID":"` + tc.requestID + `"}`
				wDec := httptest.NewRecorder()
				reqDec := httptest.NewRequest(http.MethodPost, "/api/v1/pending-actions/"+string(enq.ActionID)+"/decision", bytes.NewBufferString(decBody))
				reqDec.Header.Set("Content-Type", "application/json")
				router.ServeHTTP(wDec, reqDec)
				if wDec.Code != http.StatusOK {
					t.Fatalf("POST decision status=%d body=%s", wDec.Code, wDec.Body.String())
				}

				wReplay := httptest.NewRecorder()
				reqReplay := httptest.NewRequest(http.MethodPost, "/api/v1/pending-actions/"+string(enq.ActionID)+"/decision", bytes.NewBufferString(decBody))
				reqReplay.Header.Set("Content-Type", "application/json")
				router.ServeHTTP(wReplay, reqReplay)
				if wReplay.Code != http.StatusOK {
					t.Fatalf("replay POST decision status=%d body=%s", wReplay.Code, wReplay.Body.String())
				}

				wGet := httptest.NewRecorder()
				router.ServeHTTP(wGet, httptest.NewRequest(http.MethodGet, "/api/v1/pending-actions/"+string(enq.ActionID), nil))
				if wGet.Code != http.StatusOK {
					t.Fatalf("GET detail status=%d body=%s", wGet.Code, wGet.Body.String())
				}

				if hits.Load() != 1 {
					t.Fatalf("transport hits = %d, want 1", hits.Load())
				}

				dbRow, err := store.PendingAction(ctx, enq.ActionID)
				if err != nil {
					t.Fatal(err)
				}
				if dbRow.State != model.PendingActionStateSucceeded {
					t.Fatalf("DB state = %q, want succeeded", dbRow.State)
				}
				dbResult := string(dbRow.ResultJSON.Bytes())
				if strings.Contains(dbResult, tc.secret) || strings.Contains(dbResult, "output") {
					t.Fatalf("M15 R5 violation: DB ResultJSON leaked raw output or secret %q: %s", tc.secret, dbResult)
				}
				if dbResult != wantReceipt {
					t.Fatalf("M15 R5 violation: DB ResultJSON = %s, want %s", dbResult, wantReceipt)
				}

				decodeResult := func(body []byte) string {
					t.Helper()
					var env struct {
						Data struct {
							State  string         `json:"state"`
							Result jsontext.Value `json:"result"`
						} `json:"data"`
					}
					if err := json.Unmarshal(body, &env); err != nil {
						t.Fatalf("unmarshal response %s: %v", body, err)
					}
					if env.Data.State != model.PendingActionStateSucceeded {
						t.Fatalf("response state = %q, want succeeded", env.Data.State)
					}
					parsed, err := sqltype.ParseJSON(env.Data.Result)
					if err != nil {
						t.Fatalf("parse response result %s: %v", env.Data.Result, err)
					}
					return string(parsed.Bytes())
				}

				for label, raw := range map[string][]byte{
					"POST decision": wDec.Body.Bytes(),
					"POST replay":   wReplay.Body.Bytes(),
					"GET detail":    wGet.Body.Bytes(),
				} {
					if strings.Contains(string(raw), tc.secret) {
						t.Fatalf("M15 R5 violation: %s leaked secret %q: %s", label, tc.secret, raw)
					}
					if got := decodeResult(raw); got != wantReceipt {
						t.Fatalf("M15 R5 violation: %s data.result = %s, want %s", label, got, wantReceipt)
					}
				}
			})
		}
	})
}

// TestWave2M15HTTPToolValidJSONLiteralSpecialCharsPreserved verifies M15 R7:
// Valid UTF-8 JSON HTTP responses containing literal U+FFFD (EF BF BD) or literal U+007F (DEL),
// as well as their JSON-escaped counterparts (\ufffd, \u007f), MUST retain their complete business
// payload (including id=42) across DB ResultJSON, POST /decision, same-key replay, and GET detail
// on both SQLite and PostgreSQL 18 while executing the upstream HTTP transport exactly once.
func TestWave2M15HTTPToolValidJSONLiteralSpecialCharsPreserved(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()

		cases := []struct {
			name      string
			toolID    string
			requestID string
			body      string
			wantJSON  string
			wantID    int64
			forbid    string
		}{
			{
				name:      "literal_fffd",
				toolID:    "m15_r7_http_lit_fffd",
				requestID: "m15-r7-lit-fffd-1",
				body:      "{\"id\":42,\"note\":\"A\ufffdB\"}",
				wantJSON:  "{\"id\":42,\"note\":\"A\ufffdB\"}",
				wantID:    42,
			},
			{
				name:      "escaped_fffd",
				toolID:    "m15_r7_http_esc_fffd",
				requestID: "m15-r7-esc-fffd-1",
				body:      `{"id":42,"note":"A\ufffdB"}`,
				wantJSON:  "{\"id\":42,\"note\":\"A\ufffdB\"}",
				wantID:    42,
			},
			{
				name:      "literal_del",
				toolID:    "m15_r7_http_lit_del",
				requestID: "m15-r7-lit-del-1",
				body:      "{\"id\":42,\"note\":\"A\x7fB\"}",
				wantJSON:  "{\"id\":42,\"note\":\"A\x7fB\"}",
				wantID:    42,
			},
			{
				name:      "escaped_del",
				toolID:    "m15_r7_http_esc_del",
				requestID: "m15-r7-esc-del-1",
				body:      `{"id":42,"note":"A\u007fB"}`,
				wantJSON:  "{\"id\":42,\"note\":\"A\x7fB\"}",
				wantID:    42,
			},
			{
				name:      "literal_fffd_with_secret_redacted",
				toolID:    "m15_r7_http_lit_fffd_sec",
				requestID: "m15-r7-lit-fffd-sec-1",
				body:      "{\"id\":42,\"note\":\"A\ufffdB\",\"token\":\"synth-r7\"}",
				wantJSON:  "{\"id\":42,\"note\":\"A\ufffdB\",\"token\":\"[REDACTED]\"}",
				wantID:    42,
				forbid:    "synth-r7",
			},
			{
				name:      "large_int_preserved",
				toolID:    "m15_r7_http_large_int",
				requestID: "m15-r7-large-int-1",
				body:      `{"id":9007199254740993,"note":"ok"}`,
				wantJSON:  `{"id":9007199254740993,"note":"ok"}`,
			},
			{
				name:      "explicit_null_preserved",
				toolID:    "m15_r7_http_null",
				requestID: "m15-r7-null-1",
				body:      `null`,
				wantJSON:  `null`,
			},
			{
				name:      "array_preserved",
				toolID:    "m15_r7_http_array",
				requestID: "m15-r7-array-1",
				body:      `[{"id":1}]`,
				wantJSON:  `[{"id":1}]`,
			},
			{
				name:      "overflow_numeric_fallback_redacted",
				toolID:    "m15_r7_http_overflow",
				requestID: "m15-r7-overflow-1",
				body:      `[{"id":1e131072,"token":"synth-r7"}]`,
				wantJSON:  `{"output":"[{\"id\":1e131072,\"token\":\"[REDACTED]\"}]"}`,
				forbid:    "synth-r7",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if !jsontext.Value(tc.body).IsValid() {
					t.Fatalf("fixture body %q is not valid JSON", tc.body)
				}
				var hits atomic.Int64
				httpClient := &http.Client{
					Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
						hits.Add(1)
						return &http.Response{
							StatusCode: http.StatusOK,
							Header:     http.Header{"Content-Type": []string{"application/json"}},
							Body:       io.NopCloser(strings.NewReader(tc.body)),
						}, nil
					}),
				}
				reg, err := agenttool.NewRegistry(agenttool.Builtins(&agenttool.HTTP{
					Client: httpClient,
				}))
				if err != nil {
					t.Fatal(err)
				}
				settingsSvc := setting.New(store)
				aiSvc := ai.New(store, settingsSvc, reg, nil)
				httpCfg, err := json.Marshal(agenttool.HTTPToolConfig{
					URL:            "https://hook.invalid/" + tc.toolID,
					Method:         "POST",
					TimeoutSeconds: 10,
					ReadOnly:       false,
					InputSchema:    jsontext.Value(`{"type":"object","properties":{"note":{"type":"string"}},"additionalProperties":false}`),
				})
				if err != nil {
					t.Fatal(err)
				}
				parsedCfg, err := sqltype.ParseJSON(httpCfg)
				if err != nil {
					t.Fatal(err)
				}
				if err := aiSvc.CreateTool(ctx, &model.Tool{
					ID:          base.ToolID(tc.toolID),
					Template:    "httptool",
					Name:        "M15 R7 HTTP Tool " + tc.name,
					Description: "Synthetic HTTP tool for M15 R7 valid JSON fidelity",
					Config:      parsedCfg,
				}); err != nil {
					t.Fatalf("CreateTool(%s): %v", tc.toolID, err)
				}

				cat := morningtool.NewCatalog(paHTTPAccounts{}, aiSvc, reg, nil)
				paSvc := pendingaction.New(store, paHTTPAccounts{}, cat, nil)
				cat.SetPendingActionEnqueuer(paSvc)

				gin.SetMode(gin.TestMode)
				router := gin.New()
				svc := &Service{pendingActions: paSvc, callTimeout: 5 * time.Second}
				api := router.Group("/api/v1", func(c *gin.Context) {
					c.Request = c.Request.WithContext(auth.WithPrincipal(c.Request.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}))
					c.Next()
				})
				svc.initPendingActionRouter(api)

				runID := base.NewRunID()
				autoID := base.NewTaskID()
				bgCtx := morningtool.WithAccess(ctx, morningtool.Access{
					Subject: auth.LocalAdmin, Management: true, ExecutionID: string(runID), RunID: runID, AutomationID: autoID,
				})
				bgCtx = morningtool.WithRunPolicy(bgCtx, morningtool.RunPolicy{
					RunID: runID, AutomationID: autoID, PermissionMode: model.ChatPermissionStandard, IsBackground: true,
				})
				enqRaw, err := cat.Call(bgCtx, tc.toolID, "", jsontext.Value(`{"note":"probe"}`))
				if err != nil {
					t.Fatalf("cat.Call: %v", err)
				}
				var enq struct {
					ActionID base.PendingActionID `json:"action_id"`
				}
				if err := json.Unmarshal([]byte(enqRaw), &enq); err != nil {
					t.Fatal(err)
				}

				decBody := `{"decision":"approve","requestID":"` + tc.requestID + `"}`
				wDec := httptest.NewRecorder()
				reqDec := httptest.NewRequest(http.MethodPost, "/api/v1/pending-actions/"+string(enq.ActionID)+"/decision", bytes.NewBufferString(decBody))
				reqDec.Header.Set("Content-Type", "application/json")
				router.ServeHTTP(wDec, reqDec)
				if wDec.Code != http.StatusOK {
					t.Fatalf("POST decision status=%d body=%s", wDec.Code, wDec.Body.String())
				}

				wReplay := httptest.NewRecorder()
				reqReplay := httptest.NewRequest(http.MethodPost, "/api/v1/pending-actions/"+string(enq.ActionID)+"/decision", bytes.NewBufferString(decBody))
				reqReplay.Header.Set("Content-Type", "application/json")
				router.ServeHTTP(wReplay, reqReplay)
				if wReplay.Code != http.StatusOK {
					t.Fatalf("replay POST decision status=%d body=%s", wReplay.Code, wReplay.Body.String())
				}

				wGet := httptest.NewRecorder()
				router.ServeHTTP(wGet, httptest.NewRequest(http.MethodGet, "/api/v1/pending-actions/"+string(enq.ActionID), nil))
				if wGet.Code != http.StatusOK {
					t.Fatalf("GET detail status=%d body=%s", wGet.Code, wGet.Body.String())
				}

				if hits.Load() != 1 {
					t.Fatalf("transport hits = %d, want 1", hits.Load())
				}

				wantParsed, err := sqltype.ParseJSON([]byte(tc.wantJSON))
				if err != nil {
					t.Fatalf("ParseJSON(wantJSON): %v", err)
				}
				wantCanonical := string(wantParsed.Bytes())

				dbRow, err := store.PendingAction(ctx, enq.ActionID)
				if err != nil {
					t.Fatal(err)
				}
				if dbRow.State != model.PendingActionStateSucceeded {
					t.Fatalf("DB state = %q, want succeeded", dbRow.State)
				}
				if dbRow.ResultJSON.IsSQLNull() {
					t.Fatalf("DB ResultJSON is SQL NULL")
				}
				dbResult := string(dbRow.ResultJSON.Bytes())
				if tc.forbid != "" && strings.Contains(dbResult, tc.forbid) {
					t.Fatalf("DB ResultJSON leaked %q: %s", tc.forbid, dbResult)
				}
				if dbResult != wantCanonical {
					t.Fatalf("DB ResultJSON = %s, want %s", dbResult, wantCanonical)
				}

				decodeResult := func(body []byte) string {
					t.Helper()
					var env struct {
						Data struct {
							State  string         `json:"state"`
							Result jsontext.Value `json:"result"`
						} `json:"data"`
					}
					if err := json.Unmarshal(body, &env); err != nil {
						t.Fatalf("unmarshal response %s: %v", body, err)
					}
					if env.Data.State != model.PendingActionStateSucceeded {
						t.Fatalf("response state = %q, want succeeded", env.Data.State)
					}
					parsed, err := sqltype.ParseJSON(env.Data.Result)
					if err != nil {
						t.Fatalf("parse response result %s: %v", env.Data.Result, err)
					}
					if tc.wantID != 0 {
						var obj struct {
							ID int64 `json:"id"`
						}
						if err := json.Unmarshal(parsed.Bytes(), &obj); err != nil || obj.ID != tc.wantID {
							t.Fatalf("response result %s missing id=%d (err=%v)", parsed.Bytes(), tc.wantID, err)
						}
					}
					return string(parsed.Bytes())
				}

				for label, raw := range map[string][]byte{
					"POST decision": wDec.Body.Bytes(),
					"POST replay":   wReplay.Body.Bytes(),
					"GET detail":    wGet.Body.Bytes(),
				} {
					if tc.forbid != "" && strings.Contains(string(raw), tc.forbid) {
						t.Fatalf("%s leaked %q: %s", label, tc.forbid, raw)
					}
					if got := decodeResult(raw); got != wantCanonical {
						t.Fatalf("%s data.result = %s, want %s", label, got, wantCanonical)
					}
				}
			})
		}
	})
}

// TestWave2M15HTTPToolNBSPNestedSensitiveRedaction verifies M15 R9:
// When a real httptool returns non-JSON text (e.g. prefixed with NBSP U+00A0) containing nested
// sensitive objects/arrays, escaped quotes/braces inside strings, or truncated/mismatched nested
// sensitive values, the non-JSON fallback redactor MUST scrub the entire nested sensitive value
// (and fail closed to end-of-text when unclosed/mismatched) across DB ResultJSON, POST /decision,
// same-key replay, and GET detail on both SQLite and PostgreSQL 18 while executing once.
// Replacing NBSP with RFC 8259 whitespace (" \t\r\n") MUST keep the strict JSON fast path and
// yield {"credentials":"[REDACTED]"} in all four places.
func TestWave2M15HTTPToolNBSPNestedSensitiveRedaction(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()

		cases := []struct {
			name        string
			toolID      string
			requestID   string
			contentType string
			body        string
			forbid      string
			wantJSON    string
		}{
			{
				name:        "nbsp_nested_object_credentials",
				toolID:      "m15_r9_http_nbsp_nested_obj",
				requestID:   "m15-r9-nbsp-nested-obj-1",
				contentType: "text/plain",
				body:        "\u00a0" + `{"credentials":{"meta":{"id":42},"value":"synth-r9"}}`,
				forbid:      "synth-r9",
				wantJSON:    "{\"output\":\"\u00a0{\\\"credentials\\\":\\\"[REDACTED]\\\"}\"}",
			},
			{
				name:        "nbsp_nested_array_credentials",
				toolID:      "m15_r9_http_nbsp_nested_arr",
				requestID:   "m15-r9-nbsp-nested-arr-1",
				contentType: "text/plain",
				body:        "\u00a0" + `{"credentials":[{"meta":{"id":42}},["nested",{"value":"synth-r9"}]]}`,
				forbid:      "synth-r9",
				wantJSON:    "{\"output\":\"\u00a0{\\\"credentials\\\":\\\"[REDACTED]\\\"}\"}",
			},
			{
				name:        "nbsp_nested_object_escaped_quotes_and_braces",
				toolID:      "m15_r9_http_nbsp_escaped",
				requestID:   "m15-r9-nbsp-escaped-1",
				contentType: "text/plain",
				body:        "\u00a0" + `{"credentials":{"a":"escaped\"quote}still","b":"bs\\","value":"synth-r9"},"ok":true}`,
				forbid:      "synth-r9",
				wantJSON:    "{\"output\":\"\u00a0{\\\"credentials\\\":\\\"[REDACTED]\\\",\\\"ok\\\":true}\"}",
			},
			{
				name:        "nbsp_truncated_nested_object_fail_closed",
				toolID:      "m15_r9_http_nbsp_trunc_obj",
				requestID:   "m15-r9-nbsp-trunc-obj-1",
				contentType: "text/plain",
				body:        "\u00a0" + `{"credentials":{"meta":{"id":42},"value":"synth-r9"`,
				forbid:      "synth-r9",
				wantJSON:    "{\"output\":\"\u00a0{\\\"credentials\\\":\\\"[REDACTED]\\\"\"}",
			},
			{
				name:        "nbsp_mismatched_nested_brackets_fail_closed",
				toolID:      "m15_r9_http_nbsp_mismatch",
				requestID:   "m15-r9-nbsp-mismatch-1",
				contentType: "text/plain",
				body:        "\u00a0" + `{"credentials":{"a":[1,2},"value":"synth-r9"}}`,
				forbid:      "synth-r9",
				wantJSON:    "{\"output\":\"\u00a0{\\\"credentials\\\":\\\"[REDACTED]\\\"\"}",
			},
			{
				name:        "rfc8259_whitespace_nested_object_credentials",
				toolID:      "m15_r9_http_rfc_ws_nested",
				requestID:   "m15-r9-rfc-ws-nested-1",
				contentType: "text/plain",
				body:        " \t\r\n" + `{"credentials":{"meta":{"id":42},"value":"synth-r9"}}`,
				forbid:      "synth-r9",
				wantJSON:    `{"credentials":"[REDACTED]"}`,
			},
			{
				name:        "multiline_object_after_authorization_header",
				toolID:      "m15_r10_http_multiline_auth_obj",
				requestID:   "m15-r10-multiline-auth-obj-1",
				contentType: "text/plain",
				body:        "Authorization: {\n  \"meta\": {\"id\": 42},\n  \"value\": \"synth-r9\"\n}\nok=1",
				forbid:      "synth-r9",
				wantJSON:    `{"output":"Authorization: [REDACTED]\nok=1"}`,
			},
			{
				name:        "r10_authorization_equals_bearer",
				toolID:      "m15_r10_http_auth_eq_bearer",
				requestID:   "m15-r10-auth-eq-bearer-1",
				contentType: "text/plain",
				body:        "Authorization=Bearer synth-r10",
				forbid:      "synth-r10",
				wantJSON:    `{"output":"Authorization=[REDACTED] [REDACTED]"}`,
			},
			{
				name:        "r10_authorization_equals_basic",
				toolID:      "m15_r10_http_auth_eq_basic",
				requestID:   "m15-r10-auth-eq-basic-1",
				contentType: "text/plain",
				body:        "Authorization=Basic c3ludGg=",
				forbid:      "c3ludGg=",
				wantJSON:    `{"output":"Authorization=[REDACTED] [REDACTED]"}`,
			},
			{
				name:        "r10_authorization_folded_crlf_bearer",
				toolID:      "m15_r10_http_auth_folded_bearer",
				requestID:   "m15-r10-auth-folded-bearer-1",
				contentType: "text/plain",
				body:        "Authorization:\r\n Bearer synth-r10",
				forbid:      "synth-r10",
				wantJSON:    `{"output":"Authorization:\r\n [REDACTED]"}`,
			},
			{
				name:        "r10_bearer_newline_token",
				toolID:      "m15_r10_http_bearer_newline",
				requestID:   "m15-r10-bearer-newline-1",
				contentType: "text/plain",
				body:        "Bearer\nsynth-r10",
				forbid:      "synth-r10",
				wantJSON:    `{"output":"Bearer\n[REDACTED]"}`,
			},
			{
				name:        "r10_query_password_closing_paren",
				toolID:      "m15_r10_http_query_pwd_paren",
				requestID:   "m15-r10-query-pwd-paren-1",
				contentType: "text/plain",
				body:        "https://api.invalid/?password=alpha)synth-r10&ok=1",
				forbid:      "synth-r10",
				wantJSON:    `{"output":"https://api.invalid/?password=[REDACTED]&ok=1"}`,
			},
			{
				name:        "r11_bearer_sensitive_kv_token",
				toolID:      "m15_r11_http_bearer_kv_token",
				requestID:   "m15-r11-bearer-kv-token-1",
				contentType: "text/plain",
				body:        "Bearer token: synth-r11",
				forbid:      "synth-r11",
				wantJSON:    `{"output":"Bearer [REDACTED] [REDACTED]"}`,
			},
			{
				name:        "r11_basic_sensitive_kv_multiline_object",
				toolID:      "m15_r11_http_basic_kv_obj",
				requestID:   "m15-r11-basic-kv-obj-1",
				contentType: "text/plain",
				body:        "Basic credentials: {\n  \"user\": \"agent\",\n  \"value\": \"synth-r11\"\n}",
				forbid:      "synth-r11",
				wantJSON:    `{"output":"Basic [REDACTED] [REDACTED]"}`,
			},
			{
				name:        "r11_authorization_multiline_quoted_string",
				toolID:      "m15_r11_http_auth_multiline_q",
				requestID:   "m15-r11-auth-multiline-q-1",
				contentType: "text/plain",
				body:        "Authorization: \"first\nsynth-r11\"\nok=1",
				forbid:      "synth-r11",
				wantJSON:    `{"output":"Authorization: [REDACTED]\nok=1"}`,
			},
			{
				name:        "r11_authorization_unclosed_multiline_quoted_string",
				toolID:      "m15_r11_http_auth_unclosed_q",
				requestID:   "m15-r11-auth-unclosed-q-1",
				contentType: "text/plain",
				body:        "Authorization: \"first\nsynth-r11",
				forbid:      "synth-r11",
				wantJSON:    `{"output":"Authorization: [REDACTED]"}`,
			},
			{
				name:        "r12_authorization_newline_unindented_token",
				toolID:      "m15_r12_http_auth_nl_token",
				requestID:   "m15-r12-auth-nl-token-1",
				contentType: "text/plain",
				body:        "Authorization:\nToken synth-r12",
				forbid:      "synth-r12",
				wantJSON:    `{"output":"Authorization:\n[REDACTED]"}`,
			},
			{
				name:        "r12_authorization_crlf_unindented_digest",
				toolID:      "m15_r12_http_auth_crlf_digest",
				requestID:   "m15-r12-auth-crlf-digest-1",
				contentType: "text/plain",
				body:        "Authorization:\r\nDigest username=\"agent\", response=\"synth-r12\"",
				forbid:      "synth-r12",
				wantJSON:    `{"output":"Authorization:\r\n[REDACTED]"}`,
			},
			{
				name:        "r12_cookie_newline_unindented_pairs",
				toolID:      "m15_r12_http_cookie_nl_pairs",
				requestID:   "m15-r12-cookie-nl-pairs-1",
				contentType: "text/plain",
				body:        "Cookie:\ntheme=light; sid=synth-r12",
				forbid:      "synth-r12",
				wantJSON:    `{"output":"Cookie:\n[REDACTED]"}`,
			},
			{
				name:        "r12_bearer_ampersand_credential",
				toolID:      "m15_r12_http_bearer_amp",
				requestID:   "m15-r12-bearer-amp-1",
				contentType: "text/plain",
				body:        "Bearer alpha&synth-r12",
				forbid:      "synth-r12",
				wantJSON:    `{"output":"Bearer [REDACTED]"}`,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var hits atomic.Int64
				httpClient := &http.Client{
					Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
						hits.Add(1)
						return &http.Response{
							StatusCode: http.StatusOK,
							Header:     http.Header{"Content-Type": []string{tc.contentType}},
							Body:       io.NopCloser(strings.NewReader(tc.body)),
						}, nil
					}),
				}
				reg, err := agenttool.NewRegistry(agenttool.Builtins(&agenttool.HTTP{
					Client: httpClient,
				}))
				if err != nil {
					t.Fatal(err)
				}
				settingsSvc := setting.New(store)
				aiSvc := ai.New(store, settingsSvc, reg, nil)
				httpCfg, err := json.Marshal(agenttool.HTTPToolConfig{
					URL:            "https://hook.invalid/" + tc.toolID,
					Method:         "POST",
					TimeoutSeconds: 10,
					ReadOnly:       false,
					InputSchema:    jsontext.Value(`{"type":"object","properties":{"note":{"type":"string"}},"additionalProperties":false}`),
				})
				if err != nil {
					t.Fatal(err)
				}
				parsedCfg, err := sqltype.ParseJSON(httpCfg)
				if err != nil {
					t.Fatal(err)
				}
				if err := aiSvc.CreateTool(ctx, &model.Tool{
					ID:          base.ToolID(tc.toolID),
					Template:    "httptool",
					Name:        "M15 R9 HTTP Tool " + tc.name,
					Description: "Synthetic HTTP tool for M15 R9 NBSP nested sensitive redaction",
					Config:      parsedCfg,
				}); err != nil {
					t.Fatalf("CreateTool(%s): %v", tc.toolID, err)
				}

				cat := morningtool.NewCatalog(paHTTPAccounts{}, aiSvc, reg, nil)
				paSvc := pendingaction.New(store, paHTTPAccounts{}, cat, nil)
				cat.SetPendingActionEnqueuer(paSvc)

				gin.SetMode(gin.TestMode)
				router := gin.New()
				svc := &Service{pendingActions: paSvc, callTimeout: 5 * time.Second}
				api := router.Group("/api/v1", func(c *gin.Context) {
					c.Request = c.Request.WithContext(auth.WithPrincipal(c.Request.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}))
					c.Next()
				})
				svc.initPendingActionRouter(api)

				runID := base.NewRunID()
				autoID := base.NewTaskID()
				bgCtx := morningtool.WithAccess(ctx, morningtool.Access{
					Subject: auth.LocalAdmin, Management: true, ExecutionID: string(runID), RunID: runID, AutomationID: autoID,
				})
				bgCtx = morningtool.WithRunPolicy(bgCtx, morningtool.RunPolicy{
					RunID: runID, AutomationID: autoID, PermissionMode: model.ChatPermissionStandard, IsBackground: true,
				})
				enqRaw, err := cat.Call(bgCtx, tc.toolID, "", jsontext.Value(`{"note":"probe"}`))
				if err != nil {
					t.Fatalf("cat.Call: %v", err)
				}
				var enq struct {
					ActionID base.PendingActionID `json:"action_id"`
				}
				if err := json.Unmarshal([]byte(enqRaw), &enq); err != nil {
					t.Fatal(err)
				}

				decBody := `{"decision":"approve","requestID":"` + tc.requestID + `"}`
				wDec := httptest.NewRecorder()
				reqDec := httptest.NewRequest(http.MethodPost, "/api/v1/pending-actions/"+string(enq.ActionID)+"/decision", bytes.NewBufferString(decBody))
				reqDec.Header.Set("Content-Type", "application/json")
				router.ServeHTTP(wDec, reqDec)
				if wDec.Code != http.StatusOK {
					t.Fatalf("POST decision status=%d body=%s", wDec.Code, wDec.Body.String())
				}

				wReplay := httptest.NewRecorder()
				reqReplay := httptest.NewRequest(http.MethodPost, "/api/v1/pending-actions/"+string(enq.ActionID)+"/decision", bytes.NewBufferString(decBody))
				reqReplay.Header.Set("Content-Type", "application/json")
				router.ServeHTTP(wReplay, reqReplay)
				if wReplay.Code != http.StatusOK {
					t.Fatalf("replay POST decision status=%d body=%s", wReplay.Code, wReplay.Body.String())
				}

				wGet := httptest.NewRecorder()
				router.ServeHTTP(wGet, httptest.NewRequest(http.MethodGet, "/api/v1/pending-actions/"+string(enq.ActionID), nil))
				if wGet.Code != http.StatusOK {
					t.Fatalf("GET detail status=%d body=%s", wGet.Code, wGet.Body.String())
				}

				if hits.Load() != 1 {
					t.Fatalf("transport hits = %d, want 1", hits.Load())
				}

				wantParsed, err := sqltype.ParseJSON([]byte(tc.wantJSON))
				if err != nil {
					t.Fatalf("ParseJSON(wantJSON): %v", err)
				}
				wantCanonical := string(wantParsed.Bytes())

				dbRow, err := store.PendingAction(ctx, enq.ActionID)
				if err != nil {
					t.Fatal(err)
				}
				if dbRow.State != model.PendingActionStateSucceeded {
					t.Fatalf("DB state = %q, want succeeded", dbRow.State)
				}
				dbResult := string(dbRow.ResultJSON.Bytes())
				if strings.Contains(dbResult, tc.forbid) {
					t.Fatalf("M15 R9 violation: DB ResultJSON leaked %q: %s", tc.forbid, dbResult)
				}
				if dbResult != wantCanonical {
					t.Fatalf("M15 R9 violation: DB ResultJSON = %s, want %s", dbResult, wantCanonical)
				}

				decodeResult := func(body []byte) string {
					t.Helper()
					var env struct {
						Data struct {
							State  string         `json:"state"`
							Result jsontext.Value `json:"result"`
						} `json:"data"`
					}
					if err := json.Unmarshal(body, &env); err != nil {
						t.Fatalf("unmarshal response %s: %v", body, err)
					}
					if env.Data.State != model.PendingActionStateSucceeded {
						t.Fatalf("response state = %q, want succeeded", env.Data.State)
					}
					parsed, err := sqltype.ParseJSON(env.Data.Result)
					if err != nil {
						t.Fatalf("parse response result %s: %v", env.Data.Result, err)
					}
					return string(parsed.Bytes())
				}

				for label, raw := range map[string][]byte{
					"POST decision": wDec.Body.Bytes(),
					"POST replay":   wReplay.Body.Bytes(),
					"GET detail":    wGet.Body.Bytes(),
				} {
					if strings.Contains(string(raw), tc.forbid) {
						t.Fatalf("M15 R9 violation: %s leaked %q: %s", label, tc.forbid, raw)
					}
					if got := decodeResult(raw); got != wantCanonical {
						t.Fatalf("M15 R9 violation: %s data.result = %s, want %s", label, got, wantCanonical)
					}
				}
			})
		}
	})
}
