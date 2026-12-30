package analyze_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"strings"
	"sync"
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

func TestAnalyzeMapV09WaveA_ACA1_ParticipantCountValidation(t *testing.T) {
	t.Parallel()

	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "wechat", "v09-pc-validate")
		if err != nil {
			t.Fatal(err)
		}

		tableWithMultiID := "/collections/WeChat/V09/PCValidateMulti"
		bodyMulti := fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "Topic", "kind": "text", "primary": true},
				{"name": "Participants", "kind": "identity", "config": {"multiple": true}},
				{"name": "CountText", "kind": "text"},
				{"name": "CountNum", "kind": "number", "config": {"format": "integer"}},
				{"name": "message", "kind": "message"}
			]
		}`, tableWithMultiID)
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(bodyMulti), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable multi: %+v %v", res, err)
		}

		tableSingleIDOnly := "/collections/WeChat/V09/PCValidateSingleID"
		bodySingle := fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "Topic", "kind": "text", "primary": true},
				{"name": "Owner", "kind": "identity", "config": {"multiple": false}},
				{"name": "CountNum", "kind": "number", "config": {"format": "integer"}},
				{"name": "message", "kind": "message"}
			]
		}`, tableSingleIDOnly)
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(bodySingle), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable single: %+v %v", res, err)
		}

		tableNoID := "/collections/WeChat/V09/PCValidateNoID"
		bodyNoID := fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "Topic", "kind": "text", "primary": true},
				{"name": "CountNum", "kind": "number", "config": {"format": "integer"}},
				{"name": "message", "kind": "message"}
			]
		}`, tableNoID)
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(bodyNoID), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable noID: %+v %v", res, err)
		}

		t0 := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
		svc := analyze.New(
			&stubChannels{ch: ch, sess: model.Session{ID: "s_val", ChannelID: ch.ID, Name: "Room"}},
			stubModels{},
			funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
				t.Fatalf("LLM must not be called on invalid $row.* config")
				return llm.Response{}, nil
			}),
			ws, nil, nil,
		)

		cases := []struct {
			name  string
			table string
			set   map[string]any
		}{
			{
				name:  "unknown_row_placeholder",
				table: tableWithMultiID,
				set:   map[string]any{"CountNum": "$row.unknown"},
			},
			{
				name:  "non_number_target_column",
				table: tableWithMultiID,
				set:   map[string]any{"CountText": "$row.participantCount"},
			},
			{
				name:  "no_identity_column",
				table: tableNoID,
				set:   map[string]any{"CountNum": "$row.participantCount"},
			},
			{
				name:  "only_single_identity_column",
				table: tableSingleIDOnly,
				set:   map[string]any{"CountNum": "$row.participantCount"},
			},
			{
				name:  "only_set_multiple_identity_column",
				table: tableWithMultiID,
				set: map[string]any{
					"Participants": "$unit.topSender",
					"CountNum":     "$row.participantCount",
				},
			},
		}

		for _, tc := range cases {
			_, err := svc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID,
				SessionID: "s_val",
				Start:     t0.Add(-time.Minute).Format(time.RFC3339),
				End:       t0.Add(time.Hour).Format(time.RFC3339),
				Prompt:    "Extract topics",
				Table:     tc.table,
				Set:       tc.set,
			})
			if !errors.Is(err, errors.ErrInvalidArgument) {
				t.Fatalf("case %s: expected ErrInvalidArgument, got %v", tc.name, err)
			}
		}
	})
}

func TestAnalyzeMapV09WaveA_ACA1_ParticipantCountFreeSingleMultiAndCustomSchema(t *testing.T) {
	t.Parallel()

	t.Run("free_single_and_custom_schema_forged_value_stripped", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			ch, err := store.EnsureChannel(t.Context(), "wechat", "v09-pc-single")
			if err != nil {
				t.Fatal(err)
			}

			tablePath := "/collections/WeChat/V09/PCSingle"
			createBody := fmt.Sprintf(`{
				"path": %q,
				"fields": [
					{"name": "Topic", "kind": "text", "primary": true},
					{"name": "Participants", "kind": "identity", "config": {"multiple": true}},
					{"name": "Owner", "kind": "identity", "config": {"multiple": false}},
					{"name": "ParticipantCount", "kind": "number", "config": {"format": "integer"}},
					{"name": "message", "kind": "message"}
				]
			}`, tablePath)
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable: %+v %v", res, err)
			}

			t0 := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
			const sessID = "grp_flat"
			msgs := []model.Message{
				{ChannelID: ch.ID, SessionID: sessID, ID: "m1", Time: t0, SenderID: "u1", SenderName: "Alice", Type: "text", Content: "Let us compare coffee beans"},
				{ChannelID: ch.ID, SessionID: sessID, ID: "m2", Time: t0.Add(time.Minute), SenderID: "u2", SenderName: "Bob", Type: "text", Content: "Ethiopian washed is bright"},
				{ChannelID: ch.ID, SessionID: sessID, ID: "m3", Time: t0.Add(2 * time.Minute), SenderID: "u3", SenderName: "Carol", Type: "text", Content: "Natural process has berry notes"},
				{ChannelID: ch.ID, SessionID: sessID, ID: "m4", Time: t0.Add(3 * time.Minute), SenderID: "", SenderName: "", Type: "text", Content: "System notice without sender"},
			}

			var capturedSchema string
			llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				capturedSchema = string(req.OutputSchema)
				raw, _ := json.Marshal(map[string]any{
					"chunkSummary": "Coffee bean debate and notices.",
					"items": []map[string]any{
						{"Topic": "Coffee Beans", "Participants": []string{"Alice", "Bob", "Alice"}, "Owner": "Carol", "message": "⟦1⟧"},
						{"Topic": "Fallback Sender", "Participants": []string{}, "Owner": "", "message": "⟦2⟧"},
						{"Topic": "Fallback Zero", "Participants": []string{}, "Owner": "", "message": "⟦4⟧"},
					},
				})
				return llm.Response{Status: "completed", Text: string(raw)}, nil
			})

			svc := analyze.New(
				&stubChannels{ch: ch, sess: model.Session{ID: sessID, ChannelID: ch.ID, Name: "TeaRoom"}, messages: msgs},
				stubModels{}, llmStub, ws, nil, nil,
			)
			out, err := svc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID,
				SessionID: sessID,
				Start:     t0.Add(-time.Minute).Format(time.RFC3339),
				End:       t0.Add(time.Hour).Format(time.RFC3339),
				Prompt:    "Extract flat chat topics",
				Table:     tablePath,
				Set:       map[string]any{"ParticipantCount": "$row.participantCount"},
			})
			if err != nil {
				t.Fatalf("Map failed: %v", err)
			}
			if out.InsertedRows == nil || *out.InsertedRows != 3 {
				t.Fatalf("expected 3 inserted rows, got %+v", out.InsertedRows)
			}
			if strings.Contains(capturedSchema, `"ParticipantCount"`) {
				t.Fatalf("LLM schema must strip $row.participantCount column: %s", capturedSchema)
			}

			targetJSON, _ := json.Marshal(tablePath)
			page, err := ws.Rows(adminCtx, targetJSON, jsontext.Value(`{"keys":"name","compact":false}`))
			if err != nil || len(page.Items) != 3 {
				t.Fatalf("Rows: len=%d err=%v", len(page.Items), err)
			}
			byTopic := map[string]map[string]jsontext.Value{}
			for _, it := range page.Items {
				var topic string
				if err := json.Unmarshal(it.Values["Topic"], &topic); err != nil {
					t.Fatalf("unmarshal Topic: %v", err)
				}
				byTopic[topic] = it.Values
			}
			assertExactInt := func(topic string, want int) {
				t.Helper()
				vals, ok := byTopic[topic]
				if !ok {
					t.Fatalf("missing expected row %q", topic)
				}
				raw, exists := vals["ParticipantCount"]
				if !exists || len(raw) == 0 || raw.Kind() != '0' {
					t.Fatalf("row %q ParticipantCount must be a JSON number, exists=%v raw=%s", topic, exists, string(raw))
				}
				var cnt int
				if err := json.Unmarshal(raw, &cnt); err != nil {
					t.Fatalf("row %q unmarshal ParticipantCount=%s: %v", topic, string(raw), err)
				}
				if cnt != want {
					t.Fatalf("row %q ParticipantCount = %d, want %d", topic, cnt, want)
				}
			}
			assertExactInt("Coffee Beans", 3)
			assertExactInt("Fallback Sender", 1)
			assertExactInt("Fallback Zero", 0)

			customTable := "/collections/WeChat/V09/PCCustomSchema"
			createCustom := fmt.Sprintf(`{
				"path": %q,
				"fields": [
					{"name": "Topic", "kind": "text", "primary": true},
					{"name": "Participants", "kind": "identity", "config": {"multiple": true}},
					{"name": "ParticipantCount", "kind": "number", "config": {"format": "integer"}},
					{"name": "message", "kind": "message"}
				]
			}`, customTable)
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(createCustom), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable custom: %+v %v", res, err)
			}
			customSchema := jsontext.Value(`{
				"type": "object",
				"properties": {
					"Topic": {"type": "string"},
					"Participants": {"type": "array", "items": {"type": "string"}},
					"ParticipantCount": {"type": "integer"},
					"message": {"type": "string"}
				},
				"required": ["Topic"]
			}`)
			forgingLLM := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
				raw, _ := json.Marshal(map[string]any{
					"chunkSummary": "Forged count test.",
					"items": []map[string]any{
						{"Topic": "Forged", "Participants": []string{"Alice", "Bob"}, "ParticipantCount": 999, "message": "⟦1⟧"},
					},
				})
				return llm.Response{Status: "completed", Text: string(raw)}, nil
			})
			svcCustom := analyze.New(
				&stubChannels{ch: ch, sess: model.Session{ID: sessID, ChannelID: ch.ID, Name: "TeaRoom"}, messages: msgs},
				stubModels{}, forgingLLM, ws, nil, nil,
			)
			if _, err := svcCustom.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID,
				SessionID: sessID,
				Start:     t0.Add(-time.Minute).Format(time.RFC3339),
				End:       t0.Add(time.Hour).Format(time.RFC3339),
				Prompt:    "Extract with custom schema",
				Schema:    customSchema,
				Table:     customTable,
				Set:       map[string]any{"ParticipantCount": "$row.participantCount"},
			}); err != nil {
				t.Fatalf("custom schema Map failed: %v", err)
			}
			customTargetJSON, _ := json.Marshal(customTable)
			customPage, err := ws.Rows(adminCtx, customTargetJSON, jsontext.Value(`{"keys":"name","compact":false}`))
			if err != nil || len(customPage.Items) != 1 {
				t.Fatalf("custom Rows: len=%d err=%v", len(customPage.Items), err)
			}
			var gotForged int
			_ = json.Unmarshal(customPage.Items[0].Values["ParticipantCount"], &gotForged)
			if gotForged != 2 {
				t.Fatalf("expected forged ParticipantCount=999 to be overwritten with 2, got %d", gotForged)
			}
		})
	})

	t.Run("multi_session_free_mode", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			ch, err := store.EnsureChannel(t.Context(), "wechat", "v09-pc-multi")
			if err != nil {
				t.Fatal(err)
			}

			tablePath := "/collections/WeChat/V09/PCMulti"
			createBody := fmt.Sprintf(`{
				"path": %q,
				"fields": [
					{"name": "Topic", "kind": "text", "primary": true},
					{"name": "Participants", "kind": "identity", "config": {"multiple": true}},
					{"name": "ParticipantCount", "kind": "number", "config": {"format": "integer"}},
					{"name": "message", "kind": "message"}
				]
			}`, tablePath)
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable: %+v %v", res, err)
			}

			t0 := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
			ref1 := model.SessionRef{ChannelID: ch.ID, SessionID: "s1"}
			ref2 := model.SessionRef{ChannelID: ch.ID, SessionID: "s2"}
			stub := &multiStubChannels{
				channels: map[base.ChannelID]model.Channel{ch.ID: ch},
				sessions: map[model.SessionRef]model.Session{
					ref1: {ID: "s1", ChannelID: ch.ID, Name: "S1"},
					ref2: {ID: "s2", ChannelID: ch.ID, Name: "S2"},
				},
				messages: map[model.SessionRef][]model.Message{
					ref1: {
						{ChannelID: ch.ID, SessionID: "s1", ID: "m1", Time: t0, SenderID: "u1", SenderName: "Alice", Type: "text", Content: "S1 alpha"},
						{ChannelID: ch.ID, SessionID: "s1", ID: "m2", Time: t0.Add(time.Minute), SenderID: "u2", SenderName: "Bob", Type: "text", Content: "S1 beta"},
					},
					ref2: {
						{ChannelID: ch.ID, SessionID: "s2", ID: "m1", Time: t0, SenderID: "u3", SenderName: "Carol", Type: "text", Content: "S2 gamma"},
					},
				},
			}
			llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				if strings.Contains(req.Messages[0].Text(), "S1 alpha") {
					return llm.Response{Status: "completed", Text: `{"chunkSummary":"S1","items":[{"Topic":"S1 Topic","Participants":["Alice","Bob"],"message":"⟦1⟧"}]}`}, nil
				}
				return llm.Response{Status: "completed", Text: `{"chunkSummary":"S2","items":[{"Topic":"S2 Topic","Participants":["Carol"],"message":"⟦1⟧"}]}`}, nil
			})
			svc := analyze.New(stub, stubModels{}, llmStub, ws, nil, nil)
			if _, err := svc.Map(adminCtx, analyze.MapInput{
				Sessions: []model.MapSessionRef{{ChannelID: ch.ID, SessionID: "s1"}, {ChannelID: ch.ID, SessionID: "s2"}},
				Start:    t0.Add(-time.Minute).Format(time.RFC3339),
				End:      t0.Add(time.Hour).Format(time.RFC3339),
				Prompt:   "Extract topics",
				Table:    tablePath,
				Set:      map[string]any{"ParticipantCount": "$row.participantCount"},
			}); err != nil {
				t.Fatalf("multi Map failed: %v", err)
			}
			targetJSON, _ := json.Marshal(tablePath)
			page, err := ws.Rows(adminCtx, targetJSON, jsontext.Value(`{"keys":"name","compact":false}`))
			if err != nil || len(page.Items) != 2 {
				t.Fatalf("multi Rows: len=%d err=%v", len(page.Items), err)
			}
			got := map[string]int{}
			for _, it := range page.Items {
				var topic string
				var cnt int
				_ = json.Unmarshal(it.Values["Topic"], &topic)
				_ = json.Unmarshal(it.Values["ParticipantCount"], &cnt)
				got[topic] = cnt
			}
			if got["S1 Topic"] != 2 || got["S2 Topic"] != 1 {
				t.Fatalf("unexpected multi-session participant counts: %+v", got)
			}
		})
	})
}

func TestAnalyzeMapV09WaveA_ACA1_BucketedAndUnitReduceParticipantCount(t *testing.T) {
	t.Parallel()

	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "wechat", "v09-pc-bucket")
		if err != nil {
			t.Fatal(err)
		}

		tablePath := "/collections/WeChat/V09/PCBucket"
		createBody := fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "Date", "kind": "date", "config": {"withTime": false}},
				{"name": "Summary", "kind": "text", "primary": true},
				{"name": "Participants", "kind": "identity", "config": {"multiple": true}},
				{"name": "ParticipantCount", "kind": "number", "config": {"format": "integer"}},
				{"name": "message", "kind": "message"}
			]
		}`, tablePath)
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable: %+v %v", res, err)
		}

		day1 := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
		day2 := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
		day3 := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
		pad := strings.Repeat("discussion detail about roadmap and milestones ", 60)
		const sessID = "grp_bucket"
		msgs := []model.Message{
			{ChannelID: ch.ID, SessionID: sessID, ID: "d1_m1", Time: day1, SenderID: "u1", SenderName: "Alice", Type: "text", Content: "Day1 brief single chunk"},
			{ChannelID: ch.ID, SessionID: sessID, ID: "d1_m2", Time: day1.Add(time.Minute), SenderID: "u2", SenderName: "Bob", Type: "text", Content: "Day1 reply"},
			{ChannelID: ch.ID, SessionID: sessID, ID: "d2_m1", Time: day2, SenderID: "u1", SenderName: "Alice", Type: "text", Content: "Day2 part1 " + pad},
			{ChannelID: ch.ID, SessionID: sessID, ID: "d2_m2", Time: day2.Add(time.Minute), SenderID: "u2", SenderName: "Bob", Type: "text", Content: "Day2 part1b " + pad},
			{ChannelID: ch.ID, SessionID: sessID, ID: "d2_m3", Time: day2.Add(2 * time.Minute), SenderID: "u3", SenderName: "Carol", Type: "text", Content: "Day2 part2 " + pad},
			{ChannelID: ch.ID, SessionID: sessID, ID: "d2_m4", Time: day2.Add(3 * time.Minute), SenderID: "u4", SenderName: "Dave", Type: "text", Content: "Day2 part2b " + pad},
			{ChannelID: ch.ID, SessionID: sessID, ID: "d3_m1", Time: day3, SenderID: "u1", SenderName: "Alice", Type: "text", Content: "Day3 part1 opening"},
			{ChannelID: ch.ID, SessionID: sessID, ID: "d3_m2", Time: day3.Add(time.Minute), SenderID: "u2", SenderName: "Bob", Type: "text", Content: "Day3 part1 reply"},
			{ChannelID: ch.ID, SessionID: sessID, ID: "d3_m3", Time: day3.Add(2 * time.Minute), SenderID: "u3", SenderName: "Carol", Type: "text", Content: "Day3 part1 wrap"},
			{ChannelID: ch.ID, SessionID: sessID, ID: "d3_m4", Time: day3.Add(3 * time.Minute), SenderID: "u4", SenderName: "Dave", Type: "text", Content: "Day3 part2 " + pad},
			{ChannelID: ch.ID, SessionID: sessID, ID: "d3_m5", Time: day3.Add(4 * time.Minute), SenderID: "u4", SenderName: "Dave", Type: "text", Content: "Day3 part2b " + pad},
		}

		uriU1 := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "u1")
		uriU2 := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "u2")
		uriU3 := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "u3")

		var mu sync.Mutex
		reduceCalls := 0
		llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
			txt := req.Messages[0].Text()
			if strings.Contains(txt, "Reduce and merge the partial chunk extractions") {
				mu.Lock()
				reduceCalls++
				mu.Unlock()
				if strings.Contains(txt, "2026-12-14") {
					raw, _ := json.Marshal(map[string]any{
						"chunkSummary": "Day2 merged with valid URIs.",
						"items": []map[string]any{{
							"Summary":      "Day2 Merged Valid",
							"Participants": []string{uriU1, uriU2, uriU3, "NotAValidURI"},
						}},
					})
					return llm.Response{Status: "completed", Text: string(raw)}, nil
				}
				raw, _ := json.Marshal(map[string]any{
					"chunkSummary": "Day3 merged with plain names only (0 valid URIs).",
					"items": []map[string]any{{
						"Summary":      "Day3 Merged NamesOnly",
						"Participants": []string{"Alice", "Bob"},
					}},
				})
				return llm.Response{Status: "completed", Text: string(raw)}, nil
			}
			if strings.Contains(txt, "Day1 brief") {
				return llm.Response{Status: "completed", Text: `{"chunkSummary":"Day1","items":[{"Summary":"Day1 Single","Participants":["Alice","Bob"],"message":"⟦1⟧"}]}`}, nil
			}
			if strings.Contains(txt, "Day2 part1") {
				return llm.Response{Status: "completed", Text: `{"chunkSummary":"D2C1","items":[{"Summary":"D2C1","Participants":["Alice","Bob"],"message":"⟦1⟧"}]}`}, nil
			}
			if strings.Contains(txt, "Day2 part2") {
				return llm.Response{Status: "completed", Text: `{"chunkSummary":"D2C2","items":[{"Summary":"D2C2","Participants":["Carol","Dave"],"message":"⟦1⟧"}]}`}, nil
			}
			if strings.Contains(txt, "Day3 part1") {
				return llm.Response{Status: "completed", Text: `{"chunkSummary":"D3C1","items":[{"Summary":"D3C1","Participants":["Alice","Bob","Carol"],"message":"⟦1⟧"}]}`}, nil
			}
			return llm.Response{Status: "completed", Text: `{"chunkSummary":"D3C2","items":[{"Summary":"D3C2","Participants":["Dave"],"message":"⟦1⟧"}]}`}, nil
		})

		svc := analyze.New(
			&stubChannels{ch: ch, sess: model.Session{ID: sessID, ChannelID: ch.ID, Name: "BucketRoom"}, messages: msgs},
			stubModels{}, llmStub, ws, nil, nil,
		)
		svc.SetChunkBudget(600)

		if _, err := svc.Map(adminCtx, analyze.MapInput{
			ChannelID: ch.ID,
			SessionID: sessID,
			Start:     "2026-12-13",
			End:       "2026-12-15",
			Grain:     "day",
			Timezone:  "UTC",
			Prompt:    "Daily summary",
			Table:     tablePath,
			Match:     []string{"Date"},
			Set: map[string]any{
				"Date":             "$bucket.date",
				"ParticipantCount": "$row.participantCount",
			},
		}); err != nil {
			t.Fatalf("bucketed Map failed: %v", err)
		}
		if reduceCalls < 2 {
			t.Fatalf("expected >= 2 unit_reduce calls for day2 and day3, got %d", reduceCalls)
		}

		targetJSON, _ := json.Marshal(tablePath)
		page, err := ws.Rows(adminCtx, targetJSON, jsontext.Value(`{"keys":"name","compact":false}`))
		if err != nil || len(page.Items) != 3 {
			t.Fatalf("bucketed Rows: len=%d err=%v", len(page.Items), err)
		}
		byDate := map[string]int{}
		for _, it := range page.Items {
			var dt string
			var cnt int
			_ = json.Unmarshal(it.Values["Date"], &dt)
			_ = json.Unmarshal(it.Values["ParticipantCount"], &cnt)
			byDate[dt] = cnt
		}
		if byDate["2026-12-13"] != 2 {
			t.Fatalf("day1 single-chunk bucket must preserve ParticipantCount=2 (not overwritten by placeholder), got %d", byDate["2026-12-13"])
		}
		if byDate["2026-12-14"] != 3 {
			t.Fatalf("day2 unit_reduce must count 3 valid identity URIs (ignoring invalid string & forged 777), got %d", byDate["2026-12-14"])
		}
		if byDate["2026-12-15"] != 3 {
			t.Fatalf("day3 unit_reduce with 0 valid URIs must fall back to max chunk participantCount=3, got %d", byDate["2026-12-15"])
		}
	})
}

func TestAnalyzeMapV09WaveA_ACA1_BackfillAndSameAnchorProtection(t *testing.T) {
	t.Parallel()

	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "wechat", "v09-pc-protect")
		if err != nil {
			t.Fatal(err)
		}

		tablePath := "/collections/WeChat/V09/PCProtect"
		createBody := fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "Topic", "kind": "text", "primary": true},
				{"name": "Summary", "kind": "text"},
				{"name": "Participants", "kind": "identity", "config": {"multiple": true}},
				{"name": "Owner", "kind": "identity", "config": {"multiple": false}},
				{"name": "ParticipantCount", "kind": "number", "config": {"format": "integer"}},
				{"name": "message", "kind": "message"}
			]
		}`, tablePath)
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable: %+v %v", res, err)
		}

		t0 := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
		const sessID = "grp_protect"
		msgs := []model.Message{
			{ChannelID: ch.ID, SessionID: sessID, ID: "m1", Time: t0, SenderID: "u1", SenderName: "Alice", Type: "text", Content: "Initial topic message"},
			{ChannelID: ch.ID, SessionID: sessID, ID: "m2", Time: t0.Add(time.Minute), SenderID: "u2", SenderName: "Bob", Type: "text", Content: "Second participant"},
			{ChannelID: ch.ID, SessionID: sessID, ID: "m3", Time: t0.Add(2 * time.Minute), SenderID: "u3", SenderName: "Carol", Type: "text", Content: "Third participant"},
			{ChannelID: ch.ID, SessionID: sessID, ID: "m4", Time: t0.Add(3 * time.Minute), SenderID: "u4", SenderName: "Dave", Type: "text", Content: "Fourth participant"},
		}

		pass1LLM := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
			raw, _ := json.Marshal(map[string]any{
				"chunkSummary": "Initial extraction.",
				"items": []map[string]any{{
					"Topic":        "Architecture Review",
					"Summary":      "Original summary",
					"Participants": []string{"Alice", "Bob", "Carol"},
					"Owner":        "Dave",
					"message":      "⟦1⟧",
				}},
			})
			return llm.Response{Status: "completed", Text: string(raw)}, nil
		})
		svc1 := analyze.New(
			&stubChannels{ch: ch, sess: model.Session{ID: sessID, ChannelID: ch.ID, Name: "ProtRoom"}, messages: msgs},
			stubModels{}, pass1LLM, ws, nil, nil,
		)
		if _, err := svc1.Map(adminCtx, analyze.MapInput{
			ChannelID: ch.ID,
			SessionID: sessID,
			Start:     t0.Add(-time.Minute).Format(time.RFC3339),
			End:       t0.Add(time.Hour).Format(time.RFC3339),
			Prompt:    "Extract topics",
			Table:     tablePath,
			Set:       map[string]any{"ParticipantCount": "$row.participantCount"},
		}); err != nil {
			t.Fatalf("pass1 Map failed: %v", err)
		}

		readCountAndSummary := func() (int, string) {
			t.Helper()
			targetJSON, _ := json.Marshal(tablePath)
			page, err := ws.Rows(adminCtx, targetJSON, jsontext.Value(`{"keys":"name","compact":false}`))
			if err != nil || len(page.Items) != 1 {
				t.Fatalf("Rows: len=%d err=%v", len(page.Items), err)
			}
			var cnt int
			var summary string
			_ = json.Unmarshal(page.Items[0].Values["ParticipantCount"], &cnt)
			_ = json.Unmarshal(page.Items[0].Values["Summary"], &summary)
			return cnt, summary
		}

		cnt, _ := readCountAndSummary()
		if cnt != 4 {
			t.Fatalf("pass1 ParticipantCount = %d, want 4", cnt)
		}

		backfillLLM := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
			raw, _ := json.Marshal(map[string]any{
				"chunkSummary": "Backfill summary only.",
				"items": []map[string]any{{
					"Summary": "Backfilled summary",
					"message": "⟦1⟧",
				}},
			})
			return llm.Response{Status: "completed", Text: string(raw)}, nil
		})
		svcBackfill := analyze.New(
			&stubChannels{ch: ch, sess: model.Session{ID: sessID, ChannelID: ch.ID, Name: "ProtRoom"}, messages: msgs},
			stubModels{}, backfillLLM, ws, nil, nil,
		)
		if _, err := svcBackfill.Map(adminCtx, analyze.MapInput{
			ChannelID: ch.ID,
			SessionID: sessID,
			Start:     t0.Add(-time.Minute).Format(time.RFC3339),
			End:       t0.Add(time.Hour).Format(time.RFC3339),
			Prompt:    "Backfill summary",
			Table:     tablePath,
			Fields:    []string{"Summary"},
			Set:       map[string]any{"ParticipantCount": "$row.participantCount"},
		}); err != nil {
			t.Fatalf("backfill Map failed: %v", err)
		}
		cnt, summary := readCountAndSummary()
		if summary != "Backfilled summary" {
			t.Fatalf("expected Summary updated to Backfilled summary, got %q", summary)
		}
		if cnt != 4 {
			t.Fatalf("fields backfill omitting identity columns must preserve ParticipantCount=4, got %d", cnt)
		}

		sameAnchorFallbackLLM := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
			raw, _ := json.Marshal(map[string]any{
				"chunkSummary": "Re-extraction with empty participants.",
				"items": []map[string]any{{
					"Topic":        "Architecture Review",
					"Summary":      "Re-extracted summary",
					"Participants": []string{},
					"Owner":        "",
					"message":      "⟦1⟧",
				}},
			})
			return llm.Response{Status: "completed", Text: string(raw)}, nil
		})
		svcSameAnchor := analyze.New(
			&stubChannels{ch: ch, sess: model.Session{ID: sessID, ChannelID: ch.ID, Name: "ProtRoom"}, messages: msgs},
			stubModels{}, sameAnchorFallbackLLM, ws, nil, nil,
		)
		if _, err := svcSameAnchor.Map(adminCtx, analyze.MapInput{
			ChannelID: ch.ID,
			SessionID: sessID,
			Start:     t0.Add(-time.Minute).Format(time.RFC3339),
			End:       t0.Add(time.Hour).Format(time.RFC3339),
			Prompt:    "Re-extract topics",
			Table:     tablePath,
			Set:       map[string]any{"ParticipantCount": "$row.participantCount"},
		}); err != nil {
			t.Fatalf("same-anchor Map failed: %v", err)
		}
		cnt, summary = readCountAndSummary()
		if summary != "Re-extracted summary" {
			t.Fatalf("expected Summary updated to Re-extracted summary, got %q", summary)
		}
		if cnt != 4 {
			t.Fatalf("same-anchor fallback update must preserve existing ParticipantCount=4, got %d", cnt)
		}

		singleIDTable := "/collections/WeChat/V09/PCProtectSingleID"
		createSingleID := fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "Topic", "kind": "text", "primary": true},
				{"name": "Participants", "kind": "identity", "config": {"multiple": true}},
				{"name": "ParticipantCount", "kind": "number", "config": {"format": "integer"}},
				{"name": "message", "kind": "message"}
			]
		}`, singleIDTable)
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(createSingleID), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable singleID: %+v %v", res, err)
		}
		singlePass1LLM := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
			raw, _ := json.Marshal(map[string]any{
				"chunkSummary": "Initial single-ID extraction.",
				"items": []map[string]any{{
					"Topic":        "Architecture Review",
					"Participants": []string{"Alice", "Bob", "Carol"},
					"message":      "⟦1⟧",
				}},
			})
			return llm.Response{Status: "completed", Text: string(raw)}, nil
		})
		singlePass2LLM := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
			raw, _ := json.Marshal(map[string]any{
				"chunkSummary": "Re-extraction with empty participants on single-ID table.",
				"items": []map[string]any{{
					"Topic":        "Architecture Review Updated",
					"Participants": []string{},
					"message":      "⟦1⟧",
				}},
			})
			return llm.Response{Status: "completed", Text: string(raw)}, nil
		})
		svcSingle1 := analyze.New(
			&stubChannels{ch: ch, sess: model.Session{ID: sessID, ChannelID: ch.ID, Name: "ProtRoom"}, messages: msgs},
			stubModels{}, singlePass1LLM, ws, nil, nil,
		)
		svcSingle2 := analyze.New(
			&stubChannels{ch: ch, sess: model.Session{ID: sessID, ChannelID: ch.ID, Name: "ProtRoom"}, messages: msgs},
			stubModels{}, singlePass2LLM, ws, nil, nil,
		)
		if out, err := svcSingle1.Map(adminCtx, analyze.MapInput{
			ChannelID: ch.ID,
			SessionID: sessID,
			Start:     t0.Add(-time.Minute).Format(time.RFC3339),
			End:       t0.Add(time.Hour).Format(time.RFC3339),
			Prompt:    "Extract topics",
			Table:     singleIDTable,
			Set:       map[string]any{"ParticipantCount": "$row.participantCount"},
		}); err != nil || len(out.FailedChunks) > 0 {
			t.Fatalf("singleID pass1 failed: err=%v failed=%+v", err, out.FailedChunks)
		}
		if out, err := svcSingle2.Map(adminCtx, analyze.MapInput{
			ChannelID: ch.ID,
			SessionID: sessID,
			Start:     t0.Add(-time.Minute).Format(time.RFC3339),
			End:       t0.Add(time.Hour).Format(time.RFC3339),
			Prompt:    "Re-extract topics",
			Table:     singleIDTable,
			Set:       map[string]any{"ParticipantCount": "$row.participantCount"},
		}); err != nil || len(out.FailedChunks) > 0 {
			t.Fatalf("singleID pass2 failed: err=%v failed=%+v", err, out.FailedChunks)
		}
		singleTargetJSON, _ := json.Marshal(singleIDTable)
		singlePage, err := ws.Rows(adminCtx, singleTargetJSON, jsontext.Value(`{"keys":"name","compact":false}`))
		if err != nil || len(singlePage.Items) != 1 {
			t.Fatalf("singleID Rows: len=%d err=%v", len(singlePage.Items), err)
		}
		var singleCnt int
		_ = json.Unmarshal(singlePage.Items[0].Values["ParticipantCount"], &singleCnt)
		if singleCnt != 3 {
			t.Fatalf("single-identity same-anchor fallback must preserve ParticipantCount=3, got %d", singleCnt)
		}
	})
}

func TestAnalyzeMapV09WaveA_ACA1_AnchorDateFallbackChain(t *testing.T) {
	t.Parallel()

	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "wechat", "v09-anchor-date")
		if err != nil {
			t.Fatal(err)
		}

		tablePath := "/collections/WeChat/V09/AnchorDateFallback"
		createBody := fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "Topic", "kind": "text", "primary": true},
				{"name": "Date", "kind": "date", "config": {"withTime": false}},
				{"name": "Evidence", "kind": "message", "config": {"multiple": true}},
				{"name": "message", "kind": "message"}
			]
		}`, tablePath)
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable: %+v %v", res, err)
		}

		tChunkStart := time.Date(2026, 12, 1, 18, 30, 0, 0, time.UTC)
		tExtra := time.Date(2026, 12, 3, 17, 0, 0, 0, time.UTC)
		tPrimary := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
		const sessID = "grp_dates"
		msgs := []model.Message{
			{ChannelID: ch.ID, SessionID: sessID, ID: "m1", Time: tChunkStart, SenderID: "u1", SenderName: "Alice", Type: "text", Content: "Chunk start message"},
			{ChannelID: ch.ID, SessionID: sessID, ID: "m2", Time: tExtra, SenderID: "u2", SenderName: "Bob", Type: "text", Content: "Auxiliary evidence message"},
			{ChannelID: ch.ID, SessionID: sessID, ID: "m3", Time: tPrimary, SenderID: "u3", SenderName: "Carol", Type: "text", Content: "Primary anchor message"},
		}

		llmStub := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
			raw, _ := json.Marshal(map[string]any{
				"chunkSummary": "Three topics covering anchor date fallback.",
				"items": []map[string]any{
					{"Topic": "Has Primary", "message": "⟦3⟧", "Evidence": []string{"⟦2⟧"}},
					{"Topic": "Fallback Extra", "message": "", "Evidence": []string{"⟦2⟧"}},
					{"Topic": "Fallback Chunk", "message": "", "Evidence": []string{}},
				},
			})
			return llm.Response{Status: "completed", Text: string(raw)}, nil
		})

		svc := analyze.New(
			&stubChannels{ch: ch, sess: model.Session{ID: sessID, ChannelID: ch.ID, Name: "DateRoom"}, messages: msgs},
			stubModels{}, llmStub, ws, nil, nil,
		)
		if _, err := svc.Map(adminCtx, analyze.MapInput{
			ChannelID: ch.ID,
			SessionID: sessID,
			Start:     tChunkStart.Add(-time.Hour).Format(time.RFC3339),
			End:       tPrimary.Add(time.Hour).Format(time.RFC3339),
			Timezone:  "Asia/Shanghai",
			Prompt:    "Extract topics",
			Table:     tablePath,
			Set:       map[string]any{"Date": "$anchor.date"},
		}); err != nil {
			t.Fatalf("Map failed: %v", err)
		}

		targetJSON, _ := json.Marshal(tablePath)
		page, err := ws.Rows(adminCtx, targetJSON, jsontext.Value(`{"keys":"name","compact":false}`))
		if err != nil || len(page.Items) != 3 {
			t.Fatalf("Rows: len=%d err=%v", len(page.Items), err)
		}
		gotDate := map[string]string{}
		for _, it := range page.Items {
			var topic, dt string
			_ = json.Unmarshal(it.Values["Topic"], &topic)
			_ = json.Unmarshal(it.Values["Date"], &dt)
			gotDate[topic] = dt
		}
		if gotDate["Has Primary"] != "2026-12-05" {
			t.Fatalf("Has Primary date = %q, want 2026-12-05", gotDate["Has Primary"])
		}
		if gotDate["Fallback Extra"] != "2026-12-04" {
			t.Fatalf("Fallback Extra date = %q, want 2026-12-04 (2026-12-03T17:00Z in Asia/Shanghai)", gotDate["Fallback Extra"])
		}
		if gotDate["Fallback Chunk"] != "2026-12-02" {
			t.Fatalf("Fallback Chunk date = %q, want 2026-12-02 (2026-12-01T18:30Z in Asia/Shanghai)", gotDate["Fallback Chunk"])
		}
	})
}

func TestAnalyzeMapV09WaveA_ReviewM3_CustomSchemaStripsSetFieldsAndRequired(t *testing.T) {
	t.Parallel()

	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "wechat", "v09-m3-schema")
		if err != nil {
			t.Fatal(err)
		}

		t0 := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
		const sessID = "grp_m3"
		msgs := []model.Message{
			{ChannelID: ch.ID, SessionID: sessID, ID: "m1", Time: t0, SenderID: "u1", SenderName: "Alice", Type: "text", Content: "Schema stripping check"},
			{ChannelID: ch.ID, SessionID: sessID, ID: "m2", Time: t0.Add(time.Minute), SenderID: "u2", SenderName: "Bob", Type: "text", Content: "Second speaker reply"},
		}

		schemas := []struct {
			name   string
			schema jsontext.Value
		}{
			{
				name: "object_schema_with_required_participantCount",
				schema: jsontext.Value(`{
					"type": "object",
					"properties": {
						"Topic": {"type": "string"},
						"Participants": {"type": "array", "items": {"type": "string"}},
						"ParticipantCount": {"type": "integer", "maximum": 100},
						"message": {"type": "string"}
					},
					"required": ["Topic", "ParticipantCount"],
					"additionalProperties": false
				}`),
			},
			{
				name: "array_schema_with_required_participantCount",
				schema: jsontext.Value(`{
					"type": "array",
					"items": {
						"type": "object",
						"properties": {
							"Topic": {"type": "string"},
							"Participants": {"type": "array", "items": {"type": "string"}},
							"ParticipantCount": {"type": "integer", "maximum": 100},
							"message": {"type": "string"}
						},
						"required": ["Topic", "ParticipantCount"],
						"additionalProperties": false
					}
				}`),
			},
			{
				name: "envelope_schema_with_required_participantCount",
				schema: jsontext.Value(`{
					"type": "object",
					"properties": {
						"items": {
							"type": "array",
							"items": {
								"type": "object",
								"properties": {
									"Topic": {"type": "string"},
									"Participants": {"type": "array", "items": {"type": "string"}},
									"ParticipantCount": {"type": "integer", "maximum": 100},
									"message": {"type": "string"}
								},
								"required": ["Topic", "ParticipantCount"],
								"additionalProperties": false
							}
						},
						"chunkSummary": {"type": "string"}
					},
					"required": ["items", "chunkSummary"],
					"additionalProperties": false
				}`),
			},
		}

		for _, tc := range schemas {
			tablePath := "/collections/WeChat/V09/M3_" + tc.name
			createBody := fmt.Sprintf(`{
				"path": %q,
				"fields": [
					{"name": "Topic", "kind": "text", "primary": true},
					{"name": "Participants", "kind": "identity", "config": {"multiple": true}},
					{"name": "ParticipantCount", "kind": "number", "config": {"format": "integer"}},
					{"name": "message", "kind": "message"}
				]
			}`, tablePath)
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable %s: %+v %v", tc.name, res, err)
			}

			var capturedSchema string
			compliantLLM := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				capturedSchema = string(req.OutputSchema)
				raw, _ := json.Marshal(map[string]any{
					"chunkSummary": "Compliant output omitting stripped set field.",
					"items": []map[string]any{{
						"Topic":        "Clean Item",
						"Participants": []string{"Alice", "Bob"},
						"message":      "⟦1⟧",
					}},
				})
				return llm.Response{Status: "completed", Text: string(raw)}, nil
			})
			svc := analyze.New(
				&stubChannels{ch: ch, sess: model.Session{ID: sessID, ChannelID: ch.ID, Name: "M3Room"}, messages: msgs},
				stubModels{}, compliantLLM, ws, nil, nil,
			)
			out, err := svc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID,
				SessionID: sessID,
				Start:     t0.Add(-time.Minute).Format(time.RFC3339),
				End:       t0.Add(time.Hour).Format(time.RFC3339),
				Prompt:    "Extract topics",
				Schema:    tc.schema,
				Table:     tablePath,
				Set:       map[string]any{"ParticipantCount": "$row.participantCount"},
			})
			if err != nil {
				t.Fatalf("%s Map failed: %v", tc.name, err)
			}
			if len(out.FailedChunks) != 0 {
				t.Fatalf("%s expected 0 failed chunks, got %+v", tc.name, out.FailedChunks)
			}
			if strings.Contains(capturedSchema, `"ParticipantCount"`) {
				t.Fatalf("%s req.OutputSchema must strip ParticipantCount property and required: %s", tc.name, capturedSchema)
			}
			targetJSON, _ := json.Marshal(tablePath)
			page, err := ws.Rows(adminCtx, targetJSON, jsontext.Value(`{"keys":"name","compact":false}`))
			if err != nil || len(page.Items) != 1 {
				t.Fatalf("%s Rows: len=%d err=%v", tc.name, len(page.Items), err)
			}
			var cnt int
			if err := json.Unmarshal(page.Items[0].Values["ParticipantCount"], &cnt); err != nil || cnt != 2 {
				t.Fatalf("%s ParticipantCount = %d (err=%v), want 2", tc.name, cnt, err)
			}

			forgingLLM := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
				raw, _ := json.Marshal(map[string]any{
					"chunkSummary": "Forged output with 999 exceeding maximum 100.",
					"items": []map[string]any{{
						"Topic":            "Forged Item Updated",
						"Participants":     []string{"Alice", "Bob"},
						"ParticipantCount": 999,
						"message":          "⟦1⟧",
					}},
				})
				return llm.Response{Status: "completed", Text: string(raw)}, nil
			})
			svcForge := analyze.New(
				&stubChannels{ch: ch, sess: model.Session{ID: sessID, ChannelID: ch.ID, Name: "M3Room"}, messages: msgs},
				stubModels{}, forgingLLM, ws, nil, nil,
			)
			outForge, err := svcForge.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID,
				SessionID: sessID,
				Start:     t0.Add(-time.Minute).Format(time.RFC3339),
				End:       t0.Add(time.Hour).Format(time.RFC3339),
				Prompt:    "Extract topics",
				Schema:    tc.schema,
				Table:     tablePath,
				Set:       map[string]any{"ParticipantCount": "$row.participantCount"},
			})
			if err != nil || len(outForge.FailedChunks) != 0 {
				t.Fatalf("%s forged Map failed: err=%v failed=%+v", tc.name, err, outForge.FailedChunks)
			}
			pageForge, err := ws.Rows(adminCtx, targetJSON, jsontext.Value(`{"keys":"name","compact":false}`))
			if err != nil || len(pageForge.Items) != 1 {
				t.Fatalf("%s forged Rows: len=%d err=%v", tc.name, len(pageForge.Items), err)
			}
			var gotTopic string
			if err := json.Unmarshal(pageForge.Items[0].Values["Topic"], &gotTopic); err != nil || gotTopic != "Forged Item Updated" {
				t.Fatalf("%s forged Topic = %q (err=%v), want Forged Item Updated", tc.name, gotTopic, err)
			}
			if err := json.Unmarshal(pageForge.Items[0].Values["ParticipantCount"], &cnt); err != nil || cnt != 2 {
				t.Fatalf("%s forged 999 must be overwritten with 2, got %d (err=%v)", tc.name, cnt, err)
			}
		}
	})
}

func TestAnalyzeMapV09WaveA_ReviewM1M4_ExplicitMatchAndUpdateOnlySampleStats(t *testing.T) {
	t.Parallel()

	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "wechat", "v09-m1-m4")
		if err != nil {
			t.Fatal(err)
		}

		tablePath := "/collections/WeChat/V09/M1M4Match"
		createBody := fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "Topic", "kind": "text", "primary": true},
				{"name": "Summary", "kind": "text"},
				{"name": "Channel", "kind": "text"},
				{"name": "Participants", "kind": "identity", "config": {"multiple": true}},
				{"name": "Owner", "kind": "identity", "config": {"multiple": false}},
				{"name": "ParticipantCount", "kind": "number", "config": {"format": "integer"}},
				{"name": "message", "kind": "message"}
			]
		}`, tablePath)
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable: %+v %v", res, err)
		}

		t0 := time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)
		const sessID = "grp_m1m4"
		msgs := []model.Message{
			{ChannelID: ch.ID, SessionID: sessID, ID: "m1", Time: t0, SenderID: "u1", SenderName: "Alice", Type: "text", Content: "Existing anchor topic"},
			{ChannelID: ch.ID, SessionID: sessID, ID: "m2", Time: t0.Add(time.Minute), SenderID: "u2", SenderName: "Bob", Type: "text", Content: "New anchor with sender"},
			{ChannelID: ch.ID, SessionID: sessID, ID: "m3", Time: t0.Add(2 * time.Minute), SenderID: "u3", SenderName: "Carol", Type: "text", Content: "Third participant"},
			{ChannelID: ch.ID, SessionID: sessID, ID: "m4", Time: t0.Add(3 * time.Minute), SenderID: "u4", SenderName: "Dave", Type: "text", Content: "Fourth participant"},
			{ChannelID: ch.ID, SessionID: sessID, ID: "m5", Time: t0.Add(4 * time.Minute), SenderID: "", SenderName: "", Type: "text", Content: "System notice no sender"},
		}

		runPass := func(llmFn func(context.Context, llm.Request) (llm.Response, error), match, fields []string) analyze.MapOutput {
			t.Helper()
			svc := analyze.New(
				&stubChannels{ch: ch, sess: model.Session{ID: sessID, ChannelID: ch.ID, Name: "MatchRoom"}, messages: msgs},
				stubModels{}, funcLLM(llmFn), ws, nil, nil,
			)
			out, err := svc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID,
				SessionID: sessID,
				Start:     t0.Add(-time.Minute).Format(time.RFC3339),
				End:       t0.Add(time.Hour).Format(time.RFC3339),
				Prompt:    "Extract topics",
				Table:     tablePath,
				Match:     match,
				Fields:    fields,
				Set: map[string]any{
					"Channel":          "wechat",
					"ParticipantCount": "$row.participantCount",
				},
			})
			if err != nil || len(out.FailedChunks) > 0 {
				t.Fatalf("Map(match=%v fields=%v) failed: err=%v failed=%+v", match, fields, err, out.FailedChunks)
			}
			return out
		}

		readRowsByTopic := func() map[string]map[string]jsontext.Value {
			t.Helper()
			targetJSON, _ := json.Marshal(tablePath)
			page, err := ws.Rows(adminCtx, targetJSON, jsontext.Value(`{"keys":"name","compact":false}`))
			if err != nil {
				t.Fatalf("Rows: %v", err)
			}
			out := make(map[string]map[string]jsontext.Value, len(page.Items))
			for _, it := range page.Items {
				var topic string
				_ = json.Unmarshal(it.Values["Topic"], &topic)
				out[topic] = it.Values
			}
			return out
		}

		runPass(func(_ context.Context, _ llm.Request) (llm.Response, error) {
			raw, _ := json.Marshal(map[string]any{
				"chunkSummary": "Seed row with 4 participants.",
				"items": []map[string]any{{
					"Topic":        "Main Topic",
					"Summary":      "Initial summary",
					"Participants": []string{"Alice", "Bob", "Carol"},
					"Owner":        "Dave",
					"message":      "⟦1⟧",
				}},
			})
			return llm.Response{Status: "completed", Text: string(raw)}, nil
		}, []string{"message"}, nil)

		outMatchFallback := runPass(func(_ context.Context, _ llm.Request) (llm.Response, error) {
			raw, _ := json.Marshal(map[string]any{
				"chunkSummary": "Explicit match update existing + insert two fallback rows.",
				"items": []map[string]any{
					{"Topic": "Main Topic", "Summary": "Match fallback summary", "Participants": []string{}, "Owner": "", "message": "⟦1⟧"},
					{"Topic": "New Sender Fallback", "Summary": "New row 1", "Participants": []string{}, "Owner": "", "message": "⟦2⟧"},
					{"Topic": "New Zero Fallback", "Summary": "New row 0", "Participants": []string{}, "Owner": "", "message": "⟦5⟧"},
				},
			})
			return llm.Response{Status: "completed", Text: string(raw)}, nil
		}, []string{"message"}, nil)

		rows := readRowsByTopic()
		assertRowInt := func(topic string, want int) {
			t.Helper()
			vals, ok := rows[topic]
			if !ok {
				t.Fatalf("missing row %q", topic)
			}
			raw := vals["ParticipantCount"]
			if len(raw) == 0 || raw.Kind() != '0' {
				t.Fatalf("row %q ParticipantCount must be JSON number, got %s", topic, string(raw))
			}
			var got int
			if err := json.Unmarshal(raw, &got); err != nil || got != want {
				t.Fatalf("row %q ParticipantCount = %d (err=%v), want %d", topic, got, err, want)
			}
		}
		assertRowInt("Main Topic", 4)
		assertRowInt("New Sender Fallback", 1)
		assertRowInt("New Zero Fallback", 0)
		var sum1 string
		_ = json.Unmarshal(rows["Main Topic"]["Summary"], &sum1)
		if sum1 != "Match fallback summary" {
			t.Fatalf("expected Summary updated to Match fallback summary, got %q", sum1)
		}
		if stat := outMatchFallback.FieldStats["ParticipantCount"]; stat.Filled != 2 || stat.Total != 3 {
			t.Fatalf("expected FieldStats.ParticipantCount filled=2/total=3 (skipping filtered existing update), got %+v", stat)
		}

		runPass(func(_ context.Context, _ llm.Request) (llm.Response, error) {
			raw, _ := json.Marshal(map[string]any{
				"chunkSummary": "Composite match fallback update.",
				"items": []map[string]any{
					{"Topic": "Main Topic", "Summary": "Composite match summary", "Participants": []string{}, "Owner": "", "message": "⟦1⟧"},
				},
			})
			return llm.Response{Status: "completed", Text: string(raw)}, nil
		}, []string{"message", "Channel"}, nil)
		rows = readRowsByTopic()
		assertRowInt("Main Topic", 4)
		_ = json.Unmarshal(rows["Main Topic"]["Summary"], &sum1)
		if sum1 != "Composite match summary" {
			t.Fatalf("expected Summary updated to Composite match summary, got %q", sum1)
		}

		outUpdateOnly := runPass(func(_ context.Context, _ llm.Request) (llm.Response, error) {
			raw, _ := json.Marshal(map[string]any{
				"chunkSummary": "Update-only with all identity columns requested but empty.",
				"items": []map[string]any{
					{"Topic": "Main Topic", "Summary": "UpdateOnly fallback summary", "Participants": []string{}, "Owner": "", "message": "⟦1⟧"},
				},
			})
			return llm.Response{Status: "completed", Text: string(raw)}, nil
		}, []string{"message"}, []string{"Topic", "Summary", "Participants", "Owner"})

		rows = readRowsByTopic()
		assertRowInt("Main Topic", 4)
		if len(outUpdateOnly.SampleItems) != 1 {
			t.Fatalf("expected 1 sample item, got %d", len(outUpdateOnly.SampleItems))
		}
		if strings.Contains(string(outUpdateOnly.SampleItems[0]), `"ParticipantCount"`) {
			t.Fatalf("update_only sampleItems must not report filtered fallback ParticipantCount: %s", string(outUpdateOnly.SampleItems[0]))
		}
		if stat := outUpdateOnly.FieldStats["ParticipantCount"]; stat.Filled != 0 || stat.Total != 1 {
			t.Fatalf("update_only FieldStats.ParticipantCount must be Filled=0 Total=1, got %+v", stat)
		}

		runPass(func(_ context.Context, _ llm.Request) (llm.Response, error) {
			raw, _ := json.Marshal(map[string]any{
				"chunkSummary": "Explicit single valid participant must still update to 1.",
				"items": []map[string]any{
					{"Topic": "Main Topic", "Summary": "Explicit 1 summary", "Participants": []string{"Alice"}, "Owner": "", "message": "⟦1⟧"},
				},
			})
			return llm.Response{Status: "completed", Text: string(raw)}, nil
		}, []string{"message"}, nil)
		rows = readRowsByTopic()
		assertRowInt("Main Topic", 1)
	})
}

func TestAnalyzeMapV09WaveA_ReviewM2_MultiChunkUnitReduceAnchorDate(t *testing.T) {
	t.Parallel()

	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "wechat", "v09-m2-reduce-date")
		if err != nil {
			t.Fatal(err)
		}

		tablePath := "/collections/WeChat/V09/M2WeekReduceDate"
		createBody := fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "WeekDate", "kind": "date", "config": {"withTime": false}},
				{"name": "AnchorDay", "kind": "date", "config": {"withTime": false}},
				{"name": "Summary", "kind": "text", "primary": true},
				{"name": "Participants", "kind": "identity", "config": {"multiple": true}},
				{"name": "ParticipantCount", "kind": "number", "config": {"format": "integer"}},
				{"name": "Evidence", "kind": "message", "config": {"multiple": true}},
				{"name": "message", "kind": "message"}
			]
		}`, tablePath)
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable: %+v %v", res, err)
		}

		pad := strings.Repeat("weekly retrospective notes and milestone metrics ", 60)
		const sessID = "grp_m2_week"
		msgs := []model.Message{
			{ChannelID: ch.ID, SessionID: sessID, ID: "w1_m1", Time: time.Date(2026, 12, 15, 18, 0, 0, 0, time.UTC), SenderID: "u1", SenderName: "Alice", Type: "text", Content: "W1 chunk1 " + pad},
			{ChannelID: ch.ID, SessionID: sessID, ID: "w1_m2", Time: time.Date(2026, 12, 16, 17, 30, 0, 0, time.UTC), SenderID: "u2", SenderName: "Bob", Type: "text", Content: "W1 chunk2 " + pad},
			{ChannelID: ch.ID, SessionID: sessID, ID: "w2_m1", Time: time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC), SenderID: "u1", SenderName: "Alice", Type: "text", Content: "W2 chunk1 " + pad},
			{ChannelID: ch.ID, SessionID: sessID, ID: "w2_m2", Time: time.Date(2026, 12, 22, 18, 0, 0, 0, time.UTC), SenderID: "u2", SenderName: "Bob", Type: "text", Content: "W2 chunk2 " + pad},
			{ChannelID: ch.ID, SessionID: sessID, ID: "w3_m1", Time: time.Date(2026, 12, 29, 18, 30, 0, 0, time.UTC), SenderID: "u1", SenderName: "Alice", Type: "text", Content: "W3 chunk1 " + pad},
			{ChannelID: ch.ID, SessionID: sessID, ID: "w3_m2", Time: time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC), SenderID: "u2", SenderName: "Bob", Type: "text", Content: "W3 chunk2 " + pad},
		}

		uriW1M2 := uri.FormatMessageURI(string(ch.ID), sessID, "w1_m2")
		uriW2M2 := uri.FormatMessageURI(string(ch.ID), sessID, "w2_m2")
		uriU1 := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "u1")
		uriU2 := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "u2")

		var mu sync.Mutex
		reduceCalls := 0
		llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
			txt := req.Messages[0].Text()
			if strings.Contains(txt, "Reduce and merge the partial chunk extractions") {
				mu.Lock()
				reduceCalls++
				mu.Unlock()
				if strings.Contains(txt, "2026-W51") {
					raw, _ := json.Marshal(map[string]any{
						"chunkSummary": "Week 1 reduced with primary anchor w1_m2.",
						"items": []map[string]any{{
							"Summary":      "W1 Primary",
							"Participants": []string{uriU1, uriU2},
							"message":      uriW1M2,
							"Evidence":     []string{},
						}},
					})
					return llm.Response{Status: "completed", Text: string(raw)}, nil
				}
				if strings.Contains(txt, "2026-W52") {
					raw, _ := json.Marshal(map[string]any{
						"chunkSummary": "Week 2 reduced with auxiliary evidence only.",
						"items": []map[string]any{{
							"Summary":      "W2 AuxOnly",
							"Participants": []string{uriU1, uriU2},
							"message":      "",
							"Evidence":     []string{uriW2M2},
						}},
					})
					return llm.Response{Status: "completed", Text: string(raw)}, nil
				}
				raw, _ := json.Marshal(map[string]any{
					"chunkSummary": "Week 3 reduced with no anchors.",
					"items": []map[string]any{{
						"Summary":      "W3 ChunkFallback",
						"Participants": []string{uriU1, uriU2},
						"message":      "",
						"Evidence":     []string{},
					}},
				})
				return llm.Response{Status: "completed", Text: string(raw)}, nil
			}
			if strings.Contains(txt, "W1 chunk") {
				return llm.Response{Status: "completed", Text: `{"chunkSummary":"W1","items":[{"Summary":"W1","Participants":["Alice","Bob"],"message":"⟦1⟧","Evidence":[]}]}`}, nil
			}
			if strings.Contains(txt, "W2 chunk") {
				return llm.Response{Status: "completed", Text: `{"chunkSummary":"W2","items":[{"Summary":"W2","Participants":["Alice","Bob"],"message":"","Evidence":["⟦1⟧"]}]}`}, nil
			}
			return llm.Response{Status: "completed", Text: `{"chunkSummary":"W3","items":[{"Summary":"W3","Participants":["Alice","Bob"],"message":"","Evidence":[]}]}`}, nil
		})

		svc := analyze.New(
			&stubChannels{ch: ch, sess: model.Session{ID: sessID, ChannelID: ch.ID, Name: "WeekRoom"}, messages: msgs},
			stubModels{}, llmStub, ws, nil, nil,
		)
		svc.SetChunkBudget(550)

		out, err := svc.Map(adminCtx, analyze.MapInput{
			ChannelID: ch.ID,
			SessionID: sessID,
			Start:     "2026-12-14",
			End:       "2026-12-31",
			Grain:     "week",
			Timezone:  "Asia/Shanghai",
			Prompt:    "Weekly summary",
			Table:     tablePath,
			Match:     []string{"WeekDate"},
			Set: map[string]any{
				"WeekDate":         "$bucket.date",
				"AnchorDay":        "$anchor.date",
				"ParticipantCount": "$row.participantCount",
			},
		})
		if err != nil || len(out.FailedChunks) > 0 {
			t.Fatalf("weekly Map failed: err=%v failed=%+v", err, out.FailedChunks)
		}
		if reduceCalls != 3 {
			t.Fatalf("expected 3 multi-chunk unit_reduce calls, got %d", reduceCalls)
		}

		targetJSON, _ := json.Marshal(tablePath)
		page, err := ws.Rows(adminCtx, targetJSON, jsontext.Value(`{"keys":"name","compact":false}`))
		if err != nil || len(page.Items) != 3 {
			t.Fatalf("Rows: len=%d err=%v", len(page.Items), err)
		}
		bySummary := map[string]string{}
		for _, it := range page.Items {
			var summary, anchorDay string
			_ = json.Unmarshal(it.Values["Summary"], &summary)
			if raw, ok := it.Values["AnchorDay"]; ok && raw.Kind() == '"' {
				_ = json.Unmarshal(raw, &anchorDay)
			}
			bySummary[summary] = anchorDay
		}
		if bySummary["W1 Primary"] != "2026-12-17" {
			t.Fatalf("W1 Primary AnchorDay = %q, want 2026-12-17 (2026-12-16T17:30Z in Asia/Shanghai)", bySummary["W1 Primary"])
		}
		if bySummary["W2 AuxOnly"] != "2026-12-23" {
			t.Fatalf("W2 AuxOnly AnchorDay = %q, want 2026-12-23 (2026-12-22T18:00Z in Asia/Shanghai)", bySummary["W2 AuxOnly"])
		}
		if bySummary["W3 ChunkFallback"] != "2026-12-30" {
			t.Fatalf("W3 ChunkFallback AnchorDay = %q, want 2026-12-30 (first chunk 2026-12-29T18:30Z in Asia/Shanghai, not bucket Monday 2026-12-28)", bySummary["W3 ChunkFallback"])
		}
	})
}

func TestAnalyzeMapV09WaveA_ReviewR2_MatchTrailingSpaceAndCheckbox(t *testing.T) {
	t.Parallel()

	t.Run("composite_match_preserves_trailing_space_distinct_row", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			ch, err := store.EnsureChannel(t.Context(), "wechat", "v09-r2-space")
			if err != nil {
				t.Fatal(err)
			}
			tablePath := "/collections/WeChat/V09/R2TrailingSpace"
			createBody := fmt.Sprintf(`{
				"path": %q,
				"fields": [
					{"name": "Topic", "kind": "text", "primary": true},
					{"name": "Summary", "kind": "text"},
					{"name": "Participants", "kind": "identity", "config": {"multiple": true}},
					{"name": "Owner", "kind": "identity", "config": {"multiple": false}},
					{"name": "ParticipantCount", "kind": "number", "config": {"format": "integer"}},
					{"name": "message", "kind": "message"}
				]
			}`, tablePath)
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable: %+v %v", res, err)
			}

			t0 := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
			const sessID = "grp_space"
			msgs := []model.Message{
				{ChannelID: ch.ID, SessionID: sessID, ID: "m1", Time: t0, SenderID: "u1", SenderName: "Alice", Type: "text", Content: "Msg 1"},
				{ChannelID: ch.ID, SessionID: sessID, ID: "m2", Time: t0.Add(time.Minute), SenderID: "u2", SenderName: "Bob", Type: "text", Content: "Msg 2"},
				{ChannelID: ch.ID, SessionID: sessID, ID: "m3", Time: t0.Add(2 * time.Minute), SenderID: "u3", SenderName: "Carol", Type: "text", Content: "Msg 3"},
				{ChannelID: ch.ID, SessionID: sessID, ID: "m4", Time: t0.Add(3 * time.Minute), SenderID: "u4", SenderName: "Dave", Type: "text", Content: "Msg 4"},
			}

			seedSvc := analyze.New(
				&stubChannels{ch: ch, sess: model.Session{ID: sessID, ChannelID: ch.ID, Name: "SpaceRoom"}, messages: msgs},
				stubModels{},
				funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
					raw, _ := json.Marshal(map[string]any{
						"chunkSummary": "Seed existing row.",
						"items": []map[string]any{{
							"Topic":        "Existing",
							"Summary":      "Initial summary",
							"Participants": []string{"Alice", "Bob", "Carol"},
							"Owner":        "Dave",
							"message":      "⟦1⟧",
						}},
					})
					return llm.Response{Status: "completed", Text: string(raw)}, nil
				}),
				ws, nil, nil,
			)
			if out, err := seedSvc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID,
				SessionID: sessID,
				Start:     t0.Add(-time.Minute).Format(time.RFC3339),
				End:       t0.Add(time.Hour).Format(time.RFC3339),
				Prompt:    "Seed",
				Table:     tablePath,
				Match:     []string{"message", "Summary"},
				Set:       map[string]any{"ParticipantCount": "$row.participantCount"},
			}); err != nil || len(out.FailedChunks) > 0 {
				t.Fatalf("seed Map failed: err=%v failed=%+v", err, out.FailedChunks)
			}

			batchSvc := analyze.New(
				&stubChannels{ch: ch, sess: model.Session{ID: sessID, ChannelID: ch.ID, Name: "SpaceRoom"}, messages: msgs},
				stubModels{},
				funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
					raw, _ := json.Marshal(map[string]any{
						"chunkSummary": "Existing plus trailing-space distinct row.",
						"items": []map[string]any{
							{"Topic": "Existing Updated", "Summary": "Initial summary", "Participants": []string{}, "Owner": "", "message": "⟦1⟧"},
							{"Topic": "Trailing Space New", "Summary": "Initial summary ", "Participants": []string{}, "Owner": "", "message": "⟦1⟧"},
						},
					})
					return llm.Response{Status: "completed", Text: string(raw)}, nil
				}),
				ws, nil, nil,
			)
			out, err := batchSvc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID,
				SessionID: sessID,
				Start:     t0.Add(-time.Minute).Format(time.RFC3339),
				End:       t0.Add(time.Hour).Format(time.RFC3339),
				Prompt:    "Update existing and insert trailing-space row",
				Table:     tablePath,
				Match:     []string{"message", "Summary"},
				Set:       map[string]any{"ParticipantCount": "$row.participantCount"},
			})
			if err != nil || len(out.FailedChunks) > 0 {
				t.Fatalf("batch Map failed: err=%v failed=%+v", err, out.FailedChunks)
			}
			if out.InsertedRows == nil || *out.InsertedRows != 1 || out.UpdatedRows == nil || *out.UpdatedRows != 1 {
				t.Fatalf("expected inserted=1 updated=1, got inserted=%+v updated=%+v", out.InsertedRows, out.UpdatedRows)
			}

			targetJSON, _ := json.Marshal(tablePath)
			page, err := ws.Rows(adminCtx, targetJSON, jsontext.Value(`{"keys":"name","compact":false}`))
			if err != nil || len(page.Items) != 2 {
				t.Fatalf("Rows: len=%d err=%v", len(page.Items), err)
			}
			bySummary := map[string]map[string]jsontext.Value{}
			for _, it := range page.Items {
				var sum string
				_ = json.Unmarshal(it.Values["Summary"], &sum)
				bySummary[sum] = it.Values
			}
			assertCount := func(summaryKey string, want int) {
				t.Helper()
				vals, ok := bySummary[summaryKey]
				if !ok {
					t.Fatalf("missing row for Summary=%q", summaryKey)
				}
				raw := vals["ParticipantCount"]
				if len(raw) == 0 || raw.Kind() != '0' {
					t.Fatalf("Summary=%q ParticipantCount must be JSON number, got %s", summaryKey, string(raw))
				}
				var got int
				if err := json.Unmarshal(raw, &got); err != nil || got != want {
					t.Fatalf("Summary=%q ParticipantCount = %d (err=%v), want %d", summaryKey, got, err, want)
				}
			}
			assertCount("Initial summary", 4)
			assertCount("Initial summary ", 1)
		})
	})

	t.Run("single_checkbox_match_insert_and_update_succeeds", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			ch, err := store.EnsureChannel(t.Context(), "wechat", "v09-r2-checkbox")
			if err != nil {
				t.Fatal(err)
			}
			tablePath := "/collections/WeChat/V09/R2CheckboxMatch"
			createBody := fmt.Sprintf(`{
				"path": %q,
				"fields": [
					{"name": "Topic", "kind": "text", "primary": true},
					{"name": "Channel", "kind": "checkbox"},
					{"name": "Participants", "kind": "identity", "config": {"multiple": true}},
					{"name": "ParticipantCount", "kind": "number", "config": {"format": "integer"}},
					{"name": "message", "kind": "message"}
				]
			}`, tablePath)
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable: %+v %v", res, err)
			}

			t0 := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
			const sessID = "grp_cb"
			msgs := []model.Message{
				{ChannelID: ch.ID, SessionID: sessID, ID: "m1", Time: t0, SenderID: "u1", SenderName: "Alice", Type: "text", Content: "Msg 1"},
				{ChannelID: ch.ID, SessionID: sessID, ID: "m2", Time: t0.Add(time.Minute), SenderID: "u2", SenderName: "Bob", Type: "text", Content: "Msg 2"},
				{ChannelID: ch.ID, SessionID: sessID, ID: "m3", Time: t0.Add(2 * time.Minute), SenderID: "u3", SenderName: "Carol", Type: "text", Content: "Msg 3"},
			}

			runCB := func(topic string, participants []string) analyze.MapOutput {
				t.Helper()
				svc := analyze.New(
					&stubChannels{ch: ch, sess: model.Session{ID: sessID, ChannelID: ch.ID, Name: "CBRoom"}, messages: msgs},
					stubModels{},
					funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
						raw, _ := json.Marshal(map[string]any{
							"chunkSummary": "Checkbox match pass.",
							"items": []map[string]any{{
								"Topic":        topic,
								"Participants": participants,
								"message":      "⟦1⟧",
							}},
						})
						return llm.Response{Status: "completed", Text: string(raw)}, nil
					}),
					ws, nil, nil,
				)
				out, err := svc.Map(adminCtx, analyze.MapInput{
					ChannelID: ch.ID,
					SessionID: sessID,
					Start:     t0.Add(-time.Minute).Format(time.RFC3339),
					End:       t0.Add(time.Hour).Format(time.RFC3339),
					Prompt:    "Extract",
					Table:     tablePath,
					Match:     []string{"Channel"},
					Set: map[string]any{
						"Channel":          true,
						"ParticipantCount": "$row.participantCount",
					},
				})
				if err != nil || len(out.FailedChunks) > 0 {
					t.Fatalf("checkbox Map(%s) failed: err=%v failed=%+v", topic, err, out.FailedChunks)
				}
				return out
			}

			readCountAndTopic := func() (int, string) {
				t.Helper()
				targetJSON, _ := json.Marshal(tablePath)
				page, err := ws.Rows(adminCtx, targetJSON, jsontext.Value(`{"keys":"name","compact":false}`))
				if err != nil || len(page.Items) != 1 {
					t.Fatalf("Rows: len=%d err=%v", len(page.Items), err)
				}
				var cnt int
				var topic string
				if err := json.Unmarshal(page.Items[0].Values["ParticipantCount"], &cnt); err != nil {
					t.Fatalf("unmarshal ParticipantCount: %v", err)
				}
				_ = json.Unmarshal(page.Items[0].Values["Topic"], &topic)
				return cnt, topic
			}

			out1 := runCB("First Checkbox Row", []string{})
			if out1.InsertedRows == nil || *out1.InsertedRows != 1 {
				t.Fatalf("expected inserted=1 on first checkbox match, got %+v", out1.InsertedRows)
			}
			if cnt, _ := readCountAndTopic(); cnt != 1 {
				t.Fatalf("first checkbox insert fallback count = %d, want 1", cnt)
			}

			runCB("Explicit Three", []string{"Alice", "Bob", "Carol"})
			if cnt, _ := readCountAndTopic(); cnt != 3 {
				t.Fatalf("explicit checkbox update count = %d, want 3", cnt)
			}

			runCB("Fallback Preserves Three", []string{})
			cnt, topic := readCountAndTopic()
			if topic != "Fallback Preserves Three" || cnt != 3 {
				t.Fatalf("fallback checkbox update got topic=%q count=%d, want topic=Fallback Preserves Three count=3", topic, cnt)
			}
		})
	})
}
