package model

import (
	"strings"
	"time"
	"unicode/utf8"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// Morning stores an instance identity and independently configured link directions.
type Morning struct {
	// ID is allocated once and retained across restarts.
	ID base.MorningID `json:"id" gorm:"column:id;type:text;primaryKey;not null"`
	// Local marks the single local instance.
	Local bool `json:"local" gorm:"column:local;type:boolean;not null"`
	// Name is the administrator-set name, initially the hostname.
	Name string `json:"name" gorm:"column:name;type:text;not null"`
	// Alias is a local reference, unique among instances when nonempty.
	Alias string `json:"alias" gorm:"column:alias;type:text;not null;default:''"`
	// URL pins the outbound origin; empty means no outbound configuration.
	URL string `json:"url" gorm:"column:url;type:text;not null;default:''"`
	// SharedChannelPermissions stores the selected local base.ChannelPermission values for the outbound link.
	SharedChannelPermissions sqltype.JSON `json:"sharedChannelPermissions" gorm:"column:shared_channel_permissions;type:json;not null;default:'[]'"`
	// Key is the remote credential, stored like API keys and never serialized.
	Key string `json:"-" gorm:"column:key;type:text;not null;default:''"`
	// Enabled permits automatic outbound reconnection; authentication rejection disables it.
	Enabled bool `json:"enabled" gorm:"column:enabled;type:boolean;not null;default:false"`
	// LastError is a safe outbound diagnostic, without credentials or transport details.
	LastError string `json:"lastError" gorm:"column:last_error;type:text;not null;default:''"`
	// LastErrorCode is the structured error code for LastError (e.g. "link.identity_changed").
	LastErrorCode string `json:"lastErrorCode" gorm:"column:last_error_code;type:text;not null;default:''"`
	// Accessor identifies the local API key used for the latest inbound link, never its secret.
	Accessor base.APIKeyID `json:"accessor" gorm:"column:accessor;type:text;not null;default:''"`
	// DirectLink marks a remote instance that has a direct connection relationship (outbound or inbound),
	// distinct from owner-only metadata rows learned over multi-hop links.
	DirectLink bool `json:"directLink" gorm:"column:direct_link;type:boolean;not null;default:false"`
	// OutboundPaused persists an explicit user disconnect for the outbound direction.
	OutboundPaused bool `json:"outboundPaused" gorm:"column:outbound_paused;type:boolean;not null;default:false"`
	// InboundPaused persists an explicit user disconnect for the inbound direction.
	InboundPaused bool `json:"inboundPaused" gorm:"column:inbound_paused;type:boolean;not null;default:false"`
	// NewChannelPolicy controls how newly offered remote Channels from this direct peer are handled ("ask" or "enable").
	NewChannelPolicy string `json:"newChannelPolicy" gorm:"column:new_channel_policy;type:text;not null;default:'ask'"`
	// PendingShareRequest persists an unapproved inbound share summary when a peer attempts to share without morningAccess.
	PendingShareRequest sqltype.JSON `json:"-" gorm:"column:pending_share_request;type:json"`
	// CreatedAt records first initialization.
	CreatedAt time.Time `json:"createdAt" gorm:"column:created_at;type:time"`
	// UpdatedAt records the last name change.
	UpdatedAt time.Time `json:"updatedAt" gorm:"column:updated_at;type:time"`
}

// TableName fixes the physical table name.
func (Morning) TableName() string { return "mornings" }

// ValidReferenceName applies the shared Channel and instance reference rules.
func ValidReferenceName(name string) bool {
	return len(name) <= 1024 && strings.TrimSpace(name) != "" && utf8.ValidString(name) && !strings.ContainsAny(name, "/\x00")
}

// ValidAlias permits clearing a local alias but never shadows a resource ID.
func ValidAlias(alias string) bool {
	return alias == "" || ValidReferenceName(alias) && base.ChannelID(alias).Validate() != nil && base.MorningID(alias).Validate() != nil
}

// InstanceLink is an instance with process-local connection state for each direction.
type InstanceLink struct {
	// Instance contains persistent configuration; HTTP must explicitly select nonsecret fields.
	Instance Morning
	// OutboundConnected means this instance's dialed connection is live.
	OutboundConnected bool
	// ReceivedChannelIDs lists the current share received over the inbound direction.
	ReceivedChannelIDs []string
	// ShareError reports refusal of the outbound share, independently of link liveness.
	ShareError string
	// InboundConnected means the remote instance's dialed connection is live.
	InboundConnected bool
	// PeerAcceptsShares reports whether the remote peer accepts shares over the outbound link (from morning-link/1 handshake or live update).
	PeerAcceptsShares *bool
	// OfferedCount is the number of active channel offers from this peer.
	OfferedCount int
	// EnabledCount is the number of enabled channels offered by this peer.
	EnabledCount int
	// UnseenCount is the number of unseen active channel offers from this peer.
	UnseenCount int
	// PendingClaimsCount is the number of pending ownership claims involving this peer.
	PendingClaimsCount int
	// KeyMode classifies the local inbound API key ("none", "dedicated", "shared", "admin", "readonly").
	KeyMode string
	// KeySharedDevices lists other direct devices sharing the same inbound API key.
	KeySharedDevices []MorningSummary
	// SharedChannelStatuses maps outbound shared channel IDs to the peer's latest ACK status ("accepted", "pending", "refused").
	SharedChannelStatuses map[string]string
	// PendingShareRequest summarizes an inbound peer's share attempt awaiting morningAccess approval.
	PendingShareRequest *PendingShareRequest
}
