package http

import (
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
)

// APIKeyResp returns credential details and the raw Key.
type APIKeyResp struct {
	// Admin implies all instance and Channel permissions.
	Admin bool `json:"admin" binding:"required"`
	// ReadOnly marks environment-managed credentials.
	ReadOnly bool `json:"readOnly" binding:"required"`
	// ChannelPermissions grants access to each selected Channel; omitted readOnly means read-write.
	ChannelPermissions []base.ChannelPermission `json:"channelPermissions" binding:"required"`
	// AllChannels includes future Channels.
	AllChannels bool `json:"allChannels" binding:"required"`
	// AllChannelsReadOnly limits all-Channels grants to read-only tools; valid only with allChannels.
	AllChannelsReadOnly bool `json:"allChannelsReadOnly" binding:"required"`
	// ChannelAccess permits registering Channels over HTTP.
	ChannelAccess bool `json:"channelAccess" binding:"required"`
	// MorningAccess permits sharing local Channels into this instance over a link.
	MorningAccess bool `json:"morningAccess" binding:"required"`
	// WorkspaceRead grants read-only access to the shared instance Library (documents, tables, and rows), independent of Channel permissions; it does not grant access to raw messages in unauthorized Channels, and identity, message, and session cells from unauthorized Channels are redacted to deterministic morning://redacted/{hmac} placeholders.
	WorkspaceRead bool `json:"workspaceRead" binding:"required"`

	// ID is the local resource identity.
	ID string `json:"id"`

	// Name is the resource's display name.
	Name string `json:"name"`

	// Key is the raw key usable for authentication.
	Key string `json:"key"`

	// Status is the resource's current status, using its declared status values.
	Status int `json:"status" enums:"1,2"`

	// LastUsedAt is the latest credential use time, written in batches; omitted if never used.
	LastUsedAt *time.Time `json:"lastUsedAt,omitempty"`

	// CreatedAt is the creation time.
	CreatedAt time.Time `json:"createdAt"`

	// UpdatedAt is the last modification time.
	UpdatedAt time.Time `json:"updatedAt"`

	// LinkedDevices lists directly linked remote devices currently using this API key.
	LinkedDevices []APIKeyLinkedDeviceResp `json:"linkedDevices,omitempty"`

	// RegisteredChannels lists local Channels registered using this API key.
	RegisteredChannels []APIKeyRegisteredChannelResp `json:"registeredChannels,omitempty"`
}

// APIKeyLinkedDeviceResp identifies a directly linked remote device using an API key.
type APIKeyLinkedDeviceResp struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// APIKeyRegisteredChannelResp identifies a local Channel registered with an API key.
type APIKeyRegisteredChannelResp struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Type string `json:"type"`
}

// APIKeysResp is a paginated credential list.
type APIKeysResp struct {
	// Pagination describes available paging directions; cursors are omitted for directions with no more records.
	Pagination PaginationResp `json:"pagination" binding:"required"`
	// Items is the resource list for this page or operation.
	Items []APIKeyResp `json:"items" binding:"required"`

	// Total is the total number of records matching the filters.
	Total int64 `json:"total"`
}

// CreateAPIKeyReq creates an instance credential.
type CreateAPIKeyReq struct {
	// Admin implies all permissions; Channel scope and grants must be unset.
	Admin bool `json:"admin"`
	// ChannelPermissions grants access to each selected Channel; omitted readOnly means read-write.
	ChannelPermissions []base.ChannelPermission `json:"channelPermissions"`
	// AllChannels includes future Channels.
	AllChannels bool `json:"allChannels"`
	// AllChannelsReadOnly limits all-Channels grants to read-only tools; valid only with allChannels.
	AllChannelsReadOnly bool `json:"allChannelsReadOnly"`
	// ChannelAccess permits registering Channels over HTTP.
	ChannelAccess bool `json:"channelAccess"`
	// MorningAccess permits sharing local Channels into this instance over a link.
	MorningAccess bool `json:"morningAccess"`
	// WorkspaceRead grants read-only access to the shared instance Library (documents, tables, and rows), independent of Channel permissions; it does not grant access to raw messages in unauthorized Channels, and identity, message, and session cells from unauthorized Channels are redacted to deterministic morning://redacted/{hmac} placeholders.
	WorkspaceRead bool `json:"workspaceRead"`

	// Name is the resource's display name.
	Name string `json:"name" binding:"max=100"`

	// Status is the credential status; defaults to active when omitted.
	Status *int `json:"status" binding:"omitempty,oneof=1 2" enums:"1,2"`
}

// UpdateAPIKeyReq updates metadata. Omitted or null permission fields retain their values.
type UpdateAPIKeyReq struct {
	// Admin implies all permissions; Channel scope and grants must be unset.
	Admin *bool `json:"admin" extensions:"x-nullable"`
	// ChannelPermissions grants access to each selected Channel; omitted readOnly means read-write.
	ChannelPermissions *[]base.ChannelPermission `json:"channelPermissions" extensions:"x-nullable"`
	// AllChannels includes future Channels.
	AllChannels *bool `json:"allChannels" extensions:"x-nullable"`
	// AllChannelsReadOnly limits all-Channels grants to read-only tools; valid only with allChannels.
	AllChannelsReadOnly *bool `json:"allChannelsReadOnly" extensions:"x-nullable"`
	// ChannelAccess permits registering Channels over HTTP.
	ChannelAccess *bool `json:"channelAccess" extensions:"x-nullable"`
	// MorningAccess permits sharing local Channels into this instance over a link.
	MorningAccess *bool `json:"morningAccess" extensions:"x-nullable"`
	// WorkspaceRead grants read-only access to the shared instance Library (documents, tables, and rows), independent of Channel permissions; it does not grant access to raw messages in unauthorized Channels, and identity, message, and session cells from unauthorized Channels are redacted to deterministic morning://redacted/{hmac} placeholders.
	WorkspaceRead *bool `json:"workspaceRead" extensions:"x-nullable"`

	// Name is the resource's display name.
	Name *string `json:"name" extensions:"x-nullable"`

	// Status is the resource's current status, using its declared status values.
	Status *int `json:"status" binding:"omitempty,oneof=1 2" enums:"1,2" extensions:"x-nullable"`
}

// APIKeyURI identifies a credential.
type APIKeyURI struct {
	// APIKeyID is the credential resource identity, not the raw key.
	APIKeyID string `uri:"apiKeyID" binding:"required"`
}

// APIKeyListQuery exposes instance-wide credential filters to administrators.
type APIKeyListQuery struct {

	// Status is the resource's current status, using its declared status values.
	Status *int `form:"status" binding:"omitempty,oneof=1 2" enums:"1,2"`
}

// UpdateAPIKeyValueReq specifies the raw replacement key.
type UpdateAPIKeyValueReq struct {
	// Key is the replacement; empty or omitted generates a new sk- key.
	Key string `json:"key" binding:"max=100"`
}
