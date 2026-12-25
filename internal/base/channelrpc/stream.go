package channelrpc

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json/jsontext"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/vibeidle/morning/pkg/errors"
)

// MessageStream sends and receives atomic JSON-RPC 2.0 messages bounded by MaxMessageBytes.
type MessageStream interface {
	ReadMessage(ctx context.Context) ([]byte, error)
	WriteMessage(ctx context.Context, payload []byte) error
	Close() error
}

// WebSocketStream wraps a *websocket.Conn as a MessageStream using RFC 6455 text frames.
// It explicitly sets the read limit to MaxMessageBytes (4 MiB + 64 KiB).
type WebSocketStream struct {
	conn      *websocket.Conn
	closeOnce sync.Once
}

// NewWebSocketStream configures conn with the mandatory 4 MiB + 64 KiB read limit and wraps it.
func NewWebSocketStream(conn *websocket.Conn) *WebSocketStream {
	conn.SetReadLimit(MaxMessageBytes)
	return &WebSocketStream{conn: conn}
}

// AcceptWebSocket upgrades an HTTP request using Sec-WebSocket-Protocol: morning.jsonrpc.v1.
func AcceptWebSocket(w http.ResponseWriter, r *http.Request) (*WebSocketStream, error) {
	if _, ok := w.(http.Hijacker); !ok {
		return nil, errors.ErrUnavailable.New("HTTP transport does not support protocol upgrade.")
	}
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		InsecureSkipVerify: true,
		Subprotocols:       []string{Subprotocol},
	})
	if err != nil {
		return nil, errors.ErrBadRequest.Wrap(err, "websocket upgrade failed")
	}
	if conn.Subprotocol() != Subprotocol {
		_ = conn.Close(websocket.StatusProtocolError, "missing subprotocol")
		return nil, errors.ErrInvalidArgument.New("WebSocket subprotocol morning.jsonrpc.v1 is required.")
	}
	return NewWebSocketStream(conn), nil
}

// DialWebSocket dials a WebSocket URL requesting Sec-WebSocket-Protocol: morning.jsonrpc.v1.
func DialWebSocket(ctx context.Context, address string, headers http.Header) (*WebSocketStream, error) {
	return DialWebSocketClient(ctx, &http.Client{
		Transport:     &http.Transport{MaxResponseHeaderBytes: 64 << 10},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}, address, headers)
}

// DialWebSocketClient dials a WebSocket URL using the provided HTTP client and morning.jsonrpc.v1 subprotocol.
func DialWebSocketClient(ctx context.Context, client *http.Client, address string, headers http.Header) (*WebSocketStream, error) {
	u, err := url.Parse(address)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "ws" && u.Scheme != "wss") || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return nil, errors.ErrInvalidArgument.New("A valid WebSocket or HTTP(S) URL is required.")
	}
	switch u.Scheme {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	}
	dialCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	copied := *client
	copied.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	conn, _, err := websocket.Dial(dialCtx, u.String(), &websocket.DialOptions{
		HTTPHeader:   headers,
		HTTPClient:   &copied,
		Subprotocols: []string{Subprotocol},
	})
	if err != nil {
		return nil, errors.ErrUpstream.Wrap(err, "WebSocket handshake failed.")
	}
	if conn.Subprotocol() != Subprotocol {
		_ = conn.Close(websocket.StatusProtocolError, "subprotocol mismatch")
		return nil, errors.ErrUpstream.New("Server did not negotiate morning.jsonrpc.v1.")
	}
	return NewWebSocketStream(conn), nil
}

// ReadMessage reads one text frame bounded by MaxMessageBytes.
func (s *WebSocketStream) ReadMessage(ctx context.Context) ([]byte, error) {
	typ, data, err := s.conn.Read(ctx)
	if err != nil {
		if websocket.CloseStatus(err) == websocket.StatusMessageTooBig {
			return nil, fmt.Errorf("%w: websocket frame too big", ErrMessageTooLarge)
		}
		return nil, err
	}
	if typ != websocket.MessageText {
		return nil, fmt.Errorf("%w: expected text websocket frame", ErrProtocolViolation)
	}
	if len(data) > MaxMessageBytes {
		return nil, fmt.Errorf("%w: %d bytes", ErrMessageTooLarge, len(data))
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' || !jsontext.Value(trimmed).IsValid() {
		return nil, fmt.Errorf("%w: invalid JSON object frame", ErrProtocolViolation)
	}
	return trimmed, nil
}

// WriteMessage writes one text frame bounded by MaxMessageBytes.
func (s *WebSocketStream) WriteMessage(ctx context.Context, payload []byte) error {
	if len(payload) > MaxMessageBytes {
		return fmt.Errorf("%w: %d bytes", ErrMessageTooLarge, len(payload))
	}
	return s.conn.Write(ctx, websocket.MessageText, payload)
}

// Close closes the underlying WebSocket connection once.
func (s *WebSocketStream) Close() error {
	var err error
	s.closeOnce.Do(func() {
		err = s.conn.Close(websocket.StatusNormalClosure, "")
	})
	return err
}

// StdioStream implements MessageStream over NDJSON stdin/stdout pipes.
// Any non-JSON line on the reader immediately fails with ErrProtocolViolation.
type StdioStream struct {
	reader    *bufio.Reader
	writer    io.Writer
	closer    io.Closer
	closeOnce sync.Once
	writeMu   sync.Mutex
}

// NewStdioStream wraps an NDJSON reader and writer with an optional closer.
func NewStdioStream(r io.Reader, w io.Writer, closer io.Closer) *StdioStream {
	return &StdioStream{
		reader: bufio.NewReaderSize(r, 64<<10),
		writer: w,
		closer: closer,
	}
}

// ReadMessage reads one newline-delimited JSON object bounded by MaxMessageBytes.
// Any non-JSON line returns ErrProtocolViolation; any line over MaxMessageBytes returns ErrMessageTooLarge.
func (s *StdioStream) ReadMessage(ctx context.Context) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var line []byte
	for {
		fragment, err := s.reader.ReadSlice('\n')
		line = append(line, fragment...)
		if len(line) > MaxMessageBytes+2 {
			return nil, fmt.Errorf("%w: stdio line exceeds %d bytes", ErrMessageTooLarge, MaxMessageBytes)
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		if err != nil {
			if err == io.EOF && len(line) == 0 {
				return nil, io.EOF
			}
			if err != io.EOF {
				return nil, err
			}
		}
		break
	}
	line = bytes.TrimSuffix(line, []byte{'\n'})
	line = bytes.TrimSuffix(line, []byte{'\r'})
	if len(line) > MaxMessageBytes {
		return nil, fmt.Errorf("%w: %d bytes", ErrMessageTooLarge, len(line))
	}
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 || trimmed[0] != '{' || !jsontext.Value(trimmed).IsValid() {
		return nil, fmt.Errorf("%w: non-JSON output on stdout", ErrProtocolViolation)
	}
	return trimmed, nil
}

// WriteMessage writes one compact NDJSON line and flushes when supported.
func (s *StdioStream) WriteMessage(ctx context.Context, payload []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	raw := jsontext.Value(bytes.Clone(payload))
	if err := raw.Compact(); err != nil {
		return fmt.Errorf("%w: invalid outbound JSON", ErrProtocolViolation)
	}
	if len(raw) > MaxMessageBytes {
		return fmt.Errorf("%w: %d bytes", ErrMessageTooLarge, len(raw))
	}
	frame := make([]byte, len(raw)+1)
	copy(frame, raw)
	frame[len(raw)] = '\n'
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if _, err := s.writer.Write(frame); err != nil {
		return err
	}
	if flusher, ok := s.writer.(interface{ Flush() error }); ok {
		return flusher.Flush()
	}
	return nil
}

// Close closes the underlying stdio pipes once.
func (s *StdioStream) Close() error {
	var err error
	s.closeOnce.Do(func() {
		if s.closer != nil {
			err = s.closer.Close()
		}
	})
	return err
}
