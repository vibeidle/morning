// Package integration_test verifies morning and Channel behavior through real SDK connections and HTTP requests.
package integration_test

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	_ "modernc.org/sqlite"

	"github.com/vibeidle/morning/internal/testutil"
)

const (
	testAdminKey = "sync-admin-key"
)

func operatorKey(t *testing.T, origin string) string {
	t.Helper()
	status, _ := apiCall(t, origin, testAdminKey, "GET", "/api/v1/system-settings", "")
	if status != http.StatusOK {
		t.Fatalf("admin credential: %d", status)
	}
	return testAdminKey
}

func apiCall(t *testing.T, origin, key, method, path, body string) (int, jsontext.Value) {
	t.Helper()
	headers := http.Header{}
	if key != "" {
		headers.Set("Authorization", "Bearer "+key)
	}
	return apiCallWithHeaders(t, origin, headers, method, path, body)
}

func apiCallWithHeaders(t *testing.T, origin string, headers http.Header, method, path, body string) (int, jsontext.Value) {
	t.Helper()
	request, err := http.NewRequestWithContext(testutil.Context(t), method, origin+path, strings.NewReader(body))
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	for name, values := range headers {
		for _, value := range values {
			request.Header.Add(name, value)
		}
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var envelope struct {
		Code *string        `json:"code"`
		Data jsontext.Value `json:"data"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil || envelope.Code == nil {
		t.Fatalf("invalid envelope %s %s: %s", method, path, raw)
	}
	return response.StatusCode, envelope.Data
}

var morningBinary string
var installedChannelBinary string

func TestMain(m *testing.M) {
	os.Exit(runIntegrationTests(m))
}

// runIntegrationTests builds the shared binary before m.Run so no individual scenario is charged for compilation.
func runIntegrationTests(m *testing.M) (code int) {
	flag.Parse()
	if testing.Short() {
		return m.Run()
	}
	dir, err := os.MkdirTemp("", "morning-sync-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			fmt.Fprintln(os.Stderr, "remove morning test binary:", err)
			code = 1
		}
	}()
	suffix := ""
	if runtime.GOOS == "windows" {
		suffix = ".exe"
	}
	morningBinary = filepath.Join(dir, "morning"+suffix)
	cmd := exec.Command("go", "build", "-o", morningBinary, "./cmd/morning")
	cmd.Dir = filepath.Join("..", "..", "..")
	if output, err := cmd.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "build morning: %v: %s\n", err, output)
		return 1
	}
	installedChannelBinary = filepath.Join(dir, "installed-channel"+suffix)
	cmd = exec.Command("go", "build", "-o", installedChannelBinary, "./internal/morningcli/integration/testdata/installed-channel")
	cmd.Dir = filepath.Join("..", "..", "..")
	if output, err := cmd.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "build installed Channel: %v: %s\n", err, output)
		return 1
	}
	return m.Run()
}

// morningProcess is a control handle for a started instance. Its kill function abandons the process immediately with SIGKILL,
// leaving database Runs and records running; only startup-convergence cases need this entry point.
// Both stop functions take effect only once, so registered t.Cleanup calls do not wait for the process again.
type morningProcess struct {
	pid    int
	origin string
	home   string
	stop   func()
	kill   func()
	output func() string // Read only after stop or kill has joined the process.
}

// launchMorning starts an instance in the given data directory and returns its control handle.
func launchMorning(t *testing.T, backend, postgresDSN, home string, extraEnv ...string) *morningProcess {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}

	t.Helper()
	ctx, cancel := context.WithCancel(testutil.Context(t))
	defer cancel()
	binary := morningBinary
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	_ = listener.Close()
	env := withoutMorningEnv(os.Environ())
	env = append(env,
		"MORNING_HOME="+home,
		"MORNING_HTTP_ADDR="+addr,
		"MORNING_ADMIN_KEY="+testAdminKey,
	)
	if backend == "postgres" {
		env = append(env, "MORNING_DATABASE_BACKEND=postgres", "MORNING_DATABASE_POSTGRES_DSN="+postgresDSN)
	}
	cmd := exec.Command(binary, "server")
	prepareForeground(cmd)
	cmd.Env = append(env, extraEnv...)
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	if err := cmd.Start(); err != nil {
		t.Fatalf("start morning: %v", err)
	}
	origin := "http://" + addr
	done := make(chan struct{})
	var waitErr error
	go func() { waitErr = cmd.Wait(); close(done) }()
	var mu sync.Mutex
	stopped := false
	finish := func(graceful bool) {
		mu.Lock()
		defer mu.Unlock()
		if stopped {
			return
		}
		stopped = true
		if graceful {
			if err := stopForeground(cmd.Process); err != nil {
				select {
				case <-done:
					return
				default:
				}
				t.Errorf("stop foreground process: %v", err)
				_ = cmd.Process.Kill()
			}
		} else {
			_ = cmd.Process.Kill()
		}
		if !graceful {
			select {
			case <-done:
			case <-time.After(15 * time.Second):
				t.Errorf("morning did not die; output: %s", output.String())
			}
			return
		}
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			_ = cmd.Process.Kill()
			<-done
			t.Errorf("morning did not stop; output: %s", output.String())
		}
	}
	process := &morningProcess{pid: cmd.Process.Pid, origin: origin, home: home, stop: func() { finish(true) }, kill: func() { finish(false) }, output: output.String}
	stop := process.stop
	t.Cleanup(stop)
	request, err := http.NewRequestWithContext(ctx, http.MethodHead, origin+"/health", nil)
	if err != nil {
		t.Fatal(err)
	}
	healthy := make(chan struct{})
	go func() {
		tick := time.NewTicker(50 * time.Millisecond)
		defer tick.Stop()
		for {
			response, err := http.DefaultClient.Do(request)
			if err == nil {
				response.Body.Close()
				if response.StatusCode == http.StatusOK {
					close(healthy)
					return
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
	select {
	case <-healthy:
		return process
	case <-done:
		t.Fatalf("morning exited before becoming healthy: %v: %s", waitErr, output.String())
	case <-ctx.Done():
		stop()
		t.Fatalf("morning did not become healthy: %s", output.String())
	}
	return nil
}

func withoutMorningEnv(env []string) []string {
	filtered := make([]string, 0, len(env))
	for _, entry := range env {
		name, _, _ := strings.Cut(entry, "=")
		if !strings.HasPrefix(name, "MORNING_") {
			filtered = append(filtered, entry)
		}
	}
	return filtered
}

func waitFor(t *testing.T, what string, condition func() bool) {
	t.Helper()
	ctx := testutil.Context(t)
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		if condition() {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("%s: %v", what, ctx.Err())
		case <-tick.C:
		}
	}
}
