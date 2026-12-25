package model

import (
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// Subsession is a source subsession snapshot; its table exists only in the separate backup store, not the business database.
// The primary key is (channel_id, session_id, id); id is the source subsession ID and need not equal the anchor message ID.
type Subsession struct {
	// ChannelID is the local Channel owning the subsession.
	ChannelID base.ChannelID `json:"channelID" gorm:"column:channel_id;type:text;primaryKey;not null"`

	// SessionID is the original session ID owning the subsession.
	SessionID string `json:"sessionID" gorm:"column:session_id;type:text;primaryKey;not null"`

	// ID is the source subsession ID; together with ChannelID and SessionID it forms the primary key.
	ID string `json:"id" gorm:"column:id;type:text;primaryKey;not null"`

	// AnchorMessageID is the main timeline message ID that opens the subsession.
	AnchorMessageID string `json:"anchorMessageID" gorm:"column:anchor_message_id;type:text;not null;default:''"`

	// Name is the source subsession name.
	Name string `json:"name" gorm:"column:name;type:text;not null;default:''"`

	// ReplyCount is the source subsession reply count; it is not accumulated locally.
	ReplyCount int64 `json:"replyCount" gorm:"column:reply_count;type:bigint;not null;default:0"`

	// LastReplyTime is the source's last reply time; zero means unknown.
	LastReplyTime time.Time `json:"lastReplyTime" gorm:"column:last_reply_time;type:time;not null"`

	// Content is the last reply preview.
	Content string `json:"content" gorm:"column:content;type:text;not null;default:''"`

	// Payload is source extension JSON; SQL NULL means not provided.
	Payload sqltype.JSON `json:"payload" gorm:"column:payload;type:json"`
}

// TableName corresponds to the subsessions table in the separate backup store.
func (Subsession) TableName() string { return "subsessions" }

// Subsession count and name limits match the SDK; the server maintains them independently without importing the SDK.
const (
	// MaxSubsessions is the maximum number of direct child subsessions inlined in an anchor message.
	MaxSubsessions = 64
	// MaxSubsessionNameBytes is the UTF-8 byte limit for subsession names.
	MaxSubsessionNameBytes = 256
)

// ErrInvalidSubsessionGraph means the source subsession graph violates ownership, uniqueness, or acyclicity constraints.
var ErrInvalidSubsessionGraph = errors.Define("channel.invalid_subsession_graph", errors.Upstream, "Invalid subsession graph", "Ensure each thread has one anchor in the same root session, unique child IDs and no cycles.")

// SubsessionSummary is a direct child subsession summary carried by an anchor message, not a source subsession snapshot.
type SubsessionSummary struct {
	// ID is the source subsession ID, unique within the anchor array.
	ID string `json:"id"`
	// Name is the source subsession name, limited to 256 bytes.
	Name string `json:"name"`
	// ReplyCount is the source subsession reply count; it is not accumulated locally.
	ReplyCount int64 `json:"replyCount"`
	// LastReplyTime is the last reply time; zero means unknown.
	LastReplyTime time.Time `json:"lastReplyTime,omitzero"`
	// CreatedAt provides stable creation order; zero means unknown and sorts after known times.
	CreatedAt time.Time `json:"createdAt,omitzero"`
}

// SortSubsessionSummaries sorts by createdAt ascending, placing unknown times last and breaking ties by id ascending.
func SortSubsessionSummaries(items []SubsessionSummary) {
	slices.SortStableFunc(items, func(a, b SubsessionSummary) int {
		switch {
		case a.CreatedAt.IsZero() && b.CreatedAt.IsZero():
		case a.CreatedAt.IsZero():
			return 1
		case b.CreatedAt.IsZero():
			return -1
		default:
			if order := a.CreatedAt.Compare(b.CreatedAt); order != 0 {
				return order
			}
		}
		return strings.Compare(a.ID, b.ID)
	})
}

// Row fills in trusted ownership and converts to a row in the backup store's subsessions table.
func (s SubsessionSummary) Row(channelID base.ChannelID, sessionID, anchorMessageID string) Subsession {
	return Subsession{ChannelID: channelID, SessionID: sessionID, ID: s.ID, AnchorMessageID: anchorMessageID, Name: s.Name, ReplyCount: s.ReplyCount, LastReplyTime: s.LastReplyTime}
}

// ValidateSubsessions checks storage boundaries for anchor array limits, uniqueness, names, and times.
func ValidateSubsessions(items []SubsessionSummary) error {
	if len(items) > MaxSubsessions {
		return ErrInvalidSubsessionGraph
	}
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		if !base.ValidKey(item.ID) || seen[item.ID] || item.ReplyCount < 0 {
			return ErrInvalidSubsessionGraph
		}
		if len(item.Name) > MaxSubsessionNameBytes || !utf8.ValidString(item.Name) || strings.ContainsRune(item.Name, 0) {
			return ErrInvalidSubsessionGraph
		}
		if base.ValidateTime(&item.LastReplyTime) != nil || base.ValidateTime(&item.CreatedAt) != nil {
			return ErrInvalidSubsessionGraph
		}
		seen[item.ID] = true
	}
	return nil
}
