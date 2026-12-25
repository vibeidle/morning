package model

import (
	"encoding/json/jsontext"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// Directory sync runtime status values reported for local and remote Channels.
const (
	DirectorySyncStatusIdle         = "idle"
	DirectorySyncStatusWaitingOwner = "waiting_owner"
	DirectorySyncStatusQueued       = "queued"
	DirectorySyncStatusSyncing      = "syncing"
	DirectorySyncStatusSynced       = "synced"
	DirectorySyncStatusError        = "error"
)

// ChannelSyncState stores the position of a sync commit, not online status or message archival progress.
type ChannelSyncState struct {
	// ChannelID identifies the Channel owning the sync.
	ChannelID base.ChannelID `json:"channelID" gorm:"column:channel_id;type:text;primaryKey;not null"`

	// OwnerMorningID identifies the Origin device that produced this L1 directory baseline.
	OwnerMorningID base.MorningID `json:"ownerMorningID,omitempty" gorm:"column:owner_morning_id;type:text;not null;default:''"`

	// SyncEpoch is a monotonically increasing baseline generation produced by the Origin device.
	SyncEpoch int64 `json:"syncEpoch" gorm:"column:sync_epoch;type:bigint;not null;default:0"`

	// LastAppliedSeq is the latest source Seq committed atomically with sync data.
	LastAppliedSeq int64 `json:"lastAppliedSeq" gorm:"column:last_applied_seq;type:bigint;not null"`

	// Scopes contains resource kinds covered by a complete baseline; missing members does not mean groups are empty.
	Scopes sqltype.StringList `json:"scopes" gorm:"column:scopes;type:json;not null"`

	// SyncedAt is the server time of the last successful commit, used only to display freshness.
	SyncedAt time.Time `json:"syncedAt" gorm:"column:synced_at;type:time;not null"`
}

// TableName returns the sync checkpoint table name.
func (ChannelSyncState) TableName() string { return "channel_sync_states" }

// ChannelDirectoryState summarizes a Channel's live L1 directory synchronization state and persisted counts.
type ChannelDirectoryState struct {
	Status         string         `json:"status"`
	ReceivedCount  int64          `json:"receivedCount,omitempty"`
	ContactsCount  int64          `json:"contactsCount"`
	GroupsCount    int64          `json:"groupsCount"`
	MembersCount   int64          `json:"membersCount"`
	LastSyncedAt   *time.Time     `json:"lastSyncedAt,omitempty"`
	Error          string         `json:"error,omitempty"`
	OwnerMorningID base.MorningID `json:"ownerMorningID,omitempty"`
	SyncEpoch      int64          `json:"syncEpoch"`
	Seq            int64          `json:"seq"`
}

// DirectoryCounts holds persisted L1 directory record counts for one Channel.
type DirectoryCounts struct {
	Contacts int64
	Groups   int64
	Members  int64
}

// DirectoryExportHeader opens a cross-device L1 directory NDJSON stream.
type DirectoryExportHeader struct {
	Type           string         `json:"type"`
	OwnerMorningID base.MorningID `json:"ownerMorningID"`
	SyncEpoch      int64          `json:"syncEpoch"`
	Seq            int64          `json:"seq"`
	HasBaseline    bool           `json:"hasBaseline"`
}

// DirectoryExportContact is the strictly L1 wire DTO for a synced Contact.
type DirectoryExportContact struct {
	ID          string         `json:"id"`
	DisplayName string         `json:"displayName,omitempty"`
	SortName    string         `json:"sortName,omitempty"`
	Name        string         `json:"name,omitempty"`
	Remark      string         `json:"remark,omitempty"`
	AvatarURL   string         `json:"avatarURL,omitempty"`
	Phones      []string       `json:"phones,omitempty"`
	Emails      []string       `json:"emails,omitempty"`
	Company     string         `json:"company,omitempty"`
	Department  string         `json:"department,omitempty"`
	Job         string         `json:"job,omitempty"`
	Signature   string         `json:"signature,omitempty"`
	Country     string         `json:"country,omitempty"`
	Province    string         `json:"province,omitempty"`
	City        string         `json:"city,omitempty"`
	IsContact   bool           `json:"isContact,omitempty"`
	Labels      []string       `json:"labels,omitempty"`
	Payload     jsontext.Value `json:"payload,omitzero"`
}

// NewDirectoryExportContact converts a persisted Contact into a strictly L1 wire DTO.
func NewDirectoryExportContact(c Contact) DirectoryExportContact {
	return DirectoryExportContact{
		ID:          c.ID,
		DisplayName: c.DisplayName,
		SortName:    c.SortName,
		Name:        c.Name,
		Remark:      c.Remark,
		AvatarURL:   c.AvatarURL,
		Phones:      []string(c.Phones),
		Emails:      []string(c.Emails),
		Company:     c.Company,
		Department:  c.Department,
		Job:         c.Job,
		Signature:   c.Signature,
		Country:     c.Country,
		Province:    c.Province,
		City:        c.City,
		IsContact:   c.IsContact,
		Labels:      []string(c.Labels),
		Payload:     c.Payload.Bytes(),
	}
}

// ToContact converts an L1 wire contact back into a persisted Contact bound to channelID.
func (c DirectoryExportContact) ToContact(channelID base.ChannelID) (Contact, error) {
	payload, err := ParsePayload(c.Payload)
	if err != nil {
		return Contact{}, err
	}
	return Contact{
		ChannelID:   channelID,
		ID:          c.ID,
		DisplayName: c.DisplayName,
		SortName:    c.SortName,
		Name:        c.Name,
		Remark:      c.Remark,
		AvatarURL:   c.AvatarURL,
		Phones:      sqltype.StringList(c.Phones),
		Emails:      sqltype.StringList(c.Emails),
		Company:     c.Company,
		Department:  c.Department,
		Job:         c.Job,
		Signature:   c.Signature,
		Country:     c.Country,
		Province:    c.Province,
		City:        c.City,
		IsContact:   c.IsContact,
		Labels:      sqltype.StringList(c.Labels),
		Payload:     payload,
	}, nil
}

// DirectoryExportGroup is the strictly L1 wire DTO for a synced Group.
type DirectoryExportGroup struct {
	ID           string         `json:"id"`
	DisplayName  string         `json:"displayName,omitempty"`
	SortName     string         `json:"sortName,omitempty"`
	Name         string         `json:"name,omitempty"`
	Remark       string         `json:"remark,omitempty"`
	AvatarURL    string         `json:"avatarURL,omitempty"`
	Announcement string         `json:"announcement,omitempty"`
	OwnerID      string         `json:"ownerID,omitempty"`
	Payload      jsontext.Value `json:"payload,omitzero"`
}

// NewDirectoryExportGroup converts a persisted Group into a strictly L1 wire DTO.
func NewDirectoryExportGroup(g Group) DirectoryExportGroup {
	return DirectoryExportGroup{
		ID:           g.ID,
		DisplayName:  g.DisplayName,
		SortName:     g.SortName,
		Name:         g.Name,
		Remark:       g.Remark,
		AvatarURL:    g.AvatarURL,
		Announcement: g.Announcement,
		OwnerID:      g.OwnerID,
		Payload:      g.Payload.Bytes(),
	}
}

// ToGroup converts an L1 wire group back into a persisted Group bound to channelID.
func (g DirectoryExportGroup) ToGroup(channelID base.ChannelID) (Group, error) {
	payload, err := ParsePayload(g.Payload)
	if err != nil {
		return Group{}, err
	}
	return Group{
		ChannelID:    channelID,
		ID:           g.ID,
		DisplayName:  g.DisplayName,
		SortName:     g.SortName,
		Name:         g.Name,
		Remark:       g.Remark,
		AvatarURL:    g.AvatarURL,
		Announcement: g.Announcement,
		OwnerID:      g.OwnerID,
		Payload:      payload,
	}, nil
}

// DirectoryExportMember is the strictly L1 wire DTO for a synced GroupMember.
type DirectoryExportMember struct {
	GroupID     string         `json:"groupID"`
	ContactID   string         `json:"contactID"`
	DisplayName string         `json:"displayName,omitempty"`
	SortName    string         `json:"sortName,omitempty"`
	Name        string         `json:"name,omitempty"`
	Remark      string         `json:"remark,omitempty"`
	NickName    string         `json:"nickName,omitempty"`
	Payload     jsontext.Value `json:"payload,omitzero"`
}

// NewDirectoryExportMember converts a persisted GroupMember into a strictly L1 wire DTO.
func NewDirectoryExportMember(m GroupMember) DirectoryExportMember {
	return DirectoryExportMember{
		GroupID:     m.GroupID,
		ContactID:   m.ContactID,
		DisplayName: m.DisplayName,
		SortName:    m.SortName,
		Name:        m.Name,
		Remark:      m.Remark,
		NickName:    m.NickName,
		Payload:     m.Payload.Bytes(),
	}
}

// ToGroupMember converts an L1 wire member back into a persisted GroupMember bound to channelID.
func (m DirectoryExportMember) ToGroupMember(channelID base.ChannelID) (GroupMember, error) {
	payload, err := ParsePayload(m.Payload)
	if err != nil {
		return GroupMember{}, err
	}
	return GroupMember{
		ChannelID:   channelID,
		GroupID:     m.GroupID,
		ContactID:   m.ContactID,
		DisplayName: m.DisplayName,
		SortName:    m.SortName,
		Name:        m.Name,
		Remark:      m.Remark,
		NickName:    m.NickName,
		Payload:     payload,
	}, nil
}

// DirectoryExportRecord is one NDJSON line in a cross-device L1 directory export stream; L2 fields are never present.
type DirectoryExportRecord struct {
	Type           string                  `json:"type"`
	OwnerMorningID base.MorningID          `json:"ownerMorningID,omitempty"`
	SyncEpoch      int64                   `json:"syncEpoch,omitempty"`
	Seq            int64                   `json:"seq,omitempty"`
	HasBaseline    bool                    `json:"hasBaseline,omitempty"`
	Count          int64                   `json:"count,omitempty"`
	Complete       bool                    `json:"complete,omitempty"`
	Contact        *DirectoryExportContact `json:"contact,omitempty"`
	Group          *DirectoryExportGroup   `json:"group,omitempty"`
	Member         *DirectoryExportMember  `json:"member,omitempty"`
}
