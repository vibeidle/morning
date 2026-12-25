package channelrpc

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	stderrors "errors"
	"fmt"
	"io"
	"strconv"
	"sync"
	"sync/atomic"
)

const (
	// streamFrameOverheadBytes accounts for per-frame struct, slice, and envelope metadata in the 8 MiB stream buffer budget.
	streamFrameOverheadBytes = 256
)

// Handler processes inbound JSON-RPC 2.0 requests and notifications.
// Returning an *RPCError sends that exact error code and data to the peer.
type Handler func(ctx context.Context, method string, params jsontext.Value) (any, error)

// PeerOptions configures optional Peer behavior.
type PeerOptions struct {
	// Handler handles inbound requests and notifications (e.g. stdio morning/events.report).
	Handler Handler
	// StreamBufferBytes overrides the per-stream non-blocking demultiplexer ceiling; zero uses 8 MiB.
	StreamBufferBytes int
	// MaxConcurrentHandlers limits concurrent inbound handler goroutines; zero uses 32.
	MaxConcurrentHandlers int
}

// StreamEvent is one demultiplexed notification for an active streaming call.
type StreamEvent struct {
	// Chunk is populated for morning/stream.chunk and morning/stream.end notifications carrying a frame.
	Chunk StreamChunkParams
	// End marks morning/stream.end.
	End bool
}

type streamItem struct {
	ev   StreamEvent
	size int
}

// Stream is a consumer handle for an active streaming RPC call.
type Stream struct {
	peer       *Peer
	token      string
	requestKey string
	requestID  jsontext.Value
	limitBytes int

	mu            sync.Mutex
	buf           []streamItem
	bufferedBytes int
	overflowed    bool
	completed     bool
	closed        bool
	rpcDone       bool
	rpcErr        error
	notify        chan struct{}
	closedCh      chan struct{}
	closeOnce     sync.Once
	cancelOnce    sync.Once
}

type lowQueueItem struct {
	payload []byte
	written chan struct{}
}

// Peer is a bidirectional JSON-RPC 2.0 session backed by a MessageStream.
// Its read loop never blocks on slow stream consumers, and its writer prioritizes control/result frames over stream chunks.
type Peer struct {
	stream            MessageStream
	handler           Handler
	streamBufferBytes int
	handlerSem        chan struct{}

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}

	nextID atomic.Int64

	highQueue   chan []byte
	lowQueue    chan lowQueueItem
	cancelWake  chan struct{}
	cancelQueue [][]byte

	mu        sync.Mutex
	closed    bool
	closeErr  error
	pending   map[string]chan callResponse
	streams   map[string]*Stream
	inFlight  map[string]context.CancelFunc
	closeOnce sync.Once
	wg        sync.WaitGroup
}

type callResponse struct {
	result jsontext.Value
	err    *RPCError
}

// NewPeer starts read and priority-write loops over stream. Call Close to stop and release resources.
func NewPeer(stream MessageStream, opts PeerOptions) *Peer {
	bufLimit := opts.StreamBufferBytes
	if bufLimit <= 0 {
		bufLimit = StreamBufferBytes
	}
	maxHandlers := opts.MaxConcurrentHandlers
	if maxHandlers <= 0 {
		maxHandlers = 32
	}
	ctx, cancel := context.WithCancel(context.Background())
	p := &Peer{
		stream:            stream,
		handler:           opts.Handler,
		streamBufferBytes: bufLimit,
		handlerSem:        make(chan struct{}, maxHandlers),
		ctx:               ctx,
		cancel:            cancel,
		done:              make(chan struct{}),
		highQueue:         make(chan []byte, 256),
		lowQueue:          make(chan lowQueueItem, 256),
		cancelWake:        make(chan struct{}, 1),
		pending:           make(map[string]chan callResponse),
		streams:           make(map[string]*Stream),
		inFlight:          make(map[string]context.CancelFunc),
	}
	p.wg.Go(p.writeLoop)
	p.wg.Go(p.readLoop)
	return p
}

// Done becomes closed when the peer terminates.
func (p *Peer) Done() <-chan struct{} { return p.done }

// IsClosed reports whether the peer has closed.
func (p *Peer) IsClosed() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closed
}

// Err returns the terminal transport or protocol error that closed the peer, if any.
func (p *Peer) Err() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closeErr
}

// Close closes the peer and its underlying stream and waits for internal loops to exit.
func (p *Peer) Close() error {
	p.fail(nil)
	p.wg.Wait()
	return nil
}

func (p *Peer) fail(err error) {
	p.closeOnce.Do(func() {
		p.mu.Lock()
		p.closed = true
		if err != nil && !stderrors.Is(err, io.EOF) {
			p.closeErr = err
		}
		streams := make([]*Stream, 0, len(p.streams))
		for _, s := range p.streams {
			streams = append(streams, s)
		}
		for _, cancel := range p.inFlight {
			cancel()
		}
		p.mu.Unlock()
		p.cancel()
		_ = p.stream.Close()
		close(p.done)
		for _, s := range streams {
			s.closeWithError(p.terminalError())
		}
	})
}

func (p *Peer) terminalError() error {
	p.mu.Lock()
	err := p.closeErr
	p.mu.Unlock()
	if err != nil {
		return err
	}
	return ErrClosed
}

// Initialize performs the JSON-RPC 2.0 initialize handshake and validates the negotiated protocolVersion.
func (p *Peer) Initialize(ctx context.Context, params InitializeParams) (InitializeResult, error) {
	var result InitializeResult
	raw, err := p.Call(ctx, MethodInitialize, params)
	if err != nil {
		return result, err
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return result, fmt.Errorf("%w: initialize result must be a JSON object", ErrProtocolViolation)
	}
	if unmarshalErr := json.Unmarshal(trimmed, &result); unmarshalErr != nil {
		return result, fmt.Errorf("%w: invalid initialize result", ErrProtocolViolation)
	}
	if result.ProtocolVersion != Subprotocol {
		return result, fmt.Errorf("%w: incompatible protocolVersion %q (want %q)", ErrProtocolViolation, result.ProtocolVersion, Subprotocol)
	}
	return result, nil
}

// Ping verifies peer responsiveness using the MCP-aligned ping method.
func (p *Peer) Ping(ctx context.Context) error {
	_, err := p.Call(ctx, MethodPing, map[string]any{})
	return err
}

// Call invokes a JSON-RPC 2.0 method and waits for its response.
// Cancelling ctx sends notifications/cancelled with the original requestId.
func (p *Peer) Call(ctx context.Context, method string, params any) (jsontext.Value, error) {
	id, idKey, payload, err := p.marshalRequest(method, params)
	if err != nil {
		return nil, err
	}
	respCh := make(chan callResponse, 1)
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, p.terminalError()
	}
	p.pending[idKey] = respCh
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		delete(p.pending, idKey)
		p.mu.Unlock()
	}()
	if err := p.enqueueHigh(ctx, payload); err != nil {
		return nil, err
	}
	select {
	case resp := <-respCh:
		if resp.err != nil {
			return nil, resp.err
		}
		return resp.result, nil
	case <-p.done:
		return nil, p.terminalError()
	case <-ctx.Done():
		p.sendCancelAsync(id, ctx.Err().Error())
		return nil, ctx.Err()
	}
}

// CallStream starts a streaming JSON-RPC 2.0 call registered under streamToken.
// The caller must call stream.Close when done to release demultiplexer state.
func (p *Peer) CallStream(ctx context.Context, method string, streamToken string, params any) (*Stream, error) {
	id, idKey, payload, err := p.marshalRequest(method, params)
	if err != nil {
		return nil, err
	}
	respCh := make(chan callResponse, 1)
	stream := &Stream{
		peer:       p,
		token:      streamToken,
		requestKey: idKey,
		requestID:  id,
		limitBytes: p.streamBufferBytes,
		notify:     make(chan struct{}, 1),
		closedCh:   make(chan struct{}),
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, p.terminalError()
	}
	p.pending[idKey] = respCh
	p.streams[streamToken] = stream
	p.mu.Unlock()
	if err := p.enqueueHigh(ctx, payload); err != nil {
		p.removeStream(streamToken, idKey)
		return nil, err
	}
	p.wg.Go(func() {
		select {
		case resp := <-respCh:
			if resp.err != nil {
				stream.finishRPC(resp.err)
			} else {
				stream.finishRPC(nil)
			}
		case <-stream.closedCh:
		case <-p.done:
			stream.closeWithError(p.terminalError())
		}
	})
	return stream, nil
}

// Notify sends a high-priority JSON-RPC 2.0 notification.
func (p *Peer) Notify(ctx context.Context, method string, params any) error {
	return p.notifyWithPriority(ctx, method, params, true)
}

// NotifyStreamChunk sends a low-priority morning/stream.chunk notification.
// Control messages and RPC responses always preempt queued stream chunks.
func (p *Peer) NotifyStreamChunk(ctx context.Context, params StreamChunkParams) error {
	return p.notifyWithPriority(ctx, MethodStreamChunk, params, false)
}

// NotifyStreamEnd queues morning/stream.end behind prior chunks on the low-priority queue and waits until it is written,
// preserving per-stream frame order while still allowing high-priority control/RPC frames to preempt stream traffic.
func (p *Peer) NotifyStreamEnd(ctx context.Context, params StreamChunkParams) error {
	rawParams, err := json.Marshal(params)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(Message{
		JSONRPC: "2.0",
		Method:  MethodStreamEnd,
		Params:  rawParams,
	})
	if err != nil {
		return err
	}
	if len(payload) > MaxMessageBytes {
		return fmt.Errorf("%w: %d bytes", ErrMessageTooLarge, len(payload))
	}
	written := make(chan struct{})
	if err := p.enqueueLow(ctx, lowQueueItem{payload: payload, written: written}); err != nil {
		return err
	}
	select {
	case <-written:
		return nil
	case <-p.done:
		return p.terminalError()
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *Peer) notifyWithPriority(ctx context.Context, method string, params any, high bool) error {
	var rawParams jsontext.Value
	if params != nil {
		encoded, err := json.Marshal(params)
		if err != nil {
			return err
		}
		rawParams = encoded
	}
	payload, err := json.Marshal(Message{
		JSONRPC: "2.0",
		Method:  method,
		Params:  rawParams,
	})
	if err != nil {
		return err
	}
	if len(payload) > MaxMessageBytes {
		return fmt.Errorf("%w: %d bytes", ErrMessageTooLarge, len(payload))
	}
	if high {
		return p.enqueueHigh(ctx, payload)
	}
	return p.enqueueLow(ctx, lowQueueItem{payload: payload})
}

func (p *Peer) marshalRequest(method string, params any) (jsontext.Value, string, []byte, error) {
	num := p.nextID.Add(1)
	idText := strconv.FormatInt(num, 10)
	id := jsontext.Value(idText)
	var rawParams jsontext.Value
	if params != nil {
		encoded, err := json.Marshal(params)
		if err != nil {
			return nil, "", nil, err
		}
		rawParams = encoded
	}
	payload, err := json.Marshal(Message{
		JSONRPC: "2.0",
		ID:      id,
		Method:  method,
		Params:  rawParams,
	})
	if err != nil {
		return nil, "", nil, err
	}
	if len(payload) > MaxMessageBytes {
		return nil, "", nil, fmt.Errorf("%w: %d bytes", ErrMessageTooLarge, len(payload))
	}
	return id, idText, payload, nil
}

func (p *Peer) enqueueHigh(ctx context.Context, payload []byte) error {
	select {
	case p.highQueue <- payload:
		return nil
	case <-p.done:
		return p.terminalError()
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *Peer) enqueueLow(ctx context.Context, item lowQueueItem) error {
	select {
	case p.lowQueue <- item:
		return nil
	case <-p.done:
		return p.terminalError()
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *Peer) sendCancelAsync(requestID jsontext.Value, reason string) {
	payload, err := json.Marshal(Message{
		JSONRPC: "2.0",
		Method:  MethodCancelled,
		Params:  mustMarshalParams(CancelledParams{RequestID: requestID, Reason: reason}),
	})
	if err != nil || len(payload) > MaxMessageBytes {
		return
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.cancelQueue = append(p.cancelQueue, payload)
	p.mu.Unlock()
	select {
	case p.cancelWake <- struct{}{}:
	default:
	}
}

func (p *Peer) popCancel() ([]byte, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.cancelQueue) == 0 {
		return nil, false
	}
	payload := p.cancelQueue[0]
	p.cancelQueue[0] = nil
	p.cancelQueue = p.cancelQueue[1:]
	if len(p.cancelQueue) == 0 {
		p.cancelQueue = nil
	}
	return payload, true
}

func mustMarshalParams(v any) jsontext.Value {
	raw, _ := json.Marshal(v)
	return raw
}

func (p *Peer) writeLoop() {
	for {
		if payload, ok := p.popCancel(); ok {
			if err := p.stream.WriteMessage(p.ctx, payload); err != nil {
				p.fail(err)
				return
			}
			continue
		}
		select {
		case <-p.done:
			return
		case payload := <-p.highQueue:
			if err := p.stream.WriteMessage(p.ctx, payload); err != nil {
				p.fail(err)
				return
			}
			continue
		default:
		}
		select {
		case <-p.done:
			return
		case <-p.cancelWake:
		case payload := <-p.highQueue:
			if err := p.stream.WriteMessage(p.ctx, payload); err != nil {
				p.fail(err)
				return
			}
		case item := <-p.lowQueue:
			if err := p.stream.WriteMessage(p.ctx, item.payload); err != nil {
				p.fail(err)
				return
			}
			if item.written != nil {
				close(item.written)
			}
		}
	}
}

func (p *Peer) readLoop() {
	for {
		raw, err := p.stream.ReadMessage(p.ctx)
		if err != nil {
			p.fail(err)
			return
		}
		var msg Message
		if err := json.Unmarshal(raw, &msg); err != nil || msg.JSONRPC != "2.0" {
			p.fail(fmt.Errorf("%w: invalid JSON-RPC 2.0 envelope", ErrProtocolViolation))
			return
		}
		if msg.Method == "" {
			p.handleResponse(msg)
			continue
		}
		switch msg.Method {
		case MethodStreamChunk:
			p.handleStreamNotification(msg.Params, false, len(raw))
		case MethodStreamEnd:
			p.handleStreamNotification(msg.Params, true, len(raw))
		case MethodCancelled:
			p.handleCancellation(msg.Params)
		default:
			p.dispatchInbound(msg)
		}
	}
}

func (p *Peer) handleResponse(msg Message) {
	key, ok := canonicalID(msg.ID)
	if !ok {
		return
	}
	p.mu.Lock()
	ch := p.pending[key]
	delete(p.pending, key)
	p.mu.Unlock()
	if ch == nil {
		return
	}
	select {
	case ch <- callResponse{result: msg.Result, err: msg.Error}:
	default:
	}
}

func (p *Peer) handleStreamNotification(rawParams jsontext.Value, isEnd bool, wireSize int) {
	var params StreamChunkParams
	if err := json.Unmarshal(rawParams, &params); err != nil || params.Stream == "" {
		return
	}
	p.mu.Lock()
	stream := p.streams[params.Stream]
	p.mu.Unlock()
	if stream == nil {
		return
	}
	fieldBytes := len(params.Data) + len(params.Event) + len(params.Stream)
	cost := max(wireSize, fieldBytes) + streamFrameOverheadBytes
	overflowed := stream.push(StreamEvent{Chunk: params, End: isEnd}, cost)
	if overflowed {
		stream.cancelRemote("stream buffer overflow")
	}
}

func (p *Peer) handleCancellation(rawParams jsontext.Value) {
	var params CancelledParams
	if err := json.Unmarshal(rawParams, &params); err != nil {
		return
	}
	key, ok := canonicalID(params.RequestID)
	if !ok {
		return
	}
	p.mu.Lock()
	cancel := p.inFlight[key]
	p.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (p *Peer) dispatchInbound(msg Message) {
	idKey, hasID := canonicalID(msg.ID)
	if msg.Method == MethodPing && hasID && p.handler == nil {
		p.writeResponseAsync(msg.ID, map[string]any{}, nil)
		return
	}
	select {
	case p.handlerSem <- struct{}{}:
	default:
		if hasID {
			p.writeResponseAsync(msg.ID, nil, &RPCError{Code: 429, Message: "Too many concurrent requests."})
		}
		return
	}
	reqCtx, cancel := context.WithCancel(p.ctx)
	if hasID {
		p.mu.Lock()
		p.inFlight[idKey] = cancel
		p.mu.Unlock()
	}
	p.wg.Go(func() {
		defer func() { <-p.handlerSem }()
		defer cancel()
		if hasID {
			defer func() {
				p.mu.Lock()
				delete(p.inFlight, idKey)
				p.mu.Unlock()
			}()
		}
		if msg.Method == MethodPing && p.handler == nil {
			if hasID {
				p.writeResponse(reqCtx, msg.ID, map[string]any{}, nil)
			}
			return
		}
		if p.handler == nil {
			if hasID {
				p.writeResponse(reqCtx, msg.ID, nil, &RPCError{Code: CodeMethodNotFound, Message: "Method not found."})
			}
			return
		}
		result, err := p.handler(reqCtx, msg.Method, msg.Params)
		if !hasID {
			return
		}
		if err != nil {
			if rpcErr, ok := stderrors.AsType[*RPCError](err); ok {
				p.writeResponse(reqCtx, msg.ID, nil, rpcErr)
				return
			}
			p.writeResponse(reqCtx, msg.ID, nil, &RPCError{Code: CodeInternalError, Message: err.Error()})
			return
		}
		p.writeResponse(reqCtx, msg.ID, result, nil)
	})
}

func (p *Peer) writeResponseAsync(id jsontext.Value, result any, rpcErr *RPCError) {
	payload, err := marshalResponse(id, result, rpcErr)
	if err != nil {
		return
	}
	select {
	case p.highQueue <- payload:
	case <-p.done:
	default:
	}
}

func (p *Peer) writeResponse(ctx context.Context, id jsontext.Value, result any, rpcErr *RPCError) {
	payload, err := marshalResponse(id, result, rpcErr)
	if err != nil {
		payload, _ = marshalResponse(id, nil, &RPCError{Code: CodeInternalError, Message: "Response exceeds maximum message size."})
	}
	if len(payload) > 0 {
		_ = p.enqueueHigh(ctx, payload)
	}
}

func marshalResponse(id jsontext.Value, result any, rpcErr *RPCError) ([]byte, error) {
	msg := Message{JSONRPC: "2.0", ID: id}
	if rpcErr != nil {
		msg.Error = rpcErr
	} else {
		if result == nil {
			msg.Result = jsontext.Value("{}")
		} else {
			raw, err := json.Marshal(result)
			if err != nil {
				return nil, err
			}
			msg.Result = raw
		}
	}
	payload, err := json.Marshal(msg)
	if err != nil {
		return nil, err
	}
	if len(payload) > MaxMessageBytes {
		return nil, fmt.Errorf("%w: %d bytes", ErrMessageTooLarge, len(payload))
	}
	return payload, nil
}

func canonicalID(raw jsontext.Value) (string, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", false
	}
	cp := jsontext.Value(bytes.Clone(trimmed))
	if err := cp.Compact(); err != nil {
		return "", false
	}
	return string(cp), true
}

func (p *Peer) removeStream(token, reqKey string) {
	p.mu.Lock()
	delete(p.streams, token)
	delete(p.pending, reqKey)
	p.mu.Unlock()
}

func (s *Stream) push(ev StreamEvent, size int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.overflowed {
		return false
	}
	if size < 1 {
		size = 1
	}
	if s.bufferedBytes+size > s.limitBytes {
		s.overflowed = true
		s.buf = nil
		s.bufferedBytes = 0
		s.signalLocked()
		return true
	}
	s.buf = append(s.buf, streamItem{ev: ev, size: size})
	s.bufferedBytes += size
	s.signalLocked()
	return false
}

func (s *Stream) finishRPC(err error) {
	s.mu.Lock()
	s.rpcDone = true
	if err != nil && s.rpcErr == nil {
		s.rpcErr = err
	}
	s.signalLocked()
	s.mu.Unlock()
}

func (s *Stream) closeWithError(err error) {
	s.mu.Lock()
	s.closed = true
	if err != nil && s.rpcErr == nil {
		s.rpcErr = err
	}
	s.signalLocked()
	s.mu.Unlock()
}

func (s *Stream) signalLocked() {
	select {
	case s.notify <- struct{}{}:
	default:
	}
}

func (s *Stream) cancelRemote(reason string) {
	s.cancelOnce.Do(func() {
		s.peer.sendCancelAsync(s.requestID, reason)
	})
}

// MarkCompleted records that the stream reached a clean terminal frame so Close will not emit a cancellation.
func (s *Stream) MarkCompleted() {
	s.mu.Lock()
	s.completed = true
	s.mu.Unlock()
}

// Next returns the next demultiplexed StreamEvent, io.EOF when the stream finishes cleanly,
// ErrStreamOverflow when the 8 MiB per-stream buffer was exceeded, or an RPC/context error.
func (s *Stream) Next(ctx context.Context) (StreamEvent, error) {
	for {
		if err := ctx.Err(); err != nil {
			s.cancelRemote(err.Error())
			return StreamEvent{}, err
		}
		s.mu.Lock()
		if s.overflowed {
			s.mu.Unlock()
			return StreamEvent{}, ErrStreamOverflow
		}
		if len(s.buf) > 0 {
			item := s.buf[0]
			s.buf[0] = streamItem{}
			s.buf = s.buf[1:]
			s.bufferedBytes -= item.size
			if s.bufferedBytes < 0 {
				s.bufferedBytes = 0
			}
			s.mu.Unlock()
			return item.ev, nil
		}
		if s.rpcErr != nil {
			err := s.rpcErr
			s.mu.Unlock()
			return StreamEvent{}, err
		}
		if s.rpcDone || s.closed {
			s.completed = true
			s.mu.Unlock()
			return StreamEvent{}, io.EOF
		}
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			s.cancelRemote(ctx.Err().Error())
			return StreamEvent{}, ctx.Err()
		case <-s.notify:
		}
	}
}

// Close removes the stream from the peer's demultiplexer without affecting other concurrent RPC calls.
// Closing an unfinished stream notifies the peer via notifications/cancelled; completed streams emit no cancel.
func (s *Stream) Close() {
	s.mu.Lock()
	shouldCancel := !s.completed && !s.overflowed && !s.rpcDone
	s.closed = true
	s.buf = nil
	s.bufferedBytes = 0
	s.signalLocked()
	s.mu.Unlock()
	if shouldCancel {
		s.cancelRemote("stream closed")
	}
	s.closeOnce.Do(func() { close(s.closedCh) })
	s.peer.removeStream(s.token, s.requestKey)
}
