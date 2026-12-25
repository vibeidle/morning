package agent_test

import (
	"context"
	"encoding/json/jsontext"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"gorm.io/gorm"

	agentdb "github.com/vibeidle/morning/internal/agent/db"
	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"

	"github.com/vibeidle/morning/internal/agent"
	"github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/llm"
)

type executeFunc func(context.Context, tool.ResolvedTool, jsontext.Value) (string, error)

func (f executeFunc) Execute(ctx context.Context, selected tool.ResolvedTool, args jsontext.Value) (string, error) {
	return f(ctx, selected, args)
}

func callsResponse(calls ...llm.ToolCall) llm.Response {
	parts := make([]llm.Part, len(calls))
	for i := range calls {
		parts[i] = llm.Part{Type: llm.PartToolCall, ToolCall: &calls[i]}
	}
	return llm.Response{Status: "completed", Message: llm.Message{Role: llm.RoleAssistant, Parts: parts}, ToolCalls: calls}
}

func TestToolFailureSentences(t *testing.T) {
	t.Parallel()
	for _, ending := range []string{".", "!", "?", ""} {
		for _, outcome := range []string{"correctable", "fatal", "not-executed"} {
			t.Run(outcome+"/"+ending, func(t *testing.T) {
				detail := "Unsupported session association filter: groupID is not declared by this source"
				failure := error(errors.ErrInvalidArgument.New(detail + ending))
				sentence := detail + ending
				if ending == "" {
					sentence += "."
				}
				want := "Tool failed: " + sentence
				switch outcome {
				case "correctable":
					failure = tool.Correctable(failure)
					want += " Check the arguments and available resources before making a corrected call."
				case "fatal":
					failure = errors.ErrPermissionDenied.New(detail + ending)
					want += " Do not infer that actions already taken were rolled back, and do not retry automatically."
				case "not-executed":
					want = "Tool not executed because the turn ended: " + sentence
				}
				req := request("call tool", "")
				req.Tools = []tool.ResolvedTool{{ID: "op", ReadOnly: true, TimeoutSeconds: 1, InputSchema: jsontext.Value(`{"type":"object"}`)}}
				model := generateFunc(func(_ context.Context, r llm.Request, _ func(llm.Event) error) (llm.Response, error) {
					if len(r.Messages) > 1 {
						return response("done"), nil
					}
					resp := callsResponse(llm.ToolCall{ID: "call", Name: "op", Arguments: jsontext.Value(`{}`)})
					if outcome == "not-executed" {
						return resp, failure
					}
					return resp, nil
				})
				tools := executeFunc(func(context.Context, tool.ResolvedTool, jsontext.Value) (string, error) { return "", failure })
				result, err := agent.New(model, tools).Run(t.Context(), req, nil)
				if (err == nil) != (outcome == "correctable") || len(result.Messages) < 3 {
					t.Fatalf("unexpected tool outcome: messages=%+v err=%v", result.Messages, err)
				}
				if msg := result.Messages[2]; msg.Role != llm.RoleTool || !msg.IsError || msg.Text() != want {
					t.Fatalf("model-visible tool result = %q, want %q", msg.Text(), want)
				}
			})
		}
	}
}

func TestInvalidWriteArgumentsCanBeCorrected(t *testing.T) {
	t.Parallel()
	req := request("write seven", "")
	req.Tools = []tool.ResolvedTool{{ID: "write", TimeoutSeconds: 1, InputSchema: jsontext.Value(`{"type":"object","properties":{"number":{"type":"integer"}},"required":["number"],"additionalProperties":false}`)}}
	const display = `{"type":"object","properties":{"number":{"description":"A number"}}}`
	req.Tools[0].DisplaySchema = jsontext.Value(display)
	var ledger []string
	tools := executeFunc(func(_ context.Context, _ tool.ResolvedTool, args jsontext.Value) (string, error) {
		ledger = append(ledger, string(args))
		return "saved seven", nil
	})
	model := generateFunc(func(_ context.Context, r llm.Request, _ func(llm.Event) error) (llm.Response, error) {
		switch len(r.Messages) {
		case 1:
			if len(r.Tools) != 1 || string(r.Tools[0].Parameters) != display {
				t.Fatalf("model tool declaration: %+v", r.Tools)
			}
			return callsResponse(llm.ToolCall{ID: "bad", Name: "write", Arguments: jsontext.Value(`{"number":"7"}`)}), nil
		case 3:
			msg := r.Messages[2]
			if msg.ToolCallID != "bad" || !msg.IsError || !strings.Contains(msg.Text(), "/number") || !strings.Contains(msg.Text(), "not executed and no side effects occurred") {
				t.Fatalf("model did not receive actionable argument failure: %+v", msg)
			}
			return callsResponse(llm.ToolCall{ID: "fixed", Name: "write", Arguments: jsontext.Value(`{"number":7}`)}), nil
		default:
			if r.Messages[len(r.Messages)-1].Text() != "saved seven" {
				t.Fatal("corrected result missing")
			}
			return response("done"), nil
		}
	})
	result, err := agent.New(model, tools).Run(t.Context(), req, nil)
	if err != nil || result.Response.Text != "done" || !slices.Equal(ledger, []string{`{"number":7}`}) {
		t.Fatalf("correctable arguments ended the turn or caused an invalid effect: result=%q ledger=%v err=%v", result.Response.Text, ledger, err)
	}
}

func TestFatalToolOutcomesEndBatchAndReplay(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"permission", "unauthenticated", "record-finish", "rejected-write-record-finish", "canceled", "unknown-internal"} {
		t.Run(scenario, func(t *testing.T) {
			databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
				store := agentdb.New(h)
				service := agent.NewService(store)
				defer service.Close()
				session, err := store.Resolve(t.Context(), "", "", "")
				if err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				req := request("perform batch", "")
				req.Tools = []tool.ResolvedTool{{ID: "op", ReadOnly: true, TimeoutSeconds: 1, InputSchema: jsontext.Value(`{"type":"object","properties":{"action":{"type":"string"}},"required":["action"]}`)}}
				calls := []llm.ToolCall{
					{ID: "first", Name: "op", Arguments: jsontext.Value(`{"action":"first"}`)},
					{ID: "second", Name: "op", Arguments: jsontext.Value(`{"action":"second"}`)},
					{ID: "last", Name: "op", Arguments: jsontext.Value(`{"action":"last"}`)},
				}
				if scenario == "rejected-write-record-finish" {
					write := req.Tools[0]
					write.ID, write.ReadOnly = "write", false
					req.Tools = append(req.Tools, write)
					calls[1].Name = write.ID
				}
				model := generateFunc(func(_ context.Context, r llm.Request, _ func(llm.Event) error) (llm.Response, error) {
					for _, msg := range r.Messages {
						if msg.Role == llm.RoleTool {
							t.Error("fatal outcome reached a continuation model request")
							return response("wrong continuation"), nil
						}
					}
					return callsResponse(calls...), nil
				})
				storeFailure := errors.ErrUnavailable.New("Record completion rejected")
				armed := false
				if scenario == "record-finish" || scenario == "rejected-write-record-finish" {
					if err := h.Write().Callback().Update().Before("gorm:update").Register("test-tool-finish", func(tx *gorm.DB) {
						if armed && tx.Statement.Table == "agent_session_entries" {
							armed = false
							tx.AddError(storeFailure)
						}
					}); err != nil {
						t.Fatal(err)
					}
					defer func() {
						if err := h.Write().Callback().Update().Remove("test-tool-finish"); err != nil {
							t.Error(err)
						}
					}()
				}
				var ledger []string
				tools := executeFunc(func(_ context.Context, _ tool.ResolvedTool, args jsontext.Value) (string, error) {
					if strings.Contains(string(args), "second") {
						switch scenario {
						case "permission":
							return "", errors.ErrPermissionDenied.New("Permission revoked")
						case "unauthenticated":
							return "", errors.ErrUnauthenticated.New("Identity no longer exists")
						case "record-finish", "rejected-write-record-finish":
							armed = true
							return "", tool.Correctable(errors.ErrNotFound.New("Read target is missing"))
						case "canceled":
							cancel()
							return "", context.Canceled
						default:
							return "", fmt.Errorf("private internal failure")
						}
					}
					ledger = append(ledger, string(args))
					return "completed first", nil
				})
				projected := map[string]agent.ToolProjection{}
				req.Hooks.ToolResult = func(_ context.Context, p agent.ToolProjection) { projected[p.ProviderCallID] = p }
				result, runErr := service.Run(ctx, agent.Call{SessionID: session.ID, Request: req, Model: model, Tools: tools})
				if runErr == nil || result.Response.Text == "wrong continuation" {
					t.Fatalf("fatal outcome recovered: %v", runErr)
				}
				if (scenario == "record-finish" || scenario == "rejected-write-record-finish") && !errors.Is(runErr, storeFailure) {
					t.Fatalf("record error hidden: %v", runErr)
				}
				if want := scenario == "rejected-write-record-finish"; result.WriteAttempted != want {
					t.Fatalf("write attempt provenance = %v, want %v", result.WriteAttempted, want)
				}
				wantLedger := []string{`{"action":"first"}`}
				if !slices.Equal(ledger, wantLedger) {
					t.Fatalf("unexecuted sibling or repeated write affected ledger: %v", ledger)
				}
				wantStatus := "failed"
				if scenario == "canceled" {
					wantStatus = "canceled"
				}
				if projected["first"].Status != "succeeded" || projected["second"].Status != wantStatus || projected["last"].Status != wantStatus || !strings.Contains(projected["last"].Error, "not executed") {
					t.Fatalf("untruthful outcomes: %+v", projected)
				}
				entries, err := store.Entries(t.Context(), session.ID, "", 0, 0, 100)
				if err != nil {
					t.Fatal(err)
				}
				receipt, err := entries[0].Execution.Decode[agentmodel.Execution]()
				if err != nil || receipt.Status != wantStatus {
					t.Fatalf("receipt=%+v err=%v", receipt, err)
				}
				for _, e := range entries {
					if e.Role != "tool" {
						continue
					}
					p := projected[e.ProviderCallID]
					if e.Status != p.Status || e.Error != p.Error {
						t.Fatalf("projection differs from stored result: %+v %+v", e, p)
					}
				}
				replay := generateFunc(func(_ context.Context, r llm.Request, _ func(llm.Event) error) (llm.Response, error) {
					seen := map[string]int{}
					for _, msg := range r.Messages {
						if msg.Role != llm.RoleTool {
							continue
						}
						seen[msg.ToolCallID]++
						if msg.IsError != (msg.ToolCallID != "first") {
							t.Errorf("replayed error flag lost: %+v", msg)
						}
						if msg.ToolCallID == "last" && !strings.Contains(msg.Text(), "not executed") {
							t.Error("unexecuted reason lost", msg.Text())
						}
						if strings.Contains(msg.Text(), "private internal failure") {
							t.Error("internal diagnostics leaked")
						}
					}
					if len(seen) != 3 || seen["first"] != 1 || seen["second"] != 1 || seen["last"] != 1 {
						t.Fatalf("orphan or duplicate results: %v", seen)
					}
					return response("next turn"), nil
				})
				if _, err := service.Run(t.Context(), agent.Call{SessionID: session.ID, Request: request("next", ""), Model: replay}); err != nil {
					t.Fatal(err)
				}
			})
		})
	}
}

func TestWriteDeadlineAfterEffectReportsWarningAndContinues(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		req := request("perform writes", "")
		req.Tools = []tool.ResolvedTool{{ID: "write", TimeoutSeconds: 1, InputSchema: jsontext.Value(`{"type":"object"}`)}}
		var effects []string
		tools := executeFunc(func(ctx context.Context, _ tool.ResolvedTool, args jsontext.Value) (string, error) {
			effects = append(effects, string(args))
			if strings.Contains(string(args), "slow") {
				<-ctx.Done()
			}
			return "effect recorded", nil
		})
		var seenSlow string
		model := generateFunc(func(_ context.Context, r llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			if len(r.Messages) > 1 {
				for _, m := range r.Messages {
					if m.Role == llm.RoleTool && m.ToolCallID == "second" {
						seenSlow = m.Text()
					}
				}
				return response("verified after timeout"), nil
			}
			return callsResponse(llm.ToolCall{ID: "first", Name: "write", Arguments: jsontext.Value(`{"value":"fast"}`)}, llm.ToolCall{ID: "second", Name: "write", Arguments: jsontext.Value(`{"value":"slow"}`)}), nil
		})
		result, err := agent.New(model, tools).Run(t.Context(), req, nil)
		if err != nil || !result.WriteAttempted || result.Response.Text != "verified after timeout" {
			t.Fatalf("deadline outcome=%v result=%+v ledger=%v", err, result, effects)
		}
		if !strings.HasPrefix(seenSlow, "Note: this tool failed after execution started and side effects may have occurred;") {
			t.Fatalf("missing prepended write warning: %q", seenSlow)
		}
		if !slices.Equal(effects, []string{`{"value":"fast"}`, `{"value":"slow"}`}) {
			t.Fatalf("ledger=%v", effects)
		}
	})
}

func TestInstalledToolInheritsRunDeadline(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		req := request("read", "")
		req.TimeoutSeconds = 300
		selected := tool.ResolvedTool{ID: "local.reader.read", DefinitionID: "plugin", InputSchema: jsontext.Value(`{"type":"object"}`)}
		req.Tools = []tool.ResolvedTool{{ID: "call_tool", TimeoutSeconds: 5, InputSchema: selected.InputSchema}}
		calls := 0
		model := generateFunc(func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error) {
			if calls != 0 {
				return response("done"), nil
			}
			return callsResponse(llm.ToolCall{ID: "long", Name: "call_tool", Arguments: jsontext.Value(`{}`)}), nil
		})
		runner := agent.New(model, deferredTools{ask: selected, raw: executeFunc(func(ctx context.Context, _ tool.ResolvedTool, _ jsontext.Value) (string, error) {
			calls++
			deadline, ok := ctx.Deadline()
			if !ok || time.Until(deadline) != 300*time.Second {
				t.Fatalf("tool deadline %v, %t", deadline, ok)
			}
			return "ok", nil
		})})
		if _, err := runner.Run(t.Context(), req, nil); err != nil || calls != 1 {
			t.Fatalf("installed calls=%d, err=%v", calls, err)
		}
		req.Tools[0].TimeoutSeconds = 0
		if _, err := runner.Run(t.Context(), req, nil); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("zero ordinary tool timeout: %v", err)
		}
	})
}

func TestDirectToolDeadline(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		synctest.Test(t, func(t *testing.T) {
			t.Cleanup(func() {
				if err := handle.Close(); err != nil {
					t.Error(err)
				}
			})
			service := agent.NewService(agentdb.New(handle))
			defer service.Close()
			req := request("read", "")
			req.Tools = []tool.ResolvedTool{{ID: "read", TimeoutSeconds: 1, ReadOnly: true, InputSchema: jsontext.Value(`{"type":"object"}`)}}
			model := generateFunc(func(_ context.Context, r llm.Request, _ func(llm.Event) error) (llm.Response, error) {
				if len(r.Messages) > 1 {
					return response("read timed out"), nil
				}
				return callsResponse(llm.ToolCall{ID: "slow", Name: "read", Arguments: jsontext.Value(`{}`)}), nil
			})
			tools := executeFunc(func(ctx context.Context, _ tool.ResolvedTool, _ jsontext.Value) (string, error) {
				<-ctx.Done()
				return "", fmt.Errorf("read: %w", ctx.Err())
			})
			result, err := service.Run(t.Context(), agent.Call{Request: req, Model: model, Tools: tools})
			if err != nil || result.WriteAttempted || result.Response.Text != "read timed out" {
				t.Fatalf("direct read-only tool timeout: result=%+v err=%v", result, err)
			}
			var entry agentmodel.Entry
			if err := handle.Read().Where("provider_call_id = ?", "slow").Take(&entry).Error; err != nil {
				t.Fatal(err)
			}
			if entry.Status != "failed" || !strings.Contains(entry.Error, errors.ErrDeadlineExceeded.Error()) {
				t.Fatalf("direct tool entry: %s, %q", entry.Status, entry.Error)
			}
		})
	})
}

type testErrorWithData struct {
	err  error
	data map[string]any
}

func (e testErrorWithData) Error() string        { return e.err.Error() }
func (e testErrorWithData) Unwrap() error        { return e.err }
func (e testErrorWithData) Data() map[string]any { return e.data }

func TestToolFailureTextIncludesStructuredDataAndActionGuidance(t *testing.T) {
	t.Parallel()
	failure := tool.RemoteReadFailure(testErrorWithData{
		err: errors.ErrPermissionDenied.New("Privileged mode is required"),
		data: map[string]any{
			"errorCode": "source.privilege_required",
			"reason":    "action_required",
			"hint":      "Restart the adapter with privileged mode enabled.",
		},
	})
	if !tool.IsCorrectable(failure) {
		t.Fatalf("remote read 403 should be correctable: %v", failure)
	}
	if tool.IsCorrectable(tool.RemoteReadFailure(errors.ErrInternal.New("db failed"))) {
		t.Fatal("internal error must remain fatal")
	}
	req := request("call tool", "")
	req.Tools = []tool.ResolvedTool{{ID: "op", ReadOnly: true, TimeoutSeconds: 1, InputSchema: jsontext.Value(`{"type":"object"}`)}}
	var seen string
	model := generateFunc(func(_ context.Context, r llm.Request, _ func(llm.Event) error) (llm.Response, error) {
		if len(r.Messages) > 1 {
			seen = r.Messages[2].Text()
			return response("explained to user"), nil
		}
		return callsResponse(llm.ToolCall{ID: "call", Name: "op", Arguments: jsontext.Value(`{}`)}), nil
	})
	tools := executeFunc(func(context.Context, tool.ResolvedTool, jsontext.Value) (string, error) { return "", failure })
	result, err := agent.New(model, tools).Run(t.Context(), req, nil)
	if err != nil || result.Response.Text != "explained to user" {
		t.Fatalf("turn failed instead of recovering: result=%+v err=%v", result, err)
	}
	for _, want := range []string{"Privileged mode is required", "source.privilege_required", "action_required", "Restart the adapter with privileged mode enabled.", "do not retry automatically"} {
		if !strings.Contains(seen, want) {
			t.Fatalf("tool failure text %q missing %q", seen, want)
		}
	}
}
