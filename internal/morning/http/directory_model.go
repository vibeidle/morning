package http

import "time"

// DirectoryQuery filters cross-channel directory entries.
type DirectoryQuery struct {
	// Kind filters by contact or group.
	Kind string `form:"kind"`
	// ChannelID optionally narrows results to one authorized Channel.
	ChannelID string `form:"channelID"`
	// MorningID optionally narrows results to Channels owned by one Morning instance.
	MorningID string `form:"morningID"`
	// ArchiveReason optionally narrows archived entries by archive reason.
	ArchiveReason string `form:"archiveReason"`
	// Keyword matches literal substrings, full pinyin, or pinyin initials of directory names/remarks/aliases (and identity notes for administrators only).
	Keyword string `form:"keyword" binding:"max=4096"`
	// Sort orders entries by default (4-tier value ranking), activity, refs, or name.
	Sort string `form:"sort"`
}

// DirectoryItemResp describes one deduplicated person or group entry in the cross-channel directory.
type DirectoryItemResp struct {
	// IdentityURI is the canonical deterministic identity URI.
	IdentityURI string `json:"identityURI" binding:"required"`
	// ChannelID identifies the owning Channel.
	ChannelID string `json:"channelID" binding:"required"`
	// ChannelType identifies the owning Channel adapter type.
	ChannelType string `json:"channelType" binding:"required"`
	// ChannelName is the Channel's display name (or tombstone name when archived).
	ChannelName string `json:"channelName,omitempty"`
	// Kind classifies the entry as a contact or group.
	Kind string `json:"kind" enums:"contact,group" binding:"required"`
	// SourceID is the source contact or group ID within the Channel.
	SourceID string `json:"sourceID" binding:"required"`
	// Name is the display name from the live directory, falling back to identities.last_name and then sourceID.
	Name string `json:"name" binding:"required"`
	// NickName is the optional source nickname for contacts.
	NickName string `json:"nickName,omitempty"`
	// Remark is the optional source remark.
	Remark string `json:"remark,omitempty"`
	// AvatarURL is the optional synced avatar URL.
	AvatarURL string `json:"avatarURL,omitempty"`
	// Summary is an optional concise directory preview (organization or group announcement first line).
	Summary string `json:"summary,omitempty"`
	// Country is the optional country from the synced profile or override.
	Country string `json:"country,omitempty"`
	// Province is the optional province from the synced profile or override.
	Province string `json:"province,omitempty"`
	// City is the optional city from the synced profile or override.
	City string `json:"city,omitempty"`
	// Signature is the optional personal bio/signature from the synced profile or override.
	Signature string `json:"signature,omitempty"`
	// MemberCount is the synced member count for groups.
	MemberCount int `json:"memberCount,omitempty"`
	// Announcement is the concise first-line group announcement preview.
	Announcement string `json:"announcement,omitempty"`
	// NotePreview is the first line of the summary note; omitted for non-administrators.
	NotePreview string `json:"notePreview,omitempty"`
	// Labels lists normalized unified labels attached to this identity or collapsed person.
	Labels []string `json:"labels,omitempty"`
	// RefCount is the number of Library documents and table rows referencing this identity or collapsed person.
	RefCount int64 `json:"refCount"`
	// LastActivityAt is the latest recorded session or group activity time, in Local with an offset.
	LastActivityAt *time.Time `json:"lastActivityAt,omitempty" format:"date-time"`
	// Pinned is true when the identity or collapsed person is pinned.
	Pinned bool `json:"pinned,omitempty"`
	// PinnedAt is the latest pin time when pinned, in Local with an offset.
	PinnedAt *time.Time `json:"pinnedAt,omitempty" format:"date-time"`
	// IsFriend indicates whether this contact is a friend in at least one visible channel.
	IsFriend *bool `json:"isFriend,omitempty"`
	// IsGroupMemberOnly indicates whether this contact is known only via group membership.
	IsGroupMemberOnly *bool `json:"isGroupMemberOnly,omitempty"`
	// Orphaned is true when this entry comes only from a persisted identity whose live directory record is absent.
	Orphaned bool `json:"orphaned,omitempty"`
	// PersonID is the linked Person ID when collapsed or visible to the caller.
	PersonID string `json:"personID,omitempty"`
	// AccountCount is the number of visible accounts aggregated into this entry when linked to a Person.
	AccountCount int `json:"accountCount,omitempty"`
	// MatchedAccountURI identifies which account matched when searching collapsed persons.
	MatchedAccountURI string `json:"matchedAccountURI,omitempty"`
	// MatchField identifies which field matched the search keyword.
	MatchField string `json:"matchField,omitempty"`
	// MatchKind identifies how the keyword matched (exact, substring, pinyin, initials).
	MatchKind string `json:"matchKind,omitempty"`
	// MatchValue is the matched field value or snippet.
	MatchValue string `json:"matchValue,omitempty"`
	// Remote is true when this entry belongs to a remote Channel.
	Remote bool `json:"remote,omitempty"`
	// OriginMorningID identifies the owning Morning instance for this entry's Channel.
	OriginMorningID string `json:"originMorningID,omitempty"`
	// OriginMorningName is the owning Morning instance's display name.
	OriginMorningName string `json:"originMorningName,omitempty"`
	// DirectoryStatus is the Channel's L1 directory sync status.
	DirectoryStatus string `json:"directoryStatus,omitempty" enums:"idle,waiting_owner,queued,syncing,synced,error"`
	// LastSyncedAt is the last successful L1 directory sync time for this Channel, in Local with an offset.
	LastSyncedAt *time.Time `json:"lastSyncedAt,omitempty" format:"date-time"`
	// ChannelOnline indicates whether the Channel currently has a usable connection.
	ChannelOnline bool `json:"channelOnline"`
	// ConnectionState classifies source reachability ("connected", "channel_offline", "owner_offline", "disconnected").
	ConnectionState string `json:"connectionState,omitempty" enums:"connected,channel_offline,owner_offline,disconnected"`
	// HistoryReadable indicates whether cached/backed-up history messages can still be read when offline.
	HistoryReadable bool `json:"historyReadable,omitempty"`
	// ArchiveReason classifies why an archived entry's live source is absent.
	ArchiveReason string `json:"archiveReason,omitempty" enums:"source_missing,channel_disabled,channel_removed"`
}

// DirectorySummaryCountsResp aggregates sidebar counts for the People & Groups secondary rail.
type DirectorySummaryCountsResp struct {
	All          int  `json:"all" binding:"required"`
	Recorded     int  `json:"recorded" binding:"required"`
	Friends      int  `json:"friends" binding:"required"`
	Contact      int  `json:"contact" binding:"required"`
	Group        int  `json:"group" binding:"required"`
	Strangers    int  `json:"strangers" binding:"required"`
	Archived     int  `json:"archived" binding:"required"`
	PendingMerge *int `json:"pendingMerge,omitempty"`
}

// DirectorySummaryChannelResp summarizes one authorized Channel in the sidebar.
type DirectorySummaryChannelResp struct {
	ChannelID         string     `json:"channelID" binding:"required"`
	ChannelType       string     `json:"channelType" binding:"required"`
	Name              string     `json:"name,omitempty"`
	DisplayName       string     `json:"displayName,omitempty"`
	Online            bool       `json:"online" binding:"required"`
	ChannelOnline     bool       `json:"channelOnline"`
	ConnectionState   string     `json:"connectionState,omitempty" enums:"connected,channel_offline,owner_offline,disconnected"`
	HistoryReadable   bool       `json:"historyReadable,omitempty"`
	Count             int        `json:"count" binding:"required"`
	Remote            bool       `json:"remote,omitempty"`
	OriginMorningID   string     `json:"originMorningID,omitempty"`
	OriginMorningName string     `json:"originMorningName,omitempty"`
	DirectoryStatus   string     `json:"directoryStatus,omitempty" enums:"idle,waiting_owner,queued,syncing,synced,error"`
	LastSyncedAt      *time.Time `json:"lastSyncedAt,omitempty" format:"date-time"`
	ArchiveReason     string     `json:"archiveReason,omitempty" enums:"source_missing,channel_disabled,channel_removed"`
}

// DirectorySummaryPinnedResp represents one pinned visible subject in the sidebar.
type DirectorySummaryPinnedResp struct {
	IdentityURI  string    `json:"identityURI" binding:"required"`
	PersonID     string    `json:"personID,omitempty"`
	ChannelID    string    `json:"channelID" binding:"required"`
	ChannelType  string    `json:"channelType" binding:"required"`
	Kind         string    `json:"kind" enums:"contact,group" binding:"required"`
	SourceID     string    `json:"sourceID" binding:"required"`
	Name         string    `json:"name" binding:"required"`
	AvatarURL    string    `json:"avatarURL,omitempty"`
	AccountCount int       `json:"accountCount,omitempty"`
	PinnedAt     time.Time `json:"pinnedAt" binding:"required" format:"date-time"`
}

// DirectorySummaryResp aggregates sidebar counts, channels, labels, and pinned subjects.
type DirectorySummaryResp struct {
	Counts   DirectorySummaryCountsResp    `json:"counts" binding:"required"`
	Channels []DirectorySummaryChannelResp `json:"channels" binding:"required"`
	Labels   []IdentityLabelItemResp       `json:"labels" binding:"required"`
	Pinned   []DirectorySummaryPinnedResp  `json:"pinned" binding:"required"`
}

// DirectoryExcludedChannelResp discloses an authorized Channel excluded from local directory scanning.
type DirectoryExcludedChannelResp struct {
	// ChannelID identifies the excluded Channel.
	ChannelID string `json:"channelID" binding:"required"`
	// Reason explains why this Channel was not scanned locally.
	Reason string `json:"reason" enums:"remote_directory" binding:"required"`
	// DirectoryStatus reports the Channel's current L1 sync state (e.g. waiting_owner, queued, syncing, error, idle).
	DirectoryStatus string `json:"directoryStatus,omitempty" enums:"idle,waiting_owner,queued,syncing,synced,error"`
}

// DirectoryCoverageResp reports directory scan blind spots such as remote Channels without local directory tables.
type DirectoryCoverageResp struct {
	// ExcludedChannels lists authorized Channels omitted from local directory scanning.
	ExcludedChannels []DirectoryExcludedChannelResp `json:"excludedChannels" binding:"required"`
}

// DirectoryResp lists deduplicated people and groups across readable Channels with coverage disclosure.
type DirectoryResp struct {
	// Pagination describes available paging directions; cursors are omitted when no more records exist.
	Pagination PaginationResp `json:"pagination" binding:"required"`
	// Items contains this page's directory entries.
	Items []DirectoryItemResp `json:"items" binding:"required"`
	// Total is the exact number of matching directory entries across all pages.
	Total int `json:"total" binding:"required"`
	// Coverage discloses authorized remote Channels whose live directories are not stored locally.
	Coverage DirectoryCoverageResp `json:"coverage" binding:"required"`
}
