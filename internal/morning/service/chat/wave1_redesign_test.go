package chat

import (
	"context"
	"encoding/json/jsontext"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/setting"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

type captureEvents struct {
	mu     sync.Mutex
	events []event.Event
	ch     chan event.Event
}

func newCaptureEvents() *captureEvents {
	return &captureEvents{ch: make(chan event.Event, 64)}
}

func (c *captureEvents) Publish(_ context.Context, ev event.Event) (event.PublishResult, error) {
	c.mu.Lock()
	c.events = append(c.events, ev)
	c.mu.Unlock()
	select {
	case c.ch <- ev:
	default:
	}
	return event.Accepted, nil
}

func (c *captureEvents) Subscribe(string, string) (*event.Subscription, error) {
	return nil, errors.ErrUnavailable
}

func (c *captureEvents) waitSessionUpdated(t *testing.T) event.Event {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev := <-c.ch:
			if ev.Type == event.ChatSessionUpdated {
				return ev
			}
		case <-deadline:
			t.Fatal("timed out waiting for chat.session.updated event")
		}
	}
}

func TestBotChatRecoversFromWritePreValidationError(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		step := 0
		f := newTurnFixture(t, store, h, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			step++
			switch step {
			case 1:
				return toolCallsResponse(catalogCall("bad_write", "doc.write", jsontext.Value(`{"path":"/notes/bot.md"}`))), nil
			case 2:
				last := req.Messages[len(req.Messages)-1]
				if last.Role != llm.RoleTool || !last.IsError {
					t.Errorf("expected tool error feedback on step 2, got %+v", last)
				}
				return toolCallsResponse(catalogCall("good_write", "doc.write", jsontext.Value(`{"path":"/notes/bot.md","content":"recovered"}`))), nil
			default:
				return llm.Response{Status: "completed", Text: "Bot recovered and saved note.", Message: llm.TextMessage(llm.RoleAssistant, "Bot recovered and saved note.")}, nil
			}
		})
		f.service.settings = turnSettings{`{"permissionMode":"standard","maxSteps":6}`}
		bot := model.Bot{ID: base.NewBotID(), Slug: "writer-bot", Name: "Writer Bot", Enabled: true}
		if err := store.CreateBot(ctx, &bot); err != nil {
			t.Fatal(err)
		}
		botID := string(bot.ID)
		sess, err := f.service.CreateSession(ctx, f.subject, "Bot recovery", model.ChatSessionUpdate{BotID: &botID})
		if err != nil {
			t.Fatal(err)
		}
		exec, err := f.service.Start(ctx, f.subject, model.SessionRef{SessionID: sess.ID}, model.OutboxContentItem{Type: base.MessageTypeText, Content: "Write a note"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		f.wait(t, exec)
		msg, err := store.ChatMessage(ctx, sess.ID, exec.MessageID)
		if err != nil || msg.Status != model.MessageStatusSucceeded {
			t.Fatalf("bot chat turn failed: msg=%+v err=%v", msg, err)
		}
		note, err := f.library.Read(chatWorkspaceContext(t), model.WorkspaceTarget{Path: "/notes/bot.md"})
		if err != nil || note.Node.Content != "recovered" {
			t.Fatalf("expected bot recovery write to persist /notes/bot.md, got %+v err=%v", note, err)
		}
	})
}

func TestApprovalDispatchPanicSettlesUncertainAndResumesWithoutRedispatch(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		var step atomic.Int32
		var seenUncertain atomic.Bool
		var env *approvalProbeEnv
		env = newApprovalProbeEnv(t, store, h, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			n := step.Add(1)
			if n == 1 {
				return toolCallsResponse(channelCatalogCall("react_1", string(env.ch.ID), "react", `{"op":"add","emoji":"thumbsup"}`)), nil
			}
			for _, m := range req.Messages {
				if m.Role == llm.RoleTool && strings.Contains(m.Text(), `"status":"uncertain"`) {
					seenUncertain.Store(true)
				}
			}
			return llm.Response{Status: "completed", Text: "Execution outcome was uncertain.", Message: llm.TextMessage(llm.RoleAssistant, "Execution outcome was uncertain.")}, nil
		}, func(context.Context, model.ToolInvocation) (jsontext.Value, error) {
			panic("boom inside channel driver")
		})
		run := env.f.send(t, "React to message")
		env.f.wait(t, run)

		cards, err := env.f.service.Approvals(ctx, env.f.subject, env.f.ref.SessionID)
		if err != nil || len(cards) != 1 || cards[0].Status != agentmodel.DeferredStatePending {
			t.Fatalf("approvals = %+v err=%v", cards, err)
		}
		decided, err := env.f.service.DecideApproval(ctx, env.f.subject, env.f.ref.SessionID, cards[0].ID, model.ChatApprovalDecisionInput{
			Decision:  agentmodel.DeferredDecisionApproveOnce,
			RequestID: "req_panic_1",
		})
		if err != nil {
			t.Fatalf("DecideApproval panicked or returned error: %v", err)
		}
		if decided.Status != agentmodel.DeferredStateAnswered {
			t.Fatalf("expected approval to leave dispatching and settle answered, got %+v", decided)
		}
		if !strings.Contains(string(decided.Result), `"status":"uncertain"`) {
			t.Fatalf("expected uncertain result after panic, got %s", decided.Result)
		}
		if env.channels.callCount() != 1 {
			t.Fatalf("expected exactly 1 dispatch, got %d", env.channels.callCount())
		}
		row, err := env.f.agents.Store().Entry(ctx, cards[0].ID)
		if err != nil {
			t.Fatal(err)
		}
		d, err := row.Deferred.Decode[agentmodel.Deferred]()
		if err != nil {
			t.Fatal(err)
		}
		if err := env.f.service.Wait(ctx, run.AgentSessionID, d.ResumeEntryID); err != nil {
			t.Fatal(err)
		}
		if !seenUncertain.Load() {
			t.Fatal("resumed model did not see uncertain approval receipt")
		}
		resumed, err := env.f.service.ResumeApproval(ctx, env.f.subject, env.f.ref.SessionID, cards[0].ID)
		if err != nil || resumed.Status != agentmodel.DeferredStateAnswered || env.channels.callCount() != 1 {
			t.Fatalf("ResumeApproval idempotency failed: card=%+v calls=%d err=%v", resumed, env.channels.callCount(), err)
		}
	})
}

func TestResumeApprovalRetriesFailedContinuation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		var step atomic.Int32
		var env *approvalProbeEnv
		env = newApprovalProbeEnv(t, store, h, func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			if step.Add(1) == 1 {
				return toolCallsResponse(channelCatalogCall("react_retry", string(env.ch.ID), "react", `{"op":"add","emoji":"ok"}`)), nil
			}
			return llm.Response{Status: "completed", Text: "Resumed after retry.", Message: llm.TextMessage(llm.RoleAssistant, "Resumed after retry.")}, nil
		}, nil)
		run := env.f.send(t, "React")
		env.f.wait(t, run)

		cards, err := env.f.service.Approvals(ctx, env.f.subject, env.f.ref.SessionID)
		if err != nil || len(cards) != 1 {
			t.Fatalf("approvals = %+v err=%v", cards, err)
		}
		origSettings := env.f.service.settings
		env.channels.callFn = func(context.Context, model.ToolInvocation) (jsontext.Value, error) {
			env.f.service.settings = turnSettings{`{invalid-json`}
			return jsontext.Value(`{"ok":true}`), nil
		}
		decided, err := env.f.service.DecideApproval(ctx, env.f.subject, env.f.ref.SessionID, cards[0].ID, model.ChatApprovalDecisionInput{
			Decision:  agentmodel.DeferredDecisionApproveOnce,
			RequestID: "req_resume_1",
		})
		if err != nil {
			t.Fatalf("DecideApproval: %v", err)
		}
		if !decided.CanResume || decided.ResumeError == "" {
			t.Fatalf("expected CanResume=true and non-empty ResumeError, got %+v", decided)
		}
		env.f.service.settings = origSettings
		retried, err := env.f.service.ResumeApproval(ctx, env.f.subject, env.f.ref.SessionID, cards[0].ID)
		if err != nil {
			t.Fatalf("ResumeApproval: %v", err)
		}
		if retried.CanResume || retried.ResumeError != "" {
			t.Fatalf("expected ResumeApproval to clear CanResume and ResumeError, got %+v", retried)
		}
		if env.channels.callCount() != 1 {
			t.Fatalf("ResumeApproval must not re-dispatch tool, got %d calls", env.channels.callCount())
		}
		row, err := env.f.agents.Store().Entry(ctx, cards[0].ID)
		if err != nil {
			t.Fatal(err)
		}
		d, _ := row.Deferred.Decode[agentmodel.Deferred]()
		if err := env.f.service.Wait(ctx, run.AgentSessionID, d.ResumeEntryID); err != nil {
			t.Fatal(err)
		}
	})
}

func TestPerMessagePermissionModeOverridesConfigAndPersistsThroughApproval(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		var step atomic.Int32
		var seenDenied atomic.Bool
		f := newTurnFixture(t, store, h, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			n := step.Add(1)
			if n == 1 {
				return toolCallsResponse(catalogCall("w1", "doc.write", jsontext.Value(`{"path":"/notes/ro.md","content":"blocked"}`))), nil
			}
			for _, m := range req.Messages {
				if m.Role == llm.RoleTool && m.IsError && strings.Contains(strings.ToLower(m.Text()), "read_only") {
					seenDenied.Store(true)
				}
			}
			return llm.Response{Status: "completed", Text: "Blocked by read_only.", Message: llm.TextMessage(llm.RoleAssistant, "Blocked by read_only.")}, nil
		})
		f.service.settings = turnSettings{`{"permissionMode":"standard","maxSteps":4}`}
		exec, err := f.service.Start(ctx, f.subject, f.ref, model.OutboxContentItem{Type: base.MessageTypeText, Content: "Try write"}, nil, WithPermissionMode(model.ChatPermissionReadOnly))
		if err != nil {
			t.Fatal(err)
		}
		f.wait(t, exec)
		if !seenDenied.Load() {
			t.Fatal("expected per-message read_only to block doc.write while global config is standard")
		}
		cfg, err := f.service.Config(ctx)
		if err != nil || cfg.PermissionMode != model.ChatPermissionStandard {
			t.Fatalf("global ChatConfig must remain standard, got %+v err=%v", cfg, err)
		}

		var step2 atomic.Int32
		var env *approvalProbeEnv
		env = newApprovalProbeEnv(t, store, h, func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			if step2.Add(1) == 1 {
				return toolCallsResponse(channelCatalogCall("react_std", string(env.ch.ID), "react", `{"op":"add","emoji":"star"}`)), nil
			}
			return llm.Response{Status: "completed", Text: "Done.", Message: llm.TextMessage(llm.RoleAssistant, "Done.")}, nil
		}, nil)
		run2, err := env.f.service.Start(ctx, env.f.subject, env.f.ref, model.OutboxContentItem{Type: base.MessageTypeText, Content: "React under standard"}, nil, WithPermissionMode(model.ChatPermissionStandard))
		if err != nil {
			t.Fatal(err)
		}
		env.f.wait(t, run2)
		env.f.service.settings = turnSettings{`{"permissionMode":"read_only","maxSteps":4}`}
		cards, err := env.f.service.Approvals(ctx, env.f.subject, env.f.ref.SessionID)
		if err != nil || len(cards) != 1 {
			t.Fatalf("approvals = %+v err=%v", cards, err)
		}
		decided, err := env.f.service.DecideApproval(ctx, env.f.subject, env.f.ref.SessionID, cards[0].ID, model.ChatApprovalDecisionInput{
			Decision:  agentmodel.DeferredDecisionApproveOnce,
			RequestID: "req_perm_bound_1",
		})
		if err != nil || decided.Status != agentmodel.DeferredStateAnswered {
			t.Fatalf("expected approval bound to standard mode to succeed despite global read_only, got card=%+v err=%v", decided, err)
		}
		row, _ := env.f.agents.Store().Entry(ctx, cards[0].ID)
		d, _ := row.Deferred.Decode[agentmodel.Deferred]()
		if err := env.f.service.Wait(ctx, run2.AgentSessionID, d.ResumeEntryID); err != nil {
			t.Fatal(err)
		}
		resumedInput, err := env.f.agents.Store().Entry(ctx, d.ResumeEntryID)
		if err != nil {
			t.Fatal(err)
		}
		resumedMode, err := env.f.service.deferredPermissionMode(ctx, agentmodel.Entry{InputEntryID: resumedInput.ID})
		if err != nil || resumedMode != model.ChatPermissionStandard {
			t.Fatalf("resumed turn lost bound permissionMode: got %q err=%v", resumedMode, err)
		}
	})
}

func TestApprovalUnboundPermissionRevalidatesDynamicallyOnDispatch(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		var step atomic.Int32
		var env *approvalProbeEnv
		env = newApprovalProbeEnv(t, store, h, func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			if step.Add(1) == 1 {
				return toolCallsResponse(channelCatalogCall("react_dyn", string(env.ch.ID), "react", `{"op":"add","emoji":"wave"}`)), nil
			}
			return llm.Response{Status: "completed", Text: "Blocked dynamically.", Message: llm.TextMessage(llm.RoleAssistant, "Blocked dynamically.")}, nil
		}, nil)
		env.f.service.settings = setting.New(store)

		run, err := env.f.service.Start(ctx, env.f.subject, env.f.ref, model.OutboxContentItem{Type: base.MessageTypeText, Content: "React without explicit permissionMode"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		env.f.wait(t, run)

		cards, err := env.f.service.Approvals(ctx, env.f.subject, env.f.ref.SessionID)
		if err != nil || len(cards) != 1 {
			t.Fatalf("approvals = %+v err=%v", cards, err)
		}
		paused := make(chan struct{})
		release := make(chan struct{})
		var searchCount atomic.Int32
		env.channels.mu.Lock()
		env.channels.searchFn = func(_ context.Context, _ base.ChannelID, name string) {
			if name == "react" && searchCount.Add(1) == 2 {
				close(paused)
				<-release
			}
		}
		env.channels.mu.Unlock()
		type decideResult struct {
			card model.ChatApproval
			err  error
		}
		done := make(chan decideResult, 1)
		go func() {
			card, dErr := env.f.service.DecideApproval(ctx, env.f.subject, env.f.ref.SessionID, cards[0].ID, model.ChatApprovalDecisionInput{
				Decision:  agentmodel.DeferredDecisionApproveOnce,
				RequestID: "req_dyn_ro",
			})
			done <- decideResult{card: card, err: dErr}
		}()
		<-paused
		ro := model.ChatPermissionReadOnly
		if _, err := env.f.service.UpdateConfig(ctx, env.f.subject, model.ChatChanges{PermissionMode: &ro}); err != nil {
			close(release)
			t.Fatal(err)
		}
		close(release)
		res := <-done
		if res.err != nil {
			t.Fatalf("DecideApproval err=%v", res.err)
		}
		if env.channels.callCount() != 0 || !strings.Contains(string(res.card.Result), `"status":"error"`) {
			t.Fatalf("unbound approval must re-check global read_only before dispatch: calls=%d card=%+v", env.channels.callCount(), res.card)
		}
	})
}

func TestPostDispatchEmpty503RunnerWarningAndApprovalUncertain(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()

		var runnerStep atomic.Int32
		var seenToolMsg llm.Message
		var fullEnv *approvalProbeEnv
		fullEnv = newApprovalProbeEnv(t, store, h, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			if runnerStep.Add(1) == 1 {
				return toolCallsResponse(channelCatalogCall("react_503_full", string(fullEnv.ch.ID), "react", `{"op":"add","emoji":"fire"}`)), nil
			}
			seenToolMsg = req.Messages[len(req.Messages)-1]
			return llm.Response{Status: "completed", Text: "Noted 503 after dispatch.", Message: llm.TextMessage(llm.RoleAssistant, "Noted 503 after dispatch.")}, nil
		}, func(context.Context, model.ToolInvocation) (jsontext.Value, error) {
			return nil, errors.ErrUnavailable.New("")
		})
		runFull, err := fullEnv.f.service.Start(ctx, fullEnv.f.subject, fullEnv.f.ref, model.OutboxContentItem{Type: base.MessageTypeText, Content: "React full_access"}, nil, WithPermissionMode(model.ChatPermissionFullAccess))
		if err != nil {
			t.Fatal(err)
		}
		fullEnv.f.wait(t, runFull)
		if fullEnv.channels.callCount() != 1 || runnerStep.Load() != 2 {
			t.Fatalf("full_access 503 counts: calls=%d steps=%d", fullEnv.channels.callCount(), runnerStep.Load())
		}
		if !seenToolMsg.IsError || !strings.HasPrefix(seenToolMsg.Text(), "Note: this tool failed after execution started and side effects may have occurred;") {
			t.Fatalf("full_access 503 missing IsError or prepended write warning: %+v", seenToolMsg)
		}
		fullMsg, err := fullEnv.store.ChatMessage(ctx, fullEnv.f.ref.SessionID, runFull.MessageID)
		if err != nil || fullMsg.Status != model.MessageStatusSucceeded {
			t.Fatalf("full_access 503 turn = %+v err=%v", fullMsg, err)
		}

		var approvalStep atomic.Int32
		var seenUncertain atomic.Bool
		var stdEnv *approvalProbeEnv
		stdEnv = newApprovalProbeEnv(t, store, h, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			if approvalStep.Add(1) == 1 {
				return toolCallsResponse(channelCatalogCall("react_503_std", string(stdEnv.ch.ID), "react", `{"op":"add","emoji":"fire"}`)), nil
			}
			for _, m := range req.Messages {
				if m.Role == llm.RoleTool && strings.Contains(m.Text(), `"status":"uncertain"`) {
					seenUncertain.Store(true)
				}
			}
			return llm.Response{Status: "completed", Text: "Uncertain 503.", Message: llm.TextMessage(llm.RoleAssistant, "Uncertain 503.")}, nil
		}, func(context.Context, model.ToolInvocation) (jsontext.Value, error) {
			return nil, errors.ErrUnavailable.New("")
		})
		runStd, err := stdEnv.f.service.Start(ctx, stdEnv.f.subject, stdEnv.f.ref, model.OutboxContentItem{Type: base.MessageTypeText, Content: "React standard"}, nil, WithPermissionMode(model.ChatPermissionStandard))
		if err != nil {
			t.Fatal(err)
		}
		stdEnv.f.wait(t, runStd)
		cards, err := stdEnv.f.service.Approvals(ctx, stdEnv.f.subject, stdEnv.f.ref.SessionID)
		if err != nil || len(cards) != 1 {
			t.Fatalf("approvals = %+v err=%v", cards, err)
		}
		decided, err := stdEnv.f.service.DecideApproval(ctx, stdEnv.f.subject, stdEnv.f.ref.SessionID, cards[0].ID, model.ChatApprovalDecisionInput{
			Decision:  agentmodel.DeferredDecisionApproveOnce,
			RequestID: "req_503_std_1",
		})
		if err != nil || decided.Status != agentmodel.DeferredStateAnswered || !strings.Contains(string(decided.Result), `"status":"uncertain"`) {
			t.Fatalf("standard approval 503 must settle answered/uncertain: card=%+v err=%v", decided, err)
		}
		row, _ := stdEnv.f.agents.Store().Entry(ctx, cards[0].ID)
		d, _ := row.Deferred.Decode[agentmodel.Deferred]()
		if err := stdEnv.f.service.Wait(ctx, runStd.AgentSessionID, d.ResumeEntryID); err != nil {
			t.Fatal(err)
		}
		if stdEnv.channels.callCount() != 1 || approvalStep.Load() != 2 || !seenUncertain.Load() {
			t.Fatalf("standard 503 counts: calls=%d steps=%d seenUncertain=%v", stdEnv.channels.callCount(), approvalStep.Load(), seenUncertain.Load())
		}
	})
}

func TestLiveDeltasBlockTypeAndOrderedToolSummary(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		started := make(chan struct{})
		release := make(chan struct{})
		step := 0
		f := newTurnFixture(t, store, h, func(_ context.Context, _ llm.Request, emit func(llm.Event) error) (llm.Response, error) {
			step++
			if step == 1 {
				_ = emit(llm.Event{Type: llm.EventReasoningDelta, Kind: llm.PartReasoning, Index: 0, Delta: "thinking live..."})
				_ = emit(llm.Event{Type: llm.EventTextDelta, Kind: llm.PartText, Index: 1, Delta: "draft live..."})
				close(started)
				<-release
				c1 := catalogCall("bad1", "doc.read", jsontext.Value(`{"path":"/missing.md"}`))
				c2 := catalogCall("ok1", "doc.write", jsontext.Value(`{"path":"/ok.md","content":"hi"}`))
				c3 := catalogCall("ok2", "doc.read", jsontext.Value(`{"path":"/ok.md"}`))
				return llm.Response{
					Status:    "completed",
					ToolCalls: []llm.ToolCall{c1, c2, c3},
					Message: llm.Message{Role: llm.RoleAssistant, Parts: []llm.Part{
						{Type: llm.PartReasoning, Text: "thinking live..."},
						{Type: llm.PartText, Text: "draft live..."},
						{Type: llm.PartToolCall, ToolCall: &c1},
						{Type: llm.PartToolCall, ToolCall: &c2},
						{Type: llm.PartToolCall, ToolCall: &c3},
					}},
				}, nil
			}
			return llm.Response{Status: "completed", Text: "Final reply", Message: llm.TextMessage(llm.RoleAssistant, "Final reply")}, nil
		})
		f.service.settings = turnSettings{`{"permissionMode":"standard","maxSteps":4}`}

		var mu sync.Mutex
		var deltaEvents []model.ChatEvent
		exec, err := f.service.Start(ctx, f.subject, f.ref, model.OutboxContentItem{Type: base.MessageTypeText, Content: "Check files"}, func(ev model.ChatEvent) {
			if ev.Type == "submessage.delta" {
				mu.Lock()
				deltaEvents = append(deltaEvents, ev)
				mu.Unlock()
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		<-started
		livePage, err := f.service.Submessages(ctx, model.SubmessageQuery{SessionID: f.ref.SessionID, MessageID: exec.MessageID, Limit: 20})
		if err != nil {
			t.Fatal(err)
		}
		var sawLiveReasoning, sawLiveText bool
		for _, item := range livePage.Items {
			if item.Type == model.SubmessageTypeReasoning && item.Content == "thinking live..." {
				sawLiveReasoning = true
			}
			if item.Type == model.SubmessageTypeText && item.Content == "draft live..." {
				sawLiveText = true
			}
		}
		close(release)
		f.wait(t, exec)

		if !sawLiveReasoning || !sawLiveText {
			t.Fatalf("liveDeltas missing during running turn: reasoning=%v text=%v items=%+v", sawLiveReasoning, sawLiveText, livePage.Items)
		}
		mu.Lock()
		var gotReasoningType, gotTextType bool
		for _, ev := range deltaEvents {
			if ev.BlockType == model.SubmessageTypeReasoning && ev.Delta == "thinking live..." {
				gotReasoningType = true
			}
			if ev.BlockType == model.SubmessageTypeText && ev.Delta == "draft live..." {
				gotTextType = true
			}
		}
		mu.Unlock()
		if !gotReasoningType || !gotTextType {
			t.Fatalf("submessage.delta missing blockType: reasoning=%v text=%v events=%+v", gotReasoningType, gotTextType, deltaEvents)
		}

		finalMsg, err := f.service.Message(ctx, f.ref.SessionID, exec.MessageID)
		if err != nil {
			t.Fatal(err)
		}
		data, err := finalMsg.Payload.Decode[model.BuiltinMessageData]()
		if err != nil || data.ToolSummary == nil {
			t.Fatalf("missing toolSummary: payload=%s err=%v", finalMsg.Payload.Bytes(), err)
		}
		if data.ToolSummary.TotalTools != 3 || data.ToolSummary.FailedTools != 1 {
			t.Fatalf("toolSummary counts = %+v, want total=3 failed=1", data.ToolSummary)
		}
		if len(data.ToolSummary.Items) != 2 ||
			data.ToolSummary.Items[0].Name != "doc.read" || data.ToolSummary.Items[0].Kind != "read" || data.ToolSummary.Items[0].Count != 2 || data.ToolSummary.Items[0].Failed != 1 ||
			data.ToolSummary.Items[1].Name != "doc.write" || data.ToolSummary.Items[1].Kind != "edit" || data.ToolSummary.Items[1].Count != 1 {
			t.Fatalf("unexpected ordered toolSummary items: %+v", data.ToolSummary.Items)
		}
		if data.Turn == nil || data.Turn.Stats == nil || data.Turn.Stats.Kinds["read"] != 2 || data.Turn.Stats.Kinds["edit"] != 1 {
			t.Fatalf("turn.stats.kinds mismatch: %+v", data.Turn)
		}
	})
}

func TestToolSummaryBuiltinChannelReadVsCommandAndExtension(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		var step atomic.Int32
		var env *approvalProbeEnv
		env = newApprovalProbeEnv(t, store, h, func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			if step.Add(1) == 1 {
				return toolCallsResponse(
					catalogCall("ch_list", "channel.list", `{}`),
					channelCatalogCall("ch_ext", string(env.ch.ID), "react", `{"op":"add","emoji":"fire"}`),
				), nil
			}
			return llm.Response{Status: "completed", Text: "Done.", Message: llm.TextMessage(llm.RoleAssistant, "Done.")}, nil
		}, func(context.Context, model.ToolInvocation) (jsontext.Value, error) {
			return jsontext.Value(`{"ok":true}`), nil
		})
		if err := env.f.service.tools.Register(agenttool.Entry{
			Definition: agenttool.ToolDefinition{ID: "channel.list", Name: "List connected accounts", ReadOnly: true, TimeoutSeconds: 15, InputSchema: jsontext.Value(`{"type":"object"}`)},
			Execute: func(context.Context, agenttool.ResolvedTool, jsontext.Value) (string, error) {
				return `{"items":[]}`, nil
			},
		}); err != nil {
			t.Fatalf("register channel.list: %v", err)
		}
		if err := env.f.service.tools.Register(agenttool.Entry{
			Definition: agenttool.ToolDefinition{ID: "channel.session_act", Name: "Session action", ReadOnly: false, TimeoutSeconds: 15, InputSchema: jsontext.Value(`{"type":"object"}`)},
			Execute: func(context.Context, agenttool.ResolvedTool, jsontext.Value) (string, error) {
				return `{"ok":true}`, nil
			},
		}); err != nil {
			t.Fatalf("register channel.session_act: %v", err)
		}
		run, err := env.f.service.Start(ctx, env.f.subject, env.f.ref, model.OutboxContentItem{Type: base.MessageTypeText, Content: "List channels and react"}, nil, WithPermissionMode(model.ChatPermissionFullAccess))
		if err != nil {
			t.Fatal(err)
		}
		env.f.wait(t, run)

		msg, err := env.f.service.Message(ctx, env.f.ref.SessionID, run.MessageID)
		if err != nil {
			t.Fatal(err)
		}
		data, err := msg.Payload.Decode[model.BuiltinMessageData]()
		if err != nil || data.ToolSummary == nil {
			t.Fatalf("missing toolSummary: payload=%s err=%v", msg.Payload.Bytes(), err)
		}
		if len(data.ToolSummary.Items) != 2 {
			t.Fatalf("unexpected toolSummary items: %+v", data.ToolSummary.Items)
		}
		if data.ToolSummary.Items[0].Name != "channel.list" || data.ToolSummary.Items[0].Kind != "read" {
			t.Fatalf("channel.list summary = %+v, want kind=read", data.ToolSummary.Items[0])
		}
		extName := "channel." + string(env.ch.ID) + ".react"
		if data.ToolSummary.Items[1].Name != extName || data.ToolSummary.Items[1].Kind != "command" {
			t.Fatalf("channel extension summary = %+v, want name=%s kind=command", data.ToolSummary.Items[1], extName)
		}
		if data.Turn == nil || data.Turn.Stats == nil || data.Turn.Stats.Kinds["read"] != 1 || data.Turn.Stats.Kinds["command"] != 1 {
			t.Fatalf("turn.stats.kinds = %+v, want read=1 command=1", data.Turn)
		}
		if got := env.f.service.toolKindByName(ctx, "channel.session_act"); got != "command" {
			t.Fatalf("toolKindByName(channel.session_act) = %q, want command", got)
		}
	})
}

func TestListSessionsBotAndGeneralFilter(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		f := newTurnFixture(t, store, h, nil)
		botA := model.Bot{ID: base.NewBotID(), Slug: "bot-a", Name: "Bot A", Enabled: true}
		botB := model.Bot{ID: base.NewBotID(), Slug: "bot-b", Name: "Bot B", Enabled: true}
		if err := store.CreateBot(ctx, &botA); err != nil {
			t.Fatal(err)
		}
		if err := store.CreateBot(ctx, &botB); err != nil {
			t.Fatal(err)
		}
		idA, idB := string(botA.ID), string(botB.ID)
		genSess, err := f.service.CreateSession(ctx, f.subject, "General Chat")
		if err != nil {
			t.Fatal(err)
		}
		botASess, err := f.service.CreateSession(ctx, f.subject, "Bot A Chat", model.ChatSessionUpdate{BotID: &idA})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.service.CreateSession(ctx, f.subject, "Bot B Chat", model.ChatSessionUpdate{BotID: &idB}); err != nil {
			t.Fatal(err)
		}

		genPage, err := f.service.ListSessions(ctx, "", "", "", "", true, 100)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range genPage.Items {
			if item.BotID != "" {
				t.Fatalf("general=true returned bot session: %+v", item)
			}
		}
		var foundGen bool
		for _, item := range genPage.Items {
			if item.ID == genSess.ID {
				foundGen = true
			}
		}
		if !foundGen {
			t.Fatalf("general=true missed general session %s", genSess.ID)
		}

		botAPage, err := f.service.ListSessions(ctx, "", "", "", idA, false, 100)
		if err != nil || len(botAPage.Items) != 1 || botAPage.Items[0].ID != botASess.ID {
			t.Fatalf("botID filter = %+v err=%v", botAPage.Items, err)
		}

		if _, err := f.service.ListSessions(ctx, "", "", "", idA, true, 100); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("botID+general should return ErrInvalidArgument, got %v", err)
		}
	})
}

func TestTurnSidecarTitleSuggestionCASAndEvents(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		capEvents := newCaptureEvents()
		f := newTurnFixture(t, store, h, func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			return llm.Response{Status: "completed", Text: "Here is the summary.", Message: llm.TextMessage(llm.RoleAssistant, "Here is the summary.")}, nil
		})
		f.service.events = capEvents
		f.service.settings = turnSettings{`{"maxSteps":2}`}

		unnamed, err := f.service.CreateSession(ctx, f.subject, "")
		if err != nil {
			t.Fatal(err)
		}
		if err := h.Write().WithContext(ctx).Model(&model.ChatSession{}).Where("id = ?", unnamed.ID).Update("payload", sqltype.JSON{}).Error; err != nil {
			t.Fatal(err)
		}
		var gotIn TurnSidecarInput
		f.service.SetTurnSidecar(func(_ context.Context, in TurnSidecarInput) (TurnSidecarOutput, error) {
			gotIn = in
			return TurnSidecarOutput{
				Title:      `  "AI 项目总结。"  `,
				Suggestion: `  "帮我导出成表格。"  `,
			}, nil
		})
		exec, err := f.service.Start(ctx, f.subject, model.SessionRef{SessionID: unnamed.ID}, model.OutboxContentItem{Type: base.MessageTypeText, Content: "请总结一下这个项目的最新进展"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		f.wait(t, exec)
		ev := capEvents.waitSessionUpdated(t)
		if ev.ChatSessionID != unnamed.ID {
			t.Fatalf("event ChatSessionID = %q, want %q", ev.ChatSessionID, unnamed.ID)
		}
		if !gotIn.NeedTitle || gotIn.UserText != "请总结一下这个项目的最新进展" || gotIn.AssistantText != "Here is the summary." {
			t.Fatalf("unexpected sidecar input: %+v", gotIn)
		}
		updatedSess, err := f.service.Session(ctx, unnamed.ID)
		if err != nil {
			t.Fatal(err)
		}
		if updatedSess.Name != "AI 项目总结" {
			t.Fatalf("AI title = %q, want %q", updatedSess.Name, "AI 项目总结")
		}
		sug := updatedSess.Suggestion()
		if sug == nil || sug.Text != "帮我导出成表格" || sug.MessageID != exec.MessageID {
			t.Fatalf("suggestion = %+v, want text=帮我导出成表格 messageID=%s", sug, exec.MessageID)
		}
		var secondNeedTitle bool
		f.service.SetTurnSidecar(func(_ context.Context, in TurnSidecarInput) (TurnSidecarOutput, error) {
			secondNeedTitle = in.NeedTitle
			return TurnSidecarOutput{Title: "Should Ignore", Suggestion: "继续深入分析"}, nil
		})
		exec2, err := f.service.Start(ctx, f.subject, model.SessionRef{SessionID: unnamed.ID}, model.OutboxContentItem{Type: base.MessageTypeText, Content: "继续"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		f.wait(t, exec2)
		capEvents.waitSessionUpdated(t)
		if secondNeedTitle {
			t.Fatal("second turn should have NeedTitle=false")
		}
		afterSecond, _ := f.service.Session(ctx, unnamed.ID)
		if afterSecond.Name != "AI 项目总结" {
			t.Fatalf("second turn overwrote title: %q", afterSecond.Name)
		}

		raced, err := f.service.CreateSession(ctx, f.subject, "")
		if err != nil {
			t.Fatal(err)
		}
		sidecarEntered := make(chan struct{})
		sidecarRelease := make(chan struct{})
		f.service.SetTurnSidecar(func(_ context.Context, in TurnSidecarInput) (TurnSidecarOutput, error) {
			close(sidecarEntered)
			<-sidecarRelease
			return TurnSidecarOutput{Title: "AI 抢写标题", Suggestion: "下一步行动"}, nil
		})
		execRace, err := f.service.Start(ctx, f.subject, model.SessionRef{SessionID: raced.ID}, model.OutboxContentItem{Type: base.MessageTypeText, Content: "竞态测试消息"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		f.wait(t, execRace)
		<-sidecarEntered
		manual := "我的手动标题"
		if _, err := f.service.UpdateSession(ctx, f.subject, raced.ID, model.ChatSessionUpdate{Name: &manual}); err != nil {
			t.Fatal(err)
		}
		renameEv := capEvents.waitSessionUpdated(t)
		if !strings.Contains(string(renameEv.Data), manual) {
			t.Fatalf("manual rename did not publish session.updated: %s", renameEv.Data)
		}
		close(sidecarRelease)
		sugEv := capEvents.waitSessionUpdated(t)
		if !strings.Contains(string(sugEv.Data), "下一步行动") {
			t.Fatalf("sidecar suggestion event missing: %s", sugEv.Data)
		}
		racedAfter, _ := f.service.Session(ctx, raced.ID)
		if racedAfter.Name != manual {
			t.Fatalf("sidecar overwrote manual rename: got %q, want %q", racedAfter.Name, manual)
		}
		if racedAfter.Suggestion() == nil || racedAfter.Suggestion().Text != "下一步行动" {
			t.Fatalf("suggestion missing after manual rename: %+v", racedAfter.Suggestion())
		}

		preNamed, err := f.service.CreateSession(ctx, f.subject, "完全同名会话")
		if err != nil {
			t.Fatal(err)
		}
		var preNamedNeedTitle bool
		f.service.SetTurnSidecar(func(_ context.Context, in TurnSidecarInput) (TurnSidecarOutput, error) {
			preNamedNeedTitle = in.NeedTitle
			return TurnSidecarOutput{Title: "绝不覆盖", Suggestion: "查看详情"}, nil
		})
		execPre, err := f.service.Start(ctx, f.subject, model.SessionRef{SessionID: preNamed.ID}, model.OutboxContentItem{Type: base.MessageTypeText, Content: "完全同名会话"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		f.wait(t, execPre)
		capEvents.waitSessionUpdated(t)
		if preNamedNeedTitle {
			t.Fatal("pre-named session must not set NeedTitle=true")
		}
		preAfter, _ := f.service.Session(ctx, preNamed.ID)
		if preAfter.Name != "完全同名会话" {
			t.Fatalf("pre-named session title changed: %q", preAfter.Name)
		}

		retrySess, err := f.service.CreateSession(ctx, f.subject, "")
		if err != nil {
			t.Fatal(err)
		}
		failDone := make(chan struct{})
		f.service.SetTurnSidecar(func(context.Context, TurnSidecarInput) (TurnSidecarOutput, error) {
			defer close(failDone)
			return TurnSidecarOutput{}, errors.ErrUpstream.New("sidecar failure")
		})
		execFail, err := f.service.Start(ctx, f.subject, model.SessionRef{SessionID: retrySess.ID}, model.OutboxContentItem{Type: base.MessageTypeText, Content: "首次失败重试测试"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		f.wait(t, execFail)
		<-failDone
		var retryNeedTitle bool
		f.service.SetTurnSidecar(func(_ context.Context, in TurnSidecarInput) (TurnSidecarOutput, error) {
			retryNeedTitle = in.NeedTitle
			return TurnSidecarOutput{Title: "重试成功标题", Suggestion: "继续"}, nil
		})
		execRetry, err := f.service.Start(ctx, f.subject, model.SessionRef{SessionID: retrySess.ID}, model.OutboxContentItem{Type: base.MessageTypeText, Content: "再来一次"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		f.wait(t, execRetry)
		capEvents.waitSessionUpdated(t)
		if !retryNeedTitle {
			t.Fatal("expected failed sidecar to retain autoTitle for next succeeded turn")
		}
		retryAfter, _ := f.service.Session(ctx, retrySess.ID)
		if retryAfter.Name != "重试成功标题" {
			t.Fatalf("retry title = %q, want 重试成功标题", retryAfter.Name)
		}

		revoked, err := f.service.CreateSession(ctx, f.subject, "")
		if err != nil {
			t.Fatal(err)
		}
		revokedEntered := make(chan struct{})
		revokedRelease := make(chan struct{})
		f.service.SetTurnSidecar(func(_ context.Context, in TurnSidecarInput) (TurnSidecarOutput, error) {
			if !in.NeedTitle {
				t.Error("expected NeedTitle=true on initial unnamed turn")
			}
			close(revokedEntered)
			<-revokedRelease
			return TurnSidecarOutput{Title: "AI 覆盖失败测试", Suggestion: "继续查看"}, nil
		})
		execRevoked, err := f.service.Start(ctx, f.subject, model.SessionRef{SessionID: revoked.ID}, model.OutboxContentItem{Type: base.MessageTypeText, Content: "placeholder"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		f.wait(t, execRevoked)
		<-revokedEntered
		chosen := "chosen"
		if _, err := f.service.UpdateSession(ctx, f.subject, revoked.ID, model.ChatSessionUpdate{Name: &chosen}); err != nil {
			t.Fatal(err)
		}
		capEvents.waitSessionUpdated(t)
		backToSame := "placeholder"
		if _, err := f.service.UpdateSession(ctx, f.subject, revoked.ID, model.ChatSessionUpdate{Name: &backToSame}); err != nil {
			t.Fatal(err)
		}
		capEvents.waitSessionUpdated(t)
		close(revokedRelease)
		revokedEv := capEvents.waitSessionUpdated(t)
		if !strings.Contains(string(revokedEv.Data), `"name":"placeholder"`) || !strings.Contains(string(revokedEv.Data), "继续查看") {
			t.Fatalf("in-flight sidecar overwrote manually reverted title or dropped suggestion: %s", revokedEv.Data)
		}
		revokedAfter, _ := f.service.Session(ctx, revoked.ID)
		if revokedAfter.Name != "placeholder" {
			t.Fatalf("revoked title = %q, want placeholder", revokedAfter.Name)
		}
		if revokedAfter.Suggestion() == nil || revokedAfter.Suggestion().Text != "继续查看" {
			t.Fatalf("suggestion missing after revoked title: %+v", revokedAfter.Suggestion())
		}
	})
}

func TestToolSubmessageDurationProjected(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		step := 0
		f := newTurnFixture(t, store, h, func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			step++
			if step == 1 {
				return toolCallsResponse(catalogCall("w_dur", "doc.write", jsontext.Value(`{"path":"/notes/dur.md","content":"hello"}`))), nil
			}
			return llm.Response{Status: "completed", Text: "done", Message: llm.TextMessage(llm.RoleAssistant, "done")}, nil
		})
		f.service.settings = turnSettings{`{"permissionMode":"standard","maxSteps":4}`}
		exec, err := f.service.Start(ctx, f.subject, f.ref, model.OutboxContentItem{Type: base.MessageTypeText, Content: "write note"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		f.wait(t, exec)
		page, err := f.service.Submessages(ctx, model.SubmessageQuery{SessionID: f.ref.SessionID, MessageID: exec.MessageID, Limit: 20})
		if err != nil {
			t.Fatal(err)
		}
		var foundTool bool
		for _, item := range page.Items {
			if item.Type != model.SubmessageTypeTool {
				continue
			}
			foundTool = true
			data, err := item.DecodeSubmessageData()
			if err != nil {
				t.Fatal(err)
			}
			if data.DurationMs <= 0 {
				t.Fatalf("expected positive durationMs on tool submessage %q, got %d", data.Name, data.DurationMs)
			}
		}
		if !foundTool {
			t.Fatal("expected at least one tool submessage")
		}
	})
}

func TestCatalogToolKindAndMetaToolExclusionAndCallCards(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		step := 0
		f := newTurnFixture(t, store, h, func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			step++
			switch step {
			case 1:
				return toolCallsResponse(
					llm.ToolCall{ID: "s1", Name: "search", Arguments: jsontext.Value(`{"query":"doc"}`)},
					catalogCall("w1", "doc.write", jsontext.Value(`{"path":"/notes/kind.md","content":"hello"}`)),
				), nil
			default:
				return llm.Response{Status: "completed", Text: "saved", Message: llm.TextMessage(llm.RoleAssistant, "saved")}, nil
			}
		})
		f.service.settings = turnSettings{`{"permissionMode":"standard","maxSteps":4}`}
		exec, err := f.service.Start(ctx, f.subject, f.ref, model.OutboxContentItem{Type: base.MessageTypeText, Content: "search and write"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		f.wait(t, exec)

		page, err := f.service.Submessages(ctx, model.SubmessageQuery{SessionID: f.ref.SessionID, MessageID: exec.MessageID, Limit: 20})
		if err != nil {
			t.Fatal(err)
		}
		var docKind string
		for _, item := range page.Items {
			if item.Type != model.SubmessageTypeTool {
				continue
			}
			data, err := item.DecodeSubmessageData()
			if err != nil {
				t.Fatal(err)
			}
			if data.Name == "doc.write" {
				docKind = data.Kind
			}
		}
		if docKind != "edit" {
			t.Fatalf("catalog-dispatched doc.write submessage kind = %q, want edit", docKind)
		}

		msg, err := store.ChatMessage(ctx, f.ref.SessionID, exec.MessageID)
		if err != nil {
			t.Fatal(err)
		}
		meta, err := msg.Payload.Decode[model.BuiltinMessageData]()
		if err != nil {
			t.Fatal(err)
		}
		if meta.ToolSummary == nil || meta.ToolSummary.TotalTools != 1 || len(meta.ToolSummary.Items) != 1 || meta.ToolSummary.Items[0].Name != "doc.write" {
			t.Fatalf("expected toolSummary to exclude search meta-tool and only keep doc.write, got %+v", meta.ToolSummary)
		}

		askOnlyData, _ := model.EncodeSubmessageData(model.SubmessageData{Name: "ask_user"})
		askOnlySummary := f.service.projectToolSummary(ctx, []model.Submessage{{Type: model.SubmessageTypeTool, Status: model.MessageStatusSucceeded, Data: askOnlyData}})
		if askOnlySummary == nil || askOnlySummary.TotalTools != 0 || len(askOnlySummary.Items) != 0 {
			t.Fatalf("expected non-nil empty toolSummary for ask_user-only turn, got %+v", askOnlySummary)
		}

		if _, ok := projectCallCard(model.Submessage{ID: "c1", Status: model.MessageStatusSucceeded}, model.SubmessageData{Name: "directory.search", Output: `{"items":[]}`}); ok {
			t.Fatal("directory.search should not be projected into callCards")
		}
		if _, ok := projectCallCard(model.Submessage{ID: "c2", Status: model.MessageStatusSucceeded}, model.SubmessageData{Name: "identity.get", Output: `{"kind":"group"}`}); ok {
			t.Fatal("identity.get should not be projected into callCards")
		}
		if _, ok := projectCallCard(model.Submessage{ID: "c3", Status: model.MessageStatusSucceeded}, model.SubmessageData{Name: "bot.save", Output: `{"id":"bot_1","name":"Helper"}`}); !ok {
			t.Fatal("bot.save should be projected into callCards")
		}
		if _, ok := projectCallCard(model.Submessage{ID: "c4", Status: model.MessageStatusSucceeded}, model.SubmessageData{Name: "automation.save", Output: `{"id":"task_1","name":"Auto"}`}); !ok {
			t.Fatal("automation.save should be projected into callCards")
		}
		if _, ok := projectCallCard(model.Submessage{ID: "c5", Status: model.MessageStatusSucceeded}, model.SubmessageData{Name: "analyze.summarize", Output: `{"runID":"run_1"}`}); !ok {
			t.Fatal("analyze.summarize should be projected into callCards")
		}
	})
}
