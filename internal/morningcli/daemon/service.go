package daemon

import (
	"context"
	stderrors "errors"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/morningcli/config"
	"github.com/vibeidle/morning/pkg/errors"
)

// RunService holds the instance lock until the application and control listener finish cleanup.
// run signals ready after application initialization and its required listeners are available.
func RunService(ctx context.Context, home string, run func(context.Context, func()) error, browserAddress func(context.Context) (string, error)) error {
	if ctx.Err() != nil {
		return nil
	}
	if err := os.MkdirAll(home, 0o755); err != nil {
		return err
	}
	home, err := filepath.EvalSymlinks(home)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(home, "run"), 0o755); err != nil {
		return err
	}
	if _, err := config.ValidateHome(filepath.Join(home, "run")); err != nil {
		return err
	}
	lock, err := acquireLock(filepath.Join(home, "run", "lock"))
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := validateSocketPath(home); err != nil {
		logger := zerolog.New(os.Stderr).With().Timestamp().Logger()
		logger.Warn().Msg("Background control is unavailable for this MORNING_HOME because its socket path is too long; use a shorter MORNING_HOME. Running in the foreground without a control socket.")
		return run(ctx, func() {})
	}
	listener, cleanupSocket, err := listenUnixSocket(SocketPath(home), func(err error) error {
		return errors.ErrUnavailable.Wrap(err, "Cannot bind the morning control socket")
	})
	if err != nil {
		return err
	}
	defer cleanupSocket()
	nonce, err := resolveNonce()
	if err != nil {
		return err
	}
	control := &server{browserAddress: browserAddress, home: home, startedAt: time.Now(), nonce: nonce, stopping: make(chan struct{}), service: true}
	childCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	ready := make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- run(childCtx, func() { close(ready) }) }()
	select {
	case <-ready:
	case err := <-done:
		return err
	case <-ctx.Done():
		cancel()
		return <-done
	}
	serveDone, shutdownHTTP := serveUnixHTTP(listener, control.mux(), unixHTTPTimeouts{
		readHeader: 5 * time.Second,
	})
	var runErr error
	select {
	case <-ctx.Done():
	case <-control.stopping:
	case runErr = <-done:
		done = nil
	case err := <-serveDone:
		if !stderrors.Is(err, http.ErrServerClosed) {
			runErr = errors.ErrUnavailable.Wrap(err, "morning control listener stopped")
		}
	}
	cancel()
	shutdownErr := shutdownHTTP()
	if done != nil {
		runErr = stderrors.Join(runErr, <-done)
	}
	return stderrors.Join(runErr, shutdownErr)
}
