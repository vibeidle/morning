package db_test

import (
	"fmt"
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
			Kind:             model.NotificationKindChannelOffline,
			SourceID:         "ch_abc123",
			Title:            "Channel offline",
			Summary:          "Offline for 5m",
			Link:             "/channels/ch_abc123/info",
			FirstTriggeredAt: t0,
			UpdatedAt:        t0,
		}
		got, created, err := store.CreateNotificationStateIfAbsent(ctx, st)
		if err != nil || !created || got.DedupKey != st.DedupKey {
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

		muteUntil := t0.Add(24 * time.Hour)
		muted, err := store.UpdateNotificationStateMute(ctx, st.DedupKey, &muteUntil, t0.Add(time.Minute))
		if err != nil || muted.MutedUntil == nil || !muted.MutedUntil.Equal(muteUntil) {
			t.Fatalf("mute = (%+v, %v), want muted_until=%v", muted, err, muteUntil)
		}
		unmuted, err := store.UpdateNotificationStateMute(ctx, st.DedupKey, nil, t0.Add(2*time.Minute))
		if err != nil || unmuted.MutedUntil != nil {
			t.Fatalf("unmute = (%+v, %v), want nil muted_until", unmuted, err)
		}
		if _, err := store.UpdateNotificationStateMute(ctx, "ops:missing", nil, t0); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("mute missing err = %v, want ErrNotFound", err)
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

func TestNotificationDeliveriesBoundedAndPaginated(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		t0 := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)

		var createdIDs []base.NotificationDeliveryID
		for i := range 205 {
			row, err := store.CreateNotificationDelivery(ctx, model.NotificationDelivery{
				DedupKey:    fmt.Sprintf("custom:test:%d", i),
				Category:    model.NotificationCategoryCustom,
				Kind:        model.NotificationKindCustom,
				ChannelKind: model.NotificationChannelDesktop,
				Status:      model.NotificationStatusDispatched,
				Title:       fmt.Sprintf("Notice %d", i),
				Summary:     "summary",
				CreatedAt:   t0.Add(time.Duration(i) * time.Second),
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
			DedupKey:    "ops:outbox_failed",
			Category:    model.NotificationCategoryOps,
			Kind:        model.NotificationKindOutboxFailed,
			ChannelKind: model.NotificationChannelIM,
			Status:      model.NotificationStatusPending,
			OutboxID:    obID,
			Title:       "Outbox failed",
			CreatedAt:   t0.Add(time.Hour),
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
