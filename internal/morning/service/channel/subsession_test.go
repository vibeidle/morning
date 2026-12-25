package channel_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/channelclient"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/internal/morning/service/events"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
)

func TestSubsessionOnlineOfflineAndAnchorFallback(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := model.WithToolCaller(t.Context(), "user", "subsession-reader")
		service, err := channel.New(4, channel.ToolConfig{Timeout: 2 * time.Second, TimeoutMax: 600 * time.Second, RetentionDays: 7, RetentionCount: 100000}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer service.Close()
		home := t.TempDir()
		if err = service.StartBackups(ctx, home, nil); err != nil {
			t.Fatal(err)
		}
		registration, err := service.Register(ctx, "", true, model.Channel{ChannelType: "mock", AccountID: "backup", SelfID: "self", Finger: "fixture"})
		if err != nil {
			t.Fatal(err)
		}
		id := base.ChannelID(registration.ChannelID)

		at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
		summary := channelclient.SubsessionSummary{ID: "t1", Name: "Thread", ReplyCount: 1, LastReplyTime: at}
		anchor := channelclient.MessageResp{ID: "anchor", SessionID: "s", Type: "text", Content: "anchor", Time: at, Subsessions: []channelclient.SubsessionSummary{summary}}
		source := &backupSource{messages: []channelclient.MessageResp{anchor}}
		source.subsessions = []channelclient.SubsessionResp{{ID: "t1", SessionID: "s", AnchorMessageID: "anchor", Name: "Thread", ReplyCount: 2, LastReplyTime: at, Content: "reply", Payload: jsontext.Value(`{"source":"thread"}`)}}
		wire := channeltest.Connect(t, service, source, nil)
		if _, err = service.UpdateMessageBackup(ctx, id, true); err != nil {
			t.Fatal(err)
		}
		report := func(kind string, value any) {
			t.Helper()
			raw, marshalErr := json.Marshal(value)
			if marshalErr != nil {
				t.Fatal(marshalErr)
			}
			err := service.WithSession(ctx, id, "fixture", func(ctx context.Context, _ model.Channel) error {
				_, reportErr := service.ReportEvent(ctx, base.ChannelEvent{ChannelType: "mock", AccountID: "backup", Type: kind, Data: raw})
				return reportErr
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		report("message.created", anchor)
		reply := channelclient.MessageResp{ID: "reply", SessionID: "s", SenderID: "other", Type: "text", Content: "reply", Time: at.Add(time.Second), SubsessionID: "t1"}
		report("message.created", reply)
		full := channelclient.SubsessionResp{ID: "t1", SessionID: "s", AnchorMessageID: "anchor", Name: "Thread", ReplyCount: 2, LastReplyTime: at.Add(2 * time.Second), Content: "reply", Payload: jsontext.Value(`{"source":"thread"}`)}
		report(event.SubsessionUpdated, full)
		backup := backupHandle(t, home, id)
		waitBackup(t, func() bool {
			saved, err := db.ReadBackupSubsession(ctx, backup, id, "s", "t1")
			return err == nil && saved.Content == "reply" && saved.ReplyCount == 2 && string(saved.Payload.Bytes()) == `{"source":"thread"}`
		})

		online, fromBackup, err := service.GetSubsession(ctx, id, "s", "t1")
		if err != nil || fromBackup || online.Content != "reply" || online.ReplyCount != 2 || string(online.Payload.Bytes()) != `{"source":"thread"}` {
			t.Fatalf("online subsession: %+v %v %v", online, fromBackup, err)
		}
		if err = wire.Close(); err != nil {
			t.Fatal(err)
		}
		waitBackup(t, func() bool { return !service.IsOnline(id) })
		offline, fromBackup, err := service.GetSubsession(ctx, id, "s", "t1")
		if err != nil || !fromBackup || offline.Content != "reply" || offline.ReplyCount != 2 || offline.AnchorMessageID != "anchor" {
			t.Fatalf("offline subsession: %+v %v %v", offline, fromBackup, err)
		}

		if err = backup.Write().Exec("DELETE FROM subsessions").Error; err != nil {
			t.Fatal(err)
		}
		fallback, fromBackup, err := service.GetSubsession(ctx, id, "s", "t1")
		if err != nil || !fromBackup || fallback.Name != "Thread" || fallback.ReplyCount != 1 || fallback.Content != "" || fallback.AnchorMessageID != "anchor" {
			t.Fatalf("anchor fallback: %+v %v %v", fallback, fromBackup, err)
		}
	})
}

func backupHandle(t *testing.T, home string, id base.ChannelID) *database.Handle {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}

	t.Helper()
	cfg := database.DefaultConfig(database.SQLite)
	cfg.SQLite.Path = filepath.Join(home, "backup", string(id), "db", "backup.db")
	h, err := database.Open(t.Context(), cfg, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := h.Close(); err != nil {
			t.Error(err)
		}
	})
	return h
}

func TestSubsessionEventRedactsEventLogWhilePreservingBackup(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := model.WithToolCaller(t.Context(), "user", "subsession-privacy")
		hub, err := events.New()
		if err != nil {
			t.Fatal(err)
		}
		defer hub.Close()
		hub.SetAdmission(store, channel.MessageValue)

		service, err := channel.New(4, channel.ToolConfig{Timeout: 2 * time.Second, TimeoutMax: 600 * time.Second, RetentionDays: 7, RetentionCount: 100000}, store, nil, hub)
		if err != nil {
			t.Fatal(err)
		}
		defer service.Close()
		home := t.TempDir()
		if err = service.StartBackups(ctx, home, nil); err != nil {
			t.Fatal(err)
		}
		registration, err := service.Register(ctx, "", true, model.Channel{ChannelType: "mock", AccountID: "sub-priv", SelfID: "self", Finger: "fixture"})
		if err != nil {
			t.Fatal(err)
		}
		id := base.ChannelID(registration.ChannelID)
		at := time.Date(2026, 12, 25, 6, 0, 0, 0, time.UTC)
		anchor := channelclient.MessageResp{ID: "anchor", SessionID: "s", Type: "text", Content: "anchor", Time: at}
		source := &backupSource{messages: []channelclient.MessageResp{anchor}}
		channeltest.Connect(t, service, source, nil)
		if _, err = service.UpdateMessageBackup(ctx, id, true); err != nil {
			t.Fatal(err)
		}

		sub := channelclient.SubsessionResp{
			ID:              "t-priv",
			SessionID:       "s",
			AnchorMessageID: "anchor",
			Name:            "Private Thread",
			ReplyCount:      3,
			LastReplyTime:   at.Add(time.Second),
			Content:         "SECRET_PREVIEW",
			Payload:         jsontext.Value(`{"secretField":"TOP_SECRET"}`),
		}
		subRaw, err := json.Marshal(sub)
		if err != nil {
			t.Fatal(err)
		}
		if err := service.WithSession(ctx, id, "fixture", func(sctx context.Context, _ model.Channel) error {
			res, rErr := service.ReportEventBatch(sctx, []base.ChannelEvent{{Type: event.SubsessionUpdated, Data: subRaw}})
			if rErr != nil || len(res) != 1 || res[0].Notification != event.Accepted {
				t.Fatalf("ReportEventBatch = (%+v, %v)", res, rErr)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		rows, err := store.ListEventAdmissions(ctx, id, model.Page{Limit: 10})
		if err != nil || len(rows) != 1 {
			t.Fatalf("event_log rows = (%+v, %v)", rows, err)
		}
		storedJSON := string(rows[0].Data.Bytes())
		if strings.Contains(storedJSON, "SECRET_PREVIEW") || strings.Contains(storedJSON, "TOP_SECRET") || strings.Contains(storedJSON, `"content"`) || strings.Contains(storedJSON, `"payload"`) {
			t.Fatalf("subsession.updated leaked content/payload into event_log.data: %s", storedJSON)
		}
		if !strings.Contains(storedJSON, `"t-priv"`) || !strings.Contains(storedJSON, `"anchor"`) || !strings.Contains(storedJSON, `"Private Thread"`) {
			t.Fatalf("subsession.updated metadata missing from event_log.data: %s", storedJSON)
		}

		backup := backupHandle(t, home, id)
		waitBackup(t, func() bool {
			saved, err := db.ReadBackupSubsession(ctx, backup, id, "s", "t-priv")
			return err == nil && saved.Content == "SECRET_PREVIEW" && string(saved.Payload.Bytes()) == `{"secretField":"TOP_SECRET"}`
		})
	})
}
