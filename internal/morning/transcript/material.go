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
	// Coverage reports whether the source read reached the requested boundary completely.
	Coverage *model.RangeCoverage `json:"coverage,omitempty"`
}

func appendLimitation(limitations []string, msg string) []string {
	if msg == "" || slices.Contains(limitations, msg) {
		return limitations
	}
	return append(limitations, msg)
}

func setTruncatedCoverage(result *Material) {
	cov := model.RangeCoverage{
		Complete: false,
		Reason:   "material_limit_reached",
	}
	for _, m := range result.Messages {
		if !m.Time.IsZero() {
			cov.ActualStart = m.Time.UTC().Format(time.RFC3339Nano)
			break
		}
	}
	result.Coverage = &cov
}

// window reads a complete time range or the requested recent count, preserving
// source order at equal timestamps. Limits reject excess rather than cover it.
func window(ctx context.Context, source Source, channel base.ChannelID, query model.MessageQuery, recent int, budget *RangeFetchBudget) (Material, error) {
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
	if budget == nil {
		budget = NewRangeFetchBudget(ctx, RangeFetchPolicy{})
	}
	if recent == 0 {
		return windowTimeRange(ctx, source, channel, query, start, end, budget)
	}
	return windowRecent(ctx, source, channel, query, start, end, recent, budget)
}

func windowTimeRange(
	ctx context.Context,
	source Source,
	channel base.ChannelID,
	query model.MessageQuery,
	start, end time.Time,
	budget *RangeFetchBudget,
) (Material, error) {
	result := Material{Messages: []model.MessageInput{}, Limitations: []string{}}
	fetched, err := FetchRange(ctx, func(callCtx context.Context, q model.MessageQuery) (model.MessagePage, error) {
		return source.ListMessages(callCtx, channel, q)
	}, RangeFetchOptions{
		Query:  query,
		Limit:  100,
		Budget: budget,
		ValidateMessage: func(m model.Message) error {
			if m.ChannelID != channel || m.SessionID != query.SessionID {
				return errors.ErrUpstream.New("Transcript source returned another session")
			}
			return nil
		},
		FilterMessage: func(m model.Message) bool {
			if !start.IsZero() && (m.Time.IsZero() || m.Time.Before(start)) {
				return false
			}
			if !end.IsZero() && !m.Time.IsZero() && !m.Time.Before(end) {
				return false
			}
			return true
		},
	})
	cov := fetched.Coverage
	result.FromBackup = fetched.FromBackup
	result.Coverage = &cov
	if result.FromBackup {
		result.Limitations = appendLimitation(result.Limitations, "Offline backup history completeness is unknown")
	}
	if err != nil {
		return result, err
	}
	if !cov.Complete && cov.Reason != "" && cov.Reason != "from_backup" {
		result.Limitations = appendLimitation(result.Limitations, "Message history coverage is incomplete ("+cov.Reason+")")
	}

	bytes := 0
	for _, message := range fetched.Messages {
		projected, limits, readErr := Read(ctx, source, message, message.FromBackup || fetched.FromBackup)
		if readErr != nil {
			if ctx.Err() != nil {
				return result, readErr
			}
			switch failure := errors.Describe(readErr); failure.Kind {
			case errors.NotFound, errors.Upstream, errors.UpstreamTimeout, errors.Unavailable, errors.ResourceExhausted:
				projected = model.MessageInput{ID: message.ID, ChannelID: channel, SessionID: message.SessionID, Time: message.Time, SubmessagesTruncated: true}
				limits = append(limits, failure.Message)
			default:
				return result, readErr
			}
		}
		for _, limit := range limits {
			result.Limitations = appendLimitation(result.Limitations, limit)
		}
		raw, mErr := json.Marshal(projected)
		if mErr != nil {
			return result, mErr
		}
		bytes += len(raw)
		if bytes > 4<<20 || len(result.Messages) >= 10000 {
			setTruncatedCoverage(&result)
			return result, errors.ErrResourceExhausted.New("Transcript exceeds the material budget; coverage is incomplete")
		}
		result.Messages = append(result.Messages, projected)
	}
	if result.FromBackup && len(result.Messages) == 0 {
		return result, errors.ErrUnavailable.New("No backed-up messages in the requested material")
	}
	return result, nil
}

func windowRecent(
	ctx context.Context,
	source Source,
	channel base.ChannelID,
	query model.MessageQuery,
	start, end time.Time,
	recent int,
	budget *RangeFetchBudget,
) (Material, error) {
	result := Material{Messages: []model.MessageInput{}, Limitations: []string{}}
	query.After = ""
	query.Before = "END"
	seen, cursors := map[string]bool{}, map[string]bool{}
	bytes := 0
	pagesFetched := 0
	consecutiveEmptyPages := 0
	incompleteReason := ""

	for pageNum := range defaultRangeMaxPages {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		if pagesFetched > 0 && budget.remainingFor(ctx) <= 0 {
			incompleteReason = "budget_exhausted"
			break
		}
		query.Limit = min(100, recent-len(result.Messages))
		page, stopReason, err := fetchPageWithRetry(ctx, budget, pagesFetched, func(callCtx context.Context) (model.MessagePage, error) {
			return source.ListMessages(callCtx, channel, query)
		})
		if err != nil {
			if stopReason != "" && pagesFetched > 0 && (stopReason != "upstream_error" || len(result.Messages) > 0) {
				incompleteReason = stopReason
				break
			}
			reason := stopReason
			if reason == "" {
				reason = "fetch_failed"
			}
			result.Coverage = &model.RangeCoverage{Complete: false, Reason: reason}
			return result, err
		}
		pagesFetched++
		if len(page.Items) > 0 {
			consecutiveEmptyPages = 0
		} else {
			consecutiveEmptyPages++
		}
		result.FromBackup = result.FromBackup || page.FromBackup
		if page.FromBackup {
			result.Limitations = appendLimitation(result.Limitations, "Offline backup history completeness is unknown")
		}
		items := slices.Clone(page.Items)
		slices.Reverse(items)
		for _, message := range items {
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
			projected, limits, readErr := Read(ctx, source, message, page.FromBackup)
			if readErr != nil {
				return result, readErr
			}
			for _, limit := range limits {
				result.Limitations = appendLimitation(result.Limitations, limit)
			}
			raw, mErr := json.Marshal(projected)
			if mErr != nil {
				return result, mErr
			}
			bytes += len(raw)
			if bytes > 4<<20 || len(result.Messages) >= 10000 {
				slices.Reverse(result.Messages)
				setTruncatedCoverage(&result)
				return result, errors.ErrResourceExhausted.New("Transcript exceeds the material budget; coverage is incomplete")
			}
			result.Messages = append(result.Messages, projected)
			if len(result.Messages) == recent {
				break
			}
		}
		if len(result.Messages) == recent || !page.Pagination.HasMoreBefore {
			break
		}
		next := page.Pagination.BeforeCursor
		if next == "" || cursors[next] || next == query.Before {
			incompleteReason = "pagination_stalled"
			break
		}
		emptyLimit := maxConsecutiveEmptyPagesInitial
		if len(result.Messages) > 0 {
			emptyLimit = maxConsecutiveEmptyPagesAfterData
		}
		if consecutiveEmptyPages >= emptyLimit {
			incompleteReason = "empty_page_limit"
			break
		}
		if pageNum == defaultRangeMaxPages-1 {
			incompleteReason = "max_pages_exceeded"
			break
		}
		cursors[next] = true
		query.Before = next
	}

	slices.Reverse(result.Messages)
	cov := model.RangeCoverage{Complete: true}
	if incompleteReason != "" {
		cov.Complete = false
		cov.Reason = incompleteReason
		result.Limitations = appendLimitation(result.Limitations, "Message history coverage is incomplete ("+incompleteReason+")")
	} else if result.FromBackup {
		cov.Complete = false
		cov.Reason = "from_backup"
	}
	if !cov.Complete {
		for _, m := range result.Messages {
			if !m.Time.IsZero() {
				cov.ActualStart = m.Time.UTC().Format(time.RFC3339Nano)
				break
			}
		}
	}
	result.Coverage = &cov
	if result.FromBackup && len(result.Messages) == 0 {
		return result, errors.ErrUnavailable.New("No backed-up messages in the requested material")
	}
	return result, nil
}
