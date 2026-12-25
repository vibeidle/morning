package model

import (
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
)

// AutomationSessionState stores session accounting; message progress is projected from event executions.
type AutomationSessionState struct {
	// AutomationID identifies the owning Automation.
	AutomationID base.TaskID `json:"automationID" gorm:"column:automation_id;type:text;not null;uniqueIndex:ux_automation_session,priority:1"`
	// ChannelID identifies the source Channel.
	ChannelID base.ChannelID `json:"channelID" gorm:"column:channel_id;type:text;not null;uniqueIndex:ux_automation_session,priority:2"`
	// SessionID identifies the source session.
	SessionID string `json:"sessionID" gorm:"column:session_id;type:text;not null;uniqueIndex:ux_automation_session,priority:3"`
	// PendingMessageID is a read-only projection of unfinished event executions.
	PendingMessageID string `json:"pendingMessageID" gorm:"-"`
	// SkippedCount is the total skip count (preparation retries exhausted).
	SkippedCount int64 `json:"skippedCount" gorm:"column:skipped_count;type:bigint;not null;default:0"`
	// LastSkipReason is run_failed (preparation retries exhausted).
	LastSkipReason string `json:"lastSkipReason" gorm:"column:last_skip_reason;type:text;not null;default:''"`
	// LastSkipAt is the most recent skip time in UTC.
	LastSkipAt *time.Time `json:"lastSkipAt,omitzero" gorm:"column:last_skip_at;type:time"`

	// LastProcessedAt is the monotonic watermark timestamp of the latest succeeded automatic Run for this session.
	// Manual runs never advance this watermark; late-arriving historical synced messages older than this watermark are not retroactively replayed.
	LastProcessedAt *time.Time `json:"lastProcessedAt,omitzero" gorm:"column:last_processed_at;type:time"`
	// LastProcessedMsgID is the latest processed message ID at LastProcessedAt for left-open afterMsgID incremental slicing.
	LastProcessedMsgID string `json:"lastProcessedMsgID,omitempty" gorm:"column:last_processed_msg_id;type:text;not null;default:''"`
	// PendingWindowStart records the earliest unfinished polling window start for a source whose initial probe errored before any watermark existed.
	PendingWindowStart *time.Time `json:"pendingWindowStart,omitzero" gorm:"column:pending_window_start;type:time"`

	// UpdatedAt is the last write time in UTC.
	UpdatedAt time.Time `json:"updatedAt" gorm:"column:updated_at;type:time;not null"`
}

// TableName fixes the table name.
func (AutomationSessionState) TableName() string { return "automation_session_states" }
