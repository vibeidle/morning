package channel_test

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	service "github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/internal/morning/service/events"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/tunnel"
)

// statusRecorder counts channel.status publishes while delegating delivery to the real hub, so the
// test reads an internal Hub subscription and still knows how many facts were published.
type statusRecorder struct {
	hub   *events.Hub
	mu    sync.Mutex
	items []event.Event
}

func (r *statusRecorder) Publish(ctx context.Context, value event.Event) (event.PublishResult, error) {
	if value.Type == event.ChannelStatus {
		r.mu.Lock()
		r.items = append(r.items, value)
		r.mu.Unlock()
	}
	return r.hub.Publish(ctx, value)
}

func (r *statusRecorder) PublishBatch(ctx context.Context, items []model.EventBatchItem) ([]event.PublishResult, error) {
	return r.hub.PublishBatch(ctx, items)
}

func (r *statusRecorder) Subscribe(name, subscriber string) (*event.Subscription, error) {
	return r.hub.Subscribe(name, subscriber)
}

func (r *statusRecorder) statuses() []event.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]event.Event(nil), r.items...)
}

// nextStatus waits for the next delivered channel.status event.
func nextStatus(t *testing.T, sub *event.Subscription) event.Event {
	t.Helper()
	select {
	case got := <-sub.Events():
		return got
	case <-time.After(3 * time.Second):
		t.Fatal("channel.status was not delivered")
		return event.Event{}
	}
}

// TestStatusEventFollowsConnection drives one real tunnel: ready publishes online, a competing
// connect is a 409 that changes nothing, and the closed session publishes exactly one offline.
func TestStatusEventFollowsConnection(t *testing.T) {
	t.Parallel()
	hub, err := events.New()
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	recorder := &statusRecorder{hub: hub}
	manager, err := service.New(4, service.ToolConfig{Timeout: time.Second, TimeoutMax: 600 * time.Second, RetentionDays: 7, RetentionCount: 100000}, channeltest.Store(t), nil, recorder)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	sub, err := hub.Subscribe(event.ChannelStatus, "status-connect")
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Stop()

	source := &adapter{identity: model.Channel{ChannelType: "mock", AccountID: "status", Finger: "fixture"}}
	channelID, session, connected := channeltest.StartPeer(t, t.Context(), manager, source.identity, &http.Server{Handler: channeltest.Handler(source), ReadHeaderTimeout: time.Second})
	select {
	case err := <-connected:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("channel probe did not finish")
	}

	got := recorder.statuses()
	if len(got) != 1 || got[0].ChannelID != string(channelID) || string(got[0].Data) != `{"online":true}` {
		t.Fatalf("ready did not publish one online for its channel: %+v", got)
	}
	online := nextStatus(t, sub)
	if online.ChannelID != string(channelID) || string(online.Data) != `{"online":true}` {
		t.Fatalf("subscriber did not receive the online event: %+v", online)
	}

	upgraded := false
	err = manager.Connect(t.Context(), channelID, "fixture", func() (*tunnel.Session, error) { upgraded = true; return nil, nil })
	if !errors.Is(err, errors.ErrConflict) || upgraded {
		t.Fatalf("competing connect was not a 409: %v", err)
	}
	if got := recorder.statuses(); len(got) != 1 || !manager.IsOnline(channelID) {
		t.Fatalf("409 changed the online instance: %+v", got)
	}

	if err := session.Close(); err != nil {
		t.Fatal(err)
	}
	offline := nextStatus(t, sub)
	if offline.ChannelID != string(channelID) || string(offline.Data) != `{"online":false}` {
		t.Fatalf("subscriber did not receive the offline event: %+v", offline)
	}
	got = recorder.statuses()
	if len(got) != 2 || got[1].ChannelID != string(channelID) || string(got[1].Data) != `{"online":false}` {
		t.Fatalf("disconnect did not publish exactly one offline: %+v", got)
	}
	if manager.IsOnline(channelID) {
		t.Fatal("closed session is still online")
	}

	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	if got := recorder.statuses(); len(got) != 2 {
		t.Fatalf("want one online and one offline publish, got %+v", got)
	}
}

// TestClosePublishesOfflineOnce closes the service while a source is still connected: the shutdown
// path removes the ready binding and publishes the offline fact it owes, once.
func TestClosePublishesOfflineOnce(t *testing.T) {
	t.Parallel()
	hub, err := events.New()
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	recorder := &statusRecorder{hub: hub}
	store := channeltest.Store(t)
	manager, err := service.New(4, service.ToolConfig{Timeout: time.Second, TimeoutMax: 600 * time.Second, RetentionDays: 7, RetentionCount: 100000}, store, nil, recorder)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	channeltest.Connect(t, manager, &adapter{identity: model.Channel{ChannelType: "mock", AccountID: "shutdown", Finger: "fixture"}}, nil)
	rows, err := store.Channels(t.Context(), model.Page{}, nil)
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	got := recorder.statuses()
	if len(got) != 1 || got[0].ChannelID != string(rows[0].ID) || string(got[0].Data) != `{"online":true}` {
		t.Fatalf("ready did not publish online: %+v", got)
	}

	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	got = recorder.statuses()
	if len(got) != 2 || got[1].ChannelID != string(rows[0].ID) || string(got[1].Data) != `{"online":false}` {
		t.Fatalf("Close did not publish exactly one offline: %+v", got)
	}
}

// TestReregisterExpiredReadyBinding reproduces the natural gap between heartbeat timeout and the periodic sweep.
func TestReregisterExpiredReadyBinding(t *testing.T) {
	t.Parallel()
	hub, err := events.New()
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	recorder := &statusRecorder{hub: hub}
	store := channeltest.Store(t)
	manager, err := service.New(4, service.ToolConfig{Timeout: time.Second, TimeoutMax: 600 * time.Second, RetentionDays: 7, RetentionCount: 100000}, store, nil, recorder)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	source := &adapter{identity: model.Channel{ChannelType: "mock", AccountID: "review-replace", Finger: "fixture"}}
	channeltest.Connect(t, manager, source, nil)
	rows, err := store.Channels(t.Context(), model.Page{}, nil)
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	id := rows[0].ID
	if got := recorder.statuses(); !manager.IsOnline(id) || len(got) != 1 || got[0].ChannelID != string(id) || string(got[0].Data) != `{"online":true}` {
		t.Fatal("positive control: no ready connection")
	}
	service.AgeReadyHeartbeatForTest(t, manager, id)
	if manager.IsOnline(id) {
		t.Fatal("heartbeat deadline has not elapsed")
	}
	if _, err := manager.Register(t.Context(), "", true, source.identity); err != nil {
		t.Fatal(err)
	}
	got := recorder.statuses()
	if len(got) != 2 || got[1].ChannelID != string(id) || string(got[1].Data) != `{"online":false}` {
		t.Errorf("replacement left latest event online while IsOnline=%v: %+v", manager.IsOnline(id), got)
	}
	channeltest.Connect(t, manager, source, nil)
	got = recorder.statuses()
	if !manager.IsOnline(id) || len(got) != 3 || got[2].ChannelID != string(id) || string(got[2].Data) != `{"online":true}` {
		t.Errorf("new ready binding did not publish a new online transition: online=%v events=%+v", manager.IsOnline(id), got)
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	got = recorder.statuses()
	if len(got) != 4 || got[3].ChannelID != string(id) || string(got[3].Data) != `{"online":false}` {
		t.Fatalf("replacement watchers did not preserve one transition per binding: %+v", got)
	}
}

// TestHeartbeatExpiryPublishesOfflineOnce drives expire and its watcher with a real ready tunnel,
// alongside registered bindings that never become ready and therefore owe no offline event.
func TestHeartbeatExpiryPublishesOfflineOnce(t *testing.T) {
	t.Parallel()
	hub, err := events.New()
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	recorder := &statusRecorder{hub: hub}
	store := channeltest.Store(t)
	manager, err := service.New(4, service.ToolConfig{Timeout: time.Second, TimeoutMax: 600 * time.Second, RetentionDays: 7, RetentionCount: 100000}, store, nil, recorder)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	source := &adapter{identity: model.Channel{ChannelType: "mock", AccountID: "ready-expire", Finger: "fixture"}}
	session := channeltest.Connect(t, manager, source, nil)
	rows, err := store.Channels(t.Context(), model.Page{}, nil)
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	id := rows[0].ID
	got := recorder.statuses()
	if !manager.IsOnline(id) || len(got) != 1 || got[0].ChannelID != string(id) || string(got[0].Data) != `{"online":true}` {
		t.Fatalf("positive control: real ready connection did not publish online: %+v", got)
	}
	pending, err := manager.Register(t.Context(), "", true, model.Channel{ChannelType: "mock", AccountID: "never-ready-expire", Finger: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	service.AgeReadyHeartbeatForTest(t, manager, id)
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
expired:
	for {
		select {
		case now := <-ticker.C:
			service.ExpireForTest(manager, now)
		case <-session.Done():
			break expired
		case <-deadline.C:
			t.Fatal("expiry did not close the real connection")
		}
	}
	service.ExpireForTest(manager, time.Now().Add(service.HeartbeatTimeout))
	if err := manager.Heartbeat(base.ChannelID(pending.ChannelID), "fixture"); !errors.Is(err, errors.ErrUnauthenticated) {
		t.Fatalf("never-ready expired binding was not removed: %v", err)
	}
	never, err := manager.Register(t.Context(), "", true, model.Channel{ChannelType: "mock", AccountID: "never-ready-remove", Finger: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	err = manager.Connect(t.Context(), base.ChannelID(never.ChannelID), "fixture", func() (*tunnel.Session, error) {
		return nil, errors.ErrUnavailable
	})
	if !errors.Is(err, errors.ErrUnavailable) {
		t.Fatalf("failed upgrade returned %v", err)
	}
	if err := manager.Heartbeat(base.ChannelID(never.ChannelID), "fixture"); !errors.Is(err, errors.ErrUnauthenticated) {
		t.Fatalf("never-ready failed binding was not removed: %v", err)
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	got = recorder.statuses()
	if manager.IsOnline(id) || len(got) != 2 || got[1].ChannelID != string(id) || string(got[1].Data) != `{"online":false}` {
		t.Fatalf("real ready heartbeat expiry did not publish exactly one offline: %+v", got)
	}
}
