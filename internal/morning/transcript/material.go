package transcript

import (
	"context"
	"encoding/json/v2"
	"slices"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// Source reads the source's own timeline; it does not index or persist messages.
type Source interface {
	Reader
	ListMessages(context.Context, base.ChannelID, model.MessageQuery) (model.MessagePage, error)
}

// Material describes only the source read, not a derived result or claim.
type Material struct {
	// Messages retain source identities and ordered readable parts.
	Messages []model.MessageInput `json:"messages"`
	// Limitations record incomplete source or attachment coverage.
	Limitations []string `json:"limitations"`
	// PlanningLimitations describe optional estimate fallback, not unread source material.
	PlanningLimitations []string `json:"planningLimitations,omitempty"`
	// FromBackup identifies offline material with unknown completeness.
	FromBackup bool `json:"fromBackup"`
}

// Window reads a complete time range or the requested recent count, preserving
// source order at equal timestamps. Limits reject excess rather than cover it.
func window(ctx context.Context, source Source, channel base.ChannelID, query model.MessageQuery, recent int) (Material, error) {
	result := Material{Messages: []model.MessageInput{}, Limitations: []string{}}
	start, end := time.Time{}, time.Time{}
	var err error
	if query.Start != "" {
		start, err = time.Parse(time.RFC3339Nano, query.Start)
		if err != nil {
			return result, errors.ErrInvalidArgument.New("Invalid transcript start")
		}
	}
	if query.End != "" {
		end, err = time.Parse(time.RFC3339Nano, query.End)
		if err != nil {
			return result, errors.ErrInvalidArgument.New("Invalid transcript end")
		}
	}
	if recent > 0 && !start.IsZero() {
		return result, errors.ErrInvalidArgument.New("recent cannot be combined with start/end; use limit with start/end or recent alone")
	}
	if recent < 0 || recent > 10000 || recent == 0 && (start.IsZero() || end.IsZero() || !start.Before(end)) {
		return result, errors.ErrInvalidArgument.New("Provide a half-open window or a recent count up to 10000")
	}
	if recent > 0 {
		query.Before = "END"
	}
	query.Limit = 100
	seen, cursors := map[string]bool{}, map[string]bool{}
	bytes := 0
	for {
		if recent > 0 {
			query.Limit = min(100, recent-len(result.Messages))
		}
		page, err := source.ListMessages(ctx, channel, query)
		if err != nil {
			return result, err
		}
		result.FromBackup = result.FromBackup || page.FromBackup
		if page.FromBackup && !slices.Contains(result.Limitations, "Offline backup history completeness is unknown") {
			result.Limitations = append(result.Limitations, "Offline backup history completeness is unknown")
		}
		if recent > 0 {
			slices.Reverse(page.Items)
		}
		for _, message := range page.Items {
			if message.ChannelID != channel || message.SessionID != query.SessionID {
				return result, errors.ErrUpstream.New("Transcript source returned another session")
			}
			if seen[message.ID] {
				continue
			}
			seen[message.ID] = true
			if !start.IsZero() && (message.Time.IsZero() || message.Time.Before(start)) || !end.IsZero() && !message.Time.IsZero() && !message.Time.Before(end) {
				continue
			}
			projected, limits, err := Read(ctx, source, message, page.FromBackup)
			if err != nil {
				if recent > 0 || ctx.Err() != nil {
					return result, err
				}
				switch failure := errors.Describe(err); failure.Kind {
				case errors.NotFound, errors.Upstream, errors.UpstreamTimeout, errors.Unavailable, errors.ResourceExhausted:
					projected = model.MessageInput{ID: message.ID, ChannelID: channel, SessionID: message.SessionID, Time: message.Time, SubmessagesTruncated: true}
					limits = append(limits, failure.Message)
				default:
					return result, err
				}
			}
			for _, limit := range limits {
				if !slices.Contains(result.Limitations, limit) {
					result.Limitations = append(result.Limitations, limit)
				}
			}
			raw, err := json.Marshal(projected)
			if err != nil {
				return result, err
			}
			bytes += len(raw)
			if bytes > 4<<20 || len(result.Messages) >= 10000 {
				return result, errors.ErrResourceExhausted.New("Transcript exceeds the material budget; coverage is incomplete")
			}
			result.Messages = append(result.Messages, projected)
			if recent > 0 && len(result.Messages) == recent {
				break
			}
		}
		more, next := page.Pagination.HasMoreAfter, page.Pagination.AfterCursor
		if recent > 0 {
			more, next = page.Pagination.HasMoreBefore, page.Pagination.BeforeCursor
		}
		if recent > 0 && len(result.Messages) == recent || !more {
			break
		}
		if len(page.Items) == 0 || next == "" || cursors[next] || next == query.After || next == query.Before {
			return result, errors.ErrUpstream.New("Transcript pagination did not advance")
		}
		cursors[next] = true
		if recent > 0 {
			query.Before = next
		} else {
			query.After = next
		}
	}
	if recent > 0 {
		slices.Reverse(result.Messages)
	}
	if result.FromBackup && len(result.Messages) == 0 {
		return result, errors.ErrUnavailable.New("No backed-up messages in the requested material")
	}
	return result, nil
}
