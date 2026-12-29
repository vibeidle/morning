package analyze_test

import (
	"context"
	"encoding/json/jsontext"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/analyze"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	"github.com/vibeidle/morning/pkg/database"
)

func buildW2AChunkedMessages(chID base.ChannelID, sessionID string, chunkSizes []int) ([]model.Message, time.Time, time.Time, int64) {
	t0 := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	maxSize := 0
	for _, s := range chunkSizes {
		if s > maxSize {
			maxSize = s
		}
	}
	var msgs []model.Message
	var maxChunkTokens int64
	seq := 0
	for ci, size := range chunkSizes {
		// Place each chunk on its own day separated by >4h so PartitionMessagesInLocation splits cleanly between chunks.
		chunkStart := t0.Add(time.Duration(ci) * 24 * time.Hour)
		pad := ""
		if size > 0 && size < maxSize {
			// Ensure smaller chunks still reach >=65% of maxChunkTokens so day boundaries trigger a clean split.
			ratio := max(maxSize/size, 1)
			pad = " " + strings.Repeat("paddingword ", ratio*8)
		}
		var chunkTok int64
		for j := range size {
			seq++
			m := model.Message{
				ID:         fmt.Sprintf("c%02d_m%04d", ci, j),
				ChannelID:  chID,
				SessionID:  sessionID,
				SenderID:   "u1",
				SenderName: "Alice",
				Time:       chunkStart.Add(time.Duration(j) * time.Second),
				Type:       "text",
				Content:    fmt.Sprintf("W2A_TOKEN_%02d_%04d discussion item %d%s", ci, j, seq, pad),
			}
			chunkTok += analyze.EstimateMessageTokens(m)
			msgs = append(msgs, m)
		}
		if chunkTok > maxChunkTokens {
			maxChunkTokens = chunkTok
		}
	}
	budget := max(maxChunkTokens+100, 1000)
	return msgs, t0.Add(-time.Minute), msgs[len(msgs)-1].Time.Add(time.Minute), budget
}

func countTranscriptMessages(transcript string) int {
	n := 0
	for line := range strings.SplitSeq(transcript, "\n") {
		if strings.HasPrefix(line, "⟦") {
			n++
		}
	}
	return n
}

func makeUpstream400Err(reqID string) error {
	return llm.ErrResponse.NewParams(
		"Model provider returned HTTP {httpStatus} (code={code}, type={type}, requestID={requestID})",
		map[string]any{
			"httpStatus": 400,
			"code":       "upstream_error",
			"type":       "upstream_error",
			"requestID":  reqID,
		},
	)
}

func TestAnalyzeMapW2APoisonBisectionMatrix(t *testing.T) {
	t.Parallel()

	type matrixCase struct {
		name           string
		chunkSizes     []int
		poisonTokens   []string
		useHTTPServer  bool
		returnErr      func() error
		wantMinSucc    int
		wantMaxFail    int
		wantFailedSubs int
	}

	cases := []matrixCase{
		{
			name:           "first_message_content_filter",
			chunkSizes:     []int{400, 400},
			poisonTokens:   []string{"W2A_TOKEN_01_0000"},
			returnErr:      func() error { return llm.ErrContentFilter.New("") },
			wantMinSucc:    400 + 384,
			wantMaxFail:    16,
			wantFailedSubs: 1,
		},
		{
			name:           "middle_message_http400_upstream_error",
			chunkSizes:     []int{400, 400},
			poisonTokens:   []string{"W2A_TOKEN_01_0173"},
			useHTTPServer:  true,
			wantMinSucc:    400 + 384,
			wantMaxFail:    16,
			wantFailedSubs: 1,
		},
		{
			name:           "straddling_midpoint_index_199",
			chunkSizes:     []int{400, 400},
			poisonTokens:   []string{"W2A_TOKEN_01_0199"},
			returnErr:      func() error { return makeUpstream400Err("req_mid") },
			wantMinSucc:    400 + 384,
			wantMaxFail:    16,
			wantFailedSubs: 1,
		},
		{
			name:           "two_scattered_poisons",
			chunkSizes:     []int{400, 400},
			poisonTokens:   []string{"W2A_TOKEN_01_0010", "W2A_TOKEN_01_0350"},
			returnErr:      func() error { return llm.ErrContentFilter.New("") },
			wantMinSucc:    400 + 368,
			wantMaxFail:    32,
			wantFailedSubs: 2,
		},
		{
			name:           "single_chunk_total_1_with_one_poison",
			chunkSizes:     []int{400},
			poisonTokens:   []string{"W2A_TOKEN_00_0050"},
			returnErr:      func() error { return makeUpstream400Err("req_single_1") },
			wantMinSucc:    384,
			wantMaxFail:    16,
			wantFailedSubs: 1,
		},
		{
			name:           "single_chunk_total_1_with_two_scattered_poisons",
			chunkSizes:     []int{400},
			poisonTokens:   []string{"W2A_TOKEN_00_0010", "W2A_TOKEN_00_0350"},
			returnErr:      func() error { return makeUpstream400Err("req_single_2") },
			wantMinSucc:    368,
			wantMaxFail:    32,
			wantFailedSubs: 2,
		},
		{
			name:           "total_32_chunks_with_one_poison",
			chunkSizes:     append(slices.Repeat([]int{20}, 31), 400),
			poisonTokens:   []string{"W2A_TOKEN_31_0250"},
			returnErr:      func() error { return llm.ErrContentFilter.New("") },
			wantMinSucc:    31*20 + 384,
			wantMaxFail:    16,
			wantFailedSubs: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
				adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
				collector := model.NewRunCollector()
				ctx := model.WithRunCollector(adminCtx, collector)

				ws := workspace.New(store, nil)
				ch, err := store.EnsureChannel(ctx, "telegram", "w2a-"+tc.name)
				if err != nil {
					t.Fatal(err)
				}
				tablePath := "/collections/Telegram/W2A/" + tc.name
				createBody := fmt.Sprintf(`{
					"path": %q,
					"fields": [
						{"name": "主题", "kind": "text", "primary": true},
						{"name": "message", "kind": "message"}
					]
				}`, tablePath)
				if res, err := ws.CreateTable(ctx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
					t.Fatalf("CreateTable: %+v %v", res, err)
				}

				msgs, start, end, budget := buildW2AChunkedMessages(ch.ID, "grp_poison", tc.chunkSizes)
				// Ensure PartitionMessagesInLocation creates exactly len(tc.chunkSizes) chunks by setting chunkBudget to fit one chunk at >=60% fill.
				// Use 1.2x per-chunk tokens so day boundaries trigger splits between chunks while each 400-msg day stays 1 chunk.
				chunkBudget := int64(float64(budget) * 1.15)

				var llmClient analyze.LLMClient
				var models analyze.ModelSelector = stubModels{}
				var totalCalls atomic.Int32
				var srv *httptest.Server

				hasPoison := func(text string) bool {
					for _, tok := range tc.poisonTokens {
						if strings.Contains(text, tok) {
							return true
						}
					}
					return false
				}

				if tc.useHTTPServer {
					srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						totalCalls.Add(1)
						bodyBytes, _ := io.ReadAll(r.Body)
						w.Header().Set("Content-Type", "application/json")
						if hasPoison(string(bodyBytes)) {
							w.Header().Set("x-request-id", "req_poison_http_1")
							w.WriteHeader(http.StatusBadRequest)
							_, _ = io.WriteString(w, `{"error":{"code":"upstream_error","type":"upstream_error","message":"SECRET_POISON_PAYLOAD_999"}}`)
							return
						}
						idx := totalCalls.Load()
						_, _ = fmt.Fprintf(w, `{"choices":[{"message":{"content":"{\"chunkSummary\":\"Recovered clean slice.\",\"items\":[{\"主题\":\"slice-%d\",\"message\":\"#1\"}]}"},"finish_reason":"stop"}]}`, idx)
					}))
					defer srv.Close()
					models = v061HTTPModels{baseURL: srv.URL}
					llmClient = llm.New(srv.Client(), nil)
				} else {
					llmClient = funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
						idx := totalCalls.Add(1)
						txt := req.Messages[0].Text()
						if hasPoison(txt) {
							return llm.Response{}, tc.returnErr()
						}
						return llm.Response{
							Status: "completed",
							Text:   fmt.Sprintf(`{"chunkSummary":"Extracted clean sub-chunk.","items":[{"主题":"slice-%d","message":"#1"}]}`, idx),
						}, nil
					})
				}

				svc := analyze.New(
					&stubChannels{ch: ch, sess: model.Session{ID: "grp_poison", ChannelID: ch.ID, Name: "PoisonGroup"}, messages: msgs},
					models, llmClient, ws, nil, nil,
				)
				svc.SetChunkBudget(chunkBudget)
				svc.SetRetryBackoffs(0, 0)

				out, err := svc.Map(ctx, analyze.MapInput{
					ChannelID:      ch.ID,
					SessionID:      "grp_poison",
					Start:          start.Format(time.RFC3339Nano),
					End:            end.Format(time.RFC3339Nano),
					Prompt:         "Extract topics",
					Table:          tablePath,
					MaxConcurrency: 4,
				})
				if err != nil {
					t.Fatalf("Map returned error: %v", err)
				}

				totalMsgs := len(msgs)
				if out.Stats.TotalChunks != len(tc.chunkSizes) {
					t.Fatalf("expected %d initial chunks, got %d", len(tc.chunkSizes), out.Stats.TotalChunks)
				}
				if out.Stats.SucceededMessages < tc.wantMinSucc {
					t.Fatalf("SucceededMessages = %d, want >= %d (stats=%+v, failed=%+v)", out.Stats.SucceededMessages, tc.wantMinSucc, out.Stats, out.FailedChunks)
				}
				if out.Stats.FailedMessages > tc.wantMaxFail || out.Stats.FailedMessages == 0 {
					t.Fatalf("FailedMessages = %d, want in (0, %d] (failed=%+v)", out.Stats.FailedMessages, tc.wantMaxFail, out.FailedChunks)
				}
				if out.Stats.SucceededMessages+out.Stats.FailedMessages != totalMsgs {
					t.Fatalf("SucceededMessages(%d) + FailedMessages(%d) != totalMsgs(%d)", out.Stats.SucceededMessages, out.Stats.FailedMessages, totalMsgs)
				}
				if len(out.FailedChunks) != tc.wantFailedSubs {
					t.Fatalf("len(FailedChunks) = %d, want %d; got %+v", len(out.FailedChunks), tc.wantFailedSubs, out.FailedChunks)
				}
				for _, fc := range out.FailedChunks {
					if fc.MessageCount > 16 || fc.MessageCount <= 0 {
						t.Fatalf("minimal failed sub-chunk MessageCount = %d, want in (0, 16]: %+v", fc.MessageCount, fc)
					}
					if tc.useHTTPServer {
						if strings.Contains(fc.Error, "SECRET_POISON_PAYLOAD_999") {
							t.Fatalf("failed chunk error leaked upstream message: %s", fc.Error)
						}
						if !strings.Contains(fc.Error, "upstream_error") || !strings.Contains(fc.Error, "req_poison_http_1") {
							t.Fatalf("failed chunk error missing structured metadata: %s", fc.Error)
						}
					}
				}
				if out.InsertedRows == nil || *out.InsertedRows == 0 {
					t.Fatalf("expected recovered sub-chunk rows written to table, got InsertedRows=%v", out.InsertedRows)
				}
				if out.RunTotals == nil {
					t.Fatal("expected non-nil RunTotals")
				}
				if out.RunTotals.RawMessages != totalMsgs || out.RunTotals.SucceededMessages != out.Stats.SucceededMessages || out.RunTotals.FailedMessages != out.Stats.FailedMessages {
					t.Fatalf("RunTotals mismatch: got %+v, stats=%+v", out.RunTotals, out.Stats)
				}
				if len(out.NetGaps) != tc.wantFailedSubs {
					t.Fatalf("len(NetGaps) = %d, want %d; gaps=%+v", len(out.NetGaps), tc.wantFailedSubs, out.NetGaps)
				}
				if totalCalls.Load() > 200 {
					t.Fatalf("total calls %d exceeded 200 workUnitBudget", totalCalls.Load())
				}
			})
		})
	}
}

func TestAnalyzeMapW2ASystemicAll400CircuitBreaker(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name       string
		chunkCount int
	}{
		{name: "single_chunk_all_400", chunkCount: 1},
		{name: "eight_chunks_all_400", chunkCount: 8},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			chID := base.NewChannelID()
			sizes := slices.Repeat([]int{400}, tc.chunkCount)
			msgs, start, end, budget := buildW2AChunkedMessages(chID, "grp_sys400", sizes)
			chunkBudget := int64(float64(budget) * 1.15)

			var mu sync.Mutex
			var calls int
			minMsgCount := 999999
			llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				n := countTranscriptMessages(req.Messages[0].Text())
				mu.Lock()
				calls++
				if n < minMsgCount {
					minMsgCount = n
				}
				mu.Unlock()
				return llm.Response{}, makeUpstream400Err("req_sys_400")
			})

			collector := model.NewRunCollector()
			ctx := model.WithRunCollector(t.Context(), collector)
			svc := analyze.New(
				&stubChannels{ch: model.Channel{ID: chID, Name: "Telegram"}, sess: model.Session{ID: "grp_sys400", ChannelID: chID}, messages: msgs},
				stubModels{}, llmStub, nil, nil, nil,
			)
			svc.SetChunkBudget(chunkBudget)
			svc.SetRetryBackoffs(0, 0)

			out, err := svc.Map(ctx, analyze.MapInput{
				ChannelID:      chID,
				SessionID:      "grp_sys400",
				Start:          start.Format(time.RFC3339Nano),
				End:            end.Format(time.RFC3339Nano),
				Prompt:         "Extract",
				MaxConcurrency: 4,
			})
			if err != nil {
				t.Fatalf("Map returned error: %v", err)
			}
			if out.Stats.TotalChunks != tc.chunkCount {
				t.Fatalf("TotalChunks = %d, want %d", out.Stats.TotalChunks, tc.chunkCount)
			}
			extraCalls := calls - tc.chunkCount
			if extraCalls <= 0 || extraCalls > 6 {
				t.Fatalf("Phase 2 extra calls = %d (total=%d, initial=%d), want in (0, 6]", extraCalls, calls, tc.chunkCount)
			}
			// 400 -> depth 1 (200) -> depth 2 (100): must probe up to depth 2 and never split below 100 msgs (depth > 2).
			if minMsgCount != 100 {
				t.Fatalf("zero-success probe smallest sub-chunk had %d messages (want exactly 100 for 2-level probe)", minMsgCount)
			}
			if out.Stats.SucceededMessages != 0 || out.Stats.FailedMessages != len(msgs) {
				t.Fatalf("expected 0 succeeded / %d failed, got stats=%+v", len(msgs), out.Stats)
			}
			if len(out.FailedChunks) != tc.chunkCount {
				t.Fatalf("expected %d original failed chunks on systemic abort, got %d: %+v", tc.chunkCount, len(out.FailedChunks), out.FailedChunks)
			}
			if out.RunTotals == nil || out.RunTotals.FailedMessages != len(msgs) || out.RunTotals.SucceededMessages != 0 {
				t.Fatalf("unexpected RunTotals: %+v", out.RunTotals)
			}
		})
	}
}

func TestAnalyzeMapW2ABudgetAndAuth400Guards(t *testing.T) {
	t.Parallel()

	t.Run("work_budget_strictly_caps_poison_splits", func(t *testing.T) {
		t.Parallel()
		chID := base.NewChannelID()
		// 196 initial chunks (195 clean of 4 msgs + 1 poison chunk of 400 msgs), leaving only 4 units in 200-unit budget.
		sizes := make([]int, 196)
		for i := range 195 {
			sizes[i] = 4
		}
		sizes[195] = 400
		msgs, start, end, budget := buildW2AChunkedMessages(chID, "grp_budget", sizes)
		chunkBudget := int64(float64(budget) * 1.15)

		var calls atomic.Int32
		llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
			calls.Add(1)
			if strings.Contains(req.Messages[0].Text(), "W2A_TOKEN_195_0000") {
				return llm.Response{}, llm.ErrContentFilter.New("")
			}
			return llm.Response{
				Status: "completed",
				Text:   `{"chunkSummary":"OK","items":[{"title":"ok","content":"ok"}]}`,
			}, nil
		})

		svc := analyze.New(
			&stubChannels{ch: model.Channel{ID: chID, Name: "Telegram"}, sess: model.Session{ID: "grp_budget", ChannelID: chID}, messages: msgs},
			stubModels{}, llmStub, nil, nil, nil,
		)
		svc.SetChunkBudget(chunkBudget)
		svc.SetRetryBackoffs(0, 0)

		out, err := svc.Map(t.Context(), analyze.MapInput{
			ChannelID:      chID,
			SessionID:      "grp_budget",
			Start:          start.Format(time.RFC3339Nano),
			End:            end.Format(time.RFC3339Nano),
			Prompt:         "Extract",
			MaxConcurrency: 8,
		})
		if err != nil {
			t.Fatalf("Map returned error: %v", err)
		}
		if calls.Load() > 200 {
			t.Fatalf("total calls = %d, exceeded maxMapWorkUnits=200", calls.Load())
		}
		// 4 extra units = 2 splits (400->200+200, 200->100+100), so 300 of the 400 messages are recovered and 100 fail.
		wantSucceeded := 195*4 + 300
		if out.Stats.SucceededMessages != wantSucceeded || out.Stats.FailedMessages != 100 {
			t.Fatalf("expected succeeded=%d failed=100 under tight 200-unit budget, got stats=%+v", wantSucceeded, out.Stats)
		}
	})

	t.Run("http_400_auth_error_does_not_poison_split", func(t *testing.T) {
		t.Parallel()
		chID := base.NewChannelID()
		msgs, start, end, budget := buildW2AChunkedMessages(chID, "grp_auth400", []int{64, 64})
		chunkBudget := int64(float64(budget) * 1.15)

		var chunk1Calls atomic.Int32
		llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
			if strings.Contains(req.Messages[0].Text(), "W2A_TOKEN_01_") {
				chunk1Calls.Add(1)
				return llm.Response{}, llm.ErrResponse.NewParams(
					"Model provider returned HTTP {httpStatus} (code={code}, type={type})",
					map[string]any{"httpStatus": 400, "code": "invalid_api_key", "type": "authentication_error"},
				)
			}
			return llm.Response{Status: "completed", Text: `{"chunkSummary":"OK","items":[{"title":"ok","content":"ok"}]}`}, nil
		})

		svc := analyze.New(
			&stubChannels{ch: model.Channel{ID: chID, Name: "Telegram"}, sess: model.Session{ID: "grp_auth400", ChannelID: chID}, messages: msgs},
			stubModels{}, llmStub, nil, nil, nil,
		)
		svc.SetChunkBudget(chunkBudget)
		svc.SetRetryBackoffs(0, 0)

		out, err := svc.Map(t.Context(), analyze.MapInput{
			ChannelID: chID,
			SessionID: "grp_auth400",
			Start:     start.Format(time.RFC3339Nano),
			End:       end.Format(time.RFC3339Nano),
			Prompt:    "Extract",
		})
		if err != nil {
			t.Fatalf("Map returned error: %v", err)
		}
		if chunk1Calls.Load() != 1 {
			t.Fatalf("auth HTTP 400 must not trigger poison split; got %d calls on chunk 1", chunk1Calls.Load())
		}
		if len(out.FailedChunks) != 1 || out.FailedChunks[0].MessageCount != 64 {
			t.Fatalf("expected 1 unsplit 64-msg failed chunk, got %+v", out.FailedChunks)
		}
	})
}

func TestAnalyzeMapW2ABucketedModePreservesAtomicSemantics(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		ch, err := store.EnsureChannel(adminCtx, "telegram", "w2a-bucketed")
		if err != nil {
			t.Fatal(err)
		}
		tablePath := "/collections/Telegram/W2A/Daily"
		createBody := fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "日期", "kind": "date", "primary": true},
				{"name": "总结", "kind": "text"}
			]
		}`, tablePath)
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable: %+v %v", res, err)
		}

		// Two calendar days (64 messages each): day 0 clean, day 1 has 1 poison triggering ErrContentFilter / HTTP 400.
		msgs, start, end, budget := buildW2AChunkedMessages(ch.ID, "grp_daily", []int{64, 64})

		for _, tc := range []struct {
			name string
			err  error
		}{
			{name: "content_filter", err: llm.ErrContentFilter.New("")},
			{name: "http400_upstream_error", err: makeUpstream400Err("req_bucket_400")},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var day1Calls atomic.Int32
				llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
					if strings.Contains(req.Messages[0].Text(), "W2A_TOKEN_01_0005") {
						day1Calls.Add(1)
						return llm.Response{}, tc.err
					}
					return llm.Response{
						Status: "completed",
						Text:   `{"chunkSummary":"Clean day summary.","items":[{"总结":"Day 0 OK"}]}`,
					}, nil
				})

				svc := analyze.New(
					&stubChannels{ch: ch, sess: model.Session{ID: "grp_daily", ChannelID: ch.ID, Name: "DailyGroup"}, messages: msgs},
					stubModels{}, llmStub, ws, nil, nil,
				)
				svc.SetChunkBudget(budget * 2)
				svc.SetRetryBackoffs(0, 0)

				out, err := svc.Map(adminCtx, analyze.MapInput{
					ChannelID: ch.ID,
					SessionID: "grp_daily",
					Start:     start.Format(time.RFC3339Nano),
					End:       end.Format(time.RFC3339Nano),
					Grain:     "day",
					Timezone:  "UTC",
					Prompt:    "Daily digest",
					Table:     tablePath,
					Set:       map[string]any{"日期": "$bucket.date"},
					Match:     []string{"日期"},
				})
				if err != nil {
					t.Fatalf("Map failed: %v", err)
				}
				if day1Calls.Load() != 1 {
					t.Fatalf("bucketed mode (grain=day) must NOT poison-split; got %d calls for failing bucket", day1Calls.Load())
				}
				if len(out.FailedChunks) != 1 || out.FailedChunks[0].MessageCount != 64 {
					t.Fatalf("expected atomic 64-msg bucket failure, got %+v", out.FailedChunks)
				}
				if out.Stats.SucceededMessages != 64 || out.Stats.FailedMessages != 64 {
					t.Fatalf("expected 64 succeeded (day 0) + 64 failed (day 1), got stats=%+v", out.Stats)
				}
			})
		}
	})
}

func TestAnalyzeMapW2AIncompleteResponseRetriesOnce(t *testing.T) {
	t.Parallel()
	chID := base.NewChannelID()
	msgs, start, end, budget := buildW2AChunkedMessages(chID, "grp_inc", []int{10})

	t.Run("recovers_on_single_retry", func(t *testing.T) {
		var calls atomic.Int32
		llmStub := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
			if calls.Add(1) == 1 {
				return llm.Response{}, llm.ErrResponse.New("Model response did not complete")
			}
			return llm.Response{Status: "completed", Text: `{"chunkSummary":"Recovered.","items":[{"title":"ok","content":"ok"}]}`}, nil
		})
		svc := analyze.New(
			&stubChannels{ch: model.Channel{ID: chID, Name: "Telegram"}, sess: model.Session{ID: "grp_inc", ChannelID: chID}, messages: msgs},
			stubModels{}, llmStub, nil, nil, nil,
		)
		svc.SetChunkBudget(budget * 2)
		svc.SetRetryBackoffs(0, 0)

		out, err := svc.Map(t.Context(), analyze.MapInput{
			ChannelID: chID, SessionID: "grp_inc",
			Start: start.Format(time.RFC3339Nano), End: end.Format(time.RFC3339Nano),
			Prompt: "Extract",
		})
		if err != nil {
			t.Fatalf("Map failed: %v", err)
		}
		if calls.Load() != 2 || len(out.FailedChunks) != 0 || out.Stats.SucceededMessages != 10 {
			t.Fatalf("expected 1 retry recovery (2 calls), got calls=%d stats=%+v failed=%+v", calls.Load(), out.Stats, out.FailedChunks)
		}
	})

	t.Run("stops_after_one_retry_on_persistent_incomplete", func(t *testing.T) {
		var calls atomic.Int32
		llmStub := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
			calls.Add(1)
			return llm.Response{}, llm.ErrResponse.New("Model response did not complete")
		})
		svc := analyze.New(
			&stubChannels{ch: model.Channel{ID: chID, Name: "Telegram"}, sess: model.Session{ID: "grp_inc", ChannelID: chID}, messages: msgs},
			stubModels{}, llmStub, nil, nil, nil,
		)
		svc.SetChunkBudget(budget * 2)
		svc.SetRetryBackoffs(0, 0)

		out, err := svc.Map(t.Context(), analyze.MapInput{
			ChannelID: chID, SessionID: "grp_inc",
			Start: start.Format(time.RFC3339Nano), End: end.Format(time.RFC3339Nano),
			Prompt: "Extract",
		})
		if err != nil {
			t.Fatalf("Map failed: %v", err)
		}
		if calls.Load() != 2 || len(out.FailedChunks) != 1 {
			t.Fatalf("expected exactly 2 calls (initial + 1 transient retry), got calls=%d failed=%+v", calls.Load(), out.FailedChunks)
		}
	})
}

func TestAnalyzeMapW2AMultiSessionFreeModePoisonSplit(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		collector := model.NewRunCollector()
		ctx := model.WithRunCollector(adminCtx, collector)

		ws := workspace.New(store, nil)
		ch, err := store.EnsureChannel(ctx, "telegram", "w2a-multi")
		if err != nil {
			t.Fatal(err)
		}
		tablePath := "/collections/Telegram/W2A/MultiFree"
		createBody := fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "主题", "kind": "text", "primary": true},
				{"name": "message", "kind": "message"}
			]
		}`, tablePath)
		if res, err := ws.CreateTable(ctx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable: %+v %v", res, err)
		}

		msgsA, startA, endA, budgetA := buildW2AChunkedMessages(ch.ID, "sess_clean", []int{64})
		msgsB, startB, endB, budgetB := buildW2AChunkedMessages(ch.ID, "sess_poison", []int{400})
		start := startA
		if startB.Before(start) {
			start = startB
		}
		end := endA
		if endB.After(end) {
			end = endB
		}
		chunkBudget := max(budgetA, budgetB) * 2

		refA := model.SessionRef{ChannelID: ch.ID, SessionID: "sess_clean"}
		refB := model.SessionRef{ChannelID: ch.ID, SessionID: "sess_poison"}
		chStub := &telegramEngineStub{
			channels: map[base.ChannelID]model.Channel{ch.ID: ch},
			sessions: map[model.SessionRef]model.Session{
				refA: {ID: "sess_clean", ChannelID: ch.ID, Name: "Clean"},
				refB: {ID: "sess_poison", ChannelID: ch.ID, Name: "Poison"},
			},
			pages: map[model.SessionRef]map[string][]telegramRangePage{
				refA: {"END": {{items: msgsA}}},
				refB: {"END": {{items: msgsB}}},
			},
		}

		var calls atomic.Int32
		llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
			idx := calls.Add(1)
			if strings.Contains(req.Messages[0].Text(), "W2A_TOKEN_00_0199") && strings.Contains(req.Messages[0].Text(), "Poison") {
				return llm.Response{}, makeUpstream400Err("req_multi_400")
			}
			return llm.Response{
				Status: "completed",
				Text:   fmt.Sprintf(`{"chunkSummary":"OK","items":[{"主题":"multi-%d","message":"#1"}]}`, idx),
			}, nil
		})

		svc := analyze.New(chStub, stubModels{}, llmStub, ws, nil, nil)
		svc.SetChunkBudget(chunkBudget)
		svc.SetRetryBackoffs(0, 0)

		out, err := svc.Map(ctx, analyze.MapInput{
			Sessions: []analyze.MapSessionRef{
				{ChannelID: ch.ID, SessionID: "sess_clean"},
				{ChannelID: ch.ID, SessionID: "sess_poison"},
			},
			Start:          start.Format(time.RFC3339Nano),
			End:            end.Format(time.RFC3339Nano),
			Prompt:         "Extract topics",
			Table:          tablePath,
			MaxConcurrency: 2,
		})
		if err != nil {
			t.Fatalf("multi-session Map failed: %v", err)
		}
		if out.Stats.SucceededMessages < 64+384 || out.Stats.FailedMessages == 0 || out.Stats.FailedMessages > 16 {
			t.Fatalf("unexpected multi-session stats=%+v failed=%+v", out.Stats, out.FailedChunks)
		}
		if out.Stats.SucceededMessages+out.Stats.FailedMessages != 464 {
			t.Fatalf("message count mismatch: stats=%+v", out.Stats)
		}
		if out.InsertedRows == nil || *out.InsertedRows == 0 {
			t.Fatalf("expected multi-session recovered items committed, got InsertedRows=%v", out.InsertedRows)
		}
		if out.RunTotals == nil || out.RunTotals.SucceededMessages != out.Stats.SucceededMessages || out.RunTotals.FailedMessages != out.Stats.FailedMessages {
			t.Fatalf("multi-session RunTotals mismatch: %+v vs stats=%+v", out.RunTotals, out.Stats)
		}
		if len(out.NetGaps) != 1 {
			t.Fatalf("expected 1 minimal NetGap, got %+v", out.NetGaps)
		}
	})
}

func TestAnalyzeMapW2AStrictDowngradeDoesNotDoublePhase2ProbeCap(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name                string
		strictFailsInPhase1 bool
	}{
		{name: "strict_rejected_from_phase1", strictFailsInPhase1: true},
		{name: "strict_rejected_only_in_phase2", strictFailsInPhase1: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			chID := base.NewChannelID()
			msgs, start, end, budget := buildW2AChunkedMessages(chID, "grp_strict_400", []int{400})
			chunkBudget := int64(float64(budget) * 1.15)

			var mu sync.Mutex
			var phase1Calls, phase2Calls, phase2StrictTrueCalls int
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				bodyBytes, _ := io.ReadAll(r.Body)
				body := string(bodyBytes)
				hasStrictTrue := strings.Contains(body, `"strict":true`)
				isInitialChunk := strings.Contains(body, "W2A_TOKEN_00_0000") && strings.Contains(body, "W2A_TOKEN_00_0399")
				mu.Lock()
				if isInitialChunk {
					phase1Calls++
				} else {
					phase2Calls++
					if hasStrictTrue {
						phase2StrictTrueCalls++
					}
				}
				mu.Unlock()

				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				if hasStrictTrue && (tc.strictFailsInPhase1 || !isInitialChunk) {
					_, _ = io.WriteString(w, `{"error":{"message":"json_schema with strict mode is not supported by this model","type":"invalid_request_error"}}`)
					return
				}
				_, _ = io.WriteString(w, `{"error":{"code":"upstream_error","type":"upstream_error","message":"RAW_UPSTREAM_STRICT"}}`)
			}))
			defer srv.Close()

			svc := analyze.New(
				&stubChannels{ch: model.Channel{ID: chID, Name: "Telegram"}, sess: model.Session{ID: "grp_strict_400", ChannelID: chID}, messages: msgs},
				v061HTTPModels{baseURL: srv.URL}, llm.New(srv.Client(), nil), nil, nil, nil,
			)
			svc.SetChunkBudget(chunkBudget)
			svc.SetRetryBackoffs(0, 0)

			out, err := svc.Map(t.Context(), analyze.MapInput{
				ChannelID: chID,
				SessionID: "grp_strict_400",
				Start:     start.Format(time.RFC3339Nano),
				End:       end.Format(time.RFC3339Nano),
				Prompt:    "Extract topics",
			})
			if err != nil {
				t.Fatalf("Map returned error: %v", err)
			}
			mu.Lock()
			p1, p2, p2Strict := phase1Calls, phase2Calls, phase2StrictTrueCalls
			mu.Unlock()

			if p2 <= 0 || p2 > 6 {
				t.Fatalf("Phase 2 actual HTTP requests = %d (phase1=%d), want in (0, 6]", p2, p1)
			}
			if tc.strictFailsInPhase1 && p2Strict != 0 {
				t.Fatalf("Phase 2 must reuse strict=false after Phase 1 downgrade; got %d strict:true calls", p2Strict)
			}
			if len(out.FailedChunks) != 1 || out.Stats.FailedMessages != 400 || out.Stats.SucceededMessages != 0 {
				t.Fatalf("expected 1 failed 400-msg chunk on systemic abort, got stats=%+v failed=%+v", out.Stats, out.FailedChunks)
			}
		})
	}
}

func TestAnalyzeMapW2AIncompleteRetryChargesWorkBudget(t *testing.T) {
	t.Parallel()
	chID := base.NewChannelID()
	sizes := make([]int, 196)
	for i := range 195 {
		sizes[i] = 4
	}
	sizes[195] = 400
	msgs, start, end, budget := buildW2AChunkedMessages(chID, "grp_inc_budget", sizes)
	chunkBudget := int64(float64(budget) * 1.15)

	var totalCalls atomic.Int32
	var chunk0Calls atomic.Int32
	llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
		totalCalls.Add(1)
		txt := req.Messages[0].Text()
		_, msgSection, _ := strings.Cut(txt, "\nmessages:\n")
		if strings.Contains(msgSection, "W2A_TOKEN_00_0000") {
			if chunk0Calls.Add(1) == 1 {
				return llm.Response{}, llm.ErrResponse.New("Model response did not complete")
			}
			return llm.Response{Status: "completed", Text: `{"chunkSummary":"Recovered chunk 0.","items":[{"title":"ok","content":"ok"}]}`}, nil
		}
		if strings.Contains(msgSection, "W2A_TOKEN_195_0000") {
			return llm.Response{}, llm.ErrContentFilter.New("")
		}
		return llm.Response{Status: "completed", Text: `{"chunkSummary":"OK","items":[{"title":"ok","content":"ok"}]}`}, nil
	})

	svc := analyze.New(
		&stubChannels{ch: model.Channel{ID: chID, Name: "Telegram"}, sess: model.Session{ID: "grp_inc_budget", ChannelID: chID}, messages: msgs},
		stubModels{}, llmStub, nil, nil, nil,
	)
	svc.SetChunkBudget(chunkBudget)
	svc.SetRetryBackoffs(0, 0)

	out, err := svc.Map(t.Context(), analyze.MapInput{
		ChannelID:      chID,
		SessionID:      "grp_inc_budget",
		Start:          start.Format(time.RFC3339Nano),
		End:            end.Format(time.RFC3339Nano),
		Prompt:         "Extract",
		MaxConcurrency: 8,
	})
	if err != nil {
		t.Fatalf("Map failed: %v", err)
	}
	if totalCalls.Load() > 200 {
		t.Fatalf("total Generate calls = %d, exceeded 200 workUnitBudget (chunk0Calls=%d)", totalCalls.Load(), chunk0Calls.Load())
	}
	if chunk0Calls.Load() != 2 {
		t.Fatalf("chunk0Calls = %d, want 2 (1 incomplete retry)", chunk0Calls.Load())
	}
	// 196 initial + 1 incomplete retry = 197 used -> only 1 split (2 units = 199 total) allowed on chunk 195:
	// 200 succeeded + 200 failed on chunk 195, plus 195*4=780 succeeded on chunks 0..194.
	wantSucc := 195*4 + 200
	if out.Stats.SucceededMessages != wantSucc || out.Stats.FailedMessages != 200 {
		t.Fatalf("expected succeeded=%d failed=200, got stats=%+v", wantSucc, out.Stats)
	}
}

func TestAnalyzeMapW2AZeroProjectionAfterBisectionAccountsAllMessages(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		ch, err := store.EnsureChannel(adminCtx, "telegram", "w2a-zero-proj")
		if err != nil {
			t.Fatal(err)
		}

		verifyZeroProjOutput := func(t *testing.T, label string, out analyze.MapOutput, wantPrefix string) {
			t.Helper()
			if out.Stats.SucceededMessages != 64 || out.Stats.FailedMessages != 64 {
				t.Fatalf("%s: stats mismatch: got Succeeded=%d Failed=%d, want 64/64 (failedChunks=%+v)", label, out.Stats.SucceededMessages, out.Stats.FailedMessages, out.FailedChunks)
			}
			if out.RunTotals == nil || out.RunTotals.RawMessages != 128 || out.RunTotals.SucceededMessages != 64 || out.RunTotals.FailedMessages != 64 {
				t.Fatalf("%s: RunTotals mismatch: got %+v, want Raw=128 Succeeded=64 Failed=64", label, out.RunTotals)
			}
			// Verify FailedChunks and NetGaps partition all 64 messages of chunk 2 without overlap or missing ranges.
			failedCount := 0
			for _, fc := range out.FailedChunks {
				failedCount += fc.MessageCount
			}
			if failedCount != 64 {
				t.Fatalf("%s: sum(FailedChunks.MessageCount) = %d, want 64 (%+v)", label, failedCount, out.FailedChunks)
			}
			if len(out.NetGaps) < 2 {
				t.Fatalf("%s: expected poison sub-chunk gap + zero-projection gap in NetGaps, got %+v", label, out.NetGaps)
			}
			// Check exact non-overlapping coverage of m0000..m0063 across NetGaps.
			covered := make([]bool, 64)
			for _, g := range out.NetGaps {
				var sIdx, eIdx int
				if _, err := fmt.Sscanf(g.StartMsgID, wantPrefix+"%04d", &sIdx); err != nil {
					t.Fatalf("%s: unexpected gap StartMsgID %q: %v", label, g.StartMsgID, err)
				}
				if _, err := fmt.Sscanf(g.EndMsgID, wantPrefix+"%04d", &eIdx); err != nil {
					t.Fatalf("%s: unexpected gap EndMsgID %q: %v", label, g.EndMsgID, err)
				}
				if sIdx < 0 || eIdx >= 64 || sIdx > eIdx {
					t.Fatalf("%s: invalid gap range %s..%s", label, g.StartMsgID, g.EndMsgID)
				}
				for idx := sIdx; idx <= eIdx; idx++ {
					if covered[idx] {
						t.Fatalf("%s: overlapping NetGaps at index %d: %+v", label, idx, out.NetGaps)
					}
					covered[idx] = true
				}
			}
			for idx, ok := range covered {
				if !ok {
					t.Fatalf("%s: missing message index %d in NetGaps: %+v", label, idx, out.NetGaps)
				}
			}
		}

		t.Run("single_session", func(t *testing.T) {
			tablePath := "/collections/Telegram/W2A/ZeroProjSingle"
			createBody := fmt.Sprintf(`{
				"path": %q,
				"fields": [
					{"name": "日期", "kind": "date", "primary": true}
				]
			}`, tablePath)
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable: %+v %v", res, err)
			}

			msgs, start, end, budget := buildW2AChunkedMessages(ch.ID, "grp_zp_single", []int{64, 64})
			chunkBudget := int64(float64(budget) * 1.15)
			llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				txt := req.Messages[0].Text()
				if strings.Contains(txt, "W2A_TOKEN_01_0000") {
					return llm.Response{}, makeUpstream400Err("req_zp_single")
				}
				if strings.Contains(txt, "W2A_TOKEN_01_") {
					return llm.Response{
						Status: "completed",
						Text:   `{"chunkSummary":"Invalid date items.","items":[{"日期":"not-a-valid-date"}]}`,
					}, nil
				}
				return llm.Response{
					Status: "completed",
					Text:   `{"chunkSummary":"Valid date item.","items":[{"日期":"2026-12-10"}]}`,
				}, nil
			})

			collector := model.NewRunCollector()
			ctx := model.WithRunCollector(adminCtx, collector)
			svc := analyze.New(
				&stubChannels{ch: ch, sess: model.Session{ID: "grp_zp_single", ChannelID: ch.ID, Name: "ZPSingle"}, messages: msgs},
				stubModels{}, llmStub, ws, nil, nil,
			)
			svc.SetChunkBudget(chunkBudget)
			svc.SetRetryBackoffs(0, 0)

			out, err := svc.Map(ctx, analyze.MapInput{
				ChannelID: ch.ID,
				SessionID: "grp_zp_single",
				Start:     start.Format(time.RFC3339Nano),
				End:       end.Format(time.RFC3339Nano),
				Prompt:    "Extract dates",
				Table:     tablePath,
			})
			if err != nil {
				t.Fatalf("single-session Map failed: %v", err)
			}
			verifyZeroProjOutput(t, "single_session", out, "c01_m")
		})

		t.Run("multi_session", func(t *testing.T) {
			tablePath := "/collections/Telegram/W2A/ZeroProjMulti"
			createBody := fmt.Sprintf(`{
				"path": %q,
				"fields": [
					{"name": "日期", "kind": "date", "primary": true}
				]
			}`, tablePath)
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable: %+v %v", res, err)
			}

			msgsA, startA, endA, budgetA := buildW2AChunkedMessages(ch.ID, "sess_zp_clean", []int{64})
			msgsB, startB, endB, budgetB := buildW2AChunkedMessages(ch.ID, "sess_zp_bad", []int{64})
			start, end := startA, endA
			if startB.Before(start) {
				start = startB
			}
			if endB.After(end) {
				end = endB
			}
			chunkBudget := max(budgetA, budgetB) * 2

			refA := model.SessionRef{ChannelID: ch.ID, SessionID: "sess_zp_clean"}
			refB := model.SessionRef{ChannelID: ch.ID, SessionID: "sess_zp_bad"}
			chStub := &telegramEngineStub{
				channels: map[base.ChannelID]model.Channel{ch.ID: ch},
				sessions: map[model.SessionRef]model.Session{
					refA: {ID: "sess_zp_clean", ChannelID: ch.ID, Name: "ZPClean"},
					refB: {ID: "sess_zp_bad", ChannelID: ch.ID, Name: "ZPBad"},
				},
				pages: map[model.SessionRef]map[string][]telegramRangePage{
					refA: {"END": {{items: msgsA}}},
					refB: {"END": {{items: msgsB}}},
				},
			}
			llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				txt := req.Messages[0].Text()
				if strings.Contains(txt, "ZPBad") && strings.Contains(txt, "W2A_TOKEN_00_0000") {
					return llm.Response{}, makeUpstream400Err("req_zp_multi")
				}
				if strings.Contains(txt, "ZPBad") {
					return llm.Response{
						Status: "completed",
						Text:   `{"chunkSummary":"Invalid date items.","items":[{"日期":"not-a-valid-date"}]}`,
					}, nil
				}
				return llm.Response{
					Status: "completed",
					Text:   `{"chunkSummary":"Valid date item.","items":[{"日期":"2026-12-10"}]}`,
				}, nil
			})

			collector := model.NewRunCollector()
			ctx := model.WithRunCollector(adminCtx, collector)
			svc := analyze.New(chStub, stubModels{}, llmStub, ws, nil, nil)
			svc.SetChunkBudget(chunkBudget)
			svc.SetRetryBackoffs(0, 0)

			out, err := svc.Map(ctx, analyze.MapInput{
				Sessions: []analyze.MapSessionRef{
					{ChannelID: ch.ID, SessionID: "sess_zp_clean"},
					{ChannelID: ch.ID, SessionID: "sess_zp_bad"},
				},
				Start:          start.Format(time.RFC3339Nano),
				End:            end.Format(time.RFC3339Nano),
				Prompt:         "Extract dates",
				Table:          tablePath,
				MaxConcurrency: 2,
			})
			if err != nil {
				t.Fatalf("multi-session Map failed: %v", err)
			}
			verifyZeroProjOutput(t, "multi_session", out, "c00_m")
		})
	})
}
