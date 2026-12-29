package analyze_test

import (
	"context"
	"encoding/json/jsontext"
	"fmt"
	"strings"
	"sync"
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
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// M2 regression: chunk token estimation must include rendered Submessages lines so 16k models
// split long inline-submessage forwards cleanly and pass CheckInputBudget across single-session,
// multi-session, and bucketed modes while preserving submessage content in the rendered transcript.
func TestW2CM2SubmessageTokenEstimationPrevents16kOverflow(t *testing.T) {
	t.Parallel()

	buildForwardMessages := func(t *testing.T, chID base.ChannelID, sessID string) ([]model.Message, time.Time, time.Time) {
		t.Helper()
		t0 := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
		longSubText := strings.Repeat("转发记录内联子消息正文包含关键技术方案与排查细节", 20) // ~460 CJK chars ≈ 700 tokens
		msgs := make([]model.Message, 0, 20)
		for i := range 20 {
			subJSON, err := sqltype.EncodeJSON([]map[string]any{{
				"id":         fmt.Sprintf("sub_%02d", i+1),
				"position":   0,
				"senderID":   "u_inner",
				"senderName": "InnerSpeaker",
				"type":       "text",
				"content":    fmt.Sprintf("SUB_MARKER_%02d：%s", i+1, longSubText),
			}})
			if err != nil {
				t.Fatal(err)
			}
			replyTo := ""
			switch i {
			case 1:
				replyTo = "fwd_01" // in-chunk reply
			case 10:
				replyTo = "fwd_01" // cross-chunk reply
			case 15:
				replyTo = "fwd_outside_window" // out-of-page reply
			}
			msgs = append(msgs, model.Message{
				ChannelID:       chID,
				SessionID:       sessID,
				ID:              fmt.Sprintf("fwd_%02d", i+1),
				Time:            t0.Add(time.Duration(i) * time.Minute),
				SenderID:        "u_alice",
				SenderName:      "Alice",
				Type:            "forward",
				Content:         "",
				ReplyTo:         replyTo,
				Payload:         mustJSON(t, `{"forward":{"title":"记录"}}`),
				SubmessageCount: 1,
				Submessages:     subJSON,
			})
		}
		return msgs, t0.Add(-time.Minute), t0.Add(time.Hour)
	}

	probeMsgs, _, _ := buildForwardMessages(t, base.NewChannelID(), "s_probe")
	if tok := analyze.EstimateMessageTokens(probeMsgs[0]); tok < 400 {
		t.Fatalf("EstimateMessageTokens(forward with long inline submessage) = %d, want >= 400", tok)
	}

	extractUserTranscript := func(req llm.Request) string {
		var sb strings.Builder
		for _, m := range req.Messages {
			for _, p := range m.Parts {
				if p.Text != "" {
					sb.WriteString(p.Text)
				}
			}
		}
		return sb.String()
	}

	t.Run("single_session_free", func(t *testing.T) {
		t.Parallel()
		chID := base.NewChannelID()
		msgs, start, end := buildForwardMessages(t, chID, "s_m2_single")
		var mu sync.Mutex
		var allPromptText strings.Builder
		reqCount := 0
		svc := analyze.New(
			&stubChannels{ch: model.Channel{ID: chID, Name: "TG"}, sess: model.Session{ID: "s_m2_single", ChannelID: chID}, messages: msgs},
			w2bWindowModel{window: 16384},
			funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				if err := req.CheckInputBudget(); err != nil {
					return llm.Response{}, fmt.Errorf("single-session 16k budget exceeded: %w", err)
				}
				mu.Lock()
				reqCount++
				allPromptText.WriteString(extractUserTranscript(req))
				mu.Unlock()
				return llm.Response{Status: "completed", Text: `{"items":[],"chunkSummary":"single ok"}`}, nil
			}),
			nil, nil, nil,
		)
		out, err := svc.Map(t.Context(), analyze.MapInput{
			ChannelID: chID, SessionID: "s_m2_single",
			Start: start.Format(time.RFC3339), End: end.Format(time.RFC3339),
			Prompt: "汇总转发记录", Timezone: "UTC",
		})
		if err != nil {
			t.Fatalf("single-session Map failed: %v", err)
		}
		if out.Stats.TotalChunks < 2 || reqCount < 2 {
			t.Fatalf("expected 16k split into >= 2 chunks, got chunks=%d reqs=%d", out.Stats.TotalChunks, reqCount)
		}
		if out.Stats.SucceededMessages != 20 || out.Stats.FailedMessages != 0 || len(out.FailedChunks) != 0 {
			t.Fatalf("expected all 20 succeeded with 0 failed, got stats=%+v failed=%+v", out.Stats, out.FailedChunks)
		}
		combined := allPromptText.String()
		for _, want := range []string{"SUB_MARKER_01", "SUB_MARKER_10", "SUB_MARKER_20"} {
			if !strings.Contains(combined, want) {
				t.Fatalf("submessage content %q missing from LLM transcript", want)
			}
		}
	})

	t.Run("multi_session_free", func(t *testing.T) {
		t.Parallel()
		dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			ch, err := store.EnsureChannel(t.Context(), "telegram", "w2c-m2-multi")
			if err != nil {
				t.Fatal(err)
			}
			const tablePath = "/collections/w2c/M2MultiBudget"
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(fmt.Sprintf(`{
				"path": %q,
				"fields": [
					{"name": "主题", "kind": "text", "primary": true},
					{"name": "message", "kind": "message"}
				]
			}`, tablePath)), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable: %+v %v", res, err)
			}
			msgs, start, end := buildForwardMessages(t, ch.ID, "s_m2_multi")
			var mu sync.Mutex
			var allPromptText strings.Builder
			reqCount := 0
			svc := analyze.New(
				&stubChannels{ch: ch, sess: model.Session{ID: "s_m2_multi", ChannelID: ch.ID}, messages: msgs},
				w2bWindowModel{window: 16384},
				funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
					if err := req.CheckInputBudget(); err != nil {
						return llm.Response{}, fmt.Errorf("multi-session 16k budget exceeded: %w", err)
					}
					mu.Lock()
					reqCount++
					allPromptText.WriteString(extractUserTranscript(req))
					mu.Unlock()
					return llm.Response{Status: "completed", Text: `{"items":[{"主题":"记录","message":"⟦1⟧"}],"chunkSummary":"multi ok"}`}, nil
				}),
				ws, nil, nil,
			)
			out, err := svc.Map(adminCtx, analyze.MapInput{
				Sessions: []analyze.MapSessionRef{{ChannelID: ch.ID, SessionID: "s_m2_multi"}},
				Start:    start.Format(time.RFC3339), End: end.Format(time.RFC3339),
				Prompt: "提取转发记录", Table: tablePath, Timezone: "UTC",
			})
			if err != nil {
				t.Fatalf("multi-session Map failed: %v", err)
			}
			if out.Stats.TotalChunks < 2 || reqCount < 2 {
				t.Fatalf("expected multi-session 16k split into >= 2 chunks, got chunks=%d reqs=%d", out.Stats.TotalChunks, reqCount)
			}
			if out.Stats.SucceededMessages != 20 || out.Stats.FailedMessages != 0 || len(out.FailedChunks) != 0 {
				t.Fatalf("expected all 20 multi-session messages succeeded, got stats=%+v failed=%+v", out.Stats, out.FailedChunks)
			}
			combined := allPromptText.String()
			for _, want := range []string{"SUB_MARKER_01", "SUB_MARKER_20"} {
				if !strings.Contains(combined, want) {
					t.Fatalf("multi-session submessage content %q missing from LLM transcript", want)
				}
			}
		})
	})

	t.Run("bucketed_day", func(t *testing.T) {
		t.Parallel()
		dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			ch, err := store.EnsureChannel(t.Context(), "telegram", "w2c-m2-bucket")
			if err != nil {
				t.Fatal(err)
			}
			const tablePath = "/collections/w2c/M2BucketBudget"
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(fmt.Sprintf(`{
				"path": %q,
				"fields": [
					{"name": "日期", "kind": "text", "primary": true},
					{"name": "摘要", "kind": "text"}
				]
			}`, tablePath)), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable: %+v %v", res, err)
			}
			msgs, start, end := buildForwardMessages(t, ch.ID, "s_m2_bucket")
			var mu sync.Mutex
			var allPromptText strings.Builder
			reqCount := 0
			svc := analyze.New(
				&stubChannels{ch: ch, sess: model.Session{ID: "s_m2_bucket", ChannelID: ch.ID}, messages: msgs},
				w2bWindowModel{window: 16384},
				funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
					if err := req.CheckInputBudget(); err != nil {
						return llm.Response{}, fmt.Errorf("bucketed 16k budget exceeded: %w", err)
					}
					mu.Lock()
					reqCount++
					allPromptText.WriteString(extractUserTranscript(req))
					mu.Unlock()
					return llm.Response{Status: "completed", Text: `{"items":[{"摘要":"ok"}],"chunkSummary":"bucket ok"}`}, nil
				}),
				ws, nil, nil,
			)
			out, err := svc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID, SessionID: "s_m2_bucket",
				Start: start.Format(time.RFC3339), End: end.Format(time.RFC3339),
				Grain: "day", Match: []string{"日期"},
				Set:    map[string]any{"日期": "$bucket.date"},
				Prompt: "按天汇总转发记录", Table: tablePath, Timezone: "UTC",
			})
			if err != nil {
				t.Fatalf("bucketed Map failed: %v", err)
			}
			if out.Stats.TotalChunks < 2 || reqCount < 2 {
				t.Fatalf("expected bucketed 16k split into >= 2 chunks, got chunks=%d reqs=%d", out.Stats.TotalChunks, reqCount)
			}
			if out.Stats.SucceededMessages != 20 || out.Stats.FailedMessages != 0 || len(out.FailedChunks) != 0 {
				t.Fatalf("expected all 20 bucketed messages succeeded, got stats=%+v failed=%+v", out.Stats, out.FailedChunks)
			}
			combined := allPromptText.String()
			for _, want := range []string{"SUB_MARKER_01", "SUB_MARKER_20"} {
				if !strings.Contains(combined, want) {
					t.Fatalf("bucketed submessage content %q missing from LLM transcript", want)
				}
			}
		})
	})
}
