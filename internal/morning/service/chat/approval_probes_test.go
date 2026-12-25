package chat

import (
	"context"
	"encoding/json/jsontext"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/agent"
	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	"github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/ai"
	"github.com/vibeidle/morning/internal/morning/service/setting"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

type approvalTestChannels struct {
	mu       sync.Mutex
	store    *db.Store
	ch       model.Channel
	tools    []model.ChannelTool
	calls    []model.ToolInvocation
	callFn   func(context.Context, model.ToolInvocation) (jsontext.Value, error)
	searchFn func(context.Context, base.ChannelID, string)
	online   bool
	normErr  error
}

func (c *approvalTestChannels) NormalizeMessage(*model.Message, string) error { return c.normErr }
func (c *approvalTestChannels) GetChannel(ctx context.Context, id string) (model.Channel, error) {
	if c.store != nil {
		return c.store.Channel(ctx, id)
	}
	return c.ch, nil
}
func (c *approvalTestChannels) IsOnline(base.ChannelID) bool  { return c.online }
func (c *approvalTestChannels) ToolTimeoutMax() time.Duration { return 15 * time.Second }
func (c *approvalTestChannels) SearchTools(ctx context.Context, channelID base.ChannelID, name string) ([]model.ChannelTool, error) {
	c.mu.Lock()
	fn := c.searchFn
	c.mu.Unlock()
	if fn != nil {
		fn(ctx, channelID, name)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []model.ChannelTool
	for _, t := range c.tools {
		if (channelID == "" || t.ChannelID == channelID) && (name == "" || t.Name == name) {
			out = append(out, t)
		}
	}
	return out, nil
}
func (c *approvalTestChannels) CallTool(ctx context.Context, inv model.ToolInvocation, _ func(model.ToolFrame) error) (jsontext.Value, error) {
	c.mu.Lock()
	c.calls = append(c.calls, inv)
	fn := c.callFn
	c.mu.Unlock()
	if fn != nil {
		return fn(ctx, inv)
	}
	return jsontext.Value(`{"ok":true,"reacted":true}`), nil
}

func (c *approvalTestChannels) callCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.calls)
}

type dynamicAdminAccounts struct {
	mu      sync.RWMutex
	allowed map[string]bool
}

func newDynamicAdminAccounts(subjects ...string) *dynamicAdminAccounts {
	m := make(map[string]bool, len(subjects))
	for _, s := range subjects {
		m[s] = true
	}
	return &dynamicAdminAccounts{allowed: m}
}

func (a *dynamicAdminAccounts) Get(_ context.Context, subject string) (*auth.Principal, error) {
	a.mu.RLock()
	ok := a.allowed[subject]
	a.mu.RUnlock()
	if !ok {
		return nil, errors.ErrPermissionDenied
	}
	return &auth.Principal{Subject: subject, Kind: auth.LocalAdmin}, nil
}

func (a *dynamicAdminAccounts) revoke(subject string) {
	a.mu.Lock()
	delete(a.allowed, subject)
	a.mu.Unlock()
}

type approvalProbeEnv struct {
	f        *turnFixture
	store    *db.Store
	channels *approvalTestChannels
	accounts *dynamicAdminAccounts
	ch       model.Channel
}

func newApprovalProbeEnv(
	t *testing.T,
	store *db.Store,
	h *database.Handle,
	generate func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error),
	callFn func(context.Context, model.ToolInvocation) (jsontext.Value, error),
) *approvalProbeEnv {
	t.Helper()
	ch, err := store.EnsureChannel(t.Context(), "test", "approval-ch")
	if err != nil {
		t.Fatal(err)
	}
	ch.Finger = "finger-v1"
	ch, err = store.SaveInfo(t.Context(), ch)
	if err != nil {
		t.Fatal(err)
	}
	chans := &approvalTestChannels{
		store:  store,
		ch:     ch,
		online: true,
		callFn: callFn,
		tools: []model.ChannelTool{
			{
				ChannelID:   ch.ID,
				Name:        "react",
				Online:      true,
				Title:       "React to message",
				Description: "Add or remove an emoji reaction on a channel message",
				ReadOnly:    false,
				InputSchema: jsontext.Value(`{"type":"object","required":["op","emoji"],"properties":{"op":{"type":"string"},"emoji":{"type":"string"},"token":{"type":"string"}}}`),
			},
			{
				ChannelID:   ch.ID,
				Name:        "read_state",
				Online:      true,
				Title:       "Read state",
				Description: "Read channel state",
				ReadOnly:    true,
				InputSchema: jsontext.Value(`{"type":"object"}`),
			},
		},
	}
	accs := newDynamicAdminAccounts(auth.LocalAdmin, "admin_2")
	f := newTurnFixture(t, store, h, func(ctx context.Context, req llm.Request, emit func(llm.Event) error) (llm.Response, error) {
		return generate(ctx, req, emit)
	})
	f.service.accounts = accs
	settingsSvc := setting.New(store)
	aiSvc := ai.New(store, settingsSvc, f.service.tools, nil)
	cat := morningtool.NewCatalog(accs, aiSvc, f.service.tools, chans)
	cat.SetBotChecker(store)
	cat.SetChatSessionGrantChecker(f.service)
	cat.SetApprovalSecretStore(store)
	if err := f.service.tools.Register(cat.Entries()...); err != nil {
		_ = err
	}
	f.catalog = cat
	f.service.SetCatalog(cat)
	return &approvalProbeEnv{f: f, store: store, channels: chans, accounts: accs, ch: ch}
}

func channelCatalogCall(id, channelID, name, args string) llm.ToolCall {
	return llm.ToolCall{
		ID:        id,
		Name:      "call",
		Arguments: jsontext.Value(fmt.Sprintf(`{"name":%q,"channel":%q,"args":%s}`, name, channelID, args)),
	}
}

// TestProbeP1AndP2DeferredThroughCallExecuteHardDenyAndQuestionsIsolation verifies:
//   - P1: Chat standard mode allows Search/Resolve of approvable leaf write tools; calling via `call` returns
//     *tool.Deferred(Kind='tool_approval') unwrapped through `call` and caught by AsType; at most 1 approval card per turn;
//     `execute` script attempting the same write tool is hard-denied with hint to use `call`.
//   - P2: /questions list, answer, cancel, and resume strictly filter Kind='question' and reject tool_approval entries.
func TestProbeP1AndP2DeferredThroughCallExecuteHardDenyAndQuestionsIsolation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		var step atomic.Int32
		var env *approvalProbeEnv
		env = newApprovalProbeEnv(t, store, h, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			chID := string(env.ch.ID)
			switch step.Add(1) {
			case 1:
				return toolCallsResponse(
					channelCatalogCall("c1", chID, "react", `{"op":"add","emoji":"thumbsup","token":"secret-tok"}`),
					channelCatalogCall("c2", chID, "react", `{"op":"add","emoji":"fire"}`),
				), nil
			default:
				return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "Done after decision.")}, nil
			}
		}, nil)

		chatCtx := morningtool.WithAccess(t.Context(), morningtool.Access{
			Subject: auth.LocalAdmin, Management: true, ChatSessionID: env.f.ref.SessionID, ExecutionID: "as_probe",
		})
		chatCtx = morningtool.WithPermissionMode(chatCtx, model.ChatPermissionStandard)
		chatCtx = morningtool.WithCallGuard(chatCtx, morningtool.ChatPermissionGuard(func(context.Context) string { return model.ChatPermissionStandard }))
		searchRes, err := env.f.catalog.Search(chatCtx, model.ToolQuery{Channel: string(env.ch.ID), Kind: "write"})
		if err != nil || len(searchRes.Items) != 1 || searchRes.Items[0].Name != "react" {
			t.Fatalf("P1 Search in standard mode = (%+v, %v), want [react]", searchRes.Items, err)
		}
		if _, err := env.f.catalog.ResolveTarget(chatCtx, "react", string(env.ch.ID)); err != nil {
			t.Fatalf("P1 ResolveTarget in standard mode err = %v", err)
		}

		rtCtx, _, err := env.f.catalog.RuntimeContext(chatCtx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := env.f.catalog.Call(rtCtx, "react", string(env.ch.ID), jsontext.Value(`{"op":"add","emoji":"thumbsup"}`)); !errors.Is(err, errors.ErrPermissionDenied) || !strings.Contains(err.Error(), "call") {
			t.Fatalf("P1 execute script hard-deny err = %v, want ErrPermissionDenied hinting call", err)
		}

		var callEntry tool.Entry
		for _, e := range env.f.catalog.Entries() {
			if e.Definition.ID == "call" {
				callEntry = e
				break
			}
		}
		_, directErr := callEntry.Execute(chatCtx, tool.ResolvedTool{ID: "call"}, jsontext.Value(fmt.Sprintf(`{"name":"react","channel":%q,"args":{"op":"add","emoji":"wave"}}`, env.ch.ID)))
		deferredDirect, ok := errors.AsType[*tool.Deferred](directErr)
		if !ok || deferredDirect.Kind != agentmodel.DeferredKindToolApproval {
			t.Fatalf("P1 call wrapper err = %v (deferred=%+v), want *tool.Deferred(tool_approval)", directErr, deferredDirect)
		}

		run := env.f.send(t, "Add thumbsup reaction")
		env.f.wait(t, run)
		if env.channels.callCount() != 0 {
			t.Fatalf("channel tool executed %d times before approval", env.channels.callCount())
		}
		turn := turnMessage(t, env.f)
		if turn.Status != model.MessageStatusAwaitingInput {
			t.Fatalf("turn status = %q, want awaiting_input", turn.Status)
		}

		approvals, err := env.f.service.Approvals(t.Context(), auth.LocalAdmin, env.f.ref.SessionID)
		if err != nil || len(approvals) != 1 {
			t.Fatalf("Approvals = (%+v, %v), want 1 card", approvals, err)
		}
		card := approvals[0]
		if card.Status != agentmodel.DeferredStatePending || !card.CanDecide || card.Op != "add" {
			t.Fatalf("unexpected approval card: %+v", card)
		}
		if strings.Contains(string(card.Args), "secret-tok") || !strings.Contains(string(card.Args), "[REDACTED]") {
			t.Fatalf("expected secret token redacted in approval projection, got %s", card.Args)
		}

		qs, err := env.f.service.Questions(t.Context(), auth.LocalAdmin, env.f.ref.SessionID)
		if err != nil || len(qs) != 0 {
			t.Fatalf("P2 Questions leaked tool_approval: %+v (err=%v)", qs, err)
		}
		if _, err := env.f.service.Answer(t.Context(), auth.LocalAdmin, env.f.ref.SessionID, card.ID, []model.QuestionAnswer{{QuestionID: "q", OptionIDs: []string{"a"}}}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("P2 Answer on tool_approval err = %v, want ErrInvalidArgument", err)
		}
		if _, err := env.f.service.CancelQuestion(t.Context(), auth.LocalAdmin, env.f.ref.SessionID, card.ID); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("P2 CancelQuestion on tool_approval err = %v, want ErrInvalidArgument", err)
		}
		if _, err := env.f.service.ResumeQuestion(t.Context(), auth.LocalAdmin, env.f.ref.SessionID, card.ID); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("P2 ResumeQuestion on tool_approval err = %v, want ErrInvalidArgument", err)
		}

		for _, idx := range []string{"idx_entries_deferred_active", "idx_entries_session_grants"} {
			if !h.Write().Migrator().HasIndex(&agentmodel.Entry{}, idx) {
				t.Fatalf("missing required partial index %q on agent_session_entries", idx)
			}
		}
	})
}

// TestProbeP8SameDBApproveSessionAndLiveRevalidation verifies:
//   - approve_once executes once and does NOT leave a session grant.
//   - approve_session persists atomically in workflow.db and allows matching nested calls without re-suspending.
//   - Different op, changed channel account fingerprint, downgrade to read_only, different principal,
//     or Bot disable/ceiling change immediately invalidates the session grant.
func TestProbeP8SameDBApproveSessionAndLiveRevalidation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		var step atomic.Int32
		var env *approvalProbeEnv
		env = newApprovalProbeEnv(t, store, h, func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			chID := string(env.ch.ID)
			switch step.Add(1) {
			case 1:
				return toolCallsResponse(channelCatalogCall("t1", chID, "react", `{"op":"add","emoji":"one"}`)), nil
			case 2:
				return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "First done.")}, nil
			case 3:
				return toolCallsResponse(channelCatalogCall("t2", chID, "react", `{"op":"add","emoji":"two"}`)), nil
			case 4:
				return toolCallsResponse(channelCatalogCall("t3", chID, "react", `{"op":"add","emoji":"three"}`)), nil
			case 5:
				return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "Session grant worked.")}, nil
			case 6:
				return toolCallsResponse(channelCatalogCall("t4", chID, "react", `{"op":"remove","emoji":"three"}`)), nil
			default:
				return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "Fallback.")}, nil
			}
		}, nil)

		run1 := env.f.send(t, "Turn 1")
		env.f.wait(t, run1)
		cards, err := env.f.service.Approvals(t.Context(), auth.LocalAdmin, env.f.ref.SessionID)
		if err != nil || len(cards) != 1 {
			t.Fatalf("turn 1 cards = (%+v, %v)", cards, err)
		}
		dec1, err := env.f.service.DecideApproval(t.Context(), auth.LocalAdmin, env.f.ref.SessionID, cards[0].ID, model.ChatApprovalDecisionInput{
			Decision: agentmodel.DeferredDecisionApproveOnce, RequestID: "p8-once-1",
		})
		if err != nil || dec1.Status != agentmodel.DeferredStateAnswered || dec1.DecisionMode != agentmodel.DeferredDecisionApproveOnce {
			t.Fatalf("approve_once = (%+v, %v)", dec1, err)
		}
		row1, _ := env.f.agents.Store().Entry(t.Context(), cards[0].ID)
		d1, _ := row1.Deferred.Decode[agentmodel.Deferred]()
		if err := env.f.service.Wait(t.Context(), run1.AgentSessionID, d1.ResumeEntryID); err != nil {
			t.Fatal(err)
		}
		if env.channels.callCount() != 1 {
			t.Fatalf("after approve_once calls = %d, want 1", env.channels.callCount())
		}

		run2 := env.f.send(t, "Turn 2")
		env.f.wait(t, run2)
		cards2, err := env.f.service.Approvals(t.Context(), auth.LocalAdmin, env.f.ref.SessionID)
		if err != nil || len(cards2) != 2 || cards2[1].Status != agentmodel.DeferredStatePending {
			t.Fatalf("approve_once leaked session grant! cards=%+v err=%v", cards2, err)
		}

		dec2, err := env.f.service.DecideApproval(t.Context(), auth.LocalAdmin, env.f.ref.SessionID, cards2[1].ID, model.ChatApprovalDecisionInput{
			Decision: agentmodel.DeferredDecisionApproveSession, RequestID: "p8-sess-1",
		})
		if err != nil || dec2.DecisionMode != agentmodel.DeferredDecisionApproveSession {
			t.Fatalf("approve_session = (%+v, %v)", dec2, err)
		}
		row2, _ := env.f.agents.Store().Entry(t.Context(), cards2[1].ID)
		d2, _ := row2.Deferred.Decode[agentmodel.Deferred]()
		if err := env.f.service.Wait(t.Context(), run2.AgentSessionID, d2.ResumeEntryID); err != nil {
			t.Fatal(err)
		}
		if env.channels.callCount() != 3 {
			t.Fatalf("after approve_session + auto-approved t3, calls = %d, want 3", env.channels.callCount())
		}

		run3 := env.f.send(t, "Turn 3 different op")
		env.f.wait(t, run3)
		cards3, err := env.f.service.Approvals(t.Context(), auth.LocalAdmin, env.f.ref.SessionID)
		if err != nil || len(cards3) != 3 || cards3[2].Status != agentmodel.DeferredStatePending || cards3[2].Op != "remove" {
			t.Fatalf("different op should suspend: %+v err=%v", cards3, err)
		}
		rej3, err := env.f.service.DecideApproval(t.Context(), auth.LocalAdmin, env.f.ref.SessionID, cards3[2].ID, model.ChatApprovalDecisionInput{
			Decision: agentmodel.DeferredDecisionReject, RequestID: "p8-rej-3", RejectReason: "not removing",
		})
		if err != nil || rej3.DecisionMode != agentmodel.DeferredDecisionReject {
			t.Fatalf("reject card 3 = (%+v, %v)", rej3, err)
		}
		row3, _ := env.f.agents.Store().Entry(t.Context(), cards3[2].ID)
		d3, _ := row3.Deferred.Decode[agentmodel.Deferred]()
		_ = env.f.service.Wait(t.Context(), run3.AgentSessionID, d3.ResumeEntryID)

		makeChatCtx := func(subject, permMode string) context.Context {
			c := morningtool.WithAccess(t.Context(), morningtool.Access{
				Subject: subject, Management: true, ChatSessionID: env.f.ref.SessionID, ExecutionID: string(run2.AgentSessionID),
			})
			c = morningtool.WithPermissionMode(c, permMode)
			return morningtool.WithCallGuard(c, morningtool.ChatPermissionGuard(func(context.Context) string { return permMode }))
		}

		if _, err := env.f.catalog.Call(makeChatCtx("admin_2", model.ChatPermissionStandard), "react", string(env.ch.ID), jsontext.Value(`{"op":"add","emoji":"x"}`)); err == nil {
			t.Fatal("different principal unexpectedly reused approve_session grant")
		} else if _, ok := errors.AsType[*tool.Deferred](err); !ok {
			t.Fatalf("different principal err = %v, want *tool.Deferred", err)
		}

		if _, err := env.f.catalog.Call(makeChatCtx(auth.LocalAdmin, model.ChatPermissionReadOnly), "react", string(env.ch.ID), jsontext.Value(`{"op":"add","emoji":"x"}`)); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("read_only downgrade err = %v, want ErrPermissionDenied", err)
		}

		updatedCh := env.ch
		updatedCh.Finger = "finger-v2-rotated"
		if _, err := store.SaveInfo(t.Context(), updatedCh); err != nil {
			t.Fatal(err)
		}
		if _, err := env.f.catalog.Call(makeChatCtx(auth.LocalAdmin, model.ChatPermissionStandard), "react", string(env.ch.ID), jsontext.Value(`{"op":"add","emoji":"x"}`)); err == nil {
			t.Fatal("rotated channel fingerprint unexpectedly reused approve_session grant")
		} else if _, ok := errors.AsType[*tool.Deferred](err); !ok {
			t.Fatalf("rotated channel fingerprint err = %v, want *tool.Deferred", err)
		}

		now := sqltype.NormalizeTime(time.Now())
		p8Bot := model.Bot{
			ID:        base.NewBotID(),
			Name:      "P8 Bot",
			Enabled:   true,
			StopEpoch: 0,
			CreatedAt: now,
			UpdatedAt: now,
		}
		if err := store.CreateBot(t.Context(), &p8Bot); err != nil {
			t.Fatal(err)
		}
		if _, err := store.SaveInfo(t.Context(), env.ch); err != nil {
			t.Fatal(err)
		}
		botPolicyCtx := morningtool.WithRunPolicy(makeChatCtx(auth.LocalAdmin, model.ChatPermissionStandard), morningtool.RunPolicyFromGovernance(model.RunGovernance{
			BotID:        p8Bot.ID,
			BotStopEpoch: p8Bot.StopEpoch,
			HasBot:       true,
		}, "", "", nil))
		if _, err := env.f.catalog.Call(botPolicyCtx, "react", string(env.ch.ID), jsontext.Value(`{"op":"add","emoji":"x"}`)); err == nil {
			t.Fatal("bot-bound context unexpectedly reused non-bot session grant")
		} else if _, ok := errors.AsType[*tool.Deferred](err); !ok {
			t.Fatalf("bot-bound context err = %v, want *tool.Deferred", err)
		}
		if _, err := store.DisableBot(t.Context(), p8Bot.ID, time.Now()); err != nil {
			t.Fatal(err)
		}
		if _, err := env.f.catalog.Call(botPolicyCtx, "react", string(env.ch.ID), jsontext.Value(`{"op":"add","emoji":"x"}`)); err == nil {
			t.Fatal("disabled live Bot unexpectedly allowed write tool")
		} else if _, isDef := errors.AsType[*tool.Deferred](err); isDef {
			t.Fatal("disabled live Bot returned Deferred instead of immediate deny")
		}
		if _, err := store.EnableBot(t.Context(), p8Bot.ID, time.Now(), nil); err != nil {
			t.Fatal(err)
		}
		if _, err := env.f.catalog.Call(botPolicyCtx, "react", string(env.ch.ID), jsontext.Value(`{"op":"add","emoji":"x"}`)); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("stale bot stop_epoch err = %v, want ErrPermissionDenied", err)
		}
	})
}

// TestProbeP10All12BlockingCallSitesAndRestartBotRecovery individually asserts all 12 Blocking(pending|dispatching)
// call sites from SPEC §3.4B & §7 P10, plus startup recovery (64KiB truncation & uncertain) and Bot disable cancellation.
func TestProbeP10All12BlockingCallSitesAndRestartBotRecovery(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		dispatchEntered := make(chan struct{})
		releaseDispatch := make(chan struct{})
		var releaseOnce sync.Once
		defer releaseOnce.Do(func() { close(releaseDispatch) })

		var env *approvalProbeEnv
		env = newApprovalProbeEnv(t, store, h, func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			return toolCallsResponse(channelCatalogCall("p10-call", string(env.ch.ID), "react", `{"op":"add","emoji":"rocket"}`)), nil
		}, func(_ context.Context, _ model.ToolInvocation) (jsontext.Value, error) {
			close(dispatchEntered)
			<-releaseDispatch
			return jsontext.Value(`{"ok":true}`), nil
		})

		run := env.f.send(t, "Trigger approval for P10")
		env.f.wait(t, run)
		cards, err := env.f.service.Approvals(ctx, auth.LocalAdmin, env.f.ref.SessionID)
		if err != nil || len(cards) != 1 {
			t.Fatalf("initial approval cards = (%+v, %v)", cards, err)
		}
		entryID := cards[0].ID

		decideDone := make(chan error, 1)
		go func() {
			_, dErr := env.f.service.DecideApproval(ctx, auth.LocalAdmin, env.f.ref.SessionID, entryID, model.ChatApprovalDecisionInput{
				Decision: agentmodel.DeferredDecisionApproveOnce, RequestID: "p10-disp-1",
			})
			decideDone <- dErr
		}()
		<-dispatchEntered

		dispRow, err := env.f.agents.Store().Entry(ctx, entryID)
		if err != nil || dispRow.Status != agentmodel.DeferredStateDispatching {
			t.Fatalf("expected dispatching entry, got (%q, %v)", dispRow.Status, err)
		}

		if err := env.f.agents.Store().ConsumeDeferred(ctx, run.AgentSessionID, base.NewAgentEntryID()); err != nil {
			t.Fatal(err)
		}
		afterConsume, _ := env.f.agents.Store().Entry(ctx, entryID)
		if afterConsume.ConsumedBy != "" {
			t.Fatalf("Site 1 FAILED: ConsumeDeferred consumed dispatching entry (%s)", afterConsume.ConsumedBy)
		}

		if _, err := env.f.agents.Run(ctx, agent.Call{
			SessionID: run.AgentSessionID,
			Model:     env.f.service.model,
			Request:   agent.Request{Model: llm.Request{Messages: []llm.Message{llm.TextMessage(llm.RoleUser, "hi")}}},
		}); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("Site 2 FAILED: agent.Service.Run while dispatching err = %v, want ErrConflict", err)
		}

		if _, err := env.f.service.Start(ctx, auth.LocalAdmin, env.f.ref, model.OutboxContentItem{Type: base.MessageTypeText, Content: "new msg"}, nil); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("Site 3 FAILED: chat.Service.Start while dispatching err = %v, want ErrConflict", err)
		}
		stillDisp, _ := env.f.agents.Store().Entry(ctx, entryID)
		if stillDisp.Status != agentmodel.DeferredStateDispatching {
			t.Fatalf("Site 3 FAILED: dispatching entry was mutated to %q", stillDisp.Status)
		}

		steered, err := env.f.agents.Notify(ctx, run.AgentSessionID, "notify while dispatching", "msg_notify_p10")
		if err != nil || steered {
			t.Fatalf("Site 4 FAILED: Notify while dispatching = (%v, %v), want (false, nil)", steered, err)
		}

		wakeInput := &model.MessageInput{
			ID:        string(base.NewBuiltinMessageID()),
			SessionID: env.f.ref.SessionID,
			Type:      base.MessageTypeText,
			Content:   "wake while dispatching",
			Time:      sqltype.NormalizeTime(time.Now()),
		}
		if err := env.f.service.holdWake(ctx, run.AgentSessionID, wakeInput, auth.LocalAdmin); err != nil {
			t.Fatalf("Site 5 FAILED: holdWake while dispatching err = %v, want nil", err)
		}

		if blk, err := env.f.agents.Store().Blocking(ctx, run.AgentSessionID); err != nil || blk.ID != entryID || blk.Status != agentmodel.DeferredStateDispatching {
			t.Fatalf("Site 8/9 FAILED: Blocking = (%+v, %v)", blk, err)
		}
		turnMsg := turnMessage(t, env.f)
		if turnMsg.Status != model.MessageStatusAwaitingInput {
			t.Fatalf("Site 9 FAILED: ChatMessage status while dispatching = %q, want awaiting_input", turnMsg.Status)
		}

		runningCopy := turnMsg
		runningCopy.Status = model.MessageStatusRunning
		if err := store.UpdateChatMessage(ctx, runningCopy); err != nil {
			t.Fatal(err)
		}
		if err := env.f.service.interruptTurn(ctx, runningCopy); err != nil {
			t.Fatalf("Site 11 interruptTurn err = %v", err)
		}
		repairedMsg, err := store.ChatMessage(ctx, env.f.ref.SessionID, turnMsg.ID)
		if err != nil || repairedMsg.Status != model.MessageStatusAwaitingInput {
			t.Fatalf("Site 11 FAILED: interruptTurn set status = %q (err=%v), want awaiting_input", repairedMsg.Status, err)
		}
		inputRow, err := env.f.agents.Store().Entry(ctx, dispRow.InputEntryID)
		if err != nil {
			t.Fatal(err)
		}
		origInputStatus, origInputExec := inputRow.Status, inputRow.Execution
		cpExec, _ := sqltype.EncodeJSON(agentmodel.Execution{
			Status:     "running",
			Checkpoint: &agentmodel.Checkpoint{Phase: agentmodel.PhaseTools},
		})
		if err := h.Write().Model(&agentmodel.Entry{}).Where("id = ?", inputRow.ID).Updates(map[string]any{"status": "running", "execution": cpExec}).Error; err != nil {
			t.Fatal(err)
		}
		kept := map[base.AgentEntryID]bool{}
		proj := map[string]bool{}
		turns, err := env.f.service.reserveTurns(ctx, run.AgentSessionID, kept, proj)
		if err != nil {
			t.Fatalf("Site 10 reserveTurns err = %v", err)
		}
		if len(turns) != 0 {
			t.Fatalf("Site 10 FAILED: reserveTurns scheduled %d recovery turns while dispatching entry exists", len(turns))
		}
		_ = h.Write().Model(&agentmodel.Entry{}).Where("id = ?", inputRow.ID).Updates(map[string]any{"status": origInputStatus, "execution": origInputExec}).Error

		canceled, err := env.f.service.CancelSession(ctx, auth.LocalAdmin, env.f.ref)
		if err != nil || !canceled {
			t.Fatalf("Site 6 FAILED: CancelSession while dispatching = (%v, %v), want (true, nil)", canceled, err)
		}
		afterCancelReq, _ := env.f.agents.Store().Entry(ctx, entryID)
		dCancel, _ := afterCancelReq.Deferred.Decode[agentmodel.Deferred]()
		if !dCancel.CancelRequested || !afterCancelReq.CancelRequested {
			t.Fatalf("Site 6 FAILED: cancel_requested not persisted: row=%v deferred=%v", afterCancelReq.CancelRequested, dCancel.CancelRequested)
		}

		releaseOnce.Do(func() { close(releaseDispatch) })
		if err := <-decideDone; err != nil {
			t.Fatalf("DecideApproval finish err = %v", err)
		}
		settledRow, _ := env.f.agents.Store().Entry(ctx, entryID)
		settledDef, _ := settledRow.Deferred.Decode[agentmodel.Deferred]()
		if settledRow.Status != agentmodel.DeferredStateAnswered || settledDef.ResumeEntryID != "" {
			t.Fatalf("Site 6 FAILED: canceled dispatching entry settled to status=%q resumeEntryID=%q, want answered with empty resumeEntryID", settledRow.Status, settledDef.ResumeEntryID)
		}

		sess2, err := env.f.service.CreateSession(ctx, auth.LocalAdmin, "Delete While Dispatching")
		if err != nil {
			t.Fatal(err)
		}
		ag2, err := env.f.agents.Store().Resolve(ctx, "", "chat/", sess2.ID)
		if err != nil {
			t.Fatal(err)
		}
		delCallID := base.NewToolCallID()
		delDef, _ := sqltype.EncodeJSON(agentmodel.Deferred{
			Kind: agentmodel.DeferredKindToolApproval, Principal: auth.LocalAdmin, HostSessionID: sess2.ID,
			State: agentmodel.DeferredStateDispatching, CallID: delCallID, ToolID: "channel." + string(env.ch.ID) + ".react",
		})
		delEntry := agentmodel.Entry{
			ID: base.NewAgentEntryID(), SessionID: ag2.ID, Kind: "message", Role: "tool", Source: "tool",
			Status: agentmodel.DeferredStateDispatching, Deferred: delDef,
		}
		if err := env.f.agents.Store().Append(ctx, &delEntry); err != nil {
			t.Fatal(err)
		}
		if err := env.f.service.DeleteSession(ctx, auth.LocalAdmin, sess2.ID); err != nil {
			t.Fatalf("Site 7 DeleteSession err = %v", err)
		}
		delAfter, _ := env.f.agents.Store().Entry(ctx, delEntry.ID)
		if !delAfter.CancelRequested {
			t.Fatalf("Site 7 FAILED: DeleteSession did not mark dispatching entry cancel_requested")
		}

		sess3, err := env.f.service.CreateSession(ctx, "admin_2", "Principal Revoke")
		if err != nil {
			t.Fatal(err)
		}
		ag3, err := env.f.agents.Store().Resolve(ctx, "", "chat/", sess3.ID)
		if err != nil {
			t.Fatal(err)
		}
		msg3 := model.ChatMessage{
			ID: string(base.NewBuiltinMessageID()), SessionID: sess3.ID, SenderID: "assistant", SenderName: "morning",
			Type: base.MessageTypeText, Status: model.MessageStatusAwaitingInput, Time: sqltype.NormalizeTime(time.Now()),
		}
		if err := store.AppendChatMessage(ctx, msg3); err != nil {
			t.Fatal(err)
		}
		qDef, _ := sqltype.EncodeJSON(agentmodel.Deferred{
			Kind: agentmodel.DeferredKindQuestion, Principal: "admin_2", HostSessionID: sess3.ID, HostMessageID: msg3.ID,
			State: agentmodel.DeferredStatePending, Input: jsontext.Value(`{"questions":[{"id":"q1","header":"H","question":"Q","type":"single","options":[{"id":"a","label":"A"},{"id":"b","label":"B"}]}]}`),
		})
		taDef, _ := sqltype.EncodeJSON(agentmodel.Deferred{
			Kind: agentmodel.DeferredKindToolApproval, Principal: "admin_2", HostSessionID: sess3.ID, HostMessageID: msg3.ID,
			State: agentmodel.DeferredStatePending, ToolID: "channel." + string(env.ch.ID) + ".react",
			Input: jsontext.Value(`{"toolID":"channel.ch.react","toolTitle":"React","args":{}}`),
		})
		qEntry := agentmodel.Entry{ID: base.NewAgentEntryID(), SessionID: ag3.ID, Kind: "message", Role: "tool", Source: "tool", Status: agentmodel.DeferredStatePending, Deferred: qDef}
		taEntry := agentmodel.Entry{ID: base.NewAgentEntryID(), SessionID: ag3.ID, Kind: "message", Role: "tool", Source: "tool", Status: agentmodel.DeferredStatePending, Deferred: taDef}
		if err := env.f.agents.Store().Append(ctx, &qEntry); err != nil {
			t.Fatal(err)
		}
		if err := env.f.agents.Store().Append(ctx, &taEntry); err != nil {
			t.Fatal(err)
		}
		env.accounts.revoke("admin_2")
		if _, err := env.f.service.Questions(ctx, auth.LocalAdmin, sess3.ID); err != nil {
			t.Fatalf("Site 12 Questions reconcile err = %v", err)
		}
		qAfter, _ := env.f.agents.Store().Entry(ctx, qEntry.ID)
		taAfter, _ := env.f.agents.Store().Entry(ctx, taEntry.ID)
		if qAfter.Status != agentmodel.DeferredStateCanceled || taAfter.Status != agentmodel.DeferredStateCanceled {
			t.Fatalf("Site 12 FAILED: expected both question(%q) and tool_approval(%q) canceled on principal revocation", qAfter.Status, taAfter.Status)
		}

		sessRec, err := env.f.service.CreateSession(ctx, auth.LocalAdmin, "Recovery Session")
		if err != nil {
			t.Fatal(err)
		}
		agRec, err := env.f.agents.Store().Resolve(ctx, "", "chat/", sessRec.ID)
		if err != nil {
			t.Fatal(err)
		}
		msgRec := model.ChatMessage{
			ID: string(base.NewBuiltinMessageID()), SessionID: sessRec.ID, SenderID: "assistant", SenderName: "morning",
			Type: base.MessageTypeText, Status: model.MessageStatusAwaitingInput, Time: sqltype.NormalizeTime(time.Now()),
		}
		if err := store.AppendChatMessage(ctx, msgRec); err != nil {
			t.Fatal(err)
		}
		recCallOK := base.NewToolCallID()
		if err := store.InsertToolCall(ctx, &model.ToolCall{
			ID: recCallOK, ChannelID: env.ch.ID, Name: "react", CallerKind: "script_call", CallerID: string(recCallOK),
			Arguments: `{}`, ArgumentsSize: 2, Status: "succeeded", Result: `{"partial":`, ResultSize: 70000,
			StartedAt: time.Now(), FinishedAt: time.Now(),
		}); err != nil {
			t.Fatal(err)
		}
		recDefOK, _ := sqltype.EncodeJSON(agentmodel.Deferred{
			Kind: agentmodel.DeferredKindToolApproval, Principal: auth.LocalAdmin, HostSessionID: sessRec.ID, HostMessageID: msgRec.ID,
			State: agentmodel.DeferredStateDispatching, CallID: recCallOK, CancelRequested: true,
			ToolID: "channel." + string(env.ch.ID) + ".react",
		})
		recEntryOK := agentmodel.Entry{ID: base.NewAgentEntryID(), SessionID: agRec.ID, Kind: "message", Role: "tool", Source: "tool", Status: agentmodel.DeferredStateDispatching, CancelRequested: true, Deferred: recDefOK}
		if err := env.f.agents.Store().Append(ctx, &recEntryOK); err != nil {
			t.Fatal(err)
		}

		recCallMiss := base.NewToolCallID()
		recDefMiss, _ := sqltype.EncodeJSON(agentmodel.Deferred{
			Kind: agentmodel.DeferredKindToolApproval, Principal: auth.LocalAdmin, HostSessionID: sessRec.ID, HostMessageID: msgRec.ID,
			State: agentmodel.DeferredStateDispatching, CallID: recCallMiss, CancelRequested: true,
			ToolID: "channel." + string(env.ch.ID) + ".react",
		})
		recEntryMiss := agentmodel.Entry{ID: base.NewAgentEntryID(), SessionID: agRec.ID, Kind: "message", Role: "tool", Source: "tool", Status: agentmodel.DeferredStateDispatching, CancelRequested: true, Deferred: recDefMiss}
		if err := env.f.agents.Store().Append(ctx, &recEntryMiss); err != nil {
			t.Fatal(err)
		}

		callsBeforeRec := env.channels.callCount()
		repaired, err := env.f.service.RecoverDispatchingApprovals(ctx)
		if err != nil {
			t.Fatalf("RecoverDispatchingApprovals err = %v", err)
		}
		if repaired < 2 {
			t.Fatalf("repaired = %d, want >= 2", repaired)
		}
		if env.channels.callCount() != callsBeforeRec {
			t.Fatalf("recovery re-executed channel tool!")
		}
		recOKAfter, _ := env.f.agents.Store().Entry(ctx, recEntryOK.ID)
		recOKDef, _ := recOKAfter.Deferred.Decode[agentmodel.Deferred]()
		if recOKAfter.Status != agentmodel.DeferredStateAnswered || !strings.Contains(string(recOKDef.Result), `"truncated":true`) {
			t.Fatalf("truncated recovery got status=%q result=%s", recOKAfter.Status, recOKDef.Result)
		}
		recMissAfter, _ := env.f.agents.Store().Entry(ctx, recEntryMiss.ID)
		recMissDef, _ := recMissAfter.Deferred.Decode[agentmodel.Deferred]()
		if recMissAfter.Status != agentmodel.DeferredStateAnswered || !strings.Contains(string(recMissDef.Result), `"status":"uncertain"`) {
			t.Fatalf("missing tool_call recovery got status=%q result=%s", recMissAfter.Status, recMissDef.Result)
		}

		now := sqltype.NormalizeTime(time.Now())
		bot := model.Bot{
			ID: base.NewBotID(), Slug: "chat-bot", Name: "Chat Bot", Enabled: true,
			SoulPath: "/bots/chat-bot/SOUL", CreatedAt: now, UpdatedAt: now,
		}
		if err := store.CreateBot(ctx, &bot); err != nil {
			t.Fatal(err)
		}
		botIDStr := string(bot.ID)
		botSess, err := env.f.service.CreateSession(ctx, auth.LocalAdmin, "Bot Session", model.ChatSessionUpdate{BotID: &botIDStr})
		if err != nil {
			t.Fatal(err)
		}
		agBot, err := env.f.agents.Store().Resolve(ctx, "", "chat/", botSess.ID)
		if err != nil {
			t.Fatal(err)
		}
		msgBot := model.ChatMessage{
			ID: string(base.NewBuiltinMessageID()), SessionID: botSess.ID, SenderID: "assistant", SenderName: "morning",
			Type: base.MessageTypeText, Status: model.MessageStatusAwaitingInput, Time: now,
		}
		if err := store.AppendChatMessage(ctx, msgBot); err != nil {
			t.Fatal(err)
		}
		botDef, _ := sqltype.EncodeJSON(agentmodel.Deferred{
			Kind: agentmodel.DeferredKindToolApproval, Principal: auth.LocalAdmin, HostSessionID: botSess.ID, HostMessageID: msgBot.ID,
			State: agentmodel.DeferredStatePending, BotID: bot.ID, BotStopEpoch: 0,
			ToolID: "channel." + string(env.ch.ID) + ".react",
		})
		botEntry := agentmodel.Entry{ID: base.NewAgentEntryID(), SessionID: agBot.ID, Kind: "message", Role: "tool", Source: "tool", Status: agentmodel.DeferredStatePending, Deferred: botDef}
		if err := env.f.agents.Store().Append(ctx, &botEntry); err != nil {
			t.Fatal(err)
		}
		canceledCount, err := env.f.service.CancelBotApprovals(ctx, bot.ID, []string{botSess.ID})
		if err != nil || canceledCount != 1 {
			t.Fatalf("CancelBotApprovals = (%d, %v), want (1, nil)", canceledCount, err)
		}
		botEntryAfter, _ := env.f.agents.Store().Entry(ctx, botEntry.ID)
		if botEntryAfter.Status != agentmodel.DeferredStateCanceled {
			t.Fatalf("bot disabled chat approval status = %q, want canceled", botEntryAfter.Status)
		}

		_ = slices.Contains([]string{botEntryAfter.Status}, agentmodel.DeferredStateCanceled)
	})
}
