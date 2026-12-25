package model

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// Message states; empty means an ordinary message or Agent input already included in context.
const (
	// MessageStatusAwaitingInput is an idle reply waiting for a durable questionnaire answer.
	MessageStatusAwaitingInput = "awaiting_input"
	// MessageStatusUnconsumed is accepted Agent input that the model did not read before execution ended.
	MessageStatusUnconsumed = "unconsumed"
	// MessageStatusRunning is an Agent reply segment in progress.
	MessageStatusRunning = "running"
	// MessageStatusSucceeded is a successful Agent reply segment.
	MessageStatusSucceeded = "succeeded"
	// MessageStatusFailed is a failed Agent reply segment.
	MessageStatusFailed = "failed"
	// MessageStatusCanceled is a canceled Agent reply segment.
	MessageStatusCanceled = "canceled"
	// MessageStatusInterrupted is an interrupted Agent reply segment.
	MessageStatusInterrupted = "interrupted"
)

// ValidMessageStatus reports whether a message status belongs to the protocol value domain; empty is valid.
func ValidMessageStatus(status string) bool {
	switch status {
	case "", MessageStatusAwaitingInput, MessageStatusUnconsumed, MessageStatusRunning, MessageStatusSucceeded, MessageStatusFailed, MessageStatusCanceled, MessageStatusInterrupted:
		return true
	}
	return false
}

// Message is a persistable message record, locating the source message by ChannelID + SessionID + ID.
// Time is the occurrence time at the source; sync state stores the sync position, and local write time does not imply source order.
type Message struct {
	// FromBackup marks reads from an offline copy and is not persisted.
	FromBackup bool `json:"-" gorm:"-"`

	// ID is the source message ID; together with ChannelID and SessionID it forms the primary key.
	ID string `json:"id" gorm:"type:text;column:id;primaryKey;not null"`

	// ChannelID is the message's local Channel, supplied by the Channel service from the trusted connection identity.
	ChannelID base.ChannelID `json:"channelID" gorm:"column:channel_id;type:text;primaryKey;not null"`

	// SessionID is the original session ID containing the message; session information need not be synced yet.
	SessionID string `json:"sessionID" gorm:"type:text;column:session_id;primaryKey;not null"`

	// SessionName is a snapshot of the session name supplied by the source, not the session identity.
	SessionName string `json:"sessionName" gorm:"type:text;column:session_name"`

	// SenderID is the source sender ID; it is empty when unavailable, such as for system messages.
	SenderID string `json:"senderID" gorm:"type:text;column:sender_id"`

	// SenderName is the sender display name supplied by the source; the contact need not be synced yet.
	SenderName string `json:"senderName" gorm:"type:text;column:sender_name"`

	// IsSelf is the source's confirmation that the current Channel account sent the message.
	IsSelf bool `json:"isSelf" gorm:"type:boolean;column:is_self"`

	// IsMentionSelf marks an explicit mention of the current account; false means unconfirmed, and mentions of everyone do not count.
	IsMentionSelf bool `json:"isMentionSelf" gorm:"column:is_mention_self;type:boolean;not null"`

	// Time is the occurrence time of the source message; zero means unknown and is not filled with local reception time.
	Time time.Time `json:"time" gorm:"type:time;column:time"`

	// Type is the standard message category from the MessageType constants in base/model.
	Type string `json:"type" gorm:"type:text;column:type"`

	// Content is the standard message body, interpreted according to Type.
	Content string `json:"content" gorm:"type:text;column:content"`

	// ReplyTo is the ID of a replied-to or quoted message in the same session; it is empty when only a quote snapshot exists.
	ReplyTo string `json:"replyTo" gorm:"column:reply_to;type:text;not null;default:''"`

	// Status is empty for ordinary messages; other values use the MessageStatus constants.
	Status string `json:"status" gorm:"column:status;type:text;not null;default:''"`

	// SubsessionID identifies the containing subsession; empty means the main timeline.
	SubsessionID string `json:"subsessionID" gorm:"column:subsession_id;type:text;not null;default:''"`

	// Subsessions is a JSON array of direct child subsession summaries for an anchor message, authoritative from the subsessions table; SQL NULL means absent and [] means clear.
	Subsessions sqltype.JSON `json:"subsessions" gorm:"column:subsessions;type:json"`

	// SubmessageCount is the number of direct inline children or total on-demand blocks; 0 means none.
	SubmessageCount int64 `json:"submessageCount" gorm:"column:submessage_count;type:bigint;not null;default:0"`

	// Submessages is the inline submessage tree JSON; on-demand blocks do not write this column, and SQL NULL means absent.
	Submessages sqltype.JSON `json:"submessages" gorm:"column:submessages;type:json"`

	// Media is attachment list JSON; decode it as []Media only when attachments are needed.
	Media sqltype.JSON `json:"media" gorm:"column:media;type:json"`

	// Mentions is mention list JSON; decode it as []Mention only when mentions are needed.
	Mentions sqltype.JSON `json:"mentions" gorm:"column:mentions;type:json"`

	// Payload contains source extension data for the message, stored as a JSON object and parsed when used.
	Payload sqltype.JSON `json:"payload" gorm:"type:json;column:payload"`
}

// Size returns the message's actual compact JSON byte size for list page byte budgets.
func (m Message) Size() int {
	raw, err := json.Marshal(messageBody{
		ID: m.ID, ChannelID: m.ChannelID, SessionID: m.SessionID, SessionName: m.SessionName,
		SenderID: m.SenderID, SenderName: m.SenderName, IsSelf: m.IsSelf, IsMentionSelf: m.IsMentionSelf,
		Time: m.Time, Type: m.Type, Content: m.Content, ReplyTo: m.ReplyTo, Status: m.Status,
		SubsessionID: m.SubsessionID, Subsessions: jsonValue(m.Subsessions), SubmessageCount: m.SubmessageCount,
		Submessages: jsonValue(m.Submessages), Media: jsonValue(m.Media), Mentions: jsonValue(m.Mentions), Payload: jsonValue(m.Payload),
	})
	if err != nil {
		return MaxRecordBytes + 1
	}
	return len(raw)
}

// messageBody is the encoding shape for the message budget; SQL NULL JSON columns are omitted, and non-NULL columns are counted as-is.
type messageBody struct {
	ID              string         `json:"id"`
	ChannelID       base.ChannelID `json:"channelID"`
	SessionID       string         `json:"sessionID"`
	SessionName     string         `json:"sessionName"`
	SenderID        string         `json:"senderID"`
	SenderName      string         `json:"senderName"`
	IsSelf          bool           `json:"isSelf"`
	IsMentionSelf   bool           `json:"isMentionSelf"`
	Time            time.Time      `json:"time"`
	Type            string         `json:"type"`
	Content         string         `json:"content"`
	ReplyTo         string         `json:"replyTo"`
	Status          string         `json:"status"`
	SubsessionID    string         `json:"subsessionID"`
	Subsessions     jsontext.Value `json:"subsessions,omitzero"`
	SubmessageCount int64          `json:"submessageCount"`
	Submessages     jsontext.Value `json:"submessages,omitzero"`
	Media           jsontext.Value `json:"media,omitzero"`
	Mentions        jsontext.Value `json:"mentions,omitzero"`
	Payload         jsontext.Value `json:"payload,omitzero"`
}

func jsonValue(value sqltype.JSON) jsontext.Value {
	if value.IsSQLNull() {
		return nil
	}
	return value.Bytes()
}

// TableName fixes the message table name. The definition does not automatically enable message archival.
func (Message) TableName() string { return "messages" }

// DecodeSubsessions parses the anchor summary array; SQL NULL returns nil.
func (m Message) DecodeSubsessions() ([]SubsessionSummary, error) {
	if m.Subsessions.IsSQLNull() {
		return nil, nil
	}
	return m.Subsessions.Decode[[]SubsessionSummary]()
}

// SubsessionsTruncated reads payload.subsessionsTruncated; absent or null means false.
func (m Message) SubsessionsTruncated() (bool, error) {
	if m.Payload.IsSQLNull() {
		return false, nil
	}
	var payload struct {
		SubsessionsTruncated bool `json:"subsessionsTruncated"`
	}
	if err := json.Unmarshal(m.Payload.Bytes(), &payload); err != nil {
		return false, errors.ErrUpstream.New("Invalid Channel message payload.")
	}
	return payload.SubsessionsTruncated, nil
}

// MessagePageFit returns the length of the prefix in read order that fits [MaxPageBytes], retaining at least one record when nonempty.
func MessagePageFit(items []Message) int { return PageFit(items) }

// MessageQuery contains internal message filters using an absolute [start,end) time range.
type MessageQuery struct {
	// SessionID is the original session ID scoped to the current Channel.
	SessionID string

	// SubsessionID filters subsessions; empty reads only the main timeline.
	SubsessionID string

	// Start is the inclusive lower time bound, normalized at entry to an absolute RFC3339 time; empty imposes no restriction.
	Start string

	// End is the exclusive upper time bound, normalized at entry to an absolute RFC3339 time; empty imposes no restriction.
	End string

	// After is the exclusive lower bound, mutually exclusive with Before.
	After string `json:"after,omitempty"`
	// Before is the exclusive upper bound; END locates the last page.
	Before string `json:"before,omitempty"`

	// Limit is the page size; zero uses 100, and the maximum is 500.
	Limit int

	// Type matches the message category exactly; omission imposes no restriction.
	Type string

	// Keyword matches a case-sensitive literal substring in local history or offline backups; online sources reject nonempty values.
	Keyword string

	// SenderID matches the source sender ID exactly; omission imposes no restriction.
	SenderID string

	// Source selects the read target: empty reads online with offline backup fallback; "backup" reads the local backup directly.
	Source string
}

// MessagePage is an internal source page whose entries include morning scope.
type MessagePage struct {
	// FromBackup means this page came from a local copy whose content may be incomplete.
	FromBackup bool

	// Items are scoped internal entities in source order.
	Items []Message

	// Pagination contains the current page's bidirectional positions.
	Pagination base.Pagination `json:"pagination"`

	// Total is the matching count provided by the source; nil means not counted.
	Total *int64
}

// MessageContext holds a target message together with its surrounding chronological window.
type MessageContext struct {
	Target       Message
	Items        []Message
	BeforeCursor string
	AfterCursor  string
	FromBackup   bool
}

// MessageEstimateQuery selects a source-local range, aligned outward to the effective granularity.
type MessageEstimateQuery struct {
	// SessionID is the original session ID, scoped to the current Channel.
	SessionID string
	// SubsessionID selects a timeline; unsupported subsessions return not_found.
	SubsessionID string
	// Start accepts RFC3339 or a date at source-local midnight; omission starts at the earliest message.
	Start string
	// End is exclusive, accepts the same formats as Start, and defaults or clamps to now.
	End string
	// G is hour or day. If omitted, an hour-aligned range shorter than 24 hours uses hour; otherwise day. Omitted Start uses day.
	G string
}

// MessageEstimateCounts counts top-level messages with known times, without quoted or forwarded children.
type MessageEstimateCounts struct {
	// Messages counts each top-level message once.
	Messages int64
	// TextBytes counts UTF-8 bytes of top-level text messages' own text, excluding quotes, media and transcripts.
	TextBytes int64
	// Tokens estimates the same text as TextBytes; nil means unavailable, while zero is a known estimate.
	Tokens *int64
	// Types maps standard top-level message types to positive counts summing to Messages.
	Types map[string]int64
}

// MessageEstimateItem contains a nonempty half-open bucket within the effective range.
type MessageEstimateItem struct {
	// Start is the inclusive bucket bound with the source-local offset.
	Start time.Time
	// End is the exclusive bucket bound with the source-local offset.
	End time.Time
	// Messages counts each top-level message once.
	Messages int64
	// TextBytes counts UTF-8 bytes of top-level text messages' own text, excluding quotes, media and transcripts.
	TextBytes int64
	// Tokens estimates the same text as TextBytes; nil means unavailable, while zero is a known estimate.
	Tokens *int64
	// Types maps standard top-level message types to positive counts summing to Messages.
	Types map[string]int64
}

// MessageEstimate contains complete counts; unfinished statistics return a retryable unavailable error.
type MessageEstimate struct {
	// G is the effective granularity: hour (up to 366 days) or day (up to 3660 days).
	G string
	// Start is the effective inclusive bound after defaulting and outward alignment.
	Start time.Time
	// End is the effective exclusive bound after alignment and clamping, at most the end of the current hour.
	End time.Time
	// Total is the sum of Items; tokens are optional when the source cannot estimate them.
	Total MessageEstimateCounts
	// Items contains nonempty, nonoverlapping buckets in ascending Start order; empty buckets are omitted.
	Items []MessageEstimateItem
}

// MessageEstimateResult pairs an estimate payload with source declaration and backup provenance.
type MessageEstimateResult struct {
	// Declared is true when the online source declared and answered message.estimate.
	Declared bool
	// FromBackup is true when the buckets were aggregated from the local backup database.
	FromBackup bool
	// Estimate holds the bucket counts when Declared or FromBackup is true.
	Estimate MessageEstimate
}
