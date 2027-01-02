package notify_test

import (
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
		ackA, err := svc.Ack(ctx, "ops:channel_offline:"+string(chA.ID), true)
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
		acked, err := svc.Ack(ctx, snap.Items[0].DedupKey, true)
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
