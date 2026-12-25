package channelclient

import (
	"encoding/json/jsontext"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
)

// MessageResp is source message content without morning's local Channel ownership.
type MessageResp struct {
	// ReplyTo is the replied-to message ID in the same session.
	ReplyTo string `json:"replyTo,omitempty"`
	// Status is the source message status.
	Status string `json:"status,omitempty"`
	// Subsessions summarizes an anchor message's direct subsessions; nil means absent, and an empty array clears them.
	Subsessions []SubsessionSummary `json:"subsessions,omitzero"`
	// SubmessageCount is the number of direct children or total on-demand blocks.
	SubmessageCount int `json:"submessageCount,omitzero"`
	// Submessages contains source-provided inline child nodes.
	Submessages []SubmessageResp `json:"submessages,omitempty"`

	// ID is the source record's original key, scoped by the currently registered account and parent resource.
	ID string `json:"id"`

	// SessionID is the original session ID containing the message; session information need not already be synced.
	SessionID string `json:"sessionID"`

	// SubsessionID identifies the owning subsession; empty means the main timeline.
	SubsessionID string `json:"subsessionID,omitempty"`

	// SessionName is the source-provided session name snapshot, not a session identity.
	SessionName string `json:"sessionName"`

	// SenderID is the source sender ID; it is empty when unavailable, such as for system messages.
	SenderID string `json:"senderID"`

	// SenderName is the source-provided sender display name; the contact need not already be synced.
	SenderName string `json:"senderName"`

	// IsSelf is the source confirmation of whether the current Channel account sent the message.
	IsSelf bool `json:"isSelf"`

	// IsMentionSelf indicates an explicit mention of the current account; false means unconfirmed, and mentions of everyone do not count.
	IsMentionSelf bool `json:"isMentionSelf"`

	// Time is the source message occurrence time; zero means unknown and is not filled with the local receipt time.
	Time time.Time `json:"time,omitzero"`

	// Type is the standard message category, using MessageType constants from base/model.
	Type string `json:"type"`

	// Content is the standard message content, interpreted according to Type.
	Content string `json:"content"`

	// Media lists attachments carried by the message.
	Media []base.Media `json:"media"`

	// Mentions lists mentions carried by the message.
	Mentions []base.Mention `json:"mentions"`

	// Payload is the source extension JSON object; omission means it was not provided.
	Payload jsontext.Value `json:"payload,omitzero"`
}

// MessagePage preserves the source's stable order and business keys.
type MessagePage struct {
	// Items contains complete records for the current page; empty pages use an empty array.
	Items []MessageResp `json:"items"`

	// Pagination is the current page's position in both directions.
	Pagination base.Pagination `json:"pagination"`

	// Total is the exact total under the current filter, unaffected by cursors; omitted when counting is expensive.
	Total *int64 `json:"total,omitempty"`
}

// SendReq contains arguments for one message.send call, with at most 100 content blocks.
type SendReq struct {
	// SessionID is the original session ID, scoped to the current Channel.
	SessionID string `json:"sessionID"`

	// SubsessionID replies in an existing subsession; mutually exclusive with AnchorMessageID.
	SubsessionID string `json:"subsessionID,omitempty"`

	// AnchorMessageID opens a subsession anchored to this message or replies to its subsession; mutually exclusive with SubsessionID.
	AnchorMessageID string `json:"anchorMessageID,omitempty"`

	// Contents contains ordered content blocks to send, each becoming a message.
	Contents []SendContent `json:"contents"`

	// Options is the source send-options JSON object, applying to the entire call.
	Options jsontext.Value `json:"options,omitempty"`
}

// SendContent is a content block to send, sharing field names with outbox snapshots and public requests.
type SendContent struct {
	// Type is the standard message category.
	Type string `json:"type"`

	// Content is the content to send.
	Content string `json:"content"`

	// Media lists attachment references to send.
	Media []SendMedia `json:"media,omitempty"`

	// Mentions lists mentions explicitly supported by the source.
	Mentions []base.Mention `json:"mentions,omitempty"`

	// ReplyToMessageID is the source message ID referenced by each block; omitted when unknown.
	ReplyToMessageID string `json:"replyToMessageID,omitempty"`
}

// SendResp is the completion result of message.send, with the same shape as sent frame data.
type SendResp struct {
	// Messages contains the input messages actually produced by this call; for IM, length and order match contents, and id may be empty.
	Messages []MessageResp `json:"messages"`

	// Data is the operation's JSON object result, at most 512 KiB; it may contain partial results on failure.
	Data jsontext.Value `json:"data,omitempty"`
}
