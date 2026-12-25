package model

import (
	"encoding/json/v2"
	"strings"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// ChatSessionSuggestion is a post-turn suggested next user message persisted in chat_sessions.payload.suggestion.
type ChatSessionSuggestion struct {
	Text      string `json:"text"`
	MessageID string `json:"messageID"`
}

// ChatSession stores an administrator conversation without a Channel identity.
type ChatSession struct {
	// ID is the server-generated morning chat session ID; it is not derived from contact or group IDs.
	ID string `json:"id" gorm:"column:id;type:text;primaryKey;not null"`

	// BotID optionally binds this conversation to a Bot; empty means the global Morning chat.
	BotID string `json:"botID,omitempty" gorm:"column:bot_id;type:text;not null;default:'';index:idx_chat_sessions_bot_id"`

	// ProviderID pins the selected LLM provider across turns in this session to preserve prompt cache.
	ProviderID string `json:"-" gorm:"column:provider_id;type:text;not null;default:''"`

	// ModelID pins the logical model or provider/model reference for this session; empty inherits ChatConfig defaults on the next turn.
	ModelID string `json:"modelID" gorm:"column:model_id;type:text;not null;default:''"`

	// Reasoning stores the session's preferred wire reasoning level; empty means Auto (model/provider default).
	Reasoning string `json:"reasoning" gorm:"column:reasoning;type:text;not null;default:''"`

	// FastMode requests priority-speed mode on turns in this session when supported by the selected connection.
	FastMode bool `json:"fastMode" gorm:"column:fast_mode;type:boolean;not null;default:false"`

	// FrozenContext is the JSON ChatFrozenContext captured on the session's first turn; empty until then.
	FrozenContext string `json:"-" gorm:"column:frozen_context;type:text;not null;default:''"`

	// IndexingState reports chat message indexing progress, independently of local backup progress.
	IndexingState string `json:"indexingState,omitempty" gorm:"column:indexing_state;type:text;not null;default:''"`

	// Name is the chat session display name; it is not used to infer send targets.
	Name string `json:"name" gorm:"column:name;type:text"`

	// ContactID is the contact ID explicitly linked by the source; it is empty when unknown or inapplicable.
	ContactID string `json:"contactID" gorm:"column:contact_id;type:text"`

	// GroupID is the group ID explicitly linked by the source; it is empty when unknown or inapplicable.
	GroupID string `json:"groupID" gorm:"column:group_id;type:text"`

	// LastMessageTime is the last message time reported by the source; zero means unknown, and it does not represent local archival progress.
	LastMessageTime time.Time `json:"lastMessageTime" gorm:"column:last_message_time;type:time"`

	// Content is the session preview text supplied by the source; it may be empty and is not guaranteed to be the full last message body.
	Content string `json:"content" gorm:"column:content;type:text"`

	// Payload contains source extension data for the session, stored as a JSON object and parsed when used.
	Payload sqltype.JSON `json:"payload" gorm:"column:payload;type:json"`

	// Running reports whether this session currently has an active turn in progress.
	Running bool `json:"running,omitempty" gorm:"-"`
}

// TableName identifies morning chat storage.
func (ChatSession) TableName() string { return "chat_sessions" }

// Size returns the encoded size for pagination budgets.
func (s ChatSession) Size() int {
	return s.Session().Size()
}

// ChatSessionPage is a page of morning chat records.
type ChatSessionPage struct {
	// Items are records in timeline order.
	Items []ChatSession
	// Pagination locates neighboring pages.
	Pagination base.Pagination
}

// Session returns shared message content for consumers that also handle Channel content.
func (v ChatSession) Session() Session {
	return Session{ID: v.ID, IndexingState: v.IndexingState, Name: v.Name, ContactID: v.ContactID, GroupID: v.GroupID, LastMessageTime: v.LastMessageTime, Content: v.Content, Payload: v.Payload}
}

// Suggestion decodes payload.suggestion when present and valid; returns nil otherwise.
func (v ChatSession) Suggestion() *ChatSessionSuggestion {
	if v.Payload.IsSQLNull() || len(v.Payload.Bytes()) == 0 {
		return nil
	}
	var payload struct {
		Suggestion *ChatSessionSuggestion `json:"suggestion"`
	}
	if err := json.Unmarshal(v.Payload.Bytes(), &payload); err != nil || payload.Suggestion == nil {
		return nil
	}
	if strings.TrimSpace(payload.Suggestion.Text) == "" || payload.Suggestion.MessageID == "" {
		return nil
	}
	return payload.Suggestion
}
