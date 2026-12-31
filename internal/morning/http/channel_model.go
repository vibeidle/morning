package http

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// ChannelRegisterReq contains the details and client fingerprint received by Channel registration.
type ChannelRegisterReq struct {
	// ProtocolVersion is the Channel protocol version, currently 1.
	ProtocolVersion int `json:"protocolVersion" binding:"required,eq=1"`

	// Finger is the stable client fingerprint, bound to registration authorization and used for recovery after restart.
	Finger string `json:"finger" binding:"required"`

	// ChannelType is the source platform type; together with AccountID it identifies the account instance.
	ChannelType string `json:"channelType" binding:"required"`

	// AccountID identifies the adapter account instance, preserving case and the complete original format.
	AccountID string `json:"accountID" binding:"required"`

	// SelfID is the current account's identity in platform contacts and messages; empty means unspecified and is not inferred from AccountID.
	SelfID string `json:"selfID,omitempty"`

	// DisplayName is the display name provided by the source, not a resource identity.
	DisplayName string `json:"displayName"`

	// AvatarURL is the account avatar URL reported by the source.
	AvatarURL string `json:"avatarURL"`

	// Icon is an optional validated Lucide icon name string or sanitized single-path SVG object.
	Icon jsontext.Value `json:"icon,omitzero" swaggertype:"object" extensions:"x-json-value"`

	// Payload is the source extension JSON object, preserving original fields.
	Payload jsontext.Value `json:"payload,omitzero" swaggertype:"object"`

	// RequestedChannelID optionally requests restoring a previously assigned Channel ID.
	RequestedChannelID string `json:"requestedChannelID,omitempty"`
}

// Value parses source JSON without allocating a local identity; the registration service validates internal details.
func (d ChannelRegisterReq) Value() (model.Channel, error) {
	payload, err := model.ParsePayload(d.Payload)
	if err != nil {
		return model.Channel{}, err
	}
	reqID := base.ChannelID(d.RequestedChannelID)
	if reqID != "" {
		if err := reqID.Validate(); err != nil {
			return model.Channel{}, err
		}
	}
	var iconJSON sqltype.JSON
	if trimmed := bytes.TrimSpace(d.Icon); len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		var icon model.ChannelIcon
		if err := json.Unmarshal(trimmed, &icon); err != nil {
			return model.Channel{}, err
		}
		var err error
		iconJSON, err = model.EncodeChannelIcon(&icon)
		if err != nil {
			return model.Channel{}, err
		}
	}
	return model.Channel{RequestedChannelID: reqID, Finger: d.Finger, ChannelType: d.ChannelType, AccountID: d.AccountID, SelfID: d.SelfID, DisplayName: d.DisplayName, AvatarURL: d.AvatarURL, IconJSON: iconJSON, Payload: payload}, nil
}

// ChannelResp is public persistent information and the current online projection, without credentials.
type ChannelResp struct {
	// MorningName is the owning instance name, independent of local aliases.
	MorningName string `json:"morningName"`
	// Remote means this Channel is owned by another instance.
	Remote bool `json:"remote"`
	// ProcessState is the supervised local child phase; omitted for remote Channels.
	ProcessState string `json:"processState,omitempty" enums:"starting,online,restarting,failed,stopped"`
	// ProcessError is the safe failure summary of a supervised local child.
	ProcessError string `json:"processError,omitempty"`
	// Disabled is true when a managed local Channel is currently disabled in instance configuration; omitted otherwise.
	Disabled bool `json:"disabled,omitzero"`
	// ToolsError is a safe diagnostic for an invalid complete declaration or failed refresh; omitted from lists.
	ToolsError string `json:"toolsError,omitempty"`
	// MessageBackupEnabled indicates whether a separate SQLite backup is enabled for an external Channel.
	MessageBackupEnabled bool `json:"messageBackupEnabled"`
	// HasOwnerBackup indicates whether the owning remote instance has a readable message backup for this Channel.
	HasOwnerBackup bool `json:"hasOwnerBackup,omitempty"`
	// HistoryReadable indicates whether historical messages can currently be read (live online, local backup, or reachable owner with backup).
	HistoryReadable bool `json:"historyReadable"`
	// Source describes ownership, relay hop, and connection state for a remote Channel.
	Source *ChannelSourceResp `json:"source,omitempty"`
	// EffectivePermission is the resolved effective capability ("read_only" or "read_write").
	EffectivePermission string `json:"effectivePermission,omitempty" enums:"read_only,read_write"`
	// DirectoryState summarizes the Channel's L1 directory sync state and persisted counts.
	DirectoryState *DirectoryStateResp `json:"directoryState,omitempty"`
	// OwnershipState is the ownership verification status ("confirmed", "pending_claim", or "moved_to_local").
	OwnershipState string `json:"ownershipState,omitempty" enums:"confirmed,pending_claim,moved_to_local"`
	// Enablement is the local remote Channel enablement state ("enabled", "disabled", or "undecided"); omitted for local Channels.
	Enablement string `json:"enablement,omitempty" enums:"enabled,disabled,undecided"`
	// MessageBackup is the backup progress summary in Channel details; not expanded in lists.
	MessageBackup *MessageBackupResp `json:"messageBackup,omitempty"`
	// UIManifest is the Channel's last valid UI manifest resource declaration (ui://manifest); omitted when none is declared.
	// Open uiManifest.ui with GET /api/v1/views/channel/{id}/{uiManifest.ui.sha256}.
	UIManifest *ChannelUIManifestResp `json:"uiManifest,omitempty"`

	// ID is the local resource ID allocated by morning.
	ID string `json:"id" binding:"required"`

	// MorningID identifies the owning instance.
	MorningID string `json:"morningID" binding:"required"`
	// Alias is the optional local reference name.
	Alias string `json:"alias"`
	// DisplayName is the source nickname.
	DisplayName string `json:"displayName"`

	// Type is the source platform type.
	Type string `json:"type" binding:"required"`

	// AccountID identifies the adapter account instance, preserving case and the complete original format.
	AccountID string `json:"accountID,omitempty"`

	// SelfID is the current account's identity in platform contacts and messages; empty means unspecified and is not inferred from AccountID.
	SelfID string `json:"selfID,omitempty"`

	// Name is the owner-set reference name.
	Name string `json:"name"`

	// AvatarURL is the avatar URL reported by the source.
	AvatarURL string `json:"avatarURL"`

	// Icon is an optional validated Lucide icon name or sanitized single-path SVG specification.
	Icon *ChannelIconResp `json:"icon,omitempty"`

	// Comment is a server-maintained note and cannot be reported by the source.
	Comment string `json:"comment"`

	// Payload is the source extension JSON object, preserving original fields.
	Payload jsontext.Value `json:"payload,omitempty" swaggertype:"object"`

	// Online indicates whether a usable connection currently exists; not inferred from persistent information.
	Online bool `json:"online"`
}

// ChannelIconResp represents either a validated Lucide icon name or a sanitized single-path SVG icon.
type ChannelIconResp struct {
	Name    string `json:"name,omitempty"`
	Path    string `json:"path,omitempty"`
	ViewBox string `json:"viewBox,omitempty"`
	Mode    string `json:"mode,omitempty" enums:"stroke,fill"`
}

func channelIconResp(icon *model.ChannelIcon) *ChannelIconResp {
	if icon == nil {
		return nil
	}
	norm := icon.Normalized()
	return &ChannelIconResp{Name: norm.Name, Path: norm.Path, ViewBox: norm.ViewBox, Mode: norm.Mode}
}

// NewChannelResp combines persistent information and current online state without exposing credentials.
func NewChannelResp(value model.Channel, online bool) ChannelResp {
	manifest, _ := value.DecodeUIManifest()
	icon, _ := value.DecodeIcon()
	return ChannelResp{UIManifest: channelUIManifestResp(manifest), MessageBackupEnabled: value.MessageBackupEnabled, HasOwnerBackup: value.HasOwnerBackup, HistoryReadable: online || value.MessageBackupEnabled, ID: string(value.ID), Type: value.ChannelType, AccountID: value.AccountID, SelfID: value.SelfID, Name: value.Name, Alias: value.Alias, DisplayName: value.DisplayName, MorningID: string(value.MorningID), AvatarURL: value.AvatarURL, Icon: channelIconResp(icon), Comment: value.Comment, Payload: value.Payload.Bytes(), Online: online}
}

// DirectoryStateResp summarizes a Channel's L1 directory sync status and counts.
type DirectoryStateResp struct {
	Status         string     `json:"status" enums:"idle,waiting_owner,queued,syncing,synced,error"`
	ReceivedCount  int64      `json:"receivedCount,omitempty"`
	ContactsCount  int64      `json:"contactsCount"`
	GroupsCount    int64      `json:"groupsCount"`
	MembersCount   int64      `json:"membersCount"`
	LastSyncedAt   *time.Time `json:"lastSyncedAt,omitempty" format:"date-time"`
	Error          string     `json:"error,omitempty"`
	OwnerMorningID string     `json:"ownerMorningID,omitempty"`
	SyncEpoch      int64      `json:"syncEpoch"`
	Seq            int64      `json:"seq"`
}

// ChannelSourceResp describes remote ownership, relay hop, and connection state.
type ChannelSourceResp struct {
	OwnerMorningID   string `json:"ownerMorningID"`
	OwnerMorningName string `json:"ownerMorningName"`
	ViaMorningID     string `json:"viaMorningID,omitempty"`
	ViaMorningName   string `json:"viaMorningName,omitempty"`
	Hops             int    `json:"hops"`
	ConnectionState  string `json:"connectionState" enums:"connected,channel_offline,owner_offline,disconnected"`
	HistoryReadable  bool   `json:"historyReadable"`
	DetachedReason   string `json:"detachedReason,omitempty" enums:"source_removed,withdrawn"`
}

// ChannelAccessEntryResp describes one remote device or API key with access to a Channel.
type ChannelAccessEntryResp struct {
	Kind        string `json:"kind" enums:"remote_device,api_key"`
	ID          string `json:"id"`
	Name        string `json:"name"`
	Permission  string `json:"permission" enums:"read_only,read_write"`
	Via         string `json:"via,omitempty"`
	KeyID       string `json:"keyID,omitempty"`
	KeyName     string `json:"keyName,omitempty"`
	AllChannels bool   `json:"allChannels,omitempty"`
	Admin       bool   `json:"admin,omitempty"`
}

// ChannelAccessResp lists remote devices and API keys with access to a Channel.
type ChannelAccessResp struct {
	Items []ChannelAccessEntryResp `json:"items" binding:"required"`
}

// ChannelDeletePreviewResp summarizes deterministic impact and removable artifacts before deleting an offline Channel.
type ChannelDeletePreviewResp struct {
	Online               bool                    `json:"online"`
	Remote               bool                    `json:"remote"`
	LocalAgent           bool                    `json:"localAgent"`
	LocalAgentEnabled    bool                    `json:"localAgentEnabled"`
	DetachedReason       string                  `json:"detachedReason,omitempty" enums:"source_removed,withdrawn"`
	HasActiveRemoteOffer bool                    `json:"hasActiveRemoteOffer"`
	HasBackup            bool                    `json:"hasBackup"`
	BackupBytes          *int64                  `json:"backupBytes,omitempty"`
	ContactsCount        int64                   `json:"contactsCount"`
	GroupsCount          int64                   `json:"groupsCount"`
	IdentitiesCount      int64                   `json:"identitiesCount"`
	Impact               ChannelImpactCountsResp `json:"impact"`
	AffectedAutomations  []AffectedItemResp      `json:"affectedAutomations,omitempty"`
	AffectedWebhooks     []AffectedItemResp      `json:"affectedWebhooks,omitempty"`
	AffectedOutbox       []AffectedItemResp      `json:"affectedOutbox,omitempty"`
}

// RegistrationResp means details have been saved, not that the execution connection is established.
type RegistrationResp struct {
	// ChannelID is the Channel ID allocated by morning; source data does not determine this ownership.
	ChannelID string `json:"channelID"`

	// HeartbeatIntervalSeconds is the application heartbeat interval in seconds.
	HeartbeatIntervalSeconds int `json:"heartbeatIntervalSeconds"`

	// HeartbeatTimeoutSeconds is the online state expiration limit in seconds.
	HeartbeatTimeoutSeconds int `json:"heartbeatTimeoutSeconds"`
}

// ChannelURI contains only the morning resource key; each operation validates source keys separately.
type ChannelURI struct {
	// ChannelID is the Channel ID allocated by morning; source data does not determine this ownership.
	ChannelID string `uri:"channelID" binding:"required"`
}

// ChannelsResp contains only Channels readable by the calling principal.
type ChannelsResp struct {
	// Pagination describes available paging directions; cursors are omitted for directions with no more records.
	Pagination PaginationResp `json:"pagination" binding:"required"`
	// Items contains records returned by the current page or operation.
	Items []ChannelResp `json:"items" binding:"required"`
}

// UpdateChannelReq updates only explicitly supplied server configuration; null is forbidden.
type UpdateChannelReq struct {
	// Name replaces the owner-set name; it must be nonempty, at most 1024 UTF-8 bytes, and cannot contain /.
	Name *string `json:"name"`
	// Alias replaces or clears the local alias; it allows at most 1024 UTF-8 bytes and cannot contain / or be a valid instance or Channel ID.
	Alias *string `json:"alias"`
	// Comment replaces or clears the administrator note.
	Comment *string `json:"comment"`
	// MessageBackupEnabled enables backup from newest to oldest; false stops it and retains existing data.
	MessageBackupEnabled *bool `json:"messageBackupEnabled"`
}

// ChannelUIManifestResp is a Channel's UI declaration.
type ChannelUIManifestResp struct {
	// BuiltinView selects a host view; empty selects the default by declared tools.
	BuiltinView string `json:"builtinView,omitempty" enums:"conversation,agent-turn"`
	// UI is an optional content-addressed custom single-document view.
	UI *ChannelCustomUIResp `json:"ui,omitempty"`
}

// ChannelCustomUIResp references a self-contained HTML document or multi-file bundle by media:// reference and SHA-256.
type ChannelCustomUIResp struct {
	// Document is the media:// reference of the entry HTML document.
	Document string `json:"document" binding:"required"`
	// SHA256 is the lowercase hex SHA-256 of the entry document bytes; use it as {sha} when bundle is false.
	SHA256 string `json:"sha256" binding:"required" minLength:"64" maxLength:"64"`
	// Bundle enables multi-file bundling of Document and Assets via pluginview.BundleWeb.
	Bundle bool `json:"bundle,omitempty"`
	// BundleSHA256 is the lowercase hex SHA-256 snapshot digest used as {sha} when bundle is true.
	BundleSHA256 string `json:"bundleSHA256,omitempty" minLength:"64" maxLength:"64"`
	// Bridge is the view bridge version.
	Bridge int `json:"bridge" binding:"required" enums:"1"`
	// Title is an optional display title; the host still draws the Channel name.
	Title string `json:"title,omitempty"`
	// Icon is an optional host icon name.
	Icon string `json:"icon,omitempty"`
	// Header controls host reveal timing: empty reveals on ready, "view" waits for first ui.setHeader or fallback.
	Header string `json:"header,omitempty" enums:"view"`
	// Assets names files the view reads through bridge.files.get or bundles when bundle is true.
	Assets map[string]ChannelUIAssetResp `json:"assets,omitempty"`
	// Capabilities lists the CSP widenings and iframe permissions the document receives.
	Capabilities *ChannelUICapabilitiesResp `json:"capabilities,omitempty"`
}

// ChannelUIAssetResp is a content-addressed file.
type ChannelUIAssetResp struct {
	Ref    string `json:"ref" binding:"required"`
	SHA256 string `json:"sha256" binding:"required" minLength:"64" maxLength:"64"`
}

// ChannelUICapabilitiesResp lists optional document capabilities.
type ChannelUICapabilitiesResp struct {
	// Worker adds worker-src blob:.
	Worker bool `json:"worker,omitempty"`
	// WASM adds 'wasm-unsafe-eval'.
	WASM bool `json:"wasm,omitempty"`
	// Media maps to iframe camera/microphone permissions policy.
	Media bool `json:"media,omitempty"`
}

func channelUIManifestResp(manifest *model.ChannelUIManifest) *ChannelUIManifestResp {
	if manifest == nil {
		return nil
	}
	out := &ChannelUIManifestResp{BuiltinView: manifest.BuiltinView}
	if ui := manifest.UI; ui != nil {
		out.UI = &ChannelCustomUIResp{
			Document:     ui.Document,
			SHA256:       ui.SHA256,
			Bundle:       ui.Bundle,
			BundleSHA256: ui.BundleSHA256,
			Bridge:       ui.Bridge,
			Title:        ui.Title,
			Icon:         ui.Icon,
			Header:       ui.Header,
		}
		if len(ui.Assets) > 0 {
			out.UI.Assets = make(map[string]ChannelUIAssetResp, len(ui.Assets))
			for name, asset := range ui.Assets {
				out.UI.Assets[name] = ChannelUIAssetResp(asset)
			}
		}
		if ui.Capabilities != nil {
			out.UI.Capabilities = &ChannelUICapabilitiesResp{
				Worker: ui.Capabilities.Worker,
				WASM:   ui.Capabilities.WASM,
				Media:  ui.Capabilities.Media,
			}
		}
	}
	return out
}
