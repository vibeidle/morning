package http

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/attention"
	"github.com/vibeidle/morning/internal/morning/service/outbox"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

type stubAttentionDeferred struct {
	cards []model.ActiveDeferredCard
}

func (s stubAttentionDeferred) ActiveDeferredCards(context.Context) ([]model.ActiveDeferredCard, error) {
	return s.cards, nil
}

func TestAttentionAllBucketsResolvedPaginationAndAdminWSIsolation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		now := sqltype.NormalizeTime(time.Now())

		bot := model.Bot{
			ID: base.NewBotID(), Slug: "att-bot", Name: "Attention Bot", Enabled: true,
			SoulPath: "/bots/att-bot/SOUL", CreatedAt: now, UpdatedAt: now,
		}
		if err := store.CreateBot(ctx, &bot); err != nil {
			t.Fatal(err)
		}
		ch, err := store.EnsureChannel(ctx, "discord", "att-acct")
		if err != nil {
			t.Fatal(err)
		}
		if err := h.Write().WithContext(ctx).Create(&model.Group{
			ChannelID: ch.ID, ID: "grp-vip", Name: "VIP Room",
		}).Error; err != nil {
			t.Fatal(err)
		}

		obSvc := outbox.New(store, onlineTestChannelCaller{online: map[base.ChannelID]bool{ch.ID: true}}, time.Second, nil)

		draftTask, err := obSvc.CreateTask(ctx, model.OutboxDraft{
			Name:       "VIP Followup",
			Targets:    []model.OutboxTarget{{ChannelID: string(ch.ID), SessionID: "grp-vip"}},
			Candidates: []model.OutboxCandidateDraft{{Contents: []model.OutboxContentItem{{Type: base.MessageTypeText, Content: "hello"}}}},
			Requested:  model.OutboxRequestedDraft,
			Reason:     "confirm reply",
			AuthorKind: model.OutboxAuthorRun,
			AuthorID:   string(base.NewRunID()),
			BotID:      string(bot.ID),
			Authorized: true,
			Subject:    auth.LocalAdmin,
		})
		if err != nil {
			t.Fatal(err)
		}

		unknownTask, err := obSvc.CreateTask(ctx, model.OutboxDraft{
			Name:       "Uncertain Send",
			Targets:    []model.OutboxTarget{{ChannelID: string(ch.ID), SessionID: "grp-vip"}},
			Candidates: []model.OutboxCandidateDraft{{Contents: []model.OutboxContentItem{{Type: base.MessageTypeText, Content: "maybe"}}}},
			Requested:  model.OutboxRequestedDraft,
			Reason:     "check",
			AuthorKind: model.OutboxAuthorRun,
			AuthorID:   string(base.NewRunID()),
			BotID:      string(bot.ID),
			Authorized: true,
			Subject:    auth.LocalAdmin,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := h.Write().WithContext(ctx).Model(&model.Outbox{}).Where("id = ?", unknownTask.ID).Update("status", model.OutboxStatusFailed).Error; err != nil {
			t.Fatal(err)
		}
		if err := h.Write().WithContext(ctx).Model(&model.OutboxTarget{}).Where("outbox_id = ?", unknownTask.ID).Updates(map[string]any{
			"status": model.OutboxTargetStatusFailed, "outcome_unknown": true,
		}).Error; err != nil {
			t.Fatal(err)
		}

		doneTask, err := obSvc.CreateTask(ctx, model.OutboxDraft{
			Name:       "Completed Notice",
			Targets:    []model.OutboxTarget{{ChannelID: string(ch.ID), SessionID: "grp-vip"}},
			Candidates: []model.OutboxCandidateDraft{{Contents: []model.OutboxContentItem{{Type: base.MessageTypeText, Content: "done"}}}},
			Requested:  model.OutboxRequestedDraft,
			Reason:     "done",
			AuthorKind: model.OutboxAuthorRun,
			AuthorID:   string(base.NewRunID()),
			BotID:      string(bot.ID),
			Authorized: true,
			Subject:    auth.LocalAdmin,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := h.Write().WithContext(ctx).Model(&model.Outbox{}).Where("id = ?", doneTask.ID).Updates(map[string]any{
			"status": model.OutboxStatusDone, "updated_at": sqltype.NormalizeTime(now.Add(2 * time.Second)),
		}).Error; err != nil {
			t.Fatal(err)
		}

		paPending, _, err := store.EnqueuePendingAction(ctx, &model.PendingAction{
			RunID: base.NewRunID(), AutomationID: base.NewTaskID(), BotID: bot.ID,
			ToolID: "webhook.manage", ToolTitle: "Create Webhook", DescriptorDigest: "d1",
			ArgsDigest: "a1", CreatedAt: now,
		})
		if err != nil {
			t.Fatal(err)
		}
		paUncertain, _, err := store.EnqueuePendingAction(ctx, &model.PendingAction{
			RunID: base.NewRunID(), AutomationID: base.NewTaskID(), BotID: bot.ID,
			ToolID: "channel.ext.act", ToolTitle: "Uncertain Channel Action", DescriptorDigest: "d2",
			ArgsDigest: "a2", CreatedAt: now,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := h.Write().WithContext(ctx).Model(&model.PendingAction{}).Where("id = ?", paUncertain.ID).Update("state", model.PendingActionStateUncertain).Error; err != nil {
			t.Fatal(err)
		}
		paResolved, _, err := store.EnqueuePendingAction(ctx, &model.PendingAction{
			RunID: base.NewRunID(), AutomationID: base.NewTaskID(), BotID: bot.ID,
			ToolID: "webhook.manage", ToolTitle: "Rejected Action", DescriptorDigest: "d3",
			ArgsDigest: "a3", CreatedAt: now,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := h.Write().WithContext(ctx).Model(&model.PendingAction{}).Where("id = ?", paResolved.ID).Updates(map[string]any{
			"state": model.PendingActionStateRejected, "updated_at": sqltype.NormalizeTime(now.Add(3 * time.Second)),
		}).Error; err != nil {
			t.Fatal(err)
		}

		mustJ := func(s string) sqltype.JSON {
			j, jErr := sqltype.ParseJSON([]byte(s))
			if jErr != nil {
				t.Fatal(jErr)
			}
			return j
		}
		expAuto := model.Automation{
			ID: base.NewTaskID(), BotID: bot.ID, Subject: auth.LocalAdmin, Name: "Expired Once Rule",
			Trigger: "once", Events: sqltype.StringList{}, Enabled: false,
			ScheduleError: "Expired while Bot was disabled; no catch-up run was started",
			Action:        mustJ(`{"kind":"agent","prompt":"hi"}`), SessionRules: mustJ(`[]`), Senders: mustJ(`{}`),
			MessageFilters: mustJ(`[]`), PermissionMode: model.ChatPermissionStandard,
			CreatedAt: now, UpdatedAt: now,
		}
		if err := store.CreateAutomation(ctx, &expAuto); err != nil {
			t.Fatal(err)
		}

		chatSess := model.ChatSession{
			ID: "chat_att_1", Name: "Bot Chat", BotID: string(bot.ID),
			LastMessageTime: now,
		}
		if err := store.CreateChatSession(ctx, chatSess); err != nil {
			t.Fatal(err)
		}
		deferredCards := []model.ActiveDeferredCard{
			{
				SessionID: chatSess.ID,
				BotID:     bot.ID,
				Subject:   auth.LocalAdmin,
				CreatedAt: now,
				Approval: &model.ChatApproval{
					ID:        base.NewAgentEntryID(),
					SessionID: chatSess.ID,
					MessageID: "msg_1",
					BotID:     bot.ID,
					ToolID:    "channel." + string(ch.ID) + ".react",
					ToolTitle: "React Emoji",
					Args:      jsontext.Value(`{"emoji":"ok"}`),
					Status:    model.ChatDeferredStatusDispatching,
					CreatedAt: now,
				},
			},
			{
				SessionID: chatSess.ID,
				Subject:   auth.LocalAdmin,
				CreatedAt: now,
				Question: &model.ChatQuestion{
					ID:        base.NewAgentEntryID(),
					SessionID: chatSess.ID,
					MessageID: "msg_2",
					Questions: []model.Question{{
						ID:       "q1",
						Header:   "Confirm",
						Question: "Proceed?",
						Type:     "single",
						Options:  []model.QuestionOption{{ID: "y", Label: "Yes"}, {ID: "n", Label: "No"}},
					}},
					Status: model.ChatDeferredStatusPending,
				},
			},
		}

		attSvc := attention.New(store, paHTTPAccounts{}, obSvc, stubAttentionDeferred{cards: deferredCards})

		gin.SetMode(gin.TestMode)
		router := gin.New()
		svc := &Service{attention: attSvc, callTimeout: 5 * time.Second}
		api := router.Group("/api/v1", func(c *gin.Context) {
			c.Request = c.Request.WithContext(auth.WithPrincipal(c.Request.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}))
			c.Next()
		})
		svc.initAttentionRouter(api)

		fetch := func(query string) AttentionResp {
			t.Helper()
			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/api/v1/attention"+query, nil)
			router.ServeHTTP(w, req)
			if w.Code != http.StatusOK {
				t.Fatalf("GET /api/v1/attention%s status=%d body=%s", query, w.Code, w.Body.String())
			}
			var envelope struct {
				Data AttentionResp `json:"data"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
				t.Fatalf("decode %s: %v", w.Body.String(), err)
			}
			return envelope.Data
		}

		allResp := fetch("?bucket=all")
		if allResp.Counts.Outbox != 1 || allResp.Counts.Action != 2 || allResp.Counts.Question != 1 || allResp.Counts.Attention != 3 || allResp.Counts.All != 7 {
			t.Fatalf("unexpected counts: %+v", allResp.Counts)
		}
		if len(allResp.Items) != 7 || allResp.NextCursor != "" || allResp.Truncated {
			t.Fatalf("bucket=all len=%d nextCursor=%q truncated=%v", len(allResp.Items), allResp.NextCursor, allResp.Truncated)
		}

		obResp := fetch("?bucket=outbox")
		if len(obResp.Items) != 1 || obResp.Items[0].ID != draftTask.ID || obResp.Items[0].BotName != "Attention Bot" {
			t.Fatalf("bucket=outbox = %+v", obResp.Items)
		}
		if len(obResp.Items[0].Targets) != 1 || obResp.Items[0].Targets[0].SessionName != "VIP Room" || !obResp.Items[0].Targets[0].ChannelOnline {
			t.Fatalf("bucket=outbox target hydration = %+v", obResp.Items[0].Targets)
		}

		actResp := fetch("?bucket=action")
		if len(actResp.Items) != 2 {
			t.Fatalf("bucket=action len=%d, want 2", len(actResp.Items))
		}
		hasPA, hasCA := false, false
		for _, it := range actResp.Items {
			if it.Kind == "pending_action" && it.ID == string(paPending.ID) {
				hasPA = true
			}
			if it.Kind == "chat_approval" && it.Status == model.ChatDeferredStatusDispatching {
				hasCA = true
			}
		}
		if !hasPA || !hasCA {
			t.Fatalf("bucket=action missing expected kinds: hasPA=%v hasCA=%v items=%+v", hasPA, hasCA, actResp.Items)
		}

		qResp := fetch("?bucket=question")
		if len(qResp.Items) != 1 || qResp.Items[0].Kind != "chat_question" {
			t.Fatalf("bucket=question = %+v", qResp.Items)
		}

		attResp := fetch("?bucket=attention")
		kinds := map[string]bool{}
		var outboxAttItem *AttentionItemResp
		for i := range attResp.Items {
			it := &attResp.Items[i]
			kinds[it.Kind] = true
			if it.Kind == "outbox_attention" {
				outboxAttItem = it
			}
		}
		for _, want := range []string{"outbox_attention", "action_uncertain", "automation_expired_once"} {
			if !kinds[want] {
				t.Fatalf("bucket=attention missing kind %q (got %+v)", want, kinds)
			}
		}
		if outboxAttItem == nil || outboxAttItem.Outbox == nil || outboxAttItem.Outbox.ContentPreview != "maybe" {
			t.Fatalf("bucket=attention outbox_attention lost content preview after lifting OutboxHydration: %+v", outboxAttItem)
		}
		if len(outboxAttItem.Targets) != 1 || outboxAttItem.Targets[0].SessionName != "VIP Room" || !outboxAttItem.Targets[0].ChannelOnline || !outboxAttItem.Targets[0].OutcomeUnknown {
			t.Fatalf("bucket=attention outbox_attention lost hydrated abnormal target details: %+v", outboxAttItem.Targets)
		}

		resP1 := fetch("?bucket=resolved&limit=1")
		if len(resP1.Items) != 1 || resP1.NextCursor == "" || resP1.Items[0].ID != string(paResolved.ID) {
			t.Fatalf("resolved page 1 = %+v (nextCursor=%q)", resP1.Items, resP1.NextCursor)
		}
		resP2 := fetch("?bucket=resolved&limit=1&cursor=" + resP1.NextCursor)
		if len(resP2.Items) != 1 || resP2.Items[0].ID != doneTask.ID || resP2.NextCursor != "" {
			t.Fatalf("resolved page 2 = %+v (nextCursor=%q), want only doneTask and no page 3", resP2.Items, resP2.NextCursor)
		}

		var adminPtr, nonAdminPtr atomic.Pointer[eventPrincipal]
		adminPtr.Store(&eventPrincipal{principal: &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}})
		nonAdminPtr.Store(&eventPrincipal{principal: &auth.Principal{Subject: "key_1", Kind: auth.APIKey, AllChannels: true}})
		admitAdmin := admitEvents(&adminPtr)
		admitNonAdmin := admitEvents(&nonAdminPtr)

		paEv := event.Event{Type: event.PendingActionUpdated, Data: jsontext.Value(`{"actionID":"act_1","origin":"background_run"}`)}
		caEv := event.Event{ChatSessionID: chatSess.ID, Type: event.ChatApprovalUpdated, Data: jsontext.Value(`{"sessionID":"chat_att_1","origin":"chat_turn"}`)}
		if !admitAdmin(paEv) || !admitAdmin(caEv) {
			t.Fatal("admin must receive pending_action.updated and chat.approval.updated")
		}
		if admitNonAdmin(paEv) || admitNonAdmin(caEv) {
			t.Fatal("non-admin API key must NEVER receive pending_action.updated or chat.approval.updated")
		}
	})
}
