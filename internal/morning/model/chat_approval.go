package model

import (
	"encoding/json/jsontext"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
)

// ApprovedPluginTarget binds a Chat approval decision to one exact reviewed plugin package digest and capability set.
type ApprovedPluginTarget struct {
	Name         string         `json:"name"`
	Digest       string         `json:"digest"`
	Capabilities jsontext.Value `json:"capabilities,omitempty"`
}

// ChatApprovalInput is the frozen approval payload persisted inside Deferred.Input for Kind="tool_approval".
type ChatApprovalInput struct {
	ToolID              string                 `json:"toolID"`
	ToolTitle           string                 `json:"toolTitle"`
	Op                  string                 `json:"op,omitempty"`
	Args                jsontext.Value         `json:"args"`
	SecretRef           string                 `json:"secretRef,omitempty"`
	ArgsDigest          string                 `json:"argsDigest"`
	DescriptorDigest    string                 `json:"descriptorDigest"`
	AccountFingerprint  string                 `json:"accountFingerprint,omitempty"`
	BotID               base.BotID             `json:"botID,omitempty"`
	BotStopEpoch        int64                  `json:"botStopEpoch,omitempty"`
	DisableSessionAllow bool                   `json:"disableSessionAllow,omitempty"`
	ExecWarning         string                 `json:"execWarning,omitempty"`
	Capabilities        jsontext.Value         `json:"capabilities,omitempty"`
	Findings            jsontext.Value         `json:"findings,omitempty"`
	InUse               jsontext.Value         `json:"inUse,omitempty"`
	ApprovedTargets     []ApprovedPluginTarget `json:"approvedTargets,omitempty"`
}

// ChatApprovalDecisionInput carries an administrator decision on a Chat 4A tool approval card.
type ChatApprovalDecisionInput struct {
	Decision     string
	RequestID    string
	RejectReason string
}

// ChatApproval is the public projection of a Chat 4A tool approval Deferred entry.
type ChatApproval struct {
	ID                  base.AgentEntryID `json:"id"`
	SessionID           string            `json:"sessionID"`
	MessageID           string            `json:"messageID"`
	BotID               base.BotID        `json:"botID,omitempty"`
	BotStopEpoch        int64             `json:"botStopEpoch,omitempty"`
	ToolID              string            `json:"toolID"`
	ToolTitle           string            `json:"toolTitle"`
	Op                  string            `json:"op,omitempty"`
	Args                jsontext.Value    `json:"args"`
	ArgsDigest          string            `json:"argsDigest"`
	DescriptorDigest    string            `json:"descriptorDigest"`
	DisableSessionAllow bool              `json:"disableSessionAllow,omitempty"`
	ExecWarning         string            `json:"execWarning,omitempty"`
	Capabilities        jsontext.Value    `json:"capabilities,omitempty"`
	Findings            jsontext.Value    `json:"findings,omitempty"`
	InUse               jsontext.Value    `json:"inUse,omitempty"`
	Status              string            `json:"status"`
	DecisionMode        string            `json:"decisionMode,omitempty"`
	CancelRequested     bool              `json:"cancelRequested,omitempty"`
	CanDecide           bool              `json:"canDecide"`
	CanResume           bool              `json:"canResume"`
	ResumeError         string            `json:"resumeError,omitempty"`
	Result              jsontext.Value    `json:"result,omitempty"`
	CreatedAt           time.Time         `json:"createdAt"`
}
