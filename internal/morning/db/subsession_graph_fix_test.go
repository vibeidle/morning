package db_test

import (
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestBackupSummaryReanchorsThread(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, _ *db.Store, h *database.Handle) {
		ctx := t.Context()
		if err := db.InitBackup(ctx, h); err != nil {
			t.Fatal(err)
		}
		id := base.NewChannelID()
		at := time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)
		message := func(messageID string, items ...model.SubsessionSummary) model.Message {
			raw, err := sqltype.EncodeJSON(items)
			if err != nil {
				t.Fatal(err)
			}
			return model.Message{ChannelID: id, SessionID: "s", ID: messageID, Time: at, Type: "text", Content: messageID, Subsessions: raw, Media: emptyJSON(t), Mentions: emptyJSON(t)}
		}
		if err := db.SaveBackupEvent(ctx, h, message("m0", model.SubsessionSummary{ID: "c", Name: "c", ReplyCount: 1, LastReplyTime: at}), false); err != nil {
			t.Fatal(err)
		}
		row, err := db.ReadBackupSubsession(ctx, h, id, "s", "c")
		if err != nil || row.AnchorMessageID != "m0" {
			t.Fatalf("initial anchor: %+v %v", row, err)
		}
		if err := db.SaveBackupEvent(ctx, h, message("m0"), false); err != nil {
			t.Fatal(err)
		}
		row, err = db.ReadBackupSubsession(ctx, h, id, "s", "c")
		if err != nil || row.AnchorMessageID != "" {
			t.Fatalf("cleared anchor: %+v %v", row, err)
		}
		older := at.Add(-time.Hour)
		if err := db.SaveBackupEvent(ctx, h, message("m3", model.SubsessionSummary{ID: "c", Name: "c", ReplyCount: 1, LastReplyTime: older}), false); err != nil {
			t.Fatal(err)
		}
		row, err = db.ReadBackupSubsession(ctx, h, id, "s", "c")
		if err != nil || row.AnchorMessageID != "m3" {
			t.Fatalf("re-anchor with older reply time: %+v %v", row, err)
		}
	})
}

func TestBackupPageRejectsDuplicateChildAnchors(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, _ *db.Store, h *database.Handle) {
		ctx := t.Context()
		if err := db.InitBackup(ctx, h); err != nil {
			t.Fatal(err)
		}
		id := base.NewChannelID()
		at := time.Date(2026, 6, 7, 8, 9, 10, 0, time.UTC)
		raw, err := sqltype.EncodeJSON([]model.SubsessionSummary{{ID: "c", CreatedAt: at}})
		if err != nil {
			t.Fatal(err)
		}
		rows := []model.Message{
			{ChannelID: id, SessionID: "s", ID: "m0", Time: at, Type: "text", Content: "m0", Subsessions: raw, Media: emptyJSON(t), Mentions: emptyJSON(t)},
			{ChannelID: id, SessionID: "s", ID: "m3", Time: at.Add(time.Second), Type: "text", Content: "m3", Subsessions: raw, Media: emptyJSON(t), Mentions: emptyJSON(t)},
		}
		session := model.BackupSession{Session: model.Session{ID: "s", ChannelID: id, Name: "s"}}
		if err := db.SaveBackupPage(ctx, h, session, rows); !errors.Is(err, model.ErrInvalidSubsessionGraph) {
			t.Fatalf("duplicate child anchors accepted: %v", err)
		}
	})
}
