package http

import (
	"time"

	"github.com/vibeidle/morning/internal/morning/model"
)

// SessionContextQuery controls the context package's message window; other parts have fixed bounds.
type SessionContextQuery struct {
	// Limit is the number of recent messages to return; defaults to 20 when omitted.
	Limit int `form:"limit" binding:"omitempty,min=1,max=200"`

	// After returns only messages after this source message ID.
	After string `form:"after"`
}

// SessionContextResp contains read-only source material and Automation progress.
// It is read-only: no model calls, Run creation, or workspace table creation; repeated reads do not change server state.
type SessionContextResp struct {
	// ChannelID is the source Channel.
	ChannelID string `json:"channelID" binding:"required"`

	// SessionID is the source session.
	SessionID string `json:"sessionID" binding:"required"`

	// Messages contains recent messages in chronological order; when after is supplied, starts after that message.
	Messages []MessageResp `json:"messages" binding:"required"`

	// Automations contains Automation session states matching this session; an empty array if never triggered.
	Automations []SessionContextAutomationResp `json:"automations" binding:"required"`
}

// SessionContextAutomationResp is an Automation session state matching this session.
type SessionContextAutomationResp struct {
	// AutomationID is the Automation TypeID.
	AutomationID string `json:"automationID" binding:"required"`

	// PendingMessageID is the latest accepted message awaiting function completion; empty means caught up.
	PendingMessageID string `json:"pendingMessageID"`

	// SkippedCount counts skips due to exhausted preparation retries.
	SkippedCount int64 `json:"skippedCount" minimum:"0"`

	// LastSkipReason is the latest skip reason: run_failed; omitted if never skipped.
	LastSkipReason string `json:"lastSkipReason,omitempty" enums:"run_failed"`

	// LastSkipAt is the latest skip time; omitted if never skipped.
	LastSkipAt *time.Time `json:"lastSkipAt,omitempty" format:"date-time" extensions:"x-nullable"`

	// LastProcessedAt is the monotonic watermark timestamp of the latest succeeded automatic Run; omitted if unset.
	LastProcessedAt *time.Time `json:"lastProcessedAt,omitempty" format:"date-time" extensions:"x-nullable"`

	// LastProcessedMsgID is the latest processed message ID at LastProcessedAt; omitted if unset.
	LastProcessedMsgID string `json:"lastProcessedMsgID,omitempty"`

	// UpdatedAt is the latest state write time.
	UpdatedAt time.Time `json:"updatedAt" binding:"required" format:"date-time"`
}

// sessionContextDefaultMessages is the recent message count when limit is unspecified.
const sessionContextDefaultMessages = 20

// sessionContextAutomationResp projects pending messages, skip counts and the latest reason without other Automation configuration.
func sessionContextAutomationResp(v model.AutomationSessionState) SessionContextAutomationResp {
	out := SessionContextAutomationResp{
		AutomationID: string(v.AutomationID), PendingMessageID: v.PendingMessageID,
		SkippedCount: v.SkippedCount, LastSkipReason: v.LastSkipReason,
		LastProcessedMsgID: v.LastProcessedMsgID,
		UpdatedAt:          v.UpdatedAt.Local(),
	}
	if v.LastSkipAt != nil {
		at := v.LastSkipAt.Local()
		out.LastSkipAt = &at
	}
	if v.LastProcessedAt != nil {
		at := v.LastProcessedAt.Local()
		out.LastProcessedAt = &at
	}
	return out
}
