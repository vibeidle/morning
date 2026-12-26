// Package mcpclient implements Morning's Streamable HTTP MCP client, connection pool, SSRF/redaction transport, and Magpie gateway discovery.
package mcpclient

import (
	"context"
	"encoding/json/jsontext"

	"github.com/vibeidle/morning/pkg/errors"
)

// ServerSpec describes the runtime connection configuration of an external MCP server.
// The mcpclient package stays decoupled from database models and persistence.
type ServerSpec struct {
	ServerID       string
	ConfigVersion  int64
	URL            string
	Headers        map[string]string
	TimeoutSeconds int64
}

// Snapshot holds the normalized metadata discovered from an MCP server during Probe or connect.
type Snapshot struct {
	ProtocolVersion    string                 `json:"protocolVersion,omitempty"`
	ServerName         string                 `json:"serverName,omitempty"`
	ServerVersion      string                 `json:"serverVersion,omitempty"`
	Instructions       string                 `json:"instructions,omitempty"`
	ResourcesSupported bool                   `json:"resourcesSupported,omitempty"`
	Tools              []ToolMeta             `json:"tools,omitempty"`
	Resources          []ResourceMeta         `json:"resources,omitempty"`
	ResourceTemplates  []ResourceTemplateMeta `json:"resourceTemplates,omitempty"`
	Warnings           []string               `json:"warnings,omitempty"`
}

// ToolMeta describes a single normalized MCP tool exposed by an upstream server.
type ToolMeta struct {
	Name         string         `json:"name"`
	Title        string         `json:"title,omitempty"`
	Description  string         `json:"description,omitempty"`
	InputSchema  jsontext.Value `json:"inputSchema,omitzero"`
	OutputSchema jsontext.Value `json:"outputSchema,omitempty"`
	ReadOnlyHint *bool          `json:"readOnlyHint,omitempty"`
}

// ResourceMeta describes a static MCP resource exposed by an upstream server.
type ResourceMeta struct {
	URI         string `json:"uri"`
	Name        string `json:"name"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	MIMEType    string `json:"mimeType,omitempty"`
}

// ResourceTemplateMeta describes an RFC 6570 MCP resource template exposed by an upstream server.
type ResourceTemplateMeta struct {
	URITemplate string `json:"uriTemplate"`
	Name        string `json:"name"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	MIMEType    string `json:"mimeType,omitempty"`
}

// ProbeResult is returned by Manager.Probe without mutating the connection pool.
type ProbeResult struct {
	OK        bool     `json:"ok"`
	Snapshot  Snapshot `json:"snapshot"`
	LatencyMs int64    `json:"latencyMs"`
	Error     string   `json:"error,omitempty"`
}

// CallMode determines how tool and resource outputs are formatted and truncated.
type CallMode string

const (
	// CallModeModel formats output for direct LLM consumption (20 KiB head+tail truncation;
	// MCP IsError results return UpstreamError).
	CallModeModel CallMode = "model"
	// CallModeScript formats output for script execution via morning.call (full valid JSON;
	// MCP IsError results return {"isError":true,...} without erroring).
	CallModeScript CallMode = "script"
)

// CallToolResult contains the formatted result of an MCP tool or resource call.
type CallToolResult struct {
	Output         string `json:"output"`
	IsError        bool   `json:"isError,omitempty"`
	UnknownOutcome bool   `json:"unknownOutcome,omitempty"`
	TruncatedBytes int    `json:"truncatedBytes,omitempty"`
	TotalBytes     int    `json:"totalBytes,omitempty"`
}

const (
	ResourceKindText   = "text"
	ResourceKindBinary = "binary"
)

// ResourcePreviewItem is a single item returned by resource preview endpoints.
type ResourcePreviewItem struct {
	URI            string `json:"uri"`
	MIMEType       string `json:"mimeType,omitempty"`
	Kind           string `json:"kind"`
	Text           string `json:"text,omitempty"`
	Truncated      bool   `json:"truncated,omitempty"`
	TruncatedBytes int    `json:"truncatedBytes,omitempty"`
	SizeBytes      int64  `json:"sizeBytes"`
}

// ResourcePreviewResult is the bounded preview payload returned by PreviewResource.
type ResourcePreviewResult struct {
	URI       string                `json:"uri"`
	Items     []ResourcePreviewItem `json:"items"`
	LatencyMs int64                 `json:"latencyMs"`
}

// ListResourcesResult holds a single page of filtered MCP resources.
type ListResourcesResult struct {
	Resources  []ResourceMeta `json:"resources"`
	NextCursor string         `json:"nextCursor,omitempty"`
}

// ListResourceTemplatesResult holds a single page of filtered MCP resource templates.
type ListResourceTemplatesResult struct {
	ResourceTemplates []ResourceTemplateMeta `json:"resourceTemplates"`
	NextCursor        string                 `json:"nextCursor,omitempty"`
}

// SnapshotCommitFunc is invoked asynchronously after a pooled session connects and refreshes
// the server snapshot so upper layers can conditionally persist it.
type SnapshotCommitFunc func(ctx context.Context, serverID string, configVersion int64, snapshot Snapshot)

// UpstreamError wraps errors.ErrUpstream with structured outcome metadata so upper layers
// can project outcome: "unknown" without brittle string matching.
type UpstreamError struct {
	Message        string
	UnknownOutcome bool
	err            error
}

func newUpstreamError(message string, unknownOutcome bool) *UpstreamError {
	return &UpstreamError{
		Message:        message,
		UnknownOutcome: unknownOutcome,
		err:            errors.ErrUpstream.New(message),
	}
}

func (e *UpstreamError) Error() string {
	if e == nil {
		return ""
	}
	if e.err != nil {
		return e.err.Error()
	}
	return e.Message
}

func (e *UpstreamError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.err
}

// IsUnknownOutcome reports whether err represents a dispatched MCP call whose remote outcome is unknown.
func IsUnknownOutcome(err error) bool {
	ue, ok := errors.AsType[*UpstreamError](err)
	return ok && ue.UnknownOutcome
}

// PreDispatchUnavailableError marks a failure that occurred before any MCP request was sent
// over the wire, wrapping errors.ErrUnavailable for upper-layer PreDispatchError mapping.
type PreDispatchUnavailableError struct {
	Message string
	err     error
}

func newPreDispatchUnavailableError(message string) *PreDispatchUnavailableError {
	return &PreDispatchUnavailableError{
		Message: message,
		err:     errors.ErrUnavailable.New(message),
	}
}

func (e *PreDispatchUnavailableError) Error() string {
	if e == nil {
		return ""
	}
	if e.err != nil {
		return e.err.Error()
	}
	return e.Message
}

func (e *PreDispatchUnavailableError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.err
}

// IsPreDispatch reports whether err failed before any request left the client.
func IsPreDispatch(err error) bool {
	_, ok := errors.AsType[*PreDispatchUnavailableError](err)
	return ok
}
