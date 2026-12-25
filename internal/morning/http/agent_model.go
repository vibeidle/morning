package http

import (
	"encoding/json/jsontext"
	"time"
)

// AgentSessionResp is a reusable context identity without execution configuration.
type AgentSessionResp struct {
	// ID is the Agent session TypeID.
	ID string `json:"id"`
	// LastSeq is the latest committed message sequence number.
	LastSeq int64 `json:"lastSeq"`
	// CompactionID is the latest effective summary message.
	CompactionID string `json:"compactionID"`
	// CreatedAt is the local creation time.
	CreatedAt time.Time `json:"createdAt"`
	// UpdatedAt is the last update time.
	UpdatedAt time.Time `json:"updatedAt"`
}

// AgentEntryResp contains message details with the body assembled by the backend.
type AgentEntryResp struct {
	// Media contains stable references and transport methods for media in this model request.
	Media []AgentMediaResp `json:"media,omitempty"`
	// ID is the message TypeID.
	ID string `json:"id"`
	// SessionID is the Agent session.
	SessionID string `json:"sessionID"`
	// Seq is the order within the session.
	Seq int64 `json:"seq"`
	// InputEntryID is the actual input for this call.
	InputEntryID string `json:"inputEntryID"`
	// Kind is message or compaction.
	Kind string `json:"kind"`
	// Role is user, assistant, or tool; empty for compaction.
	Role string `json:"role"`
	// Source is the message source, such as input, steer, model, or tool.
	Source string `json:"source"`
	// Status is the status of this model request or tool call; a successful model response does not imply success of the business step. unconsumed means an unconsumed steer; see the initial input's execution for loop status and Step/Run for business results.
	Status string `json:"status"`
	// Error is the operation error.
	Error string `json:"error"`
	// Content is this message's neutral body with media references preserved; omitted for compaction entries.
	Content []AgentMessageResp `json:"content,omitempty"`
	// Summary is the summary body of a compaction entry.
	Summary string `json:"summary,omitempty"`
	// Request is a snapshot of the actual model request without keys; available only in detail reads of assistant and compaction entries.
	Request *AgentRequestResp `json:"request,omitempty"`
	// Invocation contains the tool definition and call arguments; available only in detail reads of tool entries.
	Invocation jsontext.Value `json:"invocation,omitzero" swaggertype:"object"`
	// Execution contains the initial input's configuration snapshot and processing receipt.
	Execution *AgentExecutionResp `json:"execution,omitempty"`
	// Compaction is the range covered by the summary.
	Compaction *AgentCompactionResp `json:"compaction,omitempty"`
	// ModelID is the logical model.
	ModelID string `json:"modelID,omitempty"`
	// ProviderID is the actual provider.
	ProviderID string `json:"providerID,omitempty"`
	// ForwardID is the remote model name actually requested.
	ForwardID string `json:"forwardID,omitempty"`
	// ProviderRequestID is the remote response identity.
	ProviderRequestID string `json:"providerRequestID,omitempty"`
	// ModelContent is the converted tool result sent to the model; omitted if no conversion occurred.
	ModelContent []AgentMessageResp `json:"modelContent,omitempty"`
	// ReportedModel is the actual model reported by the provider.
	ReportedModel string `json:"reportedModel,omitempty"`
	// Metadata is the raw response envelope without the body, preserving the provider's original usage.
	Metadata jsontext.Value `json:"metadata,omitzero" swaggertype:"object"`
	// Usage is normalized usage and must not be combined across models.
	Usage *AgentUsageResp `json:"usage,omitempty"`
	Hooks []AgentHookResp `json:"hooks,omitempty"`
	// ToolID is the actual tool name.
	ToolID string `json:"toolID,omitempty"`
	// AssistantEntryID is the message that initiated the tool call.
	AssistantEntryID string `json:"assistantEntryID,omitempty"`
	// ProviderCallID is the tool protocol's call identity.
	ProviderCallID string `json:"providerCallID,omitempty"`
	// StartedAt is the operation start time.
	StartedAt time.Time `json:"startedAt,omitzero"`
	// FinishedAt is the operation end time.
	FinishedAt time.Time `json:"finishedAt,omitzero"`
}

type AgentHookResp struct {
	Package  string `json:"package" binding:"required"`
	Point    string `json:"point" binding:"required"`
	Step     int64  `json:"step,omitzero"`
	Decision string `json:"decision" binding:"required"`
	Ms       int64  `json:"ms" binding:"required"`
}

// AgentEntriesResp paginates by sequence number and does not hide truncation.
type AgentEntriesResp struct {
	// Pagination contains cursors based on message sequence numbers; cursors are omitted for directions with no more records.
	Pagination PaginationResp `json:"pagination" binding:"required"`
	// Items contains this page's messages.
	Items []AgentEntryResp `json:"items" binding:"required"`
}

// AgentURI identifies an independent session.
type AgentURI struct {
	// SessionID is the Agent session.
	SessionID string `uri:"agentSessionID" binding:"required"`
}

// AgentEntriesQuery queries the current input or the entire session.
type AgentEntriesQuery struct {
	// InputEntryID restricts messages to the specified call; empty selects the entire Session.
	InputEntryID string `form:"inputEntryID"`
}

// AgentSessionsResp lists independent contexts; messages are queried by SessionID.
type AgentSessionsResp struct {
	// Pagination describes available paging directions; cursors are omitted for directions with no more records.
	Pagination PaginationResp `json:"pagination" binding:"required"`
	// Items is the current page.
	Items []AgentSessionResp `json:"items" binding:"required"`
}

// AgentMessageResp is a protocol-independent conversation message.
type AgentMessageResp struct {
	// ToolKind distinguishes custom results from function results.
	ToolKind string `json:"toolKind,omitempty"`
	// ToolTransport retains the actual transport of the paired call.
	ToolTransport string `json:"toolTransport,omitempty"`

	// Role is user, assistant, tool, or host validation feedback.
	Role string `json:"role" enums:"user,assistant,tool,host"`
	// Parts contains ordered content blocks.
	Parts []AgentPartResp `json:"parts" binding:"required"`
	// Origin is the producer of an assistant message; omitted for manually constructed assistant messages.
	Origin *AgentOriginResp `json:"origin,omitempty"`
	// ToolCallID is the model call identity for a tool message.
	ToolCallID string `json:"toolCallID,omitempty"`
	// ToolName is the tool name for a tool message.
	ToolName string `json:"toolName,omitempty"`
	// IsError indicates that a tool message represents an unfinished tool call or a missing execution record.
	IsError bool `json:"isError,omitempty"`
}

// AgentPartResp is a content block within a message.
type AgentPartResp struct {
	// Type is text, media, reasoning, or tool_call; reasoning is not intended for end users.
	Type string `json:"type" enums:"text,media,reasoning,tool_call"`
	// Text is the visible text for text and reasoning.
	Text string `json:"text,omitempty"`
	// Media is the stable reference for media.
	Media *AgentMediaRefResp `json:"media,omitempty"`
	// ToolCall is the call for tool_call; calls with incomplete arguments in interrupted streams are omitted.
	ToolCall *AgentToolCallResp `json:"toolCall,omitempty"`
	// Native is the original item in the producer's protocol, for auditing only.
	Native jsontext.Value `json:"native,omitzero" swaggertype:"object"`
	// Unread is why media was not passed to the model; appears only in request snapshots. Omission means it was read or has not undergone outbound preparation.
	Unread string `json:"unread,omitempty"`
}

// AgentOriginResp identifies the protocol, provider, and upstream model that produced an assistant message.
type AgentOriginResp struct {
	// Protocol is the wire protocol adapter.
	Protocol string `json:"protocol"`
	// ProviderID is the provider reference name.
	ProviderID string `json:"providerID"`
	// Model is the upstream model name actually sent.
	Model string `json:"model"`
}

// AgentMediaRefResp is a stable media reference in a message, without transport content.
type AgentMediaRefResp struct {
	// URL is a stable file reference.
	URL string `json:"url"`
	// ChannelID is the source Channel; omitted for shared files.
	ChannelID string `json:"channelID,omitempty"`
	// Type is the media category.
	Type string `json:"type"`
	// Name is the filename or display name.
	Name string `json:"name,omitempty"`
	// MIMEType is the media MIME type.
	MIMEType string `json:"mimeType,omitempty"`
}

// AgentToolCallResp is a function call requested by the model.
type AgentToolCallResp struct {
	// Kind is function (also the omitted value) or custom.
	Kind string `json:"kind,omitempty"`
	// Input is custom raw input, retained without JSON argument escaping.
	Input string `json:"input,omitempty"`
	// Transport is the actual provider protocol or assistant_text.
	Transport string `json:"transport,omitempty"`

	// ID is the provider call identity, or a host-generated ID for assistant_text transport.
	ID string `json:"id"`
	// Name is the tool name.
	Name string `json:"name"`
	// Arguments is the function argument object.
	Arguments jsontext.Value `json:"arguments,omitzero" swaggertype:"object"`
}

// AgentRequestResp is a snapshot of a model request: protocol parameters and ordered neutral messages.
type AgentRequestResp struct {
	// Parameters contains the actual request's protocol parameters without conversation fields or keys.
	Parameters jsontext.Value `json:"parameters" swaggertype:"object"`
	// Messages contains the ordered messages actually sent; see truncated for trimmed items.
	Messages []AgentMessageResp `json:"messages" binding:"required"`
	// Truncated contains zero-based positions in messages trimmed by the host; complete tool results remain readable.
	Truncated []int `json:"truncated,omitempty"`
}

// AgentUsageResp is normalized token usage; unreported fields are 0.
type AgentUsageResp struct {
	// Input is all input, including cache reads and writes.
	Input int64 `json:"input"`
	// Output is all output, including reasoning.
	Output int64 `json:"output"`
	// CacheRead is the cache-hit portion of Input.
	CacheRead int64 `json:"cacheRead"`
	// CacheWrite is the portion of Input written to the cache.
	CacheWrite int64 `json:"cacheWrite"`
	// Reasoning is the reasoning portion of Output.
	Reasoning int64 `json:"reasoning"`
	// Total is the total reported by the provider.
	Total int64 `json:"total"`
}

// AgentMediaResp contains the stable media source and transport method for this request.
type AgentMediaResp struct {
	// URL is a stable file reference.
	URL string `json:"url"`
	// ChannelID is the source Channel; may be empty for shared files.
	ChannelID string `json:"channelID,omitempty"`
	// Type is the media category.
	Type string `json:"type"`
	// Transport is url, base64, or unread.
	Transport string `json:"transport"`
}

// AgentExecutionResp describes the loop configuration and result for an input; a successful model request does not imply a successful loop.
type AgentExecutionResp struct {
	// Config freezes the model, instructions, tools, and other configuration for this input; references is an audit map of local references provided by the host and is not sent to the model. It contains no raw credentials; a reused session uses the new call's configuration.
	Config jsontext.Value `json:"config" swaggertype:"object"`
	// Status is the Agent loop status, including its output validation and tool execution; identity checks, data consolidation, and writes performed by the host after the loop are reflected in Step.status.
	Status string `json:"status" enums:"running,awaiting_input,succeeded,failed,canceled,interrupted"`
	// Error describes a loop failure; empty if there is no error.
	Error string `json:"error"`
	// StartedAt is when this execution started, in Local with a time zone offset.
	StartedAt time.Time `json:"startedAt" format:"date-time"`
	// FinishedAt is when this execution ended; zero time if it has not ended.
	FinishedAt time.Time `json:"finishedAt" format:"date-time"`
	// OutputEntryIDs contains the message TypeIDs of the final model response, readable through message details in the same session.
	OutputEntryIDs []string `json:"outputEntryIDs"`
	// Limitations describes execution limits such as trimmed tool results or incomplete material; it is not a measure of successful coverage.
	Limitations []string `json:"limitations"`
}

// AgentCompactionResp describes the coverage boundary used by a successful summary; original messages remain queryable.
type AgentCompactionResp struct {
	// PinnedEntryIDs contains the original input and steer messages retained for this call, not replaced by the summary.
	PinnedEntryIDs []string `json:"pinnedEntryIDs"`
	// CoveredThroughSeq is the last original sequence number covered by the summary; later messages remain in context.
	CoveredThroughSeq int64 `json:"coveredThroughSeq"`
	// TokensBefore estimates tokens for the entire request before compaction, not provider billing usage.
	TokensBefore int64 `json:"tokensBefore"`
	// TokensAfter estimates tokens for the entire request after compaction, not provider billing usage.
	TokensAfter int64 `json:"tokensAfter"`
}

// AgentEntryURI selects a globally unique agent entry.
type AgentEntryURI struct {
	// EntryID is the message TypeID.
	EntryID string `uri:"entryID" binding:"required"`
}
