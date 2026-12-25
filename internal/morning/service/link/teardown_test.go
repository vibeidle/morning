package link

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/apikey"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/errors/errhttp"
	"github.com/vibeidle/morning/pkg/tunnel"
)

func TestMain(m *testing.M) {
	os.Exit(databasetest.Main(m, func(ctx context.Context, h *database.Handle) error {
		return db.New(h).Migrate(ctx)
	}))
}

// teardownEvents holds the first watch's deferred observer cleanup, after its session closes.
type teardownEvents struct {
	once       sync.Once
	subscribed chan struct{}
	cleaning   chan struct{}
	release    chan struct{}
}

func (e *teardownEvents) Observe() (*event.Subscription, error) {
	stop := func() {}
	e.once.Do(func() {
		stop = func() { close(e.cleaning); <-e.release }
	})
	e.subscribed <- struct{}{}
	return event.NewSubscription(16, stop), nil
}

func (*teardownEvents) Publish(context.Context, event.Event) (event.PublishResult, error) {
	return event.Accepted, nil
}

func (*teardownEvents) PublishRemote(context.Context, event.Event) (event.PublishResult, error) {
	return event.Accepted, nil
}

func newTeardownService(t *testing.T, h *database.Handle, events Events) (*Service, string) {
	t.Helper()
	store := db.New(h)
	keys := apikey.New(store)
	t.Cleanup(func() {
		if err := keys.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	key, err := keys.Create(t.Context(), &model.APIKey{Name: "teardown fixture", Admin: true})
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(store, keys, Config{})
	if err != nil {
		t.Fatal(err)
	}
	if events != nil {
		s.SetEvents(events)
	}
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s, key.Key
}

func TestInboundTeardownReadd(t *testing.T) {
	t.Parallel()
	testInboundTeardown(t, false)
}

func TestInboundTeardownRemove(t *testing.T) {
	t.Parallel()
	testInboundTeardown(t, true)
}

func TestInboundUpgradeReservation(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		s, key := newTeardownService(t, h, nil)
		remote := Identity{ID: base.NewMorningID(), Name: "reserved-peer", Version: Version}
		if err := s.store.SaveRemote(t.Context(), model.Morning{ID: remote.ID, Name: remote.Name}, false); err != nil {
			t.Fatal(err)
		}
		entered, release := make(chan struct{}), make(chan struct{})
		finish := sync.OnceFunc(func() { close(release) })
		done := make(chan error, 1)
		go func() {
			done <- s.Accept(t.Context(), EncodeIdentity(remote), key, func() (*tunnel.Session, error) {
				close(entered)
				<-release
				return nil, errors.ErrUnavailable
			})
		}()
		t.Cleanup(func() { finish(); <-done })
		<-entered
		if err := s.Accept(t.Context(), EncodeIdentity(remote), key, func() (*tunnel.Session, error) {
			t.Error("second handshake upgraded while the first was reserved")
			return nil, errors.ErrUnavailable
		}); !errors.Is(err, errors.ErrConflict) {
			t.Errorf("reserved inbound: want conflict, got %v", err)
		}
		if err := s.Remove(t.Context(), string(remote.ID)); !errors.Is(err, errors.ErrConflict) {
			t.Errorf("remove reserved inbound: want conflict, got %v", err)
		}
	})
}

func testInboundTeardown(t *testing.T, remove bool) {
	t.Helper()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		events := &teardownEvents{subscribed: make(chan struct{}, 2), cleaning: make(chan struct{}), release: make(chan struct{})}
		a, _ := newTeardownService(t, h, nil)
		b, key := newTeardownService(t, databasetest.Open(t, h.Backend()), events)
		release := sync.OnceFunc(func() { close(events.release) })
		t.Cleanup(release)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			header, err := b.IdentityHeader(r.Context())
			if err != nil {
				http.Error(w, errors.Describe(err).Text(), errhttp.Status(errors.Describe(err).Kind))
				return
			}
			w.Header().Set(IdentityHeader, header)
			if err := b.Accept(r.Context(), r.Header.Get(IdentityHeader), strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), func() (*tunnel.Session, error) {
				return tunnel.Upgrade(w, r)
			}); err != nil {
				http.Error(w, errors.Describe(err).Text(), errhttp.Status(errors.Describe(err).Kind))
			}
		}))
		t.Cleanup(server.Close)
		local, err := a.store.Morning(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		remote, err := a.Add(t.Context(), server.URL, key, nil)
		if err != nil {
			t.Fatal(err)
		}
		<-events.subscribed
		assertInboundListing(t, b, local.ID, true)
		b.mu.Lock()
		old := b.inbound[local.ID]
		b.mu.Unlock()

		header, err := a.IdentityHeader(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		duplicate, err := tunnel.Dial(t.Context(), server.URL+Path, http.Header{IdentityHeader: {header}, "Authorization": {"Bearer " + key}})
		if duplicate != nil {
			_ = duplicate.Close()
			t.Fatal("second live inbound link accepted")
		}
		if failure, ok := errors.AsType[*tunnel.HandshakeError](err); !ok || failure.StatusCode != http.StatusConflict {
			t.Fatalf("duplicate live link: want HTTP 409, got %v", err)
		}
		if err := a.Remove(t.Context(), string(remote.Instance.ID)); err != nil {
			t.Fatal(err)
		}
		<-old.session.Done()
		<-events.cleaning
		assertInboundListing(t, b, local.ID, false)

		if remove {
			if err := b.Remove(t.Context(), string(local.ID)); err != nil {
				t.Fatalf("remove disconnected inbound during old cleanup: %v", err)
			}
			rows, err := b.List(t.Context())
			if err != nil || len(rows) != 0 {
				t.Fatalf("deleted inbound still listed: %+v, %v", rows, err)
			}
		}
		if _, err := a.Add(t.Context(), server.URL, key, nil); err != nil {
			t.Fatalf("re-add disconnected inbound during old cleanup: %v", err)
		}
		<-events.subscribed
		assertInboundListing(t, b, local.ID, true)
		release()
		<-old.done
		assertInboundListing(t, b, local.ID, true)
	})
}

func assertInboundListing(t *testing.T, s *Service, id base.MorningID, connected bool) {
	t.Helper()
	rows, err := s.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, row := range rows {
		if row.Instance.ID == id {
			count++
			if row.InboundConnected != connected {
				t.Fatalf("inbound connected=%t, want %t: %+v", row.InboundConnected, connected, row)
			}
		}
	}
	if count != 1 {
		t.Fatalf("inbound listed %d times, want once: %+v", count, rows)
	}
}

func TestR5M1ReplaceIdentityDoesNotLeakRemovingPending(t *testing.T) {
	t.Parallel()
	for _, cancelBeforeRelease := range []bool{false, true} {
		name := "success"
		if cancelBeforeRelease {
			name = "canceled"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			testReplaceIdentityRemovingPendingCleanup(t, cancelBeforeRelease)
		})
	}
}

func testReplaceIdentityRemovingPendingCleanup(t *testing.T, cancelBeforeRelease bool) {
	t.Helper()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		events := &teardownEvents{subscribed: make(chan struct{}, 16), cleaning: make(chan struct{}), release: make(chan struct{})}
		b, bKey := newTeardownService(t, h, events)
		a1, a1Key := newTeardownService(t, databasetest.Open(t, h.Backend()), nil)
		a2, a2Key := newTeardownService(t, databasetest.Open(t, h.Backend()), nil)
		release := sync.OnceFunc(func() { close(events.release) })
		t.Cleanup(release)

		newLinkServer := func(load func() *Service) *httptest.Server {
			return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				peer := load()
				rawKey := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
				header, keyRestricted, err := peer.IdentityHeadersForKey(r.Context(), rawKey)
				if err != nil {
					http.Error(w, errors.Describe(err).Text(), errhttp.Status(errors.Describe(err).Kind))
					return
				}
				w.Header().Set(IdentityHeader, header)
				if keyRestricted != nil {
					if *keyRestricted {
						w.Header().Set(KeyRestrictedHeader, "true")
					} else {
						w.Header().Set(KeyRestrictedHeader, "false")
					}
				}
				if err := peer.Accept(r.Context(), r.Header.Get(IdentityHeader), rawKey, func() (*tunnel.Session, error) {
					return tunnel.Upgrade(w, r)
				}); err != nil {
					http.Error(w, errors.Describe(err).Text(), errhttp.Status(errors.Describe(err).Kind))
				}
			}))
		}

		bSrv := newLinkServer(func() *Service { return b })
		t.Cleanup(bSrv.Close)

		var activePeer atomic.Pointer[Service]
		activePeer.Store(a1)
		aSrv := newLinkServer(activePeer.Load)
		t.Cleanup(aSrv.Close)

		a1Local, err := a1.store.Morning(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		a2Local, err := a2.store.Morning(t.Context())
		if err != nil {
			t.Fatal(err)
		}

		if _, err := a1.Add(t.Context(), bSrv.URL, bKey, nil); err != nil {
			t.Fatal(err)
		}
		<-events.subscribed
		if _, err := b.Add(t.Context(), aSrv.URL, a1Key, nil); err != nil {
			t.Fatal(err)
		}

		b.mu.Lock()
		oldInb := b.inbound[a1Local.ID]
		b.mu.Unlock()
		if oldInb == nil {
			t.Fatal("missing inbound connection from a1 on b")
		}

		if err := a1.Close(); err != nil {
			t.Fatal(err)
		}
		<-oldInb.session.Done()
		<-events.cleaning
		activePeer.Store(a2)

		replaceCtx, replaceCancel := context.WithCancel(t.Context())
		defer replaceCancel()

		type replaceResult struct {
			link model.InstanceLink
			err  error
		}
		doneCh := make(chan replaceResult, 1)
		go func() {
			link, rErr := b.ReplaceIdentity(replaceCtx, string(a1Local.ID), aSrv.URL, a2Key, nil, "replace", string(a2Local.ID))
			doneCh <- replaceResult{link: link, err: rErr}
		}()

		deadline := time.Now().Add(5 * time.Second)
		for {
			b.mu.Lock()
			guardActive := b.removing[a1Local.ID] != nil
			pendingCount := len(b.removingPending)
			b.mu.Unlock()
			if guardActive {
				if pendingCount != 0 {
					t.Fatalf("removingPending should stay empty during ReplaceIdentity guard, got %d", pendingCount)
				}
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("timed out waiting for ReplaceIdentity removing guard")
			}
			time.Sleep(10 * time.Millisecond)
		}

		if cancelBeforeRelease {
			replaceCancel()
		}
		release()

		res := <-doneCh
		b.mu.Lock()
		removingCount := len(b.removing)
		pendingCount := len(b.removingPending)
		b.mu.Unlock()
		if removingCount != 0 || pendingCount != 0 {
			t.Fatalf("leaked removal state after ReplaceIdentity: removing=%d removingPending=%d", removingCount, pendingCount)
		}

		if cancelBeforeRelease {
			if res.err == nil {
				t.Fatal("expected canceled ReplaceIdentity to return error")
			}
			rows, err := b.List(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			foundOld := false
			for _, row := range rows {
				if row.Instance.ID == a1Local.ID {
					foundOld = true
				}
			}
			if !foundOld {
				t.Fatalf("expected old device %s to remain listed after canceled replace, got %+v", a1Local.ID, rows)
			}
			return
		}

		if res.err != nil {
			t.Fatalf("ReplaceIdentity failed: %v", res.err)
		}
		if res.link.Instance.ID != a2Local.ID {
			t.Fatalf("replaced link ID=%s, want %s", res.link.Instance.ID, a2Local.ID)
		}
		rows, err := b.List(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		foundNew := false
		for _, row := range rows {
			if row.Instance.ID == a1Local.ID {
				t.Fatalf("old device %s still listed after replace: %+v", a1Local.ID, rows)
			}
			if row.Instance.ID == a2Local.ID {
				foundNew = true
			}
		}
		if !foundNew {
			t.Fatalf("new device %s missing after replace: %+v", a2Local.ID, rows)
		}

		if err := b.Remove(t.Context(), string(a2Local.ID)); err != nil {
			t.Fatalf("remove replacement device: %v", err)
		}
		b.mu.Lock()
		removingCount = len(b.removing)
		pendingCount = len(b.removingPending)
		b.mu.Unlock()
		if removingCount != 0 || pendingCount != 0 {
			t.Fatalf("leaked removal state after removing replacement device: removing=%d removingPending=%d", removingCount, pendingCount)
		}
	})
}
