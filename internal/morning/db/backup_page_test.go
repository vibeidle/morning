package db_test

import (
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"gorm.io/gorm"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

// TestSaveBackupPageRollbackAfterWrite reads from a separate connection so only committed changes are visible.
func TestSaveBackupPageRollbackAfterWrite(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}

	t.Parallel()
	ctx := t.Context()
	cfg := database.DefaultConfig(database.SQLite)
	cfg.SQLite.Path = filepath.Join(t.TempDir(), "backup.db")
	h, err := database.Open(ctx, cfg, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := h.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := db.InitBackup(ctx, h); err != nil {
		t.Fatal(err)
	}
	id := base.NewChannelID()
	at := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	if err := db.SaveBackupSession(ctx, h, model.Session{ChannelID: id, ID: "room"}, at); err != nil {
		t.Fatal(err)
	}
	page, err := db.ReadBackupSession(ctx, h, "room")
	if err != nil {
		t.Fatal(err)
	}
	page.Progress.HistoryCursor = "before"
	message := model.Message{ChannelID: id, SessionID: "room", ID: "anchor", Time: at, Content: "original", Media: mustJSON(t, `[{"url":"https://example.com/old.txt","name":"old.txt","type":"file"}]`), Subsessions: mustJSON(t, `[{"id":"thread","name":"old thread","replyCount":2}]`)}
	if err := db.SaveBackupPage(ctx, h, page, []model.Message{message}); err != nil {
		t.Fatal(err)
	}
	before, err := db.ReadBackupSession(ctx, h, "room")
	if err != nil || before.Progress.MessageCount != 1 || before.Progress.HistoryCursor != "before" {
		t.Fatalf("initial checkpoint = %+v, %v", before, err)
	}
	page = before
	page.Progress.HistoryCursor = "next"
	page.Progress.HistoryThrough = at
	page.Progress.Total = new(int64(7))
	message.Content = "replacement"
	message.Media = mustJSON(t, `[{"url":"https://example.com/new.txt","name":"new.txt","type":"file"}]`)
	message.Subsessions = mustJSON(t, `[{"id":"thread","name":"new thread","replyCount":3}]`)
	extra := model.Message{ChannelID: id, SessionID: "room", ID: "extra", Time: at, Content: "next message", Media: emptyJSON(t)}
	injected := errors.ErrInternal.New("backup file insert failed")
	fail, reached := true, false
	if err := h.Write().Callback().Create().Before("gorm:create").Register("test:backup-files", func(tx *gorm.DB) {
		if fail && tx.Statement.Table == "backup_files" {
			reached = true
			var count int64
			if err := tx.Session(&gorm.Session{NewDB: true}).Model(&model.Message{}).Count(&count).Error; err != nil || count != 2 {
				t.Errorf("failure must follow message writes: count=%d, %v", count, err)
			}
			tx.AddError(injected)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveBackupPage(ctx, h, page, []model.Message{message, extra}); !errors.Is(err, injected) || !reached {
		t.Fatalf("post-write failure = %v, reached=%v", err, reached)
	}
	reader, err := database.Open(ctx, cfg, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := reader.Close(); err != nil {
			t.Error(err)
		}
	})
	assertPage := func(wantCount int, wantContent, wantCursor, wantThread string, wantReplies int64, wantMedia base.Media, wantFiles []model.BackupFile) {
		t.Helper()
		var messages []model.Message
		if err := reader.Read().Order("id").Find(&messages).Error; err != nil || len(messages) != wantCount || messages[0].Content != wantContent {
			t.Fatalf("committed messages = %+v, %v", messages, err)
		}
		media, err := messages[0].Media.Decode[[]base.Media]()
		if err != nil || !reflect.DeepEqual(media, []base.Media{wantMedia}) {
			t.Fatalf("committed message media = %+v, %v", media, err)
		}
		thread, err := db.ReadBackupSubsession(ctx, reader, id, "room", "thread")
		if err != nil || thread.Name != wantThread || thread.AnchorMessageID != "anchor" || thread.ReplyCount != wantReplies {
			t.Fatalf("committed thread = %+v, %v", thread, err)
		}
		var files []model.BackupFile
		if err := reader.Read().Order("url").Find(&files).Error; err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(files, wantFiles) {
			t.Fatalf("committed media = %+v, want %+v", files, wantFiles)
		}
		got, err := db.ReadBackupSession(ctx, reader, "room")
		if err != nil || got.Progress.MessageCount != int64(wantCount) || got.Progress.HistoryCursor != wantCursor {
			t.Fatalf("committed checkpoint = %+v, %v", got, err)
		}
	}
	assertPage(1, "original", "before", "old thread", 2,
		base.Media{URL: "https://example.com/old.txt", Name: "old.txt", Type: "file"},
		[]model.BackupFile{{URL: "https://example.com/old.txt", Name: "old.txt"}})
	got, err := db.ReadBackupSession(ctx, reader, "room")
	if err != nil || !reflect.DeepEqual(got.Progress, before.Progress) {
		t.Fatalf("failure changed progress: %+v, %v", got.Progress, err)
	}
	fail = false
	if err := db.SaveBackupPage(ctx, h, page, []model.Message{message, extra}); err != nil {
		t.Fatal(err)
	}
	assertPage(2, "replacement", "next", "new thread", 3,
		base.Media{URL: "https://example.com/new.txt", Name: "new.txt", Type: "file"},
		[]model.BackupFile{{URL: "https://example.com/new.txt", Name: "new.txt"}, {URL: "https://example.com/old.txt", Name: "old.txt"}})
}
