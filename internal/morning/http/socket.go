package http

import (
	"context"
	stderrors "errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/pkg/errors"
)

// ListenChannel serves the Channel router over the instance's Unix socket.
// It starts before supervised children; CloseChannel joins the listener on shutdown.
// Only requests arriving on this socket get the local context marker; headers cannot set it.
func (s *Service) ListenChannel(ctx context.Context, path string) error {
	if len(path) >= channelSocketPathLimit {
		s.logs.Service.Warn().Msg("The Channel socket path is too long; the Channel socket and local Channels are unavailable. Use a shorter MORNING_HOME. HTTP remains available.")
		return nil
	}

	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return errors.ErrConflict.New("Channel socket path is not a socket.")
		}
		connection, err := net.DialTimeout("unix", path, time.Second)
		if err == nil {
			connection.Close()
			return errors.ErrConflict.New("Channel socket is already in use.")
		}
		if !stderrors.Is(err, channelSocketRefused) && !stderrors.Is(err, os.ErrNotExist) {
			return err
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	listener, err := (&net.ListenConfig{}).Listen(ctx, "unix", path)
	if err != nil {
		return errors.ErrUnavailable.Wrap(err, "Could not bind the Channel socket.")
	}
	if err := os.Chmod(path, 0666); err != nil {
		listener.Close()
		return err
	}
	s.channels.SetSocketAddress("unix://" + filepath.ToSlash(path))
	engine := s.Handler()
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		engine.ServeHTTP(w, r.WithContext(auth.LocalContext(context.WithValue(r.Context(), channelSocketKey{}, true))))
	})
	s.socket = newServer(s.cfg, handler, s.logs.Service)
	lifetime, cancel := context.WithCancel(ctx)
	s.socketCancel = cancel
	s.socketDone = make(chan error, 1)
	go func() {
		s.socketDone <- serve(lifetime, s.socket, listener, time.Duration(s.cfg.ShutdownTimeoutSeconds)*time.Second, s.logs.Service)
	}()
	return nil
}

type channelSocketKey struct{}

// CloseChannel stops admission on the socket and waits for the listener.
// The Channel service owns upgraded tunnel connections and closes them itself.
func (s *Service) CloseChannel() error {
	if s.socket == nil {
		return nil
	}
	s.socketCancel()
	served := <-s.socketDone
	s.socket = nil
	if stderrors.Is(served, http.ErrServerClosed) {
		served = nil
	}
	return served
}
