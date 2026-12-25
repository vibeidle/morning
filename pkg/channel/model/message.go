package model

import (
	"encoding/json/jsontext"
	"time"
)

const (
	// MessageTypeText denotes the text category.
	MessageTypeText = "text"
	// MessageTypeImage denotes the image category.
	MessageTypeImage = "image"
	// MessageTypeVoice denotes the voice category.
	MessageTypeVoice = "voice"
	// MessageTypeVideo denotes the video category.
	MessageTypeVideo = "video"
	// MessageTypeFile denotes the file category.
	MessageTypeFile = "file"
	// MessageTypeSticker denotes the sticker category.
	MessageTypeSticker = "sticker"
	// MessageTypeLink denotes the link category.
	MessageTypeLink = "link"
	// MessageTypeLocation denotes the location category.
	MessageTypeLocation = "location"
	// MessageTypeContact denotes the contact category.
	MessageTypeContact = "contact"
	// MessageTypeForward denotes the forward category.
	MessageTypeForward = "forward"
	// MessageTypeMixed denotes the mixed category.
	MessageTypeMixed = "mixed"
	// MessageTypeSystem denotes the system category.
	MessageTypeSystem = "system"
	// MessageTypeRecall denotes the recall category.
	MessageTypeRecall = "recall"
	// MessageTypeOther denotes the other category.
	MessageTypeOther = "other"
)

// Message is source message content without morning's local Channel ownership.
type Message struct {
	// ID is the source record's original key, scoped by the currently registered account and parent resource.
	ID string `json:"id"`

	// SessionID is the original session ID containing the message; session information need not be synced yet.
	SessionID string `json:"sessionID"`

	// SessionName is a snapshot of the session name from the source, not the session identity.
	SessionName string `json:"sessionName"`

	// SenderID is the source sender ID; empty when unavailable, such as for system messages.
	SenderID string `json:"senderID"`

	// SenderName is the sender display name from the source; the contact need not be synced yet.
	SenderName string `json:"senderName"`

	// IsSelf indicates whether the source confirms the message was sent by the current Channel account.
	IsSelf bool `json:"isSelf"`

	// IsMentionSelf indicates an explicit mention of the current account; false means unconfirmed, and mentions of all members do not count.
	IsMentionSelf bool `json:"isMentionSelf"`

	// Time is when the source message occurred; zero means unknown and is not filled with local receipt time.
	Time time.Time `json:"time,omitzero" format:"date-time"`

	// Type is the standard message category, using a MessageType constant defined in this file.
	Type string `json:"type"`

	// Content is the standard message body, interpreted according to Type.
	Content string `json:"content"`

	// Media lists attachments carried by the message.
	Media []Media `json:"media"`

	// Mentions lists mentions carried by the message.
	Mentions []Mention `json:"mentions"`

	// Payload is a source extension JSON object; omission means not provided.
	Payload jsontext.Value `json:"payload,omitzero"`

	// ReplyTo identifies the quoted message or input for an Agent reply.
	ReplyTo string `json:"replyTo,omitempty"`

	// Status is empty for ordinary inputs, or the Agent reply/input state.
	Status string `json:"status,omitempty"`

	// SubsessionID is empty on the main timeline.
	SubsessionID string `json:"subsessionID,omitempty"`

	// Subsessions are the direct child threads anchored at this message.
	// Nil means the source did not provide the collection; an empty non-nil
	// slice authoritatively clears every child summary. Present only on anchors.
	Subsessions []SubsessionSummary `json:"subsessions,omitzero"`

	// SubmessageCount counts immediate inline children or on-demand blocks.
	SubmessageCount int `json:"submessageCount,omitzero"`

	// Submessages contains inline children; on-demand blocks are read separately.
	Submessages []Submessage `json:"submessages,omitempty"`
}
