package analyze_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/analyze"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestAnalyzeMapV061StrictOutputCacheKeyFallbackAndMissingItemsRetry(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "discord", "v061-strict")
		if err != nil {
			t.Fatal(err)
		}

		tablePath := "/collections/Discord/V061/Topics"
		createBody := fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "主题", "kind": "text", "description": "话题名称", "primary": true},
				{"name": "类别", "kind": "select", "description": "分类", "config": {"options": [{"name": "技术"}, {"name": "产品"}, {"name": "其他"}]}},
				{"name": "要点", "kind": "text", "description": "核心观点"},
				{"name": "message", "kind": "text", "description": "证据"}
			],
			"initialView": {"hidden": ["message"]}
		}`, tablePath)
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable: %+v %v", res, err)
		}

		t0 := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
		msgs := []model.Message{
			{ChannelID: ch.ID, SessionID: "grp_strict", ID: "m1", Time: t0, SenderID: "u1", SenderName: "Alice", Type: "text", Content: "We should enable strict JSON output"},
			{ChannelID: ch.ID, SessionID: "grp_strict", ID: "m2", Time: t0.Add(time.Minute), SenderID: "u2", SenderName: "Bob", Type: "text", Content: "Agreed, schema drift dropped our rows"},
		}

		t.Run("strict_true_cache_key_deterministic_schema_and_missing_items_retry", func(t *testing.T) {
			var mu sync.Mutex
			var seenReqs []llm.Request
			var calls atomic.Int32
			llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				mu.Lock()
				seenReqs = append(seenReqs, req)
				mu.Unlock()
				if calls.Add(1) == 1 {
					return llm.Response{
						Status: "completed",
						Text:   `{"chunkSummary":"Discussed strict JSON schema.","topics":[{"title":"Strict JSON","category":"技术"}]}`,
					}, nil
				}
				return llm.Response{
					Status: "completed",
					Text:   `{"chunkSummary":"Discussed strict JSON schema and row persistence.","items":[{"主题":"开启严格输出","类别":"技术","要点":"修复静默丢行","message":"#1"}]}`,
				}, nil
			})

			svc := analyze.New(
				&stubChannels{ch: ch, sess: model.Session{ID: "grp_strict", ChannelID: ch.ID, Name: "StrictRoom"}, messages: msgs},
				stubModels{}, llmStub, ws, nil, nil,
			)
			out, err := svc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID,
				SessionID: "grp_strict",
				Start:     t0.Add(-time.Minute).Format(time.RFC3339),
				End:       t0.Add(time.Hour).Format(time.RFC3339),
				Prompt:    "提取话题",
				Table:     tablePath,
			})
			if err != nil {
				t.Fatalf("Map failed: %v", err)
			}
			if calls.Load() != 2 {
				t.Fatalf("expected missing 'items' envelope to trigger retry (2 calls), got %d", calls.Load())
			}
			if out.InsertedRows == nil || *out.InsertedRows != 1 || len(out.FailedChunks) != 0 {
				t.Fatalf("expected 1 inserted row after clean retry, got out=%+v", out)
			}

			mu.Lock()
			reqs := append([]llm.Request(nil), seenReqs...)
			mu.Unlock()
			if len(reqs) != 2 {
				t.Fatalf("expected 2 requests, got %d", len(reqs))
			}
			for i, r := range reqs {
				if !r.Strict {
					t.Errorf("req[%d].Strict = false, want true", i)
				}
				if !strings.HasPrefix(r.CacheKey, "analyze-map:") || len(r.CacheKey) != len("analyze-map:")+16 {
					t.Errorf("req[%d].CacheKey = %q, want deterministic analyze-map:<16hex>", i, r.CacheKey)
				}
			}
			if reqs[0].CacheKey != reqs[1].CacheKey {
				t.Fatalf("retry changed CacheKey: %q vs %q", reqs[0].CacheKey, reqs[1].CacheKey)
			}
			if reqs[0].Instructions != reqs[1].Instructions {
				t.Fatalf("retry mutated Instructions")
			}

			schemaStr := string(reqs[0].OutputSchema)
			idxTopic := strings.Index(schemaStr, `"主题"`)
			idxCat := strings.Index(schemaStr, `"类别"`)
			idxPoints := strings.Index(schemaStr, `"要点"`)
			idxMsg := strings.Index(schemaStr, `"message"`)
			if !(idxTopic > 0 && idxTopic < idxCat && idxCat < idxPoints && idxPoints < idxMsg) {
				t.Fatalf("item schema properties not in tbl.fields declaration order: %s", schemaStr)
			}
			if !strings.Contains(schemaStr, `"additionalProperties":false`) {
				t.Fatalf("schema missing additionalProperties:false: %s", schemaStr)
			}
			if !strings.Contains(schemaStr, `"required":["主题"]`) {
				t.Fatalf("table item schema missing primary field in required: %s", schemaStr)
			}
			if !strings.Contains(schemaStr, "Representative single local message anchor like ⟦12⟧") {
				t.Fatalf("text-kind message field lost local anchor description: %s", schemaStr)
			}
			if !strings.Contains(reqs[0].Instructions, `{"items": [...], "chunkSummary": "..."}`) {
				t.Fatalf("free extraction instructions missing items envelope guidance: %s", reqs[0].Instructions)
			}
			if !strings.Contains(reqs[0].Instructions, "most representative initiating or concluding message anchor") {
				t.Fatalf("instructions missing updated multi-message anchor guidance: %s", reqs[0].Instructions)
			}
		})

		t.Run("generic_invalid_argument_does_not_fallback", func(t *testing.T) {
			var strictFlags []bool
			llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				strictFlags = append(strictFlags, req.Strict)
				return llm.Response{}, errors.ErrInvalidArgument.New("Invalid provider header")
			})
			svc := analyze.New(
				&stubChannels{ch: ch, sess: model.Session{ID: "grp_strict", ChannelID: ch.ID, Name: "StrictRoom"}, messages: msgs},
				stubModels{}, llmStub, ws, nil, nil,
			)
			out, err := svc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID,
				SessionID: "grp_strict",
				Start:     t0.Add(-time.Minute).Format(time.RFC3339),
				End:       t0.Add(time.Hour).Format(time.RFC3339),
				Prompt:    "提取话题",
				Table:     tablePath,
			})
			if err != nil {
				t.Fatalf("Map returned unexpected top-level error: %v", err)
			}
			if len(strictFlags) != 1 || !strictFlags[0] {
				t.Fatalf("generic ErrInvalidArgument must not trigger strict fallback retry; got strictFlags=%v", strictFlags)
			}
			if len(out.FailedChunks) != 1 || !strings.Contains(out.FailedChunks[0].Error, "Invalid provider header") {
				t.Fatalf("expected immediate failed chunk with original error, got %+v", out.FailedChunks)
			}
		})

		t.Run("generic_http_400_does_not_fallback", func(t *testing.T) {
			var strictFlags []bool
			llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				strictFlags = append(strictFlags, req.Strict)
				return llm.Response{}, llm.ErrResponse.New("Model provider returned HTTP 400")
			})
			svc := analyze.New(
				&stubChannels{ch: ch, sess: model.Session{ID: "grp_strict", ChannelID: ch.ID, Name: "StrictRoom"}, messages: msgs},
				stubModels{}, llmStub, ws, nil, nil,
			)
			out, err := svc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID,
				SessionID: "grp_strict",
				Start:     t0.Add(-time.Minute).Format(time.RFC3339),
				End:       t0.Add(time.Hour).Format(time.RFC3339),
				Prompt:    "提取话题",
				Table:     tablePath,
			})
			if err != nil {
				t.Fatalf("Map returned unexpected top-level error: %v", err)
			}
			if len(strictFlags) != 1 || !strictFlags[0] {
				t.Fatalf("generic HTTP 400 must not trigger strict fallback retry; got strictFlags=%v", strictFlags)
			}
			if len(out.FailedChunks) != 1 || !strings.Contains(out.FailedChunks[0].Error, "HTTP 400") {
				t.Fatalf("expected immediate failed chunk with HTTP 400, got %+v", out.FailedChunks)
			}
		})

		t.Run("rate_limit_does_not_fallback", func(t *testing.T) {
			var transientFlags []bool
			svcTransient := analyze.New(
				&stubChannels{ch: ch, sess: model.Session{ID: "grp_strict", ChannelID: ch.ID, Name: "StrictRoom"}, messages: msgs},
				stubModels{},
				funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
					transientFlags = append(transientFlags, req.Strict)
					return llm.Response{}, llm.ErrTransient.New("Model provider returned HTTP 429")
				}),
				ws, nil, nil,
			)
			svcTransient.SetRetryBackoffs(0)
			outTransient, err := svcTransient.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID,
				SessionID: "grp_strict",
				Start:     t0.Add(-time.Minute).Format(time.RFC3339),
				End:       t0.Add(time.Hour).Format(time.RFC3339),
				Prompt:    "提取话题",
				Table:     tablePath,
			})
			if err != nil {
				t.Fatalf("Map transient rate limit returned unexpected top-level error: %v", err)
			}
			if len(transientFlags) == 0 {
				t.Fatal("expected at least 1 call for rate-limited request")
			}
			for i, s := range transientFlags {
				if !s {
					t.Fatalf("rate-limit HTTP 429 downgraded Strict to false on call %d: %v", i, transientFlags)
				}
			}
			if len(outTransient.FailedChunks) != 1 {
				t.Fatalf("expected 1 failed chunk on persistent 429, got %+v", outTransient.FailedChunks)
			}

			var quotaFlags []bool
			svcQuota := analyze.New(
				&stubChannels{ch: ch, sess: model.Session{ID: "grp_strict", ChannelID: ch.ID, Name: "StrictRoom"}, messages: msgs},
				stubModels{},
				funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
					quotaFlags = append(quotaFlags, req.Strict)
					return llm.Response{}, errors.ErrResourceExhausted.New("rate limit exceeded")
				}),
				ws, nil, nil,
			)
			outQuota, err := svcQuota.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID,
				SessionID: "grp_strict",
				Start:     t0.Add(-time.Minute).Format(time.RFC3339),
				End:       t0.Add(time.Hour).Format(time.RFC3339),
				Prompt:    "提取话题",
				Table:     tablePath,
			})
			if err != nil {
				t.Fatalf("Map quota rate limit returned unexpected top-level error: %v", err)
			}
			if len(quotaFlags) != 1 || !quotaFlags[0] {
				t.Fatalf("resource exhausted rate limit must not trigger strict fallback retry; got %v", quotaFlags)
			}
			if len(outQuota.FailedChunks) != 1 {
				t.Fatalf("expected 1 failed chunk on quota rate limit, got %+v", outQuota.FailedChunks)
			}
		})

		t.Run("strict_400_falls_back_to_non_strict_once", func(t *testing.T) {
			var strictFlags []bool
			llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				strictFlags = append(strictFlags, req.Strict)
				if req.Strict {
					return llm.Response{}, llm.ErrStrictSchemaUnsupported.New("Model provider rejected strict structured output (HTTP 400)")
				}
				return llm.Response{
					Status: "completed",
					Text:   `{"chunkSummary":"Recovered with strict=false fallback.","items":[{"主题":"兼容网关降级","类别":"技术","要点":"400自动回退","message":"#2"}]}`,
				}, nil
			})
			svc := analyze.New(
				&stubChannels{ch: ch, sess: model.Session{ID: "grp_strict", ChannelID: ch.ID, Name: "StrictRoom"}, messages: msgs},
				stubModels{}, llmStub, ws, nil, nil,
			)
			out, err := svc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID,
				SessionID: "grp_strict",
				Start:     t0.Add(-time.Minute).Format(time.RFC3339),
				End:       t0.Add(time.Hour).Format(time.RFC3339),
				Prompt:    "提取话题",
				Table:     tablePath,
			})
			if err != nil {
				t.Fatalf("Map with strict 400 fallback failed: %v", err)
			}
			if len(strictFlags) != 2 || !strictFlags[0] || strictFlags[1] {
				t.Fatalf("expected [true, false] strict attempts, got %v", strictFlags)
			}
			if out.InsertedRows == nil || *out.InsertedRows != 1 {
				t.Fatalf("expected 1 inserted row after strict fallback, got %+v", out)
			}

			// If the non-strict retry also fails with ErrStrictSchemaUnsupported, it must NOT downgrade a second time.
			var persistentFlags []bool
			svcRepeat := analyze.New(
				&stubChannels{ch: ch, sess: model.Session{ID: "grp_strict", ChannelID: ch.ID, Name: "StrictRoom"}, messages: msgs},
				stubModels{},
				funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
					persistentFlags = append(persistentFlags, req.Strict)
					return llm.Response{}, llm.ErrStrictSchemaUnsupported.New("Model provider rejected strict structured output (HTTP 400)")
				}),
				ws, nil, nil,
			)
			outRepeat, err := svcRepeat.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID,
				SessionID: "grp_strict",
				Start:     t0.Add(-time.Minute).Format(time.RFC3339),
				End:       t0.Add(time.Hour).Format(time.RFC3339),
				Prompt:    "提取话题",
				Table:     tablePath,
			})
			if err != nil {
				t.Fatalf("Map with persistent strict failure returned unexpected top-level error: %v", err)
			}
			if len(persistentFlags) != 2 || !persistentFlags[0] || persistentFlags[1] {
				t.Fatalf("expected exactly one strict downgrade [true, false], got %v", persistentFlags)
			}
			if len(outRepeat.FailedChunks) != 1 {
				t.Fatalf("expected 1 failed chunk when non-strict retry also fails, got %+v", outRepeat.FailedChunks)
			}

			// Custom/mock client returning an explicit strict/schema unsupported error (non-ErrInvalidArgument) also downgrades once.
			var mockStrictFlags []bool
			svcMockStrict := analyze.New(
				&stubChannels{ch: ch, sess: model.Session{ID: "grp_strict", ChannelID: ch.ID, Name: "StrictRoom"}, messages: msgs},
				stubModels{},
				funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
					mockStrictFlags = append(mockStrictFlags, req.Strict)
					if req.Strict {
						return llm.Response{}, fmt.Errorf("text.format json_schema is not supported by mock gateway")
					}
					return llm.Response{
						Status: "completed",
						Text:   `{"chunkSummary":"Recovered from custom strict unsupported error.","items":[{"主题":"自定义Strict错误降级","类别":"技术","要点":"支持显式消息","message":"#2"}]}`,
					}, nil
				}),
				ws, nil, nil,
			)
			outMockStrict, err := svcMockStrict.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID,
				SessionID: "grp_strict",
				Start:     t0.Add(-time.Minute).Format(time.RFC3339),
				End:       t0.Add(time.Hour).Format(time.RFC3339),
				Prompt:    "提取话题",
				Table:     tablePath,
			})
			if err != nil {
				t.Fatalf("Map with custom strict unsupported error failed: %v", err)
			}
			if len(mockStrictFlags) != 2 || !mockStrictFlags[0] || mockStrictFlags[1] {
				t.Fatalf("expected [true, false] for explicit custom strict error, got %v", mockStrictFlags)
			}
			if len(outMockStrict.FailedChunks) != 0 {
				t.Fatalf("expected 0 failed chunks after custom strict fallback, got %+v", outMockStrict.FailedChunks)
			}
		})

		t.Run("http_400_end_to_end_strict_vs_unrelated", func(t *testing.T) {
			var strictCalls atomic.Int32
			strictSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				n := strictCalls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				if n == 1 {
					if !strings.Contains(string(body), `"strict":true`) {
						t.Errorf("first HTTP request missing strict:true: %s", body)
					}
					w.WriteHeader(http.StatusBadRequest)
					_, _ = io.WriteString(w, `{"error":{"message":"json_schema with strict mode is not supported by this model","type":"invalid_request_error"}}`)
					return
				}
				if strings.Contains(string(body), `"strict":true`) {
					t.Errorf("retry HTTP request still has strict:true: %s", body)
				}
				_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"{\"chunkSummary\":\"Recovered over HTTP.\",\"items\":[{\"主题\":\"真实400回退\",\"类别\":\"技术\",\"要点\":\"单次降级成功\",\"message\":\"#1\"}]}"},"finish_reason":"stop"}]}`)
			}))
			defer strictSrv.Close()

			httpModels := v061HTTPModels{baseURL: strictSrv.URL}
			svcStrict := analyze.New(
				&stubChannels{ch: ch, sess: model.Session{ID: "grp_strict", ChannelID: ch.ID, Name: "StrictRoom"}, messages: msgs},
				httpModels, llm.New(strictSrv.Client(), nil), ws, nil, nil,
			)
			outStrict, err := svcStrict.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID,
				SessionID: "grp_strict",
				Start:     t0.Add(-time.Minute).Format(time.RFC3339),
				End:       t0.Add(time.Hour).Format(time.RFC3339),
				Prompt:    "提取话题",
				Table:     tablePath,
			})
			if err != nil {
				t.Fatalf("Map HTTP strict fallback failed: %v", err)
			}
			if strictCalls.Load() != 2 {
				t.Fatalf("expected 2 HTTP calls for genuine strict 400 fallback, got %d", strictCalls.Load())
			}
			written := 0
			if outStrict.InsertedRows != nil {
				written += *outStrict.InsertedRows
			}
			if outStrict.UpdatedRows != nil {
				written += *outStrict.UpdatedRows
			}
			if written != 1 || len(outStrict.FailedChunks) != 0 {
				t.Fatalf("expected 1 written row from HTTP strict fallback, got %+v", outStrict)
			}

			var badParamCalls atomic.Int32
			badParamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				badParamCalls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"error":{"message":"Invalid value for 'temperature': must be between 0 and 2","param":"temperature","type":"invalid_request_error"}}`)
			}))
			defer badParamSrv.Close()

			svcBadParam := analyze.New(
				&stubChannels{ch: ch, sess: model.Session{ID: "grp_strict", ChannelID: ch.ID, Name: "StrictRoom"}, messages: msgs},
				v061HTTPModels{baseURL: badParamSrv.URL}, llm.New(badParamSrv.Client(), nil), ws, nil, nil,
			)
			outBadParam, err := svcBadParam.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID,
				SessionID: "grp_strict",
				Start:     t0.Add(-time.Minute).Format(time.RFC3339),
				End:       t0.Add(time.Hour).Format(time.RFC3339),
				Prompt:    "提取话题",
				Table:     tablePath,
			})
			if err != nil {
				t.Fatalf("Map unrelated HTTP 400 returned unexpected top-level error: %v", err)
			}
			if badParamCalls.Load() != 1 {
				t.Fatalf("unrelated HTTP 400 must not retry with strict=false; got %d HTTP calls", badParamCalls.Load())
			}
			if len(outBadParam.FailedChunks) != 1 {
				t.Fatalf("expected 1 failed chunk on unrelated HTTP 400, got %+v", outBadParam.FailedChunks)
			}
		})
	})
}

func TestAnalyzeMapV061ZeroSilentDropAndRunFactsInsertedZero(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "discord", "v061-zero-drop")
		if err != nil {
			t.Fatal(err)
		}

		tablePath := "/collections/Discord/V061/StrictOnly"
		createBody := fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "Tag", "kind": "select", "config": {"options": [{"name": "Alpha"}, {"name": "Beta"}]}},
				{"name": "Due", "kind": "date", "config": {"withTime": false}}
			]
		}`, tablePath)
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable: %+v %v", res, err)
		}

		t0 := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
		msgs := []model.Message{
			{ChannelID: ch.ID, SessionID: "grp_drop", ID: "m1", Time: t0, SenderID: "u1", SenderName: "Alice", Type: "text", Content: "Something"},
		}
		llmStub := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
			return llm.Response{
				Status: "completed",
				Text:   `{"chunkSummary":"Extracted 2 items with invalid values.","items":[{"Tag":"Unmatched","Due":"待定"},{"Tag":"Bogus","Due":"2026-12"}]}`,
			}, nil
		})

		collector := model.NewRunCollector()
		runCtx := model.WithRunCollector(adminCtx, collector)
		svc := analyze.New(
			&stubChannels{ch: ch, sess: model.Session{ID: "grp_drop", ChannelID: ch.ID, Name: "DropRoom"}, messages: msgs},
			stubModels{}, llmStub, ws, nil, nil,
		)
		out, err := svc.Map(runCtx, analyze.MapInput{
			ChannelID: ch.ID,
			SessionID: "grp_drop",
			Start:     t0.Add(-time.Minute).Format(time.RFC3339),
			End:       t0.Add(time.Hour).Format(time.RFC3339),
			Prompt:    "Extract",
			Table:     tablePath,
		})
		if err != nil {
			t.Fatalf("Map returned unexpected error: %v", err)
		}
		if out.DroppedItems != 2 {
			t.Fatalf("expected droppedItems=2, got %d", out.DroppedItems)
		}
		if out.InsertedRows == nil || *out.InsertedRows != 0 {
			t.Fatalf("expected insertedRows=0, got %v", out.InsertedRows)
		}
		if len(out.FailedChunks) != 1 || !strings.Contains(out.FailedChunks[0].Error, "0 of 2 items matched target table columns") {
			t.Fatalf("expected failed chunk with 0-of-2 error, got %+v", out.FailedChunks)
		}
		facts := collector.Facts()
		if len(facts.Gaps) != 1 || !strings.Contains(facts.Gaps[0].Error, "0 of 2 items matched target table columns") {
			t.Fatalf("expected RunFacts.Gaps to record 0-projected chunk, got %+v", facts.Gaps)
		}
		rawFacts, err := json.Marshal(facts)
		if err != nil {
			t.Fatalf("marshal RunFacts: %v", err)
		}
		if !strings.Contains(string(rawFacts), `"kind":"table"`) || !strings.Contains(string(rawFacts), `"inserted":0`) {
			t.Fatalf("expected RunFacts table output to explicitly expose inserted:0, got %s", rawFacts)
		}
	})
}

func TestAnalyzeMapV061AllColumnHardeningAndNonMessageAnchorAndMultiIdentityGuard(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "discord", "v061-columns")
		if err != nil {
			t.Fatal(err)
		}

		refTablePath := "/collections/Discord/V061/RefTable"
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(fmt.Sprintf(`{"path":%q,"fields":[{"name":"Name","kind":"text","primary":true}]}`, refTablePath)), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable ref: %+v %v", res, err)
		}
		refTableID := resNodeID(t, ws, adminCtx, refTablePath)

		tablePath := "/collections/Discord/V061/Hardened"
		createBody := fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "Title", "kind": "text", "primary": true},
				{"name": "Tags", "kind": "multiSelect"},
				{"name": "DueDate", "kind": "date", "config": {"withTime": false}},
				{"name": "AtTime", "kind": "date", "config": {"withTime": true}},
				{"name": "Count", "kind": "number", "config": {"format": "integer"}},
				{"name": "Score", "kind": "number"},
				{"name": "Done", "kind": "checkbox"},
				{"name": "Sessions", "kind": "session", "config": {"multiple": true}},
				{"name": "Attachment", "kind": "file"},
				{"name": "Linked", "kind": "relation", "config": {"table": %q}},
				{"name": "Questioner", "kind": "identity"},
				{"name": "Owner", "kind": "identity"},
				{"name": "来源消息", "kind": "message"}
			],
			"initialView": {"hidden": ["来源消息"]}
		}`, tablePath, string(refTableID))
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable hardened: %+v %v", res, err)
		}

		t0 := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
		msgs := []model.Message{
			{ChannelID: ch.ID, SessionID: "grp_col", ID: "m1", Time: t0, SenderID: "u_alice", SenderName: "Alice", Type: "text", Content: "Who owns the Q1 launch?"},
			{ChannelID: ch.ID, SessionID: "grp_col", ID: "m2", Time: t0.Add(time.Minute), SenderID: "u_bob", SenderName: "Bob", Type: "text", Content: "Pending timeline"},
		}
		validSessionURI := uri.FormatSessionURI(string(ch.ID), "grp_col")

		var capturedSchema string
		llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
			if strings.Contains(req.Instructions, "consolidating divergent category labels") {
				raw, _ := json.Marshal(map[string]any{
					"fields": []map[string]any{{
						"field": "Tags",
						"mappings": []map[string]any{
							{"source": "Launch", "action": "new", "target": "Launch"},
							{"source": "Priority", "action": "new", "target": "Priority"},
							{"source": "Beta", "action": "new", "target": "Beta"},
						},
					}},
				})
				return llm.Response{Status: "completed", Text: string(raw)}, nil
			}
			capturedSchema = string(req.OutputSchema)
			raw, _ := json.Marshal(map[string]any{
				"chunkSummary": "Alice asked about Q1 launch ownership and Bob noted timeline.",
				"items": []map[string]any{
					{
						"Title":      "Q1 launch question",
						"Tags":       []string{"Launch", "Launch", "  Priority  ", "Priority"},
						"DueDate":    "2026-12-08T10:30:00+08:00",
						"AtTime":     "2026-12-08T10:30:00Z",
						"Count":      3,
						"Score":      9.5,
						"Done":       true,
						"Sessions":   []string{validSessionURI, "not-a-session-uri"},
						"Questioner": "Alice",
						"Owner":      "",
						"来源消息":       "#1",
					},
					{
						"Title":      "Dirty cell isolation row",
						"Tags":       []string{"Beta", "Beta"},
						"DueDate":    "待定",
						"AtTime":     "not-rfc3339",
						"Count":      1,
						"Score":      2,
						"Done":       false,
						"Sessions":   []string{"garbage"},
						"Questioner": "",
						"Owner":      "",
						"来源消息":       "#999",
					},
				},
			})
			return llm.Response{Status: "completed", Text: string(raw)}, nil
		})

		svc := analyze.New(
			&stubChannels{ch: ch, sess: model.Session{ID: "grp_col", ChannelID: ch.ID, Name: "ColRoom"}, messages: msgs},
			stubModels{}, llmStub, ws, nil, nil,
		)
		out, err := svc.Map(adminCtx, analyze.MapInput{
			ChannelID: ch.ID,
			SessionID: "grp_col",
			Start:     t0.Add(-time.Minute).Format(time.RFC3339),
			End:       t0.Add(time.Hour).Format(time.RFC3339),
			Prompt:    "Extract structured records",
			Table:     tablePath,
		})
		if err != nil {
			t.Fatalf("Map failed on hardened columns: %v", err)
		}
		if out.InsertedRows == nil || *out.InsertedRows != 2 {
			t.Fatalf("expected 2 rows inserted without dirty-cell or duplicate_value batch abort, got %+v", out)
		}
		if strings.Contains(capturedSchema, `"Attachment"`) || strings.Contains(capturedSchema, `"Linked"`) {
			t.Fatalf("file/relation columns must be skipped from default LLM output schema: %s", capturedSchema)
		}
		if strings.Contains(capturedSchema, `"format":"date"`) || !strings.Contains(capturedSchema, "YYYY-MM-DD") || !strings.Contains(capturedSchema, "RFC3339") {
			t.Fatalf("date schema description/format mismatch: %s", capturedSchema)
		}
		if !strings.Contains(capturedSchema, `"Sessions":{"items":{"type":"string"},"type":"array"}`) {
			t.Fatalf("multiple session column must emit array schema: %s", capturedSchema)
		}

		targetJSON, _ := json.Marshal(tablePath)
		page, err := ws.Rows(adminCtx, targetJSON, jsontext.Value(`{"keys":"name"}`))
		if err != nil || len(page.Items) != 2 {
			t.Fatalf("query hardened rows: len=%d err=%v", len(page.Items), err)
		}
		byTitle := map[string]map[string]jsontext.Value{}
		for _, r := range page.Items {
			var title string
			_ = json.Unmarshal(r.Values["Title"], &title)
			byTitle[title] = r.Values
		}

		row1 := byTitle["Q1 launch question"]
		var due1 string
		_ = json.Unmarshal(row1["DueDate"], &due1)
		if due1 != "2026-12-08" {
			t.Fatalf("row1 DueDate = %q, want trimmed 2026-12-08", due1)
		}
		var srcMsg1 string
		_ = json.Unmarshal(row1["来源消息"], &srcMsg1)
		wantMsg1 := uri.FormatMessageURI(string(ch.ID), "grp_col", "m1")
		if srcMsg1 != wantMsg1 {
			t.Fatalf("non-'message'-named anchor column = %q, want %q", srcMsg1, wantMsg1)
		}
		var tags1 []string
		_ = json.Unmarshal(row1["Tags"], &tags1)
		if len(tags1) != 2 {
			t.Fatalf("row1 Tags not deduplicated: %v", tags1)
		}
		if ownerRaw, ok := row1["Owner"]; ok && len(ownerRaw) > 0 && ownerRaw.Kind() != 'n' {
			t.Fatalf("multi-identity guard failed: Owner was mis-populated with %s", ownerRaw)
		}

		row2 := byTitle["Dirty cell isolation row"]
		for _, col := range []string{"DueDate", "AtTime", "Sessions", "来源消息", "Questioner", "Owner"} {
			if raw, ok := row2[col]; ok && len(raw) > 0 && raw.Kind() != 'n' && string(raw) != "[]" {
				t.Fatalf("row2 dirty column %q was not dropped cleanly: %s", col, raw)
			}
		}
	})
}

func resNodeID(t *testing.T, ws *workspace.Service, ctx context.Context, path string) base.WorkspaceNodeID {
	t.Helper()
	v, err := ws.Read(ctx, model.WorkspaceTarget{Path: path})
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return v.Node.ID
}

func TestAnalyzeMapToolSchemaRejectsAllowNewOptions(t *testing.T) {
	t.Parallel()
	entries := morningtool.AnalyzeEntries(morningtool.APIKeyAccounts(nil), nil, nil)
	var mapEntry *agenttool.Entry
	for i := range entries {
		if entries[i].Definition.ID == "analyze.map" {
			mapEntry = &entries[i]
			break
		}
	}
	if mapEntry == nil {
		t.Fatal("analyze.map tool entry not found")
	}
	if strings.Contains(string(mapEntry.Definition.InputSchema), "allowNewOptions") {
		t.Fatalf("analyze.map schema must not expose removed allowNewOptions: %s", mapEntry.Definition.InputSchema)
	}
	schema, err := agenttool.CompileSchema(mapEntry.Definition.InputSchema)
	if err != nil {
		t.Fatalf("CompileSchema: %v", err)
	}
	if err := agenttool.ValidateJSON(schema, jsontext.Value(`{"channelID":"ch_1","sessionID":"s_1","start":"2026-12-01","end":"2026-12-02","prompt":"x","allowNewOptions":true}`)); err == nil {
		t.Fatal("expected analyze.map schema to reject removed allowNewOptions parameter")
	}
}

func TestAnalyzeMapSingleRowSchemaOmitsMinMaxItems(t *testing.T) {
	t.Parallel()
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "discord", "v061-single-row")
		if err != nil {
			t.Fatal(err)
		}
		tablePath := "/collections/Discord/V061/Daily"
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(fmt.Sprintf(`{"path":%q,"fields":[{"name":"Summary","kind":"text","primary":true}]}`, tablePath)), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable: %+v %v", res, err)
		}
		t0 := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
		msgs := []model.Message{{ChannelID: ch.ID, SessionID: "s1", ID: "m1", Time: t0, SenderID: "u1", SenderName: "Alice", Type: "text", Content: "Hi"}}
		var schemaStr string
		llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
			schemaStr = string(req.OutputSchema)
			return llm.Response{Status: "completed", Text: `{"chunkSummary":"Day summary.","items":[{"Summary":"Quiet day"}]}`}, nil
		})
		svc := analyze.New(&stubChannels{ch: ch, sess: model.Session{ID: "s1", ChannelID: ch.ID, Name: "S1"}, messages: msgs}, stubModels{}, llmStub, ws, nil, nil)
		if _, err := svc.Map(adminCtx, analyze.MapInput{
			ChannelID: ch.ID, SessionID: "s1", Start: "2026-12-08", End: "2026-12-08",
			Grain: "day", Timezone: "UTC", Prompt: "Summarize", Table: tablePath,
		}); err != nil {
			t.Fatalf("Map singleRow failed: %v", err)
		}
		if strings.Contains(schemaStr, "minItems") || strings.Contains(schemaStr, "maxItems") {
			t.Fatalf("singleRow schema must omit minItems/maxItems for compatible gateway strict support: %s", schemaStr)
		}
	})
}

func TestSummarizePromptNoTrailingSlashAndMediumReasoning(t *testing.T) {
	t.Parallel()
	chID := base.NewChannelID()
	stubCh := &stubChannels{
		ch:   model.Channel{ID: chID, Name: "Discord"},
		sess: model.Session{ID: "grp_1", ChannelID: chID, Name: "Product Team", GroupID: "grp_1"},
	}
	var admitted model.RunAssignment
	adm := &v061CaptureAdmissions{onAdmit: func(a model.RunAssignment) { admitted = a }}
	svc := analyze.New(stubCh, nil, nil, nil, adm, nil)
	_, err := svc.Summarize(t.Context(), auth.LocalAdmin, model.RunOrigin{Kind: model.RunOriginAPI}, analyze.SummarizeInput{
		ChannelID: chID,
		SessionID: "grp_1",
	})
	if err != nil {
		t.Fatalf("Summarize: %v", err)
	}
	cfg, err := admitted.Config.Decode[model.RunConfig]()
	if err != nil {
		t.Fatalf("decode RunConfig: %v", err)
	}
	if cfg.Action == nil || cfg.Action.Reasoning != "medium" {
		t.Fatalf("expected Action.Reasoning = medium, got %+v", cfg.Action)
	}
	if strings.Contains(cfg.Action.Prompt, "/collections/Discord/Product Team/") {
		t.Fatalf("prompt must not include trailing slash on default directory: %s", cfg.Action.Prompt)
	}
	if !strings.Contains(cfg.Action.Prompt, "/collections/Discord/Product Team\n") {
		t.Fatalf("prompt missing normalized default directory without trailing slash: %s", cfg.Action.Prompt)
	}
}

type v061CaptureAdmissions struct {
	onAdmit func(model.RunAssignment)
}

func (c *v061CaptureAdmissions) AdmitOneOff(_ context.Context, a model.RunAssignment, _ db.BindDestinations) (model.RunAssignment, error) {
	if c.onAdmit != nil {
		c.onAdmit(a)
	}
	return a, nil
}

func TestDocListTrailingSlashAndTableCreateOptionShorthand(t *testing.T) {
	t.Parallel()
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := morningtool.WithAccess(t.Context(), morningtool.Access{
			Subject:    auth.LocalAdmin,
			Management: true,
		})
		ws := workspace.New(store, nil)
		entries := map[string]agenttool.Entry{}
		for _, e := range morningtool.WorkspaceEntries(morningtool.APIKeyAccounts(nil), ws) {
			entries[e.Definition.ID] = e
		}
		invoke := func(id string, args any) (string, error) {
			entry := entries[id]
			raw, _ := json.Marshal(args)
			return entry.Execute(ctx, agenttool.ResolvedTool{ID: id}, raw)
		}

		rawCreate, err := invoke("table.create", map[string]any{
			"table": "/collections/demo/Room/Topics",
			"fields": []map[string]any{
				{"name": "Title", "kind": "text", "primary": true},
				{"name": "Category", "kind": "select", "config": map[string]any{"options": []string{"Tech", "Life", "其他"}}},
				{"name": "message", "kind": "message"},
			},
			"initialView": map[string]any{"hidden": []string{"message"}},
		})
		if err != nil {
			t.Fatalf("table.create with string option shorthand errored: %v", err)
		}
		var receipt struct {
			Status    string `json:"status"`
			Committed bool   `json:"committed"`
		}
		if err := json.Unmarshal([]byte(rawCreate), &receipt); err != nil || !receipt.Committed || receipt.Status != "committed" {
			t.Fatalf("table.create with string option shorthand did not commit: %s (%v)", rawCreate, err)
		}

		rawList, err := invoke("doc.list", map[string]any{"path": "/collections/demo/Room/"})
		if err != nil {
			t.Fatalf("doc.list with trailing slash failed: %v", err)
		}
		if !strings.Contains(rawList, "Topics") {
			t.Fatalf("doc.list with trailing slash missing Topics: %s", rawList)
		}

		rawWrite, writeErr := invoke("doc.write", map[string]any{"path": "/collections/demo/Room/", "content": "x"})
		if writeErr == nil {
			var writeReceipt struct {
				Status    string `json:"status"`
				Committed bool   `json:"committed"`
			}
			if json.Unmarshal([]byte(rawWrite), &writeReceipt) != nil || writeReceipt.Committed || writeReceipt.Status != "failed" {
				t.Fatalf("doc.write with trailing slash must remain strict and fail/uncommitted, got: %s", rawWrite)
			}
		}
	})
}

type v061HTTPModels struct {
	baseURL string
}

func (m v061HTTPModels) SelectModel(_ context.Context, _ string, _ llm.Requirements) (llm.ResolvedModel, error) {
	return llm.ResolvedModel{
		ModelID:    "test-http-model",
		ForwardID:  "test-http-model",
		BaseURL:    m.baseURL,
		Protocol:   llm.ProtocolCompletions,
		SchemaMode: "native",
		Info: llm.ModelInfo{
			Kind:          llm.KindLLM,
			ContextWindow: 32000,
		},
	}, nil
}
