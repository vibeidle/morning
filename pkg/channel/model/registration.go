package model

import (
	"encoding/json/jsontext"
	"time"
)

const (
	// HeartbeatInterval is the SDK's default application heartbeat interval.
	HeartbeatInterval = 30 * time.Second

	// HeartbeatTimeout is morning's inactivity deadline for online status.
	HeartbeatTimeout = 90 * time.Second
)

// Registration is the SDK registration result, not a server HTTP DTO.
type Registration struct {
	// ChannelID is the Channel ID assigned by morning.
	ChannelID string `json:"channelID"`

	// HeartbeatIntervalSeconds is the heartbeat interval in seconds.
	HeartbeatIntervalSeconds int `json:"heartbeatIntervalSeconds"`

	// HeartbeatTimeoutSeconds is the number of seconds before morning considers the Channel offline.
	HeartbeatTimeoutSeconds int `json:"heartbeatTimeoutSeconds"`
}

// HeartbeatResponse acknowledges the current binding.
type HeartbeatResponse struct {
	Alive bool `json:"alive"`
}

// RegisterReq is the SDK registration input, maintained independently of morning's request DTO.
type RegisterReq struct {
	// ProtocolVersion is the HTTP protocol version, currently 1.
	ProtocolVersion int `json:"protocolVersion"`

	// Finger is the stable installation fingerprint used to pin the registered installation.
	Finger string `json:"finger"`

	// ChannelType is the source type; together with AccountID, it identifies an account instance.
	ChannelType string `json:"channelType"`

	// AccountID identifies the adapter account instance, preserving case and the full original format.
	AccountID string `json:"accountID"`

	// SelfID identifies the current user in platform contacts and messages; empty means absent and is not inferred from AccountID.
	SelfID string `json:"selfID,omitempty"`

	// DisplayName is the account display name reported by the source.
	DisplayName string `json:"displayName"`

	// AvatarURL is the avatar URL reported by the source.
	AvatarURL string `json:"avatarURL"`

	// Icon is an optional validated Lucide icon name or single-path SVG specification reported by the source.
	Icon *ChannelIcon `json:"icon,omitempty"`

	// Payload is a source extension JSON object.
	Payload jsontext.Value `json:"payload,omitempty"`

	// RequestedChannelID optionally requests restoring a previously assigned Channel ID after server reinstall.
	RequestedChannelID string `json:"requestedChannelID,omitempty"`
}
