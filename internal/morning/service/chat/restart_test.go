package chat

import (
	"bytes"
	"cmp"
	"context"
	"database/sql/driver"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/agent"
	agentdb "github.com/vibeidle/morning/internal/agent/db"
	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	"github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/plugin"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	script "github.com/vibeidle/morning/internal/script"
	scriptdb "github.com/vibeidle/morning/internal/script/db"
	scriptmodel "github.com/vibeidle/morning/internal/script/model"
	"github.com/vibeidle/morning/internal/testutil"
	workflowdb "github.com/vibeidle/morning/internal/workflow/db"
	workflowmodel "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

type restartResources struct {
	turnResources
	readErr            error
	removed            bool
	protocol, endpoint string
	contextWindow      int64
}

func (r restartResources) modelsConfig() (llm.ModelsConfig, error) {
	if r.readErr != nil {
		return llm.ModelsConfig{}, r.readErr
	}
	if r.removed {
		return llm.ModelsConfig{}, nil
	}
	protocol := cmp.Or(r.protocol, llm.ProtocolResponses)
	return llm.ModelsConfig{Default: "test-model", Providers: []llm.ProviderConfig{{ID: "fixture", Preset: "custom-" + strings.TrimPrefix(protocol, "openai-"), Protocol: protocol, BaseURL: cmp.Or(r.endpoint, "http://127.0.0.1:1/v1"), Weight: 1, Models: []llm.ModelConfig{{ID: "test-model", ContextWindow: cmp.Or(r.contextWindow, int64(16000)), ToolCalling: new(true)}}}}}, nil
}

func (r restartResources) ResolveModel(_ context.Context, opts model.ModelSelectOptions) (llm.ResolvedModel, error) {
	cfg, err := r.modelsConfig()
	if err != nil {
		return llm.ResolvedModel{}, err
	}
	candidates, err := cfg.Candidates(opts.Ref, opts.Needs)
	if err != nil {
		return llm.ResolvedModel{}, err
	}
	return llm.ApplyExecutionPreferences(candidates[0], opts.Preferences), nil
}

func (r restartResources) ValidateModelRef(_ context.Context, ref, reasoning string, needs llm.Requirements) error {
	if !llm.ValidReasoning(reasoning) {
		return errors.ErrInvalidArgument.New("Reasoning must be empty, off, minimal, low, medium, high, xhigh or max")
	}
	if ref == "" {
		return nil
	}
	cfg, err := r.modelsConfig()
	if err != nil {
		return err
	}
	_, err = cfg.Candidates(ref, needs)
	return err
}

func (r restartResources) IsResolvedAvailable(_ context.Context, frozen llm.ResolvedModel, needs llm.Requirements) (bool, error) {
	cfg, err := r.modelsConfig()
	if err != nil {
		return false, err
	}
	candidates, err := cfg.Candidates(frozen.ModelID, needs)
	if err != nil {
		return false, nil
	}
	return slices.ContainsFunc(candidates, func(candidate llm.ResolvedModel) bool {
		return candidate.ProviderID == frozen.ProviderID &&
			candidate.ForwardID == frozen.ForwardID &&
			candidate.Protocol == frozen.Protocol &&
			candidate.BaseURL == frozen.BaseURL
	}), nil
}

func rebuildChat(t *testing.T, f *turnFixture, handle *database.Handle, accounts Accounts, resources Resources, generate compactionModel) *Service {
	t.Helper()
	previous := f.service
	previous.Close()
	f.agents.Close()
	f.agents = agent.NewService(agentdb.New(handle))
	t.Cleanup(f.agents.Close)
	f.service = New(f.store, previous.settings, accounts, resources, previous.channels, generate, previous.tools, f.agents, previous.events)
	f.service.SetCatalog(previous.catalog)
	f.service.SetAgentHooks(previous.hooks)
	return f.service
}

func restartBlocks(t *testing.T, f *turnFixture, run model.ChatExecution) []model.Submessage {
	t.Helper()
	page, err := f.service.Submessages(t.Context(), model.SubmessageQuery{SessionID: run.SessionID, MessageID: run.MessageID, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	return page.Items
}

func TestRecoveryIsolatesChatSession(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		fixture := newTurnFixture(t, store, handle, func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error) {
			runtime.Goexit()
			return llm.Response{}, nil
		})
		fixture.service.resources = restartResources{turnResources: turnResources{fixture.service.tools}}
		broken := fixture.send(t, "broken checkpoint")
		fixture.wait(t, broken)
		checkpoint := func(text string) model.ChatExecution {
			t.Helper()
			session, err := fixture.service.CreateSession(ctx, fixture.subject, text)
			if err != nil {
				t.Fatal(err)
			}
			fixture.ref.SessionID = session.ID
			turn := fixture.send(t, text)
			fixture.wait(t, turn)
			return turn
		}
		mixed := checkpoint("source checkpoint")
		healthy := checkpoint("healthy checkpoint")
		row, receipt, err := fixture.agents.Execution(ctx, agent.Handle{SessionID: mixed.AgentSessionID, InputEntryID: mixed.InputEntryID})
		if err != nil {
			t.Fatal(err)
		}
		var host map[string]any
		if err := json.Unmarshal(receipt.Checkpoint.Host, &host); err != nil {
			t.Fatal(err)
		}
		config, ok := host["config"].(map[string]any)
		if !ok || config["subject"] != fixture.subject {
			t.Fatalf("missing administrator in saved checkpoint: %v", config)
		}
		config["subject"] = ""
		receipt.Checkpoint.Host, err = json.Marshal(host)
		if err != nil {
			t.Fatal(err)
		}
		row.Execution, err = sqltype.EncodeJSON(receipt)
		if err != nil {
			t.Fatal(err)
		}
		if err := fixture.agents.Store().SaveCheckpoint(ctx, row); err != nil {
			t.Fatal(err)
		}
		if err := handle.Write().Model(&agentmodel.Entry{}).Where("id = ?", broken.InputEntryID).UpdateColumn("execution", `{"status":42}`).Error; err != nil {
			t.Fatal(err)
		}
		rebuilt := rebuildChat(t, fixture, handle, fixture.service.accounts, fixture.service.resources, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			for _, message := range req.Messages {
				if message.Text() == "source checkpoint" {
					t.Error("submitted a source checkpoint to the model")
				}
			}
			return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "recovered")}, nil
		})
		var logs bytes.Buffer
		logger := zerolog.New(&logs)
		if err := rebuilt.RecoverTurns(logger.WithContext(ctx)); err != nil {
			t.Fatal(err)
		}
		fixture.wait(t, healthy)
		if !strings.Contains(logs.String(), `"sessionID":"`+string(broken.AgentSessionID)+`"`) {
			t.Fatalf("missing failed session identity in %s", &logs)
		}
		refused, err := store.ChatMessage(ctx, mixed.SessionID, mixed.MessageID)
		if err != nil || refused.Status != model.MessageStatusInterrupted || !strings.Contains(turnOf(t, refused).Turn.Error, "administrator access") {
			t.Fatalf("saved source principal was not refused: %+v, %v", refused, err)
		}
		answer, err := store.ChatMessage(ctx, healthy.SessionID, healthy.MessageID)
		if err != nil || answer.Status != model.MessageStatusSucceeded || answer.Content != "recovered" {
			t.Fatal(answer, err)
		}
	})
}

func TestRecoveryLookupFailure(t *testing.T) {
	t.Parallel()
	for _, boundary := range []string{"enumeration", "chat_session", "binding", "models", "session_error"} {
		t.Run(boundary, func(t *testing.T) {
			dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
				ctx := t.Context()
				fixture := newTurnFixture(t, store, handle, func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error) {
					runtime.Goexit()
					return llm.Response{}, nil
				})
				resources := restartResources{registry: fixture.service.tools}
				fixture.service.resources = resources
				turn := fixture.send(t, "ordinary user request")
				fixture.wait(t, turn)
				generate := compactionModel(func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error) {
					return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "recovered")}, nil
				})
				fault := driver.ErrBadConn
				table := (model.ChatSession{}).TableName()
				switch boundary {
				case "enumeration":
					table = (agentmodel.Entry{}).TableName()
				case "binding":
					table = (agentmodel.Session{}).TableName()
				case "models":
					resources.readErr = fault
				case "session_error":
					fault = errors.ErrInvalidArgument.New("cannot decode this session's stored permissions")
				}
				rebuilt := rebuildChat(t, fixture, handle, fixture.service.accounts, resources, generate)
				queries := handle.Read().Callback().Query()
				if boundary != "models" {
					var hit atomic.Bool
					if err := queries.Before("gorm:query").Register("test:recovery_lookup", func(tx *gorm.DB) {
						if tx.Statement.Table == table && hit.CompareAndSwap(false, true) {
							tx.AddError(fault)
						}
					}); err != nil {
						t.Fatal(err)
					}
				}
				var logs bytes.Buffer
				logger := zerolog.New(&logs)
				err := rebuilt.RecoverTurns(logger.WithContext(ctx))
				if boundary != "models" {
					if err := queries.Remove("test:recovery_lookup"); err != nil {
						t.Fatal(err)
					}
				}
				if boundary == "session_error" {
					if err != nil || !strings.Contains(logs.String(), string(turn.AgentSessionID)) {
						t.Errorf("want isolated session failure, got %v, log %s", err, &logs)
					}
				} else if !errors.Is(err, fault) {
					t.Errorf("startup error = %v, want %v", err, fault)
				}
				answer, err := store.ChatMessage(ctx, turn.SessionID, turn.MessageID)
				if err != nil || answer.Status != model.MessageStatusRunning {
					t.Fatalf("answer after lookup failure = %s, want running: %v", answer.Status, err)
				}
				resources.readErr = nil
				rebuilt = rebuildChat(t, fixture, handle, fixture.service.accounts, resources, generate)
				if err := rebuilt.RecoverTurns(ctx); err != nil {
					t.Fatal(err)
				}
				fixture.wait(t, turn)
				answer, err = store.ChatMessage(ctx, turn.SessionID, turn.MessageID)
				if err != nil || answer.Status != model.MessageStatusSucceeded || answer.Content != "recovered" {
					t.Fatalf("answer after next start = %s %q: %v", answer.Status, answer.Content, err)
				}
			})
		})
	}
}

func TestRestartChatToolBatch(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"before_second_tool", "after_second_write", "before_first_cursor_commit"} {
		t.Run(fault, func(t *testing.T) {
			dbtest.RunEmpty(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
				modelCalls, firstCalls, secondCalls := 0, 0, 0
				var toolResults []llm.Message
				generate := compactionModel(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
					modelCalls++
					if modelCalls == 1 {
						return toolCallsResponse(catalogCall("first", "fixture_a", jsontext.Value(`{}`)), catalogCall("second", "fixture_b", jsontext.Value(`{}`))), nil
					}
					for _, message := range req.Messages {
						if message.Role == llm.RoleTool {
							toolResults = append(toolResults, message)
						}
					}
					return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "finished")}, nil
				})
				f := newTurnFixture(t, store, handle, generate)
				resources := restartResources{turnResources: turnResources{f.service.tools}}
				f.service.resources = resources
				f.service.settings = turnSettings{`{"permissionMode":"full_access","maxSteps":2,"timeoutSeconds":40}`}
				first := hookTestTool("fixture_a", func(context.Context, tool.ResolvedTool, jsontext.Value) (string, error) {
					firstCalls++
					return "first completed", nil
				})
				second := hookTestTool("fixture_b", func(context.Context, tool.ResolvedTool, jsontext.Value) (string, error) {
					secondCalls++
					if fault == "after_second_write" && secondCalls == 1 {
						runtime.Goexit()
					}
					return "second completed", nil
				})
				second.Definition.ReadOnly = false
				if err := f.service.tools.Register(first, second); err != nil {
					t.Fatal(err)
				}
				fired := false
				if err := handle.Write().Callback().Create().Before("gorm:create").Register("test:second_intent", func(tx *gorm.DB) {
					if row, ok := tx.Statement.Dest.(*agentmodel.Entry); ok && row.ProviderCallID == "second" && fault == "before_second_tool" && !fired {
						fired = true
						runtime.Goexit()
					}
				}); err != nil {
					t.Fatal(err)
				}
				if err := handle.Write().Callback().Update().Before("gorm:update").Register("test:before_first_cursor", func(tx *gorm.DB) {
					if fault == "before_first_cursor_commit" && firstCalls == 1 && !fired && tx.Statement.Table == "agent_session_entries" {
						if fields, ok := tx.Statement.Dest.(map[string]any); ok && fields["status"] == "succeeded" {
							return
						}
						if fields, ok := tx.Statement.Dest.(map[string]any); ok && fields["execution"] != nil && len(fields) == 1 {
							fired = true
							runtime.Goexit()
						}
					}
				}); err != nil {
					t.Fatal(err)
				}
				run := f.send(t, "run both tools")
				f.wait(t, run)
				if firstCalls != 1 || modelCalls != 1 || fault != "after_second_write" && (!fired || secondCalls != 0) {
					t.Fatalf("fault not reached: first=%d second=%d model=%d fired=%v", firstCalls, secondCalls, modelCalls, fired)
				}
				restarted := rebuildChat(t, f, handle, f.service.accounts, resources, generate)
				if err := restarted.RecoverTurns(t.Context()); err != nil {
					t.Fatal(err)
				}
				f.wait(t, run)
				if firstCalls != 1 || secondCalls != 1 || modelCalls != 2 {
					t.Fatalf("work was lost or repeated: first=%d second=%d model=%d", firstCalls, secondCalls, modelCalls)
				}
				if len(toolResults) != 2 || toolResults[0].ToolCallID != "first" || toolResults[1].ToolCallID != "second" {
					t.Fatalf("want exactly one ordered result per tool, first then second; got %+v", toolResults)
				}
				for index, id := range []string{"first", "second"} {
					result := toolResults[index]
					unknown := index == 0 && fault == "before_first_cursor_commit" || index == 1 && fault == "after_second_write"
					if unknown {
						if !result.IsError || !strings.Contains(result.Text(), "no completed execution record; do not assume success") {
							t.Errorf("%s: want unknown result, got %+v", id, result)
						}
					} else if result.IsError || result.Text() != id+" completed" {
						t.Errorf("%s: want successful result, got %+v", id, result)
					}
				}
				rows := restartBlocks(t, f, run)
				notice := slices.IndexFunc(rows, func(row model.Submessage) bool {
					return row.Type == model.SubmessageTypeNotice && row.Content == "Resumed after restart"
				})
				if notice < 1 || notice >= len(rows)-1 || rows[len(rows)-1].Content != "finished" {
					t.Fatalf("resumption is not shown in the same ordered turn: %+v", rows)
				}
				if turn, err := restarted.Message(t.Context(), run.SessionID, run.MessageID); err != nil || turn.Status != model.MessageStatusSucceeded || turn.Content != "finished" {
					t.Fatalf("restored turn = %+v: %v", turn, err)
				}
			})
		})
	}
}

func TestRestartChatModelRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ protocol, formatKey, toolReply, finalReply string }{
		{llm.ProtocolResponses, "text", `{"status":"completed","output":[{"type":"function_call","id":"item-1","call_id":"call-1","name":"call","arguments":"{\"name\":\"fixture_lookup\",\"args\":{}}"}]}`, `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"finished"}]}]}`},
		{llm.ProtocolCompletions, "response_format", `{"choices":[{"finish_reason":"tool_calls","message":{"tool_calls":[{"id":"call-1","type":"function","function":{"name":"call","arguments":"{\"name\":\"fixture_lookup\",\"args\":{}}"}}]}}]}`, `{"choices":[{"finish_reason":"stop","message":{"content":"finished"}}]}`},
	} {
		t.Run(tc.protocol, func(t *testing.T) {
			dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
				entered := make(chan struct{})
				var original map[string]any
				var requests, lookups atomic.Int32
				provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var body map[string]any
					if err := json.UnmarshalRead(r.Body, &body); err != nil {
						t.Error(err)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					if format, ok := body[tc.formatKey]; ok {
						t.Errorf("plain text step sent %s=%v", tc.formatKey, format)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					switch requests.Add(1) {
					case 1:
						fmt.Fprint(w, tc.toolReply)
					case 2:
						original = body
						close(entered)
						<-r.Context().Done()
					case 3:
						if !reflect.DeepEqual(body, original) {
							t.Errorf("resumed request = %v, in-flight request = %v", body, original)
						}
						fmt.Fprint(w, tc.finalReply)
					default:
						t.Error("unexpected extra request")
						w.WriteHeader(http.StatusBadRequest)
					}
				}))
				defer provider.Close()
				generate := llm.New(provider.Client(), nil).Generate
				f := newTurnFixture(t, store, handle, generate)
				resources := restartResources{turnResources: turnResources{f.service.tools}, protocol: tc.protocol, endpoint: provider.URL}
				f.service.resources = resources
				f.service.settings = turnSettings{`{"maxSteps":3,"timeoutSeconds":40}`}
				if err := f.service.tools.Register(hookTestTool("fixture_lookup", func(context.Context, tool.ResolvedTool, jsontext.Value) (string, error) {
					lookups.Add(1)
					return "lookup result", nil
				})); err != nil {
					t.Fatal(err)
				}
				run := f.send(t, "look up a value")
				select {
				case <-entered:
				case <-testutil.Context(t).Done():
					t.Fatal("provider did not receive the request after lookup")
				}
				f.agents.SuspendChat()
				f.wait(t, run)
				restarted := rebuildChat(t, f, handle, f.service.accounts, resources, generate)
				if err := restarted.RecoverTurns(t.Context()); err != nil {
					t.Fatal(err)
				}
				f.wait(t, run)
				turn, err := restarted.Message(t.Context(), run.SessionID, run.MessageID)
				if err != nil || turn.Status != model.MessageStatusSucceeded || turn.Content != "finished" || lookups.Load() != 1 {
					t.Fatalf("resumed turn status=%s text=%q lookups=%d err=%v", turn.Status, turn.Content, lookups.Load(), err)
				}
				blocks := restartBlocks(t, f, run)
				if !slices.ContainsFunc(blocks, func(block model.Submessage) bool {
					return block.Type == model.SubmessageTypeNotice && block.Content == "Resumed after restart"
				}) {
					t.Fatalf("turn lacks restart notice: %+v", blocks)
				}
			})
		})
	}
}

func TestRestartChatModelInterruption(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"retry", "step_limit", "twice", "deadline", "revoked", "deleted", "model_removed", "canceled", "orderly_restart"} {
		t.Run(fault, func(t *testing.T) {
			dbtest.RunEmpty(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
				calls := 0
				entered := make(chan struct{})
				streaming, finishStream := make(chan struct{}), make(chan struct{})
				defer closeIfOpen(finishStream)
				var seenEntry base.AgentEntryID
				var deadline time.Time
				var repeated bool
				generate := compactionModel(func(ctx context.Context, req llm.Request, emit func(llm.Event) error) (llm.Response, error) {
					calls++
					switch calls {
					case 1:
						return llm.Response{Status: "completed", HostFeedback: "continue"}, nil
					case 2:
						seenEntry = agent.EntryIDFrom(ctx)
						deadline, _ = ctx.Deadline()
						close(entered)
						if fault == "orderly_restart" {
							<-ctx.Done()
							return llm.Response{}, ctx.Err()
						}
						if fault == "canceled" {
							<-ctx.Done()
						}
						runtime.Goexit()
					case 3:
						retryDeadline, _ := ctx.Deadline()
						repeated = agent.EntryIDFrom(ctx) == seenEntry && req.DisableTools && strings.Contains(req.Instructions, agent.FinalInstructions) && deadline.Equal(retryDeadline)
						if fault == "twice" {
							runtime.Goexit()
						}
						if fault == "step_limit" {
							return llm.Response{Status: "completed", HostFeedback: "continue"}, nil
						}
						if fault == "retry" {
							if err := emit(llm.Event{Type: llm.EventTextDelta, Kind: llm.PartText, Delta: "progress after restart"}); err != nil {
								return llm.Response{}, err
							}
							close(streaming)
							select {
							case <-finishStream:
							case <-ctx.Done():
								return llm.Response{}, ctx.Err()
							}
						}
					}
					return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "finished")}, nil
				})
				f := newTurnFixture(t, store, handle, generate)
				resources := restartResources{turnResources: turnResources{f.service.tools}}
				accounts := &compactionAccounts{active: true}
				f.service.resources, f.service.accounts = resources, accounts
				f.service.settings = turnSettings{`{"maxSteps":2,"timeoutSeconds":40}`}
				run := f.send(t, "use the original model")
				select {
				case <-entered:
				case <-testutil.Context(t).Done():
					t.Fatal("second model step did not start")
				}
				if fault == "canceled" {
					if canceled, err := f.service.CancelSession(t.Context(), f.subject, f.ref); err != nil || !canceled {
						t.Fatalf("cancel=%v, err=%v", canceled, err)
					}
				}
				if fault == "orderly_restart" {
					f.agents.SuspendChat()
				}
				f.wait(t, run)
				if fault == "deadline" {
					row, receipt, err := f.agents.Execution(t.Context(), agent.Handle{SessionID: run.AgentSessionID, InputEntryID: run.InputEntryID})
					if err != nil {
						t.Fatal(err)
					}
					receipt.Checkpoint.Deadline = time.Now().Add(-time.Minute)
					row.Execution, err = sqltype.EncodeJSON(receipt)
					if err != nil {
						t.Fatal(err)
					}
					if err := f.agents.Store().SaveCheckpoint(t.Context(), row); err != nil {
						t.Fatal(err)
					}
				}
				resources.removed = fault == "model_removed"
				if fault == "deleted" {
					if err := handle.Write().Where("id = ?", run.SessionID).Delete(&model.ChatSession{}).Error; err != nil {
						t.Fatal(err)
					}
				}
				accounts = &compactionAccounts{active: fault != "revoked"}
				for attempt := range 2 {
					restarted := rebuildChat(t, f, handle, accounts, resources, generate)
					if err := restarted.RecoverTurns(t.Context()); err != nil {
						t.Fatal(err)
					}
					if attempt == 0 && fault == "retry" {
						select {
						case <-streaming:
						case <-testutil.Context(t).Done():
							t.Fatal("resumed model did not emit progress")
						}
						blocks := restartBlocks(t, f, run)
						index := slices.IndexFunc(blocks, func(row model.Submessage) bool {
							return row.Status == model.MessageStatusRunning && row.Content == "progress after restart"
						})
						if index == -1 {
							t.Fatalf("in-flight retry output is not visible: %+v", blocks)
						}
						stored, err := store.Submessage(t.Context(), run.SessionID, run.MessageID, blocks[index].ID)
						if err != nil || stored.Content != "" {
							t.Fatalf("partial retry text was persisted: %+v, %v", stored, err)
						}
						close(finishStream)
					}
					f.wait(t, run)
				}
				turn, err := f.service.Message(t.Context(), run.SessionID, run.MessageID)
				if err != nil {
					t.Fatal(err)
				}
				wantStatus, wantCalls := model.MessageStatusInterrupted, 2
				if fault == "retry" || fault == "orderly_restart" {
					wantStatus, wantCalls = model.MessageStatusSucceeded, 3
				} else if fault == "step_limit" {
					wantStatus, wantCalls = model.MessageStatusFailed, 3
				} else if fault == "twice" {
					wantCalls = 3
				} else if fault == "canceled" {
					wantStatus = model.MessageStatusCanceled
				}
				if turn.Status != wantStatus || calls != wantCalls || wantCalls == 3 && !repeated {
					t.Fatalf("status=%s want=%s calls=%d want=%d reused final slot=%t", turn.Status, wantStatus, calls, wantCalls, repeated)
				}
				if wantStatus == model.MessageStatusInterrupted && turnOf(t, turn).Turn.Error == "" {
					t.Fatal("the interrupted turn has no visible reason")
				}
				if fault == "step_limit" {
					_, receipt, err := f.agents.Execution(t.Context(), agent.Handle{SessionID: run.AgentSessionID, InputEntryID: run.InputEntryID})
					if err != nil || !strings.Contains(receipt.Error, "reached its model step limit") {
						t.Fatalf("wrong terminal reason: %q, %v", receipt.Error, err)
					}
				}
			})
		})
	}
}

func TestRestartChatPreservesToolBudget(t *testing.T) {
	t.Parallel()
	dbtest.RunEmpty(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		calls, tools := 0, 0
		generate := compactionModel(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			calls++
			switch calls {
			case 1:
				var batch []llm.ToolCall
				for index := range agent.MaxToolCalls {
					batch = append(batch, catalogCall(fmt.Sprintf("call-%d", index), "fixture_budget", jsontext.Value(`{}`)))
				}
				return toolCallsResponse(batch...), nil
			case 2:
				if !req.DisableTools || !strings.Contains(req.Instructions, agent.FinalInstructions) {
					t.Errorf("final turn before restart missing disableTools=%v or FinalInstructions", req.DisableTools)
				}
				runtime.Goexit()
			}
			if !req.DisableTools || !strings.Contains(req.Instructions, agent.FinalInstructions) {
				t.Errorf("final turn after restart missing disableTools=%v or FinalInstructions", req.DisableTools)
			}
			return toolCallsResponse(catalogCall("overflow", "fixture_budget", jsontext.Value(`{}`))), nil
		})
		f := newTurnFixture(t, store, handle, generate)
		res := restartResources{turnResources: turnResources{f.service.tools}, contextWindow: 128000}
		f.service.resources = res
		f.service.settings = turnSettings{`{"maxSteps":4,"timeoutSeconds":40}`}
		if err := f.service.tools.Register(hookTestTool("fixture_budget", func(context.Context, tool.ResolvedTool, jsontext.Value) (string, error) {
			tools++
			return "ok", nil
		})); err != nil {
			t.Fatal(err)
		}
		run := f.send(t, "use the full tool budget")
		f.wait(t, run)
		restarted := rebuildChat(t, f, handle, f.service.accounts, res, generate)
		if err := restarted.RecoverTurns(t.Context()); err != nil {
			t.Fatal(err)
		}
		f.wait(t, run)
		turn, err := restarted.Message(t.Context(), run.SessionID, run.MessageID)
		if err != nil || calls != 3 || tools != agent.MaxToolCalls || turn.Status != model.MessageStatusFailed {
			t.Fatalf("budget reset: model=%d tools=%d turn=%+v error=%v", calls, tools, turn, err)
		}
		_, receipt, err := f.agents.Execution(t.Context(), agent.Handle{SessionID: run.AgentSessionID, InputEntryID: run.InputEntryID})
		if err != nil || !strings.Contains(receipt.Error, "tool call limit of 256") {
			t.Fatalf("wrong terminal reason: %q, %v", receipt.Error, err)
		}
	})
}

func TestRestartChatSteering(t *testing.T) {
	t.Parallel()
	for _, consumed := range []bool{false, true} {
		t.Run(fmt.Sprintf("consumed=%t", consumed), func(t *testing.T) {
			dbtest.RunEmpty(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
				entered, release := make(chan struct{}), make(chan struct{})
				defer closeIfOpen(release)
				var occurrences []int
				generate := compactionModel(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
					count := 0
					for _, message := range req.Messages {
						if message.Text() == "one steering input" {
							count++
						}
					}
					occurrences = append(occurrences, count)
					if len(occurrences) == 1 {
						close(entered)
						<-release
					}
					if len(occurrences) == 1 && !consumed || len(occurrences) == 2 && consumed {
						runtime.Goexit()
					}
					return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "reply")}, nil
				})
				f := newTurnFixture(t, store, handle, generate)
				res := restartResources{turnResources: turnResources{f.service.tools}}
				f.service.resources = res
				f.service.settings = turnSettings{`{"maxSteps":3,"timeoutSeconds":40}`}
				run := f.send(t, "initial input")
				select {
				case <-entered:
				case <-testutil.Context(t).Done():
					t.Fatal("model did not start")
				}
				steer := f.send(t, "one steering input")
				close(release)
				f.wait(t, run)
				restarted := rebuildChat(t, f, handle, f.service.accounts, res, generate)
				if err := restarted.RecoverTurns(t.Context()); err != nil {
					t.Fatal(err)
				}
				f.wait(t, run)
				want := []int{0, 0, 1}
				if consumed {
					want = []int{0, 1, 1}
				}
				if !slices.Equal(occurrences, want) {
					t.Fatalf("steer occurrences per request = %v want %v", occurrences, want)
				}
				messages := f.messages(t)
				if len(messages) != 4 || messages[3].ReplyTo != steer.InputMessageID || messages[3].Status != model.MessageStatusSucceeded || messages[2].Status != "" {
					t.Fatalf("the same steer did not produce exactly one reply segment: %+v", messages)
				}
			})
		})
	}
}

func TestRestartChatSteeringBeforeSegmentFinish(t *testing.T) {
	t.Parallel()
	dbtest.RunEmpty(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		entered, release := make(chan struct{}), make(chan struct{})
		defer closeIfOpen(release)
		modelCalls := 0
		generate := compactionModel(func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			modelCalls++
			if modelCalls == 1 {
				close(entered)
				<-release
				response := toolCallsResponse(catalogCall("completed-call", "fixture_before_steer", jsontext.Value(`{}`)))
				response.Message.Parts = append([]llm.Part{{Type: llm.PartText, Text: "before steer"}}, response.Message.Parts...)
				return response, nil
			}
			return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "after steer")}, nil
		})
		f := newTurnFixture(t, store, handle, generate)
		resources := restartResources{turnResources: turnResources{f.service.tools}}
		f.service.resources = resources
		f.service.settings = turnSettings{`{"maxSteps":3,"timeoutSeconds":40}`}
		if err := f.service.tools.Register(hookTestTool("fixture_before_steer", func(context.Context, tool.ResolvedTool, jsontext.Value) (string, error) {
			return "completed before steer", nil
		})); err != nil {
			t.Fatal(err)
		}
		fired := false
		if err := handle.Write().Callback().Update().Before("gorm:update").Register("test:before_segment_finish", func(tx *gorm.DB) {
			if row, ok := tx.Statement.Dest.(*model.ChatMessage); ok && row.Status == model.MessageStatusSucceeded && row.Content == "before steer" && !fired {
				fired = true
				runtime.Goexit()
			}
		}); err != nil {
			t.Fatal(err)
		}
		run := f.send(t, "initial input")
		select {
		case <-entered:
		case <-testutil.Context(t).Done():
			t.Fatal("first model step did not start")
		}
		steer := f.send(t, "steer this turn")
		close(release)
		f.wait(t, run)
		_, receipt, err := f.agents.Execution(t.Context(), agent.Handle{SessionID: run.AgentSessionID, InputEntryID: run.InputEntryID})
		if err != nil || !fired || modelCalls != 1 || receipt.Checkpoint == nil || receipt.Checkpoint.Phase != agentmodel.PhaseInFlight {
			t.Fatalf("stop did not land after model admission and before segment finish: fired=%v calls=%d receipt=%+v err=%v", fired, modelCalls, receipt, err)
		}
		restarted := rebuildChat(t, f, handle, f.service.accounts, resources, generate)
		if err := restarted.RecoverTurns(t.Context()); err != nil {
			t.Fatal(err)
		}
		f.wait(t, run)
		messages := f.messages(t)
		if len(messages) != 4 || messages[1].ID != run.MessageID || messages[3].ReplyTo != steer.InputMessageID || messages[3].Status != model.MessageStatusSucceeded || messages[3].Content != "after steer" {
			t.Fatalf("want original reply and exactly one successful reply to steer: %+v", messages)
		}
		oldBlocks := restartBlocks(t, f, run)
		if messages[1].Status != model.MessageStatusSucceeded || messages[1].Content != "before steer" || len(oldBlocks) != 2 || oldBlocks[0].Type != model.SubmessageTypeText || oldBlocks[0].Content != "before steer" || oldBlocks[1].Type != model.SubmessageTypeTool || oldBlocks[1].Status != model.MessageStatusSucceeded {
			t.Fatalf("original segment lost its successful text or tool: status=%s text=%q blocks=%+v", messages[1].Status, messages[1].Content, oldBlocks)
		}
		data, err := oldBlocks[1].DecodeSubmessageData()
		if err != nil || data.CallID != "completed-call" || data.Output != "completed before steer" {
			t.Fatalf("original tool result = %+v, err=%v", data, err)
		}
		run.MessageID = messages[3].ID
		newBlocks := restartBlocks(t, f, run)
		if len(newBlocks) != 2 || newBlocks[0].Type != model.SubmessageTypeNotice || newBlocks[0].Content != "Resumed after restart" || newBlocks[1].Type != model.SubmessageTypeText || newBlocks[1].Content != "after steer" {
			t.Fatalf("want the restart notice only on the new segment before its text, got %+v", newBlocks)
		}
	})
}

func closeIfOpen(channel chan struct{}) {
	select {
	case <-channel:
	default:
		close(channel)
	}
}

func TestRestartChatDoesNotAdoptInstalledFunctionWork(t *testing.T) {
	t.Parallel()
	dbtest.RunEmpty(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		workflows, scripts := workflowdb.New(handle), scriptdb.New(handle)
		if err := workflows.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		config, err := sqltype.EncodeJSON(model.RunConfig{Plugin: &model.PluginSnapshot{Package: "local-fixture", Name: "run"}})
		if err != nil {
			t.Fatal(err)
		}
		runID := base.NewRunID()
		if err := workflows.CreateRun(ctx, workflowmodel.Run{ID: runID, OriginKind: "api", Status: "running", Config: config, StartedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		scriptID := string(base.NewToolCallID())
		if err := scripts.Save(ctx, scriptmodel.Record{ID: scriptID, RootID: scriptID, Owner: "local", Name: "installed_function", Status: "running", WriteAttempted: true, StartedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		var requests atomic.Int32
		generate := compactionModel(func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error) {
			if requests.Add(1) == 1 {
				runtime.Goexit()
			}
			return llm.Response{}, nil
		})
		f := newTurnFixture(t, store, handle, generate)
		res := restartResources{turnResources: turnResources{f.service.tools}}
		modelSpec, err := res.ResolveModel(ctx, model.ModelSelectOptions{})
		if err != nil {
			t.Fatal(err)
		}
		inner, err := f.agents.Start(ctx, agent.Call{Scope: "script", Key: scriptID, Model: generate, RunID: runID, Request: agent.Request{MaxSteps: 2, Model: llm.Request{Model: modelSpec, Messages: []llm.Message{llm.TextMessage(llm.RoleUser, "nested script agent")}}}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.agents.Wait(testutil.Context(t), inner); err != nil {
			t.Fatal(err)
		}
		restarted := rebuildChat(t, f, handle, f.service.accounts, res, generate)
		if err := workflowdb.New(handle).InterruptRunning(ctx); err != nil {
			t.Fatal(err)
		}
		if err := scriptdb.New(handle).InterruptRunning(ctx); err != nil {
			t.Fatal(err)
		}
		if err := restarted.RecoverTurns(ctx); err != nil {
			t.Fatal(err)
		}
		if _, receipt, err := f.agents.Execution(ctx, inner); err != nil || receipt.Status != "interrupted" || requests.Load() != 1 {
			t.Fatalf("script Agent was adopted: receipt=%+v error=%v requests=%d", receipt, err, requests.Load())
		}
		if stored, err := workflows.Run(ctx, runID); err != nil || stored.Status != "failed" || !strings.Contains(stored.Error, "interrupted") {
			t.Fatalf("installed function Run was adopted: receipt=%+v error=%v", stored, err)
		}
		var record scriptmodel.Record
		if err := handle.Read().WithContext(ctx).First(&record, "id = ?", scriptID).Error; err != nil || record.Status != "interrupted" || !record.WriteAttempted {
			t.Fatalf("installed function receipt=%+v error=%v", record, err)
		}
	})
}

type crashHookRuntime struct {
	run func(context.Context, script.Records) (script.Result, error)
}

func (f crashHookRuntime) Run(context.Context, script.Request) (script.Result, error) {
	panic("unexpected installed function call")
}

func (f crashHookRuntime) RunHook(ctx context.Context, _ script.Request, records script.Records) (script.Result, error) {
	return f.run(ctx, records)
}

func TestRestartChatGuard(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"unrecorded_end", "old_epoch", "update_canceled"} {
		t.Run(fault, func(t *testing.T) {
			dbtest.RunEmpty(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
				var modelCalls, hookCalls, targetCalls, writes atomic.Int32
				entered := make(chan struct{})
				var toolResult llm.Message
				generate := compactionModel(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
					if modelCalls.Add(1) == 1 {
						return toolCallsResponse(catalogCall("target", "fixture_target", jsontext.Value(`{}`))), nil
					}
					for _, message := range req.Messages {
						if message.ToolCallID == "target" {
							toolResult = message
						}
					}
					return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "done")}, nil
				})
				f := newTurnFixture(t, store, handle, generate)
				res := restartResources{turnResources: turnResources{f.service.tools}}
				f.service.resources = res
				f.service.settings = turnSettings{`{"maxSteps":2,"timeoutSeconds":40}`}
				if err := f.service.tools.Register(hookTestTool("fixture_target", func(context.Context, tool.ResolvedTool, jsontext.Value) (string, error) {
					targetCalls.Add(1)
					return "target completed", nil
				})); err != nil {
					t.Fatal(err)
				}
				w, catalog := f.library, f.catalog
				fake := crashHookRuntime{run: func(ctx context.Context, record script.Records) (script.Result, error) {
					if hookCalls.Add(1) > 1 {
						return script.Result{Output: jsontext.Value(`{"deny":"new guard blocks target"}`)}, nil
					}
					if fault != "old_epoch" {
						if err := record.Save(ctx, scriptmodel.Record{ID: string(base.NewToolCallID()), Name: "fake_write", Input: "{}", Status: "running", WriteAttempted: true}); err != nil {
							return script.Result{}, err
						}
						writes.Add(1)
						close(entered)
						if fault == "update_canceled" {
							<-ctx.Done()
						}
						runtime.Goexit()
					}
					return script.Result{Output: jsontext.Value(`null`)}, nil
				}}
				directory := t.TempDir()
				packages := plugin.New(store, catalog, fake, w, directory)
				packages.SetAutoApprove(true)
				f.service.SetCatalog(catalog)
				f.service.SetAgentHooks(packages.AgentHooks)
				ctx := morningtool.WithAccess(t.Context(), morningtool.Access{Subject: f.subject, Management: true})
				hook := model.PluginHook{Script: "guard.js", Tools: []string{"fixture_target"}, TimeoutMs: new(10000), OnError: "deny"}
				if fault == "update_canceled" {
					hook.OnError = "allow"
				}
				bundle := hookBundle("local-restart", map[string]model.PluginHook{model.HookBefore: hook}, map[string][]byte{"guard.js": []byte("export default () => null")})
				putHookBundle(t, ctx, packages, bundle)
				fired := false
				if fault == "old_epoch" {
					if err := handle.Write().Callback().Update().Before("gorm:update").Register("test:before_tool_start", func(tx *gorm.DB) {
						if fields, ok := tx.Statement.Dest.(map[string]any); ok && tx.Statement.Table == "agent_session_entries" && fields["status"] == "running" && fields["started_at"] != nil && !fired {
							fired = true
							runtime.Goexit()
						}
					}); err != nil {
						t.Fatal(err)
					}
				}
				run := f.send(t, "run the guarded target")
				if fault == "update_canceled" {
					select {
					case <-entered:
					case <-testutil.Context(t).Done():
						t.Fatal("guard did not enter")
					}
					bundle.Files["guard.js"] = []byte(`export default () => ({deny:"changed"})`)
					putHookBundle(t, ctx, packages, bundle)
				}
				f.wait(t, run)
				if modelCalls.Load() != 1 || hookCalls.Load() != 1 || targetCalls.Load() != 0 || fault == "old_epoch" && !fired {
					t.Fatalf("initial crash missed: model=%d hook=%d target=%d fired=%t", modelCalls.Load(), hookCalls.Load(), targetCalls.Load(), fired)
				}
				if fault == "old_epoch" {
					if err := packages.SetEnabled(ctx, bundle.Manifest.Name, false); err != nil {
						t.Fatal(err)
					}
					if err := packages.SetEnabled(ctx, bundle.Manifest.Name, true); err != nil {
						t.Fatal(err)
					}
				}
				restarted := rebuildChat(t, f, handle, f.service.accounts, res, generate)
				current := plugin.New(store, catalog, fake, w, directory)
				current.SetAutoApprove(true)
				restarted.SetAgentHooks(current.AgentHooks)
				if err := restarted.RecoverTurns(t.Context()); err != nil {
					t.Fatal(err)
				}
				f.wait(t, run)
				wantHooks, wantTools, wantWrites := int32(1), int32(0), int32(1)
				wantText := "previous guard invocation has no completion record"
				if fault == "old_epoch" {
					wantHooks, wantWrites, wantText = 2, 0, "new guard blocks target"
				} else if fault == "update_canceled" {
					wantTools, wantText = 1, "target completed"
				}
				if modelCalls.Load() != 2 || hookCalls.Load() != wantHooks || targetCalls.Load() != wantTools || writes.Load() != wantWrites || toolResult.IsError != (wantTools == 0) || !strings.Contains(toolResult.Text(), wantText) {
					t.Fatalf("restored guard outcome: model=%d hook=%d tool=%d writes=%d result=%+v", modelCalls.Load(), hookCalls.Load(), targetCalls.Load(), writes.Load(), toolResult)
				}
				entries, err := restarted.runEntries(t.Context(), run.AgentSessionID, run.InputEntryID, 0)
				if err != nil {
					t.Fatal(err)
				}
				index := slices.IndexFunc(entries, func(row agentmodel.Entry) bool { return row.ProviderCallID == "target" })
				if index == -1 {
					t.Fatal("missing tool receipt")
				}
				records := hookRecords(t, entries[index])
				if fault != "old_epoch" && (len(records) != 1 || records[0].WriteStatus != "unknown" || records[0].Canceled != (fault == "update_canceled")) {
					t.Fatalf("uncertain hook write receipt = %+v", records)
				}
			})
		})
	}
}
