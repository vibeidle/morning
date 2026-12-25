package analyze_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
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

func TestAnalyzeMapGrainDayWeekMonthIncrementalExpansionAndDeterministicSet(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "discord", "analyze-grain-test")
		if err != nil {
			t.Fatal(err)
		}
		loc, err := time.LoadLocation("Asia/Shanghai")
		if err != nil {
			t.Fatal(err)
		}

		tablePath := "/collections/Discord/DailyGroup/Daily Stats"
		createBody := fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "Session", "kind": "session"},
				{"name": "Group", "kind": "identity"},
				{"name": "Date", "kind": "date", "config": {"withTime": false}},
				{"name": "BucketStart", "kind": "date", "config": {"withTime": true}},
				{"name": "Messages", "kind": "number", "config": {"format": "integer"}},
				{"name": "ActiveSenders", "kind": "number", "config": {"format": "integer"}},
				{"name": "TopSender", "kind": "identity"},
				{"name": "Mood", "kind": "select", "description": "Overall mood of the day", "config": {"options": [{"name": "Positive"}, {"name": "Neutral"}, {"name": "Other"}]}},
				{"name": "Summary", "kind": "text", "description": "One-paragraph recap"}
			]
		}`, tablePath)
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable: %+v %v", res, err)
		}

		dec1 := time.Date(2026, 12, 1, 9, 0, 0, 0, loc)
		dec3 := time.Date(2026, 12, 3, 10, 0, 0, 0, loc)
		msgs := []model.Message{
			{ChannelID: ch.ID, SessionID: "grp_daily", ID: "d1_1", Time: dec1, SenderID: "u_alice", SenderName: "Alice", Type: "text", Content: "Morning check-in"},
			{ChannelID: ch.ID, SessionID: "grp_daily", ID: "d1_2", Time: dec1.Add(time.Hour), SenderID: "u_bob", SenderName: "Bob", Type: "text", Content: "All clear today"},
			{ChannelID: ch.ID, SessionID: "grp_daily", ID: "d3_sys", Time: dec3, SenderID: "u_sys", Type: "system", Content: "Bob changed group name"},
			{ChannelID: ch.ID, SessionID: "grp_daily", ID: "d3_1", Time: dec3.Add(time.Minute), SenderID: "u_bob", SenderName: "Bob", Type: "text", Content: "Shipping v0.6"},
			{ChannelID: ch.ID, SessionID: "grp_daily", ID: "d3_2", Time: dec3.Add(2 * time.Minute), SenderID: "u_alice", SenderName: "Alice", Type: "text", Content: "Looks great"},
			{ChannelID: ch.ID, SessionID: "grp_daily", ID: "d3_3", Time: dec3.Add(4 * time.Hour), SenderID: "u_bob", SenderName: "Bob", Type: "text", Content: "Deploy complete"},
		}

		var seenSchemas []string
		var seenTranscripts []string
		var mu sync.Mutex
		llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
			mu.Lock()
			seenSchemas = append(seenSchemas, string(req.OutputSchema))
			seenTranscripts = append(seenTranscripts, req.Messages[0].Parts[0].Text)
			mu.Unlock()
			text := `{"items":[{"Summary":"Productive period"}],"chunkSummary":"Productive discussion with clear outcomes and active participation across members."}`
			if strings.Contains(string(req.OutputSchema), `"Mood"`) {
				text = `{"items":[{"Mood":"Positive","Summary":"Productive day"}],"chunkSummary":"Productive discussion with clear outcomes and active participation across members."}`
			}
			return llm.Response{
				Status: "completed",
				Text:   text,
			}, nil
		})

		stubCh := &stubChannels{
			ch:       ch,
			sess:     model.Session{ID: "grp_daily", ChannelID: ch.ID, Name: "DailyGroup", GroupID: "grp_daily"},
			messages: msgs,
		}
		svc := analyze.New(stubCh, stubModels{}, llmStub, ws, nil, nil)

		setMap := map[string]any{
			"Session":       "$session.uri",
			"Group":         "$session.identityURI",
			"Date":          "$bucket.date",
			"BucketStart":   "$bucket.start",
			"Messages":      "$unit.messageCount",
			"ActiveSenders": "$unit.activeSenderCount",
			"TopSender":     "$unit.topSender",
		}

		out, err := svc.Map(adminCtx, analyze.MapInput{
			ChannelID: ch.ID,
			SessionID: "grp_daily",
			Start:     "2026-12-01",
			End:       "2026-12-03",
			Grain:     "day",
			Timezone:  "Asia/Shanghai",
			Prompt:    "Summarize daily mood",
			Table:     tablePath,
			Set:       setMap,
			Match:     []string{"Session", "Date"},
		})
		if err != nil {
			t.Fatalf("day grain Map failed: %v", err)
		}
		if out.InsertedRows == nil || *out.InsertedRows != 2 {
			t.Fatalf("expected 2 inserted rows (Dec 1 & Dec 3, empty Dec 2 skipped), got %+v", out)
		}

		for _, sch := range seenSchemas {
			for _, stripped := range []string{`"Session"`, `"Group"`, `"Date"`, `"BucketStart"`, `"Messages"`, `"ActiveSenders"`, `"TopSender"`} {
				if strings.Contains(sch, stripped) {
					t.Errorf("set column %s must be stripped from LLM output schema: %s", stripped, sch)
				}
			}
			if !strings.Contains(sch, "Overall mood of the day") || !strings.Contains(sch, `"One-paragraph recap"`) {
				t.Errorf("field descriptions missing from LLM schema: %s", sch)
			}
		}
		hasUnitStatsHeader := false
		for _, tr := range seenTranscripts {
			if strings.Contains(tr, "unit_stats: messages=3 active_senders=2 top_sender=Bob(2)") {
				hasUnitStatsHeader = true
			}
		}
		if !hasUnitStatsHeader {
			t.Fatalf("expected unit_stats header in transcript, got: %v", seenTranscripts)
		}

		targetJSON, _ := json.Marshal(tablePath)
		page, err := ws.Rows(adminCtx, targetJSON, jsontext.Value(`{"keys":"name"}`))
		if err != nil || len(page.Items) != 2 {
			t.Fatalf("query rows: len=%d err=%v", len(page.Items), err)
		}
		byDate := map[string]map[string]jsontext.Value{}
		for _, item := range page.Items {
			var d string
			_ = json.Unmarshal(item.Values["Date"], &d)
			byDate[d] = item.Values
		}
		aliceURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "u_alice")
		bobURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "u_bob")
		groupURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindGroup, "grp_daily")

		checkDay := func(date string, wantMsgs, wantSenders int, wantTop string) {
			t.Helper()
			row, ok := byDate[date]
			if !ok {
				t.Fatalf("missing row for date %s", date)
			}
			var msgCnt, sndCnt int
			var top, grp string
			_ = json.Unmarshal(row["Messages"], &msgCnt)
			_ = json.Unmarshal(row["ActiveSenders"], &sndCnt)
			_ = json.Unmarshal(row["TopSender"], &top)
			_ = json.Unmarshal(row["Group"], &grp)
			if msgCnt != wantMsgs || sndCnt != wantSenders || top != wantTop || grp != groupURI {
				t.Fatalf("day %s: got msgs=%d senders=%d top=%q group=%q; want msgs=%d senders=%d top=%q group=%q",
					date, msgCnt, sndCnt, top, grp, wantMsgs, wantSenders, wantTop, groupURI)
			}
		}
		checkDay("2026-12-01", 2, 2, aliceURI)
		checkDay("2026-12-03", 3, 2, bobURI)

		incOut, err := svc.Map(adminCtx, analyze.MapInput{
			ChannelID: ch.ID,
			SessionID: "grp_daily",
			Start:     dec3.Add(4 * time.Hour).Format(time.RFC3339),
			End:       dec3.Add(4*time.Hour + 5*time.Minute).Format(time.RFC3339),
			Grain:     "day",
			Timezone:  "Asia/Shanghai",
			Prompt:    "Recompute daily mood",
			Table:     tablePath,
			Set:       setMap,
			Match:     []string{"Session", "Date"},
		})
		if err != nil {
			t.Fatalf("incremental day Map failed: %v", err)
		}
		if incOut.UpdatedRows == nil || *incOut.UpdatedRows != 1 || incOut.InsertedRows == nil || *incOut.InsertedRows != 0 {
			t.Fatalf("expected 1 updated row and 0 inserted rows on incremental day recompute, got ins=%v upd=%v", incOut.InsertedRows, incOut.UpdatedRows)
		}
		pageAfter, err := ws.Rows(adminCtx, targetJSON, jsontext.Value(`{"keys":"name"}`))
		if err != nil || len(pageAfter.Items) != 2 {
			t.Fatalf("expected still 2 rows after incremental upsert, got %d (%v)", len(pageAfter.Items), err)
		}
		for _, item := range pageAfter.Items {
			var d string
			var msgCnt int
			_ = json.Unmarshal(item.Values["Date"], &d)
			_ = json.Unmarshal(item.Values["Messages"], &msgCnt)
			if d == "2026-12-03" && msgCnt != 3 {
				t.Fatalf("incremental day recompute clobbered full-day count: got %d, want 3", msgCnt)
			}
		}

		weekTable := "/collections/Discord/DailyGroup/Weekly Stats"
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "Session", "kind": "session"},
				{"name": "Week", "kind": "date", "config": {"withTime": false}},
				{"name": "Messages", "kind": "number", "config": {"format": "integer"}},
				{"name": "Summary", "kind": "text"}
			]
		}`, weekTable)), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable weekly: %+v %v", res, err)
		}
		weekOut, err := svc.Map(adminCtx, analyze.MapInput{
			ChannelID: ch.ID,
			SessionID: "grp_daily",
			Start:     "2026-12-03",
			End:       "2026-12-03",
			Grain:     "week",
			Timezone:  "Asia/Shanghai",
			Prompt:    "Weekly recap",
			Table:     weekTable,
			Set:       map[string]any{"Session": "$session.uri", "Week": "$bucket.date", "Messages": "$unit.messageCount"},
			Match:     []string{"Session", "Week"},
		})
		if err != nil || weekOut.InsertedRows == nil || *weekOut.InsertedRows != 1 {
			t.Fatalf("weekly Map failed: %+v %v", weekOut, err)
		}
		weekTarget, _ := json.Marshal(weekTable)
		weekRows, err := ws.Rows(adminCtx, weekTarget, jsontext.Value(`{"keys":"name"}`))
		if err != nil || len(weekRows.Items) != 1 {
			t.Fatalf("weekly rows: %+v %v", weekRows, err)
		}
		var weekDate string
		var weekMsgs int
		_ = json.Unmarshal(weekRows.Items[0].Values["Week"], &weekDate)
		_ = json.Unmarshal(weekRows.Items[0].Values["Messages"], &weekMsgs)
		if weekDate != "2026-11-30" || weekMsgs != 5 {
			t.Fatalf("weekly bucket = date:%q msgs:%d, want 2026-11-30 & 5", weekDate, weekMsgs)
		}
	})
}

func TestAnalyzeMapGrainSessionExistingRowInjectionAndMultiChunkUnitReduce(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "discord", "analyze-crm")
		if err != nil {
			t.Fatal(err)
		}
		tablePath := "/collections/CRM/Customers"
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "Customer Group", "kind": "identity"},
				{"name": "Session", "kind": "session"},
				{"name": "Stage", "kind": "select", "config": {"options": [{"name": "Discovery"}, {"name": "Negotiation"}, {"name": "Other"}]}},
				{"name": "Needs", "kind": "text"}
			]
		}`, tablePath)), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable CRM: %+v %v", res, err)
		}

		groupURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindGroup, "grp_acme")
		sessURI := uri.FormatSessionURI(string(ch.ID), "grp_acme")
		targetJSON, _ := json.Marshal(tablePath)

		seedRes, err := ws.Insert(adminCtx, targetJSON, jsontext.Value(fmt.Sprintf(`{
			"rows": [{"Customer Group": %q, "Session": %q, "Stage": "Discovery", "Needs": "Needs SSO support"}]
		}`, groupURI, sessURI)), "")
		if err != nil || seedRes.Status != "committed" {
			t.Fatalf("seed CRM row: %+v %v", seedRes, err)
		}
		seedRowID := seedRes.Items[0].RowID

		t0 := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
		msgs := []model.Message{
			{ChannelID: ch.ID, SessionID: "grp_acme", ID: "c1", Time: t0, SenderID: "u_c1", SenderName: "ClientA", Type: "text", Content: "Following up on pricing " + strings.Repeat("word ", 40)},
			{ChannelID: ch.ID, SessionID: "grp_acme", ID: "c2", Time: t0.Add(time.Hour), SenderID: "u_sales", SenderName: "SalesB", Type: "text", Content: "Sending enterprise quote " + strings.Repeat("quote ", 40)},
		}

		var sawOpenRecords, sawReduce atomic.Bool
		llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
			txt := req.Messages[0].Parts[0].Text
			if strings.Contains(txt, "open_records") && strings.Contains(txt, "Needs SSO support") {
				sawOpenRecords.Store(true)
			}
			if strings.Contains(txt, "Reduce and merge") {
				sawReduce.Store(true)
				return llm.Response{
					Status: "completed",
					Text:   `{"items":[{"Stage":"Negotiation","Needs":"SSO + Enterprise quote"},{"Stage":"Discovery","Needs":"extra ignored"}],"chunkSummary":"Merged Acme presales profile into Negotiation stage with SSO and enterprise pricing quote."}`,
				}, nil
			}
			return llm.Response{
				Status: "completed",
				Text:   `{"items":[{"Stage":"Negotiation","Needs":"Enterprise pricing"}],"chunkSummary":"Client followed up on pricing and received enterprise quote from sales team."}`,
			}, nil
		})

		svc := analyze.New(
			&stubChannels{ch: ch, sess: model.Session{ID: "grp_acme", ChannelID: ch.ID, Name: "Acme Presales", GroupID: "grp_acme"}, messages: msgs},
			stubModels{}, llmStub, ws, nil, nil,
		)
		svc.SetChunkBudget(55)

		out, err := svc.Map(adminCtx, analyze.MapInput{
			ChannelID: ch.ID,
			SessionID: "grp_acme",
			Start:     t0.Add(-time.Minute).Format(time.RFC3339),
			End:       t0.Add(2 * time.Hour).Format(time.RFC3339),
			Grain:     "session",
			Prompt:    "Maintain customer CRM profile",
			Table:     tablePath,
			Set:       map[string]any{"Customer Group": "$session.identityURI", "Session": "$session.uri"},
			Match:     []string{"Customer Group"},
		})
		if err != nil {
			t.Fatalf("session grain Map failed: %v", err)
		}
		if !sawOpenRecords.Load() {
			t.Fatalf("expected existing CRM row to be injected into transcript open_records")
		}
		if !sawReduce.Load() {
			t.Fatalf("expected multi-chunk session bucket to run leaf unit_reduce step")
		}
		if out.UpdatedRows == nil || *out.UpdatedRows != 1 || out.InsertedRows == nil || *out.InsertedRows != 0 {
			t.Fatalf("expected 1 updated row (in-place CRM update), got ins=%v upd=%v", out.InsertedRows, out.UpdatedRows)
		}
		rows, err := ws.Rows(adminCtx, targetJSON, jsontext.Value(`{"keys":"name"}`))
		if err != nil || len(rows.Items) != 1 || rows.Items[0].RowID != seedRowID {
			t.Fatalf("expected single updated row %s, got %+v %v", seedRowID, rows.Items, err)
		}
		var needs string
		_ = json.Unmarshal(rows.Items[0].Values["Needs"], &needs)
		if needs != "SSO + Enterprise quote" {
			t.Fatalf("merged Needs = %q, want %q", needs, "SSO + Enterprise quote")
		}
	})
}

func TestAnalyzeMapClosedSelectNormalizationAndSlimOutput(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "discord", "analyze-select-norm")
		if err != nil {
			t.Fatal(err)
		}

		tablePath := "/collections/Discord/Casual/Topics"
		createBody := fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "Title", "kind": "text", "description": "Short topic title", "primary": true},
				{"name": "Category", "kind": "select", "description": "Topic category", "config": {"options": [{"name": "Tech"}, {"name": "Life"}, {"name": "其他"}]}},
				{"name": "StrictTag", "kind": "select", "description": "Closed select without Other", "config": {"options": [{"name": "Alpha"}, {"name": "Beta"}]}},
				{"name": "Participants", "kind": "identity", "config": {"multiple": true}},
				{"name": "message", "kind": "message"}
			],
			"initialView": {"hidden": ["message"]}
		}`, tablePath)
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable: %+v %v", res, err)
		}

		t0 := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
		msgs := []model.Message{
			{ChannelID: ch.ID, SessionID: "grp_c", ID: "m1", Time: t0, SenderID: "u_alice", SenderName: "Alice", Type: "text", Content: "Talking about hobbies and tech"},
		}
		var capturedSchema string
		var capturedInstructions string
		llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
			if capturedSchema == "" {
				capturedSchema = string(req.OutputSchema)
				capturedInstructions = req.Instructions
			}
			items := make([]map[string]any, 0, 8)
			items = append(items,
				map[string]any{"Title": strings.Repeat("LongText ", 30), "Category": "  tech  ", "StrictTag": "BogusTag", "Participants": []string{"Alice"}, "message": "#1"},
				map[string]any{"Title": "Fallback to other", "Category": "BrandNewUnknown", "StrictTag": "beta", "Participants": []string{"Alice"}, "message": ""},
			)
			for i := 3; i <= 8; i++ {
				items = append(items, map[string]any{"Title": fmt.Sprintf("Item %d", i), "Category": "Life", "StrictTag": "Alpha"})
			}
			raw, _ := json.Marshal(map[string]any{
				"items":        items,
				"chunkSummary": "Members chatted about tech and daily life across 8 distinct items with varied preferences.",
			})
			return llm.Response{Status: "completed", Text: string(raw)}, nil
		})

		svc := analyze.New(
			&stubChannels{ch: ch, sess: model.Session{ID: "grp_c", ChannelID: ch.ID, Name: "Casual"}, messages: msgs},
			stubModels{}, llmStub, ws, nil, nil,
		)
		out, err := svc.Map(adminCtx, analyze.MapInput{
			ChannelID: ch.ID,
			SessionID: "grp_c",
			Start:     t0.Add(-time.Minute).Format(time.RFC3339),
			End:       t0.Add(time.Hour).Format(time.RFC3339),
			Prompt:    "Extract casual chat topics",
			Table:     tablePath,
		})
		if err != nil {
			t.Fatalf("Map must NOT abort on unknown closed select option: %v", err)
		}
		if strings.Contains(capturedSchema, `"enum":[`) {
			t.Fatalf("v0.6.2 Stage A schema must not hard-constrain select enum, got: %s", capturedSchema)
		}
		if !strings.Contains(capturedSchema, "Prefer existing options when fitting: [Tech, Life, 其他]") {
			t.Fatalf("expected existing select options injected into schema description, got: %s", capturedSchema)
		}
		if !strings.Contains(capturedInstructions, `"Category": [Tech, Life, 其他]`) {
			t.Fatalf("expected existing select options injected into chunk instructions, got: %s", capturedInstructions)
		}
		if out.InsertedRows == nil || *out.InsertedRows != 8 {
			t.Fatalf("expected all 8 rows inserted without unknown_option abort, got %v", out.InsertedRows)
		}
		if out.TotalRows == nil || *out.TotalRows != 8 || !out.SampleTruncated || out.SampleHint != "Use table.query for full rows" {
			t.Fatalf("expected slim truncated output metadata, got total=%v truncated=%v hint=%q", out.TotalRows, out.SampleTruncated, out.SampleHint)
		}
		if len(out.SampleItems) != 5 {
			t.Fatalf("expected strictly 5 sampleItems, got %d", len(out.SampleItems))
		}
		// Verify sample item 0 has truncated string <= 120 runes and compact message marker "msg:m1".
		var sample0 map[string]any
		_ = json.Unmarshal(out.SampleItems[0], &sample0)
		if titleRunes := len([]rune(sample0["Title"].(string))); titleRunes > 120 {
			t.Fatalf("sample Title not truncated <= 120 runes: %d", titleRunes)
		}
		if sample0["message"] != "msg:m1" {
			t.Fatalf("sample message not compacted to msg:m1: %v", sample0["message"])
		}
		if st := out.FieldStats["StrictTag"]; st.Unmatched != 1 || st.Filled != 7 {
			t.Fatalf("expected StrictTag unmatched=1 filled=7, got %+v", st)
		}
		if st := out.FieldStats["Category"]; st.Options["Tech"] != 1 || st.Options["其他"] != 1 || st.Options["Life"] != 6 {
			t.Fatalf("unexpected Category option histogram: %+v", st)
		}
	})
}

func TestAnalyzeMapClean3xRetryHalfSplitExactMsgIDAndRunFactsGaps(t *testing.T) {
	t.Parallel()
	chID := base.NewChannelID()
	t0 := time.Date(2026, 12, 8, 12, 0, 0, 123456000, time.UTC)
	msgs := []model.Message{
		{ChannelID: chID, SessionID: "s_retry", ID: "m1", Time: t0, SenderID: "u1", SenderName: "Alice", Type: "text", Content: "Msg one"},
		{ChannelID: chID, SessionID: "s_retry", ID: "m2", Time: t0.Add(time.Minute), SenderID: "u2", SenderName: "Bob", Type: "text", Content: "Msg two"},
		{ChannelID: chID, SessionID: "s_retry", ID: "m3", Time: t0.Add(2 * time.Minute), SenderID: "u1", SenderName: "Alice", Type: "text", Content: "Msg three"},
		{ChannelID: chID, SessionID: "s_retry", ID: "m4", Time: t0.Add(3 * time.Minute), SenderID: "u2", SenderName: "Bob", Type: "text", Content: "Msg four"},
	}

	t.Run("clean_3x_retry_preserves_cache_and_recovers", func(t *testing.T) {
		var calls atomic.Int32
		var firstInstructions, firstUser string
		llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
			n := calls.Add(1)
			for _, m := range req.Messages {
				if m.Role == llm.RoleAssistant {
					t.Errorf("attempt %d must NEVER include RoleAssistant message", n)
				}
			}
			if n == 1 {
				firstInstructions = req.Instructions
				firstUser = req.Messages[0].Parts[0].Text
				return llm.Response{}, llm.ErrTransient.New("temporary 503")
			}
			if req.Instructions != firstInstructions {
				t.Errorf("attempt %d mutated Instructions (breaks prompt cache)", n)
			}
			if req.Messages[0].Parts[0].Text != firstUser {
				t.Errorf("attempt %d mutated base UserMessage (breaks prompt cache)", n)
			}
			if n == 2 {
				return llm.Response{}, llm.ErrStructuredOutputStalled.New("whitespace stall")
			}
			if len(req.Messages) != 2 {
				t.Errorf("expected 2 UserMessages on schema retry, got %d", len(req.Messages))
			}
			return llm.Response{
				Status: "completed",
				Text:   `{"items":[{"title":"Recovered","content":"All 4 messages"}],"chunkSummary":"Recovered cleanly on attempt 3 with preserved prompt prefix cache."}`,
			}, nil
		})
		svc := analyze.New(&stubChannels{ch: model.Channel{ID: chID, Name: "Slack"}, sess: model.Session{ID: "s_retry", ChannelID: chID}, messages: msgs}, stubModels{}, llmStub, nil, nil, nil)
		svc.SetRetryBackoffs(time.Millisecond, 2*time.Millisecond)
		out, err := svc.Map(t.Context(), analyze.MapInput{
			ChannelID: chID, SessionID: "s_retry",
			Start: t0.Add(-time.Second).Format(time.RFC3339Nano), End: t0.Add(time.Hour).Format(time.RFC3339Nano),
			Prompt: "Extract",
		})
		if err != nil {
			t.Fatalf("Map failed: %v", err)
		}
		if calls.Load() != 3 || out.Stats.SucceededChunks != 1 || len(out.FailedChunks) != 0 {
			t.Fatalf("expected recovery on attempt 3, got calls=%d stats=%+v", calls.Load(), out.Stats)
		}
		if !strings.Contains(out.Chunks[0].Start, ".123456Z") {
			t.Fatalf("expected RFC3339Nano Start timestamp, got %q", out.Chunks[0].Start)
		}
	})

	t.Run("half_split_partial_recovery_gaps_and_exact_msgid_retry", func(t *testing.T) {
		collector := model.NewRunCollector()
		ctx := model.WithRunCollector(t.Context(), collector)

		llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
			txt := req.Messages[0].Parts[0].Text
			hasM1 := strings.Contains(txt, "Msg one")
			hasM4 := strings.Contains(txt, "Msg four")
			if hasM1 && hasM4 {
				return llm.Response{}, llm.ErrOutputSchema.New("schema fail on full chunk")
			}
			if hasM1 && !hasM4 {
				return llm.Response{
					Status: "completed",
					Text:   `{"items":[{"title":"Left half","content":"m1-m2"}],"chunkSummary":"Extracted left half m1-m2 cleanly after split."}`,
				}, nil
			}
			return llm.Response{}, llm.ErrOutputSchema.New("right half still fails")
		})
		svc := analyze.New(&stubChannels{ch: model.Channel{ID: chID, Name: "Slack"}, sess: model.Session{ID: "s_retry", ChannelID: chID}, messages: msgs}, stubModels{}, llmStub, nil, nil, nil)
		svc.SetRetryBackoffs(time.Millisecond, time.Millisecond)

		out, err := svc.Map(ctx, analyze.MapInput{
			ChannelID: chID, SessionID: "s_retry",
			Start: t0.Add(-time.Second).Format(time.RFC3339Nano), End: t0.Add(time.Hour).Format(time.RFC3339Nano),
			Prompt: "Extract",
		})
		if err != nil {
			t.Fatalf("Map failed: %v", err)
		}
		if len(out.Items) != 1 || len(out.FailedChunks) != 1 {
			t.Fatalf("expected 1 item from left half + 1 failed right half, got items=%d failed=%+v", len(out.Items), out.FailedChunks)
		}
		gap := out.FailedChunks[0]
		if gap.StartMsgID != "m3" || gap.EndMsgID != "m4" {
			t.Fatalf("expected failed right half m3..m4, got %+v", gap)
		}
		facts := collector.Facts()
		if len(facts.Gaps) != 1 || facts.Gaps[0].StartMsgID != "m3" || facts.Gaps[0].EndMsgID != "m4" {
			t.Fatalf("expected RunFacts.Gaps to record m3..m4, got %+v", facts.Gaps)
		}

		// Re-run ONLY the exact gap slice using StartMsgID..EndMsgID.
		var retryTranscript string
		retrySvc := analyze.New(
			&stubChannels{ch: model.Channel{ID: chID, Name: "Slack"}, sess: model.Session{ID: "s_retry", ChannelID: chID}, messages: msgs},
			stubModels{},
			funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				retryTranscript = req.Messages[0].Parts[0].Text
				return llm.Response{
					Status: "completed",
					Text:   `{"items":[{"title":"Right half","content":"m3-m4"}],"chunkSummary":"Recovered m3-m4 exact slice."}`,
				}, nil
			}),
			nil, nil, nil,
		)
		retryOut, err := retrySvc.Map(t.Context(), analyze.MapInput{
			ChannelID: chID, SessionID: "s_retry",
			Start: gap.Start, End: gap.End,
			StartMsgID: gap.StartMsgID, EndMsgID: gap.EndMsgID,
			Prompt: "Extract gap",
		})
		if err != nil {
			t.Fatalf("gap retry Map failed: %v", err)
		}
		if retryOut.Stats.FilteredMessages != 2 || strings.Contains(retryTranscript, "Msg one") || !strings.Contains(retryTranscript, "Msg three") || !strings.Contains(retryTranscript, "Msg four") {
			t.Fatalf("expected exact [m3..m4] slice (2 msgs), got filtered=%d transcript=%s", retryOut.Stats.FilteredMessages, retryTranscript)
		}
	})

	t.Run("half_split_both_halves_fail_records_both_exact_subchunk_gaps", func(t *testing.T) {
		collector := model.NewRunCollector()
		ctx := model.WithRunCollector(t.Context(), collector)

		llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
			txt := req.Messages[0].Parts[0].Text
			hasM1 := strings.Contains(txt, "Msg one")
			hasM4 := strings.Contains(txt, "Msg four")
			if hasM1 && hasM4 {
				return llm.Response{}, llm.ErrOutputSchema.New("schema fail on full chunk")
			}
			if hasM1 && !hasM4 {
				return llm.Response{}, llm.ErrOutputSchema.New("left half schema failure")
			}
			return llm.Response{}, llm.ErrOutputSchema.New("right half schema failure")
		})
		svc := analyze.New(&stubChannels{ch: model.Channel{ID: chID, Name: "Slack"}, sess: model.Session{ID: "s_retry", ChannelID: chID}, messages: msgs}, stubModels{}, llmStub, nil, nil, nil)
		svc.SetRetryBackoffs(time.Millisecond, time.Millisecond)

		out, err := svc.Map(ctx, analyze.MapInput{
			ChannelID: chID, SessionID: "s_retry",
			Start: t0.Add(-time.Second).Format(time.RFC3339Nano), End: t0.Add(time.Hour).Format(time.RFC3339Nano),
			Prompt: "Extract",
		})
		if err != nil {
			t.Fatalf("Map failed: %v", err)
		}
		if len(out.Items) != 0 || out.Stats.SucceededChunks != 0 || out.Stats.FailedChunks != 2 || len(out.FailedChunks) != 2 {
			t.Fatalf("expected 0 items, 0 succeeded, 2 exact sub-chunk failures, got items=%d stats=%+v failed=%+v", len(out.Items), out.Stats, out.FailedChunks)
		}
		if len(out.Chunks) != 1 || out.Chunks[0].Status != "failed" {
			t.Fatalf("expected parent chunk summary status failed, got %+v", out.Chunks)
		}
		wantLeftStart := msgs[0].Time.UTC().Format(time.RFC3339Nano)
		wantLeftEnd := msgs[1].Time.UTC().Format(time.RFC3339Nano)
		wantRightStart := msgs[2].Time.UTC().Format(time.RFC3339Nano)
		wantRightEnd := msgs[3].Time.UTC().Format(time.RFC3339Nano)
		fcL, fcR := out.FailedChunks[0], out.FailedChunks[1]
		if fcL.StartMsgID != "m1" || fcL.EndMsgID != "m2" || fcL.Start != wantLeftStart || fcL.End != wantLeftEnd || !strings.Contains(fcL.Error, "left half schema failure") {
			t.Fatalf("unexpected left failed sub-chunk: %+v", fcL)
		}
		if fcR.StartMsgID != "m3" || fcR.EndMsgID != "m4" || fcR.Start != wantRightStart || fcR.End != wantRightEnd || !strings.Contains(fcR.Error, "right half schema failure") {
			t.Fatalf("unexpected right failed sub-chunk: %+v", fcR)
		}
		gaps := collector.Facts().Gaps
		if len(gaps) != 2 || gaps[0].StartMsgID != "m1" || gaps[0].EndMsgID != "m2" || !strings.Contains(gaps[0].Error, "left half schema failure") || gaps[1].StartMsgID != "m3" || gaps[1].EndMsgID != "m4" || !strings.Contains(gaps[1].Error, "right half schema failure") {
			t.Fatalf("unexpected RunFacts.Gaps for both-halves-failed free map: %+v", gaps)
		}
	})
}

func TestAnalyzeMapWorkUnitBudgetCapAndIncrementalWithoutCancelCommit(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "discord", "analyze-budget-cancel")
		if err != nil {
			t.Fatal(err)
		}

		t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
		manyMsgs := make([]model.Message, 210)
		for i := range manyMsgs {
			manyMsgs[i] = model.Message{
				ChannelID: ch.ID, SessionID: "grp_big", ID: fmt.Sprintf("b_%03d", i),
				Time: t0.Add(time.Duration(i) * time.Hour), SenderID: "u1", Type: "text",
				Content: strings.Repeat("longmessage ", 15),
			}
		}
		var llmCalls atomic.Int32
		budgetSvc := analyze.New(
			&stubChannels{ch: ch, sess: model.Session{ID: "grp_big", ChannelID: ch.ID}, messages: manyMsgs},
			stubModels{},
			funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
				llmCalls.Add(1)
				return llm.Response{Status: "completed", Text: `{"items":[],"chunkSummary":"ok"}`}, nil
			}),
			nil, nil, nil,
		)
		budgetSvc.SetChunkBudget(20)
		_, err = budgetSvc.Map(adminCtx, analyze.MapInput{
			ChannelID: ch.ID, SessionID: "grp_big",
			Start: t0.Add(-time.Minute).Format(time.RFC3339), End: t0.Add(300 * time.Hour).Format(time.RFC3339),
			Prompt: "Extract",
		})
		if err == nil || !strings.Contains(err.Error(), "200") {
			t.Fatalf("expected work budget > 200 rejection, got err=%v", err)
		}
		if llmCalls.Load() != 0 {
			t.Fatalf("budget cap must reject BEFORE calling LLM, got %d LLM calls", llmCalls.Load())
		}

		tablePath := "/collections/Discord/CancelTest/Daily"
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "Session", "kind": "session"},
				{"name": "Date", "kind": "date", "config": {"withTime": false}},
				{"name": "Summary", "kind": "text"}
			]
		}`, tablePath)), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable: %+v %v", res, err)
		}
		dayMsgs := []model.Message{
			{ChannelID: ch.ID, SessionID: "grp_cancel", ID: "k1", Time: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC), SenderID: "u1", Type: "text", Content: "Day 1 content"},
			{ChannelID: ch.ID, SessionID: "grp_cancel", ID: "k2", Time: time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC), SenderID: "u1", Type: "text", Content: "Day 2 content"},
		}
		runCtx, cancel := context.WithCancel(adminCtx)
		collector := model.NewRunCollector()
		runCtx = model.WithRunCollector(runCtx, collector)

		var stepCount atomic.Int32
		cancelSvc := analyze.New(
			&stubChannels{ch: ch, sess: model.Session{ID: "grp_cancel", ChannelID: ch.ID}, messages: dayMsgs},
			stubModels{},
			funcLLM(func(callCtx context.Context, _ llm.Request) (llm.Response, error) {
				if stepCount.Add(1) == 1 {
					cancel()
					return llm.Response{Status: "completed", Text: `{"items":[{"Summary":"Day 1 saved"}],"chunkSummary":"Day 1 completed cleanly before cancellation."}`}, nil
				}
				return llm.Response{}, callCtx.Err()
			}),
			ws, nil, nil,
		)
		out, err := cancelSvc.Map(runCtx, analyze.MapInput{
			ChannelID: ch.ID, SessionID: "grp_cancel",
			Start: "2026-12-01", End: "2026-12-02",
			Grain: "day", Timezone: "UTC",
			MaxConcurrency: 1,
			Prompt:         "Daily summary",
			Table:          tablePath,
			Set:            map[string]any{"Session": "$session.uri", "Date": "$bucket.date"},
			Match:          []string{"Session", "Date"},
		})
		if err != nil {
			t.Fatalf("canceled Map must return partial results, not discard with err: %v", err)
		}
		if out.InsertedRows == nil || *out.InsertedRows != 1 {
			t.Fatalf("expected 1 completed bucket committed via WithoutCancel, got %v", out.InsertedRows)
		}
		if len(out.FailedChunks) != 1 || len(collector.Facts().Gaps) != 1 {
			t.Fatalf("expected 1 canceled bucket recorded in failedChunks & RunFacts.gaps, got failed=%+v gaps=%+v", out.FailedChunks, collector.Facts().Gaps)
		}
		targetJSON, _ := json.Marshal(tablePath)
		saved, err := ws.Rows(adminCtx, targetJSON, jsontext.Value(`{"keys":"name"}`))
		if err != nil || len(saved.Items) != 1 {
			t.Fatalf("expected 1 persisted row in DB after cancel, got %d (%v)", len(saved.Items), err)
		}
	})
}

func TestAnalyzeMapFieldsUpdateOnlyBackfillAndValidation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "discord", "analyze-backfill")
		if err != nil {
			t.Fatal(err)
		}

		noAnchorTable := "/collections/Backfill/NoAnchor"
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "Key", "kind": "text", "primary": true},
				{"name": "Score", "kind": "number"},
				{"name": "Note", "kind": "text"}
			]
		}`, noAnchorTable)), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable: %+v %v", res, err)
		}
		targetJSON, _ := json.Marshal(noAnchorTable)
		if res, err := ws.Insert(adminCtx, targetJSON, jsontext.Value(`{"rows":[{"Key":"K1","Note":"preserve-me"}]}`), ""); err != nil || res.Status != "committed" {
			t.Fatalf("seed row: %+v %v", res, err)
		}

		t0 := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
		msgs := []model.Message{
			{ChannelID: ch.ID, SessionID: "s_bf", ID: "m1", Time: t0, SenderID: "u1", Type: "text", Content: "Score K1=95 and ghost K2=10"},
		}
		svc := analyze.New(
			&stubChannels{ch: ch, sess: model.Session{ID: "s_bf", ChannelID: ch.ID}, messages: msgs},
			stubModels{},
			funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
				return llm.Response{
					Status: "completed",
					Text:   `{"items":[{"Key":"K1","Score":95},{"Key":"K2_UNMATCHED","Score":10}],"chunkSummary":"Scored K1 and unmatched K2."}`,
				}, nil
			}),
			ws, nil, nil,
		)

		if _, err := svc.Map(adminCtx, analyze.MapInput{
			ChannelID: ch.ID, SessionID: "s_bf", Start: "2026-12-08", End: "2026-12-08",
			Prompt: "Backfill", Table: noAnchorTable, Fields: []string{"Score"},
		}); err == nil {
			t.Fatalf("expected error for fields backfill without match or message anchor")
		}
		for _, tc := range []struct {
			name string
			in   analyze.MapInput
		}{
			{"invalid-grain", analyze.MapInput{ChannelID: ch.ID, SessionID: "s_bf", Start: "2026-12-08", End: "2026-12-08", Prompt: "x", Table: noAnchorTable, Grain: "century"}},
			{"grain-without-table", analyze.MapInput{ChannelID: ch.ID, SessionID: "s_bf", Start: "2026-12-08", End: "2026-12-08", Prompt: "x", Grain: "day"}},
			{"grain-with-schema", analyze.MapInput{ChannelID: ch.ID, SessionID: "s_bf", Start: "2026-12-08", End: "2026-12-08", Prompt: "x", Table: noAnchorTable, Grain: "day", Schema: jsontext.Value(`{"type":"object"}`)}},
			{"invalid-tz", analyze.MapInput{ChannelID: ch.ID, SessionID: "s_bf", Start: "2026-12-08", End: "2026-12-08", Prompt: "x", Timezone: "Mars/Olympus"}},
			{"unknown-placeholder", analyze.MapInput{ChannelID: ch.ID, SessionID: "s_bf", Start: "2026-12-08", End: "2026-12-08", Prompt: "x", Table: noAnchorTable, Set: map[string]any{"Note": "$unit.nonexistent"}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if _, err := svc.Map(adminCtx, tc.in); err == nil {
					t.Fatalf("expected validation error for %s", tc.name)
				}
			})
		}

		out, err := svc.Map(adminCtx, analyze.MapInput{
			ChannelID: ch.ID, SessionID: "s_bf",
			Start:  t0.Add(-time.Minute).Format(time.RFC3339),
			End:    t0.Add(time.Hour).Format(time.RFC3339),
			Prompt: "Backfill scores",
			Table:  noAnchorTable,
			Fields: []string{"Score"},
			Match:  []string{"Key"},
		})
		if err != nil {
			t.Fatalf("fields backfill Map failed: %v", err)
		}
		if out.UpdatedRows == nil || *out.UpdatedRows != 1 || out.InsertedRows == nil || *out.InsertedRows != 0 || out.SkippedUnmatched != 1 {
			t.Fatalf("expected updated=1 inserted=0 skippedUnmatched=1, got upd=%v ins=%v skipped=%d", out.UpdatedRows, out.InsertedRows, out.SkippedUnmatched)
		}
		rows, err := ws.Rows(adminCtx, targetJSON, jsontext.Value(`{"keys":"name"}`))
		if err != nil || len(rows.Items) != 1 {
			t.Fatalf("backfill must NEVER insert unmatched half-rows, got %d rows (%v)", len(rows.Items), err)
		}
		var score int
		var note string
		_ = json.Unmarshal(rows.Items[0].Values["Score"], &score)
		_ = json.Unmarshal(rows.Items[0].Values["Note"], &note)
		if score != 95 || note != "preserve-me" {
			t.Fatalf("backfill row = score:%d note:%q, want 95 & preserve-me", score, note)
		}
	})
}

func TestAnalyzeMapGrainDayHalfSplitPartialFailureAndFullRecovery(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "discord", "analyze-split-day")
		if err != nil {
			t.Fatal(err)
		}
		loc, err := time.LoadLocation("Asia/Shanghai")
		if err != nil {
			t.Fatal(err)
		}

		t.Run("partial_split_failure_never_commits_or_overwrites_existing_bucket", func(t *testing.T) {
			tablePath := "/collections/Discord/SplitDay/Daily Stats"
			createBody := fmt.Sprintf(`{
				"path": %q,
				"fields": [
					{"name": "Session", "kind": "session"},
					{"name": "Date", "kind": "date", "config": {"withTime": false}},
					{"name": "Messages", "kind": "number", "config": {"format": "integer"}},
					{"name": "Summary", "kind": "text"}
				]
			}`, tablePath)
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable: %+v %v", res, err)
			}

			baseDay := time.Date(2026, 12, 8, 9, 0, 0, 111000, loc)
			msgs := []model.Message{
				{ChannelID: ch.ID, SessionID: "grp_split_partial", ID: "d1", Time: baseDay, SenderID: "u_alice", SenderName: "Alice", Type: "text", Content: "Morning kickoff"},
				{ChannelID: ch.ID, SessionID: "grp_split_partial", ID: "d2", Time: baseDay.Add(time.Hour), SenderID: "u_bob", SenderName: "Bob", Type: "text", Content: "Design review"},
				{ChannelID: ch.ID, SessionID: "grp_split_partial", ID: "d3", Time: baseDay.Add(5 * time.Hour), SenderID: "u_alice", SenderName: "Alice", Type: "text", Content: "Afternoon deploy"},
				{ChannelID: ch.ID, SessionID: "grp_split_partial", ID: "d4", Time: baseDay.Add(8 * time.Hour), SenderID: "u_bob", SenderName: "Bob", Type: "text", Content: "Evening wrap"},
			}

			llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				txt := req.Messages[0].Parts[0].Text
				hasMorning := strings.Contains(txt, "Morning kickoff")
				hasEvening := strings.Contains(txt, "Evening wrap")
				if hasMorning && hasEvening {
					return llm.Response{}, llm.ErrOutputSchema.New("schema fail on full day")
				}
				if hasMorning && !hasEvening {
					return llm.Response{
						Status: "completed",
						Text:   `{"items":[{"Summary":"Only morning half"}],"chunkSummary":"Left half summary of morning discussions."}`,
					}, nil
				}
				return llm.Response{}, llm.ErrOutputSchema.New("schema fail on right half")
			})

			svc := analyze.New(
				&stubChannels{ch: ch, sess: model.Session{ID: "grp_split_partial", ChannelID: ch.ID, Name: "SplitDay", GroupID: "grp_split_partial"}, messages: msgs},
				stubModels{}, llmStub, ws, nil, nil,
			)
			svc.SetRetryBackoffs(time.Millisecond, time.Millisecond)

			setMap := map[string]any{
				"Session":  "$session.uri",
				"Date":     "$bucket.date",
				"Messages": "$unit.messageCount",
			}

			collector1 := model.NewRunCollector()
			ctx1 := model.WithRunCollector(adminCtx, collector1)
			out1, err := svc.Map(ctx1, analyze.MapInput{
				ChannelID: ch.ID,
				SessionID: "grp_split_partial",
				Start:     "2026-12-08",
				End:       "2026-12-08",
				Grain:     "day",
				Timezone:  "Asia/Shanghai",
				Prompt:    "Daily recap",
				Table:     tablePath,
				Set:       setMap,
				Match:     []string{"Session", "Date"},
			})
			if err != nil {
				t.Fatalf("first Map returned unexpected err: %v", err)
			}
			if out1.Stats.FailedChunks != 1 || len(out1.FailedChunks) != 1 {
				t.Fatalf("expected FailedChunks=1, got stats=%+v failed=%+v", out1.Stats, out1.FailedChunks)
			}
			wantStart := msgs[2].Time.UTC().Format(time.RFC3339Nano)
			wantEnd := msgs[3].Time.UTC().Format(time.RFC3339Nano)
			fc := out1.FailedChunks[0]
			if fc.StartMsgID != "d3" || fc.EndMsgID != "d4" || fc.Start != wantStart || fc.End != wantEnd {
				t.Fatalf("unexpected failed sub-chunk bounds: got %+v, want d3..d4 (%s..%s)", fc, wantStart, wantEnd)
			}
			gaps1 := collector1.Facts().Gaps
			if len(gaps1) != 1 || gaps1[0].StartMsgID != "d3" || gaps1[0].EndMsgID != "d4" || gaps1[0].Start != wantStart || gaps1[0].End != wantEnd {
				t.Fatalf("unexpected RunFacts.Gaps on first run: %+v", gaps1)
			}
			if out1.InsertedRows == nil || *out1.InsertedRows != 0 || out1.UpdatedRows == nil || *out1.UpdatedRows != 0 {
				t.Fatalf("partial split failure must insert 0 and update 0 rows, got ins=%v upd=%v", out1.InsertedRows, out1.UpdatedRows)
			}
			targetJSON, _ := json.Marshal(tablePath)
			rows1, err := ws.Rows(adminCtx, targetJSON, jsontext.Value(`{"keys":"name"}`))
			if err != nil || len(rows1.Items) != 0 {
				t.Fatalf("expected 0 rows in table after first partial split failure, got %d (%v)", len(rows1.Items), err)
			}

			sessURI := uri.FormatSessionURI(string(ch.ID), "grp_split_partial")
			seedRes, err := ws.Insert(adminCtx, targetJSON, jsontext.Value(fmt.Sprintf(`{
				"rows": [{"Session": %q, "Date": "2026-12-08", "Messages": 4, "Summary": "Complete original full-day summary"}]
			}`, sessURI)), "")
			if err != nil || seedRes.Status != "committed" {
				t.Fatalf("seed existing day row: %+v %v", seedRes, err)
			}

			collector2 := model.NewRunCollector()
			ctx2 := model.WithRunCollector(adminCtx, collector2)
			out2, err := svc.Map(ctx2, analyze.MapInput{
				ChannelID: ch.ID,
				SessionID: "grp_split_partial",
				Start:     msgs[3].Time.Format(time.RFC3339),
				End:       msgs[3].Time.Add(time.Minute).Format(time.RFC3339),
				Grain:     "day",
				Timezone:  "Asia/Shanghai",
				Prompt:    "Incremental daily recap",
				Table:     tablePath,
				Set:       setMap,
				Match:     []string{"Session", "Date"},
			})
			if err != nil {
				t.Fatalf("incremental Map returned unexpected err: %v", err)
			}
			if out2.Stats.FailedChunks != 1 || len(out2.FailedChunks) != 1 || len(collector2.Facts().Gaps) != 1 {
				t.Fatalf("expected 1 failed sub-chunk and 1 gap on incremental rerun, got failed=%+v gaps=%+v", out2.FailedChunks, collector2.Facts().Gaps)
			}
			if out2.InsertedRows == nil || *out2.InsertedRows != 0 || out2.UpdatedRows == nil || *out2.UpdatedRows != 0 {
				t.Fatalf("incremental partial split failure must not write rows, got ins=%v upd=%v", out2.InsertedRows, out2.UpdatedRows)
			}
			rows2, err := ws.Rows(adminCtx, targetJSON, jsontext.Value(`{"keys":"name"}`))
			if err != nil || len(rows2.Items) != 1 {
				t.Fatalf("expected existing day row preserved, got %d (%v)", len(rows2.Items), err)
			}
			var gotSummary string
			_ = json.Unmarshal(rows2.Items[0].Values["Summary"], &gotSummary)
			if gotSummary != "Complete original full-day summary" {
				t.Fatalf("existing complete bucket row was clobbered: got %q, want %q", gotSummary, "Complete original full-day summary")
			}
		})

		t.Run("full_split_recovery_reduces_both_halves_into_one_complete_row", func(t *testing.T) {
			tablePath := "/collections/Discord/SplitRecover/Daily Stats"
			createBody := fmt.Sprintf(`{
				"path": %q,
				"fields": [
					{"name": "Session", "kind": "session"},
					{"name": "Date", "kind": "date", "config": {"withTime": false}},
					{"name": "Messages", "kind": "number", "config": {"format": "integer"}},
					{"name": "Summary", "kind": "text"}
				]
			}`, tablePath)
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable: %+v %v", res, err)
			}

			baseDay := time.Date(2026, 12, 9, 9, 0, 0, 0, loc)
			msgs := []model.Message{
				{ChannelID: ch.ID, SessionID: "grp_split_full", ID: "r1", Time: baseDay, SenderID: "u_alice", SenderName: "Alice", Type: "text", Content: "Morning architecture"},
				{ChannelID: ch.ID, SessionID: "grp_split_full", ID: "r2", Time: baseDay.Add(time.Hour), SenderID: "u_bob", SenderName: "Bob", Type: "text", Content: "API contract"},
				{ChannelID: ch.ID, SessionID: "grp_split_full", ID: "r3", Time: baseDay.Add(5 * time.Hour), SenderID: "u_alice", SenderName: "Alice", Type: "text", Content: "Afternoon benchmark"},
				{ChannelID: ch.ID, SessionID: "grp_split_full", ID: "r4", Time: baseDay.Add(8 * time.Hour), SenderID: "u_bob", SenderName: "Bob", Type: "text", Content: "Release signoff"},
			}

			var sawReduce atomic.Bool
			var reduceSawBothHalves atomic.Bool
			llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				txt := req.Messages[0].Parts[0].Text
				if strings.Contains(txt, "Reduce and merge") {
					sawReduce.Store(true)
					if strings.Contains(txt, "Morning architecture recap") && strings.Contains(txt, "Afternoon benchmark recap") {
						reduceSawBothHalves.Store(true)
					}
					return llm.Response{
						Status: "completed",
						Text:   `{"items":[{"Summary":"Full day: Morning architecture + Afternoon benchmark"}],"chunkSummary":"Merged full-day summary covering morning architecture and afternoon benchmark signoff."}`,
					}, nil
				}
				hasMorning := strings.Contains(txt, "Morning architecture")
				hasEvening := strings.Contains(txt, "Release signoff")
				if hasMorning && hasEvening {
					return llm.Response{}, llm.ErrOutputSchema.New("schema fail full day")
				}
				if hasMorning {
					return llm.Response{
						Status: "completed",
						Text:   `{"items":[{"Summary":"Morning architecture recap"}],"chunkSummary":"Morning half covered architecture and API contract."}`,
					}, nil
				}
				return llm.Response{
					Status: "completed",
					Text:   `{"items":[{"Summary":"Afternoon benchmark recap"}],"chunkSummary":"Afternoon half covered benchmark and release signoff."}`,
				}, nil
			})

			svc := analyze.New(
				&stubChannels{ch: ch, sess: model.Session{ID: "grp_split_full", ChannelID: ch.ID, Name: "SplitRecover", GroupID: "grp_split_full"}, messages: msgs},
				stubModels{}, llmStub, ws, nil, nil,
			)
			svc.SetRetryBackoffs(time.Millisecond, time.Millisecond)

			out, err := svc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID,
				SessionID: "grp_split_full",
				Start:     "2026-12-09",
				End:       "2026-12-09",
				Grain:     "day",
				Timezone:  "Asia/Shanghai",
				Prompt:    "Daily recap",
				Table:     tablePath,
				Set: map[string]any{
					"Session":  "$session.uri",
					"Date":     "$bucket.date",
					"Messages": "$unit.messageCount",
				},
				Match: []string{"Session", "Date"},
			})
			if err != nil {
				t.Fatalf("Map failed: %v", err)
			}
			if !sawReduce.Load() {
				t.Fatalf("expected single-chunk bucket with both split halves succeeding to run unit_reduce")
			}
			if !reduceSawBothHalves.Load() {
				t.Fatalf("unit_reduce prompt must include BOTH split halves' partial records")
			}
			if out.Stats.FailedChunks != 0 || len(out.FailedChunks) != 0 || out.Stats.SucceededChunks != 1 {
				t.Fatalf("expected clean full recovery, got stats=%+v failed=%+v", out.Stats, out.FailedChunks)
			}
			if out.InsertedRows == nil || *out.InsertedRows != 1 {
				t.Fatalf("expected 1 inserted row, got %v", out.InsertedRows)
			}
			targetJSON, _ := json.Marshal(tablePath)
			rows, err := ws.Rows(adminCtx, targetJSON, jsontext.Value(`{"keys":"name"}`))
			if err != nil || len(rows.Items) != 1 {
				t.Fatalf("expected 1 merged row in table, got %d (%v)", len(rows.Items), err)
			}
			var gotSummary string
			var gotMsgs int
			_ = json.Unmarshal(rows.Items[0].Values["Summary"], &gotSummary)
			_ = json.Unmarshal(rows.Items[0].Values["Messages"], &gotMsgs)
			if gotSummary != "Full day: Morning architecture + Afternoon benchmark" || gotMsgs != 4 {
				t.Fatalf("unexpected merged row: summary=%q msgs=%d", gotSummary, gotMsgs)
			}
		})

		t.Run("multi_chunk_bucket_partial_failure_never_commits", func(t *testing.T) {
			tablePath := "/collections/Discord/SplitMulti/Daily Stats"
			createBody := fmt.Sprintf(`{
				"path": %q,
				"fields": [
					{"name": "Session", "kind": "session"},
					{"name": "Date", "kind": "date", "config": {"withTime": false}},
					{"name": "Summary", "kind": "text"}
				]
			}`, tablePath)
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable: %+v %v", res, err)
			}

			baseDay := time.Date(2026, 12, 10, 9, 0, 0, 0, loc)
			msgs := []model.Message{
				{ChannelID: ch.ID, SessionID: "grp_multi_fail", ID: "mc1", Time: baseDay, SenderID: "u_alice", SenderName: "Alice", Type: "text", Content: "Chunk1 " + strings.Repeat("alpha ", 40)},
				{ChannelID: ch.ID, SessionID: "grp_multi_fail", ID: "mc2", Time: baseDay.Add(time.Hour), SenderID: "u_bob", SenderName: "Bob", Type: "text", Content: "Chunk2 " + strings.Repeat("beta ", 40)},
			}
			var sawReduce atomic.Bool
			llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				txt := req.Messages[0].Parts[0].Text
				if strings.Contains(txt, "Reduce and merge") {
					sawReduce.Store(true)
				}
				if strings.Contains(txt, "Chunk2") {
					return llm.Response{}, llm.ErrOutputSchema.New("chunk 2 schema error")
				}
				return llm.Response{Status: "completed", Text: `{"items":[{"Summary":"Chunk 1 only"}],"chunkSummary":"Chunk 1 succeeded."}`}, nil
			})
			svc := analyze.New(
				&stubChannels{ch: ch, sess: model.Session{ID: "grp_multi_fail", ChannelID: ch.ID, Name: "SplitMulti", GroupID: "grp_multi_fail"}, messages: msgs},
				stubModels{}, llmStub, ws, nil, nil,
			)
			svc.SetChunkBudget(55)
			svc.SetRetryBackoffs(time.Millisecond, time.Millisecond)

			collector := model.NewRunCollector()
			ctx := model.WithRunCollector(adminCtx, collector)
			out, err := svc.Map(ctx, analyze.MapInput{
				ChannelID: ch.ID,
				SessionID: "grp_multi_fail",
				Start:     "2026-12-10",
				End:       "2026-12-10",
				Grain:     "day",
				Timezone:  "Asia/Shanghai",
				Prompt:    "Daily recap",
				Table:     tablePath,
				Set:       map[string]any{"Session": "$session.uri", "Date": "$bucket.date"},
				Match:     []string{"Session", "Date"},
			})
			if err != nil {
				t.Fatalf("Map returned unexpected err: %v", err)
			}
			if sawReduce.Load() {
				t.Fatalf("multi-chunk bucket with failed chunk must NOT run unit_reduce")
			}
			if out.InsertedRows == nil || *out.InsertedRows != 0 {
				t.Fatalf("multi-chunk bucket with failed chunk must insert 0 rows, got %v", out.InsertedRows)
			}
			if out.Stats.FailedChunks != 1 || len(out.FailedChunks) != 1 || out.FailedChunks[0].StartMsgID != "mc2" || out.FailedChunks[0].EndMsgID != "mc2" {
				t.Fatalf("expected 1 failed chunk for mc2, got stats=%+v failed=%+v", out.Stats, out.FailedChunks)
			}
			if len(collector.Facts().Gaps) != 1 || collector.Facts().Gaps[0].StartMsgID != "mc2" {
				t.Fatalf("expected 1 gap for mc2, got %+v", collector.Facts().Gaps)
			}
		})

		t.Run("multi_chunk_bucket_half_split_partial_failure_never_reduces_or_commits", func(t *testing.T) {
			runCase := func(t *testing.T, multiSession bool) {
				t.Helper()
				suffix := "Single"
				sessID := "grp_multi_split_single"
				if multiSession {
					suffix = "Multi"
					sessID = "grp_multi_split_multi"
				}
				tablePath := "/collections/Discord/SplitMultiHalf" + suffix + "/Daily Stats"
				createBody := fmt.Sprintf(`{
					"path": %q,
					"fields": [
						{"name": "Session", "kind": "session"},
						{"name": "Date", "kind": "date", "config": {"withTime": false}},
						{"name": "Summary", "kind": "text"}
					]
				}`, tablePath)
				if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
					t.Fatalf("CreateTable: %+v %v", res, err)
				}

				baseDay := time.Date(2026, 12, 12, 9, 0, 0, 0, loc)
				msgs := []model.Message{
					{ChannelID: ch.ID, SessionID: sessID, ID: "mc1_1", Time: baseDay, SenderID: "u_alice", SenderName: "Alice", Type: "text", Content: "Part1A " + strings.Repeat("alpha ", 12)},
					{ChannelID: ch.ID, SessionID: sessID, ID: "mc1_2", Time: baseDay.Add(10 * time.Minute), SenderID: "u_bob", SenderName: "Bob", Type: "text", Content: "Part1B " + strings.Repeat("alpha ", 12)},
					{ChannelID: ch.ID, SessionID: sessID, ID: "mc1_3", Time: baseDay.Add(20 * time.Minute), SenderID: "u_alice", SenderName: "Alice", Type: "text", Content: "Part1C " + strings.Repeat("alpha ", 12)},
					{ChannelID: ch.ID, SessionID: sessID, ID: "mc1_4", Time: baseDay.Add(30 * time.Minute), SenderID: "u_bob", SenderName: "Bob", Type: "text", Content: "Part1D " + strings.Repeat("alpha ", 12)},
					{ChannelID: ch.ID, SessionID: sessID, ID: "mc2_1", Time: baseDay.Add(2 * time.Hour), SenderID: "u_alice", SenderName: "Alice", Type: "text", Content: "Part2A " + strings.Repeat("bravo ", 12)},
					{ChannelID: ch.ID, SessionID: sessID, ID: "mc2_2", Time: baseDay.Add(2*time.Hour + 10*time.Minute), SenderID: "u_bob", SenderName: "Bob", Type: "text", Content: "Part2B " + strings.Repeat("bravo ", 12)},
					{ChannelID: ch.ID, SessionID: sessID, ID: "mc2_3", Time: baseDay.Add(2*time.Hour + 20*time.Minute), SenderID: "u_alice", SenderName: "Alice", Type: "text", Content: "Part2C " + strings.Repeat("bravo ", 12)},
					{ChannelID: ch.ID, SessionID: sessID, ID: "mc2_4", Time: baseDay.Add(2*time.Hour + 30*time.Minute), SenderID: "u_bob", SenderName: "Bob", Type: "text", Content: "Part2D " + strings.Repeat("bravo ", 12)},
				}
				chunkBudget := analyze.EstimateMessageTokens(msgs[0]) * 4

				var sawReduce, sawSplitLeft, sawSplitRight atomic.Bool
				llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
					txt := req.Messages[0].Parts[0].Text
					if strings.Contains(txt, "Reduce and merge") {
						sawReduce.Store(true)
						return llm.Response{Status: "completed", Text: `{"items":[{"Summary":"Should not reduce"}],"chunkSummary":"unexpected reduce"}`}, nil
					}
					has2A := strings.Contains(txt, "Part2A")
					has2D := strings.Contains(txt, "Part2D")
					if has2A && has2D {
						return llm.Response{}, llm.ErrOutputSchema.New("chunk 2 full schema error")
					}
					if has2A && !has2D {
						sawSplitLeft.Store(true)
						return llm.Response{Status: "completed", Text: `{"items":[{"Summary":"Chunk 2 left half"}],"chunkSummary":"Chunk 2 left half succeeded."}`}, nil
					}
					if !has2A && has2D {
						sawSplitRight.Store(true)
						return llm.Response{}, llm.ErrOutputSchema.New("chunk 2 right half schema error")
					}
					return llm.Response{Status: "completed", Text: `{"items":[{"Summary":"Chunk 1 complete"}],"chunkSummary":"Chunk 1 succeeded."}`}, nil
				})

				var chStub analyze.Channels
				if multiSession {
					ref := model.SessionRef{ChannelID: ch.ID, SessionID: sessID}
					chStub = &multiStubChannels{
						channels: map[base.ChannelID]model.Channel{ch.ID: ch},
						sessions: map[model.SessionRef]model.Session{ref: {ID: sessID, ChannelID: ch.ID, Name: "SplitMultiHalf" + suffix, GroupID: sessID}},
						messages: map[model.SessionRef][]model.Message{ref: msgs},
					}
				} else {
					chStub = &stubChannels{
						ch:       ch,
						sess:     model.Session{ID: sessID, ChannelID: ch.ID, Name: "SplitMultiHalf" + suffix, GroupID: sessID},
						messages: msgs,
					}
				}
				svc := analyze.New(chStub, stubModels{}, llmStub, ws, nil, nil)
				svc.SetChunkBudget(chunkBudget)
				svc.SetRetryBackoffs(time.Millisecond, time.Millisecond)

				zeroOverlap := 0
				collector := model.NewRunCollector()
				ctx := model.WithRunCollector(adminCtx, collector)
				in := analyze.MapInput{
					Start:          "2026-12-12",
					End:            "2026-12-12",
					Grain:          "day",
					Timezone:       "Asia/Shanghai",
					Prompt:         "Daily recap",
					Table:          tablePath,
					ContextOverlap: &zeroOverlap,
					Set:            map[string]any{"Session": "$session.uri", "Date": "$bucket.date"},
					Match:          []string{"Session", "Date"},
				}
				if multiSession {
					in.Sessions = []model.MapSessionRef{{ChannelID: ch.ID, SessionID: sessID}}
				} else {
					in.ChannelID = ch.ID
					in.SessionID = sessID
				}
				out, err := svc.Map(ctx, in)
				if err != nil {
					t.Fatalf("Map returned unexpected err: %v", err)
				}
				if out.Stats.TotalChunks != 2 {
					t.Fatalf("expected 2 chunks in multi-chunk bucket, got %d", out.Stats.TotalChunks)
				}
				if !sawSplitLeft.Load() || !sawSplitRight.Load() {
					t.Fatalf("expected chunk 2 to half-split into both halves, got left=%v right=%v", sawSplitLeft.Load(), sawSplitRight.Load())
				}
				if sawReduce.Load() {
					t.Fatalf("multi-chunk bucket with half-split subFailure must NOT run unit_reduce")
				}
				if out.InsertedRows == nil || *out.InsertedRows != 0 || out.UpdatedRows == nil || *out.UpdatedRows != 0 {
					t.Fatalf("multi-chunk bucket with half-split subFailure must write 0 rows, got ins=%v upd=%v", out.InsertedRows, out.UpdatedRows)
				}
				targetJSON, _ := json.Marshal(tablePath)
				rows, err := ws.Rows(adminCtx, targetJSON, jsontext.Value(`{"keys":"name"}`))
				if err != nil || len(rows.Items) != 0 {
					t.Fatalf("expected 0 rows in table after multi-chunk half-split failure, got %d (%v)", len(rows.Items), err)
				}
				if out.Stats.FailedChunks != 1 || len(out.FailedChunks) != 1 || out.FailedChunks[0].StartMsgID != "mc2_3" || out.FailedChunks[0].EndMsgID != "mc2_4" {
					t.Fatalf("expected 1 failed sub-chunk mc2_3..mc2_4, got stats=%+v failed=%+v", out.Stats, out.FailedChunks)
				}
				gaps := collector.Facts().Gaps
				if len(gaps) != 1 || gaps[0].StartMsgID != "mc2_3" || gaps[0].EndMsgID != "mc2_4" {
					t.Fatalf("expected 1 gap for mc2_3..mc2_4, got %+v", gaps)
				}
			}
			t.Run("single_session", func(t *testing.T) { runCase(t, false) })
			t.Run("multi_session", func(t *testing.T) { runCase(t, true) })
		})

		t.Run("both_split_halves_fail_records_both_exact_subchunk_gaps_without_writing", func(t *testing.T) {
			tablePath := "/collections/Discord/SplitBothFail/Daily Stats"
			createBody := fmt.Sprintf(`{
				"path": %q,
				"fields": [
					{"name": "Session", "kind": "session"},
					{"name": "Date", "kind": "date", "config": {"withTime": false}},
					{"name": "Messages", "kind": "number", "config": {"format": "integer"}},
					{"name": "Summary", "kind": "text"}
				]
			}`, tablePath)
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable: %+v %v", res, err)
			}

			baseDay := time.Date(2026, 12, 11, 9, 0, 0, 222000, loc)
			msgs := []model.Message{
				{ChannelID: ch.ID, SessionID: "grp_split_both_fail", ID: "d1", Time: baseDay, SenderID: "u_alice", SenderName: "Alice", Type: "text", Content: "Morning standup"},
				{ChannelID: ch.ID, SessionID: "grp_split_both_fail", ID: "d2", Time: baseDay.Add(time.Hour), SenderID: "u_bob", SenderName: "Bob", Type: "text", Content: "Spec sync"},
				{ChannelID: ch.ID, SessionID: "grp_split_both_fail", ID: "d3", Time: baseDay.Add(5 * time.Hour), SenderID: "u_alice", SenderName: "Alice", Type: "text", Content: "Afternoon QA"},
				{ChannelID: ch.ID, SessionID: "grp_split_both_fail", ID: "d4", Time: baseDay.Add(8 * time.Hour), SenderID: "u_bob", SenderName: "Bob", Type: "text", Content: "Nightly check"},
			}

			llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				txt := req.Messages[0].Parts[0].Text
				hasMorning := strings.Contains(txt, "Morning standup")
				hasNight := strings.Contains(txt, "Nightly check")
				if hasMorning && hasNight {
					return llm.Response{}, llm.ErrOutputSchema.New("schema fail on full day")
				}
				if hasMorning && !hasNight {
					return llm.Response{}, llm.ErrOutputSchema.New("schema fail on left half")
				}
				return llm.Response{}, llm.ErrOutputSchema.New("schema fail on right half")
			})

			svc := analyze.New(
				&stubChannels{ch: ch, sess: model.Session{ID: "grp_split_both_fail", ChannelID: ch.ID, Name: "SplitBothFail", GroupID: "grp_split_both_fail"}, messages: msgs},
				stubModels{}, llmStub, ws, nil, nil,
			)
			svc.SetRetryBackoffs(time.Millisecond, time.Millisecond)

			setMap := map[string]any{
				"Session":  "$session.uri",
				"Date":     "$bucket.date",
				"Messages": "$unit.messageCount",
			}

			wantLeftStart := msgs[0].Time.UTC().Format(time.RFC3339Nano)
			wantLeftEnd := msgs[1].Time.UTC().Format(time.RFC3339Nano)
			wantRightStart := msgs[2].Time.UTC().Format(time.RFC3339Nano)
			wantRightEnd := msgs[3].Time.UTC().Format(time.RFC3339Nano)

			assertBothSubFailures := func(out analyze.MapOutput, gaps []model.RunGap) {
				t.Helper()
				if out.Stats.SucceededChunks != 0 || out.Stats.FailedChunks != 2 || len(out.FailedChunks) != 2 {
					t.Fatalf("expected 0 succeeded and 2 exact sub-chunk failures, got stats=%+v failed=%+v", out.Stats, out.FailedChunks)
				}
				if len(out.Chunks) != 1 || out.Chunks[0].Status != "failed" {
					t.Fatalf("expected parent chunk summary status failed, got %+v", out.Chunks)
				}
				fcL, fcR := out.FailedChunks[0], out.FailedChunks[1]
				if fcL.StartMsgID != "d1" || fcL.EndMsgID != "d2" || fcL.Start != wantLeftStart || fcL.End != wantLeftEnd || !strings.Contains(fcL.Error, "schema fail on left half") {
					t.Fatalf("unexpected left failed sub-chunk: %+v", fcL)
				}
				if fcR.StartMsgID != "d3" || fcR.EndMsgID != "d4" || fcR.Start != wantRightStart || fcR.End != wantRightEnd || !strings.Contains(fcR.Error, "schema fail on right half") {
					t.Fatalf("unexpected right failed sub-chunk: %+v", fcR)
				}
				if len(gaps) != 2 ||
					gaps[0].StartMsgID != "d1" || gaps[0].EndMsgID != "d2" || gaps[0].Start != wantLeftStart || gaps[0].End != wantLeftEnd || !strings.Contains(gaps[0].Error, "schema fail on left half") ||
					gaps[1].StartMsgID != "d3" || gaps[1].EndMsgID != "d4" || gaps[1].Start != wantRightStart || gaps[1].End != wantRightEnd || !strings.Contains(gaps[1].Error, "schema fail on right half") {
					t.Fatalf("unexpected RunFacts.Gaps: %+v", gaps)
				}
				if out.InsertedRows == nil || *out.InsertedRows != 0 || out.UpdatedRows == nil || *out.UpdatedRows != 0 {
					t.Fatalf("both-halves-failed bucket must write 0 rows, got ins=%v upd=%v", out.InsertedRows, out.UpdatedRows)
				}
			}

			collector1 := model.NewRunCollector()
			out1, err := svc.Map(model.WithRunCollector(adminCtx, collector1), analyze.MapInput{
				ChannelID: ch.ID,
				SessionID: "grp_split_both_fail",
				Start:     "2026-12-11",
				End:       "2026-12-11",
				Grain:     "day",
				Timezone:  "Asia/Shanghai",
				Prompt:    "Daily recap",
				Table:     tablePath,
				Set:       setMap,
				Match:     []string{"Session", "Date"},
			})
			if err != nil {
				t.Fatalf("first Map returned unexpected err: %v", err)
			}
			assertBothSubFailures(out1, collector1.Facts().Gaps)

			targetJSON, _ := json.Marshal(tablePath)
			rows1, err := ws.Rows(adminCtx, targetJSON, jsontext.Value(`{"keys":"name"}`))
			if err != nil || len(rows1.Items) != 0 {
				t.Fatalf("expected 0 rows in table after first both-halves failure, got %d (%v)", len(rows1.Items), err)
			}

			sessURI := uri.FormatSessionURI(string(ch.ID), "grp_split_both_fail")
			seedRes, err := ws.Insert(adminCtx, targetJSON, jsontext.Value(fmt.Sprintf(`{
				"rows": [{"Session": %q, "Date": "2026-12-11", "Messages": 4, "Summary": "Existing complete day summary"}]
			}`, sessURI)), "")
			if err != nil || seedRes.Status != "committed" {
				t.Fatalf("seed existing day row: %+v %v", seedRes, err)
			}

			collector2 := model.NewRunCollector()
			out2, err := svc.Map(model.WithRunCollector(adminCtx, collector2), analyze.MapInput{
				ChannelID: ch.ID,
				SessionID: "grp_split_both_fail",
				Start:     msgs[3].Time.Format(time.RFC3339),
				End:       msgs[3].Time.Add(time.Minute).Format(time.RFC3339),
				Grain:     "day",
				Timezone:  "Asia/Shanghai",
				Prompt:    "Incremental daily recap",
				Table:     tablePath,
				Set:       setMap,
				Match:     []string{"Session", "Date"},
			})
			if err != nil {
				t.Fatalf("incremental Map returned unexpected err: %v", err)
			}
			assertBothSubFailures(out2, collector2.Facts().Gaps)

			rows2, err := ws.Rows(adminCtx, targetJSON, jsontext.Value(`{"keys":"name"}`))
			if err != nil || len(rows2.Items) != 1 {
				t.Fatalf("expected existing complete day row preserved, got %d (%v)", len(rows2.Items), err)
			}
			var gotSummary string
			_ = json.Unmarshal(rows2.Items[0].Values["Summary"], &gotSummary)
			if gotSummary != "Existing complete day summary" {
				t.Fatalf("existing complete day row was modified: got %q", gotSummary)
			}
		})
	})
}

func TestAnalyzeMapWorkUnitBudgetDynamicHalfSplit(t *testing.T) {
	t.Parallel()

	buildFourMsgGroups := func(chID base.ChannelID, sessionID string, numGroups int, spacing time.Duration) ([]model.Message, time.Time, time.Time) {
		t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
		msgs := make([]model.Message, 0, numGroups*4)
		for g := range numGroups {
			gt := t0.Add(time.Duration(g) * spacing)
			for j := range 4 {
				msgs = append(msgs, model.Message{
					ChannelID:  chID,
					SessionID:  sessionID,
					ID:         fmt.Sprintf("g%03d_m%d", g, j),
					Time:       gt.Add(time.Duration(j) * time.Minute),
					SenderID:   "u1",
					SenderName: "Alice",
					Type:       "text",
					Content:    fmt.Sprintf("G%03d part %d body", g, j),
				})
			}
		}
		return msgs, t0.Add(-time.Minute), msgs[len(msgs)-1].Time.Add(time.Minute)
	}

	t.Run("free_map_199_initial_chunks_blocks_split_and_records_exact_gap", func(t *testing.T) {
		t.Parallel()
		chID := base.NewChannelID()
		msgs, start, end := buildFourMsgGroups(chID, "s_199", 199, 24*time.Hour)
		perMsgTok := analyze.EstimateMessageTokens(msgs[0])
		chunkBudget := perMsgTok * 4

		var splitSubCalls atomic.Int32
		var failChunkCalls atomic.Int32
		var executedUnits atomic.Int32
		llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
			txt := req.Messages[0].Parts[0].Text
			isRetry := len(req.Messages) > 1
			if !isRetry {
				executedUnits.Add(1)
			}
			if strings.Contains(txt, "G000 part 0") && strings.Contains(txt, "G000 part 3") {
				failChunkCalls.Add(1)
				return llm.Response{}, llm.ErrOutputSchema.New("schema fail on chunk 0")
			}
			if strings.Contains(txt, "G000 part 0") || strings.Contains(txt, "G000 part 3") {
				splitSubCalls.Add(1)
				return llm.Response{Status: "completed", Text: `{"items":[{"title":"split","content":"should not run"}],"chunkSummary":"unexpected split"}`}, nil
			}
			return llm.Response{Status: "completed", Text: `{"items":[{"title":"ok","content":"ok"}],"chunkSummary":"Clean chunk extraction."}`}, nil
		})

		svc := analyze.New(
			&stubChannels{ch: model.Channel{ID: chID, Name: "Slack"}, sess: model.Session{ID: "s_199", ChannelID: chID}, messages: msgs},
			stubModels{}, llmStub, nil, nil, nil,
		)
		svc.SetChunkBudget(chunkBudget)
		svc.SetRetryBackoffs(0, 0)

		zeroOverlap := 0
		collector := model.NewRunCollector()
		ctx := model.WithRunCollector(t.Context(), collector)
		out, err := svc.Map(ctx, analyze.MapInput{
			ChannelID:      chID,
			SessionID:      "s_199",
			Start:          start.Format(time.RFC3339Nano),
			End:            end.Format(time.RFC3339Nano),
			Prompt:         "Extract",
			ContextOverlap: &zeroOverlap,
			MaxConcurrency: 8,
		})
		if err != nil {
			t.Fatalf("Map failed: %v", err)
		}
		if out.Stats.TotalChunks != 199 {
			t.Fatalf("expected 199 initial chunks, got %d", out.Stats.TotalChunks)
		}
		if splitSubCalls.Load() != 0 {
			t.Fatalf("budget (199/200) must block half-split sub-calls, got %d split calls", splitSubCalls.Load())
		}
		if failChunkCalls.Load() != 3 {
			t.Fatalf("expected exactly 3 clean retry attempts on chunk 0, got %d", failChunkCalls.Load())
		}
		if executedUnits.Load() > 200 {
			t.Fatalf("executed work units exceeded 200 cap: %d", executedUnits.Load())
		}
		if out.Stats.FailedChunks != 1 || len(out.FailedChunks) != 1 {
			t.Fatalf("expected 1 failed chunk, got stats=%+v failed=%+v", out.Stats, out.FailedChunks)
		}
		fc := out.FailedChunks[0]
		if fc.StartMsgID != "g000_m0" || fc.EndMsgID != "g000_m3" || !strings.Contains(strings.ToLower(fc.Error), "budget") {
			t.Fatalf("expected exact chunk 0 gap with budget reason, got %+v", fc)
		}
		gaps := collector.Facts().Gaps
		if len(gaps) != 1 || gaps[0].StartMsgID != "g000_m0" || gaps[0].EndMsgID != "g000_m3" {
			t.Fatalf("expected 1 RunFacts gap for g000_m0..g000_m3, got %+v", gaps)
		}
	})

	t.Run("free_map_198_initial_chunks_allows_one_split_and_caps_at_200", func(t *testing.T) {
		t.Parallel()
		chID := base.NewChannelID()
		msgs, start, end := buildFourMsgGroups(chID, "s_198", 198, 24*time.Hour)
		perMsgTok := analyze.EstimateMessageTokens(msgs[0])
		chunkBudget := perMsgTok * 4

		var splitSubCalls atomic.Int32
		var executedUnits atomic.Int32
		llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
			txt := req.Messages[0].Parts[0].Text
			if len(req.Messages) == 1 {
				executedUnits.Add(1)
			}
			for _, prefix := range []string{"G000", "G001"} {
				hasFirst := strings.Contains(txt, prefix+" part 0")
				hasLast := strings.Contains(txt, prefix+" part 3")
				if hasFirst && hasLast {
					return llm.Response{}, llm.ErrOutputSchema.New("schema fail on " + prefix)
				}
				if hasFirst || hasLast {
					splitSubCalls.Add(1)
					return llm.Response{Status: "completed", Text: fmt.Sprintf(`{"items":[{"title":"%s half","content":"ok"}],"chunkSummary":"Split half succeeded."}`, prefix)}, nil
				}
			}
			return llm.Response{Status: "completed", Text: `{"items":[{"title":"ok","content":"ok"}],"chunkSummary":"Clean chunk extraction."}`}, nil
		})

		svc := analyze.New(
			&stubChannels{ch: model.Channel{ID: chID, Name: "Slack"}, sess: model.Session{ID: "s_198", ChannelID: chID}, messages: msgs},
			stubModels{}, llmStub, nil, nil, nil,
		)
		svc.SetChunkBudget(chunkBudget)
		svc.SetRetryBackoffs(0, 0)

		zeroOverlap := 0
		out, err := svc.Map(t.Context(), analyze.MapInput{
			ChannelID:      chID,
			SessionID:      "s_198",
			Start:          start.Format(time.RFC3339Nano),
			End:            end.Format(time.RFC3339Nano),
			Prompt:         "Extract",
			ContextOverlap: &zeroOverlap,
			MaxConcurrency: 8,
		})
		if err != nil {
			t.Fatalf("Map failed: %v", err)
		}
		if out.Stats.TotalChunks != 198 {
			t.Fatalf("expected 198 initial chunks, got %d", out.Stats.TotalChunks)
		}
		if splitSubCalls.Load() != 2 {
			t.Fatalf("expected exactly 2 split sub-calls (1 chunk split -> 200 total), got %d", splitSubCalls.Load())
		}
		if executedUnits.Load() != 200 {
			t.Fatalf("expected total executed work units == 200, got %d", executedUnits.Load())
		}
		if out.Stats.SucceededChunks != 197 || out.Stats.FailedChunks != 1 || len(out.FailedChunks) != 1 {
			t.Fatalf("expected 197 succeeded + 1 failed (budget blocked second split), got stats=%+v failed=%+v", out.Stats, out.FailedChunks)
		}
		if !strings.Contains(strings.ToLower(out.FailedChunks[0].Error), "budget") {
			t.Fatalf("expected budget-exhausted reason on second failing chunk, got %+v", out.FailedChunks[0])
		}
	})

	t.Run("bucketed_day_map_reserves_split_plus_extra_reduce_within_200_cap", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			ch, err := store.EnsureChannel(t.Context(), "discord", "analyze-budget-bucketed")
			if err != nil {
				t.Fatal(err)
			}

			tableA := "/collections/Discord/BudgetDay198/Daily"
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(fmt.Sprintf(`{
				"path": %q,
				"fields": [
					{"name": "Session", "kind": "session"},
					{"name": "Date", "kind": "date", "config": {"withTime": false}},
					{"name": "Summary", "kind": "text"}
				]
			}`, tableA)), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable A: %+v %v", res, err)
			}
			msgs198, start198, end198 := buildFourMsgGroups(ch.ID, "grp_b198", 198, 24*time.Hour)
			var splitCallsA, reduceCallsA, executedUnitsA atomic.Int32
			svcA := analyze.New(
				&stubChannels{ch: ch, sess: model.Session{ID: "grp_b198", ChannelID: ch.ID}, messages: msgs198},
				stubModels{},
				funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
					txt := req.Messages[0].Parts[0].Text
					if len(req.Messages) == 1 {
						executedUnitsA.Add(1)
					}
					if strings.Contains(txt, "Reduce and merge") {
						reduceCallsA.Add(1)
						return llm.Response{Status: "completed", Text: `{"items":[{"Summary":"merged"}],"chunkSummary":"merged"}`}, nil
					}
					if strings.Contains(txt, "G000 part 0") && strings.Contains(txt, "G000 part 3") {
						return llm.Response{}, llm.ErrOutputSchema.New("schema fail day 0")
					}
					if strings.Contains(txt, "G000 part 0") || strings.Contains(txt, "G000 part 3") {
						splitCallsA.Add(1)
					}
					return llm.Response{Status: "completed", Text: `{"items":[{"Summary":"day ok"}],"chunkSummary":"Day summary ok."}`}, nil
				}),
				ws, nil, nil,
			)
			svcA.SetRetryBackoffs(0, 0)
			collectorA := model.NewRunCollector()
			outA, err := svcA.Map(model.WithRunCollector(adminCtx, collectorA), analyze.MapInput{
				ChannelID: ch.ID, SessionID: "grp_b198",
				Start: start198.Format(time.DateOnly), End: end198.Format(time.DateOnly),
				Grain: "day", Timezone: "UTC", MaxConcurrency: 8,
				Prompt: "Daily summary", Table: tableA,
				Set:   map[string]any{"Session": "$session.uri", "Date": "$bucket.date"},
				Match: []string{"Session", "Date"},
			})
			if err != nil {
				t.Fatalf("Map 198 days failed: %v", err)
			}
			if splitCallsA.Load() != 0 || reduceCallsA.Load() != 0 {
				t.Fatalf("198 single-chunk days (need 3 units for split+reduce) must NOT split, got split=%d reduce=%d", splitCallsA.Load(), reduceCallsA.Load())
			}
			if executedUnitsA.Load() > 200 {
				t.Fatalf("executed work units exceeded 200: %d", executedUnitsA.Load())
			}
			if outA.Stats.FailedChunks != 1 || len(outA.FailedChunks) != 1 || len(collectorA.Facts().Gaps) != 1 {
				t.Fatalf("expected 1 failed day + 1 gap, got stats=%+v failed=%+v gaps=%+v", outA.Stats, outA.FailedChunks, collectorA.Facts().Gaps)
			}
			if !strings.Contains(strings.ToLower(outA.FailedChunks[0].Error), "budget") {
				t.Fatalf("expected budget-exhausted error on blocked day split, got %+v", outA.FailedChunks[0])
			}
			if outA.InsertedRows == nil || *outA.InsertedRows != 197 {
				t.Fatalf("expected 197 inserted rows (day 0 skipped), got %v", outA.InsertedRows)
			}

			tableB := "/collections/Discord/BudgetDay197/Daily"
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(fmt.Sprintf(`{
				"path": %q,
				"fields": [
					{"name": "Session", "kind": "session"},
					{"name": "Date", "kind": "date", "config": {"withTime": false}},
					{"name": "Summary", "kind": "text"}
				]
			}`, tableB)), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable B: %+v %v", res, err)
			}
			msgs197, start197, end197 := buildFourMsgGroups(ch.ID, "grp_b197", 197, 24*time.Hour)
			var splitCallsB, reduceCallsB, executedUnitsB atomic.Int32
			svcB := analyze.New(
				&stubChannels{ch: ch, sess: model.Session{ID: "grp_b197", ChannelID: ch.ID}, messages: msgs197},
				stubModels{},
				funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
					txt := req.Messages[0].Parts[0].Text
					if len(req.Messages) == 1 {
						executedUnitsB.Add(1)
					}
					if strings.Contains(txt, "Reduce and merge") {
						reduceCallsB.Add(1)
						return llm.Response{Status: "completed", Text: `{"items":[{"Summary":"merged day 0"}],"chunkSummary":"Merged day 0 summary."}`}, nil
					}
					if strings.Contains(txt, "G000 part 0") && strings.Contains(txt, "G000 part 3") {
						return llm.Response{}, llm.ErrOutputSchema.New("schema fail day 0")
					}
					if strings.Contains(txt, "G000 part 0") || strings.Contains(txt, "G000 part 3") {
						splitCallsB.Add(1)
						return llm.Response{Status: "completed", Text: `{"items":[{"Summary":"day 0 half"}],"chunkSummary":"Half summary ok."}`}, nil
					}
					return llm.Response{Status: "completed", Text: `{"items":[{"Summary":"day ok"}],"chunkSummary":"Day summary ok."}`}, nil
				}),
				ws, nil, nil,
			)
			svcB.SetRetryBackoffs(0, 0)
			outB, err := svcB.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID, SessionID: "grp_b197",
				Start: start197.Format(time.DateOnly), End: end197.Format(time.DateOnly),
				Grain: "day", Timezone: "UTC", MaxConcurrency: 8,
				Prompt: "Daily summary", Table: tableB,
				Set:   map[string]any{"Session": "$session.uri", "Date": "$bucket.date"},
				Match: []string{"Session", "Date"},
			})
			if err != nil {
				t.Fatalf("Map 197 days failed: %v", err)
			}
			if splitCallsB.Load() != 2 || reduceCallsB.Load() != 1 {
				t.Fatalf("197 single-chunk days (3 units room) must split + reduce, got split=%d reduce=%d", splitCallsB.Load(), reduceCallsB.Load())
			}
			if executedUnitsB.Load() != 200 {
				t.Fatalf("expected exactly 200 executed work units (197 + 2 split + 1 reduce), got %d", executedUnitsB.Load())
			}
			if outB.Stats.FailedChunks != 0 || len(outB.FailedChunks) != 0 {
				t.Fatalf("expected 0 failed chunks on 197-day recovery, got stats=%+v failed=%+v", outB.Stats, outB.FailedChunks)
			}
			if outB.InsertedRows == nil || *outB.InsertedRows != 197 {
				t.Fatalf("expected all 197 days committed, got %v", outB.InsertedRows)
			}
		})
	})
}

type serialProbeWorkspace struct {
	analyze.WorkspaceTables
	activeInserts        atomic.Int32
	maxConcurrentInserts atomic.Int32
	insertCalls          atomic.Int32
	chunksCompleted      *atomic.Int32
	overlapDetected      chan struct{}
	overlapOnce          sync.Once
}

func (w *serialProbeWorkspace) Insert(ctx context.Context, target, input jsontext.Value, headerID string) (model.WorkspaceWriteResult, error) {
	cur := w.activeInserts.Add(1)
	for {
		prev := w.maxConcurrentInserts.Load()
		if cur <= prev || w.maxConcurrentInserts.CompareAndSwap(prev, cur) {
			break
		}
	}
	if cur > 1 {
		w.overlapOnce.Do(func() { close(w.overlapDetected) })
	}
	defer w.activeInserts.Add(-1)

	if w.insertCalls.Add(1) == 1 {
		deadline := time.NewTimer(2 * time.Second)
		defer deadline.Stop()
		for w.chunksCompleted.Load() < 30 {
			select {
			case <-w.overlapDetected:
				goto doInsert
			case <-deadline.C:
				goto doInsert
			case <-time.After(time.Millisecond):
			}
		}
		select {
		case <-w.overlapDetected:
		case <-time.After(40 * time.Millisecond):
		}
	}
doInsert:
	return w.WorkspaceTables.Insert(ctx, target, input, headerID)
}

func TestAnalyzeMapFreeConcurrentCommitSerialized(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "discord", "analyze-free-race")
		if err != nil {
			t.Fatal(err)
		}

		tablePath := "/collections/Discord/FreeRace/Items"
		createBody := fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "Title", "kind": "text", "primary": true},
				{"name": "Category", "kind": "select", "config": {"options": [{"name": "Tech"}, {"name": "Life"}, {"name": "Other"}]}},
				{"name": "message", "kind": "message"}
			],
			"initialView": {"hidden": ["message"]}
		}`, tablePath)
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable: %+v %v", res, err)
		}

		t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
		const totalMsgs = 60
		msgs := make([]model.Message, totalMsgs)
		for i := range totalMsgs {
			msgs[i] = model.Message{
				ChannelID:  ch.ID,
				SessionID:  "grp_free_race",
				ID:         fmt.Sprintf("fr_%03d", i+1),
				Time:       t0.Add(time.Duration(i) * time.Minute),
				SenderID:   "u_alice",
				SenderName: "Alice",
				Type:       "text",
				Content:    fmt.Sprintf("Topic %03d %s", i+1, strings.Repeat("payload ", 12)),
			}
		}

		var chunksCompleted atomic.Int32
		probeWS := &serialProbeWorkspace{
			WorkspaceTables: ws,
			chunksCompleted: &chunksCompleted,
			overlapDetected: make(chan struct{}),
		}
		var itemSeq atomic.Int32
		llmStub := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
			n := itemSeq.Add(1)
			chunksCompleted.Add(1)
			return llm.Response{
				Status: "completed",
				Text:   fmt.Sprintf(`{"items":[{"Title":"Item %03d","Category":"Tech","message":"#1"}],"chunkSummary":"Extracted item %03d."}`, n, n),
			}, nil
		})

		svc := analyze.New(
			&stubChannels{ch: ch, sess: model.Session{ID: "grp_free_race", ChannelID: ch.ID, Name: "FreeRace"}, messages: msgs},
			stubModels{}, llmStub, probeWS, nil, nil,
		)
		svc.SetChunkBudget(20)

		zeroOverlap := 0
		out, err := svc.Map(adminCtx, analyze.MapInput{
			ChannelID:      ch.ID,
			SessionID:      "grp_free_race",
			Start:          t0.Add(-time.Minute).Format(time.RFC3339),
			End:            t0.Add(2 * time.Hour).Format(time.RFC3339),
			Prompt:         "Extract topics",
			Table:          tablePath,
			ContextOverlap: &zeroOverlap,
			MaxConcurrency: 8,
		})
		if err != nil {
			t.Fatalf("Map failed: %v", err)
		}
		if probeWS.maxConcurrentInserts.Load() != 1 {
			t.Fatalf("expected maxConcurrentInserts == 1, got %d (insertCalls=%d)", probeWS.maxConcurrentInserts.Load(), probeWS.insertCalls.Load())
		}
		if probeWS.insertCalls.Load() < 2 {
			t.Fatalf("expected multiple incremental Insert calls, got %d", probeWS.insertCalls.Load())
		}
		if out.InsertedRows == nil || *out.InsertedRows != totalMsgs {
			t.Fatalf("expected %d insertedRows, got %v", totalMsgs, out.InsertedRows)
		}
		if out.TotalRows == nil || *out.TotalRows != totalMsgs {
			t.Fatalf("expected %d totalRows, got %v", totalMsgs, out.TotalRows)
		}
		if st := out.FieldStats["Category"]; st.Total != totalMsgs || st.Filled != totalMsgs || st.Options["Tech"] != totalMsgs {
			t.Fatalf("unexpected Category fieldStats: %+v", st)
		}
		targetJSON, _ := json.Marshal(tablePath)
		rows, err := ws.Rows(adminCtx, targetJSON, jsontext.Value(`{"keys":"name","limit":100}`))
		if err != nil || len(rows.Items) != totalMsgs {
			t.Fatalf("expected %d persisted rows in DB, got %d (%v)", totalMsgs, len(rows.Items), err)
		}
	})
}

func TestAnalyzeMapSingleSessionBucketed200WorkUnitPreflightRejects(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "discord", "analyze-bucketed-200")
		if err != nil {
			t.Fatal(err)
		}

		tablePath := "/collections/Discord/Bucketed200/Daily"
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "Session", "kind": "session"},
				{"name": "Date", "kind": "date", "config": {"withTime": false}},
				{"name": "Summary", "kind": "text"}
			]
		}`, tablePath)), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable: %+v %v", res, err)
		}

		const totalDays = 210
		t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
		msgs := make([]model.Message, totalDays)
		for i := range totalDays {
			msgs[i] = model.Message{
				ChannelID:  ch.ID,
				SessionID:  "grp_210_days",
				ID:         fmt.Sprintf("day_%03d", i+1),
				Time:       t0.AddDate(0, 0, i),
				SenderID:   "u_alice",
				SenderName: "Alice",
				Type:       "text",
				Content:    fmt.Sprintf("Day %03d check-in", i+1),
			}
		}

		var llmCalls atomic.Int32
		svc := analyze.New(
			&stubChannels{ch: ch, sess: model.Session{ID: "grp_210_days", ChannelID: ch.ID, Name: "Bucketed200"}, messages: msgs},
			stubModels{},
			funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
				llmCalls.Add(1)
				return llm.Response{Status: "completed", Text: `{"items":[{"Summary":"ok"}],"chunkSummary":"ok"}`}, nil
			}),
			ws, nil, nil,
		)

		_, err = svc.Map(adminCtx, analyze.MapInput{
			ChannelID: ch.ID,
			SessionID: "grp_210_days",
			Start:     t0.Format(time.DateOnly),
			End:       t0.AddDate(0, 0, totalDays-1).Format(time.DateOnly),
			Grain:     "day",
			Timezone:  "UTC",
			Prompt:    "Daily recap",
			Table:     tablePath,
			Set:       map[string]any{"Session": "$session.uri", "Date": "$bucket.date"},
			Match:     []string{"Session", "Date"},
		})
		if err == nil || !errors.Is(err, errors.ErrInvalidArgument) || !strings.Contains(err.Error(), "200") {
			t.Fatalf("expected ErrInvalidArgument referencing 200 work-unit budget, got err=%v", err)
		}
		if llmCalls.Load() != 0 {
			t.Fatalf("preflight budget cap must reject BEFORE calling LLM, got %d LLM calls", llmCalls.Load())
		}
		targetJSON, _ := json.Marshal(tablePath)
		rows, err := ws.Rows(adminCtx, targetJSON, jsontext.Value(`{"keys":"name"}`))
		if err != nil || len(rows.Items) != 0 {
			t.Fatalf("preflight budget cap must leave 0 rows in table, got %d (%v)", len(rows.Items), err)
		}
	})
}
