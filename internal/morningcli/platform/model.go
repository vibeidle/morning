package platform

import (
	"encoding/json/jsontext"

	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
)

// Page is a morning /api/v1 list response; FromBackup comes from the X-Morning-Source header.
// morning generates cursors and has_more; the CLI continues only according to the flag for the same direction.
type Page[T any] struct {
	// Items contains the current page's records; an empty page uses [].
	Items []T `json:"items"`
	// Pagination holds directional cursors, omitting the cursor for any direction that cannot continue.
	Pagination channelmodel.Pagination `json:"pagination"`
	// Total is the count for the same filter scope, omitted when morning cannot compute it cheaply.
	Total *int64 `json:"total,omitempty"`
	// FromBackup means this page comes from an offline backup and may be incomplete.
	FromBackup bool `json:"fromBackup,omitempty"`
}

// PageOptions holds list pagination parameters; After and Before are mutually exclusive.
type PageOptions struct {
	// Limit is the maximum record count returned this time; the CLI always supplies it explicitly.
	Limit int
	// After reads the page after this opaque cursor.
	After string
	// Before reads the page before this opaque cursor; END locates the last page.
	Before string
}

// MessageOptions holds filters for source message lists.
type MessageOptions struct {
	PageOptions
	// SubsessionID selects a subsession; omission reads only the main timeline.
	SubsessionID string
	// SenderID exactly matches the source sender.
	SenderID string
	// Start and End filter [start,end) using RFC3339 timestamps or dates.
	Start string
	End   string
	// Type exactly matches the standard message type.
	Type string
	// Keyword filters offline backups by case-sensitive literal substring; online sources return 400.
	Keyword string
	// Source selects the read target; specify "backup" to query local backups directly even while online.
	Source string
}

// Channel is the display subset of /api/v1/channels; management fields such as config do not enter the CLI.
type Channel struct {
	// MorningName is the owning instance display name.
	MorningName string `json:"morningName"`
	// Remote identifies a Channel read through an instance link.
	Remote bool `json:"remote"`
	// MorningID identifies the owning instance.
	MorningID string `json:"morningID"`
	// Alias is the local reference name.
	Alias string `json:"alias"`
	// DisplayName is the source nickname.
	DisplayName          string         `json:"displayName"`
	ID                   string         `json:"id"`
	Type                 string         `json:"type"`
	Name                 string         `json:"name"`
	AccountID            string         `json:"accountID"`
	SelfID               string         `json:"selfID"`
	AvatarURL            string         `json:"avatarURL"`
	Comment              string         `json:"comment"`
	Online               bool           `json:"online"`
	Disabled             bool           `json:"disabled,omitzero"`
	MessageBackupEnabled bool           `json:"messageBackupEnabled"`
	ToolsError           string         `json:"toolsError"`
	Payload              jsontext.Value `json:"payload,omitzero"`
}

// Contact is synced contact information; Groups appears only in details, with nil indicating omission from lists.
type Contact struct {
	ID          string          `json:"id"`
	ChannelID   string          `json:"channelID"`
	Name        string          `json:"name"`
	DisplayName string          `json:"displayName"`
	SortName    string          `json:"sortName"`
	Groups      *[]ContactGroup `json:"groups,omitempty"`
	Remark      string          `json:"remark"`
	AvatarURL   string          `json:"avatarURL"`
	Phones      []string        `json:"phones"`
	Emails      []string        `json:"emails"`
	Company     string          `json:"company"`
	Department  string          `json:"department"`
	Job         string          `json:"job"`
	Signature   string          `json:"signature"`
	Country     string          `json:"country"`
	Province    string          `json:"province"`
	City        string          `json:"city"`
	IsContact   bool            `json:"isContact"`
	Labels      []string        `json:"labels"`
	Payload     jsontext.Value  `json:"payload,omitzero"`
}

// ContactGroup is a synced group relationship in contact details.
type ContactGroup struct {
	GroupID   string `json:"groupID"`
	GroupName string `json:"groupName"`
	NickName  string `json:"nickName"`
}

// Group is synced group information; details do not embed members, which are read through a separate list.
type Group struct {
	ID           string         `json:"id"`
	ChannelID    string         `json:"channelID"`
	Name         string         `json:"name"`
	DisplayName  string         `json:"displayName"`
	SortName     string         `json:"sortName"`
	Remark       string         `json:"remark"`
	AvatarURL    string         `json:"avatarURL"`
	Announcement string         `json:"announcement"`
	OwnerID      string         `json:"ownerID"`
	Payload      jsontext.Value `json:"payload,omitzero"`
}

// GroupMember is a synced group member; group nicknames do not overwrite contact names.
type GroupMember struct {
	ContactID   string         `json:"contactID"`
	Name        string         `json:"name"`
	Remark      string         `json:"remark"`
	NickName    string         `json:"nickName"`
	DisplayName string         `json:"displayName"`
	SortName    string         `json:"sortName"`
	Payload     jsontext.Value `json:"payload,omitzero"`
}

// ToolList contains all Channel tool declarations and online status; this endpoint is not paginated.
type ToolList struct {
	Items      []ToolSpec `json:"items"`
	Online     bool       `json:"online"`
	ToolsError string     `json:"toolsError,omitempty"`
}

// ToolSpec is a source tool declaration; InputSchema and OutputSchema retain raw JSON objects.
type ToolSpec struct {
	Name           string         `json:"name"`
	Title          string         `json:"title,omitempty"`
	Description    string         `json:"description,omitempty"`
	InputSchema    jsontext.Value `json:"inputSchema"`
	OutputSchema   jsontext.Value `json:"outputSchema,omitzero"`
	TimeoutSeconds int            `json:"timeoutSeconds,omitzero"`
	ReadOnly       bool           `json:"readOnly"`
	Stream         bool           `json:"stream"`
}
