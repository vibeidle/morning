package model

import (
	"bytes"
	"cmp"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"io/fs"
	"regexp"
	"strings"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/mediaref"
)

// External Skill bounds shared by plugin bundles and Channel skill:// resources.
const (
	MaxChannelSkills     = 256
	MaxChannelSkillBytes = 256 << 10
)

// Channel contains Channel data; source instances may omit the local ID and times. It is not used directly as an input or output DTO.
type Channel struct {
	// MessageBackupEnabled enables a separate local backup for an external Channel; it defaults to disabled and cannot be changed by the source.
	MessageBackupEnabled bool `json:"messageBackupEnabled" gorm:"column:message_backup_enabled;type:boolean;not null;default:false"`

	// HasOwnerBackup indicates whether the owning instance has a readable message backup for this remote Channel.
	HasOwnerBackup bool `json:"hasOwnerBackup" gorm:"column:has_owner_backup;type:boolean;not null;default:false"`

	// DirectoryPurgeGen is incremented atomically whenever local L1 cache is purged so in-flight syncs cannot commit stale data.
	DirectoryPurgeGen int64 `json:"-" gorm:"column:directory_purge_gen;type:bigint;not null;default:0"`

	// DirectoryReconcileRequired is set after ownership takeover until the new owner commits its first full directory baseline.
	DirectoryReconcileRequired bool `json:"-" gorm:"column:directory_reconcile_required;type:boolean;not null;default:false"`

	// ReassignedFromIDs records historical ChannelIDs explicitly reassigned or conflict-assigned to this local Channel.
	ReassignedFromIDs sqltype.StringList `json:"-" gorm:"column:reassigned_from_ids;type:json;not null;default:'[]'"`

	// ID is the Channel ID assigned by morning; the persistent identity survives reconnection.
	ID base.ChannelID `json:"id" gorm:"type:text;column:id;primaryKey;not null"`

	// MorningID identifies the owning instance.
	MorningID base.MorningID `json:"morningID" gorm:"column:morning_id;type:text;not null;index:idx_channels_owner_account,priority:1"`

	// ChannelType is the adapter's source type; immutable for a given ChannelID.
	ChannelType string `json:"channelType" gorm:"type:text;column:type;not null;index:idx_channels_owner_account,priority:2"`

	// AccountID is the adapter account instance identity, preserving case and the complete original format; mutable for a given ChannelID.
	AccountID string `json:"accountID" gorm:"type:text;column:account_id;not null;index:idx_channels_owner_account,priority:3"`

	// RequestedChannelID is an optional registration-only input requesting restoration of a previous ChannelID; never persisted as a column.
	RequestedChannelID base.ChannelID `json:"-" gorm:"-"`

	// SelfID is the account's own identity in platform contacts and messages; empty means not provided and is not inferred from AccountID.
	SelfID string `json:"selfID,omitempty" gorm:"column:self_id;type:text;not null;default:''"`

	// Finger is the registered client's bound fingerprint, used only for session recovery and never exposed publicly.
	Finger string `json:"-" gorm:"column:finger;type:text;not null;default:''"`

	// Accessor is the API key ID that registered the Channel; empty means the local socket.
	Accessor base.APIKeyID `json:"-" gorm:"column:accessor;type:text;not null;default:''"`

	// Name is the owner-set name; retained remote rows may share a historical name.
	Name string `json:"name" gorm:"type:text;column:name;not null"`

	// Alias is an optional local reference, unique when nonempty.
	Alias string `json:"alias" gorm:"column:alias;type:text;not null;default:''"`

	// DisplayName is the nickname reported by the source.
	DisplayName string `json:"displayName" gorm:"column:display_name;type:text;not null;default:''"`

	// AvatarURL is the account avatar URL reported by the source; an empty string means absent or cleared.
	AvatarURL string `json:"avatarURL" gorm:"type:text;column:avatar_url;not null;default:''"`

	// IconJSON stores the validated Channel icon specification as JSON; SQL NULL means none is declared.
	IconJSON sqltype.JSON `json:"-" gorm:"column:icon_json;type:json"`

	// Comment is a server-maintained note that source registration, profile updates, and reconnection cannot overwrite.
	Comment string `json:"comment" gorm:"type:text;column:comment;not null;default:''"`

	// Payload stores source extension data as a JSON object; SQL NULL means not provided.
	Payload sqltype.JSON `json:"payload" gorm:"type:json;column:payload"`

	// UIManifest stores the last valid ui.manifest result as a ChannelUIManifest object; SQL NULL means none is declared.
	// Only the owning Channel's declaration writes it; registration and profile updates leave it unchanged.
	UIManifest sqltype.JSON `json:"-" gorm:"type:json;column:ui_manifest"`

	// ToolsSnapshot stores the last valid normalized tool declarations as a JSON array; SQL NULL means none is persisted.
	// Only the owning Channel's tool refresh writes it; registration and profile updates leave it unchanged.
	ToolsSnapshot sqltype.JSON `json:"-" gorm:"type:json;column:tools_snapshot"`

	// SkillsSnapshot stores the last valid synced skill:// resource declarations as a JSON array.
	// Only the owning Channel's resource refresh writes it; registration and profile updates leave it unchanged.
	SkillsSnapshot sqltype.JSON `json:"-" gorm:"column:skills_snapshot;type:json;not null;default:'[]'"`

	// CreatedAt is the time morning first created the Channel information, written by GORM.
	CreatedAt time.Time `json:"createdAt" gorm:"type:time;column:created_at"`

	// UpdatedAt is the time morning last updated the Channel information; it does not indicate heartbeat or online status.
	UpdatedAt time.Time `json:"updatedAt" gorm:"type:time;column:updated_at"`
}

// TableName fixes the physical table name.
func (Channel) TableName() string { return "channels" }

// Registration means the information has been saved, not that the execution connection has been established.
type Registration struct {
	// ChannelID is assigned by morning; source data does not determine this ownership.
	ChannelID string

	// HeartbeatIntervalSeconds is the application heartbeat interval in seconds.
	HeartbeatIntervalSeconds int

	// HeartbeatTimeoutSeconds is the online status expiration limit in seconds, not a credential lifetime.
	HeartbeatTimeoutSeconds int
}

// ChannelChanges contains explicitly supplied administrator-owned fields.
type ChannelChanges struct {
	// Name replaces the owner-set reference name.
	Name *string
	// Alias replaces or clears the local alias.
	Alias *string
	// Comment replaces or clears the administrator note.
	Comment *string
	// MessageBackupEnabled changes the backup lifecycle.
	MessageBackupEnabled *bool
}

// Built-in views a Channel can select through ui.manifest; empty selects the default by declared tools.
const (
	BuiltinViewConversation = "conversation"
	BuiltinViewAgentTurn    = "agent-turn"

	// ChannelUIHeaderView selects view-owned header settling in ui.header.
	ChannelUIHeaderView = "view"

	// ChannelBundleEntry is the canonical entry document path used when bundling multi-file Channel views.
	ChannelBundleEntry = "index.html"
)

// ChannelUIManifest is the result of a Channel's read-only ui.manifest tool.
type ChannelUIManifest struct {
	// BuiltinView selects a host view: "", "conversation" or "agent-turn".
	BuiltinView string `json:"builtinView,omitempty"`
	// UI declares an optional custom single-document view.
	UI *ChannelCustomUI `json:"ui,omitempty"`
}

// ChannelCustomUI is a content-addressed HTML document or multi-file bundle.
type ChannelCustomUI struct {
	// Document is the media:// reference of the entry HTML document.
	Document string `json:"document"`
	// SHA256 is the lowercase hex SHA-256 of the entry document bytes.
	SHA256 string `json:"sha256"`
	// Bundle enables multi-file bundling of Document and Assets via pluginview.BundleWeb.
	Bundle bool `json:"bundle,omitempty"`
	// BundleSHA256 is the lowercase hex SHA-256 snapshot digest when Bundle is true.
	BundleSHA256 string `json:"bundleSHA256,omitempty"`
	// Bridge is the view bridge protocol version; only 1 is defined.
	Bridge int `json:"bridge"`
	// Title is an optional display title drawn by the host.
	Title string `json:"title,omitempty"`
	// Icon is an optional host icon name.
	Icon string `json:"icon,omitempty"`
	// Header controls host reveal timing: "" reveals on ready; "view" waits for first ui.setHeader or fallback.
	Header string `json:"header,omitempty"`
	// Assets names additional files the view reads through bridge.files.get or bundles when Bundle is true.
	Assets map[string]ChannelUIAsset `json:"assets,omitempty"`
	// Capabilities widens the document CSP and iframe permissions policy.
	Capabilities *ChannelUICapabilities `json:"capabilities,omitempty"`
}

// ViewSHA256 returns the active digest used to address this Channel view document.
func (ui ChannelCustomUI) ViewSHA256() string {
	if ui.Bundle && ui.BundleSHA256 != "" {
		return ui.BundleSHA256
	}
	return ui.SHA256
}

// ChannelUIAsset is a content-addressed media:// file.
type ChannelUIAsset struct {
	// Ref is the media:// reference.
	Ref string `json:"ref"`
	// SHA256 is the lowercase hex SHA-256 of the file bytes.
	SHA256 string `json:"sha256"`
}

// ChannelUICapabilities lists optional document capabilities.
type ChannelUICapabilities struct {
	// Worker allows blob: workers.
	Worker bool `json:"worker,omitempty"`
	// WASM allows WebAssembly compilation.
	WASM bool `json:"wasm,omitempty"`
	// Media maps to iframe camera/microphone permissions policy.
	Media bool `json:"media,omitempty"`
}

const (
	maxUIAssets    = 256
	maxUIAssetName = 256
	maxUIText      = 256
)

// ChannelViewFile is one Channel file read for bridge.files.get. Size is -1 when unknown.
type ChannelViewFile struct {
	Body        io.ReadCloser
	ContentType string
	Size        int64
}

// ValidSHA256 reports a 64-character lowercase hex digest.
func ValidSHA256(value string) bool {
	if len(value) != 64 || strings.ToLower(value) != value {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func validMediaRef(ref string) bool {
	_, err := mediaref.Parse(ref)
	return err == nil
}

// ParseChannelUIManifest decodes and validates a ui.manifest result while ignoring unknown members for forward compatibility.
func ParseChannelUIManifest(raw jsontext.Value) (*ChannelUIManifest, error) {
	var manifest ChannelUIManifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return nil, errors.ErrInvalidArgument.Wrap(err, "Invalid ui.manifest result.")
	}
	if err := manifest.Validate(); err != nil {
		return nil, err
	}
	return &manifest, nil
}

// Validate enforces the content-addressed contract of a Channel UI declaration.
func (m ChannelUIManifest) Validate() error {
	invalid := func(path string) error { return errors.ErrInvalidArgument.New("Invalid ui.manifest at " + path + ".") }
	switch m.BuiltinView {
	case "", BuiltinViewConversation, BuiltinViewAgentTurn:
	default:
		return invalid("/builtinView")
	}
	ui := m.UI
	if ui == nil {
		return nil
	}
	if ui.Bridge != 1 {
		return invalid("/ui/bridge")
	}
	if !validMediaRef(ui.Document) {
		return invalid("/ui/document")
	}
	if !ValidSHA256(ui.SHA256) {
		return invalid("/ui/sha256")
	}
	if ui.BundleSHA256 != "" && !ValidSHA256(ui.BundleSHA256) {
		return invalid("/ui/bundleSHA256")
	}
	if ui.Bundle && !ValidSHA256(ui.BundleSHA256) {
		return invalid("/ui/bundleSHA256")
	}
	if len(ui.Title) > maxUIText {
		return invalid("/ui/title")
	}
	if len(ui.Icon) > maxUIText {
		return invalid("/ui/icon")
	}
	switch ui.Header {
	case "", ChannelUIHeaderView:
	default:
		return invalid("/ui/header")
	}
	if len(ui.Assets) > maxUIAssets {
		return invalid("/ui/assets")
	}
	for name, asset := range ui.Assets {
		if name == "" || len(name) > maxUIAssetName {
			return invalid("/ui/assets")
		}
		if ui.Bundle {
			if !fs.ValidPath(name) || name == "." || strings.ContainsAny(name, "\\%\x00\r\n") {
				return invalid("/ui/assets/" + name)
			}
			if name == ChannelBundleEntry && (asset.Ref != ui.Document || asset.SHA256 != ui.SHA256) {
				return invalid("/ui/assets/" + name)
			}
		}
		if !validMediaRef(asset.Ref) {
			return invalid("/ui/assets/" + name + "/ref")
		}
		if !ValidSHA256(asset.SHA256) {
			return invalid("/ui/assets/" + name + "/sha256")
		}
	}
	return nil
}

const maxChannelIconPathBytes = 2048

var (
	channelIconSVGPathPattern = regexp.MustCompile(`^[MmLlHhVvCcSsQqTtAaZz0-9.,+\-\s]+$`)
	channelIconViewBoxPattern = regexp.MustCompile(`^-?\d+(?:\.\d+)?\s+-?\d+(?:\.\d+)?\s+\d+(?:\.\d+)?\s+\d+(?:\.\d+)?$`)
	channelIconLucidePattern  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,48}$`)
)

// ChannelIcon declares either a validated Lucide icon name (JSON string)
// or a sanitized single-path SVG specification (JSON object {path, viewBox?, mode?}).
type ChannelIcon struct {
	Name    string
	Path    string
	ViewBox string
	Mode    string
}

type channelIconObject struct {
	Path    string `json:"path"`
	ViewBox string `json:"viewBox,omitempty"`
	Mode    string `json:"mode,omitempty"`
}

// UnmarshalJSON decodes either a string Lucide icon name or an object {path, viewBox?, mode?}.
func (i *ChannelIcon) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return fmt.Errorf("empty channel icon")
	}
	switch trimmed[0] {
	case '"':
		var name string
		if err := json.Unmarshal(trimmed, &name); err != nil {
			return err
		}
		*i = ChannelIcon{Name: name}
		return nil
	case '{':
		var obj channelIconObject
		if err := json.Unmarshal(trimmed, &obj, json.RejectUnknownMembers(true)); err != nil {
			return err
		}
		*i = ChannelIcon{Path: obj.Path, ViewBox: obj.ViewBox, Mode: obj.Mode}
		return nil
	default:
		return fmt.Errorf("channel icon must be a string or an SVG path object")
	}
}

// MarshalJSON encodes string Lucide names as strings and SVG specs as objects.
func (i ChannelIcon) MarshalJSON() ([]byte, error) {
	if i.Name != "" && i.Path == "" {
		return json.Marshal(i.Name)
	}
	return json.Marshal(channelIconObject{Path: i.Path, ViewBox: i.ViewBox, Mode: i.Mode})
}

// Validate checks that the icon is either nil, a valid kebab-case Lucide icon name,
// or a strictly sanitized single-path SVG specification.
func (i *ChannelIcon) Validate() error {
	if i == nil {
		return nil
	}
	if i.Name != "" {
		if i.Path != "" || i.ViewBox != "" || i.Mode != "" {
			return errors.ErrInvalidArgument.New("Channel icon cannot mix name and SVG path fields.")
		}
		if !channelIconLucidePattern.MatchString(i.Name) {
			return errors.ErrInvalidArgument.New("Invalid Lucide icon name: " + i.Name)
		}
		return nil
	}
	if strings.TrimSpace(i.Path) == "" || len(i.Path) > maxChannelIconPathBytes || !channelIconSVGPathPattern.MatchString(i.Path) {
		return errors.ErrInvalidArgument.New("Invalid SVG icon path.")
	}
	if i.ViewBox != "" && !channelIconViewBoxPattern.MatchString(i.ViewBox) {
		return errors.ErrInvalidArgument.New("Invalid SVG icon viewBox.")
	}
	if i.Mode != "" && i.Mode != "stroke" && i.Mode != "fill" {
		return errors.ErrInvalidArgument.New("SVG icon mode must be stroke or fill.")
	}
	return nil
}

// Normalized returns a copy with default viewBox ("0 0 24 24") and mode ("stroke") applied for SVG icons.
func (i *ChannelIcon) Normalized() *ChannelIcon {
	if i == nil {
		return nil
	}
	if i.Name != "" && i.Path == "" {
		return &ChannelIcon{Name: i.Name}
	}
	return &ChannelIcon{
		Path:    i.Path,
		ViewBox: cmp.Or(i.ViewBox, "0 0 24 24"),
		Mode:    cmp.Or(i.Mode, "stroke"),
	}
}

// DecodeIcon returns the persisted Channel icon specification, or nil when none is stored.
func (c Channel) DecodeIcon() (*ChannelIcon, error) {
	return DecodeChannelIcon(c.IconJSON)
}

// EncodeChannelIcon validates, normalizes, and encodes an optional ChannelIcon for SQL storage.
func EncodeChannelIcon(icon *ChannelIcon) (sqltype.JSON, error) {
	if icon == nil {
		return sqltype.JSON{}, nil
	}
	if err := icon.Validate(); err != nil {
		return sqltype.JSON{}, err
	}
	return sqltype.EncodeJSON(icon.Normalized())
}

// DecodeChannelIcon decodes and validates a persisted SQL JSON Channel icon, returning nil for SQL NULL.
func DecodeChannelIcon(raw sqltype.JSON) (*ChannelIcon, error) {
	if raw.IsSQLNull() {
		return nil, nil
	}
	icon, err := raw.Decode[ChannelIcon]()
	if err != nil {
		return nil, errors.ErrInvalidArgument.Wrap(err, "Invalid channel icon.")
	}
	if err := icon.Validate(); err != nil {
		return nil, err
	}
	return icon.Normalized(), nil
}

// DecodeUIManifest returns the persisted declaration, or nil when none is stored.
func (c Channel) DecodeUIManifest() (*ChannelUIManifest, error) {
	if c.UIManifest.IsSQLNull() {
		return nil, nil
	}
	return ParseChannelUIManifest(c.UIManifest.Bytes())
}

// ChannelToolSnapshot is a persisted normalized tool declaration stored on channels.tools_snapshot.
type ChannelToolSnapshot struct {
	Name           string         `json:"name"`
	Title          string         `json:"title,omitempty"`
	Description    string         `json:"description,omitempty"`
	InputSchema    jsontext.Value `json:"inputSchema,omitzero"`
	OutputSchema   jsontext.Value `json:"outputSchema,omitzero"`
	TimeoutSeconds int            `json:"timeoutSeconds,omitempty"`
	ReadOnly       bool           `json:"readOnly,omitempty"`
	Stream         bool           `json:"stream,omitempty"`
}

// DecodeToolsSnapshot returns the persisted tool declarations, or nil when none is stored.
func (c Channel) DecodeToolsSnapshot() ([]ChannelToolSnapshot, error) {
	if c.ToolsSnapshot.IsSQLNull() {
		return nil, nil
	}
	var items []ChannelToolSnapshot
	if err := json.Unmarshal(c.ToolsSnapshot.Bytes(), &items); err != nil {
		return nil, err
	}
	return items, nil
}

// ChannelSkillSnapshot is a persisted synced skill:// resource stored on channels.skills_snapshot.
type ChannelSkillSnapshot struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Content     string `json:"content"`
	SHA256      string `json:"sha256,omitempty"`
}

// DecodeSkillsSnapshot returns the persisted skill declarations, or nil when none is stored.
func (c Channel) DecodeSkillsSnapshot() ([]ChannelSkillSnapshot, error) {
	if c.SkillsSnapshot.IsSQLNull() {
		return nil, nil
	}
	var items []ChannelSkillSnapshot
	if err := json.Unmarshal(c.SkillsSnapshot.Bytes(), &items); err != nil {
		return nil, err
	}
	return items, nil
}
