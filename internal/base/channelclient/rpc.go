package channelclient

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	stderrors "errors"
	"io"
	"net/http"
	"time"

	"github.com/vibeidle/morning/internal/base/channelrpc"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// RPCOptions configures a JSON-RPC 2.0 Channel client.
type RPCOptions struct {
	// LocalFileRoot confines Transport C (supervised stdio) zero-copy file reads to one host-owned root directory
	// opened via os.OpenRoot. Empty disables local filesystem reads (required for Transport B WebSocket peers).
	LocalFileRoot string
	// DisableChunkedFileRead forbids falling back to chunked base64 morning/file.read over stdout on Transport C stdio.
	DisableChunkedFileRead bool
}

type rpcTransport struct {
	peer                   *channelrpc.Peer
	timeout                time.Duration
	localFileRoot          string
	disableChunkedFileRead bool
}

type rpcCallParams struct {
	CallID      string         `json:"callID,omitempty"`
	Name        string         `json:"name"`
	Arguments   jsontext.Value `json:"arguments"`
	Stream      bool           `json:"stream,omitempty"`
	StreamToken string         `json:"streamToken,omitempty"`
}

func (r *rpcTransport) ListTools(ctx context.Context) ([]ToolSpec, error) {
	if r.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, r.timeout)
		defer cancel()
	}
	raw, err := r.peer.Call(ctx, channelrpc.MethodToolsList, map[string]any{})
	if err != nil {
		return nil, mapRPCTransportError(err, true)
	}
	var result struct {
		Tools *[]jsontext.Value `json:"tools"`
		Items *[]jsontext.Value `json:"items"`
	}
	if !validToolObject(raw) || json.Unmarshal(raw, &result) != nil {
		return nil, ErrToolsInvalid.New("Invalid tool declaration at /items.")
	}
	var list []jsontext.Value
	switch {
	case result.Tools != nil:
		list = *result.Tools
	case result.Items != nil:
		list = *result.Items
	default:
		return nil, ErrToolsInvalid.New("Invalid tool declaration at /items.")
	}
	return parseToolSpecs(list)
}

func (r *rpcTransport) CallTool(ctx context.Context, request ToolRequest, frame func(ToolFrame) error) (jsontext.Value, error) {
	args := request.Arguments
	if len(bytes.TrimSpace(args)) == 0 {
		args = jsontext.Value("{}")
	}
	rawReq, err := json.Marshal(request)
	if err != nil || len(rawReq) > 1<<20 {
		return nil, errors.ErrInvalidArgument
	}
	if !request.Stream {
		return r.callUnary(ctx, request, args)
	}
	return r.callStreaming(ctx, request, args, frame)
}

func (r *rpcTransport) callUnary(ctx context.Context, request ToolRequest, args jsontext.Value) (jsontext.Value, error) {
	if r.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, r.timeout)
		defer cancel()
	}
	if request.Name == ToolChannelInfo {
		raw, err := r.peer.Call(ctx, channelrpc.MethodChannelInfo, map[string]any{})
		if err == nil {
			return unwrapToolData(raw, true)
		}
		if rpcErr, ok := stderrors.AsType[*channelrpc.RPCError](err); !ok || rpcErr.Code != channelrpc.CodeMethodNotFound {
			return handleRPCToolError(err, request.ReadOnly)
		}
	}
	params := rpcCallParams{
		CallID:    request.CallID,
		Name:      request.Name,
		Arguments: args,
	}
	raw, err := r.peer.Call(ctx, channelrpc.MethodToolsCall, params)
	if err != nil {
		return handleRPCToolError(err, request.ReadOnly)
	}
	return unwrapToolData(raw, false)
}

func unwrapToolData(raw jsontext.Value, allowBareObject bool) (jsontext.Value, error) {
	if len(raw) > 4<<20 {
		return nil, errors.ErrUpstream.New("Invalid Channel response size.")
	}
	if !validToolObject(raw) {
		return nil, errors.ErrUpstream.New("Invalid Channel result form.")
	}
	var envelope struct {
		Data jsontext.Value `json:"data"`
	}
	if json.Unmarshal(raw, &envelope) == nil && len(bytes.TrimSpace(envelope.Data)) > 0 {
		if !validToolObject(envelope.Data) {
			return nil, errors.ErrUpstream.New("Invalid Channel result form.")
		}
		if len(envelope.Data) > 4<<20 {
			return nil, errors.ErrUpstream.New("Invalid Channel response size.")
		}
		return envelope.Data, nil
	}
	if allowBareObject {
		return raw, nil
	}
	return nil, errors.ErrUpstream.New("Invalid Channel result form.")
}

func (r *rpcTransport) callStreaming(ctx context.Context, request ToolRequest, args jsontext.Value, frame func(ToolFrame) error) (jsontext.Value, error) {
	streamToken := request.CallID
	if streamToken == "" {
		streamToken = string(base.NewToolCallID())
	}
	params := rpcCallParams{
		CallID:      request.CallID,
		Name:        request.Name,
		Arguments:   args,
		Stream:      true,
		StreamToken: streamToken,
	}
	stream, err := r.peer.CallStream(ctx, channelrpc.MethodToolsCall, streamToken, params)
	if err != nil {
		return nil, mapRPCTransportError(err, request.ReadOnly)
	}
	defer stream.Close()

	validator := newToolStreamValidator(request.ReadOnly, request.Name == ToolSyncPull, frame)
	for {
		idleCtx, idleCancel := context.WithTimeout(ctx, 60*time.Second)
		ev, nextErr := stream.Next(idleCtx)
		idleCancel()
		if nextErr != nil {
			if stderrors.Is(nextErr, io.EOF) {
				if finishErr := validator.finish(); finishErr != nil {
					return nil, finishErr
				}
				stream.MarkCompleted()
				return jsontext.Value("{}"), nil
			}
			if rpcErr, ok := stderrors.AsType[*channelrpc.RPCError](nextErr); ok {
				stream.MarkCompleted()
				if !validator.started {
					return handleRPCToolError(rpcErr, request.ReadOnly)
				}
				return nil, errors.ErrUpstream.New("Channel stream ended with RPC error.")
			}
			if stderrors.Is(nextErr, channelrpc.ErrStreamOverflow) {
				return nil, errors.ErrUpstream.New("Channel stream buffer exceeded.")
			}
			if ctx.Err() != nil {
				return nil, transportError(ctx.Err(), request.ReadOnly)
			}
			if stderrors.Is(nextErr, context.DeadlineExceeded) {
				return nil, idleTimeoutError(request.ReadOnly)
			}
			return nil, transportError(nextErr, request.ReadOnly)
		}
		if ev.End && ev.Chunk.Event == "" && ev.Chunk.ID == 0 {
			if finishErr := validator.finish(); finishErr != nil {
				return nil, finishErr
			}
			stream.MarkCompleted()
			return jsontext.Value("{}"), nil
		}
		if err := validator.start(); err != nil {
			return nil, err
		}
		done, result, err := validator.push(ToolFrame{
			ID:    ev.Chunk.ID,
			Event: ev.Chunk.Event,
			Data:  ev.Chunk.Data,
		})
		if err != nil {
			if done {
				stream.MarkCompleted()
			}
			return result, err
		}
		if done {
			stream.MarkCompleted()
			return result, nil
		}
	}
}

func handleRPCToolError(err error, readOnly bool) (jsontext.Value, error) {
	rpcErr, ok := stderrors.AsType[*channelrpc.RPCError](err)
	if !ok {
		return nil, mapRPCTransportError(err, readOnly)
	}
	status, code, data := decodeRPCErrorStatus(rpcErr)
	failure := toolRemoteError(status, code, readOnly, data, rpcErr.Message)
	if readOnly || code == codeToolNotFound {
		return nil, failure
	}
	if len(data) > 0 && validToolObject(data) {
		return data, failure
	}
	return nil, failure
}

func decodeRPCErrorStatus(rpcErr *channelrpc.RPCError) (status int, code string, data jsontext.Value) {
	if len(rpcErr.Data) > 0 && validToolObject(rpcErr.Data) {
		var meta struct {
			Code string         `json:"code"`
			Data jsontext.Value `json:"data"`
		}
		if json.Unmarshal(rpcErr.Data, &meta) == nil && meta.Code != "" {
			code = meta.Code
			if len(meta.Data) > 0 && validToolObject(meta.Data) {
				data = meta.Data
			}
		}
	}
	switch {
	case rpcErr.Code == channelrpc.CodeMethodNotFound:
		status = http.StatusNotFound
		if code == "" {
			code = codeToolNotFound
		}
	case rpcErr.Code == channelrpc.CodeInvalidParams || rpcErr.Code == channelrpc.CodeInvalidRequest || rpcErr.Code == channelrpc.CodeParseError:
		status = http.StatusBadRequest
	case rpcErr.Code >= 400 && rpcErr.Code < 600:
		status = rpcErr.Code
	case code != "":
		status = statusFromCode(code)
	default:
		status = http.StatusBadGateway
	}
	return status, code, data
}

func mapRPCTransportError(err error, readOnly bool) error {
	if rpcErr, ok := stderrors.AsType[*channelrpc.RPCError](err); ok {
		status, code, data := decodeRPCErrorStatus(rpcErr)
		return remoteErrorWithCode(status, code, data, rpcErr.Message)
	}
	return transportError(err, readOnly)
}
