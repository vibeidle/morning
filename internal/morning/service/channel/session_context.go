package channel

import (
	"context"
	"time"

	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// SessionContextMessages locates the anchor in source order, preserving subsequent messages with the same timestamp.
func (s *Service) SessionContextMessages(ctx context.Context, channelID base.ChannelID, request model.MessageQuery, after string) ([]model.Message, error) {
	if after == "" {
		page, err := s.ListMessages(ctx, channelID, request)
		return page.Items, err
	}
	anchor, err := s.GetMessage(ctx, channelID, request.SessionID, after)
	if err != nil {
		return nil, err
	}
	if anchor.Time.IsZero() {
		return nil, errors.ErrInvalidArgument.New("Message time is unknown; the context cannot continue after it.")
	}
	request.Start = anchor.Time.UTC().Format(time.RFC3339Nano)
	limit := request.Limit
	items := make([]model.Message, 0, limit)
	found := false
	cursors := make(map[string]bool)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		page, err := s.ListMessages(ctx, channelID, request)
		if err != nil {
			return nil, err
		}
		next := page.Pagination.AfterCursor
		if page.Pagination.HasMoreAfter && (len(page.Items) == 0 || next == "" || cursors[next]) {
			return nil, channelclient.InvalidPagination(errors.ErrUpstream.New("Message cursor did not advance"))
		}
		for _, message := range page.Items {
			if !found {
				found = message.ID == after
				continue
			}
			items = append(items, message)
			if len(items) == limit {
				break
			}
		}
		fit := model.MessagePageFit(items)
		if len(items) == limit || fit < len(items) || !page.Pagination.HasMoreAfter {
			if !found {
				return nil, errors.ErrNotFound.New("Message anchor is no longer in the session timeline")
			}
			return items[:fit], nil
		}
		cursors[next] = true
		request.After = next
		request.Limit = limit - len(items)
	}
}
