package analyze_test

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/analyze"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

type w2bWindowModel struct {
	window int64
}

func (m w2bWindowModel) SelectModel(_ context.Context, _ string, _ llm.Requirements) (llm.ResolvedModel, error) {
	return llm.ResolvedModel{
		ModelID:   "w2b-test-model",
		ForwardID: "w2b-test-model",
		Protocol:  llm.ProtocolCompletions,
		Info: llm.ModelInfo{
			Kind:          llm.KindLLM,
			ContextWindow: m.window,
		},
	}, nil
}

type w2bLocalDirChannels struct {
	*stubChannels
	hasLocal bool
	groups   map[string]model.Group
}

func (s *w2bLocalDirChannels) HasLocalDirectory(context.Context, base.ChannelID) (bool, error) {
	return s.hasLocal, nil
}

func (s *w2bLocalDirChannels) LocalContactsByIDs(_ context.Context, _ base.ChannelID, ids []string) ([]model.Contact, error) {
	out := make([]model.Contact, 0, len(ids))
	for _, id := range ids {
		if c, ok := s.contacts[id]; ok {
			out = append(out, c)
		}
	}
	return out, nil
}

func (s *w2bLocalDirChannels) LocalGroup(_ context.Context, _ base.ChannelID, groupID string) (model.Group, error) {
	if g, ok := s.groups[groupID]; ok {
		return g, nil
	}
	return model.Group{}, errors.ErrNotFound
}

func (s *w2bLocalDirChannels) LocalContact(_ context.Context, _ base.ChannelID, contactID string) (model.Contact, error) {
	if c, ok := s.contacts[contactID]; ok {
		return c, nil
	}
	return model.Contact{}, errors.ErrNotFound
}

func mustJSON(t *testing.T, raw string) sqltype.JSON {
	t.Helper()
	val, err := sqltype.ParseJSON([]byte(raw))
	if err != nil {
		t.Fatalf("ParseJSON(%q): %v", raw, err)
	}
	return val
}

// Probe 6.1: Local anchor ⟦n⟧ format, legacy #n compatibility, and zero corruption of PR #39 / issue #12.
func TestW2BLocalAnchorsAndHashTextPreservation(t *testing.T) {
	t.Parallel()
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "telegram", "w2b-anchors")
		if err != nil {
			t.Fatalf("EnsureChannel: %v", err)
		}

		const tablePath = "/collections/w2b/AnchorPreservation"
		createBody := fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "主题", "kind": "text", "primary": true},
				{"name": "讨论要点", "kind": "text"},
				{"name": "message", "kind": "message"}
			]
		}`, tablePath)
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable: %+v %v", res, err)
		}

		t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
		msgs := make([]model.Message, 0, 12)
		for i := range 12 {
			replyTo := ""
			if i == 2 {
				replyTo = "m1"
			}
			content := fmt.Sprintf("Message %d about PR #39 and issue #12", i+1)
			msgs = append(msgs, model.Message{
				ChannelID:  ch.ID,
				SessionID:  "grp_anchors",
				ID:         fmt.Sprintf("m%d", i+1),
				Time:       t0.Add(time.Duration(i) * time.Minute),
				SenderID:   "u_alice",
				SenderName: "Alice",
				Type:       "text",
				ReplyTo:    replyTo,
				Content:    content,
			})
		}

		var capturedReq llm.Request
		llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
			capturedReq = req
			body := map[string]any{
				"chunkSummary": "团队回顾了 PR #39（⟦3⟧）以及 issue #12 在 ⟦12⟧ 的进展，结论一致。",
				"items": []map[string]any{
					{
						"主题":      "合入 PR #39 修复 issue #12 ⟦3⟧",
						"讨论要点":    "在 ⟦3⟧ 提出 PR #39 方案，并在（⟦3⟧、⟦4⟧）确认解决 issue #12。",
						"message": "⟦12⟧",
					},
					{
						"主题":      "历史锚点兼容验证 PR #39",
						"讨论要点":    "保留 issue #12 与 PR #39，清理泄露 ⟦3⟧-⟦5⟧ 标记。",
						"message": "#2",
					},
				},
			}
			raw, _ := json.Marshal(body)
			return llm.Response{Status: "completed", Text: string(raw)}, nil
		})

		svc := analyze.New(
			&stubChannels{ch: ch, sess: model.Session{ID: "grp_anchors", ChannelID: ch.ID, Name: "Dev"}, messages: msgs},
			stubModels{},
			llmStub,
			ws,
			nil,
			nil,
		)
		out, err := svc.Map(adminCtx, analyze.MapInput{
			ChannelID: ch.ID,
			SessionID: "grp_anchors",
			Start:     t0.Add(-time.Minute).Format(time.RFC3339),
			End:       t0.Add(time.Hour).Format(time.RFC3339),
			Prompt:    "提取开发议题",
			Table:     tablePath,
		})
		if err != nil {
			t.Fatalf("Map failed: %v", err)
		}

		userPrompt := capturedReq.Messages[0].Parts[0].Text
		if !strings.Contains(userPrompt, "⟦1⟧ ") || !strings.Contains(userPrompt, "⟦12⟧ ") {
			t.Fatalf("expected ⟦n⟧ local anchors in transcript:\n%s", userPrompt)
		}
		if !strings.Contains(userPrompt, "↩⟦1⟧") {
			t.Fatalf("expected in-chunk reply cue ↩⟦1⟧ in transcript:\n%s", userPrompt)
		}
		if !strings.Contains(capturedReq.Instructions, "⟦1⟧") {
			t.Fatalf("expected instructions to specify ⟦1⟧ local anchor syntax:\n%s", capturedReq.Instructions)
		}

		if len(out.Chunks) != 1 {
			t.Fatalf("expected 1 chunk, got %d", len(out.Chunks))
		}
		sum := out.Chunks[0].Summary
		if !strings.Contains(sum, "PR #39") || !strings.Contains(sum, "issue #12") {
			t.Fatalf("chunkSummary corrupted #n text: %q", sum)
		}
		if strings.Contains(sum, "⟦") || strings.Contains(sum, "⟧") {
			t.Fatalf("chunkSummary leaked local anchor: %q", sum)
		}

		targetJSON, _ := json.Marshal(tablePath)
		page, err := ws.Rows(adminCtx, targetJSON, jsontext.Value(`{"keys":"name","limit":20}`))
		if err != nil {
			t.Fatalf("ws.Rows: %v", err)
		}
		if len(page.Items) != 2 {
			t.Fatalf("expected 2 persisted rows, got %d", len(page.Items))
		}
		wantURI12 := uri.FormatMessageURI(string(ch.ID), "grp_anchors", "m12")
		wantURI2 := uri.FormatMessageURI(string(ch.ID), "grp_anchors", "m2")
		seenURIs := map[string]bool{}
		for _, row := range page.Items {
			var topic, points, msgURI string
			_ = json.Unmarshal(row.Values["主题"], &topic)
			_ = json.Unmarshal(row.Values["讨论要点"], &points)
			_ = json.Unmarshal(row.Values["message"], &msgURI)
			seenURIs[msgURI] = true
			if !strings.Contains(topic, "PR #39") {
				t.Fatalf("persisted 主题 corrupted PR #39: %q", topic)
			}
			if !strings.Contains(points, "PR #39") || !strings.Contains(points, "issue #12") {
				t.Fatalf("persisted 讨论要点 corrupted PR #39 / issue #12: %q", points)
			}
			if strings.Contains(topic, "⟦") || strings.Contains(points, "⟦") {
				t.Fatalf("persisted text leaked ⟦n⟧: topic=%q points=%q", topic, points)
			}
		}
		if !seenURIs[wantURI12] || !seenURIs[wantURI2] {
			t.Fatalf("expected both ⟦12⟧ (%s) and legacy #2 (%s) to resolve, got %v", wantURI12, wantURI2, seenURIs)
		}
	})
}

// Probe 6.2: Sticker emoji noise filtering + standard Channel v1 Payload rendering (zero private payload.telegram.* reads).
func TestW2BStickerEmojiNoiseFilterAndStandardPayloadRendering(t *testing.T) {
	t.Parallel()

	t.Run("sticker_emoji_noise_filter", func(t *testing.T) {
		mediaSticker := mustJSON(t, `[{"type":"sticker","url":"media://s1"}]`)
		noiseCases := []model.Message{
			{Type: "sticker", Content: "😂"},
			{Type: "sticker", Content: "👍🏻"},
			{Type: "sticker", Content: "👨‍👩‍👧‍👦"},
			{Type: "sticker", Content: "❤️‍🔥"},
			{Type: "sticker", Content: "  😂  ", Media: mediaSticker},
			{Type: "sticker", Content: "👍🏻", Media: mediaSticker},
			{Type: "sticker", Content: "👨‍👩‍👧‍👦", Media: mediaSticker},
			{Type: "sticker", Content: "🇨🇳"},
			{Type: "sticker", Content: "1️⃣"},
			{Type: "sticker", Content: ""},
		}
		for i, m := range noiseCases {
			if !analyze.IsNoiseMessage(m) {
				t.Fatalf("case[%d] expected sticker %q (media=%s) to be filtered as noise", i, m.Content, string(m.Media.Bytes()))
			}
		}

		keepCases := []model.Message{
			{Type: "sticker", Content: "同意这个方案 😂", Media: mediaSticker},
			{Type: "text", Content: "😂"},
			{Type: "text", Content: "👍🏻"},
			{Type: "voice", Content: "", Payload: mustJSON(t, `{"transcript":"明天上午十点同步"}`)},
			{Type: "link", Content: "", Payload: mustJSON(t, `{"link":{"title":"Go 1.27 Release"}}`)},
		}
		for i, m := range keepCases {
			if analyze.IsNoiseMessage(m) {
				t.Fatalf("keepCase[%d] type=%q content=%q payload=%s must NOT be filtered as noise", i, m.Type, m.Content, string(m.Payload.Bytes()))
			}
		}
	})

	t.Run("standard_payload_rendering_and_quote_dedup", func(t *testing.T) {
		loc := time.FixedZone("CST", 8*3600)
		t0 := time.Date(2026, 12, 20, 11, 0, 0, 0, loc)
		longLinkDesc := strings.Repeat("深入解析分布式架构与缓存一致性实践", 12)
		longQuoteText := strings.Repeat("这是一段非常长的引用原文内容用于检验八十字截断规则", 6)

		parentMsg := model.Message{
			ID: "m_parent", Time: t0.Add(-10 * time.Minute), SenderID: "u_bob", SenderName: "Bob",
			Type: "text", Content: "上周讨论的发布窗口确定在周五",
		}
		msgs := []model.Message{
			{
				ID: "m1", Time: t0, SenderID: "u_alice", SenderName: "Alice", Type: "voice",
				Media:   mustJSON(t, `[{"type":"voice","durationMilliseconds":15000}]`),
				Payload: mustJSON(t, `{"transcript":"下周二完成灰度发布"}`),
			},
			{
				ID: "m2", Time: t0.Add(time.Minute), SenderID: "u_alice", SenderName: "Alice", Type: "text",
				Content: "重要通知内容",
				Payload: mustJSON(t, `{"forward":{"title":"官方技术频道"},"telegram":{"forward_from_chat":{"title":"SECRET_TG_PRIVATE_KEY"}}}`),
			},
			{
				ID: "m3", Time: t0.Add(2 * time.Minute), SenderID: "u_alice", SenderName: "Alice", Type: "text",
				Content: "推荐阅读",
				Payload: mustJSON(t, fmt.Sprintf(`{"link":{"url":"https://example.com/a","title":"架构演进","description":%q}}`, longLinkDesc)),
			},
			{
				ID: "m4", Time: t0.Add(3 * time.Minute), SenderID: "u_alice", SenderName: "Alice", Type: "text",
				Content: "同意这个窗口",
				ReplyTo: "m_parent",
				Payload: mustJSON(t, `{"quote":{"messageID":"m_parent","senderName":"Bob","content":"QUOTE_SHOULD_NOT_DUPLICATE"}}`),
			},
			{
				ID: "m5", Time: t0.Add(4 * time.Minute), SenderID: "u_alice", SenderName: "Alice", Type: "text",
				Content: "补充一点",
				ReplyTo: "m_missing_old",
				Payload: mustJSON(t, fmt.Sprintf(`{"quote":{"messageID":"m_missing_old","senderName":"Carol","content":%q}}`, longQuoteText)),
			},
			{
				ID: "m6", Time: t0.Add(5 * time.Minute), SenderID: "u_alice", SenderName: "Alice", Type: "location",
				Payload: mustJSON(t, `{"location":{"name":"中关村软件园","address":"海淀区东北旺西路8号","latitude":40.05,"longitude":116.29}}`),
			},
			{
				ID: "m7", Time: t0.Add(6 * time.Minute), SenderID: "u_alice", SenderName: "Alice", Type: "contact",
				Payload: mustJSON(t, `{"contact":{"contactID":"u_99","name":"张伟"}}`),
			},
		}

		tr, _ := analyze.BuildChunkTranscript(analyze.TranscriptInput{
			ChannelID:       base.ChannelID("ch_p62"),
			SessionID:       "s_p62",
			Messages:        msgs,
			ReplyAnchors:    map[string]model.Message{"m_parent": parentMsg},
			Location:        loc,
			UseLocalAnchors: true,
		})

		if !strings.Contains(tr, "下周二完成灰度发布") {
			t.Fatalf("missing voice payload.transcript in transcript:\n%s", tr)
		}
		if !strings.Contains(tr, "官方技术频道") {
			t.Fatalf("missing payload.forward title in transcript:\n%s", tr)
		}
		if strings.Contains(tr, "SECRET_TG_PRIVATE_KEY") {
			t.Fatalf("transcript must NEVER read payload.telegram.* private keys:\n%s", tr)
		}
		if !strings.Contains(tr, "架构演进") {
			t.Fatalf("missing payload.link title in transcript:\n%s", tr)
		}
		if strings.Contains(tr, longLinkDesc) {
			t.Fatalf("payload.link summary must be truncated <= 120 runes:\n%s", tr)
		}
		if !strings.Contains(tr, "↩(Bob ") {
			t.Fatalf("expected ReplyAnchors hit to render ↩(Bob ...):\n%s", tr)
		}
		if strings.Contains(tr, "QUOTE_SHOULD_NOT_DUPLICATE") {
			t.Fatalf("payload.quote must NOT duplicate when m.ReplyTo hit ReplyAnchors:\n%s", tr)
		}
		if !strings.Contains(tr, "Carol") || !strings.Contains(tr, "这是一段非常长的引用原文") {
			t.Fatalf("expected fallback payload.quote when ReplyTo missed ReplyAnchors:\n%s", tr)
		}
		if strings.Contains(tr, longQuoteText) {
			t.Fatalf("fallback payload.quote must be truncated <= 80 runes:\n%s", tr)
		}
		if !strings.Contains(tr, "中关村软件园") {
			t.Fatalf("missing payload.location in transcript:\n%s", tr)
		}
		if !strings.Contains(tr, "张伟") {
			t.Fatalf("missing payload.contact in transcript:\n%s", tr)
		}
		if strings.Contains(tr, "[location] [location:") || strings.Contains(tr, "[contact] [contact:") {
			t.Fatalf("redundant bare type fallback alongside payload label:\n%s", tr)
		}
	})
}

// Probe 6.3: Small context window clamping (<20000 vs unclamped 0), EstimateMessageTokens alignment,
// ReplyAnchors across chunks, and default overlap=8 truncated <= 200 runes.
func TestW2BSmallContextWindowClampReplyAnchorsAndTruncatedOverlap(t *testing.T) {
	t.Parallel()

	t.Run("small_window_clamped_and_zero_window_unclamped", func(t *testing.T) {
		chID := base.NewChannelID()
		t0 := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
		// Build 20 voice messages carrying ~700 tokens each ONLY in payload.transcript (~14,000 tokens total):
		// - If EstimateMessageTokens ignores payload.transcript, total estimate is only 20*12=240 tokens -> 1 chunk -> overflows 16k!
		// - With EstimateMessageTokens using FormatMessageBody + 16384 clamp (~8.6k budget), must split into >= 2 chunks
		//   and EVERY request passes req.CheckInputBudget().
		// - With ContextWindow=0, stays 1 chunk (<= 20,000 defaultChunkBudget).
		transcriptBody := strings.Repeat("讨论数据库迁移和索引优化细节", 30) // ~420 CJK chars ≈ 640 tokens
		msgs := make([]model.Message, 0, 20)
		for i := range 20 {
			msgs = append(msgs, model.Message{
				ChannelID:  chID,
				SessionID:  "s_win",
				ID:         fmt.Sprintf("v_%02d", i+1),
				Time:       t0.Add(time.Duration(i) * time.Minute),
				SenderID:   "u_alice",
				SenderName: "Alice",
				Type:       "voice",
				Content:    "",
				Payload:    mustJSON(t, fmt.Sprintf(`{"transcript":"第%d段：%s"}`, i+1, transcriptBody)),
			})
		}

		// Verify EstimateMessageTokens actually counts rendered payload transcript.
		if tok := analyze.EstimateMessageTokens(msgs[0]); tok < 400 {
			t.Fatalf("EstimateMessageTokens(%s) = %d, expected >= 400 covering rendered payload.transcript", msgs[0].ID, tok)
		}

		var smallReqs []llm.Request
		var mu sync.Mutex
		smallSvc := analyze.New(
			&stubChannels{ch: model.Channel{ID: chID, Name: "TG"}, sess: model.Session{ID: "s_win", ChannelID: chID}, messages: msgs},
			w2bWindowModel{window: 16384},
			funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				mu.Lock()
				smallReqs = append(smallReqs, req)
				mu.Unlock()
				if err := req.CheckInputBudget(); err != nil {
					return llm.Response{}, fmt.Errorf("16k model input overflow: %w", err)
				}
				return llm.Response{Status: "completed", Text: `{"items":[],"chunkSummary":"small ok"}`}, nil
			}),
			nil, nil, nil,
		)
		outSmall, err := smallSvc.Map(t.Context(), analyze.MapInput{
			ChannelID: chID, SessionID: "s_win",
			Start: t0.Add(-time.Minute).Format(time.RFC3339), End: t0.Add(time.Hour).Format(time.RFC3339),
			Prompt: "总结讨论",
		})
		if err != nil {
			t.Fatalf("16k model Map failed: %v", err)
		}
		if outSmall.Stats.TotalChunks < 2 {
			t.Fatalf("expected 16384 context window to clamp budget < 20000 and split into >= 2 chunks, got %d", outSmall.Stats.TotalChunks)
		}

		zeroSvc := analyze.New(
			&stubChannels{ch: model.Channel{ID: chID, Name: "TG"}, sess: model.Session{ID: "s_win", ChannelID: chID}, messages: msgs},
			w2bWindowModel{window: 0},
			funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
				return llm.Response{Status: "completed", Text: `{"items":[],"chunkSummary":"zero ok"}`}, nil
			}),
			nil, nil, nil,
		)
		outZero, err := zeroSvc.Map(t.Context(), analyze.MapInput{
			ChannelID: chID, SessionID: "s_win",
			Start: t0.Add(-time.Minute).Format(time.RFC3339), End: t0.Add(time.Hour).Format(time.RFC3339),
			Prompt: "总结讨论",
		})
		if err != nil {
			t.Fatalf("ContextWindow=0 Map failed: %v", err)
		}
		if outZero.Stats.TotalChunks != 1 {
			t.Fatalf("expected ContextWindow=0 to stay unclamped at 20000 (1 chunk), got %d", outZero.Stats.TotalChunks)
		}
	})

	t.Run("cross_chunk_reply_anchors_and_truncated_overlap_8", func(t *testing.T) {
		chID := base.NewChannelID()
		t0 := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
		longBody := strings.Repeat("这是一条超过三百字的长消息用于验证重叠上下文截断机制", 14) // > 330 runes
		msgs := make([]model.Message, 0, 12)
		for i := range 10 {
			msgs = append(msgs, model.Message{
				ChannelID:  chID,
				SessionID:  "s_ov",
				ID:         fmt.Sprintf("c1_%02d", i+1),
				Time:       t0.Add(time.Duration(i) * time.Minute),
				SenderID:   "u_alice",
				SenderName: "Alice",
				Type:       "text",
				Content:    fmt.Sprintf("消息%02d：%s", i+1, longBody),
			})
		}
		// Place chunk 2 after a 2-hour silence gap; reply directly to c1_01 (which is OUTSIDE the 8-message overlap c1_03..c1_10!)
		t2 := t0.Add(2 * time.Hour)
		msgs = append(msgs,
			model.Message{
				ChannelID:  chID,
				SessionID:  "s_ov",
				ID:         "c2_01",
				Time:       t2,
				SenderID:   "u_bob",
				SenderName: "Bob",
				Type:       "text",
				ReplyTo:    "c1_01",
				Content:    "回复最早那条消息01",
			},
			model.Message{
				ChannelID:  chID,
				SessionID:  "s_ov",
				ID:         "c2_02",
				Time:       t2.Add(time.Minute),
				SenderID:   "u_bob",
				SenderName: "Bob",
				Type:       "text",
				Content:    "第二块后续消息",
			},
		)

		// Set chunk budget so Chunk 1 holds all 10 messages (~5000 tokens) and hits >= 60% before the 2h gap.
		chunk1Tokens := int64(0)
		for i := range 10 {
			chunk1Tokens += analyze.EstimateMessageTokens(msgs[i])
		}
		budget := chunk1Tokens + 50

		var prompts []string
		var mu sync.Mutex
		svc := analyze.New(
			&stubChannels{ch: model.Channel{ID: chID, Name: "TG"}, sess: model.Session{ID: "s_ov", ChannelID: chID}, messages: msgs},
			stubModels{},
			funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				mu.Lock()
				prompts = append(prompts, req.Messages[0].Parts[0].Text)
				mu.Unlock()
				return llm.Response{Status: "completed", Text: `{"items":[],"chunkSummary":"ok"}`}, nil
			}),
			nil, nil, nil,
		)
		svc.SetChunkBudget(budget)

		out, err := svc.Map(t.Context(), analyze.MapInput{
			ChannelID: chID, SessionID: "s_ov",
			Start: t0.Add(-time.Minute).Format(time.RFC3339), End: t2.Add(time.Hour).Format(time.RFC3339),
			Prompt:   "提取议题",
			Timezone: "UTC",
		})
		if err != nil {
			t.Fatalf("Map failed: %v", err)
		}
		if out.Stats.TotalChunks != 2 {
			t.Fatalf("expected 2 chunks, got %d", out.Stats.TotalChunks)
		}

		var chunk2Prompt string
		for _, p := range prompts {
			if strings.Contains(p, "回复最早那条消息01") {
				chunk2Prompt = p
				break
			}
		}
		if chunk2Prompt == "" {
			t.Fatalf("did not capture chunk 2 prompt")
		}
		// 1. Cross-chunk reply to c1_01 (outside overlap) must render ↩(Alice 12-20 09:00「消息01：...」)
		if !strings.Contains(chunk2Prompt, "↩(Alice 12-20 09:00「消息01：") {
			t.Fatalf("expected cross-chunk ReplyAnchors cue ↩(Alice 12-20 09:00「消息01：...) in chunk 2:\n%s", chunk2Prompt)
		}
		// 2. Overlap section must contain 8 messages (c1_03..c1_10), each body <= 200 runes
		_, afterCtx, ok := strings.Cut(chunk2Prompt, "context (read-only, not citable):\n")
		if !ok {
			t.Fatalf("missing overlap context header in chunk 2:\n%s", chunk2Prompt)
		}
		ctxBlock, _, ok := strings.Cut(afterCtx, "\n\nmessages:\n")
		if !ok {
			t.Fatalf("missing messages section after overlap context:\n%s", chunk2Prompt)
		}
		lines := strings.Split(strings.TrimSpace(ctxBlock), "\n")
		if len(lines) != 8 {
			t.Fatalf("expected default overlap=8 lines, got %d:\n%s", len(lines), ctxBlock)
		}
		for i, line := range lines {
			_, body, found := strings.Cut(line, ": ")
			if !found {
				t.Fatalf("unexpected overlap line[%d] format: %q", i, line)
			}
			if rc := utf8.RuneCountInString(body); rc > 200 {
				t.Fatalf("overlap line[%d] body has %d runes > 200: %q", i, rc, body)
			}
			if !strings.HasSuffix(body, "…") {
				t.Fatalf("expected long overlap line[%d] to be truncated with ellipsis: %q", i, body)
			}
		}
	})
}

// Probe 6.4: LocalGroup directory lookup resolves sender kind=group without -100 prefix hardcoding and produces zero Identity kind mismatch WARN.
func TestW2BLocalGroupIdentityResolutionZeroWarn(t *testing.T) {
	t.Parallel()
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		var logBuf bytes.Buffer
		logger := zerolog.New(&logBuf)
		adminCtx := logger.WithContext(auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}))
		ws := workspace.New(store, nil)

		ch, err := store.EnsureChannel(t.Context(), "telegram", "w2b-localgroup")
		if err != nil {
			t.Fatalf("EnsureChannel: %v", err)
		}

		// Deliberately use a group/channel ID WITHOUT "-100" prefix to verify directory lookup (not prefix hardcoding).
		const channelSenderID = "pub_news_broadcast"
		if err := store.SaveGroup(t.Context(), model.Group{
			ChannelID: ch.ID,
			ID:        channelSenderID,
			Name:      "官方公告频道",
		}, nil); err != nil {
			t.Fatalf("SaveGroup: %v", err)
		}

		const freeTable = "/collections/w2b/FreeGroupIdentity"
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "主题", "kind": "text", "primary": true},
				{"name": "参与者", "kind": "identity", "config": {"multiple": true}},
				{"name": "message", "kind": "message"}
			]
		}`, freeTable)), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable free: %+v %v", res, err)
		}

		const dayTable = "/collections/w2b/DayGroupIdentity"
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "日期", "kind": "date", "primary": true, "config": {"withTime": false}},
				{"name": "最活跃发送者", "kind": "identity"},
				{"name": "摘要", "kind": "text"}
			]
		}`, dayTable)), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable day: %+v %v", res, err)
		}

		t0 := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
		msgs := []model.Message{
			{ChannelID: ch.ID, SessionID: "grp_chat", ID: "m1", Time: t0, SenderID: channelSenderID, SenderName: "官方公告频道", Type: "text", Content: "v0.7 版本发布公告"},
			{ChannelID: ch.ID, SessionID: "grp_chat", ID: "m2", Time: t0.Add(time.Minute), SenderID: channelSenderID, SenderName: "官方公告频道", Type: "text", Content: "升级注意事项"},
			{ChannelID: ch.ID, SessionID: "grp_chat", ID: "m3", Time: t0.Add(2 * time.Minute), SenderID: "u_alice", SenderName: "Alice", Type: "text", Content: "收到，准备升级"},
		}

		chStub := &w2bLocalDirChannels{
			stubChannels: &stubChannels{
				ch:       ch,
				sess:     model.Session{ID: "grp_chat", ChannelID: ch.ID, Name: "用户讨论群"},
				messages: msgs,
				contacts: map[string]model.Contact{
					"u_alice": {ChannelID: ch.ID, ID: "u_alice", Name: "Alice"},
				},
			},
			hasLocal: true,
			groups: map[string]model.Group{
				channelSenderID: {ChannelID: ch.ID, ID: channelSenderID, Name: "官方公告频道"},
			},
		}

		svc := analyze.New(
			chStub,
			stubModels{},
			funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				if strings.Contains(req.Instructions, "strictly 1 item") {
					return llm.Response{Status: "completed", Text: `{"chunkSummary":"公告发布日。","items":[{"摘要":"官方公告频道发布 v0.7 升级通知。"}]}`}, nil
				}
				return llm.Response{Status: "completed", Text: `{"chunkSummary":"官方公告频道发布 v0.7。","items":[{"主题":"v0.7 发布","参与者":["官方公告频道","Alice"],"message":"⟦1⟧"},{"主题":"升级注意事项","参与者":[],"message":"⟦2⟧"}]}`}, nil
			}),
			ws, nil, nil,
		)

		outFree, err := svc.Map(adminCtx, analyze.MapInput{
			ChannelID: ch.ID, SessionID: "grp_chat",
			Start: t0.Add(-time.Minute).Format(time.RFC3339), End: t0.Add(time.Hour).Format(time.RFC3339),
			Prompt: "提取讨论", Table: freeTable,
		})
		if err != nil {
			t.Fatalf("free Map failed: %v", err)
		}

		wantGroupURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindGroup, channelSenderID)
		wantContactURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "u_alice")

		if len(outFree.TopSenders) != 2 {
			t.Fatalf("expected 2 topSenders, got %+v", outFree.TopSenders)
		}
		if outFree.TopSenders[0].SenderID != channelSenderID || outFree.TopSenders[0].Kind != model.IdentityKindGroup || outFree.TopSenders[0].IdentityURI != wantGroupURI {
			t.Fatalf("expected topSender[0] kind=%q group URI %s, got %+v", model.IdentityKindGroup, wantGroupURI, outFree.TopSenders[0])
		}
		if outFree.TopSenders[1].IdentityURI != wantContactURI || outFree.TopSenders[1].Kind != model.IdentityKindContact {
			t.Fatalf("expected topSender[1] contact kind/URI, got %+v", outFree.TopSenders[1])
		}

		outDay, err := svc.Map(adminCtx, analyze.MapInput{
			ChannelID: ch.ID, SessionID: "grp_chat",
			Start: t0.Add(-time.Minute).Format(time.RFC3339), End: t0.Add(time.Hour).Format(time.RFC3339),
			Grain: "day", Timezone: "UTC",
			Prompt: "每日汇总", Table: dayTable,
			Set:   map[string]any{"日期": "$bucket.date", "最活跃发送者": "$unit.topSender"},
			Match: []string{"日期"},
		})
		if err != nil {
			t.Fatalf("day Map failed: %v", err)
		}
		if outDay.TotalRows == nil || *outDay.TotalRows != 1 {
			t.Fatalf("expected 1 day row, got %+v", outDay.TotalRows)
		}

		dayTarget, _ := json.Marshal(dayTable)
		dayRows, err := ws.Rows(adminCtx, dayTarget, jsontext.Value(`{"keys":"name","limit":10}`))
		if err != nil || len(dayRows.Items) != 1 {
			t.Fatalf("day ws.Rows: %v len=%d", err, len(dayRows.Items))
		}
		var topSpeakerURI string
		_ = json.Unmarshal(dayRows.Items[0].Values["最活跃发送者"], &topSpeakerURI)
		if topSpeakerURI != wantGroupURI {
			t.Fatalf("expected bucket $unit.topSender = %s, got %q", wantGroupURI, topSpeakerURI)
		}

		if strings.Contains(logBuf.String(), "Identity kind mismatch") {
			t.Fatalf("expected ZERO 'Identity kind mismatch' warnings in logs, got:\n%s", logBuf.String())
		}
	})
}

func TestW2BMultiSessionSmallWindowClampAndReplyAnchors(t *testing.T) {
	t.Parallel()
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "telegram", "w2b-multi-clamp")
		if err != nil {
			t.Fatalf("EnsureChannel: %v", err)
		}
		const tablePath = "/collections/w2b/MultiClamp"
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "主题", "kind": "text", "primary": true},
				{"name": "message", "kind": "message"}
			]
		}`, tablePath)), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable: %+v %v", res, err)
		}

		t0 := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
		longText := strings.Repeat("多会话小窗口模型分片与跨块回复测试正文内容", 22)
		msgs := make([]model.Message, 0, 20)
		for i := range 20 {
			replyTo := ""
			if i == 19 {
				replyTo = "mm_01"
			}
			msgs = append(msgs, model.Message{
				ChannelID:  ch.ID,
				SessionID:  "s_multi_1",
				ID:         fmt.Sprintf("mm_%02d", i+1),
				Time:       t0.Add(time.Duration(i) * time.Minute),
				SenderID:   "u_alice",
				SenderName: "Alice",
				Type:       "text",
				ReplyTo:    replyTo,
				Content:    fmt.Sprintf("第%02d条：%s", i+1, longText),
			})
		}

		var mu sync.Mutex
		var prompts []string
		svc := analyze.New(
			&stubChannels{ch: ch, sess: model.Session{ID: "s_multi_1", ChannelID: ch.ID, Name: "MultiRoom"}, messages: msgs},
			w2bWindowModel{window: 16384},
			funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				if err := req.CheckInputBudget(); err != nil {
					return llm.Response{}, fmt.Errorf("multi-session 16k overflow: %w", err)
				}
				mu.Lock()
				prompts = append(prompts, req.Messages[0].Parts[0].Text)
				mu.Unlock()
				return llm.Response{Status: "completed", Text: `{"chunkSummary":"multi ok","items":[{"主题":"多会话记录","message":"⟦1⟧"}]}`}, nil
			}),
			ws, nil, nil,
		)
		maxOverlap := 16
		out, err := svc.Map(adminCtx, analyze.MapInput{
			Sessions:       []analyze.MapSessionRef{{ChannelID: ch.ID, SessionID: "s_multi_1"}},
			Start:          t0.Add(-time.Minute).Format(time.RFC3339),
			End:            t0.Add(time.Hour).Format(time.RFC3339),
			Prompt:         "汇总多会话",
			Table:          tablePath,
			Timezone:       "UTC",
			ContextOverlap: &maxOverlap,
		})
		if err != nil {
			t.Fatalf("multi Map failed: %v", err)
		}
		if out.Stats.TotalChunks < 2 {
			t.Fatalf("expected multi-session 16384 window to clamp < 20000 and split into >= 2 chunks, got %d", out.Stats.TotalChunks)
		}
		foundReply := false
		for _, p := range prompts {
			if strings.Contains(p, "↩(Alice 12-20 09:00「第01条：") {
				foundReply = true
				break
			}
		}
		if !foundReply {
			t.Fatalf("expected cross-chunk ReplyAnchors cue in multi-session map prompts")
		}
	})
}

// M1 regression: dense cross-chunk replies on 16k context window must account for rendered ↩(...) snippet tokens
// and pass real req.CheckInputBudget() across both single-session and multi-session analyze.map.
func TestW2BM1CrossChunkReplyEstimationFits16KBudget(t *testing.T) {
	t.Parallel()

	buildMessages := func(chID base.ChannelID, sessID string) ([]model.Message, time.Time, time.Time) {
		t0 := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
		longText := strings.Repeat("深入讨论长会话分片策略、缓存一致性与数据库索引调优细节", 4)
		msgs := make([]model.Message, 0, 600)
		for i := range 300 {
			msgs = append(msgs, model.Message{
				ChannelID:  chID,
				SessionID:  sessID,
				ID:         fmt.Sprintf("orig_%03d", i+1),
				Time:       t0.Add(time.Duration(i) * time.Minute),
				SenderID:   "u_alice",
				SenderName: "Alice",
				Type:       "text",
				Content:    fmt.Sprintf("议题%03d：%s", i+1, longText),
			})
		}
		replyStart := t0.Add(6 * time.Hour)
		for i := range 300 {
			msgs = append(msgs, model.Message{
				ChannelID:  chID,
				SessionID:  sessID,
				ID:         fmt.Sprintf("rep_%03d", i+1),
				Time:       replyStart.Add(time.Duration(i) * time.Minute),
				SenderID:   "u_bob",
				SenderName: "Bob",
				Type:       "text",
				ReplyTo:    fmt.Sprintf("orig_%03d", i+1),
				Content:    "同意",
			})
		}
		return msgs, t0.Add(-time.Minute), replyStart.Add(6 * time.Hour)
	}

	t.Run("single_session", func(t *testing.T) {
		t.Parallel()
		chID := base.NewChannelID()
		msgs, start, end := buildMessages(chID, "s_m1_single")
		var sawReplyCue bool
		var mu sync.Mutex
		svc := analyze.New(
			&stubChannels{ch: model.Channel{ID: chID, Name: "TG"}, sess: model.Session{ID: "s_m1_single", ChannelID: chID}, messages: msgs, pageSize: 500},
			w2bWindowModel{window: 16384},
			funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				if err := req.CheckInputBudget(); err != nil {
					return llm.Response{}, fmt.Errorf("16k budget exceeded: %w", err)
				}
				if strings.Contains(req.Messages[0].Text(), "↩(Alice ") {
					mu.Lock()
					sawReplyCue = true
					mu.Unlock()
				}
				return llm.Response{Status: "completed", Text: `{"items":[],"chunkSummary":"chunk ok"}`}, nil
			}),
			nil, nil, nil,
		)
		out, err := svc.Map(t.Context(), analyze.MapInput{
			ChannelID: chID,
			SessionID: "s_m1_single",
			Start:     start.Format(time.RFC3339),
			End:       end.Format(time.RFC3339),
			Prompt:    "提取议题",
			Timezone:  "UTC",
		})
		if err != nil {
			t.Fatalf("single-session Map failed: %v", err)
		}
		if out.Stats.SucceededMessages != 600 || out.Stats.FailedMessages != 0 || len(out.FailedChunks) != 0 {
			t.Fatalf("expected all 600 messages succeeded with 0 failures, got stats=%+v failed=%+v", out.Stats, out.FailedChunks)
		}
		if !sawReplyCue {
			t.Fatalf("expected cross-chunk reply cues ↩(Alice ...) to still be rendered")
		}
	})

	t.Run("multi_session", func(t *testing.T) {
		t.Parallel()
		dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			ch, err := store.EnsureChannel(t.Context(), "telegram", "w2b-m1-multi")
			if err != nil {
				t.Fatalf("EnsureChannel: %v", err)
			}
			const tablePath = "/collections/w2b/M1MultiBudget"
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(fmt.Sprintf(`{
				"path": %q,
				"fields": [
					{"name": "主题", "kind": "text", "primary": true},
					{"name": "message", "kind": "message"}
				]
			}`, tablePath)), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable: %+v %v", res, err)
			}

			msgs, start, end := buildMessages(ch.ID, "s_m1_multi")
			svc := analyze.New(
				&stubChannels{ch: ch, sess: model.Session{ID: "s_m1_multi", ChannelID: ch.ID}, messages: msgs, pageSize: 500},
				w2bWindowModel{window: 16384},
				funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
					if err := req.CheckInputBudget(); err != nil {
						return llm.Response{}, fmt.Errorf("multi 16k budget exceeded: %w", err)
					}
					return llm.Response{Status: "completed", Text: `{"items":[{"主题":"议题","message":"⟦1⟧"}],"chunkSummary":"chunk ok"}`}, nil
				}),
				ws, nil, nil,
			)
			out, err := svc.Map(adminCtx, analyze.MapInput{
				Sessions: []analyze.MapSessionRef{{ChannelID: ch.ID, SessionID: "s_m1_multi"}},
				Start:    start.Format(time.RFC3339),
				End:      end.Format(time.RFC3339),
				Prompt:   "提取议题",
				Table:    tablePath,
				Timezone: "UTC",
			})
			if err != nil {
				t.Fatalf("multi-session Map failed: %v", err)
			}
			if out.Stats.SucceededMessages != 600 || out.Stats.FailedMessages != 0 || len(out.FailedChunks) != 0 {
				t.Fatalf("expected all 600 multi-session messages succeeded with 0 failures, got stats=%+v failed=%+v", out.Stats, out.FailedChunks)
			}
		})
	})
}

// M2 regression: poison bisection must NOT leak cross-chunk ReplyAnchors or external payload.quote
// containing poison content into clean sub-chunks.
func TestW2BM2PoisonBisectionIsolatesExternalReplyAndQuote(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		withQuote bool
	}{
		{name: "external_reply_to_poison", withQuote: false},
		{name: "external_reply_and_quote_with_poison", withQuote: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			chID := base.NewChannelID()
			t0 := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
			msgs := make([]model.Message, 0, 800)
			pad := strings.Repeat(" discussion payload", 3)
			var maxChunkTok int64
			for ci := range 2 {
				dayBase := t0.Add(time.Duration(ci*24) * time.Hour)
				var chunkTok int64
				for j := range 400 {
					idx := ci*400 + j
					content := fmt.Sprintf("M2_MSG_%03d%s", idx, pad)
					if idx == 400 {
						content = "W2B_POISON_TOKEN " + content
					}
					m := model.Message{
						ChannelID:  chID,
						SessionID:  "grp_m2_poison",
						ID:         fmt.Sprintf("m2_%04d", idx+1),
						Time:       dayBase.Add(time.Duration(j) * time.Second),
						SenderID:   "u_alice",
						SenderName: "Alice",
						Type:       "text",
						Content:    content,
					}
					if idx == 650 {
						m.ReplyTo = "m2_0401" // msgs[400].ID
						if tc.withQuote {
							m.Payload = mustJSON(t, `{"quote":{"messageID":"m2_0401","senderName":"Alice","content":"W2B_POISON_TOKEN quoted text"}}`)
						}
					}
					chunkTok += analyze.EstimateMessageTokens(m)
					msgs = append(msgs, m)
				}
				if chunkTok > maxChunkTok {
					maxChunkTok = chunkTok
				}
			}
			chunkBudget := int64(float64(maxChunkTok+200) * 1.15)

			svc := analyze.New(
				&stubChannels{ch: model.Channel{ID: chID, Name: "TG"}, sess: model.Session{ID: "grp_m2_poison", ChannelID: chID}, messages: msgs, pageSize: 500},
				stubModels{},
				funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
					if strings.Contains(req.Messages[0].Text(), "W2B_POISON_TOKEN") {
						return llm.Response{}, llm.ErrContentFilter.New("blocked by content policy")
					}
					return llm.Response{Status: "completed", Text: `{"items":[{"title":"ok","content":"clean"}],"chunkSummary":"clean slice"}`}, nil
				}),
				nil, nil, nil,
			)
			svc.SetChunkBudget(chunkBudget)
			svc.SetRetryBackoffs(0, 0)

			out, err := svc.Map(t.Context(), analyze.MapInput{
				ChannelID:      chID,
				SessionID:      "grp_m2_poison",
				Start:          t0.Add(-time.Minute).Format(time.RFC3339),
				End:            msgs[len(msgs)-1].Time.Add(time.Minute).Format(time.RFC3339),
				Prompt:         "Extract",
				MaxConcurrency: 4,
			})
			if err != nil {
				t.Fatalf("Map failed: %v", err)
			}
			if out.Stats.SucceededMessages < 784 || out.Stats.FailedMessages > 16 || len(out.FailedChunks) != 1 {
				t.Fatalf("poison leaked into clean replying sub-chunk: succeeded=%d (want >=784), failed=%d (want <=16), failedChunks=%+v",
					out.Stats.SucceededMessages, out.Stats.FailedMessages, out.FailedChunks)
			}
		})
	}
}

// M3 regression: non-emoji symbols like ✓, ✗, ⌘, 🅈🄴🅂 in sticker content must NOT be filtered as noise,
// while true emoji-only stickers (😂, 👍🏻, 👨‍👩‍👧‍👦, 🇨🇳, 1️⃣) remain filtered.
func TestW2BM3StickerNoiseFilterExcludesNonEmojiSymbols(t *testing.T) {
	t.Parallel()
	mediaSticker := mustJSON(t, `[{"type":"sticker","url":"media://s_m3"}]`)

	keepSymbols := []string{"✓", "✗", "⌘", "🅈🄴🅂"}
	msgs := make([]model.Message, 0, len(keepSymbols))
	t0 := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	for i, sym := range keepSymbols {
		for _, withMedia := range []bool{false, true} {
			m := model.Message{
				ID:         fmt.Sprintf("sym_%d_%v", i, withMedia),
				Time:       t0.Add(time.Duration(i) * time.Minute),
				SenderID:   "u_alice",
				SenderName: "Alice",
				Type:       "sticker",
				Content:    sym,
			}
			if withMedia {
				m.Media = mediaSticker
			}
			if analyze.IsNoiseMessage(m) {
				t.Fatalf("non-emoji sticker %q (withMedia=%v) must NOT be filtered as noise", sym, withMedia)
			}
			if !withMedia {
				msgs = append(msgs, m)
			}
		}
	}

	tr, _ := analyze.BuildChunkTranscript(analyze.TranscriptInput{
		ChannelID:       base.ChannelID("ch_m3"),
		SessionID:       "s_m3",
		Messages:        msgs,
		Location:        time.UTC,
		UseLocalAnchors: true,
	})
	for _, sym := range keepSymbols {
		if !strings.Contains(tr, sym) {
			t.Fatalf("expected non-emoji sticker %q to enter transcript:\n%s", sym, tr)
		}
	}

	for _, emoji := range []string{"😂", "👍🏻", "👨‍👩‍👧‍👦", "🇨🇳", "1️⃣"} {
		if !analyze.IsNoiseMessage(model.Message{Type: "sticker", Content: emoji, Media: mediaSticker}) {
			t.Fatalf("emoji-only sticker %q must still be filtered as noise", emoji)
		}
	}
}

// M4 regression: sanitizing leaked ⟦n⟧ must NEVER rewrite unrelated lines, leading indentation, or internal spacing.
func TestW2BM4SanitizeLocalAnchorsPreservesMultilineIndentAndInternalSpaces(t *testing.T) {
	t.Parallel()
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "telegram", "w2b-m4-indent")
		if err != nil {
			t.Fatalf("EnsureChannel: %v", err)
		}
		const tablePath = "/collections/w2b/M4IndentPreserve"
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "主题", "kind": "text", "primary": true},
				{"name": "讨论要点", "kind": "text"},
				{"name": "message", "kind": "message"}
			]
		}`, tablePath)), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable: %+v %v", res, err)
		}

		t0 := time.Date(2026, 12, 22, 11, 0, 0, 0, time.UTC)
		msgs := []model.Message{
			{ChannelID: ch.ID, SessionID: "grp_m4", ID: "m1", Time: t0, SenderID: "u_alice", SenderName: "Alice", Type: "text", Content: "PR #39 issue #12"},
		}
		const rawMultiline = "PR #39 issue #12 ⟦3⟧\n    print('a  b')"
		const wantMultiline = "PR #39 issue #12\n    print('a  b')"

		svc := analyze.New(
			&stubChannels{ch: ch, sess: model.Session{ID: "grp_m4", ChannelID: ch.ID}, messages: msgs},
			stubModels{},
			funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
				raw, _ := json.Marshal(map[string]any{
					"chunkSummary": rawMultiline,
					"items": []map[string]any{{
						"主题":      "代码缩进保留验证",
						"讨论要点":    rawMultiline,
						"message": "⟦1⟧",
					}},
				})
				return llm.Response{Status: "completed", Text: string(raw)}, nil
			}),
			ws, nil, nil,
		)
		out, err := svc.Map(adminCtx, analyze.MapInput{
			ChannelID: ch.ID, SessionID: "grp_m4",
			Start: t0.Add(-time.Minute).Format(time.RFC3339), End: t0.Add(time.Hour).Format(time.RFC3339),
			Prompt: "提取记录", Table: tablePath,
		})
		if err != nil {
			t.Fatalf("Map failed: %v", err)
		}
		if len(out.Chunks) != 1 || out.Chunks[0].Summary != wantMultiline {
			t.Fatalf("chunkSummary mismatch:\ngot:  %q\nwant: %q", out.Chunks[0].Summary, wantMultiline)
		}
		targetJSON, _ := json.Marshal(tablePath)
		page, err := ws.Rows(adminCtx, targetJSON, jsontext.Value(`{"keys":"name","limit":10}`))
		if err != nil || len(page.Items) != 1 {
			t.Fatalf("ws.Rows: %v len=%d", err, len(page.Items))
		}
		var gotPoints string
		_ = json.Unmarshal(page.Items[0].Values["讨论要点"], &gotPoints)
		if gotPoints != wantMultiline {
			t.Fatalf("persisted 讨论要点 mismatch:\ngot:  %q\nwant: %q", gotPoints, wantMultiline)
		}
	})
}
