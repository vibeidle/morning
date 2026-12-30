package task

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/agent"
	agentdb "github.com/vibeidle/morning/internal/agent/db"
	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	morninghttp "github.com/vibeidle/morning/internal/morning/http"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/admin"
	"github.com/vibeidle/morning/internal/morning/service/ai"
	"github.com/vibeidle/morning/internal/morning/service/apikey"
	"github.com/vibeidle/morning/internal/morning/service/execution"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	executionmodel "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

func newContinueTestHandler(t *testing.T, accounts *admin.Service, keys *apikey.Service, execSvc *execution.Service, taskSvc *Service) http.Handler {
	t.Helper()
	gin.SetMode(gin.TestMode)
	logs, err := xlog.Open(xlog.LogConfig{Level: "disabled"})
	if err != nil {
		t.Fatalf("xlog.Open: %v", err)
	}
	t.Cleanup(func() { _ = logs.Close() })
	if taskSvc != nil && execSvc != nil {
		taskSvc.SetContinueTargetReader(execSvc.ResolveContinueTarget)
		execSvc.SetActiveRunOutputs(taskSvc.ActiveRunOutputs)
	}
	httpSvc, err := morninghttp.New(morninghttp.Deps{
		Config: baseconf.HTTPConfig{
			Addr:                     "127.0.0.1:0",
			ReadHeaderTimeoutSeconds: 5,
			ReadTimeoutSeconds:       30,
			WriteTimeoutSeconds:      30,
			IdleTimeoutSeconds:       60,
			ShutdownTimeoutSeconds:   5,
			MaxHeaderBytes:           1048576,
		},
		Logs:          logs,
		Auth:          traceTestAuth{},
		Accounts:      accounts,
		Keys:          keys,
		JWT:           traceTestJWT{},
		Channels:      traceTestChannels{},
		Executions:    execSvc,
		AgentSessions: execSvc,
		Automations:   taskSvc,
	})
	if err != nil {
		t.Fatalf("http.New: %v", err)
	}
	return httpSvc.Handler()
}

func postContinueRun(t *testing.T, handler http.Handler, runID base.RunID, body string) (int, morninghttp.RunResp, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/runs/"+string(runID)+"/continue", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	handler.ServeHTTP(rec, req)
	var env struct {
		Code string              `json:"code"`
		Data morninghttp.RunResp `json:"data"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &env)
	return rec.Code, env.Data, rec.Body.String()
}

func TestRunContinuePreservesSessionContextCacheKeyAndParentLink(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		agentStore := agentdb.New(h)
		if err := agentStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		agents := agent.NewService(agentStore)
		t.Cleanup(agents.Close)

		keys := apikey.New(store)
		accounts, err := admin.New(ctx, store, nil, keys, "", "")
		if err != nil {
			t.Fatal(err)
		}
		service := windowFixture(t, h, store, emptyChannels{}, nil, &recordingPublisher{})
		service.accounts = accounts
		ws := workspace.New(store, nil)
		if err := ws.Initialize(ctx); err != nil {
			t.Fatal(err)
		}
		registry, err := agenttool.NewRegistry(morningtool.WorkspaceEntries(accounts, ws))
		if err != nil {
			t.Fatal(err)
		}
		aiSvc := ai.New(store, nil, registry, nil)
		catalog := morningtool.NewCatalog(accounts, aiSvc, registry, nil)
		if err := registry.Register(catalog.Entries()...); err != nil {
			t.Fatal(err)
		}

		skill := model.Skill{ID: base.SkillID("cont-skill"), Name: "Continuation Skill", Content: "Always remember prior facts."}
		if err := store.CreateSkill(ctx, &skill); err != nil {
			t.Fatal(err)
		}

		type turnRecord struct {
			instructions string
			cacheKey     string
			messages     []string
		}
		var mu sync.Mutex
		var turns []turnRecord
		var callCount atomic.Int32
		modelFn := historyModelFunc(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			n := callCount.Add(1)
			msgs := make([]string, 0, len(req.Messages))
			for _, m := range req.Messages {
				msgs = append(msgs, string(m.Role)+":"+m.Text())
			}
			mu.Lock()
			turns = append(turns, turnRecord{
				instructions: req.Instructions,
				cacheKey:     req.CacheKey,
				messages:     msgs,
			})
			mu.Unlock()
			switch n {
			case 1:
				return llm.Response{
					Status:  "completed",
					Text:    "Initial summary: secret_code=BLUE-42",
					Message: llm.TextMessage(llm.RoleAssistant, "Initial summary: secret_code=BLUE-42"),
					Usage:   &llm.Usage{Input: 100, Output: 20, Total: 120},
				}, nil
			case 2:
				return llm.Response{
					Status:  "completed",
					Text:    "Continued with BLUE-42 cleanly.",
					Message: llm.TextMessage(llm.RoleAssistant, "Continued with BLUE-42 cleanly."),
					Usage:   &llm.Usage{Input: 150, CacheRead: 100, Output: 25, Total: 175},
				}, nil
			default:
				return llm.Response{}, errors.ErrUpstream.New("simulated mid-run model error")
			}
		})

		fixedModel := llm.ResolvedModel{
			ModelID:   "fixture",
			Protocol:  "openai-responses",
			ForwardID: "fixture",
			Info:      llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, ToolCalling: true},
		}
		service.SetAgentRuntime(catalog, fixedResources{model: fixedModel}, modelFn, agents, nil)
		execSvc := execution.New(store, service.records, service.engine, agents)
		handler := newContinueTestHandler(t, accounts, keys, execSvc, service)

		run1ID := base.NewRunID()
		chID := retryChannel(t, store, "cont-ch")
		rawCfg1, err := sqltype.EncodeJSON(model.RunConfig{
			Name:    "Analyze VIP Room",
			Subject: auth.LocalAdmin,
			Origin:  model.RunOrigin{Kind: model.RunOriginAPI, Subject: auth.LocalAdmin},
			Action: &model.AutomationAction{
				Kind:     "agent",
				Prompt:   "/" + string(skill.ID) + "\n\nSummarize initial messages.",
				MaxSteps: 8,
			},
			Sessions: []model.SessionRef{{ChannelID: chID, SessionID: "vip"}},
			MaxSteps: 8,
		})
		if err != nil {
			t.Fatal(err)
		}
		admitted1, err := service.AdmitOneOff(ctx, model.RunAssignment{
			ID:         run1ID,
			Lane:       string(run1ID),
			Subject:    auth.LocalAdmin,
			OriginKind: model.RunOriginAPI,
			Config:     rawCfg1,
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := service.engine.Wait(ctx, admitted1.ID); err != nil {
			t.Fatal(err)
		}

		detail1 := fetchRunDetail(t, handler, run1ID)
		trace1 := fetchRunTrace(t, handler, run1ID)
		if detail1.AgentLoopSessionID == "" || trace1.Run.AgentLoopSessionID != detail1.AgentLoopSessionID {
			t.Fatalf("expected matching agentLoopSessionID on Run 1 detail=%q trace=%q", detail1.AgentLoopSessionID, trace1.Run.AgentLoopSessionID)
		}
		if detail1.ContinuesRunID != "" || trace1.Run.ContinuesRunID != "" {
			t.Fatalf("expected empty continuesRunID on Run 1: detail=%q trace=%q", detail1.ContinuesRunID, trace1.Run.ContinuesRunID)
		}

		code, contResp, rawBody := postContinueRun(t, handler, run1ID, `{"prompt":"Now expand on BLUE-42.","maxSteps":12}`)
		if code != http.StatusOK {
			t.Fatalf("POST /continue = %d: %s", code, rawBody)
		}
		run2ID := base.RunID(contResp.ID)
		if run2ID == "" || run2ID == run1ID {
			t.Fatalf("unexpected continuation run ID: %+v", contResp)
		}
		if contResp.ContinuesRunID != string(run1ID) || contResp.AgentLoopSessionID != detail1.AgentLoopSessionID {
			t.Fatalf("continuation response metadata mismatch: %+v", contResp)
		}
		if err := service.engine.Wait(ctx, run2ID); err != nil {
			t.Fatal(err)
		}

		detail2 := fetchRunDetail(t, handler, run2ID)
		trace2 := fetchRunTrace(t, handler, run2ID)
		if detail2.Status != "succeeded" {
			t.Fatalf("run2 status = %s (%s)", detail2.Status, detail2.Error)
		}
		if detail2.AgentLoopSessionID != detail1.AgentLoopSessionID || trace2.Run.AgentLoopSessionID != detail1.AgentLoopSessionID {
			t.Fatalf("run2 did not reuse agentLoopSessionID: detail=%q trace=%q want=%q", detail2.AgentLoopSessionID, trace2.Run.AgentLoopSessionID, detail1.AgentLoopSessionID)
		}
		if detail2.ContinuesRunID != string(run1ID) || trace2.Run.ContinuesRunID != string(run1ID) || trace2.Run.OriginSummary.ContinuesRunID != string(run1ID) {
			t.Fatalf("run2 continuesRunID mismatch: detail=%q trace=%q originSummary=%q", detail2.ContinuesRunID, trace2.Run.ContinuesRunID, trace2.Run.OriginSummary.ContinuesRunID)
		}

		mu.Lock()
		if len(turns) != 2 {
			t.Fatalf("expected 2 model turns, got %d", len(turns))
		}
		turn1, turn2 := turns[0], turns[1]
		mu.Unlock()

		wantCacheKey := "agent-session:" + detail1.AgentLoopSessionID
		if turn1.cacheKey != wantCacheKey || turn2.cacheKey != wantCacheKey {
			t.Fatalf("Prompt Cache key mismatch: turn1=%q turn2=%q want=%q", turn1.cacheKey, turn2.cacheKey, wantCacheKey)
		}
		if turn1.instructions != turn2.instructions || !strings.Contains(turn2.instructions, "Always remember prior facts.") {
			t.Fatalf("continuation drifted instructions or dropped skill:\nt1=%q\nt2=%q", turn1.instructions, turn2.instructions)
		}
		joinedTurn2 := strings.Join(turn2.messages, "\n")
		if !strings.Contains(joinedTurn2, "Summarize initial messages.") || !strings.Contains(joinedTurn2, "Initial summary: secret_code=BLUE-42") || !strings.Contains(joinedTurn2, "Now expand on BLUE-42.") {
			t.Fatalf("continuation lost prior session messages:\n%s", joinedTurn2)
		}

		failRunID := base.NewRunID()
		rawFailCfg, err := sqltype.EncodeJSON(model.RunConfig{
			Name:    "Failing Agent Run",
			Subject: auth.LocalAdmin,
			Origin:  model.RunOrigin{Kind: model.RunOriginAPI, Subject: auth.LocalAdmin},
			Action:  &model.AutomationAction{Kind: "agent", Prompt: "This will fail.", MaxSteps: 4},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := service.AdmitOneOff(ctx, model.RunAssignment{
			ID:         failRunID,
			Lane:       string(failRunID),
			Subject:    auth.LocalAdmin,
			OriginKind: model.RunOriginAPI,
			Config:     rawFailCfg,
		}, nil); err != nil {
			t.Fatal(err)
		}
		if err := service.engine.Wait(ctx, failRunID); err != nil {
			t.Fatal(err)
		}
		failDetail := fetchRunDetail(t, handler, failRunID)
		if failDetail.Status != "failed" || failDetail.AgentLoopSessionID == "" {
			t.Fatalf("failed agent Run must still record AgentLoopSessionID: status=%s sid=%q", failDetail.Status, failDetail.AgentLoopSessionID)
		}
	})
}

func TestRunContinueConcurrent409ZeroFailedRuns(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		agentStore := agentdb.New(h)
		if err := agentStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		agents := agent.NewService(agentStore)
		t.Cleanup(agents.Close)

		keys := apikey.New(store)
		accounts, err := admin.New(ctx, store, nil, keys, "", "")
		if err != nil {
			t.Fatal(err)
		}
		service := windowFixture(t, h, store, emptyChannels{}, nil, &recordingPublisher{})
		service.accounts = accounts
		ws := workspace.New(store, nil)
		if err := ws.Initialize(ctx); err != nil {
			t.Fatal(err)
		}
		registry, err := agenttool.NewRegistry(morningtool.WorkspaceEntries(accounts, ws))
		if err != nil {
			t.Fatal(err)
		}
		aiSvc := ai.New(store, nil, registry, nil)
		catalog := morningtool.NewCatalog(accounts, aiSvc, registry, nil)
		if err := registry.Register(catalog.Entries()...); err != nil {
			t.Fatal(err)
		}

		blockRun2 := make(chan struct{})
		run2Entered := make(chan struct{}, 1)
		var calls atomic.Int32
		modelFn := historyModelFunc(func(callCtx context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			n := calls.Add(1)
			if n == 2 {
				select {
				case run2Entered <- struct{}{}:
				default:
				}
				select {
				case <-blockRun2:
				case <-callCtx.Done():
					return llm.Response{}, callCtx.Err()
				}
			}
			return llm.Response{
				Status:  "completed",
				Text:    "ok",
				Message: llm.TextMessage(llm.RoleAssistant, "ok"),
			}, nil
		})

		fixedModel := llm.ResolvedModel{
			ModelID:   "fixture",
			Protocol:  "openai-responses",
			ForwardID: "fixture",
			Info:      llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, ToolCalling: true},
		}
		service.SetAgentRuntime(catalog, fixedResources{model: fixedModel}, modelFn, agents, nil)
		execSvc := execution.New(store, service.records, service.engine, agents)
		handler := newContinueTestHandler(t, accounts, keys, execSvc, service)

		run1ID := base.NewRunID()
		rawCfg1, err := sqltype.EncodeJSON(model.RunConfig{
			Name:    "Concurrency Base",
			Subject: auth.LocalAdmin,
			Origin:  model.RunOrigin{Kind: model.RunOriginAPI, Subject: auth.LocalAdmin},
			Action:  &model.AutomationAction{Kind: "agent", Prompt: "Initial pass.", MaxSteps: 4},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := service.AdmitOneOff(ctx, model.RunAssignment{
			ID:         run1ID,
			Lane:       string(run1ID),
			Subject:    auth.LocalAdmin,
			OriginKind: model.RunOriginAPI,
			Config:     rawCfg1,
		}, nil); err != nil {
			t.Fatal(err)
		}
		if err := service.engine.Wait(ctx, run1ID); err != nil {
			t.Fatal(err)
		}

		type res struct {
			code int
			run  morninghttp.RunResp
			body string
		}
		results := make([]res, 2)
		startGate := make(chan struct{})
		var wg sync.WaitGroup
		for i := range 2 {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-startGate
				code, runResp, body := postContinueRun(t, handler, run1ID, `{"prompt":"Concurrent follow-up"}`)
				results[idx] = res{code: code, run: runResp, body: body}
			}(i)
		}
		close(startGate)
		wg.Wait()

		okCount, conflictCount := 0, 0
		var run2ID base.RunID
		for _, r := range results {
			switch r.code {
			case http.StatusOK:
				okCount++
				run2ID = base.RunID(r.run.ID)
			case http.StatusConflict:
				conflictCount++
			default:
				t.Fatalf("unexpected status %d: %s", r.code, r.body)
			}
		}
		if okCount != 1 || conflictCount != 1 {
			t.Fatalf("concurrent /continue expected 1x200 + 1x409, got ok=%d conflict=%d (%+v)", okCount, conflictCount, results)
		}

		select {
		case <-run2Entered:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for Run 2 to start executing")
		}
		activeCode, _, activeBody := postContinueRun(t, handler, run2ID, `{"prompt":"While running"}`)
		if activeCode != http.StatusConflict {
			t.Fatalf("continuing non-terminal Run 2 returned %d (%s), want 409", activeCode, activeBody)
		}

		close(blockRun2)
		if err := service.engine.Wait(ctx, run2ID); err != nil {
			t.Fatal(err)
		}

		allRuns, err := execSvc.Runs(ctx, executionmodel.RunFilter{}, "", "", 100)
		if err != nil {
			t.Fatal(err)
		}
		if len(allRuns) != 2 {
			t.Fatalf("expected exactly 2 Runs (zero failed Runs from 409 conflict), got %d: %+v", len(allRuns), allRuns)
		}
		for _, r := range allRuns {
			if r.Status != "succeeded" {
				t.Fatalf("expected all admitted runs succeeded, got %s status=%s err=%s", r.ID, r.Status, r.Error)
			}
		}

		code3, resp3, body3 := postContinueRun(t, handler, run2ID, `{"prompt":"Third pass"}`)
		if code3 != http.StatusOK {
			t.Fatalf("third continuation after terminal Run 2 returned %d: %s", code3, body3)
		}
		if err := service.engine.Wait(ctx, base.RunID(resp3.ID)); err != nil {
			t.Fatal(err)
		}
	})
}

func TestRunManageContinueChatWakeAndValidation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		agentStore := agentdb.New(h)
		if err := agentStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		agents := agent.NewService(agentStore)
		t.Cleanup(agents.Close)

		keys := apikey.New(store)
		accounts, err := admin.New(ctx, store, nil, keys, "", "")
		if err != nil {
			t.Fatal(err)
		}
		service := windowFixture(t, h, store, emptyChannels{}, nil, &recordingPublisher{})
		service.accounts = accounts
		ws := workspace.New(store, nil)
		if err := ws.Initialize(ctx); err != nil {
			t.Fatal(err)
		}
		execSvc := execution.New(store, service.records, service.engine, agents)
		service.SetContinueTargetReader(execSvc.ResolveContinueTarget)

		registry, err := agenttool.NewRegistry(morningtool.WorkspaceEntries(accounts, ws))
		if err != nil {
			t.Fatal(err)
		}
		if err := registry.Register(morningtool.AutomationEntries(accounts, service, execSvc)...); err != nil {
			t.Fatal(err)
		}
		aiSvc := ai.New(store, nil, registry, nil)
		catalog := morningtool.NewCatalog(accounts, aiSvc, registry, nil)
		if err := registry.Register(catalog.Entries()...); err != nil {
			t.Fatal(err)
		}

		modelFn := historyModelFunc(func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			return llm.Response{
				Status:  "completed",
				Text:    "chat continue ok",
				Message: llm.TextMessage(llm.RoleAssistant, "chat continue ok"),
			}, nil
		})
		fixedModel := llm.ResolvedModel{
			ModelID:   "fixture",
			Protocol:  "openai-responses",
			ForwardID: "fixture",
			Info:      llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, ToolCalling: true},
		}
		service.SetAgentRuntime(catalog, fixedResources{model: fixedModel}, modelFn, agents, nil)

		chatSessID := "chat_sess_wake_1"
		run1ID := base.NewRunID()
		rawCfg1, err := sqltype.EncodeJSON(model.RunConfig{
			Name:    "Chat Analysis",
			Subject: auth.LocalAdmin,
			Origin:  model.RunOrigin{Kind: model.RunOriginChat, Subject: auth.LocalAdmin, SessionID: chatSessID},
			Action:  &model.AutomationAction{Kind: "agent", Prompt: "Initial chat run.", MaxSteps: 4},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := service.AdmitOneOff(ctx, model.RunAssignment{
			ID:         run1ID,
			Lane:       string(run1ID),
			Subject:    auth.LocalAdmin,
			OriginKind: model.RunOriginChat,
			Config:     rawCfg1,
		}, nil); err != nil {
			t.Fatal(err)
		}
		if err := service.engine.Wait(ctx, run1ID); err != nil {
			t.Fatal(err)
		}

		chatCtx := morningtool.WithAccess(ctx, morningtool.Access{
			Subject:     auth.LocalAdmin,
			ExecutionID: string(base.NewAgentSessionID()),
			ReplyTo:     model.SessionRef{SessionID: chatSessID},
			Management:  true,
		})
		resolved, err := catalog.Resolve(chatCtx, "run.manage")
		if err != nil {
			t.Fatal(err)
		}

		if _, err := catalog.Execute(chatCtx, resolved, jsontext.Value(`{"op":"continue","runID":"`+string(run1ID)+`","prompt":"   "}`)); err == nil {
			t.Fatal("expected error for empty prompt")
		}
		if _, err := catalog.Execute(chatCtx, resolved, jsontext.Value(`{"op":"continue","runID":"`+string(run1ID)+`","prompt":"hi","maxSteps":257}`)); err == nil {
			t.Fatal("expected error for maxSteps > 256")
		}

		outJSON, err := catalog.Execute(chatCtx, resolved, jsontext.Value(`{"op":"continue","runID":"`+string(run1ID)+`","prompt":"Retry failed chunks","maxSteps":16}`))
		if err != nil {
			t.Fatalf("run.manage continue failed: %v", err)
		}
		var out struct {
			ID             base.RunID `json:"id"`
			ContinuesRunID base.RunID `json:"continuesRunID"`
		}
		if err := json.Unmarshal([]byte(outJSON), &out); err != nil {
			t.Fatalf("decode run.manage output: %v (%s)", err, outJSON)
		}
		if out.ID == "" || out.ContinuesRunID != run1ID {
			t.Fatalf("unexpected run.manage continue output: %+v", out)
		}
		if err := service.engine.Wait(ctx, out.ID); err != nil {
			t.Fatal(err)
		}

		delivery, err := store.ChatRunDelivery(ctx, chatSessID, out.ID)
		if err != nil || delivery.RunID != out.ID {
			t.Fatalf("expected ChatRunDelivery for continued Chat run %s, got %+v err=%v", out.ID, delivery, err)
		}
		savedRun2, err := service.records.Run(ctx, out.ID)
		if err != nil {
			t.Fatal(err)
		}
		cfg2, err := savedRun2.Config.Decode[model.RunConfig]()
		if err != nil {
			t.Fatal(err)
		}
		if cfg2.OneOff != nil {
			t.Fatalf("continuation Run must NOT populate OneOff.ParentRunID: %+v", cfg2.OneOff)
		}
		if cfg2.Origin.ContinuesRunID != run1ID || cfg2.ChatWakeOrigin().SessionID != chatSessID {
			t.Fatalf("ChatWakeOrigin broken on continuation: origin=%+v wake=%+v", cfg2.Origin, cfg2.ChatWakeOrigin())
		}

		scriptRunID := base.NewRunID()
		rawScriptCfg, err := sqltype.EncodeJSON(model.RunConfig{
			Name:    "Script Run",
			Subject: auth.LocalAdmin,
			Origin:  model.RunOrigin{Kind: model.RunOriginAPI, Subject: auth.LocalAdmin},
			Action:  &model.AutomationAction{Kind: "script", Code: "export default () => ({ ok: true })"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := service.records.CreateRun(ctx, executionmodel.Run{
			ID:         scriptRunID,
			OriginKind: model.RunOriginAPI,
			Status:     "running",
			Config:     rawScriptCfg,
		}); err != nil {
			t.Fatal(err)
		}
		if err := service.records.FinishRun(ctx, scriptRunID, "succeeded", "", nil); err != nil {
			t.Fatal(err)
		}
		if _, err := service.ContinueRun(ctx, auth.LocalAdmin, model.RunOrigin{Kind: model.RunOriginAPI}, scriptRunID, model.ContinueRunInput{Prompt: "try"}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("continuing script run = %v, want ErrInvalidArgument", err)
		}
	})
}
