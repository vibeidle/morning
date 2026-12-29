package analyze_test

import (
	"context"
	"encoding/json/jsontext"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/analyze"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	"github.com/vibeidle/morning/internal/morning/transcript"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
)

type telegramRangePage struct {
	items        []model.Message
	hasMore      bool
	beforeCursor string
	fromBackup   bool
	err          error
}

type telegramEngineStub struct {
	mu       sync.Mutex
	channels map[base.ChannelID]model.Channel
	sessions map[model.SessionRef]model.Session
	pages    map[model.SessionRef]map[string][]telegramRangePage
	callIdx  map[model.SessionRef]map[string]int
	queries  []model.MessageQuery
}

func newSingleTelegramStub(ch model.Channel, sess model.Session, pages map[string][]telegramRangePage) *telegramEngineStub {
	ref := model.SessionRef{ChannelID: ch.ID, SessionID: sess.ID}
	return &telegramEngineStub{
		channels: map[base.ChannelID]model.Channel{ch.ID: ch},
		sessions: map[model.SessionRef]model.Session{ref: sess},
		pages:    map[model.SessionRef]map[string][]telegramRangePage{ref: pages},
		callIdx:  map[model.SessionRef]map[string]int{},
	}
}

func (s *telegramEngineStub) GetChannel(_ context.Context, id string) (model.Channel, error) {
	if ch, ok := s.channels[base.ChannelID(id)]; ok {
		return ch, nil
	}
	return model.Channel{}, errors.ErrNotFound
}

func (s *telegramEngineStub) GetSession(_ context.Context, chID base.ChannelID, key string) (model.Session, error) {
	if sess, ok := s.sessions[model.SessionRef{ChannelID: chID, SessionID: key}]; ok {
		return sess, nil
	}
	return model.Session{}, errors.ErrNotFound
}

func (s *telegramEngineStub) ListMessages(_ context.Context, chID base.ChannelID, q model.MessageQuery) (model.MessagePage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.queries = append(s.queries, q)
	ref := model.SessionRef{ChannelID: chID, SessionID: q.SessionID}
	if s.callIdx == nil {
		s.callIdx = map[model.SessionRef]map[string]int{}
	}
	if s.callIdx[ref] == nil {
		s.callIdx[ref] = map[string]int{}
	}
	seq := s.pages[ref][q.Before]
	idx := s.callIdx[ref][q.Before]
	if idx < len(seq) {
		s.callIdx[ref][q.Before] = idx + 1
		p := seq[idx]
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
	return model.MessagePage{}, nil
}

func fakeClockPolicy(start time.Time, maxBudget time.Duration) (transcript.RangeFetchPolicy, *[]time.Duration) {
	now := start
	var sleeps []time.Duration
	return transcript.RangeFetchPolicy{
		MaxBudget: maxBudget,
		Now:       func() time.Time { return now },
		Sleep: func(_ context.Context, d time.Duration) error {
			sleeps = append(sleeps, d)
			now = now.Add(d)
			return nil
		},
	}, &sleeps
}

func TestAnalyzeMapW1BBackwardPaging2000MessagesEmptyPageAndSameSecondNumericOrder(t *testing.T) {
	t.Parallel()
	chID := base.NewChannelID()
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	sameSec := t0.Add(999 * time.Second)

	all := make([]model.Message, 0, 2000)
	for i := 1; i <= 2000; i++ {
		ts := t0.Add(time.Duration(i) * time.Second)
		if i == 999 || i == 1000 {
			ts = sameSec
		}
		all = append(all, model.Message{
			ID:         fmt.Sprintf("%d", i),
			ChannelID:  chID,
			SessionID:  "tg_2k",
			SenderID:   "u1",
			SenderName: "Alice",
			Time:       ts,
			Type:       "text",
			Content:    fmt.Sprintf("LINE_%d", i),
		})
	}
	afterEnd := model.Message{
		ID:         "2001",
		ChannelID:  chID,
		SessionID:  "tg_2k",
		SenderID:   "u1",
		SenderName: "Alice",
		Time:       t0.Add(2000*time.Second + 500*time.Microsecond),
		Type:       "text",
		Content:    "LINE_2001_EXCLUDED",
	}

	stub := newSingleTelegramStub(
		model.Channel{ID: chID, Name: "Telegram"},
		model.Session{ID: "tg_2k", ChannelID: chID, Name: "Big Group"},
		map[string][]telegramRangePage{
			"END": {{items: append(append([]model.Message{}, all[1500:2000]...), afterEnd), hasMore: true, beforeCursor: "b3"}},
			"b3":  {{items: []model.Message{}, hasMore: true, beforeCursor: "b2"}},
			"b2":  {{items: all[1000:1500], hasMore: true, beforeCursor: "b1"}},
			"b1":  {{items: all[500:1000], hasMore: true, beforeCursor: "b0"}},
			"b0":  {{items: all[0:500], hasMore: false}},
		},
	)

	var mu sync.Mutex
	var transcripts []string
	llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
		mu.Lock()
		transcripts = append(transcripts, req.Messages[0].Text())
		mu.Unlock()
		return llm.Response{
			Status: "completed",
			Text:   `{"items":[],"chunkSummary":"Chunk read completely."}`,
		}, nil
	})

	svc := analyze.New(stub, stubModels{}, llmStub, nil, nil, nil)
	out, err := svc.Map(t.Context(), analyze.MapInput{
		ChannelID: chID,
		SessionID: "tg_2k",
		Start:     t0.Add(time.Second).Format(time.RFC3339Nano),
		End:       t0.Add(2000 * time.Second).Format(time.RFC3339Nano),
		Prompt:    "Extract",
	})
	if err != nil {
		t.Fatalf("Map failed: %v", err)
	}
	if len(stub.queries) == 0 || stub.queries[0].Before != "END" {
		t.Fatalf("expected first ListMessages query to use Before:\"END\", got %+v", stub.queries)
	}
	if out.Stats.TotalMessages != 2000 || out.Stats.FilteredMessages != 2000 || out.Stats.SucceededMessages != 2000 || out.Stats.FailedMessages != 0 {
		t.Fatalf("expected all 2000 messages succeeded, got stats=%+v", out.Stats)
	}
	if out.Coverage == nil || !out.Coverage.Complete {
		t.Fatalf("expected coverage.complete=true, got %+v", out.Coverage)
	}

	joined := strings.Join(transcripts, "\n")
	if strings.Contains(joined, "LINE_2001_EXCLUDED") {
		t.Fatalf("closed interval [start, end] included afterEnd message")
	}
	idx999 := strings.Index(joined, "LINE_999")
	idx1000 := strings.Index(joined, "LINE_1000")
	if idx999 < 0 || idx1000 < 0 || idx999 >= idx1000 {
		t.Fatalf("same-second order corrupted: idx(LINE_999)=%d idx(LINE_1000)=%d", idx999, idx1000)
	}
}

func TestAnalyzeMapW1BFromBackupConflictNonRetryableAndRateLimit(t *testing.T) {
	t.Parallel()
	chID := base.NewChannelID()
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	okLLM := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
		return llm.Response{Status: "completed", Text: `{"items":[],"chunkSummary":"ok"}`}, nil
	})

	t.Run("from_backup_never_complete_true", func(t *testing.T) {
		t.Parallel()
		stub := newSingleTelegramStub(
			model.Channel{ID: chID, Name: "Telegram"},
			model.Session{ID: "s_bak", ChannelID: chID},
			map[string][]telegramRangePage{
				"END": {{
					items:        []model.Message{{ID: "2", ChannelID: chID, SessionID: "s_bak", SenderID: "u1", Time: t0.Add(2 * time.Minute), Type: "text", Content: "p1"}},
					hasMore:      true,
					beforeCursor: "c1",
				}},
				"c1": {{
					items:      []model.Message{{ID: "1", ChannelID: chID, SessionID: "s_bak", SenderID: "u1", Time: t0.Add(time.Minute), Type: "text", Content: "p2"}},
					hasMore:    false,
					fromBackup: true,
				}},
			},
		)
		svc := analyze.New(stub, stubModels{}, okLLM, nil, nil, nil)
		out, err := svc.Map(t.Context(), analyze.MapInput{
			ChannelID: chID, SessionID: "s_bak",
			Start: t0.Format(time.RFC3339Nano), End: t0.Add(time.Hour).Format(time.RFC3339Nano),
			Prompt: "Extract",
		})
		if err != nil {
			t.Fatalf("Map failed: %v", err)
		}
		if out.Stats.TotalMessages != 2 || out.Coverage == nil || out.Coverage.Complete || out.Coverage.Reason != "from_backup" {
			t.Fatalf("expected 2 msgs with complete=false/from_backup, got stats=%+v cov=%+v", out.Stats, out.Coverage)
		}
	})

	t.Run("mid_page_conflict_retains_read_messages_and_marks_incomplete", func(t *testing.T) {
		t.Parallel()
		stub := newSingleTelegramStub(
			model.Channel{ID: chID, Name: "Telegram"},
			model.Session{ID: "s_conf", ChannelID: chID},
			map[string][]telegramRangePage{
				"END": {{
					items:        []model.Message{{ID: "100", ChannelID: chID, SessionID: "s_conf", SenderID: "u1", Time: t0.Add(5 * time.Minute), Type: "text", Content: "kept"}},
					hasMore:      true,
					beforeCursor: "c1",
				}},
				"c1": {{err: errors.ErrConflict.New("Message source changed")}},
			},
		)
		svc := analyze.New(stub, stubModels{}, okLLM, nil, nil, nil)
		out, err := svc.Map(t.Context(), analyze.MapInput{
			ChannelID: chID, SessionID: "s_conf",
			Start: t0.Format(time.RFC3339Nano), End: t0.Add(time.Hour).Format(time.RFC3339Nano),
			Prompt: "Extract",
		})
		if err != nil {
			t.Fatalf("mid-page ErrConflict must not drop read messages: %v", err)
		}
		if out.Stats.TotalMessages != 1 || out.Stats.SucceededMessages != 1 {
			t.Fatalf("expected 1 retained message processed, got %+v", out.Stats)
		}
		if out.Coverage == nil || out.Coverage.Complete || out.Coverage.Reason != "source_conflict" || out.Coverage.ActualStart != t0.Add(5*time.Minute).Format(time.RFC3339Nano) {
			t.Fatalf("unexpected coverage on ErrConflict: %+v", out.Coverage)
		}
	})

	t.Run("action_required_and_channel_offline_never_retry", func(t *testing.T) {
		t.Parallel()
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
					jsontext.Value(`{"reason":"action_required","retryAfterSeconds":10}`),
					"login required",
				),
				wantReason: "action_required",
			},
			{
				name:       "channel_offline",
				err:        model.ErrChannelOffline.Wrap(errors.ErrUnavailable, "offline"),
				wantReason: "channel_offline",
			},
		} {
			stub := newSingleTelegramStub(
				model.Channel{ID: chID, Name: "Telegram"},
				model.Session{ID: "s_" + tc.name, ChannelID: chID},
				map[string][]telegramRangePage{"END": {{err: tc.err}}},
			)
			policy, sleeps := fakeClockPolicy(t0, 180*time.Second)
			svc := analyze.New(stub, stubModels{}, okLLM, nil, nil, nil)
			svc.SetRangeFetchPolicy(policy)
			out, err := svc.Map(t.Context(), analyze.MapInput{
				ChannelID: chID, SessionID: "s_" + tc.name,
				Start: t0.Format(time.RFC3339Nano), End: t0.Add(time.Hour).Format(time.RFC3339Nano),
				Prompt: "Extract",
			})
			if err == nil || len(stub.queries) != 1 || len(*sleeps) != 0 {
				t.Fatalf("%s: expected 1 attempt with 0 retries, got queries=%d sleeps=%v err=%v", tc.name, len(stub.queries), *sleeps, err)
			}
			if out.Coverage == nil || out.Coverage.Complete || out.Coverage.Reason != tc.wantReason {
				t.Fatalf("%s: expected complete=false reason=%q, got %+v", tc.name, tc.wantReason, out.Coverage)
			}
		}
	})

	t.Run("retry_after_seconds_waits_and_stops_when_over_budget", func(t *testing.T) {
		t.Parallel()
		rateErr := channelclient.RemoteHTTPError(
			http.StatusServiceUnavailable,
			"common.unavailable",
			jsontext.Value(`{"reason":"rate_limited","retryAfterSeconds":30}`),
			"flood wait",
		)
		stub := newSingleTelegramStub(
			model.Channel{ID: chID, Name: "Telegram"},
			model.Session{ID: "s_rl", ChannelID: chID},
			map[string][]telegramRangePage{
				"END": {
					{err: rateErr},
					{
						items:        []model.Message{{ID: "2", ChannelID: chID, SessionID: "s_rl", SenderID: "u1", Time: t0.Add(10 * time.Minute), Type: "text", Content: "p1"}},
						hasMore:      true,
						beforeCursor: "c1",
					},
				},
				"c1": {{err: rateErr}},
			},
		)
		policy, sleeps := fakeClockPolicy(t0, 45*time.Second)
		svc := analyze.New(stub, stubModels{}, okLLM, nil, nil, nil)
		svc.SetRangeFetchPolicy(policy)
		out, err := svc.Map(t.Context(), analyze.MapInput{
			ChannelID: chID, SessionID: "s_rl",
			Start: t0.Format(time.RFC3339Nano), End: t0.Add(time.Hour).Format(time.RFC3339Nano),
			Prompt: "Extract",
		})
		if err != nil {
			t.Fatalf("expected partial messages retained, got err=%v", err)
		}
		if len(*sleeps) != 1 || (*sleeps)[0] != 30*time.Second {
			t.Fatalf("expected exactly one 30s sleep before budget stop, got %v", *sleeps)
		}
		if len(stub.queries) != 3 {
			t.Fatalf("expected 3 queries (fail, ok, fail-stop), got %d", len(stub.queries))
		}
		if out.Stats.TotalMessages != 1 || out.Coverage == nil || out.Coverage.Complete || out.Coverage.Reason != "rate_limited" {
			t.Fatalf("unexpected result: stats=%+v cov=%+v", out.Stats, out.Coverage)
		}
	})
}

func TestAnalyzeMapW1BRetriesTenUnavailableBeforeSuccess(t *testing.T) {
	t.Parallel()
	chID := base.NewChannelID()
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

	seq := make([]telegramRangePage, 0, 11)
	for range 10 {
		seq = append(seq, telegramRangePage{err: errors.ErrUnavailable.New("backfill in progress")})
	}
	seq = append(seq, telegramRangePage{
		items: []model.Message{{
			ID: "m1", ChannelID: chID, SessionID: "tg_backfill",
			SenderID: "u1", SenderName: "Alice", Time: t0, Type: "text", Content: "hello",
		}},
		hasMore: false,
	})
	stub := newSingleTelegramStub(
		model.Channel{ID: chID, Name: "Telegram"},
		model.Session{ID: "tg_backfill", ChannelID: chID, Name: "Backfill"},
		map[string][]telegramRangePage{"END": seq},
	)
	llmStub := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
		return llm.Response{Status: "completed", Text: `{"items":[],"chunkSummary":"ok"}`}, nil
	})
	svc := analyze.New(stub, stubModels{}, llmStub, nil, nil, nil)
	policy, sleeps := fakeClockPolicy(t0, 180*time.Second)
	svc.SetRangeFetchPolicy(policy)
	out, err := svc.Map(t.Context(), analyze.MapInput{
		ChannelID: chID,
		SessionID: "tg_backfill",
		Start:     t0.Add(-time.Second).Format(time.RFC3339Nano),
		End:       t0.Add(time.Second).Format(time.RFC3339Nano),
		Prompt:    "Extract",
	})
	if err != nil {
		t.Fatalf("Map should succeed after 10 transient ErrUnavailable retries, got err: %v", err)
	}
	if out.Stats.TotalMessages != 1 {
		t.Fatalf("expected 1 message after backfill recovery, got %+v", out.Stats)
	}
	if out.Coverage == nil || !out.Coverage.Complete {
		t.Fatalf("expected coverage.complete=true after backfill recovery, got %+v", out.Coverage)
	}
	if len(*sleeps) != 10 || (*sleeps)[0] != 500*time.Millisecond || (*sleeps)[1] != time.Second || (*sleeps)[2] != 2*time.Second || (*sleeps)[9] != 2*time.Second {
		t.Fatalf("unexpected retry backoff sequence: %v", *sleeps)
	}
}

func TestAnalyzeMapW1BMultiSessionSharedBudgetAndPerSessionCoverage(t *testing.T) {
	t.Parallel()
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "telegram", "w1b-multi")
		if err != nil {
			t.Fatal(err)
		}
		tablePath := "/collections/TG/W1BMulti"
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "Topic", "kind": "text", "primary": true},
				{"name": "message", "kind": "message"}
			]
		}`, tablePath)), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable: %+v %v", res, err)
		}

		t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
		ref1 := model.SessionRef{ChannelID: ch.ID, SessionID: "s_ok"}
		ref2 := model.SessionRef{ChannelID: ch.ID, SessionID: "s_budget_cut"}
		ref3 := model.SessionRef{ChannelID: ch.ID, SessionID: "s_backup"}

		rate20 := channelclient.RemoteHTTPError(http.StatusServiceUnavailable, "common.unavailable", jsontext.Value(`{"retryAfterSeconds":20}`), "wait 20s")
		stub := &telegramEngineStub{
			channels: map[base.ChannelID]model.Channel{ch.ID: ch},
			sessions: map[model.SessionRef]model.Session{
				ref1: {ID: "s_ok", ChannelID: ch.ID, Name: "OK"},
				ref2: {ID: "s_budget_cut", ChannelID: ch.ID, Name: "BudgetCut"},
				ref3: {ID: "s_backup", ChannelID: ch.ID, Name: "Backup"},
			},
			pages: map[model.SessionRef]map[string][]telegramRangePage{
				ref1: {
					"END": {
						{err: rate20},
						{items: []model.Message{{ID: "1", ChannelID: ch.ID, SessionID: "s_ok", SenderID: "u1", Time: t0.Add(time.Minute), Type: "text", Content: "ok1"}}},
					},
				},
				ref2: {
					"END": {{
						items:        []model.Message{{ID: "2", ChannelID: ch.ID, SessionID: "s_budget_cut", SenderID: "u1", Time: t0.Add(2 * time.Minute), Type: "text", Content: "partial2"}},
						hasMore:      true,
						beforeCursor: "c1",
					}},
					"c1": {{err: rate20}},
				},
				ref3: {
					"END": {{
						items:      []model.Message{{ID: "3", ChannelID: ch.ID, SessionID: "s_backup", SenderID: "u1", Time: t0.Add(3 * time.Minute), Type: "text", Content: "bak3"}},
						fromBackup: true,
					}},
				},
			},
		}
		okLLM := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
			return llm.Response{Status: "completed", Text: `{"items":[{"Topic":"T","message":"#1"}],"chunkSummary":"ok"}`}, nil
		})
		policy, sleeps := fakeClockPolicy(t0, 25*time.Second)
		svc := analyze.New(stub, stubModels{}, okLLM, ws, nil, nil)
		svc.SetRangeFetchPolicy(policy)

		collector := model.NewRunCollector()
		out, err := svc.Map(model.WithRunCollector(adminCtx, collector), analyze.MapInput{
			Sessions: []analyze.MapSessionRef{
				{ChannelID: ch.ID, SessionID: "s_ok"},
				{ChannelID: ch.ID, SessionID: "s_budget_cut"},
				{ChannelID: ch.ID, SessionID: "s_backup"},
			},
			Start:  t0.Format(time.RFC3339Nano),
			End:    t0.Add(time.Hour).Format(time.RFC3339Nano),
			Prompt: "Extract",
			Table:  tablePath,
		})
		if err != nil {
			t.Fatalf("multi-session Map failed: %v", err)
		}
		if len(*sleeps) != 1 || (*sleeps)[0] != 20*time.Second {
			t.Fatalf("expected shared budget to allow only 1 sleep of 20s across sessions, got %v", *sleeps)
		}
		if len(out.SessionCoverages) != 3 {
			t.Fatalf("expected 3 sessionCoverages, got %+v", out.SessionCoverages)
		}
		if !out.SessionCoverages[0].Coverage.Complete {
			t.Fatalf("s_ok should be complete=true, got %+v", out.SessionCoverages[0])
		}
		if out.SessionCoverages[1].Coverage.Complete || out.SessionCoverages[1].Coverage.Reason != "rate_limited" {
			t.Fatalf("s_budget_cut should be incomplete/rate_limited, got %+v", out.SessionCoverages[1])
		}
		if out.SessionCoverages[2].Coverage.Complete || out.SessionCoverages[2].Coverage.Reason != "from_backup" {
			t.Fatalf("s_backup should be incomplete/from_backup, got %+v", out.SessionCoverages[2])
		}
		if out.Coverage == nil || out.Coverage.Complete {
			t.Fatalf("aggregate coverage must be complete=false when any session is incomplete, got %+v", out.Coverage)
		}
		if out.RunTotals == nil || out.RunTotals.RawMessages != 3 || out.RunTotals.SucceededMessages != 3 {
			t.Fatalf("unexpected runTotals: %+v", out.RunTotals)
		}
	})
}

func TestAnalyzeMapW1BNetGapsReduceAcrossRetriesInSameRun(t *testing.T) {
	t.Parallel()
	chID := base.NewChannelID()
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

	msgs := make([]model.Message, 0, 412)
	msgs = append(msgs,
		model.Message{ID: "noise_1", ChannelID: chID, SessionID: "tg_gap", Time: t0, Type: "system", Content: "joined"},
		model.Message{ID: "noise_2", ChannelID: chID, SessionID: "tg_gap", Time: t0, Type: "text", Content: "   "},
	)
	for i := 1; i <= 410; i++ {
		msgs = append(msgs, model.Message{
			ID:         fmt.Sprintf("m_%03d", i),
			ChannelID:  chID,
			SessionID:  "tg_gap",
			SenderID:   "u1",
			SenderName: "Alice",
			Time:       t0.Add(time.Duration(i) * time.Second),
			Type:       "text",
			Content:    fmt.Sprintf("message %d", i),
		})
	}
	ch := &stubChannels{
		ch:       model.Channel{ID: chID, Name: "Telegram"},
		sess:     model.Session{ID: "tg_gap", ChannelID: chID, Name: "GapRoom"},
		messages: msgs,
		pageSize: 500,
	}

	var phase atomic.Int32
	llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
		switch phase.Load() {
		case 1, 2:
			return llm.Response{}, errors.ErrInternal.New("upstream 400")
		case 3:
			txt := req.Messages[0].Text()
			if strings.Contains(txt, "message 1\n") || strings.Contains(txt, "message 199") {
				return llm.Response{}, errors.ErrInternal.New("poison 199")
			}
			return llm.Response{Status: "completed", Text: `{"items":[],"chunkSummary":"recovered 211"}`}, nil
		}
		return llm.Response{Status: "completed", Text: `{"items":[],"chunkSummary":"ok"}`}, nil
	})

	collector := model.NewRunCollector()
	ctx := model.WithRunCollector(t.Context(), collector)
	svc := analyze.New(ch, stubModels{}, llmStub, nil, nil, nil)
	svc.SetChunkBudget(200000)

	phase.Store(1)
	out1, err := svc.Map(ctx, analyze.MapInput{
		ChannelID: chID, SessionID: "tg_gap",
		Start: t0.Format(time.RFC3339Nano), End: t0.Add(500 * time.Second).Format(time.RFC3339Nano),
		Prompt: "Extract",
	})
	if err != nil {
		t.Fatalf("call 1: %v", err)
	}
	if out1.Stats.SucceededMessages != 0 || out1.Stats.FailedMessages != 410 {
		t.Fatalf("call 1 stats = %+v, want succeeded=0 failed=410", out1.Stats)
	}
	if out1.RunTotals == nil || *out1.RunTotals != (model.RunCoverageTotals{RawMessages: 412, FilteredNoise: 2, SucceededMessages: 0, FailedMessages: 410}) {
		t.Fatalf("call 1 runTotals = %+v", out1.RunTotals)
	}

	phase.Store(2)
	out2, err := svc.Map(ctx, analyze.MapInput{
		ChannelID: chID, SessionID: "tg_gap",
		Start: t0.Format(time.RFC3339Nano), End: t0.Add(500 * time.Second).Format(time.RFC3339Nano),
		Prompt: "Extract",
	})
	if err != nil {
		t.Fatalf("call 2: %v", err)
	}
	if out2.RunTotals == nil || *out2.RunTotals != (model.RunCoverageTotals{RawMessages: 412, FilteredNoise: 2, SucceededMessages: 0, FailedMessages: 410}) {
		t.Fatalf("call 2 runTotals should deduplicate, got %+v", out2.RunTotals)
	}
	if len(out2.NetGaps) != 1 || out2.NetGaps[0].StartMsgID != "m_001" || out2.NetGaps[0].EndMsgID != "m_410" {
		t.Fatalf("call 2 netGaps = %+v", out2.NetGaps)
	}

	phase.Store(3)
	if _, err := svc.Map(ctx, analyze.MapInput{
		ChannelID: chID, SessionID: "tg_gap",
		Start: t0.Add(time.Second).Format(time.RFC3339Nano), End: t0.Add(199 * time.Second).Format(time.RFC3339Nano),
		Prompt: "Extract",
	}); err != nil {
		t.Fatalf("call 3a: %v", err)
	}
	out3b, err := svc.Map(ctx, analyze.MapInput{
		ChannelID: chID, SessionID: "tg_gap",
		Start: t0.Add(200 * time.Second).Format(time.RFC3339Nano), End: t0.Add(410 * time.Second).Format(time.RFC3339Nano),
		Prompt: "Extract",
	})
	if err != nil {
		t.Fatalf("call 3b: %v", err)
	}

	wantTotals := model.RunCoverageTotals{RawMessages: 412, FilteredNoise: 2, SucceededMessages: 211, FailedMessages: 199}
	if out3b.Stats.SucceededMessages != 211 || out3b.Stats.FailedMessages != 0 {
		t.Fatalf("call 3b stats = %+v, want succeeded=211 failed=0", out3b.Stats)
	}
	if out3b.RunTotals == nil || *out3b.RunTotals != wantTotals {
		t.Fatalf("call 3b runTotals = %+v, want %+v", out3b.RunTotals, wantTotals)
	}
	if len(out3b.NetGaps) != 1 || out3b.NetGaps[0].StartMsgID != "m_001" || out3b.NetGaps[0].EndMsgID != "m_199" {
		t.Fatalf("call 3b netGaps = %+v, want single 199-msg gap m_001..m_199", out3b.NetGaps)
	}

	facts := collector.Facts()
	if facts.CoverageTotals == nil || *facts.CoverageTotals != wantTotals {
		t.Fatalf("RunFacts.CoverageTotals = %+v, want %+v", facts.CoverageTotals, wantTotals)
	}
	if len(facts.Gaps) != 1 || facts.Gaps[0].StartMsgID != "m_001" || facts.Gaps[0].EndMsgID != "m_199" {
		t.Fatalf("expected RunFacts.Gaps to reduce to single 199-msg net gap m_001..m_199, got %+v", facts.Gaps)
	}
}

func TestAnalyzeMapW1BBackwardVsForwardParityOnRealBackupDB(t *testing.T) {
	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, cfg database.Config) {
		ctx := t.Context()
		h, err := database.Open(ctx, cfg, zerolog.Nop())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = h.Close() })
		if err := db.InitBackup(ctx, h); err != nil {
			t.Fatal(err)
		}
		store := db.New(h)
		chID := base.NewChannelID()
		t0 := time.Date(2026, 12, 5, 8, 0, 0, 0, time.UTC)

		for i := 1; i <= 65; i++ {
			ts := t0.Add(time.Duration(i) * time.Second)
			if i == 20 || i == 21 || i == 22 {
				ts = t0.Add(20 * time.Second)
			}
			if err := store.SaveMessage(ctx, model.Message{
				ID:         fmt.Sprintf("msg_%03d", i),
				ChannelID:  chID,
				SessionID:  "parity_room",
				SenderID:   "u1",
				SenderName: "Alice",
				Time:       ts,
				Type:       "text",
				Content:    fmt.Sprintf("body %d", i),
			}); err != nil {
				t.Fatalf("SaveMessage %d: %v", i, err)
			}
		}

		startISO := t0.Add(time.Second).Format(time.RFC3339Nano)
		endISO := t0.Add(66 * time.Second).Format(time.RFC3339Nano)

		var fwdIDs []string
		after := ""
		for {
			page, err := store.StoredMessages(ctx, chID, model.MessageQuery{
				SessionID: "parity_room", Start: startISO, End: endISO, After: after, Limit: 20,
			})
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range page.Items {
				fwdIDs = append(fwdIDs, m.ID)
			}
			if !page.Pagination.HasMoreAfter || page.Pagination.AfterCursor == "" {
				break
			}
			after = page.Pagination.AfterCursor
		}

		res, err := transcript.FetchRange(ctx, func(callCtx context.Context, q model.MessageQuery) (model.MessagePage, error) {
			return store.StoredMessages(callCtx, chID, q)
		}, transcript.RangeFetchOptions{
			Query: model.MessageQuery{SessionID: "parity_room", Start: startISO, End: endISO},
			Limit: 20,
		})
		if err != nil {
			t.Fatal(err)
		}
		if !res.Coverage.Complete {
			t.Fatalf("expected complete=true on non-backup-flagged StoredMessages, got %+v", res.Coverage)
		}
		if len(res.Messages) != len(fwdIDs) || len(fwdIDs) != 65 {
			t.Fatalf("backward len=%d != forward len=%d", len(res.Messages), len(fwdIDs))
		}
		for i := range fwdIDs {
			if res.Messages[i].ID != fwdIDs[i] {
				t.Fatalf("order mismatch at index %d: backward=%q forward=%q", i, res.Messages[i].ID, fwdIDs[i])
			}
		}
	})
}
