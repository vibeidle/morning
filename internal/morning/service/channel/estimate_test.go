package channel_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morningcli/integration/testsource"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	sdk "github.com/vibeidle/morning/pkg/channel"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/database"
)

// TestEstimateProjection exercises the SDK registry, real HTTP/yamux, typed client and domain projection with outward-aligned buckets.
func TestEstimateProjection(t *testing.T) {
	previous := time.Local
	time.Local = time.FixedZone("UTC+8", 8*3600)
	t.Cleanup(func() { time.Local = previous })
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		manager := newFilterService(t, store)
		source := testsource.New()
		at := time.Date(2026, 9, 1, 10, 0, 0, 0, time.Local)
		source.AppendMessages(
			channelmodel.Message{ID: "text", SessionID: testsource.SessionID, Type: "text", Time: at.Add(5 * time.Minute), Content: "你好"},
			channelmodel.Message{ID: "reply", SessionID: testsource.SessionID, Type: "text", Time: at.Add(30 * time.Minute), Content: "ok", ReplyTo: "quoted", Submessages: []channelmodel.Submessage{{Type: "quote", Content: "A long quoted body must not count toward the reply's own text."}}},
			channelmodel.Message{ID: "image", SessionID: testsource.SessionID, Type: "image", Time: at.Add(80 * time.Minute), Content: "Rendered image description"},
		)
		peer, err := sdk.New(sdk.Config{MorningURL: "http://localhost", Info: channelmodel.Info{ChannelType: "mock", AccountID: "estimate"}})
		if err != nil {
			t.Fatal(err)
		}
		if err := source.Register(peer); err != nil {
			t.Fatal(err)
		}
		channelID, _, connected := channeltest.StartPeer(t, t.Context(), manager, model.Channel{ChannelType: "mock", AccountID: "estimate", Finger: "fixture"}, &http.Server{Handler: peer})
		select {
		case err := <-connected:
			if err != nil {
				t.Fatal(err)
			}
		case <-t.Context().Done():
			t.Fatal(t.Context().Err())
		}
		ctx := model.WithToolCaller(t.Context(), "internal", "estimate-contract")
		value, declared, err := manager.EstimateMessages(ctx, channelID, model.MessageEstimateQuery{SessionID: testsource.SessionID, Start: at.Add(30 * time.Minute).Format(time.RFC3339), End: at.Add(90 * time.Minute).Format(time.RFC3339)})
		if err != nil || !declared {
			t.Fatalf("estimate declared=%v error=%v", declared, err)
		}
		if value.G != "hour" || value.Start.Format(time.RFC3339) != "2026-09-01T10:00:00+08:00" || value.End.Format(time.RFC3339) != "2026-09-01T12:00:00+08:00" || value.Total.Messages != 3 || value.Total.TextBytes != 8 || value.Total.Types["text"] != 2 || value.Total.Types["image"] != 1 || len(value.Total.Types) != 2 || value.Total.Tokens != nil || len(value.Items) != 2 {
			t.Fatalf("projected estimate=%+v", value)
		}
		if value.Items[0].Messages != 2 || value.Items[0].TextBytes != 8 || value.Items[0].Types["text"] != 2 || value.Items[1].Messages != 1 || value.Items[1].TextBytes != 0 || value.Items[1].Types["image"] != 1 {
			t.Fatalf("items=%+v", value.Items)
		}
	})
}
