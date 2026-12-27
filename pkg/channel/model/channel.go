package model

import (
	"encoding/json/jsontext"
)

// Info is a source protocol value without local ownership or server-side remarks.
type Info struct {
	// ChannelType is the adapter's source type; together with AccountID, it identifies an account instance.
	ChannelType string `json:"channelType"`

	// AccountID identifies the adapter account instance, preserving case and the full original format.
	AccountID string `json:"accountID"`

	// SelfID identifies the current user in platform contacts and messages; empty means absent and is not inferred from AccountID.
	SelfID string `json:"selfID,omitempty"`

	// DisplayName is the account display name supplied by the source, not an identity key.
	DisplayName string `json:"displayName"`

	// AvatarURL is the account avatar URL reported by the source.
	AvatarURL string `json:"avatarURL"`

	// Icon is an optional validated Lucide icon name or single-path SVG specification reported by the source.
	Icon *ChannelIcon `json:"icon,omitempty"`

	// Payload is a source extension JSON object; omission means not provided.
	Payload jsontext.Value `json:"payload,omitzero"`
}
