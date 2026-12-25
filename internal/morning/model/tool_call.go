package model

import (
	"context"
	"encoding/json/jsontext"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// ErrPluginSendDenied indicates a message.before_send plugin hook denied sending a message.
var ErrPluginSendDenied = errors.Define("plugin.denied", errors.PermissionDenied, "Message send denied by plugin", "")

type (
	toolCallerKey       struct{}
	toolViaKey          struct{}
	outboxIDKey         struct{}
	beforeSendHookKey   struct{}
	beforeSendFreezeKey struct{}
)

// BeforeSendResult holds the post-hook message contents and deterministic hook revision for message.before_send.
type BeforeSendResult struct {
	Contents     jsontext.Value
	Replaced     bool
	HookRevision string
}

// BeforeSendFreezeFunc persists the frozen final contents and hook revision strictly before network delivery.
type BeforeSendFreezeFunc func(ctx context.Context, finalContents jsontext.Value, hookRevision string) error

// WithBeforeSendFreeze attaches a pre-network freeze callback invoked after message.before_send hooks complete.
func WithBeforeSendFreeze(ctx context.Context, fn BeforeSendFreezeFunc) context.Context {
	return context.WithValue(ctx, beforeSendFreezeKey{}, fn)
}

// BeforeSendFreezeFrom reads the pre-network freeze callback attached to ctx, if any.
func BeforeSendFreezeFrom(ctx context.Context) BeforeSendFreezeFunc {
	fn, _ := ctx.Value(beforeSendFreezeKey{}).(BeforeSendFreezeFunc)
	return fn
}

// WithToolVia tags a context with the transport origin (e.g. "link") for downstream guards.
func WithToolVia(ctx context.Context, via string) context.Context {
	return context.WithValue(ctx, toolViaKey{}, via)
}

// ToolViaFrom reads the transport origin tag attached to ctx.
func ToolViaFrom(ctx context.Context) string {
	value, _ := ctx.Value(toolViaKey{}).(string)
	return value
}

// WithOutboxID attaches the originating Outbox task ID to a send context.
func WithOutboxID(ctx context.Context, outboxID string) context.Context {
	return context.WithValue(ctx, outboxIDKey{}, outboxID)
}

// OutboxIDFrom reads the originating Outbox task ID from ctx, if any.
func OutboxIDFrom(ctx context.Context) string {
	value, _ := ctx.Value(outboxIDKey{}).(string)
	return value
}

// WithBeforeSendHook marks ctx as executing inside a message.before_send hook for re-entrancy protection.
func WithBeforeSendHook(ctx context.Context) context.Context {
	return context.WithValue(ctx, beforeSendHookKey{}, true)
}

// InBeforeSendHook reports whether ctx is currently executing inside a message.before_send hook.
func InBeforeSendHook(ctx context.Context) bool {
	value, _ := ctx.Value(beforeSendHookKey{}).(bool)
	return value
}

// BeforeSendInput is the payload passed to message.before_send hooks.
type BeforeSendInput struct {
	ChannelID       string         `json:"channelID"`
	ChannelType     string         `json:"channelType"`
	SessionID       string         `json:"sessionID"`
	SubsessionID    string         `json:"subsessionID,omitempty"`
	Contents        jsontext.Value `json:"contents"`
	CallerKind      string         `json:"callerKind"`
	CallerID        string         `json:"callerID"`
	OutboxID        string         `json:"outboxID,omitempty"`
	Via             string         `json:"via,omitempty"`
	AnchorMessageID string         `json:"-"`
	Options         jsontext.Value `json:"-"`
}

// ToolCaller is host-provided log attribution; it grants no access and stores no credentials.
type ToolCaller struct {
	Kind string
	ID   string
}

// WithToolCaller preserves log attribution determined by the business entry point for downstream calls.
func WithToolCaller(ctx context.Context, kind, id string) context.Context {
	return context.WithValue(ctx, toolCallerKey{}, ToolCaller{Kind: kind, ID: id})
}

// ToolCallerFrom reads the host identity; zero means the call entry point has not provided an identity yet.
func ToolCallerFrom(ctx context.Context) ToolCaller {
	value, _ := ctx.Value(toolCallerKey{}).(ToolCaller)
	return value
}

// ToolCall stores the final summary of a tool call, not frame-by-frame events.
type ToolCall struct {
	// ID is the UUIDv7 call primary key.
	ID base.ToolCallID `json:"id" gorm:"column:id;type:text;primaryKey;index:idx_tool_call_channel,priority:2;index:idx_tool_call_name,priority:2;index:idx_tool_call_caller,priority:3"`
	// ChannelID is the trusted source identity.
	ChannelID base.ChannelID `json:"channelID" gorm:"column:channel_id;type:text;not null;index:idx_tool_call_channel,priority:1"`
	// Name is the tool name actually called.
	Name string `json:"name" gorm:"column:name;type:text;not null;index:idx_tool_call_name,priority:1"`
	// CallerKind distinguishes local_admin, apikey, internal, agent_run, script_call, direct_send, task, and chat.
	CallerKind string `json:"callerKind" gorm:"column:caller_kind;type:text;not null;index:idx_tool_call_caller,priority:1"`
	// CallerID never stores the plaintext API key.
	CallerID string `json:"callerID" gorm:"column:caller_id;type:text;not null;default:'';index:idx_tool_call_caller,priority:2"`
	// Arguments contains raw arguments truncated at UTF-8 boundaries to at most 64 KiB.
	Arguments string `json:"arguments" gorm:"column:arguments;type:text;not null"`
	// ArgumentsSize is the byte count before truncation.
	ArgumentsSize int64 `json:"argumentsSize" gorm:"column:arguments_size;type:bigint;not null"`
	// Status is running, succeeded, or failed.
	Status string `json:"status" gorm:"column:status;type:text;not null"`
	// ErrorCode is the stable application error code; it is empty on success.
	ErrorCode string `json:"errorCode,omitempty" gorm:"column:error_code;type:text;not null;default:''"`
	// Error stores only safe text.
	Error string `json:"error,omitempty" gorm:"column:error;type:text;not null;default:''"`
	// Result is JSON data or the final SSE summary, limited to 64 KiB.
	Result string `json:"result" gorm:"column:result;type:text;not null;default:''"`
	// ResultSize is the original byte count of JSON data or all SSE data.
	ResultSize int64 `json:"resultSize" gorm:"column:result_size;type:bigint;not null;default:0"`
	// Stream is this request's mode, not a declaration of support.
	Stream bool `json:"stream" gorm:"column:stream;type:boolean;not null;default:false"`
	// StartedAt is the execution start time.
	StartedAt time.Time `json:"startedAt" gorm:"column:started_at;type:time"`
	// FinishedAt is zero while unfinished.
	FinishedAt time.Time `json:"finishedAt,omitzero" gorm:"column:finished_at;type:time"`
	// DurationMs is the final duration.
	DurationMs int64 `json:"durationMs" gorm:"column:duration_ms;type:bigint;not null;default:0"`
}

// TableName fixes the physical call log table name.
func (ToolCall) TableName() string { return "tool_calls" }

// ToolCallFilter uses a half-open range of call start times.
type ToolCallFilter struct {
	// ChannelIDs restricts the query before pagination; nil means unrestricted.
	ChannelIDs []string
	ChannelID  string
	Name       string
	Status     string
	CallerKind string
	CallerID   string
	Start      time.Time
	End        time.Time
}

// ChannelTool is an internal declaration cache value that is not persisted.
type ChannelTool struct {
	ChannelID      base.ChannelID
	Name           string
	Title          string
	Description    string
	InputSchema    jsontext.Value
	OutputSchema   jsontext.Value
	TimeoutSeconds int
	ReadOnly       bool
	Stream         bool
	Online         bool
}

// ToolInvocation contains authorized arguments used by all callers.
type ToolInvocation struct {
	CallID     base.ToolCallID
	ChannelID  base.ChannelID
	Name       string
	Arguments  jsontext.Value
	Stream     bool
	Detach     bool
	CallerKind string
	CallerID   string
}

// ToolFrame is an internal SSE transfer value.
type ToolFrame struct {
	ID    int
	Event string
	Data  jsontext.Value
}
