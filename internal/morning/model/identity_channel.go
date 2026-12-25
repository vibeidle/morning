package model

import (
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
)

// EntityGroupRef carries a common group's ID and fallback display name for online channel queries.
type EntityGroupRef struct {
	ID   string
	Name string
}

// IdentityChannelCoverage reports per-channel coverage flags for one identity channel query.
type IdentityChannelCoverage struct {
	IndexPending    bool
	Unbacked        bool
	Live            bool
	Unavailable     bool
	Incomplete      bool
	UnknownBindings bool
}

// IdentityMessageCursorKey defines the descending 4-tuple keyset anchor (time DESC, channel_id DESC, id DESC, session_id DESC).
type IdentityMessageCursorKey struct {
	Time      time.Time
	ChannelID base.ChannelID
	ID        string
	SessionID string
}

// IdentitySessionIDsRequest specifies one account's session ID lookup (backup-only or backup-first with online fallback).
type IdentitySessionIDsRequest struct {
	ChannelID  base.ChannelID
	Kind       string
	SourceID   string
	BackupOnly bool
}

// IdentitySessionIDsResult returns one channel account's resolved session IDs and coverage flags.
type IdentitySessionIDsResult struct {
	SessionIDs []string
	Coverage   IdentityChannelCoverage
}

// IdentitySessionsRequest specifies one account's backup and online session listing query.
type IdentitySessionsRequest struct {
	ChannelID   base.ChannelID
	ChannelType string
	IdentityURI string
	Kind        string
	SourceID    string
	Name        string
	AvatarURL   string
	Limit       int
}

// IdentityChannelSessionsResult returns one channel account's merged sessions and coverage flags.
type IdentityChannelSessionsResult struct {
	Items    []IdentitySessionItem
	Coverage IdentityChannelCoverage
}

// IdentityMessagesRequest specifies one account's backup-first and online-fallback message page query.
type IdentityMessagesRequest struct {
	ChannelID    base.ChannelID
	ChannelType  string
	IdentityURI  string
	Kind         string
	SourceID     string
	Name         string
	SessionKind  string
	CommonGroups []EntityGroupRef
	After        *IdentityMessageCursorKey
	Limit        int
}

// IdentityChannelMessagesResult returns one channel account's messages and coverage flags.
type IdentityChannelMessagesResult struct {
	Items    []IdentityMessageItem
	Coverage IdentityChannelCoverage
}

// IdentityFilesRequest specifies one account's backed-up media file lookup query.
type IdentityFilesRequest struct {
	ChannelID   base.ChannelID
	IdentityURI string
	Kind        string
	SourceID    string
	Keyword     string
}

// IdentityFilesResult returns one channel account's backed-up file items and coverage flags.
type IdentityFilesResult struct {
	Items    []IdentityContentItem
	Coverage IdentityChannelCoverage
}

// IdentityMessageCount30dRequest specifies one account's 30-day message count lookup.
type IdentityMessageCount30dRequest struct {
	ChannelID   base.ChannelID
	IdentityURI string
	Kind        string
	SourceID    string
	Since       time.Time
	Now         time.Time
	Budget      time.Duration
}

// IdentityMessageCount30dResult returns one channel account's 30-day message count, approximation/pending state, and coverage.
type IdentityMessageCount30dResult struct {
	Count    int64
	Counted  bool
	Approx   bool
	Pending  bool
	Coverage IdentityChannelCoverage
}
