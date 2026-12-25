package channel_test

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

type loopSessionSource struct{}

func (*loopSessionSource) Info(context.Context) (model.Channel, error) {
	return model.Channel{ChannelType: "mock", AccountID: "session-loop"}, nil
}

func (s *loopSessionSource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name, args := channeltest.Call(r)
	if name != channelclient.ToolSessionList {
		http.NotFound(w, r)
		return
	}
	var page channelclient.SessionPage
	switch args.Get("after") {
	case "":
		page = channelclient.SessionPage{Items: []channelclient.SessionResp{{ID: "s1", Name: "first"}}, Pagination: base.Pagination{HasMoreAfter: true, AfterCursor: "A"}}
	case "A":
		page = channelclient.SessionPage{Items: []channelclient.SessionResp{{ID: "s1", Name: "second"}}, Pagination: base.Pagination{HasMoreAfter: true, AfterCursor: "B"}}
	default:
		page = channelclient.SessionPage{Items: []channelclient.SessionResp{{ID: "s1", Name: "third"}, {ID: "s2", Name: "new"}}, Pagination: base.Pagination{HasMoreAfter: true, AfterCursor: "A"}}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.MarshalWrite(w, struct {
		Code string `json:"code"`
		Data any    `json:"data"`
	}{Code: "ok", Data: page})
}

func TestBackupSessionLoopDoesNotCommitFailedPage(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}

	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := model.WithToolCaller(t.Context(), "user", "backup-session-loop")
		home := t.TempDir()
		service, err := channel.New(4, channel.ToolConfig{Timeout: time.Second, TimeoutMax: 600 * time.Second, RetentionDays: 7, RetentionCount: 100000}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err = service.StartBackups(ctx, home, nil); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = service.Close() })
		channeltest.Connect(t, service, &loopSessionSource{}, nil)
		rows, err := service.ListChannels(ctx, model.Page{})
		if err != nil || len(rows) != 1 {
			t.Fatal(rows, err)
		}
		id := rows[0].ID
		if _, err = service.UpdateMessageBackup(ctx, id, true); err != nil {
			t.Fatal(err)
		}
		waitBackup(t, func() bool {
			progress, err := service.MessageBackupProgress(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			return progress.Status == "error"
		})
		cfg := database.DefaultConfig(database.SQLite)
		cfg.SQLite.Path = filepath.Join(home, "backup", string(id), "db", "backup.db")
		handle, err := database.Open(ctx, cfg, zerolog.Nop())
		if err != nil {
			t.Fatal(err)
		}
		defer handle.Close()
		row, err := db.ReadBackupSession(ctx, handle, "s1")
		if err != nil || row.Session.Name != "second" || row.Progress.HistoryCursor != "" {
			t.Fatalf("failed page was committed: %+v %v", row, err)
		}
		if _, err = db.ReadBackupSession(ctx, handle, "s2"); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("failed page created a session: %v", err)
		}
	})
}
