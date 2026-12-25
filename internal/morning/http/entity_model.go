package http

import "time"

// IdentityDetailQuery binds the identity URI and optional perspective scope for detail reads.
type IdentityDetailQuery struct {
	// URI is the deterministic identity URI (morning://channels/{channelID}/(contacts|groups)/{sourceID}).
	URI string `form:"uri" binding:"required"`
	// Scope selects all (default, aggregates visible linked accounts) or account (single account only).
	Scope string `form:"scope"`
}

// IdentityAccountProfileResp holds complete effective attributes and raw source values for one channel account.
type IdentityAccountProfileResp struct {
	IdentityURI       string                `json:"identityURI" binding:"required"`
	ChannelID         string                `json:"channelID" binding:"required"`
	ChannelType       string                `json:"channelType" binding:"required"`
	ChannelName       string                `json:"channelName" binding:"required"`
	Kind              string                `json:"kind" enums:"contact,group" binding:"required"`
	SourceID          string                `json:"sourceID" binding:"required"`
	Name              string                `json:"name" binding:"required"`
	NickName          string                `json:"nickName,omitempty"`
	Remark            string                `json:"remark,omitempty"`
	AvatarURL         string                `json:"avatarURL,omitempty"`
	Gender            string                `json:"gender,omitempty"`
	Phones            []string              `json:"phones,omitempty"`
	Emails            []string              `json:"emails,omitempty"`
	Company           string                `json:"company,omitempty"`
	Department        string                `json:"department,omitempty"`
	Job               string                `json:"job,omitempty"`
	Country           string                `json:"country,omitempty"`
	Province          string                `json:"province,omitempty"`
	City              string                `json:"city,omitempty"`
	Signature         string                `json:"signature,omitempty"`
	RemarkDescription string                `json:"remarkDescription,omitempty"`
	Alias             string                `json:"alias,omitempty"`
	EnterpriseName    string                `json:"enterpriseName,omitempty"`
	Labels            []string              `json:"labels,omitempty"`
	IsFriend          bool                  `json:"isFriend,omitempty"`
	Orphaned          bool                  `json:"orphaned,omitempty"`
	Pinned            bool                  `json:"pinned,omitempty"`
	PinnedAt          *time.Time            `json:"pinnedAt,omitempty" format:"date-time"`
	LastActivityAt    *time.Time            `json:"lastActivityAt,omitempty" format:"date-time"`
	OverriddenFields  []string              `json:"overriddenFields,omitempty"`
	SourceValues      ProfileOverridesResp  `json:"sourceValues"`
	ProfileOverrides  *ProfileOverridesResp `json:"profileOverrides,omitempty"`
}

// IdentityAggregatedProfileResp aggregates complete multi-account attributes for the Overview tab.
type IdentityAggregatedProfileResp struct {
	Gender            string   `json:"gender,omitempty"`
	Phones            []string `json:"phones,omitempty"`
	Emails            []string `json:"emails,omitempty"`
	Company           string   `json:"company,omitempty"`
	Department        string   `json:"department,omitempty"`
	Job               string   `json:"job,omitempty"`
	Country           string   `json:"country,omitempty"`
	Province          string   `json:"province,omitempty"`
	City              string   `json:"city,omitempty"`
	Signature         string   `json:"signature,omitempty"`
	Remark            string   `json:"remark,omitempty"`
	RemarkDescription string   `json:"remarkDescription,omitempty"`
	Aliases           []string `json:"aliases,omitempty"`
	EnterpriseNames   []string `json:"enterpriseNames,omitempty"`
}

// IdentityGroupProfileResp holds group-specific metadata including the full announcement.
type IdentityGroupProfileResp struct {
	OwnerID                 string     `json:"ownerID,omitempty"`
	OwnerName               string     `json:"ownerName,omitempty"`
	OwnerURI                string     `json:"ownerURI,omitempty"`
	MemberCount             int        `json:"memberCount"`
	Announcement            string     `json:"announcement,omitempty"`
	AnnouncementEditor      string     `json:"announcementEditor,omitempty"`
	AnnouncementPublishTime *time.Time `json:"announcementPublishTime,omitempty" format:"date-time"`
	Remark                  string     `json:"remark,omitempty"`
}

// IdentityDetailStatsResp reports the 5 overview metrics on the detail page.
type IdentityDetailStatsResp struct {
	MessageCount30d        *int64     `json:"messageCount30d" binding:"required" extensions:"x-nullable"`
	MessageCount30dApprox  bool       `json:"messageCount30dApprox,omitempty"`
	MessageCount30dPending bool       `json:"messageCount30dPending,omitempty"`
	LastActivityAt         *time.Time `json:"lastActivityAt,omitempty" format:"date-time"`
	GroupCount             int        `json:"groupCount"`
	RefCount               int64      `json:"refCount"`
	RelationCount          int        `json:"relationCount"`
}

// IdentityStatsResp reports lightweight asynchronous 30-day message stats for GET /api/v1/identities/stats.
type IdentityStatsResp struct {
	MessageCount30d       *int64                     `json:"messageCount30d" binding:"required" extensions:"x-nullable"`
	MessageCount30dApprox bool                       `json:"messageCount30dApprox,omitempty"`
	Coverage              IdentityDetailCoverageResp `json:"coverage"`
}

// IdentityDetailCoverageResp reports pending backup indexes, unbacked, live-only, unavailable, or incomplete channels.
type IdentityDetailCoverageResp struct {
	IndexPending        []string `json:"indexPending,omitempty"`
	UnbackedChannels    []string `json:"unbackedChannels,omitempty"`
	LiveChannels        []string `json:"liveChannels,omitempty"`
	UnavailableChannels []string `json:"unavailableChannels,omitempty"`
	IncompleteChannels  []string `json:"incompleteChannels,omitempty"`
}

// IdentityDetailPersonResp describes the linked Person on an identity detail response.
// Non-administrators receive only personID, visible displayName, accountCount, and caller-authorized accounts.
type IdentityDetailPersonResp struct {
	// ID is the server-generated Person TypeID (per_ prefix), included on administrator responses.
	ID string `json:"id,omitempty"`
	// PersonID is the server-generated Person TypeID (per_ prefix).
	PersonID string `json:"personID" binding:"required"`
	// DisplayName is the Person display name (derived solely from visible accounts for non-administrators).
	DisplayName string `json:"displayName" binding:"required"`
	// AccountCount is the number of caller-visible linked accounts belonging to this Person.
	AccountCount int `json:"accountCount" binding:"required"`
	// Note is an optional note stored on the Person (administrators only).
	Note string `json:"note,omitempty"`
	// Accounts lists the caller-authorized linked contact accounts belonging to this Person.
	Accounts []PersonAccountResp `json:"accounts" binding:"required"`
	// CreatedAt is when this Person record was created (administrators only).
	CreatedAt *time.Time `json:"createdAt,omitempty" format:"date-time"`
	// UpdatedAt is when this Person record was last updated (administrators only).
	UpdatedAt *time.Time `json:"updatedAt,omitempty" format:"date-time"`
}

// IdentityGroupItemResp describes one group membership for a contact identity.
type IdentityGroupItemResp struct {
	GroupURI       string     `json:"groupURI" binding:"required"`
	ChannelID      string     `json:"channelID" binding:"required"`
	ChannelType    string     `json:"channelType" binding:"required"`
	GroupID        string     `json:"groupID" binding:"required"`
	GroupName      string     `json:"groupName" binding:"required"`
	AvatarURL      string     `json:"avatarURL,omitempty"`
	Role           string     `json:"role,omitempty"`
	MemberNickName string     `json:"memberNickName,omitempty"`
	MemberCount    int        `json:"memberCount"`
	LastActivityAt *time.Time `json:"lastActivityAt,omitempty" format:"date-time"`
	ViaAccountURI  string     `json:"viaAccountURI" binding:"required"`
}

// IdentityGroupsResp wraps group memberships for an identity.
type IdentityGroupsResp struct {
	Items []IdentityGroupItemResp `json:"items" binding:"required"`
	Total int                     `json:"total" binding:"required"`
}

// IdentityMessageItemResp describes one message in cross-session identity history.
type IdentityMessageItemResp struct {
	MessageURI    string    `json:"messageURI" binding:"required"`
	ChannelID     string    `json:"channelID" binding:"required"`
	ChannelType   string    `json:"channelType" binding:"required"`
	SessionID     string    `json:"sessionID" binding:"required"`
	SessionName   string    `json:"sessionName,omitempty"`
	SessionKind   string    `json:"sessionKind" enums:"dm,group" binding:"required"`
	MessageID     string    `json:"messageID" binding:"required"`
	SenderID      string    `json:"senderID,omitempty"`
	SenderName    string    `json:"senderName,omitempty"`
	IsSelf        bool      `json:"isSelf,omitempty"`
	Time          time.Time `json:"time" binding:"required" format:"date-time"`
	Type          string    `json:"type" binding:"required"`
	Content       string    `json:"content,omitempty"`
	SubsessionID  string    `json:"subsessionID,omitempty"`
	ViaAccountURI string    `json:"viaAccountURI" binding:"required"`
	HasMedia      bool      `json:"hasMedia,omitempty"`
}

// IdentityMessagesResp wraps one page of cross-session messages for an identity.
type IdentityMessagesResp struct {
	Items        []IdentityMessageItemResp  `json:"items" binding:"required"`
	HasMoreAfter bool                       `json:"hasMoreAfter" binding:"required"`
	AfterCursor  string                     `json:"afterCursor,omitempty"`
	Coverage     IdentityDetailCoverageResp `json:"coverage"`
}

// IdentitySessionItemResp describes one direct or group session belonging to an identity.
type IdentitySessionItemResp struct {
	SessionURI      string     `json:"sessionURI" binding:"required"`
	ChannelID       string     `json:"channelID" binding:"required"`
	ChannelType     string     `json:"channelType" binding:"required"`
	SessionID       string     `json:"sessionID" binding:"required"`
	Name            string     `json:"name" binding:"required"`
	AvatarURL       string     `json:"avatarURL,omitempty"`
	Kind            string     `json:"kind" enums:"dm,group" binding:"required"`
	LastMessageTime *time.Time `json:"lastMessageTime,omitempty" format:"date-time"`
	Content         string     `json:"content,omitempty"`
	FromBackup      bool       `json:"fromBackup,omitempty"`
	ViaAccountURI   string     `json:"viaAccountURI" binding:"required"`
}

// IdentitySessionsResp wraps sessions belonging to an identity.
type IdentitySessionsResp struct {
	Items    []IdentitySessionItemResp  `json:"items" binding:"required"`
	Coverage IdentityDetailCoverageResp `json:"coverage"`
}

// IdentityURIQuery binds a canonical deterministic identity URI query parameter.
type IdentityURIQuery struct {
	// URI is the deterministic identity URI (morning://channels/{channelID}/(contacts|groups)/{sourceID}).
	URI string `form:"uri" binding:"required"`
}

// IdentityReferencesQuery binds the identity URI and optional cross-channel Person aggregation flag.
type IdentityReferencesQuery struct {
	// URI is the deterministic identity URI (morning://channels/{channelID}/(contacts|groups)/{sourceID}).
	URI string `form:"uri" binding:"required"`
	// IncludePerson aggregates references across all caller-authorized linked accounts of this identity's Person when true.
	IncludePerson bool `form:"includePerson"`
}

// UpdateIdentityNoteReq updates the human-authored summary note on an identity; explicit null is rejected.
type UpdateIdentityNoteReq struct {
	// URI is the deterministic identity URI.
	URI string `json:"uri" binding:"required"`
	// Note replaces or clears the identity's summary note (at most 4000 characters).
	Note *string `json:"note"`
}

// ProfileOverridesPatchReq updates local profile field overrides on a single account (omitted keeps, empty clears).
type ProfileOverridesPatchReq struct {
	Remark            *string   `json:"remark,omitempty"`
	Gender            *string   `json:"gender,omitempty"`
	Phones            *[]string `json:"phones,omitempty"`
	Emails            *[]string `json:"emails,omitempty"`
	Company           *string   `json:"company,omitempty"`
	Department        *string   `json:"department,omitempty"`
	Job               *string   `json:"job,omitempty"`
	Country           *string   `json:"country,omitempty"`
	Province          *string   `json:"province,omitempty"`
	City              *string   `json:"city,omitempty"`
	Signature         *string   `json:"signature,omitempty"`
	RemarkDescription *string   `json:"remarkDescription,omitempty"`
}

// ProfileOverridesResp reports active local profile field overrides on an identity.
type ProfileOverridesResp struct {
	Remark            string   `json:"remark,omitempty"`
	Gender            string   `json:"gender,omitempty"`
	Phones            []string `json:"phones,omitempty"`
	Emails            []string `json:"emails,omitempty"`
	Company           string   `json:"company,omitempty"`
	Department        string   `json:"department,omitempty"`
	Job               string   `json:"job,omitempty"`
	Country           string   `json:"country,omitempty"`
	Province          string   `json:"province,omitempty"`
	City              string   `json:"city,omitempty"`
	Signature         string   `json:"signature,omitempty"`
	RemarkDescription string   `json:"remarkDescription,omitempty"`
}

// AnnotateIdentitiesReq updates note, labels, pinned state, and/or single-account profileOverrides on 1..200 identity URIs.
type AnnotateIdentitiesReq struct {
	// URI is a single deterministic identity URI (mutually exclusive with uris).
	URI string `json:"uri,omitempty"`
	// URIs lists 1..200 deterministic identity URIs for batch annotation (mutually exclusive with uri).
	URIs []string `json:"uris,omitempty"`
	// Scope controls whether label/pin operations apply to the account only ("account", default) or the linked Person ("all").
	Scope string `json:"scope,omitempty" enums:"account,all"`
	// Note optionally replaces or clears the summary note on all target URIs; omitting note preserves existing notes.
	Note *string `json:"note,omitempty"`
	// AddLabels attaches normalized unified labels to target URIs (deleting any matching channel suppression).
	AddLabels []string `json:"addLabels,omitempty"`
	// RemoveLabels removes normalized unified labels from target URIs (recording channel suppression so sync will not resurrect them).
	RemoveLabels []string `json:"removeLabels,omitempty"`
	// Pinned sets or clears pinned state on target URIs.
	Pinned *bool `json:"pinned,omitempty"`
	// ProfileOverrides patches single-account local profile field overrides (rejected when scope=all on a multi-account Person).
	ProfileOverrides *ProfileOverridesPatchReq `json:"profileOverrides,omitempty"`
}

// AnnotateIdentitiesResp returns the updated identity details after an annotate call.
type AnnotateIdentitiesResp struct {
	// Items contains updated identity details in target URI order.
	Items []IdentityDetailResp `json:"items" binding:"required"`
	// WrittenURIs lists all canonical URIs written by this annotate operation (including Person siblings for scope=all).
	WrittenURIs []string `json:"writtenURIs,omitempty"`
}

// IdentityLabelItemResp reports one distinct organizational label and how many visible identities carry it.
type IdentityLabelItemResp struct {
	// Label is the normalized label text.
	Label string `json:"label" binding:"required"`
	// Count is the number of visible identities carrying this label.
	Count int64 `json:"count" binding:"required"`
}

// IdentityLabelsResp lists distinct organizational labels with identity counts.
type IdentityLabelsResp struct {
	// Items lists labels ordered by count descending then label ascending.
	Items []IdentityLabelItemResp `json:"items" binding:"required"`
}

// IdentityDetailResp merges live directory metadata with any persisted identity observation.
type IdentityDetailResp struct {
	// IdentityURI is the canonical deterministic identity URI.
	IdentityURI string `json:"identityURI" binding:"required"`
	// Name is a read-only display name using live directory metadata, falling back to last_name and then sourceID.
	Name string `json:"name" binding:"required"`
	// Kind classifies the identity as a contact or group.
	Kind string `json:"kind" enums:"contact,group" binding:"required"`
	// ChannelID identifies the source account.
	ChannelID string `json:"channelID" binding:"required"`
	// ChannelName is the Channel's display name (or tombstone name when archived).
	ChannelName string `json:"channelName,omitempty"`
	// SourceID is the original contact or group ID within the Channel.
	SourceID string `json:"sourceID" binding:"required"`
	// ContactID is the original contact ID when kind is contact.
	ContactID string `json:"contactID,omitempty"`
	// GroupID is the original group ID when kind is group.
	GroupID string `json:"groupID,omitempty"`
	// AvatarURL is the current avatar URL from the synced Channel directory or snapshot, if available.
	AvatarURL string `json:"avatarURL,omitempty"`
	// Summary is a concise directory preview (contact organization or group announcement summary), if available.
	Summary string `json:"summary,omitempty"`
	// Note is the optional summary note.
	Note string `json:"note,omitempty"`
	// NoteSource records who wrote the note: human, ai, or empty when unset.
	NoteSource string `json:"noteSource,omitempty" enums:"human,ai"`
	// NoteUpdatedAt is the latest note update time, in Local with an offset.
	NoteUpdatedAt *time.Time `json:"noteUpdatedAt,omitempty" format:"date-time"`
	// Pinned is true when the identity is pinned.
	Pinned bool `json:"pinned,omitempty"`
	// PinnedAt is when this identity was pinned, in Local with an offset.
	PinnedAt *time.Time `json:"pinnedAt,omitempty" format:"date-time"`
	// ProfileOverrides holds active local profile field overrides on this identity.
	ProfileOverrides *ProfileOverridesResp `json:"profileOverrides,omitempty"`
	// Labels lists normalized unified labels attached to this identity.
	Labels []string `json:"labels,omitempty"`
	// RefCount is the number of Library documents and table rows referencing this identity.
	RefCount int64 `json:"refCount"`
	// LastActivityAt is the latest recorded session or group message activity time, in Local with an offset.
	LastActivityAt *time.Time `json:"lastActivityAt,omitempty" format:"date-time"`
	// Orphaned is true when the live directory entry is absent.
	Orphaned bool `json:"orphaned,omitempty"`
	// ArchiveReason classifies why an archived entry's live source is absent.
	ArchiveReason string `json:"archiveReason,omitempty" enums:"source_missing,channel_disabled,channel_removed"`
	// ChannelRemote is true when this identity belongs to a remote Channel.
	ChannelRemote bool `json:"channelRemote,omitempty"`
	// OriginMorningName is the owning Morning instance's display name.
	OriginMorningName string `json:"originMorningName,omitempty"`
	// ChannelOnline indicates whether the identity's Channel currently has a usable connection.
	ChannelOnline bool `json:"channelOnline"`
	// ConnectionState classifies source reachability ("connected", "channel_offline", "owner_offline", "disconnected").
	ConnectionState string `json:"connectionState,omitempty" enums:"connected,channel_offline,owner_offline,disconnected"`
	// HistoryReadable indicates whether cached/backed-up history messages can still be read when offline.
	HistoryReadable bool `json:"historyReadable,omitempty"`
	// FirstSeen is the first observation time when a persisted row exists, in Local with an offset.
	FirstSeen *time.Time `json:"firstSeen,omitempty" format:"date-time"`
	// UpdatedAt is the latest observation update time when a persisted row exists, in Local with an offset.
	UpdatedAt *time.Time `json:"updatedAt,omitempty" format:"date-time"`
	// Person is the linked natural Person and its caller-authorized channel accounts, when this identity belongs to a Person.
	Person *IdentityDetailPersonResp `json:"person,omitempty"`
	// Scope indicates the resolved perspective (all or account).
	Scope string `json:"scope,omitempty" enums:"all,account"`
	// Accounts lists complete per-account profiles in this view.
	Accounts []IdentityAccountProfileResp `json:"accounts,omitempty"`
	// AggregatedProfile holds complete multi-account aggregated attributes for contacts.
	AggregatedProfile *IdentityAggregatedProfileResp `json:"aggregatedProfile,omitempty"`
	// GroupProfile holds group-specific attributes including the full announcement for groups.
	GroupProfile *IdentityGroupProfileResp `json:"groupProfile,omitempty"`
	// Stats holds the 5 overview metrics for this identity.
	Stats *IdentityDetailStatsResp `json:"stats,omitempty"`
	// PendingSuggestions lists administrator-only merge candidates involving this identity.
	PendingSuggestions []PersonMergeSuggestionResp `json:"pendingSuggestions,omitempty"`
	// DismissedPairs lists administrator-only non-same-person exclusions involving this identity.
	DismissedPairs []PersonExclusionResp `json:"dismissedPairs,omitempty"`
	// Coverage reports pending backup indexes or unbacked channels affecting stats.
	Coverage *IdentityDetailCoverageResp `json:"coverage,omitempty"`
}

// IdentityReferencePreviewFieldResp describes one visible scalar business field projected for an identity reference card.
type IdentityReferencePreviewFieldResp struct {
	// Name is the column display name.
	Name string `json:"name" binding:"required"`
	// Kind is the scalar column kind.
	Kind string `json:"kind" enums:"text,number,select,multiSelect,checkbox,date,url" binding:"required"`
	// Value is the projected scalar value (string, number, boolean, or string array for multiSelect).
	Value any `json:"value" binding:"required"`
	// OptionColor is the option badge color for select/multiSelect fields when set.
	OptionColor string `json:"optionColor,omitempty"`
}

// IdentityReferenceResp describes one Library document or table row referencing an identity.
type IdentityReferenceResp struct {
	// Kind identifies whether the citing resource is a Library document or table row.
	Kind string `json:"kind" enums:"document,row" binding:"required"`
	// NodeID is the stable Library node identity of the document or table.
	NodeID string `json:"nodeID" binding:"required"`
	// Path is the current virtual path of the document or table.
	Path string `json:"path" binding:"required"`
	// Title is the document title or table name.
	Title string `json:"title" binding:"required"`
	// FieldID is the first citing identity field identity when kind is row.
	FieldID string `json:"fieldID,omitempty"`
	// FieldName is the first citing identity field display name when kind is row.
	FieldName string `json:"fieldName,omitempty"`
	// FieldNames lists all citing identity field display names on this row in schema order.
	FieldNames []string `json:"fieldNames,omitempty"`
	// RowID is the citing table row identity when kind is row.
	RowID string `json:"rowID,omitempty"`
	// RowTitle is the citing table row title when kind is row.
	RowTitle string `json:"rowTitle,omitempty"`
	// SourceMessageURI is the first source message URI stored on the citing row, when present.
	SourceMessageURI string `json:"sourceMessageURI,omitempty"`
	// PreviewFields contains up to 5 non-empty visible scalar fields from the target table's default view.
	PreviewFields []IdentityReferencePreviewFieldResp `json:"previewFields,omitempty"`
	// Reference is the canonical morning:// URI for the citing document or table row.
	Reference string `json:"reference" binding:"required"`
}

// IdentityReferencesResp lists Library documents and table rows referencing one identity.
type IdentityReferencesResp struct {
	// Pagination describes available paging directions; cursors are omitted for directions with no more records.
	Pagination PaginationResp `json:"pagination" binding:"required"`
	// Items contains this page's citing documents and table rows.
	Items []IdentityReferenceResp `json:"items" binding:"required"`
}

// IdentityContentCountsResp reports per-category deduplicated counts across the 6 content sources.
type IdentityContentCountsResp struct {
	All        int `json:"all" binding:"required"`
	Document   int `json:"document" binding:"required"`
	TableRow   int `json:"table_row" binding:"required"`
	Chat       int `json:"chat" binding:"required"`
	Run        int `json:"run" binding:"required"`
	Automation int `json:"automation" binding:"required"`
	File       int `json:"file" binding:"required"`
}

// IdentityContentCoverageResp discloses backup and index blind spots affecting /identities/content.
type IdentityContentCoverageResp struct {
	IndexPending           []string `json:"indexPending,omitempty"`
	UnbackedChannels       []string `json:"unbackedChannels,omitempty"`
	UnknownSessionBindings []string `json:"unknownSessionBindings,omitempty"`
}

// IdentityContentItemResp represents one deduplicated cross-module content entry linked to an identity.
type IdentityContentItemResp struct {
	Kind              string                              `json:"kind" enums:"document,table_row,chat,run,automation,file" binding:"required"`
	ResourceKey       string                              `json:"resourceKey" binding:"required"`
	Title             string                              `json:"title" binding:"required"`
	Subtitle          string                              `json:"subtitle,omitempty"`
	Summary           string                              `json:"summary,omitempty"`
	UpdatedAt         time.Time                           `json:"updatedAt" binding:"required" format:"date-time"`
	ViaAccountURIs    []string                            `json:"viaAccountURIs" binding:"required"`
	NodeID            string                              `json:"nodeID,omitempty"`
	Path              string                              `json:"path,omitempty"`
	RowID             string                              `json:"rowID,omitempty"`
	FieldNames        []string                            `json:"fieldNames,omitempty"`
	PreviewFields     []IdentityReferencePreviewFieldResp `json:"previewFields,omitempty"`
	SourceMessageURI  string                              `json:"sourceMessageURI,omitempty"`
	ChatSessionID     string                              `json:"chatSessionID,omitempty"`
	RunID             string                              `json:"runID,omitempty"`
	RunStatus         string                              `json:"runStatus,omitempty"`
	AutomationID      string                              `json:"automationID,omitempty"`
	AutomationTrigger string                              `json:"automationTrigger,omitempty"`
	AutomationEnabled *bool                               `json:"automationEnabled,omitempty"`
	FileURL           string                              `json:"fileURL,omitempty"`
	FileName          string                              `json:"fileName,omitempty"`
	FileMIMEType      string                              `json:"fileMIMEType,omitempty"`
	FileSize          int64                               `json:"fileSize,omitempty"`
	ChannelID         string                              `json:"channelID,omitempty"`
	Reference         string                              `json:"reference,omitempty"`
}

// IdentityContentResp wraps one page of cross-module content items with counts and coverage disclosure.
type IdentityContentResp struct {
	Scope         string                      `json:"scope" enums:"all,account" binding:"required"`
	Items         []IdentityContentItemResp   `json:"items" binding:"required"`
	Counts        IdentityContentCountsResp   `json:"counts" binding:"required"`
	UnscopedCount int                         `json:"unscopedCount" binding:"required"`
	HasMoreAfter  bool                        `json:"hasMoreAfter" binding:"required"`
	AfterCursor   string                      `json:"afterCursor,omitempty"`
	Coverage      IdentityContentCoverageResp `json:"coverage"`
}

// EntityRelationPeerResp summarizes the opposite visible subject of a projected relation edge.
type EntityRelationPeerResp struct {
	IdentityURI  string `json:"identityURI" binding:"required"`
	PersonID     string `json:"personID,omitempty"`
	Kind         string `json:"kind" enums:"contact,group" binding:"required"`
	ChannelID    string `json:"channelID" binding:"required"`
	ChannelType  string `json:"channelType,omitempty"`
	SourceID     string `json:"sourceID" binding:"required"`
	Name         string `json:"name" binding:"required"`
	AvatarURL    string `json:"avatarURL,omitempty"`
	AccountCount int    `json:"accountCount" binding:"required"`
}

// EntityRelationItemResp describes one deduplicated visible bidirectional relation viewed from the target identity.
type EntityRelationItemResp struct {
	RelationIDs   []string               `json:"relationIDs" binding:"required"`
	Category      string                 `json:"category" enums:"referrer,colleague,partner,manager,mirror_group,sub_group,custom" binding:"required"`
	Direction     string                 `json:"direction" enums:"outgoing,incoming,symmetric" binding:"required"`
	Label         string                 `json:"label,omitempty"`
	ReverseLabel  string                 `json:"reverseLabel,omitempty"`
	Note          string                 `json:"note,omitempty"`
	CreatedBy     string                 `json:"createdBy" enums:"human,ai" binding:"required"`
	CreatedAt     time.Time              `json:"createdAt" binding:"required" format:"date-time"`
	UpdatedAt     time.Time              `json:"updatedAt" binding:"required" format:"date-time"`
	Peer          EntityRelationPeerResp `json:"peer" binding:"required"`
	ViaAccountURI string                 `json:"viaAccountURI" binding:"required"`
}

// IdentityRelationsResp lists projected visible bidirectional relations for an identity.
type IdentityRelationsResp struct {
	Scope string                   `json:"scope" enums:"all,account" binding:"required"`
	Items []EntityRelationItemResp `json:"items" binding:"required"`
	Total int                      `json:"total" binding:"required"`
}

// CreateIdentityRelationReq creates one lightweight bidirectional relation between two distinct identities.
type CreateIdentityRelationReq struct {
	SourceURI    string `json:"sourceURI" binding:"required"`
	TargetURI    string `json:"targetURI" binding:"required"`
	Category     string `json:"category" binding:"required" enums:"referrer,colleague,partner,manager,mirror_group,sub_group,custom"`
	ForwardLabel string `json:"forwardLabel,omitempty"`
	ReverseLabel string `json:"reverseLabel,omitempty"`
	Note         string `json:"note,omitempty"`
}

// EntityRelationResp returns one persisted bidirectional entity relation row.
type EntityRelationResp struct {
	ID           string    `json:"id" binding:"required"`
	SourceURI    string    `json:"sourceURI" binding:"required"`
	TargetURI    string    `json:"targetURI" binding:"required"`
	Category     string    `json:"category" enums:"referrer,colleague,partner,manager,mirror_group,sub_group,custom" binding:"required"`
	ForwardLabel string    `json:"forwardLabel,omitempty"`
	ReverseLabel string    `json:"reverseLabel,omitempty"`
	Note         string    `json:"note,omitempty"`
	CreatedBy    string    `json:"createdBy" enums:"human,ai" binding:"required"`
	CreatedAt    time.Time `json:"createdAt" binding:"required" format:"date-time"`
	UpdatedAt    time.Time `json:"updatedAt" binding:"required" format:"date-time"`
}
