package model

import (
	"strings"
	"time"

	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"

	base "github.com/vibeidle/morning/internal/base/model"
)

// APIKey status values.
const (
	APIKeyStatusActive   = 1 // Active
	APIKeyStatusDisabled = 2 // Disabled
)

// APIKey is the API key model.
type APIKey struct {
	// ID is the local resource ID assigned by the domain at creation.
	ID base.APIKeyID `json:"id"         gorm:"column:id;type:text;primaryKey"`

	// CreatedAt is the initial creation time.
	CreatedAt time.Time `json:"createdAt"  gorm:"type:time;column:created_at;not null"`

	// UpdatedAt is the last modification time.
	UpdatedAt time.Time `json:"updatedAt"  gorm:"type:time;column:updated_at;not null"`

	// Key is the raw API key; creation, lookup, and replacement use the same field.
	Key string `json:"key" gorm:"column:key;type:varchar(100);uniqueIndex;not null"`

	// Name is the credential name.
	Name string `json:"name"       gorm:"column:name;type:text;not null;default:''"`

	// Status is the resource state, using the established status enum.
	Status int `json:"status"     gorm:"type:bigint;column:status;not null;default:1;index"`

	// Admin grants administration and every Channel capability; scope fields stay unset.
	Admin bool `json:"admin" gorm:"column:admin;type:boolean;not null;default:false"`
	// ReadOnly marks the credential managed by MORNING_ADMIN_KEY.
	ReadOnly bool `json:"readOnly" gorm:"column:read_only;type:boolean;not null;default:false"`

	// ChannelPermissions stores the explicit list of base.ChannelPermission values; empty grants none.
	ChannelPermissions sqltype.JSON `json:"channelPermissions" gorm:"column:channel_permissions;type:json;not null;default:'[]'"`
	// AllChannels includes future Channels and is mutually exclusive with explicit entries.
	AllChannels bool `json:"allChannels" gorm:"column:all_channels;type:boolean;not null;default:false"`
	// AllChannelsReadOnly limits all-Channels grants to read-only tools.
	AllChannelsReadOnly bool `json:"allChannelsReadOnly" gorm:"column:all_channels_read_only;type:boolean;not null;default:false"`
	// ChannelAccess permits HTTP Channel registration independently of business access.
	ChannelAccess bool `json:"channelAccess" gorm:"column:channel_access;type:boolean;not null;default:false"`
	// MorningAccess permits sharing local Channels into this instance over a link.
	MorningAccess bool `json:"morningAccess" gorm:"column:morning_access;type:boolean;not null;default:false"`
	// WorkspaceRead grants read-only access to the shared instance Library independently of Channel permissions.
	WorkspaceRead bool `json:"workspaceRead" gorm:"column:workspace_read;type:boolean;not null;default:false"`

	// LastUsedAt is the latest successful validation time; coalesced writes may lag by up to 30 seconds.
	LastUsedAt *time.Time `json:"lastUsedAt" gorm:"type:time;column:last_used_at"`
}

// TableName fixes the APIKey persistence table name.
func (APIKey) TableName() string { return "apikeys" }

// IsActive reports whether the key is active.
func (a *APIKey) IsActive() bool {
	return a.Status == APIKeyStatusActive
}

// IsValidAPIKeyStatus checks credential states that can still be saved; deletion uses DELETE.
func IsValidAPIKeyStatus(status int) bool {
	switch status {
	case APIKeyStatusActive, APIKeyStatusDisabled:
		return true
	}
	return false
}

// ValidateAPIKey checks raw API key syntax shared across credential updates and outbound links.
func ValidateAPIKey(key string) error {
	if key == "" || len(key) > 100 || strings.TrimSpace(key) != key || strings.ContainsAny(key, ":") || strings.ContainsFunc(key, func(r rune) bool { return r < 32 || r == 127 }) {
		return errors.ErrInvalidArgument.New("Keys must contain 1 to 100 bytes, without colons, control characters or surrounding whitespace.")
	}
	return nil
}
