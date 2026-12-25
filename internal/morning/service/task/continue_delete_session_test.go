package task

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/agent"
	agentdb "github.com/vibeidle/morning/internal/agent/db"
	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/admin"
	"github.com/vibeidle/morning/internal/morning/service/ai"
	"github.com/vibeidle/morning/internal/morning/service/apikey"
	"github.com/vibeidle/morning/internal/morning/service/execution"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/internal/workflow"
	executionmodel "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// TestWave4M1ContinueAndDeleteMutualExclusion verifies M1:
// ContinueRun admission and DeleteRun zero-ref agent_session cleanup share a per-session mutual exclusion boundary:
//  1. When ContinueRun commits a queued assignment while Delete is racing, agent_session MUST be preserved.
//  2. When Delete finishes removing agent_session before ContinueRun enters admission, ContinueRun MUST be rejected
//     before admitting any assignment (zero queued/failed child runs).
//  3. Once the final referencing Run is canceled and deleted, agent_session is physically cleaned up.
func TestWave4M1ContinueAndDeleteMutualExclusion(t *testing.T) {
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

		blockSlots := make(chan struct{})
		defer func() {
			select {
			case <-blockSlots:
			default:
				close(blockSlots)
			}
		}()

		var blockerCount atomic.Int32
		modelFn := historyModelFunc(func(callCtx context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			return llm.Response{
				Status:  "completed",
				Text:    "Parent context ok",
				Message: llm.TextMessage(llm.RoleAssistant, "Parent context ok"),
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
		service.SetContinueTargetReader(execSvc.ResolveContinueTarget)

		createParent := func(name string) (base.RunID, base.AgentSessionID) {
			t.Helper()
			runID := base.NewRunID()
			rawCfg, err := sqltype.EncodeJSON(model.RunConfig{
				Name:    name,
				Subject: auth.LocalAdmin,
				Origin:  model.RunOrigin{Kind: model.RunOriginAPI, Subject: auth.LocalAdmin},
				Action:  &model.AutomationAction{Kind: "agent", Prompt: "Initial turn", MaxSteps: 4},
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := service.AdmitOneOff(ctx, model.RunAssignment{
				ID:         runID,
				Lane:       string(runID),
				Subject:    auth.LocalAdmin,
				OriginKind: model.RunOriginAPI,
				Config:     rawCfg,
			}, nil); err != nil {
				t.Fatal(err)
			}
			waitRunTerminal(t, ctx, service, runID)
			entries, err := agentStore.RunEntries(ctx, runID)
			if err != nil || len(entries) == 0 {
				t.Fatalf("expected agent entries for %s: len=%d err=%v", runID, len(entries), err)
			}
			return runID, entries[0].SessionID
		}

		parent1, sess1 := createParent("M1 Parent Queued During Cleanup")

		var slotIDs []base.RunID
		slotEntered := make(chan struct{}, 4)
		for range 4 {
			rawCfg, _ := sqltype.EncodeJSON(model.RunConfig{Name: "blocker", Subject: auth.LocalAdmin})
			started, err := service.engine.Start(ctx, executionmodel.Run{
				Config: rawCfg,
				Status: "running",
			}, func(wctx context.Context, _ executionmodel.Run, _ *workflow.Flow) (workflow.Outcome, error) {
				blockerCount.Add(1)
				slotEntered <- struct{}{}
				select {
				case <-blockSlots:
				case <-wctx.Done():
					return workflow.Outcome{}, wctx.Err()
				}
				return workflow.Outcome{Status: "succeeded"}, nil
			}, nil)
			if err != nil {
				t.Fatalf("start slot blocker: %v", err)
			}
			slotIDs = append(slotIDs, started.ID)
		}
		for range 4 {
			select {
			case <-slotEntered:
			case <-time.After(5 * time.Second):
				t.Fatal("timed out filling engine slots")
			}
		}

		const cbName = "test_m1_after_has_assignment"
		var hookTriggered atomic.Bool
		resolve1Done := make(chan struct{})
		releaseContinue := make(chan struct{})
		continueDone := make(chan struct{})
		var resolve1Intercepted atomic.Bool
		service.agents = &pausingAgentExecutor{
			AgentExecutor: agents,
			afterResolve: func(sid base.AgentSessionID) {
				if sid == sess1 && resolve1Intercepted.CompareAndSwap(false, true) {
					close(resolve1Done)
					<-releaseContinue
				}
			},
		}
		var contRun executionmodel.Run
		var contErr error

		var wg sync.WaitGroup
		wg.Go(func() {
			defer close(continueDone)
			contRun, contErr = service.ContinueRun(ctx, auth.LocalAdmin, model.RunOrigin{Kind: model.RunOriginAPI, Subject: auth.LocalAdmin}, parent1, model.ContinueRunInput{
				Prompt: "Queued continuation during parent delete",
			})
		})

		select {
		case <-resolve1Done:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for ContinueRun(parent1) to pass initial ResolveSession")
		}

		if err := h.Read().Callback().Query().After("gorm:query").Register(cbName, func(tx *gorm.DB) {
			if tx.Statement == nil || tx.Statement.SQL.String() == "" {
				return
			}
			sqlStr := tx.Statement.SQL.String()
			if !strings.Contains(sqlStr, "run_assignments") || !strings.Contains(sqlStr, "agentLoopSessionID") {
				return
			}
			if hookTriggered.CompareAndSwap(false, true) {
				close(releaseContinue)
				select {
				case <-continueDone:
				case <-time.After(80 * time.Millisecond):
				}
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = h.Read().Callback().Query().Remove(cbName)
		})

		if err := execSvc.Delete(ctx, parent1); err != nil {
			t.Fatalf("Delete(parent1) err = %v", err)
		}
		if !hookTriggered.Load() {
			select {
			case <-releaseContinue:
			default:
				close(releaseContinue)
			}
		}
		wg.Wait()

		if contErr == nil {
			if _, sErr := agentStore.Session(ctx, sess1); sErr != nil {
				t.Fatalf("M1 violation: ContinueRun admitted child %s (status=%s), but agent_session %s was deleted: %v",
					contRun.ID, contRun.Status, sess1, sErr)
			}
			if err := execSvc.Cancel(ctx, contRun.ID); err != nil {
				t.Fatalf("Cancel(contRun) err = %v", err)
			}
			if err := execSvc.Delete(ctx, contRun.ID); err != nil {
				t.Fatalf("Delete(contRun) err = %v", err)
			}
			if _, sErr := agentStore.Session(ctx, sess1); !errors.Is(sErr, errors.ErrNotFound) {
				t.Fatalf("expected agent_session %s to be deleted after final child removal, got %v", sess1, sErr)
			}
		} else {
			if _, sErr := agentStore.Session(ctx, sess1); !errors.Is(sErr, errors.ErrNotFound) {
				t.Fatalf("Delete won but agent_session %s still exists: %v", sess1, sErr)
			}
			hasAsgn, aErr := store.HasAssignmentForAgentSession(ctx, sess1)
			if aErr != nil || hasAsgn {
				t.Fatalf("M1 violation: rejected ContinueRun left assignment behind: hasAsgn=%v err=%v", hasAsgn, aErr)
			}
		}

		_ = h.Read().Callback().Query().Remove(cbName)
		close(blockSlots)
		for _, bid := range slotIDs {
			waitRunTerminal(t, ctx, service, bid)
		}

		service.agents = agents
		parent2, sess2 := createParent("M1 Parent Concurrent Delete Before Admit")
		resolveEntered := make(chan struct{})
		releaseResolve := make(chan struct{})
		var resolveIntercepted atomic.Bool
		service.agents = &pausingAgentExecutor{
			AgentExecutor: agents,
			afterResolve: func(sid base.AgentSessionID) {
				if sid == sess2 && resolveIntercepted.CompareAndSwap(false, true) {
					close(resolveEntered)
					<-releaseResolve
				}
			},
		}

		var cont2Run executionmodel.Run
		var cont2Err error
		var wg2 sync.WaitGroup
		wg2.Go(func() {
			cont2Run, cont2Err = service.ContinueRun(ctx, auth.LocalAdmin, model.RunOrigin{Kind: model.RunOriginAPI, Subject: auth.LocalAdmin}, parent2, model.ContinueRunInput{
				Prompt: "Continue after parent delete",
			})
		})

		select {
		case <-resolveEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for ContinueRun to pass initial ResolveSession")
		}
		if err := execSvc.Delete(ctx, parent2); err != nil {
			t.Fatalf("Delete(parent2) err = %v", err)
		}
		if _, sErr := agentStore.Session(ctx, sess2); !errors.Is(sErr, errors.ErrNotFound) {
			t.Fatalf("expected sess2 to be deleted by Delete(parent2), got %v", sErr)
		}
		close(releaseResolve)
		wg2.Wait()

		if cont2Err == nil {
			t.Fatalf("M1 violation: ContinueRun admitted child %s after agent_session %s was already deleted!", cont2Run.ID, sess2)
		}
		hasAsgn2, aErr2 := store.HasAssignmentForAgentSession(ctx, sess2)
		if aErr2 != nil || hasAsgn2 {
			t.Fatalf("M1 violation: rejected ContinueRun left assignment behind for sess2: hasAsgn=%v err=%v", hasAsgn2, aErr2)
		}
	})
}

// TestWave4M1QueuedChildPreservesSessionAcrossParentDelete deterministically verifies:
// fill all 4 engine slots -> ContinueRun is confirmed queued (unrecorded) -> delete parent Run ->
// shared agent_session MUST remain alive -> cancel and delete queued child Run ->
// shared agent_session MUST be cleanly removed.
func TestWave4M1QueuedChildPreservesSessionAcrossParentDelete(t *testing.T) {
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

		modelFn := historyModelFunc(func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			return llm.Response{
				Status:  "completed",
				Text:    "Parent context ok",
				Message: llm.TextMessage(llm.RoleAssistant, "Parent context ok"),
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
		service.SetContinueTargetReader(execSvc.ResolveContinueTarget)

		parentID := base.NewRunID()
		rawCfg, err := sqltype.EncodeJSON(model.RunConfig{
			Name:    "M1 Deterministic Parent",
			Subject: auth.LocalAdmin,
			Origin:  model.RunOrigin{Kind: model.RunOriginAPI, Subject: auth.LocalAdmin},
			Action:  &model.AutomationAction{Kind: "agent", Prompt: "Initial turn", MaxSteps: 4},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := service.AdmitOneOff(ctx, model.RunAssignment{
			ID:         parentID,
			Lane:       string(parentID),
			Subject:    auth.LocalAdmin,
			OriginKind: model.RunOriginAPI,
			Config:     rawCfg,
		}, nil); err != nil {
			t.Fatal(err)
		}
		waitRunTerminal(t, ctx, service, parentID)
		entries, err := agentStore.RunEntries(ctx, parentID)
		if err != nil || len(entries) == 0 {
			t.Fatalf("expected agent entries for %s: len=%d err=%v", parentID, len(entries), err)
		}
		sessID := entries[0].SessionID

		blockSlots := make(chan struct{})
		var slotIDs []base.RunID
		t.Cleanup(func() {
			select {
			case <-blockSlots:
			default:
				close(blockSlots)
			}
			for _, bid := range slotIDs {
				_ = service.engine.Wait(context.Background(), bid)
			}
		})
		slotEntered := make(chan struct{}, 4)
		for range 4 {
			blockerCfg, _ := sqltype.EncodeJSON(model.RunConfig{Name: "blocker", Subject: auth.LocalAdmin})
			started, err := service.engine.Start(ctx, executionmodel.Run{
				Config: blockerCfg,
				Status: "running",
			}, func(wctx context.Context, _ executionmodel.Run, _ *workflow.Flow) (workflow.Outcome, error) {
				slotEntered <- struct{}{}
				select {
				case <-blockSlots:
				case <-wctx.Done():
					return workflow.Outcome{}, wctx.Err()
				}
				return workflow.Outcome{Status: "succeeded"}, nil
			}, nil)
			if err != nil {
				t.Fatalf("start slot blocker: %v", err)
			}
			slotIDs = append(slotIDs, started.ID)
		}
		for range 4 {
			select {
			case <-slotEntered:
			case <-time.After(5 * time.Second):
				t.Fatal("timed out filling engine slots")
			}
		}

		childRun, err := service.ContinueRun(ctx, auth.LocalAdmin, model.RunOrigin{Kind: model.RunOriginAPI, Subject: auth.LocalAdmin}, parentID, model.ContinueRunInput{
			Prompt: "Queued continuation while slots are full",
		})
		if err != nil {
			t.Fatalf("ContinueRun err = %v", err)
		}
		asgn, err := store.Assignment(ctx, childRun.ID)
		if err != nil {
			t.Fatalf("Assignment(%s) err = %v", childRun.ID, err)
		}
		if asgn.Status != "queued" || asgn.Recorded {
			t.Fatalf("expected child %s to be queued & unrecorded, got status=%q recorded=%v", childRun.ID, asgn.Status, asgn.Recorded)
		}

		if err := execSvc.Delete(ctx, parentID); err != nil {
			t.Fatalf("Delete(parentID) err = %v", err)
		}
		if _, err := agentStore.Session(ctx, sessID); err != nil {
			t.Fatalf("shared agent_session %s was prematurely deleted while queued child %s still referenced it: %v", sessID, childRun.ID, err)
		}

		if err := execSvc.Cancel(ctx, childRun.ID); err != nil {
			t.Fatalf("Cancel(childRun) err = %v", err)
		}
		if err := execSvc.Delete(ctx, childRun.ID); err != nil {
			t.Fatalf("Delete(childRun) err = %v", err)
		}
		if _, err := agentStore.Session(ctx, sessID); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("expected shared agent_session %s to be deleted after final child removal, got %v", sessID, err)
		}
	})
}

type pausingAgentExecutor struct {
	AgentExecutor
	afterResolve func(base.AgentSessionID)
}

func (p *pausingAgentExecutor) ResolveSession(ctx context.Context, id base.AgentSessionID, scope, key string) (base.AgentSessionID, error) {
	resolved, err := p.AgentExecutor.(agentSessionResolver).ResolveSession(ctx, id, scope, key)
	if err == nil && p.afterResolve != nil {
		p.afterResolve(id)
	}
	return resolved, err
}

func (p *pausingAgentExecutor) Active(id base.AgentSessionID) bool {
	return p.AgentExecutor.(agentSessionInspector).Active(id)
}

// TestWave4M7GroupDisplayNameAndFull4KiBBudget verifies M7:
//  1. Both admission (run_assignments) and terminal execution (workflow.runs) resolve Group display name
//     with canonical precedence Remark > DisplayName > Name.
//  2. Source session names are appended up to the full 4 KiB budget instead of truncating at 4 sessions.
func TestWave4M7GroupDisplayNameAndFull4KiBBudget(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		service := windowFixture(t, h, store, emptyChannels{}, nil, &recordingPublisher{})

		chRow, err := store.EnsureChannel(ctx, "mock", "测试渠道")
		if err != nil {
			t.Fatal(err)
		}
		chID := chRow.ID
		if err := store.SaveGroup(ctx, model.Group{
			ID:          "grp_remark",
			ChannelID:   chID,
			Name:        "Team",
			DisplayName: "团队显示名",
			Remark:      "周报工作组",
		}, nil); err != nil {
			t.Fatal(err)
		}

		sessions := []model.SessionRef{
			{ChannelID: chID, SessionID: "grp_remark"},
		}
		for i, name := range []string{"群一", "群二", "群三", "第五核心业务群"} {
			gid := "grp_extra_" + string(rune('a'+i))
			if err := store.SaveGroup(ctx, model.Group{
				ID:        gid,
				ChannelID: chID,
				Name:      name,
			}, nil); err != nil {
				t.Fatal(err)
			}
			sessions = append(sessions, model.SessionRef{ChannelID: chID, SessionID: gid})
		}

		cfg := model.RunConfig{
			Name:     "巡检",
			Subject:  auth.LocalAdmin,
			Origin:   model.RunOrigin{Kind: model.RunOriginSchedule},
			Sessions: sessions,
		}
		rawCfg, err := sqltype.EncodeJSON(cfg)
		if err != nil {
			t.Fatal(err)
		}

		runID := base.NewRunID()
		admitted, err := store.AdmitImmediate(ctx, model.RunAssignment{
			ID:         runID,
			Lane:       string(runID),
			Subject:    auth.LocalAdmin,
			OriginKind: model.RunOriginSchedule,
			Title:      "巡检",
			Config:     rawCfg,
		}, nil)
		if err != nil {
			t.Fatal(err)
		}

		if !strings.Contains(admitted.SearchText, "周报工作组") {
			t.Fatalf("M7 admission search_text missing group remark 周报工作组: %q", admitted.SearchText)
		}
		if !strings.Contains(admitted.SearchText, "第五核心业务群") {
			t.Fatalf("M7 admission search_text dropped 5th source 第五核心业务群: %q", admitted.SearchText)
		}

		terminal := service.buildTerminalRunSearchText(ctx, admitted.Run(), cfg, workflow.Outcome{Status: "succeeded"}, nil, nil)
		if !strings.Contains(terminal, "周报工作组") {
			t.Fatalf("M7 terminal search_text lost group remark 周报工作组 (got %q)", terminal)
		}
		if !strings.Contains(terminal, "第五核心业务群") {
			t.Fatalf("M7 terminal search_text dropped 5th source 第五核心业务群 (got %q)", terminal)
		}
	})
}
