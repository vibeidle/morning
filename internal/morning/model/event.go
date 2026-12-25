package model

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"time"

	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// MessageCreated is the only message fact in the log; it keeps references and matching fields, never bodies.
const MessageCreated = "message.created"

// EventLog retains every durable local Channel event in commit order.
// message.created keeps message references and matching fields, never message bodies; other events keep their JSON data.
type EventLog struct {
	Sequence  int64          `json:"sequence" gorm:"column:sequence;type:bigint;primaryKey;autoIncrement:false;index:idx_event_admitted,priority:2;index:idx_event_channel_seq,priority:2,sort:desc"`
	EventID   string         `json:"eventID" gorm:"column:event_id;type:text;not null;uniqueIndex:idx_event_log_event_id"`
	ChannelID base.ChannelID `json:"channelID" gorm:"column:channel_id;type:text;not null;index:idx_event_channel_seq,priority:1;index:idx_event_channel_msg,priority:1"`
	// Type is the Channel event name.
	Type string `json:"type" gorm:"column:type;type:text;not null;default:'message.created'"`
	// SessionID is the message session, or a non-message event's data.sessionID when it is a valid key; empty means Channel-level.
	SessionID string `json:"sessionID" gorm:"column:session_id;type:text;not null"`
	// SessionName is the display name snapshot of the session at ingest time (never message content).
	SessionName string `json:"sessionName,omitempty" gorm:"column:session_name;type:text;not null;default:''"`
	MessageID   string `json:"messageID" gorm:"column:message_id;type:text;not null;index:idx_event_channel_msg,priority:2"`
	SenderID    string `json:"senderID" gorm:"column:sender_id;type:text;not null"`
	// SenderName is the display name snapshot of the sender at ingest time (never message content).
	SenderName    string       `json:"senderName,omitempty" gorm:"column:sender_name;type:text;not null;default:''"`
	IsSelf        bool         `json:"isSelf" gorm:"column:is_self;type:boolean;not null"`
	IsMentionSelf bool         `json:"isMentionSelf" gorm:"column:is_mention_self;type:boolean;not null"`
	Mentions      sqltype.JSON `json:"mentions" gorm:"column:mentions;type:json"`
	// Data is the untrusted JSON object of a non-message event; it is null for message references.
	Data sqltype.JSON `json:"data" gorm:"column:data;type:json"`
	// Depth tracks plugin-emitted event chaining depth (0 for channel events; >= 3 blocks further emit).
	Depth int `json:"depth,omitempty" gorm:"column:depth;type:bigint;not null;default:0"`

	Time       time.Time `json:"time" gorm:"column:time;type:time"`
	AdmittedAt time.Time `json:"admittedAt" gorm:"column:admitted_at;type:time;not null;index:idx_event_admitted,priority:1"`
}

func (EventLog) TableName() string { return "event_log" }

// EventState is the single-row (id=1) sequence, retention floor, and consumer watermark table.
type EventState struct {
	ID          int64 `json:"id" gorm:"column:id;type:bigint;primaryKey;autoIncrement:false"`
	TailSeq     int64 `json:"tailSeq" gorm:"column:tail_seq;type:bigint;not null;default:0"`
	FloorSeq    int64 `json:"floorSeq" gorm:"column:floor_seq;type:bigint;not null;default:0"`
	ConsumerSeq int64 `json:"consumerSeq" gorm:"column:consumer_seq;type:bigint;not null;default:0"`
}

func (EventState) TableName() string { return "event_state" }

// EventGap records an explicitly lost retained range for a consumer.
type EventGap struct {
	Consumer string `json:"consumer" gorm:"column:consumer;type:text;primaryKey"`
	Through  int64  `json:"through" gorm:"column:through;type:bigint;primaryKey;autoIncrement:false"`
	After    int64  `json:"after" gorm:"column:after;type:bigint;not null"`
}

func (EventGap) TableName() string { return "event_gaps" }

// EventAttempt records each start before invocation and its known result afterward.
// An absent FinishedAt is an unknown outcome, which recovery must never invoke again.
type EventAttempt struct {
	StartedAt  time.Time  `json:"startedAt"`
	FinishedAt time.Time  `json:"finishedAt,omitzero"`
	RunID      base.RunID `json:"runID,omitempty"`
	Outcome    string     `json:"outcome,omitempty"`
}

// EventExecution owns the frozen source input and per-key execution progress.
// Coalesce is latest or none; bounded FIFO is available to action owners declaring none.
type EventExecution struct {
	Sequence       int64          `json:"sequence" gorm:"column:sequence;type:bigint;primaryKey;autoIncrement:false"`
	AutomationID   base.TaskID    `json:"automationID" gorm:"column:automation_id;type:text;primaryKey;index:idx_event_execution_key,priority:1"`
	EventID        string         `json:"eventID" gorm:"column:event_id;type:text;not null;default:'';index:idx_event_executions_event_id"`
	CoalescedToSeq int64          `json:"coalescedToSeq,omitempty" gorm:"column:coalesced_to_seq;type:bigint;not null;default:0"`
	WindowStart    *time.Time     `json:"windowStart,omitempty" gorm:"column:window_start;type:time"`
	BotID          string         `json:"botID,omitempty" gorm:"column:bot_id;type:text;not null;default:'';index:idx_event_executions_bot_id"`
	BotStopEpoch   int64          `json:"botStopEpoch,omitempty" gorm:"column:bot_stop_epoch;type:bigint;not null;default:0"`
	ChannelID      base.ChannelID `json:"channelID" gorm:"column:channel_id;type:text;not null;index:idx_event_execution_key,priority:2"`
	SessionID      string         `json:"sessionID" gorm:"column:session_id;type:text;not null;index:idx_event_execution_key,priority:3"`
	// Type selects the frozen Input shape: MessageInput for message.created, PluginInvocation for other events.
	Type      string       `json:"type" gorm:"column:type;type:text;not null;default:'message.created'"`
	MessageID string       `json:"messageID" gorm:"column:message_id;type:text;not null"`
	Coalesce  string       `json:"coalesce" gorm:"column:coalesce;type:text;not null"`
	Status    string       `json:"status" gorm:"column:status;type:text;not null;index:idx_event_execution_status"`
	Reason    string       `json:"reason" gorm:"column:reason;type:text;not null;default:''"`
	Input     sqltype.JSON `json:"input" gorm:"column:input;type:json"`
	Attempts  sqltype.JSON `json:"attempts" gorm:"column:attempts;type:json;not null;default:'[]'"`
	UpdatedAt time.Time    `json:"updatedAt" gorm:"column:updated_at;type:time;not null"`
}

func (EventExecution) TableName() string { return "event_executions" }

// MessageEventReference discards body content and retains only trusted matching facts and display name snapshots.
func MessageEventReference(m Message) EventLog {
	return EventLog{
		Type:          MessageCreated,
		ChannelID:     m.ChannelID,
		SessionID:     m.SessionID,
		SessionName:   m.SessionName,
		MessageID:     m.ID,
		SenderID:      m.SenderID,
		SenderName:    m.SenderName,
		IsSelf:        m.IsSelf,
		IsMentionSelf: m.IsMentionSelf,
		Mentions:      m.Mentions,
		Time:          m.Time,
	}
}

// MatchingInput reconstructs only fields consumed by the current message matcher.
func (e EventLog) MatchingInput() MessageInput {
	return MessageInput{ID: e.MessageID, ChannelID: e.ChannelID, SessionID: e.SessionID, SenderID: e.SenderID, IsSelf: e.IsSelf, IsMentionSelf: e.IsMentionSelf, Time: e.Time, Mentions: e.Mentions.Bytes()}
}

// EventTriggerType reports whether an event name may trigger an event Automation.
// Message facts use message triggers; reserved prefixes, closed empty prefixes, and morning's internal events never enter the log,
// while morning's channel.offline and plugin-emitted plugin.<pkg>.<name> events are explicitly eligible for event Automations.
func EventTriggerType(name string) bool {
	return (event.IsAllowedChannelEvent(name) || name == event.ChannelOffline || event.IsPluginEmittedEvent(name)) && !event.AutomationExcluded(name)
}

// DurableEventType reports whether a local Channel event commits to the log before it is accepted.
func DurableEventType(name string) bool { return event.DurableEventType(name) }

// ChannelEventReference keeps a non-message event's trusted envelope and untrusted JSON object.
// For subsession.updated (L1 content-carrying), content and payload are stripped before storing in event_log.
// data.sessionID, when a valid key, scopes the event to a session; otherwise it is Channel-level.
func ChannelEventReference(ev event.Event) (EventLog, error) {
	if !EventTriggerType(ev.Type) || event.IsPluginEmittedEvent(ev.Type) || ev.ChannelID == "" || ev.ChatSessionID != "" {
		return EventLog{}, errors.ErrInvalidArgument.New("Event is not a durable Channel event")
	}
	rawData := ev.Data
	if ev.Type == event.SubsessionUpdated {
		redacted, err := redactSubsessionEventData(ev.Data)
		if err != nil {
			return EventLog{}, err
		}
		rawData = redacted
	}
	data, err := sqltype.ParseJSON(rawData)
	if err != nil || data.IsSQLNull() {
		return EventLog{}, errors.ErrInvalidArgument.New("Event data must be a JSON object")
	}
	sessionID := EventSessionID(ev.Data)
	sessionName, senderName := EventDisplayNames(ev.Data)
	return EventLog{EventID: ev.ID, Type: ev.Type, ChannelID: base.ChannelID(ev.ChannelID), SessionID: sessionID, SessionName: sessionName, SenderName: senderName, Data: data, Time: ev.Time}, nil
}

// redactSubsessionEventData strips content previews and opaque payloads before persisting subsession.updated to event_log.
func redactSubsessionEventData(raw jsontext.Value) (jsontext.Value, error) {
	var fields map[string]jsontext.Value
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return nil, errors.ErrInvalidArgument.New("Event data must be a JSON object")
	}
	delete(fields, "content")
	delete(fields, "payload")
	sanitized, err := json.Marshal(fields, json.Deterministic(true))
	if err != nil {
		return nil, errors.ErrInvalidArgument.New("Event data must be a JSON object")
	}
	return jsontext.Value(sanitized), nil
}

// StripSourceSessionID strips the admin-only sourceSessionID field from a plugin.changed JSON object.
// Shared by non-admin WebSocket delivery and external Webhook delivery.
func StripSourceSessionID(data jsontext.Value) (jsontext.Value, bool) {
	if len(data) == 0 {
		return nil, false
	}
	var fields map[string]jsontext.Value
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, false
	}
	if _, has := fields["sourceSessionID"]; !has {
		return nil, false
	}
	delete(fields, "sourceSessionID")
	sanitized, err := json.Marshal(fields, json.Deterministic(true))
	if err != nil {
		return nil, false
	}
	return jsontext.Value(sanitized), true
}

// EventDisplayNames extracts optional top-level display name snapshots (never message content) from non-message event data.
// Generic top-level "name" is intentionally ignored so thread/subsession names never overwrite parent session names.
func EventDisplayNames(data jsontext.Value) (sessionName, senderName string) {
	var fields struct {
		SessionName jsontext.Value `json:"sessionName"`
		GroupName   jsontext.Value `json:"groupName"`
		SenderName  jsontext.Value `json:"senderName"`
	}
	if json.Unmarshal(data, &fields) != nil {
		return "", ""
	}
	readStr := func(raw jsontext.Value) string {
		if len(raw) == 0 {
			return ""
		}
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return ""
		}
		return s
	}
	if v := readStr(fields.SessionName); v != "" {
		sessionName = v
	} else if v := readStr(fields.GroupName); v != "" {
		sessionName = v
	}
	senderName = readStr(fields.SenderName)
	return sessionName, senderName
}

// EventSessionID reads data.sessionID as the event's session scope; absent, non-string or invalid values are Channel-level.
func EventSessionID(data jsontext.Value) string {
	var scope struct {
		SessionID jsontext.Value `json:"sessionID"`
	}
	if json.Unmarshal(data, &scope) != nil {
		return ""
	}
	var id string
	if json.Unmarshal(scope.SessionID, &id) != nil || !base.ValidKey(id) {
		return ""
	}
	return id
}

// Event reconstructs the committed envelope for matching and invocation input.
func (e EventLog) Event() event.Event {
	return event.Event{ID: e.EventID, ChannelID: string(e.ChannelID), Type: e.Type, Time: e.Time, Data: jsontext.Value(e.Data.Bytes())}
}

// EventBatchItem pairs a live Event envelope with its optional pre-validated durable EventLog reference.
type EventBatchItem struct {
	Event     event.Event
	Reference *EventLog
}

// EventReportResult reports the per-item admission outcome of ReportEventBatch.
type EventReportResult struct {
	Notification event.PublishResult
	Reason       string
}
