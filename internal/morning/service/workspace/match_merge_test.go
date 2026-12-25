package workspace

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"sync"
	"testing"
	"uuid"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
)

func mustJSON(t *testing.T, v any) jsontext.Value {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return jsontext.Value(raw)
}

func TestOptionOpsMergeSingleAndMultiSelect(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)

		created, err := f.s.CreateTable(f.ctx, jsontext.Value(`{
			"path": "/data/merge_test",
			"fields": [
				{"name": "Title", "kind": "text", "primary": true},
				{"name": "Category", "kind": "select", "config": {"options": [{"name": "Bug"}, {"name": "Defect"}, {"name": "Feature"}]}},
				{"name": "Tags", "kind": "multiSelect", "config": {"options": [{"name": "UX"}, {"name": "UI"}, {"name": "API"}]}}
			]
		}`), uuid.NewV7().String())
		if err != nil || created.Status != "committed" {
			t.Fatalf("create table: %+v %v", created, err)
		}
		tid := created.Items[0].NodeID
		target := mustJSON(t, tid)

		ins, err := f.s.Insert(f.ctx, target, jsontext.Value(`{
			"rows": [
				{"Title": "R1", "Category": "Defect", "Tags": ["UI", "UX", "API"]},
				{"Title": "R2", "Category": "Bug", "Tags": ["UI"]},
				{"Title": "R3", "Category": "Feature", "Tags": ["API"]}
			]
		}`), uuid.NewV7().String())
		if err != nil || ins.Status != "committed" {
			t.Fatalf("insert rows: %+v %v", ins, err)
		}

		schema, err := f.s.ReadTable(f.ctx, target)
		if err != nil {
			t.Fatal(err)
		}
		var catField, tagsField model.TableFieldInfo
		for _, fld := range schema.Fields {
			switch fld.Name {
			case "Category":
				catField = fld
			case "Tags":
				tagsField = fld
			}
		}
		optID := func(fld model.TableFieldInfo, name string) base.WorkspaceOptionID {
			for _, o := range fld.Config.Options {
				if o.Name == name {
					return o.ID
				}
			}
			t.Fatalf("option %q not found in %s", name, fld.Name)
			return ""
		}
		bugID := optID(catField, "Bug")
		defectID := optID(catField, "Defect")
		uxID := optID(tagsField, "UX")
		uiID := optID(tagsField, "UI")
		apiID := optID(tagsField, "API")

		for _, tc := range []struct {
			name string
			op   map[string]any
		}{
			{"self-merge", map[string]any{"op": "merge", "id": bugID, "into": bugID}},
			{"unknown-source", map[string]any{"op": "merge", "id": "opt_missing", "into": bugID}},
			{"unknown-target", map[string]any{"op": "merge", "id": defectID, "into": "opt_missing"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				req := mustJSON(t, map[string]any{
					"ifDefinitionETag": schema.DefinitionETag,
					"ops": []any{map[string]any{
						"op":        "configure",
						"field":     catField.ID,
						"optionOps": []any{tc.op},
					}},
				})
				_, res, err := f.s.EditFields(f.ctx, target, req, uuid.NewV7().String())
				if err == nil && (res == nil || res.Status == "committed") {
					t.Fatalf("expected error for %s, got res=%+v", tc.name, res)
				}
			})
		}

		previewReq := mustJSON(t, map[string]any{
			"ifDefinitionETag": schema.DefinitionETag,
			"preview":          true,
			"ops": []any{
				map[string]any{
					"op":        "configure",
					"field":     catField.ID,
					"optionOps": []any{map[string]any{"op": "merge", "id": defectID, "into": bugID}},
				},
				map[string]any{
					"op":        "configure",
					"field":     tagsField.ID,
					"optionOps": []any{map[string]any{"op": "merge", "id": uiID, "into": uxID}},
				},
			},
		})
		impact, _, err := f.s.EditFields(f.ctx, target, previewReq, uuid.NewV7().String())
		if err != nil {
			t.Fatalf("preview merge: %v", err)
		}
		if impact.Counts.ClearCount != 0 || impact.RequiresClear {
			t.Fatalf("merge must be lossless (ClearCount==0, RequiresClear==false), got %+v", impact)
		}
		if impact.Counts.AffectedRows != 2 {
			t.Fatalf("expected 2 affected rows (R1, R2), got %+v", impact.Counts)
		}

		applyReq := mustJSON(t, map[string]any{
			"ifDefinitionETag": schema.DefinitionETag,
			"ops": []any{
				map[string]any{
					"op":        "configure",
					"field":     catField.ID,
					"optionOps": []any{map[string]any{"op": "merge", "id": defectID, "into": bugID}},
				},
				map[string]any{
					"op":        "configure",
					"field":     tagsField.ID,
					"optionOps": []any{map[string]any{"op": "merge", "id": uiID, "into": uxID}},
				},
			},
		})
		_, res, err := f.s.EditFields(f.ctx, target, applyReq, uuid.NewV7().String())
		if err != nil || res == nil || res.Status != "committed" {
			t.Fatalf("apply merge: res=%+v err=%v", res, err)
		}

		afterSchema, err := f.s.ReadTable(f.ctx, target)
		if err != nil {
			t.Fatal(err)
		}
		for _, fld := range afterSchema.Fields {
			if fld.ID == catField.ID {
				if len(fld.Config.Options) != 2 {
					t.Fatalf("expected 2 options left in Category, got %+v", fld.Config.Options)
				}
			}
			if fld.ID == tagsField.ID {
				if len(fld.Config.Options) != 2 {
					t.Fatalf("expected 2 options left in Tags, got %+v", fld.Config.Options)
				}
			}
		}

		rows, err := f.s.Rows(f.ctx, target, jsontext.Value(`{"keys":"name"}`))
		if err != nil || len(rows.Items) != 3 {
			t.Fatalf("query rows: %+v %v", rows, err)
		}
		byTitle := map[string]map[string]jsontext.Value{}
		for _, r := range rows.Items {
			var title string
			_ = json.Unmarshal(r.Values["Title"], &title)
			byTitle[title] = r.Values
		}
		var r1Cat base.WorkspaceOptionID
		_ = json.Unmarshal(byTitle["R1"]["Category"], &r1Cat)
		if r1Cat != bugID {
			t.Fatalf("R1 Category = %q, want %q", r1Cat, bugID)
		}
		var r1Tags []base.WorkspaceOptionID
		_ = json.Unmarshal(byTitle["R1"]["Tags"], &r1Tags)
		if !slices.Equal(r1Tags, []base.WorkspaceOptionID{uxID, apiID}) {
			t.Fatalf("R1 Tags = %v, want deduplicated [%s %s]", r1Tags, uxID, apiID)
		}
		var r2Tags []base.WorkspaceOptionID
		_ = json.Unmarshal(byTitle["R2"]["Tags"], &r2Tags)
		if !slices.Equal(r2Tags, []base.WorkspaceOptionID{uxID}) {
			t.Fatalf("R2 Tags = %v, want [%s]", r2Tags, uxID)
		}
	})
}

func TestTableUpsertMatchSemanticsAndConcurrency(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)

		ch := model.Channel{
			ID:          base.NewChannelID(),
			Name:        "Work",
			ChannelType: "discord",
			AccountID:   "acct_match",
		}
		if err := h.Write().Create(&ch).Error; err != nil {
			t.Fatal(err)
		}
		if err := h.Write().Create(&model.Contact{ChannelID: ch.ID, ID: "alice", Name: "Alice"}).Error; err != nil {
			t.Fatal(err)
		}
		aliceURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "alice")
		sess1URI := uri.FormatSessionURI(string(ch.ID), "room_1")

		created, err := f.s.CreateTable(f.ctx, jsontext.Value(`{
			"path": "/data/match_test",
			"fields": [
				{"name": "Session", "kind": "session"},
				{"name": "Date", "kind": "date", "config": {"withTime": false}},
				{"name": "Owner", "kind": "identity"},
				{"name": "Status", "kind": "select", "config": {"options": [{"name": "Open"}, {"name": "Closed"}]}},
				{"name": "Summary", "kind": "text"},
				{"name": "Note", "kind": "text"},
				{"name": "Tags", "kind": "multiSelect", "config": {"options": [{"name": "A"}]}}
			]
		}`), uuid.NewV7().String())
		if err != nil || created.Status != "committed" {
			t.Fatalf("create table: %+v %v", created, err)
		}
		tid := created.Items[0].NodeID
		target := mustJSON(t, tid)

		legacyIns, err := f.s.Insert(f.ctx, target, mustJSON(t, map[string]any{
			"rows": []map[string]any{{
				"Session": sess1URI,
				"Date":    "2026-12-01",
				"Owner":   aliceURI,
				"Status":  "Open",
				"Summary": "legacy summary",
				"Note":    "keep-me",
			}},
		}), uuid.NewV7().String())
		if err != nil || legacyIns.Status != "committed" {
			t.Fatalf("legacy insert: %+v %v", legacyIns, err)
		}
		legacyRowID := legacyIns.Items[0].RowID

		aiCtx := f.ctx
		up1, err := f.s.Insert(aiCtx, target, mustJSON(t, map[string]any{
			"match": []string{"Session", "Date"},
			"rows": []map[string]any{{
				"Session": sess1URI,
				"Date":    "2026-12-01",
				"Summary": "updated by ai",
			}},
		}), uuid.NewV7().String())
		if err != nil || up1.Status != "committed" {
			t.Fatalf("match upsert on legacy row: %+v %v", up1, err)
		}
		if up1.Items[0].RowID != legacyRowID {
			t.Fatalf("expected hit on legacy row %s, got %s", legacyRowID, up1.Items[0].RowID)
		}
		rows, err := f.s.Rows(f.ctx, target, jsontext.Value(`{"keys":"name"}`))
		if err != nil || len(rows.Items) != 1 {
			t.Fatalf("expected 1 row after match upsert, got %d (%v)", len(rows.Items), err)
		}
		var summary, note string
		_ = json.Unmarshal(rows.Items[0].Values["Summary"], &summary)
		_ = json.Unmarshal(rows.Items[0].Values["Note"], &note)
		if summary != "updated by ai" || note != "keep-me" {
			t.Fatalf("partial overwrite failed: summary=%q note=%q", summary, note)
		}

		uiUp, err := f.s.Update(f.ctx, target, mustJSON(t, map[string]any{
			"updates": []map[string]any{{
				"row": legacyRowID,
				"set": map[string]any{"Date": "2026-12-02"},
			}},
		}), uuid.NewV7().String())
		if err != nil || uiUp.Status != "committed" {
			t.Fatalf("ui edit: %+v %v", uiUp, err)
		}
		up2, err := f.s.Insert(aiCtx, target, mustJSON(t, map[string]any{
			"match": []string{"Session", "Date"},
			"rows": []map[string]any{
				{"Session": sess1URI, "Date": "2026-12-02", "Summary": "hit moved date"},
				{"Session": sess1URI, "Date": "2026-12-01", "Summary": "new row for dec 1"},
			},
		}), uuid.NewV7().String())
		if err != nil || up2.Status != "committed" {
			t.Fatalf("match after UI edit: %+v %v", up2, err)
		}
		if up2.Items[0].RowID != legacyRowID || up2.Items[1].RowID == legacyRowID {
			t.Fatalf("unexpected row IDs after UI edit: %+v (legacy=%s)", up2.Items, legacyRowID)
		}

		batchUp, err := f.s.Insert(f.ctx, target, mustJSON(t, map[string]any{
			"match": []string{"Session", "Date"},
			"rows": []map[string]any{
				{"Session": sess1URI, "Date": "2026-12-03", "Summary": "first", "Note": "from-first"},
				{"Session": sess1URI, "Date": "2026-12-03", "Summary": "second"},
			},
		}), uuid.NewV7().String())
		if err != nil || batchUp.Status != "committed" {
			t.Fatalf("batch dedup: %+v %v", batchUp, err)
		}
		if batchUp.Items[0].RowID != batchUp.Items[1].RowID {
			t.Fatalf("batch duplicates must merge into 1 row: %+v", batchUp.Items)
		}
		exact, err := f.s.Exact(f.ctx, target, mustJSON(t, map[string]any{"rows": []any{batchUp.Items[0].RowID}, "keys": "name"}))
		if err != nil || len(exact.Items) != 1 || exact.Items[0].Row == nil {
			t.Fatalf("exact read: %+v %v", exact, err)
		}
		_ = json.Unmarshal(exact.Items[0].Row.Values["Summary"], &summary)
		_ = json.Unmarshal(exact.Items[0].Row.Values["Note"], &note)
		if summary != "second" || note != "from-first" {
			t.Fatalf("batch sequential merge failed: summary=%q note=%q", summary, note)
		}

		for _, tc := range []struct {
			name string
			body map[string]any
		}{
			{"empty-match-array", map[string]any{"match": []string{}, "rows": []map[string]any{{"Summary": "x"}}}},
			{"unknown-match-field", map[string]any{"match": []string{"NoSuchField"}, "rows": []map[string]any{{"Summary": "x"}}}},
			{"multiselect-match-field", map[string]any{"match": []string{"Tags"}, "rows": []map[string]any{{"Tags": []string{"A"}}}}},
			{"missing-match-value", map[string]any{"match": []string{"Date"}, "rows": []map[string]any{{"Summary": "x"}}}},
			{"null-match-value", map[string]any{"match": []string{"Date"}, "rows": []map[string]any{{"Date": nil, "Summary": "x"}}}},
			{"empty-string-match-value", map[string]any{"match": []string{"Summary"}, "rows": []map[string]any{{"Summary": ""}}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				res, err := f.s.Insert(f.ctx, target, mustJSON(t, tc.body), uuid.NewV7().String())
				if err == nil && res.Status == "committed" {
					t.Fatalf("expected validation error for %s, got committed %+v", tc.name, res)
				}
			})
		}

		dupIns, err := f.s.Insert(f.ctx, target, mustJSON(t, map[string]any{
			"rows": []map[string]any{
				{"Session": sess1URI, "Date": "2026-12-09", "Summary": "dup1"},
				{"Session": sess1URI, "Date": "2026-12-09", "Summary": "dup2"},
			},
		}), uuid.NewV7().String())
		if err != nil || dupIns.Status != "committed" {
			t.Fatalf("seed duplicates: %+v %v", dupIns, err)
		}
		ambRes, ambErr := f.s.Insert(f.ctx, target, mustJSON(t, map[string]any{
			"match": []string{"Session", "Date"},
			"rows":  []map[string]any{{"Session": sess1URI, "Date": "2026-12-09", "Summary": "clash"}},
		}), uuid.NewV7().String())
		failure := business(ambErr)
		if failure == nil {
			failure = ambRes.Error
		}
		if failure == nil || failure.Code != "ambiguous_match" {
			t.Fatalf("expected ambiguous_match error, got err=%v res=%+v", ambErr, ambRes)
		}

		// 7. Concurrent match upserts on the same key must serialize via WorkspaceWrite and never duplicate rows.
		var wg sync.WaitGroup
		errs := make(chan error, 6)
		for i := range 6 {
			wg.Add(1)
			go func(n int) {
				defer wg.Done()
				r, e := f.s.Insert(f.ctx, target, mustJSON(t, map[string]any{
					"match": []string{"Session", "Date"},
					"rows":  []map[string]any{{"Session": sess1URI, "Date": "2026-12-10", "Summary": "concurrent"}},
				}), uuid.NewV7().String())
				if e != nil {
					errs <- e
					return
				}
				if r.Status != "committed" {
					errs <- r.Error
				}
			}(i)
		}
		wg.Wait()
		close(errs)
		for e := range errs {
			if e != nil {
				t.Fatalf("concurrent match upsert failed: %v", e)
			}
		}
		concRows, err := f.s.Rows(f.ctx, target, jsontext.Value(`{"filter":{"op":"eq","field":"Date","value":"2026-12-10"}}`))
		if err != nil {
			t.Fatal(err)
		}
		if len(concRows.Items) != 1 {
			t.Fatalf("concurrent match upserts created %d rows, want 1", len(concRows.Items))
		}
	})
}
