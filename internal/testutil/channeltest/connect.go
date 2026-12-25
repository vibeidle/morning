// Package channeltest establishes real isolated yamux connections for domain tests without replacing the call protocol.
package channeltest

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	service "github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/internal/testutil"
	"github.com/vibeidle/morning/pkg/tunnel"
)

// Connect probes and binds a source, closing HTTP streams and connections in order at test cleanup.
func Connect(t *testing.T, manager *service.Service, source InfoReader, save func(context.Context, model.Channel) (model.Channel, error)) *tunnel.Session {
	t.Helper()
	ctx := testutil.Context(t)
	info, err := source.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	info.Finger = "fixture"
	id, session, connected := StartPeer(t, ctx, manager, info, &http.Server{Handler: Handler(source)})
	select {
	case err := <-connected:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatalf("channel did not connect: %v", ctx.Err())
	}
	if save != nil {
		value, err := manager.GetChannel(ctx, string(id))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := save(ctx, value); err != nil {
			t.Fatal(err)
		}
	}
	return session
}

// StartPeer registers a test source, serves its HTTP handler over the tunnel and reports the first connection's probe result.
func StartPeer(t *testing.T, ctx context.Context, manager *service.Service, info model.Channel, peer *http.Server) (base.ChannelID, *tunnel.Session, <-chan error) {
	t.Helper()
	registration, err := manager.Register(ctx, "", true, info)
	if err != nil {
		t.Fatal(err)
	}
	id := base.ChannelID(registration.ChannelID)
	handler, connected := connectHandler(func(w http.ResponseWriter, r *http.Request) error {
		return manager.Connect(r.Context(), id, info.Finger, func() (*tunnel.Session, error) { return tunnel.Upgrade(w, r) })
	})
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	session, err := tunnel.Dial(ctx, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	var conns sync.WaitGroup
	prevConnState := peer.ConnState
	peer.ConnState = func(nc net.Conn, state http.ConnState) {
		switch state {
		case http.StateNew:
			conns.Add(1)
		case http.StateClosed, http.StateHijacked:
			conns.Done()
		}
		if prevConnState != nil {
			prevConnState(nc, state)
		}
	}
	done := make(chan error, 1)
	go func() { done <- session.Serve(peer) }()
	t.Cleanup(func() {
		_ = peer.Close()
		_ = session.Close()
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		select {
		case <-done:
		case <-timer.C:
			return
		}
		drained := make(chan struct{})
		go func() {
			conns.Wait()
			close(drained)
		}()
		select {
		case <-drained:
		case <-timer.C:
		}
	})
	return id, session, connected
}

func connectHandler(connect func(http.ResponseWriter, *http.Request) error) (http.Handler, <-chan error) {
	connected := make(chan error, 1)
	var started atomic.Bool
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if started.Swap(true) {
			w.WriteHeader(http.StatusConflict)
			return
		}
		connected <- connect(w, r)
	}), connected
}
