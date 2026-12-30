package transcript

import (
	"context"
	stderrors "errors"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/vibeidle/morning/internal/base/channelclient"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

const (
	// DefaultRangeFetchBudget is the total fetch-and-retry time budget for one range fetch (or multi-session map).
	DefaultRangeFetchBudget = 180 * time.Second
	// DefaultRangeFetchHeadroom reserves time before ctx deadline so callers can return partial results + coverage.
	DefaultRangeFetchHeadroom         = 5 * time.Second
	defaultRangeMaxPages              = 200
	maxConsecutiveEmptyPagesAfterData = 8
	maxConsecutiveEmptyPagesInitial   = 16
)

var defaultRangeRetryBackoffs = []time.Duration{
	500 * time.Millisecond,
	1 * time.Second,
	2 * time.Second,
}

// RangeFetchPolicy customizes total retry budget, headroom, backoff schedule, and clock/sleep hooks for testing.
type RangeFetchPolicy struct {
	MaxBudget time.Duration
	Headroom  time.Duration
	Backoffs  []time.Duration
	Now       func() time.Time
	Sleep     func(ctx context.Context, d time.Duration) error
}

type rangeFetchPolicyKey struct{}

// WithRangeFetchPolicy attaches a custom RangeFetchPolicy to ctx (primarily for deterministic testing).
func WithRangeFetchPolicy(ctx context.Context, policy RangeFetchPolicy) context.Context {
	return context.WithValue(ctx, rangeFetchPolicyKey{}, policy)
}

// RangeFetchPolicyFrom returns the RangeFetchPolicy attached to ctx, if any.
func RangeFetchPolicyFrom(ctx context.Context) (RangeFetchPolicy, bool) {
	v, ok := ctx.Value(rangeFetchPolicyKey{}).(RangeFetchPolicy)
	return v, ok
}

// RangeFetchBudget tracks a shared active fetch-and-retry stopwatch across pages or multiple sessions in one logical call.
type RangeFetchBudget struct {
	mu               sync.Mutex
	policy           RangeFetchPolicy
	active           int
	activeSince      time.Time
	used             time.Duration
	ctxDeadline      time.Time
	hasCtxDeadline   bool
	explicitHeadroom bool
	useRealCtxCap    bool
}

// NewRangeFetchBudget constructs a fetch-and-retry budget bounded by MaxBudget and ctx deadline headroom.
func NewRangeFetchBudget(ctx context.Context, policy RangeFetchPolicy) *RangeFetchBudget {
	if ctxPolicy, ok := RangeFetchPolicyFrom(ctx); ok {
		if policy.MaxBudget <= 0 {
			policy.MaxBudget = ctxPolicy.MaxBudget
		}
		if policy.Headroom <= 0 {
			policy.Headroom = ctxPolicy.Headroom
		}
		if len(policy.Backoffs) == 0 {
			policy.Backoffs = ctxPolicy.Backoffs
		}
		if policy.Now == nil {
			policy.Now = ctxPolicy.Now
		}
		if policy.Sleep == nil {
			policy.Sleep = ctxPolicy.Sleep
		}
	}
	customClock := policy.Now != nil
	nowFn := policy.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	sleepFn := policy.Sleep
	if sleepFn == nil {
		sleepFn = sleepContext
	}
	maxBudget := policy.MaxBudget
	if maxBudget <= 0 {
		maxBudget = DefaultRangeFetchBudget
	}
	explicitHeadroom := policy.Headroom > 0
	headroom := policy.Headroom
	if headroom <= 0 {
		headroom = DefaultRangeFetchHeadroom
	}
	backoffs := policy.Backoffs
	if len(backoffs) == 0 {
		backoffs = defaultRangeRetryBackoffs
	}
	resolved := RangeFetchPolicy{
		MaxBudget: maxBudget,
		Headroom:  headroom,
		Backoffs:  backoffs,
		Now:       nowFn,
		Sleep:     sleepFn,
	}
	ctxDeadline, hasCtxDeadline := ctx.Deadline()
	return &RangeFetchBudget{
		policy:           resolved,
		ctxDeadline:      ctxDeadline,
		hasCtxDeadline:   hasCtxDeadline,
		explicitHeadroom: explicitHeadroom,
		useRealCtxCap:    !customClock,
	}
}

// BeginActivity starts or joins an active fetch-or-backoff interval on the shared stopwatch.
func (b *RangeFetchBudget) BeginActivity() {
	if b == nil {
		return
	}
	b.mu.Lock()
	if b.active == 0 {
		b.activeSince = b.policy.Now()
	}
	b.active++
	b.mu.Unlock()
}

// EndActivity settles elapsed active wall time and leaves an active fetch-or-backoff interval.
func (b *RangeFetchBudget) EndActivity() {
	if b == nil {
		return
	}
	b.mu.Lock()
	if b.active > 0 {
		now := b.policy.Now()
		if now.After(b.activeSince) {
			b.used += now.Sub(b.activeSince)
			b.activeSince = now
		}
		b.active--
	}
	b.mu.Unlock()
}

// Remaining returns the remaining budget duration (clamped at 0).
func (b *RangeFetchBudget) Remaining() time.Duration {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.remainingLocked(b.policy.Now(), time.Time{}, false)
}

// Used returns the cumulative active duration consumed by message fetches and retry backoff sleeps.
func (b *RangeFetchBudget) Used() time.Duration {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.consumedLocked(b.policy.Now())
}

func (b *RangeFetchBudget) consumedLocked(now time.Time) time.Duration {
	consumed := b.used
	if b.active > 0 && now.After(b.activeSince) {
		consumed += now.Sub(b.activeSince)
	}
	return consumed
}

func (b *RangeFetchBudget) remainingFor(ctx context.Context) time.Duration {
	if b == nil {
		return 0
	}
	deadline, hasDeadline := ctx.Deadline()
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.remainingLocked(b.policy.Now(), deadline, hasDeadline)
}

func (b *RangeFetchBudget) remainingLocked(now time.Time, callDeadline time.Time, hasCallDeadline bool) time.Duration {
	rem := max(b.policy.MaxBudget-b.consumedLocked(now), 0)
	if b.hasCtxDeadline {
		rem = min(rem, b.ctxAvailable(now, b.ctxDeadline))
	}
	if hasCallDeadline {
		rem = min(rem, b.ctxAvailable(now, callDeadline))
	}
	return max(rem, 0)
}

func (b *RangeFetchBudget) ctxAvailable(now, deadline time.Time) time.Duration {
	var remaining time.Duration
	if b.useRealCtxCap {
		remaining = deadline.Sub(now)
	} else {
		remaining = time.Until(deadline)
	}
	hr := b.policy.Headroom
	if !b.explicitHeadroom && remaining > 0 && remaining <= hr {
		hr = remaining / 4
	}
	return max(remaining-hr, 0)
}

func (b *RangeFetchBudget) backoff(attempt int) time.Duration {
	if len(b.policy.Backoffs) == 0 {
		return 0
	}
	if attempt < 0 {
		attempt = 0
	}
	if attempt >= len(b.policy.Backoffs) {
		return b.policy.Backoffs[len(b.policy.Backoffs)-1]
	}
	return b.policy.Backoffs[attempt]
}

func (b *RangeFetchBudget) callContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if b == nil || !b.useRealCtxCap {
		return ctx, func() {}
	}
	deadline, hasDeadline := ctx.Deadline()
	b.mu.Lock()
	now := b.policy.Now()
	rem := b.remainingLocked(now, deadline, hasDeadline)
	b.mu.Unlock()
	return context.WithDeadline(ctx, now.Add(rem))
}

func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// RangeErrorAction categorizes a channel ListMessages error for range fetch retry and degradation handling.
type RangeErrorAction int

const (
	RangeErrorFatal RangeErrorAction = iota
	RangeErrorRetryable
	RangeErrorNonRetryable
	RangeErrorConflict
)

// ClassifyRangeFetchError distinguishes retryable transient unavailability from non-retryable account/offline/conflict errors.
func ClassifyRangeFetchError(err error) (RangeErrorAction, string) {
	if err == nil {
		return RangeErrorFatal, ""
	}
	if errors.Is(err, errors.ErrConflict) {
		return RangeErrorConflict, "source_conflict"
	}
	if errors.Is(err, model.ErrChannelOffline) || errors.Is(err, channelclient.ErrChannelOffline) {
		return RangeErrorNonRetryable, "channel_offline"
	}
	if desc := errors.Describe(err); desc != nil {
		switch desc.Code {
		case "channel.offline":
			return RangeErrorNonRetryable, "channel_offline"
		case "channel.action_required":
			return RangeErrorNonRetryable, "action_required"
		}
	}
	if data := remoteErrorData(err); data != nil {
		if reason, ok := data["reason"].(string); ok {
			switch reason {
			case "action_required":
				return RangeErrorNonRetryable, "action_required"
			case "channel_offline", "offline":
				return RangeErrorNonRetryable, "channel_offline"
			}
		}
	}
	if errors.Is(err, errors.ErrUnavailable) {
		if d, ok := RetryAfterDuration(err); ok && d > 0 {
			return RangeErrorRetryable, "rate_limited"
		}
		return RangeErrorRetryable, "source_unavailable"
	}
	if errors.Is(err, errors.ErrResourceExhausted) {
		if d, ok := RetryAfterDuration(err); ok && d > 0 {
			return RangeErrorRetryable, "rate_limited"
		}
		return RangeErrorFatal, "resource_exhausted"
	}
	if desc := errors.Describe(err); desc != nil {
		if desc.Kind == errors.Upstream || desc.Kind == errors.UpstreamTimeout {
			return RangeErrorNonRetryable, "upstream_error"
		}
	}
	return RangeErrorFatal, ""
}

// RetryAfterDuration extracts retryAfterSeconds from a RemoteError or data-carrying error, if present and positive.
func RetryAfterDuration(err error) (time.Duration, bool) {
	data := remoteErrorData(err)
	if data == nil {
		return 0, false
	}
	raw, ok := data["retryAfterSeconds"]
	if !ok {
		return 0, false
	}
	switch v := raw.(type) {
	case int64:
		if v > 0 {
			return time.Duration(v) * time.Second, true
		}
	case int:
		if v > 0 {
			return time.Duration(v) * time.Second, true
		}
	case float64:
		if !math.IsNaN(v) && !math.IsInf(v, 0) && v > 0 {
			return time.Duration(math.Ceil(v)) * time.Second, true
		}
	}
	return 0, false
}

func remoteErrorData(err error) map[string]any {
	type dataCarrier interface {
		error
		Data() map[string]any
	}
	if carrier, ok := errors.AsType[dataCarrier](err); ok {
		return carrier.Data()
	}
	return nil
}

// CompareMessageTimeOnly compares two messages solely by timestamp so slices.SortStableFunc preserves source order for equal timestamps.
func CompareMessageTimeOnly(a, b model.Message) int {
	if a.Time.Equal(b.Time) {
		return 0
	}
	if a.Time.Before(b.Time) {
		return -1
	}
	return 1
}

// RangeFetchOptions configures backward pagination, boundary filtering, and retry budgeting for FetchRange.
type RangeFetchOptions struct {
	Query           model.MessageQuery
	Limit           int
	MaxPages        int
	Budget          *RangeFetchBudget
	Policy          RangeFetchPolicy
	ValidateMessage func(model.Message) error
	FilterMessage   func(model.Message) bool
}

// RangeFetchResult holds chronologically ordered deduplicated messages and explicit coverage metadata.
type RangeFetchResult struct {
	Messages     []model.Message
	FromBackup   bool
	Coverage     model.RangeCoverage
	PagesFetched int
}

// FetchRange pages backward from Before:"END" using BeforeCursor, prepending pages to keep same-second
// source order, continuing across bounded empty pages with advancing cursors, retrying transient ErrUnavailable
// within a shared time budget, and preserving partial results on ErrConflict, mid-pagination ErrUpstream,
// consecutive empty-page limits, or budget exhaustion.
func FetchRange(
	ctx context.Context,
	listFn func(context.Context, model.MessageQuery) (model.MessagePage, error),
	opts RangeFetchOptions,
) (RangeFetchResult, error) {
	budget := opts.Budget
	if budget == nil {
		budget = NewRangeFetchBudget(ctx, opts.Policy)
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = opts.Query.Limit
	}
	if limit <= 0 {
		limit = 500
	}
	maxPages := opts.MaxPages
	if maxPages <= 0 {
		maxPages = defaultRangeMaxPages
	}

	cursor := "END"
	seenCursors := map[string]bool{}
	seenIDs := map[string]bool{}
	var pages [][]model.Message
	pagesFetched := 0
	consecutiveEmptyPages := 0
	fromBackup := false
	incompleteReason := ""

	for pageNum := range maxPages {
		if err := ctx.Err(); err != nil {
			return RangeFetchResult{}, err
		}
		if pagesFetched > 0 && budget.remainingFor(ctx) <= 0 {
			incompleteReason = "budget_exhausted"
			break
		}
		q := opts.Query
		q.After = ""
		q.Before = cursor
		q.Limit = limit

		page, stopReason, err := fetchPageWithRetry(ctx, budget, pagesFetched, func(callCtx context.Context) (model.MessagePage, error) {
			return listFn(callCtx, q)
		})
		if err != nil {
			if stopReason != "" {
				if pagesFetched > 0 && (stopReason != "upstream_error" || len(pages) > 0) {
					incompleteReason = stopReason
					break
				}
				return RangeFetchResult{
					FromBackup:   fromBackup,
					Coverage:     model.RangeCoverage{Complete: false, Reason: stopReason, FromBackup: fromBackup},
					PagesFetched: pagesFetched,
				}, err
			}
			return RangeFetchResult{
				FromBackup:   fromBackup,
				Coverage:     model.RangeCoverage{Complete: false, Reason: "fetch_failed", FromBackup: fromBackup},
				PagesFetched: pagesFetched,
			}, err
		}

		pagesFetched++
		if page.FromBackup {
			fromBackup = true
		}

		if len(page.Items) > 0 {
			consecutiveEmptyPages = 0
			kept := make([]model.Message, 0, len(page.Items))
			for _, m := range page.Items {
				if opts.ValidateMessage != nil {
					if vErr := opts.ValidateMessage(m); vErr != nil {
						return RangeFetchResult{}, vErr
					}
				}
				if m.ID != "" {
					if seenIDs[m.ID] {
						continue
					}
					seenIDs[m.ID] = true
				}
				if opts.FilterMessage != nil && !opts.FilterMessage(m) {
					continue
				}
				if page.FromBackup {
					m.FromBackup = true
				}
				kept = append(kept, m)
			}
			if len(kept) > 0 {
				pages = append(pages, kept)
			}
		} else {
			consecutiveEmptyPages++
		}

		if !page.Pagination.HasMoreBefore {
			break
		}
		next := page.Pagination.BeforeCursor
		if next == "" || next == cursor || seenCursors[next] {
			incompleteReason = "pagination_stalled"
			break
		}
		emptyLimit := maxConsecutiveEmptyPagesInitial
		if len(pages) > 0 {
			emptyLimit = maxConsecutiveEmptyPagesAfterData
		}
		if consecutiveEmptyPages >= emptyLimit {
			incompleteReason = "empty_page_limit"
			break
		}
		if pageNum == maxPages-1 {
			incompleteReason = "max_pages_exceeded"
			break
		}
		seenCursors[next] = true
		cursor = next
	}

	total := 0
	for _, p := range pages {
		total += len(p)
	}
	allMsgs := make([]model.Message, 0, total)
	for _, page := range slices.Backward(pages) {
		allMsgs = append(allMsgs, page...)
	}
	slices.SortStableFunc(allMsgs, CompareMessageTimeOnly)

	cov := model.RangeCoverage{Complete: true, FromBackup: fromBackup}
	if incompleteReason != "" {
		cov.Complete = false
		cov.Reason = incompleteReason
	} else if fromBackup {
		cov.Complete = false
		cov.Reason = "from_backup"
	}
	if !cov.Complete {
		for _, m := range allMsgs {
			if !m.Time.IsZero() {
				cov.ActualStart = m.Time.UTC().Format(time.RFC3339Nano)
				break
			}
		}
	}

	return RangeFetchResult{
		Messages:     allMsgs,
		FromBackup:   fromBackup,
		Coverage:     cov,
		PagesFetched: pagesFetched,
	}, nil
}

func fetchPageWithRetry(
	ctx context.Context,
	budget *RangeFetchBudget,
	pagesFetched int,
	fetch func(context.Context) (model.MessagePage, error),
) (model.MessagePage, string, error) {
	attempt := 0
	for {
		if err := ctx.Err(); err != nil {
			return model.MessagePage{}, "", err
		}
		callCtx, cancel := budget.callContext(ctx)
		page, err := func() (model.MessagePage, error) {
			budget.BeginActivity()
			defer budget.EndActivity()
			return fetch(callCtx)
		}()
		callExpired := callCtx.Err() != nil && ctx.Err() == nil
		cancel()
		if err == nil {
			return page, "", nil
		}
		if ctx.Err() != nil {
			return model.MessagePage{}, "", ctx.Err()
		}
		if callExpired && (stderrors.Is(err, context.DeadlineExceeded) || errors.Is(err, errors.ErrUpstreamTimeout) || errors.Is(err, errors.ErrUnavailable)) {
			return model.MessagePage{}, "budget_exhausted", err
		}
		if budget.remainingFor(ctx) <= 0 && (errors.Is(err, errors.ErrUpstreamTimeout) || stderrors.Is(err, context.DeadlineExceeded)) {
			return model.MessagePage{}, "budget_exhausted", err
		}

		action, reason := ClassifyRangeFetchError(err)
		switch action {
		case RangeErrorConflict:
			return model.MessagePage{}, reason, err
		case RangeErrorNonRetryable:
			return model.MessagePage{}, reason, err
		case RangeErrorRetryable:
			wait := budget.backoff(attempt)
			stopReason := "budget_exhausted"
			if retryAfter, ok := RetryAfterDuration(err); ok && retryAfter > 0 {
				wait = retryAfter
				stopReason = "rate_limited"
			}
			rem := budget.remainingFor(ctx)
			if rem <= 0 || wait >= rem {
				return model.MessagePage{}, stopReason, err
			}
			sleepErr := func() error {
				budget.BeginActivity()
				defer budget.EndActivity()
				return budget.policy.Sleep(ctx, wait)
			}()
			if sleepErr != nil {
				return model.MessagePage{}, "", sleepErr
			}
			attempt++
			continue
		default:
			_ = pagesFetched
			return model.MessagePage{}, "", err
		}
	}
}
