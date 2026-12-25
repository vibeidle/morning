package chat

import (
	"context"
	"encoding/json/jsontext"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/agent"
	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestRejectedSteerPreservesCleanupError(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"healthy_cleanup", "failed_cleanup"} {
		t.Run(fault, func(t *testing.T) {
			dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
				f := newTurnFixture(t, store, h, nil)
				t.Cleanup(f.stopSubs)
				var injected error
				if fault == "failed_cleanup" {
					injected = errors.ErrUnavailable.New("injected wake cleanup failure")
				}
				if injected != nil {
					if err := h.Write().Callback().Delete().Before("gorm:delete").Register("test:cleanup", func(tx *gorm.DB) {
						if tx.Statement.Table == "chat_messages" {
							tx.AddError(injected)
						}
					}); err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { _ = h.Write().Callback().Delete().Remove("test:cleanup") })
				}
				a := &access{handle: agent.Handle{SessionID: base.NewAgentSessionID()}, cfg: model.RunConfig{Sessions: []model.SessionRef{f.ref}}}
				_, accepted, err := f.service.steerTurn(t.Context(), a, systemSender, model.OutboxContentItem{Type: base.MessageTypeText, Content: "Run finished"}, string(base.NewBuiltinMessageID()))
				if accepted {
					t.Fatal("idle agent was reported to have accepted a wake")
				}
				if injected != nil {
					if !errors.Is(err, injected) || !errors.Is(err, errors.ErrConflict) || len(f.messages(t)) != 1 {
						t.Fatalf("cleanup failure was mistaken for a safe handoff: %v", err)
					}
				} else if err != nil || len(f.messages(t)) != 0 {
					t.Fatalf("clean rejection left an error or orphan wake: %v", err)
				}
			})
		})
	}
}

func TestTerminalRebuildRecoversMessageCount(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"healthy", "live_projection_failure"} {
		t.Run(fault, func(t *testing.T) {
			dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
				synctest.Test(t, func(t *testing.T) {
					t.Cleanup(func() { _ = h.Close() })
					f := newTurnFixture(t, store, h, func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error) {
						return llm.Response{Status: "completed", Text: "ok", Message: llm.TextMessage(llm.RoleAssistant, "ok")}, nil
					})
					t.Cleanup(f.stopSubs)
					injected := false
					if err := h.Write().Callback().Create().Before("gorm:create").Register("test:live_projection", func(tx *gorm.DB) {
						if fault != "healthy" && !injected && tx.Statement.Table == "chat_submessages" {
							injected = true
							_ = tx.AddError(errors.ErrUnavailable.New("injected live projection failure"))
						}
					}); err != nil {
						t.Fatal(err)
					}
					run := f.send(t, "start")
					if err := f.service.Wait(t.Context(), run.AgentSessionID, run.InputEntryID); err != nil {
						t.Fatal(err)
					}
					if fault != "healthy" && !injected {
						t.Fatal("live projection fault was not injected")
					}
					rows := f.messages(t)
					if len(rows) != 2 || rows[1].Status != model.MessageStatusSucceeded || rows[1].SubmessageCount != 1 || rows[1].Content != "ok" {
						t.Fatalf("terminal projection recovery changed the answer: %+v", rows)
					}
					synctest.Wait()
					f.stopSubs()
					var latest channelclient.MessageResp
					for _, update := range f.updated {
						if update.ID == run.MessageID {
							latest = update
						}
					}
					if latest.Status != model.MessageStatusSucceeded || latest.SubmessageCount != 1 || latest.Content != "ok" || latest.SessionID != f.ref.SessionID {
						t.Fatalf("subscriber did not receive the recovered answer: %+v", latest)
					}
				})
			})
		})
	}
}

func TestTerminalRebuildClosesUnexecutedTool(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := newTurnFixture(t, store, h, func(_ context.Context, r llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			if !r.DisableTools {
				t.Fatal("terminal model request allowed further tools")
			}
			call := catalogCall("unexecuted", "chat.list", jsontext.Value(`{"kind":"config"}`))
			message := llm.TextMessage(llm.RoleAssistant, "partial")
			message.Parts = append(message.Parts, llm.Part{Type: llm.PartToolCall, ToolCall: &call})
			return llm.Response{Status: "completed", Message: message, ToolCalls: []llm.ToolCall{call}}, nil
		})
		f.service.settings = turnSettings{`{"maxSteps":1,"timeoutSeconds":10}`}
		t.Cleanup(f.stopSubs)
		run := f.send(t, "start")
		if err := f.service.Wait(t.Context(), run.AgentSessionID, run.InputEntryID); err != nil {
			t.Fatal(err)
		}
		rows := f.messages(t)
		if len(rows) != 2 || rows[1].Status != model.MessageStatusFailed || rows[1].SubmessageCount != 2 {
			t.Fatalf("terminal turn lost its blocks: %+v", rows)
		}
		blocks := turnBlocks(t, store, f.ref, rows[1].ID)
		if len(blocks.Items) != 2 || blocks.Items[0].Status != model.MessageStatusSucceeded || blocks.Items[0].Content != "partial" || blocks.Items[1].Status != model.MessageStatusFailed {
			t.Fatalf("terminal rebuild revived a tool or overwrote successful text: %+v", blocks.Items)
		}
		data, err := blocks.Items[1].DecodeSubmessageData()
		if err != nil || data.CallID != "unexecuted" || data.Name != "call" || !strings.Contains(data.Error, "not executed") || !strings.Contains(data.Error, "step limit") {
			t.Fatalf("unexecuted reason missing: %+v %v", data, err)
		}
		stats := turnOf(t, rows[1]).Turn.Stats
		if stats == nil || stats.Tools != 0 || stats.FailedTools != 0 {
			t.Fatalf("unexecuted tool counted as an execution: %+v", stats)
		}
	})
}

func TestFinishTurnPersistsDespiteProjectionFailure(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"healthy", "expired_context", "projection_cancels_context", "projection_write_failure"} {
		t.Run(fault, func(t *testing.T) {
			dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
				f := newTurnFixture(t, store, h, nil)
				t.Cleanup(f.stopSubs)
				session, err := f.agents.Store().Resolve(t.Context(), "", "", "")
				if err != nil {
					t.Fatal(err)
				}
				a := &access{s: f.service, handle: agent.Handle{SessionID: session.ID}, cfg: model.RunConfig{Sessions: []model.SessionRef{f.ref}, TriggerMessage: &model.MessageInput{ID: string(base.NewBuiltinMessageID()), SenderID: string(f.subject), Type: base.MessageTypeText, Content: "start"}}}
				if err := a.openTurn(t.Context()); err != nil {
					t.Fatal(err)
				}
				wake, err := f.service.appendMessage(t.Context(), model.ChatMessage{SessionID: f.ref.SessionID, SenderID: "system", Type: base.MessageTypeText, Content: "Run finished"})
				if err != nil {
					t.Fatal(err)
				}
				expired, stopExpired := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
				defer stopExpired()
				if err := a.onSteerConsumed(expired, []agentmodel.Entry{{HostMessageID: wake.ID}}); !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("expired cut did not stop: %v", err)
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				injected := false
				if fault == "expired_context" {
					ctx = expired
				}
				if strings.HasPrefix(fault, "projection_") {
					if err := h.Write().Callback().Delete().Before("gorm:delete").Register("test:projection_failure", func(tx *gorm.DB) {
						if tx.Statement.Table != "chat_submessages" {
							return
						}
						injected = true
						if fault == "projection_cancels_context" {
							cancel()
						}
						_ = tx.AddError(errors.ErrUnavailable.New("injected projection failure"))
					}); err != nil {
						t.Fatal(err)
					}
				}
				finishErr := a.finishTurn(ctx, context.DeadlineExceeded)
				rows := f.messages(t)
				if len(rows) != 3 {
					t.Fatalf("finish lost saved input: got %d messages", len(rows))
				}
				if rows[1].Status != model.MessageStatusFailed || rows[1].ReplyTo != rows[0].ID || rows[2].ID != wake.ID {
					t.Fatalf("finish left an unclosed segment: messages=%d status=%s finishErr=%v injected=%v", len(rows), rows[1].Status, finishErr, injected)
				}
				if finishErr != nil {
					t.Fatalf("terminal persistence inherited disposable context: %v", finishErr)
				}
				if strings.HasPrefix(fault, "projection_") && !injected {
					t.Fatal("projection failure injection did not execute")
				}
			})
		})
	}
}

func TestRunFinishedSteerCloseWriteFailure(t *testing.T) {
	t.Parallel()
	for _, failures := range []int{0, 1, 2} {
		name := []string{"healthy", "cut_failure", "cut_and_finish_failure"}[failures]
		t.Run(name, func(t *testing.T) {
			dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
				entered, release := make(chan struct{}), make(chan struct{})
				unblock := sync.OnceFunc(func() { close(release) })
				calls := 0
				f := newTurnFixture(t, store, h, func(ctx context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
					calls++
					if calls == 1 {
						close(entered)
						select {
						case <-release:
						case <-ctx.Done():
							return llm.Response{}, ctx.Err()
						}
					}
					return llm.Response{Status: "completed", Text: "ok", Message: llm.TextMessage(llm.RoleAssistant, "ok")}, nil
				})
				t.Cleanup(f.stopSubs)
				t.Cleanup(unblock)
				injected := 0
				if err := h.Write().Callback().Update().Before("gorm:update").Register("test:segment_close", func(tx *gorm.DB) {
					row, ok := tx.Statement.Dest.(*model.ChatMessage)
					if ok && row.SenderID == "assistant" && row.Status != model.MessageStatusRunning && injected < failures {
						injected++
						_ = tx.AddError(errors.ErrUnavailable.New("injected segment close write failure"))
					}
				}); err != nil {
					t.Fatal(err)
				}
				run := f.send(t, "start")
				<-entered
				origin := model.RunOrigin{Kind: model.RunOriginChat, Subject: f.subject, SessionID: f.ref.SessionID}
				background := finishedRun(t, base.NewRunID(), "succeeded", origin)
				f.service.runs = admittedRuns(t, store, background)
				if err := f.service.receiveRunFinished(t.Context(), runFinished(t, background.ID, "succeeded", origin)); err != nil {
					t.Fatal(err)
				}
				unblock()
				handle := agent.Handle{SessionID: run.AgentSessionID, InputEntryID: run.InputEntryID}
				if err := f.agents.Wait(t.Context(), handle); err != nil {
					t.Fatal(err)
				}
				_, receipt, err := f.agents.Execution(t.Context(), handle)
				if err != nil {
					t.Fatal(err)
				}
				rows := f.messages(t)
				t.Logf("injected=%d calls=%d receipt=%s error=%q messages=%d", injected, calls, receipt.Status, receipt.Error, len(rows))
				if injected != failures {
					t.Fatalf("write injection missed: got %d want %d", injected, failures)
				}
				for _, row := range rows {
					if row.Status == model.MessageStatusRunning && failures != 2 {
						t.Errorf("finished agent left a running segment: id=%s receipt=%s error=%q", row.ID, receipt.Status, receipt.Error)
					}
				}
				if failures == 0 {
					if receipt.Status != "succeeded" || len(rows) != 4 || rows[1].Status != model.MessageStatusSucceeded || rows[3].Status != model.MessageStatusSucceeded {
						t.Fatalf("healthy control did not close both segments: receipt=%+v messages=%+v", receipt, rows)
					}
				} else {
					wantError := "injected segment close write failure"
					if failures == 2 {
						wantError = "Internal error prevented completion"
					}
					if receipt.Status != "failed" || receipt.Error != wantError || len(rows) != 3 || rows[2].SenderID != "system" {
						t.Fatalf("write failure lost its receipt or saved wake: status=%s error=%q messages=%d", receipt.Status, receipt.Error, len(rows))
					}
				}
				if failures == 2 {
					if rows[1].Status != model.MessageStatusRunning {
						t.Fatal("hard write failure unexpectedly performed a compensating write")
					}
					if err := f.service.InterruptTurns(t.Context()); err != nil {
						t.Fatal(err)
					}
					if rows := f.messages(t); len(rows) != 3 || rows[1].Status != model.MessageStatusInterrupted || rows[2].SenderID != "system" {
						t.Fatal("startup recovery did not interrupt the leftover segment and preserve its wake")
					}
				}
			})
		})
	}
}

// Pause before storage takes locks, so the active turn can finish during wake admission.
type wakeAppendGate struct {
	Channels
	entered chan struct{}
	release chan struct{}
	once    *sync.Once
}

func (c wakeAppendGate) NormalizeMessage(value *model.Message, selfID string) error {
	if value.SenderID == "system" || value.IsSelf && value.Content != "start" {
		c.once.Do(func() {
			close(c.entered)
			<-c.release
		})
	}
	return c.Channels.NormalizeMessage(value, selfID)
}

func TestRunFinishedWakeAcrossTurnFinish(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"wake", "start"} {
		t.Run(source, func(t *testing.T) {
			for _, phase := range []string{"before", "during", "after"} {
				t.Run(phase, func(t *testing.T) {
					dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
						entered, release := make(chan struct{}), make(chan struct{})
						unblock := sync.OnceFunc(func() { close(release) })
						var prompts []string
						f := newTurnFixture(t, store, h, func(ctx context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
							prompts = append(prompts, req.Messages[len(req.Messages)-1].Text())
							if len(prompts) == 1 {
								close(entered)
								select {
								case <-release:
								case <-ctx.Done():
									return llm.Response{}, ctx.Err()
								}
							}
							return llm.Response{Status: "completed", Text: "ok", Message: llm.TextMessage(llm.RoleAssistant, "ok")}, nil
						})
						t.Cleanup(f.stopSubs)
						t.Cleanup(unblock)
						gate := wakeAppendGate{Channels: f.service.channels, entered: make(chan struct{}), release: make(chan struct{}), once: new(sync.Once)}
						unblockWake := sync.OnceFunc(func() { close(gate.release) })
						t.Cleanup(unblockWake)
						if phase == "during" {
							f.service.channels = gate
						}
						run := f.send(t, "start")
						<-entered
						origin := model.RunOrigin{Kind: model.RunOriginChat, Subject: f.subject, SessionID: f.ref.SessionID}
						background := finishedRun(t, base.NewRunID(), "succeeded", origin)
						f.service.runs = admittedRuns(t, store, background)
						notice := runFinished(t, background.ID, "succeeded", origin)
						deliver := func() error {
							if source == "start" {
								_, err := f.service.Start(t.Context(), f.subject, f.ref, model.OutboxContentItem{Type: base.MessageTypeText, Content: "follow-up " + string(background.ID)}, nil)
								return err
							}
							return f.service.receiveRunFinished(t.Context(), notice)
						}
						waitFirst := func() {
							t.Helper()
							if err := f.service.Wait(t.Context(), run.AgentSessionID, run.InputEntryID); err != nil {
								t.Fatal(err)
							}
						}
						var wakeErr error
						switch phase {
						case "before":
							wakeErr = deliver()
							unblock()
						case "during":
							done := make(chan error, 1)
							go func() { done <- deliver() }()
							<-gate.entered
							unblock()
							waitFirst()
							unblockWake()
							wakeErr = <-done
						case "after":
							unblock()
							waitFirst()
							wakeErr = deliver()
						}
						if source == "start" && phase == "during" {
							if !errors.Is(wakeErr, errors.ErrConflict) {
								t.Fatalf("ordinary send changed its finishing conflict contract: %v", wakeErr)
							}
							if rows := f.messages(t); len(rows) != 2 || rows[1].Status != model.MessageStatusSucceeded {
								t.Fatal("rejected ordinary send left an orphan input or unclosed segment")
							}
							return
						}
						if wakeErr != nil {
							t.Fatalf("wake was lost at the %s finish boundary: %v", phase, wakeErr)
						}
						entries, err := f.agents.Store().Entries(t.Context(), run.AgentSessionID, "", 0, 0, 100)
						if err != nil {
							t.Fatal(err)
						}
						inputs := 0
						for _, entry := range entries {
							if entry.Source == "input" {
								inputs++
								if err := f.service.Wait(t.Context(), entry.SessionID, entry.ID); err != nil {
									t.Fatal(err)
								}
							}
						}
						rows := f.messages(t)
						if len(rows) != 4 {
							t.Fatalf("want input, closed segment, wake, new segment; got %d: %+v", len(rows), rows)
						}
						if rows[1].Status != model.MessageStatusSucceeded || rows[1].Content != "ok" || rows[1].ReplyTo != rows[0].ID {
							t.Fatalf("first segment was not closed: %+v", rows[1])
						}
						wantSender := "system"
						if source == "start" {
							wantSender = string(f.subject)
						}
						if rows[2].SenderID != wantSender || rows[2].IsSelf != (source == "start") || !strings.Contains(rows[2].Content, string(background.ID)) {
							t.Fatalf("wake was not preserved as system input: %+v", rows[2])
						}
						if rows[3].Status != model.MessageStatusSucceeded || rows[3].Content != "ok" || rows[3].ReplyTo != rows[2].ID {
							t.Fatalf("wake did not receive a new closed segment: %+v", rows[3])
						}
						wantInputs := 2
						if phase == "before" {
							wantInputs = 1
						}
						if inputs != wantInputs || !strings.Contains(prompts[1], string(background.ID)) {
							t.Fatalf("wake delivery: inputs=%d want=%d prompts=%q", inputs, wantInputs, prompts)
						}
					})
				})
			}
		})
	}
}
