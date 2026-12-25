package http

import (
	"encoding/json/jsontext"
	"time"

	"github.com/vibeidle/morning/internal/morning/model"
)

// SessionsResp preserves pagination cursors for source or built-in sessions.
type SessionsResp struct {
	// ChannelID is the Channel ID allocated by morning; source data does not determine this ownership.
	ChannelID string `json:"channelID"`

	// Items contains records returned by the current page or operation.
	Items []SessionResp `json:"items" binding:"required"`

	// Pagination describes available paging directions; cursors are omitted for directions with no more records.
	Pagination PaginationResp `json:"pagination" binding:"required"`

	// Total is the exact total under the current filters, unaffected by the cursor; omitted if counting is expensive.
	Total *int64 `json:"total,omitempty"`
}

// SessionResp is the morning API output schema; Payload preserves the JSON object.
type SessionResp struct {
	// Backup is the saved backup progress; omitted if no backup has been made.
	Backup *SessionBackupResp `json:"backup,omitempty"`

	// ID is the source record ID, unique within its Channel and parent resource.
	ID string `json:"id" binding:"required"`

	// ChannelID is the trusted Channel ownership assigned by morning.
	ChannelID string `json:"channelID" binding:"required"`

	// IndexingState is indexing or indexed when the source reports message indexing progress.
	IndexingState string `json:"indexingState,omitempty" enums:"indexing,indexed"`

	// Name is the display name provided by the source, not a resource identity.
	Name string `json:"name"`

	// AvatarURL is the avatar URL provided by the source; it does not imply morning has cached the image.
	AvatarURL string `json:"avatarURL,omitempty"`

	// ContactID is the source contact ID within its Channel.
	ContactID string `json:"contactID"`

	// GroupID is the source group ID within its Channel.
	GroupID string `json:"groupID"`

	// LastMessageTime is the source's latest message time; zero means unknown.
	LastMessageTime time.Time `json:"lastMessageTime,omitzero" format:"date-time"`

	// Content is the source session preview text; empty content is still returned as an empty string.
	Content string `json:"content" binding:"required"`

	// Payload is the source extension JSON object, preserving original fields.
	Payload jsontext.Value `json:"payload,omitzero" swaggertype:"object"`
}

// SessionResps projects internal sessions in their original order.
func SessionResps(values []model.Session) []SessionResp {
	out := make([]SessionResp, len(values))
	for i, v := range values {
		out[i] = NewSessionResp(v)
	}
	return out
}

// NewSessionResp converts protocol output without parsing or re-encoding payload.
func NewSessionResp(v model.Session) SessionResp {
	return SessionResp{Backup: sessionBackupResp(v.Backup), ID: v.ID, IndexingState: v.IndexingState, ChannelID: string(v.ChannelID), Name: v.Name, AvatarURL: v.AvatarURL, ContactID: v.ContactID, GroupID: v.GroupID, LastMessageTime: v.LastMessageTime.Local(), Content: v.Content, Payload: v.Payload.Bytes()}
}

// SessionCancelResp indicates whether the source found and canceled the session's current reply.
type SessionCancelResp struct {
	// Canceled indicates that a current reply exists and cancellation has been requested.
	Canceled bool `json:"canceled"`
}
