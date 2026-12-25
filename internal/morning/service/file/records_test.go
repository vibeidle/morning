package file

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json/v2"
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

	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/base/channelclient"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/storage"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	channelsvc "github.com/vibeidle/morning/internal/morning/service/channel"
	storagesvc "github.com/vibeidle/morning/internal/morning/service/storage"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/mediaref"
)

type recordSource struct {
	failed  atomic.Bool
	id      string
	data    string
	entered chan struct{}
	resume  chan struct{}
}

func (s *recordSource) Info(context.Context) (model.Channel, error) {
	return model.Channel{ChannelType: "fixture", AccountID: s.id}, nil
}

// ToolNames declares file.resolve so the source can confirm the one file it holds; HEAD probes never record ownership.
func (s *recordSource) ToolNames() []string { return []string{channelclient.ToolFileResolve} }

func (s *recordSource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if s.failed.Load() {
		w.WriteHeader(503)
		return
	}
	if r.Method == http.MethodPost && r.URL.Path == "/call" {
		s.resolve(w, r)
		return
	}
	if r.URL.Path != "/files/"+s.id {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Content-Length", fmt.Sprint(len(s.data)))
	if r.Method == http.MethodHead {
		return
	}
	if s.entered != nil {
		select {
		case s.entered <- struct{}{}:
		default:
		}
		select {
		case <-s.resume:
		case <-r.Context().Done():
			return
		}
	}
	http.ServeContent(w, r, "", time.Time{}, strings.NewReader(s.data))
}
func (s *recordSource) resolve(w http.ResponseWriter, r *http.Request) {
	var call channelclient.ToolRequest
	var req channelclient.FileResolveReq
	if json.UnmarshalRead(r.Body, &call) != nil || call.Name != channelclient.ToolFileResolve || json.Unmarshal(call.Arguments, &req) != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	items := make([]channelclient.FileResolveItem, len(req.Refs))
	for i, raw := range req.Refs {
		items[i] = channelclient.FileResolveItem{Ref: raw, Error: model.FileErrorNotFound}
		if ref, err := mediaref.Parse(raw); err == nil && ref.FileID == s.id {
			items[i].Error = ""
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.MarshalWrite(w, map[string]any{"code": "ok", "data": channelclient.FileResolveResp{Items: items}})
}

func recordService(t *testing.T, store *db.Store) (*Service, *channelsvc.Service) {
	t.Helper()
	s, channels := unstartedRecordService(t, store)
	s.Start(t.Context())
	return s, channels
}

func unstartedRecordService(t *testing.T, store *db.Store) (*Service, *channelsvc.Service) {
	t.Helper()
	channels, err := channelsvc.New(8, channelsvc.ToolConfig{Timeout: time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 1000}, store, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := channels.Close(); err != nil {
			t.Error(err)
		}
	})
	s := testFiles(t, store)
	if err := s.Initialize(t.Context(), t.TempDir()); err != nil {
		t.Fatal(err)
	}
	s.SetResolver(channels, "", time.Second)
	t.Cleanup(s.Stop)
	return s, channels
}

// sourceLookup registers ownership as an inbound message does: the fixture Channel whose account is the file ID delivered the reference.
func sourceLookup(t *testing.T, s *Service, channels *channelsvc.Service, raw string) (*model.File, error) {
	t.Helper()
	ref, err := mediaref.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := channels.ListChannels(t.Context(), model.Page{Limit: 500})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.AccountID == ref.FileID {
			return s.Lookup(t.Context(), raw, row.ID)
		}
	}
	t.Fatal("no source Channel for", raw)
	return nil, nil
}

func TestVerifiedCacheAndKnownRole(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s, channels := recordService(t, store)
		source := &recordSource{id: string(base.NewFileID()), data: "synthetic video bytes"}
		session := channeltest.Connect(t, channels, source, nil)
		raw := "media://" + source.id
		row, err := sourceLookup(t, s, channels, raw)
		if err != nil {
			t.Fatal(err)
		}
		owner := row.ChannelID
		path, err := s.LocalPath(t.Context(), row, raw)
		if err != nil {
			t.Fatal(err)
		}
		if !filepath.IsAbs(path) || !strings.HasSuffix(path, ".mp4") {
			t.Fatalf("media path %s", path)
		}
		data, err := os.ReadFile(path)
		if err != nil || string(data) != source.data {
			t.Fatal(string(data), err)
		}
		managed, _, err := s.List(t.Context(), model.FileFilter{}, model.Page{})
		if err != nil || len(managed) != 0 {
			t.Fatalf("known file listed: %+v %v", managed, err)
		}
		hash := fmt.Sprintf("%x", sha256.Sum256([]byte(source.data)))
		duplicate, err := store.FileByHash(t.Context(), hash)
		if err != nil || duplicate != nil {
			t.Fatal("known file used for dedup", err)
		}
		if err := s.Delete(t.Context(), row.ID); !errors.Is(err, errors.ErrNotFound) {
			t.Fatal("known file deleted", err)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		path, err = s.LocalPath(t.Context(), row, raw)
		if err != nil || !validLocal(path, int64(len(source.data))) {
			t.Fatal("missing cache was not refetched", err)
		}
		if err := session.Close(); err != nil {
			t.Fatal(err)
		}
		cached, err := s.LocalPath(t.Context(), row, raw)
		if err != nil || cached != path {
			t.Fatal("cache depended on source", err)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if path, err := s.LocalPath(t.Context(), row, raw); err == nil || path != "" {
			t.Fatal("returned a missing file", path, err)
		}
		current, err := store.File(t.Context(), row.ID)
		if err != nil || current.ChannelID != owner || current.Role != model.FileRoleKnown {
			t.Fatal("cache changed ownership", current, err)
		}
		channeltest.Connect(t, channels, source, nil)
		path, err = s.LocalPath(t.Context(), current, raw)
		if err != nil || !validLocal(path, int64(len(source.data))) {
			t.Fatal("reconnected owner did not recover", path, err)
		}
		current, err = store.File(t.Context(), row.ID)
		if err != nil || current.ChannelID != owner {
			t.Fatal("reconnect changed ownership", current, err)
		}
	})
}

// TestCacheFilePermissions creates reference files under the same umask instead of changing a process-wide setting.
func TestCacheFilePermissions(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		s, channels := recordService(t, store)
		reference := filepath.Join(t.TempDir(), "reference")
		if err := os.Mkdir(reference, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(reference, "file"), nil, 0644); err != nil {
			t.Fatal(err)
		}
		checkMode := func(path, reference string) {
			t.Helper()
			info, err := os.Stat(path)
			if err != nil {
				t.Error(err)
				return
			}
			want, err := os.Stat(reference)
			if err != nil {
				t.Error(err)
				return
			}
			t.Logf("%s mode = %04o, want %04o", filepath.Base(path), info.Mode().Perm(), want.Mode().Perm())
			if info.Mode().Perm() != want.Mode().Perm() {
				t.Errorf("%s mode = %04o, want %04o", path, info.Mode().Perm(), want.Mode().Perm())
			}
		}
		checkMode(s.cacheDir, reference)
		temporaryChecked := false
		if err := handle.Write().Callback().Update().Before("gorm:update").Register("test:cache-permissions", func(tx *gorm.DB) {
			fields, _ := tx.Statement.Dest.(map[string]any)
			if fields["cache_path"] == nil {
				return
			}
			entries, err := os.ReadDir(s.cacheDir)
			if err != nil {
				tx.AddError(err)
				return
			}
			for _, entry := range entries {
				if strings.HasPrefix(entry.Name(), cacheTempPrefix) {
					checkMode(filepath.Join(s.cacheDir, entry.Name()), filepath.Join(reference, "file"))
					temporaryChecked = true
				}
			}
		}); err != nil {
			t.Fatal(err)
		}
		source := &recordSource{id: string(base.NewFileID()), data: "synthetic cached media"}
		channeltest.Connect(t, channels, source, nil)
		raw := "media://" + source.id
		row, err := sourceLookup(t, s, channels, raw)
		if err != nil {
			t.Fatal(err)
		}
		path, err := s.LocalPath(t.Context(), row, raw)
		if err != nil {
			t.Fatal(err)
		}
		if !temporaryChecked {
			t.Error("cache temporary file was not checked")
		}
		checkMode(path, filepath.Join(reference, "file"))
	})
}

func TestCacheConcurrentReadersAndIntegrity(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s, channels := recordService(t, store)
		source := &recordSource{id: string(base.NewFileID()), data: "one immutable body", entered: make(chan struct{}, 2), resume: make(chan struct{})}
		channeltest.Connect(t, channels, source, nil)
		raw := "media://" + source.id
		row, err := sourceLookup(t, s, channels, raw)
		if err != nil {
			t.Fatal(err)
		}
		result := make(chan string, 2)
		failure := make(chan error, 2)
		for range 2 {
			go func() { path, err := s.LocalPath(t.Context(), row, raw); result <- path; failure <- err }()
		}
		select {
		case <-source.entered:
		case <-t.Context().Done():
			t.Fatal(t.Context().Err())
		}
		close(source.resume)
		a, b := <-result, <-result
		if err := <-failure; err != nil {
			t.Fatal(err)
		}
		if err := <-failure; err != nil {
			t.Fatal(err)
		}
		if a != b || !validLocal(a, int64(len(source.data))) {
			t.Fatal(a, b)
		}
		if err := os.Remove(a); err != nil {
			t.Fatal(err)
		}
		if err := store.UpdateFileStatus(t.Context(), row.ID, row.Status, map[string]any{"hash": strings.Repeat("0", 64)}); err != nil {
			t.Fatal(err)
		}
		if path, err := s.LocalPath(t.Context(), row, raw); !errors.Is(err, errors.ErrConflict) || path != "" {
			t.Fatal("hash mismatch accepted", path, err)
		}
	})
}

func TestCacheSweepKeepsOwnershipAndManagedObjects(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"default", "cache", "case-alias"} {
		t.Run(mode, func(t *testing.T) {
			if mode == "case-alias" && !caseAliasedDir(t) {
				t.Skip("filesystem has no CACHE alias for cache")
			}
			dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
				s, channels := recordService(t, store)
				storages := storagesvc.New(store)
				storagePath := filepath.Join(filepath.Dir(s.cacheDir), "files")
				cfg := baseconf.StorageConfig{}
				if mode != "default" {
					storagePath = s.cacheDir
					if mode == "case-alias" {
						storagePath = filepath.Join(filepath.Dir(s.cacheDir), "CACHE")
						original, err := os.Stat(s.cacheDir)
						if err != nil {
							t.Fatal(err)
						}
						alias, err := os.Stat(storagePath)
						if os.IsNotExist(err) {
							t.Skip("filesystem has no CACHE alias for cache")
						}
						if err != nil {
							t.Fatal(err)
						}
						if !os.SameFile(original, alias) {
							t.Skip("CACHE is a different directory on this filesystem")
						}
					}
					cfg = baseconf.StorageConfig{Default: "disk", Items: []baseconf.StorageItem{{ID: "disk", Type: "local", Config: map[string]any{"base_path": storagePath}}}}
				}
				if err := storages.Initialize(t.Context(), cfg, filepath.Join(filepath.Dir(s.cacheDir), "files")); err != nil {
					t.Fatal(err)
				}
				s.storage = storages.Objects()
				source := &recordSource{id: string(base.NewFileID()), data: "evict me"}
				channeltest.Connect(t, channels, source, nil)
				raw := "media://" + source.id
				row, err := sourceLookup(t, s, channels, raw)
				if err != nil {
					t.Fatal(err)
				}
				path, err := s.LocalPath(t.Context(), row, raw)
				if err != nil {
					t.Fatal(err)
				}
				current, err := store.File(t.Context(), row.ID)
				if err != nil {
					t.Fatal(err)
				}
				old := time.Now().Add(-48 * time.Hour)
				if err := store.UpdateFileCache(t.Context(), row.ID, current.CachePath, current.CacheSize, old); err != nil {
					t.Fatal(err)
				}
				s.mu.Lock()
				delete(s.used, row.ID)
				s.mu.Unlock()
				overCap := model.File{ID: base.NewFileID(), Role: model.FileRoleKnown, ChannelID: row.ChannelID, CachePath: "over-cap.mp4", CacheSize: 4, CacheUsedAt: time.Now().Add(-30 * time.Minute)}
				if err := store.CreateFile(t.Context(), &overCap); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(s.cacheDir, overCap.CachePath), []byte("data"), 0600); err != nil {
					t.Fatal(err)
				}
				managed, err := s.Upload(t.Context(), &model.File{Name: "managed.txt"}, strings.NewReader("keep me"))
				if err != nil {
					t.Fatal(err)
				}
				local, err := s.OpenLocal(t.Context(), managed)
				if err != nil || local == nil {
					t.Fatal("uploaded managed object unreadable", err)
				}
				managedPath := local.Name()
				local.Close()
				if managedPath != filepath.Join(storagePath, managed.ObjectID()) {
					t.Fatalf("managed object outside configured storage: %s", managedPath)
				}
				if err := os.Chtimes(managedPath, old, old); err != nil {
					t.Fatal(err)
				}
				for _, name := range []string{"orphan.mp4", ".upload-stale", ".download-stale", ".cache-download-stale"} {
					p := filepath.Join(s.cacheDir, name)
					if err := os.WriteFile(p, []byte("old"), 0600); err != nil {
						t.Fatal(err)
					}
					if err := os.Chtimes(p, old, old); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.WriteFile(filepath.Join(s.cacheDir, ".cache-download-active"), []byte("active"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := s.SweepCache(t.Context(), 1, time.Hour); err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatal("expired file survived", err)
				}
				if _, err := os.Stat(filepath.Join(s.cacheDir, overCap.CachePath)); !os.IsNotExist(err) {
					t.Fatal("over-cap file survived", err)
				}
				remaining, err := store.File(t.Context(), overCap.ID)
				if err != nil || remaining.ChannelID != overCap.ChannelID || remaining.CachePath != "" {
					t.Fatal("over-cap eviction changed ownership or retained cache metadata", remaining, err)
				}
				local, err = s.OpenLocal(t.Context(), managed)
				if err != nil || local == nil {
					t.Fatalf("sweep deleted old managed object: %v", err)
				}
				data, err := io.ReadAll(local)
				local.Close()
				if err != nil || string(data) != "keep me" {
					t.Fatalf("managed object unreadable after sweep: %q %v", data, err)
				}
				current, err = store.File(t.Context(), row.ID)
				if err != nil || current.ChannelID != row.ChannelID || current.CachePath != "" {
					t.Fatal(current, err)
				}
				for _, name := range []string{"orphan.mp4", ".upload-stale", ".download-stale"} {
					data, err := os.ReadFile(filepath.Join(s.cacheDir, name))
					if err != nil || string(data) != "old" {
						t.Fatalf("sweep deleted unrecorded file %s: %q %v", name, data, err)
					}
				}
				if _, err := os.Stat(filepath.Join(s.cacheDir, ".cache-download-stale")); !os.IsNotExist(err) {
					t.Fatal("stale cache temporary survived", err)
				}
				if data, err := os.ReadFile(filepath.Join(s.cacheDir, ".cache-download-active")); err != nil || string(data) != "active" {
					t.Fatal("recent cache temporary removed", err)
				}
				path, err = s.LocalPath(t.Context(), current, raw)
				if err != nil || !validLocal(path, int64(len(source.data))) {
					t.Fatal("evicted file did not recover", err)
				}
			})
		})
	}
}

func TestCachePublicationFailures(t *testing.T) {
	t.Parallel()
	for _, failure := range []string{"record", "rename"} {
		t.Run(failure, func(t *testing.T) {
			dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
				s, channels := recordService(t, store)
				source := &recordSource{id: string(base.NewFileID()), data: "cache publication retry"}
				var injected atomic.Bool
				var blocker string
				if err := handle.Write().Callback().Update().Before("gorm:update").Register("test:cache-publication", func(tx *gorm.DB) {
					fields, _ := tx.Statement.Dest.(map[string]any)
					name, _ := fields["cache_path"].(string)
					if tx.Statement.Table != "files" || name == "" || injected.Swap(true) {
						return
					}
					if failure == "record" {
						tx.AddError(errors.ErrUnavailable.New("Cache record write failed."))
						return
					}
					blocker = filepath.Join(s.cacheDir, name)
					if err := os.Mkdir(blocker, 0700); err != nil {
						tx.AddError(err)
					}
				}); err != nil {
					t.Fatal(err)
				}
				channeltest.Connect(t, channels, source, nil)
				raw := "media://" + source.id
				row, err := sourceLookup(t, s, channels, raw)
				if err != nil {
					t.Fatal(err)
				}
				if path, err := s.LocalPath(t.Context(), row, raw); err == nil || path != "" {
					t.Fatalf("failed cache publication returned a path: %q %v", path, err)
				}
				current, err := store.File(t.Context(), row.ID)
				if err != nil || current.CachePath != "" || current.ChannelID != row.ChannelID {
					t.Fatal("failed publication retained cache record or changed ownership", current, err)
				}
				if blocker != "" {
					if err := os.Remove(blocker); err != nil {
						t.Fatal(err)
					}
				}
				if entries, err := os.ReadDir(s.cacheDir); err != nil || len(entries) != 0 {
					t.Fatal("failed publication left an unrecorded file", entries, err)
				}
				path, err := s.LocalPath(t.Context(), row, raw)
				if err != nil {
					t.Fatal("cache publication did not recover", err)
				}
				if data, err := os.ReadFile(path); err != nil || string(data) != source.data {
					t.Fatal("recovered cache content differs", string(data), err)
				}
			})
		})
	}
}

func TestFirstReadArchiveSurvivesDisconnect(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s, channels := unstartedRecordService(t, store)
		var mu sync.Mutex
		objects := map[string][]byte{}
		var reject atomic.Bool
		object := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case "PUT":
				data, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					w.WriteHeader(500)
					return
				}
				if reject.Load() {
					w.WriteHeader(403)
					return
				}
				mu.Lock()
				objects[r.URL.Path] = data
				mu.Unlock()
			case "GET", "HEAD":
				mu.Lock()
				data, ok := objects[r.URL.Path]
				mu.Unlock()
				if !ok {
					w.WriteHeader(404)
					return
				}
				w.Header().Set("Content-Length", fmt.Sprint(len(data)))
				if r.Method == "GET" {
					w.Write(data)
				}
			case "DELETE":
				mu.Lock()
				delete(objects, r.URL.Path)
				mu.Unlock()
			default:
				w.WriteHeader(405)
			}
		}))
		defer object.Close()
		st, err := storage.NewService(baseconf.StorageConfig{Items: []baseconf.StorageItem{{ID: "object", Type: "s3", Config: map[string]any{"bucket_name": "test", "region": "test", "endpoint": object.URL, "access_key": "synthetic", "secret_key": "synthetic", "use_path_style": true}}}})
		if err != nil {
			t.Fatal(err)
		}
		s.storage = st
		source := &recordSource{id: string(base.NewFileID()), data: strings.Repeat("abcdefgh", 16<<10)}
		session := channeltest.Connect(t, channels, source, nil)
		raw := "media://" + source.id
		row, err := sourceLookup(t, s, channels, raw)
		if err != nil {
			t.Fatal(err)
		}
		ref, _ := mediaref.Parse(raw)
		stale := *row
		head, err := s.ReadChannel(t.Context(), row, "HEAD", ref, nil)
		if err != nil {
			t.Fatal(err)
		}
		head.Body.Close()
		current, err := store.File(t.Context(), row.ID)
		if err != nil || current.Role != model.FileRoleKnown {
			t.Fatal("HEAD archived", current, err)
		}
		reject.Store(true)
		failed, err := s.ReadChannel(t.Context(), row, "GET", ref, nil)
		if err != nil {
			t.Fatal(err)
		}
		data, readErr := io.ReadAll(failed.Body)
		failed.Body.Close()
		s.wg.Wait()
		if readErr != nil || string(data) != source.data {
			t.Fatal("storage failure corrupted source stream", readErr)
		}
		current, err = store.File(t.Context(), row.ID)
		if err != nil || current.Role != model.FileRoleKnown {
			t.Fatal("failed upload became managed", current, err)
		}
		reject.Store(false)
		ctx, cancel := context.WithCancel(t.Context())
		response, err := s.ReadChannel(ctx, row, "GET", ref, nil)
		if err != nil {
			t.Fatal(err)
		}
		first := make([]byte, 16)
		if _, err := io.ReadFull(response.Body, first); err != nil {
			t.Fatal(err)
		}
		cancel()
		response.Body.Close()
		deadline := time.NewTimer(3 * time.Second)
		defer deadline.Stop()
		tick := time.NewTicker(time.Millisecond)
		defer tick.Stop()
		for {
			current, err := store.File(t.Context(), row.ID)
			if err != nil {
				t.Fatal(err)
			}
			if current.Role == model.FileRoleManaged {
				row = current
				break
			}
			select {
			case <-deadline.C:
				t.Fatal("archive never became managed")
			case <-tick.C:
			}
		}
		if row.Hash != fmt.Sprintf("%x", sha256.Sum256([]byte(source.data))) || row.ChannelID != "" || row.InstanceID == "" {
			t.Fatal("invalid archive ownership", row)
		}
		mu.Lock()
		data = objects["/test/"+row.ObjectID()]
		mu.Unlock()
		if !bytes.Equal(data, []byte(source.data)) {
			t.Fatal("archived bytes differ")
		}
		late, err := s.ReadChannel(t.Context(), &stale, "GET", ref, nil)
		if err != nil {
			t.Fatal(err)
		}
		late.Body.Close()
		if late.StatusCode != 302 {
			t.Fatal("stale lookup started another archive", late.StatusCode)
		}
		if err := session.Close(); err != nil {
			t.Fatal(err)
		}
		target, err := s.DownloadURL(t.Context(), row.ID, 60)
		if err != nil || !strings.HasPrefix(target, object.URL) {
			t.Fatal(target, err)
		}
		ranged := &recordSource{id: string(base.NewFileID()), data: "0123456789"}
		channeltest.Connect(t, channels, ranged, nil)
		rangeRaw := "media://" + ranged.id
		rangeRow, err := sourceLookup(t, s, channels, rangeRaw)
		if err != nil {
			t.Fatal(err)
		}
		rangeRef, _ := mediaref.Parse(rangeRaw)
		partial, err := s.ReadChannel(t.Context(), rangeRow, "GET", rangeRef, http.Header{"Range": {"bytes=1-3"}})
		if err != nil {
			t.Fatal(err)
		}
		part, err := io.ReadAll(partial.Body)
		partial.Body.Close()
		if err != nil || partial.StatusCode != 206 || string(part) != "123" {
			t.Fatal("Range was not passed through", string(part), err)
		}
		rangeDeadline := time.NewTimer(3 * time.Second)
		defer rangeDeadline.Stop()
		for {
			current, err := store.File(t.Context(), rangeRow.ID)
			if err != nil {
				t.Fatal(err)
			}
			if current.Role == model.FileRoleManaged {
				if current.Size != 10 || current.Hash != fmt.Sprintf("%x", sha256.Sum256([]byte(ranged.data))) {
					t.Fatal("archived partial bytes", current)
				}
				break
			}
			select {
			case <-rangeDeadline.C:
				t.Fatal("Range did not archive the complete file")
			case <-tick.C:
			}
		}
	})
}

func TestCacheCapacityEvictsLeastRecentlyUsed(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s, _ := recordService(t, store)
		owner := base.NewChannelID()
		var rows []model.File
		for i, age := range []time.Duration{48 * time.Hour, 24 * time.Hour, time.Minute} {
			row := model.File{ID: base.NewFileID(), Role: model.FileRoleKnown, ChannelID: owner, CachePath: fmt.Sprintf("sample-%d.mp4", i), CacheSize: 4, CacheUsedAt: time.Now().Add(-age)}
			if err := os.WriteFile(filepath.Join(s.cacheDir, row.CachePath), []byte("data"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := store.CreateFile(t.Context(), &row); err != nil {
				t.Fatal(err)
			}
			rows = append(rows, row)
		}
		if err := s.SweepCache(t.Context(), 8, 30*24*time.Hour); err != nil {
			t.Fatal(err)
		}
		for i, row := range rows {
			current, err := store.File(t.Context(), row.ID)
			if err != nil || current.ChannelID != owner {
				t.Fatal(current, err)
			}
			if (current.CachePath == "") != (i == 0) {
				t.Fatalf("LRU eviction %d: %+v", i, current)
			}
		}
	})
}

func TestNegativeLookupExpires(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := &Service{}
		if s.missing("file", false) {
			t.Fatal("unseen ID cached")
		}
		s.missing("file", true)
		if !s.missing("file", false) {
			t.Fatal("negative lookup forgotten early")
		}
		time.Sleep(30 * time.Second)
		if s.missing("file", false) {
			t.Fatal("expired negative lookup retained")
		}
	})
}

// TestLocalWriteTargetOnlyPassesThrough inspects the directory mid-transfer because a failed archive could remove its files during cleanup.
func TestLocalWriteTargetOnlyPassesThrough(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s, channels := recordService(t, store)
		dir := t.TempDir()
		objects, err := storage.NewService(baseconf.StorageConfig{Items: []baseconf.StorageItem{{ID: "disk", Type: "local", Config: map[string]any{"base_path": dir}}}})
		if err != nil {
			t.Fatal(err)
		}
		s.storage = objects
		source := &recordSource{id: string(base.NewFileID()), data: strings.Repeat("12345678", 128<<10)}
		wire := channeltest.Connect(t, channels, source, nil)
		raw := "media://" + source.id
		row, err := sourceLookup(t, s, channels, raw)
		if err != nil {
			t.Fatal(err)
		}
		ref, _ := mediaref.Parse(raw)
		for range 2 {
			response, err := s.ReadChannel(t.Context(), row, "GET", ref, nil)
			if err != nil {
				t.Fatal(err)
			}
			prefix := make([]byte, 128<<10)
			if _, err := io.ReadFull(response.Body, prefix); err != nil {
				response.Body.Close()
				t.Fatal(err)
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				response.Body.Close()
				t.Fatal(err)
			}
			if len(entries) != 0 {
				response.Body.Close()
				t.Fatalf("local passthrough wrote a disk file during read: %v", entries)
			}
			data, err := io.ReadAll(response.Body)
			data = append(prefix, data...)
			response.Body.Close()
			if err != nil || string(data) != source.data {
				t.Fatal(string(data), err)
			}
		}
		if err := wire.Close(); err != nil {
			t.Fatal(err)
		}
		if response, err := s.ReadChannel(t.Context(), row, "GET", ref, nil); !errors.Is(err, errors.ErrUnavailable) {
			if response != nil {
				response.Body.Close()
			}
			t.Fatal("offline source remained readable without a copy", err)
		}
		channeltest.Connect(t, channels, source, nil)
		recovered, err := s.ReadChannel(t.Context(), row, "GET", ref, nil)
		if err != nil {
			t.Fatal(err)
		}
		recovered.Body.Close()
		exists, err := s.storage.GetBackend("").Exist(t.Context(), row.ObjectID())
		if err != nil || exists {
			t.Fatal("ordinary read wrote local object", exists, err)
		}
		current, err := store.File(t.Context(), row.ID)
		if err != nil || current.Role != model.FileRoleKnown || current.CachePath != "" {
			t.Fatal(current, err)
		}
	})
}

// TestReadChannelDisconnectBeforeResponse holds the source's headers so the disconnect occurs after client selection but before the response.
func TestReadChannelDisconnectBeforeResponse(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s, channels := recordService(t, store)
		source := &recordSource{id: string(base.NewFileID()), data: "synthetic file", entered: make(chan struct{}, 1), resume: make(chan struct{})}
		wire := channeltest.Connect(t, channels, source, nil)
		raw := "media://" + source.id
		row, err := s.Lookup(t.Context(), raw, "")
		if err != nil {
			t.Fatal(err)
		}
		ref, err := mediaref.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		response, err := s.ReadChannel(t.Context(), row, http.MethodHead, ref, nil)
		if err != nil {
			t.Fatal("connected source is unreadable", err)
		}
		response.Body.Close()
		result := make(chan error, 1)
		go func() {
			response, err := s.ReadChannel(t.Context(), row, http.MethodGet, ref, nil)
			if response != nil {
				response.Body.Close()
			}
			result <- err
		}()
		select {
		case <-source.entered:
		case <-t.Context().Done():
			t.Fatal(t.Context().Err())
		}
		if err := wire.Close(); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-result:
			if !errors.Is(err, errors.ErrUnavailable) || errors.Describe(err).Kind != errors.Unavailable {
				t.Fatal("disconnected source did not return unavailable", err)
			}
		case <-t.Context().Done():
			t.Fatal(t.Context().Err())
		}
	})
}

func TestFailedDiscoveryIsNotNegativeCached(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s, channels := recordService(t, store)
		source := &recordSource{id: string(base.NewFileID()), data: "available after transient failure"}
		source.failed.Store(true)
		channeltest.Connect(t, channels, source, nil)
		raw := "media://" + source.id
		if _, err := s.Lookup(t.Context(), raw, ""); !errors.Is(err, errors.ErrUnavailable) {
			t.Fatal("lookup failure became absence", err)
		}
		source.failed.Store(false)
		if row, err := s.Lookup(t.Context(), raw, ""); err != nil || row.ChannelID == "" {
			t.Fatal("failed query entered negative cache", row, err)
		}
	})
}

func TestArchiveRejectsCorruptStoredObject(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s, channels := unstartedRecordService(t, store)
		var mu sync.Mutex
		var object, uploaded []byte
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			switch r.Method {
			case "PUT":
				data, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					w.WriteHeader(500)
					return
				}
				uploaded = data
				object = bytes.Repeat([]byte("X"), len(data))
			case "HEAD", "GET":
				w.Header().Set("Content-Length", fmt.Sprint(len(object)))
				if r.Method == "GET" {
					w.Write(object)
				}
			case "DELETE":
				object = nil
			default:
				w.WriteHeader(405)
			}
		}))
		defer server.Close()
		st, err := storage.NewService(baseconf.StorageConfig{Items: []baseconf.StorageItem{{ID: "object", Type: "s3", Config: map[string]any{"bucket_name": "test", "region": "test", "endpoint": server.URL, "access_key": "synthetic", "secret_key": "synthetic", "use_path_style": true}}}})
		if err != nil {
			t.Fatal(err)
		}
		s.storage = st
		source := &recordSource{id: string(base.NewFileID()), data: "source bytes"}
		channeltest.Connect(t, channels, source, nil)
		raw := "media://" + source.id
		row, err := sourceLookup(t, s, channels, raw)
		if err != nil {
			t.Fatal(err)
		}
		ref, _ := mediaref.Parse(raw)
		response, err := s.ReadChannel(t.Context(), row, "GET", ref, nil)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(response.Body)
		response.Body.Close()
		s.wg.Wait()
		if err != nil || string(data) != source.data {
			t.Fatal("source response corrupted", string(data), err)
		}
		current, err := store.File(t.Context(), row.ID)
		if err != nil {
			t.Fatal(err)
		}
		if current.Role != model.FileRoleKnown || current.ChannelID != row.ChannelID {
			t.Fatalf("corrupt stored object became managed: role=%s", current.Role)
		}
		mu.Lock()
		defer mu.Unlock()
		if string(uploaded) != source.data {
			t.Fatalf("object store did not accept source upload: %q", uploaded)
		}
		if len(object) != 0 {
			t.Fatal("corrupt archived object was retained")
		}
	})
}

// caseAliasedDir reports whether the temporary file system treats cache and CACHE as the same directory.
func caseAliasedDir(t *testing.T) bool {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "cache"), 0o755); err != nil {
		t.Fatal(err)
	}
	original, err := os.Stat(filepath.Join(dir, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	alias, err := os.Stat(filepath.Join(dir, "CACHE"))
	return err == nil && os.SameFile(original, alias)
}
