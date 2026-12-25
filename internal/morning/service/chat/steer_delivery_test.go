package chat

import (
	"context"
	"encoding/json/v2"
	"strings"
	"sync"
	"testing"

	"github.com/vibeidle/morning/internal/agent"
	agentdb "github.com/vibeidle/morning/internal/agent/db"
	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestSteerUnconsumedStatusAndNextProviderContext(t *testing.T) {
	t.Parallel()
	for _, end := range []string{"step_limit", "model_failure", "cancel"} {
		t.Run(end, func(t *testing.T) {
			dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
				entered, resume := make(chan struct{}), make(chan struct{})
				release := sync.OnceFunc(func() { close(resume) })
				first := true
				f := newTurnFixture(t, store, h, func(ctx context.Context, request llm.Request, _ func(llm.Event) error) (llm.Response, error) {
					if first {
						first = false
						close(entered)
						<-resume
						if end == "model_failure" {
							return llm.Response{}, errors.ErrUpstream.New("synthetic provider failure")
						}
					} else {
						raw, err := json.Marshal(request.Messages)
						if err != nil {
							t.Error(err)
						}
						if strings.Contains(string(raw), "also check yesterday") {
							t.Error("unconsumed input leaked into next provider request", string(raw))
						}
						if !strings.Contains(string(raw), "next request") {
							t.Error("provider observer missed the new input")
						}
					}
					return llm.Response{Status: "completed", Text: "done", Message: llm.TextMessage(llm.RoleAssistant, "done")}, nil
				})
				t.Cleanup(release)
				f.service.settings = turnSettings{`{"maxSteps":1,"timeoutSeconds":10}`}
				run := f.send(t, "first request")
				<-entered
				steer := f.send(t, "also check yesterday")
				if end == "cancel" {
					if _, err := f.service.CancelSession(t.Context(), f.subject, f.ref); err != nil {
						t.Fatal(err)
					}
				}
				release()
				f.wait(t, run)
				page, err := f.service.Messages(t.Context(), model.MessageQuery{SessionID: f.ref.SessionID, Limit: 100})
				if err != nil {
					t.Fatal(err)
				}
				found := false
				for _, m := range page.Items {
					if m.ID == steer.InputMessageID {
						found = true
						if m.Status != model.MessageStatusUnconsumed {
							t.Errorf("saved steer status = %q, want unconsumed", m.Status)
						}
					}
				}
				if !found {
					t.Fatal("accepted input missing from Chat API")
				}
				f.wait(t, f.send(t, "next request"))
			})
		})
	}
}

func TestSteerMediaReachesNextModelRequest(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		entered, resume := make(chan struct{}), make(chan struct{})
		release := sync.OnceFunc(func() { close(resume) })
		image := base.Media{Type: "image", URL: "media://" + string(base.NewFileID()), Name: "yesterday.png"}
		first := true
		var received []llm.Message
		f := newTurnFixture(t, store, h, func(ctx context.Context, request llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			if first {
				first = false
				close(entered)
				<-resume
			} else {
				received = request.Messages
			}
			return llm.Response{Status: "completed", Text: "done", Message: llm.TextMessage(llm.RoleAssistant, "done")}, nil
		})
		t.Cleanup(release)
		run := f.send(t, "first request")
		<-entered
		sent, err := f.service.Start(t.Context(), f.subject, f.ref, model.OutboxContentItem{Type: base.MessageTypeText, Content: "look at this image", Media: []base.Media{image}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		release()
		f.wait(t, run)
		found := false
		for _, m := range received {
			if m.Text() != "look at this image" {
				continue
			}
			for _, part := range m.Parts {
				if part.Media != nil && part.Media.Media.URL == image.URL {
					found = true
				}
			}
		}
		if !found {
			t.Fatalf("mid-turn image absent from model request: %+v", received)
		}
		saved, err := f.store.ChatMessage(t.Context(), f.ref.SessionID, sent.InputMessageID)
		if err != nil || saved.Status != "" {
			t.Fatalf("consumed image input = %+v, %v", saved, err)
		}
	})
}

func TestSteerBatchWriteFailureSettlesEveryInput(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		entered, resume := make(chan struct{}), make(chan struct{})
		release := sync.OnceFunc(func() { close(resume) })
		f := newTurnFixture(t, store, h, func(ctx context.Context, request llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			close(entered)
			<-resume
			return llm.Response{Status: "completed", Text: "first", Message: llm.TextMessage(llm.RoleAssistant, "first")}, nil
		})
		t.Cleanup(release)
		run := f.send(t, "first request")
		<-entered
		first := f.send(t, "same text")
		second := f.send(t, "same text")
		ddl := "CREATE TRIGGER fail_second_steer BEFORE UPDATE OF status ON agent_session_entries WHEN OLD.host_message_id = '" + second.InputMessageID + "' AND NEW.status = '' BEGIN SELECT RAISE(ABORT, 'injected second input write failure'); END"
		if h.Write().Dialector.Name() == "postgres" {
			ddl = "CREATE FUNCTION fail_second_steer() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF OLD.host_message_id = '" + second.InputMessageID + "' AND NEW.status = '' THEN RAISE EXCEPTION 'injected second input write failure'; END IF; RETURN NEW; END $$"
			if err := h.Write().Exec(ddl).Error; err != nil {
				t.Fatal(err)
			}
			ddl = "CREATE TRIGGER fail_second_steer BEFORE UPDATE OF status ON agent_session_entries FOR EACH ROW EXECUTE FUNCTION fail_second_steer()"
		}
		if err := h.Write().Exec(ddl).Error; err != nil {
			t.Fatal(err)
		}
		release()
		f.wait(t, run)
		for _, sent := range []model.ChatExecution{first, second} {
			saved, err := f.store.ChatMessage(t.Context(), f.ref.SessionID, sent.InputMessageID)
			if err != nil || saved.Status != model.MessageStatusUnconsumed {
				t.Errorf("input %s outcome = %q, err=%v", sent.InputMessageID, saved.Status, err)
			}
			entry, err := f.agents.Store().SteerEntry(t.Context(), run.InputEntryID, sent.InputMessageID)
			if err != nil || entry.Status != "unconsumed" || entry.Error == "" {
				t.Errorf("Agent outcome = %+v, err=%v", entry, err)
			}
		}
		_, execution, err := f.agents.Execution(t.Context(), agent.Handle{SessionID: run.AgentSessionID, InputEntryID: run.InputEntryID})
		if err != nil || execution.Status != "failed" {
			t.Fatalf("write fault did not fail execution: %+v %v", execution, err)
		}
	})
}

func TestSteerRestartSettlesByMessageID(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := newTurnFixture(t, store, h, func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error) {
			return llm.Response{Status: "completed", Text: "done", Message: llm.TextMessage(llm.RoleAssistant, "done")}, nil
		})
		run := f.send(t, "first request")
		f.wait(t, run)
		ids := map[string]string{}
		for _, state := range []string{"saved_before_acceptance", "accepted_not_read", "consumed"} {
			row, err := f.service.appendMessage(t.Context(), model.ChatMessage{SessionID: f.ref.SessionID, IsSelf: true, SenderID: f.subject, Content: "identical correction", Type: "text", SteerInputID: run.InputEntryID})
			if err != nil {
				t.Fatal(err)
			}
			ids[state] = row.ID
			if state == "saved_before_acceptance" {
				continue
			}
			raw, err := json.Marshal([]llm.Message{llm.TextMessage(llm.RoleUser, row.Content)})
			if err != nil {
				t.Fatal(err)
			}
			content := agentdb.NewContent(run.AgentSessionID, "json", raw)
			entry := agentmodel.Entry{ID: base.NewAgentEntryID(), SessionID: run.AgentSessionID, InputEntryID: run.InputEntryID, HostMessageID: row.ID, Kind: "message", Role: "user", Source: "steer", ContentID: content.ID}
			if state != "consumed" {
				entry.Status = "unconsumed"
				entry.Error = "Execution ended before this steering input was consumed"
			}
			if err := f.agents.Store().Append(t.Context(), &entry, content); err != nil {
				t.Fatal(err)
			}
		}
		agents := agent.NewService(agentdb.New(h))
		defer agents.Close()
		restarted := New(store, f.service.settings, f.service.accounts, f.service.resources, f.service.channels, f.service.model, f.service.tools, agents, f.service.events)
		if err := agents.Store().InterruptRunning(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := restarted.InterruptTurns(t.Context()); err != nil {
			t.Fatal(err)
		}
		for state, id := range ids {
			saved, err := restarted.Message(t.Context(), f.ref.SessionID, id)
			if err != nil {
				t.Fatal(err)
			}
			want := model.MessageStatusUnconsumed
			if state == "consumed" {
				want = ""
			}
			if saved.Status != want {
				t.Errorf("restart %s = %q, want %q", state, saved.Status, want)
			}
		}
	})
}

func TestSteerKeepsPrecedingToolInOriginalSegment(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		entered, resume := make(chan struct{}), make(chan struct{})
		release := sync.OnceFunc(func() { close(resume) })
		first := true
		var successfulResult string
		sawNextRequest := false
		f := newTurnFixture(t, store, h, func(ctx context.Context, request llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			if first {
				first = false
				close(entered)
				<-resume
				call := catalogCall("before-steer", "chat.list", []byte(`{"kind":"config"}`))
				return llm.Response{Status: "completed", ToolCalls: []llm.ToolCall{call}, Message: llm.Message{Role: llm.RoleAssistant, Parts: []llm.Part{{Type: llm.PartToolCall, ToolCall: &call}}}}, nil
			}
			callAt, resultAt, correctionAt := -1, -1, -1
			for i, message := range request.Messages {
				if strings.HasPrefix(message.Text(), "next request") {
					sawNextRequest = true
				}
				if strings.HasPrefix(message.Text(), "correction") {
					correctionAt = i
				}
				for _, p := range message.Parts {
					if p.ToolCall != nil && p.ToolCall.ID == "before-steer" {
						callAt = i
					}
				}
				if message.Role == llm.RoleTool && message.ToolCallID == "before-steer" {
					resultAt = i
					if message.IsError {
						t.Errorf("successful tool result became an error: %q", message.Text())
					}
					if successfulResult == "" {
						if !strings.Contains(message.Text(), `"maxSteps"`) {
							t.Errorf("expected chat.list config result, got %q", message.Text())
						}
						successfulResult = message.Text()
					} else if message.Text() != successfulResult {
						t.Errorf("tool result changed: got %q, want %q", message.Text(), successfulResult)
					}
				}
			}
			if callAt < 0 || resultAt <= callAt || correctionAt <= resultAt {
				t.Errorf("provider order must be call, successful result, correction: call=%d result=%d correction=%d", callAt, resultAt, correctionAt)
			}
			return llm.Response{Status: "completed", Text: "corrected answer", Message: llm.TextMessage(llm.RoleAssistant, "corrected answer")}, nil
		})
		t.Cleanup(release)
		run := f.send(t, "first request")
		<-entered
		correction := f.send(t, "correction")
		release()
		f.wait(t, run)
		original := turnBlocks(t, store, f.ref, run.MessageID)
		if len(original.Items) != 1 || original.Items[0].Type != "tool" || original.Items[0].Status != "succeeded" {
			t.Fatalf("original tool segment: %+v", original.Items)
		}
		var reply model.ChatMessage
		for _, row := range f.messages(t) {
			if row.ReplyTo == correction.InputMessageID {
				reply = row
			}
		}
		if reply.ID == "" {
			t.Fatal("missing correction reply")
		}
		corrected := turnBlocks(t, store, f.ref, reply.ID)
		if len(corrected.Items) != 1 || corrected.Items[0].Content != "corrected answer" {
			t.Fatalf("correction segment inherited preceding tool: %+v", corrected.Items)
		}
		f.wait(t, f.send(t, "next request"))
		if !sawNextRequest {
			t.Fatal("later provider request not observed")
		}
	})
}
