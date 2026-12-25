package model

import (
	"encoding/json/jsontext"
	"time"
)

// Session is a source protocol value without local ownership or server-side remarks.
type Session struct {
	// ID is the source record's original key, scoped by the currently registered account and parent resource.
	ID string `json:"id"`

	// IndexingState is indexing or indexed when the source reports message indexing progress.
	IndexingState string `json:"indexingState,omitempty" enums:"indexing,indexed"`

	// Name is the source session display name and is not used to infer send targets.
	Name string `json:"name"`

	// AvatarURL is the avatar URL supplied by the source; storing the URL does not mean the image is cached.
	AvatarURL string `json:"avatarURL,omitempty"`

	// ContactID is the contact ID explicitly associated by the source; empty when unknown or inapplicable.
	ContactID string `json:"contactID"`

	// GroupID is the group ID explicitly associated by the source; empty when unknown or inapplicable.
	GroupID string `json:"groupID"`

	// LastMessageTime is the last message time reported by the source; zero means unknown and does not indicate local archive progress.
	LastMessageTime time.Time `json:"lastMessageTime,omitzero" format:"date-time"`

	// Content is the session preview text supplied by the source; it may be empty and is not guaranteed to be the full last message body.
	Content string `json:"content"`

	// Payload is a source extension JSON object; omission means not provided.
	Payload jsontext.Value `json:"payload,omitzero"`
}
