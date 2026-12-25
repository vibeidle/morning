package channel

import (
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"

	"net/http/httptest"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/tunnel"
)

type epochBarrierSource struct {
	mu      sync.Mutex
	account string
	items   []channelclient.SessionResp
	barrier bool
	ready   chan struct{}
	release chan struct{}
}

func (e *epochBarrierSource) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/tools" {
		specs := []channelclient.ToolSpec{
			{Name: channelclient.ToolChannelInfo},
			{Name: channelclient.ToolSessionList, InputSchema: jsontext.Value(`{"type":"object","properties":{"after":{"type":"string"},"limit":{"type":"integer"}},"additionalProperties":false}`)},
		}
		data, _ := json.Marshal(map[string]any{"items": specs})
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"code":"ok","data":%s}`, data)
		return
	}
	var req channelclient.ToolRequest
	_ = json.UnmarshalRead(r.Body, &req)
	w.Header().Set("Content-Type", "application/json")
	if req.Name == channelclient.ToolChannelInfo {
		self := "self"
		data, _ := json.Marshal(channelclient.InfoResp{SelfID: &self})
		fmt.Fprintf(w, `{"code":"ok","data":%s}`, data)
		return
	}
	if req.Name == channelclient.ToolSessionList {
		e.mu.Lock()
		snap := slices.Clone(e.items)
		wait := e.barrier
		if wait {
			e.barrier = false
		}
		e.mu.Unlock()
		if wait {
			close(e.ready)
			select {
			case <-e.release:
			case <-r.Context().Done():
				return
			}
		}
		data, _ := json.Marshal(channelclient.SessionPage{Items: snap})
		fmt.Fprintf(w, `{"code":"ok","data":%s}`, data)
		return
	}
	w.WriteHeader(http.StatusNotFound)
}

// TestM3EpochBarrierPreventsCrossEpochSingleflightCoalescing verifies callers after invalidateChannelCaches never coalesce onto an in-flight pre-invalidation scan.
func TestM3EpochBarrierPreventsCrossEpochSingleflightCoalescing(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		admin := &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin, Admin: true}
		ctx := auth.WithPrincipal(t.Context(), admin)
		now := time.Now().UTC().Truncate(time.Second)

		svc, err := New(4, ToolConfig{Timeout: 2 * time.Second, TimeoutMax: 600 * time.Second, RetentionDays: 7, RetentionCount: 100000}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = svc.Close() })

		ready := make(chan struct{})
		release := make(chan struct{})
		releaseOnce := sync.OnceFunc(func() { close(release) })
		defer releaseOnce()

		src := &epochBarrierSource{
			account: "m3-same-conn-epoch",
			items:   []channelclient.SessionResp{{ID: "old", ContactID: "alice", Name: "Old", LastMessageTime: now}},
			barrier: true,
			ready:   ready,
			release: release,
		}
		reg, err := svc.Register(ctx, "", true, model.Channel{ChannelType: "discord", AccountID: src.account, Finger: "f1"})
		if err != nil {
			t.Fatal(err)
		}
		chID := base.ChannelID(reg.ChannelID)
		connected := make(chan error, 1)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			connected <- svc.Connect(r.Context(), chID, "f1", func() (*tunnel.Session, error) { return tunnel.Upgrade(w, r) })
		}))
		t.Cleanup(srv.Close)
		sess, err := tunnel.Dial(ctx, srv.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		peer := &http.Server{Handler: http.HandlerFunc(src.serveHTTP)}
		go func() { _ = sess.Serve(peer) }()
		t.Cleanup(func() {
			_ = peer.Close()
			_ = sess.Close()
		})
		if err := <-connected; err != nil {
			t.Fatal(err)
		}

		var wg sync.WaitGroup
		var first []model.Session
		var firstErr error
		wg.Go(func() {
			first, _, firstErr = svc.ListIdentitySessionsOnline(ctx, chID, model.IdentityKindContact, "alice", 20)
		})
		<-ready

		svc.invalidateChannelCaches(chID)
		src.mu.Lock()
		src.items = []channelclient.SessionResp{{ID: "new", ContactID: "alice", Name: "New", LastMessageTime: now}}
		src.mu.Unlock()

		second, complete, err := svc.ListIdentitySessionsOnline(ctx, chID, model.IdentityKindContact, "alice", 20)
		if err != nil || !complete || len(second) != 1 || second[0].ID != "new" {
			t.Fatalf("post-invalidation caller must read new session without waiting on old scan, got %+v complete=%v err=%v", second, complete, err)
		}

		releaseOnce()
		wg.Wait()
		if firstErr != nil || len(first) != 1 || first[0].ID != "new" {
			t.Fatalf("superseded caller must retry on new epoch and return new, got %+v err=%v", first, firstErr)
		}

		third, complete, err := svc.ListIdentitySessionsOnline(ctx, chID, model.IdentityKindContact, "alice", 20)
		if err != nil || !complete || len(third) != 1 || third[0].ID != "new" {
			t.Fatalf("warm catalog must keep new session, got %+v complete=%v err=%v", third, complete, err)
		}
	})
}
