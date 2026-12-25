package channel

import (
	"context"
	"sync"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/tunnel"
)

func TestKeyRecoveryAndConnectionFence(t *testing.T) {
	t.Parallel()
	info := model.Channel{ID: base.NewChannelID(), ChannelType: "mock", AccountID: "demo", Finger: "stable"}
	load := func(context.Context, string) (model.Channel, error) { return info, nil }
	first, err := newConnections(2, ToolConfig{Timeout: time.Second, TimeoutMax: 600 * time.Second, RetentionDays: 7, RetentionCount: 100000}, load, HeartbeatInterval)
	if err != nil {
		t.Fatal(err)
	}
	_, err = first.register(t.Context(), info, func(context.Context, model.Channel) (model.Channel, error) { return info, nil })
	if err != nil {
		t.Fatal(err)
	}
	first.Close()
	second, err := newConnections(2, ToolConfig{Timeout: time.Second, TimeoutMax: 600 * time.Second, RetentionDays: 7, RetentionCount: 100000}, load, HeartbeatInterval)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	id, err := second.Authenticate(t.Context(), "", true, info.ID, "stable")
	if err != nil || id != info.ID {
		t.Fatal(id, err)
	}
	if second.IsOnline(info.ID) {
		t.Fatal("DB restoration fabricated a live tunnel")
	}
	second.mu.Lock()
	second.bindings[id].heartbeat = time.Now().Add(-time.Hour)
	second.mu.Unlock()
	if err := second.Heartbeat(id, "stable"); err != nil {
		t.Fatal("offline heartbeat rejected", err)
	}
	if _, err := second.Authenticate(t.Context(), "", true, info.ID, "other"); !errors.Is(err, errors.ErrUnauthenticated) {
		t.Fatal(err)
	}
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		done <- second.WithSession(t.Context(), id, "stable", func(ctx context.Context, _ model.Channel) error {
			close(entered)
			<-release
			if err := second.Connect(ctx, info.ID, info.Finger, func() (*tunnel.Session, error) { return nil, errors.ErrUnavailable }); !errors.Is(err, errors.ErrUnauthenticated) {
				t.Errorf("replaced request connected to the new binding: %v", err)
			}
			return second.ApplySession(ctx, func() error { t.Error("old binding committed"); return nil })
		})
	}()
	<-entered
	if _, err := second.register(t.Context(), info, func(context.Context, model.Channel) (model.Channel, error) { return info, nil }); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-done; !errors.Is(err, errors.ErrUnauthenticated) {
		t.Fatal(err)
	}
	if err := second.Heartbeat(id, "stable"); err != nil {
		t.Fatal(err)
	}
}

func TestCommitDoesNotBlockOtherChannelHeartbeat(t *testing.T) {
	t.Parallel()
	s, err := newConnections(4, ToolConfig{Timeout: time.Second, TimeoutMax: 600 * time.Second, RetentionDays: 7, RetentionCount: 100000}, nil, HeartbeatInterval)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	register := func(account string) (model.Channel, model.Registration) {
		t.Helper()
		info := model.Channel{ID: base.NewChannelID(), ChannelType: "mock", AccountID: account, Finger: "stable"}
		reg, err := s.register(t.Context(), info, func(context.Context, model.Channel) (model.Channel, error) { return info, nil })
		if err != nil {
			t.Fatal(err)
		}
		return info, reg
	}
	first, _ := register("slow")
	second, _ := register("fast")
	entered, release, finished := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		finished <- s.WithSession(t.Context(), first.ID, first.Finger, func(ctx context.Context, _ model.Channel) error {
			return s.ApplySession(ctx, func() error { close(entered); <-release; return nil })
		})
	}()
	defer func() {
		close(release)
		if err := <-finished; err != nil {
			t.Error(err)
		}
	}()
	<-entered
	heartbeat := make(chan error, 1)
	go func() { heartbeat <- s.Heartbeat(second.ID, second.Finger) }()
	select {
	case err := <-heartbeat:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("unrelated heartbeat blocked by a local commit")
	}
}

func TestKeyRecoveryRejectsReplacedFingerprint(t *testing.T) {
	t.Parallel()
	info := model.Channel{ID: base.NewChannelID(), ChannelType: "mock", AccountID: "demo", Finger: "old"}
	var mu sync.Mutex
	loaded, resume := make(chan struct{}), make(chan struct{})
	calls := 0
	load := func(context.Context, string) (model.Channel, error) {
		mu.Lock()
		snapshot := info
		calls++
		first := calls == 1
		mu.Unlock()
		if first {
			close(loaded)
			<-resume
		}
		return snapshot, nil
	}
	s, err := newConnections(2, ToolConfig{Timeout: time.Second, TimeoutMax: 600 * time.Second, RetentionDays: 7, RetentionCount: 100000}, load, HeartbeatInterval)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	done := make(chan error, 1)
	go func() { _, err := s.Authenticate(t.Context(), "", true, info.ID, "old"); done <- err }()
	<-loaded
	replacement := info
	replacement.Finger = "new"
	_, err = s.register(t.Context(), replacement, func(context.Context, model.Channel) (model.Channel, error) {
		mu.Lock()
		info = replacement
		mu.Unlock()
		return replacement, nil
	})
	if err != nil {
		close(resume)
		<-done
		t.Fatal(err)
	}
	s.mu.Lock()
	b := s.bindings[replacement.ID]
	s.mu.Unlock()
	s.remove(replacement.ID, b)
	close(resume)
	if err := <-done; !errors.Is(err, errors.ErrUnauthenticated) {
		t.Fatalf("replaced fingerprint recovered: %v", err)
	}
	if _, err := s.Authenticate(t.Context(), "", true, info.ID, "old"); !errors.Is(err, errors.ErrUnauthenticated) {
		t.Fatalf("replaced fingerprint still accepted: %v", err)
	}
}
