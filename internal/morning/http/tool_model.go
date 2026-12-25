package http

import (
	"encoding/json/jsontext"
	"time"

	"github.com/vibeidle/morning/internal/morning/model"
)

// ChannelToolResp is an aggregate catalog summary; it does not expose a Channel tool as an independent Agent function.
type ChannelToolResp struct {
	// ChannelID is the source identity.
	ChannelID string `json:"channelID"`
	// Name is the full dot-separated name.
	Name string `json:"name"`
	// Title is an optional display name.
	Title string `json:"title,omitempty"`
	// Description is the search description.
	Description string `json:"description,omitempty"`
	// ReadOnly indicates possible side effects when false.
	ReadOnly bool `json:"readOnly"`
	// Stream indicates support for explicit streaming requests.
	Stream bool `json:"stream"`
	// Online is the source's current online status.
	Online bool `json:"online"`
}

// ChannelToolSpecResp is a complete declaration validated for name and schema.
type ChannelToolSpecResp struct {
	// Name is the full name.
	Name string `json:"name"`
	// Title is an optional display name.
	Title string `json:"title,omitempty"`
	// Description describes the purpose.
	Description string `json:"description,omitempty"`
	// InputSchema is the argument object's JSON Schema 2020-12.
	InputSchema jsontext.Value `json:"inputSchema" swaggertype:"object"`
	// OutputSchema documents results without runtime validation.
	OutputSchema jsontext.Value `json:"outputSchema,omitempty" swaggertype:"object"`
	// TimeoutSeconds uses the instance default when zero; the actual total time limit is capped by the instance maximum.
	TimeoutSeconds int `json:"timeoutSeconds,omitzero"`
	// ReadOnly indicates the absence of side effects.
	ReadOnly bool `json:"readOnly"`
	// Stream indicates support for stream:true.
	Stream bool `json:"stream"`
}

// ChannelToolsResp is an aggregate catalog page in stable ascending order.
type ChannelToolsResp struct {
	// Items contains this page's summaries.
	Items []ChannelToolResp `json:"items" binding:"required"`
	// Pagination contains continuation information in both directions.
	Pagination PaginationResp `json:"pagination" binding:"required"`
}

// ChannelToolSpecsResp lists complete declarations from one source.
type ChannelToolSpecsResp struct {
	// Items contains complete declarations, possibly the last valid declarations when offline.
	Items []ChannelToolSpecResp `json:"items"`
	// Online is the current connection status.
	Online bool `json:"online"`
	// ToolsError is a safe diagnostic for the first invalid declaration path.
	ToolsError string `json:"toolsError,omitempty"`
}

// ChannelToolResultResp is the JSON object or SSE frame data object returned by a source tool.
type ChannelToolResultResp map[string]any

// CallToolReq explicitly selects JSON or SSE; the client's Accept is not considered.
type CallToolReq struct {
	// Name is the declared full name.
	Name string `json:"name" binding:"required"`
	// Arguments is the argument object; omission means {}.
	Arguments jsontext.Value `json:"arguments,omitzero" swaggertype:"object"`
	// Stream defaults to false; true may be requested only when support is declared.
	Stream bool `json:"stream"`
}

// ToolCallResp is a sensitive call record readable by an operator.
type ToolCallResp struct {
	// ID is this call's ID, also returned in X-Call-ID.
	ID string `json:"id"`
	// ChannelID is the source identity.
	ChannelID string `json:"channelID"`
	// Name is the call name.
	Name string `json:"name"`
	// CallerKind is local_admin, apikey, internal, agent_run, direct_send, task, or chat.
	CallerKind string `json:"callerKind"`
	// CallerID is a nonsecret principal ID.
	CallerID string `json:"callerID"`
	// Arguments is at most 64 KiB; JSON completeness is not guaranteed after truncation.
	Arguments string `json:"arguments"`
	// ArgumentsSize is the original byte count.
	ArgumentsSize int64 `json:"argumentsSize"`
	// Status is running, succeeded, or failed.
	Status string `json:"status"`
	// ErrorCode is the stable application error code.
	ErrorCode string `json:"errorCode,omitempty"`
	// Error is safe error text.
	Error string `json:"error,omitempty"`
	// Result is JSON data or the final SSE summary, at most 64 KiB.
	Result string `json:"result"`
	// ResultSize is the original data byte count; for SSE, the sum of all data.
	ResultSize int64 `json:"resultSize"`
	// Stream indicates whether this request is streaming.
	Stream bool `json:"stream"`
	// StartedAt is the start time.
	StartedAt time.Time `json:"startedAt"`
	// FinishedAt is omitted if not finished.
	FinishedAt time.Time `json:"finishedAt,omitzero"`
	// DurationMs is the final elapsed time.
	DurationMs int64 `json:"durationMs"`
}

// ToolCallsResp is a call log page in primary key ascending order.
type ToolCallsResp struct {
	// Items contains this page's logs.
	Items []ToolCallResp `json:"items" binding:"required"`
	// Pagination contains continuation information in both directions.
	Pagination PaginationResp `json:"pagination" binding:"required"`
}

func channelToolSpecResp(value model.ChannelTool) ChannelToolSpecResp {
	return ChannelToolSpecResp{Name: value.Name, Title: value.Title, Description: value.Description, InputSchema: value.InputSchema, OutputSchema: value.OutputSchema, TimeoutSeconds: value.TimeoutSeconds, ReadOnly: value.ReadOnly, Stream: value.Stream}
}
func toolCallResp(value model.ToolCall) ToolCallResp {
	return ToolCallResp{ID: string(value.ID), ChannelID: string(value.ChannelID), Name: value.Name, CallerKind: value.CallerKind, CallerID: value.CallerID, Arguments: value.Arguments, ArgumentsSize: value.ArgumentsSize, Status: value.Status, ErrorCode: value.ErrorCode, Error: value.Error, Result: value.Result, ResultSize: value.ResultSize, Stream: value.Stream, StartedAt: value.StartedAt, FinishedAt: value.FinishedAt, DurationMs: value.DurationMs}
}
