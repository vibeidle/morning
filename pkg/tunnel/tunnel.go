// Package tunnel provides bounded yamux WebSocket transport without owning accounts, registration, or business models.
package tunnel

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/coder/websocket"
	yamux "github.com/libp2p/go-yamux/v5"

	"github.com/vibeidle/morning/pkg/errors"
)

// UpgradeProtocol is the HTTP Upgrade protocol identifier; standard websocket passes through intermediary proxies,
// then carries yamux multiplexing within RFC 6455 binary frames after upgrade.
const UpgradeProtocol = "websocket"

// SubprotocolYamux is the explicit WebSocket subprotocol identifier for the default yamux transport.
const SubprotocolYamux = "morning.yamux.v1"

// HandshakeError means the WebSocket handshake did not return 101; StatusCode is the server's HTTP status.
// Callers can use errors.As to distinguish 409 (an active connection exists) from 401/403 (authentication failure).
// It contains no remote response body; the underlying cause still matches [errors.ErrUpstream].
type HandshakeError struct {
	// StatusCode is the handshake response status code.
	StatusCode int
	// cause is the underlying handshake error with the ErrUpstream category.
	cause error
}

// Error returns a fixed handshake failure summary without reflecting remote bodies.
func (e *HandshakeError) Error() string { return "morning refused the websocket upgrade" }

// Unwrap returns the underlying handshake error, preserving ErrUpstream classification and the standard library cause chain.
func (e *HandshakeError) Unwrap() error { return e.cause }

// Session owns an authenticated multiplexed connection; closing it interrupts all streams.
type Session struct {
	mux *yamux.Session
	ws  *websocket.Conn
}

// yamuxConfig allows a 4 MiB stream window for model output and large lists. The caller handles logging so raw transport diagnostics stay private.
func yamuxConfig() *yamux.Config {
	c := yamux.DefaultConfig()
	c.KeepAliveInterval = 30 * time.Second
	c.ConnectionWriteTimeout = 5 * time.Second
	c.MaxStreamWindowSize = 4 << 20
	c.MaxIncomingStreams = 32
	c.AcceptBacklog = 32
	c.LogOutput = io.Discard
	return c
}

func wrapSession(mux *yamux.Session, ws *websocket.Conn) *Session {
	return &Session{mux: mux, ws: ws}
}

// Close releases the yamux session and underlying WebSocket; repeated calls are safe.
func (s *Session) Close() error {
	err := s.mux.Close()
	_ = s.ws.Close(websocket.StatusNormalClosure, "")
	return err
}

// Done becomes ready after the connection closes.
func (s *Session) Done() <-chan struct{} { return s.mux.CloseChan() }

// IsClosed reports the current connection state, not remote business availability.
func (s *Session) IsClosed() bool { return s.mux.IsClosed() }

// Upgrade completes an RFC 6455 WebSocket handshake after caller authentication and establishes a yamux client over it.
// morning acts as the yamux client, opening streams for reverse calls. Errors occur before 101; do not write another HTTP body.
// The non-browser channel client relies on caller authentication and uses no Origin check. The writer must support hijacking before 101 is sent.
func Upgrade(w http.ResponseWriter, r *http.Request) (*Session, error) {
	return UpgradeSubprotocol(w, r, "")
}

// UpgradeSubprotocol completes an RFC 6455 WebSocket handshake, optionally echoing subprotocol in Sec-WebSocket-Protocol.
func UpgradeSubprotocol(w http.ResponseWriter, r *http.Request, subprotocol string) (*Session, error) {
	if _, ok := w.(http.Hijacker); !ok {
		return nil, errors.ErrUnavailable.New("HTTP transport does not support protocol upgrade.")
	}
	opts := &websocket.AcceptOptions{
		InsecureSkipVerify: true,
	}
	if subprotocol != "" {
		opts.Subprotocols = []string{subprotocol}
	}
	conn, err := websocket.Accept(w, r, opts)
	if err != nil {
		return nil, errors.ErrBadRequest.Wrap(err, "websocket upgrade failed")
	}
	netConn := websocket.NetConn(context.Background(), conn, websocket.MessageBinary)
	mux, err := yamux.Client(netConn, yamuxConfig(), nil)
	if err != nil {
		_ = conn.Close(websocket.StatusInternalError, "")
		return nil, err
	}
	return wrapSession(mux, conn), nil
}

// Dial initiates an RFC 6455 WebSocket handshake; ctx bounds the handshake, and the caller closes the successful connection.
// headers apply only to this handshake; redirects are not followed and credentials are not forwarded to other hosts.
func Dial(ctx context.Context, address string, headers http.Header) (*Session, error) {
	return DialClient(ctx, &http.Client{
		Transport:     &http.Transport{MaxResponseHeaderBytes: 64 << 10},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}, address, headers)
}

// DialClient uses the supplied client's transport for the WebSocket handshake.
// The caller owns the client; redirects are never followed.
func DialClient(ctx context.Context, client *http.Client, address string, headers http.Header) (*Session, error) {
	u, err := url.Parse(address)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return nil, errors.ErrInvalidArgument.New("A valid HTTP(S) tunnel URL is required.")
	}
	if u.Scheme == "https" {
		u.Scheme = "wss"
	} else {
		u.Scheme = "ws"
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	copied := *client
	copied.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	conn, resp, err := websocket.Dial(ctx, u.String(), &websocket.DialOptions{HTTPHeader: headers, HTTPClient: &copied})
	if err != nil {
		upstream := errors.ErrUpstream.Wrap(err, "morning refused the websocket upgrade.")
		if resp != nil && resp.StatusCode != http.StatusSwitchingProtocols {
			return nil, &HandshakeError{StatusCode: resp.StatusCode, cause: upstream}
		}
		return nil, upstream
	}
	netConn := websocket.NetConn(context.Background(), conn, websocket.MessageBinary)
	mux, err := yamux.Server(netConn, yamuxConfig(), nil)
	if err != nil {
		_ = conn.Close(websocket.StatusInternalError, "")
		return nil, err
	}
	return wrapSession(mux, conn), nil
}

// DialReverseClient dials a WebSocket yamux endpoint and attaches as the yamux client (opening HTTP streams to the remote yamux server).
// Used by black-box conformance tools (morning channel check --transport yamux <url>) to probe a specific yamux endpoint.
func DialReverseClient(ctx context.Context, address string, headers http.Header) (*Session, error) {
	u, err := url.Parse(address)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "ws" && u.Scheme != "wss") || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return nil, errors.ErrInvalidArgument.New("A valid WebSocket or HTTP(S) tunnel URL is required.")
	}
	switch u.Scheme {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	}
	dialCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	httpClient := &http.Client{
		Transport:     &http.Transport{MaxResponseHeaderBytes: 64 << 10},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	conn, resp, err := websocket.Dial(dialCtx, u.String(), &websocket.DialOptions{
		HTTPHeader:   headers,
		HTTPClient:   httpClient,
		Subprotocols: []string{SubprotocolYamux},
	})
	if err != nil {
		upstream := errors.ErrUpstream.Wrap(err, "remote endpoint refused the websocket upgrade.")
		if resp != nil && resp.StatusCode != http.StatusSwitchingProtocols {
			return nil, &HandshakeError{StatusCode: resp.StatusCode, cause: upstream}
		}
		return nil, upstream
	}
	netConn := websocket.NetConn(context.Background(), conn, websocket.MessageBinary)
	mux, err := yamux.Client(netConn, yamuxConfig(), nil)
	if err != nil {
		_ = conn.Close(websocket.StatusInternalError, "")
		return nil, err
	}
	return wrapSession(mux, conn), nil
}

// Serve handles incoming streams with a caller-configured HTTP Server with timeouts; the caller retains closing ownership.
func (s *Session) Serve(server *http.Server) error { return server.Serve(s.mux) }

// Transport opens streams on demand through standard HTTP Transport, with connection reuse disabled.
// Callers own request timeouts and response Body closure; each target permits at most 32 active connections.
func (s *Session) Transport() http.RoundTripper {
	return &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			return s.mux.Open(ctx)
		},
		DisableKeepAlives:      true,
		MaxConnsPerHost:        32,
		MaxResponseHeaderBytes: 64 << 10,
	}
}
