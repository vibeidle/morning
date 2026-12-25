package model

import (
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
)

const (
	MessageSearchSourceAuto   = "auto"
	MessageSearchSourceLive   = "live"
	MessageSearchSourceBackup = "backup"

	MessageSearchModeLive   = "live"
	MessageSearchModeBackup = "backup"

	MessageSearchMatchLiteralSubstring = "literal_substring"

	MessageSearchUnsearchedOfflineNoBackup   = "offline_no_backup"
	MessageSearchUnsearchedSourceUnsupported = "source_unsupported_no_backup"
	MessageSearchUnsearchedRemoteUnsupported = "remote_unsupported"
	MessageSearchUnsearchedSourceError       = "source_error"
	MessageSearchUnsearchedTimeout           = "timeout"
)

// BackupMessageSearchQuery filters backup.db messages across all sessions or within one session/subsession.
type BackupMessageSearchQuery struct {
	Keyword      string
	SessionID    string
	SessionIDs   []string
	SubsessionID string
	SenderID     string
	Start        string
	End          string
	Type         string
	After        string
	Limit        int
}

// BackupMessageSearchPage is one reverse-chronological page of backup search hits.
type BackupMessageSearchPage struct {
	Items       []Message
	AfterCursor string
	HasMore     bool
}

// MessageSearchCursor locks single-source pagination to one Channel and mode.
type MessageSearchCursor struct {
	ChannelID base.ChannelID
	Mode      string
	After     string
}

// MessageSearchQuery describes a Channel-first federated or single-channel message search request.
type MessageSearchQuery struct {
	Keyword         string
	ChannelIDs      []base.ChannelID
	SessionID       string
	SubsessionID    string
	SenderID        string
	Start           string
	End             string
	Type            string
	Source          string
	After           string
	Limit           int
	Cursor          *MessageSearchCursor
	EnforceSessions bool
	AllowedSessions []SessionRef
}

// MessageSearchPagination describes single-source forward pagination within one Channel group.
type MessageSearchPagination struct {
	AfterCursor string
	HasMore     bool
}

// MessageSearchGroup holds matching messages from one Channel under a single source mode.
type MessageSearchGroup struct {
	ChannelID      base.ChannelID
	Mode           string
	MatchSemantics string
	BackupAsOf     *time.Time
	DegradedFrom   string
	Items          []Message
	Pagination     MessageSearchPagination
}

// UnsearchedChannel discloses a Channel omitted or failing during message search.
type UnsearchedChannel struct {
	ChannelID base.ChannelID
	Reason    string
	Error     string
}

// MessageSearchCoverage discloses which Channels were searched live, from backup, or could not be searched.
type MessageSearchCoverage struct {
	LiveSearchedChannels   []base.ChannelID
	BackupSearchedChannels []base.ChannelID
	UnsearchedChannels     []UnsearchedChannel
}

// MessageSearchResult groups search matches by Channel alongside mandatory coverage disclosure.
type MessageSearchResult struct {
	Groups   []MessageSearchGroup
	Coverage MessageSearchCoverage
}
