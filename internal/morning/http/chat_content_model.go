package http

import (
	"encoding/json/jsontext"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// ChatSessionSuggestionResp is the post-turn suggested next user message for a morning chat session.
type ChatSessionSuggestionResp struct {
	// Text is the suggested follow-up message text.
	Text string `json:"text" binding:"required"`
	// MessageID is the assistant turn message ID that produced this suggestion.
	MessageID string `json:"messageID" binding:"required"`
}

// ChatSessionResp is morning chat content without Channel ownership.
type ChatSessionResp struct {
	// ID identifies the chat record within its parent resource.
	ID string `json:"id" binding:"required"`

	// BotID identifies the bound Bot when this conversation belongs to a Bot; empty means global Morning chat.
	BotID string `json:"botID,omitempty"`

	// IndexingState is indexing or indexed when the source reports message indexing progress.
	IndexingState string `json:"indexingState,omitempty" enums:"indexing,indexed"`

	// Name is the display name provided by the source, not a resource identity.
	Name string `json:"name"`

	// ModelID is the session's logical model or provider/model reference; empty follows the instance ChatConfig default.
	ModelID string `json:"modelID"`

	// Reasoning is the session's preferred reasoning effort level; empty means Auto (model/provider default).
	Reasoning string `json:"reasoning" enums:",off,minimal,low,medium,high,xhigh,max"`

	// FastMode reports whether priority-speed mode is requested for turns in this session.
	FastMode bool `json:"fastMode"`

	// ContactID is optional shared transcript metadata.
	ContactID string `json:"contactID"`

	// GroupID is optional shared transcript metadata.
	GroupID string `json:"groupID"`

	// LastMessageTime is the source's latest message time; zero means unknown.
	LastMessageTime time.Time `json:"lastMessageTime,omitzero" format:"date-time"`

	// Content is the source session preview text; empty content is still returned as an empty string.
	Content string `json:"content" binding:"required"`

	// Payload is the source extension JSON object, preserving original fields.
	Payload jsontext.Value `json:"payload,omitzero" swaggertype:"object"`

	// Running reports whether this conversation currently has an active turn in progress.
	Running bool `json:"running,omitempty"`

	// Suggestion is the post-turn suggested next user message, if any.
	Suggestion *ChatSessionSuggestionResp `json:"suggestion,omitempty"`
}

func chatSessionResp(v model.ChatSession) ChatSessionResp {
	m := NewSessionResp(v.Session())
	var suggestion *ChatSessionSuggestionResp
	if s := v.Suggestion(); s != nil {
		suggestion = &ChatSessionSuggestionResp{Text: s.Text, MessageID: s.MessageID}
	}
	return ChatSessionResp{ID: m.ID, BotID: v.BotID, IndexingState: m.IndexingState, Name: m.Name, ModelID: v.ModelID, Reasoning: v.Reasoning, FastMode: v.FastMode, ContactID: m.ContactID, GroupID: m.GroupID, LastMessageTime: m.LastMessageTime, Content: m.Content, Payload: m.Payload, Running: v.Running, Suggestion: suggestion}
}

// ChatSessionsQuery binds morning chat session list pagination and optional keyword/Bot filtering.
type ChatSessionsQuery struct {
	// After is the opaque cursor returned by a previous page.
	After string `form:"after" binding:"max=8192" maxLength:"8192"`
	// Before is the exclusive upper bound, mutually exclusive with after; END locates the last page.
	Before string `form:"before" binding:"max=8192" maxLength:"8192"`
	// Limit is the per-page limit; zero defaults to 100, with a maximum of 500.
	Limit int `form:"limit,default=100" binding:"min=1,max=500"`
	// Keyword filters sessions by case-insensitive literal substring on name or preview content.
	Keyword string `form:"keyword" binding:"max=200" maxLength:"200"`
	// BotID filters sessions bound to a specific Bot. Mutually exclusive with general=true.
	BotID string `form:"botID" binding:"max=128" maxLength:"128"`
	// General restricts results to global Morning chat sessions (botID == ""). Mutually exclusive with botID.
	General bool `form:"general"`
}

// Validate checks morning chat session list pagination and filter constraints.
func (q ChatSessionsQuery) Validate() error {
	if q.BotID != "" && q.General {
		return errors.ErrInvalidArgument
	}
	return validateHistoryQuery(q.After, q.Before, q.Limit)
}

// UpdateChatSessionReq updates conversation name and per-session model/reasoning/fast preferences; it is never a user message or question answer.
type UpdateChatSessionReq struct {
	// Name updates the conversation title; empty string resets to unnamed; max 200 runes. Omitted preserves the current title; null is rejected.
	Name *string `json:"name,omitzero" maxLength:"200"`
	// ModelID updates the session's logical model or provider/model reference; empty string resets to follow default. Omitted preserves the current value; null is rejected.
	ModelID *string `json:"modelID,omitzero"`
	// Reasoning updates the session's preferred reasoning effort level; empty string means Auto. Omitted preserves the current value; null is rejected.
	Reasoning *string `json:"reasoning,omitzero" enums:",off,minimal,low,medium,high,xhigh,max"`
	// FastMode toggles priority-speed mode for this session. Omitted preserves the current value; null is rejected.
	FastMode *bool `json:"fastMode,omitzero"`
}

// ChatSessionsResp contains a page of morning chat records.
type ChatSessionsResp struct {
	// Items contains saved records.
	Items []ChatSessionResp `json:"items" binding:"required"`
	// Pagination locates neighboring pages.
	Pagination PaginationResp `json:"pagination" binding:"required"`
}

// ChatMessageResp is morning chat content without Channel ownership.
type ChatMessageResp struct {
	// ID identifies the chat record within its parent resource.
	ID string `json:"id" binding:"required"`

	// BotID identifies the bound Bot when this conversation belongs to a Bot; empty means global Morning chat.
	BotID string `json:"botID,omitempty"`

	// SessionID identifies the morning chat conversation.
	SessionID string `json:"sessionID" binding:"required"`

	// SessionName is the session display name snapshot carried by the message.
	SessionName string `json:"sessionName"`

	// SenderID is the source sender ID; empty if unknown.
	SenderID string `json:"senderID"`

	// SenderName is the sender display name snapshot carried by the message.
	SenderName string `json:"senderName"`

	// IsSelf indicates whether the source confirms the current account sent the message.
	IsSelf bool `json:"isSelf"`

	// IsMentionSelf indicates an explicit mention of the current account; false means unconfirmed, and mentions of all members do not count.
	IsMentionSelf bool `json:"isMentionSelf"`

	// Time is when the event occurred at the source; omitted if unknown, never replaced with the receipt time.
	Time time.Time `json:"time,omitzero" format:"date-time"`

	// Type is the message or resource category, interpreted according to the endpoint contract.
	Type string `json:"type" binding:"required"`

	// Content is the message body, with meaning determined by Type.
	Content string `json:"content"`

	// ReplyTo is the replied-to or quoted message ID in the same session; empty if only a quote snapshot is available.
	ReplyTo string `json:"replyTo,omitempty"`

	// Status is the message status; empty for ordinary messages, otherwise the status of an Agent input or reply segment.
	Status string `json:"status,omitempty"`

	// SubsessionID is the containing subsession; omission means the main timeline.
	SubsessionID string `json:"subsessionID,omitempty"`

	// Subsessions contains direct child subsession summaries on the anchor message; the subsessions table is authoritative.
	Subsessions []SubsessionSummaryResp `json:"subsessions,omitzero"`

	// SubmessageCount is the number of direct inline children or total on-demand blocks; omitted when 0.
	SubmessageCount int `json:"submessageCount,omitzero"`

	// Submessages is the inline submessage tree; on-demand blocks are read through submessage.list.
	Submessages []SubmessageResp `json:"submessages,omitempty"`

	// Media lists message attachments; JSON subvalues do not have separate tables.
	Media []base.Media `json:"media"`

	// Mentions lists message mentions; JSON subvalues do not have separate tables.
	Mentions []base.Mention `json:"mentions"`

	// Payload is the source extension JSON object, preserving original fields.
	Payload jsontext.Value `json:"payload,omitzero" swaggertype:"object"`
}

func chatMessageResp(v model.ChatMessage) (ChatMessageResp, error) {
	m, err := NewMessageResp(v.Message())
	if err != nil {
		return ChatMessageResp{}, err
	}
	return ChatMessageResp{ID: m.ID, SessionID: m.SessionID, SessionName: m.SessionName, SenderID: m.SenderID, SenderName: m.SenderName, IsSelf: m.IsSelf, IsMentionSelf: m.IsMentionSelf, Time: m.Time, Type: m.Type, Content: m.Content, ReplyTo: m.ReplyTo, Status: m.Status, SubsessionID: m.SubsessionID, Subsessions: m.Subsessions, SubmessageCount: m.SubmessageCount, Submessages: m.Submessages, Media: m.Media, Mentions: m.Mentions, Payload: m.Payload}, nil
}

// ChatMessagesResp contains a page of morning chat records.
type ChatMessagesResp struct {
	// Items contains saved records.
	Items []ChatMessageResp `json:"items" binding:"required"`
	// Pagination locates neighboring pages.
	Pagination PaginationResp `json:"pagination" binding:"required"`
}

// CreateChatSessionReq names a new morning chat conversation and optionally sets per-session model/reasoning/fast preferences.
type CreateChatSessionReq struct {
	// BotID optionally binds the new conversation to a Bot.
	BotID string `json:"botID,omitempty"`
	// Name is the display name; empty creates an unnamed conversation that auto-titles from the first user message.
	Name string `json:"name" binding:"max=200"`
	// ModelID optionally pins the session's logical model or provider/model reference.
	ModelID string `json:"modelID,omitempty"`
	// Reasoning optionally sets the session's preferred reasoning effort level.
	Reasoning string `json:"reasoning,omitempty" enums:",off,minimal,low,medium,high,xhigh,max"`
	// FastMode optionally enables priority-speed mode for this session.
	FastMode bool `json:"fastMode,omitempty"`
}

// Message returns common transcript content for clients displaying both chat and source messages.
func (v ChatMessageResp) Message() MessageResp {
	return MessageResp{ID: v.ID, SessionID: v.SessionID, SessionName: v.SessionName, SenderID: v.SenderID, SenderName: v.SenderName, IsSelf: v.IsSelf, IsMentionSelf: v.IsMentionSelf, Time: v.Time, Type: v.Type, Content: v.Content, ReplyTo: v.ReplyTo, Status: v.Status, SubsessionID: v.SubsessionID, Subsessions: v.Subsessions, SubmessageCount: v.SubmessageCount, Submessages: v.Submessages, Media: v.Media, Mentions: v.Mentions, Payload: v.Payload}
}
