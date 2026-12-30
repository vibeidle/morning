package agent_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/agent"
	agentdb "github.com/vibeidle/morning/internal/agent/db"
	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	"github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

type countingTools struct {
	calls atomic.Int32
}

func (c *countingTools) Execute(context.Context, tool.ResolvedTool, jsontext.Value) (string, error) {
	n := c.calls.Add(1)
	return fmt.Sprintf("ok-%d", n), nil
}

func toolCallResponse(calls ...llm.ToolCall) llm.Response {
	parts := make([]llm.Part, 0, len(calls))
	for i := range calls {
		call := calls[i]
		parts = append(parts, llm.Part{Type: llm.PartToolCall, ToolCall: &call})
	}
	return llm.Response{
		Status:    "completed",
		ToolCalls: calls,
		Message:   llm.Message{Role: llm.RoleAssistant, Parts: parts},
	}
}

func lookupTool() tool.ResolvedTool {
	return tool.ResolvedTool{
		ID:             "lookup",
		InputSchema:    jsontext.Value(`{"type":"object"}`),
		TimeoutSeconds: 5,
		ReadOnly:       true,
	}
}

func limitModelSpec() llm.ResolvedModel {
	return llm.ResolvedModel{
		ModelID:   "fixture",
		Protocol:  llm.ProtocolResponses,
		ForwardID: "fixture",
		Info:      llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 128000, ToolCalling: true},
	}
}

// TestRunnerExceedsLegacy32ToolCalls verifies AC #1:
// 45 sequential tool calls under MaxSteps=64 succeed without hitting the legacy 32 tool call cap.
func TestRunnerExceedsLegacy32ToolCalls(t *testing.T) {
	t.Parallel()
	const targetCalls = 45
	var step int
	model := generateFunc(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
		step++
		if step <= targetCalls {
			if req.DisableTools {
				t.Errorf("turn %d unexpectedly disabled tools", step)
			}
			return toolCallResponse(llm.ToolCall{
				ID:        fmt.Sprintf("tc_%d", step),
				Name:      "lookup",
				Arguments: jsontext.Value(`{}`),
			}), nil
		}
		return response("all 45 calls completed"), nil
	})
	tools := &countingTools{}
	res, err := agent.New(model, tools).Run(t.Context(), agent.Request{
		MaxSteps: 64,
		Tools:    []tool.ResolvedTool{lookupTool()},
		Model: llm.Request{
			Model:        limitModelSpec(),
			Instructions: "Execute lookups.",
			Messages:     []llm.Message{llm.TextMessage(llm.RoleUser, "run 45 lookups")},
		},
	}, nil)
	if err != nil {
		t.Fatalf("Runner.Run failed on 45 tool calls: %v", err)
	}
	if got := tools.calls.Load(); got != targetCalls {
		t.Fatalf("executed tools = %d, want %d", got, targetCalls)
	}
	if res.Response.Text != "all 45 calls completed" {
		t.Fatalf("final text = %q, want %q", res.Response.Text, "all 45 calls completed")
	}
	if res.Steps != targetCalls+1 {
		t.Fatalf("steps = %d, want %d", res.Steps, targetCalls+1)
	}
	if res.Partial {
		t.Fatal("normal completion under budget should not be marked Partial")
	}
}

// TestRunnerToolLimitOverflowGracefulFinalTurn verifies AC #2 at Runner level:
// both exact 256 exhaustion and overflow batches (257 calls in 1 turn) transition to 1 disabled-tools
// FinalInstructions wrap-up turn without killing the loop, while disobedient tool calls on the final
// turn still fail cleanly without looping.
func TestRunnerToolLimitOverflowGracefulFinalTurn(t *testing.T) {
	t.Parallel()

	t.Run("exact_256_then_final_turn", func(t *testing.T) {
		t.Parallel()
		var turns int
		var sawFinalDisabled, sawFinalInstructions bool
		model := generateFunc(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			turns++
			if turns == 1 {
				batch := make([]llm.ToolCall, 256)
				for i := range batch {
					batch[i] = llm.ToolCall{ID: fmt.Sprintf("c_%d", i), Name: "lookup", Arguments: jsontext.Value(`{}`)}
				}
				return toolCallResponse(batch...), nil
			}
			sawFinalDisabled = req.DisableTools
			sawFinalInstructions = strings.Contains(req.Instructions, agent.FinalInstructions)
			return response("stage summary after 256 tools"), nil
		})
		tools := &countingTools{}
		res, err := agent.New(model, tools).Run(t.Context(), agent.Request{
			MaxSteps: 64,
			Tools:    []tool.ResolvedTool{lookupTool()},
			Model: llm.Request{
				Model:        limitModelSpec(),
				Instructions: "Analyze.",
				Messages:     []llm.Message{llm.TextMessage(llm.RoleUser, "go")},
			},
		}, nil)
		if err != nil {
			t.Fatalf("Runner.Run: %v", err)
		}
		if tools.calls.Load() != 256 {
			t.Fatalf("tools executed = %d, want 256", tools.calls.Load())
		}
		if turns != 2 || !sawFinalDisabled || !sawFinalInstructions {
			t.Fatalf("final turn contract violated: turns=%d disabled=%v instructions=%v", turns, sawFinalDisabled, sawFinalInstructions)
		}
		if res.Response.Text != "stage summary after 256 tools" || !res.Partial {
			t.Fatalf("response text = %q, partial=%v, want partial=true", res.Response.Text, res.Partial)
		}
	})

	t.Run("overflow_257_records_unexecuted_then_final_turn", func(t *testing.T) {
		t.Parallel()
		var turns int
		var sawFinalDisabled, sawFinalInstructions bool
		var toolResultsInFinalTurn int
		model := generateFunc(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			turns++
			if turns == 1 {
				batch := make([]llm.ToolCall, 257)
				for i := range batch {
					batch[i] = llm.ToolCall{ID: fmt.Sprintf("ov_%d", i), Name: "lookup", Arguments: jsontext.Value(`{}`)}
				}
				return toolCallResponse(batch...), nil
			}
			sawFinalDisabled = req.DisableTools
			sawFinalInstructions = strings.Contains(req.Instructions, agent.FinalInstructions)
			for _, m := range req.Messages {
				if m.Role == llm.RoleTool {
					toolResultsInFinalTurn++
				}
			}
			return response("overflow stage wrap-up"), nil
		})
		tools := &countingTools{}
		var projections int
		res, err := agent.New(model, tools).Run(t.Context(), agent.Request{
			MaxSteps: 64,
			Tools:    []tool.ResolvedTool{lookupTool()},
			Hooks: agent.Hooks{
				ToolResult: func(_ context.Context, p agent.ToolProjection) {
					if p.Status == "failed" && p.DurationMs == 0 {
						projections++
					}
				},
			},
			Model: llm.Request{
				Model:        limitModelSpec(),
				Instructions: "Analyze.",
				Messages:     []llm.Message{llm.TextMessage(llm.RoleUser, "go")},
			},
		}, nil)
		if err != nil {
			t.Fatalf("Runner.Run: %v", err)
		}
		if tools.calls.Load() != 0 {
			t.Fatalf("overflow batch must not execute tools, executed %d", tools.calls.Load())
		}
		if projections != 257 || toolResultsInFinalTurn != 257 {
			t.Fatalf("unexecuted overflow calls recorded: projections=%d toolResults=%d, want 257", projections, toolResultsInFinalTurn)
		}
		if turns != 2 || !sawFinalDisabled || !sawFinalInstructions {
			t.Fatalf("final turn contract violated: turns=%d disabled=%v instructions=%v", turns, sawFinalDisabled, sawFinalInstructions)
		}
		if res.Response.Text != "overflow stage wrap-up" || !res.Partial {
			t.Fatalf("response text = %q, partial=%v, want partial=true", res.Response.Text, res.Partial)
		}
	})

	t.Run("disobedient_final_turn_fails_without_looping", func(t *testing.T) {
		t.Parallel()
		var turns int
		model := generateFunc(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			turns++
			if turns == 1 {
				batch := make([]llm.ToolCall, 257)
				for i := range batch {
					batch[i] = llm.ToolCall{ID: fmt.Sprintf("ov_%d", i), Name: "lookup", Arguments: jsontext.Value(`{}`)}
				}
				return toolCallResponse(batch...), nil
			}
			return toolCallResponse(llm.ToolCall{ID: "bad_final", Name: "lookup", Arguments: jsontext.Value(`{}`)}), nil
		})
		tools := &countingTools{}
		_, err := agent.New(model, tools).Run(t.Context(), agent.Request{
			MaxSteps: 10,
			Tools:    []tool.ResolvedTool{lookupTool()},
			Model: llm.Request{
				Model:        limitModelSpec(),
				Instructions: "Analyze.",
				Messages:     []llm.Message{llm.TextMessage(llm.RoleUser, "go")},
			},
		}, nil)
		if !errors.Is(err, errors.ErrResourceExhausted) {
			t.Fatalf("err = %v, want ErrResourceExhausted", err)
		}
		if turns != 2 || tools.calls.Load() != 0 {
			t.Fatalf("turns=%d tools=%d, want 2 turns and 0 tool executions", turns, tools.calls.Load())
		}
	})
}

func seedCheckpointInput(t *testing.T, store *agentdb.Store, sessionID base.AgentSessionID, cp agentmodel.Checkpoint, maxSteps int64, userMsg string) base.AgentEntryID {
	t.Helper()
	ctx := t.Context()
	inputID := base.NewAgentEntryID()
	receipt := agentmodel.Execution{
		Config:         jsontext.Value(`{}`),
		Status:         "running",
		StartedAt:      sqltype.NormalizeTime(time.Now()),
		OutputEntryIDs: []base.AgentEntryID{},
		Limitations:    []string{},
		Checkpoint:     &cp,
	}
	rawExec, err := sqltype.EncodeJSON(receipt)
	if err != nil {
		t.Fatal(err)
	}
	msgBytes, err := json.Marshal([]llm.Message{llm.TextMessage(llm.RoleUser, userMsg)})
	if err != nil {
		t.Fatal(err)
	}
	content := agentdb.NewContent(sessionID, "json", msgBytes)
	row := agentmodel.Entry{
		ID:           inputID,
		SessionID:    sessionID,
		InputEntryID: inputID,
		Kind:         "message",
		Role:         "user",
		Source:       "input",
		Status:       "running",
		ContentID:    content.ID,
		Execution:    rawExec,
	}
	if err := store.Append(ctx, &row, content); err != nil {
		t.Fatal(err)
	}
	_ = maxSteps
	return inputID
}

// TestRunnerFinalTurnCrashRecoveryProbe verifies AC #3:
// crashing after overflow tool calls are recorded while the final model call has not returned
// preserves a resumable checkpoint (not PhaseFinished) and resumes cleanly into the final turn exactly once.
func TestRunnerFinalTurnCrashRecoveryProbe(t *testing.T) {
	t.Parallel()

	t.Run("crash_during_final_model_call_after_overflow", func(t *testing.T) {
		t.Parallel()
		h := databasetest.Open(t, database.SQLite)
		store := agentdb.New(h)
		ctx := t.Context()
		sess, err := store.Resolve(ctx, "", "chat", "crash-probe-inflight")
		if err != nil {
			t.Fatal(err)
		}

		inputID := seedCheckpointInput(t, store, sess.ID, agentmodel.Checkpoint{
			Host:      jsontext.Value(`{"probe":"inflight"}`),
			Phase:     agentmodel.PhaseModel,
			StepsLeft: 10,
			ToolsLeft: 2,
		}, 10, "run probe")

		svc1 := agent.NewService(store)
		t.Cleanup(svc1.Close)
		tools := &countingTools{}

		finalEntered := make(chan struct{})
		var mu sync.Mutex
		var seenTurns []struct {
			disableTools bool
			hasFinalInst bool
		}
		model1 := generateFunc(func(callCtx context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			mu.Lock()
			seenTurns = append(seenTurns, struct {
				disableTools bool
				hasFinalInst bool
			}{req.DisableTools, strings.Contains(req.Instructions, agent.FinalInstructions)})
			turnNum := len(seenTurns)
			mu.Unlock()

			if turnNum == 1 {
				return toolCallResponse(
					llm.ToolCall{ID: "ov1", Name: "lookup", Arguments: jsontext.Value(`{}`)},
					llm.ToolCall{ID: "ov2", Name: "lookup", Arguments: jsontext.Value(`{}`)},
					llm.ToolCall{ID: "ov3", Name: "lookup", Arguments: jsontext.Value(`{}`)},
				), nil
			}
			close(finalEntered)
			<-callCtx.Done()
			return llm.Response{}, callCtx.Err()
		})

		req := agent.Request{
			MaxSteps: 10,
			Tools:    []tool.ResolvedTool{lookupTool()},
			Model: llm.Request{
				Model:        limitModelSpec(),
				Instructions: "Probe instructions.",
			},
		}
		handle1, err := svc1.Start(ctx, agent.Call{
			SessionID:      sess.ID,
			RestartEntryID: inputID,
			CheckpointHost: jsontext.Value(`{"probe":"inflight"}`),
			Model:          model1,
			Tools:          tools,
			Request:        req,
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		waitDone := make(chan error, 1)
		go func() { waitDone <- svc1.Wait(ctx, handle1) }()
		select {
		case <-finalEntered:
			svc1.SuspendChat()
			if err := <-waitDone; err != nil {
				t.Fatal(err)
			}
		case err := <-waitDone:
			t.Fatalf("run terminated before entering final turn (err=%v)", err)
		}

		_, receiptBefore, err := svc1.Execution(ctx, handle1)
		if err != nil {
			t.Fatal(err)
		}
		if receiptBefore.Checkpoint == nil {
			t.Fatal("missing checkpoint after simulated crash")
		}
		if receiptBefore.Checkpoint.Phase == agentmodel.PhaseFinished {
			t.Fatalf("checkpoint prematurely marked PhaseFinished before final turn completed: %+v", receiptBefore.Checkpoint)
		}
		if receiptBefore.Checkpoint.Phase != agentmodel.PhaseInFlight || receiptBefore.Checkpoint.ToolsLeft != 0 {
			t.Fatalf("unexpected checkpoint before recovery: %+v", receiptBefore.Checkpoint)
		}
		if tools.calls.Load() != 0 {
			t.Fatalf("overflow calls must not execute tools, got %d", tools.calls.Load())
		}

		svc2 := agent.NewService(store)
		t.Cleanup(svc2.Close)
		var recoveryCalls int
		var recoveredDisableTools, recoveredFinalInst bool
		var finishResult agent.Result
		var finishErr error
		model2 := generateFunc(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			recoveryCalls++
			recoveredDisableTools = req.DisableTools
			recoveredFinalInst = strings.Contains(req.Instructions, agent.FinalInstructions)
			return response("recovered final wrap-up"), nil
		})
		handle2, err := svc2.Start(ctx, agent.Call{
			SessionID:      sess.ID,
			RestartEntryID: inputID,
			CheckpointHost: jsontext.Value(`{"probe":"inflight"}`),
			Model:          model2,
			Tools:          tools,
			Request:        req,
		}, func(_ context.Context, _ agent.Handle, res agent.Result, callErr error) error {
			finishResult, finishErr = res, callErr
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := svc2.Wait(ctx, handle2); err != nil {
			t.Fatal(err)
		}
		if finishErr != nil {
			t.Fatalf("recovered run error: %v", finishErr)
		}
		if recoveryCalls != 1 {
			t.Fatalf("recovery model calls = %d, want exactly 1", recoveryCalls)
		}
		if !recoveredDisableTools || !recoveredFinalInst {
			t.Fatalf("recovered final turn missing disableTools=%v or FinalInstructions=%v", recoveredDisableTools, recoveredFinalInst)
		}
		if tools.calls.Load() != 0 {
			t.Fatalf("recovery must not execute tools, got %d", tools.calls.Load())
		}
		if finishResult.Response.Text != "recovered final wrap-up" || !finishResult.Partial {
			t.Fatalf("recovered response = %q partial=%v, want partial=true", finishResult.Response.Text, finishResult.Partial)
		}
		_, receiptAfter, err := svc2.Execution(ctx, handle2)
		if err != nil {
			t.Fatal(err)
		}
		if receiptAfter.Status != "succeeded" || receiptAfter.Checkpoint.Phase != agentmodel.PhaseFinished {
			t.Fatalf("unexpected final receipt: %+v", receiptAfter)
		}
	})

	t.Run("crash_after_overflow_before_final_model_starts", func(t *testing.T) {
		t.Parallel()
		h := databasetest.Open(t, database.SQLite)
		store := agentdb.New(h)
		ctx := t.Context()
		sess, err := store.Resolve(ctx, "", "chat", "crash-probe-before-model")
		if err != nil {
			t.Fatal(err)
		}

		inputID := seedCheckpointInput(t, store, sess.ID, agentmodel.Checkpoint{
			Host:      jsontext.Value(`{"probe":"before_model"}`),
			Phase:     agentmodel.PhaseModel,
			StepsLeft: 9,
			ToolsLeft: 0,
		}, 10, "run probe")

		svc := agent.NewService(store)
		t.Cleanup(svc.Close)
		tools := &countingTools{}
		var calls int
		var sawDisabled, sawFinalInst bool
		var gotText string
		var gotErr error
		model := generateFunc(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			calls++
			sawDisabled = req.DisableTools
			sawFinalInst = strings.Contains(req.Instructions, agent.FinalInstructions)
			return response("final from PhaseModel"), nil
		})
		handle, err := svc.Start(ctx, agent.Call{
			SessionID:      sess.ID,
			RestartEntryID: inputID,
			CheckpointHost: jsontext.Value(`{"probe":"before_model"}`),
			Model:          model,
			Tools:          tools,
			Request: agent.Request{
				MaxSteps: 10,
				Tools:    []tool.ResolvedTool{lookupTool()},
				Model:    llm.Request{Model: limitModelSpec(), Instructions: "Probe."},
			},
		}, func(_ context.Context, _ agent.Handle, res agent.Result, callErr error) error {
			gotText, gotErr = res.Response.Text, callErr
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := svc.Wait(ctx, handle); err != nil {
			t.Fatal(err)
		}
		if gotErr != nil || calls != 1 || !sawDisabled || !sawFinalInst || tools.calls.Load() != 0 || gotText != "final from PhaseModel" {
			t.Fatalf("calls=%d disabled=%v finalInst=%v tools=%d text=%q err=%v", calls, sawDisabled, sawFinalInst, tools.calls.Load(), gotText, gotErr)
		}
	})

	t.Run("crash_at_skip_overflow_batch_last_commit_before_second_generate", func(t *testing.T) {
		t.Parallel()
		h := databasetest.Open(t, database.SQLite)
		store := agentdb.New(h)
		ctx := t.Context()
		sess, err := store.Resolve(ctx, "", "chat", "crash-probe-skip-overflow-commit")
		if err != nil {
			t.Fatal(err)
		}

		inputID := seedCheckpointInput(t, store, sess.ID, agentmodel.Checkpoint{
			Host:      jsontext.Value(`{"probe":"skip_overflow_commit"}`),
			Phase:     agentmodel.PhaseModel,
			StepsLeft: 10,
			ToolsLeft: 2,
		}, 10, "run skip overflow commit probe")

		svc1 := agent.NewService(store)
		t.Cleanup(svc1.Close)
		tools := &countingTools{}

		var model1Calls atomic.Int32
		model1 := generateFunc(func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			if model1Calls.Add(1) == 1 {
				return toolCallResponse(
					llm.ToolCall{ID: "ov1", Name: "lookup", Arguments: jsontext.Value(`{}`)},
					llm.ToolCall{ID: "ov2", Name: "lookup", Arguments: jsontext.Value(`{}`)},
					llm.ToolCall{ID: "ov3", Name: "lookup", Arguments: jsontext.Value(`{}`)},
				), nil
			}
			t.Error("second model call must not run after SuspendChat in third ToolResult hook")
			return response("unexpected second call"), nil
		})

		var toolResultHooks atomic.Int32
		req1 := agent.Request{
			MaxSteps: 10,
			Tools:    []tool.ResolvedTool{lookupTool()},
			Hooks: agent.Hooks{
				ToolResult: func(_ context.Context, _ agent.ToolProjection) {
					if toolResultHooks.Add(1) == 3 {
						svc1.SuspendChat()
					}
				},
			},
			Model: llm.Request{
				Model:        limitModelSpec(),
				Instructions: "Skip overflow commit probe.",
			},
		}
		handle1, err := svc1.Start(ctx, agent.Call{
			SessionID:      sess.ID,
			RestartEntryID: inputID,
			CheckpointHost: jsontext.Value(`{"probe":"skip_overflow_commit"}`),
			Model:          model1,
			Tools:          tools,
			Request:        req1,
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := svc1.Wait(ctx, handle1); err != nil {
			t.Fatal(err)
		}

		if model1Calls.Load() != 1 || toolResultHooks.Load() != 3 || tools.calls.Load() != 0 {
			t.Fatalf("pre-recovery state mismatch: model1Calls=%d toolResultHooks=%d tools=%d", model1Calls.Load(), toolResultHooks.Load(), tools.calls.Load())
		}
		_, receiptBefore, err := svc1.Execution(ctx, handle1)
		if err != nil {
			t.Fatal(err)
		}
		if receiptBefore.Checkpoint == nil {
			t.Fatal("missing checkpoint after SuspendChat in skipOverflowBatch")
		}
		if receiptBefore.Checkpoint.Phase != agentmodel.PhaseModel || receiptBefore.Checkpoint.ToolsLeft != 0 || len(receiptBefore.Checkpoint.Calls) != 0 || receiptBefore.Checkpoint.NextTool != 0 {
			t.Fatalf("checkpoint after skipOverflowBatch commit = %+v, want Phase=model ToolsLeft=0 Calls=empty NextTool=0", receiptBefore.Checkpoint)
		}

		svc2 := agent.NewService(store)
		t.Cleanup(svc2.Close)
		var recoveryCalls int
		var recoveredDisableTools, recoveredFinalInst bool
		var unexecutedToolErrCount int
		var finishResult agent.Result
		var finishErr error
		model2 := generateFunc(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			recoveryCalls++
			recoveredDisableTools = req.DisableTools
			recoveredFinalInst = strings.Contains(req.Instructions, agent.FinalInstructions)
			for _, m := range req.Messages {
				if m.Role == llm.RoleTool && m.IsError {
					unexecutedToolErrCount++
				}
			}
			return response("recovered after skipOverflowBatch commit"), nil
		})
		handle2, err := svc2.Start(ctx, agent.Call{
			SessionID:      sess.ID,
			RestartEntryID: inputID,
			CheckpointHost: jsontext.Value(`{"probe":"skip_overflow_commit"}`),
			Model:          model2,
			Tools:          tools,
			Request: agent.Request{
				MaxSteps: 10,
				Tools:    []tool.ResolvedTool{lookupTool()},
				Model:    llm.Request{Model: limitModelSpec(), Instructions: "Skip overflow commit probe."},
			},
		}, func(_ context.Context, _ agent.Handle, res agent.Result, callErr error) error {
			finishResult, finishErr = res, callErr
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := svc2.Wait(ctx, handle2); err != nil {
			t.Fatal(err)
		}
		if finishErr != nil {
			t.Fatalf("recovered run error: %v", finishErr)
		}
		if recoveryCalls != 1 || !recoveredDisableTools || !recoveredFinalInst {
			t.Fatalf("recovery final turn mismatch: calls=%d disabled=%v finalInst=%v", recoveryCalls, recoveredDisableTools, recoveredFinalInst)
		}
		if unexecutedToolErrCount != 3 {
			t.Fatalf("recovery request unexecuted tool error messages = %d, want 3", unexecutedToolErrCount)
		}
		if tools.calls.Load() != 0 {
			t.Fatalf("tools executed = %d, want 0", tools.calls.Load())
		}
		if finishResult.Response.Text != "recovered after skipOverflowBatch commit" || !finishResult.Partial {
			t.Fatalf("recovered result = (text=%q partial=%v), want text preserved and partial=true", finishResult.Response.Text, finishResult.Partial)
		}
	})
}

// TestRunnerLegacyInFlightToolsLeftZeroRecovery verifies M1:
// resuming a legacy PhaseInFlight checkpoint with ToolsLeft=0, StepsLeft>0, and Prepared.DisableTools=false
// upgrades the replayed request into a single disabled-tools FinalInstructions turn instead of replaying
// a tool-enabled request that fails when toolsLeft <= 0.
func TestRunnerLegacyInFlightToolsLeftZeroRecovery(t *testing.T) {
	t.Parallel()
	h := databasetest.Open(t, database.SQLite)
	store := agentdb.New(h)
	ctx := t.Context()
	sess, err := store.Resolve(ctx, "", "chat", "legacy-inflight-tools-zero")
	if err != nil {
		t.Fatal(err)
	}

	userMsg := llm.TextMessage(llm.RoleUser, "finish legacy run")
	userMsgBytes, err := json.Marshal([]llm.Message{userMsg})
	if err != nil {
		t.Fatal(err)
	}
	userContent := agentdb.NewContent(sess.ID, "json", userMsgBytes)
	partBytes, err := json.Marshal(userMsg)
	if err != nil {
		t.Fatal(err)
	}
	partContent := agentdb.NewContent(sess.ID, "json", partBytes)

	inputID := base.NewAgentEntryID()
	modelEntryID := base.NewAgentEntryID()
	legacyPrepared := llm.Request{
		Instructions: "Legacy instructions.",
		DisableTools: false,
		Tools:        []llm.Tool{{Name: "lookup", Description: "lookup", Parameters: jsontext.Value(`{"type":"object"}`)}},
	}
	snapshotBytes, err := json.Marshal(agentmodel.RequestSnapshot{
		Parameters: jsontext.Value(`{}`),
		Inputs:     []agentmodel.RequestPart{{ContentID: partContent.ID}},
		Prepared:   &legacyPrepared,
	})
	if err != nil {
		t.Fatal(err)
	}
	reqContent := agentdb.NewContent(sess.ID, "json", snapshotBytes)

	cp := agentmodel.Checkpoint{
		Host:         jsontext.Value(`{"legacy":"inflight_zero"}`),
		Phase:        agentmodel.PhaseInFlight,
		ModelEntryID: modelEntryID,
		StepsLeft:    8,
		ToolsLeft:    0,
		Retried:      false,
	}
	receipt := agentmodel.Execution{
		Config:         jsontext.Value(`{}`),
		Status:         "running",
		StartedAt:      sqltype.NormalizeTime(time.Now()),
		OutputEntryIDs: []base.AgentEntryID{},
		Limitations:    []string{},
		Checkpoint:     &cp,
	}
	rawExec, err := sqltype.EncodeJSON(receipt)
	if err != nil {
		t.Fatal(err)
	}
	inputRow := agentmodel.Entry{
		ID:           inputID,
		SessionID:    sess.ID,
		InputEntryID: inputID,
		Kind:         "message",
		Role:         "user",
		Source:       "input",
		Status:       "running",
		ContentID:    userContent.ID,
		Execution:    rawExec,
	}
	if err := store.Append(ctx, &inputRow, userContent); err != nil {
		t.Fatal(err)
	}
	modelRow := agentmodel.Entry{
		ID:               modelEntryID,
		SessionID:        sess.ID,
		InputEntryID:     inputID,
		Kind:             "message",
		Role:             "assistant",
		Source:           "model",
		Status:           "running",
		RequestContentID: reqContent.ID,
		StartedAt:        sqltype.NormalizeTime(time.Now()),
	}
	if err := store.Append(ctx, &modelRow, reqContent, partContent); err != nil {
		t.Fatal(err)
	}

	svc := agent.NewService(store)
	t.Cleanup(svc.Close)
	tools := &countingTools{}

	var calls int
	var sawDisabled, sawFinalInst bool
	var finishResult agent.Result
	var finishErr error
	model := generateFunc(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
		calls++
		sawDisabled = req.DisableTools
		sawFinalInst = strings.Contains(req.Instructions, agent.FinalInstructions)
		if !req.DisableTools {
			return toolCallResponse(llm.ToolCall{ID: "legacy_tool", Name: "lookup", Arguments: jsontext.Value(`{}`)}), nil
		}
		return response("legacy inflight graceful wrap-up"), nil
	})

	handle, err := svc.Start(ctx, agent.Call{
		SessionID:      sess.ID,
		RestartEntryID: inputID,
		CheckpointHost: jsontext.Value(`{"legacy":"inflight_zero"}`),
		Model:          model,
		Tools:          tools,
		Request: agent.Request{
			MaxSteps: 10,
			Tools:    []tool.ResolvedTool{lookupTool()},
			Model:    llm.Request{Model: limitModelSpec(), Instructions: "Legacy instructions."},
		},
	}, func(_ context.Context, _ agent.Handle, res agent.Result, callErr error) error {
		finishResult, finishErr = res, callErr
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Wait(ctx, handle); err != nil {
		t.Fatal(err)
	}
	if finishErr != nil {
		t.Fatalf("legacy PhaseInFlight recovery failed: %v", finishErr)
	}
	if calls != 1 || !sawDisabled || !sawFinalInst {
		t.Fatalf("legacy PhaseInFlight recovery request mismatch: calls=%d disabled=%v finalInst=%v", calls, sawDisabled, sawFinalInst)
	}
	if tools.calls.Load() != 0 {
		t.Fatalf("tools executed = %d, want 0", tools.calls.Load())
	}
	if finishResult.Response.Text != "legacy inflight graceful wrap-up" || !finishResult.Partial {
		t.Fatalf("legacy PhaseInFlight result = (text=%q partial=%v), want preserved text and partial=true", finishResult.Response.Text, finishResult.Partial)
	}
}

// TestRunnerLegacyCheckpointToolsLeftCompatibility verifies AC #4:
// a deserialized historical checkpoint with ToolsLeft=10 allows only 10 more tool calls
// before triggering the final turn, without resetting to 256 or panicking.
func TestRunnerLegacyCheckpointToolsLeftCompatibility(t *testing.T) {
	t.Parallel()
	h := databasetest.Open(t, database.SQLite)
	store := agentdb.New(h)
	ctx := t.Context()
	sess, err := store.Resolve(ctx, "", "chat", "legacy-tools-left-10")
	if err != nil {
		t.Fatal(err)
	}

	inputID := seedCheckpointInput(t, store, sess.ID, agentmodel.Checkpoint{
		Host:      jsontext.Value(`{"legacy":true}`),
		Phase:     agentmodel.PhaseModel,
		StepsLeft: 20,
		ToolsLeft: 10,
	}, 20, "resume legacy")

	svc := agent.NewService(store)
	t.Cleanup(svc.Close)
	tools := &countingTools{}

	var turns int
	var turn3Disabled, turn3FinalInst bool
	var gotText string
	var gotErr error
	model := generateFunc(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
		turns++
		switch turns {
		case 1:
			batch := make([]llm.ToolCall, 6)
			for i := range batch {
				batch[i] = llm.ToolCall{ID: fmt.Sprintf("leg_a_%d", i), Name: "lookup", Arguments: jsontext.Value(`{}`)}
			}
			return toolCallResponse(batch...), nil
		case 2:
			batch := make([]llm.ToolCall, 4)
			for i := range batch {
				batch[i] = llm.ToolCall{ID: fmt.Sprintf("leg_b_%d", i), Name: "lookup", Arguments: jsontext.Value(`{}`)}
			}
			return toolCallResponse(batch...), nil
		default:
			turn3Disabled = req.DisableTools
			turn3FinalInst = strings.Contains(req.Instructions, agent.FinalInstructions)
			return response("legacy final after 10 tools"), nil
		}
	})

	handle, err := svc.Start(ctx, agent.Call{
		SessionID:      sess.ID,
		RestartEntryID: inputID,
		CheckpointHost: jsontext.Value(`{"legacy":true}`),
		Model:          model,
		Tools:          tools,
		Request: agent.Request{
			MaxSteps: 20,
			Tools:    []tool.ResolvedTool{lookupTool()},
			Model:    llm.Request{Model: limitModelSpec(), Instructions: "Legacy."},
		},
	}, func(_ context.Context, _ agent.Handle, res agent.Result, callErr error) error {
		gotText, gotErr = res.Response.Text, callErr
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Wait(ctx, handle); err != nil {
		t.Fatal(err)
	}
	if gotErr != nil {
		t.Fatalf("legacy resume failed: %v", gotErr)
	}
	if tools.calls.Load() != 10 {
		t.Fatalf("executed tools = %d, want exactly 10 (must not reset to 256)", tools.calls.Load())
	}
	if turns != 3 || !turn3Disabled || !turn3FinalInst {
		t.Fatalf("expected final turn on turn 3: turns=%d disabled=%v finalInst=%v", turns, turn3Disabled, turn3FinalInst)
	}
	if gotText != "legacy final after 10 tools" {
		t.Fatalf("final text = %q", gotText)
	}
}
