package channel

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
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

func syncStreamResponse(seq int64, name string) *http.Response {
	body := fmt.Sprintf("id: 1\nevent: sync.header\ndata: {\"seq\":%d}\n\nid: 2\nevent: sync.contact\ndata: {\"id\":\"alice\",\"name\":%q}\n\nid: 3\nevent: sync.trailer\ndata: {\"seq\":%d,\"contacts\":1}\n\nid: 4\nevent: done\ndata: {}\n\n", seq, name, seq)
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func advancePastPeriodicSlot(id base.ChannelID) {
	// Move virtual time just past this channel's hourly slot so short observation windows
	// cannot collide with a random channel ID's periodic reconciliation timer.
	time.Sleep(time.Until(nextPeriodicSync(time.Now(), string(id))) + time.Second)
}

func parseSyncRefreshFlag(t *testing.T, r *http.Request) bool {
	t.Helper()
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		t.Fatalf("read sync request body: %v", err)
	}
	var req struct {
		Arguments struct {
			Refresh bool `json:"refresh"`
		} `json:"arguments"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		t.Fatalf("decode sync request %q: %v", string(raw), err)
	}
	return req.Arguments.Refresh
}

func TestRunConnectedFailureBackoffIgnoresDeltaConflictsAndCapsAtFiveMinutes(t *testing.T) {
	databasetest.Serial("synctest bubble owns timers and goroutine lifecycle")
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		session := newSyncSession(t)
		synctest.Test(t, func(t *testing.T) {
			hub, err := events.New()
			if err != nil {
				t.Fatal(err)
			}
			defer hub.Close()
			s, err := New(1, ToolConfig{Timeout: time.Minute}, store, nil, hub)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			reg, err := s.Register(t.Context(), "", true, model.Channel{ChannelType: "mock", AccountID: "backoff-conflict", Finger: "fixture"})
			if err != nil {
				t.Fatal(err)
			}
			id := base.ChannelID(reg.ChannelID)

			var mu sync.Mutex
			var callTimes []time.Time
			var refreshFlags []bool
			var holdNext bool
			entered := make(chan struct{}, 1)
			release := make(chan struct{})
			transport := streamTransport(func(r *http.Request) (*http.Response, error) {
				refresh := parseSyncRefreshFlag(t, r)
				mu.Lock()
				callTimes = append(callTimes, time.Now())
				refreshFlags = append(refreshFlags, refresh)
				hold := holdNext
				holdNext = false
				mu.Unlock()
				if hold {
					entered <- struct{}{}
					select {
					case <-release:
					case <-r.Context().Done():
						return nil, r.Context().Err()
					}
				}
				return &http.Response{
					StatusCode: http.StatusInternalServerError,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"code":"common.internal","message":"boom"}`)),
				}, nil
			})
			s.mu.Lock()
			binding := s.bindings[id]
			binding.ready, binding.noHeartbeatExpiry, binding.session, binding.client = true, true, session, channelclient.New(transport, time.Minute)
			s.tools[id] = toolCache{items: []cachedTool{{spec: channelclient.ToolSpec{Name: channelclient.ToolSyncPull}}}}
			s.mu.Unlock()

			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() { defer close(done); s.RunConnected(ctx, binding.info) }()
			defer func() { cancel(); <-done }()

			synctest.Wait()

			// Expected failure retry backoff sequence: 1s -> 5s -> 30s -> 60s -> 300s -> 300s (capped).
			wantDelays := []time.Duration{
				time.Second,
				5 * time.Second,
				30 * time.Second,
				time.Minute,
				5 * time.Minute,
				5 * time.Minute,
			}
			for i, delay := range wantDelays {
				// Flood delta conflicts mid-backoff: must NOT interrupt wait or reset attempt.
				half := delay / 2
				time.Sleep(half)
				synctest.Wait()
				for _, delta := range []model.SyncDelta{{Seq: int64(i + 2)}, {FullSyncRequired: true}} {
					if err := s.applySyncDelta(t.Context(), string(id), delta); !errors.Is(err, base.ErrSyncInvalid) {
						t.Fatalf("step %d delta %+v err = %v, want ErrSyncInvalid", i, delta, err)
					}
				}
				synctest.Wait()

				mu.Lock()
				gotBefore := len(callTimes)
				mu.Unlock()
				if gotBefore != i+1 {
					t.Fatalf("step %d: delta conflict interrupted %v backoff early; calls=%d, want %d", i, delay, gotBefore, i+1)
				}

				time.Sleep(delay - half)
				synctest.Wait()

				mu.Lock()
				gotAfter := len(callTimes)
				mu.Unlock()
				if gotAfter != i+2 {
					t.Fatalf("step %d: sync did not retry after %v backoff; calls=%d, want %d", i, delay, gotAfter, i+2)
				}
			}

			mu.Lock()
			gotIntervals := make([]time.Duration, 0, len(callTimes)-1)
			for i := 1; i < len(callTimes); i++ {
				gotIntervals = append(gotIntervals, callTimes[i].Sub(callTimes[i-1]))
			}
			gotRefresh := slices.Clone(refreshFlags)
			mu.Unlock()
			if !slices.Equal(gotIntervals, wantDelays) {
				t.Fatalf("backoff intervals = %v, want %v", gotIntervals, wantDelays)
			}
			for i, r := range gotRefresh {
				if r {
					t.Fatalf("initial/retry call %d used refresh=true, want false", i)
				}
			}

			// Now in capped 300s backoff. Verify a tool-list invalidation merged with a delta conflict
			// interrupts the 300s wait and resets attempt back to 0 (next failure backs off 1s, not 300s).
			// Hold the next failed call briefly so Invalidate + applySyncDelta coalesce in syncWake
			// before RunConnected enters its backoff select, proving conflict does not overwrite toolsChanged.
			mu.Lock()
			holdNext = true
			mu.Unlock()

			// Wait 300s so the held call starts while attempt is still at the capped 300s level.
			time.Sleep(5 * time.Minute)
			<-entered
			s.Invalidate(string(id))
			if err := s.applySyncDelta(t.Context(), string(id), model.SyncDelta{Seq: 99}); !errors.Is(err, base.ErrSyncInvalid) {
				t.Fatalf("in-flight conflict delta err = %v, want ErrSyncInvalid", err)
			}
			mu.Lock()
			beforeReset := len(callTimes)
			mu.Unlock()
			close(release)
			synctest.Wait()

			// Cooldown from finished is 30s (much shorter than 300s backoff).
			time.Sleep(29 * time.Second)
			synctest.Wait()
			mu.Lock()
			duringCooldown := len(callTimes)
			mu.Unlock()
			if duringCooldown != beforeReset {
				t.Fatalf("tool invalidation skipped 30s cooldown from finished: calls=%d, want %d", duringCooldown, beforeReset)
			}

			time.Sleep(time.Second)
			synctest.Wait()
			mu.Lock()
			afterToolsWake := len(callTimes)
			mu.Unlock()
			if afterToolsWake != beforeReset+1 {
				t.Fatalf("tool invalidation merged with conflict did not interrupt 300s backoff: calls=%d, want %d", afterToolsWake, beforeReset+1)
			}

			// Because attempt was reset to 0, the next retry must fire after 1s (not 300s).
			time.Sleep(time.Second)
			synctest.Wait()
			mu.Lock()
			afterResetRetry := len(callTimes)
			mu.Unlock()
			if afterResetRetry != afterToolsWake+1 {
				t.Fatalf("attempt was not reset after tool invalidation: calls=%d, want %d", afterResetRetry, afterToolsWake+1)
			}
		})
	})
}

func TestRunConnectedCooldownMeasuredFromFinished(t *testing.T) {
	databasetest.Serial("synctest bubble owns timers and goroutine lifecycle")
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		session := newSyncSession(t)
		synctest.Test(t, func(t *testing.T) {
			hub, err := events.New()
			if err != nil {
				t.Fatal(err)
			}
			defer hub.Close()
			// Leave SyncCooldown zero to exercise the default 30s cooldown.
			s, err := New(1, ToolConfig{Timeout: 2 * time.Minute}, store, nil, hub)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			reg, err := s.Register(t.Context(), "", true, model.Channel{ChannelType: "mock", AccountID: "cooldown-finished", Finger: "fixture"})
			if err != nil {
				t.Fatal(err)
			}
			id := base.ChannelID(reg.ChannelID)

			var calls atomic.Int32
			transport := streamTransport(func(r *http.Request) (*http.Response, error) {
				n := calls.Add(1)
				if n == 1 {
					// Take 45s (> 30s cooldown) so cooldown based on started would be 0.
					time.Sleep(45 * time.Second)
					return syncStreamResponse(1, "slow-initial"), nil
				}
				return syncStreamResponse(3, "after-cooldown"), nil
			})
			s.mu.Lock()
			binding := s.bindings[id]
			binding.ready, binding.noHeartbeatExpiry, binding.session, binding.client = true, true, session, channelclient.New(transport, 2*time.Minute)
			s.tools[id] = toolCache{items: []cachedTool{{spec: channelclient.ToolSpec{Name: channelclient.ToolSyncPull}}}}
			s.mu.Unlock()

			advancePastPeriodicSlot(id)

			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() { defer close(done); s.RunConnected(ctx, binding.info) }()
			defer func() { cancel(); <-done }()

			time.Sleep(45 * time.Second)
			synctest.Wait()
			if got := calls.Load(); got != 1 {
				t.Fatalf("initial sync calls = %d, want 1", got)
			}

			// Trigger a valid conflict (seq 3 > LastAppliedSeq 1) right after the 45s sync finished.
			if err := s.applySyncDelta(t.Context(), string(id), model.SyncDelta{Seq: 3}); !errors.Is(err, base.ErrSyncInvalid) {
				t.Fatalf("applySyncDelta err = %v, want ErrSyncInvalid", err)
			}
			synctest.Wait()

			// Must still respect the full 30s cooldown from finished (not 0 from started).
			time.Sleep(29 * time.Second)
			synctest.Wait()
			if got := calls.Load(); got != 1 {
				t.Fatalf("sync ran before 30s cooldown from finished elapsed: calls=%d, want 1", got)
			}

			time.Sleep(time.Second)
			synctest.Wait()
			if got := calls.Load(); got != 2 {
				t.Fatalf("sync did not run once 30s cooldown from finished elapsed: calls=%d, want 2", got)
			}
		})
	})
}

func TestRunConnectedDropsStaleConflictSeqAfterSuccess(t *testing.T) {
	databasetest.Serial("synctest bubble owns timers and goroutine lifecycle")
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		session := newSyncSession(t)
		synctest.Test(t, func(t *testing.T) {
			hub, err := events.New()
			if err != nil {
				t.Fatal(err)
			}
			defer hub.Close()
			s, err := New(1, ToolConfig{Timeout: time.Minute}, store, nil, hub)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			reg, err := s.Register(t.Context(), "", true, model.Channel{ChannelType: "mock", AccountID: "stale-seq", Finger: "fixture"})
			if err != nil {
				t.Fatal(err)
			}
			id := base.ChannelID(reg.ChannelID)

			var calls atomic.Int32
			sync1Entered := make(chan struct{})
			sync1Release := make(chan struct{})
			sync2Entered := make(chan struct{})
			sync2Release := make(chan struct{})
			transport := streamTransport(func(r *http.Request) (*http.Response, error) {
				switch calls.Add(1) {
				case 1:
					close(sync1Entered)
					select {
					case <-sync1Release:
					case <-r.Context().Done():
						return nil, r.Context().Err()
					}
					return syncStreamResponse(10, "seq-10"), nil
				case 2:
					close(sync2Entered)
					select {
					case <-sync2Release:
					case <-r.Context().Done():
						return nil, r.Context().Err()
					}
					return syncStreamResponse(11, "seq-11"), nil
				default:
					return syncStreamResponse(12, "seq-12"), nil
				}
			})
			s.mu.Lock()
			binding := s.bindings[id]
			binding.ready, binding.noHeartbeatExpiry, binding.session, binding.client = true, true, session, channelclient.New(transport, time.Minute)
			s.tools[id] = toolCache{items: []cachedTool{{spec: channelclient.ToolSpec{Name: channelclient.ToolSyncPull}}}}
			s.mu.Unlock()

			advancePastPeriodicSlot(id)

			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() { defer close(done); s.RunConnected(ctx, binding.info) }()
			defer func() { cancel(); <-done }()

			<-sync1Entered
			// Queue stale conflicts (seq 5 and seq 10 <= committed 10) while sync #1 is in flight.
			for _, seq := range []int64{5, 10} {
				if err := s.applySyncDelta(t.Context(), string(id), model.SyncDelta{Seq: seq}); !errors.Is(err, base.ErrSyncInvalid) {
					t.Fatalf("in-flight delta seq %d err = %v, want ErrSyncInvalid", seq, err)
				}
			}
			close(sync1Release)
			synctest.Wait()

			// Even past the 30s cooldown, stale conflicts <= LastAppliedSeq (10) must NOT trigger a second full sync.
			time.Sleep(35 * time.Second)
			synctest.Wait()
			if got := calls.Load(); got != 1 {
				t.Fatalf("stale conflicts <= LastAppliedSeq triggered redundant sync: calls=%d, want 1", got)
			}

			// A conflict with seq 12 (> 10) MUST trigger sync #2 immediately (cooldown already passed).
			if err := s.applySyncDelta(t.Context(), string(id), model.SyncDelta{Seq: 12}); !errors.Is(err, base.ErrSyncInvalid) {
				t.Fatalf("delta seq 12 err = %v, want ErrSyncInvalid", err)
			}
			<-sync2Entered

			// While sync #2 (which will commit seq 11) is in flight, queue seq 12 then seq 9.
			// Max seq must be preserved as 12 (> 11), so sync #3 MUST run after cooldown.
			for _, seq := range []int64{12, 9} {
				if err := s.applySyncDelta(t.Context(), string(id), model.SyncDelta{Seq: seq}); !errors.Is(err, base.ErrSyncInvalid) {
					t.Fatalf("in-flight delta seq %d err = %v, want ErrSyncInvalid", seq, err)
				}
			}
			close(sync2Release)
			synctest.Wait()

			time.Sleep(30 * time.Second)
			synctest.Wait()
			if got := calls.Load(); got != 3 {
				t.Fatalf("higher conflict seq 12 (> 11) did not trigger follow-up sync: calls=%d, want 3", got)
			}
		})
	})
}

func TestRunConnectedToolsWakeNotOverwrittenByDeltaConflict(t *testing.T) {
	databasetest.Serial("synctest bubble owns timers and goroutine lifecycle")
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		session := newSyncSession(t)
		synctest.Test(t, func(t *testing.T) {
			hub, err := events.New()
			if err != nil {
				t.Fatal(err)
			}
			defer hub.Close()
			s, err := New(1, ToolConfig{Timeout: time.Minute}, store, nil, hub)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			reg, err := s.Register(t.Context(), "", true, model.Channel{ChannelType: "mock", AccountID: "tools-merge", Finger: "fixture"})
			if err != nil {
				t.Fatal(err)
			}
			id := base.ChannelID(reg.ChannelID)

			var calls atomic.Int32
			sync1Entered := make(chan struct{})
			sync1Release := make(chan struct{})
			transport := streamTransport(func(r *http.Request) (*http.Response, error) {
				switch calls.Add(1) {
				case 1:
					close(sync1Entered)
					select {
					case <-sync1Release:
					case <-r.Context().Done():
						return nil, r.Context().Err()
					}
					return syncStreamResponse(10, "first"), nil
				default:
					return syncStreamResponse(10, "after-tools"), nil
				}
			})
			s.mu.Lock()
			binding := s.bindings[id]
			binding.ready, binding.noHeartbeatExpiry, binding.session, binding.client = true, true, session, channelclient.New(transport, time.Minute)
			// Start WITHOUT ToolSyncPull declared so RunConnected parks waiting for tool invalidation.
			s.tools[id] = toolCache{}
			s.mu.Unlock()

			advancePastPeriodicSlot(id)

			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() { defer close(done); s.RunConnected(ctx, binding.info) }()
			defer func() { cancel(); <-done }()

			synctest.Wait()
			if got := calls.Load(); got != 0 {
				t.Fatalf("sync ran before sync.pull was declared: calls=%d", got)
			}

			// Declare sync.pull and send tool invalidation followed immediately by a conflict delta.
			s.mu.Lock()
			s.tools[id] = toolCache{items: []cachedTool{{spec: channelclient.ToolSpec{Name: channelclient.ToolSyncPull}}}}
			s.mu.Unlock()
			s.Invalidate(string(id))
			_ = s.applySyncDelta(t.Context(), string(id), model.SyncDelta{Seq: 5})

			<-sync1Entered

			// While sync #1 (committing seq 10) is in flight, send tool invalidation FIRST and a stale conflict
			// (seq 5 <= 10) SECOND. The stale conflict must NOT overwrite the toolsChanged flag.
			s.Invalidate(string(id))
			if err := s.applySyncDelta(t.Context(), string(id), model.SyncDelta{Seq: 5}); !errors.Is(err, base.ErrSyncInvalid) {
				t.Fatalf("in-flight delta err = %v, want ErrSyncInvalid", err)
			}
			close(sync1Release)
			synctest.Wait()

			time.Sleep(30 * time.Second)
			synctest.Wait()
			if got := calls.Load(); got != 2 {
				t.Fatalf("tools invalidation was lost/overwritten by stale delta conflict: calls=%d, want 2", got)
			}
		})
	})
}

func TestRunConnectedRefreshFlagExplicitlyPeriodicOnly(t *testing.T) {
	databasetest.Serial("synctest bubble owns timers and goroutine lifecycle")
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		session := newSyncSession(t)
		synctest.Test(t, func(t *testing.T) {
			hub, err := events.New()
			if err != nil {
				t.Fatal(err)
			}
			defer hub.Close()
			s, err := New(1, ToolConfig{Timeout: time.Minute}, store, nil, hub)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			reg, err := s.Register(t.Context(), "", true, model.Channel{ChannelType: "mock", AccountID: "refresh-policy", Finger: "fixture"})
			if err != nil {
				t.Fatal(err)
			}
			id := base.ChannelID(reg.ChannelID)

			var mu sync.Mutex
			var refreshFlags []bool
			transport := streamTransport(func(r *http.Request) (*http.Response, error) {
				refresh := parseSyncRefreshFlag(t, r)
				mu.Lock()
				refreshFlags = append(refreshFlags, refresh)
				call := len(refreshFlags)
				mu.Unlock()
				if call == 2 {
					// Fail the hourly periodic sync so we can verify its retry uses refresh=false.
					return &http.Response{
						StatusCode: http.StatusInternalServerError,
						Header:     http.Header{"Content-Type": {"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"code":"common.internal","message":"periodic boom"}`)),
					}, nil
				}
				return syncStreamResponse(int64(call), "ok"), nil
			})
			s.mu.Lock()
			binding := s.bindings[id]
			binding.ready, binding.noHeartbeatExpiry, binding.session, binding.client = true, true, session, channelclient.New(transport, time.Minute)
			s.tools[id] = toolCache{items: []cachedTool{{spec: channelclient.ToolSpec{Name: channelclient.ToolSyncPull}}}}
			s.mu.Unlock()

			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() { defer close(done); s.RunConnected(ctx, binding.info) }()
			defer func() { cancel(); <-done }()

			// Call 1: initial sync (refresh=false).
			synctest.Wait()

			// Advance to hourly periodic sync -> Call 2 (refresh=true), which fails.
			waitPeriodic := time.Until(nextPeriodicSync(time.Now(), string(id)))
			time.Sleep(waitPeriodic)
			synctest.Wait()

			// Retry after 1s -> Call 3 (refresh=false), which succeeds.
			time.Sleep(time.Second)
			synctest.Wait()

			// Conflict wake after cooldown -> Call 4 (refresh=false).
			time.Sleep(30 * time.Second)
			synctest.Wait()
			if err := s.applySyncDelta(t.Context(), string(id), model.SyncDelta{Seq: 10}); !errors.Is(err, base.ErrSyncInvalid) {
				t.Fatalf("delta err = %v, want ErrSyncInvalid", err)
			}
			synctest.Wait()

			mu.Lock()
			got := slices.Clone(refreshFlags)
			mu.Unlock()
			want := []bool{false, true, false, false}
			if !slices.Equal(got, want) {
				t.Fatalf("refresh flags = %v, want %v (initial=false, periodic=true, retry=false, conflict=false)", got, want)
			}
		})
	})
}

func TestRunConnectedIdleSeqRegressionTriggersRecovery(t *testing.T) {
	databasetest.Serial("synctest bubble owns timers and goroutine lifecycle")
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		session := newSyncSession(t)
		synctest.Test(t, func(t *testing.T) {
			hub, err := events.New()
			if err != nil {
				t.Fatal(err)
			}
			defer hub.Close()
			s, err := New(1, ToolConfig{Timeout: time.Minute}, store, nil, hub)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			reg, err := s.Register(t.Context(), "", true, model.Channel{ChannelType: "mock", AccountID: "idle-regression", Finger: "fixture"})
			if err != nil {
				t.Fatal(err)
			}
			id := base.ChannelID(reg.ChannelID)

			var calls atomic.Int32
			transport := streamTransport(func(r *http.Request) (*http.Response, error) {
				switch calls.Add(1) {
				case 1:
					return syncStreamResponse(1, "v1"), nil
				case 2:
					return syncStreamResponse(3, "recovered-latest"), nil
				default:
					return &http.Response{
						StatusCode: http.StatusInternalServerError,
						Header:     http.Header{"Content-Type": {"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"code":"common.internal","message":"backoff boom"}`)),
					}, nil
				}
			})
			s.mu.Lock()
			binding := s.bindings[id]
			binding.ready, binding.noHeartbeatExpiry, binding.session, binding.client = true, true, session, channelclient.New(transport, time.Minute)
			s.tools[id] = toolCache{items: []cachedTool{{spec: channelclient.ToolSpec{Name: channelclient.ToolSyncPull}}}}
			s.mu.Unlock()

			advancePastPeriodicSlot(id)

			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() { defer close(done); s.RunConnected(ctx, binding.info) }()
			defer func() { cancel(); <-done }()

			synctest.Wait()
			if got := calls.Load(); got != 1 {
				t.Fatalf("initial sync calls = %d, want 1", got)
			}

			// Advance baseline to seq 2 via a normal incremental delta while RunConnected is idle.
			if err := s.WithSession(t.Context(), id, "fixture", func(sctx context.Context, _ model.Channel) error {
				return s.applySyncDelta(sctx, string(id), model.SyncDelta{
					Seq:      2,
					Contacts: []model.Contact{{ID: "alice", Name: "v2"}},
				})
			}); err != nil {
				t.Fatalf("apply seq 2 delta: %v", err)
			}
			state, err := store.SyncState(t.Context(), id)
			if err != nil || state.LastAppliedSeq != 2 {
				t.Fatalf("sync state after delta = (%+v, %v), want LastAppliedSeq=2", state, err)
			}

			// Source rebuilds and emits a normal delta whose seq regressed (1 < LastAppliedSeq 2) while idle.
			// Must return conflict AND schedule full recovery after cooldown.
			if err := s.applySyncDelta(t.Context(), string(id), model.SyncDelta{
				Seq:      1,
				Contacts: []model.Contact{{ID: "alice", Name: "rebuilt-delta"}},
			}); !errors.Is(err, base.ErrSyncInvalid) {
				t.Fatalf("regressed delta seq 1 err = %v, want ErrSyncInvalid", err)
			}
			synctest.Wait()

			// Still within 30s cooldown from initial sync finished.
			time.Sleep(29 * time.Second)
			synctest.Wait()
			if got := calls.Load(); got != 1 {
				t.Fatalf("recovery ran before cooldown elapsed: calls=%d, want 1", got)
			}

			time.Sleep(time.Second)
			synctest.Wait()
			if got := calls.Load(); got != 2 {
				t.Fatalf("idle seq regression did not trigger full recovery: calls=%d, want 2", got)
			}
			row, err := store.Contact(t.Context(), string(id), "alice")
			if err != nil || row.Name != "recovered-latest" {
				t.Fatalf("contact after idle seq regression recovery = (%+v, %v), want name %q", row, err, "recovered-latest")
			}

			// Trigger call #3 (which fails and enters 1s retry backoff) via a new conflict after cooldown,
			// then verify that BOTH regressed (seq 1 < 3) and forward (seq 9 > 3) conflicts obey the backoff timer.
			time.Sleep(30 * time.Second)
			synctest.Wait()
			if err := s.applySyncDelta(t.Context(), string(id), model.SyncDelta{Seq: 1}); !errors.Is(err, base.ErrSyncInvalid) {
				t.Fatalf("second regressed delta err = %v, want ErrSyncInvalid", err)
			}
			synctest.Wait()
			if got := calls.Load(); got != 3 {
				t.Fatalf("failed sync call count = %d, want 3", got)
			}

			time.Sleep(500 * time.Millisecond)
			synctest.Wait()
			for _, seq := range []int64{1, 9} {
				if err := s.applySyncDelta(t.Context(), string(id), model.SyncDelta{Seq: seq}); !errors.Is(err, base.ErrSyncInvalid) {
					t.Fatalf("backoff delta seq %d err = %v, want ErrSyncInvalid", seq, err)
				}
			}
			synctest.Wait()
			if got := calls.Load(); got != 3 {
				t.Fatalf("delta conflicts interrupted 1s backoff: calls=%d, want 3", got)
			}

			time.Sleep(500 * time.Millisecond)
			synctest.Wait()
			if got := calls.Load(); got != 4 {
				t.Fatalf("retry did not fire at 1s backoff: calls=%d, want 4", got)
			}
		})
	})
}
