package http

import (
	"encoding/json/jsontext"
	"time"
)

// RunResp is the public projection of an execution record.
type RunResp struct {
	// ID is the execution ID.
	ID string `json:"id" binding:"required"`

	// AutomationID is the originating Automation configuration; empty for executions started directly through the API or Chat.
	AutomationID string `json:"automationID" binding:"required"`

	// BotID is the Bot identity frozen at admission; omitted for runs without a Bot.
	BotID string `json:"botID,omitempty"`

	// BotName is the hydrated display name of the Bot frozen at admission; omitted when absent.
	BotName string `json:"botName,omitempty"`

	// ChannelID is the session's source Channel; empty for executions without a source session.
	ChannelID string `json:"channelID" binding:"required"`

	// SessionID is the source session, paired with ChannelID; empty for executions without a session.
	SessionID string `json:"sessionID" binding:"required"`

	// OriginKind is the launch source: api, chat, schedule, message, or event.
	OriginKind string `json:"originKind" binding:"required" enums:"api,chat,schedule,message,event"`

	// EventID is the originating durable event ID (evt_...) when launched from an event; omitted otherwise.
	EventID string `json:"eventID,omitempty"`

	// RunKind is the caller-determined execution category (analysis, bot, automation, manual, trial); omitted when empty.
	RunKind string `json:"runKind,omitempty" enums:"analysis,bot,automation,manual,trial"`

	// HasPrimaryReport indicates whether this Run produced a primary report document.
	HasPrimaryReport bool `json:"hasPrimaryReport,omitempty"`

	// ProducedAttentionCount is the count of unresolved Outbox drafts and pending_actions created by this Run.
	ProducedAttentionCount int64 `json:"producedAttentionCount,omitzero"`

	// Status is the admission or execution state. Partial indicates a usable result with incomplete coverage.
	Status string `json:"status" binding:"required" enums:"queued,claimed,running,succeeded,partial,failed,canceled,evicted,interrupted"`

	// Stage is the current or last workflow stage. Completion of a stage does not imply execution success.
	Stage string `json:"stage" binding:"required"`

	// CompletedSteps counts processed units in the current stage: messages for reading/reading_backup/partitioning, windows (including failures) for history, and respective work items for summarization and matching. It resets on stage changes and is not the overall success rate.
	CompletedSteps int64 `json:"completedSteps" binding:"required"`

	// TotalSteps is the current stage's total work items in the same units as completedSteps; -1 means unknown and cannot be used to calculate a percentage.
	TotalSteps int64 `json:"totalSteps" binding:"required"`

	// Error describes the execution failure; empty if there is no error.
	Error string `json:"error" binding:"required"`

	// Title is a persisted human-readable execution title; omitted when unset (such as unnamed Chat runs or older records).
	Title string `json:"title,omitempty"`

	// Summary is a concise single-line text or error summary persisted when the Run settles; omitted when unset.
	Summary string `json:"summary,omitempty"`

	// InsertedRows is the number of unique workspace rows inserted by committed writes in this Run; omitted when zero.
	InsertedRows int64 `json:"insertedRows,omitzero"`

	// Usage is the authoritative cumulative token usage across model calls in this Run; omitted when zero.
	Usage *AgentUsageResp `json:"usage,omitempty"`

	// AgentLoopSessionID identifies the underlying Agent loop session for continuable Agent Runs; omitted when absent.
	AgentLoopSessionID string `json:"agentLoopSessionID,omitempty"`

	// ContinuesRunID identifies the parent terminal Run continued by this Run; omitted when not a continuation.
	ContinuesRunID string `json:"continuesRunID,omitempty"`

	// DeadlineAt is the main execution deadline; omitted if total duration is unlimited. Terminal notifications use a separate timer.
	DeadlineAt time.Time `json:"deadlineAt,omitzero" format:"date-time"`

	// StartedAt is the execution start time, omitted before workflow startup.
	StartedAt time.Time `json:"startedAt,omitzero" format:"date-time"`

	// FinishedAt is the end time; omitted while running.
	FinishedAt time.Time `json:"finishedAt,omitzero" format:"date-time"`
}

// StepRunResp is the public projection of an execution record.
type StepRunResp struct {
	// Needs contains prerequisite step TypeIDs in the same Run, representing actual execution dependencies. They must finish before this step can start; step logic determines whether success is required.
	Needs []string `json:"needs"`
	// Input is the step's business input, returned only in step details and omitted from overviews.
	Input jsontext.Value `json:"input,omitzero" swaggertype:"object" extensions:"x-json-value"`
	// Output is the step's actual output, returned only in step details; message read steps use the StepMessagesResp shape.
	Output jsontext.Value `json:"output,omitzero" swaggertype:"object" extensions:"x-json-value"`
	// AgentSessions contains Sessions and initial inputs called by this step, ordered by input creation; an empty array for purely programmatic steps. A step may have multiple loops.
	AgentSessions []AgentInputResp `json:"agentSessions"`
	// ID is the actual step ID.
	ID string `json:"id" binding:"required"`

	// RunID is the owning execution.
	RunID string `json:"runID" binding:"required"`

	// Name is the step name, such as read, analyze chunk 3, or second-level summary.
	Name string `json:"name" binding:"required"`

	// Status is this business step's status: pending (not started), running, succeeded, failed, skipped (not executed), or canceled; it includes business validation and write results after the model call.
	Status string `json:"status" binding:"required" enums:"pending,running,succeeded,failed,skipped,canceled"`

	// Error is the failure reason; empty if there is no error.
	Error string `json:"error" binding:"required"`

	// StartedAt is the actual start time; omitted before execution.
	StartedAt time.Time `json:"startedAt,omitzero" format:"date-time"`

	// FinishedAt is the end time; omitted if not finished.
	FinishedAt time.Time `json:"finishedAt,omitzero" format:"date-time"`
}

// RunProducedAttentionResp describes an unresolved Outbox draft/attention task or pending_action produced by a Run.
type RunProducedAttentionResp struct {
	Kind   string `json:"kind" binding:"required" enums:"outbox,pending_action"`
	ID     string `json:"id" binding:"required"`
	Title  string `json:"title" binding:"required"`
	Status string `json:"status" binding:"required"`
	Bucket string `json:"bucket,omitempty" enums:"outbox,action,attention"`
}

// RunDetailResp includes this execution's frozen, read-only configuration.
type RunDetailResp struct {
	// ScriptReceiptID identifies the actual installed invocation, not a workspace write.
	ScriptReceiptID string `json:"scriptReceiptID,omitempty"`
	// Targets are stable selected resources, not evidence of a saved row or document.
	Targets []ExecutionTargetResp `json:"targets,omitempty"`
	// ID is the execution ID.
	ID string `json:"id" binding:"required"`

	// AutomationID is the originating Automation configuration; empty for executions started directly through the API or Chat.
	AutomationID string `json:"automationID" binding:"required"`

	// BotID is the Bot identity frozen at admission; omitted for runs without a Bot.
	BotID string `json:"botID,omitempty"`

	// BotName is the hydrated display name of the Bot frozen at admission; omitted when absent.
	BotName string `json:"botName,omitempty"`

	// ChannelID is the session's source Channel; empty for executions without a source session.
	ChannelID string `json:"channelID" binding:"required"`

	// SessionID is the source session, paired with ChannelID; empty for executions without a session.
	SessionID string `json:"sessionID" binding:"required"`

	// OriginKind is the launch source: api, chat, schedule, message, or event.
	OriginKind string `json:"originKind" binding:"required" enums:"api,chat,schedule,message,event"`

	// EventID is the originating durable event ID (evt_...) when launched from an event; omitted otherwise.
	EventID string `json:"eventID,omitempty"`

	// RunKind is the caller-determined execution category (analysis, bot, automation, manual, trial); omitted when empty.
	RunKind string `json:"runKind,omitempty" enums:"analysis,bot,automation,manual,trial"`

	// HasPrimaryReport indicates whether this Run produced a primary report document.
	HasPrimaryReport bool `json:"hasPrimaryReport,omitempty"`

	// ProducedAttention lists unresolved Outbox drafts and pending_actions created by this Run.
	ProducedAttention []RunProducedAttentionResp `json:"producedAttention,omitempty"`

	// Status is the admission or execution state. Partial indicates a usable result with incomplete coverage.
	Status string `json:"status" binding:"required" enums:"queued,claimed,running,succeeded,partial,failed,canceled,evicted,interrupted"`

	// Stage is the current or last workflow stage. Completion of a stage does not imply execution success.
	Stage string `json:"stage" binding:"required"`

	// CompletedSteps counts processed units in the current stage: messages for reading/reading_backup/partitioning, windows (including failures) for history, and respective work items for summarization and matching. It resets on stage changes and is not the overall success rate.
	CompletedSteps int64 `json:"completedSteps" binding:"required"`

	// TotalSteps is the current stage's total work items in the same units as completedSteps; -1 means unknown and cannot be used to calculate a percentage.
	TotalSteps int64 `json:"totalSteps" binding:"required"`

	// Error describes the execution failure; empty if there is no error.
	Error string `json:"error" binding:"required"`

	// Title is a persisted human-readable execution title; omitted when unset (such as unnamed Chat runs or older records).
	Title string `json:"title,omitempty"`

	// Summary is a concise single-line text or error summary persisted when the Run settles; omitted when unset.
	Summary string `json:"summary,omitempty"`

	// InsertedRows is the number of unique workspace rows inserted by committed writes in this Run; omitted when zero.
	InsertedRows int64 `json:"insertedRows,omitzero"`

	// Usage is the authoritative cumulative token usage across model calls in this Run; omitted when zero.
	Usage *AgentUsageResp `json:"usage,omitempty"`

	// AgentLoopSessionID identifies the underlying Agent loop session for continuable Agent Runs; omitted when absent.
	AgentLoopSessionID string `json:"agentLoopSessionID,omitempty"`

	// ContinuesRunID identifies the parent terminal Run continued by this Run; omitted when not a continuation.
	ContinuesRunID string `json:"continuesRunID,omitempty"`

	// DeadlineAt is the main execution deadline; omitted if total duration is unlimited. Terminal notifications use a separate timer.
	DeadlineAt time.Time `json:"deadlineAt,omitzero" format:"date-time"`

	// StartedAt is the execution start time, omitted before workflow startup.
	StartedAt time.Time `json:"startedAt,omitzero" format:"date-time"`

	// FinishedAt is the end time; omitted while running.
	FinishedAt time.Time `json:"finishedAt,omitzero" format:"date-time"`

	// Input is this execution's business input.
	Input jsontext.Value `json:"input,omitzero" swaggertype:"object" extensions:"x-json-value"`
	// Steps contains the first batch of step overviews, at most 200, sorted by creation TypeID ascending; read more from the steps list using stepsPagination cursors.
	Steps []StepRunResp `json:"steps"`
	// StepsPagination describes pagination for embedded steps; before_cursor is always omitted, and after_cursor for this Run's steps endpoint is returned only when later steps exist.
	StepsPagination PaginationResp `json:"stepsPagination"`
	// Result is the original JSON output, including empty values and null; omitted when no result was produced. Check status and error for the final outcome.
	Result jsontext.Value `json:"result,omitzero" swaggertype:"object" extensions:"x-json-value"`
	// Config is the frozen execution snapshot. For an immediate plugin Run, oneOff.receipt contains its accepted runID and summary.
	Config jsontext.Value `json:"config" swaggertype:"object" binding:"required"`
}

// ContinueRunReq starts a new Agent Run continuing the same Agent loop session of a terminal Agent Run.
type ContinueRunReq struct {
	// Prompt is the follow-up instruction appended to the existing Agent loop session.
	Prompt string `json:"prompt" binding:"required"`
	// Model optionally overrides the model logical ID for this continuation Run.
	Model string `json:"model,omitempty"`
	// MaxSteps optionally overrides the step limit for this continuation Run (0 inherits parent, maximum 256).
	MaxSteps int64 `json:"maxSteps,omitempty" minimum:"0" maximum:"256"`
}

type ExecutionTargetResp struct {
	Ref   WorkspaceBindingDTO `json:"ref" binding:"required"`
	RowID string              `json:"rowID,omitempty"`
}

// RunURI identifies a local execution.
type RunURI struct {
	// RunID is a UUIDv7 TypeID.
	RunID string `uri:"runID" binding:"required"`
}

// RunListQuery filters Runs by view, originating Automation, frozen Bot identity, search keyword, quiet suppression, origin kinds, source group, and statuses.
type RunListQuery struct {
	// View selects the workbench slice: reports (primary report or analysis runs), bots (Bot-owned runs), or all (default).
	View string `form:"view" enums:"reports,bots,all"`

	// BotID filters to Runs with this admission-frozen Bot ID; empty means unrestricted.
	BotID string `form:"botID"`

	// BotOnly restricts to Runs with a non-empty admission-frozen Bot ID when true and BotID is empty.
	BotOnly bool `form:"botOnly"`

	// Q filters Runs by case-insensitive literal substring match against persisted search_text (supports arbitrary Chinese substrings, max 200 bytes).
	Q string `form:"q"`

	// HideQuiet filters out quiet succeeded Runs with no primary report, zero inserted rows, empty summary, and no Outbox/pending_action effects.
	HideQuiet bool `form:"hideQuiet"`

	// Cursor paginates the newest-first (id DESC) Runs workbench list strictly below this Run ID; mutually exclusive with after/before.
	Cursor string `form:"cursor"`

	// AutomationID is an exact originating Automation ID; empty means unrestricted.
	AutomationID string `form:"automationID"`

	// OriginKind filters by launch source, accepting a comma-separated list of api/chat/schedule/message/event with whitespace trimmed and empty items ignored; unknown values return 400.
	OriginKind string `form:"originKind"`

	// Source filters by semantic launch group: automation (runs linked to an Automation, including manual starts), chat (Chat-originated runs), or direct (direct API runs without an Automation).
	Source string `form:"source" enums:"automation,chat,direct"`

	// Status filters by admission or execution status, accepting a comma-separated list of queued/claimed/running/succeeded/partial/failed/canceled/evicted/interrupted with whitespace trimmed and empty items ignored; unknown values return 400.
	Status string `form:"status"`
}

// RunsResp paginates execution records and returns the three-segment workbench projection.
type RunsResp struct {
	// Pagination describes legacy bidirectional paging directions; cursors are omitted for directions with no more records.
	Pagination PaginationResp `json:"pagination" binding:"required"`
	// Items contains backward-compatible ascending items bounded by limit for callers reading items[] + pagination.
	Items []RunResp `json:"items" binding:"required"`
	// Queued contains top-pinned queued/claimed runs from run_assignments excluded from workflow.runs snapshot.
	Queued []RunResp `json:"queued" binding:"required"`
	// QueuedTotal is the exact deduplicated count of queued/claimed runs matching the filter.
	QueuedTotal int64 `json:"queuedTotal"`
	// Runs contains the primary newest-first (id DESC) workflow.runs page excluding trial runs by default.
	Runs []RunResp `json:"runs" binding:"required"`
	// RunsTotal is the exact count of workflow.runs matching the filter (excluding trial runs, ignoring cursor and hideQuiet).
	RunsTotal int64 `json:"runsTotal"`
	// UnrecordedTerminals contains unrecorded terminal assignments (canceled, failed, interrupted) in view=all excluded from workflow.runs snapshot.
	UnrecordedTerminals []RunResp `json:"unrecordedTerminals" binding:"required"`
	// UnrecordedTerminalsTotal is the exact deduplicated count of unrecorded terminal assignments matching the filter.
	UnrecordedTerminalsTotal int64 `json:"unrecordedTerminalsTotal"`
	// NextCursor is the id DESC cursor for fetching the next page of Runs; omitted when no more pages exist.
	NextCursor string `json:"nextCursor,omitempty"`
}

// StepRunsResp paginates execution records.
type StepRunsResp struct {
	// Pagination describes available paging directions; cursors are omitted for directions with no more records.
	Pagination PaginationResp `json:"pagination" binding:"required"`
	// Items contains this page's records; empty pages may still retain input cursors.
	Items []StepRunResp `json:"items" binding:"required"`
}

// AgentInputResp identifies an input for this step without creating a new execution resource.
type AgentInputResp struct {
	// SessionID is the Agent context.
	SessionID string `json:"sessionID"`
	// InputEntryID is this input and its processing receipt.
	InputEntryID string `json:"inputEntryID"`
	// Status is the Agent loop's actual status; success does not imply that the host's subsequent identity checks or data writes succeeded. See Step.status and Run.status for the business outcome.
	Status string `json:"status" enums:"running,awaiting_input,succeeded,failed,canceled,interrupted"`
}

// StepURI identifies an actual step within a Run.
type StepURI struct {
	// StepID is the actual step.
	StepID string `uri:"stepID" binding:"required"`
}

// StepDetailQuery controls material pagination for message read steps.
type StepDetailQuery struct {
	// OutputPage is the message output page; 0 defaults to the first page. Other steps ignore it.
	OutputPage int `form:"outputPage" binding:"min=0"`
}

// StepMessagesResp is the business output of a message read step, without exposing body storage IDs.
type StepMessagesResp struct {
	// Messages is the total message count.
	Messages int64 `json:"messages"`
	// Page is the current page, starting at 1.
	Page int `json:"page"`
	// TotalPages is the actual number of material pages.
	TotalPages int `json:"totalPages"`
	// Items contains this page's complete message array.
	Items jsontext.Value `json:"items" swaggertype:"array,object"`
}

// RunOriginSummaryResp provides a frozen human-readable origin summary that stays intact even if the Automation is deleted.
type RunOriginSummaryResp struct {
	AutomationName string `json:"automationName,omitempty"`
	AutomationID   string `json:"automationID,omitempty"`
	ActionKind     string `json:"actionKind,omitempty" enums:"script,agent,function"`
	OriginKind     string `json:"originKind" binding:"required"`
	ChannelID      string `json:"channelID,omitempty"`
	ChannelName    string `json:"channelName,omitempty"`
	SessionID      string `json:"sessionID,omitempty"`
	SessionName    string `json:"sessionName,omitempty"`
	MessageID      string `json:"messageID,omitempty"`
	MessageSnippet string `json:"messageSnippet,omitempty"`
	SenderName     string `json:"senderName,omitempty"`
	ContinuesRunID string `json:"continuesRunID,omitempty"`
}

// RunGapResp describes an unrecovered analysis window failure surfaced on the Run trace.
type RunGapResp struct {
	ChannelID  string `json:"channelID,omitempty"`
	SessionID  string `json:"sessionID,omitempty"`
	Start      string `json:"start" binding:"required"`
	End        string `json:"end" binding:"required"`
	StartMsgID string `json:"startMsgID,omitempty"`
	EndMsgID   string `json:"endMsgID,omitempty"`
	Error      string `json:"error" binding:"required"`
}

// RunTraceRunResp combines basic Run fields with the frozen human-readable originSummary.
type RunTraceRunResp struct {
	ID                 string               `json:"id" binding:"required"`
	AutomationID       string               `json:"automationID" binding:"required"`
	ChannelID          string               `json:"channelID" binding:"required"`
	SessionID          string               `json:"sessionID" binding:"required"`
	OriginKind         string               `json:"originKind" binding:"required" enums:"api,chat,schedule,message,event"`
	Status             string               `json:"status" binding:"required" enums:"queued,claimed,running,succeeded,partial,failed,canceled,evicted,interrupted"`
	Stage              string               `json:"stage" binding:"required"`
	CompletedSteps     int64                `json:"completedSteps" binding:"required"`
	TotalSteps         int64                `json:"totalSteps" binding:"required"`
	Error              string               `json:"error" binding:"required"`
	Title              string               `json:"title,omitempty"`
	Summary            string               `json:"summary,omitempty"`
	InsertedRows       int64                `json:"insertedRows,omitzero"`
	Usage              *AgentUsageResp      `json:"usage,omitempty"`
	Gaps               []RunGapResp         `json:"gaps,omitempty"`
	AgentLoopSessionID string               `json:"agentLoopSessionID,omitempty"`
	ContinuesRunID     string               `json:"continuesRunID,omitempty"`
	ScriptReceiptID    string               `json:"scriptReceiptID,omitempty"`
	DeadlineAt         time.Time            `json:"deadlineAt,omitzero" format:"date-time"`
	StartedAt          time.Time            `json:"startedAt,omitzero" format:"date-time"`
	FinishedAt         time.Time            `json:"finishedAt,omitzero" format:"date-time"`
	Result             jsontext.Value       `json:"result,omitzero" swaggertype:"object" extensions:"x-json-value"`
	OriginSummary      RunOriginSummaryResp `json:"originSummary" binding:"required"`
}

// TraceNodeResp is one unified execution timeline node merged from step_runs, script_call_records, and agent_session_entries.
type TraceNodeResp struct {
	ID         string          `json:"id" binding:"required"`
	ParentID   string          `json:"parentID,omitempty"`
	Kind       string          `json:"kind" binding:"required" enums:"step,script_call,llm,tool,agent_turn,log"`
	Name       string          `json:"name" binding:"required"`
	Status     string          `json:"status" binding:"required"`
	StartedAt  time.Time       `json:"startedAt,omitzero" format:"date-time"`
	FinishedAt time.Time       `json:"finishedAt,omitzero" format:"date-time"`
	DurationMs int64           `json:"durationMs,omitzero"`
	Usage      *AgentUsageResp `json:"usage,omitempty"`
	Input      jsontext.Value  `json:"input,omitzero" swaggertype:"object" extensions:"x-json-value"`
	Output     jsontext.Value  `json:"output,omitzero" swaggertype:"object" extensions:"x-json-value"`
	Error      string          `json:"error,omitempty"`
}

// TraceArtifactResp represents a Library document, table, or dashboard created or updated during a Run.
type TraceArtifactResp struct {
	Kind         string              `json:"kind" binding:"required" enums:"document,table,dashboard"`
	NodeID       string              `json:"nodeID,omitempty"`
	Path         string              `json:"path" binding:"required"`
	Name         string              `json:"name" binding:"required"`
	RowCount     int                 `json:"rowCount,omitzero"`
	InsertedRows int                 `json:"insertedRows,omitzero"`
	UpdatedRows  int                 `json:"updatedRows,omitzero"`
	IsPrimary    bool                `json:"isPrimary,omitempty"`
	Deleted      bool                `json:"deleted,omitempty"`
	Content      string              `json:"content,omitempty"`
	Links        []WorkspaceLinkResp `json:"links,omitempty"`
	Refs         *WorkspaceRefsResp  `json:"refs,omitempty"`
}

// RunTraceResp is the unified full-chain trace response for GET /api/v1/runs/{runID}/trace.
type RunTraceResp struct {
	Run       RunTraceRunResp     `json:"run" binding:"required"`
	Timeline  []TraceNodeResp     `json:"timeline" binding:"required"`
	Artifacts []TraceArtifactResp `json:"artifacts,omitempty"`
}
