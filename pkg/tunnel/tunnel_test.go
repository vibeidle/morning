package tunnel

import (
	"context"
	stderrors "errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibeidle/morning/pkg/errors"
)

func TestDialCancellationWithoutDeadline(t *testing.T) {
	t.Parallel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	accepted := make(chan net.Conn, 1)
	go func() {
		conn, err := ln.Accept()
		if err == nil {
			accepted <- conn
		}
	}()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { _, err := Dial(ctx, "http://"+ln.Addr().String(), nil); done <- err }()
	conn := <-accepted
	defer conn.Close()
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("canceled handshake succeeded")
		}
	case <-time.After(time.Second):
		t.Fatal("cancel did not interrupt handshake read")
	}
}

// TestUpgradeValidation uses a recorder without http.Hijacker: invalid requests must be rejected before websocket.Accept.
func TestUpgradeValidation(t *testing.T) {
	t.Parallel()
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("Connection", "Upgrade")
	r.Header.Set("Upgrade", "websocket")
	if _, err := Upgrade(httptest.NewRecorder(), r); !stderrors.Is(err, errors.ErrUnavailable) {
		t.Fatal("writer without Hijacker was not rejected", err)
	}
	if _, err := Dial(t.Context(), "file:///tmp/socket", nil); !stderrors.Is(err, errors.ErrInvalidArgument) {
		t.Fatal(err)
	}
}

func TestDialHandshake(t *testing.T) {
	t.Parallel()
	for _, response := range []string{
		"HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\n\r\n",
		"HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: yamux\r\n\r\n",
		"HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\n\r\n",
	} {
		t.Run(strings.ReplaceAll(response, "\r\n", ";"), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.RequestURI() != "/tunnel?channelID=test" || r.Header.Get("Authorization") != "Bearer test" || r.Header.Get("Upgrade") != "websocket" || r.Header.Get("Connection") != "Upgrade" {
					t.Error("incorrect handshake request", r.URL, r.Header)
				}
				conn, rw, err := w.(http.Hijacker).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				defer conn.Close()
				_, _ = rw.WriteString(response)
				_ = rw.Flush()
			}))
			defer server.Close()
			if _, err := Dial(t.Context(), server.URL+"/tunnel?channelID=test", http.Header{"Authorization": {"Bearer test"}}); !stderrors.Is(err, errors.ErrUpstream) {
				t.Fatal("invalid handshake was not rejected", err)
			}
		})
	}
}

// TestDialHandshakeStatus asserts that a typed error exposes the HTTP status of a non-101 handshake.
func TestDialHandshakeStatus(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusConflict, http.StatusUnauthorized, http.StatusForbidden} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(status)
			}))
			defer server.Close()
			_, err := Dial(t.Context(), server.URL, nil)
			if !stderrors.Is(err, errors.ErrUpstream) {
				t.Fatal("handshake failure lost the upstream category", err)
			}
			var handshake *HandshakeError
			if !stderrors.As(err, &handshake) || handshake.StatusCode != status {
				t.Fatal("handshake status was not preserved", err)
			}
		})
	}
}

// TestReverseHTTP covers reverse roles, standard HTTP transport, cancellation, and no resend on failure.
func TestReverseHTTP(t *testing.T) {
	t.Parallel()
	accepted := make(chan *Session, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		session, err := Upgrade(w, r)
		if err != nil {
			t.Error(err)
			return
		}
		accepted <- session
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	adapter, err := Dial(ctx, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer adapter.Close()
	var morning *Session
	select {
	case morning = <-accepted:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	defer morning.Close()
	started := make(chan struct{})
	stopped := make(chan struct{})
	var attempts atomic.Int32
	reverse := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/echo":
			_, _ = io.Copy(w, r.Body)
		case "/cancel":
			close(started)
			<-r.Context().Done()
			close(stopped)
		case "/abort":
			attempts.Add(1)
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			_ = conn.Close()
		}
	}), ReadHeaderTimeout: time.Second}
	done := make(chan error, 1)
	go func() { done <- adapter.Serve(reverse) }()
	defer func() { _ = reverse.Close(); _ = adapter.Close(); <-done }()
	client := &http.Client{Transport: morning.Transport(), Timeout: 3 * time.Second}
	resp, err := client.Post("http://channel/echo", "text/plain", strings.NewReader("reverse HTTP"))
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil || string(body) != "reverse HTTP" {
		t.Fatal(string(body), err)
	}
	requestCtx, cancelRequest := context.WithCancel(ctx)
	defer cancelRequest()
	req, _ := http.NewRequestWithContext(requestCtx, "GET", "http://channel/cancel", nil)
	requestDone := make(chan error, 1)
	go func() {
		resp, err := client.Do(req)
		if resp != nil {
			_ = resp.Body.Close()
		}
		requestDone <- err
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	cancelRequest()
	select {
	case err := <-requestDone:
		if !stderrors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("request cancellation blocked")
	}
	select {
	case <-stopped:
	case <-ctx.Done():
		t.Fatal("remote handler was not canceled")
	}
	if resp, err := client.Get("http://channel/abort"); err == nil {
		_ = resp.Body.Close()
		t.Fatal("aborted stream succeeded")
	}
	if attempts.Load() != 1 {
		t.Fatalf("failed request was replayed %d times", attempts.Load())
	}
}
