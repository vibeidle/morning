package db_test

import (
	"context"
	"slices"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func encodeTestJSON(t *testing.T, v any) sqltype.JSON {
	t.Helper()
	encoded, err := sqltype.EncodeJSON(v)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

func seedBot(t *testing.T, store *db.Store, slug, name string) model.Bot {
	t.Helper()
	now := sqltype.NormalizeTime(time.Now())
	row := model.Bot{
		ID:        base.NewBotID(),
		Slug:      slug,
		Name:      name,
		Enabled:   true,
		SoulPath:  model.DefaultBotSoulPath(slug),
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := store.CreateBot(t.Context(), &row); err != nil {
		t.Fatalf("CreateBot(%s): %v", slug, err)
	}
	return row
}

func seedAutomationForBot(t *testing.T, store *db.Store, botID base.BotID, trigger string, enabled bool, nextRun time.Time) model.Automation {
	t.Helper()
	now := sqltype.NormalizeTime(time.Now())
	row := model.Automation{
		ID:             base.NewTaskID(),
		BotID:          botID,
		Subject:        "local_admin",
		Name:           "rule-" + trigger,
		Trigger:        trigger,
		Events:         sqltype.StringList{},
		NextRunAt:      nextRun,
		SessionRules:   encodeTestJSON(t, []model.SessionRules{}),
		MessageFilters: encodeTestJSON(t, []model.MessageFilter{}),
		Senders:        encodeTestJSON(t, model.SenderSelection{}),
		Action:         encodeTestJSON(t, model.AutomationAction{Kind: "script", Code: "export default () => ({})"}),
		PermissionMode: model.ChatPermissionStandard,
		Enabled:        enabled,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	if trigger == "once" {
		row.At = nextRun
	}
	if trigger == "interval" {
		row.EverySeconds = 60
	}
	if trigger == "cron" {
		row.Cron = "*/5 * * * *"
	}
	if trigger == "event" {
		row.Events = sqltype.StringList{"custom.ping"}
	}
	if err := store.CreateAutomation(t.Context(), &row); err != nil {
		t.Fatalf("CreateAutomation: %v", err)
	}
	return row
}

func TestBotCRUDAndDeleteConflict(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		bot := seedBot(t, store, "ops-helper", "Ops Helper")

		got, err := store.Bot(ctx, bot.ID)
		if err != nil {
			t.Fatalf("Bot: %v", err)
		}
		if got.Slug != "ops-helper" || got.Name != "Ops Helper" || !got.Enabled || got.StopEpoch != 0 {
			t.Fatalf("unexpected bot: %+v", got)
		}

		dup := bot
		dup.ID = base.NewBotID()
		if err := store.CreateBot(ctx, &dup); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("duplicate slug err = %v, want ErrConflict", err)
		}

		auto := seedAutomationForBot(t, store, bot.ID, "manual", true, time.Time{})
		sessID := string(base.NewBuiltinSessionID())
		if err := store.CreateChatSession(ctx, model.ChatSession{
			ID:    sessID,
			BotID: string(bot.ID),
			Name:  "bot-chat",
		}); err != nil {
			t.Fatalf("CreateChatSession: %v", err)
		}

		err = store.DeleteBot(ctx, bot.ID)
		if !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("DeleteBot with references err = %v, want ErrConflict", err)
		}
		refErr, ok := errors.AsType[*model.BotReferenceConflictError](err)
		if !ok {
			t.Fatalf("expected *model.BotReferenceConflictError, got %T", err)
		}
		if !slices.Contains(refErr.References.AutomationIDs, string(auto.ID)) {
			t.Fatalf("missing automation reference: %+v", refErr.References)
		}
		if !slices.Contains(refErr.References.ChatSessionIDs, sessID) {
			t.Fatalf("missing chat session reference: %+v", refErr.References)
		}

		if err := store.DeleteAutomation(ctx, auto.ID); err != nil {
			t.Fatal(err)
		}
		if err := store.DeleteChatSession(ctx, sessID); err != nil {
			t.Fatal(err)
		}
		if err := store.DeleteBot(ctx, bot.ID); err != nil {
			t.Fatalf("DeleteBot after unlinking: %v", err)
		}
		if _, err := store.Bot(ctx, bot.ID); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("Bot after delete err = %v, want ErrNotFound", err)
		}
	})
}

func TestEffectiveEnabledPredicateAcrossReaders(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		now := sqltype.NormalizeTime(time.Now())
		enabledBot := seedBot(t, store, "active-bot", "Active Bot")
		disabledBot := seedBot(t, store, "paused-bot", "Paused Bot")
		if _, err := store.DisableBot(ctx, disabledBot.ID, now); err != nil {
			t.Fatalf("DisableBot: %v", err)
		}
		danglingBotID := base.NewBotID()
		seedRawDangling := func(trigger string, nextRun time.Time) model.Automation {
			t.Helper()
			row := model.Automation{
				ID:             base.NewTaskID(),
				BotID:          danglingBotID,
				Subject:        "local_admin",
				Name:           "dangling-" + trigger,
				Trigger:        trigger,
				Events:         sqltype.StringList{},
				NextRunAt:      nextRun,
				SessionRules:   encodeTestJSON(t, []model.SessionRules{}),
				MessageFilters: encodeTestJSON(t, []model.MessageFilter{}),
				Senders:        encodeTestJSON(t, model.SenderSelection{}),
				Action:         encodeTestJSON(t, model.AutomationAction{Kind: "script", Code: "export default () => ({})"}),
				PermissionMode: model.ChatPermissionStandard,
				Enabled:        true,
				CreatedAt:      now,
				UpdatedAt:      now,
			}
			if trigger == "once" {
				row.At = nextRun
			}
			if trigger == "event" {
				row.Events = sqltype.StringList{"custom.ping"}
			}
			if err := h.Write().WithContext(ctx).Create(&row).Error; err != nil {
				t.Fatal(err)
			}
			return row
		}

		due := now.Add(-time.Minute)
		standaloneMsg := seedAutomationForBot(t, store, "", "message", true, time.Time{})
		activeMsg := seedAutomationForBot(t, store, enabledBot.ID, "message", true, time.Time{})
		disabledBotMsg := seedAutomationForBot(t, store, disabledBot.ID, "message", true, time.Time{})
		danglingMsg := seedRawDangling("message", time.Time{})

		activeSched := seedAutomationForBot(t, store, enabledBot.ID, "once", true, due)
		disabledBotSched := seedAutomationForBot(t, store, disabledBot.ID, "once", true, due)
		danglingSched := seedRawDangling("once", due)

		activeEvent := seedAutomationForBot(t, store, enabledBot.ID, "event", true, time.Time{})
		disabledBotEvent := seedAutomationForBot(t, store, disabledBot.ID, "event", true, time.Time{})
		danglingEvent := seedRawDangling("event", time.Time{})

		msgs, err := store.MessageAutomations(ctx)
		if err != nil {
			t.Fatal(err)
		}
		msgIDs := make([]base.TaskID, 0, len(msgs))
		for _, m := range msgs {
			msgIDs = append(msgIDs, m.ID)
		}
		if !slices.Contains(msgIDs, standaloneMsg.ID) || !slices.Contains(msgIDs, activeMsg.ID) {
			t.Fatalf("expected standalone and active bot message rules, got %v", msgIDs)
		}
		if slices.Contains(msgIDs, disabledBotMsg.ID) || slices.Contains(msgIDs, danglingMsg.ID) {
			t.Fatalf("disabled or dangling bot message rule leaked: %v", msgIDs)
		}

		scheds, err := store.ScheduledAutomations(ctx, now)
		if err != nil {
			t.Fatal(err)
		}
		schedIDs := make([]base.TaskID, 0, len(scheds))
		for _, sc := range scheds {
			schedIDs = append(schedIDs, sc.ID)
		}
		if !slices.Contains(schedIDs, activeSched.ID) {
			t.Fatalf("expected active bot schedule, got %v", schedIDs)
		}
		if slices.Contains(schedIDs, disabledBotSched.ID) || slices.Contains(schedIDs, danglingSched.ID) {
			t.Fatalf("disabled or dangling bot schedule leaked: %v", schedIDs)
		}

		events, err := store.EventAutomations(ctx)
		if err != nil {
			t.Fatal(err)
		}
		eventIDs := make([]base.TaskID, 0, len(events))
		for _, ev := range events {
			eventIDs = append(eventIDs, ev.ID)
		}
		if !slices.Contains(eventIDs, activeEvent.ID) {
			t.Fatalf("expected active bot event rule, got %v", eventIDs)
		}
		if slices.Contains(eventIDs, disabledBotEvent.ID) || slices.Contains(eventIDs, danglingEvent.ID) {
			t.Fatalf("disabled or dangling bot event rule leaked: %v", eventIDs)
		}

		cfgJSON := encodeTestJSON(t, model.RunConfig{Name: "once", Subject: "local_admin"})
		for _, blockedID := range []base.TaskID{disabledBotSched.ID, danglingSched.ID} {
			_, err := store.AdmitImmediate(ctx, model.RunAssignment{
				ID:           base.NewRunID(),
				AutomationID: blockedID,
				Lane:         string(blockedID),
				Subject:      "local_admin",
				OriginKind:   model.RunOriginSchedule,
				Config:       cfgJSON,
			}, nil, func(_ context.Context, tx *db.ImmediateTx) error {
				return tx.ConsumeOnceSchedule(blockedID, now)
			})
			if !errors.Is(err, errors.ErrConflict) {
				t.Fatalf("ConsumeOnceSchedule(%s) err = %v, want ErrConflict", blockedID, err)
			}
		}

		ch, err := store.EnsureChannel(ctx, "test", "bot-ev")
		if err != nil {
			t.Fatal(err)
		}
		if err := store.InitializeEventConsumer(ctx, "tasks"); err != nil {
			t.Fatal(err)
		}
		evLog := model.EventLog{Type: model.MessageCreated, ChannelID: ch.ID, SessionID: "s1", MessageID: "m1", SenderID: "u1", Time: now}
		if err := store.AppendEvent(ctx, &evLog); err != nil {
			t.Fatal(err)
		}
		rows := []model.EventExecution{
			{Sequence: evLog.Sequence, AutomationID: disabledBotMsg.ID, BotID: string(disabledBot.ID), ChannelID: ch.ID, SessionID: "s1", Type: model.MessageCreated, MessageID: "m1", Coalesce: "latest", Status: "queued", Attempts: encodeTestJSON(t, []model.EventAttempt{})},
			{Sequence: evLog.Sequence, AutomationID: danglingMsg.ID, BotID: string(danglingBotID), ChannelID: ch.ID, SessionID: "s1", Type: model.MessageCreated, MessageID: "m1", Coalesce: "latest", Status: "queued", Attempts: encodeTestJSON(t, []model.EventAttempt{})},
		}
		if err := store.AssignEvent(ctx, "tasks", evLog.Sequence, rows); err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			if r.Status != "rejected" {
				t.Fatalf("AssignEvent(%s) status = %q, want rejected", r.AutomationID, r.Status)
			}
		}
	})
}

func TestDisableBotCancelsAutoWorkPreservesDraftsAndApprovedSends(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		now := sqltype.NormalizeTime(time.Now())
		ch, err := store.EnsureChannel(ctx, "test", "bot-disable")
		if err != nil {
			t.Fatal(err)
		}
		bot := seedBot(t, store, "sales-bot", "Sales Bot")
		auto := seedAutomationForBot(t, store, bot.ID, "message", true, time.Time{})

		cfgJSON := encodeTestJSON(t, model.RunConfig{Name: "run", Subject: "local_admin", BotID: bot.ID})
		queuedRun, err := store.AdmitAssignment(ctx, model.RunAssignment{
			ID:           base.NewRunID(),
			AutomationID: auto.ID,
			BotID:        string(bot.ID),
			Lane:         string(auto.ID),
			Subject:      "local_admin",
			OriginKind:   model.RunOriginAPI,
			Config:       cfgJSON,
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		claimedRun, err := store.AdmitImmediate(ctx, model.RunAssignment{
			ID:           base.NewRunID(),
			AutomationID: auto.ID,
			BotID:        string(bot.ID),
			Lane:         "in-flight-lane",
			Subject:      "local_admin",
			OriginKind:   model.RunOriginMessage,
			Config:       cfgJSON,
		}, nil)
		if err != nil {
			t.Fatal(err)
		}

		if err := store.InitializeEventConsumer(ctx, "tasks"); err != nil {
			t.Fatal(err)
		}
		evLog := model.EventLog{Type: model.MessageCreated, ChannelID: ch.ID, SessionID: "room", MessageID: "m1", SenderID: "u1", Time: now}
		if err := store.AppendEvent(ctx, &evLog); err != nil {
			t.Fatal(err)
		}
		evRows := []model.EventExecution{{
			Sequence:     evLog.Sequence,
			AutomationID: auto.ID,
			BotID:        string(bot.ID),
			ChannelID:    ch.ID,
			SessionID:    "room",
			Type:         model.MessageCreated,
			MessageID:    "m1",
			Coalesce:     "latest",
			Status:       "queued",
			Attempts:     encodeTestJSON(t, []model.EventAttempt{}),
		}}
		if err := store.AssignEvent(ctx, "tasks", evLog.Sequence, evRows); err != nil {
			t.Fatal(err)
		}

		candJSON := encodeTestJSON(t, []model.OutboxContentItem{{Type: "text", Content: "hi"}})
		draftOutbox := &model.Outbox{
			Requested: model.OutboxRequestedDraft, Status: model.OutboxStatusDraft,
			HoldReason: model.OutboxHoldApprovalRequired, AuthorKind: model.OutboxAuthorRun,
			BotID: string(bot.ID), AutomationID: string(auto.ID),
		}
		if _, err := store.CreateOutbox(ctx, draftOutbox, []model.OutboxTarget{{ChannelID: string(ch.ID), SessionID: "s-draft"}}, []model.OutboxCandidate{{Contents: candJSON}}); err != nil {
			t.Fatal(err)
		}
		approvedOutbox := &model.Outbox{
			Requested: model.OutboxRequestedSend, Status: model.OutboxStatusPending,
			ApprovedBy: "local_admin", AuthorKind: model.OutboxAuthorRun,
			BotID: string(bot.ID), AutomationID: string(auto.ID),
		}
		if _, err := store.CreateOutbox(ctx, approvedOutbox, []model.OutboxTarget{{ChannelID: string(ch.ID), SessionID: "s-approved"}}, []model.OutboxCandidate{{Contents: candJSON}}); err != nil {
			t.Fatal(err)
		}
		autoPending := &model.Outbox{
			Requested: model.OutboxRequestedSend, Status: model.OutboxStatusPending,
			AuthorKind: model.OutboxAuthorRun, BotID: string(bot.ID), AutomationID: string(auto.ID),
		}
		if _, err := store.CreateOutbox(ctx, autoPending, []model.OutboxTarget{{ChannelID: string(ch.ID), SessionID: "s-auto"}}, []model.OutboxCandidate{{Contents: candJSON}}); err != nil {
			t.Fatal(err)
		}
		autoRunning := &model.Outbox{
			Requested: model.OutboxRequestedSend, Status: model.OutboxStatusRunning,
			AuthorKind: model.OutboxAuthorRun, BotID: string(bot.ID), AutomationID: string(auto.ID),
		}
		if _, err := store.CreateOutbox(ctx, autoRunning, []model.OutboxTarget{
			{ChannelID: string(ch.ID), SessionID: "s-done", Status: model.OutboxTargetStatusDone},
			{ChannelID: string(ch.ID), SessionID: "s-wait", Status: model.OutboxTargetStatusPending},
		}, []model.OutboxCandidate{{Contents: candJSON}}); err != nil {
			t.Fatal(err)
		}
		future := now.Add(time.Hour)
		autoScheduled := &model.Outbox{
			Requested: model.OutboxRequestedSend, Status: model.OutboxStatusScheduled, ScheduledAt: &future,
			AuthorKind: model.OutboxAuthorRun, BotID: string(bot.ID), AutomationID: string(auto.ID),
		}
		if _, err := store.CreateOutbox(ctx, autoScheduled, []model.OutboxTarget{{ChannelID: string(ch.ID), SessionID: "s-sched"}}, []model.OutboxCandidate{{Contents: candJSON}}); err != nil {
			t.Fatal(err)
		}

		res, err := store.DisableBot(ctx, bot.ID, now)
		if err != nil {
			t.Fatalf("DisableBot: %v", err)
		}
		if res.Bot.Enabled || res.StopEpoch != 1 {
			t.Fatalf("expected enabled=false stopEpoch=1, got %+v", res)
		}
		if res.CanceledQueuedRuns != 1 || res.CanceledEvents != 1 || res.CanceledOutboxTargets != 3 {
			t.Fatalf("unexpected cancel counts: %+v", res)
		}
		if !slices.Contains(res.ClaimedRunIDs, claimedRun.ID) {
			t.Fatalf("expected claimed run %s in ClaimedRunIDs: %v", claimedRun.ID, res.ClaimedRunIDs)
		}

		gotQueued, err := store.Assignment(ctx, queuedRun.ID)
		if err != nil || gotQueued.Status != "canceled" {
			t.Fatalf("queued run not canceled: %+v %v", gotQueued, err)
		}
		gotDraft, err := store.OutboxTaskWithTargets(ctx, draftOutbox.ID)
		if err != nil || gotDraft.Task.Status != model.OutboxStatusDraft || gotDraft.Targets[0].Status != model.OutboxTargetStatusPending {
			t.Fatalf("draft outbox was modified: %+v %v", gotDraft, err)
		}
		gotApproved, err := store.OutboxTaskWithTargets(ctx, approvedOutbox.ID)
		if err != nil || gotApproved.Task.Status != model.OutboxStatusPending || gotApproved.Targets[0].Status != model.OutboxTargetStatusPending {
			t.Fatalf("approved outbox was modified: %+v %v", gotApproved, err)
		}
		gotAutoPending, err := store.OutboxTaskWithTargets(ctx, autoPending.ID)
		if err != nil || gotAutoPending.Task.Status != model.OutboxStatusCanceled || gotAutoPending.Targets[0].Status != model.OutboxTargetStatusCanceled {
			t.Fatalf("autoPending not canceled: %+v %v", gotAutoPending, err)
		}
		gotAutoRunning, err := store.OutboxTaskWithTargets(ctx, autoRunning.ID)
		if err != nil || gotAutoRunning.Task.Status != model.OutboxStatusPartial || gotAutoRunning.Targets[0].Status != model.OutboxTargetStatusDone || gotAutoRunning.Targets[1].Status != model.OutboxTargetStatusCanceled {
			t.Fatalf("autoRunning not recalculated to partial: %+v %v", gotAutoRunning, err)
		}
		gotAutoSched, err := store.OutboxTaskWithTargets(ctx, autoScheduled.ID)
		if err != nil || gotAutoSched.Task.Status != model.OutboxStatusCanceled || gotAutoSched.Targets[0].Status != model.OutboxTargetStatusCanceled {
			t.Fatalf("autoScheduled not canceled: %+v %v", gotAutoSched, err)
		}
	})
}
