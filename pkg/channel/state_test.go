package channel

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	channelhttp "github.com/vibeidle/morning/pkg/channel/http"
	"github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/tunnel"
)

func newTestService(t *testing.T, endpoint string) *Service {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test: SDK over yamux")
	}
	service, err := New(Config{MorningURL: endpoint, Info: model.Info{ChannelType: "mock", AccountID: "demo", SelfID: "demo"}})
	if err != nil {
		t.Fatal(err)
	}
	return service
}

func runInBackground(t *testing.T, service *Service) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- service.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("Run returned %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("Run did not stop after cancellation")
		}
	})
}

func waitPhase(t *testing.T, service *Service, phase ConnectionPhase, failed bool) ConnectionState {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		state := service.State()
		if state.Phase == phase && (!failed || !state.ErrorAt.IsZero()) {
			return state
		}
		if time.Now().After(deadline) {
			t.Fatalf("phase %q was not reached; last state %+v", phase, state)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func newTunnelServer(t *testing.T, tunnelStatus int) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/channel":
			channelhttp.WriteResponse(w, r, http.StatusOK, channelhttp.Response{Code: channelhttp.CodeOK, Data: model.Registration{ChannelID: "ch_0000000000e008000000000001", HeartbeatIntervalSeconds: 30, HeartbeatTimeoutSeconds: 90}})
		case "/api/channel/heartbeat":
			channelhttp.WriteResponse(w, r, http.StatusOK, channelhttp.Response{Code: channelhttp.CodeOK, Data: model.HeartbeatResponse{Alive: true}})
		case "/api/channel/tunnel":
			channelhttp.WriteResponse(w, r, tunnelStatus, channelhttp.Response{Code: "common.unavailable"})
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestStateRegistrationConflict(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		channelhttp.WriteResponse(w, r, http.StatusConflict, channelhttp.Response{Code: "common.conflict"})
	}))
	defer server.Close()
	service := newTestService(t, server.URL)
	runInBackground(t, service)
	state := waitPhase(t, service, PhaseConflict, true)
	if state.Error == "" || state.ChangedAt.IsZero() || state.ErrorAt.IsZero() {
		t.Fatal("conflict state lacks a safe summary or time", state)
	}
}

func TestStateTunnelConflict(t *testing.T) {
	t.Parallel()
	server := newTunnelServer(t, http.StatusConflict)
	defer server.Close()
	service := newTestService(t, server.URL)
	runInBackground(t, service)
	state := waitPhase(t, service, PhaseConflict, true)
	if state.Error == "" || state.ErrorAt.IsZero() {
		t.Fatal("tunnel conflict state lacks a safe summary or time", state)
	}
}

func TestStateAuthFailed(t *testing.T) {
	t.Parallel()
	t.Run("tunnel", func(t *testing.T) {
		server := newTunnelServer(t, http.StatusUnauthorized)
		defer server.Close()
		service := newTestService(t, server.URL)
		runInBackground(t, service)
		state := waitPhase(t, service, PhaseAuthFailed, true)
		if state.Error == "" || state.ErrorAt.IsZero() {
			t.Fatal("auth failure state lacks a safe summary or time", state)
		}
	})
	t.Run("registration", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			channelhttp.WriteResponse(w, r, http.StatusUnauthorized, channelhttp.Response{Code: "common.unauthenticated"})
		}))
		defer server.Close()
		service := newTestService(t, server.URL)
		if err := service.Run(t.Context()); !errors.Is(err, errors.ErrUnauthenticated) {
			t.Fatal(err)
		}
		state := service.State()
		if state.Phase != PhaseAuthFailed || state.Error == "" || state.ErrorAt.IsZero() {
			t.Fatal("rejected registration did not leave an auth failure state", state)
		}
	})
}

func TestStateOffline(t *testing.T) {
	t.Parallel()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	endpoint := "http://" + listener.Addr().String()
	if err = listener.Close(); err != nil {
		t.Fatal(err)
	}
	service := newTestService(t, endpoint)
	runInBackground(t, service)
	state := waitPhase(t, service, PhaseOffline, true)
	if state.Error == "" || state.ErrorAt.IsZero() {
		t.Fatal("offline state lacks a safe summary or time", state)
	}
}

func TestStateOnline(t *testing.T) {
	t.Parallel()
	sessions := make(chan *tunnel.Session, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/channel":
			channelhttp.WriteResponse(w, r, http.StatusOK, channelhttp.Response{Code: channelhttp.CodeOK, Data: model.Registration{ChannelID: "ch_0000000000e008000000000001", HeartbeatIntervalSeconds: 30, HeartbeatTimeoutSeconds: 90}})
		case "/api/channel/heartbeat":
			channelhttp.WriteResponse(w, r, http.StatusOK, channelhttp.Response{Code: channelhttp.CodeOK, Data: model.HeartbeatResponse{Alive: true}})
		case "/api/channel/tunnel":
			session, err := tunnel.Upgrade(w, r)
			if err != nil {
				t.Error(err)
				return
			}
			sessions <- session
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	service := newTestService(t, server.URL)
	runInBackground(t, service)
	state := waitPhase(t, service, PhaseOnline, false)
	if state.Error != "" || state.ChangedAt.IsZero() {
		t.Fatal("online state retained a failure summary", state)
	}
	if !state.ErrorAt.IsZero() {
		t.Fatal("online state recorded a failure that did not happen", state)
	}
	select {
	case session := <-sessions:
		defer session.Close()
	case <-time.After(time.Second):
		t.Fatal("tunnel session was not established")
	}
}

// startRun starts one Run and returns separate cancellation and completion channels for asserting state after Run returns.
func startRun(t *testing.T, service *Service) (context.CancelFunc, <-chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- service.Run(ctx) }()
	return cancel, done
}

func waitRun(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return")
		return nil
	}
}

func newUpgradeServer(t *testing.T) (*httptest.Server, <-chan *tunnel.Session) {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test: SDK over yamux")
	}
	sessions := make(chan *tunnel.Session, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/channel":
			channelhttp.WriteResponse(w, r, http.StatusOK, channelhttp.Response{Code: channelhttp.CodeOK, Data: model.Registration{ChannelID: "ch_0000000000e008000000000001", HeartbeatIntervalSeconds: 30, HeartbeatTimeoutSeconds: 90}})
		case "/api/channel/heartbeat":
			channelhttp.WriteResponse(w, r, http.StatusOK, channelhttp.Response{Code: channelhttp.CodeOK, Data: model.HeartbeatResponse{Alive: true}})
		case "/api/channel/tunnel":
			session, err := tunnel.Upgrade(w, r)
			if err != nil {
				t.Error(err)
				return
			}
			sessions <- session
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server, sessions
}

func TestStateOfflineAfterCancelOnline(t *testing.T) {
	t.Parallel()
	server, sessions := newUpgradeServer(t)
	service := newTestService(t, server.URL)
	cancel, done := startRun(t, service)
	waitPhase(t, service, PhaseOnline, false)
	cancel()
	if err := waitRun(t, done); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	state := service.State()
	if state.Phase != PhaseOffline {
		t.Fatalf("state after cancel = %+v, want offline", state)
	}
	if state.Error != "" {
		t.Fatalf("normal stop retained an error summary: %+v", state)
	}
	if state.ChangedAt.IsZero() {
		t.Fatal("offline state has no ChangedAt")
	}
	if !state.ErrorAt.IsZero() {
		t.Fatalf("normal stop recorded a failure time: %+v", state)
	}
	select {
	case session := <-sessions:
		defer session.Close()
	default:
	}
}

func TestStateOfflineAfterCancelConnecting(t *testing.T) {
	t.Parallel()
	requested := make(chan struct{}, 1)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		select {
		case requested <- struct{}{}:
		default:
		}
		<-release
	}))
	defer server.Close()
	defer close(release)
	service := newTestService(t, server.URL)
	cancel, done := startRun(t, service)
	waitPhase(t, service, PhaseConnecting, false)
	select {
	case <-requested:
	case <-time.After(time.Second):
		t.Fatal("registration request was not started")
	}
	cancel()
	if err := waitRun(t, done); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	state := service.State()
	if state.Phase != PhaseOffline || state.Error != "" {
		t.Fatalf("state after canceling the first attempt = %+v, want offline without error", state)
	}
}

func TestStateOfflineAfterRemoteCloseThenReconnect(t *testing.T) {
	t.Parallel()
	var tunnels atomic.Int32
	closeFirst := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/channel":
			channelhttp.WriteResponse(w, r, http.StatusOK, channelhttp.Response{Code: channelhttp.CodeOK, Data: model.Registration{ChannelID: "ch_0000000000e008000000000001", HeartbeatIntervalSeconds: 30, HeartbeatTimeoutSeconds: 90}})
		case "/api/channel/heartbeat":
			channelhttp.WriteResponse(w, r, http.StatusOK, channelhttp.Response{Code: channelhttp.CodeOK, Data: model.HeartbeatResponse{Alive: true}})
		case "/api/channel/tunnel":
			session, err := tunnel.Upgrade(w, r)
			if err != nil {
				t.Error(err)
				return
			}
			if tunnels.Add(1) == 1 {
				<-closeFirst
				_ = session.Close()
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	service := newTestService(t, server.URL)
	cancel, done := startRun(t, service)
	waitPhase(t, service, PhaseOnline, false)
	close(closeFirst)
	offline := waitPhase(t, service, PhaseOffline, true)
	if offline.Error == "" || offline.ErrorAt.IsZero() {
		t.Fatalf("offline state after remote close lacks a summary or time: %+v", offline)
	}
	waitPhase(t, service, PhaseOnline, false)
	cancel()
	if err := waitRun(t, done); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if state := service.State(); state.Phase != PhaseOffline || state.Error != "" {
		t.Fatalf("state after cancel = %+v, want offline without error", state)
	}
}

// TestStateRetryKeepsFailurePhase fixes the R7 decision: connecting belongs only to the first attempt;
// retries retain the latest failure phase to avoid flickering between conflict and connecting.
func TestStateRetryKeepsFailurePhase(t *testing.T) {
	t.Parallel()
	var attempts atomic.Int32
	retryStarted := make(chan struct{})
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/channel":
			if attempts.Add(1) == 1 {
				channelhttp.WriteResponse(w, r, http.StatusConflict, channelhttp.Response{Code: "common.conflict"})
				return
			}
			close(retryStarted)
			<-release
			channelhttp.WriteResponse(w, r, http.StatusOK, channelhttp.Response{Code: channelhttp.CodeOK, Data: model.Registration{ChannelID: "ch_0000000000e008000000000001", HeartbeatIntervalSeconds: 30, HeartbeatTimeoutSeconds: 90}})
		case "/api/channel/heartbeat":
			channelhttp.WriteResponse(w, r, http.StatusOK, channelhttp.Response{Code: channelhttp.CodeOK, Data: model.HeartbeatResponse{Alive: true}})
		case "/api/channel/tunnel":
			if _, err := tunnel.Upgrade(w, r); err != nil {
				t.Error(err)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	resume := sync.OnceFunc(func() { close(release) })
	t.Cleanup(resume)
	service := newTestService(t, server.URL)
	cancel, done := startRun(t, service)
	defer func() {
		cancel()
		_ = waitRun(t, done)
	}()
	waitPhase(t, service, PhaseConflict, true)
	select {
	case <-retryStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("retry did not start")
	}
	state := service.State()
	if state.Phase != PhaseConflict || state.Error == "" {
		t.Fatalf("retry changed the displayed phase: %+v, want the last failure", state)
	}
	resume()
	waitPhase(t, service, PhaseOnline, false)
	if state := service.State(); state.Error != "" {
		t.Fatalf("online state retained an error summary: %+v", state)
	}
}

func TestReconnectBackoffPolicy(t *testing.T) {
	t.Parallel()
	unixInit, unixMax, unixReset := reconnectBackoffPolicy("unix:///tmp/channel.sock")
	if unixInit != 500*time.Millisecond || unixMax != 3*time.Second || unixReset != time.Second {
		t.Fatalf("unix policy = (%s, %s, %s), want (500ms, 3s, 1s)", unixInit, unixMax, unixReset)
	}
	httpInit, httpMax, httpReset := reconnectBackoffPolicy("https://morning.example.com")
	if httpInit != time.Second || httpMax != 30*time.Second || httpReset != 5*time.Second {
		t.Fatalf("http policy = (%s, %s, %s), want (1s, 30s, 5s)", httpInit, httpMax, httpReset)
	}
}
