package http

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/storage"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/internal/morning/service/file"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

type rangeTestSource struct {
	account string
	mu      sync.RWMutex
	files   map[string]*rangeFixtureFile
	hits    atomic.Int64
	onHit   func(r *http.Request)
}

type rangeFixtureFile struct {
	data            []byte
	contentType     string
	etag            string
	lastModified    string
	cacheControl    string
	contentEncoding string
	redirectURL     string
	ignoreRange     bool
	delay           time.Duration
}

func (s *rangeTestSource) Info(context.Context) (model.Channel, error) {
	return model.Channel{ChannelType: "mock", AccountID: s.account}, nil
}

func (s *rangeTestSource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/files/")
	if dot := strings.IndexByte(id, '.'); dot >= 0 {
		id = id[:dot]
	}
	if slash := strings.IndexByte(id, '/'); slash >= 0 {
		id = id[:slash]
	}
	s.mu.RLock()
	entry := s.files[id]
	var snapshot rangeFixtureFile
	if entry != nil {
		snapshot = *entry
	}
	s.mu.RUnlock()
	if entry == nil {
		http.NotFound(w, r)
		return
	}
	s.hits.Add(1)
	if s.onHit != nil {
		s.onHit(r)
	}
	if snapshot.delay > 0 {
		timer := time.NewTimer(snapshot.delay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-r.Context().Done():
			return
		}
	}
	if snapshot.redirectURL != "" {
		w.Header().Set("Location", snapshot.redirectURL)
		w.WriteHeader(http.StatusFound)
		return
	}
	if snapshot.contentType != "" {
		w.Header().Set("Content-Type", snapshot.contentType)
	}
	if snapshot.etag != "" {
		w.Header().Set("ETag", snapshot.etag)
	}
	if snapshot.lastModified != "" {
		w.Header().Set("Last-Modified", snapshot.lastModified)
	}
	if snapshot.cacheControl != "" {
		w.Header().Set("Cache-Control", snapshot.cacheControl)
	}
	if snapshot.contentEncoding != "" {
		w.Header().Set("Content-Encoding", snapshot.contentEncoding)
	}
	if snapshot.ignoreRange {
		w.Header().Set("Content-Length", strconv.Itoa(len(snapshot.data)))
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(snapshot.data)
		}
		return
	}
	if snapshot.etag != "" && r.Header.Get("If-None-Match") == snapshot.etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(snapshot.data))
}

func makeSyntheticMP4(size int) []byte {
	data := make([]byte, size)
	for i := range data {
		data[i] = byte((i*31 + 17) & 0xff)
	}
	copy(data[0:16], []byte{0x00, 0x00, 0x00, 0x18, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm', 0x00, 0x00, 0x02, 0x00})
	if size >= 64 {
		copy(data[size-32:size-24], []byte{0x00, 0x00, 0x00, 0x20, 'm', 'o', 'o', 'v'})
	}
	return data
}

func newRangeTestEnv(t *testing.T, store *db.Store, sources ...*rangeTestSource) (*Service, *file.Service, []model.Channel) {
	t.Helper()
	channels, err := channel.New(8, channel.ToolConfig{Timeout: 5 * time.Second, TimeoutMax: 60 * time.Second, RetentionDays: 7, RetentionCount: 1000}, store, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = channels.Close() })
	s := testService(t, "morning_session")
	s.channels, s.callTimeout = channels, 5*time.Second
	objects, err := storage.NewService(baseconf.StorageConfig{Items: []baseconf.StorageItem{{ID: "local", Type: "local", Config: map[string]any{"base_path": t.TempDir()}}}})
	if err != nil {
		t.Fatal(err)
	}
	files := file.New(store, objects, nil, nil, "")
	if err := files.Initialize(t.Context(), t.TempDir()); err != nil {
		t.Fatal(err)
	}
	files.SetResolver(channels, "", 5*time.Second)
	s.files = files
	channels.SetHandler(s.engine)
	connected := make([]model.Channel, len(sources))
	for i, src := range sources {
		var info model.Channel
		channeltest.Connect(t, channels, src, func(_ context.Context, ch model.Channel) (model.Channel, error) {
			info = ch
			return ch, nil
		})
		connected[i] = info
	}
	return s, files, connected
}

func doRangeRequest(s *Service, ctx context.Context, method, path string, headers http.Header) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequestWithContext(ctx, method, path, nil)
	maps.Copy(r.Header, headers)
	s.Handler().ServeHTTP(w, r)
	return w
}

func TestPublicFileRangeReadAheadStorm(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		const totalSize = 1 << 20
		payload := makeSyntheticMP4(totalSize)
		fileID := base.NewFileID()
		src := &rangeTestSource{
			account: "night-video",
			files: map[string]*rangeFixtureFile{
				string(fileID): {
					data:        payload,
					contentType: "video/mp4",
					etag:        `"mp4-v1"`,
				},
			},
		}
		s, _, chs := newRangeTestEnv(t, store, src)
		if err := store.CreateFile(t.Context(), &model.File{
			ID:        fileID,
			Role:      model.FileRoleKnown,
			ChannelID: chs[0].ID,
			Size:      -1,
		}); err != nil {
			t.Fatal(err)
		}

		type byteWindow struct {
			start int
			end   int
		}
		windows := make([]byteWindow, 0, 369)
		windows = append(windows, byteWindow{0, 1})
		sizes := []int{2, 4, 8, 24, 64}
		offset := 0
		for i := range 199 {
			span := sizes[i%len(sizes)]
			if offset+span > 32<<10 {
				offset = (i * 13) % (16 << 10)
			}
			windows = append(windows, byteWindow{offset, offset + span - 1})
			offset += span
		}
		tailBase := totalSize - (32 << 10)
		tailOffset := tailBase
		for i := range 169 {
			span := sizes[i%len(sizes)]
			if tailOffset+span > totalSize {
				tailOffset = tailBase + ((i * 17) % (16 << 10))
			}
			windows = append(windows, byteWindow{tailOffset, tailOffset + span - 1})
			tailOffset += span
		}
		if len(windows) != 369 {
			t.Fatalf("windows = %d, want 369", len(windows))
		}

		path := "/files/" + string(fileID) + ".mp4"
		for i, win := range windows {
			rangeHeader := fmt.Sprintf("bytes=%d-%d", win.start, win.end)
			w := doRangeRequest(s, t.Context(), http.MethodGet, path, http.Header{"Range": {rangeHeader}})
			if w.Code != http.StatusPartialContent {
				t.Fatalf("req %d (%s): status = %d, want 206", i, rangeHeader, w.Code)
			}
			wantRange := fmt.Sprintf("bytes %d-%d/%d", win.start, win.end, totalSize)
			if got := w.Header().Get("Content-Range"); got != wantRange {
				t.Fatalf("req %d (%s): Content-Range = %q, want %q", i, rangeHeader, got, wantRange)
			}
			wantBody := payload[win.start : win.end+1]
			if !bytes.Equal(w.Body.Bytes(), wantBody) {
				t.Fatalf("req %d (%s): body mismatch", i, rangeHeader)
			}
			if got := w.Header().Get("Content-Length"); got != strconv.Itoa(len(wantBody)) {
				t.Fatalf("req %d (%s): Content-Length = %q, want %d", i, rangeHeader, got, len(wantBody))
			}
		}

		if hits := src.hits.Load(); hits > 3 {
			t.Fatalf("upstream FilesHandler hits = %d, want <= 3 for 369 tiny range requests", hits)
		}
	})
}

func TestPublicFileRangeCacheLockFreedom(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		payloadA := makeSyntheticMP4(64 << 10)
		payloadB := makeSyntheticMP4(64 << 10)
		fileA := base.NewFileID()
		fileB := base.NewFileID()
		slowStarted := make(chan struct{}, 4)
		src := &rangeTestSource{
			account: "lock-freedom",
			files: map[string]*rangeFixtureFile{
				string(fileA): {data: payloadA, contentType: "video/mp4", etag: `"a1"`},
				string(fileB): {data: payloadB, contentType: "video/mp4", etag: `"b1"`},
			},
			onHit: func(r *http.Request) {
				if strings.Contains(r.URL.Path, string(fileA)) && r.Header.Get("Range") == "" {
					select {
					case slowStarted <- struct{}{}:
					default:
					}
				}
			},
		}
		s, _, chs := newRangeTestEnv(t, store, src)
		for _, id := range []base.FileID{fileA, fileB} {
			if err := store.CreateFile(t.Context(), &model.File{
				ID:        id,
				Role:      model.FileRoleKnown,
				ChannelID: chs[0].ID,
				Size:      -1,
			}); err != nil {
				t.Fatal(err)
			}
		}

		warm := doRangeRequest(s, t.Context(), http.MethodGet, "/files/"+string(fileA)+".mp4", http.Header{"Range": {"bytes=0-15"}})
		if warm.Code != http.StatusPartialContent {
			t.Fatalf("warm status = %d", warm.Code)
		}

		src.mu.Lock()
		src.files[string(fileA)].delay = 250 * time.Millisecond
		src.mu.Unlock()

		slowDone := make(chan int, 1)
		go func() {
			w := doRangeRequest(s, t.Context(), http.MethodGet, "/files/"+string(fileA)+".mp4", nil)
			slowDone <- w.Code
		}()
		select {
		case <-slowStarted:
		case <-time.After(2 * time.Second):
			t.Fatal("slow upstream did not start")
		}

		start := time.Now()
		cached := doRangeRequest(s, t.Context(), http.MethodGet, "/files/"+string(fileA)+".mp4", http.Header{"Range": {"bytes=16-31"}})
		cachedElapsed := time.Since(start)
		if cached.Code != http.StatusPartialContent || !bytes.Equal(cached.Body.Bytes(), payloadA[16:32]) {
			t.Fatalf("cached read failed: status=%d", cached.Code)
		}
		if cachedElapsed > 120*time.Millisecond {
			t.Fatalf("cached range blocked behind slow upstream: elapsed=%v", cachedElapsed)
		}

		startB := time.Now()
		respB := doRangeRequest(s, t.Context(), http.MethodGet, "/files/"+string(fileB)+".mp4", http.Header{"Range": {"bytes=0-15"}})
		elapsedB := time.Since(startB)
		if respB.Code != http.StatusPartialContent || !bytes.Equal(respB.Body.Bytes(), payloadB[0:16]) {
			t.Fatalf("file B read failed: status=%d", respB.Code)
		}
		if elapsedB > 120*time.Millisecond {
			t.Fatalf("file B blocked behind file A upstream: elapsed=%v", elapsedB)
		}

		if code := <-slowDone; code != http.StatusOK {
			t.Fatalf("slow full GET status = %d", code)
		}
	})
}

func TestPublicFileRangeCacheConcurrencyAndRFC9110(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		payload := makeSyntheticMP4(1200 << 10)
		fileID := base.NewFileID()
		redirectID := base.NewFileID()
		ignoreRangeID := base.NewFileID()
		gzipID := base.NewFileID()
		otherFileID := base.NewFileID()
		srcA := &rangeTestSource{
			account: "rfc-a",
			files: map[string]*rangeFixtureFile{
				string(fileID):        {data: payload, contentType: "video/mp4", etag: `"v1"`, lastModified: "Wed, 21 Oct 2026 07:28:00 GMT", delay: 40 * time.Millisecond},
				string(redirectID):    {data: payload[:16], redirectURL: "https://cdn.example.com/video.mp4"},
				string(ignoreRangeID): {data: payload[:64], contentType: "video/mp4", ignoreRange: true},
				string(gzipID):        {data: payload[:64], contentType: "video/mp4", contentEncoding: "gzip"},
			},
		}
		otherPayload := bytes.Repeat([]byte("Z"), 64<<10)
		srcB := &rangeTestSource{
			account: "rfc-b",
			files: map[string]*rangeFixtureFile{
				string(otherFileID): {data: otherPayload, contentType: "video/mp4", etag: `"b1"`},
			},
		}
		s, _, chs := newRangeTestEnv(t, store, srcA, srcB)
		for _, entry := range []struct {
			id base.FileID
			ch base.ChannelID
		}{
			{fileID, chs[0].ID},
			{redirectID, chs[0].ID},
			{ignoreRangeID, chs[0].ID},
			{gzipID, chs[0].ID},
			{otherFileID, chs[1].ID},
		} {
			if err := store.CreateFile(t.Context(), &model.File{
				ID:        entry.id,
				Role:      model.FileRoleKnown,
				ChannelID: entry.ch,
				Size:      -1,
			}); err != nil {
				t.Fatal(err)
			}
		}

		t.Run("singleflight stampede and caller cancel isolation", func(t *testing.T) {
			const callers = 32
			var wg sync.WaitGroup
			errs := make(chan error, callers)
			cancelCtx, cancel := context.WithCancel(t.Context())
			wg.Go(func() {
				go func() {
					time.Sleep(5 * time.Millisecond)
					cancel()
				}()
				_ = doRangeRequest(s, cancelCtx, http.MethodGet, "/files/"+string(fileID)+".mp4", http.Header{"Range": {"bytes=0-31"}})
			})
			for i := 1; i < callers; i++ {
				idx := i
				wg.Go(func() {
					start := idx * 8
					end := start + 7
					w := doRangeRequest(s, t.Context(), http.MethodGet, "/files/"+string(fileID)+".mp4", http.Header{"Range": {fmt.Sprintf("bytes=%d-%d", start, end)}})
					if w.Code != http.StatusPartialContent || !bytes.Equal(w.Body.Bytes(), payload[start:end+1]) {
						errs <- fmt.Errorf("caller %d: status=%d len=%d", idx, w.Code, w.Body.Len())
					}
				})
			}
			wg.Wait()
			close(errs)
			for err := range errs {
				t.Fatal(err)
			}
			if hits := srcA.hits.Load(); hits != 1 {
				t.Fatalf("singleflight upstream hits = %d, want 1", hits)
			}
		})

		srcA.mu.Lock()
		srcA.files[string(fileID)].delay = 0
		srcA.mu.Unlock()

		t.Run("rfc9110 guards and pass-throughs", func(t *testing.T) {
			path := "/files/" + string(fileID) + ".mp4"
			before := srcA.hits.Load()

			w := doRangeRequest(s, t.Context(), http.MethodGet, path, http.Header{"Range": {"bytes=0-15"}, "If-Range": {`"v1"`}})
			if w.Code != http.StatusPartialContent || !bytes.Equal(w.Body.Bytes(), payload[:16]) || srcA.hits.Load() != before {
				t.Fatalf("matching If-Range did not hit cache: code=%d hits=%d->%d", w.Code, before, srcA.hits.Load())
			}

			w = doRangeRequest(s, t.Context(), http.MethodGet, path, http.Header{"Range": {"bytes=0-15"}, "If-Range": {`"stale"`}})
			if w.Code != http.StatusOK || srcA.hits.Load() != before+1 {
				t.Fatalf("mismatched If-Range: code=%d hits=%d", w.Code, srcA.hits.Load())
			}

			before = srcA.hits.Load()
			w = doRangeRequest(s, t.Context(), http.MethodGet, path, http.Header{"Range": {"bytes=0-15"}, "If-None-Match": {`"v1"`}})
			if w.Code != http.StatusNotModified || srcA.hits.Load() != before+1 {
				t.Fatalf("If-None-Match bypass: code=%d hits=%d", w.Code, srcA.hits.Load())
			}

			before = srcA.hits.Load()
			w = doRangeRequest(s, t.Context(), http.MethodGet, path, http.Header{"Range": {"bytes=0-3, 8-11"}})
			if w.Code != http.StatusPartialContent || srcA.hits.Load() != before+1 {
				t.Fatalf("multi-range bypass: code=%d hits=%d", w.Code, srcA.hits.Load())
			}

			before = srcA.hits.Load()
			w = doRangeRequest(s, t.Context(), http.MethodGet, path, http.Header{"Range": {"bytes=0-"}})
			if w.Code != http.StatusPartialContent || w.Body.Len() != len(payload) || srcA.hits.Load() != before+1 {
				t.Fatalf("large open-ended range bypass: code=%d len=%d hits=%d", w.Code, w.Body.Len(), srcA.hits.Load())
			}

			before = srcA.hits.Load()
			w = doRangeRequest(s, t.Context(), http.MethodHead, path, http.Header{"Range": {"bytes=0-15"}})
			if w.Code != http.StatusPartialContent || w.Body.Len() != 0 || srcA.hits.Load() != before+1 {
				t.Fatalf("HEAD bypass: code=%d len=%d hits=%d", w.Code, w.Body.Len(), srcA.hits.Load())
			}

			before = srcA.hits.Load()
			w = doRangeRequest(s, t.Context(), http.MethodGet, "/files/"+string(redirectID)+".mp4", http.Header{"Range": {"bytes=0-15"}})
			if w.Code != http.StatusFound || w.Header().Get("Location") != "https://cdn.example.com/video.mp4" || srcA.hits.Load() != before+1 {
				t.Fatalf("302 redirect bypass: code=%d loc=%q hits=%d", w.Code, w.Header().Get("Location"), srcA.hits.Load())
			}

			before = srcA.hits.Load()
			w = doRangeRequest(s, t.Context(), http.MethodGet, "/files/"+string(ignoreRangeID)+".mp4", http.Header{"Range": {"bytes=0-15"}})
			if w.Code != http.StatusOK || w.Body.Len() != 64 || srcA.hits.Load() < before+1 {
				t.Fatalf("200 ignore-range bypass: code=%d len=%d", w.Code, w.Body.Len())
			}

			before = srcA.hits.Load()
			w = doRangeRequest(s, t.Context(), http.MethodGet, "/files/"+string(gzipID)+".mp4", http.Header{"Range": {"bytes=0-15"}})
			if w.Code != http.StatusPartialContent || w.Header().Get("Content-Encoding") != "gzip" || srcA.hits.Load() < before+1 {
				t.Fatalf("Content-Encoding bypass: code=%d enc=%q", w.Code, w.Header().Get("Content-Encoding"))
			}

			before = srcA.hits.Load()
			w = doRangeRequest(s, t.Context(), http.MethodGet, path, http.Header{"Range": {"bytes=9999999-"}})
			if w.Code != http.StatusRequestedRangeNotSatisfiable || w.Header().Get("Content-Range") != fmt.Sprintf("bytes */%d", len(payload)) || srcA.hits.Load() != before {
				t.Fatalf("cached 416: code=%d cr=%q hits=%d->%d", w.Code, w.Header().Get("Content-Range"), before, srcA.hits.Load())
			}
		})

		t.Run("etag change evicts stale chunks and cross-channel isolation holds", func(t *testing.T) {
			path := "/files/" + string(fileID) + ".mp4"
			wOther := doRangeRequest(s, t.Context(), http.MethodGet, "/files/"+string(otherFileID)+".mp4", http.Header{"Range": {"bytes=0-15"}})
			if wOther.Code != http.StatusPartialContent || !bytes.Equal(wOther.Body.Bytes(), otherPayload[:16]) {
				t.Fatalf("other channel read: code=%d", wOther.Code)
			}

			updated := bytes.Repeat([]byte("N"), len(payload))
			srcA.mu.Lock()
			srcA.files[string(fileID)].data = updated
			srcA.files[string(fileID)].etag = `"v2"`
			srcA.mu.Unlock()

			wChunk1 := doRangeRequest(s, t.Context(), http.MethodGet, path, http.Header{"Range": {"bytes=524288-524303"}})
			if wChunk1.Code != http.StatusPartialContent || !bytes.Equal(wChunk1.Body.Bytes(), updated[524288:524304]) {
				t.Fatalf("chunk 1 after etag change: code=%d", wChunk1.Code)
			}

			wChunk0 := doRangeRequest(s, t.Context(), http.MethodGet, path, http.Header{"Range": {"bytes=0-15"}})
			if wChunk0.Code != http.StatusPartialContent || !bytes.Equal(wChunk0.Body.Bytes(), updated[:16]) {
				t.Fatalf("chunk 0 was not evicted on etag change: got %q want %q", wChunk0.Body.Bytes(), updated[:16])
			}
		})
	})
}

func TestPublicFileRangeCacheLRUEviction(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		payload1 := makeSyntheticMP4(300 << 10)
		payload2 := makeSyntheticMP4(300 << 10)
		file1 := base.NewFileID()
		file2 := base.NewFileID()
		src := &rangeTestSource{
			account: "lru-test",
			files: map[string]*rangeFixtureFile{
				string(file1): {data: payload1, contentType: "video/mp4", etag: `"1"`},
				string(file2): {data: payload2, contentType: "video/mp4", etag: `"2"`},
			},
		}
		s, files, chs := newRangeTestEnv(t, store, src)
		files.SetRangeCacheLimit(300 << 10)
		for _, id := range []base.FileID{file1, file2} {
			if err := store.CreateFile(t.Context(), &model.File{
				ID:        id,
				Role:      model.FileRoleKnown,
				ChannelID: chs[0].ID,
				Size:      -1,
			}); err != nil {
				t.Fatal(err)
			}
		}

		w1 := doRangeRequest(s, t.Context(), http.MethodGet, "/files/"+string(file1)+".mp4", http.Header{"Range": {"bytes=0-15"}})
		if w1.Code != http.StatusPartialContent || src.hits.Load() != 1 {
			t.Fatalf("file1 initial: code=%d hits=%d", w1.Code, src.hits.Load())
		}
		w2 := doRangeRequest(s, t.Context(), http.MethodGet, "/files/"+string(file2)+".mp4", http.Header{"Range": {"bytes=0-15"}})
		if w2.Code != http.StatusPartialContent || src.hits.Load() != 2 {
			t.Fatalf("file2 initial: code=%d hits=%d", w2.Code, src.hits.Load())
		}
		w1Again := doRangeRequest(s, t.Context(), http.MethodGet, "/files/"+string(file1)+".mp4", http.Header{"Range": {"bytes=0-15"}})
		if w1Again.Code != http.StatusPartialContent || !bytes.Equal(w1Again.Body.Bytes(), payload1[:16]) {
			t.Fatalf("file1 after eviction: code=%d", w1Again.Code)
		}
		if src.hits.Load() != 3 {
			t.Fatalf("file1 was not evicted under 300 KiB LRU cap: hits=%d want 3", src.hits.Load())
		}
	})
}

func countingAuthService(t *testing.T, calls *atomic.Int64) *auth.Service {
	t.Helper()
	svc, err := auth.New(baseconf.AuthConfig{CookieName: "morning_session"}, "", auth.Verifiers{
		Cookie: func(context.Context, string) (*auth.Principal, error) {
			calls.Add(1)
			return nil, errors.ErrUnauthenticated
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

func TestPublicFileDiscoveryAdmissionLazyRevalidate(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s := testService(t, "morning_session")
		objects, err := storage.NewService(baseconf.StorageConfig{Items: []baseconf.StorageItem{{ID: "local", Type: "local", Config: map[string]any{"base_path": t.TempDir()}}}})
		if err != nil {
			t.Fatal(err)
		}
		files := file.New(store, objects, nil, nil, "")
		s.files = files
		uploaded, err := files.Upload(t.Context(), &model.File{Name: "clip.mp4", MimeType: "video/mp4"}, strings.NewReader("0123456789"))
		if err != nil {
			t.Fatal(err)
		}
		var calls atomic.Int64
		s.auth = countingAuthService(t, &calls)
		w := doRangeRequest(s, t.Context(), http.MethodGet, "/files/"+string(uploaded.ID), http.Header{
			"Range":  {"bytes=0-3"},
			"Cookie": {"morning_session=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
		})
		if w.Code != http.StatusPartialContent || w.Body.String() != "0123" {
			t.Fatalf("status=%d body=%q", w.Code, w.Body.String())
		}
		if calls.Load() != 0 {
			t.Fatalf("known file lookup eagerly called auth verifier %d times, want 0", calls.Load())
		}
	})
}
