package analyze

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"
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
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	"github.com/vibeidle/morning/pkg/database"
)

func TestResolveFieldTaxonomyPlanInvariants(t *testing.T) {
	t.Parallel()

	t.Run("enforces_maxNew_cap_and_rejects_hallucinated_existing", func(t *testing.T) {
		existing := []string{"Opt1", "Opt2", "Opt3", "Opt4", "Opt5", "Opt6", "Opt7", "Opt8", "Opt9", "Other"}
		raw := map[string]int{
			"NewHigh":   20,
			"NewMid":    10,
			"NewTail":   5,
			"FakeExist": 4,
			"CaseMatch": 3,
			"Unmapped":  2,
		}
		llmOut := []taxonomyMappingOutput{
			{Source: "NewHigh", Action: "new", Target: "ThemeA"},
			{Source: "NewMid", Action: "new", Target: "ThemeB"},
			{Source: "NewTail", Action: "new", Target: "ThemeC"},
			{Source: "FakeExist", Action: "existing", Target: "NotInExisting"},
			{Source: "CaseMatch", Action: "existing", Target: "  opt2 "},
		}

		plan := resolveFieldTaxonomyPlan(existing, "Other", raw, llmOut)
		if !slices.Equal(plan.addedOptions, []string{"ThemeA", "ThemeB"}) {
			t.Fatalf("expected top-2 approved new options [ThemeA ThemeB], got %v", plan.addedOptions)
		}
		if plan.mapping["NewHigh"] != "ThemeA" || plan.mapping["NewMid"] != "ThemeB" {
			t.Fatalf("top new targets mis-mapped: %+v", plan.mapping)
		}
		if plan.mapping["NewTail"] != "Other" {
			t.Fatalf("excess new target beyond maxNew must fall back to Other, got %q", plan.mapping["NewTail"])
		}
		if plan.mapping["FakeExist"] != "Other" {
			t.Fatalf("hallucinated existing target must fall back to Other, got %q", plan.mapping["FakeExist"])
		}
		if plan.mapping["CaseMatch"] != "Opt2" {
			t.Fatalf("case/whitespace existing match must normalize to Opt2, got %q", plan.mapping["CaseMatch"])
		}
		if plan.mapping["Unmapped"] != "Other" {
			t.Fatalf("unmapped source on preset column must fall back to Other, got %q", plan.mapping["Unmapped"])
		}
	})

	t.Run("promotes_unmapped_high_frequency_on_open_column_within_maxNew", func(t *testing.T) {
		raw := map[string]int{
			"Recurring": 4,
			"OneOff":    1,
		}
		plan := resolveFieldTaxonomyPlan(nil, "", raw, nil)
		if plan.mapping["Recurring"] != "Recurring" {
			t.Fatalf("expected unmapped count>=2 label on open column to promote, got %q", plan.mapping["Recurring"])
		}
		if plan.mapping["OneOff"] != "" {
			t.Fatalf("expected count==1 unmapped label on open column without fallback to drop, got %q", plan.mapping["OneOff"])
		}
		if !slices.Equal(plan.addedOptions, []string{"Recurring"}) {
			t.Fatalf("unexpected addedOptions: %v", plan.addedOptions)
		}
	})

	t.Run("sanitizeSelectLabel_enforces_24_runes_and_no_newlines", func(t *testing.T) {
		if got, ok := sanitizeSelectLabel("  第三方反代  "); !ok || got != "第三方反代" {
			t.Fatalf("valid label failed: %q %v", got, ok)
		}
		if _, ok := sanitizeSelectLabel("line1\nline2"); ok {
			t.Fatal("newline label must be rejected")
		}
		if _, ok := sanitizeSelectLabel("一二三四五六七八九十一二三四五六七八九十一二三四五"); ok {
			t.Fatal("25-rune label must be rejected")
		}
		if got, ok := sanitizeSelectLabel("一二三四五六七八九十一二三四五六七八九十一二三四"); !ok || len([]rune(got)) != 24 {
			t.Fatalf("exact 24-rune label must be accepted: %q %v", got, ok)
		}
	})
}

type taxonomyStubChannels struct {
	ch       model.Channel
	sess     model.Session
	messages []model.Message
}

func (s *taxonomyStubChannels) GetChannel(context.Context, string) (model.Channel, error) {
	return s.ch, nil
}

func (s *taxonomyStubChannels) GetSession(context.Context, base.ChannelID, string) (model.Session, error) {
	return s.sess, nil
}

func (s *taxonomyStubChannels) ListMessages(_ context.Context, _ base.ChannelID, _ model.MessageQuery) (model.MessagePage, error) {
	return model.MessagePage{Items: s.messages}, nil
}

type taxonomyStubModels struct{}

func (taxonomyStubModels) SelectModel(context.Context, string, llm.Requirements) (llm.ResolvedModel, error) {
	return llm.ResolvedModel{
		ModelID:  "mock-model",
		Protocol: llm.ProtocolCompletions,
		Info:     llm.ModelInfo{Kind: llm.KindLLM},
	}, nil
}

type taxonomyFuncLLM func(ctx context.Context, req llm.Request) (llm.Response, error)

func (f taxonomyFuncLLM) Generate(ctx context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
	return f(ctx, req)
}

func TestTaxonomySameAnchorMergeClearsStalePending(t *testing.T) {
	t.Parallel()

	t.Run("superseded_only_pending_row_skips_stage_b", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			ch, err := store.EnsureChannel(t.Context(), "discord", "tax-merge-skip")
			if err != nil {
				t.Fatal(err)
			}

			tablePath := "/collections/Discord/TaxF1/MergeSkip"
			createBody := fmt.Sprintf(`{
				"path": %q,
				"fields": [
					{"name": "主题", "kind": "text", "primary": true},
					{"name": "类别", "kind": "select", "config": {"options": [{"name": "工具链"}, {"name": "其他"}]}},
					{"name": "标签", "kind": "multiSelect", "config": {"options": [{"name": "热门"}, {"name": "其他"}]}},
					{"name": "message", "kind": "message"}
				]
			}`, tablePath)
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable: %+v %v", res, err)
			}

			t0 := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
			msgs := []model.Message{
				{ChannelID: ch.ID, SessionID: "s1", ID: "m1", Time: t0, SenderID: "u1", SenderName: "Alice", Type: "text", Content: "Tooling update"},
			}

			var stageBCalls atomic.Int32
			llmStub := taxonomyFuncLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				if strings.Contains(req.Instructions, "consolidating divergent category labels") {
					stageBCalls.Add(1)
					return llm.Response{
						Status: "completed",
						Text:   `{"fields":[{"field":"类别","mappings":[{"source":"新发散","action":"new","target":"新主题"}]}]}`,
					}, nil
				}
				return llm.Response{
					Status: "completed",
					Text: `{
						"chunkSummary": "Same-anchor superseded write.",
						"items": [
							{"主题": "old", "类别": "新发散", "标签": ["热门", "发散标签"], "message": "#1"},
							{"主题": "new", "类别": "工具链", "标签": ["热门"], "message": "#1"}
						]
					}`,
				}, nil
			})

			svc := New(
				&taxonomyStubChannels{ch: ch, sess: model.Session{ID: "s1", ChannelID: ch.ID, Name: "Room"}, messages: msgs},
				taxonomyStubModels{}, llmStub, ws, nil, nil,
			)
			out, err := svc.Map(adminCtx, MapInput{
				ChannelID: ch.ID,
				SessionID: "s1",
				Start:     t0.Add(-time.Minute).Format(time.RFC3339),
				End:       t0.Add(time.Hour).Format(time.RFC3339),
				Prompt:    "Extract topics",
				Table:     tablePath,
			})
			if err != nil {
				t.Fatalf("Map: %v", err)
			}
			if stageBCalls.Load() != 0 {
				t.Fatalf("expected Stage B to be skipped when only pending label was superseded, got %d calls", stageBCalls.Load())
			}

			targetJSON, _ := json.Marshal(tablePath)
			page, err := ws.Rows(adminCtx, targetJSON, jsontext.Value(`{"keys":"name","compact":true}`))
			if err != nil || len(page.Items) != 1 {
				t.Fatalf("Rows: len=%d err=%v", len(page.Items), err)
			}
			var title, cat string
			var tags []string
			_ = json.Unmarshal(page.Items[0].Values["主题"], &title)
			_ = json.Unmarshal(page.Items[0].Values["类别"], &cat)
			_ = json.Unmarshal(page.Items[0].Values["标签"], &tags)
			if title != "new" || cat != "工具链" || !slices.Equal(tags, []string{"热门"}) {
				t.Fatalf("merged row = (主题=%q, 类别=%q, 标签=%v), want (new, 工具链, [热门])", title, cat, tags)
			}
			if stat := out.FieldStats["类别"]; stat.Coerced != 0 || len(stat.RawLabels) != 0 {
				t.Fatalf("superseded 类别 stat should have Coerced=0 and empty RawLabels, got %+v", stat)
			}
			if stat := out.FieldStats["标签"]; stat.Coerced != 0 || len(stat.RawLabels) != 0 {
				t.Fatalf("superseded 标签 stat should have Coerced=0 and empty RawLabels, got %+v", stat)
			}
		})
	})

	t.Run("merged_matched_row_survives_stage_b_while_sibling_consolidates", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			ch, err := store.EnsureChannel(t.Context(), "discord", "tax-merge-sibling")
			if err != nil {
				t.Fatal(err)
			}

			tablePath := "/collections/Discord/TaxF1/MergeSibling"
			createBody := fmt.Sprintf(`{
				"path": %q,
				"fields": [
					{"name": "主题", "kind": "text", "primary": true},
					{"name": "类别", "kind": "select", "config": {"options": [{"name": "工具链"}, {"name": "其他"}]}},
					{"name": "message", "kind": "message"}
				]
			}`, tablePath)
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable: %+v %v", res, err)
			}

			t0 := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
			msgs := []model.Message{
				{ChannelID: ch.ID, SessionID: "s1", ID: "m1", Time: t0, SenderID: "u1", SenderName: "Alice", Type: "text", Content: "Tooling discussion"},
				{ChannelID: ch.ID, SessionID: "s1", ID: "m2", Time: t0.Add(time.Minute), SenderID: "u2", SenderName: "Bob", Type: "text", Content: "New theme discussion"},
			}

			var stageBInput string
			llmStub := taxonomyFuncLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				if strings.Contains(req.Instructions, "consolidating divergent category labels") {
					stageBInput = req.Messages[0].Text()
					return llm.Response{
						Status: "completed",
						Text: `{"fields":[{"field":"类别","mappings":[
							{"source":"新发散","action":"new","target":"错误新主题"},
							{"source":"真实发散","action":"new","target":"新主题"}
						]}]}`,
					}, nil
				}
				return llm.Response{
					Status: "completed",
					Text: `{
						"chunkSummary": "Merged anchor plus sibling divergent row.",
						"items": [
							{"主题": "old", "类别": "新发散", "message": "#1"},
							{"主题": "new", "类别": "工具链", "message": "#1"},
							{"主题": "sibling", "类别": "真实发散", "message": "#2"}
						]
					}`,
				}, nil
			})

			svc := New(
				&taxonomyStubChannels{ch: ch, sess: model.Session{ID: "s1", ChannelID: ch.ID, Name: "Room"}, messages: msgs},
				taxonomyStubModels{}, llmStub, ws, nil, nil,
			)
			out, err := svc.Map(adminCtx, MapInput{
				ChannelID: ch.ID,
				SessionID: "s1",
				Start:     t0.Add(-time.Minute).Format(time.RFC3339),
				End:       t0.Add(time.Hour).Format(time.RFC3339),
				Prompt:    "Extract topics",
				Table:     tablePath,
			})
			if err != nil {
				t.Fatalf("Map: %v", err)
			}
			if strings.Contains(stageBInput, "新发散") {
				t.Fatalf("Stage B input must not include superseded label 新发散: %s", stageBInput)
			}
			if !strings.Contains(stageBInput, "真实发散") {
				t.Fatalf("Stage B input missing surviving label 真实发散: %s", stageBInput)
			}

			targetJSON, _ := json.Marshal(tablePath)
			page, err := ws.Rows(adminCtx, targetJSON, jsontext.Value(`{"keys":"name","compact":true}`))
			if err != nil || len(page.Items) != 2 {
				t.Fatalf("Rows: len=%d err=%v", len(page.Items), err)
			}
			byTitle := map[string]string{}
			for _, it := range page.Items {
				var title, cat string
				_ = json.Unmarshal(it.Values["主题"], &title)
				_ = json.Unmarshal(it.Values["类别"], &cat)
				byTitle[title] = cat
			}
			if byTitle["new"] != "工具链" {
				t.Fatalf("merged row 主题=new 类别 = %q, want 工具链 (Stage B must not overwrite)", byTitle["new"])
			}
			if byTitle["sibling"] != "新主题" {
				t.Fatalf("sibling row 类别 = %q, want 新主题", byTitle["sibling"])
			}
			if stat := out.FieldStats["类别"]; stat.Coerced != 1 || stat.ConvergedFrom != 1 {
				t.Fatalf("expected 类别 Coerced=1 ConvergedFrom=1, got %+v", stat)
			}
		})
	})
}

func TestTaxonomyCrossBatchSameRowUpdateClearsStalePending(t *testing.T) {
	t.Parallel()

	t.Run("existing_by_uri_anchor_update", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			ch, err := store.EnsureChannel(t.Context(), "discord", "tax-batch-uri")
			if err != nil {
				t.Fatal(err)
			}

			tablePath := "/collections/Discord/TaxF1/BatchURI"
			createBody := fmt.Sprintf(`{
				"path": %q,
				"fields": [
					{"name": "主题", "kind": "text", "primary": true},
					{"name": "类别", "kind": "select", "config": {"options": [{"name": "工具链"}, {"name": "其他"}]}},
					{"name": "message", "kind": "message"}
				]
			}`, tablePath)
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable: %+v %v", res, err)
			}

			var stageBInput string
			llmStub := taxonomyFuncLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				stageBInput = req.Messages[0].Text()
				return llm.Response{
					Status: "completed",
					Text: `{"fields":[{"field":"类别","mappings":[
						{"source":"旧发散A","action":"new","target":"错误主题A"},
						{"source":"真实发散B","action":"new","target":"新主题B"}
					]}]}`,
				}, nil
			})
			svc := New(nil, taxonomyStubModels{}, llmStub, ws, nil, nil)
			tbl, err := svc.loadTableSchema(adminCtx, tablePath)
			if err != nil {
				t.Fatalf("loadTableSchema: %v", err)
			}
			st := newTableWriteState(tbl, nil, nil, false, time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC))
			msgA := uri.FormatMessageURI(string(ch.ID), "s1", "m1")
			msgB := uri.FormatMessageURI(string(ch.ID), "s1", "m2")

			batch1 := []map[string]jsontext.Value{
				{"主题": jsontext.Value(`"A-v1"`), "类别": jsontext.Value(`"旧发散A"`), "message": jsontext.Value(fmt.Sprintf("%q", msgA))},
				{"主题": jsontext.Value(`"B-v1"`), "类别": jsontext.Value(`"真实发散B"`), "message": jsontext.Value(fmt.Sprintf("%q", msgB))},
			}
			if err := svc.commitTableItems(adminCtx, st, ch.ID, batch1, nil); err != nil {
				t.Fatalf("commit batch1: %v", err)
			}
			rowA := st.existingByURI[msgA]
			if rowA == "" {
				t.Fatalf("expected existingByURI to record rowA")
			}

			batch2 := []map[string]jsontext.Value{
				{"主题": jsontext.Value(`"A-v2"`), "类别": jsontext.Value(`"工具链"`), "message": jsontext.Value(fmt.Sprintf("%q", msgA))},
			}
			if err := svc.commitTableItems(adminCtx, st, ch.ID, batch2, nil); err != nil {
				t.Fatalf("commit batch2: %v", err)
			}
			if _, stillPending := st.pendingRawLabels[rowA]; stillPending {
				t.Fatalf("rowA must be removed from pendingRawLabels after matched overwrite, got %+v", st.pendingRawLabels[rowA])
			}
			if !slices.Equal(st.stageASelectValues[rowA]["类别"], []string{"工具链"}) {
				t.Fatalf("stageASelectValues[rowA][类别] = %v, want [工具链]", st.stageASelectValues[rowA]["类别"])
			}

			var out MapOutput
			resolved, _ := (taxonomyStubModels{}).SelectModel(adminCtx, "", llm.Requirements{})
			svc.consolidateTableTaxonomy(adminCtx, resolved, st, &out)
			if strings.Contains(stageBInput, "旧发散A") {
				t.Fatalf("Stage B input must not include cleared label 旧发散A: %s", stageBInput)
			}

			targetJSON, _ := json.Marshal(tablePath)
			page, err := ws.Rows(adminCtx, targetJSON, jsontext.Value(`{"keys":"name","compact":true}`))
			if err != nil || len(page.Items) != 2 {
				t.Fatalf("Rows: len=%d err=%v", len(page.Items), err)
			}
			byTitle := map[string]string{}
			for _, it := range page.Items {
				var title, cat string
				_ = json.Unmarshal(it.Values["主题"], &title)
				_ = json.Unmarshal(it.Values["类别"], &cat)
				byTitle[title] = cat
			}
			if byTitle["A-v2"] != "工具链" {
				t.Fatalf("row A-v2 类别 = %q, want 工具链", byTitle["A-v2"])
			}
			if byTitle["B-v1"] != "新主题B" {
				t.Fatalf("row B-v1 类别 = %q, want 新主题B", byTitle["B-v1"])
			}
			stats := st.buildFieldStats()
			if catStat := stats["类别"]; catStat.Coerced != 1 || catStat.ConvergedFrom != 1 {
				t.Fatalf("expected 类别 Coerced=1 ConvergedFrom=1, got %+v", catStat)
			}
		})
	})

	t.Run("explicit_match_upsert_row_id_alignment_and_clear", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			ch, err := store.EnsureChannel(t.Context(), "discord", "tax-batch-match")
			if err != nil {
				t.Fatal(err)
			}

			tablePath := "/collections/Discord/TaxF1/BatchMatch"
			createBody := fmt.Sprintf(`{
				"path": %q,
				"fields": [
					{"name": "键", "kind": "text", "primary": true},
					{"name": "主题", "kind": "text"},
					{"name": "类别", "kind": "select", "config": {"options": [{"name": "工具链"}, {"name": "其他"}]}}
				]
			}`, tablePath)
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable: %+v %v", res, err)
			}

			var stageBInput string
			llmStub := taxonomyFuncLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				stageBInput = req.Messages[0].Text()
				return llm.Response{
					Status: "completed",
					Text: `{"fields":[{"field":"类别","mappings":[
						{"source":"旧发散A","action":"new","target":"错误主题A"},
						{"source":"真实发散B","action":"new","target":"新主题B"}
					]}]}`,
				}, nil
			})
			svc := New(nil, taxonomyStubModels{}, llmStub, ws, nil, nil)
			tbl, err := svc.loadTableSchema(adminCtx, tablePath)
			if err != nil {
				t.Fatalf("loadTableSchema: %v", err)
			}
			keyField, ok := resolveTableField(tbl, "键")
			if !ok {
				t.Fatalf("resolve 键 field failed")
			}
			st := newTableWriteState(tbl, []string{"键"}, []base.WorkspaceFieldID{keyField.ID}, false, time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC))

			batch1 := []map[string]jsontext.Value{
				{"键": jsontext.Value(`"kA"`), "主题": jsontext.Value(`"A-v1"`), "类别": jsontext.Value(`"旧发散A"`)},
				{"键": jsontext.Value(`"kB"`), "主题": jsontext.Value(`"B-v1"`), "类别": jsontext.Value(`"真实发散B"`)},
			}
			if err := svc.commitTableItems(adminCtx, st, ch.ID, batch1, nil); err != nil {
				t.Fatalf("commit batch1: %v", err)
			}
			if len(st.pendingRawLabels) != 2 {
				t.Fatalf("expected 2 distinct pending rows after batch1 match upsert, got %d", len(st.pendingRawLabels))
			}

			batch2 := []map[string]jsontext.Value{
				{"键": jsontext.Value(`"kA"`), "主题": jsontext.Value(`"A-v2"`), "类别": jsontext.Value(`"工具链"`)},
			}
			if err := svc.commitTableItems(adminCtx, st, ch.ID, batch2, nil); err != nil {
				t.Fatalf("commit batch2: %v", err)
			}
			if len(st.pendingRawLabels) != 1 {
				t.Fatalf("expected only row kB to remain pending after kA overwrite, got %d pending rows", len(st.pendingRawLabels))
			}

			var out MapOutput
			resolved, _ := (taxonomyStubModels{}).SelectModel(adminCtx, "", llm.Requirements{})
			svc.consolidateTableTaxonomy(adminCtx, resolved, st, &out)
			if strings.Contains(stageBInput, "旧发散A") {
				t.Fatalf("Stage B input must not include cleared label 旧发散A: %s", stageBInput)
			}

			targetJSON, _ := json.Marshal(tablePath)
			page, err := ws.Rows(adminCtx, targetJSON, jsontext.Value(`{"keys":"name","compact":true}`))
			if err != nil || len(page.Items) != 2 {
				t.Fatalf("Rows: len=%d err=%v", len(page.Items), err)
			}
			byKey := map[string]struct{ title, cat string }{}
			for _, it := range page.Items {
				var k, title, cat string
				_ = json.Unmarshal(it.Values["键"], &k)
				_ = json.Unmarshal(it.Values["主题"], &title)
				_ = json.Unmarshal(it.Values["类别"], &cat)
				byKey[k] = struct{ title, cat string }{title: title, cat: cat}
			}
			if byKey["kA"].title != "A-v2" || byKey["kA"].cat != "工具链" {
				t.Fatalf("row kA = %+v, want {title:A-v2 cat:工具链}", byKey["kA"])
			}
			if byKey["kB"].title != "B-v1" || byKey["kB"].cat != "新主题B" {
				t.Fatalf("row kB = %+v, want {title:B-v1 cat:新主题B}", byKey["kB"])
			}
			stats := st.buildFieldStats()
			if catStat := stats["类别"]; catStat.Coerced != 1 || catStat.ConvergedFrom != 1 {
				t.Fatalf("expected 类别 Coerced=1 ConvergedFrom=1, got %+v", catStat)
			}
		})
	})

	t.Run("cross_batch_only_pending_row_cleared_skips_stage_b", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			ch, err := store.EnsureChannel(t.Context(), "discord", "tax-batch-skip")
			if err != nil {
				t.Fatal(err)
			}

			tablePath := "/collections/Discord/TaxF1/BatchSkip"
			createBody := fmt.Sprintf(`{
				"path": %q,
				"fields": [
					{"name": "主题", "kind": "text", "primary": true},
					{"name": "类别", "kind": "select", "config": {"options": [{"name": "工具链"}, {"name": "其他"}]}},
					{"name": "message", "kind": "message"}
				]
			}`, tablePath)
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable: %+v %v", res, err)
			}

			var stageBCalls atomic.Int32
			llmStub := taxonomyFuncLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
				stageBCalls.Add(1)
				return llm.Response{Status: "completed", Text: `{"fields":[]}`}, nil
			})
			svc := New(nil, taxonomyStubModels{}, llmStub, ws, nil, nil)
			tbl, err := svc.loadTableSchema(adminCtx, tablePath)
			if err != nil {
				t.Fatalf("loadTableSchema: %v", err)
			}
			st := newTableWriteState(tbl, nil, nil, false, time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC))
			msgA := uri.FormatMessageURI(string(ch.ID), "s1", "m1")

			if err := svc.commitTableItems(adminCtx, st, ch.ID, []map[string]jsontext.Value{
				{"主题": jsontext.Value(`"A-v1"`), "类别": jsontext.Value(`"旧发散A"`), "message": jsontext.Value(fmt.Sprintf("%q", msgA))},
			}, nil); err != nil {
				t.Fatalf("commit batch1: %v", err)
			}
			if err := svc.commitTableItems(adminCtx, st, ch.ID, []map[string]jsontext.Value{
				{"主题": jsontext.Value(`"A-v2"`), "类别": jsontext.Value(`"工具链"`), "message": jsontext.Value(fmt.Sprintf("%q", msgA))},
			}, nil); err != nil {
				t.Fatalf("commit batch2: %v", err)
			}

			var out MapOutput
			resolved, _ := (taxonomyStubModels{}).SelectModel(adminCtx, "", llm.Requirements{})
			svc.consolidateTableTaxonomy(adminCtx, resolved, st, &out)
			if stageBCalls.Load() != 0 {
				t.Fatalf("expected Stage B to be skipped when all pending rows were cleared, got %d calls", stageBCalls.Load())
			}
			if st.hasPendingRawLabels() {
				t.Fatalf("expected hasPendingRawLabels() == false after clearing only pending row")
			}
		})
	})
}
