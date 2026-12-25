package db

import (
	"context"
	"slices"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestSearchBackupMessagesCrossSessionAndScoped(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		ctx := t.Context()
		if err := InitBackup(ctx, handle); err != nil {
			t.Fatal(err)
		}
		if handle.Backend() == database.SQLite {
			var idxName string
			if err := handle.Read().WithContext(ctx).Raw("SELECT name FROM sqlite_master WHERE type = 'index' AND name = 'idx_backup_messages_time'").Scan(&idxName).Error; err != nil {
				t.Fatal(err)
			}
			if idxName != "idx_backup_messages_time" {
				t.Fatalf("missing idx_backup_messages_time index in backup.db")
			}
		}

		chID := base.NewChannelID()
		otherChID := base.NewChannelID()
		t0 := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
		store := New(handle)

		seed := []model.Message{
			{ChannelID: chID, SessionID: "s1", ID: "m1", SenderID: "u1", Time: t0.Add(1 * time.Minute), Type: "text", Content: "条款违约金500"},
			{ChannelID: chID, SessionID: "s2", ID: "m2", SenderID: "u2", Time: t0.Add(2 * time.Minute), Type: "text", Content: "补充违约金条款"},
			{ChannelID: chID, SessionID: "s1", SubsessionID: "sub1", ID: "m3", SenderID: "u1", Time: t0.Add(3 * time.Minute), Type: "text", Content: "线程内违约金确认"},
			{ChannelID: chID, SessionID: "s2", ID: "m4", SenderID: "u2", Time: t0.Add(3 * time.Minute), Type: "text", Content: "同时间违约金"},
			{ChannelID: chID, SessionID: "s3", ID: "m5", SenderID: "u3", Time: t0.Add(4 * time.Minute), Type: "image", Content: "图片违约金"},
			{ChannelID: chID, SessionID: "s1", ID: "m6", SenderID: "u1", Time: t0.Add(5 * time.Minute), Type: "text", Content: "无关内容"},
			{ChannelID: otherChID, SessionID: "s1", ID: "m9", SenderID: "u1", Time: t0.Add(6 * time.Minute), Type: "text", Content: "其他通道违约金"},
		}
		for _, m := range seed {
			if err := store.SaveMessage(ctx, m); err != nil {
				t.Fatal(err)
			}
		}

		page1, err := store.SearchBackupMessages(ctx, chID, model.BackupMessageSearchQuery{
			Keyword: "违约金",
			Limit:   2,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(page1.Items) != 2 || !page1.HasMore || page1.AfterCursor == "" {
			t.Fatalf("page1 = %+v", page1)
		}
		if page1.Items[0].ID != "m5" || page1.Items[1].ID != "m4" || !page1.Items[0].FromBackup {
			t.Fatalf("page1 order = %+v, want [m5, m4]", []string{page1.Items[0].ID, page1.Items[1].ID})
		}

		page2, err := store.SearchBackupMessages(ctx, chID, model.BackupMessageSearchQuery{
			Keyword: "违约金",
			After:   page1.AfterCursor,
			Limit:   2,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(page2.Items) != 2 || !page2.HasMore || page2.AfterCursor == "" {
			t.Fatalf("page2 = %+v", page2)
		}
		if page2.Items[0].ID != "m3" || page2.Items[0].SubsessionID != "sub1" || page2.Items[1].ID != "m2" {
			t.Fatalf("page2 items = %+v, want [m3(sub1), m2]", page2.Items)
		}

		page3, err := store.SearchBackupMessages(ctx, chID, model.BackupMessageSearchQuery{
			Keyword: "违约金",
			After:   page2.AfterCursor,
			Limit:   2,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(page3.Items) != 1 || page3.HasMore || page3.AfterCursor != "" || page3.Items[0].ID != "m1" {
			t.Fatalf("page3 = %+v", page3)
		}

		scoped, err := store.SearchBackupMessages(ctx, chID, model.BackupMessageSearchQuery{
			Keyword:   "违约金",
			SessionID: "s1",
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(scoped.Items) != 2 || scoped.Items[0].ID != "m3" || scoped.Items[1].ID != "m1" {
			t.Fatalf("scoped s1 = %+v, want [m3, m1]", scoped.Items)
		}

		subScoped, err := store.SearchBackupMessages(ctx, chID, model.BackupMessageSearchQuery{
			Keyword:      "违约金",
			SessionID:    "s1",
			SubsessionID: "sub1",
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(subScoped.Items) != 1 || subScoped.Items[0].ID != "m3" {
			t.Fatalf("subsession scoped = %+v, want [m3]", subScoped.Items)
		}

		filtered, err := store.SearchBackupMessages(ctx, chID, model.BackupMessageSearchQuery{
			Keyword:  "违约金",
			SenderID: "u2",
			Type:     "text",
			Start:    t0.Add(2 * time.Minute).Format(time.RFC3339Nano),
			End:      t0.Add(3 * time.Minute).Format(time.RFC3339Nano),
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(filtered.Items) != 1 || filtered.Items[0].ID != "m2" {
			t.Fatalf("filtered = %+v, want [m2]", filtered.Items)
		}

		multiSessions, err := store.SearchBackupMessages(ctx, chID, model.BackupMessageSearchQuery{
			Keyword:    "违约金",
			SessionIDs: []string{"s1", "s3"},
		})
		if err != nil {
			t.Fatal(err)
		}
		gotIDs := make([]string, len(multiSessions.Items))
		for i, item := range multiSessions.Items {
			gotIDs[i] = item.ID
		}
		if !slices.Equal(gotIDs, []string{"m5", "m3", "m1"}) {
			t.Fatalf("sessionIDs filter = %v, want [m5 m3 m1]", gotIDs)
		}

		canceledCtx, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := store.SearchBackupMessages(canceledCtx, chID, model.BackupMessageSearchQuery{Keyword: "违约金"}); err == nil {
			t.Fatal("expected error for canceled context")
		}

		for _, bad := range []model.BackupMessageSearchQuery{
			{},
			{Keyword: "ok", SubsessionID: "sub1"},
			{Keyword: "ok", Limit: 101},
			{Keyword: "ok", After: "bad-cursor"},
		} {
			if _, err := store.SearchBackupMessages(ctx, chID, bad); !errors.Is(err, errors.ErrInvalidArgument) {
				t.Fatalf("bad query %+v err = %v, want ErrInvalidArgument", bad, err)
			}
		}
	})
}
