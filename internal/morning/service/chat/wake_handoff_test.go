package chat

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/vibeidle/morning/internal/base/event"

	"github.com/vibeidle/morning/internal/base/auth"

	"github.com/vibeidle/morning/internal/agent"
	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	"github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/execution"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	workflowdb "github.com/vibeidle/morning/internal/workflow/db"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

// Hold the first completed answer at its delivery boundary.
type handoffEvents struct {
	Events
	finish func()
}

func (c handoffEvents) Publish(ctx context.Context, value event.Event) (event.PublishResult, error) {
	result, err := c.Events.Publish(ctx, value)
	var message struct {
		Status string `json:"status"`
	}
	if err == nil && value.Type == "message.updated" && json.Unmarshal(value.Data, &message) == nil && message.Status == model.MessageStatusSucceeded {
		c.finish()
	}
	return result, err
}

func TestWakeHandoffPreservesAcceptedInputs(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"builtin"} {
		t.Run(source, func(t *testing.T) {
			for _, scenario := range []string{"canceled_turn", "finished_turn", "canceled_waiter", "competing_wakes", "batched_wakes", "batched_wakes_restart"} {
				t.Run(scenario, func(t *testing.T) {
					scenario, restart := strings.CutSuffix(scenario, "_restart")
					dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
						synctest.Test(t, func(t *testing.T) {
							t.Cleanup(func() { _ = h.Close() })
							entered, release := make(chan struct{}), make(chan struct{})
							unblock := sync.OnceFunc(func() { close(release) })
							secondRelease := make(chan struct{})
							unblockSecond := sync.OnceFunc(func() { close(secondRelease) })
							var prompts []string
							var sessionID base.AgentSessionID
							firstID := base.NewRunID()
							generate := compactionModel(func(ctx context.Context, r llm.Request, _ func(llm.Event) error) (llm.Response, error) {
								var text []string
								for _, message := range r.Messages {
									text = append(text, message.Text())
								}
								prompts = append(prompts, strings.Join(text, "\n"))
								if scenario == "batched_wakes" && len(prompts) > 1 && !slices.ContainsFunc(r.Messages, func(m llm.Message) bool {
									return m.Role == llm.RoleTool && !m.IsError && strings.Contains(m.Text(), string(firstID)) && strings.Contains(m.Text(), "canceled")
								}) {
									t.Errorf("request missing successful run.list result for %s", firstID)
								}
								if len(prompts) == 1 {
									sessionID = base.AgentSessionID(model.ToolCallerFrom(ctx).ID)
									if scenario != "finished_turn" {
										close(entered)
										<-release
									}
									if scenario == "batched_wakes" {
										return toolCallsResponse(catalogCall("read", "run.list", jsontext.Value(`{"runID":"`+string(firstID)+`"}`))), nil
									}
								} else if scenario == "competing_wakes" {
									<-secondRelease
								} else if restart && len(prompts) == 2 {
									runtime.Goexit()
								}
								return llm.Response{Status: "completed", Text: "wake reply", Message: llm.TextMessage(llm.RoleAssistant, "wake reply")}, nil
							})
							f := newTurnFixture(t, store, h, generate)
							f.service.resources = restartResources{turnResources: turnResources{f.service.tools}}
							t.Cleanup(unblockSecond)
							t.Cleanup(unblock)
							ref := f.ref
							origin := model.RunOrigin{Kind: model.RunOriginChat, Subject: f.subject, SessionID: ref.SessionID}
							if scenario == "finished_turn" {
								finish := sync.OnceFunc(func() { close(entered); <-release })
								f.service.events = handoffEvents{f.service.events, finish}
							}
							first := finishedRun(t, firstID, "succeeded", origin)
							if scenario == "batched_wakes" {
								first.Status = "canceled"
								admittedRuns(t, store, first)
								if ok, err := store.CancelQueuedRun(t.Context(), first.ID); err != nil || !ok {
									t.Fatal(ok, err)
								}
								records := workflowdb.New(h)
								if err := records.Migrate(t.Context()); err != nil {
									t.Fatal(err)
								}
								if err := f.service.tools.Register(morningtool.AutomationEntries(f.service.accounts, nil, execution.New(store, records, nil, f.agents))...); err != nil {
									t.Fatal(err)
								}
								f.service.settings = turnSettings{`{"maxSteps":4,"timeoutSeconds":60}`}
							}
							if err := f.service.wakeChat(t.Context(), first, origin); err != nil {
								t.Fatal(err)
							}
							<-entered
							if scenario != "finished_turn" && scenario != "batched_wakes" {
								if err := f.agents.Cancel(t.Context(), sessionID); err != nil {
									t.Fatal(err)
								}
							}
							if source == "builtin" && scenario != "batched_wakes" {
								if _, err := f.service.Start(t.Context(), f.subject, ref, model.OutboxContentItem{Type: base.MessageTypeText, Content: "rejected input"}, nil); !errors.Is(err, errors.ErrConflict) {
									t.Errorf("ordinary input during handoff got %v, want Conflict", err)
								}
								if err := f.service.Steer(t.Context(), f.subject, sessionID, "rejected steer"); !errors.Is(err, errors.ErrConflict) {
									t.Errorf("explicit steer during handoff got %v, want Conflict", err)
								}
							}
							wakeCtx, cancel := context.WithCancel(t.Context())
							defer cancel()
							next := finishedRun(t, base.NewRunID(), "succeeded", origin)
							done := make(chan error, 2)
							go func() { done <- f.service.wakeChat(wakeCtx, next, origin) }()
							synctest.Wait()
							want := []base.RunID{next.ID}
							if scenario == "canceled_waiter" {
								cancel()
								if err := <-done; !errors.Is(err, context.Canceled) {
									t.Errorf("canceled wake caller got %v, want context.Canceled", err)
								}
								last := finishedRun(t, base.NewRunID(), "succeeded", origin)
								want = []base.RunID{last.ID}
								go func() { done <- f.service.wakeChat(t.Context(), last, origin) }()
							} else if scenario == "competing_wakes" || scenario == "batched_wakes" {
								replacement := finishedRun(t, base.NewRunID(), "succeeded", origin)
								want = append(want, replacement.ID)
								go func() { done <- f.service.wakeChat(t.Context(), replacement, origin) }()
							}
							synctest.Wait()
							if scenario != "batched_wakes" {
								unblock()
							}
							for range len(want) {
								if err := <-done; err != nil {
									t.Errorf("accepted wake failed: %v", err)
								}
							}
							unblock()
							unblockSecond()
							synctest.Wait()
							if restart {
								rebuilt := rebuildChat(t, f, h, f.service.accounts, f.service.resources, generate)
								if err := rebuilt.RecoverTurns(t.Context()); err != nil {
									t.Fatal(err)
								}
								synctest.Wait()
							}
							final := prompts[len(prompts)-1]
							for _, id := range want {
								if !strings.Contains(final, string(id)) {
									t.Errorf("accepted wake missing from final prompt: run=%s prompt=%q", id, final)
								}
							}
							if scenario == "canceled_waiter" && strings.Contains(strings.Join(prompts, "\n"), string(next.ID)) {
								t.Error("canceled wake reached the model")
							}
							entries, err := f.agents.Store().Entries(t.Context(), sessionID, "", 0, 0, 100)
							if err != nil {
								t.Fatal(err)
							}
							executions := 0
							persisted := map[base.RunID]int{}
							for _, entry := range entries {
								if entry.Source == "input" || entry.Source == "steer" || entry.Source == "notification" {
									messages, err := f.agents.Store().EntryMessages(t.Context(), entry)
									if err != nil {
										t.Fatal(err)
									}
									for _, message := range messages {
										for _, id := range want {
											if strings.Contains(message.Text(), string(id)) {
												persisted[id]++
											}
										}
									}
								}
								if entry.Status == "unconsumed" || entry.Status == "running" {
									t.Errorf("wake left an unfinished entry: %+v", entry)
								}
								if entry.Execution.IsSQLNull() {
									continue
								}
								receipt, err := entry.Execution.Decode[agentmodel.Execution]()
								if err != nil {
									t.Fatal(err)
								}
								status := "succeeded"
								if executions == 0 && scenario != "finished_turn" && scenario != "batched_wakes" {
									status = "canceled"
								}
								if receipt.Status != status {
									t.Errorf("wake execution status = %s, want %s", receipt.Status, status)
								}
								executions++
							}
							for _, id := range want {
								if persisted[id] != 1 {
									t.Errorf("accepted wake persisted %d times, want one: %s", persisted[id], id)
								}
							}
							if scenario == "batched_wakes" && executions != 1 {
								t.Errorf("batched wakes started %d executions, want one", executions)
							}
							if scenario == "finished_turn" && executions != 2 {
								t.Errorf("wake after last read started %d executions, want two", executions)
							}
							rows := f.messages(t)
							status := model.MessageStatusCanceled
							if scenario == "finished_turn" || scenario == "batched_wakes" {
								status = model.MessageStatusSucceeded
							}
							assertWakeReply(t, rows, f.ref, first.ID, status)
							for _, id := range want {
								assertWakeReply(t, rows, f.ref, id, model.MessageStatusSucceeded)
							}
							for _, row := range rows {
								if row.SenderID == "assistant" && row.Status != model.MessageStatusSucceeded && row.Status != model.MessageStatusCanceled {
									t.Errorf("wake left an unfinished reply: %+v", row)
								}
								if strings.HasPrefix(row.Content, "rejected ") {
									t.Error("rejected ordinary input left an orphan message")
								}
								if scenario == "canceled_waiter" && strings.Contains(row.Content, string(next.ID)) {
									t.Error("canceled wake left an orphan message")
								}
							}
						})
					})
				})
			}
		})
	}
}

func assertWakeReply(t *testing.T, rows []model.ChatMessage, ref model.SessionRef, runID base.RunID, status string) {
	t.Helper()
	inputs, replies := 0, 0
	for _, input := range rows {
		if !strings.Contains(input.Content, string(runID)) {
			continue
		}
		if input.SenderID != "system" || input.IsSelf || input.SessionID != ref.SessionID {
			t.Fatalf("wake has wrong ownership: %+v", input)
		}
		inputs++
		for _, reply := range rows {
			if reply.ReplyTo == input.ID {
				replies++
				if reply.SenderID != "assistant" || reply.Status != status || reply.Content != "wake reply" || reply.SessionID != ref.SessionID {
					t.Fatalf("incorrect wake reply to %s: %+v", input.ID, reply)
				}
			}
		}
	}
	if inputs != 1 || replies != 1 {
		t.Fatalf("Run %s has %d notices and %d linked replies, want one of each", runID, inputs, replies)
	}
}

func TestRunWakesShareFirstRequest(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		entered, release := make(chan struct{}), make(chan struct{})
		resume := sync.OnceFunc(func() { close(release) })
		ids := []base.RunID{base.NewRunID(), base.NewRunID()}
		fixture := newTurnFixture(t, store, handle, func(_ context.Context, request llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			for _, id := range ids {
				if !slices.ContainsFunc(request.Messages, func(message llm.Message) bool { return strings.Contains(message.Text(), string(id)) }) {
					t.Errorf("first request missing %s", id)
				}
			}
			return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "wake reply")}, nil
		})
		t.Cleanup(resume)
		fixture.service.SetAgentHooks(func(bool) agent.Hooks {
			return agent.Hooks{Prepare: func(_ context.Context, request llm.Request) (llm.Request, error) {
				close(entered)
				<-release
				return request, nil
			}}
		})
		origin := model.RunOrigin{Kind: model.RunOriginChat, Subject: fixture.subject, SessionID: fixture.ref.SessionID}
		for index, id := range ids {
			if err := fixture.service.wakeChat(t.Context(), finishedRun(t, id, "succeeded", origin), origin); err != nil {
				t.Fatal(err)
			}
			if index == 0 {
				<-entered
			}
		}
		active := fixture.service.activeTurn(fixture.ref)
		resume()
		if err := fixture.agents.Wait(t.Context(), active.handle); err != nil {
			t.Fatal(err)
		}
		rows := fixture.messages(t)
		for _, id := range ids {
			assertWakeReply(t, rows, fixture.ref, id, model.MessageStatusSucceeded)
		}
	})
}

type configToolContextKey struct{}

type gatedChatConfiguration struct{ morningtool.ChatConfiguration }

func (c gatedChatConfiguration) UpdateConfig(ctx context.Context, subject string, in model.ChatChanges) (model.ChatConfig, error) {
	return c.ChatConfiguration.UpdateConfig(context.WithValue(ctx, configToolContextKey{}, true), subject, in)
}

type configToolAccounts struct {
	Accounts
	entered chan struct{}
	release chan struct{}
}

func (a configToolAccounts) Get(ctx context.Context, subject string) (*auth.Principal, error) {
	u, err := a.Accounts.Get(ctx, subject)
	if err == nil && ctx.Value(configToolContextKey{}) != nil {
		close(a.entered)
		<-a.release
	}
	return u, err
}

func TestCanceledConfigToolPreservesWake(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		synctest.Test(t, func(t *testing.T) {
			t.Cleanup(func() { _ = h.Close() })
			var args jsontext.Value
			entered, release := make(chan struct{}), make(chan struct{})
			var prompts []string
			f := newTurnFixture(t, store, h, func(_ context.Context, r llm.Request, _ func(llm.Event) error) (llm.Response, error) {
				prompts = append(prompts, r.Messages[len(r.Messages)-1].Text())
				if len(prompts) > 1 {
					return llm.Response{Status: "completed", Text: "wake reply", Message: llm.TextMessage(llm.RoleAssistant, "wake reply")}, nil
				}
				call := catalogCall("configure", "chat.config", args)
				msg := llm.TextMessage(llm.RoleAssistant, "")
				msg.Parts = append(msg.Parts, llm.Part{Type: llm.PartToolCall, ToolCall: &call})
				return llm.Response{Status: "completed", Message: msg, ToolCalls: []llm.ToolCall{call}}, nil
			}, withChatEntries(func(s *Service) []tool.Entry {
				s.accounts = configToolAccounts{s.accounts, entered, release}
				return morningtool.ChatEntries(s.accounts, gatedChatConfiguration{s})
			}))
			args = jsontext.Value(`{"maxSteps":4}`)
			unblock := sync.OnceFunc(func() { close(release) })
			t.Cleanup(unblock)
			f.service.settings = turnSettings{`{"permissionMode":"full_access","maxSteps":4,"timeoutSeconds":60}`}
			run := f.send(t, "start")
			<-entered
			if canceled, err := f.service.CancelSession(t.Context(), f.subject, f.ref); err != nil || !canceled {
				t.Fatalf("cancel active configuration tool: canceled=%v err=%v", canceled, err)
			}
			origin := model.RunOrigin{Kind: model.RunOriginChat, Subject: f.subject, SessionID: f.ref.SessionID}
			finished := finishedRun(t, base.NewRunID(), "succeeded", origin)
			done := make(chan error, 1)
			go func() { done <- f.service.wakeChat(t.Context(), finished, origin) }()
			synctest.Wait()
			unblock()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			f.wait(t, run)
			synctest.Wait()
			if !strings.Contains(strings.Join(prompts, "\n"), string(finished.ID)) {
				t.Errorf("configuration cancellation lost the wake prompt: %q", prompts)
			}
			rows := f.messages(t)
			original, err := store.ChatMessage(t.Context(), f.ref.SessionID, run.MessageID)
			if err != nil || len(rows) != 4 || original.Status != model.MessageStatusCanceled || original.ReplyTo != run.InputMessageID {
				t.Fatalf("configuration cancellation lost the terminal reply: status=%s replyTo=%s err=%v", original.Status, original.ReplyTo, err)
			}
			assertWakeReply(t, rows, f.ref, finished.ID, model.MessageStatusSucceeded)
		})
	})
}
