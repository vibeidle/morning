package agentchannel

import (
	"context"
	stderrors "errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/morningcli/query/querytest"
	"github.com/vibeidle/morning/internal/morningcli/store"
	"github.com/vibeidle/morning/internal/testutil"
	"github.com/vibeidle/morning/pkg/channel"
	channelhttp "github.com/vibeidle/morning/pkg/channel/http"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/tunnel"
)

// fakeTunnelMorning provides registration, heartbeats, and a real yamux tunnel, supporting suspended or rejected event responses.
type fakeTunnelMorning struct {
	server       *httptest.Server
	hang         atomic.Bool
	rejectReason atomic.Pointer[string]
	entered      chan struct{}
	mu           sync.Mutex
	sessions     []*tunnel.Session
}

func newFakeTunnelMorning(t *testing.T) *fakeTunnelMorning {
	t.Helper()
	fake := &fakeTunnelMorning{entered: make(chan struct{}, 1)}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/channel", fake.register)
	mux.HandleFunc("/api/channel/heartbeat", fake.heartbeat)
	mux.HandleFunc("/api/channel/tunnel", fake.tunnel)
	fake.server = httptest.NewServer(mux)
	t.Cleanup(func() {
		fake.server.Close()
		fake.mu.Lock()
		sessions := fake.sessions
		fake.sessions = nil
		fake.mu.Unlock()
		for _, session := range sessions {
			_ = session.Close()
		}
	})
	return fake
}

func (f *fakeTunnelMorning) register(w http.ResponseWriter, r *http.Request) {
	channelhttp.WriteResponse(w, r, http.StatusOK, channelhttp.Response{Code: channelhttp.CodeOK, Data: channelmodel.Registration{
		ChannelID:                "ch_0000000000e008000000000001",
		HeartbeatIntervalSeconds: 1,
		HeartbeatTimeoutSeconds:  30,
	}})
}

func (f *fakeTunnelMorning) heartbeat(w http.ResponseWriter, r *http.Request) {
	channelhttp.WriteResponse(w, r, http.StatusOK, channelhttp.Response{Code: channelhttp.CodeOK, Data: channelmodel.HeartbeatResponse{Alive: true}})
}

func (f *fakeTunnelMorning) tunnel(w http.ResponseWriter, r *http.Request) {
	session, err := tunnel.Upgrade(w, r)
	if err != nil {
		return
	}
	f.mu.Lock()
	f.sessions = append(f.sessions, session)
	f.mu.Unlock()
	server := &http.Server{Handler: http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/api/channel/events" {
			http.NotFound(writer, request)
			return
		}
		if f.hang.CompareAndSwap(true, false) {
			f.entered <- struct{}{}
			<-request.Context().Done()
			return
		}
		if reason := f.rejectReason.Load(); reason != nil {
			channelhttp.WriteResponse(writer, request, http.StatusOK, channelhttp.Response{Code: channelhttp.CodeOK, Data: map[string]any{
				"events": []channelmodel.EventResult{{Notification: "rejected", Reason: *reason}},
			}})
			return
		}
		channelhttp.WriteResponse(writer, request, http.StatusOK, channelhttp.Response{Code: channelhttp.CodeOK, Data: map[string]any{
			"events": []channelmodel.EventResult{{Notification: "accepted"}},
		}})
	})}
	go func() { _ = session.Serve(server) }()
}

func TestPublisherHasBoundedRequestAndHonorsCancellation(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"deadline", "cancellation"} {
		t.Run(mode, func(t *testing.T) {
			fake := newFakeTunnelMorning(t)
			cliHome := t.TempDir()
			local, reader := openIndex(t, cliHome)
			at := time.Now().UTC()
			if _, err := querytest.CommitFixtures(t.Context(), local, querytest.FixtureSession{
				Agent:   "claude",
				ID:      "session-alpha",
				Payload: []byte(`{"agent":"claude","nativeSessionID":"native","title":"Demo","updatedAt":"2026-01-01T00:00:00Z"}`),
				Messages: []channelmodel.Message{
					{ID: "message-seed", SessionID: "session-alpha", SenderID: "user", Type: "text", Content: "seed", Time: at},
				},
			}); err != nil {
				t.Fatalf("seed projection: %v", err)
			}

			service, err := New(Options{Agent: "claude", Home: cliHome, Server: fake.server.URL, AccountID: testScope, Reader: reader})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- service.Run(ctx) }()
			defer func() {
				cancel()
				select {
				case err := <-done:
					if err != nil {
						t.Errorf("service run: %v", err)
					}
				case <-time.After(5 * time.Second):
					t.Error("channel service did not stop")
				}
			}()
			waitFor(t, 10*time.Second, "channel online", func() bool { return service.State().Phase == channel.PhaseOnline })

			snapshot := messagePayload(t, channelmodel.Message{ID: "message-seed", SessionID: "session-alpha", SenderID: "user", Type: "text", Content: "seed", Time: at})
			publisher := NewPublisher(service)
			lifetime := testutil.Context(t)
			fake.hang.Store(true)
			if mode == "deadline" {
				publisher.timeout = 150 * time.Millisecond
				err = publisher.Publish(lifetime, "claude", "session-alpha", store.EventCreated, snapshot)
				if !stderrors.Is(err, context.DeadlineExceeded) || lifetime.Err() != nil {
					t.Fatalf("publisher's own deadline did not bound the request: %v (test: %v)", err, lifetime.Err())
				}
			} else {
				requestCtx, stopRequest := context.WithCancel(lifetime)
				defer stopRequest()
				result := make(chan error, 1)
				go func() {
					result <- publisher.Publish(requestCtx, "claude", "session-alpha", store.EventCreated, snapshot)
				}()
				select {
				case <-fake.entered:
				case err := <-result:
					t.Fatalf("publish returned before reaching the handler: %v", err)
				case <-lifetime.Done():
					t.Fatal("event handler was not reached:", lifetime.Err())
				}
				stopRequest()
				select {
				case err := <-result:
					if !stderrors.Is(err, context.Canceled) {
						t.Fatalf("canceled publish error = %v, want context.Canceled", err)
					}
				case <-lifetime.Done():
					t.Fatal("canceled publish did not return:", lifetime.Err())
				}
			}
			fake.hang.Store(false)
			publisher.timeout = defaultPublishTimeout
			if err := publisher.Publish(lifetime, "claude", "session-alpha", store.EventCreated, snapshot); err != nil {
				t.Fatalf("second publish: %v", err)
			}
		})
	}
}

// TestPublisherAndServiceReportReturnErrorOnRejectedEvent verifies M6:
// Single-event helpers return a descriptive non-nil error when Morning rejects an event with HTTP 200.
func TestPublisherAndServiceReportReturnErrorOnRejectedEvent(t *testing.T) {
	t.Parallel()
	fake := newFakeTunnelMorning(t)
	cliHome := t.TempDir()
	local, reader := openIndex(t, cliHome)
	at := time.Now().UTC()
	if _, err := querytest.CommitFixtures(t.Context(), local, querytest.FixtureSession{
		Agent:   "claude",
		ID:      "session-reject",
		Payload: []byte(`{"agent":"claude","nativeSessionID":"native","title":"Demo","updatedAt":"2026-01-01T00:00:00Z"}`),
		Messages: []channelmodel.Message{
			{ID: "message-reject", SessionID: "session-reject", SenderID: "user", Type: "text", Content: "seed", Time: at},
		},
	}); err != nil {
		t.Fatalf("seed projection: %v", err)
	}

	service, err := New(Options{Agent: "claude", Home: cliHome, Server: fake.server.URL, AccountID: testScope, Reader: reader})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- service.Run(ctx) }()
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("service run: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("channel service did not stop")
		}
	}()
	waitFor(t, 10*time.Second, "channel online", func() bool { return service.State().Phase == channel.PhaseOnline })

	reason := "Invalid message.created payload."
	fake.rejectReason.Store(&reason)
	snapshot := messagePayload(t, channelmodel.Message{ID: "message-reject", SessionID: "session-reject", SenderID: "user", Type: "text", Content: "seed", Time: at})
	publisher := NewPublisher(service)
	lifetime := testutil.Context(t)

	err = publisher.Publish(lifetime, "claude", "session-reject", store.EventCreated, snapshot)
	if !errors.Is(err, errors.ErrInvalidArgument) || !strings.Contains(err.Error(), reason) {
		t.Fatalf("publisher.Publish err = %v, want ErrInvalidArgument containing %q", err, reason)
	}

	ev, err := channel.NewEvent("custom.rejected", map[string]any{"ok": true})
	if err != nil {
		t.Fatal(err)
	}
	err = service.Report(lifetime, ev.Type, ev.Time, ev.Data)
	if !errors.Is(err, errors.ErrInvalidArgument) || !strings.Contains(err.Error(), reason) {
		t.Fatalf("service.Report err = %v, want ErrInvalidArgument containing %q", err, reason)
	}
}
