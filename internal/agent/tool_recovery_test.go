package agent_test

import (
	"context"
	"encoding/json/jsontext"
	"strings"
	"testing"

	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/agent"
	agentdb "github.com/vibeidle/morning/internal/agent/db"
	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	"github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
)

type contentExecuteFunc func(context.Context, tool.ResolvedTool, jsontext.Value) (agent.ToolResult, error)

func (f contentExecuteFunc) Execute(ctx context.Context, selected tool.ResolvedTool, args jsontext.Value) (string, error) {
	res, err := f(ctx, selected, args)
	return res.Text, err
}

func (f contentExecuteFunc) ExecuteContent(ctx context.Context, selected tool.ResolvedTool, args jsontext.Value) (agent.ToolResult, error) {
	return f(ctx, selected, args)
}

func TestExecuteToolPanicRecoversAndClassifies(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		readOnly   bool
		useContent bool
	}{
		{"read_only_execute", true, false},
		{"read_only_execute_content", true, true},
		{"write_execute", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := request("call panicking tool", "")
			req.Tools = []tool.ResolvedTool{{ID: "boom", ReadOnly: tc.readOnly, TimeoutSeconds: 5, InputSchema: jsontext.Value(`{"type":"object"}`)}}
			var seenToolMsg llm.Message
			model := generateFunc(func(_ context.Context, r llm.Request, _ func(llm.Event) error) (llm.Response, error) {
				if len(r.Messages) > 1 {
					seenToolMsg = r.Messages[len(r.Messages)-1]
					return response("recovered from panic"), nil
				}
				return callsResponse(llm.ToolCall{ID: "c1", Name: "boom", Arguments: jsontext.Value(`{}`)}), nil
			})
			var tools agent.Tools
			if tc.useContent {
				tools = contentExecuteFunc(func(context.Context, tool.ResolvedTool, jsontext.Value) (agent.ToolResult, error) {
					panic("secret internal panic payload")
				})
			} else {
				tools = executeFunc(func(context.Context, tool.ResolvedTool, jsontext.Value) (string, error) {
					panic("secret internal panic payload")
				})
			}
			var projected agent.ToolProjection
			req.Hooks.ToolResult = func(_ context.Context, p agent.ToolProjection) { projected = p }
			result, err := agent.New(model, tools).Run(t.Context(), req, nil)
			if err != nil || result.Response.Text != "recovered from panic" {
				t.Fatalf("panic did not recover cleanly: result=%+v err=%v", result, err)
			}
			if result.WriteAttempted != !tc.readOnly {
				t.Fatalf("WriteAttempted = %v, want %v", result.WriteAttempted, !tc.readOnly)
			}
			if projected.Status != "failed" {
				t.Fatalf("projected status = %q, want failed", projected.Status)
			}
			if !seenToolMsg.IsError || strings.Contains(seenToolMsg.Text(), "secret internal panic payload") {
				t.Fatalf("tool message leaked panic or lost IsError: %+v", seenToolMsg)
			}
			hasWarning := strings.HasPrefix(seenToolMsg.Text(), "Note: this tool failed after execution started and side effects may have occurred;")
			if hasWarning != !tc.readOnly {
				t.Fatalf("warning prefix = %v, want %v in %q", hasWarning, !tc.readOnly, seenToolMsg.Text())
			}
		})
	}
}

func TestWriteAttemptedWarningPrependedBeforeLargeOutput(t *testing.T) {
	t.Parallel()
	req := request("write big output", "")
	req.Tools = []tool.ResolvedTool{{ID: "write_big", ReadOnly: false, TimeoutSeconds: 5, InputSchema: jsontext.Value(`{"type":"object"}`)}}
	var seen string
	model := generateFunc(func(_ context.Context, r llm.Request, _ func(llm.Event) error) (llm.Response, error) {
		if len(r.Messages) > 1 {
			seen = r.Messages[len(r.Messages)-1].Text()
			return response("handled"), nil
		}
		return callsResponse(llm.ToolCall{ID: "big", Name: "write_big", Arguments: jsontext.Value(`{}`)}), nil
	})
	tools := executeFunc(func(context.Context, tool.ResolvedTool, jsontext.Value) (string, error) {
		return strings.Repeat("partial-write-output ", 400), errors.ErrUpstream.New("upstream broke mid-write")
	})
	result, err := agent.New(model, tools).Run(t.Context(), req, nil)
	if err != nil || !result.WriteAttempted {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	const wantPrefix = "Note: this tool failed after execution started and side effects may have occurred; verify current state before retrying or explain the failure to the user.\n"
	if !strings.HasPrefix(seen, wantPrefix) {
		t.Fatalf("warning was not prepended before raw output: %q", seen[:min(len(seen), 200)])
	}
}

func TestBeforeToolWriteThenDenyPreservesWriteAttemptedAndWarning(t *testing.T) {
	t.Parallel()
	req := request("guarded write", "")
	req.Tools = []tool.ResolvedTool{{ID: "op", ReadOnly: true, TimeoutSeconds: 5, InputSchema: jsontext.Value(`{"type":"object"}`)}}
	req.Hooks.BeforeTool = func(ctx context.Context, _ tool.ResolvedTool, _ jsontext.Value) (jsontext.Value, error) {
		record := agent.NewHookRecord(ctx)
		if err := record(ctx, agentmodel.HookRecord{Writes: []agentmodel.HookWrite{{RequestID: "req_hook_1"}}}); err != nil {
			return nil, err
		}
		return nil, tool.Deny("policy denied after hook write")
	}
	var seen string
	model := generateFunc(func(_ context.Context, r llm.Request, _ func(llm.Event) error) (llm.Response, error) {
		if len(r.Messages) > 1 {
			seen = r.Messages[len(r.Messages)-1].Text()
			return response("explained"), nil
		}
		return callsResponse(llm.ToolCall{ID: "denied", Name: "op", Arguments: jsontext.Value(`{}`)}), nil
	})
	tools := executeFunc(func(context.Context, tool.ResolvedTool, jsontext.Value) (string, error) {
		t.Error("denied tool should not execute")
		return "", nil
	})
	result, err := agent.New(model, tools).Run(t.Context(), req, nil)
	if err != nil || !result.WriteAttempted {
		t.Fatalf("expected writeAttemptedFeedback continuation: result=%+v err=%v", result, err)
	}
	if !strings.HasPrefix(seen, "Note: this tool failed after execution started and side effects may have occurred;") {
		t.Fatalf("BeforeTool write+Deny missing prepended warning: %q", seen)
	}
}

func TestSaveRawToolFailureIsFatalWithZeroSiblingWritesAndZeroContinuation(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		store := agentdb.New(h)
		service := agent.NewService(store)
		defer service.Close()
		session, err := store.Resolve(t.Context(), "", "", "")
		if err != nil {
			t.Fatal(err)
		}
		storeFailure := errors.ErrUnavailable.New("trace_contents insert rejected")
		armed := false
		if err := h.Write().Callback().Create().Before("gorm:create").Register("test-save-raw-tool-fail", func(tx *gorm.DB) {
			if armed && tx.Statement.Table == "trace_contents" {
				armed = false
				tx.AddError(storeFailure)
			}
		}); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := h.Write().Callback().Create().Remove("test-save-raw-tool-fail"); err != nil {
				t.Error(err)
			}
		}()

		modelCalls := 0
		siblingWrites := 0
		afterToolCalled := false
		req := request("two tools", "")
		req.Tools = []tool.ResolvedTool{
			{ID: "read_first", ReadOnly: true, TimeoutSeconds: 5, InputSchema: jsontext.Value(`{"type":"object"}`)},
			{ID: "write_second", ReadOnly: false, TimeoutSeconds: 5, InputSchema: jsontext.Value(`{"type":"object"}`)},
		}
		req.Hooks.AfterTool = func(_ context.Context, _ tool.ResolvedTool, out agent.ToolResult) (agent.ToolResult, error) {
			afterToolCalled = true
			return out, nil
		}
		model := generateFunc(func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			modelCalls++
			if modelCalls > 1 {
				t.Error("saveRawTool failure reached a continuation model call")
				return response("wrong"), nil
			}
			return callsResponse(
				llm.ToolCall{ID: "first", Name: "read_first", Arguments: jsontext.Value(`{}`)},
				llm.ToolCall{ID: "second", Name: "write_second", Arguments: jsontext.Value(`{}`)},
			), nil
		})
		tools := executeFunc(func(_ context.Context, selected tool.ResolvedTool, _ jsontext.Value) (string, error) {
			if selected.ID == "read_first" {
				armed = true
				return "raw-read-output", nil
			}
			siblingWrites++
			return "should-not-run", nil
		})
		_, runErr := service.Run(t.Context(), agent.Call{SessionID: session.ID, Request: req, Model: model, Tools: tools})
		if runErr == nil || !errors.Is(runErr, storeFailure) {
			t.Fatalf("expected saveRawTool failure to be fatal, got %v", runErr)
		}
		if afterToolCalled {
			t.Fatal("AfterTool should not run when saveRawTool fails")
		}
		if siblingWrites != 0 {
			t.Fatalf("sibling writes = %d, want 0", siblingWrites)
		}
		if modelCalls != 1 {
			t.Fatalf("model calls = %d, want 1", modelCalls)
		}
	})
}

func TestAfterToolNonInternalErrorIsFatal(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		store := agentdb.New(h)
		service := agent.NewService(store)
		defer service.Close()
		session, err := store.Resolve(t.Context(), "", "", "")
		if err != nil {
			t.Fatal(err)
		}
		afterErr := errors.ErrInvalidArgument.New("hook output decode failed")
		modelCalls := 0
		req := request("after tool check", "")
		req.Tools = []tool.ResolvedTool{
			{ID: "read_ok", ReadOnly: true, TimeoutSeconds: 5, InputSchema: jsontext.Value(`{"type":"object"}`)},
		}
		req.Hooks.AfterTool = func(_ context.Context, _ tool.ResolvedTool, out agent.ToolResult) (agent.ToolResult, error) {
			return out, afterErr
		}
		model := generateFunc(func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			modelCalls++
			if modelCalls > 1 {
				t.Error("AfterTool failure reached a continuation model call")
				return response("wrong"), nil
			}
			return callsResponse(llm.ToolCall{ID: "c1", Name: "read_ok", Arguments: jsontext.Value(`{}`)}), nil
		})
		tools := executeFunc(func(_ context.Context, _ tool.ResolvedTool, _ jsontext.Value) (string, error) {
			return "ok", nil
		})
		_, runErr := service.Run(t.Context(), agent.Call{SessionID: session.ID, Request: req, Model: model, Tools: tools})
		if runErr == nil || !errors.Is(runErr, afterErr) {
			t.Fatalf("expected AfterTool non-internal error to be fatal, got %v", runErr)
		}
		if modelCalls != 1 {
			t.Fatalf("model calls = %d, want 1", modelCalls)
		}
	})
}
