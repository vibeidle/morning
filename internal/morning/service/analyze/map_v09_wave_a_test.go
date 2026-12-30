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
			gotCount := map[string]int{}
			for _, it := range page.Items {
				var topic string
				var cnt int
				_ = json.Unmarshal(it.Values["Topic"], &topic)
				_ = json.Unmarshal(it.Values["ParticipantCount"], &cnt)
				gotCount[topic] = cnt
			}
			if gotCount["Coffee Beans"] != 3 {
				t.Fatalf("expected deduplicated count across Participants+Owner == 3, got %d", gotCount["Coffee Beans"])
			}
			if gotCount["Fallback Sender"] != 1 {
				t.Fatalf("expected anchorSenderURI fallback count == 1, got %d", gotCount["Fallback Sender"])
			}
			if gotCount["Fallback Zero"] != 0 {
				t.Fatalf("expected empty sender fallback count == 0, got %d", gotCount["Fallback Zero"])
			}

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
