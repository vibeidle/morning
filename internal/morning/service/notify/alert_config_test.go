package notify_test

import (
	"context"
	"encoding/json/v2"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/notify"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func createTestAutomationForAlert(t *testing.T, store *db.Store, name string, enabled bool, botID base.BotID, now time.Time) model.Automation {
	t.Helper()
	auto := model.Automation{
		ID:             base.NewTaskID(),
		Name:           name,
		BotID:          botID,
		Trigger:        "cron",
		Enabled:        enabled,
		Subject:        "admin",
		Action:         mustSQLJSON(t, `{}`),
		SessionRules:   mustSQLJSON(t, `[]`),
		MessageFilters: mustSQLJSON(t, `[]`),
		Events:         sqltype.StringList{},
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	if err := store.CreateAutomation(t.Context(), &auto); err != nil {
		t.Fatalf("CreateAutomation(%s): %v", name, err)
	}
	return auto
}

func addTestAutomationRun(t *testing.T, store *db.Store, clk *fakeClock, auto model.Automation, status string) base.RunID {
	t.Helper()
	ctx := t.Context()
	clk.Advance(time.Second)
	row, err := store.AdmitImmediate(ctx, model.RunAssignment{
		ID:           base.NewRunID(),
		AutomationID: auto.ID,
		BotID:        string(auto.BotID),
		Lane:         string(auto.ID),
		Subject:      "admin",
		OriginKind:   model.RunOriginSchedule,
		RunKind:      model.RunKindAutomation,
		Config:       mustSQLJSON(t, `{}`),
	}, nil)
	if err != nil {
		t.Fatalf("AdmitImmediate: %v", err)
	}
	if err := store.SettleAssignment(ctx, row.ID, status, "err", clk.Now(), "", true); err != nil {
		t.Fatalf("SettleAssignment: %v", err)
	}
	return row.ID
}

// TestAlertConfigDefaultsPartialMergeAndFallbacks verifies defaults, partial JSON merge, corrupt/out-of-range fallbacks, and unknown kind handling.
func TestAlertConfigDefaultsPartialMergeAndFallbacks(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		svc := notify.New(store, nil, notify.Options{DisableTimers: true})

		if _, err := svc.UpdateConfig(ctx, model.DefaultNotificationConfig()); err != nil {
			t.Fatalf("UpdateConfig: %v", err)
		}
		got, err := svc.AlertConfig(ctx)
		if err != nil {
			t.Fatalf("AlertConfig default: %v", err)
		}
		want := model.DefaultNotificationAlertConfig()
		if got != want {
			t.Fatalf("AlertConfig default = %+v, want %+v", got, want)
		}
		if !got.KindEnabled("unknown_future_kind") {
			t.Fatalf("KindEnabled(unknown_future_kind) = false, want true")
		}

		if err := store.SetSetting(ctx, model.SettingNotificationsAlertConfig, `{"channelOffline":{"enabled":false},"automationFailures":{"threshold":7}}`, "partial"); err != nil {
			t.Fatalf("SetSetting partial: %v", err)
		}
		got, err = svc.AlertConfig(ctx)
		if err != nil {
			t.Fatalf("AlertConfig partial: %v", err)
		}
		if got.ChannelOffline.Enabled || !got.AutomationFailures.Enabled || got.AutomationFailures.Threshold != 7 || !got.OutboxFailed.Enabled || !got.WebhookDrop.Enabled || !got.RepeatReminders {
			t.Fatalf("AlertConfig partial merge = %+v", got)
		}

		if err := store.SetSetting(ctx, model.SettingNotificationsAlertConfig, `{corrupt`, "corrupt"); err != nil {
			t.Fatalf("SetSetting corrupt: %v", err)
		}
		got, err = svc.AlertConfig(ctx)
		if err != nil || got != want {
			t.Fatalf("AlertConfig corrupt = (%+v, %v), want defaults", got, err)
		}

		if err := store.SetSetting(ctx, model.SettingNotificationsAlertConfig, `{"channelOffline":{"enabled":false},"automationFailures":{"enabled":true,"threshold":25},"outboxFailed":{"enabled":true},"webhookDrop":{"enabled":true},"repeatReminders":false}`, "out-of-range"); err != nil {
			t.Fatalf("SetSetting out-of-range: %v", err)
		}
		got, err = svc.AlertConfig(ctx)
		if err != nil || got != want {
			t.Fatalf("AlertConfig out-of-range = (%+v, %v), want defaults", got, err)
		}

		bad := want
		bad.AutomationFailures.Threshold = 0
		if _, err := svc.UpdateAlertConfig(ctx, bad); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("UpdateAlertConfig(threshold=0) err = %v, want ErrInvalidArgument", err)
		}
		bad.AutomationFailures.Threshold = 21
		if _, err := svc.UpdateAlertConfig(ctx, bad); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("UpdateAlertConfig(threshold=21) err = %v, want ErrInvalidArgument", err)
		}
	})
}

// TestAlertConfigDisableReenableAckAllAndBurst verifies disabling hides and silences without deleting rows,
// re-enabling restores state and notifies unnotified rows once, AckAll skips hidden kinds, and burst flushing skips disabled kinds.
func TestAlertConfigDisableReenableAckAllAndBurst(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		t0 := time.Date(2027, 1, 2, 9, 0, 0, 0, time.UTC)
		clk := newFakeClock(t0)
		ev := &fakeEvents{}
		svc := notify.New(store, ev, notify.Options{
			Clock:         clk.Now,
			BurstWindow:   15 * time.Second,
			DisableTimers: true,
		})

		chA := createTestChannel(t, store, "Channel A", "telegram")
		chB := createTestChannel(t, store, "Channel B", "slack")
		chC := createTestChannel(t, store, "Channel C", "feishu")

		sinceA := t0.Add(-5 * time.Minute)
		svc.HandleEvent(ctx, event.Event{Type: event.ChannelOffline, ChannelID: string(chA.ID), Data: mustJSON(t, map[string]any{"since": sinceA})})
		clk.Advance(15 * time.Second)
		svc.FlushAlertBurst(ctx)
		ackA, err := svc.Ack(ctx, "ops:channel_offline:"+string(chA.ID), true, nil)
		if err != nil || ackA.AcknowledgedAt == nil {
			t.Fatalf("Ack(chA): (%+v, %v)", ackA, err)
		}
		ev.reset()

		cfg := model.DefaultNotificationAlertConfig()
		cfg.ChannelOffline.Enabled = false
		if _, err := svc.UpdateAlertConfig(ctx, cfg); err != nil {
			t.Fatalf("disable channelOffline: %v", err)
		}
		if snap, err := svc.Alerts(ctx); err != nil || snap.ActiveCount != 0 || snap.UnacknowledgedCount != 0 {
			t.Fatalf("Alerts while channelOffline disabled = (%+v, %v), want empty", snap, err)
		}
		if ev.count(event.SystemNotificationHealth) == 0 {
			t.Fatalf("UpdateAlertConfig must publish system.notification_health")
		}

		ev.reset()
		svc.HandleEvent(ctx, event.Event{Type: event.ChannelOffline, ChannelID: string(chB.ID)})
		svc.HandleEvent(ctx, event.Event{Type: event.ChannelOffline, ChannelID: string(chC.ID)})
		clk.Advance(15 * time.Second)
		svc.FlushAlertBurst(ctx)
		if snap, _ := svc.Alerts(ctx); snap.ActiveCount != 0 {
			t.Fatalf("Alerts after B/C offline while disabled = %+v, want 0", snap)
		}
		if ev.count(event.SystemAlert) != 0 {
			t.Fatalf("disabled channelOffline emitted %d system.alert events, want 0", ev.count(event.SystemAlert))
		}
		svc.HandleEvent(ctx, event.Event{Type: event.ChannelStatus, ChannelID: string(chC.ID), Data: mustJSON(t, map[string]any{"online": true})})
		if ev.count(event.SystemAlert) != 0 {
			t.Fatalf("recovery while disabled emitted %d system.alert events, want 0", ev.count(event.SystemAlert))
		}

		wh := model.Webhook{
			ID:       base.NewWebhookID(),
			Name:     "ops-hook",
			URL:      "https://example.test/hook",
			Secret:   "whsec_dGVzdA==",
			Scope:    mustSQLJSON(t, `{}`),
			Events:   sqltype.StringList{event.SystemAlert},
			Status:   "enabled",
			Metadata: mustSQLJSON(t, `{}`),
		}
		if err := store.SaveWebhook(ctx, &wh, true); err != nil {
			t.Fatalf("SaveWebhook: %v", err)
		}
		_ = store.RecordWebhookDropWindow(ctx, wh.ID, clk.Now().Add(-time.Minute), clk.Now(), 3)
		svc.OnWebhookDropRecorded(ctx, wh.ID)
		clk.Advance(15 * time.Second)
		svc.FlushAlertBurst(ctx)

		ackedCount, err := svc.AckAll(ctx)
		if err != nil || ackedCount != 1 {
			t.Fatalf("AckAll while channelOffline disabled = (%d, %v), want 1 (only webhook_drop)", ackedCount, err)
		}
		ev.reset()

		cfg.ChannelOffline.Enabled = true
		if _, err := svc.UpdateAlertConfig(ctx, cfg); err != nil {
			t.Fatalf("re-enable channelOffline: %v", err)
		}
		snap, err := svc.Alerts(ctx)
		if err != nil || snap.ActiveCount != 3 || snap.UnacknowledgedCount != 1 {
			t.Fatalf("Alerts after re-enable = (%+v, %v), want active=3 unacked=1", snap, err)
		}
		byKey := map[string]model.NotificationAlert{}
		for _, it := range snap.Items {
			byKey[it.DedupKey] = it
		}
		gotA := byKey["ops:channel_offline:"+string(chA.ID)]
		if gotA.AcknowledgedAt == nil || !gotA.AcknowledgedAt.Equal(*ackA.AcknowledgedAt) || !gotA.FirstTriggeredAt.Equal(sinceA) {
			t.Fatalf("A state not preserved across disable/re-enable: %+v", gotA)
		}
		gotB := byKey["ops:channel_offline:"+string(chB.ID)]
		if gotB.AcknowledgedAt != nil {
			t.Fatalf("B was wrongly acknowledged by AckAll while hidden: %+v", gotB)
		}
		if _, existsC := byKey["ops:channel_offline:"+string(chC.ID)]; existsC {
			t.Fatalf("C should have been removed on recovery while disabled")
		}

		clk.Advance(15 * time.Second)
		svc.FlushAlertBurst(ctx)
		alertsEmitted := ev.ofType(event.SystemAlert)
		if len(alertsEmitted) != 1 {
			t.Fatalf("re-enable burst emitted %d system.alert events, want 1 (for B only)", len(alertsEmitted))
		}

		ev.reset()
		chD := createTestChannel(t, store, "Channel D", "discord")
		svc.HandleEvent(ctx, event.Event{Type: event.ChannelOffline, ChannelID: string(chD.ID)})
		clk.Advance(5 * time.Second)
		cfg.ChannelOffline.Enabled = false
		if _, err := svc.UpdateAlertConfig(ctx, cfg); err != nil {
			t.Fatalf("disable channelOffline within 15s: %v", err)
		}
		clk.Advance(10 * time.Second)
		svc.FlushAlertBurst(ctx)
		if ev.count(event.SystemAlert) != 0 {
			t.Fatalf("alert disabled within 15s burst window still emitted %d system.alert events", ev.count(event.SystemAlert))
		}
		rowD, err := store.NotificationState(ctx, "ops:channel_offline:"+string(chD.ID))
		if err != nil || rowD.LastNotifiedAt != nil {
			t.Fatalf("D should remain unnotified in DB: (%+v, %v)", rowD, err)
		}
	})
}

// TestAlertConfigDisableChannelOfflineStopsOutboxSuppression verifies outbox failures raise independent alerts when channel_offline is disabled.
func TestAlertConfigDisableChannelOfflineStopsOutboxSuppression(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		t0 := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)
		clk := newFakeClock(t0)
		ev := &fakeEvents{}
		svc := notify.New(store, ev, notify.Options{
			Clock:         clk.Now,
			BurstWindow:   15 * time.Second,
			DisableTimers: true,
		})

		ch := createTestChannel(t, store, "Offline Slack", "slack")
		svc.HandleEvent(ctx, event.Event{Type: event.ChannelOffline, ChannelID: string(ch.ID)})
		clk.Advance(15 * time.Second)
		svc.FlushAlertBurst(ctx)

		cfg := model.DefaultNotificationAlertConfig()
		cfg.ChannelOffline.Enabled = false
		if _, err := svc.UpdateAlertConfig(ctx, cfg); err != nil {
			t.Fatalf("UpdateAlertConfig: %v", err)
		}
		ev.reset()

		ob := createTestOutbox(t, store, handle, model.OutboxStatusFailed, []model.OutboxTarget{
			{Position: 0, ChannelID: string(ch.ID), SessionID: "s1", Status: model.OutboxTargetStatusFailed, Error: "offline"},
		})
		svc.HandleEvent(ctx, event.Event{
			Type: event.OutboxFinished,
			Data: mustJSON(t, model.OutboxFinished{OutboxID: ob.ID, Status: model.OutboxStatusFailed, AuthorID: "admin"}),
		})
		clk.Advance(30 * time.Second)
		svc.FlushOutboxWindow(ctx)
		clk.Advance(15 * time.Second)
		svc.FlushAlertBurst(ctx)

		snap, err := svc.Alerts(ctx)
		if err != nil || snap.ActiveCount != 1 || snap.Items[0].Kind != model.NotificationKindOutboxFailed {
			t.Fatalf("Alerts = (%+v, %v), want 1 outbox_failed alert", snap, err)
		}
		if ev.count(event.SystemAlert) != 1 {
			t.Fatalf("system.alert count = %d, want 1", ev.count(event.SystemAlert))
		}
		offRow, err := store.NotificationState(ctx, "ops:channel_offline:"+string(ch.ID))
		if err != nil || offRow.SuppressedCount != 0 {
			t.Fatalf("channel_offline suppressed_count = %d (err=%v), want 0 when channel_offline is disabled", offRow.SuppressedCount, err)
		}
	})
}

// TestAlertConfigAutomationThresholdImmediateEvaluation verifies immediate recalculation on threshold change,
// silent removal without clear watermarks on raise, ack/timestamp preservation, disabled rule/bot filtering, and clear watermark respect.
func TestAlertConfigAutomationThresholdImmediateEvaluation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		t0 := time.Date(2027, 1, 2, 11, 0, 0, 0, time.UTC)
		clk := newFakeClock(t0)
		ev := &fakeEvents{}
		svc := notify.New(store, ev, notify.Options{
			Clock:         clk.Now,
			BurstWindow:   15 * time.Second,
			DisableTimers: true,
		})

		autoA := createTestAutomationForAlert(t, store, "Rule A", true, "", clk.Now())
		autoB := createTestAutomationForAlert(t, store, "Rule B Disabled", false, "", clk.Now())
		disabledBot := model.Bot{
			ID:        base.NewBotID(),
			Slug:      "paused-bot",
			Name:      "Paused Bot",
			Enabled:   true,
			SoulPath:  model.DefaultBotSoulPath("paused-bot"),
			CreatedAt: clk.Now(),
			UpdatedAt: clk.Now(),
		}
		if err := store.CreateBot(ctx, &disabledBot); err != nil {
			t.Fatalf("CreateBot: %v", err)
		}
		autoC := createTestAutomationForAlert(t, store, "Rule C Disabled Bot", true, disabledBot.ID, clk.Now())

		for range 4 {
			addTestAutomationRun(t, store, clk, autoB, "failed")
			addTestAutomationRun(t, store, clk, autoC, "failed")
		}
		if _, err := store.UpdateBot(ctx, disabledBot.ID, map[string]any{"enabled": false}); err != nil {
			t.Fatalf("UpdateBot(disable): %v", err)
		}

		for range 3 {
			rid := addTestAutomationRun(t, store, clk, autoA, "failed")
			svc.HandleEvent(ctx, event.Event{Type: event.RunFinished, Data: mustJSON(t, model.RunFinished{RunID: rid, AutomationID: string(autoA.ID), Status: "failed"})})
		}
		clk.Advance(15 * time.Second)
		svc.FlushAlertBurst(ctx)
		if snap, _ := svc.Alerts(ctx); snap.ActiveCount != 1 {
			t.Fatalf("after 3 fails activeCount = %d, want 1", snap.ActiveCount)
		}
		ev.reset()

		cfg := model.DefaultNotificationAlertConfig()
		cfg.AutomationFailures.Threshold = 5
		if _, err := svc.UpdateAlertConfig(ctx, cfg); err != nil {
			t.Fatalf("UpdateAlertConfig(threshold=5): %v", err)
		}
		if snap, _ := svc.Alerts(ctx); snap.ActiveCount != 0 {
			t.Fatalf("after raising threshold to 5 activeCount = %d, want 0", snap.ActiveCount)
		}
		if ev.count(event.SystemAlert) != 0 {
			t.Fatalf("raising threshold emitted %d recovery system.alert events, want 0", ev.count(event.SystemAlert))
		}

		r4 := addTestAutomationRun(t, store, clk, autoA, "failed")
		svc.HandleEvent(ctx, event.Event{Type: event.RunFinished, Data: mustJSON(t, model.RunFinished{RunID: r4, AutomationID: string(autoA.ID), Status: "failed"})})
		if snap, _ := svc.Alerts(ctx); snap.ActiveCount != 0 {
			t.Fatalf("at 4 fails with threshold 5 activeCount = %d, want 0", snap.ActiveCount)
		}

		ev.reset()
		cfg.AutomationFailures.Threshold = 3
		if _, err := svc.UpdateAlertConfig(ctx, cfg); err != nil {
			t.Fatalf("UpdateAlertConfig(threshold=3): %v", err)
		}
		snap, _ := svc.Alerts(ctx)
		if snap.ActiveCount != 1 || snap.Items[0].SourceID != string(autoA.ID) || snap.Items[0].OccurrenceCount != 4 {
			t.Fatalf("after lowering threshold to 3 alerts = %+v, want only Rule A with count=4", snap)
		}
		clk.Advance(15 * time.Second)
		svc.FlushAlertBurst(ctx)
		if ev.count(event.SystemAlert) != 1 {
			t.Fatalf("lowering threshold burst emitted %d system.alert events, want 1", ev.count(event.SystemAlert))
		}

		ev.reset()
		cfg.AutomationFailures.Threshold = 5
		if _, err := svc.UpdateAlertConfig(ctx, cfg); err != nil {
			t.Fatalf("UpdateAlertConfig(threshold=5 again): %v", err)
		}
		if snap, _ := svc.Alerts(ctx); snap.ActiveCount != 0 {
			t.Fatalf("after raising threshold to 5 again activeCount = %d, want 0", snap.ActiveCount)
		}
		r5 := addTestAutomationRun(t, store, clk, autoA, "failed")
		svc.HandleEvent(ctx, event.Event{Type: event.RunFinished, Data: mustJSON(t, model.RunFinished{RunID: r5, AutomationID: string(autoA.ID), Status: "failed"})})
		clk.Advance(15 * time.Second)
		svc.FlushAlertBurst(ctx)
		snap, _ = svc.Alerts(ctx)
		if snap.ActiveCount != 1 || snap.Items[0].OccurrenceCount != 5 || ev.count(event.SystemAlert) != 1 {
			t.Fatalf("5th total failure must alert (no watermark written on raise): snap=%+v events=%d", snap, ev.count(event.SystemAlert))
		}

		clk.Advance(5 * time.Minute)
		acked, err := svc.Ack(ctx, snap.Items[0].DedupKey, true, nil)
		if err != nil || acked.AcknowledgedAt == nil {
			t.Fatalf("Ack: (%+v, %v)", acked, err)
		}
		prevLastOcc := acked.LastOccurredAt
		clk.Advance(5 * time.Minute)
		cfg.AutomationFailures.Threshold = 4
		if _, err := svc.UpdateAlertConfig(ctx, cfg); err != nil {
			t.Fatalf("UpdateAlertConfig(threshold=4): %v", err)
		}
		snapAfter, _ := svc.Alerts(ctx)
		if snapAfter.ActiveCount != 1 || snapAfter.Items[0].AcknowledgedAt == nil || !snapAfter.Items[0].AcknowledgedAt.Equal(*acked.AcknowledgedAt) {
			t.Fatalf("existing alert ack was lost: %+v", snapAfter)
		}
		if snapAfter.Items[0].LastOccurredAt.After(*acked.AcknowledgedAt) || !snapAfter.Items[0].LastOccurredAt.Equal(prevLastOcc) {
			t.Fatalf("existing alert lastOccurredAt jumped to %v (ack=%v, prev=%v)", snapAfter.Items[0].LastOccurredAt, acked.AcknowledgedAt, prevLastOcc)
		}

		if _, err := svc.Clear(ctx, snapAfter.Items[0].DedupKey); err != nil {
			t.Fatalf("Clear: %v", err)
		}
		r6 := addTestAutomationRun(t, store, clk, autoA, "failed")
		svc.HandleEvent(ctx, event.Event{Type: event.RunFinished, Data: mustJSON(t, model.RunFinished{RunID: r6, AutomationID: string(autoA.ID), Status: "failed"})})
		cfg.AutomationFailures.Threshold = 2
		if _, err := svc.UpdateAlertConfig(ctx, cfg); err != nil {
			t.Fatalf("UpdateAlertConfig(threshold=2): %v", err)
		}
		if snap, _ := svc.Alerts(ctx); snap.ActiveCount != 0 {
			t.Fatalf("cleared alert + 1 failure with threshold=2 must NOT alert: %+v", snap)
		}
	})
}

// TestAlertConfigRepeatRemindersToggle verifies disabling repeatReminders suppresses sweep and outbox 24h re-alerts
// while preserving first-time notifications, and re-enabling coalesces overdue alerts on the next sweep.
func TestAlertConfigRepeatRemindersToggle(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		t0 := time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)
		clk := newFakeClock(t0)
		ev := &fakeEvents{}
		svc := notify.New(store, ev, notify.Options{
			Clock:         clk.Now,
			BurstWindow:   15 * time.Second,
			DisableTimers: true,
		})

		ch1 := createTestChannel(t, store, "Telegram 1", "telegram")
		ch2 := createTestChannel(t, store, "Slack 2", "slack")
		chOut := createTestChannel(t, store, "Discord Outbox", "discord")

		svc.HandleEvent(ctx, event.Event{Type: event.ChannelOffline, ChannelID: string(ch1.ID)})
		svc.HandleEvent(ctx, event.Event{Type: event.ChannelOffline, ChannelID: string(ch2.ID)})
		clk.Advance(15 * time.Second)
		svc.FlushAlertBurst(ctx)

		ob1 := createTestOutbox(t, store, handle, model.OutboxStatusFailed, []model.OutboxTarget{
			{Position: 0, ChannelID: string(chOut.ID), SessionID: "s1", Status: model.OutboxTargetStatusFailed, Error: "err1"},
		})
		svc.HandleEvent(ctx, event.Event{Type: event.OutboxFinished, Data: mustJSON(t, model.OutboxFinished{OutboxID: ob1.ID, Status: model.OutboxStatusFailed, AuthorID: "admin"})})
		clk.Advance(30 * time.Second)
		svc.FlushOutboxWindow(ctx)
		clk.Advance(15 * time.Second)
		svc.FlushAlertBurst(ctx)
		ev.reset()

		cfg := model.DefaultNotificationAlertConfig()
		cfg.RepeatReminders = false
		if _, err := svc.UpdateAlertConfig(ctx, cfg); err != nil {
			t.Fatalf("disable repeatReminders: %v", err)
		}
		ev.reset()

		clk.Advance(30 * time.Hour)
		if err := svc.Sweep(ctx); err != nil {
			t.Fatalf("Sweep(+30h): %v", err)
		}
		if ev.count(event.SystemAlert) != 0 {
			t.Fatalf("Sweep(+30h) with repeatReminders=false emitted %d alerts, want 0", ev.count(event.SystemAlert))
		}

		ob2 := createTestOutbox(t, store, handle, model.OutboxStatusFailed, []model.OutboxTarget{
			{Position: 0, ChannelID: string(chOut.ID), SessionID: "s1", Status: model.OutboxTargetStatusFailed, Error: "err2"},
		})
		svc.HandleEvent(ctx, event.Event{Type: event.OutboxFinished, Data: mustJSON(t, model.OutboxFinished{OutboxID: ob2.ID, Status: model.OutboxStatusFailed, AuthorID: "admin"})})
		clk.Advance(30 * time.Second)
		svc.FlushOutboxWindow(ctx)
		if ev.count(event.SystemAlert) != 0 {
			t.Fatalf("outbox_failed +30h with repeatReminders=false emitted %d alerts, want 0", ev.count(event.SystemAlert))
		}

		chNew := createTestChannel(t, store, "New Offline", "feishu")
		svc.HandleEvent(ctx, event.Event{Type: event.ChannelOffline, ChannelID: string(chNew.ID)})
		clk.Advance(15 * time.Second)
		svc.FlushAlertBurst(ctx)
		if ev.count(event.SystemAlert) != 1 {
			t.Fatalf("first-time alert with repeatReminders=false emitted %d alerts, want 1", ev.count(event.SystemAlert))
		}
		ev.reset()

		cfg.RepeatReminders = true
		if _, err := svc.UpdateAlertConfig(ctx, cfg); err != nil {
			t.Fatalf("re-enable repeatReminders: %v", err)
		}
		ev.reset()
		clk.Advance(15 * time.Minute)
		if err := svc.Sweep(ctx); err != nil {
			t.Fatalf("Sweep after re-enable: %v", err)
		}
		alerts := ev.ofType(event.SystemAlert)
		if len(alerts) != 1 {
			t.Fatalf("Sweep after re-enable emitted %d system.alert events, want 1 coalesced digest", len(alerts))
		}
	})
}

type barrierChannels struct {
	mu      sync.Mutex
	online  map[base.ChannelID]bool
	onCheck func(base.ChannelID)
}

func (c *barrierChannels) IsOnline(id base.ChannelID) bool {
	c.mu.Lock()
	cb := c.onCheck
	v := c.online[id]
	c.mu.Unlock()
	if cb != nil {
		cb(id)
	}
	return v
}

func (c *barrierChannels) GetSession(context.Context, base.ChannelID, string) (model.Session, error) {
	return model.Session{}, errors.ErrNotFound
}

// TestAlertConfigAckAllConcurrentWithDisableDoesNotAckHidden verifies M1: AckAll serializes with UpdateAlertConfig
// so a newly hidden alert created after disabling its kind is never acknowledged by an overlapping AckAll.
func TestAlertConfigAckAllConcurrentWithDisableDoesNotAckHidden(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		t0 := time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)
		clk := newFakeClock(t0)
		ev := &fakeEvents{}

		var armClock atomic.Bool
		inClock := make(chan struct{})
		releaseClock := make(chan struct{})
		wrappedClock := func() time.Time {
			if armClock.CompareAndSwap(true, false) {
				close(inClock)
				<-releaseClock
			}
			return clk.Now()
		}

		svc := notify.New(store, ev, notify.Options{
			Clock:         wrappedClock,
			BurstWindow:   15 * time.Second,
			DisableTimers: true,
		})

		chA := createTestChannel(t, store, "Channel A", "telegram")
		chB := createTestChannel(t, store, "Channel B", "slack")

		svc.HandleEvent(ctx, event.Event{Type: event.ChannelOffline, ChannelID: string(chA.ID)})
		clk.Advance(15 * time.Second)
		svc.FlushAlertBurst(ctx)
		ev.reset()

		armClock.Store(true)
		ackDone := make(chan error, 1)
		go func() {
			_, err := svc.AckAll(ctx)
			ackDone <- err
		}()
		<-inClock

		cfg := model.DefaultNotificationAlertConfig()
		cfg.ChannelOffline.Enabled = false
		if _, err := svc.UpdateAlertConfig(ctx, cfg); err != nil {
			t.Fatalf("disable channelOffline: %v", err)
		}
		svc.HandleEvent(ctx, event.Event{Type: event.ChannelOffline, ChannelID: string(chB.ID)})
		if snap, _ := svc.Alerts(ctx); snap.ActiveCount != 0 {
			t.Fatalf("Alerts while disabled = %+v, want 0", snap)
		}

		close(releaseClock)
		if err := <-ackDone; err != nil {
			t.Fatalf("AckAll: %v", err)
		}

		rowB, err := store.NotificationState(ctx, "ops:channel_offline:"+string(chB.ID))
		if err != nil {
			t.Fatalf("NotificationState(chB): %v", err)
		}
		if rowB.AcknowledgedAt != nil {
			t.Fatalf("hidden alert B was wrongly acknowledged: acknowledged_at=%v", rowB.AcknowledgedAt)
		}

		ev.reset()
		cfg.ChannelOffline.Enabled = true
		if _, err := svc.UpdateAlertConfig(ctx, cfg); err != nil {
			t.Fatalf("re-enable channelOffline: %v", err)
		}
		snap, err := svc.Alerts(ctx)
		if err != nil || snap.ActiveCount != 2 || snap.UnacknowledgedCount < 1 {
			t.Fatalf("Alerts after re-enable = (%+v, %v), want active=2 and B unacknowledged", snap, err)
		}
		for _, it := range snap.Items {
			if it.SourceID == string(chB.ID) && it.AcknowledgedAt != nil {
				t.Fatalf("B should remain unacknowledged after re-enable: %+v", it)
			}
		}
		clk.Advance(15 * time.Second)
		svc.FlushAlertBurst(ctx)
		if ev.count(event.SystemAlert) != 1 || ev.count(event.SystemNotificationDesktop) != 1 {
			t.Fatalf("re-enable burst for B emitted alert=%d desktop=%d, want 1 each", ev.count(event.SystemAlert), ev.count(event.SystemNotificationDesktop))
		}
	})
}

// TestAlertConfigReopenFirstDeliveryDedup verifies M2: reopening a disabled kind emits the first notification
// strictly once even when Sweep or FlushOutboxWindow runs before FlushAlertBurst.
func TestAlertConfigReopenFirstDeliveryDedup(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		t.Run("reopenSweep", func(t *testing.T) {
			ctx := t.Context()
			t0 := time.Date(2027, 1, 2, 1, 0, 0, 0, time.UTC)
			clk := newFakeClock(t0)
			ev := &fakeEvents{}
			svc := notify.New(store, ev, notify.Options{
				Clock:         clk.Now,
				BurstWindow:   15 * time.Second,
				DisableTimers: true,
			})

			cfg := model.DefaultNotificationAlertConfig()
			cfg.ChannelOffline.Enabled = false
			cfg.RepeatReminders = false
			if _, err := svc.UpdateAlertConfig(ctx, cfg); err != nil {
				t.Fatalf("UpdateAlertConfig(disable): %v", err)
			}

			ch := createTestChannel(t, store, "Reopen Sweep Ch", "telegram")
			svc.HandleEvent(ctx, event.Event{Type: event.ChannelOffline, ChannelID: string(ch.ID)})
			clk.Advance(15 * time.Second)
			svc.FlushAlertBurst(ctx)
			ev.reset()

			clk.Advance(7 * time.Hour)
			cfg.ChannelOffline.Enabled = true
			if _, err := svc.UpdateAlertConfig(ctx, cfg); err != nil {
				t.Fatalf("UpdateAlertConfig(enable): %v", err)
			}

			clk.Advance(5 * time.Second)
			if err := svc.Sweep(ctx); err != nil {
				t.Fatalf("Sweep: %v", err)
			}
			clk.Advance(10 * time.Second)
			svc.FlushAlertBurst(ctx)

			if ev.count(event.SystemAlert) != 1 || ev.count(event.SystemNotificationDesktop) != 1 {
				t.Fatalf("reopenSweep emitted system.alert=%d desktop=%d, want 1 each", ev.count(event.SystemAlert), ev.count(event.SystemNotificationDesktop))
			}
			row, err := store.NotificationState(ctx, "ops:channel_offline:"+string(ch.ID))
			if err != nil || row.LastNotifiedAt == nil {
				t.Fatalf("reopenSweep row = (%+v, %v), want LastNotifiedAt set", row, err)
			}
		})

		t.Run("reopenOutbox", func(t *testing.T) {
			ctx := t.Context()
			t0 := time.Date(2027, 1, 2, 2, 0, 0, 0, time.UTC)
			clk := newFakeClock(t0)
			ev := &fakeEvents{}
			svc := notify.New(store, ev, notify.Options{
				Clock:         clk.Now,
				BurstWindow:   15 * time.Second,
				DisableTimers: true,
			})

			cfg := model.DefaultNotificationAlertConfig()
			cfg.OutboxFailed.Enabled = false
			cfg.RepeatReminders = false
			if _, err := svc.UpdateAlertConfig(ctx, cfg); err != nil {
				t.Fatalf("UpdateAlertConfig(disable): %v", err)
			}

			ch := createTestChannel(t, store, "Reopen Outbox Ch", "slack")
			ob1 := createTestOutbox(t, store, handle, model.OutboxStatusFailed, []model.OutboxTarget{
				{Position: 0, ChannelID: string(ch.ID), SessionID: "s1", Status: model.OutboxTargetStatusFailed, Error: "err1"},
			})
			svc.HandleEvent(ctx, event.Event{Type: event.OutboxFinished, Data: mustJSON(t, model.OutboxFinished{OutboxID: ob1.ID, Status: model.OutboxStatusFailed, AuthorID: "admin"})})
			clk.Advance(30 * time.Second)
			svc.FlushOutboxWindow(ctx)
			clk.Advance(15 * time.Second)
			svc.FlushAlertBurst(ctx)
			ev.reset()

			ob2 := createTestOutbox(t, store, handle, model.OutboxStatusFailed, []model.OutboxTarget{
				{Position: 0, ChannelID: string(ch.ID), SessionID: "s1", Status: model.OutboxTargetStatusFailed, Error: "err2"},
			})
			svc.HandleEvent(ctx, event.Event{Type: event.OutboxFinished, Data: mustJSON(t, model.OutboxFinished{OutboxID: ob2.ID, Status: model.OutboxStatusFailed, AuthorID: "admin"})})
			clk.Advance(25 * time.Second)

			cfg.OutboxFailed.Enabled = true
			if _, err := svc.UpdateAlertConfig(ctx, cfg); err != nil {
				t.Fatalf("UpdateAlertConfig(enable): %v", err)
			}

			clk.Advance(5 * time.Second)
			svc.FlushOutboxWindow(ctx)
			clk.Advance(10 * time.Second)
			svc.FlushAlertBurst(ctx)

			if ev.count(event.SystemAlert) != 1 || ev.count(event.SystemNotificationDesktop) != 1 {
				t.Fatalf("reopenOutbox emitted system.alert=%d desktop=%d, want 1 each", ev.count(event.SystemAlert), ev.count(event.SystemNotificationDesktop))
			}
			row, err := store.NotificationState(ctx, "ops:outbox_failed:"+string(ch.ID))
			if err != nil || row.LastNotifiedAt == nil {
				t.Fatalf("reopenOutbox row = (%+v, %v), want LastNotifiedAt set", row, err)
			}
		})
	})
}

// TestAlertConfigDisableWhileSweepInIsOnline verifies M3: disabling a kind while Sweep is paused in IsOnline
// stops Sweep from emitting reminders or including the disabled kind in a digest.
func TestAlertConfigDisableWhileSweepInIsOnline(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		t0 := time.Date(2027, 1, 2, 3, 0, 0, 0, time.UTC)
		clk := newFakeClock(t0)
		ev := &fakeEvents{}

		inIsOnline := make(chan struct{})
		releaseIsOnline := make(chan struct{})
		var armed atomic.Bool
		chStub := &barrierChannels{
			online: map[base.ChannelID]bool{},
			onCheck: func(base.ChannelID) {
				if armed.CompareAndSwap(true, false) {
					close(inIsOnline)
					<-releaseIsOnline
				}
			},
		}

		svc := notify.New(store, ev, notify.Options{
			Clock:         clk.Now,
			BurstWindow:   15 * time.Second,
			DisableTimers: true,
		})
		svc.SetChannels(chStub)

		chA := createTestChannel(t, store, "Sweep Channel A", "telegram")
		svc.HandleEvent(ctx, event.Event{Type: event.ChannelOffline, ChannelID: string(chA.ID)})
		clk.Advance(15 * time.Second)
		svc.FlushAlertBurst(ctx)
		ev.reset()

		clk.Advance(7 * time.Hour)
		armed.Store(true)
		sweepDone := make(chan error, 1)
		go func() {
			sweepDone <- svc.Sweep(ctx)
		}()
		<-inIsOnline

		cfg := model.DefaultNotificationAlertConfig()
		cfg.ChannelOffline.Enabled = false
		if _, err := svc.UpdateAlertConfig(ctx, cfg); err != nil {
			t.Fatalf("disable channelOffline during Sweep: %v", err)
		}

		close(releaseIsOnline)
		if err := <-sweepDone; err != nil {
			t.Fatalf("Sweep: %v", err)
		}

		if ev.count(event.SystemAlert) != 0 || ev.count(event.SystemNotificationDesktop) != 0 {
			t.Fatalf("Sweep after disable emitted system.alert=%d desktop=%d, want 0 each", ev.count(event.SystemAlert), ev.count(event.SystemNotificationDesktop))
		}

		cfg.ChannelOffline.Enabled = true
		if _, err := svc.UpdateAlertConfig(ctx, cfg); err != nil {
			t.Fatalf("re-enable channelOffline: %v", err)
		}
		wh := model.Webhook{
			ID:       base.NewWebhookID(),
			Name:     "sweep-digest-hook",
			URL:      "https://example.test/hook",
			Secret:   "whsec_dGVzdA==",
			Scope:    mustSQLJSON(t, `{}`),
			Events:   sqltype.StringList{event.SystemAlert},
			Status:   "enabled",
			Metadata: mustSQLJSON(t, `{}`),
		}
		if err := store.SaveWebhook(ctx, &wh, true); err != nil {
			t.Fatalf("SaveWebhook: %v", err)
		}
		_ = store.RecordWebhookDropWindow(ctx, wh.ID, clk.Now().Add(-time.Minute), clk.Now(), 2)
		svc.OnWebhookDropRecorded(ctx, wh.ID)
		clk.Advance(15 * time.Second)
		svc.FlushAlertBurst(ctx)
		ev.reset()

		clk.Advance(24 * time.Hour)
		inIsOnline2 := make(chan struct{})
		releaseIsOnline2 := make(chan struct{})
		var armed2 atomic.Bool
		chStub.mu.Lock()
		chStub.onCheck = func(base.ChannelID) {
			if armed2.CompareAndSwap(true, false) {
				close(inIsOnline2)
				<-releaseIsOnline2
			}
		}
		chStub.mu.Unlock()

		armed2.Store(true)
		sweepDone2 := make(chan error, 1)
		go func() {
			sweepDone2 <- svc.Sweep(ctx)
		}()
		<-inIsOnline2

		cfg.ChannelOffline.Enabled = false
		if _, err := svc.UpdateAlertConfig(ctx, cfg); err != nil {
			t.Fatalf("disable channelOffline during mixed Sweep: %v", err)
		}
		close(releaseIsOnline2)
		if err := <-sweepDone2; err != nil {
			t.Fatalf("mixed Sweep: %v", err)
		}

		alertEvents := ev.ofType(event.SystemAlert)
		if len(alertEvents) != 1 || ev.count(event.SystemNotificationDesktop) != 1 {
			t.Fatalf("mixed Sweep emitted alert=%d desktop=%d, want 1 each (webhook_drop only)", len(alertEvents), ev.count(event.SystemNotificationDesktop))
		}
		var payload model.NotificationEventPayload
		if err := json.Unmarshal(alertEvents[0].Data, &payload); err != nil {
			t.Fatalf("unmarshal mixed Sweep payload: %v", err)
		}
		if payload.Kind != model.NotificationKindWebhookDrop {
			t.Fatalf("mixed Sweep emitted kind=%q (alertEventType=%q), want webhook_drop single alert", payload.Kind, payload.AlertEventType)
		}
	})
}

// TestAlertConfigUpdateCompletesRecalculationAfterCallerCancel verifies N1: once alert_config is persisted,
// automation recalculation and health publication complete even if the caller context cancels immediately.
func TestAlertConfigUpdateCompletesRecalculationAfterCallerCancel(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		t0 := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
		clk := newFakeClock(t0)
		ev := &fakeEvents{}

		reqCtx, cancelReq := context.WithCancel(ctx)
		defer cancelReq()
		var armCancel atomic.Bool
		wrappedClock := func() time.Time {
			if armCancel.CompareAndSwap(true, false) {
				cancelReq()
			}
			return clk.Now()
		}

		svc := notify.New(store, ev, notify.Options{
			Clock:         wrappedClock,
			BurstWindow:   15 * time.Second,
			DisableTimers: true,
		})

		auto1 := createTestAutomationForAlert(t, store, "Rule N1 First", true, "", clk.Now())
		auto2 := createTestAutomationForAlert(t, store, "Rule N1 Second", true, "", clk.Now())
		for range 4 {
			addTestAutomationRun(t, store, clk, auto1, "failed")
			addTestAutomationRun(t, store, clk, auto2, "failed")
		}

		cfg := model.DefaultNotificationAlertConfig()
		cfg.AutomationFailures.Threshold = 5
		if _, err := svc.UpdateAlertConfig(ctx, cfg); err != nil {
			t.Fatalf("seed threshold=5: %v", err)
		}
		if snap, _ := svc.Alerts(ctx); snap.ActiveCount != 0 {
			t.Fatalf("expected 0 alerts at threshold=5, got %+v", snap)
		}
		ev.reset()

		armCancel.Store(true)
		cfg.AutomationFailures.Threshold = 3
		if _, err := svc.UpdateAlertConfig(reqCtx, cfg); err != nil {
			t.Fatalf("UpdateAlertConfig(threshold=3): %v", err)
		}

		snap, err := svc.Alerts(ctx)
		if err != nil || snap.ActiveCount != 2 {
			t.Fatalf("both rules must be recalculated after caller cancel, got (%+v, %v)", snap, err)
		}
		if ev.count(event.SystemNotificationHealth) == 0 {
			t.Fatalf("expected system.notification_health published after caller cancel")
		}
	})
}

// TestAlertConfigB6NewFailureReopensSeenAlertAndResumesCooldownReminder verifies B-6 end-to-end:
// a seen automation/outbox alert becomes unseen again on a newer failure and reminds after cooldown,
// while suppressed outbox failures during channel_offline keep the offline alert seen.
func TestAlertConfigB6NewFailureReopensSeenAlertAndResumesCooldownReminder(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		t0 := time.Date(2027, 1, 2, 13, 0, 0, 0, time.UTC)
		clk := newFakeClock(t0)
		ev := &fakeEvents{}
		svc := notify.New(store, ev, notify.Options{
			Clock:         clk.Now,
			BurstWindow:   15 * time.Second,
			DisableTimers: true,
		})

		auto := createTestAutomationForAlert(t, store, "Rule B6 E2E", true, "", clk.Now())
		for range 3 {
			rid := addTestAutomationRun(t, store, clk, auto, "failed")
			svc.HandleEvent(ctx, event.Event{Type: event.RunFinished, Data: mustJSON(t, model.RunFinished{RunID: rid, AutomationID: string(auto.ID), Status: "failed"})})
		}
		clk.Advance(15 * time.Second)
		svc.FlushAlertBurst(ctx)
		autoKey := "ops:automation_failures:" + string(auto.ID)
		if _, err := svc.Ack(ctx, autoKey, true, nil); err != nil {
			t.Fatalf("Ack(auto): %v", err)
		}
		if snap, _ := svc.Alerts(ctx); snap.UnacknowledgedCount != 0 {
			t.Fatalf("expected unacked=0 after Ack, got %+v", snap)
		}
		ev.reset()

		clk.Advance(5 * time.Minute)
		rid4 := addTestAutomationRun(t, store, clk, auto, "failed")
		svc.HandleEvent(ctx, event.Event{Type: event.RunFinished, Data: mustJSON(t, model.RunFinished{RunID: rid4, AutomationID: string(auto.ID), Status: "failed"})})
		if snap, _ := svc.Alerts(ctx); snap.UnacknowledgedCount != 1 || snap.Items[0].AcknowledgedAt != nil {
			t.Fatalf("newer automation failure must clear acknowledged_at: %+v", snap)
		}
		if ev.count(event.SystemAlert) != 0 {
			t.Fatalf("cooldown must suppress immediate reminder: %d", ev.count(event.SystemAlert))
		}

		clk.Advance(24 * time.Hour)
		if err := svc.Sweep(ctx); err != nil {
			t.Fatalf("Sweep(+24h): %v", err)
		}
		if ev.count(event.SystemAlert) != 1 {
			t.Fatalf("Sweep after 24h cooldown on newly unseen alert emitted %d alerts, want 1", ev.count(event.SystemAlert))
		}

		ch := createTestChannel(t, store, "Offline B6", "telegram")
		svc.HandleEvent(ctx, event.Event{Type: event.ChannelOffline, ChannelID: string(ch.ID)})
		clk.Advance(15 * time.Second)
		svc.FlushAlertBurst(ctx)
		offKey := "ops:channel_offline:" + string(ch.ID)
		if _, err := svc.Ack(ctx, offKey, true, nil); err != nil {
			t.Fatalf("Ack(offline): %v", err)
		}
		if _, err := svc.Clear(ctx, offKey); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("Clear(channel_offline) err = %v, want ErrInvalidArgument", err)
		} else if !strings.Contains(err.Error(), "Ongoing channel offline alerts cannot be cleared.") ||
			strings.Contains(strings.ToLower(err.Error()), "acknowledge") {
			t.Fatalf("Clear(channel_offline) error = %q, want clean message without acknowledge wording", err.Error())
		}

		clk.Advance(2 * time.Minute)
		ob := createTestOutbox(t, store, handle, model.OutboxStatusFailed, []model.OutboxTarget{
			{Position: 0, ChannelID: string(ch.ID), SessionID: "s1", Status: model.OutboxTargetStatusFailed, Error: "offline"},
		})
		svc.HandleEvent(ctx, event.Event{Type: event.OutboxFinished, Data: mustJSON(t, model.OutboxFinished{OutboxID: ob.ID, Status: model.OutboxStatusFailed, AuthorID: "admin"})})
		snapOff, err := store.NotificationState(ctx, offKey)
		if err != nil || snapOff.AcknowledgedAt == nil || snapOff.SuppressedCount != 1 {
			t.Fatalf("suppressed outbox failure must keep channel_offline acknowledged: (%+v, %v)", snapOff, err)
		}
	})
}

// TestAlertConfigM2LateAckCannotHideNewFailureOrDisabledKind verifies M2:
// (1) a stale ACK carrying an older seenOccurredAt cannot acknowledge a newer failure or suppress reminders;
// (2) an ACK arriving while an alert kind is disabled cannot mark the hidden alert seen.
func TestAlertConfigM2LateAckCannotHideNewFailureOrDisabledKind(t *testing.T) {
	t.Parallel()

	t.Run("newer_failure_in_flight", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			ctx := t.Context()
			t0 := time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)
			clk := newFakeClock(t0)
			ev := &fakeEvents{}
			svc := notify.New(store, ev, notify.Options{
				Clock:         clk.Now,
				BurstWindow:   15 * time.Second,
				DisableTimers: true,
			})

			auto := createTestAutomationForAlert(t, store, "Rule M2 Newer", true, "", clk.Now())
			for range 3 {
				clk.Advance(time.Second)
				rid := addTestAutomationRun(t, store, clk, auto, "failed")
				svc.HandleEvent(ctx, event.Event{
					Type: event.RunFinished,
					Time: clk.Now(),
					Data: mustJSON(t, model.RunFinished{RunID: rid, AutomationID: string(auto.ID), Status: "failed"}),
				})
			}

			snap3, err := svc.Alerts(ctx)
			if err != nil || snap3.ActiveCount != 1 || snap3.Items[0].OccurrenceCount != 3 {
				t.Fatalf("alerts after 3 failures = (%+v, %v)", snap3, err)
			}
			key := snap3.Items[0].DedupKey
			seenAt := snap3.Items[0].LastOccurredAt

			clk.Advance(2 * time.Second)
			r4 := addTestAutomationRun(t, store, clk, auto, "failed")
			svc.HandleEvent(ctx, event.Event{
				Type: event.RunFinished,
				Time: clk.Now(),
				Data: mustJSON(t, model.RunFinished{RunID: r4, AutomationID: string(auto.ID), Status: "failed"}),
			})

			clk.Advance(30 * time.Millisecond)
			staleResp, err := svc.Ack(ctx, key, true, &seenAt)
			if err != nil {
				t.Fatalf("late Ack err: %v", err)
			}
			if staleResp.AcknowledgedAt != nil || staleResp.OccurrenceCount != 4 {
				t.Fatalf("late Ack must leave 4th failure unseen: %+v", staleResp)
			}
			snap4, err := svc.Alerts(ctx)
			if err != nil || snap4.UnacknowledgedCount != 1 || snap4.Items[0].AcknowledgedAt != nil {
				t.Fatalf("alerts after late Ack = (%+v, %v), want unacked=1", snap4, err)
			}

			clk.Advance(15 * time.Second)
			svc.FlushAlertBurst(ctx)
			if ev.count(event.SystemAlert) != 1 {
				t.Fatalf("FlushAlertBurst system.alert = %d, want 1", ev.count(event.SystemAlert))
			}

			clk.Advance(30 * time.Hour)
			if err := svc.Sweep(ctx); err != nil {
				t.Fatalf("Sweep(+30h): %v", err)
			}
			if ev.count(event.SystemAlert) != 2 {
				t.Fatalf("Sweep(+30h) system.alert = %d, want 2", ev.count(event.SystemAlert))
			}
		})
	})

	t.Run("disabled_kind_interleaved", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			ctx := t.Context()
			t0 := time.Date(2027, 1, 2, 1, 0, 0, 0, time.UTC)
			clk := newFakeClock(t0)
			ev := &fakeEvents{}
			svc := notify.New(store, ev, notify.Options{
				Clock:         clk.Now,
				BurstWindow:   15 * time.Second,
				DisableTimers: true,
			})

			auto := createTestAutomationForAlert(t, store, "Rule M2 Disabled", true, "", clk.Now())
			for range 3 {
				clk.Advance(time.Second)
				rid := addTestAutomationRun(t, store, clk, auto, "failed")
				svc.HandleEvent(ctx, event.Event{
					Type: event.RunFinished,
					Time: clk.Now(),
					Data: mustJSON(t, model.RunFinished{RunID: rid, AutomationID: string(auto.ID), Status: "failed"}),
				})
			}

			snap3, err := svc.Alerts(ctx)
			if err != nil || snap3.ActiveCount != 1 {
				t.Fatalf("alerts after 3 failures = (%+v, %v)", snap3, err)
			}
			key := snap3.Items[0].DedupKey
			seenAt := snap3.Items[0].LastOccurredAt

			cfg := model.DefaultNotificationAlertConfig()
			cfg.AutomationFailures.Enabled = false
			if _, err := svc.UpdateAlertConfig(ctx, cfg); err != nil {
				t.Fatalf("disable automationFailures: %v", err)
			}

			clk.Advance(time.Second)
			if _, err := svc.Ack(ctx, key, true, &seenAt); err != nil {
				t.Fatalf("Ack while disabled: %v", err)
			}
			stHidden, err := store.NotificationState(ctx, key)
			if err != nil || stHidden.AcknowledgedAt != nil {
				t.Fatalf("Ack while disabled must not set acknowledged_at: (%+v, %v)", stHidden, err)
			}

			ev.reset()
			cfg.AutomationFailures.Enabled = true
			if _, err := svc.UpdateAlertConfig(ctx, cfg); err != nil {
				t.Fatalf("re-enable automationFailures: %v", err)
			}
			snapReopen, err := svc.Alerts(ctx)
			if err != nil || snapReopen.ActiveCount != 1 || snapReopen.UnacknowledgedCount != 1 || snapReopen.Items[0].AcknowledgedAt != nil {
				t.Fatalf("reopened alert must remain unseen: (%+v, %v)", snapReopen, err)
			}

			clk.Advance(15 * time.Second)
			svc.FlushAlertBurst(ctx)
			if ev.count(event.SystemAlert) != 1 {
				t.Fatalf("reopened alert must notify once on burst flush, got %d", ev.count(event.SystemAlert))
			}
		})
	})
}

// TestAlertConfigM5DelayedRunFinishedUsesPersistedFinishedAtAndPreservesAck verifies M5:
// when UpdateAlertConfig recalculates a persisted 3rd failure before its RunFinished event is
// consumed, acknowledging it and later delivering the delayed RunFinished(Time=FinishedAt) keeps
// acknowledged_at intact, while a genuine 4th failure clears acknowledged_at.
func TestAlertConfigM5DelayedRunFinishedUsesPersistedFinishedAtAndPreservesAck(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		t0 := time.Date(2027, 1, 2, 2, 0, 0, 0, time.UTC)
		clk := newFakeClock(t0)
		ev := &fakeEvents{}
		svc := notify.New(store, ev, notify.Options{
			Clock:         clk.Now,
			BurstWindow:   15 * time.Second,
			DisableTimers: true,
		})

		auto := createTestAutomationForAlert(t, store, "Rule M5 Delayed", true, "", clk.Now())
		for range 2 {
			clk.Advance(time.Second)
			rid := addTestAutomationRun(t, store, clk, auto, "failed")
			svc.HandleEvent(ctx, event.Event{
				Type: event.RunFinished,
				Time: clk.Now(),
				Data: mustJSON(t, model.RunFinished{RunID: rid, AutomationID: string(auto.ID), Status: "failed"}),
			})
		}

		r3 := addTestAutomationRun(t, store, clk, auto, "failed")
		t3 := clk.Now()

		cfg := model.DefaultNotificationAlertConfig()
		if _, err := svc.UpdateAlertConfig(ctx, cfg); err != nil {
			t.Fatalf("UpdateAlertConfig: %v", err)
		}
		snap, err := svc.Alerts(ctx)
		if err != nil || snap.ActiveCount != 1 || snap.Items[0].OccurrenceCount != 3 || !snap.Items[0].LastOccurredAt.Equal(t3) {
			t.Fatalf("after recalc alerts = (%+v, %v), want count=3 lastOccurredAt=%v", snap, err, t3)
		}
		key := snap.Items[0].DedupKey

		clk.Advance(time.Second)
		if _, err := svc.Ack(ctx, key, true, &t3); err != nil {
			t.Fatalf("Ack at T4: %v", err)
		}

		clk.Advance(time.Second)
		svc.HandleEvent(ctx, event.Event{
			Type: event.RunFinished,
			Time: t3,
			Data: mustJSON(t, model.RunFinished{RunID: r3, AutomationID: string(auto.ID), Status: "failed"}),
		})

		snapAfterDelayed, err := svc.Alerts(ctx)
		if err != nil || snapAfterDelayed.ActiveCount != 1 || snapAfterDelayed.UnacknowledgedCount != 0 ||
			snapAfterDelayed.Items[0].AcknowledgedAt == nil ||
			snapAfterDelayed.Items[0].OccurrenceCount != 3 ||
			!snapAfterDelayed.Items[0].LastOccurredAt.Equal(t3) {
			t.Fatalf("delayed 3rd RunFinished must preserve ack and lastOccurredAt: (%+v, %v)", snapAfterDelayed, err)
		}

		r4 := addTestAutomationRun(t, store, clk, auto, "failed")
		t6 := clk.Now()
		svc.HandleEvent(ctx, event.Event{
			Type: event.RunFinished,
			Time: t6,
			Data: mustJSON(t, model.RunFinished{RunID: r4, AutomationID: string(auto.ID), Status: "failed"}),
		})

		snap4, err := svc.Alerts(ctx)
		if err != nil || snap4.ActiveCount != 1 || snap4.UnacknowledgedCount != 1 ||
			snap4.Items[0].AcknowledgedAt != nil ||
			snap4.Items[0].OccurrenceCount != 4 ||
			!snap4.Items[0].LastOccurredAt.Equal(t6) {
			t.Fatalf("4th failure must reopen alert: (%+v, %v)", snap4, err)
		}
	})
}
