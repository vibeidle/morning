package model

import (
	"encoding/json/jsontext"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// Chat permission modes govern which operations Chat (and Chat-originated background Runs) may execute.
const (
	ChatPermissionReadOnly   = "read_only"
	ChatPermissionStandard   = "standard"
	ChatPermissionFullAccess = "full_access"
)

// NormalizeChatPermissionMode validates a Chat permission mode, mapping empty to ChatPermissionStandard.
func NormalizeChatPermissionMode(raw string) (string, error) {
	switch raw {
	case "", ChatPermissionStandard:
		return ChatPermissionStandard, nil
	case ChatPermissionReadOnly, ChatPermissionFullAccess:
		return raw, nil
	default:
		return "", errors.ErrInvalidArgument.New("permissionMode must be read_only, standard, or full_access")
	}
}

// ChatProjectionVersion marks BuiltinMessageData payloads with complete inline notices and callCards.
const ChatProjectionVersion = 2

// ChatInstructionsVersion versions the frozen system instructions stored in chat_sessions.frozen_context.
// Incrementing it forces legacy sessions to recompute frozen_context on their next turn.
const ChatInstructionsVersion = 9

// ChatStartOptions holds optional per-turn overrides passed to Chat Start.
type ChatStartOptions struct {
	// PermissionMode overrides the turn's permission tier when non-empty.
	PermissionMode string
}

// ChatStartOption configures optional per-turn overrides on Chat Start.
type ChatStartOption func(*ChatStartOptions)

// WithChatPermissionMode overrides the permission tier for the started Chat turn.
func WithChatPermissionMode(mode string) ChatStartOption {
	return func(o *ChatStartOptions) {
		o.PermissionMode = mode
	}
}

// TurnToolSummaryItem aggregates calls to one tool in first-appearance order within a turn.
type TurnToolSummaryItem struct {
	Kind   string `json:"kind,omitempty"`
	Name   string `json:"name"`
	Count  int    `json:"count"`
	Failed int    `json:"failed,omitempty"`
}

// TurnToolSummary provides a compact ordered summary of tool calls in BuiltinMessageData so collapsed turns need no submessage fetch.
type TurnToolSummary struct {
	Items       []TurnToolSummaryItem `json:"items"`
	TotalTools  int                   `json:"totalTools"`
	FailedTools int                   `json:"failedTools,omitempty"`
}

// ChatSessionUpdate partially updates morning chat session metadata; nil fields are preserved.
type ChatSessionUpdate struct {
	// BotID binds a newly created conversation to a Bot; empty means the global Morning chat.
	BotID *string
	// Name updates the conversation title; empty string resets to unnamed.
	Name *string
	// ModelID updates the session's logical model or provider/model reference; empty string resets to follow default.
	ModelID *string
	// Reasoning updates the session's preferred reasoning effort level; empty string means Auto.
	Reasoning *string
	// FastMode toggles priority-speed mode for this session.
	FastMode *bool
}

// ProjectedCall summarizes one surfaced tool call in BuiltinMessageData so collapsed turns need no submessage fetch.
type ProjectedCall struct {
	// BlockID is the submessage block ID within the reply segment.
	BlockID string `json:"blockID"`
	// Step is the model entry ID for patch argument recovery.
	Step string `json:"step,omitempty"`
	// CallID is the tool call correlation ID.
	CallID string `json:"callID,omitempty"`
	// Name is the called tool name.
	Name string `json:"name"`
	// Status is the terminal tool block status.
	Status string `json:"status,omitempty"`
	// Arguments carries bounded call arguments when required to render the summary card.
	Arguments jsontext.Value `json:"arguments,omitempty"`
	// ArgumentsTruncated reports whether Arguments was truncated or omitted for budget.
	ArgumentsTruncated bool `json:"argumentsTruncated,omitempty"`
	// Output carries bounded tool output when required to render the summary card.
	Output string `json:"output,omitempty"`
	// OutputTruncated reports whether Output was truncated or omitted for budget.
	OutputTruncated bool `json:"outputTruncated,omitempty"`
	// Outcome carries structured execution outcome metadata (for example "unknown" when a dispatched MCP call failed with uncertain remote effect).
	Outcome string `json:"outcome,omitempty"`
	// TruncatedBytes records how many bytes were omitted when model-facing tool output was head+tail truncated.
	TruncatedBytes int `json:"truncatedBytes,omitempty"`
	// ScriptReceiptID links to the persisted script call receipt tree.
	ScriptReceiptID string `json:"scriptReceiptID,omitempty"`
	// Targets lists accepted workspace targets for this call.
	Targets []ExecutionTarget `json:"targets,omitempty"`
}

// ChatConfig is the default configuration for instance management Chat, persisted in a named setting.
type ChatConfig struct {
	// ModelID is the logical model; empty uses the instance default.
	ModelID string `json:"modelID"`
	// Reasoning is the explicit reasoning effort override; empty uses the model or provider default.
	Reasoning string `json:"reasoning,omitempty"`
	// FastMode requests priority-speed mode by default for new sessions when supported.
	FastMode bool `json:"fastMode,omitempty"`
	// PermissionMode governs which operations Chat may execute: read_only, standard (default), or full_access.
	PermissionMode string `json:"permissionMode,omitempty"`
	// RecentMessages is the recent conversation count; 0 uses 20.
	RecentMessages int64 `json:"recentMessages"`
	// MaxSteps is the model turn limit; 0 uses 32.
	MaxSteps int64 `json:"maxSteps"`
	// TimeoutSeconds is this turn's time limit; 0 uses 1800 seconds.
	TimeoutSeconds int64 `json:"timeoutSeconds"`
}

// ChatChanges replaces only the top-level configuration fields provided; nil means omitted.
type ChatChanges struct {
	// ModelID is the logical model.
	ModelID *string
	// Reasoning overrides the reasoning effort level; empty restores model/provider default.
	Reasoning *string
	// FastMode updates the default priority-speed mode for new sessions.
	FastMode *bool
	// PermissionMode updates the instance Chat permission tier (read_only, standard, or full_access).
	PermissionMode *string
	// RecentMessages is the recent message count.
	RecentMessages *int64
	// MaxSteps is the model turn count.
	MaxSteps *int64
	// TimeoutSeconds is the execution time limit.
	TimeoutSeconds *int64
}

// BuiltinMessageData links messages to tasks produced in this turn; only ReplyTo links reply segments to input.
type BuiltinMessageData struct {
	// RunID identifies the background task delivery source; it is empty for Chat.
	RunID base.RunID `json:"runID,omitempty"`
	// TaskIDs lists tasks created or modified in this turn; it is empty when no such operation occurred.
	TaskIDs []base.TaskID `json:"taskIDs"`
	// RunIDs lists executions started or viewed in this turn for later conversation queries; it grants no access permissions.
	RunIDs []base.RunID `json:"runIDs,omitempty"`
	// ResultFiles contains result attachments, which remain globally shared.
	ResultFiles []base.FileID `json:"resultFiles"`
	// Turn is the standard summary of an assistant turn; it is nil for user messages and task deliveries.
	Turn *TurnSummary `json:"turn,omitempty"`
	// Notices carries short runtime notice texts so collapsed turns need no submessage fetch.
	Notices []string `json:"notices,omitempty"`
	// CallCards carries projected tool call summaries surfaced outside collapsed turns.
	CallCards []ProjectedCall `json:"callCards,omitempty"`
	// ToolSummary summarizes tool calls in first-appearance order (excluding ask_user) so collapsed turns need no submessage fetch.
	ToolSummary *TurnToolSummary `json:"toolSummary,omitempty"`
	// ProjectionVersion >= 2 guarantees Notices and CallCards are complete in payload.
	ProjectionVersion int `json:"projectionVersion,omitempty"`
}

// TurnSummary summarizes payload.turn of a reply segment for the collapsed console view only; message status supplies runtime state.
type TurnSummary struct {
	// StartedAt is the acceptance time.
	StartedAt time.Time `json:"startedAt"`
	// DurationMs is the total duration in a terminal state, or the elapsed duration at write time when running.
	DurationMs int64 `json:"durationMs"`
	// Model is the actual model; empty means unknown.
	Model string `json:"model,omitempty"`
	// Error is a safe error summary; it is empty on success.
	Error string `json:"error,omitempty"`
	// Usage is accumulated usage across model calls; nil means not reported.
	Usage *TurnUsage `json:"usage,omitempty"`
	// Stats contains step statistics for this segment; it is nil when running.
	Stats *TurnStats `json:"stats,omitempty"`
	// ChangedFileCount is the total number of changed files; 0 means no changes.
	ChangedFileCount int64 `json:"changedFileCount"`
}

// TurnUsage is normalized usage; Input includes cache reads and writes, and Output includes reasoning.
type TurnUsage struct {
	// Input is all input usage.
	Input int64 `json:"input"`
	// Output is all output usage.
	Output int64 `json:"output"`
	// CacheRead is the cache read portion of Input.
	CacheRead int64 `json:"cacheRead"`
	// CacheWrite is the cache write portion of Input.
	CacheWrite int64 `json:"cacheWrite"`
	// Reasoning is the reasoning portion of Output.
	Reasoning int64 `json:"reasoning"`
	// Total is total usage.
	Total int64 `json:"total"`
}

// TurnStats counts steps by category.
type TurnStats struct {
	// Steps is the total step count.
	Steps int64 `json:"steps"`
	// Texts counts text segments.
	Texts int64 `json:"texts"`
	// Reasoning counts reasoning segments.
	Reasoning int64 `json:"reasoning"`
	// Tools counts tool calls.
	Tools int64 `json:"tools"`
	// FailedTools counts failed tool calls.
	FailedTools int64 `json:"failedTools"`
	// Kinds counts by tool kind, omitting zero values.
	Kinds map[string]int64 `json:"kinds,omitempty"`
}

// ChatEvent is a public increment for one send request; it does not enter the global message event bus.
type ChatEvent struct {
	// Type is submessage, submessage.delta, or message; the HTTP layer generates sent, done, and error.
	Type string
	// Submessage is the complete submessage state, provided only for submessage events.
	Submessage *Submessage
	// SubmessageID identifies the submessage for submessage.delta.
	SubmessageID string
	// MessageID identifies the reply segment message for submessage and submessage.delta.
	MessageID string
	// BlockType is text or reasoning for submessage.delta.
	BlockType string
	// Delta is the text segment appended by submessage.delta.
	Delta string
	// Message is the complete saved message (user or turn), provided only for message events.
	Message *ChatMessage
}

// ChatExecution locates the result returned after sending a message; it is not a separate execution table.
type ChatExecution struct {
	// AgentSessionID identifies the Agent session for model context.
	AgentSessionID base.AgentSessionID
	// InputEntryID identifies this input message.
	InputEntryID base.AgentEntryID
	// ChannelID identifies the IM Channel.
	ChannelID base.ChannelID
	// SessionID identifies the IM session.
	SessionID string
	// InputMessageID identifies the triggering user message saved by the morning chat; it is empty for external Chat.
	InputMessageID string
	// InputTime is the save time of the triggering user message; it is zero for external Chat.
	InputTime time.Time
	// InputMedia contains the normalized attachments admitted with the triggering input message.
	InputMedia []base.Media
	// MessageID identifies this turn's message in the morning chat; it is empty for external Chat.
	MessageID string
}

// ChatTools are the frozen first-turn declarations of every management Chat turn; all other tools are reached through search and call.
// Derived from DirectTools to keep a single source of truth.
var ChatTools = func() []base.ToolID {
	ids := make([]base.ToolID, len(DirectTools))
	for i, id := range DirectTools {
		ids[i] = base.ToolID(id)
	}
	return ids
}()

// ChatFrozenContext is what a Chat session freezes on its first turn so later turns reuse the same prompt prefix.
type ChatFrozenContext struct {
	// InstructionsVersion tracks the instruction template version; mismatches trigger automatic refresh.
	InstructionsVersion int `json:"instructionsVersion,omitempty"`
	// Instructions is the complete model instructions text, byte-identical for every turn of the session.
	Instructions string `json:"instructions"`
	// Capabilities is the dynamic capability map the instructions describe; later turns report changes against it.
	Capabilities CapabilityMap `json:"capabilities"`
}
