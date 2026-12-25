package model

import (
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
)

// AttentionBucket constants for GET /api/v1/attention.
const (
	AttentionBucketAll       = "all"
	AttentionBucketOutbox    = "outbox"
	AttentionBucketAction    = "action"
	AttentionBucketQuestion  = "question"
	AttentionBucketAttention = "attention"
	AttentionBucketResolved  = "resolved"
)

// Chat deferred card lifecycle status constants shared across chat and attention projections.
const (
	ChatDeferredStatusPending     = "pending"
	ChatDeferredStatusDispatching = "dispatching"
)

// ActiveDeferredCard is a strictly read-only projection of an active (pending or dispatching)
// Chat tool approval or pending Chat question, decoupled from workflow.db agent entries.
type ActiveDeferredCard struct {
	SessionID string
	BotID     base.BotID
	Subject   string
	CreatedAt time.Time
	Approval  *ChatApproval
	Question  *ChatQuestion
}

// AttentionQuery filters GET /api/v1/attention.
type AttentionQuery struct {
	Bucket string
	BotID  string
	Q      string
	Cursor string
	Limit  int
}

// AttentionCounts holds live per-bucket counts for the four pending buckets and their sum.
type AttentionCounts struct {
	All       int `json:"all"`
	Outbox    int `json:"outbox"`
	Action    int `json:"action"`
	Question  int `json:"question"`
	Attention int `json:"attention"`
}

// AutomationAlert represents an expired once rule in the attention bucket.
type AutomationAlert struct {
	AutomationID  base.TaskID
	Name          string
	BotID         base.BotID
	BotName       string
	Trigger       string
	AlertKind     string // "expired_once"
	ScheduleError string
	UpdatedAt     time.Time
}

// AttentionItem is one projected entry returned by GET /api/v1/attention.
type AttentionItem struct {
	ID              string
	Bucket          string
	Kind            string
	Title           string
	Summary         string
	Status          string
	BotID           string
	BotName         string
	AutomationID    string
	AutomationName  string
	RunID           string
	SessionID       string
	CreatedAt       time.Time
	UpdatedAt       time.Time
	Outbox          *Outbox
	OutboxTargets   []OutboxTarget
	PendingAction   *PendingAction
	ChatApproval    *ChatApproval
	ChatQuestion    *ChatQuestion
	AutomationAlert *AutomationAlert
}

// AttentionResult is the unified read-only projection response for GET /api/v1/attention.
type AttentionResult struct {
	Counts          AttentionCounts
	Truncated       bool
	Items           []AttentionItem
	NextCursor      string
	OutboxHydration OutboxHydration
}
