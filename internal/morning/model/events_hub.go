package model

import (
	"encoding/json/jsontext"
	"time"

	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
)

// EventTypeInfo describes a discovered or built-in event type for filtering and subscription UIs.
type EventTypeInfo struct {
	Type               string       `json:"type"`
	Builtin            bool         `json:"builtin"`
	Domain             event.Domain `json:"domain"`
	Durable            bool         `json:"durable"`
	WebhookEligible    bool         `json:"webhookEligible"`
	AutomationEligible bool         `json:"automationEligible"`
}

// EventLogQuery holds validated parameters for GET /api/v1/events/log.
type EventLogQuery struct {
	ChannelID    base.ChannelID
	Types        []string
	EventIDs     []string
	SessionID    string
	MessageID    string
	Query        string
	Outcome      string
	AutomationID base.TaskID
	From         *time.Time
	To           *time.Time
	After        string
	Before       string
	Limit        int
}

// EventLogFilter is the DB-layer filter after Glob type expansion and cursor parsing.
type EventLogFilter struct {
	ChannelID    base.ChannelID
	Types        []string
	TypePatterns []string
	EventIDs     []string
	SessionID    string
	MessageID    string
	Query        string
	Outcome      string
	AutomationID base.TaskID
	From         *time.Time
	To           *time.Time
	AfterSeq     int64
	BeforeSeq    int64
	Limit        int
}

// EventAutomationSummary is a compact per-automation outcome dot entry for list rendering.
type EventAutomationSummary struct {
	AutomationID   base.TaskID `json:"automationID"`
	Name           string      `json:"name"`
	Status         string      `json:"status"`
	Reason         string      `json:"reason,omitempty"`
	RunID          base.RunID  `json:"runID,omitempty"`
	CoalescedToSeq int64       `json:"coalescedToSeq,omitempty"`
}

// EventWebhookSummary is a compact per-webhook outcome dot entry for list rendering.
type EventWebhookSummary struct {
	WebhookID       base.WebhookID `json:"webhookID"`
	Name            string         `json:"name"`
	Status          string         `json:"status"`
	StatusCode      int            `json:"statusCode,omitempty"`
	PossiblyDropped bool           `json:"possiblyDropped,omitempty"`
}

// EventLogSummary is a lightweight row in GET /api/v1/events/log (never includes message bodies).
type EventLogSummary struct {
	Sequence      int64                    `json:"sequence"`
	EventID       string                   `json:"eventID"`
	ChannelID     base.ChannelID           `json:"channelID"`
	Type          string                   `json:"type"`
	Domain        event.Domain             `json:"domain"`
	SessionID     string                   `json:"sessionID,omitempty"`
	SessionName   string                   `json:"sessionName,omitempty"`
	MessageID     string                   `json:"messageID,omitempty"`
	SenderID      string                   `json:"senderID,omitempty"`
	SenderName    string                   `json:"senderName,omitempty"`
	IsSelf        bool                     `json:"isSelf,omitempty"`
	IsMentionSelf bool                     `json:"isMentionSelf,omitempty"`
	Time          time.Time                `json:"time"`
	AdmittedAt    time.Time                `json:"admittedAt"`
	Automations   []EventAutomationSummary `json:"automations"`
	Webhooks      []EventWebhookSummary    `json:"webhooks"`
}

// EventLogPage is the descending-sequence paginated response for GET /api/v1/events/log.
type EventLogPage struct {
	Items        []EventLogSummary `json:"items"`
	NextCursor   string            `json:"nextCursor,omitempty"`
	PrevCursor   string            `json:"prevCursor,omitempty"`
	HasMore      bool              `json:"hasMore"`
	CoverageFrom *time.Time        `json:"coverageFrom,omitempty"`
}

// EventRunSummary provides lightweight Run + Outbox status linked from an execution attempt.
type EventRunSummary struct {
	RunID        base.RunID `json:"runID"`
	Status       string     `json:"status"`
	Title        string     `json:"title,omitempty"`
	OutboxTotal  int64      `json:"outboxTotal,omitempty"`
	OutboxDone   int64      `json:"outboxDone,omitempty"`
	OutboxFailed int64      `json:"outboxFailed,omitempty"`
	CreatedAt    time.Time  `json:"createdAt"`
	FinishedAt   *time.Time `json:"finishedAt,omitempty"`
}

// EventExecutionDetail describes one Automation's execution for an event, including coalescing chain resolution.
type EventExecutionDetail struct {
	Sequence       int64             `json:"sequence"`
	AutomationID   base.TaskID       `json:"automationID"`
	AutomationName string            `json:"automationName"`
	Status         string            `json:"status"`
	Reason         string            `json:"reason,omitempty"`
	Coalesce       string            `json:"coalesce"`
	CoalescedToSeq int64             `json:"coalescedToSeq,omitempty"`
	FinalSequence  int64             `json:"finalSequence,omitempty"`
	FinalEventID   string            `json:"finalEventID,omitempty"`
	FinalRunID     base.RunID        `json:"finalRunID,omitempty"`
	FinalRunAt     *time.Time        `json:"finalRunAt,omitempty"`
	WindowStart    *time.Time        `json:"windowStart,omitempty"`
	Attempts       []EventAttempt    `json:"attempts"`
	Runs           []EventRunSummary `json:"runs,omitempty"`
	UpdatedAt      time.Time         `json:"updatedAt"`
}

// EventPossibleWebhookDrop indicates a webhook whose queue overflowed during the event's window with no recorded call.
type EventPossibleWebhookDrop struct {
	WebhookID      base.WebhookID     `json:"webhookID"`
	WebhookName    string             `json:"webhookName"`
	DropID         base.WebhookDropID `json:"dropID"`
	StartedAt      time.Time          `json:"startedAt"`
	EndedAt        time.Time          `json:"endedAt"`
	Dropped        int64              `json:"dropped"`
	AcknowledgedAt *time.Time         `json:"acknowledgedAt,omitempty"`
}

// EventSourceResource locates the originating domain object for non-durable system/automation events.
type EventSourceResource struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// EventDetail is the full inspection payload for GET /api/v1/events/log/:eventID.
type EventDetail struct {
	EventID              string                     `json:"eventID"`
	Evaluation           string                     `json:"evaluation"`
	Sequence             int64                      `json:"sequence,omitempty"`
	ChannelID            base.ChannelID             `json:"channelID,omitempty"`
	Type                 string                     `json:"type,omitempty"`
	Domain               event.Domain               `json:"domain,omitempty"`
	SessionID            string                     `json:"sessionID,omitempty"`
	SessionName          string                     `json:"sessionName,omitempty"`
	MessageID            string                     `json:"messageID,omitempty"`
	SenderID             string                     `json:"senderID,omitempty"`
	SenderName           string                     `json:"senderName,omitempty"`
	IsSelf               bool                       `json:"isSelf,omitempty"`
	IsMentionSelf        bool                       `json:"isMentionSelf,omitempty"`
	Time                 *time.Time                 `json:"time,omitempty"`
	AdmittedAt           *time.Time                 `json:"admittedAt,omitempty"`
	Data                 jsontext.Value             `json:"data,omitempty"`
	SourceResource       *EventSourceResource       `json:"sourceResource,omitempty"`
	CoverageFrom         *time.Time                 `json:"coverageFrom,omitempty"`
	Executions           []EventExecutionDetail     `json:"executions"`
	WebhookCalls         []WebhookCall              `json:"webhookCalls"`
	PossibleWebhookDrops []EventPossibleWebhookDrop `json:"possibleWebhookDrops"`
}

// EventRuleDiagnostic reports a strictly read-only rule evaluation for POST /api/v1/events/log/:eventID/diagnose.
type EventRuleDiagnostic struct {
	AutomationID          base.TaskID `json:"automationID"`
	Name                  string      `json:"name"`
	Enabled               bool        `json:"enabled"`
	RuleUpdatedAt         time.Time   `json:"ruleUpdatedAt"`
	RuleUpdatedAfterEvent bool        `json:"ruleUpdatedAfterEvent"`
	Matched               bool        `json:"matched"`
	NeedsContentCheck     bool        `json:"needsContentCheck,omitempty"`
	Reason                string      `json:"reason"`
	Detail                string      `json:"detail,omitempty"`
}

// EventDiagnoseResult holds all per-rule read-only diagnostic results for an event.
type EventDiagnoseResult struct {
	EventID string                `json:"eventID"`
	Items   []EventRuleDiagnostic `json:"items"`
}

// EventChannelHealth summarizes one channel's connectivity and last durable event timestamp.
type EventChannelHealth struct {
	ChannelID   base.ChannelID `json:"channelID"`
	ChannelType string         `json:"channelType"`
	Name        string         `json:"name"`
	Online      bool           `json:"online"`
	LastEventAt *time.Time     `json:"lastEventAt,omitempty"`
}

// EventConsumerHealth summarizes durable consumer progress and gap counts.
type EventConsumerHealth struct {
	Lag         int64 `json:"lag"`
	TailSeq     int64 `json:"tailSeq"`
	FloorSeq    int64 `json:"floorSeq"`
	ConsumerSeq int64 `json:"consumerSeq"`
	GapsCount   int64 `json:"gapsCount"`
}

// EventDropsHealth aggregates in-memory publisher drops and unacknowledged webhook drops.
type EventDropsHealth struct {
	HubSubDropped       uint64 `json:"hubSubDropped"`
	HubObserverDropped  uint64 `json:"hubObserverDropped"`
	HubWSDropped        uint64 `json:"hubWSDropped"`
	WebhookUnackedDrops int64  `json:"webhookUnackedDrops"`
}

// EventHealth is the 30s-cached read-only health snapshot for GET /api/v1/events/health.
type EventHealth struct {
	CoverageFrom *time.Time           `json:"coverageFrom,omitempty"`
	Channels     []EventChannelHealth `json:"channels"`
	Consumer     EventConsumerHealth  `json:"consumer"`
	Drops        EventDropsHealth     `json:"drops"`
}
