package cli

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/morningcli/daemon"
	"github.com/vibeidle/morning/internal/morningcli/ipc"
	"github.com/vibeidle/morning/internal/testutil"
)

// testHome supplies an account ID because a container UID need not have a system user entry.
func testHome(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "mc")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	t.Setenv("MORNING_HOME", resolved)
	t.Setenv("MORNING_AGENT_SESSION_ACCOUNT_ID", "cli-test@test-host")
	for _, key := range []string{"CLAUDE_CONFIG_DIR", "CODEX_HOME", "XDG_DATA_HOME", "PI_CODING_AGENT_SESSION_DIR"} {
		t.Setenv(key, filepath.Join(resolved, "sources", key))
	}
	collector := filepath.Join(resolved, "agents", "claude")
	if err := os.MkdirAll(collector, 0o700); err != nil {
		t.Fatal(err)
	}
	return collector
}

func execute(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := Execute(testutil.Context(t), args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func TestExecuteVersionAndHelp(t *testing.T) {
	t.Parallel()
	code, stdout, stderr := execute(t, "--version")
	if code != 0 || !strings.Contains(stdout, "morning") || stderr != "" {
		t.Fatalf("--version = code %d stdout %q stderr %q", code, stdout, stderr)
	}
	code, stdout, stderr = execute(t, "--help")
	if code != 0 || !strings.Contains(stdout, "Exit codes") || stderr != "" {
		t.Fatalf("--help = code %d stdout %q stderr %q", code, stdout, stderr)
	}
}

func TestExecuteUsageExitCode(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"bogus"}, {"session", "--limit", "0"}, {"status", "extra"}, {"session", "s1", "subsession", ""}} {
		code, stdout, stderr := execute(t, args...)
		if code != 2 {
			t.Fatalf("%v = code %d, want 2", args, code)
		}
		if stdout != "" || !strings.Contains(stderr, "error [morningcli.usage]") ||
			!strings.Contains(stderr, "Invalid command or arguments") || strings.Contains(stderr, "Retry") {
			t.Fatalf("%v = stdout %q stderr %q", args, stdout, stderr)
		}
	}
}

// TestExecuteUnimplementedActionBeforeDaemon runs serially because testHome sets MORNING_HOME.
func TestExecuteUnimplementedActionBeforeDaemon(t *testing.T) {
	testHome(t)
	code, _, stderr := execute(t, "session", "create")
	if code != 2 || !strings.Contains(stderr, "not implemented") {
		t.Fatalf("session create = code %d stderr %q, want exit 2", code, stderr)
	}
}

// TestExecuteStatusWhenDaemonIsStopped runs serially because testHome sets MORNING_HOME.
func TestExecuteStatusWhenDaemonIsStopped(t *testing.T) {
	want := "morning daemon is not running"
	testHome(t)
	code, _, stderr := execute(t, "status")
	if code != 1 || !strings.Contains(stderr, want) {
		t.Fatalf("status = code %d stderr %q, want exit 1", code, stderr)
	}
}

// TestExecuteJSONFailureKeepsContainer runs serially because testHome sets MORNING_HOME.
func TestExecuteJSONFailureKeepsContainer(t *testing.T) {
	want := "morning daemon is not running"
	testHome(t)
	code, stdout, stderr := execute(t, "status", "--json")
	if code != 1 {
		t.Fatalf("status --json code = %d, want 1", code)
	}
	var envelope jsonEnvelope
	if err := json.Unmarshal([]byte(strings.TrimSpace(stdout)), &envelope); err != nil {
		t.Fatalf("stdout is not one JSON container: %q (%v)", stdout, err)
	}
	if envelope.Code == "" || envelope.Code == "ok" || envelope.Message == "" {
		t.Fatalf("envelope = %+v, want failure code and message", envelope)
	}
	if !strings.Contains(stderr, want) {
		t.Fatalf("stderr = %q, want diagnostic", stderr)
	}
}

func TestEscapeText(t *testing.T) {
	t.Parallel()
	got := escapeText("a\x1b[31m\nb\tc")
	want := `a\x1b[31m\x0ab\x09c`
	if got != want {
		t.Fatalf("escapeText() = %q, want %q", got, want)
	}
}

func writeEnvFile(t *testing.T, home, server string, mode os.FileMode) {
	t.Helper()
	path := filepath.Join(os.Getenv("MORNING_HOME"), ".env")
	if err := os.WriteFile(path, []byte("MORNING_AGENT_SESSION_SERVER="+server+"\n"), mode); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatalf("Chmod: %v", err)
	}
}

// fakeDaemon serves a minimal /v1/status on the HOME socket path to simulate a healthy instance.
func fakeDaemon(t *testing.T, home string, status ipc.Status) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(home, "run"), 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	listener, err := net.Listen("unix", daemon.SocketPath(home))
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/status", func(w http.ResponseWriter, _ *http.Request) {
		raw, err := json.Marshal(status)
		if err != nil {
			t.Errorf("marshal status: %v", err)
			return
		}
		envelope, err := json.Marshal(ipc.Envelope{Code: ipc.CodeOK, Data: raw})
		if err != nil {
			t.Errorf("marshal envelope: %v", err)
			return
		}
		w.Header().Set(ipc.Header, ipc.Version)
		_, _ = w.Write(envelope)
	})
	server := &http.Server{Handler: mux}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() {
		_ = server.Close()
		_ = os.Remove(daemon.SocketPath(home))
	})
}

func decodeSingleContainer(t *testing.T, stdout string) jsonEnvelope {
	t.Helper()
	trimmed := strings.TrimSpace(stdout)
	if trimmed == "" {
		t.Fatal("stdout is empty, want one JSON container")
	}
	if strings.Contains(trimmed, "\n") {
		t.Fatalf("stdout has more than one line: %q", stdout)
	}
	var envelope jsonEnvelope
	if err := json.Unmarshal([]byte(trimmed), &envelope); err != nil {
		t.Fatalf("stdout is not JSON: %q (%v)", stdout, err)
	}
	return envelope
}

func TestExecuteJSONUsageFailures(t *testing.T) {
	t.Parallel()
	tests := [][]string{
		{"--json", "session", "--limit", "0"},
		{"bogus", "--json"},
		{"session", "--limit", "5", "--json", "--after", "a", "--before", "b"},
	}
	for _, args := range tests {
		code, stdout, stderr := execute(t, args...)
		if code != 2 {
			t.Fatalf("%v = code %d, want 2", args, code)
		}
		envelope := decodeSingleContainer(t, stdout)
		if envelope.Code == "" || envelope.Code == "ok" || envelope.Message == "" {
			t.Fatalf("%v envelope = %+v, want failure with message", args, envelope)
		}
		if !strings.Contains(stderr, "error [") {
			t.Fatalf("%v stderr = %q, want diagnostic", args, stderr)
		}
	}
}

// TestExecuteJSONForegroundConflict runs serially because testHome sets MORNING_HOME.
func TestExecuteJSONForegroundConflict(t *testing.T) {
	want := "already running"
	home := testHome(t)
	writeEnvFile(t, home, "http://127.0.0.1:18080", 0o600)
	fakeDaemon(t, home, ipc.Status{Daemon: ipc.DaemonStatus{State: ipc.DaemonRunning, PID: os.Getpid()}})
	code, stdout, stderr := execute(t, "start", "--agent", "claude", "--foreground", "--json")
	if code != 1 {
		t.Fatalf("foreground conflict code = %d, want 1", code)
	}
	envelope := decodeSingleContainer(t, stdout)
	if envelope.Code == "" || envelope.Code == "ok" || !strings.Contains(envelope.Message, want) {
		t.Fatalf("envelope = %+v, want already-running failure", envelope)
	}
	if !strings.Contains(stderr, want) {
		t.Fatalf("stderr = %q, want diagnostic", stderr)
	}
	if strings.Contains(stderr, "Starting authorizes") {
		t.Fatalf("conflict printed a trust notice: %q", stderr)
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// TestExecuteForegroundTrustNoticeOnStderr runs serially because testHome sets MORNING_HOME.
func TestExecuteForegroundTrustNoticeOnStderr(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database")
	}
	home := testHome(t)
	writeEnvFile(t, home, "http://127.0.0.1:18080", 0o600)
	ctx := t.Context()
	var stdout, stderr syncBuffer
	code := make(chan int, 1)
	go func() {
		code <- Execute(ctx, []string{"start", "--agent", "claude", "--foreground", "--json"}, &stdout, &stderr)
	}()
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(stderr.String(), "Starting authorizes") {
		if time.Now().After(deadline) {
			t.Fatalf("trust notice missing from stderr: %q", stderr.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	for {
		if _, err := daemon.Status(context.Background(), home); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("foreground daemon never became ready")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if stopped, err := daemon.Stop(context.Background(), home); err != nil || !stopped {
		t.Fatalf("Stop() = %v, %v; want stopped", stopped, err)
	}
	select {
	case result := <-code:
		if result != 0 {
			t.Fatalf("foreground start code = %d, stderr = %q", result, stderr.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("foreground start did not exit after stop")
	}
	if stdout.String() != "" {
		t.Fatalf("stdout = %q, want no JSON result for foreground start", stdout.String())
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, fmt.Errorf("write failed") }

func TestExecuteReturnsFailureWhenOutputFails(t *testing.T) {
	t.Parallel()
	var stderr bytes.Buffer
	code := Execute(context.Background(), []string{"--version"}, failingWriter{}, &stderr)
	if code != 1 {
		t.Fatalf("version with failing stdout = code %d, want 1", code)
	}
	if stderr.Len() == 0 {
		t.Fatal("output failure produced no diagnostic")
	}
}

func TestExecutePathHelp(t *testing.T) {
	t.Parallel()
	code, stdout, stderr := execute(t, "channel", "c1", "tool", "--help")
	if code != 0 || stderr != "" {
		t.Fatalf("tool help = code %d stderr %q", code, stderr)
	}
	if !strings.Contains(stdout, "morning channel <ref> tool [flags]") {
		t.Fatalf("tool help usage = %q", stdout)
	}
	if strings.Contains(stdout, "--limit") || strings.Contains(stdout, "--filter") {
		t.Fatalf("tool help lists flags the path rejects: %q", stdout)
	}
	if !strings.Contains(stdout, "--json") || !strings.Contains(stdout, "morning channel <ref> tool <name>") {
		t.Fatalf("tool help is missing shared flags or the child path: %q", stdout)
	}

	code, stdout, stderr = execute(t, "session", "s1", "message", "--help")
	if code != 0 || stderr != "" {
		t.Fatalf("message help = code %d stderr %q", code, stderr)
	}
	if !strings.Contains(stdout, "--keyword") || !strings.Contains(stdout, "--limit") {
		t.Fatalf("message help misses message flags: %q", stdout)
	}
	if strings.Contains(stdout, "--filter") || !strings.Contains(stdout, "message <mid>") {
		t.Fatalf("message help is not scoped to the path: %q", stdout)
	}

	code, stdout, _ = execute(t, "start", "--help")
	if code != 0 || !strings.Contains(stdout, "--foreground") {
		t.Fatalf("start help = code %d stdout %q", code, stdout)
	}

	code, stdout, _ = execute(t, "--help")
	if code != 0 || !strings.Contains(stdout, "Syntax:") {
		t.Fatalf("root help = code %d stdout %q", code, stdout)
	}
}

// TestExecuteJSONAfterDashIsPath runs serially because testHome sets MORNING_HOME.
func TestExecuteJSONAfterDashIsPath(t *testing.T) {
	want := "daemon is not running"
	testHome(t)
	code, stdout, stderr := execute(t, "session", "--", "--json")
	if code != 1 {
		t.Fatalf("session -- --json code = %d, want 1", code)
	}
	if stdout != "" {
		t.Fatalf("stdout = %q; --json after -- must be an ID, not an output mode", stdout)
	}
	if !strings.Contains(stderr, want) {
		t.Fatalf("stderr = %q, want daemon diagnostic", stderr)
	}
}

// TestInternalStartupFailureLogsJSON runs serially because testHome sets MORNING_HOME.
func TestInternalStartupFailureLogsJSON(t *testing.T) {
	home := testHome(t)
	writeEnvFile(t, home, "http://127.0.0.1:18080/invalid", 0o644)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	var stdout, stderr bytes.Buffer
	code := Execute(ctx, []string{daemon.InternalCommand, "--agent", "claude"}, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("internal entry code = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "error [") {
		t.Fatalf("stderr = %q, want diagnostic", stderr.String())
	}
	if !strings.Contains(stderr.String(), "Origin must not contain a path") {
		t.Fatalf("stderr = %q, want invalid origin diagnostic", stderr.String())
	}
}
