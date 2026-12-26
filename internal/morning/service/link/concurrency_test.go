package link

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/apikey"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/tunnel"
)

type countingVerifier struct {
	inner KeyVerifier
	calls atomic.Int64
}

func (v *countingVerifier) Verify(ctx context.Context, raw string) (*model.APIKey, error) {
	v.calls.Add(1)
	return v.inner.Verify(ctx, raw)
}

func (v *countingVerifier) Changes() <-chan struct{} {
	return v.inner.Changes()
}

type blockingPublishEvents struct {
	block   atomic.Bool
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (e *blockingPublishEvents) Observe() (*event.Subscription, error) {
	return event.NewSubscription(16, nil), nil
}

func (e *blockingPublishEvents) Publish(_ context.Context, value event.Event) (event.PublishResult, error) {
	if value.Type != event.ChannelStatus && e.block.Load() {
		e.once.Do(func() { close(e.entered) })
		<-e.release
	}
	return event.Accepted, nil
}

func (e *blockingPublishEvents) PublishRemote(ctx context.Context, value event.Event) (event.PublishResult, error) {
	return e.Publish(ctx, value)
}

type statusRecorderEvents struct {
	mu     sync.Mutex
	events []event.Event
}

func (e *statusRecorderEvents) Observe() (*event.Subscription, error) {
	return event.NewSubscription(16, nil), nil
}

func (e *statusRecorderEvents) Publish(_ context.Context, value event.Event) (event.PublishResult, error) {
	if value.Type == event.ChannelStatus {
		e.mu.Lock()
		e.events = append(e.events, value)
		e.mu.Unlock()
	}
	return event.Accepted, nil
}

func (e *statusRecorderEvents) PublishRemote(ctx context.Context, value event.Event) (event.PublishResult, error) {
	return e.Publish(ctx, value)
}

func (e *statusRecorderEvents) statusesFor(id base.ChannelID) []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []string
	for _, ev := range e.events {
		if ev.ChannelID == string(id) {
			out = append(out, string(ev.Data))
		}
	}
	return out
}

type mutableKeyVerifier struct {
	mu            sync.Mutex
	key           *model.APIKey
	changes       chan struct{}
	onRevokedRead func()
}

func (v *mutableKeyVerifier) Verify(_ context.Context, raw string) (*model.APIKey, error) {
	v.mu.Lock()
	copyKey := *v.key
	cb := v.onRevokedRead
	v.mu.Unlock()
	if raw != copyKey.Key {
		return nil, errors.ErrUnauthenticated
	}
	if !copyKey.Admin && !copyKey.MorningAccess && cb != nil {
		cb()
	}
	return &copyKey, nil
}

func (v *mutableKeyVerifier) Changes() <-chan struct{} {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.changes
}

func (v *mutableKeyVerifier) setMorningAccess(enabled bool) {
	v.mu.Lock()
	v.key.MorningAccess = enabled
	close(v.changes)
	v.changes = make(chan struct{})
	v.mu.Unlock()
}

func calledFrom(needle string) bool {
	var pcs [24]uintptr
	n := runtime.Callers(2, pcs[:])
	frames := runtime.CallersFrames(pcs[:n])
	for {
		frame, more := frames.Next()
		if strings.Contains(frame.Function, needle) {
			return true
		}
		if !more {
			return false
		}
	}
}

func TestInboundSingleKeyVerifyAndMediaTypeParams(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		store := db.New(h)
		keys := apikey.New(store)
		t.Cleanup(func() {
			if err := keys.Shutdown(context.Background()); err != nil {
				t.Error(err)
			}
		})
		key, err := keys.Create(t.Context(), &model.APIKey{Name: "single-verify", Admin: true})
		if err != nil {
			t.Fatal(err)
		}
		verifier := &countingVerifier{inner: keys}
		events := &visitedEvents{published: make(chan event.Event, 4)}
		s, err := New(store, verifier, Config{CheckInterval: 30 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		s.SetEvents(events)
		if err := s.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := s.Close(); err != nil {
				t.Error(err)
			}
		})
		owner := Identity{ID: base.NewMorningID(), Name: "verify-peer", Version: Version}
		endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := s.Accept(r.Context(), EncodeIdentity(owner), key.Key, func() (*tunnel.Session, error) {
				return tunnel.Upgrade(w, r)
			}); err != nil {
				t.Errorf("accept: %v", err)
			}
		}))
		t.Cleanup(endpoint.Close)
		session, err := tunnel.Dial(t.Context(), endpoint.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		initialSyncDone := make(chan struct{})
		var syncOnce sync.Once
		peer := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPut && r.URL.Path == "/identity" {
				syncOnce.Do(func() { close(initialSyncDone) })
			}
			w.WriteHeader(http.StatusNoContent)
		})}
		done := make(chan struct{})
		go func() { defer close(done); _ = session.Serve(peer) }()
		t.Cleanup(func() { _ = peer.Close(); _ = session.Close(); <-done })
		select {
		case <-initialSyncDone:
		case <-time.After(3 * time.Second):
			t.Fatal("initial inbound sync did not settle")
		}
		client := &http.Client{Transport: session.Transport(), Timeout: 3 * time.Second}
		defer client.CloseIdleConnections()
		chID := base.NewChannelID()
		payload := wireSnapshot(t, advertisement{ID: chID, MorningID: owner.ID, MorningName: owner.Name, Name: "X", AccountID: "X", Type: "fixture", Permission: permissionRead, OwnerTimestamp: time.Now().UTC(), Online: true})
		sendPutChannels := func() {
			t.Helper()
			req, reqErr := http.NewRequestWithContext(t.Context(), http.MethodPut, "http://link/channels", bytes.NewReader(payload))
			if reqErr != nil {
				t.Fatal(reqErr)
			}
			req.Header.Set("Content-Type", "application/json; charset=utf-8")
			resp, doErr := client.Do(req)
			if doErr != nil {
				t.Fatal(doErr)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
				t.Fatalf("PUT /channels with charset param = %d (%s), want 200/204", resp.StatusCode, body)
			}
		}
		sendPutChannels()
		before := verifier.calls.Load()
		sendPutChannels()
		if got := verifier.calls.Load() - before; got != 1 {
			t.Fatalf("PUT /channels called keys.Verify %d times, want 1", got)
		}

		visitedRaw, err := json.Marshal([]base.MorningID{owner.ID})
		if err != nil {
			t.Fatal(err)
		}
		before = verifier.calls.Load()
		evBody := `{"channelID":"` + string(chID) + `","type":"message.created","data":{"id":"m1"}}`
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://link/events", strings.NewReader(evBody))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
		req.Header.Set(visitedHeader, string(visitedRaw))
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusNoContent {
			t.Fatalf("POST /events with charset param = %d (%s), want 204", resp.StatusCode, body)
		}
		if got := verifier.calls.Load() - before; got != 1 {
			t.Fatalf("POST /events called keys.Verify %d times, want 1", got)
		}

		req, err = http.NewRequestWithContext(t.Context(), http.MethodPut, "http://link/identity", strings.NewReader(`{"name":"renamed-peer"}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
		resp, err = client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ = io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusNoContent {
			t.Fatalf("PUT /identity with charset param = %d (%s), want 204", resp.StatusCode, body)
		}
	})
}

func TestRemoveDrainsInFlightChannelAdvertisement(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, _ := newTeardownService(t, h, nil)
		entered, release := make(chan struct{}), make(chan struct{})
		finish := sync.OnceFunc(func() { close(release) })
		t.Cleanup(finish)
		var blockSave atomic.Bool
		var once sync.Once
		hook := "test:block_receive_channels_save_remote"
		if err := h.Read().Callback().Query().Before("gorm:query").Register(hook, func(tx *gorm.DB) {
			if tx.Statement.Table == "mornings" && blockSave.Load() && calledFrom("SaveRemoteChannels") && blockSave.CompareAndSwap(true, false) {
				once.Do(func() { close(entered) })
				<-release
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = h.Read().Callback().Query().Remove(hook) })

		peerID := base.NewMorningID()
		chID := base.NewChannelID()
		peerIdentity := Identity{ID: peerID, Name: "remote-peer", Version: Version}
		peerSessionCh := make(chan *tunnel.Session, 1)
		endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set(IdentityHeader, EncodeIdentity(peerIdentity))
			session, err := tunnel.Upgrade(w, r)
			if err != nil {
				t.Errorf("upgrade: %v", err)
				return
			}
			peerSessionCh <- session
		}))
		t.Cleanup(endpoint.Close)
		if _, err := a.Add(t.Context(), endpoint.URL, "secret-key", nil); err != nil {
			t.Fatal(err)
		}
		peerSession := <-peerSessionCh
		initialSyncDone := make(chan struct{})
		var syncOnce sync.Once
		peerServer := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPut && r.URL.Path == "/identity" {
				syncOnce.Do(func() { close(initialSyncDone) })
			}
			w.WriteHeader(http.StatusNoContent)
		})}
		peerServeDone := make(chan struct{})
		go func() { defer close(peerServeDone); _ = peerSession.Serve(peerServer) }()
		t.Cleanup(func() { _ = peerServer.Close(); _ = peerSession.Close(); <-peerServeDone })
		select {
		case <-initialSyncDone:
		case <-time.After(3 * time.Second):
			t.Fatal("initial outbound sync did not settle")
		}

		blockSave.Store(true)
		client := &http.Client{Transport: peerSession.Transport(), Timeout: 5 * time.Second}
		defer client.CloseIdleConnections()
		putDone := make(chan struct{})
		go func() {
			defer close(putDone)
			payload := wireSnapshot(t, advertisement{ID: chID, MorningID: peerID, MorningName: peerIdentity.Name, Name: "resurrect-check", AccountID: "acct-1", Type: "fixture", Permission: permissionRead, OwnerTimestamp: time.Now().UTC(), Online: true})
			_ = pushAdvertisement(context.Background(), client, payload)
		}()
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			t.Fatal("in-flight PUT /channels did not enter SaveRemoteChannels")
		}

		removeDone := make(chan error, 1)
		go func() {
			removeDone <- a.Remove(t.Context(), string(peerID))
		}()
		select {
		case err := <-removeDone:
			t.Fatalf("Remove returned (%v) before in-flight PUT /channels finished draining", err)
		case <-time.After(100 * time.Millisecond):
		}

		finish()
		select {
		case err := <-removeDone:
			if err != nil {
				t.Fatalf("Remove failed: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("Remove did not finish after in-flight PUT /channels exited")
		}
		<-putDone

		if _, err := a.store.Channel(t.Context(), string(chID)); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("removed remote Channel resurrected or persisted: %v", err)
		}
		if _, err := a.get(t.Context(), peerID); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("removed peer still listed after one-step removal: %v", err)
		}
	})
}

func TestLinkMutexNotHeldDuringSlowStoreAndEventPublish(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		dbEntered, dbRelease := make(chan struct{}), make(chan struct{})
		releaseDB := sync.OnceFunc(func() { close(dbRelease) })
		var blockDB atomic.Bool
		var dbOnce sync.Once
		hook := "test:block_link_store"
		if err := h.Write().Callback().Create().Before("gorm:create").Register(hook, func(tx *gorm.DB) {
			if tx.Statement.Table == "channels" && blockDB.Load() {
				dbOnce.Do(func() { close(dbEntered) })
				<-dbRelease
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = h.Write().Callback().Create().Remove(hook) })

		events := &blockingPublishEvents{entered: make(chan struct{}), release: make(chan struct{})}
		releaseEvents := sync.OnceFunc(func() { close(events.release) })
		s, key := newTeardownService(t, h, events)
		t.Cleanup(func() {
			blockDB.Store(false)
			releaseDB()
			events.block.Store(false)
			releaseEvents()
		})
		owner := Identity{ID: base.NewMorningID(), Name: "nonblock-peer", Version: Version}
		endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := s.Accept(r.Context(), EncodeIdentity(owner), key, func() (*tunnel.Session, error) {
				return tunnel.Upgrade(w, r)
			}); err != nil {
				t.Errorf("accept: %v", err)
			}
		}))
		t.Cleanup(endpoint.Close)
		session, err := tunnel.Dial(t.Context(), endpoint.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		peer := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })}
		done := make(chan struct{})
		go func() { defer close(done); _ = session.Serve(peer) }()
		t.Cleanup(func() { _ = peer.Close(); _ = session.Close(); <-done })
		client := &http.Client{Transport: session.Transport(), Timeout: 5 * time.Second}
		defer client.CloseIdleConnections()

		chID := base.NewChannelID()
		blockDB.Store(true)
		adDone := make(chan error, 1)
		go func() {
			adDone <- pushAdvertisement(t.Context(), client, wireSnapshot(t, advertisement{ID: chID, MorningID: owner.ID, MorningName: owner.Name, Name: "Y", AccountID: "Y", Type: "fixture", Permission: permissionRead, OwnerTimestamp: time.Now().UTC(), Online: true}))
		}()
		select {
		case <-dbEntered:
		case <-time.After(3 * time.Second):
			t.Fatal("PUT /channels did not enter DB write")
		}
		catalogDone := make(chan struct{})
		go func() {
			_ = s.RemoteCatalog()
			close(catalogDone)
		}()
		select {
		case <-catalogDone:
		case <-time.After(500 * time.Millisecond):
			t.Fatal("RemoteCatalog blocked on s.mu while SaveRemoteChannels ran")
		}
		releaseDB()
		if err := <-adDone; err != nil {
			t.Fatalf("PUT /channels failed: %v", err)
		}

		if err := s.store.SetChannelEnablement(t.Context(), chID, model.ChannelEnablementEnabled); err != nil {
			t.Fatal(err)
		}
		events.block.Store(true)
		visitedRaw, err := json.Marshal([]base.MorningID{owner.ID})
		if err != nil {
			t.Fatal(err)
		}
		evDone := make(chan int, 1)
		go func() {
			req, reqErr := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://link/events", strings.NewReader(`{"channelID":"`+string(chID)+`","type":"message.created","data":{"id":"m1"}}`))
			if reqErr != nil {
				evDone <- 0
				return
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set(visitedHeader, string(visitedRaw))
			resp, doErr := client.Do(req)
			if doErr != nil {
				evDone <- 0
				return
			}
			resp.Body.Close()
			evDone <- resp.StatusCode
		}()
		select {
		case <-events.entered:
		case <-time.After(3 * time.Second):
			t.Fatal("POST /events did not reach events.Publish")
		}
		catalogDone = make(chan struct{})
		go func() {
			_ = s.RemoteCatalog()
			close(catalogDone)
		}()
		select {
		case <-catalogDone:
		case <-time.After(500 * time.Millisecond):
			t.Fatal("RemoteCatalog blocked on s.mu while events.Publish ran")
		}
		releaseEvents()
		if code := <-evDone; code != http.StatusNoContent {
			t.Fatalf("POST /events status = %d, want 204", code)
		}
	})
}

func wirePatch(t *testing.T, channels []base.ChannelID, items ...advertisement) []byte {
	t.Helper()
	if items == nil {
		items = []advertisement{}
	}
	raw, err := json.Marshal(struct {
		Items    []advertisement  `json:"items"`
		Channels []base.ChannelID `json:"channels"`
	}{Items: items, Channels: channels})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestSameConnectionConcurrentAndReorderedPutPatchKeepsNewest(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		entered, release := make(chan struct{}), make(chan struct{})
		finish := sync.OnceFunc(func() { close(release) })
		var blockSave atomic.Bool
		var once sync.Once
		hook := "test:block_concurrent_put_patch"
		if err := h.Read().Callback().Query().Before("gorm:query").Register(hook, func(tx *gorm.DB) {
			if tx.Statement.Table == "mornings" && blockSave.Load() && calledFrom("SaveRemoteChannels") && blockSave.CompareAndSwap(true, false) {
				once.Do(func() { close(entered) })
				<-release
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = h.Read().Callback().Query().Remove(hook) })

		events := &statusRecorderEvents{}
		s, key := newTeardownService(t, h, events)
		t.Cleanup(finish)

		owner := Identity{ID: base.NewMorningID(), Name: "ordered-peer", Version: Version}
		endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := s.Accept(r.Context(), EncodeIdentity(owner), key, func() (*tunnel.Session, error) {
				return tunnel.Upgrade(w, r)
			}); err != nil {
				t.Errorf("accept: %v", err)
			}
		}))
		t.Cleanup(endpoint.Close)
		session, err := tunnel.Dial(t.Context(), endpoint.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		peer := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })}
		done := make(chan struct{})
		go func() { defer close(done); _ = session.Serve(peer) }()
		t.Cleanup(func() { _ = peer.Close(); _ = session.Close(); <-done })
		client := &http.Client{Transport: session.Transport(), Timeout: 5 * time.Second}
		defer client.CloseIdleConnections()

		ch1 := base.NewChannelID()
		ch2 := base.NewChannelID()
		for _, id := range []base.ChannelID{ch1, ch2} {
			if err := s.store.SetChannelEnablement(t.Context(), id, model.ChannelEnablementEnabled); err != nil {
				t.Fatal(err)
			}
		}
		t1 := time.Now().UTC().Truncate(time.Second)
		t2 := t1.Add(time.Second)

		v1Ch1 := advertisement{ID: ch1, MorningID: owner.ID, MorningName: owner.Name, Name: "v1-ch1", AccountID: "acct-1", Type: "fixture", Permission: permissionRead, OwnerTimestamp: t1, Online: true}
		v1Ch2 := advertisement{ID: ch2, MorningID: owner.ID, MorningName: owner.Name, Name: "keep-ch2", AccountID: "acct-2", Type: "fixture", Permission: permissionRead, OwnerTimestamp: t1, Online: true}
		v2Ch1 := advertisement{ID: ch1, MorningID: owner.ID, MorningName: owner.Name, Name: "v2-ch1", AccountID: "acct-1", Type: "fixture", Permission: permissionAll, OwnerTimestamp: t2, Online: false}

		blockSave.Store(true)
		putDone := make(chan error, 1)
		go func() {
			putDone <- pushAdvertisement(t.Context(), client, wireSnapshot(t, v1Ch1, v1Ch2))
		}()
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			t.Fatal("initial PUT /channels did not enter SaveRemoteChannels")
		}

		patchDone := make(chan error, 1)
		go func() {
			patchDone <- pushChannelState(t.Context(), client, http.MethodPatch, wirePatch(t, []base.ChannelID{ch1}, v2Ch1))
		}()
		select {
		case err := <-patchDone:
			t.Fatalf("concurrent PATCH /channels bypassed c.opMu while PUT /channels was in flight: %v", err)
		case <-time.After(80 * time.Millisecond):
		}

		finish()
		if err := <-putDone; err != nil {
			t.Fatalf("PUT /channels failed: %v", err)
		}
		if err := <-patchDone; err != nil {
			t.Fatalf("PATCH /channels failed: %v", err)
		}

		assertNewest := func(stage string) {
			t.Helper()
			dbCh1, err := s.store.Channel(t.Context(), string(ch1))
			if err != nil {
				t.Fatalf("%s: load ch1 from DB: %v", stage, err)
			}
			if dbCh1.Name != "v2-ch1" {
				t.Fatalf("%s: DB ch1 name = %q, want %q", stage, dbCh1.Name, "v2-ch1")
			}
			rows := s.RemoteCatalog()
			byID := map[base.ChannelID]model.RemoteChannel{}
			for _, row := range rows {
				byID[row.Channel.ID] = row
			}
			got1, ok1 := byID[ch1]
			got2, ok2 := byID[ch2]
			if !ok1 || !ok2 {
				t.Fatalf("%s: RemoteCatalog missing channels: %+v", stage, rows)
			}
			if got1.Channel.Name != "v2-ch1" || got1.Online || !got1.OwnerTimestamp.Equal(t2) {
				t.Fatalf("%s: catalog ch1 regressed: %+v", stage, got1)
			}
			if got2.Channel.Name != "keep-ch2" || !got2.Online {
				t.Fatalf("%s: catalog ch2 corrupted: %+v", stage, got2)
			}
			statuses := events.statusesFor(ch1)
			if len(statuses) == 0 || statuses[len(statuses)-1] != `{"online":false}` {
				t.Fatalf("%s: ch1 status history = %v, want latest offline", stage, statuses)
			}
		}

		assertNewest("after concurrent PUT(t1)+PATCH(t2)")

		if err := pushAdvertisement(t.Context(), client, wireSnapshot(t, v1Ch1, v1Ch2)); err != nil {
			t.Fatalf("reordered stale PUT /channels failed: %v", err)
		}
		assertNewest("after reordered stale PUT(t1)")

		if err := pushChannelState(t.Context(), client, http.MethodPatch, wirePatch(t, []base.ChannelID{ch1}, v1Ch1)); err != nil {
			t.Fatalf("reordered stale PATCH /channels failed: %v", err)
		}
		assertNewest("after reordered stale PATCH(t1)")

		owner2 := Identity{ID: base.NewMorningID(), Name: "unadmitted-peer", Version: Version}
		endpoint2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := s.Accept(r.Context(), EncodeIdentity(owner2), key, func() (*tunnel.Session, error) {
				return tunnel.Upgrade(w, r)
			}); err != nil {
				t.Errorf("accept owner2: %v", err)
			}
		}))
		t.Cleanup(endpoint2.Close)
		session2, err := tunnel.Dial(t.Context(), endpoint2.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		peer2 := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })}
		done2 := make(chan struct{})
		go func() { defer close(done2); _ = session2.Serve(peer2) }()
		t.Cleanup(func() { _ = peer2.Close(); _ = session2.Close(); <-done2 })
		client2 := &http.Client{Transport: session2.Transport(), Timeout: 5 * time.Second}
		defer client2.CloseIdleConnections()

		ch3 := base.NewChannelID()
		if err := s.store.SetChannelEnablement(t.Context(), ch3, model.ChannelEnablementEnabled); err != nil {
			t.Fatal(err)
		}
		if err := pushAdvertisement(t.Context(), client2, wireSnapshot(t, advertisement{ID: ch3, MorningID: owner2.ID, MorningName: owner2.Name, Name: "v2-ch3", AccountID: "acct-3", Type: "fixture", Permission: permissionRead, OwnerTimestamp: t2, Online: true})); err != nil {
			t.Fatalf("owner2 PUT(t2) failed: %v", err)
		}
		if err := pushAdvertisement(t.Context(), client2, wireSnapshot(t, advertisement{ID: ch3, MorningID: owner2.ID, MorningName: owner2.Name, Name: "v1-ch3", AccountID: "acct-3", Type: "fixture", Permission: permissionRead, OwnerTimestamp: t1, Online: false})); err != nil {
			t.Fatalf("owner2 stale PUT(t1) failed: %v", err)
		}
		dbCh3, err := s.store.Channel(t.Context(), string(ch3))
		if err != nil || dbCh3.Name != "v2-ch3" {
			t.Fatalf("owner2 DB ch3 = %+v (%v), want v2-ch3", dbCh3, err)
		}
		found3 := false
		for _, row := range s.RemoteCatalog() {
			if row.Channel.ID == ch3 {
				found3 = true
				if row.Channel.Name != "v2-ch3" || !row.Online || !row.OwnerTimestamp.Equal(t2) {
					t.Fatalf("owner2 catalog ch3 regressed: %+v", row)
				}
			}
		}
		if !found3 {
			t.Fatalf("owner2 stale PUT(t1) wiped newer ch3 from RemoteCatalog")
		}
		statuses3 := events.statusesFor(ch3)
		if len(statuses3) != 1 || statuses3[0] != `{"online":true}` {
			t.Fatalf("owner2 stale PUT(t1) emitted unexpected status: %v", statuses3)
		}
	})
}

func TestBidirectionalSyncNoDeadlockAndSerializesLocalState(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, _ := newTeardownService(t, h, nil)
		peerID := base.NewMorningID()
		chID := base.NewChannelID()
		peerIdentity := Identity{ID: peerID, Name: "bidi-peer", Version: Version}
		peerSessionCh := make(chan *tunnel.Session, 1)
		endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set(IdentityHeader, EncodeIdentity(peerIdentity))
			session, err := tunnel.Upgrade(w, r)
			if err != nil {
				t.Errorf("upgrade: %v", err)
				return
			}
			peerSessionCh <- session
		}))
		t.Cleanup(endpoint.Close)
		if _, err := a.Add(t.Context(), endpoint.URL, "secret-key", nil); err != nil {
			t.Fatal(err)
		}
		peerSession := <-peerSessionCh
		reverseDone := make(chan error, 1)
		var reverseOnce sync.Once
		peerClient := &http.Client{Transport: peerSession.Transport(), Timeout: 3 * time.Second}
		defer peerClient.CloseIdleConnections()
		peerServer := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPut && r.URL.Path == "/channels" {
				reverseOnce.Do(func() {
					payload := wireSnapshot(t, advertisement{ID: chID, MorningID: peerID, MorningName: peerIdentity.Name, Name: "bidi-ch", AccountID: "bidi-acct", Type: "fixture", Permission: permissionRead, OwnerTimestamp: time.Now().UTC(), Online: true})
					reverseDone <- pushAdvertisement(r.Context(), peerClient, payload)
				})
			}
			w.WriteHeader(http.StatusNoContent)
		})}
		peerServeDone := make(chan struct{})
		go func() { defer close(peerServeDone); _ = peerSession.Serve(peerServer) }()
		t.Cleanup(func() { _ = peerServer.Close(); _ = peerSession.Close(); <-peerServeDone })

		select {
		case err := <-reverseDone:
			if err != nil {
				t.Fatalf("bidirectional PUT /channels failed (possible c.opMu deadlock): %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("bidirectional PUT /channels timed out (cross-tunnel deadlock)")
		}

		h2 := databasetest.Open(t, h.Backend())
		store := db.New(h2)
		keys := apikey.New(store)
		t.Cleanup(func() {
			if err := keys.Shutdown(context.Background()); err != nil {
				t.Error(err)
			}
		})
		createdKey, err := keys.Create(t.Context(), &model.APIKey{Name: "revoke-race", MorningAccess: true})
		if err != nil {
			t.Fatal(err)
		}
		revokedRead := make(chan struct{})
		var revokedOnce sync.Once
		verifier := &mutableKeyVerifier{
			key:           createdKey,
			changes:       make(chan struct{}),
			onRevokedRead: func() { revokedOnce.Do(func() { close(revokedRead) }) },
		}
		b, err := New(store, verifier, Config{CheckInterval: 30 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		saveEntered, saveRelease := make(chan struct{}), make(chan struct{})
		releaseSave := sync.OnceFunc(func() { close(saveRelease) })
		var blockInboundSave atomic.Bool
		var saveOnce sync.Once
		hook := "test:block_inbound_revoke_race"
		if err := h2.Read().Callback().Query().Before("gorm:query").Register(hook, func(tx *gorm.DB) {
			if tx.Statement.Table == "mornings" && blockInboundSave.Load() && calledFrom("SaveRemoteChannels") && blockInboundSave.CompareAndSwap(true, false) {
				saveOnce.Do(func() { close(saveEntered) })
				<-saveRelease
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = h2.Read().Callback().Query().Remove(hook) })

		if err := b.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := b.Close(); err != nil {
				t.Error(err)
			}
		})

		inOwner := Identity{ID: base.NewMorningID(), Name: "revoke-peer", Version: Version}
		inEndpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := b.Accept(r.Context(), EncodeIdentity(inOwner), verifier.key.Key, func() (*tunnel.Session, error) {
				return tunnel.Upgrade(w, r)
			}); err != nil {
				t.Errorf("accept: %v", err)
			}
		}))
		t.Cleanup(inEndpoint.Close)
		inSession, err := tunnel.Dial(t.Context(), inEndpoint.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		inSyncDone := make(chan struct{})
		var inSyncOnce sync.Once
		inPeer := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPut && r.URL.Path == "/identity" {
				inSyncOnce.Do(func() { close(inSyncDone) })
			}
			w.WriteHeader(http.StatusNoContent)
		})}
		inDone := make(chan struct{})
		go func() { defer close(inDone); _ = inSession.Serve(inPeer) }()
		t.Cleanup(func() { _ = inPeer.Close(); _ = inSession.Close(); <-inDone })
		select {
		case <-inSyncDone:
		case <-time.After(3 * time.Second):
			t.Fatal("inbound initial sync did not settle")
		}

		inClient := &http.Client{Transport: inSession.Transport(), Timeout: 5 * time.Second}
		defer inClient.CloseIdleConnections()
		inCh := base.NewChannelID()
		t.Cleanup(releaseSave)
		blockInboundSave.Store(true)
		inPutDone := make(chan error, 1)
		go func() {
			inPutDone <- pushAdvertisement(t.Context(), inClient, wireSnapshot(t, advertisement{ID: inCh, MorningID: inOwner.ID, MorningName: inOwner.Name, Name: "revoked-ch", AccountID: "rev-1", Type: "fixture", Permission: permissionRead, OwnerTimestamp: time.Now().UTC(), Online: true}))
		}()
		select {
		case <-saveEntered:
		case <-time.After(3 * time.Second):
			t.Fatal("inbound PUT /channels did not enter SaveRemoteChannels")
		}

		b.mu.Lock()
		inConn := b.inbound[inOwner.ID]
		syncClient := &http.Client{Transport: inConn.session.Transport(), Timeout: 5 * time.Second}
		b.mu.Unlock()
		defer syncClient.CloseIdleConnections()

		verifier.setMorningAccess(false)
		syncDone := make(chan error, 1)
		go func() {
			_, _, _, syncErr := b.syncInboundAdvertisement(t.Context(), inConn, syncClient, nil, nil, nil, true)
			syncDone <- syncErr
		}()
		select {
		case <-revokedRead:
		case <-time.After(3 * time.Second):
			t.Fatal("syncInboundAdvertisement did not read revoked key")
		}
		select {
		case err := <-syncDone:
			t.Fatalf("syncInboundAdvertisement cleared state without waiting on c.opMu: %v", err)
		case <-time.After(80 * time.Millisecond):
		}

		releaseSave()
		if err := <-inPutDone; err != nil {
			t.Fatalf("inbound PUT /channels failed: %v", err)
		}
		if err := <-syncDone; err != nil {
			t.Fatalf("syncInboundAdvertisement failed: %v", err)
		}
		if rows := b.RemoteCatalog(); len(rows) != 0 {
			t.Fatalf("revoked inbound share survived syncInboundAdvertisement: %+v", rows)
		}
	})
}

type directAdmissionTransport struct {
	receiver *Service
	peer     *connection
}

func (tr directAdmissionTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	tr.receiver.receiveChannels(w, req, tr.peer, false)
	return w.Result(), nil
}

func TestRelayDisconnectFallbackUpdatesDownstream(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		full bool
	}{
		{name: "patch-first", full: false},
		{name: "put-first", full: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
				var elapsed time.Duration
				relay := admissionService(t, h, &elapsed)
				downstream := admissionService(t, databasetest.Open(t, h.Backend()), &elapsed)
				var calls atomic.Int64
				addPeer := func(service *Service, id base.MorningID, name string) *connection {
					t.Helper()
					if err := service.store.SaveRemote(t.Context(), model.Morning{ID: id, Name: name}, false); err != nil {
						t.Fatal(err)
					}
					return routingPeer(t, service, id, false, name, &calls)
				}
				first := addPeer(relay, base.NewMorningID(), "first-peer")
				second := addPeer(relay, base.NewMorningID(), "second-peer")
				receiverPeer := addPeer(downstream, relay.localID, "sending-relay")
				client := &http.Client{Transport: directAdmissionTransport{receiver: downstream, peer: receiverPeer}}

				old := advertisement{
					ID:             base.NewChannelID(),
					MorningID:      base.NewMorningID(),
					MorningName:    "source",
					Name:           "channel-v1",
					Type:           "fixture",
					AccountID:      "only",
					Degree:         1,
					Permission:     permissionRead,
					OwnerTimestamp: time.Now().UTC().Truncate(time.Second),
					Online:         false,
				}
				fresh := old
				fresh.Name = "channel-v2"
				fresh.OwnerTimestamp = old.OwnerTimestamp.Add(time.Second)
				fresh.Online = true

				admitWire(t, relay, first, http.MethodPut, wireSnapshot(t, old))
				admitWire(t, relay, second, http.MethodPut, wireSnapshot(t, fresh))
				if err := relay.store.SetChannelEnablement(t.Context(), old.ID, model.ChannelEnablementEnabled); err != nil {
					t.Fatal(err)
				}

				principal := &auth.Principal{Kind: auth.APIKey, APIKeyID: "fixture", Admin: true}
				var previous []byte
				push := func(full bool) {
					t.Helper()
					current, err := relay.advertisement(t.Context(), principal, downstream.localID)
					if err != nil {
						t.Fatal(err)
					}
					if err := pushSnapshot(t.Context(), client, previous, current, full); err != nil {
						t.Fatal(err)
					}
					previous = current
				}

				push(true)
				if rows := downstream.RemoteCatalog(); len(rows) != 1 || !rows[0].Online || !rows[0].OwnerTimestamp.Equal(fresh.OwnerTimestamp) {
					t.Fatalf("initial catalog = %+v, want online t2 route", rows)
				}

				if err := second.session.Close(); err != nil {
					t.Fatal(err)
				}

				push(tc.full)
				rows := downstream.RemoteCatalog()
				if len(rows) != 1 {
					t.Fatalf("full=%v: lost remaining route: %+v", tc.full, rows)
				}
				if rows[0].Online || !rows[0].OwnerTimestamp.Equal(old.OwnerTimestamp) {
					t.Fatalf("full=%v: downstream online=%v newestRouteRetained=%v, want remaining offline t1 route", tc.full, rows[0].Online, rows[0].OwnerTimestamp.Equal(fresh.OwnerTimestamp))
				}

				unadmitted := old
				unadmitted.Name = "channel-v0"
				unadmitted.OwnerTimestamp = old.OwnerTimestamp.Add(-time.Second)
				unadmitted.Online = true
				admitWire(t, downstream, receiverPeer, http.MethodPatch, wirePatch(t, []base.ChannelID{old.ID}, unadmitted))
				if rows := downstream.RemoteCatalog(); len(rows) != 0 {
					t.Fatalf("unadmitted older generation admitted via relay: %+v", rows)
				}
				dbRow, err := downstream.store.Channel(t.Context(), string(old.ID))
				if err != nil || dbRow.Name == "channel-v0" {
					t.Fatalf("unadmitted older generation overwrote DB: %+v (%v)", dbRow, err)
				}
			})
		})
	}
}

func TestDirectEmptyWithdrawalBlocksLateStaleReplayAndCancelledCommit(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		var elapsed time.Duration
		s := admissionService(t, h, &elapsed)
		ownerID := base.NewMorningID()
		if err := s.store.SaveRemote(t.Context(), model.Morning{ID: ownerID, Name: "direct-owner"}, false); err != nil {
			t.Fatal(err)
		}
		var calls atomic.Int64
		peer := routingPeer(t, s, ownerID, false, "direct-owner", &calls)

		ch1 := base.NewChannelID()
		ch2 := base.NewChannelID()
		for _, id := range []base.ChannelID{ch1, ch2} {
			if err := s.store.SetChannelEnablement(t.Context(), id, model.ChannelEnablementEnabled); err != nil {
				t.Fatal(err)
			}
		}
		t1 := time.Now().UTC().Truncate(time.Second)
		t2 := t1.Add(time.Second)
		v1Ch1 := advertisement{ID: ch1, MorningID: ownerID, MorningName: "direct-owner", Name: "v1-ch1", AccountID: "a1", Type: "fixture", Permission: permissionRead, OwnerTimestamp: t1, Online: true}
		v2Ch1 := advertisement{ID: ch1, MorningID: ownerID, MorningName: "direct-owner", Name: "v2-ch1", AccountID: "a1", Type: "fixture", Permission: permissionRead, OwnerTimestamp: t2, Online: true}
		v2Ch2 := advertisement{ID: ch2, MorningID: ownerID, MorningName: "direct-owner", Name: "v2-ch2", AccountID: "a2", Type: "fixture", Permission: permissionRead, OwnerTimestamp: t2, Online: true}

		admitWire(t, s, peer, http.MethodPut, wireSnapshot(t, v1Ch1))
		admitWire(t, s, peer, http.MethodPut, wireSnapshot(t, v2Ch1, v2Ch2))

		admitWire(t, s, peer, http.MethodPatch, wirePatch(t, []base.ChannelID{ch1}))
		if rows := s.RemoteCatalog(); len(rows) != 1 || rows[0].Channel.ID != ch2 {
			t.Fatalf("empty PATCH withdrawal failed: %+v", rows)
		}

		admitWire(t, s, peer, http.MethodPatch, wirePatch(t, []base.ChannelID{ch1}, v1Ch1))
		if rows := s.RemoteCatalog(); len(rows) != 1 || rows[0].Channel.ID != ch2 {
			t.Fatalf("late stale PATCH resurrected withdrawn direct channel: %+v", rows)
		}

		admitWire(t, s, peer, http.MethodPut, wireSnapshot(t))
		if rows := s.RemoteCatalog(); len(rows) != 0 {
			t.Fatalf("empty PUT withdrawal failed: %+v", rows)
		}

		admitWire(t, s, peer, http.MethodPut, wireSnapshot(t, v1Ch1))
		if rows := s.RemoteCatalog(); len(rows) != 0 {
			t.Fatalf("late stale PUT resurrected withdrawn direct channel: %+v", rows)
		}

		t3 := t2.Add(time.Second)
		v3Ch2 := v2Ch2
		v3Ch2.Name = "v3-ch2"
		v3Ch2.OwnerTimestamp = t3
		admitWire(t, s, peer, http.MethodPut, wireSnapshot(t, v3Ch2))
		if rows := s.RemoteCatalog(); len(rows) != 1 || rows[0].Channel.ID != ch2 || rows[0].Channel.Name != "v3-ch2" {
			t.Fatalf("fresh PUT after withdrawal failed: %+v", rows)
		}

		reqCtx, cancelReq := context.WithCancel(t.Context())
		hook := "test:cancel_req_after_set_remote_state"
		var cancelArmed atomic.Bool
		if err := h.Write().Callback().Update().After("gorm:update").Register(hook, func(tx *gorm.DB) {
			if tx.Statement.Table == "mornings" && cancelArmed.CompareAndSwap(true, false) {
				cancelReq()
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = h.Write().Callback().Update().Remove(hook) })
		cancelArmed.Store(true)
		req := httptest.NewRequestWithContext(reqCtx, http.MethodPut, "http://link/channels", bytes.NewReader(wireSnapshot(t)))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.receiveChannels(w, req, peer, false)
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("cancelled request status = %d, want 503", w.Code)
		}
		if rows := s.RemoteCatalog(); len(rows) != 1 || rows[0].Channel.ID != ch2 {
			t.Fatalf("cancelled request overwrote cached declarations: %+v", rows)
		}
	})
}

func TestLinkMutexNotHeldDuringAdvertisementEnablementsRead(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		entered, release := make(chan struct{}), make(chan struct{})
		finish := sync.OnceFunc(func() { close(release) })
		var blockEnablements atomic.Bool
		var once sync.Once
		hook := "test:block_advertisement_enablements"
		if err := h.Read().Callback().Query().Before("gorm:query").Register(hook, func(tx *gorm.DB) {
			if tx.Statement.Table == "channel_enablements" && blockEnablements.Load() && calledFrom("advertisementEntriesWithLocal") && blockEnablements.CompareAndSwap(true, false) {
				once.Do(func() { close(entered) })
				<-release
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = h.Read().Callback().Query().Remove(hook) })

		s, _ := newTeardownService(t, h, nil)
		t.Cleanup(func() {
			blockEnablements.Store(false)
			finish()
		})

		principal := &auth.Principal{Kind: auth.APIKey, APIKeyID: "fixture", Admin: true}
		blockEnablements.Store(true)
		adDone := make(chan struct{})
		var adErr error
		go func() {
			defer close(adDone)
			_, adErr = s.advertisement(t.Context(), principal, "")
		}()
		t.Cleanup(func() {
			blockEnablements.Store(false)
			finish()
			<-adDone
		})
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			t.Fatal("advertisement did not query channel_enablements")
		}

		catalogDone := make(chan struct{})
		go func() {
			_ = s.RemoteCatalog()
			close(catalogDone)
		}()
		t.Cleanup(func() {
			blockEnablements.Store(false)
			finish()
			<-catalogDone
		})
		select {
		case <-catalogDone:
		case <-time.After(500 * time.Millisecond):
			t.Fatal("RemoteCatalog blocked on s.mu while advertisementEntriesWithLocal read channel_enablements")
		}

		finish()
		<-adDone
		if adErr != nil {
			t.Fatalf("advertisement failed: %v", adErr)
		}
	})
}
