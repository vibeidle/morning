package transcript

import (
	"context"
	"encoding/json/v2"
	stderrors "errors"
	"sync"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// EstimateSource supplies optional planning hints; counts never prove coverage.
type EstimateSource interface {
	DeclaresEstimate(context.Context, base.ChannelID) bool
	EstimateMessages(context.Context, base.ChannelID, model.MessageEstimateQuery) (model.MessageEstimate, bool, error)
}

// Window retains serial recent/short reads and uses declared source estimates only to partition long reads.
// It sends and compares time bounds at the same microsecond precision as source messages and progress.
func Window(ctx context.Context, source Source, channel base.ChannelID, query model.MessageQuery, recent int) (Material, error) {
	sharedBudget := NewRangeFetchBudget(ctx, RangeFetchPolicy{})
	for _, bound := range []*string{&query.Start, &query.End} {
		if at, err := time.Parse(time.RFC3339Nano, *bound); err == nil {
			*bound = sqltype.NormalizeTime(at).Format(time.RFC3339Nano)
		}
	}
	estimator, ok := source.(EstimateSource)
	start, startErr := time.Parse(time.RFC3339Nano, query.Start)
	end, endErr := time.Parse(time.RFC3339Nano, query.End)
	if !ok || recent != 0 || startErr != nil || endErr != nil || end.Sub(start) <= 24*time.Hour || !estimator.DeclaresEstimate(ctx, channel) {
		return window(ctx, source, channel, query, recent, sharedBudget)
	}
	g := estimateGranularity(start, end)
	estimate, declared, err := estimator.EstimateMessages(ctx, channel, model.MessageEstimateQuery{SessionID: query.SessionID, SubsessionID: query.SubsessionID, Start: query.Start, End: query.End, G: g})
	if ctx.Err() != nil {
		return Material{}, context.Cause(ctx)
	}
	if err != nil && (errors.Describe(err).Kind == errors.PermissionDenied || errors.Describe(err).Kind == errors.Unauthenticated) {
		return Material{}, err
	}
	if err != nil || !declared || estimate.Start.After(start) || estimate.End.Before(end) {
		result, err := window(ctx, source, channel, query, recent, sharedBudget)
		result.PlanningLimitations = []string{"The source did not provide complete partition estimates; reading sequentially"}
		return result, err
	}
	cuts := []time.Time{start}
	tokens := int64(0)
	last := start
	for _, bucket := range estimate.Items {
		if !bucket.Start.Before(bucket.End) || bucket.Start.Before(last) {
			result, err := window(ctx, source, channel, query, recent, sharedBudget)
			result.PlanningLimitations = []string{"Source estimate buckets are incomplete or unordered; reading sequentially"}
			return result, err
		}
		last = bucket.End
		if !bucket.End.After(start) || !bucket.Start.Before(end) {
			continue
		}
		amount := bucket.TextBytes / 2
		if bucket.Tokens != nil {
			amount = *bucket.Tokens
		}
		cut := sqltype.NormalizeTime(bucket.Start)
		if tokens >= 4*24000 && cut.After(cuts[len(cuts)-1]) && len(cuts) < 10 {
			cuts = append(cuts, cut)
			tokens = 0
		}
		tokens += max(amount, 0)
	}
	cuts = append(cuts, end)
	if len(cuts) == 2 {
		return window(ctx, source, channel, query, recent, sharedBudget)
	}
	results := make([]Material, len(cuts)-1)
	failures := make([]error, len(results))
	var work sync.WaitGroup
	for i := range results {
		work.Go(func() {
			q := query
			q.Start = cuts[i].Format(time.RFC3339Nano)
			q.End = cuts[i+1].Format(time.RFC3339Nano)
			results[i], failures[i] = window(ctx, source, channel, q, 0, sharedBudget)
		})
	}
	work.Wait()
	out := Material{Messages: []model.MessageInput{}, Limitations: []string{}}
	bytes := 0
	cov := model.RangeCoverage{Complete: true}
	anySucceeded := false
	var firstDegradableErr error
	for i, result := range results {
		out.FromBackup = out.FromBackup || result.FromBackup
		for _, limit := range result.Limitations {
			out.Limitations = appendLimitation(out.Limitations, limit)
		}
		if failures[i] != nil && !isDegradablePartitionError(ctx, failures[i], result.Coverage) {
			if result.Coverage != nil && result.Coverage.Reason == "material_limit_reached" {
				for _, msg := range result.Messages {
					raw, err := json.Marshal(msg)
					if err != nil {
						return out, err
					}
					bytes += len(raw)
					if bytes > 4<<20 || len(out.Messages) >= 10000 {
						break
					}
					out.Messages = append(out.Messages, msg)
				}
				setTruncatedCoverage(&out)
				return out, failures[i]
			}
			cov.Complete = false
			out.Coverage = &cov
			return out, failures[i]
		}
		if failures[i] != nil {
			cov.Complete = false
			reason := ""
			if result.Coverage != nil {
				reason = result.Coverage.Reason
			}
			if reason == "" {
				_, reason = ClassifyRangeFetchError(failures[i])
			}
			if reason == "" {
				reason = "budget_exhausted"
			}
			if cov.Reason == "" {
				cov.Reason = reason
			}
			out.Limitations = appendLimitation(out.Limitations, "Message history coverage is incomplete ("+reason+")")
			if firstDegradableErr == nil {
				firstDegradableErr = failures[i]
			}
		} else {
			anySucceeded = true
			if result.Coverage != nil && !result.Coverage.Complete {
				cov.Complete = false
				if cov.Reason == "" {
					cov.Reason = result.Coverage.Reason
				}
			}
		}
		for _, msg := range result.Messages {
			raw, err := json.Marshal(msg)
			if err != nil {
				return out, err
			}
			bytes += len(raw)
			if bytes > 4<<20 || len(out.Messages) >= 10000 {
				setTruncatedCoverage(&out)
				return out, errors.ErrResourceExhausted.New("Transcript exceeds the material budget; coverage is incomplete")
			}
			out.Messages = append(out.Messages, msg)
		}
	}
	if out.FromBackup {
		cov.Complete = false
		if cov.Reason == "" {
			cov.Reason = "from_backup"
		}
	}
	if !cov.Complete {
		for _, m := range out.Messages {
			if !m.Time.IsZero() {
				cov.ActualStart = m.Time.UTC().Format(time.RFC3339Nano)
				break
			}
		}
	}
	out.Coverage = &cov
	if !anySucceeded && len(out.Messages) == 0 && firstDegradableErr != nil {
		return out, firstDegradableErr
	}
	return out, nil
}

func isDegradablePartitionError(ctx context.Context, err error, cov *model.RangeCoverage) bool {
	if err == nil || ctx.Err() != nil {
		return false
	}
	action, reason := ClassifyRangeFetchError(err)
	if reason == "upstream_error" && (cov == nil || cov.Reason == "") {
		return false
	}
	if action == RangeErrorConflict || action == RangeErrorNonRetryable || action == RangeErrorRetryable {
		return true
	}
	return stderrors.Is(err, context.DeadlineExceeded) || errors.Is(err, errors.ErrUpstreamTimeout)
}

func estimateGranularity(start, end time.Time) string {
	if end.Sub(start) <= 31*24*time.Hour {
		return "hour"
	}
	return "day"
}
