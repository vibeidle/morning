package http

import (
	"bytes"
	"context"
	stderrors "errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rs/zerolog"

	baseconf "github.com/vibeidle/morning/internal/base/conf"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestServeShutdown(t *testing.T) {
	t.Parallel()
	for _, force := range []bool{false, true} {
		t.Run(map[bool]string{false: "drain", true: "timeout"}[force], func(t *testing.T) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { ln.Close() })
			entered := make(chan context.Context, 1)
			release := make(chan struct{})
			handlerDone := make(chan struct{})
			server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(handlerDone)
				entered <- r.Context()
				select {
				case <-release:
					io.WriteString(w, "finished")
				case <-r.Context().Done():
				}
			})}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			served := make(chan error, 1)
			timeout := 2 * time.Second
			if force {
				timeout = 30 * time.Millisecond
			}
			go func() { served <- serve(ctx, server, ln, timeout, zerolog.Nop()) }()
			client := &http.Client{Timeout: 5 * time.Second}
			requestDone := make(chan error, 1)
			go func() {
				resp, err := client.Get("http://" + ln.Addr().String() + "/")
				if err == nil {
					defer resp.Body.Close()
					body, readErr := io.ReadAll(resp.Body)
					err = readErr
					if !force && string(body) != "finished" {
						err = stderrors.New("in-flight response was lost")
					}
				}
				requestDone <- err
			}()
			var requestCtx context.Context
			select {
			case requestCtx = <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("handler did not start")
			}
			cancel()
			if !force {
				if requestCtx.Err() != nil {
					t.Fatal("shutdown signal canceled in-flight request")
				}
				close(release)
			}
			select {
			case err := <-served:
				if force && !stderrors.Is(err, context.DeadlineExceeded) || !force && err != nil {
					t.Fatalf("shutdown error: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("shutdown did not return")
			}
			select {
			case <-handlerDone:
			case <-time.After(5 * time.Second):
				t.Fatal("handler did not finish")
			}
			if err := <-requestDone; !force && err != nil {
				t.Fatal(err)
			}
			_ = ln.(*net.TCPListener).SetDeadline(time.Now().Add(time.Second))
			if _, err := ln.Accept(); !stderrors.Is(err, net.ErrClosed) {
				t.Fatalf("listener still open: %v", err)
			}
		})
	}
}

func TestUnexpectedListenerFailure(t *testing.T) {
	t.Parallel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln.Close()
	err = serve(t.Context(), &http.Server{}, ln, time.Second, zerolog.Nop())
	if !stderrors.Is(err, net.ErrClosed) {
		t.Fatalf("lost listener error: %v", err)
	}
}

func TestShutdownPreservesListenerCloseError(t *testing.T) {
	t.Parallel()
	base, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer base.Close()
	failure := stderrors.New("listener close failed")
	ln := &closeErrorListener{Listener: base, accepting: make(chan struct{}), failure: failure}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- serve(ctx, &http.Server{}, ln, time.Second, zerolog.Nop()) }()
	<-ln.accepting
	cancel()
	err = <-done
	if !stderrors.Is(err, failure) || errors.Describe(err).Kind == errors.DeadlineExceeded {
		t.Fatalf("misclassified close error: %v", err)
	}
}

type closeErrorListener struct {
	net.Listener
	accepting chan struct{}
	failure   error
}

func (ln *closeErrorListener) Accept() (net.Conn, error) {
	close(ln.accepting)
	return ln.Listener.Accept()
}

func (ln *closeErrorListener) Close() error {
	ln.Listener.Close()
	return ln.failure
}

func TestTransportDiagnosticsDoNotLeakInput(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	server := newServer(baseconf.HTTPConfig{}, nil, zerolog.New(&out))
	server.ErrorLog.Print("transport diagnostic with credential-secret")
	if strings.Contains(out.String(), "credential-secret") || !strings.Contains(out.String(), "HTTP transport error") {
		t.Fatalf("unsafe or missing transport log: %s", &out)
	}
}

func TestServeWaitsForCanceledFinalization(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		client, connection := net.Pipe()
		defer client.Close()
		ln := &finalizationListener{connection: make(chan net.Conn, 1), closed: make(chan struct{})}
		ln.connection <- connection
		started, finishing, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
		finalized := make(chan struct{})
		server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(started)
			<-r.Context().Done()
			close(finishing)
			<-release
			close(finalized)
		})}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- serve(ctx, server, ln, time.Millisecond, zerolog.Nop()) }()
		requestDone := make(chan error, 1)
		go func() {
			_, err := io.WriteString(client, "GET / HTTP/1.1\r\nHost: example.test\r\n\r\n")
			if err == nil {
				_, err = io.Copy(io.Discard, client)
			}
			requestDone <- err
		}()
		<-started
		cancel()
		<-finishing
		synctest.Wait()
		select {
		case err := <-done:
			close(release)
			t.Fatalf("serve returned before handler finalization: %v", err)
		default:
		}
		close(release)
		if err := <-done; !stderrors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("shutdown error: %v", err)
		}
		select {
		case <-finalized:
		default:
			t.Fatal("serve returned without completed finalization")
		}
		if err := <-requestDone; err != nil {
			t.Fatalf("request: %v", err)
		}
	})
}

// finalizationListener keeps all HTTP I/O inside the virtual-time bubble.
type finalizationListener struct {
	connection chan net.Conn
	closed     chan struct{}
}

func (ln *finalizationListener) Accept() (net.Conn, error) {
	select {
	case connection := <-ln.connection:
		return connection, nil
	case <-ln.closed:
		return nil, net.ErrClosed
	}
}
func (ln *finalizationListener) Close() error   { close(ln.closed); return nil }
func (ln *finalizationListener) Addr() net.Addr { return &net.TCPAddr{} }
