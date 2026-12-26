package daemon

import (
	"context"
	json "encoding/json/v2"
	stderrors "errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/morningcli/agentchannel"
	"github.com/vibeidle/morning/internal/morningcli/config"
	"github.com/vibeidle/morning/internal/morningcli/ipc"
	"github.com/vibeidle/morning/internal/morningcli/platform"
	"github.com/vibeidle/morning/internal/morningcli/scan"
	"github.com/vibeidle/morning/internal/testutil"
	channelpkg "github.com/vibeidle/morning/pkg/channel"
	"github.com/vibeidle/morning/pkg/errors"
)

// testConfig uses a short temporary path and resolves its real path the same way as the daemon.
func testConfig(t *testing.T) (config.Config, string) {
	t.Helper()
	baseDir := "/tmp"
	if runtime.GOOS == "windows" {
		baseDir = ""
	}
	raw, err := os.MkdirTemp(baseDir, "mc")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(raw) })
	home, err := filepath.EvalSymlinks(raw)
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	accountID := "tester@host"
	isolateAgentHomes(t, home)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(server.Close)
	return config.Config{Agent: "claude", Home: home, Server: server.URL, AccountID: &accountID}, home
}

func startForeground(t *testing.T, cfg config.Config, ctx context.Context) <-chan error {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test: database")
	}
	result := make(chan error, 1)
	go func() { result <- Run(ctx, cfg) }()
	return result
}

// isolateAgentHomes points the default directories at temporary paths so daemon tests cannot read the developer's real history.
func isolateAgentHomes(t *testing.T, home string) {
	t.Helper()
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "agents", "claude"))
	t.Setenv("CODEX_HOME", filepath.Join(home, "agents", "codex"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "agents", "xdg"))
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", filepath.Join(home, "agents", "pi"))
}

func waitReady(t *testing.T, home string) *ipc.Status {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		status, err := Status(context.Background(), home)
		if err == nil {
			return status
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("daemon did not become ready")
	return nil
}

func waitResult(t *testing.T, result <-chan error) error {
	t.Helper()
	select {
	case err := <-result:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("daemon did not exit")
		return nil
	}
}

// TestStatusListsAvailableProviders runs serially because testConfig sets CLAUDE_CONFIG_DIR and the other provider homes.
func TestStatusListsAvailableProviders(t *testing.T) {
	cfg, home := testConfig(t)
	dir := filepath.Join(home, "agents", "claude", "projects", "-tmp-demo")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("create claude fixture: %v", err)
	}
	line := `{"type":"user","uuid":"u1","sessionId":"s1","timestamp":"2026-01-01T00:00:00Z","message":{"role":"user","content":"Hi"}}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "s1.jsonl"), []byte(line), 0o600); err != nil {
		t.Fatalf("write claude fixture: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := startForeground(t, cfg, ctx)
	status := waitReady(t, home)
	if status.Agents.State != ipc.AgentsReady || len(status.Agents.Providers) != 1 || status.Agents.Providers[0] != "claude" {
		t.Fatalf("agents = %+v, want claude provider", status.Agents)
	}
	cancel()
	if err := waitResult(t, result); err != nil {
		t.Fatalf("daemon exit: %v", err)
	}
}

// TestLifecycle runs serially because testConfig sets CLAUDE_CONFIG_DIR and the other provider homes.
// The next connection attempt proves the first ended even if the reported state is wrong.
func TestLifecycle(t *testing.T) {
	cfg, home := testConfig(t)
	if err := os.Chmod(home, 0o755); err != nil {
		t.Fatal(err)
	}
	ctx := testutil.Context(t)
	attemptStarted := make(chan struct{}, 1)
	releaseAttempt := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case attemptStarted <- struct{}{}:
		default:
		}
		select {
		case <-releaseAttempt:
			w.WriteHeader(http.StatusServiceUnavailable)
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(server.Close)
	release := sync.OnceFunc(func() { close(releaseAttempt) })
	t.Cleanup(release)
	cfg.Server = server.URL
	result := startForeground(t, cfg, ctx)

	select {
	case err := <-result:
		t.Fatalf("daemon exited before Channel connection: %v", err)
	case <-attemptStarted:
	case <-ctx.Done():
		t.Fatalf("Channel did not start its connection attempt: %v", ctx.Err())
	}
	status := waitReady(t, home)
	if status.Channel.State != ipc.ChannelConnecting {
		t.Fatalf("channel during the first attempt = %+v, want connecting", status.Channel)
	}
	release()
	select {
	case <-attemptStarted:
	case <-ctx.Done():
		t.Fatalf("Channel did not retry after its first failure: %v", ctx.Err())
	}
	status, err := Status(ctx, home)
	if err != nil {
		t.Fatalf("Status() after the first connection attempt: %v", err)
	}
	if status.Daemon.State != ipc.DaemonRunning || status.Daemon.PID <= 0 || status.Daemon.Home != home {
		t.Fatalf("daemon status = %+v", status.Daemon)
	}
	if status.Index.State != ipc.IndexReady || status.Agents.State != ipc.AgentsReady || len(status.Agents.Providers) != 1 || status.Agents.Providers[0] != "claude" {
		t.Fatalf("index/agents = %+v/%+v, want ready/ready with claude provider", status.Index, status.Agents)
	}
	if status.Channel.State != ipc.ChannelOffline || status.Platform.State != ipc.PlatformAbsent {
		t.Fatalf("channel/platform = %+v/%+v, want offline/absent", status.Channel, status.Platform)
	}
	if status.Diagnostics.Orphans == nil || status.Diagnostics.ParseFailures == nil || status.Diagnostics.StaleSources == nil {
		t.Fatalf("diagnostics = %+v, want known counts from storage", status.Diagnostics)
	}
	if *status.Diagnostics.Orphans != 0 || *status.Diagnostics.ParseFailures != 0 || *status.Diagnostics.StaleSources != 0 {
		t.Fatalf("diagnostics = %+v, want zero", status.Diagnostics)
	}
	wantFilePerm := testutil.DefaultPermissions(0o644)
	for _, name := range []string{"meta.db", "sessions.db"} {
		info, err := os.Stat(filepath.Join(home, "db", name))
		if err != nil {
			t.Fatalf("stat %s: %v", name, err)
		}
		if info.Mode().Perm() != wantFilePerm {
			t.Fatalf("%s permissions = %04o, want %04o", name, info.Mode().Perm(), wantFilePerm)
		}
	}
	logInfo, err := os.Stat(filepath.Join(home, "logs", "service.log"))
	if err != nil {
		t.Fatalf("stat log: %v", err)
	}
	if logInfo.Mode().Perm() != wantFilePerm {
		t.Fatalf("log permissions = %04o, want %04o", logInfo.Mode().Perm(), wantFilePerm)
	}
	socketInfo, err := os.Stat(SocketPath(home))
	if err != nil {
		t.Fatalf("stat socket: %v", err)
	}
	if socketInfo.Mode().Perm() != 0o666 {
		t.Fatalf("socket permissions = %04o, want 0666", socketInfo.Mode().Perm())
	}

	again, started, err := Start(context.Background(), cfg)
	if err != nil || started {
		t.Fatalf("Start() = %v, %v, want idempotent success", started, err)
	}
	if again.Daemon.PID != status.Daemon.PID {
		t.Fatalf("Start() pid = %d, want %d", again.Daemon.PID, status.Daemon.PID)
	}
	if err := Run(context.Background(), cfg); !errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("second Run() error = %v, want ErrAlreadyRunning", err)
	}

	stopped, err := Stop(context.Background(), home)
	if err != nil {
		t.Fatalf("Stop() error = %v", err)
	}
	if !stopped {
		t.Fatal("Stop() reported an already-stopped daemon")
	}
	if err := waitResult(t, result); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if _, err := os.Stat(SocketPath(home)); !stderrors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket still exists after stop: %v", err)
	}
	if _, err := Status(context.Background(), home); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("Status() after stop error = %v, want ErrNotRunning", err)
	}
}

// TestContextCancelSharesCleanup runs serially because testConfig sets CLAUDE_CONFIG_DIR and the other provider homes.
func TestContextCancelSharesCleanup(t *testing.T) {
	cfg, home := testConfig(t)
	ctx, cancel := context.WithCancel(context.Background())
	result := startForeground(t, cfg, ctx)
	waitReady(t, home)
	cancel()
	if err := waitResult(t, result); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if _, err := os.Stat(SocketPath(home)); !stderrors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket still exists after cancel: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, "run", "lock")); err != nil {
		t.Fatalf("lock file should remain: %v", err)
	}
}

// TestStopWithCancelledContext runs serially because testConfig sets CLAUDE_CONFIG_DIR and the other provider homes.
func TestStopWithCancelledContext(t *testing.T) {
	cfg, home := testConfig(t)
	ctx := t.Context()
	result := startForeground(t, cfg, ctx)
	waitReady(t, home)

	cancelled, cancelStop := context.WithCancel(context.Background())
	cancelStop()
	stopped, err := Stop(cancelled, home)
	if stopped || !errors.Is(err, errors.ErrCanceled) {
		t.Fatalf("Stop() = %v, %v; want canceled", stopped, err)
	}
	if _, err := Stop(context.Background(), home); err != nil {
		t.Fatal(err)
	}
	if err := waitResult(t, result); err != nil {
		t.Fatal(err)
	}
}

// TestStaleSocketIsRemoved runs serially because testConfig sets CLAUDE_CONFIG_DIR and the other provider homes.
func TestStaleSocketIsRemoved(t *testing.T) {
	cfg, home := testConfig(t)
	runDir := filepath.Join(home, "run")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: SocketPath(home), Net: "unix"})
	if err != nil {
		t.Fatalf("ListenUnix: %v", err)
	}
	listener.SetUnlinkOnClose(false)
	if err := listener.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := os.Stat(SocketPath(home)); err != nil {
		t.Fatalf("stale socket missing: %v", err)
	}

	ctx := t.Context()
	result := startForeground(t, cfg, ctx)
	waitReady(t, home)
	if _, err := Stop(context.Background(), home); err != nil {
		t.Fatalf("Stop() error = %v", err)
	}
	if err := waitResult(t, result); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
}

// TestLiveSocketWithoutLockIsRejected runs serially because testConfig sets CLAUDE_CONFIG_DIR and the other provider homes.
func TestLiveSocketWithoutLockIsRejected(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database")
	}
	cfg, home := testConfig(t)
	runDir := filepath.Join(home, "run")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	listener, err := net.Listen("unix", SocketPath(home))
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	defer listener.Close()

	err = Run(context.Background(), cfg)
	if err == nil || !errors.Is(err, errSocketState) {
		t.Fatalf("Run() error = %v, want errSocketState", err)
	}
}

func TestCollectorLongHomeRejected(t *testing.T) {
	t.Parallel()
	home := filepath.Join(t.TempDir(), strings.Repeat("long", 40))
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{Agent: "claude", Home: home}
	if err := Run(t.Context(), cfg); !errors.Is(err, errSocketPath) {
		t.Fatalf("collector foreground: got %v, want socket-path-too-long", err)
	}
	if _, err := os.Stat(filepath.Join(home, "sessions.db")); !os.IsNotExist(err) {
		t.Fatalf("collector opened its index before rejecting the path: %v", err)
	}
}

// TestStopWhenNotRunning runs serially because testConfig sets CLAUDE_CONFIG_DIR and the other provider homes.
func TestStopWhenNotRunning(t *testing.T) {
	_, home := testConfig(t)
	stopped, err := Stop(context.Background(), home)
	if err != nil {
		t.Fatalf("Stop() error = %v", err)
	}
	if stopped {
		t.Fatal("Stop() reported stopping a daemon that was not running")
	}
}

// TestProtocolMismatchIsRejected runs serially because testConfig sets CLAUDE_CONFIG_DIR and the other provider homes.
func TestProtocolMismatchIsRejected(t *testing.T) {
	cfg, home := testConfig(t)
	ctx := t.Context()
	result := startForeground(t, cfg, ctx)
	waitReady(t, home)
	defer func() {
		_, _ = Stop(context.Background(), home)
		_ = waitResult(t, result)
	}()

	for _, header := range []string{"", "2"} {
		resp, body := rawRequest(t, home, header)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("header %q status = %d, want 400 (%s)", header, resp.StatusCode, body)
		}
		if resp.Header.Get(ipc.Header) != ipc.Version {
			t.Fatalf("header %q response protocol = %q, want %q", header, resp.Header.Get(ipc.Header), ipc.Version)
		}
		var envelope ipc.Envelope
		if err := json.Unmarshal(body, &envelope); err != nil {
			t.Fatalf("header %q decode envelope: %v (%s)", header, err, body)
		}
		if envelope.ErrorCode != errors.Describe(ErrProtocolMismatch).Code {
			t.Fatalf("header %q errorCode = %q, want %q (%s)", header, envelope.ErrorCode, errors.Describe(ErrProtocolMismatch).Code, body)
		}
	}
}

func rawRequest(t *testing.T, home, protocol string) (*http.Response, []byte) {
	t.Helper()
	socket := SocketPath(home)
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, "unix", socket)
		},
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport}
	req, err := http.NewRequest(http.MethodGet, "http://unix/v1/status", nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	if protocol != "" {
		req.Header.Set(ipc.Header, protocol)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	return resp, body
}

// TestCleanupHandoffKeepsNewSocket covers the handoff from A's exit after its in-flight requests finish to B's startup:
// stop must wait for A to finish cleanup and release the lock; A must not delete B's socket after releasing the lock.
// fakeIPC runs an injectable IPC service at the HOME socket path.
func fakeIPC(t *testing.T, home string, handler http.Handler) {
	t.Helper()
	runDir := filepath.Join(home, "run")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	listener, err := net.Listen("unix", SocketPath(home))
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	server := &http.Server{Handler: handler}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() {
		_ = server.Close()
		_ = os.Remove(SocketPath(home))
	})
}

// TestStartDeadlineCoversSlowIPC runs serially because it changes startReadyTimeout.
func TestStartDeadlineCoversSlowIPC(t *testing.T) {
	cfg, home := testConfig(t)
	previous := startReadyTimeout
	startReadyTimeout = 300 * time.Millisecond
	t.Cleanup(func() { startReadyTimeout = previous })

	fakeIPC(t, home, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	_, _, err := Start(context.Background(), cfg)
	if !errors.Is(err, errors.ErrDeadlineExceeded) {
		t.Fatalf("Start() error = %v, want ErrDeadlineExceeded", err)
	}
}

// A test-controlled deadline preserves DeadlineExceeded through cancellation propagation.
type stopDeadlineContext struct{ context.Context }

func (c stopDeadlineContext) Err() error {
	if c.Context.Err() != nil {
		return context.Cause(c.Context)
	}
	return nil
}

// TestStopDeadlineCoversSlowIPC runs serially because it changes stopWaitTimeout.
// Keeping the home lock held distinguishes a slow shutdown from a daemon that has already exited.
func TestStopDeadlineCoversSlowIPC(t *testing.T) {
	t.Run("own deadline", func(t *testing.T) {
		_, home := testConfig(t)
		previous := stopWaitTimeout
		stopWaitTimeout = 50 * time.Millisecond
		t.Cleanup(func() { stopWaitTimeout = previous })
		fakeIPC(t, home, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
		}))
		ctx, cancel := context.WithTimeout(testutil.Context(t), time.Second)
		defer cancel()
		_, err := Stop(ctx, home)
		if !errors.Is(err, errors.ErrDeadlineExceeded) || ctx.Err() != nil {
			t.Fatalf("Stop's own deadline did not bound IPC: %v (test: %v)", err, ctx.Err())
		}
	})
	t.Run("post-stop deadline", func(t *testing.T) {
		_, home := testConfig(t)

		if err := os.MkdirAll(filepath.Join(home, "run"), 0o700); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		lock, err := acquireLock(filepath.Join(home, "run", "lock"))
		if err != nil {
			t.Fatalf("acquireLock: %v", err)
		}
		t.Cleanup(func() { _ = lock.Close() })

		entered := make(chan struct{}, 1)
		var stopping atomic.Bool
		mux := http.NewServeMux()
		mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
			if stopping.Load() {
				select {
				case entered <- struct{}{}:
				default:
				}
				<-r.Context().Done()
				return
			}
			writeFakeEnvelope(t, w, ipc.Health{PID: os.Getpid(), Nonce: "fake"})
		})
		mux.HandleFunc("POST /v1/stop", func(w http.ResponseWriter, _ *http.Request) {
			stopping.Store(true)
			writeFakeEnvelope(t, w, nil)
		})
		fakeIPC(t, home, protocolHandler(mux))

		lifetime := testutil.Context(t)
		parent, expire := context.WithCancelCause(lifetime)
		defer expire(context.Canceled)
		ctx := stopDeadlineContext{parent}
		type result struct {
			stopped bool
			err     error
		}
		results := make(chan result, 1)
		go func() {
			stopped, err := Stop(ctx, home)
			results <- result{stopped, err}
		}()
		select {
		case <-entered:
		case got := <-results:
			t.Fatalf("Stop returned before the post-stop probe: %+v", got)
		case <-lifetime.Done():
			t.Fatal("post-stop probe was not reached:", lifetime.Err())
		}
		expire(context.DeadlineExceeded)
		select {
		case got := <-results:
			if !got.stopped || !errors.Is(got.err, context.DeadlineExceeded) && !errors.Is(got.err, errors.ErrDeadlineExceeded) {
				t.Fatalf("Stop() = %v, %v; want stopped with deadline exceeded", got.stopped, got.err)
			}
		case <-lifetime.Done():
			t.Fatal("Stop did not honor the deadline:", lifetime.Err())
		}
	})
}

// protocolHandler adds protocol-version header checks to the test IPC service, simulating real daemon responses.
func protocolHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(ipc.Header) != ipc.Version {
			http.Error(w, "protocol", http.StatusBadRequest)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func writeFakeEnvelope(t *testing.T, w http.ResponseWriter, data any) {
	t.Helper()
	envelope := ipc.Envelope{Code: ipc.CodeOK}
	if data != nil {
		raw, err := json.Marshal(data)
		if err != nil {
			t.Errorf("marshal fake data: %v", err)
			return
		}
		envelope.Data = raw
	}
	raw, err := json.Marshal(envelope)
	if err != nil {
		t.Errorf("marshal fake envelope: %v", err)
		return
	}
	w.Header().Set(ipc.Header, ipc.Version)
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(raw)
}

// TestLogStartupFailureIsJSON runs serially because testConfig sets CLAUDE_CONFIG_DIR and the other provider homes.
func TestLogStartupFailureIsJSON(t *testing.T) {
	_, home := testConfig(t)
	cause := errors.ErrInvalidArgument.New("invalid account id")
	LogStartupFailure(home, cause)

	raw, err := os.ReadFile(filepath.Join(home, "logs", "service.log"))
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) == 0 {
		t.Fatal("startup failure produced no log line")
	}
	sawFailure := false
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("log line is not JSON: %q (%v)", line, err)
		}
		if record["event"] == "daemon_start_failed" {
			sawFailure = true
		}
	}
	if !sawFailure {
		t.Fatalf("log does not contain a daemon_start_failed record: %s", raw)
	}
	if detail := startupFailureDetail(filepath.Join(home, "logs", "service.log")); detail == "" {
		t.Fatal("startupFailureDetail did not recover the failure reason")
	}
}

func TestRemoteErrorClassifiesBadRequest(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		status    int
		msg       string
		errorCode string
		want      error
	}{
		{"protocol code without keyword", http.StatusBadRequest, "version incompatible; restart", errors.Describe(ErrProtocolMismatch).Code, ErrProtocolMismatch},
		{"bad request mentioning protocol without code", http.StatusBadRequest, "invalid protocol parameter", "", errors.ErrInvalidArgument},
		{"invalid cursor", http.StatusBadRequest, "The cursor is invalid", "", errors.ErrInvalidArgument},
		{"empty message", http.StatusBadRequest, "", "", errors.ErrInvalidArgument},
		{"not implemented", http.StatusNotImplemented, "", "", ErrNotImplemented},
		{"server error", http.StatusInternalServerError, "boom", "", errors.ErrUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := remoteError(tc.status, ipc.Envelope{Code: 1, Message: tc.msg, ErrorCode: tc.errorCode})
			if !errors.Is(err, tc.want) {
				t.Fatalf("remoteError(%d, %q, %q) = %v, want %v", tc.status, tc.msg, tc.errorCode, err, tc.want)
			}
		})
	}
}

// TestRunWaitsForReportIndexAndVerifyBeforeStoreClose runs serially because it uses testConfig, reportIndex, verifyPlatform, grace vars, and storeCloseBarrier.
func TestRunWaitsForReportIndexAndVerifyBeforeStoreClose(t *testing.T) {
	for _, tc := range []struct {
		name       string
		holdVerify bool
		holdReport bool
		wantLog    string
	}{
		{name: "verify-slow-fast-scan", holdVerify: true, holdReport: false, wantLog: "platform_verify_shutdown_slow"},
		{name: "scan-slow-fast-verify", holdVerify: false, holdReport: true, wantLog: "scan_shutdown_slow"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, home := testConfig(t)

			previousScanGrace := scanStopGrace
			previousVerifyGrace := verifyStopGrace
			scanStopGrace = 30 * time.Millisecond
			verifyStopGrace = 30 * time.Millisecond
			t.Cleanup(func() {
				scanStopGrace = previousScanGrace
				verifyStopGrace = previousVerifyGrace
			})

			verifyEntered := make(chan struct{})
			verifyCanceled := make(chan struct{})
			releaseVerify := make(chan struct{})
			unblockVerify := sync.OnceFunc(func() { close(releaseVerify) })
			if !tc.holdVerify {
				unblockVerify()
			}
			t.Cleanup(unblockVerify)
			previousVerify := verifyPlatform
			verifyPlatform = func(ctx context.Context, client *platform.Client) (platform.VerifyState, string) {
				select {
				case <-verifyEntered:
				default:
					close(verifyEntered)
				}
				state, detail := client.Verify(ctx)
				select {
				case <-verifyCanceled:
				default:
					close(verifyCanceled)
				}
				<-releaseVerify
				return state, detail
			}
			t.Cleanup(func() { verifyPlatform = previousVerify })

			reportEntered := make(chan struct{})
			reportCanceled := make(chan struct{})
			releaseReport := make(chan struct{})
			unblockReport := sync.OnceFunc(func() { close(releaseReport) })
			if !tc.holdReport {
				unblockReport()
			}
			t.Cleanup(unblockReport)
			previousReport := reportIndex
			reportIndex = func(ctx context.Context, service *channelpkg.Service, scanner *scan.Scheduler, agentTitle string) {
				select {
				case <-reportEntered:
				default:
					close(reportEntered)
				}
				agentchannel.ReportIndex(ctx, service, scanner, agentTitle)
				select {
				case <-reportCanceled:
				default:
					close(reportCanceled)
				}
				<-releaseReport
			}
			t.Cleanup(func() { reportIndex = previousReport })

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/channels" {
					<-r.Context().Done()
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				w.WriteHeader(http.StatusServiceUnavailable)
			}))
			t.Cleanup(srv.Close)

			cfg.Server = srv.URL
			cfg.APIKey = "test-api-key"

			storeClosing := make(chan struct{})
			releaseStore := make(chan struct{})
			unblockStore := sync.OnceFunc(func() { close(releaseStore) })
			t.Cleanup(unblockStore)
			storeCloseBarrier = sync.OnceFunc(func() { close(storeClosing); <-releaseStore })
			t.Cleanup(func() { storeCloseBarrier = nil })

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			result := startForeground(t, cfg, ctx)
			waitReady(t, home)

			for _, ch := range []struct {
				name string
				done <-chan struct{}
			}{
				{"platformClient.Verify", verifyEntered},
				{"agentchannel.ReportIndex", reportEntered},
			} {
				select {
				case <-ch.done:
				case <-time.After(5 * time.Second):
					t.Fatalf("%s did not start", ch.name)
				}
			}

			cancel()

			if tc.holdVerify {
				select {
				case <-verifyCanceled:
				case <-time.After(5 * time.Second):
					t.Fatal("daemon shutdown did not cancel platformClient.Verify")
				}
				select {
				case <-storeClosing:
					unblockVerify()
					unblockStore()
					_ = waitResult(t, result)
					t.Fatal("daemon closed local store before platformClient.Verify exited")
				case <-time.After(4 * verifyStopGrace):
				}
				unblockVerify()
			}

			if tc.holdReport {
				select {
				case <-reportCanceled:
				case <-time.After(5 * time.Second):
					unblockReport()
					unblockStore()
					_ = waitResult(t, result)
					t.Fatal("daemon shutdown did not cancel agentchannel.ReportIndex")
				}
				select {
				case <-storeClosing:
					unblockReport()
					unblockStore()
					_ = waitResult(t, result)
					t.Fatal("daemon closed local store before agentchannel.ReportIndex exited")
				case <-time.After(4 * scanStopGrace):
				}
				unblockReport()
			}

			select {
			case <-storeClosing:
			case <-time.After(5 * time.Second):
				unblockStore()
				t.Fatal("daemon did not proceed to close local store after ReportIndex and Verify exited")
			}

			unblockStore()
			if err := waitResult(t, result); err != nil {
				t.Fatalf("Run() error = %v", err)
			}

			logRaw, err := os.ReadFile(filepath.Join(home, "logs", "service.log"))
			if err != nil {
				t.Fatalf("ReadFile(service.log): %v", err)
			}
			logText := string(logRaw)
			if !strings.Contains(logText, tc.wantLog) {
				t.Fatalf("service.log missing slow-shutdown diagnostic event %q:\n%s", tc.wantLog, logText)
			}
		})
	}
}

// TestClosingDaemonRetainsHomeLock runs serially because testConfig sets the provider home environment and the test replaces storeCloseBarrier.
func TestClosingDaemonRetainsHomeLock(t *testing.T) {
	cfg, home := testConfig(t)
	closing, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock)
	storeCloseBarrier = sync.OnceFunc(func() { close(closing); <-release })
	t.Cleanup(func() { storeCloseBarrier = nil })
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := startForeground(t, cfg, ctx)
	waitReady(t, home)
	cancel()
	select {
	case <-closing:
	case <-t.Context().Done():
		t.Fatal("daemon did not reach index shutdown")
	}
	contender, stop := context.WithCancel(t.Context())
	stop()
	if err := Run(contender, cfg); !errors.Is(err, ErrAlreadyRunning) {
		t.Errorf("closing daemon released HOME before closing its index: %v", err)
	}
	unblock()
	if err := waitResult(t, result); err != nil {
		t.Fatal(err)
	}
	storeCloseBarrier = nil
	replacement, stopReplacement := context.WithCancel(t.Context())
	defer stopReplacement()
	next := startForeground(t, cfg, replacement)
	waitReady(t, home)
	stopReplacement()
	if err := waitResult(t, next); err != nil {
		t.Fatalf("HOME was not reusable after shutdown: %v", err)
	}
}

func TestReadOnlyLockProbe(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "lock")
	if err := os.WriteFile(path, nil, 0o444); err != nil {
		t.Fatal(err)
	}
	if !lockAvailable(path) {
		t.Fatal("readable, released lock requires write permission")
	}
}

// TestRunReadOnlyRunDirReturnsInternalSocketError runs serially because testConfig sets the provider home environment.
func TestRunReadOnlyRunDirReturnsInternalSocketError(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not enforce POSIX chmod 0555 directory permissions")
	}
	if os.Geteuid() == 0 {
		t.Skip("root ignores read-only directory permissions")
	}
	if testing.Short() {
		t.Skip("integration test: database")
	}
	cfg, home := testConfig(t)
	runDir := filepath.Join(home, "run")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(runDir, "lock"), nil, 0o644); err != nil {
		t.Fatalf("WriteFile(lock): %v", err)
	}
	if err := os.Chmod(runDir, 0o555); err != nil {
		t.Fatalf("Chmod(run): %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(runDir, 0o755) })

	err := Run(t.Context(), cfg)
	if !errors.Is(err, errors.ErrInternal) {
		t.Fatalf("Run() error = %v, want ErrInternal", err)
	}
	if got := errors.Describe(err).Detail; got != "Cannot listen on the daemon socket" {
		t.Fatalf("Run() error detail = %q, want %q", got, "Cannot listen on the daemon socket")
	}
}

// TestStartProcessHelper serves as a test subprocess for TestStartProcessReadyTimeoutContract.
func TestStartProcessHelper(t *testing.T) {
	mode := os.Getenv("MORNING_TEST_START_PROCESS_HELPER")
	if mode == "" {
		return
	}
	home := os.Getenv("MORNING_HOME")
	nonce := os.Getenv(nonceEnv)
	switch mode {
	case "slow_ready":
		time.Sleep(350 * time.Millisecond)
		if err := os.MkdirAll(filepath.Join(home, "run"), 0o755); err != nil {
			t.Fatal(err)
		}
		served := make(chan struct{})
		markServed := sync.OnceFunc(func() { close(served) })
		mux := http.NewServeMux()
		mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
			writeFakeEnvelope(t, w, ipc.Health{PID: os.Getpid(), Nonce: nonce})
		})
		mux.HandleFunc("GET /v1/status", func(w http.ResponseWriter, _ *http.Request) {
			writeFakeEnvelope(t, w, ipc.Status{
				Daemon: ipc.DaemonStatus{State: ipc.DaemonRunning, PID: os.Getpid(), Home: home},
			})
			markServed()
		})
		listener, cleanup, err := listenUnixSocket(SocketPath(home), func(err error) error { return err })
		if err != nil {
			t.Fatal(err)
		}
		defer cleanup()
		srv := &http.Server{Handler: protocolHandler(mux)}
		go func() { _ = srv.Serve(listener) }()
		select {
		case <-served:
			time.Sleep(50 * time.Millisecond)
		case <-time.After(5 * time.Second):
		}
		_ = srv.Close()
	case "early_exit":
		LogStartupFailure(home, errors.ErrConflict.New("simulated startup failure"))
		os.Exit(1)
	}
}

// TestStartProcessReadyTimeoutContract runs serially because it modifies startReadyTimeout and sets helper env vars.
func TestStartProcessReadyTimeoutContract(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: subprocess")
	}
	if startReadyTimeout != 25*time.Second {
		t.Fatalf("collector startReadyTimeout = %s, want 25s", startReadyTimeout)
	}
	if ServiceStartReadyTimeout != 10*time.Minute {
		t.Fatalf("ServiceStartReadyTimeout = %s, want 10m", ServiceStartReadyTimeout)
	}

	t.Run("waits_beyond_collector_deadline_for_server_start", func(t *testing.T) {
		_, home := testConfig(t)
		previous := startReadyTimeout
		startReadyTimeout = 150 * time.Millisecond
		t.Cleanup(func() { startReadyTimeout = previous })

		t.Setenv("MORNING_TEST_START_PROCESS_HELPER", "slow_ready")
		status, started, err := StartProcess(
			t.Context(),
			home,
			home,
			2*time.Second,
			"-test.run=^TestStartProcessHelper$",
		)
		if err != nil {
			t.Fatalf("StartProcess() with longer server deadline failed: %v", err)
		}
		if !started || status == nil || status.Daemon.State != ipc.DaemonRunning {
			t.Fatalf("StartProcess() = status=%+v started=%v, want started running daemon", status, started)
		}
	})

	t.Run("fails_immediately_when_child_exits_early", func(t *testing.T) {
		_, home := testConfig(t)
		t.Setenv("MORNING_TEST_START_PROCESS_HELPER", "early_exit")
		startedAt := time.Now()
		_, _, err := StartProcess(
			t.Context(),
			home,
			home,
			ServiceStartReadyTimeout,
			"-test.run=^TestStartProcessHelper$",
		)
		elapsed := time.Since(startedAt)
		if !errors.Is(err, errStart) {
			t.Fatalf("StartProcess() error = %v, want errStart", err)
		}
		if !strings.Contains(errors.Describe(err).Detail, "simulated startup failure") {
			t.Fatalf("StartProcess() detail = %q, want simulated startup failure", errors.Describe(err).Detail)
		}
		if elapsed > 5*time.Second {
			t.Fatalf("StartProcess() waited %s after early child exit, want immediate return", elapsed)
		}
	})
}
