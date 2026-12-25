// Package model defines persisted Run and StepRun records for workflow execution.
package model

import (
	"time"

	"gorm.io/gorm"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// Run represents one execution; it neither maintains a second editable configuration nor requires a source Automation.
type Run struct {
	// MaxParallel is the frozen step concurrency limit for this Run; 0 uses 1.
	MaxParallel int `json:"maxParallel" gorm:"column:max_parallel;type:integer;not null"`
	// ID is the execution ID.
	ID base.RunID `json:"id" gorm:"column:id;type:text;primaryKey;index:idx_run_origin,priority:2"`

	// AutomationID identifies the source Automation configuration; empty for executions started directly through the API or Chat.
	AutomationID string `json:"automationID" gorm:"column:automation_id;type:text;not null;default:'';index:idx_run_automation,priority:1"`

	// BotID is an opaque caller-supplied identifier frozen at admission; workflow never interprets its value.
	BotID string `json:"botID,omitempty" gorm:"column:bot_id;type:text;not null;default:''"`

	// ChannelID identifies the session's source Channel; empty for executions without a source session.
	ChannelID string `json:"channelID" gorm:"column:channel_id;type:text;not null;index:idx_run_session,priority:1"`

	// SessionID is the source session, paired with ChannelID; empty for non-session executions.
	SessionID string `json:"sessionID" gorm:"column:session_id;type:text;not null;index:idx_run_session,priority:2"`

	// OriginKind is the launch source category: api, chat, schedule, message, or event; empty violates the admission contract.
	OriginKind string `json:"originKind" gorm:"column:origin_kind;type:text;not null;default:'';index:idx_run_origin,priority:1"`

	// RunKind is an opaque caller-supplied classification (e.g. trial); workflow never interprets its value.
	RunKind string `json:"runKind,omitempty" gorm:"column:run_kind;type:text;not null;default:'';index:idx_run_kind"`

	// HasPrimaryReport is an opaque caller-supplied flag indicating whether this Run produced a primary report.
	HasPrimaryReport bool `json:"hasPrimaryReport,omitempty" gorm:"column:has_primary_report;type:boolean;not null;default:false"`

	// SearchText is an opaque caller-supplied search string (UTF-8 truncated to at most 4 KiB); workflow never interprets its contents.
	SearchText string `json:"-" gorm:"column:search_text;type:text;not null;default:''"`

	// SearchGrams stores deduplicated lowercased 2-rune Unicode bigrams derived from SearchText for zero-extension PostgreSQL GIN filtering.
	SearchGrams SearchGrams `json:"-" gorm:"column:search_grams;not null;default:'{}'"`

	// Config holds RunConfig, fixed after startup.
	Config sqltype.JSON `json:"config" gorm:"column:config;type:json;not null"`

	// InputContentID references actual input TraceContent; large material is read on demand, without storing content in metadata rows.
	InputContentID base.TraceContentID `json:"inputContentID" gorm:"column:input_content_id;type:text"`

	// Status is running, succeeded, partial, failed, or canceled.
	Status string `json:"status" gorm:"column:status;type:text;not null;index;index:idx_run_scope,priority:3"`

	// Stage is the current readable stage; entering a new stage resets stage counts.
	Stage string `json:"stage" gorm:"column:stage;type:text;not null"`

	// CompletedSteps counts finished steps in the current stage, including failures; read StepRun for failure details, not as a success count.
	CompletedSteps int64 `json:"completedSteps" gorm:"column:completed_steps;type:bigint;not null"`

	// TotalSteps is the known step count for the current stage; -1 means still being determined, avoiding a misleading whole-Run percentage.
	TotalSteps int64 `json:"totalSteps" gorm:"column:total_steps;type:bigint;not null"`

	// ResultContentID references the RunResult TraceContent; empty until produced, with partial retaining actual gaps.
	ResultContentID base.TraceContentID `json:"resultContentID" gorm:"column:result_content_id;type:text"`

	// Error describes execution failure; empty when there is no error.
	Error string `json:"error" gorm:"column:error;type:text;not null"`

	// Title is a lightweight human-readable execution title persisted at admission.
	Title string `json:"title" gorm:"column:title;type:text;not null;default:''"`

	// Summary is a concise single-line text or error summary persisted at terminal state.
	Summary string `json:"summary" gorm:"column:summary;type:text;not null;default:''"`

	// InsertedRows is the count of unique workspace rows inserted by committed writes in this Run.
	InsertedRows int64 `json:"insertedRows" gorm:"column:inserted_rows;type:bigint;not null;default:0"`

	// DeadlineAt is the main execution deadline; zero means no total limit. It includes automatic reply/report delivery, while terminal notifications are timed separately.
	DeadlineAt time.Time `json:"deadlineAt" gorm:"column:deadline_at;type:time;not null"`

	// StartedAt is the execution start time.
	StartedAt time.Time `json:"startedAt" gorm:"column:started_at;type:time;not null"`

	// FinishedAt is the finish time; zero while running.
	FinishedAt time.Time `json:"finishedAt" gorm:"column:finished_at;type:time"`
}

// TableName returns the fixed table name.
func (Run) TableName() string { return "runs" }

// BeforeCreate populates SearchGrams from SearchText on PostgreSQL and keeps it empty on SQLite.
func (r *Run) BeforeCreate(tx *gorm.DB) error {
	if tx != nil && tx.Dialector != nil && tx.Dialector.Name() == "postgres" {
		r.SearchGrams = ExtractSearchGrams(r.SearchText)
	} else {
		r.SearchGrams = nil
	}
	return nil
}

// BeforeUpdate keeps SearchGrams synchronized whenever search_text is updated on PostgreSQL.
func (r *Run) BeforeUpdate(tx *gorm.DB) error {
	if tx == nil || tx.Dialector == nil || tx.Dialector.Name() != "postgres" || tx.Statement == nil {
		return nil
	}
	if !tx.Statement.Changed("SearchText", "search_text") {
		return nil
	}
	switch dest := tx.Statement.Dest.(type) {
	case map[string]any:
		if raw, ok := dest["search_text"].(string); ok {
			tx.Statement.SetColumn("search_grams", ExtractSearchGrams(raw))
		}
	case *Run:
		tx.Statement.SetColumn("search_grams", ExtractSearchGrams(dest.SearchText))
	case Run:
		tx.Statement.SetColumn("search_grams", ExtractSearchGrams(dest.SearchText))
	}
	return nil
}

// RunFilter selects Runs by Automation, frozen Bot identifier, launch origins, source group, and statuses.
type RunFilter struct {
	// BotID filters to runs whose frozen bot_id matches this opaque value when non-empty.
	BotID string

	// HasBotOnly filters to runs with a non-empty frozen bot_id when true and BotID is empty.
	HasBotOnly bool

	// AutomationID filters to an exact originating Automation ID when non-empty.
	AutomationID string

	// AutomationIDs filters to runs whose automation_id is in the slice when non-empty.
	AutomationIDs []string

	// OriginKinds filters to runs whose origin_kind is in the slice when non-empty.
	OriginKinds []string

	// Source filters by semantic launch group: automation, chat, or direct.
	Source string

	// Statuses filters to runs whose status is in the slice when non-empty.
	Statuses []string

	// RunKinds filters to runs whose run_kind is in the slice when non-empty.
	RunKinds []string

	// ExcludeRunKinds excludes runs whose run_kind is in the slice when RunKinds is empty.
	ExcludeRunKinds []string

	// HasPrimaryReportOnly restricts results to runs with has_primary_report=true (or run_kind in PrimaryReportRunKinds when set).
	HasPrimaryReportOnly bool

	// PrimaryReportRunKinds optionally widens HasPrimaryReportOnly with OR run_kind IN (...).
	PrimaryReportRunKinds []string

	// Query filters runs by case-insensitive literal substring match against search_text (escaping %, _, \).
	Query string

	// HideQuiet filters out quiet succeeded runs (has_primary_report=false, inserted_rows=0, summary='') unless listed in QuietExemptRunIDs.
	HideQuiet bool

	// QuietExemptRunIDs exempts specific Run IDs from HideQuiet filtering (e.g. runs with caller-owned side effects).
	QuietExemptRunIDs []base.RunID
}

// StepRun records an internal stage or chunk without exposing orchestration configuration to users.
type StepRun struct {
	// ID is the actual step ID.
	ID base.StepRunID `json:"id" gorm:"column:id;type:text;primaryKey"`

	// RunID identifies the owning execution.
	RunID base.RunID `json:"runID" gorm:"column:run_id;type:text;not null;index"`

	// Name is the step name, such as reading, analyzing chunk 3, or second-level summarization.
	Name string `json:"name" gorm:"column:name;type:text;not null"`

	// Needs lists same-Run steps actually awaited by scheduling, in dependency order at submission.
	Needs sqltype.StringList `json:"needs" gorm:"column:needs;type:json;not null"`

	// CreatedAt is the admission time; execution has not started while waiting for dependencies or capacity.
	CreatedAt time.Time `json:"createdAt" gorm:"column:created_at;type:time;not null"`

	// Status is pending, running, succeeded, failed, skipped, or canceled.
	Status string `json:"status" gorm:"column:status;type:text;not null"`

	// InputContentID references actual input TraceContent; large material is read on demand, without storing content in metadata rows.
	InputContentID base.TraceContentID `json:"inputContentID" gorm:"column:input_content_id;type:text"`

	// OutputContentID references the actual step output's TraceContent; empty until produced.
	OutputContentID base.TraceContentID `json:"outputContentID" gorm:"column:output_content_id;type:text"`

	// Error is the failure reason; empty when there is no error.
	Error string `json:"error" gorm:"column:error;type:text;not null"`

	// StartedAt is the actual start time; zero while waiting or if finished without executing.
	StartedAt time.Time `json:"startedAt" gorm:"column:started_at;type:time;not null"`

	// FinishedAt is the finish time; zero until finished.
	FinishedAt time.Time `json:"finishedAt" gorm:"column:finished_at;type:time"`
}

// TableName returns the fixed table name.
func (StepRun) TableName() string { return "step_runs" }
