package http

import (
	"context"
	json "encoding/json/v2"
	stderrors "errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

func TestListenerBindFailure(t *testing.T) {
	t.Parallel()
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	s := &Service{cfg: baseconf.HTTPConfig{Addr: busy.Addr().String()}}
	err = s.RunReady(t.Context(), func() { t.Error("a failed bind must not report readiness") })
	cause, ok := errors.AsType[*net.OpError](err)
	if !errors.Is(err, errors.ErrUnavailable) || !ok || cause.Op != "listen" || cause.Addr.String() != busy.Addr().String() {
		t.Fatalf("lost bind category or cause: %v", err)
	}
	report := errors.Describe(err)
	t.Logf("RunReady startup output:\n%s", report.Text())
	if !strings.Contains(report.Detail, "already in use") {
		t.Fatalf("expected actionable conflict message, got %q", report.Detail)
	}
	for _, leaked := range []string{busy.Addr().String(), "listen tcp", "bind:"} {
		if strings.Contains(report.Detail, leaked) || strings.Contains(report.Text(), leaked) {
			t.Fatalf("listener report leaked internal socket error %q: %s", leaked, report.Text())
		}
	}
}

func TestListenErrorDetail(t *testing.T) {
	t.Parallel()
	addr := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 80}
	cases := []struct {
		name, want string
		forbid     []string
		err        error
	}{
		{
			name:   "in_use",
			want:   "already in use",
			forbid: []string{"127.0.0.1:80", "listen tcp", "bind:"},
			err:    &net.OpError{Op: "listen", Net: "tcp", Addr: addr, Err: &os.SyscallError{Syscall: "bind", Err: platformAddrInUseErr}},
		},
		{
			name:   "permission",
			want:   "insufficient permissions",
			forbid: []string{"127.0.0.1:80", "listen tcp", "bind:"},
			err:    &net.OpError{Op: "listen", Net: "tcp", Addr: addr, Err: &os.SyscallError{Syscall: "bind", Err: platformListenPermissionErr}},
		},
		{
			name:   "other",
			want:   "Check the configured address and port availability",
			forbid: []string{"raw-os-handle-42"},
			err:    stderrors.New("raw-os-handle-42"),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			detail := listenErrorDetail(tc.err)
			if !strings.Contains(detail, tc.want) {
				t.Fatalf("listenErrorDetail(%v) = %q, want substring %q", tc.err, detail, tc.want)
			}
			report := errors.Describe(errors.ErrUnavailable.Wrap(tc.err, detail))
			text := report.Text()
			for _, bad := range tc.forbid {
				if strings.Contains(detail, bad) || strings.Contains(text, bad) {
					t.Fatalf("listener report leaked %q: %s", bad, text)
				}
			}
		})
	}
}

// TestListenerRebinding runs serially before parallel tests start so no concurrent fork/exec child
// can inherit a retired loopback listener descriptor across O_CLOEXEC and reset /health.
func TestListenerRebinding(t *testing.T) {
	databasetest.Serial("retiring a loopback listener cannot overlap with parallel fork/exec subprocess tests")
	engine := gin.New()
	entered, release := make(chan struct{}), make(chan struct{})
	engine.GET("/slow", func(c *gin.Context) { close(entered); <-release; c.String(200, "finished") })
	engine.GET("/health", func(c *gin.Context) { c.String(200, "ok") })
	s := &Service{engine: engine, rebindable: true, logs: &xlog.Loggers{Service: zerolog.Nop()}, cfg: baseconf.HTTPConfig{Addr: "127.0.0.1:0", ShutdownTimeoutSeconds: 2}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ready, done := make(chan struct{}), make(chan error, 1)
	go func() { done <- s.RunReady(ctx, func() { close(ready) }) }()
	<-ready
	addr := s.listener.Addr().String()
	_, port, _ := net.SplitHostPort(addr)
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: time.Second}
	health := func() {
		t.Helper()
		r, e := client.Get("http://" + addr + "/health")
		if e != nil {
			t.Fatal(e)
		}
		b, err := io.ReadAll(r.Body)
		r.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if r.StatusCode != 200 || string(b) != "ok" {
			t.Fatalf("health = %d %q", r.StatusCode, b)
		}
	}
	health()
	busy, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	if e = s.Rebind(t.Context(), busy.Addr().String(), func() error { t.Error("committed a failed bind"); return nil }); e == nil {
		t.Fatal("busy bind accepted")
	}
	busy.Close()
	health()
	if e = s.Rebind(t.Context(), net.JoinHostPort("0.0.0.0", port), func() error { return errors.ErrUnavailable }); !errors.Is(e, errors.ErrUnavailable) {
		t.Fatal(e)
	}
	health()
	response := make(chan error, 1)
	go func() {
		r, e := client.Get("http://" + addr + "/slow")
		if e == nil {
			defer r.Body.Close()
			b, err := io.ReadAll(r.Body)
			e = err
			if string(b) != "finished" {
				e = errors.ErrInternal
			}
		}
		response <- e
	}()
	<-entered
	for _, host := range []string{"0.0.0.0", "127.0.0.1", "0.0.0.0", "127.0.0.1"} {
		if e = s.Rebind(t.Context(), net.JoinHostPort(host, port), func() error { return nil }); e != nil {
			t.Fatal(e)
		}
		if address, err := s.LoopbackURL(); err != nil || address != "http://127.0.0.1:"+port+"/" {
			t.Fatalf("desktop address after rebinding: %q, %v", address, err)
		}
		health()
	}
	close(release)
	if e = <-response; e != nil {
		t.Fatalf("in-flight request: %v", e)
	}
	cancel()
	if e = <-done; e != nil {
		t.Fatal(e)
	}
}

// A switch must not apply the process-shutdown deadline to a live streaming request.
func TestRetiredListenerDrainsUntilProcessShutdown(t *testing.T) {
	t.Parallel()
	for _, shutdown := range []bool{false, true} {
		t.Run(map[bool]string{false: "finish", true: "process shutdown"}[shutdown], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				client, connection := net.Pipe()
				defer client.Close()
				base := &finalizationListener{connection: make(chan net.Conn, 1), closed: make(chan struct{})}
				base.connection <- connection
				ln := &drainingListener{Listener: base, close: sync.OnceValue(base.Close)}
				entered, release := make(chan context.Context, 1), make(chan struct{})
				server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					entered <- r.Context()
					select {
					case <-release:
						io.WriteString(w, "finished")
					case <-r.Context().Done():
					}
				})}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan error, 1)
				go func() { done <- serve(ctx, server, ln, time.Millisecond, zerolog.Nop()) }()
				result := make(chan string, 1)
				go func() {
					io.WriteString(client, "GET / HTTP/1.1\r\nHost: example.test\r\nConnection: close\r\n\r\n")
					data, _ := io.ReadAll(client)
					result <- string(data)
				}()
				requestCtx := <-entered
				ln.retired.Store(true)
				ln.Close()
				time.Sleep(time.Minute)
				if requestCtx.Err() != nil {
					t.Fatal("sharing switch canceled an in-flight request at the process-shutdown deadline")
				}
				if shutdown {
					cancel()
				} else {
					close(release)
				}
				err := <-done
				if shutdown && !errors.Is(err, context.DeadlineExceeded) || !shutdown && err != nil {
					t.Fatalf("drain result: %v", err)
				}
				body := <-result
				if !shutdown && !strings.Contains(body, "finished") {
					t.Fatalf("lost in-flight response: %q", body)
				}
			})
		})
	}
}

type stubNetworkState struct{ state model.LANSharing }

func (s *stubNetworkState) State() model.LANSharing                             { return s.state }
func (s *stubNetworkState) SetEnabled(context.Context, bool) error              { return nil }
func (s *stubNetworkState) SetConfig(context.Context, model.NetworkPatch) error { return nil }

func TestListenerPortChangeStopAndRestart(t *testing.T) {
	databasetest.Serial("listener stop/restart touches loopback sockets")
	engine := gin.New()
	engine.GET("/health", func(c *gin.Context) { c.String(200, "ok") })
	netState := &stubNetworkState{state: model.LANSharing{HTTPEnabled: true, CanToggleHTTP: true, Port: 5031}}
	s := &Service{
		engine:     engine,
		rebindable: true,
		network:    netState,
		logs:       &xlog.Loggers{Service: zerolog.Nop()},
		cfg:        baseconf.HTTPConfig{Addr: "127.0.0.1:0", ShutdownTimeoutSeconds: 2},
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ready, done := make(chan struct{}), make(chan error, 1)
	go func() { done <- s.RunDesktop(ctx, func() { close(ready) }) }()
	<-ready

	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: time.Second}
	checkHealth := func(addr string) {
		t.Helper()
		resp, err := client.Get("http://" + addr + "/health")
		if err != nil {
			t.Fatalf("GET %s/health: %v", addr, err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("GET %s/health: status=%d", addr, resp.StatusCode)
		}
	}

	firstAddr := s.listener.Addr().String()
	checkHealth(firstAddr)

	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	secondAddr := probe.Addr().String()
	probe.Close()

	if err := s.Rebind(t.Context(), secondAddr, func() error { return nil }); err != nil {
		t.Fatalf("live port change Rebind(%s): %v", secondAddr, err)
	}
	checkHealth(secondAddr)
	if resp, err := client.Get("http://" + firstAddr + "/health"); err == nil {
		resp.Body.Close()
		t.Fatalf("old port %s still serving after Rebind to %s", firstAddr, secondAddr)
	}

	if err := s.StopListener(t.Context(), func() error { return errors.ErrUnavailable }); !errors.Is(err, errors.ErrUnavailable) {
		t.Fatalf("StopListener commit failure = %v", err)
	}
	checkHealth(secondAddr)

	if err := s.StopListener(t.Context(), func() error {
		netState.state.HTTPEnabled = false
		return nil
	}); err != nil {
		t.Fatalf("StopListener: %v", err)
	}
	if s.Listening() {
		t.Fatal("Listening() remained true after StopListener")
	}
	if _, err := s.LoopbackURL(); err == nil || !strings.Contains(err.Error(), "HTTP gateway is turned off") {
		t.Fatalf("LoopbackURL when stopped = %v", err)
	}
	if resp, err := client.Get("http://" + secondAddr + "/health"); err == nil {
		resp.Body.Close()
		t.Fatalf("stopped port %s still serving", secondAddr)
	}

	if err := s.Rebind(t.Context(), secondAddr, func() error {
		netState.state.HTTPEnabled = true
		return nil
	}); err != nil {
		t.Fatalf("Rebind from stopped state: %v", err)
	}
	if !s.Listening() {
		t.Fatal("Listening() false after restart Rebind")
	}
	checkHealth(secondAddr)

	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

type lanAccountsStub struct{ AccountService }
type lanKeysStub struct{ APIKeyService }
type lanJWTStub struct{ JWTService }

type stubSystemSettings struct{ SettingService }

func (stubSystemSettings) System(context.Context) (model.SystemSettings, error) {
	return model.SystemSettings{}, nil
}
func (stubSystemSettings) RestartRequired(model.SystemSettings) bool { return false }

func TestLANSharingAndSettingsExposeLocalURLAndListeningWithoutDeadlock(t *testing.T) {
	databasetest.Serial("binds loopback TCP listener for LANSharingResp verification")
	admin := auth.NewAPIKeyPrincipal(auth.APIKeyGrant{ID: "key_admin_net", Admin: true})
	authentication, err := auth.New(baseconf.AuthConfig{CookieName: "net-state-test"}, "", auth.Verifiers{
		Bearer: func(_ context.Context, token string) (*auth.Principal, error) {
			if token == "admin-token" {
				return admin, nil
			}
			return nil, errors.ErrUnauthenticated
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	netState := &stubNetworkState{state: model.LANSharing{HTTPEnabled: false, CanToggleHTTP: true, Port: 5031}}
	s := &Service{
		engine:     gin.New(),
		auth:       authentication,
		accounts:   lanAccountsStub{},
		keys:       lanKeysStub{},
		jwt:        lanJWTStub{},
		settings:   stubSystemSettings{},
		network:    netState,
		rebindable: true,
		logs:       &xlog.Loggers{Service: zerolog.Nop()},
		cfg:        baseconf.HTTPConfig{Addr: "127.0.0.1:0", ShutdownTimeoutSeconds: 2},
	}
	s.initAPIRouter()

	readLAN := func() LANSharingResp {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/lan-sharing", nil)
		req.Header.Set("Authorization", "Bearer admin-token")
		rec := httptest.NewRecorder()
		s.engine.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/lan-sharing status=%d body=%s", rec.Code, rec.Body.String())
		}
		var out struct {
			Data LANSharingResp `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.Data
	}
	readSettings := func() SettingsResp {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/system-settings", nil)
		req.Header.Set("Authorization", "Bearer admin-token")
		rec := httptest.NewRecorder()
		s.engine.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/system-settings status=%d body=%s", rec.Code, rec.Body.String())
		}
		var out struct {
			Data SettingsResp `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.Data
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ready, done := make(chan struct{}), make(chan error, 1)
	go func() { done <- s.RunDesktop(ctx, func() { close(ready) }) }()
	<-ready

	if lan := readLAN(); lan.Listening || lan.LocalURL != "" {
		t.Fatalf("HTTP off lan-sharing = %+v, want listening=false localURL empty", lan)
	}
	if set := readSettings(); set.LANSharing.Listening || set.LANSharing.LocalURL != "" {
		t.Fatalf("HTTP off system-settings = %+v, want listening=false localURL empty", set.LANSharing)
	}

	if err := s.Rebind(t.Context(), "127.0.0.1:0", func() error {
		netState.state.HTTPEnabled = true
		return nil
	}); err != nil {
		t.Fatalf("Rebind: %v", err)
	}
	wantURL := "http://" + s.listener.Addr().String()
	if strings.HasSuffix(wantURL, "/") {
		t.Fatalf("unexpected trailing slash: %q", wantURL)
	}
	if lan := readLAN(); !lan.Listening || lan.LocalURL != wantURL {
		t.Fatalf("HTTP on lan-sharing = %+v, want listening=true localURL=%q", lan, wantURL)
	}
	if set := readSettings(); !set.LANSharing.Listening || set.LANSharing.LocalURL != wantURL {
		t.Fatalf("HTTP on system-settings = %+v, want listening=true localURL=%q", set.LANSharing, wantURL)
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
