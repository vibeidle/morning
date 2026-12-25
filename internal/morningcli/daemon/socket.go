package daemon

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/vibeidle/morning/pkg/errors"
)

// SocketPath returns the control socket inside this data directory; it is never relocated.
func SocketPath(home string) string {
	return filepath.Join(home, "run", "daemon.sock")
}

// ValidateSocketPath checks that home's control socket path fits within the OS AF_UNIX sun_path limit.
func ValidateSocketPath(home string) error {
	return validateSocketPath(home)
}

func validateSocketPath(home string) error {
	if length := len(SocketPath(home)); length >= socketPathLimit() {
		return errSocketPath.Newf("Socket path is %d bytes; the platform limit is %d bytes", length, socketPathLimit())
	}
	return nil
}

// listenUnixSocket cleans up any stale socket, binds a Unix listener with unlink disabled on close,
// applies socket permissions, and returns a cleanup function that closes the listener and removes the socket.
// When wrapListen is non-nil, it wraps any net.Listen error so each entry point preserves its own diagnostic.
func listenUnixSocket(socket string, wrapListen func(error) error) (net.Listener, func(), error) {
	if err := prepareSocket(socket); err != nil {
		return nil, nil, err
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		if wrapListen != nil {
			return nil, nil, wrapListen(err)
		}
		return nil, nil, err
	}
	if unixListener, ok := listener.(*net.UnixListener); ok {
		unixListener.SetUnlinkOnClose(false)
	}
	cleanup := func() {
		_ = listener.Close()
		_ = os.Remove(socket)
	}
	if err := os.Chmod(socket, 0o666); err != nil {
		cleanup()
		return nil, nil, errors.ErrInternal.Wrap(err, "Cannot set the daemon socket permissions")
	}
	return listener, cleanup, nil
}

type unixHTTPTimeouts struct {
	readHeader time.Duration
	read       time.Duration
	write      time.Duration
	idle       time.Duration
}

// serveUnixHTTP serves handler with IPC protocol checks on listener using caller-specified timeouts
// and returns the serve-exit channel and a bounded graceful shutdown function.
func serveUnixHTTP(listener net.Listener, handler http.Handler, timeouts unixHTTPTimeouts) (<-chan error, func() error) {
	httpServer := &http.Server{
		Handler:           withProtocol(handler),
		ReadHeaderTimeout: timeouts.readHeader,
		ReadTimeout:       timeouts.read,
		WriteTimeout:      timeouts.write,
		IdleTimeout:       timeouts.idle,
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- httpServer.Serve(listener) }()
	shutdown := func() error {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
		defer cancel()
		err := httpServer.Shutdown(shutdownCtx)
		_ = httpServer.Close()
		return err
	}
	return serveErr, shutdown
}

func resolveNonce() (string, error) {
	if nonce := os.Getenv(nonceEnv); nonce != "" {
		return nonce, nil
	}
	return newNonce()
}
