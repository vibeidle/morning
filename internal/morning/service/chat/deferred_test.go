package chat

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"testing"
	"time"

	agentdb "github.com/vibeidle/morning/internal/agent/db"
	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func TestDeleteSessionCancelsDeferredAndPublishesEvents(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		f := newTurnFixture(t, store, h, func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "unused")}, nil
		})
		pub := &captureApprovalPublisher{}
		f.service.events = pub

		sessPending, err := f.service.CreateSession(ctx, f.subject, "Pending Delete")
		if err != nil {
			t.Fatal(err)
		}
		agPending, err := f.agents.Store().Resolve(ctx, "", "chat/", sessPending.ID)
		if err != nil {
			t.Fatal(err)
		}
		msgPending := model.ChatMessage{
			ID:         string(base.NewBuiltinMessageID()),
			SessionID:  sessPending.ID,
			SenderID:   "assistant",
			SenderName: "morning",
			Type:       base.MessageTypeText,
			Status:     model.MessageStatusAwaitingInput,
			Time:       sqltype.NormalizeTime(time.Now()),
		}
		if err := store.AppendChatMessage(ctx, msgPending); err != nil {
			t.Fatal(err)
		}
		pendingDef, err := sqltype.EncodeJSON(agentmodel.Deferred{
			Kind:          agentmodel.DeferredKindToolApproval,
			Principal:     auth.LocalAdmin,
			HostSessionID: sessPending.ID,
			HostMessageID: msgPending.ID,
			State:         agentmodel.DeferredStatePending,
			ToolID:        "channel.ch.react",
			ToolTitle:     "React",
			Input:         jsontext.Value(`{"toolID":"channel.ch.react","toolTitle":"React","args":{"emoji":"ok"}}`),
		})
		if err != nil {
			t.Fatal(err)
		}
		pendingEntry := agentmodel.Entry{
			ID:        base.NewAgentEntryID(),
			SessionID: agPending.ID,
			Kind:      "message",
			Role:      "tool",
			Source:    "tool",
			Status:    agentmodel.DeferredStatePending,
			Deferred:  pendingDef,
		}
		if err := f.agents.Store().Append(ctx, &pendingEntry); err != nil {
			t.Fatal(err)
		}

		pub.reset()
		if err := f.service.DeleteSession(ctx, f.subject, sessPending.ID); err != nil {
			t.Fatalf("DeleteSession(pending) err = %v", err)
		}
		pendingAfter, err := f.agents.Store().Entry(ctx, pendingEntry.ID)
		if err != nil {
			t.Fatal(err)
		}
		if pendingAfter.Status != agentmodel.DeferredStateCanceled {
			t.Fatalf("pending entry status after DeleteSession = %q, want %q", pendingAfter.Status, agentmodel.DeferredStateCanceled)
		}
		var sawPendingEvent bool
		for _, ev := range pub.snapshot() {
			if ev.Type != event.ChatApprovalUpdated || ev.ChatSessionID != sessPending.ID {
				continue
			}
			var payload struct {
				EntryID string `json:"entryID"`
				State   string `json:"state"`
				Origin  string `json:"origin"`
			}
			if err := json.Unmarshal(ev.Data, &payload); err == nil &&
				payload.EntryID == string(pendingEntry.ID) &&
				payload.State == agentmodel.DeferredStateCanceled &&
				payload.Origin != "" {
				sawPendingEvent = true
			}
		}
		if !sawPendingEvent {
			t.Fatalf("DeleteSession(pending) did not publish chat.approval.updated canceled event; events=%+v", pub.snapshot())
		}

		sessDisp, err := f.service.CreateSession(ctx, f.subject, "Dispatching Delete")
		if err != nil {
			t.Fatal(err)
		}
		agDisp, err := f.agents.Store().Resolve(ctx, "", "chat/", sessDisp.ID)
		if err != nil {
			t.Fatal(err)
		}
		dispDef, err := sqltype.EncodeJSON(agentmodel.Deferred{
			Kind:          agentmodel.DeferredKindToolApproval,
			Principal:     auth.LocalAdmin,
			HostSessionID: sessDisp.ID,
			State:         agentmodel.DeferredStateDispatching,
			CallID:        base.NewToolCallID(),
			ToolID:        "channel.ch.react",
			ToolTitle:     "React",
		})
		if err != nil {
			t.Fatal(err)
		}
		dispEntry := agentmodel.Entry{
			ID:        base.NewAgentEntryID(),
			SessionID: agDisp.ID,
			Kind:      "message",
			Role:      "tool",
			Source:    "tool",
			Status:    agentmodel.DeferredStateDispatching,
			Deferred:  dispDef,
		}
		if err := f.agents.Store().Append(ctx, &dispEntry); err != nil {
			t.Fatal(err)
		}

		pub.reset()
		if err := f.service.DeleteSession(ctx, f.subject, sessDisp.ID); err != nil {
			t.Fatalf("DeleteSession(dispatching) err = %v", err)
		}
		dispAfter, err := f.agents.Store().Entry(ctx, dispEntry.ID)
		if err != nil {
			t.Fatal(err)
		}
		if dispAfter.Status != agentmodel.DeferredStateDispatching || !dispAfter.CancelRequested {
			t.Fatalf("dispatching entry after DeleteSession = (status=%q, cancelRequested=%v), want (dispatching, true)", dispAfter.Status, dispAfter.CancelRequested)
		}
		var sawDispEvent bool
		for _, ev := range pub.snapshot() {
			if ev.Type != event.ChatApprovalUpdated || ev.ChatSessionID != sessDisp.ID {
				continue
			}
			var payload struct {
				EntryID         string `json:"entryID"`
				State           string `json:"state"`
				CancelRequested bool   `json:"cancelRequested"`
				Origin          string `json:"origin"`
			}
			if err := json.Unmarshal(ev.Data, &payload); err == nil &&
				payload.EntryID == string(dispEntry.ID) &&
				payload.State == agentmodel.DeferredStateDispatching &&
				payload.CancelRequested &&
				payload.Origin != "" {
				sawDispEvent = true
			}
		}
		if !sawDispEvent {
			t.Fatalf("DeleteSession(dispatching) did not publish chat.approval.updated cancelRequested event; events=%+v", pub.snapshot())
		}
	})
}

func TestActiveDeferredCardsReadOnlyRowTolerantNoResumeAndBotFallback(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		now := sqltype.NormalizeTime(time.Now().Add(-2 * time.Minute))
		f := newTurnFixture(t, store, h, func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "unused")}, nil
		})
		f.service.accounts = questionAccounts{"admin_a": true}

		enabledBot := model.Bot{
			ID: base.NewBotID(), Slug: "active-bot", Name: "Active Bot", Enabled: true,
			SoulPath: "/bots/active-bot/SOUL", CreatedAt: now, UpdatedAt: now,
		}
		if err := store.CreateBot(ctx, &enabledBot); err != nil {
			t.Fatal(err)
		}
		disabledBot := model.Bot{
			ID: base.NewBotID(), Slug: "disabled-bot", Name: "Disabled Bot", Enabled: false,
			SoulPath: "/bots/disabled-bot/SOUL", CreatedAt: now, UpdatedAt: now,
		}
		if err := store.CreateBot(ctx, &disabledBot); err != nil {
			t.Fatal(err)
		}

		sess := model.ChatSession{
			ID: "chat_ro_cards_1", Name: "ReadOnly Session", BotID: string(enabledBot.ID),
			LastMessageTime: now,
		}
		if err := store.CreateChatSession(ctx, sess); err != nil {
			t.Fatal(err)
		}
		agSess, err := f.agents.Store().Resolve(ctx, "", "chat/", sess.ID)
		if err != nil {
			t.Fatal(err)
		}

		corruptDeferred, err := sqltype.ParseJSON([]byte(`"corrupted-deferred"`))
		if err != nil {
			t.Fatal(err)
		}
		corruptDefEntry := agentmodel.Entry{
			ID: base.NewAgentEntryID(), SessionID: agSess.ID, Kind: "message", Role: "tool", Source: "tool",
			Status: agentmodel.DeferredStatePending, Deferred: corruptDeferred, CreatedAt: now,
		}
		if err := f.agents.Store().Append(ctx, &corruptDefEntry); err != nil {
			t.Fatal(err)
		}

		corruptQDef, err := sqltype.EncodeJSON(agentmodel.Deferred{
			Kind:          agentmodel.DeferredKindQuestion,
			Principal:     "admin_a",
			HostSessionID: sess.ID,
			HostMessageID: "msg_corrupt_q",
			State:         agentmodel.DeferredStatePending,
			Input:         jsontext.Value(`"not-question-input"`),
		})
		if err != nil {
			t.Fatal(err)
		}
		corruptQEntry := agentmodel.Entry{
			ID: base.NewAgentEntryID(), SessionID: agSess.ID, Kind: "message", Role: "tool", Source: "tool",
			Status: agentmodel.DeferredStatePending, Deferred: corruptQDef, CreatedAt: now,
		}
		if err := f.agents.Store().Append(ctx, &corruptQEntry); err != nil {
			t.Fatal(err)
		}

		qCreatedAt := sqltype.NormalizeTime(now.Add(15 * time.Second))
		validQDef, err := sqltype.EncodeJSON(agentmodel.Deferred{
			Kind:          agentmodel.DeferredKindQuestion,
			Principal:     "admin_a",
			HostSessionID: sess.ID,
			HostMessageID: "msg_valid_q",
			State:         agentmodel.DeferredStatePending,
			ResumeEntryID: "entry_missing_must_not_query_q",
			Input:         jsontext.Value(`{"questions":[{"id":"q1","header":"Confirm","question":"Proceed?","type":"single","options":[{"id":"y","label":"Yes"},{"id":"n","label":"No"}]}]}`),
		})
		if err != nil {
			t.Fatal(err)
		}
		validQEntry := agentmodel.Entry{
			ID: base.NewAgentEntryID(), SessionID: agSess.ID, Kind: "message", Role: "tool", Source: "tool",
			Status: agentmodel.DeferredStatePending, Deferred: validQDef, CreatedAt: qCreatedAt,
		}
		if err := f.agents.Store().Append(ctx, &validQEntry); err != nil {
			t.Fatal(err)
		}
		if err := h.Write().WithContext(ctx).Model(&agentmodel.Entry{}).Where("id = ?", validQEntry.ID).Update("created_at", qCreatedAt).Error; err != nil {
			t.Fatal(err)
		}

		sessRevoked := model.ChatSession{
			ID: "chat_ro_cards_revoked", Name: "Revoked Clean Session", BotID: string(disabledBot.ID),
			LastMessageTime: now,
		}
		if err := store.CreateChatSession(ctx, sessRevoked); err != nil {
			t.Fatal(err)
		}
		agSessRevoked, err := f.agents.Store().Resolve(ctx, "", "chat/", sessRevoked.ID)
		if err != nil {
			t.Fatal(err)
		}

		aCreatedAt := sqltype.NormalizeTime(now.Add(30 * time.Second))
		validADef, err := sqltype.EncodeJSON(agentmodel.Deferred{
			Kind:          agentmodel.DeferredKindToolApproval,
			Principal:     "admin_revoked",
			HostSessionID: sessRevoked.ID,
			HostMessageID: "msg_valid_a",
			BotID:         disabledBot.ID,
			State:         agentmodel.DeferredStatePending,
			ToolID:        "webhook.manage",
			ToolTitle:     "Manage Webhook",
			ResumeEntryID: "entry_missing_must_not_query_a",
			Input:         jsontext.Value(`{"toolID":"webhook.manage","toolTitle":"Manage Webhook","args":{"url":"https://example.invalid","apiKey":"plain-secret-value"}}`),
		})
		if err != nil {
			t.Fatal(err)
		}
		validAEntry := agentmodel.Entry{
			ID: base.NewAgentEntryID(), SessionID: agSessRevoked.ID, Kind: "message", Role: "tool", Source: "tool",
			Status: agentmodel.DeferredStatePending, Deferred: validADef, CreatedAt: aCreatedAt,
		}
		if err := f.agents.Store().Append(ctx, &validAEntry); err != nil {
			t.Fatal(err)
		}

		sessDispatching := model.ChatSession{
			ID: "chat_ro_cards_dispatching", Name: "Dispatching Session", BotID: string(enabledBot.ID),
			LastMessageTime: now,
		}
		if err := store.CreateChatSession(ctx, sessDispatching); err != nil {
			t.Fatal(err)
		}
		agSessDispatching, err := f.agents.Store().Resolve(ctx, "", "chat/", sessDispatching.ID)
		if err != nil {
			t.Fatal(err)
		}
		dCreatedAt := sqltype.NormalizeTime(now.Add(45 * time.Second))
		dispatchingDef, err := sqltype.EncodeJSON(agentmodel.Deferred{
			Kind:          agentmodel.DeferredKindToolApproval,
			Principal:     "admin_owner",
			HostSessionID: sessDispatching.ID,
			HostMessageID: "msg_valid_d",
			State:         agentmodel.DeferredStatePending,
			ToolID:        "webhook.manage",
			ToolTitle:     "Manage Webhook",
			Input:         jsontext.Value(`{"toolID":"webhook.manage","toolTitle":"Manage Webhook","args":{"url":"https://example.invalid"}}`),
		})
		if err != nil {
			t.Fatal(err)
		}
		dispatchingEntry := agentmodel.Entry{
			ID: base.NewAgentEntryID(), SessionID: agSessDispatching.ID, Kind: "message", Role: "tool", Source: "tool",
			Status: agentmodel.DeferredStatePending, Deferred: dispatchingDef, CreatedAt: dCreatedAt,
		}
		if err := f.agents.Store().Append(ctx, &dispatchingEntry); err != nil {
			t.Fatal(err)
		}
		if _, _, err := f.agents.Store().ClaimDeferredDispatch(ctx, agentdb.ClaimDeferredDispatchInput{
			EntryID:       dispatchingEntry.ID,
			Principal:     "admin_owner",
			DecidedBy:     "admin_owner",
			RequestID:     "req_dispatching_1",
			PayloadDigest: "digest_dispatching_1",
			DecisionMode:  "once",
			CallID:        base.NewToolCallID(),
		}); err != nil {
			t.Fatal(err)
		}

		cards, err := f.service.ActiveDeferredCards(ctx)
		if err != nil {
			t.Fatalf("ActiveDeferredCards err = %v, want nil (corrupt rows skipped, no resume lookup)", err)
		}
		if len(cards) != 3 {
			t.Fatalf("ActiveDeferredCards len = %d, want 3 (got %+v)", len(cards), cards)
		}

		var gotQ, gotA, gotD *model.ActiveDeferredCard
		for i := range cards {
			if cards[i].Question != nil {
				gotQ = &cards[i]
			}
			if cards[i].Approval != nil && cards[i].Approval.ID == validAEntry.ID {
				gotA = &cards[i]
			}
			if cards[i].Approval != nil && cards[i].Approval.ID == dispatchingEntry.ID {
				gotD = &cards[i]
			}
		}
		if gotQ == nil || gotA == nil || gotD == nil {
			t.Fatalf("expected 1 question, 1 pending approval, and 1 dispatching approval card, got %+v", cards)
		}
		if gotQ.Question.ID != validQEntry.ID || gotQ.Subject != "admin_a" || gotQ.BotID != enabledBot.ID || !gotQ.CreatedAt.Equal(qCreatedAt) {
			t.Fatalf("question card = %+v, want id=%s subject=admin_a botID=%s createdAt=%v", gotQ, validQEntry.ID, enabledBot.ID, qCreatedAt)
		}
		if gotA.Approval.ID != validAEntry.ID || gotA.Approval.Status != agentmodel.DeferredStatePending || gotA.Subject != "admin_revoked" || gotA.BotID != disabledBot.ID {
			t.Fatalf("approval card = %+v, want id=%s status=pending subject=admin_revoked botID=%s", gotA, validAEntry.ID, disabledBot.ID)
		}
		if gotD.Approval.ID != dispatchingEntry.ID || gotD.Approval.Status != agentmodel.DeferredStateDispatching || gotD.Subject != "admin_owner" || gotD.BotID != enabledBot.ID {
			t.Fatalf("dispatching card = %+v, want id=%s status=dispatching subject=admin_owner botID=%s", gotD, dispatchingEntry.ID, enabledBot.ID)
		}
		if string(gotA.Approval.Args) == "" || string(gotA.Approval.Args) == `{}` {
			t.Fatalf("approval args unexpectedly empty: %s", gotA.Approval.Args)
		}
		var redactedArgs map[string]any
		if err := json.Unmarshal(gotA.Approval.Args, &redactedArgs); err != nil {
			t.Fatalf("unmarshal redacted args: %v", err)
		}
		if redactedArgs["apiKey"] == "plain-secret-value" {
			t.Fatalf("ActiveDeferredCards leaked plaintext secret in Args: %s", gotA.Approval.Args)
		}

		afterA, err := f.agents.Store().Entry(ctx, validAEntry.ID)
		if err != nil {
			t.Fatal(err)
		}
		if afterA.Status != agentmodel.DeferredStatePending || afterA.ContentID != "" {
			t.Fatalf("ActiveDeferredCards mutated workflow.db! status=%q contentID=%q, want pending & empty", afterA.Status, afterA.ContentID)
		}
	})
}

func TestPendingQuestionPublishesChatApprovalUpdatedWithKindQuestion(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		questionArgs := `{"questions":[{"id":"q1","header":"Target","question":"Which environment?","type":"single","options":[{"id":"prod","label":"Prod"},{"id":"stg","label":"Staging"}]}]}`
		f := newTurnFixture(t, store, h, func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			return toolCallsResponse(llm.ToolCall{ID: "ask-1", Name: "ask_user", Arguments: jsontext.Value(questionArgs)}), nil
		})
		pub := &captureApprovalPublisher{}
		f.service.events = pub

		run := f.send(t, "Deploy now")
		f.wait(t, run)

		var sawQuestionEvent bool
		for _, ev := range pub.snapshot() {
			if ev.Type != event.ChatApprovalUpdated || ev.ChatSessionID != f.ref.SessionID {
				continue
			}
			var payload struct {
				Kind   string `json:"kind"`
				State  string `json:"state"`
				Origin string `json:"origin"`
			}
			if json.Unmarshal(ev.Data, &payload) == nil && payload.Kind == "question" && payload.State == "pending" && payload.Origin == "chat_turn" {
				sawQuestionEvent = true
			}
		}
		if !sawQuestionEvent {
			t.Fatalf("pending chat question did not publish chat.approval.updated with kind=question state=pending; events=%+v", pub.snapshot())
		}
	})
}
