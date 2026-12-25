package channelrpc

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	stderrors "errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type pipeCloser struct {
	closers []io.Closer
}

func (p pipeCloser) Close() error {
	for _, c := range p.closers {
		_ = c.Close()
	}
	return nil
}

func newPipeStreams() (MessageStream, MessageStream) {
	aRead, bWrite := io.Pipe()
	bRead, aWrite := io.Pipe()
	return NewStdioStream(aRead, aWrite, pipeCloser{[]io.Closer{aRead, aWrite}}),
		NewStdioStream(bRead, bWrite, pipeCloser{[]io.Closer{bRead, bWrite}})
}

func TestFramingCeilingLegal4MiBAndRejectOversized(t *testing.T) {
	t.Parallel()
	t.Run("stdio", func(t *testing.T) {
		t.Parallel()
		clientStream, serverStream := newPipeStreams()
		server := NewPeer(serverStream, PeerOptions{
			Handler: func(_ context.Context, method string, params jsontext.Value) (any, error) {
				if method == MethodToolsCall {
					return map[string]any{"size": len(params)}, nil
				}
				return map[string]any{}, nil
			},
		})
		defer server.Close()
		client := NewPeer(clientStream, PeerOptions{})
		defer client.Close()

		payload := strings.Repeat("a", MaxPayloadBytes-32)
		raw, err := client.Call(t.Context(), MethodToolsCall, map[string]any{"data": payload})
		if err != nil {
			t.Fatalf("legal 4 MiB sync.pull frame failed: %v", err)
		}
		var out map[string]int
		if err := json.Unmarshal(raw, &out); err != nil || out["size"] < MaxPayloadBytes-32 {
			t.Fatalf("unexpected response: %s %v", string(raw), err)
		}

		oversized := strings.Repeat("b", MaxMessageBytes+16)
		if _, err := client.Call(t.Context(), MethodToolsCall, map[string]any{"data": oversized}); !stderrors.Is(err, ErrMessageTooLarge) {
			t.Fatalf("oversized outbound error = %v, want ErrMessageTooLarge", err)
		}
	})

	t.Run("websocket_read_limit", func(t *testing.T) {
		t.Parallel()
		serverErr := make(chan error, 1)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			stream, err := AcceptWebSocket(w, r)
			if err != nil {
				serverErr <- err
				return
			}
			peer := NewPeer(stream, PeerOptions{
				Handler: func(_ context.Context, method string, params jsontext.Value) (any, error) {
					return map[string]any{"echo": len(params)}, nil
				},
			})
			<-peer.Done()
			serverErr <- peer.Err()
		}))
		defer srv.Close()

		clientStream, err := DialWebSocket(t.Context(), srv.URL, nil)
		if err != nil {
			t.Fatalf("DialWebSocket: %v", err)
		}
		client := NewPeer(clientStream, PeerOptions{})
		defer client.Close()

		legal := strings.Repeat("x", MaxPayloadBytes-32)
		raw, err := client.Call(t.Context(), MethodToolsCall, map[string]any{"payload": legal})
		if err != nil {
			t.Fatalf("4 MiB websocket message failed: %v", err)
		}
		var out map[string]int
		if err := json.Unmarshal(raw, &out); err != nil || out["echo"] < MaxPayloadBytes-32 {
			t.Fatalf("unexpected ws result: %s %v", string(raw), err)
		}
		_ = client.Close()
		<-serverErr
	})
}

func TestNonBlockingDemuxOverflowCancelsOnlySlowStream(t *testing.T) {
	t.Parallel()
	clientStream, serverStream := newPipeStreams()
	cancelled := make(chan struct{}, 1)
	var server *Peer
	server = NewPeer(serverStream, PeerOptions{
		Handler: func(ctx context.Context, method string, params jsontext.Value) (any, error) {
			switch method {
			case MethodPing:
				return map[string]any{"pong": true}, nil
			case MethodToolsCall:
				var req struct {
					StreamToken string `json:"streamToken"`
				}
				_ = json.Unmarshal(params, &req)
				chunkData := jsontext.Value(`{"pad":"` + strings.Repeat("z", 512<<10) + `"}`)
				for id := 1; id <= 25; id++ {
					if err := server.NotifyStreamChunk(ctx, StreamChunkParams{
						Stream: req.StreamToken,
						ID:     id,
						Event:  "sync.contact",
						Data:   chunkData,
					}); err != nil {
						return nil, err
					}
				}
				select {
				case <-ctx.Done():
					select {
					case cancelled <- struct{}{}:
					default:
					}
					return nil, &RPCError{Code: 499, Message: "cancelled"}
				case <-time.After(4 * time.Second):
				}
				return map[string]any{"streamed": true}, nil
			}
			return map[string]any{}, nil
		},
	})
	defer server.Close()

	client := NewPeer(clientStream, PeerOptions{})
	defer client.Close()

	stream, err := client.CallStream(t.Context(), MethodToolsCall, "st_slow", map[string]any{"streamToken": "st_slow"})
	if err != nil {
		t.Fatalf("CallStream: %v", err)
	}
	defer stream.Close()

	select {
	case <-cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("slow stream overflow did not emit notifications/cancelled")
	}

	if err := client.Ping(t.Context()); err != nil {
		t.Fatalf("concurrent ping failed after slow stream overflow: %v", err)
	}

	if _, err := stream.Next(t.Context()); !stderrors.Is(err, ErrStreamOverflow) {
		t.Fatalf("overflowed stream Next error = %v, want ErrStreamOverflow", err)
	}
}

type recordingStream struct {
	mu      sync.Mutex
	gate    chan struct{}
	written [][]byte
	closed  chan struct{}
}

func (r *recordingStream) ReadMessage(ctx context.Context) ([]byte, error) {
	select {
	case <-r.closed:
		return nil, io.EOF
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (r *recordingStream) WriteMessage(ctx context.Context, payload []byte) error {
	select {
	case <-r.gate:
	case <-r.closed:
		return io.EOF
	case <-ctx.Done():
		return ctx.Err()
	}
	r.mu.Lock()
	r.written = append(r.written, bytes.Clone(payload))
	r.mu.Unlock()
	return nil
}

func (r *recordingStream) Close() error {
	select {
	case <-r.closed:
	default:
		close(r.closed)
	}
	return nil
}

func TestWriterPriorityControlPreemptsStreamChunks(t *testing.T) {
	t.Parallel()
	stream := &recordingStream{gate: make(chan struct{}), closed: make(chan struct{})}
	peer := NewPeer(stream, PeerOptions{})
	defer peer.Close()

	for i := 1; i <= 5; i++ {
		if err := peer.NotifyStreamChunk(t.Context(), StreamChunkParams{
			Stream: "st_1",
			ID:     i,
			Event:  "sync.contact",
			Data:   jsontext.Value(`{"n":1}`),
		}); err != nil {
			t.Fatalf("NotifyStreamChunk: %v", err)
		}
	}
	if err := peer.Notify(t.Context(), MethodPing, map[string]any{"priority": "high"}); err != nil {
		t.Fatalf("Notify: %v", err)
	}
	if err := peer.Notify(t.Context(), MethodCancelled, CancelledParams{RequestID: jsontext.Value("99"), Reason: "test"}); err != nil {
		t.Fatalf("Notify cancelled: %v", err)
	}

	close(stream.gate)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		stream.mu.Lock()
		n := len(stream.written)
		stream.mu.Unlock()
		if n >= 7 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	stream.mu.Lock()
	defer stream.mu.Unlock()
	if len(stream.written) != 7 {
		t.Fatalf("written = %d, want 7", len(stream.written))
	}
	seenCancelIndex := -1
	lastChunkIndex := -1
	for i, raw := range stream.written {
		var m Message
		_ = json.Unmarshal(raw, &m)
		if m.Method == MethodCancelled {
			seenCancelIndex = i
		}
		if m.Method == MethodStreamChunk {
			lastChunkIndex = i
		}
	}
	if seenCancelIndex < 0 || seenCancelIndex >= lastChunkIndex {
		t.Fatalf("expected high-priority control frame (%d) to preempt remaining low-priority chunks (last=%d)", seenCancelIndex, lastChunkIndex)
	}
}

func TestContextCancellationSendsNotificationsCancelled(t *testing.T) {
	t.Parallel()
	clientStream, serverStream := newPipeStreams()
	started := make(chan struct{})
	handlerCancelled := make(chan struct{})
	server := NewPeer(serverStream, PeerOptions{
		Handler: func(ctx context.Context, method string, _ jsontext.Value) (any, error) {
			if method == MethodToolsCall {
				close(started)
				<-ctx.Done()
				close(handlerCancelled)
				return nil, ctx.Err()
			}
			return map[string]any{}, nil
		},
	})
	defer server.Close()

	client := NewPeer(clientStream, PeerOptions{})
	defer client.Close()

	callCtx, cancel := context.WithCancel(t.Context())
	errCh := make(chan error, 1)
	go func() {
		_, err := client.Call(callCtx, MethodToolsCall, map[string]any{"name": "slow"})
		errCh <- err
	}()

	<-started
	cancel()
	select {
	case <-handlerCancelled:
	case <-time.After(3 * time.Second):
		t.Fatal("server handler context was not cancelled via notifications/cancelled")
	}
	if err := <-errCh; !stderrors.Is(err, context.Canceled) {
		t.Fatalf("Call error = %v, want context.Canceled", err)
	}
}

func TestStdioNonJSONStdoutProtocolViolation(t *testing.T) {
	t.Parallel()
	r, w := io.Pipe()
	defer r.Close()
	stream := NewStdioStream(r, io.Discard, r)
	peer := NewPeer(stream, PeerOptions{})
	defer peer.Close()

	_, _ = w.Write([]byte("debug: hello world\n"))
	_ = w.Close()

	select {
	case <-peer.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("peer did not terminate on non-JSON stdout line")
	}
	if !stderrors.Is(peer.Err(), ErrProtocolViolation) {
		t.Fatalf("peer.Err() = %v, want ErrProtocolViolation", peer.Err())
	}
}

func TestTinyProgressFramesTriggerPerStreamOverflow(t *testing.T) {
	t.Parallel()
	clientStream, serverStream := newPipeStreams()
	cancelled := make(chan struct{}, 1)
	var server *Peer
	server = NewPeer(serverStream, PeerOptions{
		Handler: func(ctx context.Context, method string, params jsontext.Value) (any, error) {
			switch method {
			case MethodPing:
				return map[string]any{"pong": true}, nil
			case MethodToolsCall:
				var req struct {
					StreamToken string `json:"streamToken"`
				}
				_ = json.Unmarshal(params, &req)
				for id := 1; id <= 200; id++ {
					if err := server.NotifyStreamChunk(ctx, StreamChunkParams{
						Stream: req.StreamToken,
						ID:     id,
						Event:  "progress",
						Data:   jsontext.Value(`{}`),
					}); err != nil {
						if ctx.Err() != nil {
							select {
							case cancelled <- struct{}{}:
							default:
							}
						}
						return nil, err
					}
				}
				select {
				case <-ctx.Done():
					select {
					case cancelled <- struct{}{}:
					default:
					}
					return nil, &RPCError{Code: 499, Message: "cancelled"}
				case <-time.After(4 * time.Second):
				}
				return map[string]any{"streamed": true}, nil
			}
			return map[string]any{}, nil
		},
	})
	defer server.Close()

	client := NewPeer(clientStream, PeerOptions{StreamBufferBytes: 16 << 10})
	defer client.Close()

	stream, err := client.CallStream(t.Context(), MethodToolsCall, "st_tiny", map[string]any{"streamToken": "st_tiny"})
	if err != nil {
		t.Fatalf("CallStream: %v", err)
	}
	defer stream.Close()

	select {
	case <-cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("tiny progress frames did not trigger per-stream overflow cancellation")
	}
	if err := client.Ping(t.Context()); err != nil {
		t.Fatalf("concurrent ping failed after tiny-frame overflow: %v", err)
	}
	if _, err := stream.Next(t.Context()); !stderrors.Is(err, ErrStreamOverflow) {
		t.Fatalf("Next error = %v, want ErrStreamOverflow", err)
	}
}

func TestStreamCancelWithBufferedFramesAndCongestedControlQueue(t *testing.T) {
	t.Parallel()
	t.Run("cancel_with_buffered_frames", func(t *testing.T) {
		t.Parallel()
		clientStream, serverStream := newPipeStreams()
		cancelled := make(chan struct{}, 1)
		pushed := make(chan struct{})
		var server *Peer
		server = NewPeer(serverStream, PeerOptions{
			Handler: func(ctx context.Context, method string, params jsontext.Value) (any, error) {
				if method != MethodToolsCall {
					return map[string]any{}, nil
				}
				var req struct {
					StreamToken string `json:"streamToken"`
				}
				_ = json.Unmarshal(params, &req)
				for id := 1; id <= 5; id++ {
					_ = server.NotifyStreamChunk(ctx, StreamChunkParams{
						Stream: req.StreamToken,
						ID:     id,
						Event:  "tick",
						Data:   jsontext.Value(`{"n":1}`),
					})
				}
				close(pushed)
				<-ctx.Done()
				select {
				case cancelled <- struct{}{}:
				default:
				}
				return nil, ctx.Err()
			},
		})
		defer server.Close()

		client := NewPeer(clientStream, PeerOptions{})
		defer client.Close()

		stream, err := client.CallStream(t.Context(), MethodToolsCall, "st_buf", map[string]any{"streamToken": "st_buf"})
		if err != nil {
			t.Fatalf("CallStream: %v", err)
		}
		defer stream.Close()
		<-pushed
		time.Sleep(30 * time.Millisecond)

		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := stream.Next(ctx); !stderrors.Is(err, context.Canceled) {
			t.Fatalf("Next with pre-cancelled ctx = %v, want context.Canceled", err)
		}
		select {
		case <-cancelled:
		case <-time.After(3 * time.Second):
			t.Fatal("cancelled buffered stream did not cancel server handler")
		}
	})

	t.Run("congested_control_queue_still_delivers_cancel", func(t *testing.T) {
		t.Parallel()
		stream := &recordingStream{gate: make(chan struct{}), closed: make(chan struct{})}
		peer := NewPeer(stream, PeerOptions{})
		defer peer.Close()

		for i := range 256 {
			_ = peer.Notify(t.Context(), MethodPing, map[string]any{"i": i})
		}
		peer.sendCancelAsync(jsontext.Value("77"), "congested")
		close(stream.gate)

		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			stream.mu.Lock()
			for _, raw := range stream.written {
				var m Message
				if json.Unmarshal(raw, &m) == nil && m.Method == MethodCancelled {
					stream.mu.Unlock()
					return
				}
			}
			stream.mu.Unlock()
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("notifications/cancelled was dropped under control-queue congestion")
	})

	t.Run("completed_stream_emits_no_cancel", func(t *testing.T) {
		t.Parallel()
		stream := &recordingStream{gate: make(chan struct{}), closed: make(chan struct{})}
		close(stream.gate)
		peer := NewPeer(stream, PeerOptions{})
		defer peer.Close()

		st, err := peer.CallStream(t.Context(), MethodToolsCall, "st_ok", map[string]any{"streamToken": "st_ok"})
		if err != nil {
			t.Fatalf("CallStream: %v", err)
		}
		st.MarkCompleted()
		st.Close()
		time.Sleep(30 * time.Millisecond)

		stream.mu.Lock()
		defer stream.mu.Unlock()
		for _, raw := range stream.written {
			var m Message
			if json.Unmarshal(raw, &m) == nil && m.Method == MethodCancelled {
				t.Fatalf("completed stream emitted spurious cancel: %s", string(raw))
			}
		}
	})
}

func TestInitializeRejectsIncompatibleProtocolVersion(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		result any
	}{
		{"wrong_version", map[string]any{"protocolVersion": "morning.jsonrpc.v99"}},
		{"missing_version", map[string]any{"serverInfo": map[string]any{"name": "bot"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			clientStream, serverStream := newPipeStreams()
			server := NewPeer(serverStream, PeerOptions{
				Handler: func(_ context.Context, method string, _ jsontext.Value) (any, error) {
					if method == MethodInitialize {
						return tc.result, nil
					}
					return map[string]any{}, nil
				},
			})
			defer server.Close()
			client := NewPeer(clientStream, PeerOptions{})
			defer client.Close()

			_, err := client.Initialize(t.Context(), InitializeParams{
				ProtocolVersion: Subprotocol,
				ClientInfo:      PeerInfo{Name: "test", Version: "1"},
			})
			if !stderrors.Is(err, ErrProtocolViolation) {
				t.Fatalf("Initialize error = %v, want ErrProtocolViolation", err)
			}
		})
	}
}
