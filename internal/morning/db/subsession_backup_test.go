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
	"github.com/vibeidle/morning/pkg/errors"
)

func TestBackupSubsessionUpserts(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, _ *db.Store, h *database.Handle) {
		ctx := t.Context()
		if err := db.InitBackup(ctx, h); err != nil {
			t.Fatal(err)
		}
		if err := db.InitBackup(ctx, h); err != nil {
			t.Fatal("repeated initialization changed subsessions", err)
		}
		var indexes int64
		if err := h.Read().Raw("SELECT count(*) FROM subsessions").Scan(&indexes).Error; err != nil {
			t.Fatal("subsessions table missing", err)
		}
		indexes = 0
		if h.Backend() == database.PostgreSQL {
			err := h.Read().Raw("SELECT count(*) FROM pg_indexes WHERE schemaname = current_schema() AND indexname = 'idx_subsession_anchor'").Scan(&indexes).Error
			if err != nil || indexes != 1 {
				t.Fatal("subsession anchor index missing", indexes, err)
			}
		} else {
			err := h.Read().Raw("SELECT count(*) FROM sqlite_master WHERE type = 'index' AND name = 'idx_subsession_anchor'").Scan(&indexes).Error
			if err != nil || indexes != 1 {
				t.Fatal("subsession anchor index missing", indexes, err)
			}
		}

		id := base.NewChannelID()
		at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
		payload := mustJSON(t, `{"source":"thread"}`)
		full := model.Subsession{ChannelID: id, SessionID: "s", ID: "t1", AnchorMessageID: "a1", Name: "first", ReplyCount: 2, LastReplyTime: at, Content: "latest", Payload: payload}
		if err := db.SaveBackupSubsession(ctx, h, full); err != nil {
			t.Fatal(err)
		}
		got, err := db.ReadBackupSubsession(ctx, h, id, "s", "t1")
		if err != nil || got.Name != "first" || got.ReplyCount != 2 || got.AnchorMessageID != "a1" || got.Content != "latest" || string(got.Payload.Bytes()) != `{"source":"thread"}` {
			t.Fatalf("full insert: %+v %v", got, err)
		}

		full.Name, full.ReplyCount, full.Content, full.Payload = "", 0, "", sqltype.JSON{}
		full.LastReplyTime = at.Add(time.Second)
		if err := db.SaveBackupSubsession(ctx, h, full); err != nil {
			t.Fatal(err)
		}
		got, err = db.ReadBackupSubsession(ctx, h, id, "s", "t1")
		if err != nil || got.Name != "" || got.ReplyCount != 0 || got.Content != "" || !got.Payload.IsSQLNull() || !got.LastReplyTime.Equal(full.LastReplyTime) {
			t.Fatalf("full upsert did not overwrite zero values: %+v %v", got, err)
		}

		older := full
		older.Name, older.ReplyCount, older.Content, older.LastReplyTime = "older", 99, "older", at
		if err := db.SaveBackupSubsession(ctx, h, older); err != nil {
			t.Fatal(err)
		}
		got, err = db.ReadBackupSubsession(ctx, h, id, "s", "t1")
		if err != nil || got.Name != "" || got.ReplyCount != 0 || !got.LastReplyTime.Equal(full.LastReplyTime) {
			t.Fatalf("older full event rolled back: %+v %v", got, err)
		}

		newer := full
		newer.AnchorMessageID, newer.Name, newer.ReplyCount, newer.Content, newer.Payload = "a2", "renamed", 3, "full", payload
		newer.LastReplyTime = at.Add(2 * time.Second)
		if err := db.SaveBackupSubsession(ctx, h, newer); err != nil {
			t.Fatal(err)
		}
		summary := model.Subsession{ChannelID: id, SessionID: "s", ID: "t1", AnchorMessageID: "a2", Name: "summary", ReplyCount: 4, LastReplyTime: at.Add(3 * time.Second)}
		if err := db.SaveBackupSubsessionSummary(ctx, h, summary); err != nil {
			t.Fatal(err)
		}
		got, err = db.ReadBackupSubsession(ctx, h, id, "s", "t1")
		if err != nil || got.Name != "summary" || got.ReplyCount != 4 || got.Content != "full" || string(got.Payload.Bytes()) != `{"source":"thread"}` {
			t.Fatalf("summary overwrote content or payload: %+v %v", got, err)
		}
		olderSummary := summary
		olderSummary.Name, olderSummary.ReplyCount, olderSummary.LastReplyTime = "stale", 1, at
		if err := db.SaveBackupSubsessionSummary(ctx, h, olderSummary); err != nil {
			t.Fatal(err)
		}
		got, err = db.ReadBackupSubsession(ctx, h, id, "s", "t1")
		if err != nil || got.Name != "summary" || got.ReplyCount != 4 {
			t.Fatalf("older summary rolled back: %+v %v", got, err)
		}

		inserted := model.Subsession{ChannelID: id, SessionID: "s", ID: "t2", AnchorMessageID: "a3", Name: "summary-only", ReplyCount: 1, LastReplyTime: at}
		if err := db.SaveBackupSubsessionSummary(ctx, h, inserted); err != nil {
			t.Fatal(err)
		}
		got, err = db.ReadBackupSubsession(ctx, h, id, "s", "t2")
		if err != nil || got.Name != "summary-only" || got.Content != "" || !got.Payload.IsSQLNull() {
			t.Fatalf("summary insert: %+v %v", got, err)
		}
	})
}

func TestBackupSubsessionAnchorFallback(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, _ *db.Store, h *database.Handle) {
		ctx := t.Context()
		if err := db.InitBackup(ctx, h); err != nil {
			t.Fatal(err)
		}
		id := base.NewChannelID()
		at := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
		summary, err := sqltype.EncodeJSON([]model.SubsessionSummary{{ID: "t1", Name: "Thread", ReplyCount: 3, LastReplyTime: at, CreatedAt: at}})
		if err != nil {
			t.Fatal(err)
		}
		empty, err := sqltype.EncodeJSON([]base.Media(nil))
		if err != nil {
			t.Fatal(err)
		}
		anchor := model.Message{ChannelID: id, SessionID: "s", ID: "anchor", Time: at, Type: "text", Content: "anchor", Subsessions: summary, Media: empty, Mentions: empty}
		if err = db.SaveBackupEvent(ctx, h, anchor, false); err != nil {
			t.Fatal(err)
		}
		row, err := db.ReadBackupSubsession(ctx, h, id, "s", "t1")
		if err != nil || row.AnchorMessageID != "anchor" || row.Name != "Thread" || row.ReplyCount != 3 || row.Content != "" || !row.Payload.IsSQLNull() {
			t.Fatalf("anchor summary upsert: %+v %v", row, err)
		}

		if err = h.Write().Exec("DELETE FROM subsessions").Error; err != nil {
			t.Fatal(err)
		}
		row, err = db.ReadBackupSubsessionFromAnchor(ctx, h, id, "s", "t1")
		if err != nil || row.ID != "t1" || row.AnchorMessageID != "anchor" || row.Name != "Thread" || row.ReplyCount != 3 || !row.LastReplyTime.Equal(at) {
			t.Fatalf("anchor fallback: %+v %v", row, err)
		}
		if _, err = db.ReadBackupSubsessionFromAnchor(ctx, h, id, "s", "missing"); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("missing fallback: %v", err)
		}
	})
}

func TestBackupAnchorSubsessionsAuthoritativeReplace(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, _ *db.Store, h *database.Handle) {
		ctx := t.Context()
		if err := db.InitBackup(ctx, h); err != nil {
			t.Fatal(err)
		}
		id := base.NewChannelID()
		at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
		message := func(items []model.SubsessionSummary, payload string) model.Message {
			raw, err := sqltype.EncodeJSON(items)
			if err != nil {
				t.Fatal(err)
			}
			row := model.Message{ChannelID: id, SessionID: "s", ID: "anchor", Time: at, Type: "text", Content: "anchor", Subsessions: raw, Media: emptyJSON(t), Mentions: emptyJSON(t)}
			if payload != "" {
				row.Payload = mustJSON(t, payload)
			}
			return row
		}
		if err := db.SaveBackupEvent(ctx, h, message([]model.SubsessionSummary{{ID: "c", CreatedAt: at}, {ID: "g", CreatedAt: at.Add(time.Second)}}, ""), false); err != nil {
			t.Fatal(err)
		}
		for _, thread := range []string{"c", "g"} {
			row, err := db.ReadBackupSubsession(ctx, h, id, "s", thread)
			if err != nil || row.AnchorMessageID != "anchor" {
				t.Fatalf("initial thread %s: %+v %v", thread, row, err)
			}
		}

		if err := db.SaveBackupEvent(ctx, h, message([]model.SubsessionSummary{{ID: "g", CreatedAt: at.Add(time.Second)}}, ""), false); err != nil {
			t.Fatal(err)
		}
		removed, err := db.ReadBackupSubsession(ctx, h, id, "s", "c")
		if err != nil || removed.AnchorMessageID != "" {
			t.Fatalf("authoritative replace kept relation: %+v %v", removed, err)
		}
		if _, err = db.ReadBackupSubsessionFromAnchor(ctx, h, id, "s", "c"); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("removed child still reachable from anchor: %v", err)
		}

		if err := db.SaveBackupEvent(ctx, h, message(nil, `{"subsessionsTruncated":true}`), false); err != nil {
			t.Fatal(err)
		}
		kept, err := db.ReadBackupSubsession(ctx, h, id, "s", "g")
		if err != nil || kept.AnchorMessageID != "anchor" {
			t.Fatalf("truncated snapshot removed an absent child: %+v %v", kept, err)
		}

		if err := db.SaveBackupEvent(ctx, h, message([]model.SubsessionSummary{}, ""), false); err != nil {
			t.Fatal(err)
		}
		kept, err = db.ReadBackupSubsession(ctx, h, id, "s", "g")
		if err != nil || kept.AnchorMessageID != "" {
			t.Fatalf("empty authoritative snapshot kept relation: %+v %v", kept, err)
		}
	})
}

func TestBackupNestedAnchorSummariesAndGraph(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, _ *db.Store, h *database.Handle) {
		ctx := t.Context()
		if err := db.InitBackup(ctx, h); err != nil {
			t.Fatal(err)
		}
		id := base.NewChannelID()
		at := time.Date(2026, 4, 5, 6, 7, 8, 0, time.UTC)
		message := func(sessionID, messageID, threadID string, items []model.SubsessionSummary, payload string) model.Message {
			raw, err := sqltype.EncodeJSON(items)
			if err != nil {
				t.Fatal(err)
			}
			row := model.Message{ChannelID: id, SessionID: sessionID, ID: messageID, SubsessionID: threadID, Time: at, Type: "text", Content: messageID, Subsessions: raw, Media: emptyJSON(t), Mentions: emptyJSON(t)}
			if payload != "" {
				row.Payload = mustJSON(t, payload)
			}
			return row
		}
		if err := db.SaveBackupEvent(ctx, h, message("s", "m0", "", []model.SubsessionSummary{{ID: "c", CreatedAt: at}}, ""), false); err != nil {
			t.Fatal(err)
		}
		if err := db.SaveBackupSubsession(ctx, h, model.Subsession{ChannelID: id, SessionID: "s", ID: "c", AnchorMessageID: "m0", Name: "c", LastReplyTime: at}); err != nil {
			t.Fatal(err)
		}
		if err := db.SaveBackupEvent(ctx, h, message("s", "m1", "c", []model.SubsessionSummary{{ID: "g", CreatedAt: at.Add(time.Second)}}, ""), false); err != nil {
			t.Fatal(err)
		}
		nested, err := db.ReadBackupSubsession(ctx, h, id, "s", "g")
		if err != nil || nested.AnchorMessageID != "m1" {
			t.Fatalf("nested anchor summary: %+v %v", nested, err)
		}
		if err = db.SaveBackupSubsession(ctx, h, model.Subsession{ChannelID: id, SessionID: "s", ID: "g", AnchorMessageID: "m1", Name: "g", LastReplyTime: at.Add(time.Second)}); err != nil {
			t.Fatal(err)
		}
		if err = db.SaveBackupSubsession(ctx, h, model.Subsession{ChannelID: id, SessionID: "s", ID: "c", AnchorMessageID: "m1", Name: "c", LastReplyTime: at.Add(time.Second)}); !errors.Is(err, model.ErrInvalidSubsessionGraph) {
			t.Fatalf("cycle accepted: %v", err)
		}
		if err = db.SaveBackupEvent(ctx, h, message("s", "m2", "g", []model.SubsessionSummary{{ID: "c"}}, ""), false); !errors.Is(err, model.ErrInvalidSubsessionGraph) {
			t.Fatalf("message cycle accepted: %v", err)
		}
		if err = db.SaveBackupSubsession(ctx, h, model.Subsession{ChannelID: id, SessionID: "other", ID: "x", AnchorMessageID: "m0", Name: "x", LastReplyTime: at}); !errors.Is(err, model.ErrInvalidSubsessionGraph) {
			t.Fatalf("cross-owner anchor accepted: %v", err)
		}
	})
}

func emptyJSON(t *testing.T) sqltype.JSON {
	t.Helper()
	value, err := sqltype.EncodeJSON([]base.Media(nil))
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func TestBackupAnchorSubsessionsRejectInvalidArray(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, _ *db.Store, h *database.Handle) {
		ctx := t.Context()
		if err := db.InitBackup(ctx, h); err != nil {
			t.Fatal(err)
		}
		id := base.NewChannelID()
		at := time.Date(2026, 6, 7, 8, 9, 10, 0, time.UTC)
		for _, items := range [][]model.SubsessionSummary{
			{{ID: "a"}, {ID: "a"}},
			{{ID: "a", Name: strings.Repeat("a", model.MaxSubsessionNameBytes+1)}},
			{{ID: "a", ReplyCount: -1}},
		} {
			raw, err := sqltype.EncodeJSON(items)
			if err != nil {
				t.Fatal(err)
			}
			row := model.Message{ChannelID: id, SessionID: "s", ID: "anchor", Time: at, Type: "text", Subsessions: raw, Media: emptyJSON(t), Mentions: emptyJSON(t)}
			if err = db.SaveBackupEvent(ctx, h, row, false); !errors.Is(err, model.ErrInvalidSubsessionGraph) {
				t.Fatalf("accepted invalid array %+v: %v", items, err)
			}
		}
	})
}
