package view_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/pluginview"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/internal/morning/service/view"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/mediaref"
)

type stubChannelEntry struct {
	online       bool
	manifest     *model.ChannelUIManifest
	files        map[string][]byte
	contentTypes map[string]string
	onOpen       func(context.Context) error
	opens        atomic.Int32
}

type stubChannels struct {
	mu      sync.Mutex
	entries map[base.ChannelID]*stubChannelEntry
}

func newStubChannels() *stubChannels {
	return &stubChannels{entries: map[base.ChannelID]*stubChannelEntry{}}
}

func (s *stubChannels) put(id base.ChannelID, entry *stubChannelEntry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.entries[id] = entry
}

func (s *stubChannels) setOnline(id base.ChannelID, online bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if entry := s.entries[id]; entry != nil {
		entry.online = online
	}
}

func (s *stubChannels) UIManifest(_ context.Context, id base.ChannelID, _ bool) (*model.ChannelUIManifest, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry := s.entries[id]
	if entry == nil {
		return nil, errors.ErrNotFound
	}
	return entry.manifest, nil
}

func (s *stubChannels) OpenFile(ctx context.Context, id base.ChannelID, ref mediaref.Reference) (*http.Response, error) {
	s.mu.Lock()
	entry := s.entries[id]
	if entry == nil {
		s.mu.Unlock()
		return nil, errors.ErrNotFound
	}
	entry.opens.Add(1)
	if !entry.online {
		s.mu.Unlock()
		return nil, errors.ErrUnavailable.New("Channel is offline.")
	}
	data, ok := entry.files[ref.FileID]
	contentType := entry.contentTypes[ref.FileID]
	onOpen := entry.onOpen
	s.mu.Unlock()
	if onOpen != nil {
		if err := onOpen(ctx); err != nil {
			return nil, err
		}
	}
	if !ok {
		return nil, errors.ErrNotFound
	}
	if contentType == "" {
		contentType = http.DetectContentType(data)
	}
	return &http.Response{
		StatusCode:    http.StatusOK,
		Body:          io.NopCloser(bytes.NewReader(data)),
		ContentLength: int64(len(data)),
		Header:        http.Header{"Content-Type": {contentType}},
	}, nil
}

func shaOf(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func readerCtx(ctx context.Context, ids ...base.ChannelID) context.Context {
	perms := make([]base.ChannelPermission, 0, len(ids))
	for _, id := range ids {
		perms = append(perms, base.ChannelPermission{ChannelID: string(id), ReadOnly: true})
	}
	return auth.WithPrincipal(ctx, &auth.Principal{Kind: auth.APIKey, Subject: "view-test", APIKeyID: "view-test", ChannelPermissions: perms})
}

func TestPerChannelFileRoutingMultiAccountSwitchAndIsolation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		chA := base.NewChannelID()
		chB := base.NewChannelID()
		sharedFileID := base.NewFileID()
		sharedRef := "media://" + string(sharedFileID) + "/index.html"
		privateFileID := base.NewFileID()
		privateRef := "media://" + string(privateFileID) + "/secret.txt"
		doc := []byte(`<!doctype html><html><head><title>Shared UI</title></head><body><p>Hello</p></body></html>`)
		sha := shaOf(doc)
		manifest := &model.ChannelUIManifest{
			UI: &model.ChannelCustomUI{Document: sharedRef, SHA256: sha, Bridge: 1},
		}

		stub := newStubChannels()
		entryA := &stubChannelEntry{online: true, manifest: manifest, files: map[string][]byte{string(sharedFileID): doc}}
		entryB := &stubChannelEntry{online: true, manifest: manifest, files: map[string][]byte{string(sharedFileID): doc, string(privateFileID): []byte("only-b")}}
		stub.put(chA, entryA)
		stub.put(chB, entryB)

		svc := view.New(store, stub, "")
		ctx := readerCtx(t.Context(), chA, chB)
		gotA, err := svc.ChannelDocument(ctx, chA, sha)
		if err != nil {
			t.Fatalf("chA initial load: %v", err)
		}
		var bufA bytes.Buffer
		if _, err := gotA.WriteResponse(&bufA, "", ""); err != nil {
			t.Fatal(err)
		}
		htmlA := bufA.Bytes()
		if !strings.Contains(string(htmlA), "<p>Hello</p>") {
			t.Fatalf("chA initial load missing body: %s", htmlA)
		}
		if entryA.opens.Load() != 1 || entryB.opens.Load() != 0 {
			t.Fatalf("unexpected open counts after chA load: A=%d B=%d", entryA.opens.Load(), entryB.opens.Load())
		}

		stub.setOnline(chA, false)
		svcB := view.New(store, stub, "")
		gotB, err := svcB.ChannelDocument(ctx, chB, sha)
		if err != nil {
			t.Fatalf("chB load after chA went offline: %v", err)
		}
		var bufB bytes.Buffer
		if _, err := gotB.WriteResponse(&bufB, "", ""); err != nil {
			t.Fatal(err)
		}
		htmlB := bufB.Bytes()
		if !strings.Contains(string(htmlB), "<p>Hello</p>") {
			t.Fatalf("chB load missing body: %s", htmlB)
		}
		if entryA.opens.Load() != 1 || entryB.opens.Load() != 1 {
			t.Fatalf("chB load must route directly to chB without touching offline chA: A=%d B=%d", entryA.opens.Load(), entryB.opens.Load())
		}

		if _, err := svc.ChannelFile(ctx, chA, privateRef, ""); !errors.Is(err, errors.ErrUnavailable) && !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("chA must not read a file held only by chB: %v", err)
		}
		stub.setOnline(chA, true)
		if _, err := svc.ChannelFile(ctx, chA, privateRef, ""); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("online chA must not read chB private file: %v", err)
		}
		if _, err := svc.ChannelFile(ctx, chB, "media://not-a-valid-uuid", ""); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("invalid media ref must return ErrInvalidArgument: %v", err)
		}
	})
}

func TestChannelFileReadsOfflineUnregisteredBackupMedia(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		chSvc, err := channel.New(2, channel.ToolConfig{Timeout: time.Second}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := chSvc.Close(); err != nil {
				t.Error(err)
			}
		})
		home := t.TempDir()
		if err := chSvc.StartBackups(t.Context(), home, nil); err != nil {
			t.Fatal(err)
		}
		row, err := store.EnsureChannel(t.Context(), "test", "offline-view-backup")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := chSvc.UpdateMessageBackup(t.Context(), row.ID, true); err != nil {
			t.Fatal(err)
		}
		if _, err := chSvc.UpdateMessageBackup(t.Context(), row.ID, false); err != nil {
			t.Fatal(err)
		}
		backupCfg := database.DefaultConfig(database.SQLite)
		backupCfg.SQLite.Path = filepath.Join(home, "backup", string(row.ID), "db", "backup.db")
		handle, err := database.Open(t.Context(), backupCfg, zerolog.Nop())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = handle.Close() })
		fileID := base.NewFileID()
		ref, err := mediaref.Parse("media://" + string(fileID))
		if err != nil {
			t.Fatal(err)
		}
		payload := []byte("offline-backup-image-bytes")
		entry := model.BackupFile{SourceID: string(fileID), URL: ref.String(), Path: "files/offline-media", MIMEType: "application/octet-stream", Size: int64(len(payload)), Downloaded: true}
		if err := handle.Write().Create(&entry).Error; err != nil {
			t.Fatal(err)
		}
		diskPath := filepath.Join(home, "backup", string(row.ID), entry.Path)
		if err := os.MkdirAll(filepath.Dir(diskPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(diskPath, payload, 0o644); err != nil {
			t.Fatal(err)
		}

		svc := view.New(store, chSvc, "")
		ctx := readerCtx(t.Context(), row.ID)
		file, err := svc.ChannelFile(ctx, row.ID, ref.String(), "")
		if err != nil {
			t.Fatalf("offline backup media read failed: %v", err)
		}
		defer file.Body.Close()
		got, err := io.ReadAll(file.Body)
		if err != nil || !bytes.Equal(got, payload) {
			t.Fatalf("offline backup media content mismatch: %q %v", got, err)
		}
	})
}

func TestDiskCacheOfflineReloadTamperRejectionAndStartupPruning(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		row, err := store.EnsureChannel(t.Context(), "test", "cached-view")
		if err != nil {
			t.Fatal(err)
		}
		docFileID := base.NewFileID()
		assetFileID := base.NewFileID()
		docRef := "media://" + string(docFileID) + "/index.html"
		assetRef := "media://" + string(assetFileID) + "/engine.wasm"
		rawDoc := []byte(`<!doctype html><html><head><title>Cached</title></head><body><p>Offline ready</p></body></html>`)
		rawAsset := []byte("\x00asm\x01\x00\x00\x00asset")
		docSHA := shaOf(rawDoc)
		assetSHA := shaOf(rawAsset)
		manifest := &model.ChannelUIManifest{
			UI: &model.ChannelCustomUI{
				Document: docRef,
				SHA256:   docSHA,
				Bridge:   1,
				Assets: map[string]model.ChannelUIAsset{
					"engine.wasm": {Ref: assetRef, SHA256: assetSHA},
				},
			},
		}
		if err := store.SetChannelUIManifest(t.Context(), row.ID, manifest); err != nil {
			t.Fatal(err)
		}

		stub := newStubChannels()
		entry := &stubChannelEntry{
			online:   true,
			manifest: manifest,
			files: map[string][]byte{
				string(docFileID):   rawDoc,
				string(assetFileID): rawAsset,
			},
		}
		stub.put(row.ID, entry)

		cacheDir := filepath.Join(t.TempDir(), "cache", "views")
		ctx := readerCtx(t.Context(), row.ID)
		svc1 := view.New(store, stub, cacheDir)

		if _, err := svc1.ChannelDocument(ctx, row.ID, docSHA); err != nil {
			t.Fatalf("online document load: %v", err)
		}
		assetResp, err := svc1.ChannelFile(ctx, row.ID, assetRef, assetSHA)
		if err != nil {
			t.Fatalf("online asset load: %v", err)
		}
		_ = assetResp.Body.Close()

		dirInfo, err := os.Stat(cacheDir)
		if err != nil {
			t.Fatalf("cache dir stat: %v", err)
		}
		if dirInfo.Mode().Perm()&0o755 != 0o755 {
			t.Fatalf("cache dir mode = %o, want 0755-readable", dirInfo.Mode().Perm())
		}
		docCachePath := filepath.Join(cacheDir, docSHA)
		assetCachePath := filepath.Join(cacheDir, assetSHA)
		for _, p := range []string{docCachePath, assetCachePath} {
			info, err := os.Stat(p)
			if err != nil {
				t.Fatalf("cache file missing %s: %v", p, err)
			}
			if info.Mode().Perm() != 0o644 {
				t.Fatalf("cache file %s mode = %o, want 0644", p, info.Mode().Perm())
			}
		}
		cachedRaw, err := os.ReadFile(docCachePath)
		if err != nil || !bytes.Equal(cachedRaw, rawDoc) || strings.Contains(string(cachedRaw), "data-morning-base") {
			t.Fatalf("disk cache must store raw unhosted document bytes, got %q err=%v", cachedRaw, err)
		}

		stub.setOnline(row.ID, false)
		opensBeforeRestart := entry.opens.Load()
		svc2 := view.New(store, stub, cacheDir)

		reloadedDoc, err := svc2.ChannelDocument(ctx, row.ID, docSHA)
		if err != nil {
			t.Fatalf("offline restart document load failed: %v", err)
		}
		var reloadedBuf bytes.Buffer
		if _, err := reloadedDoc.WriteResponse(&reloadedBuf, "", ""); err != nil {
			t.Fatal(err)
		}
		reloadedHTML := reloadedBuf.Bytes()
		if !strings.Contains(string(reloadedHTML), "<p>Offline ready</p>") || !strings.Contains(string(reloadedHTML), `data-morning-base="1"`) {
			t.Fatalf("offline restart did not run PrepareDocument fresh: %s", reloadedHTML)
		}
		reloadedAsset, err := svc2.ChannelFile(ctx, row.ID, assetRef, assetSHA)
		if err != nil {
			t.Fatalf("offline restart asset load failed: %v", err)
		}
		assetBytes, _ := io.ReadAll(reloadedAsset.Body)
		_ = reloadedAsset.Body.Close()
		if !bytes.Equal(assetBytes, rawAsset) {
			t.Fatalf("offline restart asset mismatch: %q", assetBytes)
		}
		if entry.opens.Load() != opensBeforeRestart {
			t.Fatalf("offline disk cache hit must not call Channel OpenFile: before=%d after=%d", opensBeforeRestart, entry.opens.Load())
		}

		tampered := append([]byte(nil), rawDoc...)
		tampered[len(tampered)-1] ^= 0xff
		if err := os.WriteFile(docCachePath, tampered, 0o644); err != nil {
			t.Fatal(err)
		}
		svc3 := view.New(store, stub, cacheDir)
		if got, err := svc3.ChannelDocument(ctx, row.ID, docSHA); err == nil {
			var tamperedBuf bytes.Buffer
			_, _ = got.WriteResponse(&tamperedBuf, "", "")
			tamperedHTML := tamperedBuf.Bytes()
			t.Fatalf("tampered disk cache entry must be rejected, got: %s", tamperedHTML)
		}
		if _, err := os.Stat(docCachePath); !os.IsNotExist(err) {
			t.Fatalf("corrupt cache file was not removed: %v", err)
		}

		if err := os.WriteFile(docCachePath, rawDoc, 0o644); err != nil {
			t.Fatal(err)
		}
		orphanPath := filepath.Join(cacheDir, strings.Repeat("f", 64))
		tmpPath := filepath.Join(cacheDir, ".tmp-leftover")
		if err := os.WriteFile(orphanPath, []byte("orphan"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(tmpPath, []byte("tmp"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := svc3.PruneCache(t.Context()); err != nil {
			t.Fatalf("PruneCache failed: %v", err)
		}
		for _, shouldKeep := range []string{docCachePath, assetCachePath} {
			if _, err := os.Stat(shouldKeep); err != nil {
				t.Fatalf("PruneCache deleted referenced file %s: %v", shouldKeep, err)
			}
		}
		for _, shouldDelete := range []string{orphanPath, tmpPath} {
			if _, err := os.Stat(shouldDelete); !os.IsNotExist(err) {
				t.Fatalf("PruneCache kept unreferenced/temp file %s: %v", shouldDelete, err)
			}
		}
	})
}

func TestChannelFileContentTypeStableAcrossCache(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		row, err := store.EnsureChannel(t.Context(), "test", "svg-cached-view")
		if err != nil {
			t.Fatal(err)
		}
		svgFileID := base.NewFileID()
		svgRef := "media://" + string(svgFileID) + "/icon.svg"
		svgBytes := []byte(`<?xml version="1.0" encoding="UTF-8"?><svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16"><circle cx="8" cy="8" r="6"/></svg>`)
		svgSHA := shaOf(svgBytes)
		docFileID := base.NewFileID()
		docRef := "media://" + string(docFileID) + "/index.html"
		docBytes := []byte(`<!doctype html><html><body><p>SVG host</p></body></html>`)
		docSHA := shaOf(docBytes)

		manifest := &model.ChannelUIManifest{
			UI: &model.ChannelCustomUI{
				Document: docRef,
				SHA256:   docSHA,
				Bridge:   1,
				Assets: map[string]model.ChannelUIAsset{
					"icon.svg": {Ref: svgRef, SHA256: svgSHA},
				},
			},
		}
		if err := store.SetChannelUIManifest(t.Context(), row.ID, manifest); err != nil {
			t.Fatal(err)
		}

		stub := newStubChannels()
		entry := &stubChannelEntry{
			online:   true,
			manifest: manifest,
			files: map[string][]byte{
				string(docFileID): docBytes,
				string(svgFileID): svgBytes,
			},
			contentTypes: map[string]string{
				string(svgFileID): "image/svg+xml",
			},
		}
		stub.put(row.ID, entry)

		cacheDir := filepath.Join(t.TempDir(), "cache", "views")
		ctx := readerCtx(t.Context(), row.ID)

		missSvc := view.New(store, stub, cacheDir)
		missResp, err := missSvc.ChannelFile(ctx, row.ID, svgRef, svgSHA)
		if err != nil {
			t.Fatalf("cache miss ChannelFile: %v", err)
		}
		missData, _ := io.ReadAll(missResp.Body)
		_ = missResp.Body.Close()
		if !bytes.Equal(missData, svgBytes) {
			t.Fatalf("cache miss bytes mismatch")
		}
		if missResp.ContentType != "image/svg+xml" {
			t.Fatalf("cache miss ContentType = %q, want %q", missResp.ContentType, "image/svg+xml")
		}

		stub.setOnline(row.ID, false)
		hitSvc := view.New(store, stub, cacheDir)
		hitResp, err := hitSvc.ChannelFile(ctx, row.ID, svgRef, svgSHA)
		if err != nil {
			t.Fatalf("cache hit ChannelFile: %v", err)
		}
		hitData, _ := io.ReadAll(hitResp.Body)
		_ = hitResp.Body.Close()
		if !bytes.Equal(hitData, svgBytes) {
			t.Fatalf("cache hit bytes mismatch")
		}
		if hitResp.ContentType != missResp.ContentType {
			t.Fatalf("cache hit ContentType = %q, want %q (same as miss)", hitResp.ContentType, missResp.ContentType)
		}

		orphanType := filepath.Join(cacheDir, strings.Repeat("e", 64)+".type")
		if err := os.WriteFile(orphanType, []byte("image/svg+xml"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := hitSvc.PruneCache(t.Context()); err != nil {
			t.Fatalf("PruneCache: %v", err)
		}
		if _, err := os.Stat(filepath.Join(cacheDir, svgSHA+".type")); err != nil {
			t.Fatalf("PruneCache deleted referenced .type file: %v", err)
		}
		if _, err := os.Stat(orphanType); !os.IsNotExist(err) {
			t.Fatalf("PruneCache kept orphan .type file: %v", err)
		}

		oversizedType := strings.Repeat("a", 600)
		if err := os.WriteFile(filepath.Join(cacheDir, svgSHA+".type"), []byte(oversizedType), 0o644); err != nil {
			t.Fatal(err)
		}
		stub.setOnline(row.ID, true)
		opensBeforeOversized := entry.opens.Load()
		reloaded, err := hitSvc.ChannelFile(ctx, row.ID, svgRef, svgSHA)
		if err != nil {
			t.Fatalf("oversized .type fallback ChannelFile: %v", err)
		}
		_ = reloaded.Body.Close()
		if reloaded.ContentType != "image/svg+xml" {
			t.Fatalf("oversized .type ContentType = %q, want %q", reloaded.ContentType, "image/svg+xml")
		}
		if entry.opens.Load() != opensBeforeOversized+1 {
			t.Fatalf("oversized .type sidecar must trigger cache miss and upstream reload: before=%d after=%d", opensBeforeOversized, entry.opens.Load())
		}
	})
}

func TestChannelDocumentSingleflightConcurrentColdLoad(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		chID := base.NewChannelID()
		docFileID := base.NewFileID()
		docRef := "media://" + string(docFileID) + "/index.html"
		rawDoc := []byte(`<!doctype html><html><head><title>Concurrent</title></head><body><p>Once</p></body></html>`)
		docSHA := shaOf(rawDoc)
		manifest := &model.ChannelUIManifest{
			UI: &model.ChannelCustomUI{Document: docRef, SHA256: docSHA, Bridge: 1},
		}

		started := make(chan struct{}, 1)
		release := make(chan struct{})
		stub := newStubChannels()
		entry := &stubChannelEntry{
			online:   true,
			manifest: manifest,
			files:    map[string][]byte{string(docFileID): rawDoc},
			onOpen: func(context.Context) error {
				select {
				case started <- struct{}{}:
				default:
				}
				<-release
				return nil
			},
		}
		stub.put(chID, entry)

		svc := view.New(store, stub, filepath.Join(t.TempDir(), "cache", "views"))
		ctx := readerCtx(t.Context(), chID)

		const callers = 6
		results := make([]*pluginview.PreparedDocument, callers)
		errs := make([]error, callers)
		var wg sync.WaitGroup
		wg.Add(callers)
		for i := range callers {
			go func(idx int) {
				defer wg.Done()
				results[idx], errs[idx] = svc.ChannelDocument(ctx, chID, docSHA)
			}(i)
		}
		<-started
		time.Sleep(40 * time.Millisecond)
		close(release)
		wg.Wait()

		for i := range callers {
			if errs[i] != nil {
				t.Fatalf("caller %d failed: %v", i, errs[i])
			}
			var bodyBuf bytes.Buffer
			if _, err := results[i].WriteResponse(&bodyBuf, "", ""); err != nil {
				t.Fatalf("caller %d write failed: %v", i, err)
			}
			body := bodyBuf.Bytes()
			if !strings.Contains(string(body), "<p>Once</p>") {
				t.Fatalf("caller %d unexpected HTML: %s", i, body)
			}
		}
		if got := entry.opens.Load(); got != 1 {
			t.Fatalf("concurrent cold loads called OpenFile %d times, want 1", got)
		}
	})
}

func TestSingleflightCancellationAndRetry(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		chID := base.NewChannelID()
		assetA := base.NewFileID()
		assetB := base.NewFileID()
		assetC := base.NewFileID()
		bytesA := []byte("asset-follower-cancel")
		bytesB := []byte("asset-leader-cancel")
		bytesC := []byte("asset-retry-after-error")
		shaA, shaB, shaC := shaOf(bytesA), shaOf(bytesB), shaOf(bytesC)
		refA := "media://" + string(assetA) + "/a.bin"
		refB := "media://" + string(assetB) + "/b.bin"
		refC := "media://" + string(assetC) + "/c.bin"

		docFileID := base.NewFileID()
		docBytes := []byte(`<!doctype html><html><body><p>sf</p></body></html>`)
		manifest := &model.ChannelUIManifest{
			UI: &model.ChannelCustomUI{
				Document: "media://" + string(docFileID) + "/index.html",
				SHA256:   shaOf(docBytes),
				Bridge:   1,
				Assets: map[string]model.ChannelUIAsset{
					"a.bin": {Ref: refA, SHA256: shaA},
					"b.bin": {Ref: refB, SHA256: shaB},
					"c.bin": {Ref: refC, SHA256: shaC},
				},
			},
		}

		stub := newStubChannels()
		started := make(chan struct{}, 4)
		release := make(chan struct{})
		var failNext atomic.Bool
		var openCtxCanceled atomic.Bool
		entry := &stubChannelEntry{
			online:   true,
			manifest: manifest,
			files: map[string][]byte{
				string(docFileID): docBytes,
				string(assetA):    bytesA,
				string(assetB):    bytesB,
				string(assetC):    bytesC,
			},
			onOpen: func(ctx context.Context) error {
				if failNext.Swap(false) {
					return errors.ErrUnavailable.New("transient upstream error")
				}
				started <- struct{}{}
				select {
				case <-release:
					return nil
				case <-ctx.Done():
					openCtxCanceled.Store(true)
					return ctx.Err()
				}
			},
		}
		stub.put(chID, entry)

		svc := view.New(store, stub, filepath.Join(t.TempDir(), "cache", "views"))
		baseCtx := readerCtx(t.Context(), chID)

		leaderDone := make(chan error, 1)
		go func() {
			f, err := svc.ChannelFile(baseCtx, chID, refA, shaA)
			if err == nil {
				_ = f.Body.Close()
			}
			leaderDone <- err
		}()
		<-started

		followerCtx, cancelFollower := context.WithCancel(baseCtx)
		followerDone := make(chan error, 1)
		go func() {
			f, err := svc.ChannelFile(followerCtx, chID, refA, shaA)
			if err == nil {
				_ = f.Body.Close()
			}
			followerDone <- err
		}()
		time.Sleep(20 * time.Millisecond)
		cancelFollower()

		select {
		case err := <-followerDone:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("follower cancel err = %v, want context.Canceled", err)
			}
		case <-time.After(time.Second):
			close(release)
			t.Fatal("canceled follower blocked waiting for leader")
		}

		close(release)
		if err := <-leaderDone; err != nil {
			t.Fatalf("leader failed after follower cancel: %v", err)
		}
		if got := entry.opens.Load(); got != 1 {
			t.Fatalf("follower cancel scenario opens = %d, want 1", got)
		}

		release = make(chan struct{})
		leaderCtx, cancelLeader := context.WithCancel(baseCtx)
		leaderDone = make(chan error, 1)
		go func() {
			f, err := svc.ChannelFile(leaderCtx, chID, refB, shaB)
			if err == nil {
				_ = f.Body.Close()
			}
			leaderDone <- err
		}()
		<-started

		followerBResult := make(chan []byte, 1)
		followerBErr := make(chan error, 1)
		go func() {
			f, err := svc.ChannelFile(baseCtx, chID, refB, shaB)
			if err != nil {
				followerBErr <- err
				return
			}
			got, _ := io.ReadAll(f.Body)
			_ = f.Body.Close()
			followerBResult <- got
		}()
		time.Sleep(20 * time.Millisecond)
		cancelLeader()

		select {
		case err := <-leaderDone:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("leader cancel err = %v, want context.Canceled", err)
			}
		case <-time.After(time.Second):
			close(release)
			t.Fatal("canceled leader did not return promptly")
		}

		close(release)
		select {
		case err := <-followerBErr:
			t.Fatalf("live follower failed after leader canceled: %v", err)
		case got := <-followerBResult:
			if !bytes.Equal(got, bytesB) {
				t.Fatalf("live follower got %q, want %q", got, bytesB)
			}
		case <-time.After(time.Second):
			t.Fatal("live follower timed out after leader canceled")
		}
		if openCtxCanceled.Load() {
			t.Fatal("leader cancellation poisoned shared singleflight OpenFile context")
		}
		if got := entry.opens.Load(); got != 2 {
			t.Fatalf("leader cancel scenario total opens = %d, want 2", got)
		}

		release = make(chan struct{})
		close(release)
		failNext.Store(true)
		if _, err := svc.ChannelFile(baseCtx, chID, refC, shaC); !errors.Is(err, errors.ErrUnavailable) {
			t.Fatalf("first failing call err = %v, want ErrUnavailable", err)
		}
		retryResp, err := svc.ChannelFile(baseCtx, chID, refC, shaC)
		if err != nil {
			t.Fatalf("retry after error failed: %v", err)
		}
		retryBytes, _ := io.ReadAll(retryResp.Body)
		_ = retryResp.Body.Close()
		if !bytes.Equal(retryBytes, bytesC) {
			t.Fatalf("retry bytes = %q, want %q", retryBytes, bytesC)
		}
		if got := entry.opens.Load(); got != 4 {
			t.Fatalf("retry scenario total opens = %d, want 4", got)
		}
	})
}

func TestChannelDocumentMultiFileBundleAndDoubleVerification(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		chID := base.NewChannelID()
		entryID := base.NewFileID()
		jsID := base.NewFileID()
		cssID := base.NewFileID()

		entryHTML := []byte(`<!doctype html><html><head><link rel="stylesheet" href="./assets/app.css"></head><body><div id="root"></div><script type="module" src="./assets/app.js"></script></body></html>`)
		appJS := []byte(`export const label = "bundled-channel-ok"; document.getElementById("root").textContent = label;`)
		appCSS := []byte(`.bundle-marker { color: rgb(1, 2, 3); }`)

		snapshot := pluginview.Snapshot{
			Entry: model.ChannelBundleEntry,
			Files: map[string][]byte{
				model.ChannelBundleEntry: entryHTML,
				"assets/app.js":          appJS,
				"assets/app.css":         appCSS,
			},
		}
		bundleSHA := snapshot.Digest()

		manifest := &model.ChannelUIManifest{
			UI: &model.ChannelCustomUI{
				Document:     "media://" + string(entryID) + "/index.html",
				SHA256:       shaOf(entryHTML),
				Bundle:       true,
				BundleSHA256: bundleSHA,
				Bridge:       1,
				Assets: map[string]model.ChannelUIAsset{
					"assets/app.js":  {Ref: "media://" + string(jsID) + "/app.js", SHA256: shaOf(appJS)},
					"assets/app.css": {Ref: "media://" + string(cssID) + "/app.css", SHA256: shaOf(appCSS)},
				},
				Capabilities: &model.ChannelUICapabilities{Media: true},
			},
		}

		stub := newStubChannels()
		entry := &stubChannelEntry{
			online:   true,
			manifest: manifest,
			files: map[string][]byte{
				string(entryID): entryHTML,
				string(jsID):    appJS,
				string(cssID):   appCSS,
			},
		}
		stub.put(chID, entry)

		svc := view.New(store, stub, t.TempDir())
		ctx := readerCtx(t.Context(), chID)

		if _, err := svc.ChannelDocument(ctx, chID, shaOf(entryHTML)); !errors.Is(err, view.ErrViewChanged) {
			t.Fatalf("requesting entry sha256 on bundled view err = %v, want ErrViewChanged", err)
		}

		doc, err := svc.ChannelDocument(ctx, chID, bundleSHA)
		if err != nil {
			t.Fatalf("ChannelDocument(bundleSHA) failed: %v", err)
		}
		var out bytes.Buffer
		if _, err := doc.WriteResponse(&out, "", ""); err != nil {
			t.Fatal(err)
		}
		rendered := out.String()
		if !strings.Contains(rendered, "bundled-channel-ok") || !strings.Contains(rendered, ".bundle-marker") {
			t.Fatalf("bundled document did not inline JS/CSS assets: %s", rendered)
		}
		if entry.opens.Load() != 3 {
			t.Fatalf("opens = %d, want 3 (entry + 2 assets)", entry.opens.Load())
		}

		if _, err := svc.ChannelDocument(ctx, chID, bundleSHA); err != nil {
			t.Fatalf("cached ChannelDocument failed: %v", err)
		}
		if entry.opens.Load() != 3 {
			t.Fatalf("cached hit should not re-fetch files, opens = %d", entry.opens.Load())
		}

		badBundleSHA := strings.Repeat("e", 64)
		badManifest := &model.ChannelUIManifest{
			UI: &model.ChannelCustomUI{
				Document:     manifest.UI.Document,
				SHA256:       manifest.UI.SHA256,
				Bundle:       true,
				BundleSHA256: badBundleSHA,
				Bridge:       1,
				Assets:       manifest.UI.Assets,
			},
		}
		entry.manifest = badManifest
		if _, err := svc.ChannelDocument(ctx, chID, badBundleSHA); !errors.Is(err, view.ErrDigestMismatch) {
			t.Fatalf("mismatched bundleSHA256 err = %v, want ErrDigestMismatch", err)
		}
	})
}
