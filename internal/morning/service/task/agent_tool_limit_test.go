package task

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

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
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func makeSearchToolCalls(prefix string, count int) llm.Response {
	calls := make([]llm.ToolCall, count)
	parts := make([]llm.Part, count)
	for i := range count {
		tc := llm.ToolCall{
			ID:        fmt.Sprintf("%s_%d", prefix, i),
			Name:      "search",
			Arguments: jsontext.Value(`{"query":"time"}`),
		}
		calls[i] = tc
		parts[i] = llm.Part{Type: llm.PartToolCall, ToolCall: &calls[i]}
	}
	return llm.Response{
		Status:    "completed",
		ToolCalls: calls,
		Message:   llm.Message{Role: llm.RoleAssistant, Parts: parts},
	}
}

// TestExecuteAgentBudgetExhaustedReturnsPartial verifies AC #2 at executeAgent level:
// background Runs that hit the tool call limit (overflow or exact 256) or step limit enter 1 disabled-tools
// FinalInstructions wrap-up turn and settle with status="partial" while preserving stage output,
// whereas normal completions stay status="succeeded".
func TestExecuteAgentBudgetExhaustedReturnsPartial(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name           string
		maxSteps       int64
		firstBatchSize int
		wantStatus     string
		wantFinalTurn  bool
		wantText       string
	}{
		{
			name:           "tool_overflow_257_partial",
			maxSteps:       64,
			firstBatchSize: 257,
			wantStatus:     "partial",
			wantFinalTurn:  true,
			wantText:       "stage output after overflow",
		},
		{
			name:           "tool_exact_256_partial",
			maxSteps:       64,
			firstBatchSize: 256,
			wantStatus:     "partial",
			wantFinalTurn:  true,
			wantText:       "stage output after 256 calls",
		},
		{
			name:           "step_limit_partial",
			maxSteps:       2,
			firstBatchSize: 1,
			wantStatus:     "partial",
			wantFinalTurn:  true,
			wantText:       "stage output at step limit",
		},
		{
			name:           "normal_completion_succeeded",
			maxSteps:       64,
			firstBatchSize: 2,
			wantStatus:     "succeeded",
			wantFinalTurn:  false,
			wantText:       "normal full completion",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dbtest.RunEmpty(t, func(t *testing.T, store *db.Store, h *database.Handle) {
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
				reg, err := agenttool.NewRegistry(nil)
				if err != nil {
					t.Fatal(err)
				}
				aiSvc := ai.New(store, nil, reg, nil)
				catalog := morningtool.NewCatalog(accounts, aiSvc, reg, nil)
				if err := reg.Register(catalog.Entries()...); err != nil {
					t.Fatal(err)
				}

				var turns atomic.Int32
				var turn2Disabled, turn2FinalInst atomic.Bool
				modelFn := historyModelFunc(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
					n := turns.Add(1)
					if n == 1 {
						return makeSearchToolCalls("call", tc.firstBatchSize), nil
					}
					turn2Disabled.Store(req.DisableTools)
					turn2FinalInst.Store(strings.Contains(req.Instructions, agent.FinalInstructions))
					return llm.Response{
						Status:  "completed",
						Text:    tc.wantText,
						Message: llm.TextMessage(llm.RoleAssistant, tc.wantText),
					}, nil
				})

				fixedModel := llm.ResolvedModel{
					ModelID:   "fixture",
					Protocol:  llm.ProtocolResponses,
					ForwardID: "fixture",
					Info:      llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 128000, ToolCalling: true},
				}

				service := windowFixture(t, h, store, emptyChannels{}, nil, &recordingPublisher{})
				service.accounts = accounts
				service.SetSkills(aiSvc)
				service.SetAgentRuntime(catalog, fixedResources{model: fixedModel}, modelFn, agents, nil)

				runID := base.NewRunID()
				rawCfg, err := sqltype.EncodeJSON(model.RunConfig{
					Name:    "Budget Test " + tc.name,
					Subject: auth.LocalAdmin,
					Origin:  model.RunOrigin{Kind: model.RunOriginAPI, Subject: auth.LocalAdmin},
					Action: &model.AutomationAction{
						Kind:     "agent",
						Prompt:   "Run analysis.",
						MaxSteps: tc.maxSteps,
					},
					MaxSteps: tc.maxSteps,
				})
				if err != nil {
					t.Fatal(err)
				}
				admitted, err := service.AdmitOneOff(ctx, model.RunAssignment{
					ID:         runID,
					Lane:       string(runID),
					Subject:    auth.LocalAdmin,
					OriginKind: model.RunOriginAPI,
					Config:     rawCfg,
				}, nil)
				if err != nil {
					t.Fatal(err)
				}
				if err := service.engine.Wait(ctx, admitted.ID); err != nil {
					t.Fatal(err)
				}

				run, err := service.records.Run(ctx, admitted.ID)
				if err != nil {
					t.Fatal(err)
				}
				if run.Status != tc.wantStatus {
					t.Fatalf("run.Status = %q (err=%q), want %q", run.Status, run.Error, tc.wantStatus)
				}
				if gotTurns := turns.Load(); gotTurns != 2 {
					t.Fatalf("model turns = %d, want 2", gotTurns)
				}
				if turn2Disabled.Load() != tc.wantFinalTurn || turn2FinalInst.Load() != tc.wantFinalTurn {
					t.Fatalf("turn 2 final flags: disabled=%v finalInst=%v, want %v", turn2Disabled.Load(), turn2FinalInst.Load(), tc.wantFinalTurn)
				}
				content, err := service.records.Content(ctx, run.ResultContentID)
				if err != nil {
					t.Fatal(err)
				}
				var payload struct {
					Text string `json:"text"`
				}
				if err := json.Unmarshal([]byte(content.Data), &payload); err != nil {
					t.Fatalf("decode run result: %v (%s)", err, content.Data)
				}
				if payload.Text != tc.wantText {
					t.Fatalf("run result text = %q, want %q", payload.Text, tc.wantText)
				}
			})
		})
	}
}

// TestMaxStepsUpperBound256 verifies AC #5 for automation.save (task/action.go), ContinueRun (task/continue.go),
// and run.manage continue (tool/task.go): maxSteps=200 succeeds and maxSteps=257 is rejected.
func TestMaxStepsUpperBound256(t *testing.T) {
	t.Parallel()
	dbtest.RunEmpty(t, func(t *testing.T, store *db.Store, h *database.Handle) {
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
		execSvc := execution.New(store, service.records, service.engine, agents)
		service.SetContinueTargetReader(execSvc.ResolveContinueTarget)

		reg, err := agenttool.NewRegistry(morningtool.AutomationEntries(accounts, service, execSvc))
		if err != nil {
			t.Fatal(err)
		}
		aiSvc := ai.New(store, nil, reg, nil)
		catalog := morningtool.NewCatalog(accounts, aiSvc, reg, nil)
		if err := reg.Register(catalog.Entries()...); err != nil {
			t.Fatal(err)
		}

		modelFn := historyModelFunc(func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			return llm.Response{Status: "completed", Text: "ok", Message: llm.TextMessage(llm.RoleAssistant, "ok")}, nil
		})
		fixedModel := llm.ResolvedModel{
			ModelID:   "fixture",
			Protocol:  llm.ProtocolResponses,
			ForwardID: "fixture",
			Info:      llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, ToolCalling: true},
		}
		service.SetAgentRuntime(catalog, fixedResources{model: fixedModel}, modelFn, agents, nil)

		if _, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:   new("Steps 200"),
			Action: &model.AutomationAction{Kind: "agent", Prompt: "run", MaxSteps: 200},
		}); err != nil {
			t.Fatalf("Create with maxSteps=200 failed: %v", err)
		}
		if _, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:   new("Steps 257"),
			Action: &model.AutomationAction{Kind: "agent", Prompt: "run", MaxSteps: 257},
		}); err == nil {
			t.Fatal("Create with maxSteps=257 unexpectedly succeeded")
		}

		run1ID := base.NewRunID()
		rawCfg, err := sqltype.EncodeJSON(model.RunConfig{
			Name:     "Parent Run",
			Subject:  auth.LocalAdmin,
			Origin:   model.RunOrigin{Kind: model.RunOriginAPI, Subject: auth.LocalAdmin},
			Action:   &model.AutomationAction{Kind: "agent", Prompt: "initial", MaxSteps: 8},
			MaxSteps: 8,
		})
		if err != nil {
			t.Fatal(err)
		}
		admitted, err := service.AdmitOneOff(ctx, model.RunAssignment{
			ID:         run1ID,
			Lane:       string(run1ID),
			Subject:    auth.LocalAdmin,
			OriginKind: model.RunOriginAPI,
			Config:     rawCfg,
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := service.engine.Wait(ctx, admitted.ID); err != nil {
			t.Fatal(err)
		}

		if _, err := service.ContinueRun(ctx, auth.LocalAdmin, model.RunOrigin{Kind: model.RunOriginAPI, Subject: auth.LocalAdmin}, run1ID, model.ContinueRunInput{
			Prompt:   "too many",
			MaxSteps: 257,
		}); err == nil {
			t.Fatal("ContinueRun with maxSteps=257 unexpectedly succeeded")
		}
		contRun, err := service.ContinueRun(ctx, auth.LocalAdmin, model.RunOrigin{Kind: model.RunOriginAPI, Subject: auth.LocalAdmin}, run1ID, model.ContinueRunInput{
			Prompt:   "allowed 200",
			MaxSteps: 200,
		})
		if err != nil {
			t.Fatalf("ContinueRun with maxSteps=200 failed: %v", err)
		}
		if err := service.engine.Wait(ctx, contRun.ID); err != nil {
			t.Fatal(err)
		}

		chatCtx := morningtool.WithAccess(ctx, morningtool.Access{
			Subject:     auth.LocalAdmin,
			ExecutionID: string(base.NewAgentSessionID()),
			Management:  true,
		})
		resolved, err := catalog.Resolve(chatCtx, "run.manage")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := catalog.Execute(chatCtx, resolved, jsontext.Value(`{"op":"continue","runID":"`+string(run1ID)+`","prompt":"too many","maxSteps":257}`)); err == nil {
			t.Fatal("run.manage continue with maxSteps=257 unexpectedly succeeded")
		}
		outJSON, err := catalog.Execute(chatCtx, resolved, jsontext.Value(`{"op":"continue","runID":"`+string(run1ID)+`","prompt":"allowed 200","maxSteps":200}`))
		if err != nil {
			t.Fatalf("run.manage continue with maxSteps=200 failed: %v", err)
		}
		var out struct {
			ID base.RunID `json:"id"`
		}
		if err := json.Unmarshal([]byte(outJSON), &out); err != nil || out.ID == "" {
			t.Fatalf("decode run.manage continue output: %v (%s)", err, outJSON)
		}
		if err := service.engine.Wait(ctx, out.ID); err != nil {
			t.Fatal(err)
		}
	})
}
