package model

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// Session is persistable session information, locating a source session by ChannelID + ID.
// The definition does not automatically enable session sync; zero times mean unknown, and send targets are not inferred from names or payload.
type Session struct {
	// FromBackup marks reads from an offline copy and is not persisted.
	FromBackup bool `json:"-" gorm:"-"`

	// Backup is local backup progress attached only during queries, never written to the business database.
	Backup *SessionBackup `json:"backup,omitempty" gorm:"-"`

	// ID is the original session ID within the Channel, forming the primary key with ChannelID; it is not derived from contact or group IDs.
	ID string `json:"id" gorm:"column:id;type:text;primaryKey;not null"`

	// ChannelID is the session's local Channel, filled in by the Channel service when converting source information.
	ChannelID base.ChannelID `json:"channelID" gorm:"column:channel_id;type:text;primaryKey;not null"`

	// IndexingState reports source message indexing progress, independently of local backup progress.
	IndexingState string `json:"indexingState,omitempty" gorm:"column:indexing_state;type:text;not null;default:''"`

	// Name is the source session display name; it is not used to infer send targets.
	Name string `json:"name" gorm:"column:name;type:text"`

	// AvatarURL is the avatar URL supplied by the source; storing the URL does not mean the image is cached.
	AvatarURL string `json:"avatarURL,omitempty" gorm:"column:avatar_url;type:text;not null;default:''"`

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
}

// TableName fixes the session table name for Channel backup persistence.
func (Session) TableName() string { return "sessions" }

// Size returns the session's actual compact JSON byte size for list page byte budgets.
func (s Session) Size() int {
	raw, err := json.Marshal(sessionBody{
		IndexingState: s.IndexingState, ID: s.ID, ChannelID: s.ChannelID, Name: s.Name, AvatarURL: s.AvatarURL, ContactID: s.ContactID, GroupID: s.GroupID,
		LastMessageTime: s.LastMessageTime, Content: s.Content, Payload: jsonValue(s.Payload),
	})
	if err != nil {
		return MaxRecordBytes + 1
	}
	return len(raw)
}

// sessionBody is the encoding shape for the session budget; SQL NULL JSON columns are omitted.
type sessionBody struct {
	IndexingState   string         `json:"indexingState,omitempty"`
	ID              string         `json:"id"`
	ChannelID       base.ChannelID `json:"channelID"`
	Name            string         `json:"name"`
	AvatarURL       string         `json:"avatarURL,omitempty"`
	ContactID       string         `json:"contactID"`
	GroupID         string         `json:"groupID"`
	LastMessageTime time.Time      `json:"lastMessageTime"`
	Content         string         `json:"content"`
	Payload         jsontext.Value `json:"payload,omitzero"`
}

// SessionPage is an internal source page whose entries include morning scope.
type SessionPage struct {
	// FromBackup means this page came from a local copy whose content may be incomplete.
	FromBackup bool

	// Items are scoped internal entities in source order.
	Items []Session

	// Pagination contains the current page's bidirectional positions.
	Pagination base.Pagination `json:"pagination"`

	// Total is the matching count provided by the source; nil means not counted.
	Total *int64
}

// Session search item sources.
const (
	SessionSearchSourceOnline    = "online"
	SessionSearchSourceBackup    = "backup"
	SessionSearchSourceDirectory = "directory"
)

// SessionSearchItem represents one lightweight matched session candidate returned by Channel session search.
type SessionSearchItem struct {
	ID              string
	Name            string
	Remark          string
	Kind            string
	LastMessageTime time.Time
	Content         string
	Source          string
}

// SessionSearchResult bundles deduplicated session search results for a single Channel.
type SessionSearchResult struct {
	Items   []SessionSearchItem
	Total   *int64
	HasMore bool
}
