package channel_test

import (
	"fmt"
	"net/http"
	"slices"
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
	"github.com/vibeidle/morning/pkg/errors"
)

func TestGetMessageContextWindowAndCursors(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		manager := newFilterService(t, store)
		source := testsource.New()
		at := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
		msgs := make([]channelmodel.Message, 0, 10)
		for i := 1; i <= 10; i++ {
			msgs = append(msgs, channelmodel.Message{
				ID:        fmt.Sprintf("m%02d", i),
				SessionID: testsource.SessionID,
				Type:      "text",
				Time:      at.Add(time.Duration(i) * time.Minute),
				Content:   fmt.Sprintf("message %d", i),
			})
		}
		source.AppendMessages(msgs...)
		peer, err := sdk.New(sdk.Config{MorningURL: "http://localhost", Info: channelmodel.Info{ChannelType: "mock", AccountID: "ctx-test"}})
		if err != nil {
			t.Fatal(err)
		}
		if err := source.Register(peer); err != nil {
			t.Fatal(err)
		}
		channelID, _, connected := channeltest.StartPeer(t, t.Context(), manager, model.Channel{ChannelType: "mock", AccountID: "ctx-test", Finger: "fixture"}, &http.Server{Handler: peer})
		select {
		case err := <-connected:
			if err != nil {
				t.Fatal(err)
			}
		case <-t.Context().Done():
			t.Fatal(t.Context().Err())
		}

		ctx := model.WithToolCaller(t.Context(), "internal", "ctx-contract")
		res, err := manager.GetMessageContext(ctx, string(channelID), testsource.SessionID, "m05", 2, 2)
		if err != nil {
			t.Fatalf("GetMessageContext: %v", err)
		}
		if res.Target.ID != "m05" {
			t.Fatalf("Target.ID = %q, want m05", res.Target.ID)
		}
		if len(res.Items) != 5 {
			t.Fatalf("len(Items) = %d, want 5 (m03..m07): %+v", len(res.Items), res.Items)
		}
		wantIDs := []string{"m03", "m04", "m05", "m06", "m07"}
		for i, want := range wantIDs {
			if res.Items[i].ID != want {
				t.Fatalf("Items[%d].ID = %q, want %q", i, res.Items[i].ID, want)
			}
		}
		if res.BeforeCursor == "" || res.AfterCursor == "" {
			t.Fatalf("expected non-empty BeforeCursor and AfterCursor, got before=%q after=%q", res.BeforeCursor, res.AfterCursor)
		}

		if _, err := manager.GetMessageContext(ctx, string(channelID), testsource.SessionID, "m05", -1, 2); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("expected ErrInvalidArgument for negative before, got %v", err)
		}
		if _, err := manager.GetMessageContext(ctx, string(channelID), testsource.SessionID, "m05", 2, 51); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("expected ErrInvalidArgument for after > 50, got %v", err)
		}
	})
}

func messageIDs(items []model.Message) []string {
	ids := make([]string, len(items))
	for i, m := range items {
		ids[i] = m.ID
	}
	return ids
}

func TestGetMessageContextSameTimestampAndEdgeCursors(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		home := t.TempDir()
		manager := newFilterService(t, store)
		if err := manager.StartBackups(t.Context(), home, nil); err != nil {
			t.Fatal(err)
		}
		source := testsource.New()
		tSame := time.Date(2026, 12, 8, 10, 5, 0, 0, time.UTC)
		onlineMsgs := []channelmodel.Message{
			{ID: "m01", SessionID: testsource.SessionID, Type: "text", Time: tSame.Add(-2 * time.Minute), Content: "m01"},
			{ID: "m02", SessionID: testsource.SessionID, Type: "text", Time: tSame.Add(-1 * time.Minute), Content: "m02"},
			{ID: "s01", SessionID: testsource.SessionID, Type: "text", Time: tSame, Content: "s01"},
			{ID: "s02", SessionID: testsource.SessionID, Type: "text", Time: tSame, Content: "s02"},
			{ID: "s03", SessionID: testsource.SessionID, Type: "text", Time: tSame, Content: "s03"},
			{ID: "s04", SessionID: testsource.SessionID, Type: "text", Time: tSame, Content: "s04"},
			{ID: "s05", SessionID: testsource.SessionID, Type: "text", Time: tSame, Content: "s05"},
			{ID: "s06", SessionID: testsource.SessionID, Type: "text", Time: tSame, Content: "s06"},
			{ID: "s07", SessionID: testsource.SessionID, Type: "text", Time: tSame, Content: "s07"},
			{ID: "z01", SessionID: testsource.SessionID, Type: "text", Time: tSame.Add(1 * time.Minute), Content: "z01"},
			{ID: "z02", SessionID: testsource.SessionID, Type: "text", Time: tSame.Add(2 * time.Minute), Content: "z02"},
		}
		source.AppendMessages(onlineMsgs...)
		peer, err := sdk.New(sdk.Config{MorningURL: "http://localhost", Info: channelmodel.Info{ChannelType: "mock", AccountID: "ctx-same-ts"}})
		if err != nil {
			t.Fatal(err)
		}
		if err := source.Register(peer); err != nil {
			t.Fatal(err)
		}
		channelID, _, connected := channeltest.StartPeer(t, t.Context(), manager, model.Channel{ChannelType: "mock", AccountID: "ctx-same-ts", Finger: "fixture"}, &http.Server{Handler: peer})
		select {
		case err := <-connected:
			if err != nil {
				t.Fatal(err)
			}
		case <-t.Context().Done():
			t.Fatal(t.Context().Err())
		}

		ctx := model.WithToolCaller(t.Context(), "internal", "ctx-same-ts")

		res, err := manager.GetMessageContext(ctx, string(channelID), testsource.SessionID, "s04", 2, 2)
		if err != nil {
			t.Fatalf("GetMessageContext(2,2): %v", err)
		}
		want := []string{"s02", "s03", "s04", "s05", "s06"}
		if got := messageIDs(res.Items); !slices.Equal(got, want) {
			t.Fatalf("GetMessageContext(2,2) IDs = %v, want %v", got, want)
		}
		if res.BeforeCursor == "" || res.AfterCursor == "" {
			t.Fatalf("expected non-empty cursors, got before=%q after=%q", res.BeforeCursor, res.AfterCursor)
		}

		res, err = manager.GetMessageContext(ctx, string(channelID), testsource.SessionID, "s04", 4, 4)
		if err != nil {
			t.Fatalf("GetMessageContext(4,4): %v", err)
		}
		want = []string{"m02", "s01", "s02", "s03", "s04", "s05", "s06", "s07", "z01"}
		if got := messageIDs(res.Items); !slices.Equal(got, want) {
			t.Fatalf("GetMessageContext(4,4) IDs = %v, want %v", got, want)
		}
		if res.BeforeCursor == "" || res.AfterCursor == "" {
			t.Fatalf("expected non-empty cursors for (4,4), got before=%q after=%q", res.BeforeCursor, res.AfterCursor)
		}

		res, err = manager.GetMessageContext(ctx, string(channelID), testsource.SessionID, "s04", 5, 5)
		if err != nil {
			t.Fatalf("GetMessageContext(5,5): %v", err)
		}
		want = []string{"m01", "m02", "s01", "s02", "s03", "s04", "s05", "s06", "s07", "z01", "z02"}
		if got := messageIDs(res.Items); !slices.Equal(got, want) {
			t.Fatalf("GetMessageContext(5,5) IDs = %v, want %v", got, want)
		}
		if res.BeforeCursor != "" || res.AfterCursor != "" {
			t.Fatalf("expected empty cursors at full boundaries, got before=%q after=%q", res.BeforeCursor, res.AfterCursor)
		}

		res, err = manager.GetMessageContext(ctx, string(channelID), testsource.SessionID, "s04", 1, 0)
		if err != nil {
			t.Fatalf("GetMessageContext(1,0): %v", err)
		}
		if got := messageIDs(res.Items); !slices.Equal(got, []string{"s03", "s04"}) {
			t.Fatalf("GetMessageContext(1,0) IDs = %v, want [s03 s04]", got)
		}
		if res.BeforeCursor == "" || res.AfterCursor != "" {
			t.Fatalf("GetMessageContext(1,0) cursors = before:%q after:%q", res.BeforeCursor, res.AfterCursor)
		}

		res, err = manager.GetMessageContext(ctx, string(channelID), testsource.SessionID, "s04", 0, 1)
		if err != nil {
			t.Fatalf("GetMessageContext(0,1): %v", err)
		}
		if got := messageIDs(res.Items); !slices.Equal(got, []string{"s04", "s05"}) {
			t.Fatalf("GetMessageContext(0,1) IDs = %v, want [s04 s05]", got)
		}
		if res.BeforeCursor != "" || res.AfterCursor == "" {
			t.Fatalf("GetMessageContext(0,1) cursors = before:%q after:%q", res.BeforeCursor, res.AfterCursor)
		}

		bakPeer, err := sdk.New(sdk.Config{MorningURL: "http://localhost", Info: channelmodel.Info{ChannelType: "mock", AccountID: "ctx-same-ts-bak"}})
		if err != nil {
			t.Fatal(err)
		}
		if err := testsource.New().Register(bakPeer); err != nil {
			t.Fatal(err)
		}
		bakChannelID, bakCloser, bakConnected := channeltest.StartPeer(t, t.Context(), manager, model.Channel{ChannelType: "mock", AccountID: "ctx-same-ts-bak", Finger: "fixture-bak"}, &http.Server{Handler: bakPeer})
		select {
		case err := <-bakConnected:
			if err != nil {
				t.Fatal(err)
			}
		case <-t.Context().Done():
			t.Fatal(t.Context().Err())
		}
		bakRows := make([]model.Message, 0, 27)
		bakRows = append(bakRows, model.Message{
			ChannelID: bakChannelID, SessionID: "s_burst", ID: "a00", Time: tSame.Add(-time.Minute), Type: "text", Content: "a00",
		})
		for i := 1; i <= 25; i++ {
			bakRows = append(bakRows, model.Message{
				ChannelID: bakChannelID, SessionID: "s_burst", ID: fmt.Sprintf("b%02d", i), Time: tSame, Type: "text", Content: fmt.Sprintf("b%02d", i),
			})
		}
		bakRows = append(bakRows, model.Message{
			ChannelID: bakChannelID, SessionID: "s_burst", ID: "z99", Time: tSame.Add(time.Minute), Type: "text", Content: "z99",
		})
		seedBackupDB(t, manager, bakChannelID, bakRows)
		_ = bakCloser.Close()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) && manager.IsOnline(bakChannelID) {
			time.Sleep(10 * time.Millisecond)
		}

		bakRes, err := manager.GetMessageContext(ctx, string(bakChannelID), "s_burst", "b13", 2, 2)
		if err != nil {
			t.Fatalf("backup GetMessageContext(b13, 2, 2): %v", err)
		}
		if !bakRes.FromBackup {
			t.Fatalf("expected FromBackup=true")
		}
		wantBurst := []string{"b11", "b12", "b13", "b14", "b15"}
		if got := messageIDs(bakRes.Items); !slices.Equal(got, wantBurst) {
			t.Fatalf("backup GetMessageContext(b13, 2, 2) IDs = %v, want %v", got, wantBurst)
		}
		if bakRes.BeforeCursor == "" || bakRes.AfterCursor == "" {
			t.Fatalf("expected non-empty backup cursors, got before=%q after=%q", bakRes.BeforeCursor, bakRes.AfterCursor)
		}

		prevPage, err := manager.ListMessages(ctx, bakChannelID, model.MessageQuery{
			SessionID: "s_burst",
			Before:    bakRes.BeforeCursor,
			Limit:     2,
			Source:    "backup",
		})
		if err != nil {
			t.Fatalf("ListMessages(Before): %v", err)
		}
		if got := messageIDs(prevPage.Items); !slices.Equal(got, []string{"b09", "b10"}) {
			t.Fatalf("ListMessages(Before) IDs = %v, want [b09 b10]", got)
		}

		nextPage, err := manager.ListMessages(ctx, bakChannelID, model.MessageQuery{
			SessionID: "s_burst",
			After:     bakRes.AfterCursor,
			Limit:     2,
			Source:    "backup",
		})
		if err != nil {
			t.Fatalf("ListMessages(After): %v", err)
		}
		if got := messageIDs(nextPage.Items); !slices.Equal(got, []string{"b16", "b17"}) {
			t.Fatalf("ListMessages(After) IDs = %v, want [b16 b17]", got)
		}
	})
}
