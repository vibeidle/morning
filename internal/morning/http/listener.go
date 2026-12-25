package http

import (
	"context"
	"net"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/vibeidle/morning/pkg/errors"
)

// SetLANSharing connects administrator controls and enables overlapping binds only for switch-owned listeners.
func (s *Service) SetLANSharing(network LANSharingService, rebindable bool) {
	s.network, s.rebindable = network, rebindable
}

// listen maps OS bind failures to safe actionable diagnostics without exposing raw socket details.
func (s *Service) listen(ctx context.Context, addr string, reuse bool) (net.Listener, error) {
	config := net.ListenConfig{}
	if reuse {
		config.Control = func(_, _ string, conn syscall.RawConn) error { return reuseListenerPort(conn, true) }
	}
	ln, err := config.Listen(ctx, "tcp", addr)
	if err != nil {
		return nil, errors.ErrUnavailable.Wrap(err, listenErrorDetail(err))
	}
	return &drainingListener{Listener: ln, close: sync.OnceValue(ln.Close)}, nil
}

func listenErrorDetail(err error) string {
	switch {
	case isAddrInUse(err):
		return "Could not bind the HTTP listener because the configured address and port are already in use. Stop the conflicting process or choose a different port."
	case isListenPermissionDenied(err):
		return "Could not bind the HTTP listener due to insufficient permissions for the configured address or port. Choose an unprivileged port or adjust permissions."
	default:
		return "Could not bind the HTTP listener. Check the configured address and port availability."
	}
}

// startListener requires listenerMu; each generation owns its request draining and reports failures to RunReady.
func (s *Service) startListener(ln net.Listener) {
	ctx := s.listenerContext
	s.listener = ln
	s.bindError = nil
	s.logs.Service.Info().Str("addr", ln.Addr().String()).Msg("HTTP listening")
	s.listenerWG.Go(func() {
		err := serve(ctx, newServer(s.cfg, s.engine, s.logs.Service), ln, time.Duration(s.cfg.ShutdownTimeoutSeconds)*time.Second, s.logs.Service)
		if err != nil {
			s.listenerMu.Lock()
			s.listenerErrors = append(s.listenerErrors, err)
			s.listenerMu.Unlock()
			select {
			case s.listenerFailed <- struct{}{}:
			default:
			}
		}
	})
}

// Listening reports whether an active TCP listener is currently bound without a bind error.
func (s *Service) Listening() bool {
	s.listenerMu.Lock()
	defer s.listenerMu.Unlock()
	return s.listener != nil && s.bindError == nil
}

// Rebind keeps the old listener until both the new bind and commit succeed; old requests drain asynchronously.
// Port sharing is limited to same-port handoffs. The old listener stops admitting requests immediately and drains the update request itself.
func (s *Service) Rebind(ctx context.Context, addr string, commit func() error) error {
	s.listenerMu.Lock()
	defer s.listenerMu.Unlock()
	if !s.rebindable || s.listenerContext == nil || s.listenerContext.Err() != nil {
		return errors.ErrUnavailable.New("HTTP listener is not available for rebinding.")
	}
	samePort := false
	previous := s.listener
	if previous != nil {
		_, oldPort, errOld := net.SplitHostPort(previous.Addr().String())
		_, newPort, errNew := net.SplitHostPort(addr)
		samePort = errOld == nil && errNew == nil && oldPort == newPort
	}
	committed := false
	if samePort {
		if err := listenerReuse(previous, true); err != nil {
			return err
		}
		defer func() {
			if !committed {
				_ = listenerReuse(previous, false)
			}
		}()
	}
	ln, err := s.listen(ctx, addr, samePort)
	if err != nil {
		return err
	}
	if samePort {
		if err := listenerReuse(ln, false); err != nil {
			ln.Close()
			return err
		}
	}
	if err := commit(); err != nil {
		ln.Close()
		return err
	}
	committed = true
	s.startListener(ln)
	if previous == nil {
		return nil
	}
	previous.(*drainingListener).retired.Store(true)
	if err := previous.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		return errors.ErrInternal.Wrap(err, "Sharing changed, but the previous listener could not close.")
	}
	return nil
}

// StopListener commits settings before retiring and closing the active TCP listener while leaving the Unix socket untouched.
func (s *Service) StopListener(ctx context.Context, commit func() error) error {
	s.listenerMu.Lock()
	defer s.listenerMu.Unlock()
	if !s.rebindable || s.listenerContext == nil || s.listenerContext.Err() != nil {
		return errors.ErrUnavailable.New("HTTP listener is not available for stopping.")
	}
	if err := commit(); err != nil {
		return err
	}
	previous := s.listener
	s.listener = nil
	s.bindError = nil
	if previous == nil {
		return nil
	}
	previous.(*drainingListener).retired.Store(true)
	if err := previous.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		return errors.ErrInternal.Wrap(err, "HTTP gateway turned off, but the previous listener could not close.")
	}
	return nil
}

// Admission closes before net/http drains requests; its later Close must retain the first close result.
type drainingListener struct {
	net.Listener
	retired atomic.Bool
	close   func() error
}

func (l *drainingListener) Close() error { return l.close() }

func listenerReuse(ln net.Listener, enabled bool) error {
	conn, err := ln.(*drainingListener).Listener.(*net.TCPListener).SyscallConn()
	if err != nil {
		return err
	}
	return reuseListenerPort(conn, enabled)
}

// retirementContext gives in-flight requests their normal lifetime; only process shutdown starts the drain deadline.
func retirementContext(lifetime context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(context.Background())
	done := make(chan struct{})
	stop := context.AfterFunc(lifetime, func() {
		defer close(done)
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		select {
		case <-timer.C:
			cancel(context.DeadlineExceeded)
		case <-ctx.Done():
		}
	})
	return ctx, func() {
		cancel(nil)
		if !stop() {
			<-done
		}
	}
}
