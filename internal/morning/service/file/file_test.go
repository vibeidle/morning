package file

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/storage"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/testutil/accounttest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func testFiles(t *testing.T, store *db.Store) *Service {
	t.Helper()
	objects, err := storage.NewService(baseconf.StorageConfig{Items: []baseconf.StorageItem{{ID: "disk", Type: "local", Config: map[string]any{"base_path": t.TempDir()}}}})
	if err != nil {
		t.Fatal(err)
	}
	jwt, err := auth.NewJWT(accounttest.JWT(t))
	if err != nil {
		t.Fatal(err)
	}
	return New(store, objects, nil, jwt, "http://morning.test")
}
func TestUploadLifecycle(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s := testFiles(t, store)
		ctx := t.Context()
		if err := s.Initialize(ctx, t.TempDir()); err != nil {
			t.Fatal(err)
		}
		instance, err := store.Morning(ctx)
		if err != nil {
			t.Fatal(err)
		}

		f, err := s.Upload(ctx, &model.File{Name: "hello.txt"}, strings.NewReader("hello"))
		if err != nil {
			t.Fatal(err)
		}
		if f.InstanceID != instance.ID || base.MorningID(f.InstanceID).Validate() != nil {
			t.Fatalf("file owner = %q, instance = %s", f.InstanceID, instance.ID)
		}
		persisted, err := store.File(ctx, f.ID)
		if err != nil || persisted.InstanceID != instance.ID {
			t.Fatalf("persisted file owner = %+v %v", persisted, err)
		}
		duplicate, err := s.Upload(ctx, &model.File{Name: "other.txt"}, strings.NewReader("hello"))
		if err != nil || duplicate.ID != f.ID {
			t.Fatalf("dedup: %+v %v", duplicate, err)
		}
		r, err := s.OpenLocal(ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(r)
		r.Close()
		if err != nil || string(got) != "hello" {
			t.Fatalf("bytes: %q %v", got, err)
		}
		channel := base.NewChannelID()
		pending := &model.File{ID: base.NewFileID(), ChannelID: channel, Name: "media.bin", Size: 3}
		grant, err := s.PresignUploadIdempotent(ctx, pending)
		if err != nil {
			t.Fatal(err)
		}
		if grant.URL != "/api/v1/fileaction/upload" || grant.Method != "POST" {
			t.Fatalf("bad grant: %+v", grant)
		}
		synctest.Test(t, func(t *testing.T) {
			if _, err := s.ConfirmUpload(t.Context(), pending.ID); !errors.Is(err, errors.ErrNotFound) {
				t.Fatalf("missing object: %v", err)
			}
		})
		if _, err := s.PresignUploadIdempotent(ctx, &model.File{ID: pending.ID, ChannelID: base.NewChannelID(), Name: "attack.bin"}); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("conflicting upload declaration: %v", err)
		}
		token := strings.TrimPrefix(grant.Headers["Authorization"], "Bearer ")
		if _, err := s.UploadAuthorized(ctx, token, strings.NewReader("long")); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("size bound: %v", err)
		}
		if _, err := s.UploadAuthorized(ctx, token, strings.NewReader("abc")); err != nil {
			t.Fatal(err)
		}
		complete, err := s.ConfirmUpload(ctx, pending.ID)
		if err != nil || complete.Status != model.FileStatusSuccess || complete.Size != 3 {
			t.Fatalf("confirm: %+v %v", complete, err)
		}
		if _, err := s.UploadAuthorized(ctx, token, strings.NewReader("xyz")); err != nil {
			t.Fatal(err)
		}
		r, err = s.OpenLocal(ctx, complete)
		if err != nil {
			t.Fatal(err)
		}
		got, err = io.ReadAll(r)
		r.Close()
		if err != nil || string(got) != "abc" {
			t.Fatalf("completed overwritten: %q %v", got, err)
		}
		again, err := s.PresignUploadIdempotent(ctx, pending)
		if err != nil || again.URL != "" {
			t.Fatalf("idempotent completed: %+v %v", again, err)
		}
		expired, err := s.jwt.SignWithID(string(pending.ID), uploadScope(pending, time.Now().Add(-time.Second).Unix()))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.UploadAuthorized(ctx, expired, bytes.NewReader(nil)); !errors.Is(err, errors.ErrUnauthenticated) {
			t.Fatalf("expiry: %v", err)
		}
		unknown := base.NewFileID()
		urls, errs := s.BatchDownloadURLs(ctx, []base.FileID{f.ID, unknown}, 3600)
		if len(urls) != 1 || len(errs) != 1 || urls[string(f.ID)].URL != "http://morning.test/files/"+string(f.ID) {
			t.Fatalf("partial: %+v %+v", urls, errs)
		}
		pendingURL := &model.File{ID: base.NewFileID(), Name: "remote.txt", Status: model.FileStatusPending, PrimaryStorageID: "disk", URL: "https://example.test/remote.txt"}
		if err := store.CreateFile(ctx, pendingURL); err != nil {
			t.Fatal(err)
		}
		fallback, err := s.DownloadURL(ctx, pendingURL.ID, 3600)
		if err != nil || fallback != pendingURL.URL {
			t.Fatalf("pending URL fallback: %q %v", fallback, err)
		}
		if err := s.Delete(ctx, f.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Get(ctx, f.ID); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("delete: %v", err)
		}
	})
}
func TestURLRecoveryUsesBoundStorage(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		previous, disk := cleanupService(t, store)
		online := make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "HEAD" {
				w.WriteHeader(405)
				return
			}
			if r.URL.Path != "/outage.txt" {
				select {
				case <-online:
				case <-r.Context().Done():
					return
				}
			}
			w.Header().Set("Content-Type", "text/plain")
			io.WriteString(w, "recovered")
		}))
		defer server.Close()
		previous.client = server.Client()
		previous.uploadQueue = make(chan *uploadTask, 1)
		previous.workerCount, previous.maxRetries = 1, 0
		failed, err := previous.UploadByURL(t.Context(), &model.File{}, server.URL+"/outage.txt")
		if err != nil {
			t.Fatal(err)
		}
		previous.recoverPending(t.Context())
		f, err := previous.UploadByURL(t.Context(), &model.File{}, server.URL+"/remote.txt")
		if err != nil {
			t.Fatal(err)
		}
		for range 3 {
			if _, err := previous.UploadByURL(t.Context(), &model.File{Name: "another.txt"}, server.URL); err != nil {
				t.Fatal(err)
			}
		}
		previous.recoverPending(t.Context())
		if err := os.Remove(disk); err != nil {
			t.Fatal(err)
		}
		previous.Start(t.Context())
		defer previous.Stop()
		deadline := time.Now().Add(5 * time.Second)
		for {
			row, err := previous.Get(t.Context(), failed.ID)
			if err != nil {
				t.Fatal(err)
			}
			if row.Status == model.FileStatusFailed {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("storage outage did not fail the upload: %+v", row)
			}
			time.Sleep(10 * time.Millisecond)
		}
		previous.Stop()
		if err := os.Mkdir(disk, 0755); err != nil {
			t.Fatal(err)
		}
		close(online)
		s := New(store, previous.storage, previous.setting, nil, "")
		s.client = server.Client()
		s.uploadQueue = make(chan *uploadTask, 1)
		s.Start(t.Context())
		defer s.Stop()
		deadline = time.Now().Add(10 * time.Second)
		for {
			rows, total, err := s.List(t.Context(), model.FileFilter{}, model.Page{Limit: 100})
			if err != nil {
				t.Fatal(err)
			}
			done := total == 5
			for _, row := range rows {
				if row.ID == failed.ID {
					done = done && row.Status == model.FileStatusFailed
					continue
				}
				done = done && row.Status == model.FileStatusSuccess && row.Size == 9 && row.PrimaryStorageID == "disk"
			}
			if done {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("recovery lost tasks: %+v", rows)
			}
			time.Sleep(20 * time.Millisecond)
		}
		result, err := s.Get(t.Context(), f.ID)
		if err != nil || result.Name != "remote.txt" || result.Ext != ".txt" {
			t.Fatal(result, err)
		}
		r, err := s.OpenLocal(t.Context(), result)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		data, err := io.ReadAll(r)
		if err != nil || string(data) != "recovered" {
			t.Fatalf("URL bytes: %q %v", data, err)
		}
	})
}

type uploadSource struct{ requests int }

func (source *uploadSource) RoundTrip(*http.Request) (*http.Response, error) {
	source.requests++
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("upload"))}, nil
}

func TestURLUploadRetryBudget(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name           string
		disableRetries bool
		wantRequests   int
	}{
		{"production", false, 6},
		{"zero retries", true, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				service := testFiles(t, nil)
				if test.disableRetries {
					service.maxRetries = 0
				}
				source := &uploadSource{}
				service.client = &http.Client{Transport: source}
				_, err := service.downloadAndUploadWithRetry(t.Context(), &model.File{PrimaryStorageID: "unavailable"}, "https://source.example/file")
				if !errors.Is(err, storage.ErrStorageNotFound) || source.requests != test.wantRequests {
					t.Fatalf("requests to source = %d, error = %v; want %d and missing storage", source.requests, err, test.wantRequests)
				}
			})
		})
	}
}

// TestURLMetadataAndFailure checks MIME prefetch, persisted failure diagnostics, and preservation of source metadata.
func TestURLMetadataAndFailure(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s := testFiles(t, store)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "image/png")
			w.Header().Set("Content-Length", "12")
			if r.Method == http.MethodGet {
				io.WriteString(w, "image bytes!")
			}
		}))
		defer server.Close()
		s.client = server.Client()
		extra, err := sqltype.EncodeJSON(map[string]any{"source": "channel attachment"})
		if err != nil {
			t.Fatal(err)
		}
		f, err := s.UploadByURL(t.Context(), &model.File{Extra: extra}, server.URL+"/media?token=private-download-token")
		if err != nil {
			t.Fatal(err)
		}
		if f.MimeType != "image/png" || f.Name != "media" || f.Size != 12 {
			t.Fatalf("HEAD metadata lost: %+v", f)
		}
		s.ctx = t.Context()
		root, err := s.UploadByURL(t.Context(), &model.File{}, server.URL+"/")
		if err != nil {
			t.Fatalf("root URL without name rejected: %v", err)
		}
		s.processUploadTask(&uploadTask{file: root, urlStr: root.URL})
		complete, err := s.Get(t.Context(), root.ID)
		if err != nil || complete.Status != model.FileStatusSuccess || complete.Ext != ".png" {
			t.Fatalf("URL MIME extension lost: %+v %v", complete, err)
		}
		object, err := s.OpenLocal(t.Context(), complete)
		if err != nil {
			t.Fatal(err)
		}
		content, err := io.ReadAll(object)
		object.Close()
		if err != nil || string(content) != "image bytes!" {
			t.Fatalf("inferred object key does not match storage: %q %v", content, err)
		}
		server.Close()
		s.maxRetries = 0
		s.processUploadTask(&uploadTask{file: f, urlStr: f.URL})
		failed, err := s.Get(t.Context(), f.ID)
		if err != nil {
			t.Fatal(err)
		}
		details, err := failed.Extra.Decode[map[string]any]()
		if err != nil {
			t.Fatal(err)
		}
		if failed.Status != model.FileStatusFailed || details["source"] != "channel attachment" || details["upload_error"] == "" {
			t.Fatalf("failure details lost: %+v", failed)
		}
		if failedAt, ok := details["failed_at"].(string); !ok {
			t.Fatalf("missing failure time: %+v", details)
		} else if _, err := time.Parse(time.RFC3339Nano, failedAt); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(failed.Extra.Bytes()), "private-download-token") {
			t.Fatal("download credentials leaked into failure diagnostics")
		}
	})
}
func TestDownloadNetworkBoundary(t *testing.T) {
	t.Parallel()
	t.Run("pending file returns not found", func(t *testing.T) {
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			s := testFiles(t, store)
			ctx := context.Background()
			f := &model.File{ID: base.NewFileID(), Name: "test.txt", Size: 10, Status: model.FileStatusPending}
			if err := store.CreateFile(ctx, f); err != nil {
				t.Fatal(err)
			}
			_, err := s.DownloadURL(ctx, f.ID, 3600)
			if !errors.Is(err, errors.ErrNotFound) {
				t.Errorf("expected ErrNotFound for pending file, got %v", err)
			}
		})
	})
	t.Run("failed file returns not found", func(t *testing.T) {
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			s := testFiles(t, store)
			ctx := context.Background()
			f := &model.File{ID: base.NewFileID(), Name: "test.txt", Size: 10, Status: model.FileStatusFailed}
			if err := store.CreateFile(ctx, f); err != nil {
				t.Fatal(err)
			}
			_, err := s.DownloadURL(ctx, f.ID, 3600)
			if !errors.Is(err, errors.ErrNotFound) {
				t.Errorf("expected ErrNotFound for failed file, got %v", err)
			}
		})
	})
}

func TestSSRFProtection(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("SSRF reached loopback") }))
	defer server.Close()
	req, err := http.NewRequestWithContext(context.Background(), "GET", server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := safeDownloadClient().Do(req); !errors.Is(err, errors.ErrPermissionDenied) {
		t.Fatalf("loopback: %v", err)
	}
}

// TestUploadTicketCannotWriteRecreatedFile verifies that recreating the same ID invalidates old tickets while new tickets still work.
func TestUploadTicketCannotWriteRecreatedFile(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s := testFiles(t, store)
		{
			old, err := s.PresignUploadIdempotent(t.Context(), &model.File{Name: "old.txt", Size: 20})
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Delete(t.Context(), old.File.ID); err != nil {
				t.Fatal(err)
			}
			next, err := s.PresignUploadIdempotent(t.Context(), &model.File{ID: old.File.ID, Name: "new.bin", Size: 20})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.UploadAuthorized(t.Context(), strings.TrimPrefix(old.Headers["Authorization"], "Bearer "), strings.NewReader("poison")); !errors.Is(err, errors.ErrUnauthenticated) {
				t.Fatalf("old ticket accepted for recreated file: %v", err)
			}
			current, err := s.Get(t.Context(), next.File.ID)
			if err != nil || current.Hash != "" || current.Size != 20 {
				t.Fatalf("rejected ticket changed file: %+v %v", current, err)
			}
			if _, err := s.UploadAuthorized(t.Context(), strings.TrimPrefix(next.Headers["Authorization"], "Bearer "), strings.NewReader("fresh")); err != nil {
				t.Fatalf("new ticket rejected: %v", err)
			}
		}
	})
}

func TestPresignUploadQiniuFormFields(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		objects, err := storage.NewService(baseconf.StorageConfig{
			Default: "kodo",
			Items: []baseconf.StorageItem{{
				ID:   "kodo",
				Type: storage.TypeQiniu,
				Config: map[string]any{
					"bucket_name": "bucket",
					"domain":      "https://cdn.example.invalid",
					"access_key":  "ak",
					"secret_key":  "sk",
					"region":      "z1",
				},
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		jwt, err := auth.NewJWT(accounttest.JWT(t))
		if err != nil {
			t.Fatal(err)
		}
		s := New(store, objects, nil, jwt, "http://morning.test")
		pending := &model.File{ID: base.NewFileID(), Name: "clip.png", Size: 12}
		before := time.Now().Unix()
		grant, err := s.PresignUploadIdempotent(t.Context(), pending)
		after := time.Now().Unix()
		if err != nil {
			t.Fatal(err)
		}
		if grant.URL != "https://upload-z1.qiniup.com" || grant.Method != "POST" || grant.FileField != "file" {
			t.Fatalf("qiniu grant = %+v", grant)
		}
		if grant.Fields["key"] != grant.File.ObjectID() || grant.Fields["token"] == "" {
			t.Fatalf("qiniu grant fields = %+v", grant.Fields)
		}
		if grant.Headers != nil {
			t.Fatalf("unexpected headers for qiniu grant: %+v", grant.Headers)
		}
		parts := strings.Split(grant.Fields["token"], ":")
		if len(parts) != 3 || parts[0] != "ak" || parts[1] == "" {
			t.Fatalf("qiniu token format = %q", grant.Fields["token"])
		}
		policyJSON, err := base64.URLEncoding.DecodeString(parts[2])
		if err != nil {
			t.Fatalf("decode qiniu putPolicy: %v", err)
		}
		var putPolicy struct {
			Scope    string `json:"scope"`
			Deadline int64  `json:"deadline"`
		}
		if err := json.Unmarshal(policyJSON, &putPolicy); err != nil {
			t.Fatalf("unmarshal qiniu putPolicy: %v", err)
		}
		if putPolicy.Scope != "bucket:"+grant.File.ObjectID() {
			t.Fatalf("qiniu putPolicy scope = %q, want %q", putPolicy.Scope, "bucket:"+grant.File.ObjectID())
		}
		const expireSeconds int64 = 3600
		if putPolicy.Deadline < before+expireSeconds || putPolicy.Deadline > after+expireSeconds {
			t.Fatalf("qiniu putPolicy deadline = %d, want in [%d, %d]", putPolicy.Deadline, before+expireSeconds, after+expireSeconds)
		}
		if expiresUnix := grant.ExpiresAt.Unix(); expiresUnix < before+expireSeconds || expiresUnix > after+expireSeconds || expiresUnix-putPolicy.Deadline < -1 || expiresUnix-putPolicy.Deadline > (after-before)+1 {
			t.Fatalf("qiniu grant ExpiresAt = %d does not match putPolicy deadline = %d (window [%d, %d])", expiresUnix, putPolicy.Deadline, before+expireSeconds, after+expireSeconds)
		}
	})
}
