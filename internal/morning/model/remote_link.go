package model

import (
	"fmt"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// NewChannelPolicy controls how newly offered remote Channels from a direct peer are handled.
const (
	NewChannelPolicyAsk    = "ask"
	NewChannelPolicyEnable = "enable"
)

// ChannelEnablement states: local Channels are always enabled; remote Channels start undecided.
const (
	ChannelEnablementUndecided = "undecided"
	ChannelEnablementEnabled   = "enabled"
	ChannelEnablementDisabled  = "disabled"
)

// ChannelOwnershipClaim kinds.
const (
	ClaimKindReplacement     = "replacement"
	ClaimKindBothOnline      = "both_online"
	ClaimKindAccountMismatch = "account_mismatch"
	ClaimKindTypeMismatch    = "type_mismatch"
	ClaimKindMovedToLocal    = "moved_to_local"
)

// ChannelOwnershipClaim statuses and resolution actions.
const (
	ClaimStatusPending  = "pending"
	ClaimStatusResolved = "resolved"
	ClaimStatusIgnored  = "ignored"

	ClaimActionTakeOver    = "take_over"
	ClaimActionKeep        = "keep"
	ClaimActionIgnore      = "ignore"
	ClaimActionAssignNewID = "assign_new_id"
)

// ChannelTombstone archive reasons.
const (
	ArchiveReasonSourceMissing   = "source_missing"
	ArchiveReasonChannelDisabled = "channel_disabled"
	ArchiveReasonChannelRemoved  = "channel_removed"
)

// Remote removal modes.
const (
	RemoveModeStandard = "standard"
	RemoveModeDeep     = "deep"
)

// Detached reasons for remote Channels with no live route and no active direct offer.
const (
	ChannelDetachedSourceRemoved = "source_removed"
	ChannelDetachedWithdrawn     = "withdrawn"
)

// Replace-preview probe statuses for the candidate remote device.
const (
	ReplaceProbeStatusOK          = "ok"
	ReplaceProbeStatusAuthFailed  = "auth_failed"
	ReplaceProbeStatusUnreachable = "unreachable"
)

// Cleanable reasons for old Channels in a replace-preview response.
const (
	CleanableReasonUnmatched       = "unmatched"
	CleanableReasonAccountMismatch = "account_mismatch"
	CleanableReasonTypeMismatch    = "type_mismatch"
)

// DeleteRemoteChannelOptions controls deletion preconditions and optional cleanups for an offline Channel.
type DeleteRemoteChannelOptions struct {
	RequireDetached bool
	DeleteEntities  bool
	DeleteBackup    bool
}

// ChannelDeletePreview summarizes deterministic impact and removable artifacts before deleting a Channel.
type ChannelDeletePreview struct {
	Online               bool
	Remote               bool
	LocalAgent           bool
	LocalAgentEnabled    bool
	DetachedReason       string
	HasActiveRemoteOffer bool
	HasBackup            bool
	BackupBytes          *int64
	ContactsCount        int64
	GroupsCount          int64
	IdentitiesCount      int64
	Impact               ChannelImpactCounts
	AffectedAutomations  []AffectedItem
	AffectedWebhooks     []AffectedItem
	AffectedOutbox       []AffectedItem
}

// Inbound API key modes for unified sharing management.
const (
	RemoteKeyModeNone      = "none"
	RemoteKeyModeDedicated = "dedicated"
	RemoteKeyModeShared    = "shared"
	RemoteKeyModeAdmin     = "admin"
	RemoteKeyModeReadOnly  = "readonly"
)

// Per-channel claim statuses returned over morning-link/1.
const (
	LinkChannelStatusAccepted = "accepted"
	LinkChannelStatusPending  = "pending"
	LinkChannelStatusRefused  = "refused"
)

// ValidNewChannelPolicy reports whether v is a valid per-peer new-channel policy.
func ValidNewChannelPolicy(v string) bool {
	return v == NewChannelPolicyAsk || v == NewChannelPolicyEnable
}

// ValidChannelEnablementState reports whether v is a valid channel enablement state.
func ValidChannelEnablementState(v string) bool {
	return v == ChannelEnablementUndecided || v == ChannelEnablementEnabled || v == ChannelEnablementDisabled
}

// ValidClaimAction reports whether v is a valid claim resolution action.
func ValidClaimAction(v string) bool {
	return v == ClaimActionTakeOver || v == ClaimActionKeep || v == ClaimActionIgnore || v == ClaimActionAssignNewID
}

// ClaimAllowsTakeOver reports whether a claim kind can be resolved with take_over.
func ClaimAllowsTakeOver(kind string) bool {
	switch kind {
	case ClaimKindReplacement, ClaimKindBothOnline, ClaimKindMovedToLocal:
		return true
	default:
		return false
	}
}

// PeerChannelOffer persists the latest catalog snapshot offered by one direct peer.
// It is used only for offline display, unseen markers, and removal/multi-path previews — never for live routing.
type PeerChannelOffer struct {
	PeerDeviceID      base.MorningID     `json:"peerDeviceID" gorm:"column:peer_device_id;type:text;primaryKey;not null"`
	ChannelID         base.ChannelID     `json:"channelID" gorm:"column:channel_id;type:text;primaryKey;not null"`
	OriginMorningID   base.MorningID     `json:"originMorningID" gorm:"column:origin_morning_id;type:text;not null"`
	OriginMorningName string             `json:"originMorningName" gorm:"column:origin_morning_name;type:text;not null"`
	ChannelType       string             `json:"type" gorm:"column:type;type:text;not null"`
	Name              string             `json:"name" gorm:"column:name;type:text;not null"`
	DisplayName       string             `json:"displayName" gorm:"column:display_name;type:text;not null;default:''"`
	AvatarURL         string             `json:"avatarURL" gorm:"column:avatar_url;type:text;not null;default:''"`
	IconJSON          sqltype.JSON       `json:"-" gorm:"column:icon_json;type:json"`
	SelfID            string             `json:"selfID" gorm:"column:self_id;type:text;not null;default:''"`
	AccountID         string             `json:"accountID" gorm:"column:account_id;type:text;not null;default:''"`
	Payload           sqltype.JSON       `json:"payload" gorm:"column:payload;type:json"`
	HasOwnerBackup    bool               `json:"hasOwnerBackup" gorm:"column:has_owner_backup;type:boolean;not null;default:false"`
	Permission        uint64             `json:"permission" gorm:"column:permission;type:bigint;not null;default:0"`
	Online            bool               `json:"online" gorm:"column:online;type:boolean;not null;default:false"`
	OwnerOffline      bool               `json:"ownerOffline" gorm:"column:owner_offline;type:boolean;not null;default:false"`
	Hops              int                `json:"hops" gorm:"column:hops;type:bigint;not null;default:1"`
	Visited           sqltype.StringList `json:"visited" gorm:"column:visited;type:json;not null;default:'[]'"`
	FirstSeenAt       time.Time          `json:"firstSeenAt" gorm:"column:first_seen_at;type:time;not null"`
	Seen              bool               `json:"seen" gorm:"column:seen;type:boolean;not null;default:false"`
	LastSeenAt        time.Time          `json:"lastSeenAt" gorm:"column:last_seen_at;type:time;not null"`
	RevokedAt         *time.Time         `json:"revokedAt,omitempty" gorm:"column:revoked_at;type:time"`
}

// TableName fixes the physical table name.
func (PeerChannelOffer) TableName() string { return "peer_channel_offers" }

// DecodeIcon returns the persisted Channel icon specification for this offer, or nil when absent.
func (o PeerChannelOffer) DecodeIcon() (*ChannelIcon, error) {
	return DecodeChannelIcon(o.IconJSON)
}

// ChannelEnablement stores the local tri-state enablement choice per ChannelID.
type ChannelEnablement struct {
	ChannelID base.ChannelID `json:"channelID" gorm:"column:channel_id;type:text;primaryKey;not null"`
	State     string         `json:"state" gorm:"column:state;type:text;not null;default:'undecided'"`
	UpdatedAt time.Time      `json:"updatedAt" gorm:"column:updated_at;type:time;not null"`
}

// TableName fixes the physical table name.
func (ChannelEnablement) TableName() string { return "channel_enablements" }

// ChannelOwnershipClaim records a per-channel ownership conflict awaiting administrator resolution.
type ChannelOwnershipClaim struct {
	ID                     string         `json:"id" gorm:"column:id;type:text;primaryKey;not null"`
	ChannelID              base.ChannelID `json:"channelID" gorm:"column:channel_id;type:text;not null;index:idx_channel_claims_channel"`
	Kind                   string         `json:"kind" gorm:"column:kind;type:text;not null"`
	Status                 string         `json:"status" gorm:"column:status;type:text;not null;default:'pending';index:idx_channel_claims_status"`
	Resolution             string         `json:"resolution" gorm:"column:resolution;type:text;not null;default:''"`
	CurrentMorningID       base.MorningID `json:"currentMorningID" gorm:"column:current_morning_id;type:text;not null"`
	CurrentMorningName     string         `json:"currentMorningName" gorm:"column:current_morning_name;type:text;not null;default:''"`
	CurrentChannelType     string         `json:"currentType" gorm:"column:current_type;type:text;not null"`
	CurrentSelfID          string         `json:"currentSelfID" gorm:"column:current_self_id;type:text;not null;default:''"`
	CurrentAccountID       string         `json:"currentAccountID" gorm:"column:current_account_id;type:text;not null;default:''"`
	CurrentOnline          bool           `json:"currentOnline" gorm:"column:current_online;type:boolean;not null;default:false"`
	IncomingMorningID      base.MorningID `json:"incomingMorningID" gorm:"column:incoming_morning_id;type:text;not null"`
	IncomingMorningName    string         `json:"incomingMorningName" gorm:"column:incoming_morning_name;type:text;not null;default:''"`
	IncomingPeerDeviceID   base.MorningID `json:"incomingPeerDeviceID" gorm:"column:incoming_peer_device_id;type:text;not null;default:''"`
	IncomingChannelType    string         `json:"incomingType" gorm:"column:incoming_type;type:text;not null"`
	IncomingSelfID         string         `json:"incomingSelfID" gorm:"column:incoming_self_id;type:text;not null;default:''"`
	IncomingAccountID      string         `json:"incomingAccountID" gorm:"column:incoming_account_id;type:text;not null;default:''"`
	IncomingFinger         string         `json:"-" gorm:"column:incoming_finger;type:text;not null;default:''"`
	AssignedChannelID      base.ChannelID `json:"assignedChannelID,omitempty" gorm:"column:assigned_channel_id;type:text;not null;default:''"`
	IncomingName           string         `json:"incomingName" gorm:"column:incoming_name;type:text;not null;default:''"`
	IncomingDisplayName    string         `json:"incomingDisplayName" gorm:"column:incoming_display_name;type:text;not null;default:''"`
	IncomingAvatarURL      string         `json:"incomingAvatarURL" gorm:"column:incoming_avatar_url;type:text;not null;default:''"`
	IncomingIconJSON       sqltype.JSON   `json:"-" gorm:"column:incoming_icon_json;type:json"`
	IncomingPayload        sqltype.JSON   `json:"incomingPayload" gorm:"column:incoming_payload;type:json"`
	IncomingHasOwnerBackup bool           `json:"incomingHasOwnerBackup" gorm:"column:incoming_has_owner_backup;type:boolean;not null;default:false"`
	IncomingOnline         bool           `json:"incomingOnline" gorm:"column:incoming_online;type:boolean;not null;default:false"`
	SelfIDUnverifiable     bool           `json:"selfIDUnverifiable" gorm:"column:self_id_unverifiable;type:boolean;not null;default:false"`
	CandidateDigest        string         `json:"-" gorm:"column:candidate_digest;type:text;not null;default:''"`
	Revision               int64          `json:"revision" gorm:"column:revision;type:bigint;not null;default:1"`
	FirstReportedAt        time.Time      `json:"firstReportedAt" gorm:"column:first_reported_at;type:time;not null"`
	LastReportedAt         time.Time      `json:"lastReportedAt" gorm:"column:last_reported_at;type:time;not null"`
	ResolvedAt             *time.Time     `json:"resolvedAt,omitempty" gorm:"column:resolved_at;type:time"`
}

// TableName fixes the physical table name.
func (ChannelOwnershipClaim) TableName() string { return "channel_ownership_claims" }

// ChannelTombstone retains lightweight metadata after a remote Channel is removed or purged,
// allowing archived L2 identities to remain listable and editable.
type ChannelTombstone struct {
	ChannelID         base.ChannelID `json:"channelID" gorm:"column:channel_id;type:text;primaryKey;not null"`
	ChannelType       string         `json:"type" gorm:"column:type;type:text;not null"`
	Name              string         `json:"name" gorm:"column:name;type:text;not null"`
	OriginMorningID   base.MorningID `json:"originMorningID" gorm:"column:origin_morning_id;type:text;not null"`
	OriginMorningName string         `json:"originMorningName" gorm:"column:origin_morning_name;type:text;not null;default:''"`
	RemovedAt         time.Time      `json:"removedAt" gorm:"column:removed_at;type:time;not null"`
	ArchiveReason     string         `json:"archiveReason" gorm:"column:archive_reason;type:text;not null"`
}

// TableName fixes the physical table name.
func (ChannelTombstone) TableName() string { return "channel_tombstones" }

// MorningSummary identifies a peer device for UI references (shared keys, alternate paths, API key links).
type MorningSummary struct {
	ID   base.MorningID `json:"id"`
	Name string         `json:"name"`
}

// AffectedItem describes one affected automation, webhook, or pending outbox item in a removal preview.
type AffectedItem struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Summary string `json:"summary,omitempty"`
}

// ChannelImpactCounts summarizes explicit references to one or more Channels.
type ChannelImpactCounts struct {
	Automations      int      `json:"automations"`
	Webhooks         int      `json:"webhooks"`
	PendingOutbox    int      `json:"pendingOutbox"`
	AutomationIDs    []string `json:"automationIDs,omitempty"`
	WebhookIDs       []string `json:"webhookIDs,omitempty"`
	PendingOutboxIDs []string `json:"pendingOutboxIDs,omitempty"`
}

// SaveRemoteChannelsResult reports per-channel admission outcomes from a link advertisement.
type SaveRemoteChannelsResult struct {
	Statuses       map[base.ChannelID]string
	Accepted       []base.ChannelID
	Pending        []base.ChannelID
	Refused        []base.ChannelID
	PayloadChanged []base.ChannelID
	Claims         []ChannelOwnershipClaim
	AutoEnabled    bool
}

// ChannelOwnershipClaimView pairs a claim with live impact counts and current/incoming metadata.
type ChannelOwnershipClaimView struct {
	Claim              ChannelOwnershipClaim
	Impact             ChannelImpactCounts
	CurrentName        string
	CurrentDisplayName string
	CurrentReadOnly    bool
	IncomingReadOnly   bool
}

// RemovalChannelPreview describes a Channel affected by removing a remote device.
type RemovalChannelPreview struct {
	ChannelID         base.ChannelID   `json:"channelID"`
	Name              string           `json:"name"`
	ChannelType       string           `json:"type"`
	OriginMorningID   base.MorningID   `json:"originMorningID"`
	OriginMorningName string           `json:"originMorningName"`
	OtherPeers        []MorningSummary `json:"otherPeers,omitempty"`
	OtherPathsOffline bool             `json:"otherPathsOffline,omitempty"`
}

// RemovalAPIKeyPreview describes the local inbound API key associated with a remote device.
type RemovalAPIKeyPreview struct {
	ID           base.APIKeyID    `json:"id"`
	Name         string           `json:"name"`
	Admin        bool             `json:"admin"`
	ReadOnly     bool             `json:"readOnly"`
	Dedicated    bool             `json:"dedicated"`
	OtherDevices []MorningSummary `json:"otherDevices"`
}

// RemoteRemovalPreview summarizes everything affected by one-step removal of a remote device.
type RemoteRemovalPreview struct {
	DeviceID              base.MorningID          `json:"deviceID"`
	DeviceName            string                  `json:"deviceName"`
	Revision              string                  `json:"revision"`
	ExclusiveChannels     []RemovalChannelPreview `json:"exclusiveChannels"`
	MultiPathChannels     []RemovalChannelPreview `json:"multiPathChannels"`
	DirectoryCacheCount   int64                   `json:"directoryCacheCount"`
	ArchivedEntitiesCount int64                   `json:"archivedEntitiesCount"`
	Impact                ChannelImpactCounts     `json:"impact"`
	AffectedAutomations   []AffectedItem          `json:"affectedAutomations,omitempty"`
	AffectedWebhooks      []AffectedItem          `json:"affectedWebhooks,omitempty"`
	AffectedOutbox        []AffectedItem          `json:"affectedOutbox,omitempty"`
	APIKey                *RemovalAPIKeyPreview   `json:"apiKey,omitempty"`
}

// RemoteRemovalOptions controls one-step device removal.
type RemoteRemovalOptions struct {
	Mode              string
	DisableAPIKey     bool
	Revision          string
	ProtectedChannels map[base.ChannelID]bool
}

// RemoteChannelOfferView pairs a persisted offer with local enablement, multi-path info, and claim state.
type RemoteChannelOfferView struct {
	Offer             PeerChannelOffer
	EnablementState   string
	OtherPeers        []MorningSummary
	PendingClaim      *ChannelOwnershipClaim
	LiveOnline        bool
	EffectiveRouting  bool
	HasOtherLiveRoute bool
}

// RemoteChannelUpdate changes one Channel's enablement state from a peer's channel list.
type RemoteChannelUpdate struct {
	ChannelID  base.ChannelID
	State      string
	PurgeCache bool
}

// RemoteChannelsPatchRequest batches enablement, seen markers, and new-channel policy updates.
type RemoteChannelsPatchRequest struct {
	Updates          []RemoteChannelUpdate
	MarkAllSeen      bool
	MarkSeenIDs      []base.ChannelID
	NewChannelPolicy *string
}

// RemoteShareUpdate updates outbound or inbound-dedicated sharing configuration.
type RemoteShareUpdate struct {
	Direction           string
	ChannelPermissions  *[]base.ChannelPermission
	AllChannels         *bool
	AllChannelsReadOnly *bool
	MorningAccess       *bool
}

// ChannelSourceInfo summarizes where a remote Channel comes from and its current reachability.
type ChannelSourceInfo struct {
	OwnerMorningID   base.MorningID `json:"ownerMorningID"`
	OwnerMorningName string         `json:"ownerMorningName"`
	ViaMorningID     base.MorningID `json:"viaMorningID,omitempty"`
	ViaMorningName   string         `json:"viaMorningName,omitempty"`
	Hops             int            `json:"hops"`
	ConnectionState  string         `json:"connectionState"` // connected | channel_offline | owner_offline | disconnected
	HistoryReadable  bool           `json:"historyReadable"`
	DetachedReason   string         `json:"detachedReason,omitempty"` // "" | source_removed | withdrawn
}

// PendingShareChannel summarizes one Channel an inbound peer tried to share before morningAccess was enabled.
type PendingShareChannel struct {
	ChannelID   base.ChannelID `json:"channelID"`
	Name        string         `json:"name"`
	DisplayName string         `json:"displayName,omitempty"`
	ChannelType string         `json:"type"`
	Permission  string         `json:"permission"`
}

// PendingShareRequest summarizes an inbound peer's unapproved share attempt.
type PendingShareRequest struct {
	Channels    []PendingShareChannel `json:"channels"`
	Count       int                   `json:"count"`
	RequestedAt time.Time             `json:"requestedAt"`
	Digest      string                `json:"digest,omitempty"`
	Dismissed   bool                  `json:"dismissed,omitempty"`
}

// ChannelAccessEntry describes one remote device or API key that can access a Channel.
type ChannelAccessEntry struct {
	Kind        string `json:"kind"` // remote_device | api_key
	ID          string `json:"id"`
	Name        string `json:"name"`
	Permission  string `json:"permission"` // read_only | read_write
	Via         string `json:"via,omitempty"`
	KeyID       string `json:"keyID,omitempty"`
	KeyName     string `json:"keyName,omitempty"`
	AllChannels bool   `json:"allChannels,omitempty"`
	Admin       bool   `json:"admin,omitempty"`
}

// RemoteIdentityMatchedChannel summarizes one existing Channel matched against the replacement device at the same URL.
type RemoteIdentityMatchedChannel struct {
	ChannelID    base.ChannelID `json:"channelID"`
	Name         string         `json:"name"`
	DisplayName  string         `json:"displayName,omitempty"`
	ChannelType  string         `json:"type"`
	SelfID       string         `json:"selfID,omitempty"`
	Online       bool           `json:"online"`
	AccountMatch string         `json:"accountMatch"` // matched | unverifiable | account_mismatch | type_mismatch
}

// RemoteIdentityReplacementMatch identifies a likely replacement Channel on the new device sharing the same type and selfID.
type RemoteIdentityReplacementMatch struct {
	ChannelID   base.ChannelID `json:"channelID"`
	Name        string         `json:"name"`
	DisplayName string         `json:"displayName,omitempty"`
}

// RemoteIdentityCleanableChannel summarizes one exclusive old Channel that can be cleaned after replacing a remote device.
type RemoteIdentityCleanableChannel struct {
	ChannelID              base.ChannelID                  `json:"channelID"`
	Name                   string                          `json:"name"`
	DisplayName            string                          `json:"displayName,omitempty"`
	ChannelType            string                          `json:"type"`
	SelfID                 string                          `json:"selfID,omitempty"`
	OwnedByPrevious        bool                            `json:"ownedByPrevious"`
	Enablement             string                          `json:"enablement"`      // enabled | disabled | undecided
	CleanableReason        string                          `json:"cleanableReason"` // unmatched | account_mismatch | type_mismatch
	DefaultChecked         bool                            `json:"defaultChecked"`
	ContactsCount          int64                           `json:"contactsCount"`
	GroupsCount            int64                           `json:"groupsCount"`
	MembersCount           int64                           `json:"membersCount"`
	ArchivedCount          int64                           `json:"archivedCount"`
	HasLocalAliasOrComment bool                            `json:"hasLocalAliasOrComment"`
	AutomationsCount       int64                           `json:"automationsCount"`
	WebhooksCount          int64                           `json:"webhooksCount"`
	PendingOutboxCount     int64                           `json:"pendingOutboxCount"`
	LikelyReplacedBy       *RemoteIdentityReplacementMatch `json:"likelyReplacedBy,omitempty"`
}

// RemoteIdentityCandidate carries the new instance identity discovered at a configured outbound URL.
type RemoteIdentityCandidate struct {
	PreviousMorningID      base.MorningID                   `json:"previousMorningID"`
	PreviousMorningName    string                           `json:"previousMorningName"`
	NewMorningID           base.MorningID                   `json:"newMorningID"`
	NewMorningName         string                           `json:"newMorningName"`
	URL                    string                           `json:"url"`
	IdentityUnchanged      bool                             `json:"identityUnchanged,omitempty"`
	KeyValid               bool                             `json:"keyValid"`
	KeyRestricted          bool                             `json:"keyRestricted,omitempty"`
	ProbeStatus            string                           `json:"probeStatus"` // ok | auth_failed | unreachable
	PreviousStillConnected bool                             `json:"previousStillConnected,omitempty"`
	PreviousHasInbound     bool                             `json:"previousHasInbound,omitempty"`
	MatchedChannels        []RemoteIdentityMatchedChannel   `json:"matchedChannels"`
	CleanableChannels      []RemoteIdentityCleanableChannel `json:"cleanableChannels"`
}

// Link protocol HTTP header names and structured refusal reasons shared across link and HTTP layers.
const (
	// LinkIdentityHeader carries base64url JSON to preserve Unicode names in HTTP headers.
	LinkIdentityHeader = "X-Morning-Link"
	// LinkReasonHeader carries a structured handshake refusal reason (e.g. peer_paused) distinct from 401/403/409.
	LinkReasonHeader = "X-Morning-Link-Reason"
	// LinkKeyRestrictedHeader reports whether the authenticated key has restricted (non-admin) channel visibility;
	// carried outside X-Morning-Link JSON so older morning-link/1 dialers using RejectUnknownMembers stay wire-compatible.
	LinkKeyRestrictedHeader = "X-Morning-Key-Restricted"
	// LinkCapabilitiesHeader carries comma-separated optional wire capabilities outside X-Morning-Link JSON
	// so baseline morning-link/1 peers reject no unknown handshake fields.
	LinkCapabilitiesHeader = "X-Morning-Link-Capabilities"
	// LinkCapabilityChannelIcon advertises support for optional channel icon fields in /channels and /offers payloads.
	LinkCapabilityChannelIcon = "channel_icon"
	// LinkReasonPeerPaused indicates the accepting peer has paused this inbound link.
	LinkReasonPeerPaused = "peer_paused"
)

// LinkIdentityChangedError reports that a configured outbound URL now serves a different morningID,
// carrying the discovered candidate identity so the administrator can confirm replacement.
type LinkIdentityChangedError struct {
	Candidate RemoteIdentityCandidate
	Cause     error
}

func (e *LinkIdentityChangedError) Error() string {
	return fmt.Sprintf("The URL now identifies a different instance (%s / %s).", e.Candidate.NewMorningName, e.Candidate.NewMorningID)
}

func (e *LinkIdentityChangedError) Unwrap() error { return e.Cause }

// LinkDuplicateError reports that an outbound link already exists for this URL or remote device.
type LinkDuplicateError struct {
	RemoteID   base.MorningID
	RemoteName string
	Cause      error
}

func (e *LinkDuplicateError) Error() string { return e.Cause.Error() }
func (e *LinkDuplicateError) Unwrap() error { return e.Cause }

// LinkProtocolMismatchError reports incompatible link protocol versions on the two devices.
type LinkProtocolMismatchError struct {
	LocalVersion  string
	RemoteVersion string
	Cause         error
}

func (e *LinkProtocolMismatchError) Error() string { return e.Cause.Error() }
func (e *LinkProtocolMismatchError) Unwrap() error { return e.Cause }

// ChannelMetadataEntry bundles source, effectivePermission, ownershipState, enablement, and owner identity for one Channel.
type ChannelMetadataEntry struct {
	OwnerName           string
	OwnerLocal          bool
	HasOwnerInfo        bool
	Source              *ChannelSourceInfo
	EffectivePermission string
	OwnershipState      string
	Enablement          string
}

// APIKeyLinkedDevice describes a direct remote device associated with an API key.
type APIKeyLinkedDevice struct {
	ID   base.MorningID
	Name string
}

// APIKeyRegisteredChannel describes a local Channel registered via an API key.
type APIKeyRegisteredChannel struct {
	ID          base.ChannelID
	Name        string
	ChannelType string
}
