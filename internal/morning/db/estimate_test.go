package db_test

import (
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
)

func TestStoredMessageEstimate(t *testing.T) {
	t.Parallel()
	runBackupStore(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		channelID := base.NewChannelID()
		day1 := time.Date(2026, 11, 10, 9, 15, 0, 0, time.Local)
		day2 := time.Date(2026, 11, 12, 16, 45, 0, 0, time.Local)
		for _, msg := range []model.Message{
			{ID: "m1", ChannelID: channelID, SessionID: "s1", Type: "text", Content: "你好", Time: day1},
			{ID: "m2", ChannelID: channelID, SessionID: "s1", Type: "text", Content: "ok", Time: day1.Add(30 * time.Minute)},
			{ID: "m3", ChannelID: channelID, SessionID: "s1", Type: "image", Content: "ignored-bytes", Time: day2},
			{ID: "m4", ChannelID: channelID, SessionID: "s1", SubsessionID: "sub1", Type: "text", Content: "thread", Time: day2},
		} {
			if err := store.SaveMessage(ctx, msg); err != nil {
				t.Fatal(err)
			}
		}

		est, err := store.StoredMessageEstimate(ctx, channelID, model.MessageEstimateQuery{
			SessionID: "s1",
			Start:     "2026-11-01",
			End:       "2026-12-01",
			G:         "day",
		})
		if err != nil {
			t.Fatal(err)
		}
		if est.G != "day" || est.Total.Messages != 3 || est.Total.TextBytes != 8 || est.Total.Types["text"] != 2 || est.Total.Types["image"] != 1 || len(est.Items) != 2 {
			t.Fatalf("unexpected day estimate: %+v", est)
		}
		if est.Items[0].Messages != 2 || est.Items[0].TextBytes != 8 || est.Items[1].Messages != 1 || est.Items[1].TextBytes != 0 {
			t.Fatalf("unexpected bucket breakdown: %+v", est.Items)
		}

		subEst, err := store.StoredMessageEstimate(ctx, channelID, model.MessageEstimateQuery{
			SessionID:    "s1",
			SubsessionID: "sub1",
			Start:        "2026-11-01",
			End:          "2026-12-01",
			G:            "day",
		})
		if err != nil {
			t.Fatal(err)
		}
		if subEst.Total.Messages != 1 || subEst.Total.TextBytes != 6 || len(subEst.Items) != 1 {
			t.Fatalf("unexpected subsession estimate: %+v", subEst)
		}
	})
}
