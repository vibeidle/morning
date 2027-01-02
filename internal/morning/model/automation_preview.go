package model

import (
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
)

// AutomationHistoryPreviewInput configures a strictly read-only metadata impact preview for a message Automation draft.
type AutomationHistoryPreviewInput struct {
	AutomationID   base.TaskID
	BotID          base.BotID
	Trigger        string
	SessionRules   []SessionRules
	Senders        SenderSelection
	MessageFilters []MessageFilter
	LookbackHours  int
	ScanLimit      int
}

// AutomationHistoryPreviewCounts summarizes aggregate baseline vs proposed hit changes.
type AutomationHistoryPreviewCounts struct {
	Baseline   int `json:"baseline"`
	Proposed   int `json:"proposed"`
	Added      int `json:"added"`
	Removed    int `json:"removed"`
	Unchanged  int `json:"unchanged"`
	Overlapped int `json:"overlapped"`
}

// AutomationHistoryPreviewSession summarizes baseline vs proposed impact for one (channelID, sessionID) pair.
type AutomationHistoryPreviewSession struct {
	ChannelID        base.ChannelID `json:"channelID"`
	ChannelName      string         `json:"channelName"`
	SessionID        string         `json:"sessionID"`
	SessionName      string         `json:"sessionName"`
	Baseline         int            `json:"baseline"`
	Proposed         int            `json:"proposed"`
	Added            int            `json:"added"`
	Removed          int            `json:"removed"`
	Overlapped       int            `json:"overlapped"`
	DirectUnresolved bool           `json:"directUnresolved"`
}

// AutomationHistoryPreviewRef identifies an overlapping enabled Automation.
type AutomationHistoryPreviewRef struct {
	ID   base.TaskID `json:"id"`
	Name string      `json:"name"`
}

// AutomationHistoryPreviewSample holds metadata (never message bodies) for one representative event sample.
type AutomationHistoryPreviewSample struct {
	Sequence               int64                         `json:"sequence"`
	EventID                string                        `json:"eventID"`
	MessageID              string                        `json:"messageID"`
	Time                   time.Time                     `json:"time"`
	ChannelID              base.ChannelID                `json:"channelID"`
	ChannelName            string                        `json:"channelName"`
	SessionID              string                        `json:"sessionID"`
	SessionName            string                        `json:"sessionName"`
	SenderID               string                        `json:"senderID"`
	SenderName             string                        `json:"senderName"`
	IsSelf                 bool                          `json:"isSelf"`
	IsMentionSelf          bool                          `json:"isMentionSelf"`
	OverlappingAutomations []AutomationHistoryPreviewRef `json:"overlappingAutomations"`
}

// AutomationHistoryPreviewSamples groups bounded representative samples by impact category.
type AutomationHistoryPreviewSamples struct {
	Added      []AutomationHistoryPreviewSample `json:"added"`
	Removed    []AutomationHistoryPreviewSample `json:"removed"`
	Overlapped []AutomationHistoryPreviewSample `json:"overlapped"`
}

// AutomationHistoryPreviewResult is the read-only dry-run impact preview response.
type AutomationHistoryPreviewResult struct {
	ScannedCount          int                               `json:"scannedCount"`
	Truncated             bool                              `json:"truncated"`
	OldestTime            *time.Time                        `json:"oldestTime,omitempty"`
	NewestTime            *time.Time                        `json:"newestTime,omitempty"`
	EvaluatedAsEnabled    bool                              `json:"evaluatedAsEnabled"`
	BaselineEnabled       bool                              `json:"baselineEnabled"`
	BotDisabled           bool                              `json:"botDisabled"`
	HasContentFilters     bool                              `json:"hasContentFilters"`
	DirectUnresolvedCount int                               `json:"directUnresolvedCount"`
	Counts                AutomationHistoryPreviewCounts    `json:"counts"`
	TotalAffectedSessions int                               `json:"totalAffectedSessions"`
	BySession             []AutomationHistoryPreviewSession `json:"bySession"`
	Samples               AutomationHistoryPreviewSamples   `json:"samples"`
}
