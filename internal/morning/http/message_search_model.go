package http

import (
	"encoding/json/jsontext"
	"time"
	"unicode/utf8"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// ChannelMessageSearchQuery parses single-channel GET /api/v1/channels/{channelID}/messages/search parameters.
type ChannelMessageSearchQuery struct {
	// Keyword is the required case-sensitive literal substring (1..4096 characters).
	Keyword string `form:"keyword" binding:"required"`

	// SessionID optionally narrows the search to one source session.
	SessionID string `form:"sessionID"`

	// SubsessionID optionally narrows the search to one thread within SessionID.
	SubsessionID string `form:"subsessionID"`

	// SenderID optionally matches the source sender ID exactly.
	SenderID string `form:"senderID"`

	// Start is the inclusive lower time bound, accepting RFC3339 or YYYY-MM-DD.
	Start string `form:"start"`

	// End is the exclusive upper time bound, accepting RFC3339 or YYYY-MM-DD.
	End string `form:"end"`

	// Type optionally matches the standard message category exactly.
	Type string `form:"type"`

	// Source selects the search strategy: auto (default), live, or backup.
	Source string `form:"source" enums:"auto,live,backup"`

	// After continues forward pagination from a previous afterCursor on this Channel.
	After string `form:"after"`

	// Limit is the maximum number of items to return (1..100, default 20).
	Limit int `form:"limit,default=20" binding:"min=1,max=100"`
}

// ToQuery validates and converts single-channel search query parameters into an internal search query.
func (q ChannelMessageSearchQuery) ToQuery() (model.MessageSearchQuery, error) {
	if q.Keyword == "" || utf8.RuneCountInString(q.Keyword) > 4096 {
		return model.MessageSearchQuery{}, errors.ErrInvalidArgument.New("keyword must be between 1 and 4096 characters.")
	}
	return model.MessageSearchQuery{
		Keyword:      q.Keyword,
		SessionID:    q.SessionID,
		SubsessionID: q.SubsessionID,
		SenderID:     q.SenderID,
		Start:        q.Start,
		End:          q.End,
		Type:         q.Type,
		Source:       q.Source,
		After:        q.After,
		Limit:        q.Limit,
	}, nil
}

// MessageSearchCursorReq locks global federated search continuation to a single Channel and mode.
type MessageSearchCursorReq struct {
	// ChannelID is the single Channel to continue paging.
	ChannelID string `json:"channelID" binding:"required"`

	// Mode locks the source mode (live or backup); if unavailable, the server returns 409 Conflict.
	Mode string `json:"mode" binding:"required" enums:"live,backup"`

	// After is the opaque afterCursor returned by the previous page of this Channel group.
	After string `json:"after" binding:"required"`
}

// MessageSearchReq holds parameters for POST /api/v1/messages/search.
type MessageSearchReq struct {
	// Keyword is the required case-sensitive literal substring (1..4096 characters).
	Keyword string `json:"keyword" binding:"required"`

	// ChannelIDs optionally restricts the search to specific authorized Channels.
	ChannelIDs []string `json:"channelIDs,omitempty"`

	// SessionID optionally filters by source session ID.
	SessionID string `json:"sessionID,omitempty"`

	// SubsessionID optionally filters by subsession ID; requires a single channelID and sessionID.
	SubsessionID string `json:"subsessionID,omitempty"`

	// SenderID optionally matches the source sender ID exactly.
	SenderID string `json:"senderID,omitempty"`

	// Start is the inclusive lower time bound, accepting RFC3339 or YYYY-MM-DD.
	Start string `json:"start,omitempty"`

	// End is the exclusive upper time bound, accepting RFC3339 or YYYY-MM-DD.
	End string `json:"end,omitempty"`

	// Type optionally matches the standard message category exactly.
	Type string `json:"type,omitempty"`

	// Source selects the search strategy: auto (default), live, or backup.
	Source string `json:"source,omitempty" enums:"auto,live,backup"`

	// Limit is the maximum number of items per Channel group (1..100, default 20).
	Limit int `json:"limit,omitempty"`

	// Cursor continues single-source pagination for one Channel and locked mode.
	Cursor *MessageSearchCursorReq `json:"cursor,omitempty"`
}

// ToQuery converts an HTTP federated search request into an internal model.MessageSearchQuery.
func (r MessageSearchReq) ToQuery() (model.MessageSearchQuery, error) {
	if r.Keyword == "" || utf8.RuneCountInString(r.Keyword) > 4096 {
		return model.MessageSearchQuery{}, errors.ErrInvalidArgument.New("keyword must be between 1 and 4096 characters.")
	}
	channelIDs := make([]base.ChannelID, 0, len(r.ChannelIDs))
	for _, raw := range r.ChannelIDs {
		id := base.ChannelID(raw)
		if err := id.Validate(); err != nil {
			return model.MessageSearchQuery{}, errors.ErrInvalidArgument.New("Invalid channelID.")
		}
		channelIDs = append(channelIDs, id)
	}
	var cursor *model.MessageSearchCursor
	if r.Cursor != nil {
		id := base.ChannelID(r.Cursor.ChannelID)
		if err := id.Validate(); err != nil {
			return model.MessageSearchQuery{}, errors.ErrInvalidArgument.New("Invalid cursor.channelID.")
		}
		cursor = &model.MessageSearchCursor{
			ChannelID: id,
			Mode:      r.Cursor.Mode,
			After:     r.Cursor.After,
		}
	}
	return model.MessageSearchQuery{
		Keyword:      r.Keyword,
		ChannelIDs:   channelIDs,
		SessionID:    r.SessionID,
		SubsessionID: r.SubsessionID,
		SenderID:     r.SenderID,
		Start:        r.Start,
		End:          r.End,
		Type:         r.Type,
		Source:       r.Source,
		Limit:        r.Limit,
		Cursor:       cursor,
	}, nil
}

// MessageSearchItemResp pairs a standard message payload with its canonical Morning message URI.
type MessageSearchItemResp struct {
	// URI is the canonical morning://channels/{channelId}/sessions/{sessionId}/messages/{messageId} resource URI.
	URI string `json:"uri" binding:"required"`

	// ID is the source record ID, unique within its Channel and parent resource.
	ID string `json:"id" binding:"required"`

	// ChannelID is the trusted Channel ownership assigned by morning.
	ChannelID string `json:"channelID" binding:"required"`

	// SessionID is the source session ID within its Channel.
	SessionID string `json:"sessionID" binding:"required"`

	// SessionName is the session display name snapshot carried by the message.
	SessionName string `json:"sessionName"`

	// SenderID is the source sender ID; empty if unknown.
	SenderID string `json:"senderID"`

	// SenderName is the sender display name snapshot carried by the message.
	SenderName string `json:"senderName"`

	// IsSelf indicates whether the source confirms the current account sent the message.
	IsSelf bool `json:"isSelf"`

	// IsMentionSelf indicates an explicit mention of the current account; false means unconfirmed.
	IsMentionSelf bool `json:"isMentionSelf"`

	// Time is when the event occurred at the source; omitted if unknown.
	Time time.Time `json:"time,omitzero" format:"date-time"`

	// Type is the standard message category.
	Type string `json:"type" binding:"required"`

	// Content is the message body.
	Content string `json:"content"`

	// ReplyTo is the replied-to or quoted message ID in the same session.
	ReplyTo string `json:"replyTo,omitempty"`

	// Status is the message status; empty for ordinary messages.
	Status string `json:"status,omitempty"`

	// SubsessionID is the containing subsession; omission means the main timeline.
	SubsessionID string `json:"subsessionID,omitempty"`

	// Subsessions contains direct child subsession summaries on the anchor message.
	Subsessions []SubsessionSummaryResp `json:"subsessions,omitzero"`

	// SubmessageCount is the number of direct inline children or total on-demand blocks; omitted when 0.
	SubmessageCount int `json:"submessageCount,omitzero"`

	// Submessages is the inline submessage tree.
	Submessages []SubmessageResp `json:"submessages,omitempty"`

	// Media lists message attachments.
	Media []base.Media `json:"media"`

	// Mentions lists message mentions.
	Mentions []base.Mention `json:"mentions"`

	// Payload is the source extension JSON object.
	Payload jsontext.Value `json:"payload,omitzero" swaggertype:"object"`
}

// MessageSearchPaginationResp reports forward continuation state for one Channel search group.
type MessageSearchPaginationResp struct {
	// AfterCursor is the opaque cursor for continuing this Channel group in the same mode; omitted when hasMore is false.
	AfterCursor string `json:"afterCursor,omitempty"`

	// HasMore reports whether additional matches exist beyond this page.
	HasMore bool `json:"hasMore"`
}

// MessageSearchGroupResp groups matching messages from one Channel without cross-source score blending.
type MessageSearchGroupResp struct {
	// ChannelID identifies the owning Morning Channel.
	ChannelID string `json:"channelID" binding:"required"`

	// Mode indicates whether this group was served live by the Channel or from local backup.db.
	Mode string `json:"mode" binding:"required" enums:"live,backup"`

	// MatchSemantics declares how keyword matching was evaluated.
	MatchSemantics string `json:"matchSemantics" binding:"required" enums:"literal_substring"`

	// BackupAsOf is the backup freshness timestamp when Mode is backup.
	BackupAsOf *time.Time `json:"backupAsOf,omitempty" format:"date-time"`

	// DegradedFrom records live when auto mode fell back to backup after a live search error or timeout.
	DegradedFrom string `json:"degradedFrom,omitempty" enums:"live"`

	// Items contains matching messages with canonical URIs.
	Items []MessageSearchItemResp `json:"items" binding:"required"`

	// Pagination reports continuation metadata for this Channel group.
	Pagination MessageSearchPaginationResp `json:"pagination" binding:"required"`
}

// UnsearchedChannelResp discloses a Channel that could not be searched and why.
type UnsearchedChannelResp struct {
	// ChannelID identifies the unsearched Morning Channel.
	ChannelID string `json:"channelID" binding:"required"`

	// Reason classifies why the Channel could not be searched.
	Reason string `json:"reason" binding:"required" enums:"offline_no_backup,source_unsupported_no_backup,remote_unsupported,source_error,timeout"`

	// Error carries an optional safe diagnostic summary.
	Error string `json:"error,omitempty"`
}

// MessageSearchCoverageResp explicitly reports live-searched, backup-searched, and unsearched Channels.
type MessageSearchCoverageResp struct {
	// LiveSearchedChannels lists Channels queried live via message.search.
	LiveSearchedChannels []string `json:"liveSearchedChannels" binding:"required"`

	// BackupSearchedChannels lists Channels queried from local backup.db.
	BackupSearchedChannels []string `json:"backupSearchedChannels" binding:"required"`

	// UnsearchedChannels discloses authorized Channels that could not be searched.
	UnsearchedChannels []UnsearchedChannelResp `json:"unsearchedChannels" binding:"required"`
}

// MessageSearchResp is the unified envelope for single-channel and federated message search.
type MessageSearchResp struct {
	// Groups holds matching results grouped by Channel.
	Groups []MessageSearchGroupResp `json:"groups" binding:"required"`

	// Coverage discloses searched Channels and blind spots.
	Coverage MessageSearchCoverageResp `json:"coverage" binding:"required"`
}

// NewMessageSearchResp projects an internal search result into the HTTP response envelope with canonical message URIs.
func NewMessageSearchResp(result model.MessageSearchResult) (MessageSearchResp, error) {
	groups := make([]MessageSearchGroupResp, 0, len(result.Groups))
	for _, g := range result.Groups {
		items := make([]MessageSearchItemResp, 0, len(g.Items))
		for _, m := range g.Items {
			baseItem, err := NewMessageResp(m)
			if err != nil {
				return MessageSearchResp{}, err
			}
			items = append(items, MessageSearchItemResp{
				URI:             uri.FormatMessageURI(string(m.ChannelID), m.SessionID, m.ID),
				ID:              baseItem.ID,
				ChannelID:       baseItem.ChannelID,
				SessionID:       baseItem.SessionID,
				SessionName:     baseItem.SessionName,
				SenderID:        baseItem.SenderID,
				SenderName:      baseItem.SenderName,
				IsSelf:          baseItem.IsSelf,
				IsMentionSelf:   baseItem.IsMentionSelf,
				Time:            baseItem.Time,
				Type:            baseItem.Type,
				Content:         baseItem.Content,
				ReplyTo:         baseItem.ReplyTo,
				Status:          baseItem.Status,
				SubsessionID:    baseItem.SubsessionID,
				Subsessions:     baseItem.Subsessions,
				SubmessageCount: baseItem.SubmessageCount,
				Submessages:     baseItem.Submessages,
				Media:           baseItem.Media,
				Mentions:        baseItem.Mentions,
				Payload:         baseItem.Payload,
			})
		}
		groups = append(groups, MessageSearchGroupResp{
			ChannelID:      string(g.ChannelID),
			Mode:           g.Mode,
			MatchSemantics: g.MatchSemantics,
			BackupAsOf:     g.BackupAsOf,
			DegradedFrom:   g.DegradedFrom,
			Items:          items,
			Pagination: MessageSearchPaginationResp{
				AfterCursor: g.Pagination.AfterCursor,
				HasMore:     g.Pagination.HasMore,
			},
		})
	}
	live := make([]string, 0, len(result.Coverage.LiveSearchedChannels))
	for _, id := range result.Coverage.LiveSearchedChannels {
		live = append(live, string(id))
	}
	backup := make([]string, 0, len(result.Coverage.BackupSearchedChannels))
	for _, id := range result.Coverage.BackupSearchedChannels {
		backup = append(backup, string(id))
	}
	unsearched := make([]UnsearchedChannelResp, 0, len(result.Coverage.UnsearchedChannels))
	for _, u := range result.Coverage.UnsearchedChannels {
		unsearched = append(unsearched, UnsearchedChannelResp{
			ChannelID: string(u.ChannelID),
			Reason:    u.Reason,
			Error:     u.Error,
		})
	}
	return MessageSearchResp{
		Groups: groups,
		Coverage: MessageSearchCoverageResp{
			LiveSearchedChannels:   live,
			BackupSearchedChannels: backup,
			UnsearchedChannels:     unsearched,
		},
	}, nil
}
