package model

import (
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
)

// DirectoryExcludedReasonRemote marks an authorized remote Channel whose live directory is not synced locally.
const DirectoryExcludedReasonRemote = "remote_directory"

// Directory sort modes.
const (
	DirectorySortDefault  = "default"
	DirectorySortActivity = "activity"
	DirectorySortRefs     = "refs"
	DirectorySortName     = "name"
)

// ValidDirectorySort reports whether sort is empty or a supported directory sort mode.
func ValidDirectorySort(sort string) bool {
	return sort == "" || sort == DirectorySortDefault || sort == DirectorySortActivity || sort == DirectorySortRefs || sort == DirectorySortName
}

// NormalizeDirectorySort returns a canonical sort mode (defaulting empty to "default").
func NormalizeDirectorySort(sort string) string {
	if sort == "" {
		return DirectorySortDefault
	}
	return sort
}

// ValidArchiveReason reports whether reason is empty or a supported directory archive reason.
func ValidArchiveReason(reason string) bool {
	return reason == "" || reason == ArchiveReasonSourceMissing || reason == ArchiveReasonChannelDisabled || reason == ArchiveReasonChannelRemoved
}

// DirectoryQuery filters cross-channel directory entries at the domain boundary.
type DirectoryQuery struct {
	// ChannelID optionally narrows results to one Channel.
	ChannelID base.ChannelID
	// MorningID optionally narrows results to Channels owned by one Morning instance.
	MorningID base.MorningID
	// ArchiveReason optionally narrows archived results to one archive reason (source_missing, channel_disabled, channel_removed).
	ArchiveReason string
	// Kind optionally narrows results to contact or group.
	Kind string
	// Keyword matches literal, pinyin, initials, remarks, phones, emails, company/job, alias, or group member aliases (and notes for admins only).
	Keyword string
	// IncludeMembers includes non-friend group members with no notes, references, or direct sessions when keyword is empty.
	IncludeMembers bool
	// StrangersOnly filters to non-friend group members or non-contact entries in friend-flagged channels.
	StrangersOnly bool
	// FriendsOnly filters strictly to active friend contacts.
	FriendsOnly bool
	// Recorded filters to tier 0 entries (entries with a note, labels, Library references, pinned, or direct session activity).
	Recorded bool
	// Archived filters strictly to orphaned identities whose source contact/group/member no longer exists.
	Archived bool
	// Pinned filters strictly to pinned entries.
	Pinned bool
	// CollapsePersons collapses same-Person accounts into a single row when true (defaults false for backward compatibility).
	CollapsePersons bool
	// Sort chooses ordering: default (empty), activity, refs, or name.
	Sort string
	// Labels optionally filters to entries carrying all specified labels (AND semantics).
	Labels []string
}

// DirectoryFilter passes authorized local/orphan Channel scopes and query criteria to storage.
type DirectoryFilter struct {
	// LocalChannelIDs lists authorized local Channels whose synced contacts, groups, and group members are scanned.
	LocalChannelIDs []base.ChannelID
	// OrphanChannelIDs lists authorized Channels whose orphaned identities are included when they carry persisted value or match keyword.
	OrphanChannelIDs []base.ChannelID
	// MorningID optionally narrows results to Channels owned by one Morning instance.
	MorningID base.MorningID
	// ArchiveReason optionally narrows archived results to one archive reason.
	ArchiveReason string
	// Kind optionally filters to contact or group.
	Kind string
	// Keyword matches literal, pinyin, initials, and profile fields.
	Keyword string
	// IncludeMembers includes zero-value non-contact group members even when keyword is empty.
	IncludeMembers bool
	// StrangersOnly filters strictly to stranger entries.
	StrangersOnly bool
	// FriendsOnly filters strictly to active friend contacts.
	FriendsOnly bool
	// Recorded filters strictly to tier 0 entries.
	Recorded bool
	// Archived filters strictly to orphaned entries.
	Archived bool
	// Pinned filters strictly to pinned entries.
	Pinned bool
	// CollapsePersons collapses linked Person accounts into one visible row.
	CollapsePersons bool
	// Sort selects one of default, activity, refs, name.
	Sort string
	// MatchNote enables matching and projecting identities.note and admin Person metadata; true only for administrators.
	MatchNote bool
	// Labels filters strictly to entries carrying all specified normalized labels.
	Labels []string
}

// DirectoryEntry represents one deduplicated person or group entry from the cross-channel directory.
type DirectoryEntry struct {
	Tier              int
	InvActivityScore  int64
	IdentityURI       string
	ChannelID         base.ChannelID
	ChannelType       string
	ChannelName       string
	Kind              string
	SourceID          string
	Name              string
	SortName          string
	NickName          string
	Remark            string
	AvatarURL         string
	Summary           string
	Country           string
	Province          string
	City              string
	Signature         string
	MemberCount       int
	Announcement      string
	NotePreview       string
	Labels            []string
	RefCount          int64
	LastActivityAt    *time.Time
	Pinned            bool
	PinnedAt          *time.Time
	IsFriend          *bool
	IsGroupMemberOnly *bool
	Orphaned          bool
	PersonID          base.PersonID
	AccountCount      int
	MatchedAccountURI string
	MatchField        string
	MatchKind         string
	MatchValue        string
	Remote            bool
	OriginMorningID   base.MorningID
	OriginMorningName string
	ChannelOnline     bool
	ConnectionState   string
	HistoryReadable   bool
	DirectoryStatus   string
	LastSyncedAt      *time.Time
	ArchiveReason     string
}

// DirectorySummaryCounts aggregates sidebar bucket counts over the caller's visible directory projection.
type DirectorySummaryCounts struct {
	All          int
	Recorded     int
	Friends      int
	Contact      int
	Group        int
	Strangers    int
	Archived     int
	PendingMerge *int
}

// DirectorySummaryChannel summarizes one authorized Channel's visible count and type.
type DirectorySummaryChannel struct {
	ChannelID         base.ChannelID
	ChannelType       string
	Name              string
	DisplayName       string
	Online            bool
	ConnectionState   string
	HistoryReadable   bool
	Count             int
	Remote            bool
	OriginMorningID   base.MorningID
	OriginMorningName string
	DirectoryStatus   string
	LastSyncedAt      *time.Time
	ArchiveReason     string
}

// DirectorySummaryPinned represents a pinned visible subject in the sidebar.
type DirectorySummaryPinned struct {
	IdentityURI  string
	PersonID     base.PersonID
	ChannelID    base.ChannelID
	ChannelType  string
	Kind         string
	SourceID     string
	Name         string
	AvatarURL    string
	AccountCount int
	PinnedAt     time.Time
}

// DirectorySummary aggregates sidebar counts, channels, collapsed labels, and pinned items from a single visible projection.
type DirectorySummary struct {
	Counts   DirectorySummaryCounts
	Channels []DirectorySummaryChannel
	Labels   []IdentityLabelSummary
	Pinned   []DirectorySummaryPinned
}

// DirectoryExcludedChannel discloses an authorized Channel omitted from local directory scanning.
type DirectoryExcludedChannel struct {
	ChannelID       base.ChannelID
	Reason          string
	DirectoryStatus string
}

// DirectoryCoverage reports blind spots in a cross-channel directory query.
type DirectoryCoverage struct {
	ExcludedChannels []DirectoryExcludedChannel
}

// DirectoryResult bundles one page of directory entries with coverage disclosure and resolved cursor filter.
type DirectoryResult struct {
	Items    []DirectoryEntry
	Total    int
	Coverage DirectoryCoverage
	Filter   DirectoryFilter
}
