package integration_test

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/morningcli/daemon"
)

// TestAgentSessionFilePermissions derives expected modes from reference files without changing the process umask.
func TestAgentSessionFilePermissions(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}
	t.Parallel()
	root := collectorRoot(t)
	env := append(collectorEnvironment(t, root), "MORNING_ADMIN_KEY="+testAdminKey)
	home := filepath.Join(root, "m")
	if err := os.Mkdir(home, 0o755); err != nil {
		t.Fatal(err)
	}
	config := []byte("MORNING_HTTP_ADDR=127.0.0.1:0\n")
	if err := os.WriteFile(filepath.Join(home, ".env"), config, 0o644); err != nil {
		t.Fatal(err)
	}
	dirInfo, err := os.Stat(home)
	if err != nil {
		t.Fatal(err)
	}
	fileInfo, err := os.Stat(filepath.Join(home, ".env"))
	if err != nil {
		t.Fatal(err)
	}
	history := filepath.Join(root, "claude/projects/project/session.jsonl")
	if err := os.WriteFile(history, []byte(`{"type":"user","uuid":"u1","sessionId":"permissions-session","cwd":"/synthetic/project","timestamp":"2026-01-01T00:00:00Z","message":{"role":"user","content":"Permission acceptance question"}}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := daemon.Stop(ctx, home); err != nil {
			t.Error(err)
		}
	})
	collectorCommand(t, home, env, "server", "start")
	collectorCommand(t, home, env, "server", "status", "--json")
	collectorCommand(t, home, env, "agent-session", "enable", "claude")
	collectorHome := filepath.Join(home, "agents", "claude")
	waitFor(t, "collector ready", func() bool {
		status, err := daemon.Status(t.Context(), collectorHome)
		return err == nil && status.Index.State == "ready"
	})
	if raw := collectorCommand(t, home, env, "session", "--json"); !strings.Contains(string(raw), "Permission acceptance question") {
		t.Fatalf("synthetic session absent: %s", raw)
	}
	if err := filepath.WalkDir(home, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		want := fileInfo.Mode().Perm()
		if info.IsDir() {
			want = dirInfo.Mode().Perm()
		} else if info.Mode()&os.ModeSocket != 0 {
			want = 0o666
		}
		if info.Mode().Perm() != want {
			t.Errorf("%s mode = %04o, want %04o", strings.TrimPrefix(path, home), info.Mode().Perm(), want)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	collectorCommand(t, home, env, "server", "stop")
	for _, path := range []string{daemon.SocketPath(home), daemon.SocketPath(collectorHome)} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("socket remains after stop: %s: %v", path, err)
		}
	}
}
