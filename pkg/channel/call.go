package channel

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	channelhttp "github.com/vibeidle/morning/pkg/channel/http"
	"github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// Call holds one downstream request and its sole response writer.
type Call struct {
	// CallID is the call identifier assigned by morning.
	CallID string `json:"callID"`
	// Name is the registered tool name.
	Name string `json:"name"`
	// Arguments is a JSON object already validated against the declared schema.
	Arguments jsontext.Value `json:"arguments"`
	// Stream determines whether JSON or SSE must be returned.
	Stream bool `json:"stream"`
	// Request provides the original request and its cancellation context.
	Request *http.Request `json:"-"`
	writer  http.ResponseWriter
	written bool
	sse     *SSEWriter
}

// JSON writes one object result for a non-streaming call.
func (call *Call) JSON(data any) error {
	if call.Stream || call.written {
		return errors.ErrInvalidArgument.New("JSON is not available for this call.")
	}
	raw, err := json.Marshal(data)
	if err != nil || !object(raw) {
		return errors.ErrInvalidArgument.New("Tool result must be an object.")
	}
	envelope, err := json.Marshal(channelhttp.Response{Code: channelhttp.CodeOK, Data: jsontext.Value(raw)})
	if err != nil || len(envelope) > MaxPageBytes {
		return errors.ErrInvalidArgument.New("Tool response exceeds 4 MiB.")
	}
	call.written = true
	channelhttp.WriteRaw(call.writer, call.Request, http.StatusOK, envelope)
	return nil
}

// Fail returns an error and any known partial result; once streaming starts, it writes an error frame instead.
func (call *Call) Fail(err error, data any) error {
	if err == nil {
		return errors.ErrInvalidArgument
	}
	if data != nil {
		raw, marshalErr := json.Marshal(data)
		if marshalErr != nil || !object(raw) {
			return errors.ErrInvalidArgument.New("Partial result must be an object.")
		}
	}
	if call.sse != nil {
		return call.sse.Error(err, data)
	}
	if call.written {
		return errors.ErrConflict
	}
	_, response := toolError(err, data)
	if raw, marshalErr := json.Marshal(response); marshalErr != nil || len(raw) > 4<<20 {
		return errors.ErrInvalidArgument.New("Tool response exceeds 4 MiB.")
	}
	call.written = true
	writeToolError(call.writer, call.Request, err, data)
	return nil
}

// Sent is a convenience method for message.send handlers.
// It writes a JSON result for non-streaming calls, or a sent frame immediately followed by a done frame for streaming calls (suitable for IM Channels).
func (call *Call) Sent(result model.SendResult) error {
	if !call.Stream {
		return call.JSON(result)
	}
	stream, err := call.SSE()
	if err != nil {
		return err
	}
	defer stream.Close()
	if err := stream.Event("sent", result); err != nil {
		return err
	}
	return stream.Done(struct{}{})
}

// SentStream is a convenience method for message.send handlers on Agent Channels that support reply streams.
// For non-streaming calls it writes a JSON result and returns nil; for streaming calls it writes a sent frame and returns an SSEWriter for subsequent reply segment frames.
// The caller must call SSEWriter.Close after writing all frames.
func (call *Call) SentStream(result model.SendResult) (*SSEWriter, error) {
	if !call.Stream {
		return nil, call.JSON(result)
	}
	stream, err := call.SSE()
	if err != nil {
		return nil, err
	}
	if err := stream.Event("sent", result); err != nil {
		stream.Close()
		return nil, err
	}
	return stream, nil
}

// SSE sends a ping immediately when opening the stream and every 15 seconds until the handler finishes.
func (call *Call) SSE() (*SSEWriter, error) {
	if !call.Stream || call.written {
		return nil, errors.ErrInvalidArgument.New("SSE is not available for this call.")
	}
	call.written = true
	call.writer.Header().Set("Content-Type", "text/event-stream")
	call.writer.Header().Set("Cache-Control", "no-cache")
	stream := &SSEWriter{writer: call.writer, stop: make(chan struct{}), exited: make(chan struct{})}
	call.sse = stream
	if err := stream.ping(); err != nil {
		close(stream.exited)
		return nil, err
	}
	go func() {
		defer close(stream.exited)
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-stream.stop:
				return
			case <-call.Request.Context().Done():
				return
			case <-ticker.C:
				if stream.ping() != nil {
					return
				}
			}
		}
	}()
	return stream, nil
}

// SSEWriter serializes frames and pings and stops writing after termination.
type SSEWriter struct {
	mu       sync.Mutex
	writer   http.ResponseWriter
	sequence int
	terminal bool
	stop     chan struct{}
	exited   chan struct{}
	once     sync.Once
}

func (stream *SSEWriter) ping() error {
	stream.mu.Lock()
	defer stream.mu.Unlock()
	if stream.terminal {
		return nil
	}
	if _, err := fmt.Fprint(stream.writer, ": ping\n\n"); err != nil {
		stream.terminal = true
		return err
	}
	err := http.NewResponseController(stream.writer).Flush()
	if err != nil {
		stream.terminal = true
	}
	return err
}

// Event writes a single-line object frame with IDs strictly increasing from 1.
func (stream *SSEWriter) Event(name string, data any) error {
	if name == "" || strings.ContainsAny(name, "\r\n") {
		return errors.ErrInvalidArgument
	}
	raw, err := json.Marshal(data)
	if err != nil || !object(raw) || len(raw) > 4<<20 {
		return errors.ErrInvalidArgument.New("SSE data must be an object of at most 4 MiB.")
	}
	stream.mu.Lock()
	defer stream.mu.Unlock()
	if stream.terminal {
		return errors.ErrConflict.New("SSE stream already terminated.")
	}
	stream.sequence++
	stream.terminal = name == "done" || name == "error"
	if _, err := fmt.Fprintf(stream.writer, "id: %d\nevent: %s\ndata: %s\n\n", stream.sequence, name, raw); err != nil {
		stream.terminal = true
		return err
	}
	err = http.NewResponseController(stream.writer).Flush()
	if err != nil {
		stream.terminal = true
	}
	return err
}

// Done is the sole successful terminal frame.
func (stream *SSEWriter) Done(data any) error { return stream.Event("done", data) }

// Error is the sole failure terminal frame.
func (stream *SSEWriter) Error(err error, data any) error {
	if err == nil {
		return errors.ErrInvalidArgument
	}
	_, response := toolError(err, data)
	return stream.Event("error", response)
}

// Close waits for keepalive to exit; the receiver treats a missing terminal frame as truncation.
func (stream *SSEWriter) Close() {
	stream.once.Do(func() { close(stream.stop) })
	<-stream.exited
	stream.mu.Lock()
	stream.terminal = true
	stream.mu.Unlock()
}
