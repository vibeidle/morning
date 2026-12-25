package channelclient

import (
	"context"
	"encoding/json/jsontext"
	"strings"
	"time"
	"unicode/utf8"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// SubmessageResp is an inline forwarded node or an on-demand content block.
type SubmessageResp struct {
	ID              string           `json:"id,omitempty"`
	Position        int              `json:"position"`
	Step            string           `json:"step,omitempty"`
	SenderID        string           `json:"senderID,omitempty"`
	SenderName      string           `json:"senderName,omitempty"`
	Time            time.Time        `json:"time,omitzero"`
	Type            string           `json:"type"`
	Status          string           `json:"status,omitempty"`
	Content         string           `json:"content"`
	Media           []base.Media     `json:"media,omitempty"`
	Mentions        []base.Mention   `json:"mentions,omitempty"`
	Data            jsontext.Value   `json:"data,omitzero"`
	Payload         jsontext.Value   `json:"payload,omitzero"`
	Truncated       bool             `json:"truncated,omitzero"`
	SubmessageCount int              `json:"submessageCount,omitzero"`
	Submessages     []SubmessageResp `json:"submessages,omitempty"`
}

// SubmessagePage preserves source positions and cursors without projecting them into message storage.
type SubmessagePage struct {
	Items      []SubmessageResp `json:"items"`
	Pagination base.Pagination  `json:"pagination"`
	Total      *int64           `json:"total,omitempty"`
}

const (
	// MaxSubsessions limits direct subsessions inlined in an anchor message.
	MaxSubsessions = 64
	// MaxSubsessionNameBytes is the UTF-8 byte limit for subsession names.
	MaxSubsessionNameBytes = 256
)

// ValidateSubsessions checks anchor array limits, uniqueness, fields, and direct self-cycles.
// The server validates cross-owner and multilevel cycles using the stored subsession graph.
func ValidateSubsessions(items []SubsessionSummary, messageSubsessionID string) error {
	if len(items) > MaxSubsessions {
		return subsessionGraphError{errors.ErrUpstream.Newf("Channel returned %d subsession summaries.", len(items))}
	}
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		if !base.ValidKey(item.ID) || seen[item.ID] || item.ReplyCount < 0 {
			return subsessionGraphError{errors.ErrUpstream.New("Channel returned an invalid subsession summary identity or count.")}
		}
		if len(item.Name) > MaxSubsessionNameBytes || !utf8.ValidString(item.Name) || strings.ContainsRune(item.Name, 0) {
			return subsessionGraphError{errors.ErrUpstream.New("Channel returned an invalid subsession name.")}
		}
		if base.ValidateTime(&item.LastReplyTime) != nil || base.ValidateTime(&item.CreatedAt) != nil {
			return subsessionGraphError{errors.ErrUpstream.New("Channel returned an invalid subsession time.")}
		}
		if messageSubsessionID != "" && item.ID == messageSubsessionID {
			return subsessionGraphError{errors.ErrUpstream.New("Channel returned a cyclic subsession graph.")}
		}
		seen[item.ID] = true
	}
	return nil
}

// ListSubmessages reads stably ordered on-demand content blocks.
func (c *Client) ListSubmessages(ctx context.Context, sessionID, messageID, after, before string, limit int) (SubmessagePage, error) {
	if !base.ValidKey(sessionID) || !base.ValidKey(messageID) || !validPageBounds(after, before) {
		return SubmessagePage{}, errors.ErrInvalidArgument
	}
	limit, err := normalizeLimit(limit)
	if err != nil {
		return SubmessagePage{}, err
	}
	result, err := c.callPage[SubmessagePage](ctx, ToolSubmessageList, struct {
		SessionID string `json:"sessionID"`
		MessageID string `json:"messageID"`
		After     string `json:"after,omitempty"`
		Before    string `json:"before,omitempty"`
		Limit     int    `json:"limit"`
	}{sessionID, messageID, after, before, limit})
	if err == nil {
		if err := validatePage(result.Pagination, result.Total, len(result.Items), limit, after, before, currentDirection(result.Pagination, after, before, true)); err != nil {
			return result, err
		}
		for i, item := range result.Items {
			if !base.ValidKey(item.ID) || item.Position < 0 || i > 0 && item.Position <= result.Items[i-1].Position {
				return result, errors.ErrUpstream.New("Channel returned invalid submessage positions or IDs.")
			}
			if err := validateRecordSize(item); err != nil {
				return result, err
			}
		}
	}
	return result, err
}

// GetSubsession reads a source subsession without writing local storage.
func (c *Client) GetSubsession(ctx context.Context, sessionID, subsessionID string) (SubsessionResp, error) {
	if !base.ValidKey(sessionID) || !base.ValidKey(subsessionID) {
		return SubsessionResp{}, errors.ErrInvalidArgument
	}
	result, err := c.standard[SubsessionResp](ctx, ToolSubsessionGet, map[string]string{"sessionID": sessionID, "subsessionID": subsessionID})
	if err == nil && (result.ID != subsessionID || result.SessionID != sessionID || !base.ValidKey(result.AnchorMessageID) || result.ReplyCount < 0) {
		err = errors.ErrUpstream.New("Channel returned an invalid subsession.")
	}
	if err == nil {
		err = validateRecordSize(result)
	}
	return result, err
}

// subsessionGraphError attaches safe data to source graph violations; the category remains ErrUpstream.
type subsessionGraphError struct{ err error }

func (e subsessionGraphError) Error() string { return e.err.Error() }
func (e subsessionGraphError) Unwrap() error { return e.err }
func (e subsessionGraphError) Data() map[string]any {
	return map[string]any{"reason": "invalid_subsession_graph"}
}
