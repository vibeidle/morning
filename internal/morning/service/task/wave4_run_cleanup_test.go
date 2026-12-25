package task

import (
	"context"
	"encoding/json/jsontext"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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
	executionmodel "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// TestDeleteRunZeroRefAgentSessionCleanup verifies D-08:
// Deleting a parent Run while its continuation (in-flight or queued) still shares the same AgentLoopSessionID
// preserves the agent_session so the continuation completes normally; deleting the final referencing Run
// cleanly removes the exclusive scope="run" agent_session.
func TestDeleteRunZeroRefAgentSessionCleanup(t *testing.T) {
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

		run2Entered := make(chan struct{}, 1)
		releaseRun2 := make(chan struct{})
		var calls atomic.Int32
		modelFn := historyModelFunc(func(callCtx context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			n := calls.Add(1)
			if n == 1 {
				return llm.Response{
					Status:  "completed",
					Text:    "Parent context token=ALPHA-99",
					Message: llm.TextMessage(llm.RoleAssistant, "Parent context token=ALPHA-99"),
				}, nil
			}
			if n == 2 {
				select {
				case run2Entered <- struct{}{}:
				default:
				}
				select {
				case <-releaseRun2:
				case <-callCtx.Done():
					return llm.Response{}, callCtx.Err()
				}
				joined := ""
				for _, m := range req.Messages {
					joined += m.Text() + "\n"
				}
				if !strings.Contains(joined, "ALPHA-99") {
					return llm.Response{}, errors.ErrInternal.New("lost parent context after parent Run deletion")
				}
				return llm.Response{
					Status:  "completed",
					Text:    "Continuation verified ALPHA-99",
					Message: llm.TextMessage(llm.RoleAssistant, "Continuation verified ALPHA-99"),
				}, nil
			}
			return llm.Response{
				Status:  "completed",
				Text:    "Queued continuation ok",
				Message: llm.TextMessage(llm.RoleAssistant, "Queued continuation ok"),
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

		run1ID := base.NewRunID()
		rawCfg1, err := sqltype.EncodeJSON(model.RunConfig{
			Name:    "Parent Cleanup Run",
			Subject: auth.LocalAdmin,
			Origin:  model.RunOrigin{Kind: model.RunOriginAPI, Subject: auth.LocalAdmin},
			Action:  &model.AutomationAction{Kind: "agent", Prompt: "Initial turn", MaxSteps: 4},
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
		waitRunTerminal(t, ctx, service, run1ID)

		entries1, err := agentStore.RunEntries(ctx, run1ID)
		if err != nil || len(entries1) == 0 {
			t.Fatalf("expected agent entries for run1: len=%d err=%v", len(entries1), err)
		}
		sharedSessionID := entries1[0].SessionID
		if _, err := agentStore.Session(ctx, sharedSessionID); err != nil {
			t.Fatalf("expected agent session %s to exist: %v", sharedSessionID, err)
		}

		run2, err := service.ContinueRun(ctx, auth.LocalAdmin, model.RunOrigin{Kind: model.RunOriginAPI, Subject: auth.LocalAdmin}, run1ID, model.ContinueRunInput{
			Prompt: "Follow up while parent is deleted",
		})
		if err != nil {
			t.Fatalf("ContinueRun err = %v", err)
		}
		select {
		case <-run2Entered:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for Run 2 to start")
		}

		if err := execSvc.Delete(ctx, run1ID); err != nil {
			t.Fatalf("Delete(run1) err = %v", err)
		}
		if _, err := agentStore.Session(ctx, sharedSessionID); err != nil {
			t.Fatalf("agent_session %s was prematurely deleted while continuation Run 2 was active: %v", sharedSessionID, err)
		}

		close(releaseRun2)
		waitRunTerminal(t, ctx, service, run2.ID)
		savedRun2, err := execSvc.Run(ctx, run2.ID)
		if err != nil || savedRun2.Status != "succeeded" {
			t.Fatalf("run2 did not succeed after parent deletion: status=%s err=%s (%v)", savedRun2.Status, savedRun2.Error, err)
		}

		run3ID := base.NewRunID()
		rawCfg3, err := sqltype.EncodeJSON(model.RunConfig{
			Name:               "Queued Continuation Run 3",
			Subject:            auth.LocalAdmin,
			Origin:             model.RunOrigin{Kind: model.RunOriginAPI, Subject: auth.LocalAdmin, ContinuesRunID: run2.ID},
			Action:             &model.AutomationAction{Kind: "agent", Prompt: "Queued follow-up", MaxSteps: 4},
			AgentLoopSessionID: sharedSessionID,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.AdmitAssignment(ctx, model.RunAssignment{
			ID:         run3ID,
			Lane:       "agent-session:" + string(sharedSessionID),
			Subject:    auth.LocalAdmin,
			OriginKind: model.RunOriginAPI,
			Config:     rawCfg3,
		}, nil); err != nil {
			t.Fatal(err)
		}

		if err := execSvc.Delete(ctx, run2.ID); err != nil {
			t.Fatalf("Delete(run2) err = %v", err)
		}
		if _, err := agentStore.Session(ctx, sharedSessionID); err != nil {
			t.Fatalf("agent_session %s was prematurely deleted while queued Run 3 in run_assignments still referenced it: %v", sharedSessionID, err)
		}

		if err := execSvc.Cancel(ctx, run3ID); err != nil {
			t.Fatalf("Cancel(run3) err = %v", err)
		}
		if err := execSvc.Delete(ctx, run3ID); err != nil {
			t.Fatalf("Delete(run3) err = %v", err)
		}
		if _, err := agentStore.Session(ctx, sharedSessionID); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("expected agent_session %s to be deleted after final referencing Run was removed, got err=%v", sharedSessionID, err)
		}
	})
}

// TestMorningPassThroughMetadataAndPrimaryReport verifies C10:
// Morning calculates has_primary_report, run_kind, and bounded search_text (without full report body)
// and passes them through workflow.Outcome into workflow.runs.
func TestMorningPassThroughMetadataAndPrimaryReport(t *testing.T) {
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

		botRow := model.Bot{
			ID:      base.NewBotID(),
			Slug:    "weekly-bot",
			Name:    "周报助手",
			Enabled: true,
		}
		if err := store.CreateBot(ctx, &botRow); err != nil {
			t.Fatal(err)
		}

		const fullReportBodySecret = "FULL_BODY_ONLY_MARKER_MUST_NOT_ENTER_SEARCH_TEXT"
		var step atomic.Int32
		modelFn := historyModelFunc(func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			if step.Add(1) == 1 {
				call := llm.ToolCall{
					ID:        "call_doc_1",
					Name:      "call",
					Arguments: jsontext.Value(`{"name":"doc.write","args":{"path":"/reports/本周群聊周报汇总","content":"# 本周群聊周报汇总\n` + fullReportBodySecret + `"}}`),
				}
				return llm.Response{
					Status:    "completed",
					ToolCalls: []llm.ToolCall{call},
					Message: llm.Message{
						Role:  llm.RoleAssistant,
						Parts: []llm.Part{{Type: llm.PartToolCall, ToolCall: &call}},
					},
				}, nil
			}
			return llm.Response{
				Status:  "completed",
				Text:    "已生成本周群聊周报汇总",
				Message: llm.TextMessage(llm.RoleAssistant, "已生成本周群聊周报汇总"),
			}, nil
		})

		fixedModel := llm.ResolvedModel{
			ModelID:   "fixture",
			Protocol:  "openai-responses",
			ForwardID: "fixture",
			Info:      llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, ToolCalling: true},
		}
		service.SetAgentRuntime(catalog, fixedResources{model: fixedModel}, modelFn, agents, nil)

		rule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:    new("周报定时汇总"),
			BotID:   &botRow.ID,
			Trigger: new("manual"),
			Action: &model.AutomationAction{
				Kind:     "agent",
				Prompt:   "生成周报文档",
				MaxSteps: 4,
			},
			PermissionMode: new(model.ChatPermissionStandard),
		})
		if err != nil {
			t.Fatal(err)
		}

		run, err := service.Start(ctx, auth.LocalAdmin, rule.ID)
		if err != nil {
			t.Fatal(err)
		}
		waitRunTerminal(t, ctx, service, run.ID)

		saved, err := service.records.Run(ctx, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		if saved.Status != "succeeded" {
			t.Fatalf("run status = %s (%s)", saved.Status, saved.Error)
		}
		if !saved.HasPrimaryReport {
			t.Fatalf("expected HasPrimaryReport=true after doc.write report, got false")
		}
		if saved.RunKind != model.RunKindBot {
			t.Fatalf("RunKind = %q, want %q", saved.RunKind, model.RunKindBot)
		}
		if !strings.Contains(saved.SearchText, "周报") || !strings.Contains(saved.SearchText, "周报助手") {
			t.Fatalf("SearchText missing expected metadata: %q", saved.SearchText)
		}
		if strings.Contains(saved.SearchText, fullReportBodySecret) {
			t.Fatalf("SearchText must NOT embed full report body: %q", saved.SearchText)
		}

		found, err := service.records.RunsDesc(ctx, executionmodel.RunFilter{
			HasPrimaryReportOnly:  true,
			PrimaryReportRunKinds: []string{model.RunKindAnalysis},
			Query:                 "周报",
		}, "", 10)
		if err != nil || len(found) != 1 || found[0].ID != run.ID {
			t.Fatalf("reports Chinese search = %+v (err=%v), want [%s]", found, err, run.ID)
		}
	})
}
