package db_test

import (
	"strings"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func TestWebhookCallRetention(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		event, _ := sqltype.ParseJSON([]byte(`{"channelID":"test","type":"message.created","data":{}}`))
		webhookID, otherID := base.NewWebhookID(), base.NewWebhookID()
		now := time.Now().UTC()
		rows := make([]model.WebhookCall, 1002)
		for i := range rows {
			owner := webhookID
			if i%2 == 0 {
				owner = otherID
			}
			rows[i] = model.WebhookCall{ID: base.NewWebhookCallID(), WebhookID: owner, Event: event, Status: "succeeded", StartedAt: now, FinishedAt: now}
		}
		if err := handle.Write().CreateInBatches(rows, 100).Error; err != nil {
			t.Fatal(err)
		}
		if err := store.PruneWebhookCalls(t.Context()); err != nil {
			t.Fatal(err)
		}
		var count int64
		if err := handle.Read().Model(&model.WebhookCall{}).Count(&count).Error; err != nil || count != 1000 {
			t.Fatal(count, err)
		}
		var removed int64
		if err := handle.Read().Model(&model.WebhookCall{}).Where("id IN ?", []base.WebhookCallID{rows[0].ID, rows[1].ID}).Count(&removed).Error; err != nil || removed != 0 {
			t.Fatal("did not remove oldest across webhooks", removed, err)
		}
		expired := model.WebhookCall{ID: base.NewWebhookCallID(), WebhookID: webhookID, Event: event, Status: "failed", StartedAt: now.Add(-8 * 24 * time.Hour), FinishedAt: now}
		if err := store.SaveWebhookCall(t.Context(), &expired); err != nil {
			t.Fatal(err)
		}
		if err := store.PruneWebhookCalls(t.Context()); err != nil {
			t.Fatal(err)
		}
		calls, err := store.WebhookCalls(t.Context(), webhookID, "", rows[999].ID, "", 100)
		if err != nil || len(calls) != 1 || calls[0].ID != rows[1001].ID {
			t.Fatal("retention/cursor or deleted-config lookup", calls, err)
		}
	})
}

func TestWebhookCallRetentionUTF8ByteQuota(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		whID := base.NewWebhookID()
		now := time.Now().UTC()

		evPayload, err := sqltype.ParseJSON([]byte(`{"type":"rpa.tick","data":{"text":"` + strings.Repeat("测", 220_000) + `"}}`))
		if err != nil {
			t.Fatal(err)
		}
		respPayload := strings.Repeat("试", 20_000)

		const totalRows = 100
		rows := make([]model.WebhookCall, totalRows)
		for i := range totalRows {
			status := "succeeded"
			if i%2 == 1 {
				status = "failed"
			}
			rows[i] = model.WebhookCall{
				ID:           base.NewWebhookCallID(),
				AttemptNo:    1,
				WebhookID:    whID,
				EventID:      "evt_utf8",
				EventType:    "rpa.tick",
				URL:          "http://127.0.0.1:1/wh",
				Event:        evPayload,
				Status:       status,
				StatusCode:   200,
				ResponseBody: respPayload,
				StartedAt:    now.Add(time.Duration(i) * time.Millisecond),
				FinishedAt:   now.Add(time.Duration(i) * time.Millisecond),
			}
		}
		if err := handle.Write().WithContext(ctx).CreateInBatches(rows, 20).Error; err != nil {
			t.Fatal(err)
		}
		if err := store.PruneWebhookCalls(ctx); err != nil {
			t.Fatal(err)
		}

		var remaining []model.WebhookCall
		if err := handle.Read().WithContext(ctx).Where("webhook_id = ?", whID).Order("id ASC").Find(&remaining).Error; err != nil {
			t.Fatal(err)
		}
		if len(remaining) == totalRows || len(remaining) == 0 {
			t.Fatalf("expected UTF-8 byte quota pruning to remove oldest rows while keeping newest, got %d/%d rows", len(remaining), totalRows)
		}
		var totalBytes int64
		for _, r := range remaining {
			totalBytes += int64(len(r.Event.Bytes()) + len(r.ResponseBody))
		}
		if totalBytes > db.WebhookCallQuotaBytes {
			t.Fatalf("retained UTF-8 bytes = %d exceeds quota %d (%d rows kept)", totalBytes, db.WebhookCallQuotaBytes, len(remaining))
		}
		if remaining[len(remaining)-1].ID != rows[totalRows-1].ID {
			t.Fatalf("newest row was not preserved: got %s want %s", remaining[len(remaining)-1].ID, rows[totalRows-1].ID)
		}
	})
}

func TestRecordWebhookDropWindowPreservesBounds(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		whID := base.NewWebhookID()
		t1 := sqltype.NormalizeTime(time.Now().UTC().Add(-10 * time.Second))
		t2 := sqltype.NormalizeTime(t1.Add(3 * time.Second))
		t3 := sqltype.NormalizeTime(t2.Add(2 * time.Second))

		if err := store.RecordWebhookDropWindow(ctx, whID, t1, t2, 4); err != nil {
			t.Fatal(err)
		}
		if err := store.RecordWebhookDropWindow(ctx, whID, t2.Add(500*time.Millisecond), t3, 6); err != nil {
			t.Fatal(err)
		}
		drops, err := store.WebhookDrops(ctx, whID, true)
		if err != nil || len(drops) != 1 {
			t.Fatalf("drops = %+v (err=%v), want 1 coalesced window", drops, err)
		}
		if !drops[0].StartedAt.Equal(t1) || !drops[0].EndedAt.Equal(t3) || drops[0].Dropped != 10 {
			t.Fatalf("window = [%v, %v] dropped=%d, want [%v, %v] dropped=10", drops[0].StartedAt, drops[0].EndedAt, drops[0].Dropped, t1, t3)
		}
	})
}
