package channel

import (
	"context"
	"encoding/json/jsontext"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/channelclient"
	"github.com/vibeidle/morning/internal/base/channelrpc"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
)

func TestLocalProcessTreeHelper(t *testing.T) {
	mode := os.Getenv("MORNING_TEST_TREE_MODE")
	if mode == "" {
		return
	}
	if mode == "grandchild_sleep" {
		signal.Ignore(syscall.SIGTERM)
		select {}
	}
	exe, err := os.Executable()
	if err != nil {
		os.Exit(2)
	}
	pidFile := os.Getenv("MORNING_TEST_GRANDCHILD_PID_FILE")
	grandchild := exec.Command(exe, "-test.run=^TestLocalProcessTreeHelper$")
	grandchild.Env = append(os.Environ(), "MORNING_TEST_TREE_MODE=grandchild_sleep")
	grandchild.Stderr = os.Stderr
	if err := grandchild.Start(); err != nil {
		os.Exit(2)
	}
	if pidFile != "" {
		f, err := os.OpenFile(pidFile, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err == nil {
			_, _ = fmt.Fprintf(f, "%d\n", grandchild.Process.Pid)
			_ = f.Close()
		}
	}
	switch mode {
	case "socket_stop":
		select {}
	case "socket_retry_stderr":
		_, _ = io.WriteString(os.Stderr, `{"code":"sock.boom","message":"token=socket-secret-999"}`+"\n")
		os.Exit(1)
	case "stdio_stop":
		stream := channelrpc.NewStdioStream(os.Stdin, os.Stdout, nil)
		peer := channelrpc.NewPeer(stream, channelrpc.PeerOptions{
			Handler: func(_ context.Context, method string, _ jsontext.Value) (any, error) {
				switch method {
				case channelrpc.MethodInitialize:
					return channelrpc.InitializeResult{
						ProtocolVersion: channelrpc.Subprotocol,
						ServerInfo:      channelrpc.PeerInfo{Name: "tree-helper", Version: "1.0.0"},
					}, nil
				case channelrpc.MethodPing:
					return map[string]any{}, nil
				case channelrpc.MethodToolsList:
					return map[string]any{
						"tools": []map[string]any{{"name": channelclient.ToolChannelInfo}},
					}, nil
				case channelrpc.MethodResourcesList:
					return map[string]any{"resources": []map[string]any{}}, nil
				case channelrpc.MethodChannelInfo:
					return map[string]any{"displayName": "Tree Helper", "selfID": "tree-self"}, nil
				default:
					return nil, &channelrpc.RPCError{Code: channelrpc.CodeMethodNotFound, Message: "unknown method"}
				}
			},
		})
		<-peer.Done()
		select {}
	case "stdio_retry_stderr":
		_, _ = io.WriteString(os.Stderr, `{"code":"stdio.boom","message":"token=stdio-secret-888"}`+"\n")
		stream := channelrpc.NewStdioStream(os.Stdin, os.Stdout, nil)
		peer := channelrpc.NewPeer(stream, channelrpc.PeerOptions{
			Handler: func(_ context.Context, method string, _ jsontext.Value) (any, error) {
				if method == channelrpc.MethodInitialize {
					return map[string]any{"protocolVersion": "wrong.v99"}, nil
				}
				return map[string]any{}, nil
			},
		})
		<-peer.Done()
		select {}
	case "stdio_protocol_error":
		_, _ = io.WriteString(os.Stdout, "not valid json on stdout\n")
		select {}
	}
}

func readPIDs(path string) []int {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var pids []int
	for line := range strings.SplitSeq(strings.TrimSpace(string(raw)), "\n") {
		if line == "" {
			continue
		}
		if pid, err := strconv.Atoi(strings.TrimSpace(line)); err == nil && pid > 0 {
			pids = append(pids, pid)
		}
	}
	return pids
}

func waitForPIDCount(t *testing.T, path string, want int) []int {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if pids := readPIDs(path); len(pids) >= want {
			return pids
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d grandchild pid(s) in %s, got %v", want, path, readPIDs(path))
	return nil
}

func assertProcessesGone(t *testing.T, pids []int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		alive := slices.ContainsFunc(pids, processAlive)
		if !alive {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	var survivors []int
	for _, pid := range pids {
		if processAlive(pid) {
			survivors = append(survivors, pid)
			forceKillPID(pid)
		}
	}
	t.Fatalf("grandchild process(es) survived cleanup: %v", survivors)
}

func TestLocalChannelProcessTreeCleanup(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		svc, err := New(8, ToolConfig{
			Timeout:        5 * time.Second,
			TimeoutMax:     time.Minute,
			RetentionDays:  7,
			RetentionCount: 1000,
		}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = svc.Close() })
		svc.SetSocketAddress("unix://" + filepath.Join(t.TempDir(), "channel.sock"))

		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}

		t.Run("socket active stop kills grandchild", func(t *testing.T) {
			pidFile := filepath.Join(t.TempDir(), "pids.txt")
			id, err := svc.StartLocal(t.Context(), LocalConfig{
				Info:    model.Channel{ChannelType: "socktree", AccountID: "stop"},
				Command: exe,
				Args:    []string{"-test.run=^TestLocalProcessTreeHelper$"},
				Backoff: 10 * time.Millisecond,
				Grace:   50 * time.Millisecond,
				Env: []string{
					"MORNING_TEST_TREE_MODE=socket_stop",
					"MORNING_TEST_GRANDCHILD_PID_FILE=" + pidFile,
				},
			})
			if err != nil {
				t.Fatalf("StartLocal: %v", err)
			}
			pids := waitForPIDCount(t, pidFile, 1)
			if err := svc.StopLocal(t.Context(), id); err != nil {
				t.Fatalf("StopLocal: %v", err)
			}
			if phase, _ := svc.LocalStatus(id); phase != "stopped" {
				t.Fatalf("phase = %q, want stopped", phase)
			}
			assertProcessesGone(t, pids)
		})

		t.Run("socket retry kills grandchildren and preserves redacted stderr", func(t *testing.T) {
			pidFile := filepath.Join(t.TempDir(), "pids.txt")
			id, err := svc.StartLocal(t.Context(), LocalConfig{
				Info:      model.Channel{ChannelType: "socktree", AccountID: "retry"},
				Command:   exe,
				Args:      []string{"-test.run=^TestLocalProcessTreeHelper$"},
				RedactEnv: true,
				Backoff:   10 * time.Millisecond,
				Grace:     50 * time.Millisecond,
				Env: []string{
					"MORNING_TEST_TREE_MODE=socket_retry_stderr",
					"MORNING_TEST_GRANDCHILD_PID_FILE=" + pidFile,
					"TEST_SECRET=socket-secret-999",
				},
			})
			if err != nil {
				t.Fatalf("StartLocal: %v", err)
			}
			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				if phase, _ := svc.LocalStatus(id); phase == "failed" {
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			phase, failure := svc.LocalStatus(id)
			if phase != "failed" {
				t.Fatalf("phase = %q, want failed", phase)
			}
			if strings.Contains(failure, "socket-secret-999") || failure != "sock.boom: token=[redacted]" {
				t.Fatalf("failure = %q, want redacted sock.boom diagnostic", failure)
			}
			pids := readPIDs(pidFile)
			if len(pids) != 5 {
				t.Fatalf("expected 5 retry grandchildren, got %d (%v)", len(pids), pids)
			}
			assertProcessesGone(t, pids)
		})

		t.Run("stdio active stop kills grandchild", func(t *testing.T) {
			pidFile := filepath.Join(t.TempDir(), "pids.txt")
			id, err := svc.StartLocal(t.Context(), LocalConfig{
				Info:      model.Channel{ChannelType: "stdiotree", AccountID: "stop"},
				Command:   exe,
				Args:      []string{"-test.run=^TestLocalProcessTreeHelper$"},
				Transport: "stdio",
				Backoff:   10 * time.Millisecond,
				Grace:     50 * time.Millisecond,
				Env: []string{
					"MORNING_TEST_TREE_MODE=stdio_stop",
					"MORNING_TEST_GRANDCHILD_PID_FILE=" + pidFile,
				},
			})
			if err != nil {
				t.Fatalf("StartLocal: %v", err)
			}
			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) && !svc.IsOnline(id) {
				time.Sleep(20 * time.Millisecond)
			}
			if !svc.IsOnline(id) {
				phase, failure := svc.LocalStatus(id)
				t.Fatalf("stdio child not online: phase=%q failure=%q", phase, failure)
			}
			pids := waitForPIDCount(t, pidFile, 1)
			if err := svc.StopLocal(t.Context(), id); err != nil {
				t.Fatalf("StopLocal: %v", err)
			}
			if phase, _ := svc.LocalStatus(id); phase != "stopped" {
				t.Fatalf("phase = %q, want stopped", phase)
			}
			assertProcessesGone(t, pids)
		})

		t.Run("stdio retry kills grandchildren and preserves redacted stderr", func(t *testing.T) {
			pidFile := filepath.Join(t.TempDir(), "pids.txt")
			id, err := svc.StartLocal(t.Context(), LocalConfig{
				Info:      model.Channel{ChannelType: "stdiotree", AccountID: "retry"},
				Command:   exe,
				Args:      []string{"-test.run=^TestLocalProcessTreeHelper$"},
				Transport: "stdio",
				RedactEnv: true,
				Backoff:   10 * time.Millisecond,
				Grace:     50 * time.Millisecond,
				Env: []string{
					"MORNING_TEST_TREE_MODE=stdio_retry_stderr",
					"MORNING_TEST_GRANDCHILD_PID_FILE=" + pidFile,
					"TEST_SECRET=stdio-secret-888",
				},
			})
			if err != nil {
				t.Fatalf("StartLocal: %v", err)
			}
			deadline := time.Now().Add(10 * time.Second)
			for time.Now().Before(deadline) {
				if phase, _ := svc.LocalStatus(id); phase == "failed" {
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			phase, failure := svc.LocalStatus(id)
			if phase != "failed" {
				t.Fatalf("phase = %q, want failed", phase)
			}
			if strings.Contains(failure, "stdio-secret-888") || failure != "stdio.boom: token=[redacted]" {
				t.Fatalf("failure = %q, want redacted stdio.boom diagnostic", failure)
			}
			pids := readPIDs(pidFile)
			if len(pids) != 5 {
				t.Fatalf("expected 5 retry grandchildren, got %d (%v)", len(pids), pids)
			}
			assertProcessesGone(t, pids)
		})

		t.Run("stdio protocol error kills grandchildren and preserves protocol diagnostic", func(t *testing.T) {
			pidFile := filepath.Join(t.TempDir(), "pids.txt")
			id, err := svc.StartLocal(t.Context(), LocalConfig{
				Info:      model.Channel{ChannelType: "stdiotree", AccountID: "proto"},
				Command:   exe,
				Args:      []string{"-test.run=^TestLocalProcessTreeHelper$"},
				Transport: "stdio",
				Backoff:   10 * time.Millisecond,
				Grace:     50 * time.Millisecond,
				Env: []string{
					"MORNING_TEST_TREE_MODE=stdio_protocol_error",
					"MORNING_TEST_GRANDCHILD_PID_FILE=" + pidFile,
				},
			})
			if err != nil {
				t.Fatalf("StartLocal: %v", err)
			}
			deadline := time.Now().Add(10 * time.Second)
			for time.Now().Before(deadline) {
				if phase, _ := svc.LocalStatus(id); phase == "failed" {
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			phase, failure := svc.LocalStatus(id)
			if phase != "failed" {
				t.Fatalf("phase = %q, want failed", phase)
			}
			if !strings.Contains(failure, "non-JSON output on stdout") {
				t.Fatalf("failure = %q, want protocol error diagnostic", failure)
			}
			pids := readPIDs(pidFile)
			if len(pids) != 5 {
				t.Fatalf("expected 5 retry grandchildren, got %d (%v)", len(pids), pids)
			}
			assertProcessesGone(t, pids)
		})
	})
}
