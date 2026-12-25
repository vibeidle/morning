package http

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/agent"
	agentdb "github.com/vibeidle/morning/internal/agent/db"
	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/execution"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	scriptdb "github.com/vibeidle/morning/internal/script/db"
	scriptmodel "github.com/vibeidle/morning/internal/script/model"
	"github.com/vibeidle/morning/internal/trace"
	workflowdb "github.com/vibeidle/morning/internal/workflow/db"
	executionmodel "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func TestRunTraceScriptRunningAndCompletedWithDeduplication(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		wfStore := workflowdb.New(h)
		if err := wfStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		agentStore := agentdb.New(h)
		if err := agentStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		scriptStore := scriptdb.New(h)
		if err := scriptStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}

		agents := agent.NewService(agentStore)
		t.Cleanup(agents.Close)
		execSvc := execution.New(store, wfStore, nil, agents)
		execSvc.SetScriptStore(scriptStore)

		runID := base.NewRunID()
		receiptID := string(base.NewToolCallID())
		t0 := sqltype.NormalizeTime(time.Now().Add(-10 * time.Second))

		cfg := model.RunConfig{
			Name:            "Deleted Rule Frozen Name",
			Subject:         "local-admin",
			ScriptReceiptID: receiptID,
			Action:          &model.AutomationAction{Kind: "script", Code: "export default () => ({})"},
			Origin:          model.RunOrigin{Kind: model.RunOriginMessage, ChannelID: "ch_demo", SessionID: "sess_demo", MessageID: "msg_1"},
			TriggerMessage:  &model.MessageInput{ID: "msg_1", ChannelID: "ch_demo", SessionID: "sess_demo", SenderName: "Alice", Content: "Can someone help me with pricing?"},
		}
		cfgJSON, err := sqltype.EncodeJSON(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := wfStore.CreateRun(ctx, executionmodel.Run{
			ID:           runID,
			AutomationID: string(base.NewTaskID()),
			ChannelID:    "ch_demo",
			SessionID:    "sess_demo",
			OriginKind:   model.RunOriginMessage,
			Status:       "running",
			Config:       cfgJSON,
			MaxParallel:  4,
			StartedAt:    t0,
		}); err != nil {
			t.Fatal(err)
		}

		if err := scriptStore.Save(ctx, scriptmodel.Record{
			ID: receiptID, RootID: receiptID, Owner: "principal:local-admin", Name: "execute",
			Input: `{"code":"..."}`, Status: "running", StartedAt: t0,
		}); err != nil {
			t.Fatal(err)
		}
		logID := string(base.NewToolCallID())
		if err := scriptStore.Save(ctx, scriptmodel.Record{
			ID: logID, RootID: receiptID, ParentID: receiptID, Owner: "principal:local-admin", Name: "log",
			Input: `{"message":"checking pricing","data":{"step":1}}`, Output: "null", Status: "succeeded",
			StartedAt: t0.Add(time.Second), FinishedAt: t0.Add(time.Second),
		}); err != nil {
			t.Fatal(err)
		}

		gin.SetMode(gin.TestMode)
		svc := &Service{executions: execSvc}
		router := gin.New()
		router.GET("/api/v1/runs/:runID", svc.handleRun)
		router.GET("/api/v1/runs/:runID/trace", svc.handleRunTrace)

		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/runs/"+string(runID), nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /runs/%s status=%d body=%s", runID, rec.Code, rec.Body.String())
		}
		var runDetail struct {
			Data RunDetailResp `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &runDetail); err != nil {
			t.Fatal(err)
		}
		if runDetail.Data.ScriptReceiptID != receiptID {
			t.Fatalf("running RunDetailResp.ScriptReceiptID = %q, want %q", runDetail.Data.ScriptReceiptID, receiptID)
		}

		rec = httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/runs/"+string(runID)+"/trace", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /trace (running) status=%d body=%s", rec.Code, rec.Body.String())
		}
		var runningTrace struct {
			Data RunTraceResp `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &runningTrace); err != nil {
			t.Fatal(err)
		}
		if runningTrace.Data.Run.OriginSummary.AutomationName != "Deleted Rule Frozen Name" || runningTrace.Data.Run.OriginSummary.SenderName != "Alice" {
			t.Fatalf("unexpected originSummary: %+v", runningTrace.Data.Run.OriginSummary)
		}
		if len(runningTrace.Data.Timeline) != 2 {
			t.Fatalf("expected 2 live timeline nodes while running, got %d: %+v", len(runningTrace.Data.Timeline), runningTrace.Data.Timeline)
		}

		llmGenID := string(base.NewToolCallID())
		llmReqID := string(base.NewToolCallID())
		if err := scriptStore.Save(ctx, scriptmodel.Record{
			ID: llmGenID, RootID: receiptID, ParentID: receiptID, Owner: "principal:local-admin", Name: "llm.generate",
			Input: `{"prompt":"summarize"}`, Output: `{"text":"summary"}`, Status: "succeeded",
			StartedAt: t0.Add(2 * time.Second), FinishedAt: t0.Add(3 * time.Second),
		}); err != nil {
			t.Fatal(err)
		}
		if err := scriptStore.Save(ctx, scriptmodel.Record{
			ID: llmReqID, RootID: receiptID, ParentID: llmGenID, Owner: "principal:local-admin", Name: "llm.request",
			Input: `{"messages":[]}`, Output: `{"text":"summary","usage":{"input":100,"output":20,"total":120}}`, Status: "succeeded",
			StartedAt: t0.Add(2 * time.Second), FinishedAt: t0.Add(3 * time.Second),
		}); err != nil {
			t.Fatal(err)
		}

		sess, err := agentStore.Resolve(ctx, "", "", "")
		if err != nil {
			t.Fatal(err)
		}
		execCfg, _ := json.Marshal(map[string]any{
			"references": []map[string]string{{"ref": "scriptCall", "id": llmGenID}},
		})
		execBlob, _ := sqltype.EncodeJSON(agentmodel.Execution{
			Config:     execCfg,
			Status:     "succeeded",
			StartedAt:  t0.Add(2 * time.Second),
			FinishedAt: t0.Add(3 * time.Second),
		})
		inEntry := agentmodel.Entry{
			ID: base.NewAgentEntryID(), SessionID: sess.ID, Kind: "message", Role: "user", Source: "input",
			RunID: runID, Status: "succeeded", Execution: execBlob, StartedAt: t0.Add(2 * time.Second),
		}
		inEntry.InputEntryID = inEntry.ID
		if err := agentStore.Append(ctx, &inEntry); err != nil {
			t.Fatal(err)
		}
		usageJSON, _ := sqltype.EncodeJSON(llm.Usage{Input: 100, Output: 20, Total: 120})
		modelEntry := agentmodel.Entry{
			ID: base.NewAgentEntryID(), SessionID: sess.ID, InputEntryID: inEntry.ID, Kind: "message", Role: "assistant", Source: "model",
			RunID: runID, ModelID: "gpt-test", Usage: usageJSON, Status: "succeeded",
			StartedAt: t0.Add(2 * time.Second), FinishedAt: t0.Add(3 * time.Second),
		}
		if err := agentStore.Append(ctx, &modelEntry); err != nil {
			t.Fatal(err)
		}

		if err := wfStore.FinishRun(ctx, runID, "succeeded", "", new(workflowdb.NewContent(runID, "json", `{"ok":true}`))); err != nil {
			t.Fatal(err)
		}

		rec = httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/runs/"+string(runID)+"/trace", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /trace (completed) status=%d body=%s", rec.Code, rec.Body.String())
		}
		var completedTrace struct {
			Data RunTraceResp `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &completedTrace); err != nil {
			t.Fatal(err)
		}
		llmNodes := 0
		var llmNode TraceNodeResp
		for _, n := range completedTrace.Data.Timeline {
			if n.Kind == "llm" {
				llmNodes++
				llmNode = n
			}
			if n.Kind == "agent_turn" {
				t.Fatalf("scriptCall agent entry should have been folded, not emitted as standalone agent_turn: %+v", n)
			}
		}
		if llmNodes != 1 {
			t.Fatalf("expected exactly 1 deduplicated llm node, got %d: %+v", llmNodes, completedTrace.Data.Timeline)
		}
		if llmNode.ID != llmGenID || llmNode.Usage == nil || llmNode.Usage.Total != 120 {
			t.Fatalf("expected folded usage=120 on llm.generate node %s, got %+v", llmGenID, llmNode)
		}
	})
}

func TestRunTraceStandaloneAgentAndStepParentIndentation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		wfStore := workflowdb.New(h)
		if err := wfStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		agentStore := agentdb.New(h)
		if err := agentStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		agents := agent.NewService(agentStore)
		t.Cleanup(agents.Close)
		execSvc := execution.New(store, wfStore, nil, agents)

		runID := base.NewRunID()
		t0 := sqltype.NormalizeTime(time.Now().Add(-5 * time.Second))
		cfgJSON, _ := sqltype.EncodeJSON(model.RunConfig{
			Name:    "Summary Agent",
			Subject: "local-admin",
			Action:  &model.AutomationAction{Kind: "agent", Prompt: "Summarize"},
			Origin:  model.RunOrigin{Kind: model.RunOriginAPI},
		})
		if err := wfStore.CreateRun(ctx, executionmodel.Run{
			ID: runID, OriginKind: model.RunOriginAPI, Status: "running", Config: cfgJSON, MaxParallel: 4, StartedAt: t0,
		}); err != nil {
			t.Fatal(err)
		}

		sess, err := agentStore.Resolve(ctx, "", "", "")
		if err != nil {
			t.Fatal(err)
		}
		inContent := trace.Content{ID: base.NewTraceContentID(), AgentSessionID: sess.ID, Format: "json", Data: `{"text":"Summarize"}`}
		execBlob, _ := sqltype.EncodeJSON(agentmodel.Execution{Status: "succeeded", StartedAt: t0, FinishedAt: t0.Add(2 * time.Second)})
		inEntry := agentmodel.Entry{
			ID: base.NewAgentEntryID(), SessionID: sess.ID, Kind: "message", Role: "user", Source: "input",
			RunID: runID, ContentID: inContent.ID, Status: "succeeded", Execution: execBlob, StartedAt: t0,
		}
		inEntry.InputEntryID = inEntry.ID
		if err := agentStore.Append(ctx, &inEntry, inContent); err != nil {
			t.Fatal(err)
		}
		toolEntry := agentmodel.Entry{
			ID: base.NewAgentEntryID(), SessionID: sess.ID, InputEntryID: inEntry.ID, Kind: "message", Role: "tool", Source: "tool",
			RunID: runID, ToolID: "analyze.map", Status: "succeeded", StartedAt: t0.Add(time.Second), FinishedAt: t0.Add(2 * time.Second),
		}
		if err := agentStore.Append(ctx, &toolEntry); err != nil {
			t.Fatal(err)
		}

		stepIn := workflowdb.NewContent(runID, "json", `{"parentID":"`+string(toolEntry.ID)+`","chunk":1}`)
		stepRow := executionmodel.StepRun{
			ID: base.NewStepRunID(), RunID: runID, Name: "analyze.map/chunk_1_2", Status: "succeeded",
			InputContentID: stepIn.ID, CreatedAt: t0.Add(time.Second), StartedAt: t0.Add(time.Second), FinishedAt: t0.Add(2 * time.Second),
		}
		if err := wfStore.CreateStep(ctx, stepRow, &stepIn); err != nil {
			t.Fatal(err)
		}
		if err := wfStore.FinishRun(ctx, runID, "succeeded", "", nil); err != nil {
			t.Fatal(err)
		}

		gin.SetMode(gin.TestMode)
		svc := &Service{executions: execSvc}
		router := gin.New()
		router.GET("/api/v1/runs/:runID/trace", svc.handleRunTrace)

		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/runs/"+string(runID)+"/trace", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /trace status=%d body=%s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Data RunTraceResp `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		byID := map[string]TraceNodeResp{}
		for _, n := range resp.Data.Timeline {
			byID[n.ID] = n
		}
		if byID[string(inEntry.ID)].Kind != "agent_turn" {
			t.Fatalf("expected agent_turn node for %s, got %+v", inEntry.ID, byID[string(inEntry.ID)])
		}
		if byID[string(toolEntry.ID)].Kind != "tool" || byID[string(toolEntry.ID)].ParentID != string(inEntry.ID) {
			t.Fatalf("expected tool node parented to agent_turn, got %+v", byID[string(toolEntry.ID)])
		}
		if byID[string(stepRow.ID)].Kind != "step" || byID[string(stepRow.ID)].ParentID != string(toolEntry.ID) {
			t.Fatalf("expected chunk step parented to tool node %s, got %+v", toolEntry.ID, byID[string(stepRow.ID)])
		}
	})
}

type countingWorkspace struct {
	WorkspaceService
	reads atomic.Int32
}

func (c *countingWorkspace) Read(ctx context.Context, target model.WorkspaceTarget) (model.WorkspaceNodeView, error) {
	c.reads.Add(1)
	return c.WorkspaceService.Read(ctx, target)
}

func TestRunTraceExtractsArtifactsAndPrimaryReportFromLibrary(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		adminCtx := auth.WithPrincipal(ctx, &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		wfStore := workflowdb.New(h)
		if err := wfStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		agentStore := agentdb.New(h)
		if err := agentStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		agents := agent.NewService(agentStore)
		t.Cleanup(agents.Close)
		execSvc := execution.New(store, wfStore, nil, agents)
		ws := workspace.New(store, nil)
		spyWS := &countingWorkspace{WorkspaceService: ws}
		execSvc.SetWorkspaceReader(spyWS)

		reportPath := "/collections/Discord/出海群/2026-12-08_分析报告"
		liveReportContent := "# 产品出海群 2026-12-08 分析报告\n\n## 核心结论\n1. 共分析 120 条消息，沉淀 19 条核心议题。\n"
		reportWriteRes, err := ws.WriteFile(adminCtx, model.WorkspaceFileWrite{
			Path:        reportPath,
			Content:     liveReportContent,
			IfNoneMatch: "*",
		})
		if err != nil || reportWriteRes.Status != "committed" {
			t.Fatalf("seed report doc: %+v %v", reportWriteRes, err)
		}
		reportNodeID := reportWriteRes.Items[0].NodeID

		runID := base.NewRunID()
		t0 := sqltype.NormalizeTime(time.Now().Add(-10 * time.Second))
		cfgJSON, _ := sqltype.EncodeJSON(model.RunConfig{
			Name:    "Analyze Summary · 出海群",
			Subject: auth.LocalAdmin,
			Action:  &model.AutomationAction{Kind: "agent", Prompt: "Summarize"},
			Origin:  model.RunOrigin{Kind: model.RunOriginAPI},
		})
		if err := wfStore.CreateRun(ctx, executionmodel.Run{
			ID: runID, OriginKind: model.RunOriginAPI, Status: "running", Config: cfgJSON, MaxParallel: 4, StartedAt: t0,
		}); err != nil {
			t.Fatal(err)
		}

		resultPayload, _ := json.Marshal(map[string]any{
			"text":         "已完成分析。",
			"insertedRows": 20,
			"outputs": []model.RunOutput{
				{NodeID: base.NewWorkspaceNodeID(), Kind: "document", Path: "/collections/Discord/出海群/ANALYZE"},
				{NodeID: base.NewWorkspaceNodeID(), Kind: "table", Path: "/collections/Discord/出海群/核心议题", Inserted: 19},
				{NodeID: reportNodeID, Kind: "document", Path: reportPath},
				{NodeID: base.NewWorkspaceNodeID(), Kind: "table", Path: "/collections/Discord/出海群/分析记录", Inserted: 1},
			},
		})
		if err := wfStore.FinishRun(ctx, runID, "succeeded", "", new(workflowdb.NewContent(runID, "json", string(resultPayload))), workflowdb.WithInsertedRows(20)); err != nil {
			t.Fatal(err)
		}

		gin.SetMode(gin.TestMode)
		svc := &Service{executions: execSvc, workspace: spyWS}
		router := gin.New()
		router.GET("/api/v1/runs/:runID/trace", func(c *gin.Context) {
			c.Request = c.Request.WithContext(auth.WithPrincipal(c.Request.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}))
			svc.handleRunTrace(c)
		})

		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/runs/"+string(runID)+"/trace", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /trace status=%d body=%s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Data RunTraceResp `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}

		if got := spyWS.reads.Load(); got != 1 {
			t.Fatalf("terminal run /trace called workspace.Read %d times, want 1", got)
		}
		if len(resp.Data.Artifacts) != 4 {
			t.Fatalf("expected 4 artifacts (ANALYZE, 核心议题, report, 分析记录), got %d: %+v", len(resp.Data.Artifacts), resp.Data.Artifacts)
		}
		byPath := map[string]TraceArtifactResp{}
		for _, art := range resp.Data.Artifacts {
			byPath[art.Path] = art
		}
		reportArt, ok := byPath[reportPath]
		if !ok || reportArt.Kind != "document" || !reportArt.IsPrimary || reportArt.NodeID != string(reportNodeID) || reportArt.Content != liveReportContent {
			t.Fatalf("unexpected primary report artifact: %+v", reportArt)
		}
		analyzeArt, ok := byPath["/collections/Discord/出海群/ANALYZE"]
		if !ok || analyzeArt.Kind != "document" || analyzeArt.IsPrimary {
			t.Fatalf("ANALYZE should not be primary when report doc exists: %+v", analyzeArt)
		}
		topicsArt, ok := byPath["/collections/Discord/出海群/核心议题"]
		if !ok || topicsArt.Kind != "table" || topicsArt.RowCount != 19 || topicsArt.InsertedRows != 19 {
			t.Fatalf("unexpected topics table artifact: %+v", topicsArt)
		}
		logArt, ok := byPath["/collections/Discord/出海群/分析记录"]
		if !ok || logArt.Kind != "table" || logArt.RowCount != 1 || logArt.InsertedRows != 1 {
			t.Fatalf("unexpected ledger table artifact: %+v", logArt)
		}

		spyWS.reads.Store(0)
		activeRunID := base.NewRunID()
		activeContent := workflowdb.NewContent(activeRunID, "json", string(resultPayload))
		if err := wfStore.CreateRun(ctx, executionmodel.Run{
			ID: activeRunID, OriginKind: model.RunOriginAPI, Status: "running", Config: cfgJSON, MaxParallel: 4, StartedAt: t0, ResultContentID: activeContent.ID,
		}); err != nil {
			t.Fatal(err)
		}
		if err := wfStore.CreateStep(ctx, executionmodel.StepRun{
			ID: base.NewStepRunID(), RunID: activeRunID, Name: "seed_content", Status: "succeeded", OutputContentID: activeContent.ID, StartedAt: t0, FinishedAt: t0,
		}, &activeContent); err != nil {
			t.Fatal(err)
		}
		rec = httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/runs/"+string(activeRunID)+"/trace", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /trace (active) status=%d body=%s", rec.Code, rec.Body.String())
		}
		if got := spyWS.reads.Load(); got != 0 {
			t.Fatalf("active run /trace called workspace.Read %d times, want 0", got)
		}
		var activeResp struct {
			Data RunTraceResp `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &activeResp); err != nil {
			t.Fatal(err)
		}
		if len(activeResp.Data.Artifacts) != 4 {
			t.Fatalf("active run should still return output metadata, got %+v", activeResp.Data.Artifacts)
		}
		for _, art := range activeResp.Data.Artifacts {
			if art.Content != "" {
				t.Fatalf("active run artifact must not populate Content: %+v", art)
			}
		}

		legacyRunID := base.NewRunID()
		if err := wfStore.CreateRun(ctx, executionmodel.Run{
			ID: legacyRunID, OriginKind: model.RunOriginAPI, Status: "running", Config: cfgJSON, MaxParallel: 2, StartedAt: t0,
		}); err != nil {
			t.Fatal(err)
		}
		if err := wfStore.FinishRun(ctx, legacyRunID, "succeeded", "", new(workflowdb.NewContent(legacyRunID, "json", `{"text":"Historical report text"}`))); err != nil {
			t.Fatal(err)
		}
		rec = httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/runs/"+string(legacyRunID)+"/trace", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /trace (legacy) status=%d body=%s", rec.Code, rec.Body.String())
		}
		var legacyResp struct {
			Data RunTraceResp `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &legacyResp); err != nil {
			t.Fatal(err)
		}
		if len(legacyResp.Data.Artifacts) != 0 {
			t.Fatalf("legacy run without outputs must return empty artifacts, got %+v", legacyResp.Data.Artifacts)
		}
		if string(legacyResp.Data.Run.Result) != `{"text":"Historical report text"}` {
			t.Fatalf("legacy run must still return result.text, got %s", legacyResp.Data.Run.Result)
		}
	})
}

func TestRunTraceM8M9M10M15ArtifactIdentityEmptyContentLinksAndExecuteSubReceipt(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		adminCtx := auth.WithPrincipal(ctx, &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		wfStore := workflowdb.New(h)
		if err := wfStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		agentStore := agentdb.New(h)
		if err := agentStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		scriptStore := scriptdb.New(h)
		if err := scriptStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		agents := agent.NewService(agentStore)
		t.Cleanup(agents.Close)
		execSvc := execution.New(store, wfStore, nil, agents)
		execSvc.SetScriptStore(scriptStore)
		ws := workspace.New(store, nil)
		execSvc.SetWorkspaceReader(ws)

		gin.SetMode(gin.TestMode)
		svc := &Service{executions: execSvc, workspace: ws}
		router := gin.New()
		router.GET("/api/v1/runs/:runID/trace", func(c *gin.Context) {
			c.Request = c.Request.WithContext(auth.WithPrincipal(c.Request.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}))
			svc.handleRunTrace(c)
		})

		fetchTrace := func(runID base.RunID) RunTraceResp {
			t.Helper()
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/runs/"+string(runID)+"/trace", nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("GET /trace status=%d body=%s", rec.Code, rec.Body.String())
			}
			var resp struct {
				Data RunTraceResp `json:"data"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}
			return resp.Data
		}

		t.Run("M8_deleted_node_not_hijacked_by_same_path_new_doc", func(t *testing.T) {
			reportPath := "/collections/M8/Report"
			oldRes, err := ws.WriteFile(adminCtx, model.WorkspaceFileWrite{Path: reportPath, Content: "old report body", IfNoneMatch: "*"})
			if err != nil || oldRes.Status != "committed" {
				t.Fatalf("create old doc: %+v %v", oldRes, err)
			}
			oldNodeID := oldRes.Items[0].NodeID
			delRes, err := ws.ApplyPatch(adminCtx, "*** Begin Patch\n*** Request ID: "+uuid.NewV7().String()+"\n*** Delete File: "+reportPath+"\n*** If Match: "+oldRes.Items[0].ETag+"\n*** End Patch\n")
			if err != nil || delRes.Status != "committed" {
				t.Fatalf("delete old doc: %+v %v", delRes, err)
			}
			newRes, err := ws.WriteFile(adminCtx, model.WorkspaceFileWrite{Path: reportPath, Content: "BRAND NEW UNRELATED DOC", IfNoneMatch: "*"})
			if err != nil || newRes.Status != "committed" {
				t.Fatalf("create new doc: %+v %v", newRes, err)
			}
			newNodeID := newRes.Items[0].NodeID

			runID := base.NewRunID()
			t0 := sqltype.NormalizeTime(time.Now().Add(-5 * time.Second))
			cfgJSON, _ := sqltype.EncodeJSON(model.RunConfig{Name: "M8 Run", Subject: auth.LocalAdmin, Action: &model.AutomationAction{Kind: "agent"}})
			if err := wfStore.CreateRun(ctx, executionmodel.Run{ID: runID, OriginKind: model.RunOriginAPI, Status: "running", Config: cfgJSON, MaxParallel: 2, StartedAt: t0}); err != nil {
				t.Fatal(err)
			}
			resJSON, _ := json.Marshal(map[string]any{
				"outputs": []model.RunOutput{{NodeID: oldNodeID, Kind: "document", Path: reportPath}},
			})
			if err := wfStore.FinishRun(ctx, runID, "succeeded", "", new(workflowdb.NewContent(runID, "json", string(resJSON)))); err != nil {
				t.Fatal(err)
			}

			tr := fetchTrace(runID)
			if len(tr.Artifacts) != 1 {
				t.Fatalf("expected 1 artifact, got %+v", tr.Artifacts)
			}
			art := tr.Artifacts[0]
			if art.NodeID != string(oldNodeID) || art.NodeID == string(newNodeID) {
				t.Fatalf("deleted artifact nodeID hijacked: got %q, want original %q (must not be %q)", art.NodeID, oldNodeID, newNodeID)
			}
			if art.Content == "BRAND NEW UNRELATED DOC" {
				t.Fatalf("deleted artifact content hijacked by new same-path document")
			}
			if !art.Deleted {
				t.Fatalf("expected deleted=true on missing bound node artifact, got %+v", art)
			}
		})

		t.Run("M9_M10_preserves_empty_library_content_and_returns_links_and_refs_metadata", func(t *testing.T) {
			tblRes, err := ws.CreateTable(adminCtx, []byte(`{"path":"/collections/M10/Topics","fields":[{"name":"Title","kind":"text","primary":true}]}`), "")
			if err != nil || tblRes.Status != "committed" {
				t.Fatalf("create table: %+v %v", tblRes, err)
			}
			tblNodeID := tblRes.Items[0].NodeID

			linkedPath := "/collections/M10/LinkedReport"
			linkedRes, err := ws.WriteFile(adminCtx, model.WorkspaceFileWrite{
				Path:        linkedPath,
				Content:     "查看 [业务表](/collections/M10/Topics)\n",
				IfNoneMatch: "*",
			})
			if err != nil || linkedRes.Status != "committed" {
				t.Fatalf("create linked report: %+v %v", linkedRes, err)
			}
			linkedNodeID := linkedRes.Items[0].NodeID

			emptyPath := "/collections/M9/EmptyReport"
			emptyRes, err := ws.WriteFile(adminCtx, model.WorkspaceFileWrite{Path: emptyPath, Content: "", IfNoneMatch: "*"})
			if err != nil || emptyRes.Status != "committed" {
				t.Fatalf("create empty doc: %+v %v", emptyRes, err)
			}
			emptyNodeID := emptyRes.Items[0].NodeID

			makeRun := func(reportPath string, nodeID base.WorkspaceNodeID) base.RunID {
				runID := base.NewRunID()
				t0 := sqltype.NormalizeTime(time.Now().Add(-5 * time.Second))
				cfgJSON, _ := sqltype.EncodeJSON(model.RunConfig{Name: "Doc Run", Subject: auth.LocalAdmin, Action: &model.AutomationAction{Kind: "agent"}})
				if err := wfStore.CreateRun(ctx, executionmodel.Run{ID: runID, OriginKind: model.RunOriginAPI, Status: "running", Config: cfgJSON, MaxParallel: 2, StartedAt: t0}); err != nil {
					t.Fatal(err)
				}
				resJSON, _ := json.Marshal(map[string]any{
					"outputs": []model.RunOutput{{NodeID: nodeID, Kind: "document", Path: reportPath}},
				})
				if err := wfStore.FinishRun(ctx, runID, "succeeded", "", new(workflowdb.NewContent(runID, "json", string(resJSON)))); err != nil {
					t.Fatal(err)
				}
				return runID
			}

			emptyTrace := fetchTrace(makeRun(emptyPath, emptyNodeID))
			if len(emptyTrace.Artifacts) != 1 || emptyTrace.Artifacts[0].Content != "" {
				t.Fatalf("empty Library document must return empty Content instead of historical draft, got %+v", emptyTrace.Artifacts)
			}

			linkedTrace := fetchTrace(makeRun(linkedPath, linkedNodeID))
			if len(linkedTrace.Artifacts) != 1 || len(linkedTrace.Artifacts[0].Links) != 1 {
				t.Fatalf("expected links metadata on primary report artifact, got %+v", linkedTrace.Artifacts)
			}
			gotLink := linkedTrace.Artifacts[0].Links[0]
			if gotLink.Path != "/collections/M10/Topics" || gotLink.Reference != "morning://files/"+string(tblNodeID) {
				t.Fatalf("unexpected primary report link metadata: %+v", gotLink)
			}
			if linkedTrace.Artifacts[0].Refs == nil || linkedTrace.Artifacts[0].Refs.Files[string(tblNodeID)].Path != "/collections/M10/Topics" {
				t.Fatalf("expected refs.files populated on primary report artifact, got %+v", linkedTrace.Artifacts[0].Refs)
			}
		})

		t.Run("M15_agent_execute_tool_subreceipt_included_in_timeline_and_artifacts", func(t *testing.T) {
			docPath := "/collections/M15/ScriptReport"
			docRes, err := ws.WriteFile(adminCtx, model.WorkspaceFileWrite{Path: docPath, Content: "# Script Report\nBody", IfNoneMatch: "*"})
			if err != nil || docRes.Status != "committed" {
				t.Fatalf("seed doc: %+v %v", docRes, err)
			}
			docNodeID := docRes.Items[0].NodeID

			runID := base.NewRunID()
			t0 := sqltype.NormalizeTime(time.Now().Add(-5 * time.Second))
			cfgJSON, _ := sqltype.EncodeJSON(model.RunConfig{Name: "M15 Agent", Subject: auth.LocalAdmin, Action: &model.AutomationAction{Kind: "agent"}})
			if err := wfStore.CreateRun(ctx, executionmodel.Run{ID: runID, OriginKind: model.RunOriginAPI, Status: "running", Config: cfgJSON, MaxParallel: 2, StartedAt: t0}); err != nil {
				t.Fatal(err)
			}
			sess, err := agentStore.Resolve(ctx, "", "", "")
			if err != nil {
				t.Fatal(err)
			}
			inEntry := agentmodel.Entry{ID: base.NewAgentEntryID(), SessionID: sess.ID, Kind: "message", Role: "user", Source: "input", RunID: runID, Status: "succeeded", StartedAt: t0}
			inEntry.InputEntryID = inEntry.ID
			if err := agentStore.Append(ctx, &inEntry); err != nil {
				t.Fatal(err)
			}

			subReceiptID := string(base.NewToolCallID())
			execReq := trace.Content{ID: base.NewTraceContentID(), AgentSessionID: sess.ID, Format: "json", Data: `{"arguments":{"code":"export default () => morning.call('doc.write', ...)"}}`}
			execOutMsg, _ := json.Marshal([]llm.Message{{Role: llm.RoleTool, Parts: []llm.Part{{Type: llm.PartText, Text: `{"receiptID":"` + subReceiptID + `","value":{"ok":true},"writeAttempted":true}`}}}})
			execOut := trace.Content{ID: base.NewTraceContentID(), AgentSessionID: sess.ID, Format: "json", Data: string(execOutMsg)}
			execEntry := agentmodel.Entry{
				ID: base.NewAgentEntryID(), SessionID: sess.ID, InputEntryID: inEntry.ID, Kind: "message",
				Role: "tool", Source: "tool", RunID: runID, ToolID: "execute", Status: "succeeded",
				RequestContentID: execReq.ID, ContentID: execOut.ID,
				StartedAt: t0.Add(time.Second), FinishedAt: t0.Add(3 * time.Second),
			}
			if err := agentStore.Append(ctx, &execEntry, execReq, execOut); err != nil {
				t.Fatal(err)
			}

			if err := scriptStore.Save(ctx, scriptmodel.Record{
				ID: subReceiptID, RootID: subReceiptID, Owner: "principal:local-admin", Name: "execute",
				Input: `{"code":"..."}`, Output: `{"ok":true}`, Status: "succeeded",
				StartedAt: t0.Add(time.Second), FinishedAt: t0.Add(3 * time.Second),
			}); err != nil {
				t.Fatal(err)
			}
			childWriteID := string(base.NewToolCallID())
			if err := scriptStore.Save(ctx, scriptmodel.Record{
				ID: childWriteID, RootID: subReceiptID, ParentID: subReceiptID, Owner: "principal:local-admin", Name: "doc.write",
				Input:  `{"path":"` + docPath + `","content":"# Script Report\nBody"}`,
				Output: `{"status":"committed","items":[{"path":"` + docPath + `","nodeID":"` + string(docNodeID) + `","action":"write","status":"applied"}]}`,
				Status: "succeeded", StartedAt: t0.Add(2 * time.Second), FinishedAt: t0.Add(2*time.Second + 100*time.Millisecond),
			}); err != nil {
				t.Fatal(err)
			}
			resJSON, _ := json.Marshal(map[string]any{
				"outputs": []model.RunOutput{{NodeID: docNodeID, Kind: "document", Path: docPath}},
			})
			if err := wfStore.FinishRun(ctx, runID, "succeeded", "", new(workflowdb.NewContent(runID, "json", string(resJSON)))); err != nil {
				t.Fatal(err)
			}

			tr := fetchTrace(runID)
			docWriteNodes := 0
			for _, n := range tr.Timeline {
				if n.Name == "doc.write" {
					docWriteNodes++
					if n.ParentID != string(execEntry.ID) {
						t.Fatalf("expected execute child doc.write parentID=%s, got %q", execEntry.ID, n.ParentID)
					}
				}
			}
			if docWriteNodes != 1 {
				t.Fatalf("expected exactly 1 doc.write node in timeline from execute sub-receipt, got %d: %+v", docWriteNodes, tr.Timeline)
			}
			if len(tr.Artifacts) != 1 || tr.Artifacts[0].NodeID != string(docNodeID) || !tr.Artifacts[0].IsPrimary || tr.Artifacts[0].Content != "# Script Report\nBody" {
				t.Fatalf("expected execute-written doc in artifacts, got %+v", tr.Artifacts)
			}
		})

		t.Run("M7_last_edited_non_analyze_doc_is_primary_report", func(t *testing.T) {
			collector := model.NewRunCollector()
			runCtx := model.WithRunCollector(adminCtx, collector)

			resA, err := ws.WriteFile(runCtx, model.WorkspaceFileWrite{Path: "/m7/report-a", Content: "# Report A v1\n", IfNoneMatch: "*"})
			if err != nil || resA.Status != "committed" {
				t.Fatalf("write A: %+v %v", resA, err)
			}
			resB, err := ws.WriteFile(runCtx, model.WorkspaceFileWrite{Path: "/m7/notes-b", Content: "# Notes B\n", IfNoneMatch: "*"})
			if err != nil || resB.Status != "committed" {
				t.Fatalf("write B: %+v %v", resB, err)
			}
			editA, err := ws.EditDocument(runCtx, model.WorkspaceDocumentEdit{
				Path:  "/m7/report-a",
				Edits: []model.WorkspaceTextEdit{{OldText: "# Report A v1", NewText: "# Report A Final"}},
			})
			if err != nil || editA.Status != "committed" {
				t.Fatalf("edit A: %+v %v", editA, err)
			}

			runID := base.NewRunID()
			t0 := sqltype.NormalizeTime(time.Now().Add(-5 * time.Second))
			cfgJSON, _ := sqltype.EncodeJSON(model.RunConfig{Name: "M7 Recency", Subject: auth.LocalAdmin, Action: &model.AutomationAction{Kind: "agent"}})
			if err := wfStore.CreateRun(ctx, executionmodel.Run{ID: runID, OriginKind: model.RunOriginAPI, Status: "running", Config: cfgJSON, MaxParallel: 2, StartedAt: t0}); err != nil {
				t.Fatal(err)
			}
			factsJSON, _ := json.Marshal(collector.Facts())
			if err := wfStore.FinishRun(ctx, runID, "succeeded", "", new(workflowdb.NewContent(runID, "json", `{"text":"done"}`)), workflowdb.WithFacts(new(workflowdb.NewContent(runID, "run_facts", string(factsJSON))))); err != nil {
				t.Fatal(err)
			}

			spy := &countingWorkspace{WorkspaceService: ws}
			spyExecSvc := execution.New(store, wfStore, nil, agents)
			spyExecSvc.SetScriptStore(scriptStore)
			spyExecSvc.SetWorkspaceReader(spy)
			spySvc := &Service{executions: spyExecSvc, workspace: spy}
			spyRouter := gin.New()
			spyRouter.GET("/api/v1/runs/:runID/trace", func(c *gin.Context) {
				c.Request = c.Request.WithContext(adminCtx)
				spySvc.handleRunTrace(c)
			})
			rec := httptest.NewRecorder()
			spyRouter.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/runs/"+string(runID)+"/trace", nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("GET /trace = %d: %s", rec.Code, rec.Body.String())
			}
			var resp struct {
				Data RunTraceResp `json:"data"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}
			if got := spy.reads.Load(); got != 1 {
				t.Fatalf("M7 /trace called workspace.Read %d times, want 1", got)
			}
			if len(resp.Data.Artifacts) != 2 {
				t.Fatalf("expected 2 artifacts (A and B), got %+v", resp.Data.Artifacts)
			}
			byPath := map[string]TraceArtifactResp{}
			for _, art := range resp.Data.Artifacts {
				byPath[art.Path] = art
			}
			if a := byPath["/m7/report-a"]; !a.IsPrimary || !strings.Contains(a.Content, "# Report A Final") {
				t.Fatalf("expected /m7/report-a to be primary report with edited content, got %+v", a)
			}
			if b := byPath["/m7/notes-b"]; b.IsPrimary || b.Content != "" {
				t.Fatalf("expected /m7/notes-b to be secondary without content, got %+v", b)
			}
		})

		t.Run("legacy_doc_write_fallback_without_run_facts", func(t *testing.T) {
			docPath := "/collections/Legacy/WeeklyReport.md"
			docRes, err := ws.WriteFile(adminCtx, model.WorkspaceFileWrite{
				Path:        docPath,
				Content:     "# Legacy Weekly Report\nFull body from Library.",
				IfNoneMatch: "*",
			})
			if err != nil || docRes.Status != "committed" {
				t.Fatalf("seed legacy doc: %+v %v", docRes, err)
			}
			docNodeID := docRes.Items[0].NodeID

			runID := base.NewRunID()
			t0 := sqltype.NormalizeTime(time.Now().Add(-5 * time.Second))
			cfgJSON, _ := sqltype.EncodeJSON(model.RunConfig{Name: "Legacy Analysis", Subject: auth.LocalAdmin, Action: &model.AutomationAction{Kind: "agent"}})
			if err := wfStore.CreateRun(ctx, executionmodel.Run{ID: runID, OriginKind: model.RunOriginAPI, Status: "running", Config: cfgJSON, MaxParallel: 2, StartedAt: t0}); err != nil {
				t.Fatal(err)
			}
			sess, err := agentStore.Resolve(ctx, "", "", "")
			if err != nil {
				t.Fatal(err)
			}
			inEntry := agentmodel.Entry{ID: base.NewAgentEntryID(), SessionID: sess.ID, Kind: "message", Role: "user", Source: "input", RunID: runID, Status: "succeeded", StartedAt: t0}
			inEntry.InputEntryID = inEntry.ID
			if err := agentStore.Append(ctx, &inEntry); err != nil {
				t.Fatal(err)
			}

			writeReq := trace.Content{ID: base.NewTraceContentID(), AgentSessionID: sess.ID, Format: "json", Data: `{"arguments":{"path":"` + docPath + `","content":"# Legacy Weekly Report\nFull body from Library."}}`}
			writeOutMsg, _ := json.Marshal([]llm.Message{{Role: llm.RoleTool, Parts: []llm.Part{{Type: llm.PartText, Text: `{"status":"committed","items":[{"path":"` + docPath + `","nodeID":"` + string(docNodeID) + `","action":"write","status":"applied"}]}`}}}})
			writeOut := trace.Content{ID: base.NewTraceContentID(), AgentSessionID: sess.ID, Format: "json", Data: string(writeOutMsg)}
			writeEntry := agentmodel.Entry{
				ID: base.NewAgentEntryID(), SessionID: sess.ID, InputEntryID: inEntry.ID, Kind: "message",
				Role: "tool", Source: "tool", RunID: runID, ToolID: "doc.write", Status: "succeeded",
				RequestContentID: writeReq.ID, ContentID: writeOut.ID,
				StartedAt: t0.Add(time.Second), FinishedAt: t0.Add(2 * time.Second),
			}
			mkdirReq := trace.Content{ID: base.NewTraceContentID(), AgentSessionID: sess.ID, Format: "json", Data: `{"arguments":{"path":"/collections/Legacy/sub","mkdir":true}}`}
			mkdirEntry := agentmodel.Entry{
				ID: base.NewAgentEntryID(), SessionID: sess.ID, InputEntryID: inEntry.ID, Kind: "message",
				Role: "tool", Source: "tool", RunID: runID, ToolID: "doc.write", Status: "succeeded",
				RequestContentID: mkdirReq.ID,
				StartedAt:        t0.Add(3 * time.Second), FinishedAt: t0.Add(4 * time.Second),
			}
			if err := agentStore.Append(ctx, &writeEntry, writeReq, writeOut); err != nil {
				t.Fatal(err)
			}
			if err := agentStore.Append(ctx, &mkdirEntry, mkdirReq); err != nil {
				t.Fatal(err)
			}
			if err := wfStore.FinishRun(ctx, runID, "succeeded", "", new(workflowdb.NewContent(runID, "json", `{"text":"Short reply summary"}`))); err != nil {
				t.Fatal(err)
			}

			spy := &countingWorkspace{WorkspaceService: ws}
			spyExecSvc := execution.New(store, wfStore, nil, agents)
			spyExecSvc.SetScriptStore(scriptStore)
			spyExecSvc.SetWorkspaceReader(spy)
			spySvc := &Service{executions: spyExecSvc, workspace: spy}
			spyRouter := gin.New()
			spyRouter.GET("/api/v1/runs/:runID/trace", func(c *gin.Context) {
				c.Request = c.Request.WithContext(adminCtx)
				spySvc.handleRunTrace(c)
			})
			rec := httptest.NewRecorder()
			spyRouter.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/runs/"+string(runID)+"/trace", nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("GET /trace = %d: %s", rec.Code, rec.Body.String())
			}
			var resp struct {
				Data RunTraceResp `json:"data"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}
			if got := spy.reads.Load(); got != 1 {
				t.Fatalf("legacy /trace called workspace.Read %d times, want 1", got)
			}
			if len(resp.Data.Artifacts) != 1 {
				t.Fatalf("expected 1 legacy doc artifact, got %+v", resp.Data.Artifacts)
			}
			art := resp.Data.Artifacts[0]
			if !art.IsPrimary || art.NodeID != string(docNodeID) || art.Path != docPath || !strings.Contains(art.Content, "Full body from Library.") {
				t.Fatalf("unexpected legacy primary report artifact: %+v", art)
			}
		})

		t.Run("run_facts_gaps_surfaced_in_trace", func(t *testing.T) {
			collector := model.NewRunCollector()
			chID := base.NewChannelID()
			collector.AddGaps(model.RunGap{
				ChannelID:  chID,
				SessionID:  "grp_gap",
				Start:      "2026-12-08T10:00:00.123456Z",
				End:        "2026-12-08T11:00:00.654321Z",
				StartMsgID: "m_10",
				EndMsgID:   "m_25",
				Error:      "schema validation failed after split",
			})

			runID := base.NewRunID()
			t0 := sqltype.NormalizeTime(time.Now().Add(-5 * time.Second))
			cfgJSON, _ := sqltype.EncodeJSON(model.RunConfig{Name: "Gap Run", Subject: auth.LocalAdmin, Action: &model.AutomationAction{Kind: "agent"}})
			if err := wfStore.CreateRun(ctx, executionmodel.Run{ID: runID, OriginKind: model.RunOriginAPI, Status: "running", Config: cfgJSON, MaxParallel: 2, StartedAt: t0}); err != nil {
				t.Fatal(err)
			}
			factsJSON, _ := json.Marshal(collector.Facts())
			if err := wfStore.FinishRun(ctx, runID, "succeeded", "", new(workflowdb.NewContent(runID, "json", `{"text":"done with gaps"}`)), workflowdb.WithFacts(new(workflowdb.NewContent(runID, "run_facts", string(factsJSON))))); err != nil {
				t.Fatal(err)
			}

			gapSvc := &Service{executions: execSvc, workspace: ws}
			gapRouter := gin.New()
			gapRouter.GET("/api/v1/runs/:runID/trace", func(c *gin.Context) {
				c.Request = c.Request.WithContext(adminCtx)
				gapSvc.handleRunTrace(c)
			})
			rec := httptest.NewRecorder()
			gapRouter.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/runs/"+string(runID)+"/trace", nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("GET /trace = %d: %s", rec.Code, rec.Body.String())
			}
			var resp struct {
				Data RunTraceResp `json:"data"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}
			if len(resp.Data.Run.Gaps) != 1 {
				t.Fatalf("expected 1 gap in /runs/{id}/trace, got %+v", resp.Data.Run.Gaps)
			}
			g := resp.Data.Run.Gaps[0]
			if g.ChannelID != string(chID) || g.SessionID != "grp_gap" || g.StartMsgID != "m_10" || g.EndMsgID != "m_25" || !strings.Contains(g.Error, "schema validation failed") {
				t.Fatalf("unexpected gap in trace: %+v", g)
			}
		})
	})
}
