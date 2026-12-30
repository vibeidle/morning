package transcript

import (
	"context"
	"fmt"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

func makeRangeMessages(chID base.ChannelID, sessionID string, start time.Time, count int, offset int) []model.Message {
	msgs := make([]model.Message, 0, count)
	for i := range count {
		idx := offset + i
		msgs = append(msgs, model.Message{
			ID:        fmt.Sprintf("m_%03d", idx),
			ChannelID: chID,
			SessionID: sessionID,
			SenderID:  "u1",
			Time:      start.Add(time.Duration(idx) * time.Second),
			Type:      "text",
			Content:   fmt.Sprintf("msg %d", idx),
		})
	}
	return msgs
}

func TestFetchRangeMidPaginationErrUpstreamRetainsCollectedMessages(t *testing.T) {
	t.Parallel()
	chID := base.ChannelID("chn_upstream")
	t0 := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	page1 := makeRangeMessages(chID, "room", t0.Add(10*time.Minute), 20, 1)

	t.Run("mid_page_upstream_retains_20_messages", func(t *testing.T) {
		t.Parallel()
		calls := 0
		res, err := FetchRange(t.Context(), func(_ context.Context, q model.MessageQuery) (model.MessagePage, error) {
			calls++
			if q.Before == "END" {
				return model.MessagePage{
					Items: page1,
					Pagination: base.Pagination{
						HasMoreBefore: true,
						BeforeCursor:  "c1",
					},
				}, nil
			}
			return model.MessagePage{}, errors.ErrUpstream.New("upstream timeout")
		}, RangeFetchOptions{
			Query: model.MessageQuery{
				SessionID: "room",
				Start:     t0.Format(time.RFC3339Nano),
				End:       t0.Add(time.Hour).Format(time.RFC3339Nano),
			},
		})
		if err != nil {
			t.Fatalf("expected nil error retaining partial messages on mid-pagination ErrUpstream, got %v", err)
		}
		if calls != 2 || res.PagesFetched != 1 {
			t.Fatalf("expected 2 list calls and 1 fetched page, got calls=%d pagesFetched=%d", calls, res.PagesFetched)
		}
		if len(res.Messages) != 20 {
			t.Fatalf("expected 20 retained messages, got %d", len(res.Messages))
		}
		wantActualStart := page1[0].Time.UTC().Format(time.RFC3339Nano)
		if res.Coverage.Complete || res.Coverage.Reason != "upstream_error" || res.Coverage.ActualStart != wantActualStart {
			t.Fatalf("unexpected coverage: got %+v, want Complete=false Reason=upstream_error ActualStart=%s", res.Coverage, wantActualStart)
		}
	})

	t.Run("first_page_upstream_still_fails", func(t *testing.T) {
		t.Parallel()
		res, err := FetchRange(t.Context(), func(_ context.Context, _ model.MessageQuery) (model.MessagePage, error) {
			return model.MessagePage{}, errors.ErrUpstream.New("upstream timeout")
		}, RangeFetchOptions{
			Query: model.MessageQuery{
				SessionID: "room",
				Start:     t0.Format(time.RFC3339Nano),
				End:       t0.Add(time.Hour).Format(time.RFC3339Nano),
			},
		})
		if err == nil || !errors.Is(err, errors.ErrUpstream) {
			t.Fatalf("expected ErrUpstream on first page failure, got err=%v", err)
		}
		if len(res.Messages) != 0 || res.Coverage.Complete {
			t.Fatalf("expected empty incomplete result on first page failure, got %+v", res)
		}
	})

	t.Run("empty_first_page_then_upstream_still_fails", func(t *testing.T) {
		t.Parallel()
		res, err := FetchRange(t.Context(), func(_ context.Context, q model.MessageQuery) (model.MessagePage, error) {
			if q.Before == "END" {
				return model.MessagePage{
					Items: []model.Message{},
					Pagination: base.Pagination{
						HasMoreBefore: true,
						BeforeCursor:  "c1",
					},
				}, nil
			}
			return model.MessagePage{}, errors.ErrUpstream.New("upstream timeout")
		}, RangeFetchOptions{
			Query: model.MessageQuery{
				SessionID: "room",
				Start:     t0.Format(time.RFC3339Nano),
				End:       t0.Add(time.Hour).Format(time.RFC3339Nano),
			},
		})
		if err == nil || !errors.Is(err, errors.ErrUpstream) {
			t.Fatalf("expected ErrUpstream when 0 messages were collected, got err=%v res=%+v", err, res)
		}
	})

	t.Run("auth_permission_invalid_arg_and_canceled_still_fail_mid_pagination", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			err  error
		}{
			{name: "unauthenticated", err: errors.ErrUnauthenticated.New("auth required")},
			{name: "permission_denied", err: errors.ErrPermissionDenied.New("forbidden")},
			{name: "permission_wrapping_upstream", err: errors.ErrPermissionDenied.Wrap(errors.ErrUpstream, "forbidden")},
			{name: "invalid_argument", err: errors.ErrInvalidArgument.New("bad cursor")},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				_, err := FetchRange(t.Context(), func(_ context.Context, q model.MessageQuery) (model.MessagePage, error) {
					if q.Before == "END" {
						return model.MessagePage{
							Items: page1,
							Pagination: base.Pagination{
								HasMoreBefore: true,
								BeforeCursor:  "c1",
							},
						}, nil
					}
					return model.MessagePage{}, tc.err
				}, RangeFetchOptions{
					Query: model.MessageQuery{SessionID: "room"},
				})
				if err == nil {
					t.Fatalf("%s: expected hard error mid-pagination, got nil", tc.name)
				}
			})
		}

		t.Run("context_canceled", func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			_, err := FetchRange(ctx, func(_ context.Context, q model.MessageQuery) (model.MessagePage, error) {
				if q.Before == "END" {
					cancel()
					return model.MessagePage{
						Items: page1,
						Pagination: base.Pagination{
							HasMoreBefore: true,
							BeforeCursor:  "c1",
						},
					}, nil
				}
				return model.MessagePage{}, ctx.Err()
			}, RangeFetchOptions{
				Query: model.MessageQuery{SessionID: "room"},
			})
			if err == nil {
				t.Fatal("expected context canceled error, got nil")
			}
		})
	})
}

func TestFetchRangeConsecutiveEmptyPagesGuardrail(t *testing.T) {
	t.Parallel()
	chID := base.ChannelID("chn_empty_guard")
	t0 := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	page1 := makeRangeMessages(chID, "room", t0.Add(20*time.Minute), 20, 1)

	t.Run("stops_within_10_pages_after_data_and_preserves_20_messages", func(t *testing.T) {
		t.Parallel()
		calls := 0
		res, err := FetchRange(t.Context(), func(_ context.Context, q model.MessageQuery) (model.MessagePage, error) {
			calls++
			if q.Before == "END" {
				return model.MessagePage{
					Items: page1,
					Pagination: base.Pagination{
						HasMoreBefore: true,
						BeforeCursor:  "empty_1",
					},
				}, nil
			}
			var idx int
			_, _ = fmt.Sscanf(q.Before, "empty_%d", &idx)
			if idx >= 50 {
				return model.MessagePage{Items: []model.Message{}}, nil
			}
			return model.MessagePage{
				Items: []model.Message{},
				Pagination: base.Pagination{
					HasMoreBefore: true,
					BeforeCursor:  fmt.Sprintf("empty_%d", idx+1),
				},
			}, nil
		}, RangeFetchOptions{
			Query: model.MessageQuery{
				SessionID: "room",
				Start:     t0.Format(time.RFC3339Nano),
				End:       t0.Add(time.Hour).Format(time.RFC3339Nano),
			},
		})
		if err != nil {
			t.Fatalf("expected nil error on empty_page_limit, got %v", err)
		}
		if calls > 10 || res.PagesFetched > 10 {
			t.Fatalf("expected guardrail stop within <= 10 pages, got calls=%d pagesFetched=%d", calls, res.PagesFetched)
		}
		if len(res.Messages) != 20 {
			t.Fatalf("expected all 20 messages retained, got %d", len(res.Messages))
		}
		wantActualStart := page1[0].Time.UTC().Format(time.RFC3339Nano)
		if res.Coverage.Complete || res.Coverage.Reason != "empty_page_limit" || res.Coverage.ActualStart != wantActualStart {
			t.Fatalf("unexpected coverage: got %+v, want Complete=false Reason=empty_page_limit ActualStart=%s", res.Coverage, wantActualStart)
		}
	})

	t.Run("stops_initial_empty_loop_without_fatal_error", func(t *testing.T) {
		t.Parallel()
		calls := 0
		res, err := FetchRange(t.Context(), func(_ context.Context, _ model.MessageQuery) (model.MessagePage, error) {
			calls++
			return model.MessagePage{
				Items: []model.Message{},
				Pagination: base.Pagination{
					HasMoreBefore: true,
					BeforeCursor:  fmt.Sprintf("init_empty_%d", calls),
				},
			}, nil
		}, RangeFetchOptions{
			Query: model.MessageQuery{SessionID: "room"},
		})
		if err != nil {
			t.Fatalf("expected nil error on initial empty_page_limit, got %v", err)
		}
		if calls != maxConsecutiveEmptyPagesInitial || res.PagesFetched != maxConsecutiveEmptyPagesInitial {
			t.Fatalf("expected stop at %d initial empty pages, got calls=%d pagesFetched=%d", maxConsecutiveEmptyPagesInitial, calls, res.PagesFetched)
		}
		if len(res.Messages) != 0 || res.Coverage.Complete || res.Coverage.Reason != "empty_page_limit" {
			t.Fatalf("unexpected result on initial empty limit: msgs=%d cov=%+v", len(res.Messages), res.Coverage)
		}
	})

	t.Run("two_consecutive_tombstone_empty_pages_still_complete_true", func(t *testing.T) {
		t.Parallel()
		older := makeRangeMessages(chID, "room", t0.Add(5*time.Minute), 10, 100)
		res, err := FetchRange(t.Context(), func(_ context.Context, q model.MessageQuery) (model.MessagePage, error) {
			switch q.Before {
			case "END":
				return model.MessagePage{
					Items: page1,
					Pagination: base.Pagination{
						HasMoreBefore: true,
						BeforeCursor:  "tomb_1",
					},
				}, nil
			case "tomb_1":
				return model.MessagePage{
					Items: []model.Message{},
					Pagination: base.Pagination{
						HasMoreBefore: true,
						BeforeCursor:  "tomb_2",
					},
				}, nil
			case "tomb_2":
				return model.MessagePage{
					Items: []model.Message{},
					Pagination: base.Pagination{
						HasMoreBefore: true,
						BeforeCursor:  "older",
					},
				}, nil
			case "older":
				return model.MessagePage{
					Items:      older,
					Pagination: base.Pagination{HasMoreBefore: false},
				}, nil
			default:
				return model.MessagePage{}, nil
			}
		}, RangeFetchOptions{
			Query: model.MessageQuery{
				SessionID: "room",
				Start:     t0.Format(time.RFC3339Nano),
				End:       t0.Add(time.Hour).Format(time.RFC3339Nano),
			},
		})
		if err != nil {
			t.Fatalf("expected success crossing 2 empty pages, got %v", err)
		}
		if len(res.Messages) != 30 {
			t.Fatalf("expected 30 messages across 2 empty pages, got %d", len(res.Messages))
		}
		if !res.Coverage.Complete || res.Coverage.Reason != "" {
			t.Fatalf("expected Complete=true after crossing 2 empty pages, got %+v", res.Coverage)
		}
	})

	t.Run("non_empty_page_resets_consecutive_empty_counter", func(t *testing.T) {
		t.Parallel()
		mid := makeRangeMessages(chID, "room", t0.Add(10*time.Minute), 5, 200)
		older := makeRangeMessages(chID, "room", t0.Add(2*time.Minute), 5, 300)
		pages := map[string]model.MessagePage{
			"END":  {Items: page1, Pagination: base.Pagination{HasMoreBefore: true, BeforeCursor: "e1"}},
			"e1":   {Items: []model.Message{}, Pagination: base.Pagination{HasMoreBefore: true, BeforeCursor: "e2"}},
			"e2":   {Items: []model.Message{}, Pagination: base.Pagination{HasMoreBefore: true, BeforeCursor: "e3"}},
			"e3":   {Items: []model.Message{}, Pagination: base.Pagination{HasMoreBefore: true, BeforeCursor: "e4"}},
			"e4":   {Items: []model.Message{}, Pagination: base.Pagination{HasMoreBefore: true, BeforeCursor: "e5"}},
			"e5":   {Items: []model.Message{}, Pagination: base.Pagination{HasMoreBefore: true, BeforeCursor: "mid"}},
			"mid":  {Items: mid, Pagination: base.Pagination{HasMoreBefore: true, BeforeCursor: "e6"}},
			"e6":   {Items: []model.Message{}, Pagination: base.Pagination{HasMoreBefore: true, BeforeCursor: "e7"}},
			"e7":   {Items: []model.Message{}, Pagination: base.Pagination{HasMoreBefore: true, BeforeCursor: "e8"}},
			"e8":   {Items: []model.Message{}, Pagination: base.Pagination{HasMoreBefore: true, BeforeCursor: "e9"}},
			"e9":   {Items: []model.Message{}, Pagination: base.Pagination{HasMoreBefore: true, BeforeCursor: "e10"}},
			"e10":  {Items: []model.Message{}, Pagination: base.Pagination{HasMoreBefore: true, BeforeCursor: "last"}},
			"last": {Items: older, Pagination: base.Pagination{HasMoreBefore: false}},
		}
		res, err := FetchRange(t.Context(), func(_ context.Context, q model.MessageQuery) (model.MessagePage, error) {
			return pages[q.Before], nil
		}, RangeFetchOptions{
			Query: model.MessageQuery{SessionID: "room"},
		})
		if err != nil {
			t.Fatalf("expected counter reset across non-empty page, got err=%v", err)
		}
		if len(res.Messages) != 30 || !res.Coverage.Complete {
			t.Fatalf("expected 30 messages and Complete=true, got msgs=%d cov=%+v", len(res.Messages), res.Coverage)
		}
	})

	t.Run("eighth_empty_page_with_has_more_false_completes_true", func(t *testing.T) {
		t.Parallel()
		res, err := FetchRange(t.Context(), func(_ context.Context, q model.MessageQuery) (model.MessagePage, error) {
			if q.Before == "END" {
				return model.MessagePage{
					Items: page1,
					Pagination: base.Pagination{
						HasMoreBefore: true,
						BeforeCursor:  "e1",
					},
				}, nil
			}
			var idx int
			_, _ = fmt.Sscanf(q.Before, "e%d", &idx)
			if idx >= maxConsecutiveEmptyPagesAfterData {
				return model.MessagePage{
					Items:      []model.Message{},
					Pagination: base.Pagination{HasMoreBefore: false},
				}, nil
			}
			return model.MessagePage{
				Items: []model.Message{},
				Pagination: base.Pagination{
					HasMoreBefore: true,
					BeforeCursor:  fmt.Sprintf("e%d", idx+1),
				},
			}, nil
		}, RangeFetchOptions{
			Query: model.MessageQuery{SessionID: "room"},
		})
		if err != nil {
			t.Fatalf("expected nil error when source ends on empty page, got %v", err)
		}
		if len(res.Messages) != 20 || !res.Coverage.Complete || res.Coverage.Reason != "" {
			t.Fatalf("expected Complete=true with 20 messages, got msgs=%d cov=%+v", len(res.Messages), res.Coverage)
		}
	})
}

type crossSessionPartitionSource struct {
	chID  base.ChannelID
	start time.Time
	mid   time.Time
	end   time.Time
}

func (*crossSessionPartitionSource) ListSubmessages(context.Context, base.ChannelID, model.SubmessageQuery) (model.SubmessagePage, error) {
	return model.SubmessagePage{}, nil
}

func (*crossSessionPartitionSource) DeclaresEstimate(context.Context, base.ChannelID) bool {
	return true
}

func (s *crossSessionPartitionSource) EstimateMessages(_ context.Context, _ base.ChannelID, _ model.MessageEstimateQuery) (model.MessageEstimate, bool, error) {
	return model.MessageEstimate{
		Start: s.start,
		End:   s.end,
		Items: []model.MessageEstimateItem{
			{Start: s.start, End: s.mid, Tokens: new(int64(120000))},
			{Start: s.mid, End: s.end, Tokens: new(int64(120000))},
		},
	}, true, nil
}

func (s *crossSessionPartitionSource) ListMessages(_ context.Context, _ base.ChannelID, q model.MessageQuery) (model.MessagePage, error) {
	qStart, _ := time.Parse(time.RFC3339Nano, q.Start)
	if !qStart.Before(s.mid) {
		return model.MessagePage{
			Items: []model.Message{{
				ID:        "ok_newer",
				ChannelID: s.chID,
				SessionID: q.SessionID,
				Time:      s.mid.Add(time.Hour),
				Type:      "text",
				Content:   "ok",
			}},
		}, nil
	}
	return model.MessagePage{
		Items: []model.Message{{
			ID:        "leaked_other_session",
			ChannelID: s.chID,
			SessionID: "other_room",
			Time:      s.start.Add(time.Hour),
			Type:      "text",
			Content:   "leaked",
		}},
	}, nil
}

func TestWindowEstimatedPartitionCrossSessionLeakStillFailsHard(t *testing.T) {
	t.Parallel()
	chID := base.ChannelID("chn_cross_sess")
	start := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	mid := start.Add(24 * time.Hour)
	end := start.Add(48 * time.Hour)
	src := &crossSessionPartitionSource{chID: chID, start: start, mid: mid, end: end}
	_, err := Window(t.Context(), src, chID, model.MessageQuery{
		SessionID: "room",
		Start:     start.Format(time.RFC3339Nano),
		End:       end.Format(time.RFC3339Nano),
	}, 0)
	if err == nil || !errors.Is(err, errors.ErrUpstream) {
		t.Fatalf("expected cross-session validation error to fail hard, got %v", err)
	}
}
