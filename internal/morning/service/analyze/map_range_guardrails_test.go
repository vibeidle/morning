package analyze_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/analyze"
	"github.com/vibeidle/morning/pkg/errors"
)

func makeAnalyzeRangeMessages(chID base.ChannelID, sessionID string, start time.Time, count int, offset int) []model.Message {
	msgs := make([]model.Message, 0, count)
	for i := range count {
		idx := offset + i
		msgs = append(msgs, model.Message{
			ID:         fmt.Sprintf("msg_%03d", idx),
			ChannelID:  chID,
			SessionID:  sessionID,
			SenderID:   "u1",
			SenderName: "Alice",
			Time:       start.Add(time.Duration(idx) * time.Second),
			Type:       "text",
			Content:    fmt.Sprintf("message body %d", idx),
		})
	}
	return msgs
}

func TestAnalyzeMapMidPaginationErrUpstreamAndFirstPageFailure(t *testing.T) {
	t.Parallel()
	chID := base.NewChannelID()
	t0 := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	okLLM := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
		return llm.Response{Status: "completed", Text: `{"items":[],"chunkSummary":"ok"}`}, nil
	})

	t.Run("mid_pagination_err_upstream_retains_20_messages", func(t *testing.T) {
		t.Parallel()
		page1 := makeAnalyzeRangeMessages(chID, "s_up_mid", t0.Add(10*time.Minute), 20, 1)
		stub := newSingleTelegramStub(
			model.Channel{ID: chID, Name: "Telegram"},
			model.Session{ID: "s_up_mid", ChannelID: chID, Name: "Upstream Mid"},
			map[string][]telegramRangePage{
				"END": {{
					items:        page1,
					hasMore:      true,
					beforeCursor: "c1",
				}},
				"c1": {{err: errors.ErrUpstream.New("upstream timeout")}},
			},
		)
		svc := analyze.New(stub, stubModels{}, okLLM, nil, nil, nil)
		out, err := svc.Map(t.Context(), analyze.MapInput{
			ChannelID: chID,
			SessionID: "s_up_mid",
			Start:     t0.Format(time.RFC3339Nano),
			End:       t0.Add(time.Hour).Format(time.RFC3339Nano),
			Prompt:    "Extract",
		})
		if err != nil {
			t.Fatalf("expected Map to retain 20 messages on mid-pagination ErrUpstream, got err=%v", err)
		}
		if out.Stats.TotalMessages != 20 || out.Stats.SucceededMessages != 20 || out.Stats.FailedMessages != 0 {
			t.Fatalf("expected 20 succeeded messages, got stats=%+v", out.Stats)
		}
		wantActualStart := page1[0].Time.UTC().Format(time.RFC3339Nano)
		if out.Coverage == nil || out.Coverage.Complete || out.Coverage.Reason != "upstream_error" || out.Coverage.ActualStart != wantActualStart {
			t.Fatalf("unexpected coverage: got %+v, want Complete=false Reason=upstream_error ActualStart=%s", out.Coverage, wantActualStart)
		}
	})

	t.Run("first_page_err_upstream_returns_error", func(t *testing.T) {
		t.Parallel()
		stub := newSingleTelegramStub(
			model.Channel{ID: chID, Name: "Telegram"},
			model.Session{ID: "s_up_first", ChannelID: chID, Name: "Upstream First"},
			map[string][]telegramRangePage{
				"END": {{err: errors.ErrUpstream.New("upstream timeout")}},
			},
		)
		svc := analyze.New(stub, stubModels{}, okLLM, nil, nil, nil)
		_, err := svc.Map(t.Context(), analyze.MapInput{
			ChannelID: chID,
			SessionID: "s_up_first",
			Start:     t0.Format(time.RFC3339Nano),
			End:       t0.Add(time.Hour).Format(time.RFC3339Nano),
			Prompt:    "Extract",
		})
		if err == nil || !errors.Is(err, errors.ErrUpstream) {
			t.Fatalf("expected ErrUpstream on first-page failure, got %v", err)
		}
	})
}

func TestAnalyzeMapConsecutiveEmptyPagesGuardrail(t *testing.T) {
	t.Parallel()
	chID := base.NewChannelID()
	t0 := time.Date(2026, 12, 10, 11, 0, 0, 0, time.UTC)
	okLLM := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
		return llm.Response{Status: "completed", Text: `{"items":[],"chunkSummary":"ok"}`}, nil
	})

	t.Run("stops_within_10_pages_and_retains_20_messages", func(t *testing.T) {
		t.Parallel()
		page1 := makeAnalyzeRangeMessages(chID, "s_empty_loop", t0.Add(20*time.Minute), 20, 1)
		pages := map[string][]telegramRangePage{
			"END": {{
				items:        page1,
				hasMore:      true,
				beforeCursor: "e_1",
			}},
		}
		for i := 1; i <= 50; i++ {
			next := fmt.Sprintf("e_%d", i+1)
			hasMore := i < 50
			if !hasMore {
				next = ""
			}
			pages[fmt.Sprintf("e_%d", i)] = []telegramRangePage{{
				items:        []model.Message{},
				hasMore:      hasMore,
				beforeCursor: next,
			}}
		}
		stub := newSingleTelegramStub(
			model.Channel{ID: chID, Name: "Telegram"},
			model.Session{ID: "s_empty_loop", ChannelID: chID, Name: "Empty Loop"},
			pages,
		)
		svc := analyze.New(stub, stubModels{}, okLLM, nil, nil, nil)
		out, err := svc.Map(t.Context(), analyze.MapInput{
			ChannelID: chID,
			SessionID: "s_empty_loop",
			Start:     t0.Format(time.RFC3339Nano),
			End:       t0.Add(time.Hour).Format(time.RFC3339Nano),
			Prompt:    "Extract",
		})
		if err != nil {
			t.Fatalf("expected Map to stop safely on empty_page_limit, got err=%v", err)
		}
		if len(stub.queries) > 10 {
			t.Fatalf("expected <= 10 ListMessages calls, got %d", len(stub.queries))
		}
		if out.Stats.TotalMessages != 20 || out.Stats.SucceededMessages != 20 || out.Stats.FailedMessages != 0 {
			t.Fatalf("expected 20 retained messages processed, got stats=%+v", out.Stats)
		}
		wantActualStart := page1[0].Time.UTC().Format(time.RFC3339Nano)
		if out.Coverage == nil || out.Coverage.Complete || out.Coverage.Reason != "empty_page_limit" || out.Coverage.ActualStart != wantActualStart {
			t.Fatalf("unexpected coverage: got %+v, want Complete=false Reason=empty_page_limit ActualStart=%s", out.Coverage, wantActualStart)
		}
	})

	t.Run("two_consecutive_empty_pages_then_messages_completes_true", func(t *testing.T) {
		t.Parallel()
		newer := makeAnalyzeRangeMessages(chID, "s_two_empty", t0.Add(30*time.Minute), 10, 11)
		older := makeAnalyzeRangeMessages(chID, "s_two_empty", t0.Add(10*time.Minute), 10, 1)
		stub := newSingleTelegramStub(
			model.Channel{ID: chID, Name: "Telegram"},
			model.Session{ID: "s_two_empty", ChannelID: chID, Name: "Two Empty Pages"},
			map[string][]telegramRangePage{
				"END":    {{items: newer, hasMore: true, beforeCursor: "empty1"}},
				"empty1": {{items: []model.Message{}, hasMore: true, beforeCursor: "empty2"}},
				"empty2": {{items: []model.Message{}, hasMore: true, beforeCursor: "older"}},
				"older":  {{items: older, hasMore: false}},
			},
		)
		svc := analyze.New(stub, stubModels{}, okLLM, nil, nil, nil)
		out, err := svc.Map(t.Context(), analyze.MapInput{
			ChannelID: chID,
			SessionID: "s_two_empty",
			Start:     t0.Format(time.RFC3339Nano),
			End:       t0.Add(time.Hour).Format(time.RFC3339Nano),
			Prompt:    "Extract",
		})
		if err != nil {
			t.Fatalf("expected Map to succeed crossing 2 empty pages, got err=%v", err)
		}
		if out.Stats.TotalMessages != 20 || out.Stats.SucceededMessages != 20 {
			t.Fatalf("expected 20 messages succeeded, got stats=%+v", out.Stats)
		}
		if out.Coverage == nil || !out.Coverage.Complete || out.Coverage.Reason != "" {
			t.Fatalf("expected Complete=true after crossing 2 empty pages, got %+v", out.Coverage)
		}
	})
}
