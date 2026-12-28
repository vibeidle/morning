package http

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/internal/morning/service/file"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
)

type rawStatusSource struct {
	account string
	mu      sync.RWMutex
	handler func(http.ResponseWriter, *http.Request)
}

func (s *rawStatusSource) Info(context.Context) (model.Channel, error) {
	return model.Channel{ChannelType: "mock", AccountID: s.account}, nil
}

func (s *rawStatusSource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	h := s.handler
	s.mu.RUnlock()
	if h == nil {
		http.NotFound(w, r)
		return
	}
	h(w, r)
}

func TestPublicFileRangeCacheM1GenerationBarrier(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		const size = 1100 << 10
		dataE := bytes.Repeat([]byte("E"), size)
		dataF := bytes.Repeat([]byte("F"), size)
		fileID := base.NewFileID()

		enteredChunk0 := make(chan struct{}, 1)
		releaseChunk0 := make(chan struct{})
		var gateOnce sync.Once

		src := &rawStatusSource{account: "m1-barrier"}
		var mu sync.RWMutex
		curData := dataE
		curETag := `"e"`
		src.handler = func(w http.ResponseWriter, r *http.Request) {
			mu.RLock()
			data := curData
			etag := curETag
			mu.RUnlock()
			if r.Header.Get("Range") == "bytes=0-524287" && etag == `"e"` {
				gateOnce.Do(func() {
					enteredChunk0 <- struct{}{}
					<-releaseChunk0
				})
			}
			w.Header().Set("Content-Type", "video/mp4")
			w.Header().Set("ETag", etag)
			http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
		}

		s, _, chs := newRangeTestEnv(t, store)
		var info model.Channel
		channeltest.Connect(t, s.channels.(*channel.Service), src, func(_ context.Context, ch model.Channel) (model.Channel, error) {
			info = ch
			return ch, nil
		})
		_ = chs
		if err := store.CreateFile(t.Context(), &model.File{
			ID:        fileID,
			Role:      model.FileRoleKnown,
			ChannelID: info.ID,
			Size:      -1,
		}); err != nil {
			t.Fatal(err)
		}

		path := "/files/" + string(fileID) + ".mp4"
		wTail := doRangeRequest(s, t.Context(), http.MethodGet, path, http.Header{"Range": {fmt.Sprintf("bytes=%d-%d", size-2, size-1)}})
		if wTail.Code != http.StatusPartialContent || wTail.Body.String() != "EE" {
			t.Fatalf("warm tail: code=%d body=%q", wTail.Code, wTail.Body.String())
		}

		chunk0Done := make(chan struct{})
		go func() {
			defer close(chunk0Done)
			_ = doRangeRequest(s, t.Context(), http.MethodGet, path, http.Header{"Range": {"bytes=0-1"}})
		}()

		select {
		case <-enteredChunk0:
		case <-time.After(2 * time.Second):
			t.Fatal("chunk 0 did not hit barrier")
		}

		mu.Lock()
		curData = dataF
		curETag = `"f"`
		mu.Unlock()

		wChunk1 := doRangeRequest(s, t.Context(), http.MethodGet, path, http.Header{"Range": {"bytes=524288-524289"}})
		if wChunk1.Code != http.StatusPartialContent || wChunk1.Body.String() != "FF" || wChunk1.Header().Get("ETag") != `"f"` {
			t.Fatalf("chunk 1 F read: code=%d body=%q etag=%q", wChunk1.Code, wChunk1.Body.String(), wChunk1.Header().Get("ETag"))
		}

		close(releaseChunk0)
		<-chunk0Done

		wFresh := doRangeRequest(s, t.Context(), http.MethodGet, path, http.Header{"Range": {"bytes=0-1"}})
		if wFresh.Code != http.StatusPartialContent || wFresh.Body.String() != "FF" || wFresh.Header().Get("ETag") != `"f"` {
			t.Fatalf("post-barrier bytes=0-1 returned stale data: code=%d body=%q etag=%q", wFresh.Code, wFresh.Body.String(), wFresh.Header().Get("ETag"))
		}

		fileID2 := base.NewFileID()
		if err := store.CreateFile(t.Context(), &model.File{
			ID:        fileID2,
			Role:      model.FileRoleKnown,
			ChannelID: info.ID,
			Size:      -1,
		}); err != nil {
			t.Fatal(err)
		}
		enteredEvict := make(chan struct{}, 1)
		releaseEvict := make(chan struct{})
		var evictGate sync.Once
		var version int
		src.mu.Lock()
		src.handler = func(w http.ResponseWriter, r *http.Request) {
			mu.RLock()
			v := version
			mu.RUnlock()
			if v == 0 {
				evictGate.Do(func() {
					enteredEvict <- struct{}{}
					<-releaseEvict
				})
				w.Header().Set("Content-Type", "video/mp4")
				w.Header().Set("ETag", `"old"`)
				http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(dataE))
				return
			}
			w.Header().Set("Content-Type", "video/mp4")
			w.Header().Set("ETag", `"new"`)
			http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(dataF))
		}
		src.mu.Unlock()

		path2 := "/files/" + string(fileID2) + ".mp4"
		oldReqDone := make(chan struct{})
		go func() {
			defer close(oldReqDone)
			_ = doRangeRequest(s, t.Context(), http.MethodGet, path2, http.Header{"Range": {"bytes=0-1"}})
		}()
		select {
		case <-enteredEvict:
		case <-time.After(2 * time.Second):
			t.Fatal("evict barrier did not trigger")
		}

		mu.Lock()
		version = 1
		mu.Unlock()
		s.files.(*file.Service).InvalidateChannel(info.ID)

		wPostEvict := doRangeRequest(s, t.Context(), http.MethodGet, path2, http.Header{"Range": {"bytes=0-1"}})
		if wPostEvict.Code != http.StatusPartialContent || wPostEvict.Body.String() != "FF" || wPostEvict.Header().Get("ETag") != `"new"` {
			t.Fatalf("post-evict read coalesced with old flight: code=%d body=%q etag=%q", wPostEvict.Code, wPostEvict.Body.String(), wPostEvict.Header().Get("ETag"))
		}

		close(releaseEvict)
		<-oldReqDone

		wAfterOld := doRangeRequest(s, t.Context(), http.MethodGet, path2, http.Header{"Range": {"bytes=0-1"}})
		if wAfterOld.Code != http.StatusPartialContent || wAfterOld.Body.String() != "FF" || wAfterOld.Header().Get("ETag") != `"new"` {
			t.Fatalf("old flight overwrote post-evict cache: code=%d body=%q etag=%q", wAfterOld.Code, wAfterOld.Body.String(), wAfterOld.Header().Get("ETag"))
		}
	})
}

func TestPublicFileRangeCacheM2ValidatorAndMetaEviction(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		t.Run("removing Last-Modified invalidates cached chunk", func(t *testing.T) {
			const size = 800000
			dataC := bytes.Repeat([]byte("C"), size)
			dataD := bytes.Repeat([]byte("D"), size)
			fileID := base.NewFileID()
			src := &rangeTestSource{
				account: "m2-lm",
				files: map[string]*rangeFixtureFile{
					string(fileID): {
						data:         dataC,
						contentType:  "video/mp4",
						lastModified: "Wed, 21 Oct 2026 07:28:00 GMT",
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
			path := "/files/" + string(fileID) + ".mp4"
			w2 := doRangeRequest(s, t.Context(), http.MethodGet, path, http.Header{"Range": {"bytes=524288-524294"}})
			if w2.Code != http.StatusPartialContent || w2.Body.String() != "CCCCCCC" {
				t.Fatalf("warm chunk 2: code=%d body=%q", w2.Code, w2.Body.String())
			}

			src.mu.Lock()
			src.files[string(fileID)].data = dataD
			src.files[string(fileID)].lastModified = ""
			src.mu.Unlock()

			wCross := doRangeRequest(s, t.Context(), http.MethodGet, path, http.Header{"Range": {"bytes=524284-524294"}})
			if wCross.Code != http.StatusPartialContent || wCross.Body.String() != "DDDDDDDDDDD" {
				t.Fatalf("cross-chunk after Last-Modified removal: code=%d body=%q, want DDDDDDDDDDD", wCross.Code, wCross.Body.String())
			}
		})

		t.Run("metaMap eviction also evicts orphaned chunks", func(t *testing.T) {
			targetID := base.NewFileID()
			dataA := bytes.Repeat([]byte("A"), 600000)
			dataB := bytes.Repeat([]byte("B"), 600000)
			filesMap := map[string]*rangeFixtureFile{
				string(targetID): {data: dataA, contentType: "video/mp4", etag: `"A"`},
			}
			fillerIDs := make([]base.FileID, 1024)
			for i := range fillerIDs {
				id := base.NewFileID()
				fillerIDs[i] = id
				filesMap[string(id)] = &rangeFixtureFile{data: []byte("x"), contentType: "application/octet-stream", etag: `"x"`}
			}
			src := &rangeTestSource{account: "m2-meta-evict", files: filesMap}
			s, _, chs := newRangeTestEnv(t, store, src)
			if err := store.CreateFile(t.Context(), &model.File{
				ID:        targetID,
				Role:      model.FileRoleKnown,
				ChannelID: chs[0].ID,
				Size:      -1,
			}); err != nil {
				t.Fatal(err)
			}
			for _, id := range fillerIDs {
				if err := store.CreateFile(t.Context(), &model.File{
					ID:        id,
					Role:      model.FileRoleKnown,
					ChannelID: chs[0].ID,
					Size:      -1,
				}); err != nil {
					t.Fatal(err)
				}
			}

			targetPath := "/files/" + string(targetID) + ".mp4"
			w0 := doRangeRequest(s, t.Context(), http.MethodGet, targetPath, http.Header{"Range": {"bytes=0-1"}})
			if w0.Code != http.StatusPartialContent || w0.Body.String() != "AA" || w0.Header().Get("ETag") != `"A"` {
				t.Fatalf("initial chunk 0: code=%d body=%q etag=%q", w0.Code, w0.Body.String(), w0.Header().Get("ETag"))
			}

			for _, id := range fillerIDs {
				wf := doRangeRequest(s, t.Context(), http.MethodGet, "/files/"+string(id), http.Header{"Range": {"bytes=0-0"}})
				if wf.Code != http.StatusPartialContent {
					t.Fatalf("filler %s: code=%d", id, wf.Code)
				}
			}

			src.mu.Lock()
			src.files[string(targetID)].data = dataB
			src.files[string(targetID)].etag = `"B"`
			src.mu.Unlock()

			w1 := doRangeRequest(s, t.Context(), http.MethodGet, targetPath, http.Header{"Range": {"bytes=524288-524289"}})
			if w1.Code != http.StatusPartialContent || w1.Body.String() != "BB" || w1.Header().Get("ETag") != `"B"` {
				t.Fatalf("chunk 1 B: code=%d body=%q etag=%q", w1.Code, w1.Body.String(), w1.Header().Get("ETag"))
			}

			w0After := doRangeRequest(s, t.Context(), http.MethodGet, targetPath, http.Header{"Range": {"bytes=0-1"}})
			if w0After.Code != http.StatusPartialContent || w0After.Body.String() != "BB" || w0After.Header().Get("ETag") != `"B"` {
				t.Fatalf("chunk 0 after meta eviction returned stale bytes: code=%d body=%q etag=%q", w0After.Code, w0After.Body.String(), w0After.Header().Get("ETag"))
			}
		})
	})
}

func TestPublicFileRangeCacheM3ResizeReevaluatesRange(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		data1200 := make([]byte, 1200000)
		copy(data1200[1199995:], []byte("OLD55"))
		data1300 := make([]byte, 1300000)
		copy(data1300[1199995:1200006], []byte("MID12345678"))
		copy(data1300[1299995:], []byte("NEW99"))
		data500 := bytes.Repeat([]byte("S"), 500000)

		fileID := base.NewFileID()
		src := &rangeTestSource{
			account: "m3-resize",
			files: map[string]*rangeFixtureFile{
				string(fileID): {data: data1200, contentType: "video/mp4", etag: `"v1200"`},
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
		path := "/files/" + string(fileID) + ".mp4"

		warm := doRangeRequest(s, t.Context(), http.MethodGet, path, http.Header{"Range": {"bytes=0-1"}})
		if warm.Code != http.StatusPartialContent {
			t.Fatalf("warm: code=%d", warm.Code)
		}

		src.mu.Lock()
		src.files[string(fileID)].data = data1300
		src.files[string(fileID)].etag = `"v1300"`
		src.mu.Unlock()

		wSuffix := doRangeRequest(s, t.Context(), http.MethodGet, path, http.Header{"Range": {"bytes=-5"}})
		if wSuffix.Code != http.StatusPartialContent || wSuffix.Header().Get("Content-Range") != "bytes 1299995-1299999/1300000" || wSuffix.Body.String() != "NEW99" {
			t.Fatalf("suffix after growth: code=%d cr=%q body=%q", wSuffix.Code, wSuffix.Header().Get("Content-Range"), wSuffix.Body.String())
		}

		src.mu.Lock()
		src.files[string(fileID)].data = data1200
		src.files[string(fileID)].etag = `"v1200b"`
		src.mu.Unlock()
		warm2 := doRangeRequest(s, t.Context(), http.MethodGet, path, http.Header{"Range": {"bytes=0-1"}})
		if warm2.Code != http.StatusPartialContent {
			t.Fatalf("warm2: code=%d", warm2.Code)
		}
		src.mu.Lock()
		src.files[string(fileID)].data = data1300
		src.files[string(fileID)].etag = `"v1300b"`
		src.mu.Unlock()

		wClosed := doRangeRequest(s, t.Context(), http.MethodGet, path, http.Header{"Range": {"bytes=1199995-1200005"}})
		if wClosed.Code != http.StatusPartialContent || wClosed.Header().Get("Content-Range") != "bytes 1199995-1200005/1300000" || wClosed.Body.String() != "MID12345678" {
			t.Fatalf("previously clamped closed range after growth: code=%d cr=%q body=%q", wClosed.Code, wClosed.Header().Get("Content-Range"), wClosed.Body.String())
		}

		src.mu.Lock()
		src.files[string(fileID)].data = data1200
		src.files[string(fileID)].etag = `"v1200c"`
		src.mu.Unlock()
		warm3 := doRangeRequest(s, t.Context(), http.MethodGet, path, http.Header{"Range": {"bytes=0-1"}})
		if warm3.Code != http.StatusPartialContent {
			t.Fatalf("warm3: code=%d", warm3.Code)
		}
		src.mu.Lock()
		src.files[string(fileID)].data = data1300
		src.files[string(fileID)].etag = `"v1300c"`
		src.mu.Unlock()

		wOpen := doRangeRequest(s, t.Context(), http.MethodGet, path, http.Header{"Range": {"bytes=1199995-"}})
		if wOpen.Code != http.StatusPartialContent || wOpen.Header().Get("Content-Range") != "bytes 1199995-1299999/1300000" || wOpen.Body.Len() != 100005 || !strings.HasSuffix(wOpen.Body.String(), "NEW99") {
			t.Fatalf("open-ended range after growth: code=%d cr=%q len=%d", wOpen.Code, wOpen.Header().Get("Content-Range"), wOpen.Body.Len())
		}

		src.mu.Lock()
		src.files[string(fileID)].data = data500
		src.files[string(fileID)].etag = `"v500"`
		src.mu.Unlock()

		wShrunk := doRangeRequest(s, t.Context(), http.MethodGet, path, http.Header{"Range": {"bytes=700000-700005"}})
		if wShrunk.Code != http.StatusRequestedRangeNotSatisfiable || wShrunk.Header().Get("Content-Range") != "bytes */500000" {
			t.Fatalf("shrunk file range: code=%d cr=%q", wShrunk.Code, wShrunk.Header().Get("Content-Range"))
		}
	})
}

func TestPublicFileRangeCacheM4ColdIfRangeDirectBodiesAndHeaders(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		const size = 800000
		payload := makeSyntheticMP4(size)
		coldID := base.NewFileID()
		err416ID := base.NewFileID()
		redirID := base.NewFileID()
		metaHdrID := base.NewFileID()

		src := &rawStatusSource{account: "m4-raw"}
		src.handler = func(w http.ResponseWriter, r *http.Request) {
			id := strings.TrimPrefix(r.URL.Path, "/files/")
			if dot := strings.IndexByte(id, '.'); dot >= 0 {
				id = id[:dot]
			}
			switch id {
			case string(coldID):
				w.Header().Set("Content-Type", "video/mp4")
				w.Header().Set("ETag", `"fresh"`)
				http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(payload))
			case string(err416ID):
				w.Header().Set("Content-Type", "text/plain; charset=utf-8")
				w.Header().Set("Content-Range", "bytes */8")
				w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
				_, _ = w.Write([]byte("requested byte range out of bound"))
			case string(redirID):
				w.Header().Set("Location", "https://objects.example.com/clip.mp4")
				w.Header().Set("Content-Type", "text/plain")
				w.WriteHeader(http.StatusFound)
				_, _ = w.Write([]byte("redirect body payload"))
			case string(metaHdrID):
				w.Header().Set("Content-Type", "video/mp4")
				w.Header().Set("Content-Disposition", `attachment; filename="clip.mp4"`)
				w.Header().Set("X-Morning-Source", "channel-live")
				w.Header().Set("ETag", `"hdr1"`)
				http.ServeContent(w, r, "", time.Date(2026, 10, 21, 7, 28, 0, 0, time.UTC), bytes.NewReader(payload))
			default:
				http.NotFound(w, r)
			}
		}

		s, _, _ := newRangeTestEnv(t, store)
		var info model.Channel
		channeltest.Connect(t, s.channels.(*channel.Service), src, func(_ context.Context, ch model.Channel) (model.Channel, error) {
			info = ch
			return ch, nil
		})
		for _, id := range []base.FileID{coldID, err416ID, redirID, metaHdrID} {
			if err := store.CreateFile(t.Context(), &model.File{
				ID:        id,
				Role:      model.FileRoleKnown,
				ChannelID: info.ID,
				Size:      -1,
			}); err != nil {
				t.Fatal(err)
			}
		}

		wCold := doRangeRequest(s, t.Context(), http.MethodGet, "/files/"+string(coldID)+".mp4", http.Header{
			"Range":    {"bytes=1048576-1048578"},
			"If-Range": {`"stale"`},
		})
		if wCold.Code != http.StatusOK || wCold.Body.Len() != size {
			t.Fatalf("cold If-Range out-of-bounds: code=%d len=%d, want 200 len=%d", wCold.Code, wCold.Body.Len(), size)
		}

		w416 := doRangeRequest(s, t.Context(), http.MethodGet, "/files/"+string(err416ID)+".mp4", http.Header{"Range": {"bytes=100-105"}})
		if w416.Code != http.StatusRequestedRangeNotSatisfiable || w416.Body.String() != "requested byte range out of bound" || w416.Header().Get("Content-Range") != "bytes */8" {
			t.Fatalf("upstream 416 body lost: code=%d body=%q cr=%q", w416.Code, w416.Body.String(), w416.Header().Get("Content-Range"))
		}

		w302 := doRangeRequest(s, t.Context(), http.MethodGet, "/files/"+string(redirID)+".mp4", http.Header{"Range": {"bytes=0-15"}})
		if w302.Code != http.StatusFound || w302.Header().Get("Location") != "https://objects.example.com/clip.mp4" || w302.Body.String() != "redirect body payload" {
			t.Fatalf("upstream 302 body lost: code=%d loc=%q body=%q", w302.Code, w302.Header().Get("Location"), w302.Body.String())
		}

		for _, rng := range []string{"bytes=0-15", "bytes=16-31"} {
			wHdr := doRangeRequest(s, t.Context(), http.MethodGet, "/files/"+string(metaHdrID)+".mp4", http.Header{"Range": {rng}})
			if wHdr.Code != http.StatusPartialContent || wHdr.Header().Get("Content-Disposition") != `attachment; filename="clip.mp4"` || wHdr.Header().Get("X-Morning-Source") != "channel-live" {
				t.Fatalf("cached 206 headers (%s): code=%d cd=%q src=%q", rng, wHdr.Code, wHdr.Header().Get("Content-Disposition"), wHdr.Header().Get("X-Morning-Source"))
			}
		}

		wIMS := doRangeRequest(s, t.Context(), http.MethodGet, "/files/"+string(metaHdrID)+".mp4", http.Header{
			"Range":             {"bytes=0-15"},
			"If-Modified-Since": {"Thu, 22 Oct 2026 07:28:00 GMT"},
		})
		if wIMS.Code != http.StatusNotModified {
			t.Fatalf("If-Modified-Since bypass: code=%d, want 304", wIMS.Code)
		}
	})
}

func TestPublicFileRangeCacheM5CacheControlNoStoreAndNoCache(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		for _, cc := range []string{"private, no-store", "no-cache", "private, max-age=60, No-Cache"} {
			t.Run(cc, func(t *testing.T) {
				fileID := base.NewFileID()
				src := &rangeTestSource{
					account: "m5-" + strconv.Itoa(len(cc)),
					files: map[string]*rangeFixtureFile{
						string(fileID): {
							data:         []byte("ABCD"),
							contentType:  "video/mp4",
							etag:         `"v1"`,
							cacheControl: cc,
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
				path := "/files/" + string(fileID) + ".mp4"
				w1 := doRangeRequest(s, t.Context(), http.MethodGet, path, http.Header{"Range": {"bytes=0-1"}})
				if w1.Code != http.StatusPartialContent || w1.Body.String() != "AB" {
					t.Fatalf("first read: code=%d body=%q", w1.Code, w1.Body.String())
				}

				src.mu.Lock()
				src.files[string(fileID)].data = []byte("WXYZ")
				src.mu.Unlock()

				w2 := doRangeRequest(s, t.Context(), http.MethodGet, path, http.Header{"Range": {"bytes=0-1"}})
				if w2.Code != http.StatusPartialContent || w2.Body.String() != "WX" {
					t.Fatalf("second read reused forbidden cache (%s): code=%d body=%q", cc, w2.Code, w2.Body.String())
				}
				w3 := doRangeRequest(s, t.Context(), http.MethodGet, path, http.Header{"Range": {"bytes=2-3"}})
				if w3.Code != http.StatusPartialContent || w3.Body.String() != "YZ" {
					t.Fatalf("third read reused forbidden cache (%s): code=%d body=%q", cc, w3.Code, w3.Body.String())
				}
			})
		}
	})
}

func TestPublicFileRangeCacheM6ChannelDisconnectAndReconnect(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		fileID := base.NewFileID()
		src1 := &rangeTestSource{
			account: "m6-reconnect",
			files: map[string]*rangeFixtureFile{
				string(fileID): {data: []byte("ABCD"), contentType: "video/mp4", etag: `"s1"`},
			},
		}
		s, _, _ := newRangeTestEnv(t, store)
		chSvc := s.channels.(*channel.Service)
		var info model.Channel
		sess1 := channeltest.Connect(t, chSvc, src1, func(_ context.Context, ch model.Channel) (model.Channel, error) {
			info = ch
			return ch, nil
		})
		if err := store.CreateFile(t.Context(), &model.File{
			ID:        fileID,
			Role:      model.FileRoleKnown,
			ChannelID: info.ID,
			Size:      -1,
		}); err != nil {
			t.Fatal(err)
		}

		path := "/files/" + string(fileID) + ".mp4"
		w1 := doRangeRequest(s, t.Context(), http.MethodGet, path, http.Header{"Range": {"bytes=0-1"}})
		if w1.Code != http.StatusPartialContent || w1.Body.String() != "AB" {
			t.Fatalf("online read: code=%d body=%q", w1.Code, w1.Body.String())
		}

		if err := sess1.Close(); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(3 * time.Second)
		for chSvc.IsOnline(info.ID) {
			if time.Now().After(deadline) {
				t.Fatal("channel did not go offline")
			}
			time.Sleep(10 * time.Millisecond)
		}

		wOffline := doRangeRequest(s, t.Context(), http.MethodGet, path, http.Header{"Range": {"bytes=0-1"}})
		if wOffline.Code != http.StatusServiceUnavailable {
			t.Fatalf("offline read served stale cache: code=%d body=%q, want 503", wOffline.Code, wOffline.Body.String())
		}

		src2 := &rangeTestSource{
			account: "m6-reconnect",
			files: map[string]*rangeFixtureFile{
				string(fileID): {data: []byte("EFGH"), contentType: "video/mp4", etag: `"s2"`},
			},
		}
		sess2 := channeltest.Connect(t, chSvc, src2, nil)
		deadline = time.Now().Add(3 * time.Second)
		for !chSvc.IsOnline(info.ID) {
			if time.Now().After(deadline) {
				t.Fatal("channel did not come back online")
			}
			time.Sleep(10 * time.Millisecond)
		}

		wReconnect := doRangeRequest(s, t.Context(), http.MethodGet, path, http.Header{"Range": {"bytes=0-1"}})
		if wReconnect.Code != http.StatusPartialContent || wReconnect.Body.String() != "EF" {
			t.Fatalf("post-reconnect read served stale cache: code=%d body=%q, want EF", wReconnect.Code, wReconnect.Body.String())
		}

		const bigSize = 600 << 10
		bigID := base.NewFileID()
		if err := store.CreateFile(t.Context(), &model.File{
			ID:        bigID,
			Role:      model.FileRoleKnown,
			ChannelID: info.ID,
			Size:      -1,
		}); err != nil {
			t.Fatal(err)
		}
		src2.mu.Lock()
		src2.files[string(bigID)] = &rangeFixtureFile{data: bytes.Repeat([]byte("A"), bigSize), contentType: "video/mp4"}
		src2.mu.Unlock()
		bigPath := "/files/" + string(bigID) + ".mp4"
		wBigWarm := doRangeRequest(s, t.Context(), http.MethodGet, bigPath, http.Header{"Range": {"bytes=0-1"}})
		if wBigWarm.Code != http.StatusPartialContent || wBigWarm.Body.String() != "AA" {
			t.Fatalf("pre-reconnect warm: code=%d body=%q", wBigWarm.Code, wBigWarm.Body.String())
		}

		if err := sess2.Close(); err != nil {
			t.Fatal(err)
		}
		deadline = time.Now().Add(3 * time.Second)
		for chSvc.IsOnline(info.ID) {
			if time.Now().After(deadline) {
				t.Fatal("channel did not go offline before second reconnect")
			}
			time.Sleep(10 * time.Millisecond)
		}

		src3 := &rangeTestSource{
			account: "m6-reconnect",
			files: map[string]*rangeFixtureFile{
				string(bigID): {data: bytes.Repeat([]byte("B"), bigSize), contentType: "video/mp4"},
			},
		}
		_ = channeltest.Connect(t, chSvc, src3, nil)
		deadline = time.Now().Add(3 * time.Second)
		for !chSvc.IsOnline(info.ID) {
			if time.Now().After(deadline) {
				t.Fatal("channel did not come back online for second reconnect")
			}
			time.Sleep(10 * time.Millisecond)
		}

		wTakeover := doRangeRequest(s, t.Context(), http.MethodGet, bigPath, http.Header{"Range": {"bytes=524284-524294"}})
		if wTakeover.Code != http.StatusPartialContent || wTakeover.Body.String() != "BBBBBBBBBBB" {
			t.Fatalf("post-reconnect cross-chunk read: code=%d body=%q, want BBBBBBBBBBB", wTakeover.Code, wTakeover.Body.String())
		}
		_ = file.MaxResolveRefs
	})
}

func TestPublicFileRangeCacheOpenZeroStreamingAndC1Abort(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		smallPayload := makeSyntheticMP4(300 << 10)
		largePayloadA := bytes.Repeat([]byte("A"), 700<<10)
		largePayloadB := bytes.Repeat([]byte("B"), 700<<10)
		smallID := base.NewFileID()
		largeID := base.NewFileID()
		abortID := base.NewFileID()

		var abortMutated atomic.Bool
		src := &rawStatusSource{account: "open-zero-e2e"}
		src.handler = func(w http.ResponseWriter, r *http.Request) {
			id := strings.TrimPrefix(r.URL.Path, "/files/")
			if dot := strings.IndexByte(id, '.'); dot >= 0 {
				id = id[:dot]
			}
			switch id {
			case string(smallID):
				w.Header().Set("Content-Type", "video/mp4")
				w.Header().Set("ETag", `"small"`)
				http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(smallPayload))
			case string(largeID):
				w.Header().Set("Content-Type", "video/mp4")
				w.Header().Set("ETag", `"large"`)
				http.ServeContent(w, r, "", time.Date(2026, 10, 21, 7, 28, 0, 0, time.UTC), bytes.NewReader(largePayloadA))
			case string(abortID):
				w.Header().Set("Content-Type", "video/mp4")
				if r.Header.Get("Range") == "bytes=0-524287" && !abortMutated.Load() {
					// Serve version A for chunk 0, then mutate to version B before continuation opens.
					w.Header().Set("ETag", `"vA"`)
					abortMutated.Store(true)
					http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(largePayloadA))
					return
				}
				w.Header().Set("ETag", `"vB"`)
				http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(largePayloadB))
			default:
				http.NotFound(w, r)
			}
		}

		s, _, _ := newRangeTestEnv(t, store)
		var info model.Channel
		channeltest.Connect(t, s.channels.(*channel.Service), src, func(_ context.Context, ch model.Channel) (model.Channel, error) {
			info = ch
			return ch, nil
		})
		for _, id := range []base.FileID{smallID, largeID, abortID} {
			if err := store.CreateFile(t.Context(), &model.File{
				ID:        id,
				Role:      model.FileRoleKnown,
				ChannelID: info.ID,
				Size:      -1,
			}); err != nil {
				t.Fatal(err)
			}
		}

		srv := httptest.NewServer(s.Handler())
		defer srv.Close()

		// 1. Cold bytes=0- for <= 512 KiB file returns complete 206.
		reqSmall, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/files/"+string(smallID)+".mp4", nil)
		reqSmall.Header.Set("Range", "bytes=0-")
		respSmall, err := srv.Client().Do(reqSmall)
		if err != nil {
			t.Fatalf("small bytes=0-: %v", err)
		}
		bodySmall, err := io.ReadAll(respSmall.Body)
		_ = respSmall.Body.Close()
		if err != nil || respSmall.StatusCode != http.StatusPartialContent ||
			respSmall.Header.Get("Content-Range") != fmt.Sprintf("bytes 0-%d/%d", len(smallPayload)-1, len(smallPayload)) ||
			!bytes.Equal(bodySmall, smallPayload) {
			t.Fatalf("small bytes=0-: code=%d cr=%q len=%d err=%v", respSmall.StatusCode, respSmall.Header.Get("Content-Range"), len(bodySmall), err)
		}

		// 2. Cold bytes=0- for > 512 KiB file returns full 206 and streams chunk 0 + validated continuation.
		reqLarge, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/files/"+string(largeID)+".mp4", nil)
		reqLarge.Header.Set("Range", "bytes=0-")
		respLarge, err := srv.Client().Do(reqLarge)
		if err != nil {
			t.Fatalf("large bytes=0-: %v", err)
		}
		bodyLarge, err := io.ReadAll(respLarge.Body)
		_ = respLarge.Body.Close()
		if err != nil || respLarge.StatusCode != http.StatusPartialContent ||
			respLarge.Header.Get("Content-Range") != fmt.Sprintf("bytes 0-%d/%d", len(largePayloadA)-1, len(largePayloadA)) ||
			respLarge.ContentLength != int64(len(largePayloadA)) ||
			!bytes.Equal(bodyLarge, largePayloadA) {
			t.Fatalf("large bytes=0-: code=%d cr=%q cl=%d len=%d err=%v", respLarge.StatusCode, respLarge.Header.Get("Content-Range"), respLarge.ContentLength, len(bodyLarge), err)
		}

		// 3. C-1 abort: ETag changes between chunk 0 and continuation -> HTTP stream aborts without splicing B.
		reqAbort, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/files/"+string(abortID)+".mp4", nil)
		reqAbort.Header.Set("Range", "bytes=0-")
		respAbort, err := srv.Client().Do(reqAbort)
		if err != nil {
			t.Fatalf("abort bytes=0- request: %v", err)
		}
		bodyAbort, readErr := io.ReadAll(respAbort.Body)
		_ = respAbort.Body.Close()
		if readErr == nil {
			t.Fatalf("mismatched continuation should abort HTTP stream, but read completed with len=%d", len(bodyAbort))
		}
		if bytes.Contains(bodyAbort, []byte("B")) {
			t.Fatal("HTTP stream spliced bytes from mismatched version B")
		}

		// Next request after eviction cleanly fetches version B completely.
		reqFresh, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/files/"+string(abortID)+".mp4", nil)
		reqFresh.Header.Set("Range", "bytes=0-")
		respFresh, err := srv.Client().Do(reqFresh)
		if err != nil {
			t.Fatalf("post-abort fresh bytes=0-: %v", err)
		}
		bodyFresh, err := io.ReadAll(respFresh.Body)
		_ = respFresh.Body.Close()
		if err != nil || respFresh.StatusCode != http.StatusPartialContent || !bytes.Equal(bodyFresh, largePayloadB) {
			t.Fatalf("post-abort fresh bytes=0-: code=%d len=%d err=%v", respFresh.StatusCode, len(bodyFresh), err)
		}
	})
}

type pauseAtBytesWriter struct {
	http.ResponseWriter
	limit   int64
	written int64
	paused  chan struct{}
	release chan struct{}
	once    sync.Once
}

func (w *pauseAtBytesWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	w.written += int64(n)
	if err == nil && w.written >= w.limit {
		w.once.Do(func() {
			if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
				flusher.Flush()
			}
			close(w.paused)
			<-w.release
		})
	}
	return n, err
}

func (w *pauseAtBytesWriter) Flush() {
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (w *pauseAtBytesWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func TestPublicFileRangeCacheOpenZeroReconnectAbortsWithoutValidators(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		const size = 700 << 10
		dataA := bytes.Repeat([]byte("A"), size)
		dataB := bytes.Repeat([]byte("B"), size)
		fileID := base.NewFileID()

		var aRangesMu sync.Mutex
		var aRanges []string
		srcA := &rawStatusSource{account: "m1-open-reconnect"}
		srcA.handler = func(w http.ResponseWriter, r *http.Request) {
			if !strings.HasPrefix(r.URL.Path, "/files/") {
				http.NotFound(w, r)
				return
			}
			aRangesMu.Lock()
			aRanges = append(aRanges, r.Header.Get("Range"))
			aRangesMu.Unlock()
			w.Header().Set("Content-Type", "video/mp4")
			// Intentionally no ETag and no Last-Modified.
			http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(dataA))
		}

		s, _, _ := newRangeTestEnv(t, store)
		chSvc := s.channels.(*channel.Service)
		var info model.Channel
		sessA := channeltest.Connect(t, chSvc, srcA, func(_ context.Context, ch model.Channel) (model.Channel, error) {
			info = ch
			return ch, nil
		})
		if err := store.CreateFile(t.Context(), &model.File{
			ID:        fileID,
			Role:      model.FileRoleKnown,
			ChannelID: info.ID,
			Size:      -1,
		}); err != nil {
			t.Fatal(err)
		}

		paused := make(chan struct{})
		release := make(chan struct{})
		var gateActive atomic.Bool
		gateActive.Store(true)
		innerHandler := s.Handler()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if gateActive.CompareAndSwap(true, false) {
				pw := &pauseAtBytesWriter{
					ResponseWriter: w,
					limit:          512 << 10,
					paused:         paused,
					release:        release,
				}
				innerHandler.ServeHTTP(pw, r)
				return
			}
			innerHandler.ServeHTTP(w, r)
		}))
		defer srv.Close()

		type readResult struct {
			status int
			body   []byte
			err    error
		}
		resCh := make(chan readResult, 1)
		go func() {
			req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/files/"+string(fileID)+".mp4", nil)
			req.Header.Set("Range", "bytes=0-")
			resp, err := srv.Client().Do(req)
			if err != nil {
				resCh <- readResult{err: err}
				return
			}
			body, readErr := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			resCh <- readResult{status: resp.StatusCode, body: body, err: readErr}
		}()

		select {
		case <-paused:
		case <-time.After(5 * time.Second):
			t.Fatal("handler did not pause after flushing chunk 0")
		}

		// Disconnect channel A and wait until offline (triggers InvalidateChannel).
		if err := sessA.Close(); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(5 * time.Second)
		for chSvc.IsOnline(info.ID) {
			if time.Now().After(deadline) {
				t.Fatal("channel A did not go offline")
			}
			time.Sleep(10 * time.Millisecond)
		}

		// Reconnect same account with equal-length file B, also lacking ETag and Last-Modified.
		var bRangesMu sync.Mutex
		var bRanges []string
		srcB := &rawStatusSource{account: "m1-open-reconnect"}
		srcB.handler = func(w http.ResponseWriter, r *http.Request) {
			if !strings.HasPrefix(r.URL.Path, "/files/") {
				http.NotFound(w, r)
				return
			}
			bRangesMu.Lock()
			bRanges = append(bRanges, r.Header.Get("Range"))
			bRangesMu.Unlock()
			w.Header().Set("Content-Type", "video/mp4")
			http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(dataB))
		}
		_ = channeltest.Connect(t, chSvc, srcB, nil)
		deadline = time.Now().Add(5 * time.Second)
		for !chSvc.IsOnline(info.ID) {
			if time.Now().After(deadline) {
				t.Fatal("channel B did not come online")
			}
			time.Sleep(10 * time.Millisecond)
		}

		// Release the paused Write; continuation must abort instead of splicing A + B.
		close(release)

		var res readResult
		select {
		case res = <-resCh:
		case <-time.After(5 * time.Second):
			t.Fatal("client request did not finish after release")
		}

		if res.err == nil {
			t.Fatalf("expected interrupted stream after channel reconnect, got complete response: status=%d len=%d", res.status, len(res.body))
		}
		countA := bytes.Count(res.body, []byte("A"))
		countB := bytes.Count(res.body, []byte("B"))
		if countA != 512<<10 || countB != 0 {
			t.Fatalf("unexpected spliced bytes: A=%d B=%d total=%d err=%v, want A=524288 B=0", countA, countB, len(res.body), res.err)
		}
		bRangesMu.Lock()
		gotBRanges := append([]string(nil), bRanges...)
		bRangesMu.Unlock()
		if len(gotBRanges) != 0 {
			t.Fatalf("stale continuation queried replacement channel B ranges=%v, want none", gotBRanges)
		}

		// Subsequent fresh request cleanly downloads complete file B.
		reqFresh, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/files/"+string(fileID)+".mp4", nil)
		reqFresh.Header.Set("Range", "bytes=0-")
		respFresh, err := srv.Client().Do(reqFresh)
		if err != nil {
			t.Fatalf("fresh bytes=0- on B: %v", err)
		}
		bodyFresh, err := io.ReadAll(respFresh.Body)
		_ = respFresh.Body.Close()
		if err != nil || respFresh.StatusCode != http.StatusPartialContent || !bytes.Equal(bodyFresh, dataB) {
			t.Fatalf("fresh bytes=0- on B: code=%d len=%d err=%v", respFresh.StatusCode, len(bodyFresh), err)
		}
	})
}
