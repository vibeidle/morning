// Package model defines persistent Agent session and entry records.
package model

import (
	"encoding/json/jsontext"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// Entry is an independent message record; input processing receipts do not create artificial lifecycle messages.
type Entry struct {
	// ID is the entry TypeID.
	ID base.AgentEntryID `json:"id" gorm:"column:id;type:text;primaryKey"`
	// SessionID identifies the owning Agent session.
	SessionID base.AgentSessionID `json:"sessionID" gorm:"column:session_id;type:text;not null;uniqueIndex:idx_agent_seq,priority:1"`
	// Seq orders entries within an Agent session without relying on ID ordering.
	Seq int64 `json:"seq" gorm:"column:seq;type:bigint;not null;uniqueIndex:idx_agent_seq,priority:2"`
	// InputEntryID is the first actual input of this call; there is no separate LoopID.
	InputEntryID base.AgentEntryID `json:"inputEntryID" gorm:"column:input_entry_id;type:text;index"`
	// HostMessageID correlates supplementary input with its host message without exposing host identity in the Agent API.
	HostMessageID string `json:"-" gorm:"column:host_message_id;type:text;index:,where:host_message_id <> ''"`
	// ConsumedBy identifies the model request that consumed a durable steer; acceptance order is not the reply-segment boundary.
	ConsumedBy base.AgentEntryID `json:"-" gorm:"column:consumed_by;type:text"`
	// Kind is message, compaction, or a Chat restart notice.
	Kind string `json:"kind" gorm:"column:kind;type:text;not null"`
	// Role is user, assistant, or tool; it is empty for compaction.
	Role string `json:"role" gorm:"column:role;type:text;not null"`
	// Source is input, steer, or a model/tool source.
	Source string `json:"source" gorm:"column:source;type:text;not null"`
	// RunID is an optional task origin and does not determine the cleanup boundary.
	RunID base.RunID `json:"runID" gorm:"column:run_id;type:text;index"`
	// StepRunID is an optional business step origin.
	StepRunID base.StepRunID `json:"stepRunID" gorm:"column:step_run_id;type:text;index"`
	// ContentID references the content of the complete protocol item array.
	ContentID base.TraceContentID `json:"contentID" gorm:"column:content_id;type:text"`
	// RequestContentID references the actual model request or tool definition/argument snapshot.
	RequestContentID base.TraceContentID `json:"requestContentID" gorm:"column:request_content_id;type:text"`
	// ModelContentID references the transformed tool result; when empty, the full result is used.
	ModelContentID base.TraceContentID `json:"modelContentID" gorm:"column:model_content_id;type:text"`
	// AssistantEntryID identifies the message that initiated the tool call.
	AssistantEntryID base.AgentEntryID `json:"assistantEntryID" gorm:"column:assistant_entry_id;type:text"`
	// ProviderCallID is the call correlation ID; assistant-text calls use a host-generated ID, never a fabricated provider item.
	ProviderCallID string `json:"providerCallID" gorm:"column:provider_call_id;type:text"`
	// ToolID is the actual tool name.
	ToolID string `json:"toolID" gorm:"column:tool_id;type:text"`
	// ModelID is the logical model for this call.
	ModelID string `json:"modelID" gorm:"column:model_id;type:text"`
	// ProviderID is the actual provider for this call.
	ProviderID string `json:"providerID" gorm:"column:provider_id;type:text;index:idx_agent_usage,priority:1"`
	// ForwardID is the requested remote model.
	ForwardID string `json:"forwardID" gorm:"column:forward_id;type:text;index:idx_agent_usage,priority:2"`
	// ReportedModel is the model reported by the provider.
	ReportedModel string `json:"reportedModel" gorm:"column:reported_model;type:text"`
	// ProviderRequestID is the provider response identity.
	ProviderRequestID string `json:"providerRequestID" gorm:"column:provider_request_id;type:text"`
	// Usage is the raw provider usage; unknown usage is SQL NULL.
	Usage sqltype.JSON `json:"usage" gorm:"column:usage;type:json"`
	// Metadata retains the provider response envelope, including termination reasons, without duplicating output.
	Metadata sqltype.JSON `json:"metadata" gorm:"column:metadata;type:json"`
	Hooks    sqltype.JSON `json:"hooks" gorm:"column:hooks;type:json"`
	// Status is the current message processing status; unused steer is unconsumed and is not inherited by the next call. The input's loop result is stored in Execution.
	Status string `json:"status" gorm:"column:status;type:text;index"`
	// Error is the known failure information.
	Error string `json:"error" gorm:"column:error;type:text"`
	// Deferred holds host-confirmed input and its immutable call binding.
	Deferred sqltype.JSON `json:"deferred" gorm:"column:deferred;type:json"`
	// Execution contains the configuration snapshot and processing receipt for the first input; it is empty for other entries.
	Execution sqltype.JSON `json:"execution" gorm:"column:execution;type:json"`
	// CancelRequested records explicit cancellation independently of loop-owned checkpoint writes.
	CancelRequested bool `json:"-" gorm:"column:cancel_requested;type:boolean;not null;default:false"`
	// Compaction holds coverage boundaries and budgets, only for compaction entries.
	Compaction sqltype.JSON `json:"compaction" gorm:"column:compaction;type:json"`
	// StartedAt is the operation start time in UTC.
	StartedAt time.Time `json:"startedAt" gorm:"column:started_at;type:time"`
	// FinishedAt is the operation end time in UTC; it is zero while running.
	FinishedAt time.Time `json:"finishedAt" gorm:"column:finished_at;type:time"`
	// CreatedAt is the entry creation time in UTC.
	CreatedAt time.Time `json:"createdAt" gorm:"column:created_at;type:time;not null"`
}

// TableName returns the fixed table name.
func (Entry) TableName() string { return "agent_session_entries" }

type HookRecord struct {
	Package     string         `json:"package"`
	Epoch       string         `json:"epoch"`
	Point       string         `json:"point"`
	Decision    string         `json:"decision"`
	Ms          int64          `json:"ms"`
	Step        int64          `json:"step,omitzero"`
	StartedAt   time.Time      `json:"startedAt,omitzero"`
	FinishedAt  time.Time      `json:"finishedAt,omitzero"`
	WriteStatus string         `json:"writeStatus,omitempty"`
	Writes      []HookWrite    `json:"writes,omitempty"`
	Revision    string         `json:"revision,omitempty"`
	Output      jsontext.Value `json:"output,omitempty"`
	Rejection   string         `json:"rejection,omitempty"`
	Canceled    bool           `json:"canceled,omitzero"`
}

type HookWrite struct {
	Operation string                `json:"operation"`
	CallID    string                `json:"callID"`
	RequestID string                `json:"requestID,omitempty"`
	RowIDs    []base.WorkspaceRowID `json:"rowIDs,omitempty"`
}

// Execution is a processing receipt for actual input, not a separate execution resource.
type Execution struct {
	// Config is the effective configuration for this call, excluding secrets.
	Config jsontext.Value `json:"config"`
	// Status is running, awaiting_input, succeeded, failed, canceled, or interrupted.
	Status string `json:"status"`
	// Error is the loop error, including output validation failures after a successful model call.
	Error string `json:"error"`
	// StartedAt is the start of this call.
	StartedAt time.Time `json:"startedAt"`
	// FinishedAt is the end of this call; it is zero until the call ends.
	FinishedAt time.Time `json:"finishedAt"`
	// OutputEntryIDs locates the final model response.
	OutputEntryIDs []base.AgentEntryID `json:"outputEntryIDs"`
	// Limitations describes limitations of the input material.
	Limitations []string `json:"limitations"`
	// Checkpoint belongs only to turns that the Chat host can rebuild.
	Checkpoint *Checkpoint `json:"checkpoint,omitempty"`
}

type Checkpoint struct {
	Host         jsontext.Value    `json:"host"`
	Phase        string            `json:"phase"`
	ModelEntryID base.AgentEntryID `json:"modelEntryID,omitempty"`
	ToolEntryID  base.AgentEntryID `json:"toolEntryID,omitempty"`
	NextTool     int               `json:"nextTool"`
	Calls        []llm.ToolCall    `json:"calls,omitempty"`
	Feedback     bool              `json:"feedback,omitzero"`
	StepsLeft    int64             `json:"stepsLeft"`
	ToolsLeft    int               `json:"toolsLeft"`
	Deadline     time.Time         `json:"deadline,omitzero"`
	ResumeCount  int               `json:"resumeCount"`
	Retried      bool              `json:"retried,omitzero"`
	Failure      string            `json:"failure,omitempty"`
	Outcome      string            `json:"outcome,omitempty"`
}

const (
	PhaseModel    = "model"
	PhaseInFlight = "model_in_flight"
	PhaseResponse = "response"
	PhaseTools    = "tools"
	PhaseFinished = "finished"
)

// Compaction stores the covered prefix without deleting the original text.
type Compaction struct {
	// PinnedEntryIDs contains the current call's original goal and supplementary input, which the summary does not replace.
	PinnedEntryIDs []base.AgentEntryID `json:"pinnedEntryIDs"`
	// CoveredThroughSeq is the last original sequence number covered by the summary.
	CoveredThroughSeq int64 `json:"coveredThroughSeq"`
	// TokensBefore is the estimate before compaction, not billable usage.
	TokensBefore int64 `json:"tokensBefore"`
	// TokensAfter is the estimate for the entire input after compaction.
	TokensAfter int64 `json:"tokensAfter"`
}

// RequestSnapshot references content in actual input order, avoiding copying history on each round.
type RequestSnapshot struct {
	// InputEstimate breaks down the outgoing context estimate for comparison with provider Usage.
	InputEstimate llm.InputEstimate `json:"inputEstimate"`
	// Media records actual media transport methods; content positions retain stable references.
	Media []llm.MediaTransfer `json:"media,omitempty"`
	// Parameters is the request envelope, excluding input and credentials.
	Parameters jsontext.Value `json:"parameters"`
	// Inputs references the input items actually sent.
	Inputs []RequestPart `json:"inputs"`
	// Prepared retains the neutral request envelope needed to re-request an in-flight model step.
	Prepared *llm.Request `json:"prepared,omitempty"`
}

// RequestPart is an ordered protocol item in a request.
type RequestPart struct {
	// ContentID references the protocol item's content.
	ContentID base.TraceContentID `json:"contentID"`
	// Truncated reports whether this item was truncated.
	Truncated bool `json:"truncated"`
}

// Deferred kind, state, and approval decision constants (generic across hosts).
const (
	DeferredKindQuestion     = "question"
	DeferredKindToolApproval = "tool_approval"

	DeferredStatePending     = "pending"
	DeferredStateDispatching = "dispatching"
	DeferredStateAnswered    = "answered"
	DeferredStateCanceled    = "canceled"
	DeferredStateSuperseded  = "superseded"
	DeferredStateExpired     = "expired"

	DeferredDecisionApproveOnce    = "approve_once"
	DeferredDecisionApproveSession = "approve_session"
	DeferredDecisionReject         = "reject"
)

// Deferred binds a host-confirmed interaction (question or tool_approval) and its terminal receipt to the original caller and call.
type Deferred struct {
	Kind                  string            `json:"kind,omitempty"`
	Principal             string            `json:"principal"`
	HostSessionID         string            `json:"hostSessionID"`
	HostMessageID         string            `json:"hostMessageID"`
	Call                  llm.ToolCall      `json:"call"`
	Input                 jsontext.Value    `json:"input"`
	State                 string            `json:"state"`
	CallID                base.ToolCallID   `json:"callID,omitempty"`
	BotID                 base.BotID        `json:"botID,omitempty"`
	BotStopEpoch          int64             `json:"botStopEpoch,omitempty"`
	CancelRequested       bool              `json:"cancelRequested,omitempty"`
	DecisionRequestID     string            `json:"decisionRequestID,omitempty"`
	DecisionPayloadDigest string            `json:"decisionPayloadDigest,omitempty"`
	DecidedBy             string            `json:"decidedBy,omitempty"`
	DecisionMode          string            `json:"decisionMode,omitempty"`
	ToolID                string            `json:"toolID,omitempty"`
	ToolTitle             string            `json:"toolTitle,omitempty"`
	Op                    string            `json:"op,omitempty"`
	DescriptorDigest      string            `json:"descriptorDigest,omitempty"`
	AccountFingerprint    string            `json:"accountFingerprint,omitempty"`
	ArgsDigest            string            `json:"argsDigest,omitempty"`
	DisableSessionAllow   bool              `json:"disableSessionAllow,omitempty"`
	Result                jsontext.Value    `json:"result,omitempty"`
	ResumeEntryID         base.AgentEntryID `json:"resumeEntryID,omitempty"`
	ResumeError           string            `json:"resumeError,omitempty"`
}

// EffectiveKind returns "question" when Kind is empty for backward compatibility.
func (d Deferred) EffectiveKind() string {
	if d.Kind == "" {
		return DeferredKindQuestion
	}
	return d.Kind
}

// IsQuestion reports whether this Deferred entry is a user question card.
func (d Deferred) IsQuestion() bool {
	return d.EffectiveKind() == DeferredKindQuestion
}

// IsToolApproval reports whether this Deferred entry is an interactive tool approval card.
func (d Deferred) IsToolApproval() bool {
	return d.Kind == DeferredKindToolApproval
}

// IsBlocking reports whether this Deferred entry is currently awaiting input or actively dispatching.
func (d Deferred) IsBlocking() bool {
	return d.State == DeferredStatePending || d.State == DeferredStateDispatching
}
