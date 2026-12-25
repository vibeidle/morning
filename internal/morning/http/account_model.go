package http

import base "github.com/vibeidle/morning/internal/base/model"

// LoginReq authenticates an administrator or API key.
type LoginReq struct {
	// Key is the administrator or API credential.
	Key string `json:"key" binding:"required,max=8192"`
}

// PrincipalResp contains verified identity without any credentials.
type PrincipalResp struct {
	// Admin grants all instance operations and Channel tools.
	Admin bool `json:"admin" binding:"required"`
	// AllChannels includes future Channels for non-administrator keys.
	AllChannels bool `json:"allChannels" binding:"required"`
	// ChannelPermissions grants access to each selected Channel; omitted readOnly means read-write.
	ChannelPermissions []base.ChannelPermission `json:"channelPermissions" binding:"required"`
	// AllChannelsReadOnly limits all-Channels grants to read-only tools; valid only with allChannels.
	AllChannelsReadOnly bool `json:"allChannelsReadOnly" binding:"required"`
	// ChannelAccess permits HTTP Channel registration.
	ChannelAccess bool `json:"channelAccess" binding:"required"`
	// MorningAccess permits sharing local Channels into this instance over a link.
	MorningAccess bool `json:"morningAccess" binding:"required"`
	// WorkspaceRead grants read-only access to the shared instance Library independently of Channel permissions.
	WorkspaceRead bool `json:"workspaceRead" binding:"required"`

	// Kind identifies local_admin or apikey.
	Kind string `json:"kind" binding:"required" enums:"local_admin,apikey"`
	// APIKeyID is the non-secret credential ID for API key principals.
	APIKeyID string `json:"apiKeyID,omitempty"`
}
