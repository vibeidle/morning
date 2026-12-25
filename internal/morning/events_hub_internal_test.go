package morning

import (
	"slices"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	eventservice "github.com/vibeidle/morning/internal/morning/service/events"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// TestEventsHubTypeCacheEvictsExpiredAndPreservesConcurrentRefresh verifies M11:
// 1. Warm cache -> newly committed type appears immediately.
// 2. Delete last event_log row of an unreferenced type -> after TTL expiry, expired type is evicted from both DB cache and Hub.knownTypes.
// 3. A type recorded concurrently after BeginTypeSync (during refresh window) survives FinishTypeSync and remains visible.
func TestEventsHubTypeCacheEvictsExpiredAndPreservesConcurrentRefresh(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		ch, err := store.EnsureChannel(ctx, "mock", "m11-evict")
		if err != nil {
			t.Fatal(err)
		}
		hub, err := eventservice.New()
		if err != nil {
			t.Fatal(err)
		}
		defer hub.Close()

		svc := NewEventsHubService(store, hub, nil, nil, nil)

		if _, err := svc.EventTypes(ctx); err != nil {
			t.Fatal(err)
		}

		emptyObj, _ := sqltype.ParseJSON([]byte(`{}`))
		ephemeral := &model.EventLog{ChannelID: ch.ID, Type: "rpa.ephemeral", Data: emptyObj, Time: time.Now()}
		if err := store.AppendEventBatch(ctx, []*model.EventLog{ephemeral}); err != nil {
			t.Fatal(err)
		}
		hub.RecordEventType("rpa.ephemeral")

		typesNow, err := svc.EventTypes(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(typesNow, func(x model.EventTypeInfo) bool { return x.Type == "rpa.ephemeral" }) {
			t.Fatalf("rpa.ephemeral should be visible immediately after commit")
		}

		if err := h.Write().WithContext(ctx).Where("event_id = ?", ephemeral.EventID).Delete(&model.EventLog{}).Error; err != nil {
			t.Fatal(err)
		}
		svc.typesMu.Lock()
		svc.typesCacheTime = time.Now().Add(-eventsTypesCacheTTL - time.Second)
		svc.typesMu.Unlock()

		syncGen := hub.BeginTypeSync()
		hub.RecordEventType("rpa.concurrent")
		hub.FinishTypeSync(syncGen, nil)
		if !slices.Contains(hub.KnownEventTypes(), "rpa.concurrent") {
			t.Fatalf("rpa.concurrent recorded during refresh window was lost")
		}
		if slices.Contains(hub.KnownEventTypes(), "rpa.ephemeral") {
			t.Fatalf("rpa.ephemeral should have been evicted by FinishTypeSync")
		}

		hub.RecordEventType("rpa.ephemeral_again")
		svc.typesMu.Lock()
		svc.typesCacheTime = time.Now().Add(-eventsTypesCacheTTL - time.Second)
		svc.typesMu.Unlock()

		typesAfter, err := svc.EventTypes(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(typesAfter, func(x model.EventTypeInfo) bool { return x.Type == "rpa.ephemeral" || x.Type == "rpa.ephemeral_again" }) {
			t.Fatalf("expired unreferenced types should have disappeared after TTL refresh: %+v", typesAfter)
		}
	})
}
