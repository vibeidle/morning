package http

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/agent"
	agentdb "github.com/vibeidle/morning/internal/agent/db"
	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/analyze"
	"github.com/vibeidle/morning/internal/morning/service/execution"
	taskservice "github.com/vibeidle/morning/internal/morning/service/task"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/internal/workflow"
	workflowdb "github.com/vibeidle/morning/internal/workflow/db"
	workflowmodel "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

type analyzeHTTPChannelsStub struct {
	ChannelService
	ch   model.Channel
	sess model.Session
}

func (s *analyzeHTTPChannelsStub) GetChannel(_ context.Context, id string) (model.Channel, error) {
	if string(s.ch.ID) != id {
		return model.Channel{}, errors.ErrNotFound
	}
	return s.ch, nil
}

func (s *analyzeHTTPChannelsStub) GetSession(_ context.Context, _ base.ChannelID, key string) (model.Session, error) {
	if s.sess.ID == key {
		return s.sess, nil
	}
	return model.Session{}, errors.ErrNotFound
}

func (s *analyzeHTTPChannelsStub) ListMessages(_ context.Context, _ base.ChannelID, _ model.MessageQuery) (model.MessagePage, error) {
	return model.MessagePage{}, nil
}

func (s *analyzeHTTPChannelsStub) GetGroup(_ context.Context, _, _ string, _ bool) (model.Group, error) {
	return model.Group{}, errors.ErrNotFound
}

func (s *analyzeHTTPChannelsStub) GetContact(_ context.Context, _, _ string, _ bool) (model.Contact, error) {
	return model.Contact{}, errors.ErrNotFound
}

type staticAdminAccounts struct{}

func (staticAdminAccounts) Get(_ context.Context, subject string) (*auth.Principal, error) {
	if subject == auth.LocalAdmin {
		return &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}, nil
	}
	return nil, errors.ErrUnauthenticated
}

func TestHTTPAnalyzeSummarizeUsesAPIOriginAndAdmitsAgentRun(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		wfStore := workflowdb.New(handle)
		if err := wfStore.Migrate(t.Context()); err != nil {
			t.Fatal(err)
		}
		engine, err := workflow.New(t.Context(), wfStore, 1, 4, func(error) {})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(engine.Close)

		ch, err := store.EnsureChannel(t.Context(), "discord", "acct-1")
		if err != nil {
			t.Fatal(err)
		}
		ch.Alias = "Discord工作号"
		channelsStub := &analyzeHTTPChannelsStub{
			ch:   ch,
			sess: model.Session{ID: "vip_group@group", ChannelID: ch.ID, Name: "VIP客户群A", GroupID: "vip_group@group"},
		}
		tasks := taskservice.New(store, staticAdminAccounts{}, nil, engine, wfStore, nil, 60)
		t.Cleanup(tasks.Close)

		analyzeSvc := analyze.New(channelsStub, nil, nil, nil, tasks, nil)
		gin.SetMode(gin.TestMode)
		svc := &Service{channels: channelsStub, analyze: analyzeSvc}
		router := gin.New()
		router.POST("/api/v1/analyze/summarize", svc.requireAnalyze, svc.handleAnalyzeSummarize)

		body := `{"channelID":"` + string(ch.ID) + `","sessionID":"vip_group@group","focus":"重点统计客户报错和付费意愿"}`
		req := httptest.NewRequest(http.MethodPost, "/api/v1/analyze/summarize", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		req = req.WithContext(auth.WithPrincipal(req.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}))
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("POST /api/v1/analyze/summarize = %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Data RunResp `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.Data.ID == "" {
			t.Fatalf("expected non-empty run ID: %+v", resp.Data)
		}
		if resp.Data.OriginKind != model.RunOriginAPI {
			t.Fatalf("OriginKind = %q, want %q", resp.Data.OriginKind, model.RunOriginAPI)
		}

		assignment, err := store.Assignment(t.Context(), base.RunID(resp.Data.ID))
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := assignment.Config.Decode[model.RunConfig]()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Origin.Kind != model.RunOriginAPI || cfg.OneOff != nil {
			t.Fatalf("unexpected origin/oneOff: origin=%+v oneOff=%+v", cfg.Origin, cfg.OneOff)
		}
		if cfg.MaxParallel != 8 || cfg.MaxSteps != 64 {
			t.Fatalf("expected MaxParallel=8 MaxSteps=64, got %d/%d", cfg.MaxParallel, cfg.MaxSteps)
		}
		if cfg.RunKind != model.RunKindAnalysis {
			t.Fatalf("unexpected runKind: %q, want %q", cfg.RunKind, model.RunKindAnalysis)
		}
		if cfg.Action == nil || cfg.Action.Kind != "agent" || !strings.HasPrefix(cfg.Action.Prompt, "/"+string(analyze.SkillAnalyzeSummaryID)+"\n\n") {
			t.Fatalf("unexpected action: %+v", cfg.Action)
		}
		if !strings.Contains(cfg.Action.Prompt, "VIP客户群A") || !strings.Contains(cfg.Action.Prompt, "重点统计客户报错和付费意愿") {
			t.Fatalf("prompt missing display name or focus: %s", cfg.Action.Prompt)
		}
	})
}

func TestChatToolAnalyzeSummarizeCreatesChatRunDelivery(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		wfStore := workflowdb.New(handle)
		if err := wfStore.Migrate(t.Context()); err != nil {
			t.Fatal(err)
		}
		engine, err := workflow.New(t.Context(), wfStore, 1, 4, func(error) {})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(engine.Close)

		ch, err := store.EnsureChannel(t.Context(), "discord", "acct-chat")
		if err != nil {
			t.Fatal(err)
		}
		channelsStub := &analyzeHTTPChannelsStub{
			ch:   ch,
			sess: model.Session{ID: "room_1", ChannelID: ch.ID, Name: "Core Team"},
		}
		tasks := taskservice.New(store, staticAdminAccounts{}, nil, engine, wfStore, nil, 60)
		t.Cleanup(tasks.Close)

		analyzeSvc := analyze.New(channelsStub, nil, nil, nil, tasks, nil)
		entries := morningtool.AnalyzeEntries(staticAdminAccounts{}, analyzeSvc, channelsStub)
		var summarizeEntry agenttool.Entry
		for _, e := range entries {
			if e.Definition.ID == "analyze.summarize" {
				summarizeEntry = e
			}
		}
		if summarizeEntry.Definition.ID == "" {
			t.Fatal("analyze.summarize entry not registered")
		}

		chatSessID := "chat_sess_42"
		ctx := morningtool.WithAccess(t.Context(), morningtool.Access{
			Subject:       auth.LocalAdmin,
			Management:    true,
			ChatSessionID: chatSessID,
			ReplyTo:       model.SessionRef{SessionID: chatSessID},
			ExecutionID:   string(base.NewAgentSessionID()),
		})
		rawOut, err := summarizeEntry.Execute(ctx, agenttool.ResolvedTool{}, []byte(`{"channelID":"`+string(ch.ID)+`","sessionID":"room_1","focus":"check risks"}`))
		if err != nil {
			t.Fatalf("analyze.summarize tool failed: %v", err)
		}
		var out struct {
			RunID      base.RunID `json:"runID"`
			OriginKind string     `json:"originKind"`
		}
		if err := json.Unmarshal([]byte(rawOut), &out); err != nil || out.RunID == "" {
			t.Fatalf("unexpected tool output: %s (%v)", rawOut, err)
		}
		if out.OriginKind != model.RunOriginChat {
			t.Fatalf("OriginKind = %q, want %q", out.OriginKind, model.RunOriginChat)
		}

		delivery, err := store.ChatRunDelivery(t.Context(), chatSessID, out.RunID)
		if err != nil {
			t.Fatalf("expected chat_run_deliveries row to be auto-created: %v", err)
		}
		if delivery.Status != "pending" {
			t.Fatalf("delivery.Status = %q, want pending", delivery.Status)
		}
	})
}

func TestRunTraceMountsAnalyzeMapChunkStepsUnderParentWithUsage(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		wfStore := workflowdb.New(handle)
		if err := wfStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		agStore := agentdb.New(handle)
		if err := agStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		agents := agent.NewService(agStore)
		t.Cleanup(agents.Close)

		runID := base.NewRunID()
		t0 := sqltype.NormalizeTime(time.Date(2026, 12, 8, 15, 0, 0, 0, time.UTC))
		cfgJSON, _ := sqltype.EncodeJSON(model.RunConfig{
			Name:        "分析总结 · VIP客户群A",
			Origin:      model.RunOrigin{Kind: model.RunOriginAPI},
			RunKind:     model.RunKindAnalysis,
			Action:      &model.AutomationAction{Kind: "agent", Prompt: "/" + string(analyze.SkillAnalyzeSummaryID) + "\n\nAnalyze VIP room."},
			MaxParallel: 4,
		})
		if err := wfStore.CreateRun(ctx, workflowmodel.Run{
			ID: runID, OriginKind: model.RunOriginAPI, Status: "running", Config: cfgJSON, MaxParallel: 4, StartedAt: t0,
		}); err != nil {
			t.Fatal(err)
		}

		sess, err := agStore.Resolve(ctx, "", "", "")
		if err != nil {
			t.Fatal(err)
		}
		toolEntry := agentmodel.Entry{
			ID:         base.NewAgentEntryID(),
			SessionID:  sess.ID,
			Kind:       "message",
			Role:       "tool",
			Source:     "tool",
			RunID:      runID,
			ToolID:     "analyze.map",
			Status:     "succeeded",
			StartedAt:  t0.Add(time.Second),
			FinishedAt: t0.Add(4 * time.Second),
		}
		if err := agStore.Append(ctx, &toolEntry); err != nil {
			t.Fatal(err)
		}

		for i := range 2 {
			stepID := base.NewStepRunID()
			inRaw, _ := json.Marshal(map[string]any{"parentID": string(toolEntry.ID), "chunkIndex": i + 1, "totalChunks": 2, "messageCount": 10})
			outRaw, _ := json.Marshal(map[string]any{"chunkIndex": i + 1, "itemCount": 3, "usage": map[string]any{"input": 100, "output": 50, "total": 150}})
			inContent := workflowdb.NewContent(runID, "json", string(inRaw))
			outContent := workflowdb.NewContent(runID, "json", string(outRaw))
			if err := wfStore.CreateStep(ctx, workflowmodel.StepRun{
				ID: stepID, RunID: runID, Name: "analyze.map/chunk_" + string(rune('1'+i)) + "_2", Status: "pending", CreatedAt: t0.Add(time.Duration(i+2) * time.Second),
			}, &inContent); err != nil {
				t.Fatal(err)
			}
			if err := wfStore.StartStep(ctx, stepID); err != nil {
				t.Fatal(err)
			}
			if err := wfStore.FinishStep(ctx, stepID, "succeeded", "", &outContent); err != nil {
				t.Fatal(err)
			}
		}
		if err := wfStore.FinishRun(ctx, runID, "succeeded", "", nil); err != nil {
			t.Fatal(err)
		}

		execSvc := execution.New(store, wfStore, nil, agents)
		gin.SetMode(gin.TestMode)
		svc := &Service{executions: execSvc}
		router := gin.New()
		router.GET("/api/v1/runs/:runID/trace", svc.handleRunTrace)

		req := httptest.NewRequest(http.MethodGet, "/api/v1/runs/"+string(runID)+"/trace", nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /trace = %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Data RunTraceResp `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		chunkCount := 0
		for _, node := range resp.Data.Timeline {
			if strings.HasPrefix(node.Name, "analyze.map/chunk_") {
				chunkCount++
				if node.ParentID != string(toolEntry.ID) {
					t.Fatalf("chunk node %s parentID = %q, want %q", node.Name, node.ParentID, toolEntry.ID)
				}
				if node.Usage == nil || node.Usage.Total != 150 {
					t.Fatalf("chunk node %s usage = %+v, want total=150", node.Name, node.Usage)
				}
			}
		}
		if chunkCount != 2 {
			t.Fatalf("expected 2 mounted analyze.map chunk nodes in trace timeline, got %d (%+v)", chunkCount, resp.Data.Timeline)
		}
	})
}

func TestHTTPAnalyzeSummarizeLanguageAndAcceptLanguageFallback(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		wfStore := workflowdb.New(handle)
		if err := wfStore.Migrate(t.Context()); err != nil {
			t.Fatal(err)
		}
		engine, err := workflow.New(t.Context(), wfStore, 1, 4, func(error) {})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(engine.Close)

		ch, err := store.EnsureChannel(t.Context(), "wechat", "acct-lang")
		if err != nil {
			t.Fatal(err)
		}
		channelsStub := &analyzeHTTPChannelsStub{
			ch:   ch,
			sess: model.Session{ID: "grp_lang", ChannelID: ch.ID, Name: "Tea Room", GroupID: "grp_lang"},
		}
		tasks := taskservice.New(store, staticAdminAccounts{}, nil, engine, wfStore, nil, 60)
		t.Cleanup(tasks.Close)

		analyzeSvc := analyze.New(channelsStub, nil, nil, nil, tasks, nil)
		gin.SetMode(gin.TestMode)
		svc := &Service{channels: channelsStub, analyze: analyzeSvc}
		router := gin.New()
		router.POST("/api/v1/analyze/summarize", svc.requireAnalyze, svc.handleAnalyzeSummarize)

		postAndGetPrompt := func(body, acceptLang string) string {
			t.Helper()
			req := httptest.NewRequest(http.MethodPost, "/api/v1/analyze/summarize", bytes.NewBufferString(body))
			req.Header.Set("Content-Type", "application/json")
			if acceptLang != "" {
				req.Header.Set("Accept-Language", acceptLang)
			}
			req = req.WithContext(auth.WithPrincipal(req.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}))
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("POST /api/v1/analyze/summarize = %d: %s", rec.Code, rec.Body.String())
			}
			var resp struct {
				Data RunResp `json:"data"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}
			assignment, err := store.Assignment(t.Context(), base.RunID(resp.Data.ID))
			if err != nil {
				t.Fatal(err)
			}
			cfg, err := assignment.Config.Decode[model.RunConfig]()
			if err != nil {
				t.Fatal(err)
			}
			return cfg.Action.Prompt
		}

		pExplicit := postAndGetPrompt(
			`{"channelID":"`+string(ch.ID)+`","sessionID":"grp_lang","language":"zh-Hans"}`,
			"en-US,en;q=0.9",
		)
		if !strings.Contains(pExplicit, "Simplified Chinese (简体中文)") {
			t.Fatalf("explicit body language must take precedence over Accept-Language, got:\n%s", pExplicit)
		}

		pHeader := postAndGetPrompt(
			`{"channelID":"`+string(ch.ID)+`","sessionID":"grp_lang"}`,
			"zh-CN,zh;q=0.9,en;q=0.8",
		)
		if !strings.Contains(pHeader, "Simplified Chinese (简体中文)") {
			t.Fatalf("missing body language must fall back to Accept-Language primary tag, got:\n%s", pHeader)
		}

		pWildcard := postAndGetPrompt(
			`{"channelID":"`+string(ch.ID)+`","sessionID":"grp_lang"}`,
			"*",
		)
		if strings.Contains(pWildcard, "Morning app language") {
			t.Fatalf("wildcard Accept-Language must be ignored, got:\n%s", pWildcard)
		}
	})
}
