// Package channelrpc provides a shared JSON-RPC 2.0 bidirectional transport for non-Go Channels
// over WebSocket text frames (morning.jsonrpc.v1) and supervised child stdio NDJSON pipes.
package channelrpc

import (
	"encoding/json/jsontext"
	stderrors "errors"
)

const (
	// Subprotocol is the RFC 6455 WebSocket subprotocol identifier for JSON-RPC 2.0 Channel tunnels.
	Subprotocol = "morning.jsonrpc.v1"

	// MaxPayloadBytes is the legal sync.pull frame payload ceiling (4 MiB).
	MaxPayloadBytes = 4 << 20
	// EnvelopeHeadroomBytes reserves 64 KiB above MaxPayloadBytes for the JSON-RPC 2.0 envelope.
	EnvelopeHeadroomBytes = 64 << 10
	// MaxMessageBytes is the maximum permitted size of one JSON-RPC 2.0 message (4 MiB + 64 KiB).
	MaxMessageBytes = MaxPayloadBytes + EnvelopeHeadroomBytes

	// StreamBufferBytes is the per-stream non-blocking demultiplexer buffer ceiling (8 MiB).
	StreamBufferBytes = 8 << 20

	// MaxFileReadLength is the maximum chunk size in bytes for morning/file.read (1 MiB).
	MaxFileReadLength = 1 << 20

	// MethodInitialize negotiates capabilities at session startup.
	MethodInitialize = "initialize"
	// MethodToolsList lists the Channel's declared tools.
	MethodToolsList = "tools/list"
	// MethodToolsCall executes a declared tool synchronously or as a stream.
	MethodToolsCall = "tools/call"
	// MethodResourcesList lists the Channel's declared resources.
	MethodResourcesList = "resources/list"
	// MethodResourcesRead reads one declared resource by URI.
	MethodResourcesRead = "resources/read"
	// MethodResourcesListChanged notifies Morning to refresh resource declarations.
	MethodResourcesListChanged = "notifications/resources/list_changed"
	// MethodCancelled notifies the peer that an in-flight request has been cancelled.
	MethodCancelled = "notifications/cancelled"
	// MethodPing checks transport liveness.
	MethodPing = "ping"

	// MethodChannelInfo queries mutable Channel account metadata.
	MethodChannelInfo = "morning/channel.info"
	// MethodStreamChunk carries one streaming tool frame notification.
	MethodStreamChunk = "morning/stream.chunk"
	// MethodStreamEnd signals the end of a streaming tool call.
	MethodStreamEnd = "morning/stream.end"
	// MethodFileRead reads file metadata, redirect info, or a <= 1 MiB base64 chunk.
	MethodFileRead = "morning/file.read"
	// MethodFileResolve resolves a file to a validated local path (stdio only) or HTTPS redirect URL.
	MethodFileResolve = "morning/file.resolve"

	// MethodEventsReport reports 1-200 Channel events from a supervised stdio child.
	MethodEventsReport = "morning/events.report"
	// MethodTasksReplace replaces the current transient task list from a supervised stdio child.
	MethodTasksReplace = "morning/tasks.replace"
	// MethodToolsChanged notifies Morning to refresh declarations from a supervised stdio child.
	MethodToolsChanged = "morning/tools.changed"

	// CodeParseError is the JSON-RPC 2.0 parse error code.
	CodeParseError = -32700
	// CodeInvalidRequest is the JSON-RPC 2.0 invalid request error code.
	CodeInvalidRequest = -32600
	// CodeMethodNotFound is the JSON-RPC 2.0 method not found error code.
	CodeMethodNotFound = -32601
	// CodeInvalidParams is the JSON-RPC 2.0 invalid parameters error code.
	CodeInvalidParams = -32602
	// CodeInternalError is the JSON-RPC 2.0 internal error code.
	CodeInternalError = -32603
	// CodeResourceNotFound is the MCP-aligned JSON-RPC error code for an unknown resource URI.
	CodeResourceNotFound = -32002
)

var (
	// ErrProtocolViolation indicates malformed framing, invalid JSON-RPC 2.0, or non-JSON stdout output.
	ErrProtocolViolation = stderrors.New("channelrpc protocol violation")
	// ErrMessageTooLarge indicates a message exceeded MaxMessageBytes (4 MiB + 64 KiB).
	ErrMessageTooLarge = stderrors.New("channelrpc message exceeds maximum size")
	// ErrStreamOverflow indicates a slow stream consumer exceeded its 8 MiB per-stream buffer.
	ErrStreamOverflow = stderrors.New("channelrpc stream buffer overflow")
	// ErrClosed indicates the JSON-RPC peer or underlying stream is closed.
	ErrClosed = stderrors.New("channelrpc peer closed")
)

// Message is one atomic JSON-RPC 2.0 request, notification, or response envelope.
type Message struct {
	JSONRPC string         `json:"jsonrpc"`
	ID      jsontext.Value `json:"id,omitzero"`
	Method  string         `json:"method,omitempty"`
	Params  jsontext.Value `json:"params,omitzero"`
	Result  jsontext.Value `json:"result,omitzero"`
	Error   *RPCError      `json:"error,omitempty"`
}

// RPCError is the JSON-RPC 2.0 error object.
type RPCError struct {
	Code    int            `json:"code"`
	Message string         `json:"message"`
	Data    jsontext.Value `json:"data,omitzero"`
}

// Error returns the RPC error message for diagnostic chains.
func (e *RPCError) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}

// InitializeParams carries handshake identity and client capabilities.
type InitializeParams struct {
	ProtocolVersion string         `json:"protocolVersion"`
	ClientInfo      PeerInfo       `json:"clientInfo"`
	Capabilities    map[string]any `json:"capabilities,omitempty"`
	ChannelID       string         `json:"channelID,omitempty"`
	ChannelType     string         `json:"channelType,omitempty"`
	AccountID       string         `json:"accountID,omitempty"`
}

// InitializeResult carries the peer's negotiated protocol version and capabilities.
type InitializeResult struct {
	ProtocolVersion string         `json:"protocolVersion,omitempty"`
	ServerInfo      PeerInfo       `json:"serverInfo"`
	Capabilities    map[string]any `json:"capabilities,omitempty"`
}

// PeerInfo identifies a JSON-RPC endpoint.
type PeerInfo struct {
	Name    string `json:"name,omitempty"`
	Version string `json:"version,omitempty"`
}

// CancelledParams is sent on notifications/cancelled when a caller cancels an in-flight call.
type CancelledParams struct {
	RequestID jsontext.Value `json:"requestId"`
	Reason    string         `json:"reason,omitempty"`
}

// StreamChunkParams carries one frame on morning/stream.chunk or a terminal frame on morning/stream.end.
type StreamChunkParams struct {
	Stream string         `json:"stream"`
	ID     int            `json:"id,omitempty"`
	Event  string         `json:"event,omitempty"`
	Data   jsontext.Value `json:"data,omitzero"`
}

// FileReadParams requests file metadata, redirect info, or a chunked base64 slice via morning/file.read.
type FileReadParams struct {
	FileID          string `json:"fileID"`
	Path            string `json:"path,omitempty"`
	Offset          int64  `json:"offset,omitempty"`
	Length          int    `json:"length,omitempty"`
	Head            bool   `json:"head,omitempty"`
	IfNoneMatch     string `json:"ifNoneMatch,omitempty"`
	IfModifiedSince string `json:"ifModifiedSince,omitempty"`
}

// FileReadResult carries metadata, optional HTTPS redirect, or a base64 chunk from morning/file.read.
type FileReadResult struct {
	Status       int    `json:"status,omitempty"`
	RedirectURL  string `json:"redirectURL,omitempty"`
	Size         *int64 `json:"size,omitempty"`
	ContentType  string `json:"contentType,omitempty"`
	ETag         string `json:"etag,omitempty"`
	LastModified string `json:"lastModified,omitempty"`
	CacheControl string `json:"cacheControl,omitempty"`
	Data         string `json:"data,omitempty"`
	EOF          bool   `json:"eof,omitempty"`
}

// FileResolveParams requests a local file path (stdio only) or HTTPS redirect URL via morning/file.resolve.
type FileResolveParams struct {
	FileID string `json:"fileID"`
	Path   string `json:"path,omitempty"`
}

// FileResolveResult returns a validated local path (stdio only) or HTTPS redirect URL.
type FileResolveResult struct {
	LocalPath    string `json:"localPath,omitempty"`
	RedirectURL  string `json:"redirectURL,omitempty"`
	ContentType  string `json:"contentType,omitempty"`
	ETag         string `json:"etag,omitempty"`
	CacheControl string `json:"cacheControl,omitempty"`
}
