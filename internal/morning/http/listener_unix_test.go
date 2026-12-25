//go:build unix

package http

import (
	"context"
	"net"
	"net/http"
	"syscall"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"

	baseconf "github.com/vibeidle/morning/internal/base/conf"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

// TestListenerRebindRejectsReusePortConflict verifies Rebind does not silently share an externally occupied SO_REUSEPORT port when changing ports or restarting from stopped state.
func TestListenerRebindRejectsReusePortConflict(t *testing.T) {
	databasetest.Serial("listener rebind conflict test touches loopback sockets")
	occupierCfg := net.ListenConfig{
		Control: func(_, _ string, conn syscall.RawConn) error {
			return reuseListenerPort(conn, true)
		},
	}
	occupied, err := occupierCfg.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	occupiedAddr := occupied.Addr().String()

	engine := gin.New()
	engine.GET("/health", func(c *gin.Context) { c.String(200, "ok") })
	netState := &stubNetworkState{state: model.LANSharing{HTTPEnabled: true, CanToggleHTTP: true, Port: 5031}}
	s := &Service{
		engine:     engine,
		rebindable: true,
		network:    netState,
		logs:       &xlog.Loggers{Service: zerolog.Nop()},
		cfg:        baseconf.HTTPConfig{Addr: "127.0.0.1:0", ShutdownTimeoutSeconds: 2},
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ready, done := make(chan struct{}), make(chan error, 1)
	go func() { done <- s.RunDesktop(ctx, func() { close(ready) }) }()
	<-ready

	originalAddr := s.listener.Addr().String()
	if originalAddr == occupiedAddr {
		t.Fatalf("service bound the same port as external occupier: %s", originalAddr)
	}

	err = s.Rebind(t.Context(), occupiedAddr, func() error {
		t.Error("committed Rebind onto port occupied with SO_REUSEPORT")
		return nil
	})
	if !errors.Is(err, errors.ErrUnavailable) || !isAddrInUse(err) {
		t.Fatalf("different-port Rebind onto SO_REUSEPORT occupier = %v, want ErrUnavailable wrapping EADDRINUSE", err)
	}
	if !s.Listening() || s.listener.Addr().String() != originalAddr {
		t.Fatalf("failed different-port Rebind altered active listener: listening=%v listener=%v want=%s", s.Listening(), s.listener, originalAddr)
	}

	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: time.Second}
	resp, err := client.Get("http://" + originalAddr + "/health")
	if err != nil {
		t.Fatalf("original listener unhealthy after conflict: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("original listener status = %d, want 200", resp.StatusCode)
	}

	if err := s.StopListener(t.Context(), func() error {
		netState.state.HTTPEnabled = false
		return nil
	}); err != nil {
		t.Fatalf("StopListener: %v", err)
	}
	if s.Listening() || s.listener != nil {
		t.Fatalf("StopListener did not clear listener: listening=%v listener=%v", s.Listening(), s.listener)
	}

	err = s.Rebind(t.Context(), occupiedAddr, func() error {
		t.Error("committed stopped-state Rebind onto port occupied with SO_REUSEPORT")
		return nil
	})
	if !errors.Is(err, errors.ErrUnavailable) || !isAddrInUse(err) {
		t.Fatalf("stopped-state Rebind onto SO_REUSEPORT occupier = %v, want ErrUnavailable wrapping EADDRINUSE", err)
	}
	if s.Listening() || s.listener != nil {
		t.Fatalf("failed stopped-state Rebind left active listener: listening=%v listener=%v", s.Listening(), s.listener)
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
