package model

import (
	"encoding/json/v2"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// ChatMessage stores an administrator conversation without a Channel identity.
type ChatMessage struct {
	// ID is the chat message ID; together with SessionID it forms the primary key.
	ID string `json:"id" gorm:"type:text;column:id;primaryKey;not null"`

	// SessionID is the original session ID containing the message; session information need not be synced yet.
	SessionID string `json:"sessionID" gorm:"type:text;column:session_id;primaryKey;not null"`

	// SessionName is a snapshot of the session name supplied by the source, not the session identity.
	SessionName string `json:"sessionName" gorm:"type:text;column:session_name"`

	// SenderID is the source sender ID; it is empty when unavailable, such as for system messages.
	SenderID string `json:"senderID" gorm:"type:text;column:sender_id"`

	// SenderName is the sender display name supplied by the source; the contact need not be synced yet.
	SenderName string `json:"senderName" gorm:"type:text;column:sender_name"`

	// IsSelf is the source's confirmation that the administrator sent the message.
	IsSelf bool `json:"isSelf" gorm:"type:boolean;column:is_self"`

	// IsMentionSelf marks an explicit mention of the current account; false means unconfirmed, and mentions of everyone do not count.
	IsMentionSelf bool `json:"isMentionSelf" gorm:"column:is_mention_self;type:boolean;not null"`

	// Time is the occurrence time of the chat message; zero means unknown and is not filled with local reception time.
	Time time.Time `json:"time" gorm:"type:time;column:time"`

	// Type is the standard message category from the MessageType constants in base/model.
	Type string `json:"type" gorm:"type:text;column:type"`

	// Content is the standard message body, interpreted according to Type.
	Content string `json:"content" gorm:"type:text;column:content"`

	// ReplyTo is the ID of a replied-to or quoted message in the same session; it is empty when only a quote snapshot exists.
	ReplyTo string `json:"replyTo" gorm:"column:reply_to;type:text;not null;default:''"`

	// SteerInputID is the internal acceptance boundary until supplementary input has a reconciled outcome.
	SteerInputID base.AgentEntryID `json:"-" gorm:"column:steer_input_id;type:text;index"`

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

// TableName identifies morning chat storage.
func (ChatMessage) TableName() string { return "chat_messages" }

// Size returns the encoded size for pagination budgets.
func (m ChatMessage) Size() int {
	raw, err := json.Marshal(messageBody{
		ID: m.ID, SessionID: m.SessionID, SessionName: m.SessionName,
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

// ChatMessagePage is a page of morning chat records.
type ChatMessagePage struct {
	// Items are records in timeline order.
	Items []ChatMessage
	// Pagination locates neighboring pages.
	Pagination base.Pagination
}

// Message returns shared message content for consumers that also handle Channel content.
func (v ChatMessage) Message() Message {
	return Message{ID: v.ID, SessionID: v.SessionID, SessionName: v.SessionName, SenderID: v.SenderID, SenderName: v.SenderName, IsSelf: v.IsSelf, IsMentionSelf: v.IsMentionSelf, Time: v.Time, Type: v.Type, Content: v.Content, ReplyTo: v.ReplyTo, Status: v.Status, SubsessionID: v.SubsessionID, Subsessions: v.Subsessions, SubmessageCount: v.SubmessageCount, Submessages: v.Submessages, Media: v.Media, Mentions: v.Mentions, Payload: v.Payload}
}

// ChatMessageContent keeps common message content without Channel ownership.
func ChatMessageContent(v Message) ChatMessage {
	return ChatMessage{ID: v.ID, SessionID: v.SessionID, SessionName: v.SessionName, SenderID: v.SenderID, SenderName: v.SenderName, IsSelf: v.IsSelf, IsMentionSelf: v.IsMentionSelf, Time: v.Time, Type: v.Type, Content: v.Content, ReplyTo: v.ReplyTo, Status: v.Status, SubsessionID: v.SubsessionID, Subsessions: v.Subsessions, SubmessageCount: v.SubmessageCount, Submessages: v.Submessages, Media: v.Media, Mentions: v.Mentions, Payload: v.Payload}
}

// DecodeSubsessions reads the persisted thread summary.
func (m ChatMessage) DecodeSubsessions() ([]SubsessionSummary, error) {
	return m.Message().DecodeSubsessions()
}
