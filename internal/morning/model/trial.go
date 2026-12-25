package model

import (
	"encoding/json/jsontext"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
)

// TrialInput carries optional synthetic trigger material for POST /api/v1/automations/{automationID}/trial.
type TrialInput struct {
	Message *TrialMessageInput `json:"message,omitempty"`
	Event   *TrialEventInput   `json:"event,omitempty"`
}

// TrialMessageInput is a synthetic message sample for message-triggered automation trials.
type TrialMessageInput struct {
	ChannelID     base.ChannelID `json:"channelID"`
	SessionID     string         `json:"sessionID"`
	MessageID     string         `json:"messageID,omitempty"`
	SenderID      string         `json:"senderID,omitempty"`
	SenderName    string         `json:"senderName,omitempty"`
	Content       string         `json:"content,omitempty"`
	IsSelf        bool           `json:"isSelf,omitempty"`
	IsMentionSelf bool           `json:"isMentionSelf,omitempty"`
}

// TrialEventInput is a synthetic event sample for event-triggered automation trials.
type TrialEventInput struct {
	ChannelID base.ChannelID `json:"channelID"`
	SessionID string         `json:"sessionID,omitempty"`
	Type      string         `json:"type"`
	Data      jsontext.Value `json:"data,omitempty"`
}

// TrialDecisionStep records one step of the dry-run evaluation chain.
type TrialDecisionStep struct {
	Step   string `json:"step"`
	Passed bool   `json:"passed"`
	Detail string `json:"detail"`
}

// TrialProposedReply mirrors a simulated outbound reply collected without side effects.
type TrialProposedReply struct {
	Tool       string              `json:"tool"`
	Mode       string              `json:"mode"`
	HoldReason string              `json:"holdReason,omitempty"`
	Targets    []SessionRef        `json:"targets"`
	Contents   []OutboxContentItem `json:"contents"`
	Reason     string              `json:"reason,omitempty"`
}

// TrialProposedAction mirrors a simulated non-outbound write action collected without side effects.
type TrialProposedAction struct {
	Tool       string         `json:"tool"`
	Args       jsontext.Value `json:"args"`
	ArgsDigest string         `json:"argsDigest"`
}

// TrialResult is the response of a zero-side-effect automation dry-run trial.
type TrialResult struct {
	AutomationID    base.TaskID           `json:"automationID"`
	ActionKind      string                `json:"actionKind"`
	Matched         bool                  `json:"matched"`
	Executed        bool                  `json:"executed"`
	RunID           base.RunID            `json:"runID,omitempty"`
	Steps           []TrialDecisionStep   `json:"steps"`
	Summary         string                `json:"summary,omitempty"`
	ProposedReplies []TrialProposedReply  `json:"proposedReplies"`
	ProposedActions []TrialProposedAction `json:"proposedActions"`
	Usage           *llm.Usage            `json:"usage,omitempty"`
}
