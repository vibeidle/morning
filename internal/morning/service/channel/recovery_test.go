package channel

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/tunnel"
)

// TestClosedBindingMustNotBeReused covers the gap after a session closes but before its watcher acquires the binding lock.
func TestClosedBindingMustNotBeReused(t *testing.T) {
	t.Parallel()
	m, e := newConnections(2, ToolConfig{Timeout: time.Second, TimeoutMax: 600 * time.Second, RetentionDays: 7, RetentionCount: 100000}, nil, HeartbeatInterval)
	if e != nil {
		t.Fatal(e)
	}
	defer m.Close()
	info := model.Channel{ID: base.NewChannelID(), ChannelType: "mock", AccountID: "a", Finger: "f"}
	_, e = m.register(t.Context(), info, func(context.Context, model.Channel) (model.Channel, error) { return info, nil })
	if e != nil {
		t.Fatal(e)
	}
	accepted := make(chan *tunnel.Session, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s, e := tunnel.Upgrade(w, r)
		if e != nil {
			t.Error(e)
			return
		}
		accepted <- s
	}))
	defer srv.Close()
	peer, e := tunnel.Dial(t.Context(), srv.URL, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer peer.Close()
	old := <-accepted
	old.Close()
	m.mu.Lock()
	m.bindings[info.ID].session = old
	m.mu.Unlock()
	upgraded := false
	e = m.Connect(t.Context(), info.ID, info.Finger, func() (*tunnel.Session, error) { upgraded = true; return nil, errors.ErrUnavailable })
	if upgraded || !errors.Is(e, errors.ErrConflict) {
		t.Fatalf("closed binding reused before old watcher cleanup: upgraded=%v err=%v", upgraded, e)
	}
}
func TestRecoveredBindingGetsHeartbeatGracePeriod(t *testing.T) {
	t.Parallel()
	info := model.Channel{ID: base.NewChannelID(), ChannelType: "mock", AccountID: "a", Finger: "f"}
	m, e := newConnections(2, ToolConfig{Timeout: time.Second, TimeoutMax: 600 * time.Second, RetentionDays: 7, RetentionCount: 100000}, func(context.Context, string) (model.Channel, error) { return info, nil }, HeartbeatInterval)
	if e != nil {
		t.Fatal(e)
	}
	defer m.Close()
	id, e := m.Authenticate(t.Context(), "", true, info.ID, info.Finger)
	if e != nil {
		t.Fatal(e)
	}
	m.expire(time.Now())
	if e := m.Heartbeat(id, info.Finger); e != nil {
		t.Fatalf("newly recovered authorization expired immediately: %v", e)
	}
}
