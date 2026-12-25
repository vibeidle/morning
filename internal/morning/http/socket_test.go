package http

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestChannelSocketRecoversStaleListener(t *testing.T) {
	t.Parallel()
	root, err := os.MkdirTemp("", "stale-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Error(err)
		}
	})
	path := filepath.Join(root, "channel.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Net: "unix", Name: path})
	if err != nil {
		t.Fatal(err)
	}
	listener.SetUnlinkOnClose(false)
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(path); err != nil || info.Mode()&os.ModeSocket == 0 {
		t.Fatalf("stale socket fixture: %v %v", info, err)
	}
	socketFixture(t, path)
	connection, err := net.Dial("unix", path)
	if err != nil {
		t.Fatalf("recovered socket is not listening: %v", err)
	}
	connection.Close()
}

func TestChannelSocketLongPathLeavesSocketAddressUnset(t *testing.T) {
	t.Parallel()
	longPath := filepath.Join(t.TempDir(), strings.Repeat("long", 40), "channel.sock")
	channels, _, _, _ := socketFixture(t, longPath)
	if got := channels.SocketAddress(); got != "" {
		t.Fatalf("SocketAddress() = %q, want empty when socket path exceeds limit", got)
	}
	if _, err := os.Lstat(longPath); !os.IsNotExist(err) {
		t.Fatalf("socket file created for long path: %v", err)
	}
}
