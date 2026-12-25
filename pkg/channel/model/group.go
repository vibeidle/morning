package model

import (
	"encoding/json/jsontext"
)

// Group is a source protocol value without local ownership or server-side remarks.
type Group struct {
	// DisplayName is the final display name determined by the source.
	DisplayName string `json:"displayName"`

	// SortName is the sort key supplied by the source; receivers do not recalculate it.
	SortName string `json:"sortName"`

	// Members returns the complete array ([] for an empty group) in group details. Omitted or empty during sync means clear all members.
	Members []GroupMember `json:"members,omitzero"`
	// ID is the source record's original key, scoped by the currently registered account and parent resource.
	ID string `json:"id"`

	// Name is the group name supplied by the source, not an identity key.
	Name string `json:"name"`

	// Remark is the group remark set by the current account on the source platform.
	Remark string `json:"remark"`

	// AvatarURL is the source group avatar URL; it does not mean the image is saved locally.
	AvatarURL string `json:"avatarURL"`

	// Announcement is the source group announcement; an empty string means absent or cleared.
	Announcement string `json:"announcement"`

	// OwnerID is the source group owner's contact ID; the corresponding Contact need not be synced yet.
	OwnerID string `json:"ownerID"`

	// Payload is a source extension JSON object; omission means not provided.
	Payload jsontext.Value `json:"payload,omitzero"`
}
