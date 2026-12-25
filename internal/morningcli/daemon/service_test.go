package daemon

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/vibeidle/morning/pkg/errors"
)

// TestServiceControlIsolation uses short home names to leave room for both control socket paths.
func TestServiceControlIsolation(t *testing.T) {
	t.Parallel()
	root, err := os.MkdirTemp("", "service-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	homes := []string{filepath.Join(root, "short", "a"), filepath.Join(root, "short", "b")}
	exits := make([]chan error, 2)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	for i, home := range homes {
		if err := os.MkdirAll(home, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(home, 0o755); err != nil {
			t.Fatal(err)
		}
		exits[i] = make(chan error, 1)
		go func() {
			exits[i] <- RunService(ctx, home, func(ctx context.Context, ready func()) error { ready(); <-ctx.Done(); return nil }, nil)
		}()
	}
	defer func() {
		cancel()
		for _, exit := range exits {
			if exit != nil {
				if err := <-exit; err != nil {
					t.Error(err)
				}
			}
		}
	}()
	for _, home := range homes {
		waitReady(t, home)
		info, err := os.Stat(SocketPath(home))
		if err != nil || info.Mode().Perm() != 0o666 {
			t.Fatalf("control socket = %v, %v", info, err)
		}
	}
	if err := RunService(ctx, homes[0], func(context.Context, func()) error { t.Error("duplicate service started"); return nil }, nil); !errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("duplicate: %v", err)
	}
	lockPath := filepath.Join(homes[0], "run", "lock")
	if err := os.Chmod(lockPath, 0o444); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(lockPath, 0o644) })
	if _, err := Stop(t.Context(), homes[0]); err != nil {
		t.Fatal(err)
	}
	if err := <-exits[0]; err != nil {
		t.Fatal(err)
	}
	exits[0] = nil
	if _, err := os.Stat(SocketPath(homes[0])); !os.IsNotExist(err) {
		t.Fatalf("socket remains: %v", err)
	}
	if _, err := Status(t.Context(), homes[1]); err != nil {
		t.Fatalf("other service stopped: %v", err)
	}
	if !lockAvailable(filepath.Join(homes[0], "run", "lock")) {
		t.Fatal("stopped service kept its lock")
	}
}

// TestLongHomeForegroundWarning runs serially because it redirects os.Stderr to capture the foreground warning.
func TestLongHomeForegroundWarning(t *testing.T) {
	home := filepath.Join(t.TempDir(), strings.Repeat("long", 40))
	output, err := os.CreateTemp(t.TempDir(), "warning")
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()
	previous := os.Stderr
	os.Stderr = output
	defer func() { os.Stderr = previous }()
	ran := false
	err = RunService(t.Context(), home, func(ctx context.Context, ready func()) error {
		ran = true
		ready()
		if lockAvailable(filepath.Join(home, "run", "lock")) {
			t.Error("foreground service did not hold its home lock")
		}
		if _, err := os.Stat(SocketPath(home)); !os.IsNotExist(err) {
			t.Errorf("control socket exists: %v", err)
		}
		return nil
	}, nil)
	if err != nil || !ran {
		t.Fatalf("foreground run: ran=%v err=%v", ran, err)
	}
	if !lockAvailable(filepath.Join(home, "run", "lock")) {
		t.Fatal("foreground service kept its home lock")
	}
	raw, err := os.ReadFile(output.Name())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(raw), `"level":"warn"`) != 1 || !strings.Contains(string(raw), "Background control is unavailable for this MORNING_HOME") || !strings.Contains(string(raw), "shorter MORNING_HOME") {
		t.Fatalf("foreground warning: %s", raw)
	}
}

func TestRunServiceReadOnlyRunDirReturnsUnavailableSocketError(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not enforce POSIX chmod 0555 directory permissions")
	}
	if os.Geteuid() == 0 {
		t.Skip("root ignores read-only directory permissions")
	}
	t.Parallel()
	raw, err := os.MkdirTemp("", "service-ro-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(raw) })
	home, err := filepath.EvalSymlinks(raw)
	if err != nil {
		t.Fatal(err)
	}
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

	err = RunService(t.Context(), home, func(context.Context, func()) error {
		t.Error("service started despite socket bind failure")
		return nil
	}, nil)
	if !errors.Is(err, errors.ErrUnavailable) {
		t.Fatalf("RunService() error = %v, want ErrUnavailable", err)
	}
	if got := errors.Describe(err).Detail; got != "Cannot bind the morning control socket" {
		t.Fatalf("RunService() error detail = %q, want %q", got, "Cannot bind the morning control socket")
	}
}
