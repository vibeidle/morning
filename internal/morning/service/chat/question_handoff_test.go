package chat

import (
	"context"
	"encoding/json/jsontext"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
)

// TestPendingWakeHandoff lets the model ask only after the wake has checked for a pending question.
func TestPendingWakeHandoff(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		entered, release := make(chan struct{}), make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		var n, writes atomic.Int32
		requests := make(chan llm.Request, 4)
		f := newTurnFixture(t, store, h, func(ctx context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			requests <- req
			if n.Add(1) == 1 {
				close(entered)
				select {
				case <-release:
				case <-ctx.Done():
					return llm.Response{}, ctx.Err()
				}
				return toolCallsResponse(llm.ToolCall{ID: "handoff-ask", Name: "ask_user", Arguments: jsontext.Value(questionArgs)}), nil
			}
			return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "continued")}, nil
		})
		t.Cleanup(unblock)
		setupQuestion(t, f, &writes)
		run := f.send(t, "ask")
		<-entered
		var gated atomic.Bool
		if err := h.Read().Callback().Query().After("gorm:query").Register("chat:pending-handoff", func(tx *gorm.DB) {
			if !strings.Contains(tx.Statement.SQL.String(), "deferred IS NOT NULL") || tx.RowsAffected != 0 || !gated.CompareAndSwap(false, true) {
				return
			}
			unblock()
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			if err := f.service.Wait(ctx, run.AgentSessionID, run.InputEntryID); err != nil {
				t.Error("handoff barrier", err)
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { h.Read().Callback().Query().Remove("chat:pending-handoff") })
		origin := model.RunOrigin{Kind: model.RunOriginChat, Subject: f.subject, SessionID: f.ref.SessionID}
		finished := finishedRun(t, base.NewRunID(), "succeeded", origin)
		f.service.runs = admittedRuns(t, store, finished)
		err := f.service.receiveRunFinished(t.Context(), runFinished(t, finished.ID, "succeeded", origin))
		if !gated.Load() {
			t.Fatal("handoff not exercised")
		}
		if err != nil {
			t.Errorf("run.finished rejected instead of held: %v", err)
		}
		assertPendingWakeResume(t, f, run, finished.ID, requests)
	})
}

// TestPendingWakeAfterWaitingTurn holds the Start lock so a new turn can ask before the rejected wake reenters.
func TestPendingWakeAfterWaitingTurn(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		entered, release := make(chan struct{}), make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		var n, writes atomic.Int32
		requests := make(chan llm.Request, 4)
		f := newTurnFixture(t, store, h, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			requests <- req
			if n.Add(1) == 2 {
				return toolCallsResponse(llm.ToolCall{ID: "handoff-ask", Name: "ask_user", Arguments: jsontext.Value(questionArgs)}), nil
			}
			return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "continued")}, nil
		})
		t.Cleanup(unblock)
		setupQuestion(t, f, &writes)
		f.service.events = handoffEvents{f.service.events, sync.OnceFunc(func() { close(entered); <-release })}
		first := f.send(t, "finish first")
		<-entered
		steeringRejected := make(chan struct{})
		var pendingReads atomic.Int32
		if err := h.Read().Callback().Query().After("gorm:query").Register("chat:waiting-handoff", func(tx *gorm.DB) {
			if strings.Contains(tx.Statement.SQL.String(), "deferred IS NOT NULL") && tx.RowsAffected == 0 && pendingReads.Add(1) == 2 {
				close(steeringRejected)
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { h.Read().Callback().Query().Remove("chat:waiting-handoff") })
		origin := model.RunOrigin{Kind: model.RunOriginChat, Subject: f.subject, SessionID: f.ref.SessionID}
		finished := finishedRun(t, base.NewRunID(), "succeeded", origin)
		f.service.runs = admittedRuns(t, store, finished)
		done := make(chan error, 1)
		go func() {
			done <- f.service.receiveRunFinished(t.Context(), runFinished(t, finished.ID, "succeeded", origin))
		}()
		<-steeringRejected
		var asking model.ChatExecution
		func() {
			f.service.mu.Lock()
			defer f.service.mu.Unlock()
			unblock()
			f.wait(t, first)
			input := &model.MessageInput{ID: string(base.NewBuiltinMessageID()), SessionID: f.ref.SessionID, SenderID: f.subject, Type: base.MessageTypeText, Content: "ask"}
			var err error
			asking, err = f.service.start(t.Context(), f.subject, f.ref, "", input, nil, "", "")
			if err != nil {
				t.Fatal(err)
			}
			f.wait(t, asking)
		}()
		if err := <-done; err != nil {
			t.Errorf("run.finished rejected after waiting instead of held: %v", err)
		}
		<-requests
		assertPendingWakeResume(t, f, asking, finished.ID, requests)
	})
}

func assertPendingWakeResume(t *testing.T, f *turnFixture, run model.ChatExecution, runID base.RunID, requests <-chan llm.Request) {
	t.Helper()
	qs, err := f.service.Questions(t.Context(), f.subject, f.ref.SessionID)
	if err != nil || len(qs) != 1 {
		t.Fatal(qs, err)
	}
	q, err := f.service.Answer(t.Context(), f.subject, f.ref.SessionID, qs[0].ID, []model.QuestionAnswer{{QuestionID: "pick", OptionIDs: []string{"a"}}, {QuestionID: "tags", OptionIDs: []string{"x"}}, {QuestionID: "details", Text: "saved"}})
	if err != nil || q.ResumeError != "" {
		t.Fatalf("answer=%+v err=%v", q, err)
	}
	row, err := f.agents.Store().Entry(t.Context(), q.ID)
	if err != nil {
		t.Fatal(err)
	}
	d, err := row.Deferred.Decode[agentmodel.Deferred]()
	if err != nil {
		t.Fatal(err)
	}
	if err := f.service.Wait(t.Context(), run.AgentSessionID, d.ResumeEntryID); err != nil {
		t.Fatal(err)
	}
	<-requests
	select {
	case req := <-requests:
		callAt, resultAt, noticeAt := -1, -1, -1
		calls, results, notices := 0, 0, 0
		for i, m := range req.Messages {
			for _, p := range m.Parts {
				if p.ToolCall != nil && p.ToolCall.ID == "handoff-ask" {
					callAt, calls = i, calls+1
				}
			}
			if m.ToolCallID == "handoff-ask" {
				resultAt, results = i, results+1
				if m.ToolName != "ask_user" || !strings.Contains(m.Text(), "answered") || m.IsError {
					t.Fatalf("bad question result: %+v", m)
				}
			}
			if strings.Contains(m.Text(), string(runID)) {
				noticeAt = i
				notices += strings.Count(m.Text(), string(runID))
			}
		}
		if calls != 1 || results != 1 || notices != 1 || resultAt <= callAt || noticeAt <= resultAt {
			t.Errorf("want call/result then Run notification exactly once: counts=%d/%d/%d positions=%d/%d/%d messages=%+v", calls, results, notices, callAt, resultAt, noticeAt, req.Messages)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no resume request")
	}
}
