package analyze_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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
	"github.com/vibeidle/morning/pkg/errors"
)

func TestAnalyzeMapV08WaveAThreadSignalsSingleAndMultiSession(t *testing.T) {
	t.Parallel()

	t.Run("single_session_free_mode", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			ch, err := store.EnsureChannel(t.Context(), "telegram", "v08-thread-single")
			if err != nil {
				t.Fatal(err)
			}

			tablePath := "/collections/Telegram/V08/ThreadSingle"
			createBody := fmt.Sprintf(`{
				"path": %q,
				"fields": [
					{"name": "Topic", "kind": "text", "primary": true},
					{"name": "ThreadRoot", "kind": "message"},
					{"name": "ThreadMessages", "kind": "number", "config": {"format": "integer"}},
					{"name": "ThreadSenders", "kind": "number", "config": {"format": "integer"}},
					{"name": "message", "kind": "message"}
				],
				"initialView": {"hidden": ["message"]}
			}`, tablePath)
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable: %+v %v", res, err)
			}

			t0 := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
			const sessID = "grp_thread"
			msgs := []model.Message{
				{ChannelID: ch.ID, SessionID: sessID, ID: "m1", Time: t0, SenderID: "u1", SenderName: "Alice", Type: "text", Content: "Proposal for database sharding"},
				{ChannelID: ch.ID, SessionID: sessID, ID: "m2", Time: t0.Add(time.Minute), SenderID: "u2", SenderName: "Bob", Type: "text", ReplyTo: "m1", Content: "Sharding adds routing complexity"},
				{ChannelID: ch.ID, SessionID: sessID, ID: "m3", Time: t0.Add(2 * time.Minute), SenderID: "u1", SenderName: "Alice", Type: "text", ReplyTo: "m2", Content: "We can start with read replicas first"},
				{ChannelID: ch.ID, SessionID: sessID, ID: "m3_noise", Time: t0.Add(3 * time.Minute), SenderID: "u3", SenderName: "Carol", Type: "sticker", ReplyTo: "m2", Content: "👍"},
				{ChannelID: ch.ID, SessionID: sessID, ID: "m4", Time: t0.Add(4 * time.Minute), SenderID: "u2", SenderName: "Bob", Type: "text", ReplyTo: "m_out", Content: "Following up on yesterday's outage"},
				{ChannelID: ch.ID, SessionID: sessID, ID: "m5", Time: t0.Add(5 * time.Minute), SenderID: "u4", SenderName: "Dave", Type: "text", ReplyTo: "m4", Content: "Root cause was DNS timeout"},
				{ChannelID: ch.ID, SessionID: sessID, ID: "m6", Time: t0.Add(6 * time.Minute), SenderID: "", SenderName: "", Type: "text", Content: "Automated deployment notice"},
			}

			var capturedSchema string
			llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				capturedSchema = string(req.OutputSchema)
				raw, _ := json.Marshal(map[string]any{
					"chunkSummary": "Covered sharding proposal, outage follow-up, and deployment notice.",
					"items": []map[string]any{
						{"Topic": "Sharding Chain", "message": "⟦3⟧"},
						{"Topic": "Outage Followup", "message": "⟦5⟧"},
						{"Topic": "Standalone Notice", "message": "⟦6⟧"},
						{"Topic": "Unanchored Summary", "message": ""},
					},
				})
				return llm.Response{Status: "completed", Text: string(raw)}, nil
			})

			svc := analyze.New(
				&stubChannels{ch: ch, sess: model.Session{ID: sessID, ChannelID: ch.ID, Name: "Arch"}, messages: msgs},
				stubModels{}, llmStub, ws, nil, nil,
			)
			out, err := svc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID,
				SessionID: sessID,
				Start:     t0.Add(-time.Minute).Format(time.RFC3339),
				End:       t0.Add(time.Hour).Format(time.RFC3339),
				Prompt:    "Extract discussion threads",
				Table:     tablePath,
				Set: map[string]any{
					"ThreadRoot":     "$thread.root",
					"ThreadMessages": "$thread.messageCount",
					"ThreadSenders":  "$thread.senderCount",
				},
			})
			if err != nil {
				t.Fatalf("Map failed: %v", err)
			}
			if out.InsertedRows == nil || *out.InsertedRows != 4 {
				t.Fatalf("expected 4 inserted rows, got %+v", out.InsertedRows)
			}

			for _, stripped := range []string{`"ThreadRoot"`, `"ThreadMessages"`, `"ThreadSenders"`} {
				if strings.Contains(capturedSchema, stripped) {
					t.Fatalf("LLM schema must strip $thread.* set column %s: %s", stripped, capturedSchema)
				}
			}

			targetJSON, _ := json.Marshal(tablePath)
			page, err := ws.Rows(adminCtx, targetJSON, jsontext.Value(`{"keys":"name","compact":false}`))
			if err != nil || len(page.Items) != 4 {
				t.Fatalf("Rows: len=%d err=%v", len(page.Items), err)
			}
			byTopic := map[string]map[string]jsontext.Value{}
			for _, it := range page.Items {
				var topic string
				_ = json.Unmarshal(it.Values["Topic"], &topic)
				byTopic[topic] = it.Values
			}

			assertThreadRow := func(topic, wantRoot string, wantMsgs, wantSenders int) {
				t.Helper()
				vals := byTopic[topic]
				var gotRoot string
				_ = json.Unmarshal(vals["ThreadRoot"], &gotRoot)
				if gotRoot != wantRoot {
					t.Fatalf("%s ThreadRoot = %q, want %q", topic, gotRoot, wantRoot)
				}
				var gotMsgs, gotSenders int
				_ = json.Unmarshal(vals["ThreadMessages"], &gotMsgs)
				_ = json.Unmarshal(vals["ThreadSenders"], &gotSenders)
				if gotMsgs != wantMsgs || gotSenders != wantSenders {
					t.Fatalf("%s counts = (msgs=%d, senders=%d), want (%d, %d)", topic, gotMsgs, gotSenders, wantMsgs, wantSenders)
				}
			}

			assertThreadRow("Sharding Chain", uri.FormatMessageURI(string(ch.ID), sessID, "m1"), 4, 3)
			assertThreadRow("Outage Followup", uri.FormatMessageURI(string(ch.ID), sessID, "m_out"), 2, 2)
			assertThreadRow("Standalone Notice", uri.FormatMessageURI(string(ch.ID), sessID, "m6"), 1, 0)

			unanchored := byTopic["Unanchored Summary"]
			for _, col := range []string{"ThreadRoot", "ThreadMessages", "ThreadSenders"} {
				if raw, ok := unanchored[col]; ok && len(raw) > 0 && raw.Kind() != 'n' {
					t.Fatalf("unanchored row must not write %s (no literal placeholder), got %s", col, string(raw))
				}
			}
		})
	})

	t.Run("multi_session_free_mode", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			ch, err := store.EnsureChannel(t.Context(), "telegram", "v08-thread-multi")
			if err != nil {
				t.Fatal(err)
			}

			tablePath := "/collections/Telegram/V08/ThreadMulti"
			createBody := fmt.Sprintf(`{
				"path": %q,
				"fields": [
					{"name": "Topic", "kind": "text", "primary": true},
					{"name": "ThreadRoot", "kind": "message"},
					{"name": "ThreadMessages", "kind": "number"},
					{"name": "ThreadSenders", "kind": "number"},
					{"name": "message", "kind": "message"}
				]
			}`, tablePath)
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable: %+v %v", res, err)
			}

			t0 := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
			ref1 := model.SessionRef{ChannelID: ch.ID, SessionID: "s1"}
			ref2 := model.SessionRef{ChannelID: ch.ID, SessionID: "s2"}
			stubCh := &multiStubChannels{
				channels: map[base.ChannelID]model.Channel{ch.ID: ch},
				sessions: map[model.SessionRef]model.Session{
					ref1: {ID: "s1", ChannelID: ch.ID, Name: "Room 1"},
					ref2: {ID: "s2", ChannelID: ch.ID, Name: "Room 2"},
				},
				messages: map[model.SessionRef][]model.Message{
					ref1: {
						{ChannelID: ch.ID, SessionID: "s1", ID: "a1", Time: t0, SenderID: "u1", SenderName: "Alice", Type: "text", Content: "S1 root message"},
						{ChannelID: ch.ID, SessionID: "s1", ID: "a2", Time: t0.Add(time.Minute), SenderID: "u2", SenderName: "Bob", Type: "text", ReplyTo: "a1", Content: "S1 reply one"},
						{ChannelID: ch.ID, SessionID: "s1", ID: "a3", Time: t0.Add(2 * time.Minute), SenderID: "u3", SenderName: "Carol", Type: "sticker", ReplyTo: "a2", Content: "🔥"},
					},
					ref2: {
						{ChannelID: ch.ID, SessionID: "s2", ID: "b1", Time: t0, SenderID: "u4", SenderName: "Dave", Type: "text", ReplyTo: "b_prev", Content: "S2 external parent reply"},
						{ChannelID: ch.ID, SessionID: "s2", ID: "b2", Time: t0.Add(time.Minute), SenderID: "u4", SenderName: "Dave", Type: "text", ReplyTo: "b1", Content: "S2 same sender reply"},
					},
				},
			}

			llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				if strings.Contains(req.Messages[0].Text(), "S1 root message") {
					return llm.Response{Status: "completed", Text: `{"chunkSummary":"S1 thread.","items":[{"Topic":"S1 Topic","message":"⟦2⟧"}]}`}, nil
				}
				return llm.Response{Status: "completed", Text: `{"chunkSummary":"S2 thread.","items":[{"Topic":"S2 Topic","message":"⟦2⟧"}]}`}, nil
			})

			svc := analyze.New(stubCh, stubModels{}, llmStub, ws, nil, nil)
			out, err := svc.Map(adminCtx, analyze.MapInput{
				Sessions: []model.MapSessionRef{
					{ChannelID: ch.ID, SessionID: "s1"},
					{ChannelID: ch.ID, SessionID: "s2"},
				},
				Start:  t0.Add(-time.Minute).Format(time.RFC3339),
				End:    t0.Add(time.Hour).Format(time.RFC3339),
				Prompt: "Extract threads",
				Table:  tablePath,
				Set: map[string]any{
					"ThreadRoot":     "$thread.root",
					"ThreadMessages": "$thread.messageCount",
					"ThreadSenders":  "$thread.senderCount",
				},
			})
			if err != nil {
				t.Fatalf("multi-session Map failed: %v", err)
			}
			if out.InsertedRows == nil || *out.InsertedRows != 2 {
				t.Fatalf("expected 2 inserted rows, got %+v", out.InsertedRows)
			}

			targetJSON, _ := json.Marshal(tablePath)
			page, err := ws.Rows(adminCtx, targetJSON, jsontext.Value(`{"keys":"name","compact":false}`))
			if err != nil || len(page.Items) != 2 {
				t.Fatalf("Rows: len=%d err=%v", len(page.Items), err)
			}
			byTopic := map[string]map[string]jsontext.Value{}
			for _, it := range page.Items {
				var topic string
				_ = json.Unmarshal(it.Values["Topic"], &topic)
				byTopic[topic] = it.Values
			}

			var root1, root2 string
			var cnt1, snd1, cnt2, snd2 int
			_ = json.Unmarshal(byTopic["S1 Topic"]["ThreadRoot"], &root1)
			_ = json.Unmarshal(byTopic["S1 Topic"]["ThreadMessages"], &cnt1)
			_ = json.Unmarshal(byTopic["S1 Topic"]["ThreadSenders"], &snd1)
			if root1 != uri.FormatMessageURI(string(ch.ID), "s1", "a1") || cnt1 != 3 || snd1 != 3 {
				t.Fatalf("S1 Topic = (root=%q, msgs=%d, senders=%d), want (a1, 3, 3)", root1, cnt1, snd1)
			}

			_ = json.Unmarshal(byTopic["S2 Topic"]["ThreadRoot"], &root2)
			_ = json.Unmarshal(byTopic["S2 Topic"]["ThreadMessages"], &cnt2)
			_ = json.Unmarshal(byTopic["S2 Topic"]["ThreadSenders"], &snd2)
			if root2 != uri.FormatMessageURI(string(ch.ID), "s2", "b_prev") || cnt2 != 2 || snd2 != 1 {
				t.Fatalf("S2 Topic = (root=%q, msgs=%d, senders=%d), want (b_prev, 2, 1)", root2, cnt2, snd2)
			}
		})
	})
}

func TestAnalyzeMapV08WaveAThreadValidationAndAnchorSelection(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "telegram", "v08-validation")
		if err != nil {
			t.Fatal(err)
		}
		t0 := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
		msgs := []model.Message{
			{ChannelID: ch.ID, SessionID: "s1", ID: "m1", Time: t0, SenderID: "u1", SenderName: "Alice", Type: "text", Content: "First discussion point"},
			{ChannelID: ch.ID, SessionID: "s1", ID: "m2", Time: t0.Add(time.Minute), SenderID: "u2", SenderName: "Bob", Type: "text", ReplyTo: "m1", Content: "Second discussion point"},
		}
		var llmCalls atomic.Int32
		llmStub := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
			llmCalls.Add(1)
			return llm.Response{Status: "completed", Text: `{"chunkSummary":"Summary.","items":[{"Topic":"T1","message":"⟦1⟧"}]}`}, nil
		})
		svc := analyze.New(
			&stubChannels{ch: ch, sess: model.Session{ID: "s1", ChannelID: ch.ID, Name: "ValRoom"}, messages: msgs},
			stubModels{}, llmStub, ws, nil, nil,
		)

		t.Run("rejects_unknown_thread_placeholder_bucketed_and_wrong_column_kinds", func(t *testing.T) {
			tablePath := "/collections/Telegram/V08/ValidationTable"
			createBody := fmt.Sprintf(`{
				"path": %q,
				"fields": [
					{"name": "Topic", "kind": "text", "primary": true},
					{"name": "RootText", "kind": "text"},
					{"name": "RootMulti", "kind": "message", "config": {"multiple": true}},
					{"name": "RootMsg", "kind": "message"},
					{"name": "CountText", "kind": "text"},
					{"name": "Date", "kind": "date", "config": {"withTime": false}},
					{"name": "message", "kind": "message"}
				]
			}`, tablePath)
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable: %+v %v", res, err)
			}

			badCases := []struct {
				name  string
				grain string
				set   map[string]any
			}{
				{name: "unknown_thread_placeholder", set: map[string]any{"RootMsg": "$thread.unknown"}},
				{name: "bucketed_grain_with_thread_root", grain: "day", set: map[string]any{"Date": "$bucket.date", "RootMsg": "$thread.root"}},
				{name: "thread_root_on_text_column", set: map[string]any{"RootText": "$thread.root"}},
				{name: "thread_root_on_multiple_message_column", set: map[string]any{"RootMulti": "$thread.root"}},
				{name: "thread_messageCount_on_text_column", set: map[string]any{"CountText": "$thread.messageCount"}},
				{name: "thread_senderCount_on_text_column", set: map[string]any{"CountText": "$thread.senderCount"}},
			}
			for _, tc := range badCases {
				_, err := svc.Map(adminCtx, analyze.MapInput{
					ChannelID: ch.ID,
					SessionID: "s1",
					Start:     t0.Add(-time.Minute).Format(time.RFC3339),
					End:       t0.Add(time.Hour).Format(time.RFC3339),
					Grain:     tc.grain,
					Prompt:    "Extract",
					Table:     tablePath,
					Set:       tc.set,
				})
				if !errors.Is(err, errors.ErrInvalidArgument) {
					t.Fatalf("%s: expected ErrInvalidArgument, got %v", tc.name, err)
				}
			}
			if llmCalls.Load() != 0 {
				t.Fatalf("validation failures must not invoke LLM, got %d calls", llmCalls.Load())
			}
		})

		t.Run("rejects_when_only_message_column_is_set_to_thread_root", func(t *testing.T) {
			tablePath := "/collections/Telegram/V08/OnlyMessageSetRoot"
			createBody := fmt.Sprintf(`{
				"path": %q,
				"fields": [
					{"name": "Topic", "kind": "text", "primary": true},
					{"name": "message", "kind": "message"}
				]
			}`, tablePath)
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable: %+v %v", res, err)
			}

			_, err := svc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID,
				SessionID: "s1",
				Start:     t0.Add(-time.Minute).Format(time.RFC3339),
				End:       t0.Add(time.Hour).Format(time.RFC3339),
				Prompt:    "Extract",
				Table:     tablePath,
				Set:       map[string]any{"message": "$thread.root"},
			})
			if !errors.Is(err, errors.ErrInvalidArgument) {
				t.Fatalf("expected ErrInvalidArgument when unique message column is set to $thread.root, got %v", err)
			}
			targetJSON, _ := json.Marshal(tablePath)
			page, err := ws.Rows(adminCtx, targetJSON, jsontext.Value(`{"keys":"name"}`))
			if err != nil {
				t.Fatalf("Rows: %v", err)
			}
			if len(page.Items) != 0 {
				t.Fatalf("expected 0 persisted rows, got %d", len(page.Items))
			}
		})

		t.Run("legacy_table_anchor_message_plus_text_message_preserves_anchor_and_no_duplicates", func(t *testing.T) {
			tablePath := "/collections/Telegram/V08/LegacyAnchorPlusText"
			createBody := fmt.Sprintf(`{
				"path": %q,
				"fields": [
					{"name": "Topic", "kind": "text", "primary": true},
					{"name": "message", "kind": "text"},
					{"name": "锚点", "kind": "message"}
				]
			}`, tablePath)
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable: %+v %v", res, err)
			}

			var runNum atomic.Int32
			legacyLLM := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
				n := runNum.Add(1)
				body := fmt.Sprintf("body version %d", n)
				raw, _ := json.Marshal(map[string]any{
					"chunkSummary": "Legacy table check.",
					"items": []map[string]any{
						{"Topic": fmt.Sprintf("Topic v%d", n), "message": body, "锚点": "⟦1⟧"},
					},
				})
				return llm.Response{Status: "completed", Text: string(raw)}, nil
			})
			legacySvc := analyze.New(
				&stubChannels{ch: ch, sess: model.Session{ID: "s1", ChannelID: ch.ID, Name: "LegacyRoom"}, messages: msgs},
				stubModels{}, legacyLLM, ws, nil, nil,
			)

			out1, err := legacySvc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID,
				SessionID: "s1",
				Start:     t0.Add(-time.Minute).Format(time.RFC3339),
				End:       t0.Add(time.Hour).Format(time.RFC3339),
				Prompt:    "Extract",
				Table:     tablePath,
			})
			if err != nil {
				t.Fatalf("first Map failed: %v", err)
			}
			if out1.InsertedRows == nil || *out1.InsertedRows != 1 {
				t.Fatalf("first run insertedRows = %+v, want 1", out1.InsertedRows)
			}

			out2, err := legacySvc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID,
				SessionID: "s1",
				Start:     t0.Add(-time.Minute).Format(time.RFC3339),
				End:       t0.Add(time.Hour).Format(time.RFC3339),
				Prompt:    "Extract",
				Table:     tablePath,
			})
			if err != nil {
				t.Fatalf("second Map failed: %v", err)
			}
			if out2.InsertedRows == nil || *out2.InsertedRows != 0 || out2.UpdatedRows == nil || *out2.UpdatedRows != 1 {
				t.Fatalf("rerun must update existing row via 锚点 without duplicate insert: ins=%v upd=%v", out2.InsertedRows, out2.UpdatedRows)
			}

			targetJSON, _ := json.Marshal(tablePath)
			page, err := ws.Rows(adminCtx, targetJSON, jsontext.Value(`{"keys":"name","compact":false}`))
			if err != nil || len(page.Items) != 1 {
				t.Fatalf("expected 1 row after rerun, got len=%d err=%v", len(page.Items), err)
			}
			var gotBody, gotAnchor string
			_ = json.Unmarshal(page.Items[0].Values["message"], &gotBody)
			_ = json.Unmarshal(page.Items[0].Values["锚点"], &gotAnchor)
			if gotBody != "body version 2" {
				t.Fatalf("text message column was corrupted/dropped: got %q, want %q", gotBody, "body version 2")
			}
			wantAnchor := uri.FormatMessageURI(string(ch.ID), "s1", "m1")
			if gotAnchor != wantAnchor {
				t.Fatalf("锚点 = %q, want %q", gotAnchor, wantAnchor)
			}
		})
	})
}

func TestAnalyzeMapV08WaveAMultiAnchorEvidenceAndClearOnRerun(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "telegram", "v08-evidence")
		if err != nil {
			t.Fatal(err)
		}

		tablePath := "/collections/Telegram/V08/EvidenceTable"
		createBody := fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "Topic", "kind": "text", "primary": true},
				{"name": "证据", "kind": "message", "config": {"multiple": true}},
				{"name": "补充锚点", "kind": "message"},
				{"name": "message", "kind": "message"}
			],
			"initialView": {"hidden": ["message"]}
		}`, tablePath)
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable: %+v %v", res, err)
		}

		t0 := time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC)
		const sessID = "grp_ev"
		var msgs []model.Message
		for i := 1; i <= 4; i++ {
			msgs = append(msgs, model.Message{
				ChannelID:  ch.ID,
				SessionID:  sessID,
				ID:         fmt.Sprintf("c1_m%d", i),
				Time:       t0.Add(time.Duration(i) * time.Minute),
				SenderID:   "u1",
				SenderName: "Alice",
				Type:       "text",
				Content:    fmt.Sprintf("Chunk one baseline discussion %d %s", i, strings.Repeat("alpha ", 18)),
			})
		}
		for i := 1; i <= 7; i++ {
			msgs = append(msgs, model.Message{
				ChannelID:  ch.ID,
				SessionID:  sessID,
				ID:         fmt.Sprintf("c2_m%d", i),
				Time:       t0.Add(5*time.Hour + time.Duration(i)*time.Minute),
				SenderID:   "u2",
				SenderName: "Bob",
				Type:       "text",
				Content:    fmt.Sprintf("Chunk two metric detail %d", i),
			})
		}

		overlapURI := uri.FormatMessageURI(string(ch.ID), sessID, "c1_m4")
		var capMu sync.Mutex
		var capturedSchema, capturedInstructions string
		var phase atomic.Int32
		llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
			capMu.Lock()
			capturedSchema = string(req.OutputSchema)
			capturedInstructions = req.Instructions
			capMu.Unlock()
			text := req.Messages[0].Text()
			if strings.Contains(text, "Chunk one baseline") && !strings.Contains(text, "Chunk two metric") {
				return llm.Response{Status: "completed", Text: `{"chunkSummary":"Chunk one.","items":[]}`}, nil
			}
			if phase.Load() == 0 {
				raw, _ := json.Marshal(map[string]any{
					"chunkSummary": "Chunk two metrics.",
					"items": []map[string]any{
						{
							"Topic":   "Metric Debate",
							"message": "⟦1⟧",
							"证据":      []string{"⟦2⟧", "⟦5⟧", "⟦2⟧", "⟦999⟧", overlapURI},
							"补充锚点":    "⟦3⟧",
						},
						{
							"Topic":   "Cap At Five",
							"message": "⟦2⟧",
							"证据":      []string{"⟦1⟧", "⟦2⟧", "⟦3⟧", "⟦4⟧", "⟦5⟧", "⟦6⟧", "⟦7⟧"},
							"补充锚点":    "⟦4⟧",
						},
					},
				})
				return llm.Response{Status: "completed", Text: string(raw)}, nil
			}
			raw, _ := json.Marshal(map[string]any{
				"chunkSummary": "Chunk two rerun cleared.",
				"items": []map[string]any{
					{
						"Topic":   "Metric Debate Updated",
						"message": "⟦1⟧",
						"证据":      []string{},
						"补充锚点":    "",
					},
				},
			})
			return llm.Response{Status: "completed", Text: string(raw)}, nil
		})

		svc := analyze.New(
			&stubChannels{ch: ch, sess: model.Session{ID: sessID, ChannelID: ch.ID, Name: "EvidenceRoom"}, messages: msgs},
			stubModels{}, llmStub, ws, nil, nil,
		)
		svc.SetChunkBudget(300)

		overlap := 2
		out1, err := svc.Map(adminCtx, analyze.MapInput{
			ChannelID:      ch.ID,
			SessionID:      sessID,
			Start:          t0.Add(-time.Minute).Format(time.RFC3339),
			End:            t0.Add(6 * time.Hour).Format(time.RFC3339),
			Prompt:         "Extract metrics with evidence",
			Table:          tablePath,
			ContextOverlap: &overlap,
		})
		if err != nil {
			t.Fatalf("first Map failed: %v", err)
		}
		if out1.Stats.TotalChunks != 2 {
			t.Fatalf("expected exactly 2 chunks (chunk1 + chunk2 with overlap), got %d", out1.Stats.TotalChunks)
		}
		if !strings.Contains(capturedSchema, `Up to 5 local message anchors like [\"⟦12⟧\", \"⟦45⟧\"] pointing directly to key numbers, counter-evidence, or corrections (empty array if none)`) {
			t.Fatalf("multi-value message field schema description mismatch: %s", capturedSchema)
		}
		if !strings.Contains(capturedInstructions, `"证据"`) || !strings.Contains(capturedInstructions, "本段第83条") {
			t.Fatalf("instructions must name auxiliary evidence column and forbid chunk indices: %s", capturedInstructions)
		}

		targetJSON, _ := json.Marshal(tablePath)
		page1, err := ws.Rows(adminCtx, targetJSON, jsontext.Value(`{"keys":"name","compact":false}`))
		if err != nil || len(page1.Items) != 2 {
			t.Fatalf("Rows after first run: len=%d err=%v", len(page1.Items), err)
		}
		byTopic1 := map[string]map[string]jsontext.Value{}
		for _, it := range page1.Items {
			var topic string
			_ = json.Unmarshal(it.Values["Topic"], &topic)
			byTopic1[topic] = it.Values
		}

		var ev1 []string
		_ = json.Unmarshal(byTopic1["Metric Debate"]["证据"], &ev1)
		wantEv1 := []string{
			uri.FormatMessageURI(string(ch.ID), sessID, "c2_m2"),
			uri.FormatMessageURI(string(ch.ID), sessID, "c2_m5"),
		}
		if !slices.Equal(ev1, wantEv1) {
			t.Fatalf("Metric Debate 证据 = %v, want %v", ev1, wantEv1)
		}
		var aux1 string
		_ = json.Unmarshal(byTopic1["Metric Debate"]["补充锚点"], &aux1)
		if aux1 != uri.FormatMessageURI(string(ch.ID), sessID, "c2_m3") {
			t.Fatalf("Metric Debate 补充锚点 = %q, want c2_m3 URI", aux1)
		}

		var evCap []string
		_ = json.Unmarshal(byTopic1["Cap At Five"]["证据"], &evCap)
		if len(evCap) != 5 {
			t.Fatalf("Cap At Five 证据 length = %d, want 5 (%v)", len(evCap), evCap)
		}

		var foundCompacted bool
		for _, rawSample := range out1.SampleItems {
			var s map[string]any
			if json.Unmarshal(rawSample, &s) == nil && s["Topic"] == "Metric Debate" {
				rawList, ok := s["证据"].([]any)
				if !ok || len(rawList) != 2 || rawList[0] != "msg:c2_m2" || rawList[1] != "msg:c2_m5" {
					t.Fatalf("compactSampleItem did not compact 证据 array: %v", s["证据"])
				}
				foundCompacted = true
			}
		}
		if !foundCompacted {
			t.Fatalf("Metric Debate sample item not found in %v", out1.SampleItems)
		}

		phase.Store(1)
		out2, err := svc.Map(adminCtx, analyze.MapInput{
			ChannelID:      ch.ID,
			SessionID:      sessID,
			Start:          t0.Add(-time.Minute).Format(time.RFC3339),
			End:            t0.Add(6 * time.Hour).Format(time.RFC3339),
			Prompt:         "Extract metrics with evidence",
			Table:          tablePath,
			ContextOverlap: &overlap,
		})
		if err != nil {
			t.Fatalf("rerun Map failed: %v", err)
		}
		if out2.UpdatedRows == nil || *out2.UpdatedRows != 1 {
			t.Fatalf("rerun expected updatedRows=1, got %+v", out2.UpdatedRows)
		}

		page2, err := ws.Rows(adminCtx, targetJSON, jsontext.Value(`{"keys":"name","compact":false}`))
		if err != nil || len(page2.Items) != 2 {
			t.Fatalf("Rows after rerun: len=%d err=%v", len(page2.Items), err)
		}
		byTopic2 := map[string]map[string]jsontext.Value{}
		for _, it := range page2.Items {
			var topic string
			_ = json.Unmarshal(it.Values["Topic"], &topic)
			byTopic2[topic] = it.Values
		}
		clearedRow := byTopic2["Metric Debate Updated"]
		if clearedRow == nil {
			t.Fatalf("updated row not found: %+v", byTopic2)
		}
		var evCleared []string
		if rawEv := clearedRow["证据"]; len(rawEv) > 0 && rawEv.Kind() != 'n' {
			if err := json.Unmarshal(rawEv, &evCleared); err != nil {
				t.Fatalf("unmarshal cleared 证据 %s: %v", string(rawEv), err)
			}
		}
		if len(evCleared) != 0 {
			t.Fatalf("rerun must clear 证据 to empty [], got %v", evCleared)
		}
		if rawAux, ok := clearedRow["补充锚点"]; ok && len(rawAux) > 0 && rawAux.Kind() != 'n' {
			t.Fatalf("rerun must clear 补充锚点 to null/empty, got %s", string(rawAux))
		}
	})
}

func TestAnalyzeMapV08WaveABucketedUnitReduceMessageVerification(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "telegram", "v08-reduce-verify")
		if err != nil {
			t.Fatal(err)
		}

		tablePath := "/collections/Telegram/V08/DailyVerify"
		createBody := fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "Summary", "kind": "text", "primary": true},
				{"name": "Date", "kind": "date", "config": {"withTime": false}},
				{"name": "证据", "kind": "message", "config": {"multiple": true}},
				{"name": "message", "kind": "message"}
			]
		}`, tablePath)
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable: %+v %v", res, err)
		}

		t0 := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
		const sessID = "grp_daily"
		var msgs []model.Message
		for i := 1; i <= 6; i++ {
			msgs = append(msgs, model.Message{
				ChannelID:  ch.ID,
				SessionID:  sessID,
				ID:         fmt.Sprintf("d_m%d", i),
				Time:       t0.Add(time.Duration(i) * time.Minute),
				SenderID:   "u1",
				SenderName: "Alice",
				Type:       "text",
				Content:    fmt.Sprintf("Daily engineering update %d %s", i, strings.Repeat("telemetry ", 25)),
			})
		}

		realPrimaryURI := uri.FormatMessageURI(string(ch.ID), sessID, "d_m1")
		realEvidenceURI := uri.FormatMessageURI(string(ch.ID), sessID, "d_m2")
		forgedPrimaryURI := uri.FormatMessageURI(string(ch.ID), sessID, "forged_primary")
		forgedEvidenceURI := uri.FormatMessageURI(string(ch.ID), sessID, "forged_evidence")

		var reduceCalls atomic.Int32
		var reduceInstructions string
		llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
			if strings.Contains(req.Instructions, "merging multiple partial chunk extractions") {
				reduceCalls.Add(1)
				reduceInstructions = req.Instructions
				raw, _ := json.Marshal(map[string]any{
					"chunkSummary": "Merged daily summary.",
					"items": []map[string]any{
						{
							"Summary": "Merged engineering update",
							"message": forgedPrimaryURI,
							"证据":      []string{realEvidenceURI, forgedEvidenceURI, "⟦3⟧", realEvidenceURI},
						},
					},
				})
				return llm.Response{Status: "completed", Text: string(raw)}, nil
			}
			return llm.Response{
				Status: "completed",
				Text:   `{"chunkSummary":"Partial chunk.","items":[{"Summary":"Partial update","message":"⟦1⟧","证据":["⟦2⟧"]}]}`,
			}, nil
		})

		svc := analyze.New(
			&stubChannels{ch: ch, sess: model.Session{ID: sessID, ChannelID: ch.ID, Name: "DailyRoom"}, messages: msgs},
			stubModels{}, llmStub, ws, nil, nil,
		)
		svc.SetChunkBudget(200)

		out, err := svc.Map(adminCtx, analyze.MapInput{
			ChannelID: ch.ID,
			SessionID: sessID,
			Start:     "2026-12-10",
			End:       "2026-12-10",
			Timezone:  "UTC",
			Grain:     "day",
			Prompt:    "Daily summary",
			Table:     tablePath,
			Set:       map[string]any{"Date": "$bucket.date"},
			Match:     []string{"Date"},
		})
		if err != nil {
			t.Fatalf("bucketed Map failed: %v", err)
		}
		if out.Stats.TotalChunks < 2 {
			t.Fatalf("expected >= 2 chunks in bucket to trigger unit_reduce, got %d", out.Stats.TotalChunks)
		}
		if reduceCalls.Load() != 1 {
			t.Fatalf("expected 1 unit_reduce call, got %d", reduceCalls.Load())
		}
		if !strings.Contains(reduceInstructions, "morning://") {
			t.Fatalf("unit_reduce instructions must tell model to copy morning:// URIs verbatim: %s", reduceInstructions)
		}

		targetJSON, _ := json.Marshal(tablePath)
		page, err := ws.Rows(adminCtx, targetJSON, jsontext.Value(`{"keys":"name","compact":false}`))
		if err != nil || len(page.Items) != 1 {
			t.Fatalf("Rows: len=%d err=%v", len(page.Items), err)
		}
		var gotPrimary string
		var gotEvidence []string
		_ = json.Unmarshal(page.Items[0].Values["message"], &gotPrimary)
		_ = json.Unmarshal(page.Items[0].Values["证据"], &gotEvidence)

		if gotPrimary != realPrimaryURI {
			t.Fatalf("forged primary anchor must fall back to first valid partial record primary %q, got %q", realPrimaryURI, gotPrimary)
		}
		if !slices.Equal(gotEvidence, []string{realEvidenceURI}) {
			t.Fatalf("unit_reduce 证据 must keep only allowed real URI %v, got %v", []string{realEvidenceURI}, gotEvidence)
		}
	})
}

func TestAnalyzeMapV08WaveAEdgeCases(t *testing.T) {
	t.Parallel()

	t.Run("primary_multiple_message_column_preserves_up_to_5_and_drives_thread_signals", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			ch, err := store.EnsureChannel(t.Context(), "telegram", "v08-primary-multi")
			if err != nil {
				t.Fatal(err)
			}

			tablePath := "/collections/Telegram/V08/PrimaryMulti"
			createBody := fmt.Sprintf(`{
				"path": %q,
				"fields": [
					{"name": "Topic", "kind": "text", "primary": true},
					{"name": "Anchors", "kind": "message", "config": {"multiple": true}},
					{"name": "ThreadRoot", "kind": "message"},
					{"name": "ThreadMessages", "kind": "number"}
				]
			}`, tablePath)
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable: %+v %v", res, err)
			}

			t0 := time.Date(2026, 12, 10, 16, 0, 0, 0, time.UTC)
			const sessID = "grp_pm"
			msgs := []model.Message{
				{ChannelID: ch.ID, SessionID: sessID, ID: "m1", Time: t0, SenderID: "u1", SenderName: "Alice", Type: "text", ReplyTo: "m2", Content: "Cycle A"},
				{ChannelID: ch.ID, SessionID: sessID, ID: "m2", Time: t0.Add(time.Minute), SenderID: "u2", SenderName: "Bob", Type: "text", ReplyTo: "m1", Content: "Cycle B"},
				{ChannelID: ch.ID, SessionID: sessID, ID: "m3", Time: t0.Add(2 * time.Minute), SenderID: "u1", SenderName: "Alice", Type: "text", Content: "M3"},
				{ChannelID: ch.ID, SessionID: sessID, ID: "m4", Time: t0.Add(3 * time.Minute), SenderID: "u2", SenderName: "Bob", Type: "text", Content: "M4"},
				{ChannelID: ch.ID, SessionID: sessID, ID: "m5", Time: t0.Add(4 * time.Minute), SenderID: "u3", SenderName: "Carol", Type: "text", Content: "M5"},
				{ChannelID: ch.ID, SessionID: sessID, ID: "m6", Time: t0.Add(5 * time.Minute), SenderID: "u4", SenderName: "Dave", Type: "text", Content: "M6"},
				{ChannelID: ch.ID, SessionID: sessID, ID: "m7", Time: t0.Add(6 * time.Minute), SenderID: "u5", SenderName: "Eve", Type: "text", Content: "M7"},
			}

			llmStub := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
				raw, _ := json.Marshal(map[string]any{
					"chunkSummary": "Primary multi anchor test.",
					"items": []map[string]any{
						{
							"Topic":   "Cyclic Thread",
							"Anchors": []string{"⟦1⟧", "⟦3⟧", "⟦4⟧", "⟦5⟧", "⟦6⟧", "⟦7⟧"},
						},
					},
				})
				return llm.Response{Status: "completed", Text: string(raw)}, nil
			})

			svc := analyze.New(
				&stubChannels{ch: ch, sess: model.Session{ID: sessID, ChannelID: ch.ID, Name: "PMRoom"}, messages: msgs},
				stubModels{}, llmStub, ws, nil, nil,
			)
			out, err := svc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID,
				SessionID: sessID,
				Start:     t0.Add(-time.Minute).Format(time.RFC3339),
				End:       t0.Add(time.Hour).Format(time.RFC3339),
				Prompt:    "Extract",
				Table:     tablePath,
				Set: map[string]any{
					"ThreadRoot":     "$thread.root",
					"ThreadMessages": "$thread.messageCount",
				},
			})
			if err != nil {
				t.Fatalf("Map failed: %v", err)
			}
			if out.InsertedRows == nil || *out.InsertedRows != 1 {
				t.Fatalf("expected 1 inserted row, got %+v", out.InsertedRows)
			}

			targetJSON, _ := json.Marshal(tablePath)
			page, err := ws.Rows(adminCtx, targetJSON, jsontext.Value(`{"keys":"name","compact":false}`))
			if err != nil || len(page.Items) != 1 {
				t.Fatalf("Rows: len=%d err=%v", len(page.Items), err)
			}
			var anchors []string
			var threadMsgs int
			_ = json.Unmarshal(page.Items[0].Values["Anchors"], &anchors)
			_ = json.Unmarshal(page.Items[0].Values["ThreadMessages"], &threadMsgs)
			if len(anchors) != 5 {
				t.Fatalf("primary multiple message column must preserve 5 anchors (not truncate to 1), got %d (%v)", len(anchors), anchors)
			}
			if threadMsgs != 2 {
				t.Fatalf("cyclic pair m1<->m2 must count 2 messages without infinite loop, got %d", threadMsgs)
			}
		})
	})

	t.Run("session_grain_open_row_hint_skips_auxiliary_message_columns", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			ch, err := store.EnsureChannel(t.Context(), "telegram", "v08-session-hint")
			if err != nil {
				t.Fatal(err)
			}

			tablePath := "/collections/Telegram/V08/SessionHint"
			createBody := fmt.Sprintf(`{
				"path": %q,
				"fields": [
					{"name": "Session", "kind": "session"},
					{"name": "Profile", "kind": "text", "primary": true},
					{"name": "证据", "kind": "message", "config": {"multiple": true}},
					{"name": "message", "kind": "message"}
				]
			}`, tablePath)
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable: %+v %v", res, err)
			}

			t0 := time.Date(2026, 12, 10, 18, 0, 0, 0, time.UTC)
			const sessID = "grp_hint"
			msgs := []model.Message{
				{ChannelID: ch.ID, SessionID: sessID, ID: "h1", Time: t0, SenderID: "u1", SenderName: "Alice", Type: "text", Content: "Customer prefers quarterly billing"},
				{ChannelID: ch.ID, SessionID: sessID, ID: "h2", Time: t0.Add(time.Minute), SenderID: "u2", SenderName: "Bob", Type: "text", Content: "Confirmed SLA terms"},
			}

			var secondPrompt string
			var callNum atomic.Int32
			llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				if callNum.Add(1) == 2 {
					secondPrompt = req.Messages[0].Text()
				}
				return llm.Response{
					Status: "completed",
					Text:   `{"chunkSummary":"Updated profile.","items":[{"Profile":"Enterprise customer","message":"⟦1⟧","证据":["⟦2⟧"]}]}`,
				}, nil
			})

			svc := analyze.New(
				&stubChannels{ch: ch, sess: model.Session{ID: sessID, ChannelID: ch.ID, Name: "HintRoom"}, messages: msgs},
				stubModels{}, llmStub, ws, nil, nil,
			)
			for range 2 {
				if _, err := svc.Map(adminCtx, analyze.MapInput{
					ChannelID: ch.ID,
					SessionID: sessID,
					Start:     t0.Add(-time.Minute).Format(time.RFC3339),
					End:       t0.Add(time.Hour).Format(time.RFC3339),
					Grain:     "session",
					Prompt:    "Maintain customer profile",
					Table:     tablePath,
					Set:       map[string]any{"Session": "$session.uri"},
					Match:     []string{"Session"},
				}); err != nil {
					t.Fatalf("Map failed: %v", err)
				}
			}
			if !strings.Contains(secondPrompt, "Enterprise customer") {
				t.Fatalf("second session run missing previous Profile in open_records: %s", secondPrompt)
			}
			if strings.Contains(secondPrompt, "morning://channels/") && strings.Contains(secondPrompt, "/messages/h2") {
				t.Fatalf("open_records hint must skip auxiliary message columns, got: %s", secondPrompt)
			}
		})
	})
}

func TestAnalyzeMapV08WaveAReviewFixupsM1ToM4(t *testing.T) {
	t.Parallel()

	t.Run("m1_multi_value_primary_anchor_dedupes_only_on_first_valid_uri", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			ch, err := store.EnsureChannel(t.Context(), "telegram", "v08-m1-dedupe")
			if err != nil {
				t.Fatal(err)
			}

			tablePath := "/collections/Telegram/V08/M1MultiDedupe"
			createBody := fmt.Sprintf(`{
				"path": %q,
				"fields": [
					{"name": "Topic", "kind": "text", "primary": true},
					{"name": "Anchors", "kind": "message", "config": {"multiple": true}}
				]
			}`, tablePath)
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable: %+v %v", res, err)
			}

			t0 := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
			const sessID = "grp_m1"
			msgs := []model.Message{
				{ChannelID: ch.ID, SessionID: sessID, ID: "mA", Time: t0, SenderID: "u1", SenderName: "Alice", Type: "text", Content: "Msg A"},
				{ChannelID: ch.ID, SessionID: sessID, ID: "mB", Time: t0.Add(time.Minute), SenderID: "u2", SenderName: "Bob", Type: "text", Content: "Msg B"},
				{ChannelID: ch.ID, SessionID: sessID, ID: "mC", Time: t0.Add(2 * time.Minute), SenderID: "u3", SenderName: "Carol", Type: "text", Content: "Msg C"},
				{ChannelID: ch.ID, SessionID: sessID, ID: "mD", Time: t0.Add(3 * time.Minute), SenderID: "u4", SenderName: "Dave", Type: "text", Content: "Msg D"},
			}

			var step atomic.Int32
			llmStub := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
				switch step.Load() {
				case 0:
					return llm.Response{Status: "completed", Text: `{"chunkSummary":"Run 1.","items":[{"Topic":"Original","Anchors":["⟦1⟧","⟦2⟧"]}]}`}, nil
				case 1:
					return llm.Response{Status: "completed", Text: `{"chunkSummary":"Run 2.","items":[{"Topic":"Second","Anchors":["⟦2⟧","⟦3⟧"]}]}`}, nil
				default:
					return llm.Response{Status: "completed", Text: `{"chunkSummary":"Run 3.","items":[{"Topic":"Original Updated","Anchors":["⟦1⟧","⟦4⟧"]}]}`}, nil
				}
			})

			svc := analyze.New(
				&stubChannels{ch: ch, sess: model.Session{ID: sessID, ChannelID: ch.ID, Name: "M1Room"}, messages: msgs},
				stubModels{}, llmStub, ws, nil, nil,
			)
			runInput := analyze.MapInput{
				ChannelID: ch.ID,
				SessionID: sessID,
				Start:     t0.Add(-time.Minute).Format(time.RFC3339),
				End:       t0.Add(time.Hour).Format(time.RFC3339),
				Prompt:    "Extract",
				Table:     tablePath,
			}

			out1, err := svc.Map(adminCtx, runInput)
			if err != nil {
				t.Fatalf("run 1 failed: %v", err)
			}
			if out1.InsertedRows == nil || *out1.InsertedRows != 1 || out1.UpdatedRows == nil || *out1.UpdatedRows != 0 {
				t.Fatalf("run 1 expected ins=1 upd=0, got ins=%v upd=%v", out1.InsertedRows, out1.UpdatedRows)
			}

			step.Store(1)
			out2, err := svc.Map(adminCtx, runInput)
			if err != nil {
				t.Fatalf("run 2 failed: %v", err)
			}
			if out2.InsertedRows == nil || *out2.InsertedRows != 1 || out2.UpdatedRows == nil || *out2.UpdatedRows != 0 {
				t.Fatalf("run 2 [B,C] must insert a 2nd row instead of colliding with row 1 [A,B], got ins=%v upd=%v", out2.InsertedRows, out2.UpdatedRows)
			}

			targetJSON, _ := json.Marshal(tablePath)
			page2, err := ws.Rows(adminCtx, targetJSON, jsontext.Value(`{"keys":"name","compact":false}`))
			if err != nil || len(page2.Items) != 2 {
				t.Fatalf("expected 2 rows after run 2, got len=%d err=%v", len(page2.Items), err)
			}

			step.Store(2)
			out3, err := svc.Map(adminCtx, runInput)
			if err != nil {
				t.Fatalf("run 3 failed: %v", err)
			}
			if out3.InsertedRows == nil || *out3.InsertedRows != 0 || out3.UpdatedRows == nil || *out3.UpdatedRows != 1 {
				t.Fatalf("run 3 [A,D] must update only row 1, got ins=%v upd=%v", out3.InsertedRows, out3.UpdatedRows)
			}

			page3, err := ws.Rows(adminCtx, targetJSON, jsontext.Value(`{"keys":"name","compact":false}`))
			if err != nil || len(page3.Items) != 2 {
				t.Fatalf("expected 2 rows after run 3, got len=%d err=%v", len(page3.Items), err)
			}
			byTopic := map[string][]string{}
			for _, it := range page3.Items {
				var topic string
				var anchors []string
				_ = json.Unmarshal(it.Values["Topic"], &topic)
				_ = json.Unmarshal(it.Values["Anchors"], &anchors)
				byTopic[topic] = anchors
			}
			want1 := []string{
				uri.FormatMessageURI(string(ch.ID), sessID, "mA"),
				uri.FormatMessageURI(string(ch.ID), sessID, "mD"),
			}
			want2 := []string{
				uri.FormatMessageURI(string(ch.ID), sessID, "mB"),
				uri.FormatMessageURI(string(ch.ID), sessID, "mC"),
			}
			if !slices.Equal(byTopic["Original Updated"], want1) {
				t.Fatalf("row 1 = %v, want %v", byTopic["Original Updated"], want1)
			}
			if !slices.Equal(byTopic["Second"], want2) {
				t.Fatalf("row 2 = %v, want %v", byTopic["Second"], want2)
			}
		})
	})

	t.Run("m2_custom_schema_strips_model_supplied_thread_columns_when_anchor_empty", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			ch, err := store.EnsureChannel(t.Context(), "telegram", "v08-m2-custom-schema")
			if err != nil {
				t.Fatal(err)
			}

			tablePath := "/collections/Telegram/V08/M2CustomSchema"
			createBody := fmt.Sprintf(`{
				"path": %q,
				"fields": [
					{"name": "Topic", "kind": "text", "primary": true},
					{"name": "message", "kind": "message"},
					{"name": "Root", "kind": "message"},
					{"name": "Count", "kind": "number"}
				]
			}`, tablePath)
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable: %+v %v", res, err)
			}

			t0 := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
			const sessID = "s1"
			msgs := []model.Message{
				{ChannelID: ch.ID, SessionID: sessID, ID: "m1", Time: t0, SenderID: "u1", SenderName: "Alice", Type: "text", Content: "Thread root"},
				{ChannelID: ch.ID, SessionID: sessID, ID: "m2", Time: t0.Add(time.Minute), SenderID: "u2", SenderName: "Bob", Type: "text", ReplyTo: "m1", Content: "Thread reply"},
			}

			unverifiedURI := uri.FormatMessageURI(string(ch.ID), sessID, "unverified")
			forgedURI := uri.FormatMessageURI(string(ch.ID), sessID, "forged")
			customSchema := jsontext.Value(`{
				"type": "object",
				"properties": {
					"Topic": {"type": "string"},
					"message": {"type": "string"},
					"Root": {"type": "string"},
					"Count": {"type": "number"}
				},
				"required": ["Topic"],
				"additionalProperties": false
			}`)

			llmStub := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
				raw, _ := json.Marshal(map[string]any{
					"chunkSummary": "Custom schema test.",
					"items": []map[string]any{
						{"Topic": "Unanchored", "message": "", "Root": unverifiedURI, "Count": 999},
						{"Topic": "Anchored", "message": "⟦2⟧", "Root": forgedURI, "Count": 777},
					},
				})
				return llm.Response{Status: "completed", Text: string(raw)}, nil
			})

			svc := analyze.New(
				&stubChannels{ch: ch, sess: model.Session{ID: sessID, ChannelID: ch.ID, Name: "M2Room"}, messages: msgs},
				stubModels{}, llmStub, ws, nil, nil,
			)
			if _, err := svc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID,
				SessionID: sessID,
				Start:     t0.Add(-time.Minute).Format(time.RFC3339),
				End:       t0.Add(time.Hour).Format(time.RFC3339),
				Prompt:    "Extract",
				Table:     tablePath,
				Schema:    customSchema,
				Set: map[string]any{
					"Root":  "$thread.root",
					"Count": "$thread.messageCount",
				},
			}); err != nil {
				t.Fatalf("Map failed: %v", err)
			}

			targetJSON, _ := json.Marshal(tablePath)
			page, err := ws.Rows(adminCtx, targetJSON, jsontext.Value(`{"keys":"name","compact":false}`))
			if err != nil || len(page.Items) != 2 {
				t.Fatalf("Rows: len=%d err=%v", len(page.Items), err)
			}
			byTopic := map[string]map[string]jsontext.Value{}
			for _, it := range page.Items {
				var topic string
				_ = json.Unmarshal(it.Values["Topic"], &topic)
				byTopic[topic] = it.Values
			}

			unanchored := byTopic["Unanchored"]
			for _, col := range []string{"Root", "Count"} {
				if raw, ok := unanchored[col]; ok && len(raw) > 0 && raw.Kind() != 'n' {
					t.Fatalf("unanchored row leaked model-supplied %s = %s", col, string(raw))
				}
			}

			anchored := byTopic["Anchored"]
			var gotRoot string
			var gotCount int
			_ = json.Unmarshal(anchored["Root"], &gotRoot)
			_ = json.Unmarshal(anchored["Count"], &gotCount)
			wantRoot := uri.FormatMessageURI(string(ch.ID), sessID, "m1")
			if gotRoot != wantRoot || gotCount != 2 {
				t.Fatalf("anchored row = (Root=%q, Count=%d), want (%q, 2)", gotRoot, gotCount, wantRoot)
			}
		})
	})

	t.Run("m3_real_messageAnchor_column_preserved_in_bucketed_reduce_and_free_mode", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			ch, err := store.EnsureChannel(t.Context(), "telegram", "v08-m3-alias")
			if err != nil {
				t.Fatal(err)
			}

			t0 := time.Date(2026, 12, 11, 11, 0, 0, 0, time.UTC)

			bucketTable := "/collections/Telegram/V08/M3AliasBucket"
			bucketCreate := fmt.Sprintf(`{
				"path": %q,
				"fields": [
					{"name": "Topic", "kind": "text", "primary": true},
					{"name": "Date", "kind": "date", "config": {"withTime": false}},
					{"name": "messageAnchor", "kind": "message"}
				]
			}`, bucketTable)
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(bucketCreate), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable bucket: %+v %v", res, err)
			}

			const bucketSess = "grp_alias_bucket"
			var bucketMsgs []model.Message
			for i := range 6 {
				bucketMsgs = append(bucketMsgs, model.Message{
					ChannelID:  ch.ID,
					SessionID:  bucketSess,
					ID:         fmt.Sprintf("c00_m%04d", i),
					Time:       t0.Add(time.Duration(i) * time.Minute),
					SenderID:   "u1",
					SenderName: "Alice",
					Type:       "text",
					Content:    fmt.Sprintf("Bucket entry %d %s", i, strings.Repeat("payload ", 30)),
				})
			}
			fifthURI := uri.FormatMessageURI(string(ch.ID), bucketSess, "c00_m0004")
			bucketLLM := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				if strings.Contains(req.Instructions, "merging multiple partial chunk extractions") {
					raw, _ := json.Marshal(map[string]any{
						"chunkSummary": "Merged day.",
						"items":        []map[string]any{{"Topic": "Merged Day", "messageAnchor": fifthURI}},
					})
					return llm.Response{Status: "completed", Text: string(raw)}, nil
				}
				return llm.Response{
					Status: "completed",
					Text:   `{"chunkSummary":"Part.","items":[{"Topic":"Part","messageAnchor":"⟦1⟧"}]}`,
				}, nil
			})
			bucketSvc := analyze.New(
				&stubChannels{ch: ch, sess: model.Session{ID: bucketSess, ChannelID: ch.ID, Name: "AliasBucket"}, messages: bucketMsgs},
				stubModels{}, bucketLLM, ws, nil, nil,
			)
			bucketSvc.SetChunkBudget(80)
			bucketOut, err := bucketSvc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID,
				SessionID: bucketSess,
				Start:     "2026-12-11",
				End:       "2026-12-11",
				Timezone:  "UTC",
				Grain:     "day",
				Prompt:    "Daily summary",
				Table:     bucketTable,
				Set:       map[string]any{"Date": "$bucket.date"},
				Match:     []string{"Date"},
			})
			if err != nil {
				t.Fatalf("bucket Map failed: %v", err)
			}
			if bucketOut.Stats.TotalChunks < 5 {
				t.Fatalf("expected >= 5 chunks, got %d", bucketOut.Stats.TotalChunks)
			}
			bucketTarget, _ := json.Marshal(bucketTable)
			bucketPage, err := ws.Rows(adminCtx, bucketTarget, jsontext.Value(`{"keys":"name","compact":false}`))
			if err != nil || len(bucketPage.Items) != 1 {
				t.Fatalf("bucket Rows: len=%d err=%v", len(bucketPage.Items), err)
			}
			var gotBucketAnchor string
			_ = json.Unmarshal(bucketPage.Items[0].Values["messageAnchor"], &gotBucketAnchor)
			if gotBucketAnchor != fifthURI {
				t.Fatalf("bucket reduce messageAnchor = %q, want 5th chunk URI %q", gotBucketAnchor, fifthURI)
			}

			freeTable := "/collections/Telegram/V08/M3AliasFree"
			freeCreate := fmt.Sprintf(`{
				"path": %q,
				"fields": [
					{"name": "Topic", "kind": "text", "primary": true},
					{"name": "messageAnchor", "kind": "message", "config": {"multiple": true}},
					{"name": "message", "kind": "message"}
				]
			}`, freeTable)
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(freeCreate), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable free: %+v %v", res, err)
			}
			const freeSess = "grp_alias_free"
			freeMsgs := []model.Message{
				{ChannelID: ch.ID, SessionID: freeSess, ID: "f1", Time: t0, SenderID: "u1", SenderName: "Alice", Type: "text", Content: "Primary message"},
				{ChannelID: ch.ID, SessionID: freeSess, ID: "f2", Time: t0.Add(time.Minute), SenderID: "u2", SenderName: "Bob", Type: "text", Content: "Evidence one"},
				{ChannelID: ch.ID, SessionID: freeSess, ID: "f3", Time: t0.Add(2 * time.Minute), SenderID: "u3", SenderName: "Carol", Type: "text", Content: "Evidence two"},
			}
			freeLLM := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
				return llm.Response{
					Status: "completed",
					Text:   `{"chunkSummary":"Free alias.","items":[{"Topic":"Aux Evidence","message":"⟦1⟧","messageAnchor":["⟦2⟧","⟦3⟧"]}]}`,
				}, nil
			})
			freeSvc := analyze.New(
				&stubChannels{ch: ch, sess: model.Session{ID: freeSess, ChannelID: ch.ID, Name: "AliasFree"}, messages: freeMsgs},
				stubModels{}, freeLLM, ws, nil, nil,
			)
			if _, err := freeSvc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID,
				SessionID: freeSess,
				Start:     t0.Add(-time.Minute).Format(time.RFC3339),
				End:       t0.Add(time.Hour).Format(time.RFC3339),
				Prompt:    "Extract",
				Table:     freeTable,
			}); err != nil {
				t.Fatalf("free Map failed: %v", err)
			}
			freeTarget, _ := json.Marshal(freeTable)
			freePage, err := ws.Rows(adminCtx, freeTarget, jsontext.Value(`{"keys":"name","compact":false}`))
			if err != nil || len(freePage.Items) != 1 {
				t.Fatalf("free Rows: len=%d err=%v", len(freePage.Items), err)
			}
			var gotPrimary string
			var gotAux []string
			_ = json.Unmarshal(freePage.Items[0].Values["message"], &gotPrimary)
			_ = json.Unmarshal(freePage.Items[0].Values["messageAnchor"], &gotAux)
			wantPrimary := uri.FormatMessageURI(string(ch.ID), freeSess, "f1")
			wantAux := []string{
				uri.FormatMessageURI(string(ch.ID), freeSess, "f2"),
				uri.FormatMessageURI(string(ch.ID), freeSess, "f3"),
			}
			if gotPrimary != wantPrimary {
				t.Fatalf("free primary message = %q, want %q", gotPrimary, wantPrimary)
			}
			if !slices.Equal(gotAux, wantAux) {
				t.Fatalf("free auxiliary messageAnchor = %v, want %v", gotAux, wantAux)
			}
		})
	})

	t.Run("m4_tier4_fallback_restricts_to_text_only_preserving_number_message_column", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			ch, err := store.EnsureChannel(t.Context(), "telegram", "v08-m4-number")
			if err != nil {
				t.Fatal(err)
			}

			t0 := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
			const sessID = "grp_m4"
			msgs := []model.Message{
				{ChannelID: ch.ID, SessionID: sessID, ID: "n1", Time: t0, SenderID: "u1", SenderName: "Alice", Type: "text", Content: "Count is 42"},
			}

			numTable := "/collections/Telegram/V08/M4NumberMessage"
			numCreate := fmt.Sprintf(`{
				"path": %q,
				"fields": [
					{"name": "Topic", "kind": "text", "primary": true},
					{"name": "message", "kind": "number"}
				]
			}`, numTable)
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(numCreate), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable num: %+v %v", res, err)
			}

			numLLM := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
				return llm.Response{
					Status: "completed",
					Text:   `{"chunkSummary":"Number column.","items":[{"Topic":"Original","message":42}]}`,
				}, nil
			})
			numSvc := analyze.New(
				&stubChannels{ch: ch, sess: model.Session{ID: sessID, ChannelID: ch.ID, Name: "M4Room"}, messages: msgs},
				stubModels{}, numLLM, ws, nil, nil,
			)
			if _, err := numSvc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID,
				SessionID: sessID,
				Start:     t0.Add(-time.Minute).Format(time.RFC3339),
				End:       t0.Add(time.Hour).Format(time.RFC3339),
				Prompt:    "Extract",
				Table:     numTable,
			}); err != nil {
				t.Fatalf("number table Map failed: %v", err)
			}

			numTarget, _ := json.Marshal(numTable)
			numPage, err := ws.Rows(adminCtx, numTarget, jsontext.Value(`{"keys":"name","compact":false}`))
			if err != nil || len(numPage.Items) != 1 {
				t.Fatalf("num Rows: len=%d err=%v", len(numPage.Items), err)
			}
			var gotNum float64
			if err := json.Unmarshal(numPage.Items[0].Values["message"], &gotNum); err != nil || gotNum != 42 {
				t.Fatalf("message(number) column = %s (err=%v), want 42", string(numPage.Items[0].Values["message"]), err)
			}

			_, backfillErr := numSvc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID,
				SessionID: sessID,
				Start:     t0.Add(-time.Minute).Format(time.RFC3339),
				End:       t0.Add(time.Hour).Format(time.RFC3339),
				Prompt:    "Backfill",
				Table:     numTable,
				Fields:    []string{"Topic"},
			})
			if !errors.Is(backfillErr, errors.ErrInvalidArgument) {
				t.Fatalf("fields backfill without match must reject message(number) as anchor, got %v", backfillErr)
			}

			legacyTextTable := "/collections/Telegram/V08/M4LegacyTextMessage"
			legacyCreate := fmt.Sprintf(`{
				"path": %q,
				"fields": [
					{"name": "Topic", "kind": "text", "primary": true},
					{"name": "message", "kind": "text"}
				]
			}`, legacyTextTable)
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(legacyCreate), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable legacy text: %+v %v", res, err)
			}
			var runNum atomic.Int32
			legacyLLM := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
				n := runNum.Add(1)
				raw, _ := json.Marshal(map[string]any{
					"chunkSummary": "Legacy text anchor.",
					"items":        []map[string]any{{"Topic": fmt.Sprintf("V%d", n), "message": "⟦1⟧"}},
				})
				return llm.Response{Status: "completed", Text: string(raw)}, nil
			})
			legacySvc := analyze.New(
				&stubChannels{ch: ch, sess: model.Session{ID: sessID, ChannelID: ch.ID, Name: "M4Legacy"}, messages: msgs},
				stubModels{}, legacyLLM, ws, nil, nil,
			)
			for i := range 2 {
				out, err := legacySvc.Map(adminCtx, analyze.MapInput{
					ChannelID: ch.ID,
					SessionID: sessID,
					Start:     t0.Add(-time.Minute).Format(time.RFC3339),
					End:       t0.Add(time.Hour).Format(time.RFC3339),
					Prompt:    "Extract",
					Table:     legacyTextTable,
				})
				if err != nil {
					t.Fatalf("legacy text run %d failed: %v", i+1, err)
				}
				if i == 1 && (out.InsertedRows == nil || *out.InsertedRows != 0 || out.UpdatedRows == nil || *out.UpdatedRows != 1) {
					t.Fatalf("legacy text rerun must dedupe via message(text) anchor, got ins=%v upd=%v", out.InsertedRows, out.UpdatedRows)
				}
			}
		})
	})

	t.Run("m3_bucketed_reduce_legacy_messageAnchor_alias_verified", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			ch, err := store.EnsureChannel(t.Context(), "telegram", "v08-m3-bucket-legacy-alias")
			if err != nil {
				t.Fatal(err)
			}

			t0 := time.Date(2026, 12, 11, 13, 0, 0, 0, time.UTC)
			const sessID = "grp_bucket_legacy_alias"
			var msgs []model.Message
			for i := range 6 {
				msgs = append(msgs, model.Message{
					ChannelID:  ch.ID,
					SessionID:  sessID,
					ID:         fmt.Sprintf("c00_m%04d", i),
					Time:       t0.Add(time.Duration(i) * time.Minute),
					SenderID:   "u1",
					SenderName: "Alice",
					Type:       "text",
					Content:    fmt.Sprintf("Bucket legacy entry %d %s", i, strings.Repeat("payload ", 30)),
				})
			}

			firstURI := uri.FormatMessageURI(string(ch.ID), sessID, "c00_m0000")
			fifthURI := uri.FormatMessageURI(string(ch.ID), sessID, "c00_m0004")
			forgedURI := uri.FormatMessageURI(string(ch.ID), sessID, "c00_forged")

			cases := []struct {
				name        string
				tablePath   string
				reduceAlias string
				wantURI     string
			}{
				{
					name:        "valid_fifth_chunk_uri_preserved",
					tablePath:   "/collections/Telegram/V08/M3LegacyAliasValid",
					reduceAlias: fifthURI,
					wantURI:     fifthURI,
				},
				{
					name:        "forged_uri_falls_back_to_first_chunk",
					tablePath:   "/collections/Telegram/V08/M3LegacyAliasForged",
					reduceAlias: forgedURI,
					wantURI:     firstURI,
				},
				{
					name:        "local_anchor_falls_back_to_first_chunk",
					tablePath:   "/collections/Telegram/V08/M3LegacyAliasLocal",
					reduceAlias: "⟦5⟧",
					wantURI:     firstURI,
				},
			}

			for _, tc := range cases {
				createBody := fmt.Sprintf(`{
					"path": %q,
					"fields": [
						{"name": "Topic", "kind": "text", "primary": true},
						{"name": "Date", "kind": "date", "config": {"withTime": false}},
						{"name": "message", "kind": "message"}
					]
				}`, tc.tablePath)
				if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
					t.Fatalf("%s CreateTable: %+v %v", tc.name, res, err)
				}

				reduceAlias := tc.reduceAlias
				llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
					if strings.Contains(req.Instructions, "merging multiple partial chunk extractions") {
						raw, _ := json.Marshal(map[string]any{
							"chunkSummary": "Merged day.",
							"items":        []map[string]any{{"Topic": "Merged Day", "messageAnchor": reduceAlias}},
						})
						return llm.Response{Status: "completed", Text: string(raw)}, nil
					}
					return llm.Response{
						Status: "completed",
						Text:   `{"chunkSummary":"Part.","items":[{"Topic":"Part","message":"⟦1⟧"}]}`,
					}, nil
				})

				svc := analyze.New(
					&stubChannels{ch: ch, sess: model.Session{ID: sessID, ChannelID: ch.ID, Name: "LegacyAliasBucket"}, messages: msgs},
					stubModels{}, llmStub, ws, nil, nil,
				)
				svc.SetChunkBudget(80)
				out, err := svc.Map(adminCtx, analyze.MapInput{
					ChannelID: ch.ID,
					SessionID: sessID,
					Start:     "2026-12-11",
					End:       "2026-12-11",
					Timezone:  "UTC",
					Grain:     "day",
					Prompt:    "Daily summary",
					Table:     tc.tablePath,
					Set:       map[string]any{"Date": "$bucket.date"},
					Match:     []string{"Date"},
				})
				if err != nil {
					t.Fatalf("%s Map failed: %v", tc.name, err)
				}
				if out.Stats.TotalChunks < 5 {
					t.Fatalf("%s expected >= 5 chunks, got %d", tc.name, out.Stats.TotalChunks)
				}

				targetJSON, _ := json.Marshal(tc.tablePath)
				page, err := ws.Rows(adminCtx, targetJSON, jsontext.Value(`{"keys":"name","compact":false}`))
				if err != nil || len(page.Items) != 1 {
					t.Fatalf("%s Rows: len=%d err=%v", tc.name, len(page.Items), err)
				}
				var gotURI string
				_ = json.Unmarshal(page.Items[0].Values["message"], &gotURI)
				if gotURI != tc.wantURI {
					t.Fatalf("%s message = %q, want %q", tc.name, gotURI, tc.wantURI)
				}
			}
		})
	})
}
