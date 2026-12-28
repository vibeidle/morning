package http

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/mediaref"
)

type locateHTTPTestSource struct {
	account      string
	mu           sync.RWMutex
	files        map[string]string
	resolveDelay time.Duration
	onResolve    func()
	resolveCalls atomic.Int64
	fileCalls    atomic.Int64
}

func (s *locateHTTPTestSource) Info(context.Context) (model.Channel, error) {
	return model.Channel{ChannelType: "mock", AccountID: s.account}, nil
}

func (s *locateHTTPTestSource) ToolNames() []string {
	return []string{channelclient.ToolFileResolve}
}

func (s *locateHTTPTestSource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/call" {
		var call channelclient.ToolRequest
		var req channelclient.FileResolveReq
		if json.UnmarshalRead(r.Body, &call) != nil || call.Name != channelclient.ToolFileResolve || json.Unmarshal(call.Arguments, &req) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		s.resolveCalls.Add(1)
		s.mu.RLock()
		delay := s.resolveDelay
		onResolve := s.onResolve
		s.mu.RUnlock()
		if onResolve != nil {
			onResolve()
		}
		if delay > 0 {
			timer := time.NewTimer(delay)
			defer timer.Stop()
			select {
			case <-timer.C:
			case <-r.Context().Done():
				return
			}
		}
		s.mu.RLock()
		items := make([]channelclient.FileResolveItem, len(req.Refs))
		for i, raw := range req.Refs {
			items[i].Ref = raw
			ref, err := mediaref.Parse(raw)
			if err != nil {
				items[i].Error = model.FileErrorInvalid
				continue
			}
			if _, ok := s.files[ref.FileID]; !ok {
				items[i].Error = model.FileErrorNotFound
			}
		}
		s.mu.RUnlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.MarshalWrite(w, map[string]any{"code": "ok", "data": channelclient.FileResolveResp{Items: items}})
		return
	}

	s.fileCalls.Add(1)
	id := strings.TrimPrefix(r.URL.Path, "/files/")
	if dot := strings.IndexByte(id, '.'); dot >= 0 {
		id = id[:dot]
	}
	if slash := strings.IndexByte(id, '/'); slash >= 0 {
		id = id[:slash]
	}
	s.mu.RLock()
	body, ok := s.files[id]
	s.mu.RUnlock()
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	if r.Method == http.MethodHead {
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(body)))
		w.WriteHeader(http.StatusOK)
		return
	}
	_, _ = w.Write([]byte(body))
}

func TestPublicFileLookupForReadStormZeroToolCallsAndCancelIsolation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		fileID := base.NewFileID()
		started := make(chan struct{}, 1)
		release := make(chan struct{})
		src := &locateHTTPTestSource{
			account: "storm-owner",
			files:   map[string]string{string(fileID): "png-image-payload"},
			onResolve: func() {
				select {
				case started <- struct{}{}:
				default:
				}
				<-release
			},
		}
		s, _, _ := newRangeTestEnv(t, store)
		chSvc := s.channels.(*channel.Service)
		channeltest.Connect(t, chSvc, src, nil)

		beforeCalls, err := store.ToolCalls(t.Context(), model.ToolCallFilter{}, model.Page{Limit: 100})
		if err != nil {
			t.Fatal(err)
		}

		const total = 20
		var wg sync.WaitGroup
		cancelCtx, cancel := context.WithCancel(t.Context())
		firstDone := make(chan int, 1)
		wg.Go(func() {
			w := doRangeRequest(s, cancelCtx, http.MethodGet, "/files/"+string(fileID)+".png", nil)
			firstDone <- w.Code
		})

		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("first file.resolve did not start")
		}

		errs := make(chan error, total-1)
		for i := 1; i < total; i++ {
			idx := i
			wg.Go(func() {
				w := doRangeRequest(s, t.Context(), http.MethodGet, "/files/"+string(fileID)+".png", nil)
				if w.Code != http.StatusOK || w.Body.String() != "png-image-payload" {
					errs <- fmt.Errorf("req %d: status=%d body=%q", idx, w.Code, w.Body.String())
				}
			})
		}

		// Give other waiters a moment to queue on singleflight, then cancel the first caller.
		time.Sleep(15 * time.Millisecond)
		cancel()
		<-firstDone

		close(release)
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatal(err)
		}

		if got := src.resolveCalls.Load(); got != 1 {
			t.Fatalf("concurrent 20 GETs triggered %d file.resolve calls, want 1", got)
		}
		afterCalls, err := store.ToolCalls(t.Context(), model.ToolCallFilter{}, model.Page{Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		if len(afterCalls) != len(beforeCalls) {
			t.Fatalf("GET /files/* wrote %d new tool_calls rows (%+v), want 0", len(afterCalls)-len(beforeCalls), afterCalls)
		}
		fileResolveCalls, err := store.ToolCalls(t.Context(), model.ToolCallFilter{Name: channelclient.ToolFileResolve}, model.Page{Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		if len(fileResolveCalls) != 0 {
			t.Fatalf("GET /files/* wrote %d file.resolve tool_calls rows, want 0", len(fileResolveCalls))
		}
		if persisted, err := store.File(t.Context(), fileID); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("GET /files/* persisted ownership in DB: %+v, %v", persisted, err)
		}

		// Follow-up GET and HEAD hit the in-memory location cache (still 1 resolve call, 0 tool_calls).
		wGet := doRangeRequest(s, t.Context(), http.MethodGet, "/files/"+string(fileID)+".png", nil)
		if wGet.Code != http.StatusOK || wGet.Body.String() != "png-image-payload" {
			t.Fatalf("cached GET: status=%d body=%q", wGet.Code, wGet.Body.String())
		}
		wHead := doRangeRequest(s, t.Context(), http.MethodHead, "/files/"+string(fileID)+".png", nil)
		if wHead.Code != http.StatusOK || wHead.Body.Len() != 0 {
			t.Fatalf("cached HEAD: status=%d len=%d", wHead.Code, wHead.Body.Len())
		}
		if got := src.resolveCalls.Load(); got != 1 {
			t.Fatalf("follow-up GET/HEAD triggered extra discovery: resolveCalls=%d, want 1", got)
		}
	})
}

func TestPublicFileLocatedCacheStale404AndOfflineEvictsAndRediscovers(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		fileID := base.NewFileID()
		srcA := &locateHTTPTestSource{
			account: "stale-a",
			files:   map[string]string{string(fileID): "from-channel-a"},
		}
		srcB := &locateHTTPTestSource{
			account: "stale-b",
			files:   map[string]string{},
		}
		s, _, _ := newRangeTestEnv(t, store)
		chSvc := s.channels.(*channel.Service)
		var infoA model.Channel
		sessA := channeltest.Connect(t, chSvc, srcA, func(_ context.Context, ch model.Channel) (model.Channel, error) {
			infoA = ch
			return ch, nil
		})
		channeltest.Connect(t, chSvc, srcB, nil)

		path := "/files/" + string(fileID) + ".png"
		// Warm locatedCache with Channel A.
		w1 := doRangeRequest(s, t.Context(), http.MethodGet, path, nil)
		if w1.Code != http.StatusOK || w1.Body.String() != "from-channel-a" {
			t.Fatalf("initial GET: status=%d body=%q", w1.Code, w1.Body.String())
		}

		// Move file from Channel A (now 404) to Channel B.
		srcA.mu.Lock()
		delete(srcA.files, string(fileID))
		srcA.mu.Unlock()
		srcB.mu.Lock()
		srcB.files[string(fileID)] = "from-channel-b"
		srcB.mu.Unlock()

		// Cached hit on A gets 404 -> evicts A -> re-discovers B -> succeeds!
		w2 := doRangeRequest(s, t.Context(), http.MethodGet, path, nil)
		if w2.Code != http.StatusOK || w2.Body.String() != "from-channel-b" {
			t.Fatalf("stale 404 recovery GET: status=%d body=%q, want 200 from-channel-b", w2.Code, w2.Body.String())
		}

		// Move file back to A (B now returns 404), verify HEAD also evicts and re-discovers.
		srcB.mu.Lock()
		delete(srcB.files, string(fileID))
		srcB.mu.Unlock()
		srcA.mu.Lock()
		srcA.files[string(fileID)] = "back-on-a"
		srcA.mu.Unlock()

		wHead := doRangeRequest(s, t.Context(), http.MethodHead, path, nil)
		if wHead.Code != http.StatusOK || wHead.Header().Get("Content-Length") != fmt.Sprintf("%d", len("back-on-a")) {
			t.Fatalf("stale 404 recovery HEAD: status=%d cl=%q", wHead.Code, wHead.Header().Get("Content-Length"))
		}

		// Disconnect Channel A (triggers InvalidateChannel) while B holds the file -> re-discovers B.
		srcB.mu.Lock()
		srcB.files[string(fileID)] = "after-a-disconnect"
		srcB.mu.Unlock()
		if err := sessA.Close(); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(3 * time.Second)
		for chSvc.IsOnline(infoA.ID) {
			if time.Now().After(deadline) {
				t.Fatal("channel A did not go offline")
			}
			time.Sleep(10 * time.Millisecond)
		}

		w3 := doRangeRequest(s, t.Context(), http.MethodGet, path, nil)
		if w3.Code != http.StatusOK || w3.Body.String() != "after-a-disconnect" {
			t.Fatalf("post-disconnect GET: status=%d body=%q", w3.Code, w3.Body.String())
		}
	})
}
