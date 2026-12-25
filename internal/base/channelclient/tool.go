package channelclient

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// ToolFrame is a protocol-validated SSE frame.
type ToolFrame struct {
	// ID is the frame sequence number, increasing from 1.
	ID int
	// Event is the frame name defined by the tool.
	Event string
	// Data is a single-line JSON object.
	Data jsontext.Value
}

func validToolObject(raw []byte) bool {
	raw = bytes.TrimSpace(raw)
	return len(raw) > 0 && raw[0] == '{' && jsontext.Value(raw).IsValid()
}

// ListTools reads complete declarations; the cache owner validates declaration content.
// For standard tools, a source can override the timeout and supply the session.list filter schema.
func (client *Client) ListTools(ctx context.Context) ([]ToolSpec, error) {
	if client.rpc != nil {
		return client.rpc.ListTools(ctx)
	}
	raw, err := client.call[jsontext.Value](ctx, "GET", "/tools", nil)
	if err != nil {
		return nil, err
	}
	var result struct {
		Items *[]jsontext.Value `json:"items"`
	}
	if !validToolObject(raw) || json.Unmarshal(raw, &result) != nil || result.Items == nil {
		return nil, ErrToolsInvalid.New("Invalid tool declaration at /items.")
	}
	return parseToolSpecs(*result.Items)
}

// CallTool does not retry; JSON returns partial results, while SSE invokes callbacks per frame and requires a terminal frame.
func (client *Client) CallTool(ctx context.Context, request ToolRequest, frame func(ToolFrame) error) (jsontext.Value, error) {
	if client.rpc != nil {
		return client.rpc.CallTool(ctx, request, frame)
	}
	raw, err := json.Marshal(request)
	if err != nil || len(raw) > 1<<20 {
		return nil, errors.ErrInvalidArgument
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	httpRequest, err := http.NewRequestWithContext(ctx, "POST", "http://channel.internal/call", bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	httpRequest.Header.Set("Content-Type", "application/json")
	accept := "application/json"
	if request.Stream {
		accept = "text/event-stream"
	}
	httpRequest.Header.Set("Accept", accept)
	httpRequest.Header.Set("Accept-Encoding", "gzip")
	var idle *time.Timer
	var idleExpired atomic.Bool
	if request.Stream {
		idle = time.AfterFunc(60*time.Second, func() { idleExpired.Store(true); cancel() })
		defer idle.Stop()
	}
	response, err := client.http.Do(httpRequest)
	if err != nil {
		if idleExpired.Load() {
			return nil, idleTimeoutError(request.ReadOnly)
		}
		return nil, transportError(err, request.ReadOnly)
	}
	defer response.Body.Close()
	var body io.Reader = response.Body
	if request.Stream {
		body = &idleReader{reader: body, timer: idle}
	}
	switch response.Header.Get("Content-Encoding") {
	case "":
	case "gzip":
		decoded, err := gzip.NewReader(body)
		if err != nil {
			return nil, errors.ErrUpstream.New("Invalid compressed Channel response.")
		}
		defer decoded.Close()
		body = decoded
	default:
		return nil, errors.ErrUpstream.New("Unsupported Channel response encoding.")
	}
	if request.Name == ToolSyncPull {
		body = http.MaxBytesReader(nil, io.NopCloser(body), 1<<30)
	}
	media, _, mediaErr := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if mediaErr != nil {
		return nil, errors.ErrUpstream.New("Invalid Channel response type.")
	}
	if media == "application/json" {
		raw, err := io.ReadAll(io.LimitReader(body, (4<<20)+1))
		if err != nil {
			if idleExpired.Load() {
				return nil, idleTimeoutError(request.ReadOnly)
			}
			return nil, transportError(err, request.ReadOnly)
		}
		if len(raw) > 4<<20 {
			return nil, errors.ErrUpstream.New("Invalid Channel response size.")
		}
		var wire struct {
			Code    *string        `json:"code"`
			Data    jsontext.Value `json:"data"`
			Message string         `json:"message"`
		}
		if json.Unmarshal(raw, &wire) != nil || wire.Code == nil {
			return nil, errors.ErrUpstream.New("Invalid Channel response envelope.")
		}
		if *wire.Code != codeOK || response.StatusCode != 200 {
			if len(wire.Data) > 0 && !validToolObject(wire.Data) {
				wire.Data = nil
			}
			if *wire.Code == "" || *wire.Code == codeOK {
				return nil, errors.ErrUpstream.New("Invalid Channel error envelope.")
			}
			failure := toolRemoteError(response.StatusCode, *wire.Code, request.ReadOnly, wire.Data, wire.Message)
			if request.ReadOnly || *wire.Code == codeToolNotFound {
				wire.Data = nil
			}
			return wire.Data, failure
		}
		if request.Stream || !validToolObject(wire.Data) {
			return nil, errors.ErrUpstream.New("Invalid Channel result form.")
		}
		return wire.Data, nil
	}
	if !request.Stream || media != "text/event-stream" || response.StatusCode != 200 {
		return nil, errors.ErrUpstream.New("Invalid Channel response type.")
	}
	validator := newToolStreamValidator(request.ReadOnly, request.Name == ToolSyncPull, frame)
	if err := validator.start(); err != nil {
		return nil, err
	}
	reader := bufio.NewReader(body)
	current := ToolFrame{}
	fields := make(map[string]bool)
	for {
		line, readErr := readToolLine(reader)
		if readErr != nil {
			if idleExpired.Load() {
				return nil, idleTimeoutError(request.ReadOnly)
			}
			if ctx.Err() != nil {
				return nil, transportError(ctx.Err(), request.ReadOnly)
			}
			return nil, validator.finish()
		}
		if line == "" {
			if len(fields) == 0 {
				continue
			}
			if !fields["id"] || !fields["event"] || !fields["data"] {
				return nil, errors.ErrUpstream.New("Invalid Channel SSE frame.")
			}
			done, result, err := validator.push(current)
			if err != nil {
				return result, err
			}
			if done {
				return result, nil
			}
			current = ToolFrame{}
			clear(fields)
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		key, value, ok := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		if !ok || fields[key] {
			return nil, errors.ErrUpstream.New("Invalid Channel SSE field.")
		}
		fields[key] = true
		switch key {
		case "id":
			current.ID, err = strconv.Atoi(value)
			if err != nil {
				return nil, errors.ErrUpstream
			}
		case "event":
			current.Event = value
		case "data":
			current.Data = jsontext.Value(value)
		default:
			return nil, errors.ErrUpstream
		}
	}
}

type idleReader struct {
	reader io.Reader
	timer  *time.Timer
}

func (reader *idleReader) Read(buffer []byte) (int, error) {
	count, err := reader.reader.Read(buffer)
	if count > 0 {
		reader.timer.Reset(60 * time.Second)
	}
	return count, err
}

func readToolLine(reader *bufio.Reader) (string, error) {
	var line []byte
	for {
		part, prefix, err := reader.ReadLine()
		if err != nil {
			return "", err
		}
		line = append(line, part...)
		if len(line) > (4<<20)+64 {
			return "", errors.ErrUpstream
		}
		if !prefix {
			return string(line), nil
		}
	}
}

func toolRemoteError(status int, code string, readOnly bool, data jsontext.Value, message string) error {
	if code == codeToolNotFound && status != http.StatusNotFound {
		return errors.ErrUpstream.New("Invalid Channel tool error status.")
	}
	if status >= 400 && status < 500 && status != 400 && status != 401 && status != 403 && status != 404 && status != 409 && status != 413 && status != 429 {
		if retained := safeData(data); retained != nil {
			return &RemoteError{definition: errors.ErrInvalidArgument, data: retained}
		}
		return errors.ErrInvalidArgument
	}
	err := remoteErrorWithCode(status, code, data, message)
	if status == 401 || status == 403 {
		if _, ok := errors.AsType[*RemoteError](err); !ok {
			if def, ok := err.(*errors.Definition); ok {
				return &RemoteError{definition: def}
			}
		}
	}
	if errors.Is(err, errors.ErrUpstream) && readOnly {
		return errors.ErrUpstream
	}
	return err
}

// standard reuses the shared call entry point while retaining typed client response completeness checks.
func (client *Client) standard[T any](ctx context.Context, name string, arguments any) (T, error) {
	var result T
	raw, err := json.Marshal(arguments)
	if err != nil {
		return result, errors.ErrInvalidArgument
	}
	data, err := client.standardCall(ctx, name, raw, false, nil)
	if err != nil {
		return result, err
	}
	if decodeErr := json.Unmarshal(data, &result); decodeErr != nil {
		return result, errors.ErrUpstream.New("Invalid Channel tool result.")
	}
	return result, nil
}

func (client *Client) standardCall(ctx context.Context, name string, arguments jsontext.Value, stream bool, emit func(ToolFrame) error) (jsontext.Value, error) {
	return client.standardCallID(ctx, "", name, arguments, stream, emit)
}

// standardCallID accepts a caller-provided callID.
func (client *Client) standardCallID(ctx context.Context, callID, name string, arguments jsontext.Value, stream bool, emit func(ToolFrame) error) (jsontext.Value, error) {
	if callID == "" {
		callID = string(base.NewToolCallID())
	}
	spec, _ := StandardTool(name)
	request := ToolRequest{CallID: callID, Name: name, Arguments: arguments, Stream: stream, ReadOnly: spec.ReadOnly}
	if client.caller != nil {
		return client.caller(ctx, request, emit)
	}
	return client.CallTool(ctx, request, emit)
}
