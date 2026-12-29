package transcript

import (
	"context"
	"encoding/json/jsontext"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

type backwardMockPage struct {
	items        []model.Message
	hasMore      bool
	beforeCursor string
	fromBackup   bool
	err          error
	delay        time.Duration
}

type backwardScriptedSource struct {
	mu      sync.Mutex
	pages   map[string][]backwardMockPage
	calls   []model.MessageQuery
	callIdx map[string]int
}

func newBackwardScriptedSource(pages map[string][]backwardMockPage) *backwardScriptedSource {
	return &backwardScriptedSource{
		pages:   pages,
		callIdx: map[string]int{},
	}
}

func (s *backwardScriptedSource) ListSubmessages(context.Context, base.ChannelID, model.SubmessageQuery) (model.SubmessagePage, error) {
	return model.SubmessagePage{}, nil
}

func (s *backwardScriptedSource) ListMessages(ctx context.Context, _ base.ChannelID, q model.MessageQuery) (model.MessagePage, error) {
	s.mu.Lock()
	s.calls = append(s.calls, q)
	key := q.Before
	seq := s.pages[key]
	idx := s.callIdx[key]
	var p backwardMockPage
	hasPage := idx < len(seq)
	if hasPage {
		s.callIdx[key] = idx + 1
		p = seq[idx]
	}
	s.mu.Unlock()

	if !hasPage {
		return model.MessagePage{}, nil
	}
	if p.delay > 0 {
		timer := time.NewTimer(p.delay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return model.MessagePage{}, ctx.Err()
		}
	}
	if p.err != nil {
		return model.MessagePage{}, p.err
	}
	return model.MessagePage{
		Items:      p.items,
		FromBackup: p.fromBackup,
		Pagination: base.Pagination{
			HasMoreBefore: p.hasMore,
			BeforeCursor:  p.beforeCursor,
		},
	}, nil
}

func TestWindowBackwardPaging2000MessagesEmptyPageSameSecondOrderAndHalfOpen(t *testing.T) {
	t.Parallel()
	chID := base.ChannelID("chn_w1b")
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

	all := make([]model.Message, 0, 2000)
	sameSecTime := t0.Add(999 * time.Second)
	for i := range 2000 {
		ts := t0.Add(time.Duration(i) * time.Second)
		if i == 999 || i == 1000 {
			ts = sameSecTime
		}
		all = append(all, model.Message{
			ID:        fmt.Sprintf("%d", i),
			ChannelID: chID,
			SessionID: "room_2k",
			Time:      ts,
			Type:      "text",
			Content:   fmt.Sprintf("msg %d", i),
		})
	}
	endTime := t0.Add(2000 * time.Second)
	atEnd := model.Message{
		ID:        "2000",
		ChannelID: chID,
		SessionID: "room_2k",
		Time:      endTime,
		Type:      "text",
		Content:   "at end excluded",
	}

	pages := map[string][]backwardMockPage{}
	const pageSize = 100
	cursor := "END"
	for start := 2000 - pageSize; start >= 0; start -= pageSize {
		chunk := append([]model.Message{}, all[start:start+pageSize]...)
		if start == 2000-pageSize {
			chunk = append(chunk, atEnd)
		}
		if start == 1000 {
			pages[cursor] = []backwardMockPage{{items: chunk, hasMore: true, beforeCursor: "empty_mid"}}
			pages["empty_mid"] = []backwardMockPage{{items: []model.Message{}, hasMore: true, beforeCursor: "p_900"}}
			cursor = "p_900"
			continue
		}
		if start == 0 {
			pages[cursor] = []backwardMockPage{{items: chunk, hasMore: false}}
			continue
		}
		nextCursor := fmt.Sprintf("p_%d", start-pageSize)
		pages[cursor] = []backwardMockPage{{items: chunk, hasMore: true, beforeCursor: nextCursor}}
		cursor = nextCursor
	}
	src := newBackwardScriptedSource(pages)

	q := model.MessageQuery{
		SessionID: "room_2k",
		Start:     t0.Format(time.RFC3339Nano),
		End:       endTime.Format(time.RFC3339Nano),
	}
	got, err := Window(t.Context(), src, chID, q, 0)
	if err != nil {
		t.Fatalf("Window failed: %v", err)
	}
	if len(src.calls) == 0 || src.calls[0].Before != "END" {
		t.Fatalf("expected first Window query to use Before:\"END\", got %+v", src.calls)
	}
	if len(got.Messages) != 2000 {
		t.Fatalf("expected 2000 messages in half-open [start, end), got %d", len(got.Messages))
	}
	if got.Messages[0].ID != "0" || got.Messages[1999].ID != "1999" {
		t.Fatalf("unexpected boundary IDs: first=%q last=%q", got.Messages[0].ID, got.Messages[1999].ID)
	}
	if got.Messages[999].ID != "999" || got.Messages[1000].ID != "1000" {
		t.Fatalf("cross-page same-second numeric ID order broken: [999]=%q [1000]=%q, want 999 then 1000", got.Messages[999].ID, got.Messages[1000].ID)
	}
	if got.Coverage == nil || !got.Coverage.Complete {
		t.Fatalf("expected coverage.complete=true, got %+v", got.Coverage)
	}
}

func TestWindowFromBackupNeverMarksCompleteTrue(t *testing.T) {
	t.Parallel()
	chID := base.ChannelID("chn_backup")
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	src := newBackwardScriptedSource(map[string][]backwardMockPage{
		"END": {{
			items:        []model.Message{{ID: "m2", ChannelID: chID, SessionID: "room", Time: t0.Add(2 * time.Minute), Type: "text", Content: "p1"}},
			hasMore:      true,
			beforeCursor: "c1",
			fromBackup:   false,
		}},
		"c1": {{
			items:      []model.Message{{ID: "m1", ChannelID: chID, SessionID: "room", Time: t0.Add(time.Minute), Type: "text", Content: "p2"}},
			hasMore:    false,
			fromBackup: true,
		}},
	})
	got, err := Window(t.Context(), src, chID, model.MessageQuery{
		SessionID: "room",
		Start:     t0.Format(time.RFC3339Nano),
		End:       t0.Add(time.Hour).Format(time.RFC3339Nano),
	}, 0)
	if err != nil {
		t.Fatalf("Window failed: %v", err)
	}
	if !got.FromBackup || got.Coverage == nil || got.Coverage.Complete || got.Coverage.Reason != "from_backup" {
		t.Fatalf("expected fromBackup=true and coverage.complete=false/from_backup, got fromBackup=%v cov=%+v", got.FromBackup, got.Coverage)
	}
	if got.Coverage.ActualStart != t0.Add(time.Minute).Format(time.RFC3339Nano) {
		t.Fatalf("unexpected actualStart: %q", got.Coverage.ActualStart)
	}
}

func TestWindowRetryBudgetRateLimitNonRetryableConflictAndSlow60sClamp(t *testing.T) {
	t.Parallel()

	chID := base.ChannelID("chn_retry")
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	baseQ := model.MessageQuery{
		SessionID: "room",
		Start:     t0.Format(time.RFC3339Nano),
		End:       t0.Add(time.Hour).Format(time.RFC3339Nano),
	}

	t.Run("ten_unavailable_then_success", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			seq := make([]backwardMockPage, 0, 11)
			for range 10 {
				seq = append(seq, backwardMockPage{err: errors.ErrUnavailable.New("backfill")})
			}
			seq = append(seq, backwardMockPage{
				items:   []model.Message{{ID: "m1", ChannelID: chID, SessionID: "room", Time: t0.Add(time.Minute), Type: "text", Content: "ok"}},
				hasMore: false,
			})
			src := newBackwardScriptedSource(map[string][]backwardMockPage{"END": seq})
			got, err := Window(t.Context(), src, chID, baseQ, 0)
			if err != nil {
				t.Fatalf("expected success after 10 ErrUnavailable, got %v", err)
			}
			if len(got.Messages) != 1 || got.Coverage == nil || !got.Coverage.Complete {
				t.Fatalf("unexpected result: msgs=%d cov=%+v", len(got.Messages), got.Coverage)
			}
			if len(src.calls) != 11 {
				t.Fatalf("expected 11 calls, got %d", len(src.calls))
			}
		})
	})

	t.Run("retry_after_30s_respected_and_exceeds_budget_stops_without_spam", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			rateLimitErr := channelclient.RemoteHTTPError(
				http.StatusServiceUnavailable,
				"common.unavailable",
				jsontext.Value(`{"reason":"rate_limited","retryAfterSeconds":30}`),
				"flood wait 30s",
			)
			srcOK := newBackwardScriptedSource(map[string][]backwardMockPage{
				"END": {
					{err: rateLimitErr},
					{items: []model.Message{{ID: "m1", ChannelID: chID, SessionID: "room", Time: t0.Add(time.Minute), Type: "text", Content: "ok"}}},
				},
			})
			start := time.Now()
			got, err := Window(t.Context(), srcOK, chID, baseQ, 0)
			elapsed := time.Since(start)
			if err != nil || len(got.Messages) != 1 || got.Coverage == nil || !got.Coverage.Complete {
				t.Fatalf("retryAfter=30s within budget failed: msgs=%d cov=%+v err=%v", len(got.Messages), got.Coverage, err)
			}
			if elapsed < 30*time.Second {
				t.Fatalf("expected to wait full 30s retryAfterSeconds, waited %v", elapsed)
			}
			if len(srcOK.calls) != 2 {
				t.Fatalf("expected exactly 2 calls (no spam during 30s), got %d", len(srcOK.calls))
			}

			ctx20, cancel := context.WithTimeout(t.Context(), 25*time.Second)
			defer cancel()
			srcStop := newBackwardScriptedSource(map[string][]backwardMockPage{
				"END": {{
					items:        []model.Message{{ID: "m2", ChannelID: chID, SessionID: "room", Time: t0.Add(2 * time.Minute), Type: "text", Content: "p1"}},
					hasMore:      true,
					beforeCursor: "c1",
				}},
				"c1": {{err: rateLimitErr}},
			})
			start2 := time.Now()
			got2, err2 := Window(ctx20, srcStop, chID, baseQ, 0)
			elapsed2 := time.Since(start2)
			if err2 != nil {
				t.Fatalf("expected partial messages retained on rate limit over budget, got err=%v", err2)
			}
			if elapsed2 >= time.Second {
				t.Fatalf("must stop immediately when retryAfter > remaining budget, waited %v", elapsed2)
			}
			if len(srcStop.calls) != 2 {
				t.Fatalf("expected exactly 2 calls (no extra retry), got %d", len(srcStop.calls))
			}
			if len(got2.Messages) != 1 || got2.Messages[0].ID != "m2" || got2.Coverage == nil || got2.Coverage.Complete || got2.Coverage.Reason != "rate_limited" {
				t.Fatalf("unexpected partial result: msgs=%+v cov=%+v", got2.Messages, got2.Coverage)
			}
		})
	})

	t.Run("non_retryable_action_required_and_channel_offline_stop_immediately", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			err        error
			wantReason string
		}{
			{
				name: "action_required",
				err: channelclient.RemoteHTTPError(
					http.StatusServiceUnavailable,
					"channel.action_required",
					jsontext.Value(`{"reason":"action_required","retryAfterSeconds":30}`),
					"re-login required",
				),
				wantReason: "action_required",
			},
			{
				name:       "channel_offline",
				err:        model.ErrChannelOffline.Wrap(errors.ErrUnavailable, "offline"),
				wantReason: "channel_offline",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				src1 := newBackwardScriptedSource(map[string][]backwardMockPage{"END": {{err: tc.err}}})
				got1, err1 := Window(t.Context(), src1, chID, baseQ, 0)
				if err1 == nil || len(src1.calls) != 1 {
					t.Fatalf("%s page1: expected immediate fail with 1 call, got calls=%d err=%v", tc.name, len(src1.calls), err1)
				}
				if got1.Coverage == nil || got1.Coverage.Complete || got1.Coverage.Reason != tc.wantReason {
					t.Fatalf("%s page1: unexpected coverage %+v", tc.name, got1.Coverage)
				}

				src2 := newBackwardScriptedSource(map[string][]backwardMockPage{
					"END": {{
						items:        []model.Message{{ID: "m2", ChannelID: chID, SessionID: "room", Time: t0.Add(5 * time.Minute), Type: "text", Content: "kept"}},
						hasMore:      true,
						beforeCursor: "c1",
					}},
					"c1": {{err: tc.err}},
				})
				got2, err2 := Window(t.Context(), src2, chID, baseQ, 0)
				if err2 != nil || len(src2.calls) != 2 {
					t.Fatalf("%s page2: expected partial return with 2 calls, got calls=%d err=%v", tc.name, len(src2.calls), err2)
				}
				if len(got2.Messages) != 1 || got2.Coverage == nil || got2.Coverage.Complete || got2.Coverage.Reason != tc.wantReason {
					t.Fatalf("%s page2: unexpected msgs=%+v cov=%+v", tc.name, got2.Messages, got2.Coverage)
				}
			})
		}
	})

	t.Run("mid_pagination_conflict_retains_messages_without_error", func(t *testing.T) {
		src := newBackwardScriptedSource(map[string][]backwardMockPage{
			"END": {{
				items:        []model.Message{{ID: "m2", ChannelID: chID, SessionID: "room", Time: t0.Add(10 * time.Minute), Type: "text", Content: "kept"}},
				hasMore:      true,
				beforeCursor: "c1",
			}},
			"c1": {{err: errors.ErrConflict.New("Message source changed")}},
		})
		got, err := Window(t.Context(), src, chID, baseQ, 0)
		if err != nil {
			t.Fatalf("mid-pagination ErrConflict must retain partial data without error, got %v", err)
		}
		if len(got.Messages) != 1 || got.Messages[0].ID != "m2" {
			t.Fatalf("expected kept message m2, got %+v", got.Messages)
		}
		if got.Coverage == nil || got.Coverage.Complete || got.Coverage.Reason != "source_conflict" || got.Coverage.ActualStart != t0.Add(10*time.Minute).Format(time.RFC3339Nano) {
			t.Fatalf("unexpected coverage on ErrConflict: %+v", got.Coverage)
		}
	})

	t.Run("slow_source_under_60s_deadline_returns_partial_with_headroom", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx60, cancel := context.WithTimeout(t.Context(), 60*time.Second)
			defer cancel()
			src := newBackwardScriptedSource(map[string][]backwardMockPage{
				"END": {{
					items:        []model.Message{{ID: "m2", ChannelID: chID, SessionID: "room", Time: t0.Add(20 * time.Minute), Type: "text", Content: "page1"}},
					hasMore:      true,
					beforeCursor: "c1",
					delay:        10 * time.Second,
				}},
				"c1": {{
					items: []model.Message{{ID: "m1", ChannelID: chID, SessionID: "room", Time: t0.Add(10 * time.Minute), Type: "text", Content: "too slow"}},
					delay: 100 * time.Second,
				}},
			})
			got, err := Window(ctx60, src, chID, baseQ, 0)
			if err != nil {
				t.Fatalf("slow source under 60s deadline must return partial before timeout, got err=%v", err)
			}
			if ctx60.Err() != nil {
				t.Fatalf("parent 60s ctx should still have headroom remaining, got %v", ctx60.Err())
			}
			if len(got.Messages) != 1 || got.Messages[0].ID != "m2" {
				t.Fatalf("expected page 1 message retained, got %+v", got.Messages)
			}
			if got.Coverage == nil || got.Coverage.Complete || got.Coverage.Reason != "budget_exhausted" || got.Coverage.ActualStart != t0.Add(20*time.Minute).Format(time.RFC3339Nano) {
				t.Fatalf("unexpected slow-source coverage: %+v", got.Coverage)
			}
		})
	})
}

func TestRangeFetchBudgetExcludesIdleWaitAndCapsConcurrentFetches(t *testing.T) {
	t.Parallel()

	t.Run("idle_wait_over_180s_does_not_exhaust_fetch_budget", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			chID := base.ChannelID("chn_idle")
			t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
			budget := NewRangeFetchBudget(t.Context(), RangeFetchPolicy{MaxBudget: DefaultRangeFetchBudget})

			listHealthy := func(ctx context.Context, _ model.MessageQuery) (model.MessagePage, error) {
				if err := ctx.Err(); err != nil {
					return model.MessagePage{}, err
				}
				return model.MessagePage{
					Items: []model.Message{{ID: "m1", ChannelID: chID, SessionID: "room", Time: t0, Type: "text", Content: "ok"}},
				}, nil
			}
			res1, err := FetchRange(t.Context(), listHealthy, RangeFetchOptions{
				Query:  model.MessageQuery{SessionID: "room"},
				Budget: budget,
			})
			if err != nil || !res1.Coverage.Complete {
				t.Fatalf("first FetchRange failed: res=%+v err=%v", res1, err)
			}

			time.Sleep(185 * time.Second)

			res2, err := FetchRange(t.Context(), listHealthy, RangeFetchOptions{
				Query:  model.MessageQuery{SessionID: "room"},
				Budget: budget,
			})
			if err != nil || !res2.Coverage.Complete {
				t.Fatalf("second FetchRange after 185s idle wait failed: res=%+v err=%v", res2, err)
			}
			if budget.Used() > time.Second {
				t.Fatalf("expected minimal fetch budget used, got %v", budget.Used())
			}
		})
	})

	t.Run("concurrent_partitions_share_budget_cap", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			const capBudget = 10 * time.Second
			budget := NewRangeFetchBudget(t.Context(), RangeFetchPolicy{MaxBudget: capBudget})

			var wg sync.WaitGroup
			errs := make([]error, 4)
			reasons := make([]string, 4)
			for i := range 4 {
				wg.Go(func() {
					res, err := FetchRange(t.Context(), func(ctx context.Context, _ model.MessageQuery) (model.MessagePage, error) {
						if err := ctx.Err(); err != nil {
							return model.MessagePage{}, err
						}
						return model.MessagePage{}, errors.ErrUnavailable.New("down")
					}, RangeFetchOptions{
						Query:  model.MessageQuery{SessionID: fmt.Sprintf("part_%d", i)},
						Budget: budget,
					})
					errs[i] = err
					reasons[i] = res.Coverage.Reason
				})
			}
			wg.Wait()

			for i := range 4 {
				if errs[i] == nil || reasons[i] != "budget_exhausted" {
					t.Fatalf("partition %d expected budget_exhausted error, got reason=%q err=%v", i, reasons[i], errs[i])
				}
			}
			if budget.Used() > capBudget {
				t.Fatalf("concurrent partitions exceeded shared budget cap %v: used=%v", capBudget, budget.Used())
			}
		})
	})
}

type concurrentPartitionEstimatedSource struct {
	chID          base.ChannelID
	start         time.Time
	partitions    int
	pagesPerPart  int
	perPageDelay  time.Duration
	mu            sync.Mutex
	inFlight      int
	maxConcurrent int
}

func (*concurrentPartitionEstimatedSource) ListSubmessages(context.Context, base.ChannelID, model.SubmessageQuery) (model.SubmessagePage, error) {
	return model.SubmessagePage{}, nil
}

func (*concurrentPartitionEstimatedSource) DeclaresEstimate(context.Context, base.ChannelID) bool {
	return true
}

func (s *concurrentPartitionEstimatedSource) EstimateMessages(_ context.Context, _ base.ChannelID, _ model.MessageEstimateQuery) (model.MessageEstimate, bool, error) {
	items := make([]model.MessageEstimateItem, 0, s.partitions)
	for i := range s.partitions {
		pStart := s.start.Add(time.Duration(i) * 24 * time.Hour)
		items = append(items, model.MessageEstimateItem{
			Start:  pStart,
			End:    pStart.Add(24 * time.Hour),
			Tokens: new(int64(100000)),
		})
	}
	return model.MessageEstimate{
		Start: s.start,
		End:   s.start.Add(time.Duration(s.partitions) * 24 * time.Hour),
		Items: items,
	}, true, nil
}

func (s *concurrentPartitionEstimatedSource) ListMessages(ctx context.Context, _ base.ChannelID, q model.MessageQuery) (model.MessagePage, error) {
	s.mu.Lock()
	s.inFlight++
	if s.inFlight > s.maxConcurrent {
		s.maxConcurrent = s.inFlight
	}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.inFlight--
		s.mu.Unlock()
	}()

	timer := time.NewTimer(s.perPageDelay)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
		return model.MessagePage{}, ctx.Err()
	}

	qStart, err := time.Parse(time.RFC3339Nano, q.Start)
	if err != nil {
		return model.MessagePage{}, err
	}
	partIdx := int(qStart.Sub(s.start) / (24 * time.Hour))
	pageIdx := s.pagesPerPart - 1
	if q.Before != "" && q.Before != "END" {
		_, _ = fmt.Sscanf(q.Before, "p%d", &pageIdx)
	}
	msgTime := qStart.Add(time.Duration(pageIdx+1) * time.Minute)
	pag := base.Pagination{}
	if pageIdx > 0 {
		pag.HasMoreBefore = true
		pag.BeforeCursor = fmt.Sprintf("p%d", pageIdx-1)
	}
	return model.MessagePage{
		Items: []model.Message{{
			ID:        fmt.Sprintf("p%02d_m%02d", partIdx, pageIdx),
			ChannelID: s.chID,
			SessionID: q.SessionID,
			Time:      msgTime,
			Type:      "text",
			Content:   fmt.Sprintf("partition %d page %d", partIdx, pageIdx),
		}},
		Pagination: pag,
	}, nil
}

func TestWindowConcurrentPartitionsDoNotDoubleChargeSharedBudget(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name         string
		partitions   int
		pagesPerPart int
		perPageDelay time.Duration
		wantMsgs     int
	}{
		{
			name:         "5_partitions_4s_per_page_50_messages_under_60s_budget",
			partitions:   5,
			pagesPerPart: 10,
			perPageDelay: 4 * time.Second,
			wantMsgs:     50,
		},
		{
			name:         "10_partitions_2s_per_page_100_messages_under_60s_budget",
			partitions:   10,
			pagesPerPart: 10,
			perPageDelay: 2 * time.Second,
			wantMsgs:     100,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				chID := base.ChannelID("chn_conc_parts")
				start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
				end := start.Add(time.Duration(tc.partitions) * 24 * time.Hour)
				src := &concurrentPartitionEstimatedSource{
					chID:         chID,
					start:        start,
					partitions:   tc.partitions,
					pagesPerPart: tc.pagesPerPart,
					perPageDelay: tc.perPageDelay,
				}
				ctx60, cancel := context.WithTimeout(t.Context(), 60*time.Second)
				defer cancel()
				ctx := WithRangeFetchPolicy(ctx60, RangeFetchPolicy{MaxBudget: 60 * time.Second})

				got, err := Window(ctx, src, chID, model.MessageQuery{
					SessionID: "room_long",
					Start:     start.Format(time.RFC3339Nano),
					End:       end.Format(time.RFC3339Nano),
				}, 0)
				if err != nil {
					t.Fatalf("Window failed under 60s budget: %v", err)
				}
				if len(got.Messages) != tc.wantMsgs {
					t.Fatalf("expected all %d messages, got %d (coverage=%+v)", tc.wantMsgs, len(got.Messages), got.Coverage)
				}
				if got.Coverage == nil || !got.Coverage.Complete {
					t.Fatalf("expected coverage.Complete=true, got %+v", got.Coverage)
				}
				if src.maxConcurrent < tc.partitions {
					t.Fatalf("expected %d concurrent partitions, observed maxConcurrent=%d", tc.partitions, src.maxConcurrent)
				}
			})
		})
	}
}
