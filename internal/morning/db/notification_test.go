package db_test

import (
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestNotificationStateCRUD(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		t0 := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)

		st := model.NotificationState{
			DedupKey:         "ops:channel_offline:ch_abc123",
			FaultDomain:      "channel:ch_abc123",
			Kind:             model.NotificationKindChannelOffline,
			SourceID:         "ch_abc123",
			SourceName:       "acme_support_bot",
			Title:            "acme_support_bot is offline",
			Summary:          "Offline for 5m",
			Link:             "/channels/ch_abc123/info",
			OccurrenceCount:  1,
			SuppressedCount:  0,
			FirstTriggeredAt: t0,
			LastOccurredAt:   t0,
			UpdatedAt:        t0,
		}
		got, created, err := store.CreateNotificationStateIfAbsent(ctx, st)
		if err != nil || !created || got.DedupKey != st.DedupKey || got.FaultDomain != "channel:ch_abc123" {
			t.Fatalf("CreateNotificationStateIfAbsent = (%+v, %v, %v), want created", got, created, err)
		}

		st2 := st
		st2.FirstTriggeredAt = t0.Add(time.Hour)
		st2.UpdatedAt = t0.Add(time.Hour)
		got2, created2, err := store.CreateNotificationStateIfAbsent(ctx, st2)
		if err != nil || created2 {
			t.Fatalf("second CreateNotificationStateIfAbsent = (%+v, %v, %v), want existing", got2, created2, err)
		}
		if !got2.FirstTriggeredAt.Equal(t0) {
			t.Fatalf("first_triggered_at = %v, want preserved %v", got2.FirstTriggeredAt, t0)
		}

		sup, found, err := store.IncrementNotificationStateSuppressed(ctx, st.DedupKey, 2, t0.Add(30*time.Second))
		if err != nil || !found || sup.SuppressedCount != 2 {
			t.Fatalf("IncrementNotificationStateSuppressed = (%+v, %v, %v), want suppressed=2", sup, found, err)
		}

		ackAt := t0.Add(time.Minute)
		acked, modified, err := store.UpdateNotificationStateAck(ctx, st.DedupKey, &ackAt, ackAt, nil)
		if err != nil || !modified || acked.AcknowledgedAt == nil || !acked.AcknowledgedAt.Equal(ackAt) {
			t.Fatalf("ack = (%+v, %v, %v), want modified=true acknowledged_at=%v", acked, modified, err, ackAt)
		}
		unacked, modified, err := store.UpdateNotificationStateAck(ctx, st.DedupKey, nil, t0.Add(2*time.Minute), nil)
		if err != nil || !modified || unacked.AcknowledgedAt != nil {
			t.Fatalf("unack = (%+v, %v, %v), want modified=true nil acknowledged_at", unacked, modified, err)
		}
		if _, _, err := store.UpdateNotificationStateAck(ctx, "ops:missing", nil, t0, nil); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("ack missing err = %v, want ErrNotFound", err)
		}

		if n, err := store.AckAllNotificationStates(ctx, t0.Add(3*time.Minute)); err != nil || n != 1 {
			t.Fatalf("AckAllNotificationStates = (%d, %v), want 1", n, err)
		}

		notifiedAt := t0.Add(6 * time.Hour)
		if err := store.UpdateNotificationStateLastNotified(ctx, st.DedupKey, notifiedAt, notifiedAt); err != nil {
			t.Fatalf("UpdateNotificationStateLastNotified: %v", err)
		}
		listed, err := store.ListNotificationStates(ctx)
		if err != nil || len(listed) != 1 || listed[0].LastNotifiedAt == nil || !listed[0].LastNotifiedAt.Equal(notifiedAt) {
			t.Fatalf("ListNotificationStates = (%+v, %v)", listed, err)
		}

		prev, deleted, err := store.DeleteNotificationState(ctx, st.DedupKey)
		if err != nil || !deleted || prev.DedupKey != st.DedupKey {
			t.Fatalf("DeleteNotificationState = (%+v, %v, %v)", prev, deleted, err)
		}
		_, deletedAgain, err := store.DeleteNotificationState(ctx, st.DedupKey)
		if err != nil || deletedAgain {
			t.Fatalf("second DeleteNotificationState = (%v, %v), want false", deletedAgain, err)
		}
	})
}

func TestAckAllNotificationStatesExcludingKinds(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		t0 := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)

		seeds := []model.NotificationState{
			{
				DedupKey:         "ops:channel_offline:ch_1",
				FaultDomain:      "channel:ch_1",
				Kind:             model.NotificationKindChannelOffline,
				SourceID:         "ch_1",
				SourceName:       "bot-1",
				Title:            "bot-1 is offline",
				OccurrenceCount:  1,
				FirstTriggeredAt: t0,
				LastOccurredAt:   t0,
				UpdatedAt:        t0,
			},
			{
				DedupKey:         "ops:automation_failures:tsk_1",
				FaultDomain:      "automation:tsk_1",
				Kind:             model.NotificationKindAutomationFailures,
				SourceID:         "tsk_1",
				SourceName:       "daily-rule",
				Title:            "daily-rule failed 3 times in a row",
				OccurrenceCount:  3,
				FirstTriggeredAt: t0.Add(time.Minute),
				LastOccurredAt:   t0.Add(time.Minute),
				UpdatedAt:        t0.Add(time.Minute),
			},
			{
				DedupKey:         "ops:outbox_failed:ch_2",
				FaultDomain:      "channel:ch_2",
				Kind:             model.NotificationKindOutboxFailed,
				SourceID:         "ch_2",
				SourceName:       "slack-ops",
				Title:            "2 messages failed to send",
				OccurrenceCount:  2,
				FirstTriggeredAt: t0.Add(2 * time.Minute),
				LastOccurredAt:   t0.Add(2 * time.Minute),
				UpdatedAt:        t0.Add(2 * time.Minute),
			},
			{
				DedupKey:         "ops:webhook_drop:wh_1",
				FaultDomain:      "webhook:wh_1",
				Kind:             model.NotificationKindWebhookDrop,
				SourceID:         "wh_1",
				SourceName:       "relay",
				Title:            "relay dropped 5 events",
				OccurrenceCount:  5,
				FirstTriggeredAt: t0.Add(3 * time.Minute),
				LastOccurredAt:   t0.Add(3 * time.Minute),
				UpdatedAt:        t0.Add(3 * time.Minute),
			},
			{
				DedupKey:         "ops:future_kind:x_1",
				FaultDomain:      "future:x_1",
				Kind:             "future_kind",
				SourceID:         "x_1",
				SourceName:       "future",
				Title:            "future alert",
				OccurrenceCount:  1,
				FirstTriggeredAt: t0.Add(4 * time.Minute),
				LastOccurredAt:   t0.Add(4 * time.Minute),
				UpdatedAt:        t0.Add(4 * time.Minute),
			},
		}
		for _, st := range seeds {
			if _, created, err := store.CreateNotificationStateIfAbsent(ctx, st); err != nil || !created {
				t.Fatalf("seed %s: (%v, %v)", st.DedupKey, created, err)
			}
		}

		ackTime := t0.Add(10 * time.Minute)
		count, err := store.AckAllNotificationStates(ctx, ackTime, model.NotificationKindChannelOffline, model.NotificationKindOutboxFailed)
		if err != nil || count != 3 {
			t.Fatalf("AckAllNotificationStates(excluding channel_offline, outbox_failed) = (%d, %v), want 3", count, err)
		}

		for _, key := range []string{"ops:channel_offline:ch_1", "ops:outbox_failed:ch_2"} {
			row, err := store.NotificationState(ctx, key)
			if err != nil {
				t.Fatalf("NotificationState(%s): %v", key, err)
			}
			if row.AcknowledgedAt != nil {
				t.Fatalf("%s was wrongly acknowledged: %v", key, row.AcknowledgedAt)
			}
		}
		for _, key := range []string{"ops:automation_failures:tsk_1", "ops:webhook_drop:wh_1", "ops:future_kind:x_1"} {
			row, err := store.NotificationState(ctx, key)
			if err != nil {
				t.Fatalf("NotificationState(%s): %v", key, err)
			}
			if row.AcknowledgedAt == nil || !row.AcknowledgedAt.Equal(ackTime) {
				t.Fatalf("%s acknowledged_at = %v, want %v", key, row.AcknowledgedAt, ackTime)
			}
		}

		ackTime2 := t0.Add(20 * time.Minute)
		count2, err := store.AckAllNotificationStates(ctx, ackTime2)
		if err != nil || count2 != 2 {
			t.Fatalf("AckAllNotificationStates(no exclusions) = (%d, %v), want 2", count2, err)
		}
	})
}

func TestNotificationStateNewOccurrenceClearsAckWhileSameTimestampAndSuppressedPreserveAck(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		t0 := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)
		ackAt := t0.Add(5 * time.Minute)

		autoKey := "ops:automation_failures:tsk_b6"
		if _, created, err := store.CreateNotificationStateIfAbsent(ctx, model.NotificationState{
			DedupKey:         autoKey,
			FaultDomain:      "automation:tsk_b6",
			Kind:             model.NotificationKindAutomationFailures,
			SourceID:         "tsk_b6",
			SourceName:       "Rule B6",
			Title:            "Rule B6 failed 3 times in a row",
			OccurrenceCount:  3,
			FirstTriggeredAt: t0,
			LastOccurredAt:   t0,
			AcknowledgedAt:   &ackAt,
			UpdatedAt:        ackAt,
		}); err != nil || !created {
			t.Fatalf("create auto state: (%v, %v)", created, err)
		}

		if ok, err := store.UpdateNotificationStateObservation(ctx, autoKey, "Rule B6", "Rule B6 failed 3 times in a row", "same time", 3, t0, t0.Add(6*time.Minute)); err != nil || !ok {
			t.Fatalf("UpdateNotificationStateObservation(same time) = (%v, %v)", ok, err)
		}
		row, err := store.NotificationState(ctx, autoKey)
		if err != nil || row.AcknowledgedAt == nil || !row.AcknowledgedAt.Equal(ackAt) {
			t.Fatalf("same-timestamp observation must preserve acknowledged_at: (%+v, %v)", row, err)
		}

		if ok, err := store.UpdateNotificationStateObservation(ctx, autoKey, "Rule B6", "Rule B6 failed 3 times in a row", "older time", 3, t0.Add(-time.Minute), t0.Add(7*time.Minute)); err != nil || !ok {
			t.Fatalf("UpdateNotificationStateObservation(older time) = (%v, %v)", ok, err)
		}
		row, err = store.NotificationState(ctx, autoKey)
		if err != nil || row.AcknowledgedAt == nil || !row.AcknowledgedAt.Equal(ackAt) {
			t.Fatalf("older-timestamp observation must preserve acknowledged_at: (%+v, %v)", row, err)
		}

		tNew := t0.Add(10 * time.Minute)
		if ok, err := store.UpdateNotificationStateObservation(ctx, autoKey, "Rule B6", "Rule B6 failed 4 times in a row", "newer fail", 4, tNew, tNew); err != nil || !ok {
			t.Fatalf("UpdateNotificationStateObservation(newer time) = (%v, %v)", ok, err)
		}
		row, err = store.NotificationState(ctx, autoKey)
		if err != nil || row.AcknowledgedAt != nil || row.OccurrenceCount != 4 || !row.LastOccurredAt.Equal(tNew) {
			t.Fatalf("newer observation must clear acknowledged_at and advance last_occurred_at: (%+v, %v)", row, err)
		}

		outboxKey := "ops:outbox_failed:ch_b6"
		if _, created, err := store.CreateNotificationStateIfAbsent(ctx, model.NotificationState{
			DedupKey:         outboxKey,
			FaultDomain:      "channel:ch_b6",
			Kind:             model.NotificationKindOutboxFailed,
			SourceID:         "ch_b6",
			SourceName:       "Slack B6",
			Title:            "1 message failed to send",
			OccurrenceCount:  1,
			FirstTriggeredAt: t0,
			LastOccurredAt:   t0,
			AcknowledgedAt:   &ackAt,
			UpdatedAt:        ackAt,
		}); err != nil || !created {
			t.Fatalf("create outbox state: (%v, %v)", created, err)
		}

		sameOutbox, found, err := store.IncrementNotificationStateOccurrence(ctx, outboxKey, 1, "Slack B6", nil, "same time", t0, t0.Add(6*time.Minute))
		if err != nil || !found || sameOutbox.AcknowledgedAt == nil || !sameOutbox.AcknowledgedAt.Equal(ackAt) {
			t.Fatalf("same-timestamp occurrence must preserve acknowledged_at: (%+v, %v, %v)", sameOutbox, found, err)
		}

		newerOutbox, found, err := store.IncrementNotificationStateOccurrence(ctx, outboxKey, 2, "Slack B6", nil, "newer fail", tNew, tNew)
		if err != nil || !found || newerOutbox.AcknowledgedAt != nil || newerOutbox.OccurrenceCount != 4 || !newerOutbox.LastOccurredAt.Equal(tNew) {
			t.Fatalf("newer occurrence must clear acknowledged_at: (%+v, %v, %v)", newerOutbox, found, err)
		}

		offlineKey := "ops:channel_offline:ch_b6"
		if _, created, err := store.CreateNotificationStateIfAbsent(ctx, model.NotificationState{
			DedupKey:         offlineKey,
			FaultDomain:      "channel:ch_b6",
			Kind:             model.NotificationKindChannelOffline,
			SourceID:         "ch_b6",
			SourceName:       "Slack B6",
			Title:            "Slack B6 is offline",
			OccurrenceCount:  1,
			SuppressedCount:  0,
			FirstTriggeredAt: t0,
			LastOccurredAt:   t0,
			AcknowledgedAt:   &ackAt,
			UpdatedAt:        ackAt,
		}); err != nil || !created {
			t.Fatalf("create offline state: (%v, %v)", created, err)
		}

		supRow, found, err := store.IncrementNotificationStateSuppressed(ctx, offlineKey, 3, tNew)
		if err != nil || !found || supRow.AcknowledgedAt == nil || !supRow.AcknowledgedAt.Equal(ackAt) || supRow.SuppressedCount != 3 {
			t.Fatalf("IncrementNotificationStateSuppressed must preserve acknowledged_at and increment suppressed_count: (%+v, %v, %v)", supRow, found, err)
		}
	})
}

func TestNotificationDeliveriesBoundedAndPaginated(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		t0 := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)

		var createdIDs []base.NotificationDeliveryID
		for i := range 205 {
			row, err := store.CreateNotificationDelivery(ctx, model.NotificationDelivery{
				DedupKey:       fmt.Sprintf("custom:test:%d", i),
				Category:       model.NotificationCategoryCustom,
				Kind:           model.NotificationKindCustom,
				FaultDomain:    "",
				SourceName:     "sla-plugin",
				AlertEventType: "",
				ItemCount:      1,
				ChannelKind:    model.NotificationChannelDesktop,
				Status:         model.NotificationStatusDispatched,
				Title:          fmt.Sprintf("Notice %d", i),
				Summary:        "summary",
				CreatedAt:      t0.Add(time.Duration(i) * time.Second),
			})
			if err != nil {
				t.Fatalf("CreateNotificationDelivery %d: %v", i, err)
			}
			createdIDs = append(createdIDs, row.ID)
		}

		all, hasMore, err := store.ListNotificationDeliveries(ctx, "", 200)
		if err != nil {
			t.Fatalf("ListNotificationDeliveries(200): %v", err)
		}
		if len(all) != model.NotificationMaxDeliveries || hasMore {
			t.Fatalf("retained = %d (hasMore=%v), want %d (hasMore=false)", len(all), hasMore, model.NotificationMaxDeliveries)
		}
		if all[0].ID != createdIDs[204] {
			t.Fatalf("newest ID = %s, want %s", all[0].ID, createdIDs[204])
		}

		page1, hasMore1, err := store.ListNotificationDeliveries(ctx, "", 50)
		if err != nil || len(page1) != 50 || !hasMore1 {
			t.Fatalf("page1 = (len=%d, hasMore=%v, err=%v)", len(page1), hasMore1, err)
		}
		page2, hasMore2, err := store.ListNotificationDeliveries(ctx, page1[len(page1)-1].ID, 50)
		if err != nil || len(page2) != 50 || !hasMore2 {
			t.Fatalf("page2 = (len=%d, hasMore=%v, err=%v)", len(page2), hasMore2, err)
		}
		if page2[0].ID >= page1[len(page1)-1].ID {
			t.Fatalf("page2 first ID %s not strictly before page1 last ID %s", page2[0].ID, page1[len(page1)-1].ID)
		}

		obID := string(base.NewOutboxID())
		pendingRow, err := store.CreateNotificationDelivery(ctx, model.NotificationDelivery{
			DedupKey:       "ops:outbox_failed:global",
			Category:       model.NotificationCategoryOps,
			Kind:           model.NotificationKindOutboxFailed,
			FaultDomain:    "outbox:global",
			AlertEventType: model.NotificationAlertEventTriggered,
			ItemCount:      3,
			ChannelKind:    model.NotificationChannelIM,
			Status:         model.NotificationStatusPending,
			OutboxID:       obID,
			Title:          "Outbox failed",
			CreatedAt:      t0.Add(time.Hour),
		})
		if err != nil {
			t.Fatalf("CreateNotificationDelivery pending: %v", err)
		}
		pending, err := store.ListPendingNotificationDeliveries(ctx)
		if err != nil || len(pending) != 1 || pending[0].ID != pendingRow.ID {
			t.Fatalf("ListPendingNotificationDeliveries = (%+v, %v)", pending, err)
		}
		updated, err := store.UpdateNotificationDeliveryByOutboxID(ctx, obID, model.NotificationStatusFailed, "channel rejected")
		if err != nil || updated != 1 {
			t.Fatalf("UpdateNotificationDeliveryByOutboxID = (%d, %v), want 1", updated, err)
		}
		pendingAfter, err := store.ListPendingNotificationDeliveries(ctx)
		if err != nil || len(pendingAfter) != 0 {
			t.Fatalf("ListPendingNotificationDeliveries after update = (%+v, %v), want 0", pendingAfter, err)
		}
	})
}

func TestNotificationDeliveriesConcurrentPruneBounds(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		t0 := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)

		allIDs := make([]base.NotificationDeliveryID, 0, model.NotificationMaxDeliveries+10)
		for i := range model.NotificationMaxDeliveries {
			row, err := store.CreateNotificationDelivery(ctx, model.NotificationDelivery{
				DedupKey:    fmt.Sprintf("custom:seed:%d", i),
				Category:    model.NotificationCategoryCustom,
				Kind:        model.NotificationKindCustom,
				ChannelKind: model.NotificationChannelDesktop,
				Status:      model.NotificationStatusDispatched,
				Title:       fmt.Sprintf("Seed %d", i),
				CreatedAt:   t0.Add(time.Duration(i) * time.Millisecond),
			})
			if err != nil {
				t.Fatalf("seed %d: %v", i, err)
			}
			allIDs = append(allIDs, row.ID)
		}

		const workers = 10
		start := make(chan struct{})
		var wg sync.WaitGroup
		var mu sync.Mutex
		errs := make([]error, 0)

		for i := range workers {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-start
				row, err := store.CreateNotificationDelivery(ctx, model.NotificationDelivery{
					DedupKey:    fmt.Sprintf("custom:concurrent:%d", idx),
					Category:    model.NotificationCategoryCustom,
					Kind:        model.NotificationKindCustom,
					ChannelKind: model.NotificationChannelIM,
					Status:      model.NotificationStatusDispatched,
					Title:       fmt.Sprintf("Concurrent %d", idx),
					CreatedAt:   t0.Add(time.Hour + time.Duration(idx)*time.Millisecond),
				})
				mu.Lock()
				if err != nil {
					errs = append(errs, err)
				} else {
					allIDs = append(allIDs, row.ID)
				}
				mu.Unlock()
			}(i)
		}
		close(start)
		wg.Wait()

		if len(errs) > 0 {
			t.Fatalf("concurrent CreateNotificationDelivery errors: %v", errs)
		}

		var rawCount int64
		if err := handle.Read().WithContext(ctx).Model(&model.NotificationDelivery{}).Count(&rawCount).Error; err != nil {
			t.Fatalf("raw count: %v", err)
		}
		if rawCount != model.NotificationMaxDeliveries {
			t.Fatalf("raw COUNT(*) = %d, want exactly %d", rawCount, model.NotificationMaxDeliveries)
		}

		slices.SortFunc(allIDs, func(a, b base.NotificationDeliveryID) int {
			if a > b {
				return -1
			}
			if a < b {
				return 1
			}
			return 0
		})
		wantIDs := allIDs[:model.NotificationMaxDeliveries]

		var gotIDs []base.NotificationDeliveryID
		if err := handle.Read().WithContext(ctx).
			Model(&model.NotificationDelivery{}).
			Order("id DESC").
			Pluck("id", &gotIDs).Error; err != nil {
			t.Fatalf("pluck ids: %v", err)
		}
		if !slices.Equal(gotIDs, wantIDs) {
			t.Fatalf("retained IDs mismatch: got len=%d first=%s last=%s, want first=%s last=%s", len(gotIDs), gotIDs[0], gotIDs[len(gotIDs)-1], wantIDs[0], wantIDs[len(wantIDs)-1])
		}
	})
}

func TestUpdateNotificationStateAckVersionAndDisabledKindGuards(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		t3 := time.Date(2027, 1, 2, 0, 0, 3, 0, time.UTC)
		t5 := time.Date(2027, 1, 2, 0, 0, 5, 0, time.UTC)
		ackAt := time.Date(2027, 1, 2, 0, 0, 6, 0, time.UTC)

		autoKey := "ops:automation_failures:tsk_guard"
		if _, _, err := store.CreateNotificationStateIfAbsent(ctx, model.NotificationState{
			DedupKey:         autoKey,
			FaultDomain:      "automation:tsk_guard",
			Kind:             model.NotificationKindAutomationFailures,
			SourceID:         "tsk_guard",
			SourceName:       "Guard Rule",
			Title:            "Guard Rule failed 4 times in a row",
			OccurrenceCount:  4,
			FirstTriggeredAt: t3,
			LastOccurredAt:   t5,
			UpdatedAt:        t5,
		}); err != nil {
			t.Fatalf("create auto state: %v", err)
		}

		gotStale, modStale, err := store.UpdateNotificationStateAck(ctx, autoKey, &ackAt, ackAt, &t3)
		if err != nil || modStale || gotStale.AcknowledgedAt != nil {
			t.Fatalf("stale seenOccurredAt must not ack: (%+v, mod=%v, err=%v)", gotStale, modStale, err)
		}

		gotDisabled, modDisabled, err := store.UpdateNotificationStateAck(ctx, autoKey, &ackAt, ackAt, &t5, model.NotificationKindAutomationFailures)
		if err != nil || modDisabled || gotDisabled.AcknowledgedAt != nil {
			t.Fatalf("disabled kind must not ack: (%+v, mod=%v, err=%v)", gotDisabled, modDisabled, err)
		}

		gotMatch, modMatch, err := store.UpdateNotificationStateAck(ctx, autoKey, &ackAt, ackAt, &t5)
		if err != nil || !modMatch || gotMatch.AcknowledgedAt == nil || !gotMatch.AcknowledgedAt.Equal(ackAt) {
			t.Fatalf("matching seenOccurredAt must ack: (%+v, mod=%v, err=%v)", gotMatch, modMatch, err)
		}

		offKey := "ops:channel_offline:ch_guard"
		if _, _, err := store.CreateNotificationStateIfAbsent(ctx, model.NotificationState{
			DedupKey:         offKey,
			FaultDomain:      "channel:ch_guard",
			Kind:             model.NotificationKindChannelOffline,
			SourceID:         "ch_guard",
			SourceName:       "Bot Guard",
			Title:            "Bot Guard is offline",
			OccurrenceCount:  1,
			SuppressedCount:  2,
			FirstTriggeredAt: t3,
			LastOccurredAt:   t5,
			UpdatedAt:        t5,
		}); err != nil {
			t.Fatalf("create offline state: %v", err)
		}

		gotOffDisabled, modOffDisabled, err := store.UpdateNotificationStateAck(ctx, offKey, &ackAt, ackAt, &t3, model.NotificationKindChannelOffline)
		if err != nil || modOffDisabled || gotOffDisabled.AcknowledgedAt != nil {
			t.Fatalf("disabled channel_offline must not ack: (%+v, mod=%v, err=%v)", gotOffDisabled, modOffDisabled, err)
		}

		gotOff, modOff, err := store.UpdateNotificationStateAck(ctx, offKey, &ackAt, ackAt, &t3)
		if err != nil || !modOff || gotOff.AcknowledgedAt == nil {
			t.Fatalf("channel_offline with older seenOccurredAt must still ack when enabled: (%+v, mod=%v, err=%v)", gotOff, modOff, err)
		}
	})
}
