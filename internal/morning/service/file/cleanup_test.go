package file

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rs/zerolog"
	"gorm.io/gorm"

	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/storage"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/setting"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
)

func cleanupService(t *testing.T, store *db.Store) (*Service, string) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "objects")
	objects, err := storage.NewService(baseconf.StorageConfig{Items: []baseconf.StorageItem{
		{ID: "disk", Type: "local", Config: map[string]any{"base_path": root}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	return New(store, objects, setting.New(store), nil, ""), root
}

func storedCleanupFile(t *testing.T, service *Service, status int, age time.Duration, source string) *model.File {
	t.Helper()
	updated := time.Now().UTC().Add(-age)
	file := &model.File{ID: base.NewFileID(), Name: "sample.txt", Ext: ".txt", Size: 4, Status: status, URL: source, PrimaryStorageID: "disk", CreatedAt: updated, UpdatedAt: updated}
	if err := service.db.CreateFileWithStorage(t.Context(), file, &model.FileStorage{FileID: file.ID, StorageID: "disk"}); err != nil {
		t.Fatal(err)
	}
	if err := service.storage.Upload(t.Context(), file, "disk", strings.NewReader("data")); err != nil {
		t.Fatal(err)
	}
	return file
}

func checkCleanupFile(t *testing.T, service *Service, root string, file *model.File, retained bool) {
	t.Helper()
	row, err := service.db.File(t.Context(), file.ID)
	if retained && (err != nil || row.Status != file.Status) || !retained && !errors.Is(err, errors.ErrNotFound) {
		t.Errorf("file lookup = %+v, %v; want retained=%t, status=%d", row, err, retained, file.Status)
	}
	replica, err := service.db.FileStorage(t.Context(), file.ID, "disk")
	if err != nil || (replica != nil) != retained {
		t.Errorf("replica lookup = %+v, %v; want retained=%t", replica, err, retained)
	}
	data, err := os.ReadFile(filepath.Join(root, file.ObjectID()))
	if retained && (err != nil || string(data) != "data") || !retained && !errors.Is(err, os.ErrNotExist) {
		t.Errorf("stored bytes = %q, %v; want retained=%t", data, err, retained)
	}
}

func TestCleanupRetention(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		service, root := cleanupService(t, store)
		for _, tc := range []struct {
			name, key, value string
			readError        bool
		}{
			{"pending read error", model.SettingFileCleanupPendingHours, "48", true},
			{"malformed pending", model.SettingFileCleanupPendingHours, "abc", false},
			{"failed read error", model.SettingFileCleanupFailedDays, "10", true},
			{"malformed failed", model.SettingFileCleanupFailedDays, "abc", false},
			{"pending duration overflow", model.SettingFileCleanupPendingHours, "2562048", false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if err := store.SetSetting(t.Context(), tc.key, tc.value, ""); err != nil {
					t.Fatal(err)
				}
				if tc.readError {
					queries := handle.Read().Callback().Query()
					const fault = "test:cleanup-setting-read"
					if err := queries.After("gorm:query").Register(fault, func(tx *gorm.DB) {
						if row, ok := tx.Statement.Dest.(*model.Setting); ok && row.Key == tc.key {
							tx.AddError(errors.ErrUnavailable)
						}
					}); err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() {
						if err := queries.Remove(fault); err != nil {
							t.Error(err)
						}
					})
				}
				pending := storedCleanupFile(t, service, model.FileStatusPending, 25*time.Hour, "https://source.example/pending.txt")
				failed := storedCleanupFile(t, service, model.FileStatusFailed, 8*24*time.Hour, "")
				orphan := storedCleanupFile(t, service, model.FileStatusPending, 2*time.Hour, "")
				var log bytes.Buffer
				service.cleanupTimedOutFiles(zerolog.New(&log).WithContext(t.Context()))
				checkCleanupFile(t, service, root, pending, tc.key == model.SettingFileCleanupPendingHours)
				checkCleanupFile(t, service, root, failed, tc.key == model.SettingFileCleanupFailedDays)
				checkCleanupFile(t, service, root, orphan, false)
				if !strings.Contains(log.String(), tc.key) {
					t.Errorf("cleanup log does not name %s: %s", tc.key, &log)
				}
				if err := store.DeleteSetting(t.Context(), tc.key); err != nil {
					t.Fatal(err)
				}
			})
		}
	})
}

func TestCleanupMissingRetention(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		service, root := cleanupService(t, store)
		const source = "https://source.example/pending.txt"
		old := storedCleanupFile(t, service, model.FileStatusPending, 25*time.Hour, source)
		recent := storedCleanupFile(t, service, model.FileStatusPending, 23*time.Hour, source)
		service.cleanupTimedOutFiles(t.Context())
		checkCleanupFile(t, service, root, old, false)
		checkCleanupFile(t, service, root, recent, true)
	})
}

func TestCleanupURLWithUnrecordedExtension(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		service, root := cleanupService(t, store)
		const pdf = "%PDF-1.4\n%%EOF"
		source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
			if request.Method == http.MethodGet {
				w.Header().Set("Content-Type", "application/pdf")
				io.WriteString(w, pdf)
			}
		}))
		defer source.Close()
		service.client = source.Client()
		service.ctx = ctx
		file, err := service.UploadByURL(ctx, &model.File{}, source.URL+"/download")
		if err != nil {
			t.Fatal(err)
		}
		expirePendingUpload(t, store, handle, file.ID)
		updates := handle.Write().Callback().Update()
		const fault = "test:reject-upload-completion"
		if err := updates.Before("gorm:update").Register(fault, func(tx *gorm.DB) {
			if fields, ok := tx.Statement.Dest.(map[string]any); ok && fields["status"] == model.FileStatusSuccess {
				tx.AddError(errors.ErrUnavailable)
			}
		}); err != nil {
			t.Fatal(err)
		}
		service.processUploadTask(&uploadTask{file: file, urlStr: file.URL})
		if err := updates.Remove(fault); err != nil {
			t.Fatal(err)
		}
		pending, err := store.File(ctx, file.ID)
		if err != nil || pending.Status != model.FileStatusPending || pending.Ext != "" || pending.URL != file.URL || time.Since(pending.UpdatedAt) < 24*time.Hour {
			t.Fatalf("pending URL upload after completion failure = %+v, %v", pending, err)
		}
		object := filepath.Join(root, string(file.ID)+".pdf")
		if content, err := os.ReadFile(object); err != nil || string(content) != pdf {
			t.Fatalf("PDF before cleanup = %q, %v", content, err)
		}
		service.cleanupTimedOutFiles(ctx)
		row, rowErr := store.File(ctx, file.ID)
		content, objectErr := os.ReadFile(object)
		if rowErr != nil || row.Status != model.FileStatusPending || objectErr != nil || string(content) != pdf {
			t.Fatalf("after cleanup with unknown object key: file=%+v/%v, PDF=%q/%v", row, rowErr, content, objectErr)
		}
	})
}

func expirePendingUpload(t *testing.T, store *db.Store, handle *database.Handle, fileID base.FileID) {
	t.Helper()
	ctx := t.Context()
	if _, err := store.Setting(ctx, model.SettingFileCleanupPendingHours); !errors.Is(err, errors.ErrNotFound) {
		t.Fatalf("expected missing pending retention setting, got %v", err)
	}
	before := time.Now().UTC().Add(-25 * time.Hour)
	timestamps := map[string]any{"created_at": before, "updated_at": before}
	result := handle.Write().WithContext(ctx).Model(&model.File{}).Where("id = ?", fileID).
		UpdateColumns(timestamps)
	if result.Error != nil || result.RowsAffected != 1 {
		t.Fatalf("age file for cleanup: rows=%d, error=%v", result.RowsAffected, result.Error)
	}
	if err := handle.Write().WithContext(ctx).Model(&model.FileStorage{}).Where("file_id = ?", fileID).UpdateColumns(timestamps).Error; err != nil {
		t.Fatal(err)
	}
}

func TestCleanupReissuedPresign(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		fileID := base.NewFileID()
		key := string(fileID) + ".txt"
		var objects sync.Map
		var denyReplicaDelete atomic.Bool
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
			switch request.Method {
			case http.MethodPut:
				content, err := io.ReadAll(request.Body)
				if err != nil {
					t.Error(err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				objects.Store(request.URL.Path, string(content))
			case http.MethodDelete:
				if request.URL.Path == "/second/"+key && denyReplicaDelete.Load() {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				objects.Delete(request.URL.Path)
			default:
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		}))
		defer server.Close()
		storageIDs := []string{"first", "second"}
		config := baseconf.StorageConfig{Default: "first"}
		for _, bucket := range storageIDs {
			config.Items = append(config.Items, baseconf.StorageItem{ID: bucket, Type: "s3", Config: map[string]any{
				"bucket_name": bucket, "region": "us-east-1", "endpoint": server.URL, "access_key": "test", "secret_key": "test-secret", "use_path_style": true,
			}})
		}
		backends, err := storage.NewService(config)
		if err != nil {
			t.Fatal(err)
		}
		service := New(store, backends, setting.New(store), nil, "")
		presign := func(bucket string) *model.FileUpload {
			t.Helper()
			grant, err := service.PresignUploadIdempotent(ctx, &model.File{ID: fileID, Name: "sample.txt", Size: 4})
			if err != nil || grant.Method != http.MethodPut || !strings.HasPrefix(grant.URL, server.URL+"/"+bucket+"/"+key+"?") {
				t.Fatalf("presign on %s = %+v, %v", bucket, grant, err)
			}
			return grant
		}
		presign("first")
		config.Default = "second"
		if err := backends.Reload(config); err != nil {
			t.Fatal(err)
		}
		grant := presign("second")
		request, err := http.NewRequestWithContext(ctx, grant.Method, grant.URL, strings.NewReader("data"))
		if err != nil {
			t.Fatal(err)
		}
		response, err := server.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != http.StatusNoContent {
			t.Fatalf("PUT to reissued URL = %s", response.Status)
		}
		expirePendingUpload(t, store, handle, fileID)
		check := func(retained bool) {
			t.Helper()
			row, err := store.File(ctx, fileID)
			if retained && (err != nil || row.Status != model.FileStatusPending || row.PrimaryStorageID != "first") || !retained && !errors.Is(err, errors.ErrNotFound) {
				t.Errorf("file = %+v, %v; want retained=%t", row, err, retained)
			}
			for _, storageID := range storageIDs {
				replica, err := store.FileStorage(ctx, fileID, storageID)
				if err != nil || (replica != nil) != retained {
					t.Errorf("replica on %s = %+v, %v; want retained=%t", storageID, replica, err, retained)
				}
			}
			if data, exists := objects.Load("/second/" + key); exists != retained || retained && data != "data" {
				t.Errorf("object on second = %v, exists=%t; want retained=%t", data, exists, retained)
			}
		}
		check(true)
		denyReplicaDelete.Store(true)
		service.cleanupTimedOutFiles(ctx)
		check(true)
		config.Default = "first"
		if err := backends.Reload(config); err != nil {
			t.Fatal(err)
		}
		denyReplicaDelete.Store(false)
		service.cleanupTimedOutFiles(ctx)
		check(false)
	})
}

func TestCleanupStorageFailure(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		service, root := cleanupService(t, store)
		for _, tc := range []struct {
			name   string
			status int
			age    time.Duration
			source string
		}{
			{"failed", model.FileStatusFailed, 8 * 24 * time.Hour, ""},
			{"orphaned presign", model.FileStatusPending, 2 * time.Hour, ""},
			{"pending URL", model.FileStatusPending, 25 * time.Hour, "https://source.example/pending.txt"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				file := storedCleanupFile(t, service, tc.status, tc.age, tc.source)
				offline := root + "-offline"
				if err := os.Rename(root, offline); err != nil {
					t.Fatal(err)
				}
				service.cleanupTimedOutFiles(t.Context())
				checkCleanupFile(t, service, offline, file, true)
				if err := os.Rename(offline, root); err != nil {
					t.Fatal(err)
				}
				service.cleanupTimedOutFiles(t.Context())
				checkCleanupFile(t, service, root, file, false)
			})
		}
	})
}

func TestUploadConfirmedAfterCleanupListing(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		service, root := cleanupService(t, store)
		file := storedCleanupFile(t, service, model.FileStatusPending, 25*time.Hour, "")
		var confirmed *model.File
		type sweep struct{}
		queries := handle.Write().Callback().Query()
		const hook = "test:confirm-listed-file"
		if err := queries.After("gorm:after_query").Register(hook, func(tx *gorm.DB) {
			if tx.Statement.Context.Value(sweep{}) == nil || tx.Statement.Table != "files" || tx.RowsAffected == 0 || confirmed != nil {
				return
			}
			var err error
			confirmed, err = service.ConfirmUpload(t.Context(), file.ID)
			if err != nil {
				t.Fatal(err)
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := queries.Remove(hook); err != nil {
				t.Error(err)
			}
		})
		service.cleanupTimedOutFiles(context.WithValue(t.Context(), sweep{}, true))
		if confirmed == nil || confirmed.Status != model.FileStatusSuccess {
			t.Fatalf("confirmation during sweep = %+v", confirmed)
		}
		checkCleanupFile(t, service, root, confirmed, true)
	})
}

func TestCleanupStorageNotFound(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		var recovered atomic.Bool
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodDelete {
				t.Errorf("unexpected storage request: %s", r.Method)
			}
			code := strings.TrimPrefix(filepath.Ext(r.URL.Path), ".")
			if code == "recovering" {
				if recovered.Swap(true) {
					w.WriteHeader(http.StatusNoContent)
				} else {
					w.WriteHeader(http.StatusForbidden)
				}
				return
			}
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprintf(w, "<Error><Code>%s</Code></Error>", code)
		}))
		defer server.Close()
		objects, err := storage.NewService(baseconf.StorageConfig{Items: []baseconf.StorageItem{{ID: "s3", Type: "s3", Config: map[string]any{
			"bucket_name": "bucket", "region": "us-east-1", "endpoint": server.URL, "access_key": "test", "secret_key": "test-secret", "use_path_style": true,
		}}}})
		if err != nil {
			t.Fatal(err)
		}
		service := New(store, objects, setting.New(store), nil, "")
		for _, code := range []string{"NoSuchKey", "NoSuchBucket", "NotFound"} {
			t.Run(code, func(t *testing.T) {
				file := &model.File{ID: base.NewFileID(), Ext: "." + code, PrimaryStorageID: "s3", Status: model.FileStatusFailed, UpdatedAt: time.Now().Add(-8 * 24 * time.Hour)}
				if err := store.CreateFile(t.Context(), file); err != nil {
					t.Fatal(err)
				}
				service.cleanupTimedOutFiles(t.Context())
				_, err := store.File(t.Context(), file.ID)
				if code == "NoSuchKey" && !errors.Is(err, errors.ErrNotFound) || code != "NoSuchKey" && err != nil {
					t.Errorf("record after storage 404 %s: %v", code, err)
				}
			})
		}
		t.Run("overlapping pending and presign rules", func(t *testing.T) {
			file := &model.File{ID: base.NewFileID(), Ext: ".recovering", PrimaryStorageID: "s3", Status: model.FileStatusPending, UpdatedAt: time.Now().Add(-25 * time.Hour)}
			if err := store.CreateFile(t.Context(), file); err != nil {
				t.Fatal(err)
			}
			service.cleanupTimedOutFiles(t.Context())
			if _, err := store.File(t.Context(), file.ID); err != nil {
				t.Fatalf("file after failed sweep: %v", err)
			}
			service.cleanupTimedOutFiles(t.Context())
			if _, err := store.File(t.Context(), file.ID); !errors.Is(err, errors.ErrNotFound) {
				t.Fatalf("file after storage recovery: %v", err)
			}
		})
	})
}

// TestCleanupTimedOutFiles verifies cleanup of timed-out pending and failed files.
func TestCleanupTimedOutFiles(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s, tmpDir := cleanupService(t, store)
		ctx := t.Context()
		if err := store.SetSetting(ctx, model.SettingFileCleanupPendingHours, "2", ""); err != nil {
			t.Fatal(err)
		}
		if err := store.SetSetting(ctx, model.SettingFileCleanupFailedDays, "1", ""); err != nil {
			t.Fatal(err)
		}

		now := time.Now()
		oldPending := now.Add(-3 * time.Hour)
		oldFailed := now.Add(-25 * time.Hour)
		recentPending := now.Add(-1 * time.Hour)
		recentFailed := now.Add(-12 * time.Hour)

		createFile := func(id base.FileID, status int, updatedAt time.Time, url string) {
			t.Helper()
			f := &model.File{
				ID:               id,
				Name:             "test.txt",
				Ext:              ".txt",
				MimeType:         "text/plain",
				Size:             10,
				Status:           status,
				PrimaryStorageID: "disk",
				URL:              url,
				CreatedAt:        updatedAt,
				UpdatedAt:        updatedAt,
			}
			if err := store.CreateFile(ctx, f); err != nil {
				t.Fatal(err)
			}
			if url == "" {
				path := filepath.Join(tmpDir, string(id)+".txt")
				if err := os.WriteFile(path, []byte("test"), 0644); err != nil {
					t.Fatal(err)
				}
			}
		}

		oldPendingID := base.NewFileID()
		oldFailedID := base.NewFileID()
		recentPendingID := base.NewFileID()
		recentFailedID := base.NewFileID()

		createFile(oldPendingID, model.FileStatusPending, oldPending, "https://example.test/old.txt")
		createFile(oldFailedID, model.FileStatusFailed, oldFailed, "")
		createFile(recentPendingID, model.FileStatusPending, recentPending, "https://example.test/new.txt")
		createFile(recentFailedID, model.FileStatusFailed, recentFailed, "")
		for _, id := range []base.FileID{oldFailedID, recentFailedID} {
			if data, err := os.ReadFile(filepath.Join(tmpDir, string(id)+".txt")); err != nil || string(data) != "test" {
				t.Fatalf("physical file before cleanup = %q, %v", data, err)
			}
		}

		s.cleanupTimedOutFiles(ctx)

		if _, err := store.File(ctx, oldPendingID); !errors.Is(err, errors.ErrNotFound) {
			t.Errorf("old pending file lookup = %v, want not found", err)
		}
		if _, err := store.File(ctx, oldFailedID); !errors.Is(err, errors.ErrNotFound) {
			t.Errorf("old failed file lookup = %v, want not found", err)
		}

		if _, err := store.File(ctx, recentPendingID); err != nil {
			t.Errorf("recent pending file deleted: %v", err)
		}
		if _, err := store.File(ctx, recentFailedID); err != nil {
			t.Errorf("recent failed file deleted: %v", err)
		}

		if _, err := os.Stat(filepath.Join(tmpDir, string(oldFailedID)+".txt")); !os.IsNotExist(err) {
			t.Error("old failed physical file not deleted")
		}
		if data, err := os.ReadFile(filepath.Join(tmpDir, string(recentFailedID)+".txt")); err != nil || string(data) != "test" {
			t.Fatalf("recent failed physical file = %q, %v", data, err)
		}
	})
}

// TestCleanupOrphanedPresigns verifies cleanup of unconfirmed presigned uploads.
func TestCleanupOrphanedPresigns(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s, tmpDir := cleanupService(t, store)
		ctx := t.Context()

		now := time.Now()
		oldOrphan := now.Add(-2 * time.Hour)
		recentOrphan := now.Add(-30 * time.Minute)

		createPresignOrphan := func(id base.FileID, updatedAt time.Time) {
			t.Helper()
			f := &model.File{
				ID:               id,
				Name:             "presign.txt",
				Ext:              ".txt",
				MimeType:         "text/plain",
				Size:             0,
				Status:           model.FileStatusPending,
				PrimaryStorageID: "disk",
				URL:              "",
				CreatedAt:        updatedAt,
				UpdatedAt:        updatedAt,
			}
			if err := store.CreateFile(ctx, f); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(tmpDir, string(id)+".txt")
			if err := os.WriteFile(path, []byte("uploaded"), 0644); err != nil {
				t.Fatal(err)
			}
		}

		oldOrphanID := base.NewFileID()
		recentOrphanID := base.NewFileID()
		normalPendingID := base.NewFileID()

		createPresignOrphan(oldOrphanID, oldOrphan)
		createPresignOrphan(recentOrphanID, recentOrphan)

		normalPending := &model.File{
			ID:               normalPendingID,
			Name:             "normal.txt",
			Status:           model.FileStatusPending,
			PrimaryStorageID: "disk",
			URL:              "https://example.test/normal.txt",
			UpdatedAt:        oldOrphan,
		}
		if err := store.CreateFile(ctx, normalPending); err != nil {
			t.Fatal(err)
		}

		s.cleanupTimedOutFiles(ctx)

		if _, err := store.File(ctx, oldOrphanID); err == nil {
			t.Error("old orphaned presign not deleted")
		}
		if _, err := os.Stat(filepath.Join(tmpDir, string(oldOrphanID)+".txt")); !os.IsNotExist(err) {
			t.Error("old orphaned presign physical file not deleted")
		}

		if _, err := store.File(ctx, recentOrphanID); err != nil {
			t.Errorf("recent orphaned presign deleted: %v", err)
		}

		if _, err := store.File(ctx, normalPendingID); err != nil {
			t.Errorf("normal pending file deleted: %v", err)
		}
	})
}

// retryResult is a preset result for one Exist call.
type retryResult struct {
	exists bool
	err    error
}

// retryBackend is a storage.Backend test double returning preset results by call index.
// The function depends only on ctx and Exist; calling any other method means its dependencies exceed expectations.
type retryBackend struct {
	results []retryResult
	calls   int
}

func (b *retryBackend) Exist(context.Context, string) (bool, error) {
	result := b.results[min(b.calls, len(b.results)-1)]
	b.calls++
	return result.exists, result.err
}

func (b *retryBackend) Upload(context.Context, string, string, io.Reader) error {
	panic("retryBackend.Upload is not used")
}

func (b *retryBackend) Delete(context.Context, string) error {
	panic("retryBackend.Delete is not used")
}

func (b *retryBackend) DownloadURL(context.Context, string, int64) (string, error) {
	panic("retryBackend.DownloadURL is not used")
}

func (b *retryBackend) UploadPresignURL(context.Context, string, int64) (string, error) {
	panic("retryBackend.UploadPresignURL is not used")
}

func (b *retryBackend) Stat(context.Context, string) (int64, string, error) {
	panic("retryBackend.Stat is not used")
}

func (b *retryBackend) ID() string { panic("retryBackend.ID is not used") }

func (b *retryBackend) Type() string { panic("retryBackend.Type is not used") }

// TestCheckFileExistsWithRetry verifies recovery from temporary absence or failures, final errors, and cancellation.
// The function depends only on ctx and backend, so a programmable Backend test double runs inside a synctest bubble
// with virtual-time waits; real storage lifecycle cases remain in other tests.
func TestCheckFileExistsWithRetry(t *testing.T) {
	databasetest.Serial("synctest bubble owns timers and goroutine lifecycle")
	miss := retryResult{exists: false}
	hit := retryResult{exists: true}
	errFirst := fmt.Errorf("storage unavailable")
	errMiddle := fmt.Errorf("storage still unavailable")
	errLast := fmt.Errorf("last storage failure")

	tests := []struct {
		name        string
		results     []retryResult
		maxAttempts int
		preCanceled bool
		cancelAfter time.Duration
		wantExists  bool
		wantErr     error
	}{
		{"exists on first attempt", []retryResult{hit}, 3, false, 0, true, nil},
		{"missing then exists", []retryResult{miss, hit}, 3, false, 0, true, nil},
		{"error then exists", []retryResult{{err: errFirst}, hit}, 3, false, 0, true, nil},
		{"last error returned", []retryResult{{err: errFirst}, {err: errMiddle}, {err: errLast}}, 3, false, 0, false, errLast},
		{"all missing", []retryResult{miss}, 4, false, 0, false, nil},
		{"canceled before first attempt", []retryResult{{err: context.Canceled}}, 3, true, 0, false, context.Canceled},
		{"cancel while waiting", []retryResult{miss, hit}, 3, false, 100 * time.Millisecond, false, context.Canceled},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				backend := &retryBackend{results: tc.results}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				if tc.preCanceled {
					cancel()
				}
				if tc.cancelAfter > 0 {
					go func() {
						time.Sleep(tc.cancelAfter)
						cancel()
					}()
				}

				s := &Service{}
				exists, err := s.checkFileExistsWithRetry(ctx, backend, "object.txt", tc.maxAttempts)

				if tc.wantErr == nil {
					if err != nil {
						t.Fatalf("unexpected error: %v", err)
					}
				} else if !errors.Is(err, tc.wantErr) {
					t.Fatalf("error = %v, want %v", err, tc.wantErr)
				}
				if exists != tc.wantExists {
					t.Fatalf("exists = %v, want %v", exists, tc.wantExists)
				}
			})
		})
	}
}

// TestCleanupWithDisabledSettings verifies that setting zero disables cleanup.
func TestCleanupWithDisabledSettings(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		service, root := cleanupService(t, store)
		for _, key := range []string{model.SettingFileCleanupPendingHours, model.SettingFileCleanupFailedDays} {
			if err := store.SetSetting(t.Context(), key, "0", ""); err != nil {
				t.Fatal(err)
			}
		}
		const source = "https://source.example/old.txt"
		pending := storedCleanupFile(t, service, model.FileStatusPending, 30*24*time.Hour, source)
		failed := storedCleanupFile(t, service, model.FileStatusFailed, 30*24*time.Hour, source)
		orphan := storedCleanupFile(t, service, model.FileStatusPending, 2*time.Hour, "")
		service.cleanupTimedOutFiles(t.Context())
		checkCleanupFile(t, service, root, pending, true)
		checkCleanupFile(t, service, root, failed, true)
		checkCleanupFile(t, service, root, orphan, false)
	})
}
