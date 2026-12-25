package db_test

import (
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestKnownFilesStayOutsideManagedQueries(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		old := time.Now().Add(-48 * time.Hour)
		known := map[base.FileID]bool{}
		for _, role := range []string{model.FileRoleKnown, model.FileRoleManaged} {
			for _, status := range []int{model.FileStatusSuccess, model.FileStatusPending, model.FileStatusFailed} {
				f := &model.File{ID: base.NewFileID(), Role: role, Status: status, Hash: "same-hash", CreatedAt: old, UpdatedAt: old, URL: "https://source.example/file.txt", Ext: ".txt"}
				if err := store.CreateFile(t.Context(), f); err != nil {
					t.Fatal(err)
				}
				if role == model.FileRoleKnown {
					known[f.ID] = true
				}
			}
			f := &model.File{ID: base.NewFileID(), Role: role, Status: model.FileStatusPending, CreatedAt: old, UpdatedAt: old}
			if err := store.CreateFile(t.Context(), f); err != nil {
				t.Fatal(err)
			}
			if role == model.FileRoleKnown {
				known[f.ID] = true
			}
		}
		rows, total, err := store.Files(t.Context(), model.FileFilter{}, model.Page{})
		if err != nil || len(rows) != 4 || total != 4 {
			t.Fatal(rows, total, err)
		}
		hash, err := store.FileByHash(t.Context(), "same-hash")
		if err != nil || hash == nil || known[hash.ID] {
			t.Fatal("deduplicated known file", hash, err)
		}
		pending, err := store.PendingFiles(t.Context(), "", 100)
		if err != nil || len(pending) != 1 || known[pending[0].ID] {
			t.Fatal(pending, err)
		}
		for _, filter := range []db.FileCleanupFilter{
			{Status: model.FileStatusPending, Before: time.Now()},
			{Status: model.FileStatusFailed, Before: time.Now()},
			{Status: model.FileStatusPending, Before: time.Now(), EmptyURL: true},
		} {
			ids, err := store.CleanupFileIDs(t.Context(), filter, 100)
			want := 1
			if filter.Status == model.FileStatusPending && !filter.EmptyURL {
				want = 2
			}
			if err != nil || len(ids) != want {
				t.Fatal(filter, ids, err)
			}
			for _, fileID := range ids {
				if known[fileID] {
					t.Fatal("known row entered timeout cleanup", filter, fileID)
				}
			}
		}
		for id := range known {
			if err := store.DeleteFile(t.Context(), id); !errors.Is(err, errors.ErrNotFound) {
				t.Fatal("known row deleted", err)
			}
			if _, err := store.File(t.Context(), id); err != nil {
				t.Fatal(err)
			}
		}
	})
}

func TestCleanupDeleteRechecksRetention(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		before := time.Now().Add(-time.Hour)
		file := &model.File{ID: base.NewFileID(), Status: model.FileStatusPending, UpdatedAt: before.Add(-time.Hour)}
		if err := store.CreateFileWithStorage(ctx, file, &model.FileStorage{FileID: file.ID, StorageID: "disk"}); err != nil {
			t.Fatal(err)
		}
		filter := db.FileCleanupFilter{Status: model.FileStatusPending, Before: before, EmptyURL: true}
		if _, err := store.CleanupFile(ctx, file.ID, filter); err != nil {
			t.Fatal(err)
		}
		if err := store.UpdateFileStatus(ctx, file.ID, model.FileStatusPending, map[string]any{"size": 4}); err != nil {
			t.Fatal(err)
		}
		if err := store.DeleteCleanupFile(ctx, file.ID, filter); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("delete with stale cutoff = %v", err)
		}
		row, err := store.File(ctx, file.ID)
		if err != nil || row.Size != 4 || !row.UpdatedAt.After(before) {
			t.Fatalf("refreshed file = %+v, %v", row, err)
		}
		if replica, err := store.FileStorage(ctx, file.ID, "disk"); err != nil || replica == nil {
			t.Fatalf("replica after rejected deletion = %+v, %v", replica, err)
		}
	})
}

func TestStorageUsagesScan(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		f1 := &model.File{ID: base.NewFileID(), Role: model.FileRoleManaged, Status: model.FileStatusSuccess, Size: 120}
		f2 := &model.File{ID: base.NewFileID(), Role: model.FileRoleManaged, Status: model.FileStatusSuccess, Size: 80}
		if err := store.CreateFileWithStorage(ctx, f1, &model.FileStorage{FileID: f1.ID, StorageID: "local"}); err != nil {
			t.Fatal(err)
		}
		if err := store.CreateFileWithStorage(ctx, f2, &model.FileStorage{FileID: f2.ID, StorageID: "local"}); err != nil {
			t.Fatal(err)
		}
		usages, err := store.StorageUsages(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(usages) != 1 || usages[0].StorageID != "local" || usages[0].Files != 2 || usages[0].Bytes != 200 {
			t.Fatalf("StorageUsages = %+v", usages)
		}
	})
}

func TestFilesKeywordAndKindFilters(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		samples := []struct {
			name, mime, storage string
		}{
			{"Photo_100%.PNG", "image/png", "sto_a"},
			{"Clip.MP4", "video/mp4", "sto_b"},
			{"Memo.m4a", "audio/mp4", "sto_a"},
			{"Spec.pdf", "application/pdf", "sto_a"},
			{"Readme.md", "text/markdown; charset=utf-8", "sto_a"},
			{"Bundle.bin", "application/octet-stream", "sto_b"},
		}
		for _, item := range samples {
			f := &model.File{
				ID:               base.NewFileID(),
				Role:             model.FileRoleManaged,
				Name:             item.name,
				MimeType:         item.mime,
				PrimaryStorageID: item.storage,
				Status:           model.FileStatusSuccess,
			}
			if err := store.CreateFile(ctx, f); err != nil {
				t.Fatal(err)
			}
		}
		var sum int64
		for _, tc := range []struct {
			kind string
			want int64
		}{
			{model.FileKindImage, 1},
			{model.FileKindVideo, 1},
			{model.FileKindAudio, 1},
			{model.FileKindDocument, 2},
			{model.FileKindOther, 1},
		} {
			rows, total, err := store.Files(ctx, model.FileFilter{Kind: tc.kind}, model.Page{})
			if err != nil || total != tc.want || int64(len(rows)) != tc.want {
				t.Fatalf("kind=%s: rows=%d total=%d err=%v", tc.kind, len(rows), total, err)
			}
			sum += total
		}
		if sum != int64(len(samples)) {
			t.Fatalf("kind partition sum=%d, want %d", sum, len(samples))
		}
		rows, total, err := store.Files(ctx, model.FileFilter{Keyword: "photo_100%"}, model.Page{})
		if err != nil || total != 1 || len(rows) != 1 || rows[0].PrimaryStorageID != "sto_a" {
			t.Fatalf("keyword filter = %+v total=%d err=%v", rows, total, err)
		}
		rows, total, err = store.Files(ctx, model.FileFilter{Keyword: "photoX"}, model.Page{})
		if err != nil || total != 0 || len(rows) != 0 {
			t.Fatalf("literal wildcard check failed: %+v total=%d err=%v", rows, total, err)
		}
	})
}
