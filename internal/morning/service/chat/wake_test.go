package chat

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"sync"
	"testing"

	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/events"
	execution "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// staticRuns substitutes fixed records for execution storage to prove wake-ups use only reread database results.
type staticRuns struct {
	run execution.Run
	err error
}

func admittedRuns(t *testing.T, store *db.Store, run execution.Run) *staticRuns {
	t.Helper()
	if _, err := store.AdmitAssignment(t.Context(), model.RunAssignment{ID: run.ID, Lane: string(run.ID), OriginKind: model.RunOriginChat, Config: run.Config}, nil); err != nil {
		t.Fatal(err)
	}
	return &staticRuns{run: run}
}

func (r *staticRuns) Run(_ context.Context, id base.RunID) (execution.Run, error) {
	if r.err != nil {
		return execution.Run{}, r.err
	}
	if id != r.run.ID {
		return execution.Run{}, errors.ErrNotFound
	}
	return r.run, nil
}

// finishedRun constructs a persisted terminal execution record; the caller supplies the event payload separately.
func finishedRun(t *testing.T, id base.RunID, status string, origin model.RunOrigin) execution.Run {
	t.Helper()
	cfg, err := sqltype.EncodeJSON(model.RunConfig{Origin: origin})
	if err != nil {
		t.Fatal(err)
	}
	return execution.Run{ID: id, Status: status, Config: cfg}
}

// runFinished encodes a run.finished payload whose status may deliberately differ from the database result.
func runFinished(t *testing.T, id base.RunID, status string, origin model.RunOrigin) event.Event {
	t.Helper()
	raw, err := json.Marshal(model.RunFinished{RunID: id, AutomationID: "task", Status: status, Origin: origin})
	if err != nil {
		t.Fatal(err)
	}
	return event.Event{Type: event.RunFinished, Data: jsontext.Value(raw)}
}

// settled waits until the target number of messages have all left running status.
func settled(t *testing.T, f *turnFixture, want int) []model.ChatMessage {
	t.Helper()
	for {
		rows := f.messages(t)
		if len(rows) >= want && rows[len(rows)-1].Status != model.MessageStatusRunning {
			return rows
		}
		f.waitChange(t)
	}
}

func TestWakeRedeliveryAfterAgentAcceptance(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := newTurnFixture(t, store, h, func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error) {
			return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "reported")}, nil
		})
		origin := model.RunOrigin{Kind: model.RunOriginChat, Subject: f.subject, SessionID: f.ref.SessionID}
		run := finishedRun(t, base.NewRunID(), "partial", origin)
		for range 2 {
			if err := f.service.wakeChat(t.Context(), run, origin); err != nil {
				t.Fatal(err)
			}
			if active := f.service.activeTurn(f.ref); active != nil {
				if err := f.agents.Wait(t.Context(), active.handle); err != nil {
					t.Fatal(err)
				}
			}
		}
		inputs, replies := 0, 0
		for _, row := range f.messages(t) {
			if row.SenderID == "system" {
				inputs++
			}
			if row.SenderID == "assistant" {
				replies++
			}
		}
		if inputs != 1 || replies != 1 {
			t.Fatalf("got %d system inputs and %d answer turns, want one each", inputs, replies)
		}
	})
}

func (s *Service) wakeChat(ctx context.Context, run execution.Run, origin model.RunOrigin) error {
	err := s.deliverWake(ctx, run, origin, nil)
	if errors.Is(err, errWakePending) {
		return nil
	}
	return err
}

// TestRunFinishedWakesChatWithSystemMessage verifies this contract: A terminal Run wakes built-in Chat: the system-source message is visible, and a new turn continues reporting.
// The event and the stored Run deliberately disagree about status so the model input reveals which one was used.
func TestRunFinishedWakesChatWithSystemMessage(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"succeeded", "failed"} {
		t.Run(status, func(t *testing.T) {
			dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
				var prompts []string
				f := newTurnFixture(t, store, h, func(_ context.Context, r llm.Request, _ func(llm.Event) error) (llm.Response, error) {
					for _, m := range r.Messages {
						prompts = append(prompts, m.Text())
					}
					return llm.Response{Status: "completed", Text: "已读取", Message: llm.TextMessage(llm.RoleAssistant, "已读取")}, nil
				})
				origin := model.RunOrigin{Kind: model.RunOriginChat, Subject: f.subject, SessionID: f.ref.SessionID, AgentSessionID: "agent-session"}
				run := finishedRun(t, base.NewRunID(), status, origin)
				runs := admittedRuns(t, store, run)
				f.service.runs = runs
				if err := f.service.receiveRunFinished(t.Context(), runFinished(t, run.ID, "canceled", origin)); err != nil {
					t.Fatal(err)
				}
				rows := settled(t, f, 2)
				wake, turn := rows[0], rows[1]
				if wake.SenderID != "system" || wake.SenderName != "morning" || wake.IsSelf {
					t.Fatalf("wake message is not a system message: %+v", wake)
				}
				if !strings.Contains(wake.Content, string(run.ID)) || !strings.Contains(wake.Content, status) || !strings.Contains(wake.Content, "run.list") {
					t.Fatalf("wake message lost run ID, status or guidance: %q", wake.Content)
				}
				if strings.Contains(wake.Content, "canceled") || strings.Contains(wake.Content, "已读取") {
					t.Fatalf("wake message trusted the payload or embedded a result: %q", wake.Content)
				}
				if turn.SenderID != "assistant" || turn.IsSelf || turn.ReplyTo != wake.ID || turn.Status != model.MessageStatusSucceeded || turn.Content != "已读取" {
					t.Fatalf("wake did not open a reply turn: %+v", turn)
				}
				if len(prompts) == 0 || !strings.Contains(prompts[len(prompts)-1], string(run.ID)) {
					t.Fatalf("model did not receive the wake message: %q", prompts)
				}
			})
		})
	}
}

// TestRunFinishedSteersActiveTurn verifies this contract: When a session has an active turn, a terminal wake-up injects into it rather than starting another.
func TestRunFinishedSteersActiveTurn(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		entered, release := make(chan struct{}), make(chan struct{})
		calls, callers := 0, []string{}
		var second []string
		f := newTurnFixture(t, store, h, func(ctx context.Context, r llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			calls++
			callers = append(callers, model.ToolCallerFrom(ctx).ID)
			if calls == 1 {
				close(entered)
				<-release
			} else {
				for _, m := range r.Messages {
					second = append(second, m.Text())
				}
			}
			return llm.Response{Status: "completed", Text: "ok", Message: llm.TextMessage(llm.RoleAssistant, "ok")}, nil
		})
		resume := sync.OnceFunc(func() { close(release) })
		t.Cleanup(resume)
		run := f.send(t, "start")
		<-entered
		origin := model.RunOrigin{Kind: model.RunOriginChat, Subject: f.subject, SessionID: f.ref.SessionID, AgentSessionID: "agent-session"}
		background := finishedRun(t, base.NewRunID(), "succeeded", origin)
		f.service.runs = admittedRuns(t, store, background)
		if err := f.service.receiveRunFinished(t.Context(), runFinished(t, background.ID, "succeeded", origin)); err != nil {
			t.Fatal(err)
		}
		resume()
		f.wait(t, run)
		rows := settled(t, f, 4)
		wake, segment := rows[2], rows[3]
		if !strings.HasPrefix(wake.Content, "Run "+string(background.ID)) || wake.SenderID != "system" || wake.IsSelf {
			t.Fatalf("steer did not save a system wake message: %+v", wake)
		}
		if segment.ReplyTo != wake.ID || segment.Status != model.MessageStatusSucceeded || segment.Content != "ok" {
			t.Fatalf("wake did not cut a new segment: %+v", segment)
		}
		if rows[1].ReplyTo != rows[0].ID || rows[1].Content != "ok" {
			t.Fatalf("first segment was not closed before the wake: %+v", rows[1])
		}
		if len(callers) != 2 || callers[0] == "" || callers[0] != callers[1] {
			t.Fatalf("wake started a second loop instead of steering: %v", callers)
		}
		if len(second) == 0 || !strings.Contains(second[len(second)-1], string(background.ID)) {
			t.Fatalf("steered loop did not receive the wake message: %q", second)
		}
	})
}

func TestRunWakeAfterFailedSteer(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		entered, release := make(chan struct{}), make(chan struct{})
		resume := sync.OnceFunc(func() { close(release) })
		t.Cleanup(resume)
		id := base.NewRunID()
		generate := compactionModel(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			if !strings.Contains(req.Messages[len(req.Messages)-1].Text(), string(id)) {
				close(entered)
				<-release
				return llm.Response{}, errors.ErrUnavailable
			}
			return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "wake reply")}, nil
		})
		fixture := newTurnFixture(t, store, handle, generate)
		turn := fixture.send(t, "unrelated")
		<-entered
		origin := model.RunOrigin{Kind: model.RunOriginChat, Subject: fixture.subject, SessionID: fixture.ref.SessionID}
		runs := admittedRuns(t, store, finishedRun(t, id, "canceled", origin))
		if ok, err := store.CancelQueuedRun(ctx, id); err != nil || !ok {
			t.Fatal(ok, err)
		}
		fixture.service.runs = runs
		event := runFinished(t, id, "canceled", origin)
		if err := fixture.service.receiveRunFinished(ctx, event); err != nil {
			t.Fatal(err)
		}
		resume()
		fixture.wait(t, turn)
		prior, err := store.ChatRunDelivery(ctx, fixture.ref.SessionID, id)
		if err != nil || prior.Status != "pending" {
			t.Errorf("after the model failed: delivery=%s, want pending: %v", prior.Status, err)
		}
		if err := store.FinishChatDelivery(ctx, prior, "accepted"); err != nil {
			t.Fatal(err)
		}
		restarted := rebuildChat(t, fixture, handle, fixture.service.accounts, fixture.service.resources, generate)
		restarted.runs = runs
		if err := restarted.RecoverTurns(ctx); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if err := restarted.reconcileRunWakes(ctx); err != nil {
				t.Fatal(err)
			}
			if err := restarted.receiveRunFinished(ctx, event); err != nil {
				t.Fatal(err)
			}
			if active := restarted.activeTurn(fixture.ref); active != nil {
				if err := fixture.agents.Wait(ctx, active.handle); err != nil {
					t.Fatal(err)
				}
			}
		}
		rows := fixture.messages(t)
		delivery, err := store.ChatRunDelivery(ctx, fixture.ref.SessionID, id)
		if len(rows) < 3 {
			t.Fatalf("missing public notice: %d messages", len(rows))
		}
		if err != nil || len(rows) != 4 || rows[2].Status == model.MessageStatusUnconsumed || delivery.Status != "accepted" {
			t.Fatalf("after restart: messages=%d notice=%s delivery=%s err=%v", len(rows), rows[2].Status, delivery.Status, err)
		}
		assertWakeReply(t, rows, fixture.ref, id, model.MessageStatusSucceeded)
	})
}

func TestRunFinishedIgnoresNonChatOrigin(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		calls := 0
		f := newTurnFixture(t, store, h, func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error) {
			calls++
			return llm.Response{Status: "completed", Text: "ok", Message: llm.TextMessage(llm.RoleAssistant, "ok")}, nil
		})
		origin := model.RunOrigin{Kind: model.RunOriginAPI, Subject: f.subject}
		runs := admittedRuns(t, store, finishedRun(t, base.NewRunID(), "succeeded", origin))
		f.service.runs = runs
		if err := f.service.receiveRunFinished(t.Context(), runFinished(t, runs.run.ID, "succeeded", origin)); err != nil {
			t.Fatal(err)
		}
		if calls != 0 {
			t.Fatalf("non-chat run made %d model requests", calls)
		}
		if rows := f.messages(t); len(rows) != 0 {
			t.Fatalf("non-chat run woke the chat with %d messages", len(rows))
		}
	})
}

// TestRunFinishedDropsMissingRun verifies this contract: An unreadable execution causes no wake-up or retry.
func TestRunFinishedDropsMissingRun(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		calls := 0
		f := newTurnFixture(t, store, h, func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error) {
			calls++
			return llm.Response{Status: "completed", Text: "ok", Message: llm.TextMessage(llm.RoleAssistant, "ok")}, nil
		})
		origin := model.RunOrigin{Kind: model.RunOriginChat, Subject: f.subject, SessionID: f.ref.SessionID}
		runs := &staticRuns{err: errors.ErrNotFound}
		f.service.runs = runs
		err := f.service.receiveRunFinished(t.Context(), runFinished(t, base.NewRunID(), "succeeded", origin))
		if !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("missing run was not reported for logging: %v", err)
		}
		if calls != 0 {
			t.Fatalf("missing run made %d model requests", calls)
		}
		if rows := f.messages(t); len(rows) != 0 {
			t.Fatalf("missing run woke the chat with %d messages", len(rows))
		}
		if err := f.service.receiveRunFinished(t.Context(), runFinished(t, "", "succeeded", origin)); err != nil {
			t.Fatalf("event without a run ID was not ignored: %v", err)
		}
	})
}

// TestListenWakesChatFromRunFinished verifies this contract: Listen wires run.finished to wake-up handling and retains a separate Run subscription.
func TestListenWakesChatFromRunFinished(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := newTurnFixture(t, store, h, func(_ context.Context, r llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			return llm.Response{Status: "completed", Text: "已读取", Message: llm.TextMessage(llm.RoleAssistant, "已读取")}, nil
		})
		hub, err := events.New()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = hub.Close() })
		origin := model.RunOrigin{Kind: model.RunOriginChat, Subject: f.subject, SessionID: f.ref.SessionID, AgentSessionID: "agent-session"}
		runs := admittedRuns(t, store, finishedRun(t, base.NewRunID(), "succeeded", origin))
		if err := f.service.Listen(t.Context(), hub, runs); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(f.service.Close)
		if _, err := hub.Publish(t.Context(), runFinished(t, runs.run.ID, "succeeded", origin)); err != nil {
			t.Fatal(err)
		}
		rows := settled(t, f, 2)
		if rows[0].SenderID != "system" || rows[0].IsSelf || !strings.Contains(rows[0].Content, string(runs.run.ID)) {
			t.Fatalf("run.finished did not wake the chat: %+v", rows[0])
		}
		if rows[1].Status != model.MessageStatusSucceeded || rows[1].Content != "已读取" {
			t.Fatalf("wake turn did not run: %+v", rows[1])
		}
	})
}

func TestRunFinishedRejectsSourceAndNonterminal(t *testing.T) {
	t.Parallel()
	for _, source := range []bool{false, true} {
		t.Run(map[bool]string{false: "running", true: "channel"}[source], func(t *testing.T) {
			dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
				f := newTurnFixture(t, store, h, func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error) {
					return llm.Response{}, nil
				})
				origin := model.RunOrigin{Kind: model.RunOriginChat, Subject: f.subject, SessionID: f.ref.SessionID}
				status := "running"
				if source {
					status = "succeeded"
				}
				run := finishedRun(t, base.NewRunID(), status, origin)
				f.service.runs = &staticRuns{run: run}
				ev := runFinished(t, run.ID, "succeeded", origin)
				if source {
					ev.ChannelID = string(base.NewChannelID())
				}
				if err := f.service.receiveRunFinished(t.Context(), ev); err != nil {
					t.Fatal(err)
				}
				f.agents.Close()
				if rows := f.messages(t); len(rows) != 0 {
					t.Fatalf("untrusted completion woke chat: %+v", rows)
				}
			})
		})
	}
}
