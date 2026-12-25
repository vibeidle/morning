package daemon

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/vibeidle/morning/pkg/errors"
)

func TestWindowsControlPrimitives(t *testing.T) {
	t.Parallel()

	t.Run("double lock and lockAvailable", func(t *testing.T) {
		t.Parallel()
		lockPath := filepath.Join(t.TempDir(), "lock")
		if !lockAvailable(lockPath) {
			t.Fatal("missing lock file reported unavailable")
		}
		first, err := acquireLock(lockPath)
		if err != nil {
			t.Fatalf("acquireLock first: %v", err)
		}
		if lockAvailable(lockPath) {
			_ = first.Close()
			t.Fatal("held lock reported available")
		}
		if second, err := acquireLock(lockPath); !errors.Is(err, ErrAlreadyRunning) {
			if second != nil {
				_ = second.Close()
			}
			_ = first.Close()
			t.Fatalf("second acquireLock = %v, want ErrAlreadyRunning", err)
		}
		if err := first.Close(); err != nil {
			t.Fatalf("close lock: %v", err)
		}
		if !lockAvailable(lockPath) {
			t.Fatal("released lock reported unavailable")
		}
		if _, err := os.Stat(lockPath); err != nil {
			t.Fatalf("lock file removed on release: %v", err)
		}
	})

	t.Run("missing parent status returns ErrNotRunning", func(t *testing.T) {
		t.Parallel()
		dir, err := os.MkdirTemp("", "m-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
		home := filepath.Join(dir, "h")
		if length := len(SocketPath(home)); length >= socketPathLimit() {
			t.Fatalf("SocketPath(%q) is %d bytes, want < %d", home, length, socketPathLimit())
		}
		if _, err := Status(t.Context(), home); !errors.Is(err, ErrNotRunning) {
			t.Fatalf("Status(missing parent) = %v, want ErrNotRunning", err)
		}
	})

	t.Run("stale socket returns ErrNotRunning and listen cleans it up", func(t *testing.T) {
		t.Parallel()
		home, err := os.MkdirTemp("", "mwin-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(home) })
		runDir := filepath.Join(home, "run")
		if err := os.MkdirAll(runDir, 0o755); err != nil {
			t.Fatal(err)
		}
		socket := SocketPath(home)
		listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
		if err != nil {
			t.Fatalf("ListenUnix: %v", err)
		}
		listener.SetUnlinkOnClose(false)
		if err := listener.Close(); err != nil {
			t.Fatalf("Close stale listener: %v", err)
		}
		if _, err := Status(t.Context(), home); !errors.Is(err, ErrNotRunning) {
			t.Fatalf("Status(stale socket) = %v, want ErrNotRunning", err)
		}
		recovered, cleanup, err := listenUnixSocket(socket, nil)
		if err != nil {
			t.Fatalf("listenUnixSocket(stale socket): %v", err)
		}
		t.Cleanup(cleanup)
		conn, err := net.Dial("unix", socket)
		if err != nil {
			t.Fatalf("dial recovered socket: %v", err)
		}
		_ = conn.Close()
		_ = recovered
	})

	t.Run("lowerPriority succeeds", func(t *testing.T) {
		if err := lowerPriority(); err != nil {
			t.Fatalf("lowerPriority() = %v, want nil", err)
		}
	})

	t.Run("detach sets windowless breakaway flags without DETACHED_PROCESS", func(t *testing.T) {
		t.Parallel()
		cmd := exec.Command("cmd.exe")
		detach(cmd)
		if cmd.SysProcAttr == nil {
			t.Fatal("detach did not set SysProcAttr")
		}
		want := uint32(windows.CREATE_NO_WINDOW | windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_BREAKAWAY_FROM_JOB)
		if cmd.SysProcAttr.CreationFlags != want {
			t.Fatalf("CreationFlags = %#x, want %#x", cmd.SysProcAttr.CreationFlags, want)
		}
		if cmd.SysProcAttr.CreationFlags&windows.DETACHED_PROCESS != 0 {
			t.Fatal("detach combined DETACHED_PROCESS with CREATE_NO_WINDOW")
		}
	})
}
