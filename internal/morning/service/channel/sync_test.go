package channel

import (
	"context"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/vibeidle/morning/internal/base/channelclient"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/events"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/tunnel"
)

func TestBusyDeltaRequiresReconciliation(t *testing.T) {
	t.Parallel()
	s := &Service{gates: make(map[string]*gate)}
	release, err := s.acquire(t.Context(), "channel", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.applySyncDelta(t.Context(), "channel", model.SyncDelta{Seq: 1}); !errors.Is(err, base.ErrSyncInvalid) {
		t.Fatal(err)
	}
	release()
	if err := s.applySyncDelta(t.Context(), "channel", model.SyncDelta{FullSyncRequired: true}); !errors.Is(err, base.ErrSyncInvalid) {
		t.Fatal("full sync signal needs no sequence", err)
	}
}

func newSyncSession(t *testing.T) *tunnel.Session {
	t.Helper()
	accepted := make(chan *tunnel.Session, 1)
	var started atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if started.Swap(true) {
			w.WriteHeader(http.StatusConflict)
			return
		}
		session, err := tunnel.Upgrade(w, r)
		if err != nil {
			t.Error(err)
		}
		accepted <- session
	}))
	defer server.Close()
	peer, err := tunnel.Dial(t.Context(), server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = peer.Close() })
	session := <-accepted
	if session == nil {
		t.Fatal("missing tunnel session")
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func TestSyncListensWithoutParsingNotification(t *testing.T) {
	databasetest.Serial("synctest bubble owns timers and goroutine lifecycle")
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		session := newSyncSession(t)
		synctest.Test(t, func(t *testing.T) {
			hub, err := events.New()
			if err != nil {
				t.Fatal(err)
			}
			defer hub.Close()
			s, err := New(1, ToolConfig{Timeout: time.Second}, store, nil, hub)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			reg, err := s.Register(t.Context(), "", true, model.Channel{ChannelType: "mock", AccountID: "notification", Finger: "fixture"})
			if err != nil {
				t.Fatal(err)
			}
			id := base.ChannelID(reg.ChannelID)
			name := "baseline"
			transport := streamTransport(func(r *http.Request) (*http.Response, error) {
				body := fmt.Sprintf("id: 1\nevent: sync.header\ndata: {\"seq\":1}\n\nid: 2\nevent: sync.contact\ndata: {\"id\":\"alice\",\"name\":%q}\n\nid: 3\nevent: sync.trailer\ndata: {\"seq\":1,\"contacts\":1}\n\nid: 4\nevent: done\ndata: {}\n\n", name)
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			s.mu.Lock()
			binding := s.bindings[id]
			binding.ready, binding.session, binding.client = true, session, channelclient.New(transport, time.Second)
			s.tools[id] = toolCache{items: []cachedTool{{spec: channelclient.ToolSpec{Name: channelclient.ToolSyncPull}}}}
			s.mu.Unlock()
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() { defer close(done); s.RunConnected(ctx, binding.info) }()
			defer func() { cancel(); <-done }()
			synctest.Wait()
			assertContact := func(want string) {
				t.Helper()
				row, err := store.Contact(t.Context(), string(id), "alice")
				if err != nil || row.Name != want {
					t.Fatalf("notification sync contact = %+v, %v; want name %q", row, err, want)
				}
			}
			assertContact("baseline")
			stale, stop := context.WithCancel(t.Context())
			stop()
			s.RunConnected(stale, binding.info)
			name = "after-full-sync-delta"
			if err := s.Heartbeat(id, "fixture"); err != nil {
				t.Fatal(err)
			}
			if err := s.WithSession(t.Context(), id, "fixture", func(sctx context.Context, _ model.Channel) error {
				res, err := s.ReportEventBatch(sctx, []base.ChannelEvent{
					{Type: event.SyncDelta, Data: []byte(`{"fullSyncRequired":true}`)},
					{Type: "contact.updated", Data: []byte(`{"futureFormat":true}`)},
					{Type: "group.updated", Data: []byte(`{"futureFormat":true}`)},
				})
				if err != nil {
					return err
				}
				if len(res) != 3 || res[0].Notification != "conflict" || res[1].Notification != event.Rejected || res[2].Notification != event.Rejected {
					t.Fatalf("unexpected sync/closed-prefix results: %+v", res)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			time.Sleep(30 * time.Second)
			synctest.Wait()
			assertContact("after-full-sync-delta")
		})
	})
}

func TestDiscontinuousDeltaPreservesDataAndSequence(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		resource, err := store.EnsureChannel(t.Context(), "mock", "stale")
		if err != nil {
			t.Fatal(err)
		}
		err = store.ApplySyncStream(t.Context(), resource.ID, db.SyncCommit{Full: true, Seq: 10, Scopes: []string{"contacts", "groups", "members"}}, func() (db.SyncChange, error) { return db.SyncChange{}, io.EOF })
		if err != nil {
			t.Fatal(err)
		}
		s := &Service{store: store, gates: make(map[string]*gate)}
		for _, seq := range []int64{10, 9, 12} {
			err := s.applySyncDelta(t.Context(), string(resource.ID), model.SyncDelta{Seq: seq, Contacts: []model.Contact{{ID: "must-not-apply", Name: "rejected"}}})
			if seq == 10 && !errors.Is(err, errSyncDuplicate) || seq != 10 && !errors.Is(err, base.ErrSyncInvalid) {
				t.Fatal(seq, err)
			}
			if _, err := store.Contact(t.Context(), string(resource.ID), "must-not-apply"); !errors.Is(err, errors.ErrNotFound) {
				t.Fatal("duplicate or discontinuous delta modified data", err)
			}
		}
		state, err := store.SyncState(t.Context(), resource.ID)
		if err != nil || state.LastAppliedSeq != 10 {
			t.Fatal(state, err)
		}
		if err := s.applySyncDelta(t.Context(), string(resource.ID), model.SyncDelta{Seq: 11, Contacts: []model.Contact{{ID: "accepted", Name: "next"}}}); err != nil {
			t.Fatal(err)
		}
		row, err := store.Contact(t.Context(), string(resource.ID), "accepted")
		if err != nil || row.Name != "next" {
			t.Fatal(row, err)
		}
		state, err = store.SyncState(t.Context(), resource.ID)
		if err != nil || state.LastAppliedSeq != 11 {
			t.Fatal(state, err)
		}
	})
}

func TestSyncConcurrencyWaitCanBeCancelled(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := &Service{gates: make(map[string]*gate), syncSlots: make(chan struct{}, 2)}
		s.syncSlots <- struct{}{}
		s.syncSlots <- struct{}{}
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
		defer cancel()
		if _, err := s.Sync(ctx, string(base.NewChannelID()), true); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
	})
}

func TestSyncSequenceAtInt64Limit(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		resource, err := store.EnsureChannel(t.Context(), "mock", "seq-limit")
		if err != nil {
			t.Fatal(err)
		}
		err = store.ApplySyncStream(t.Context(), resource.ID, db.SyncCommit{Full: true, Seq: math.MaxInt64 - 1, Scopes: []string{"contacts", "groups", "members"}}, func() (db.SyncChange, error) { return db.SyncChange{}, io.EOF })
		if err != nil {
			t.Fatal(err)
		}
		s := &Service{store: store, gates: make(map[string]*gate)}
		for attempt := range 2 {
			err := s.applySyncDelta(t.Context(), string(resource.ID), model.SyncDelta{Seq: math.MaxInt64})
			if attempt == 0 && err != nil || attempt == 1 && !errors.Is(err, errSyncDuplicate) {
				t.Fatal(err)
			}
		}
		if err := s.applySyncDelta(t.Context(), string(resource.ID), model.SyncDelta{Seq: 1}); !errors.Is(err, base.ErrSyncInvalid) {
			t.Fatal("wrapped sequence accepted", err)
		}
		state, err := store.SyncState(t.Context(), resource.ID)
		if err != nil || state.LastAppliedSeq != math.MaxInt64 {
			t.Fatal(state, err)
		}
	})
}
