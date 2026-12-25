package model

import (
	"encoding/json/jsontext"
)

// GroupMember is a source protocol value without local ownership or server-side remarks.
type GroupMember struct {
	// DisplayName is the final display name determined by the source.
	DisplayName string `json:"displayName"`

	// SortName is the sort key supplied by the source; receivers do not recalculate it.
	SortName string `json:"sortName"`

	// Name is a snapshot of the member's source name.
	Name string `json:"name"`

	// Remark is a snapshot of the current source account's member remark.
	Remark string `json:"remark"`

	// ContactID is the source contact ID; the corresponding Contact need not be synced yet.
	ContactID string `json:"contactID"`

	// NickName is the source group nickname and does not override the contact name.
	NickName string `json:"nickName"`
	// Payload is a source extension JSON object; omission means not provided.
	Payload jsontext.Value `json:"payload,omitzero"`
}
