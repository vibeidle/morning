package workspace

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"slices"
	"strings"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace/table"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func TestWave2B2RecordPageCRUDValidationAndSanitize(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		id, def := f.table("/data/w2b2-rp.data", `{
			"name":"Issues",
			"fields":[
				{"name":"Title","kind":"text","primary":true},
				{"name":"Status","kind":"select","config":{"options":[{"name":"Open"},{"name":"Done"}]}},
				{"name":"Priority","kind":"number"},
				{"name":"Notes","kind":"text"},
				{"name":"Summary","kind":"text"},
				{"name":"Owner","kind":"text"}
			]
		}`)
		byName := map[string]base.WorkspaceFieldID{}
		for _, field := range def.Fields {
			byName[field.Name] = field.ID
		}

		f.fieldCommit(id, f.edits(id, record{
			"op": "tableSettings",
			"recordPage": record{
				"mode":             "center_modal",
				"preset":           "doc_first",
				"titleFieldID":     byName["Summary"],
				"titleSize":        "large",
				"followViewHidden": true,
				"showBacklinks":    false,
				"showPlugins":      true,
				"sections": []record{
					{
						"id":        "sec-header",
						"title":     "",
						"direction": "horizontal",
						"align":     "stretch",
						"columns":   2,
						"collapsed": true,
						"fieldIDs":  []base.WorkspaceFieldID{byName["Status"], byName["Priority"]},
					},
					{
						"title":         "",
						"showTitle":     false,
						"direction":     "vertical",
						"columns":       1,
						"labelPosition": "top",
						"tone":          "muted",
						"bordered":      true,
						"collapsed":     true,
						"fieldIDs":      []base.WorkspaceFieldID{byName["Notes"], byName["Status"]},
					},
					{
						"id":            "sec-extra",
						"title":         "Extra",
						"titleSize":     "lg",
						"columns":       2,
						"showFieldName": true,
						"showFieldIcon": false,
						"collapsed":     true,
						"fieldIDs":      []base.WorkspaceFieldID{byName["Owner"]},
					},
				},
			},
		}), "")

		got := f.definition(id)
		if got.RecordPage == nil {
			t.Fatalf("expected RecordPage on TableRead")
		}
		if got.RecordPage.Mode != "center_modal" ||
			got.RecordPage.Preset != "doc_first" ||
			got.RecordPage.TitleFieldID != byName["Summary"] ||
			got.RecordPage.TitleSize != "large" ||
			!got.RecordPage.FollowViewHidden ||
			len(got.RecordPage.Sections) != 3 ||
			got.RecordPage.ShowBacklinks == nil || *got.RecordPage.ShowBacklinks != false ||
			got.RecordPage.ShowPlugins == nil || *got.RecordPage.ShowPlugins != true {
			t.Fatalf("unexpected RecordPage: %+v", got.RecordPage)
		}
		sec0 := got.RecordPage.Sections[0]
		if sec0.ID != "sec-header" || sec0.Direction != "horizontal" || sec0.Align != "stretch" || sec0.Columns != 1 || sec0.Collapsed || sec0.ShowTitle == nil || *sec0.ShowTitle {
			t.Fatalf("expected horizontal empty-title section normalized, got %+v", sec0)
		}
		sec1 := got.RecordPage.Sections[1]
		if sec1.ID == "" || sec1.Title != "" || sec1.LabelPosition != "top" || sec1.Tone != "muted" || !sec1.Bordered || sec1.Collapsed || !slices.Equal(sec1.FieldIDs, []base.WorkspaceFieldID{byName["Notes"]}) {
			t.Fatalf("expected auto-id, deduped fieldIDs, forced collapsed=false on sec1, got %+v", sec1)
		}
		sec2 := got.RecordPage.Sections[2]
		if sec2.Title != "Extra" || sec2.TitleSize != "lg" || sec2.Columns != 2 || !sec2.Collapsed || sec2.ShowFieldIcon == nil || *sec2.ShowFieldIcon {
			t.Fatalf("unexpected sec2: %+v", sec2)
		}

		f.fieldCommit(id, f.edits(id, record{
			"op":         "tableSettings",
			"recordPage": got.RecordPage,
		}), "")
		roundTrip := f.definition(id)
		if roundTrip.RecordPage == nil || len(roundTrip.RecordPage.Sections) != 3 || roundTrip.RecordPage.Sections[1].ID != sec1.ID {
			t.Fatalf("expected GET->PATCH round-trip idempotency, got %+v", roundTrip.RecordPage)
		}

		badCases := []struct {
			name string
			rp   record
		}{
			{"invalid mode", record{"mode": "floating_window"}},
			{"invalid preset", record{"preset": "kanban_card"}},
			{"invalid titleSize", record{"titleSize": "huge"}},
			{"invalid direction", record{"sections": []record{{"id": "s1", "title": "S", "direction": "diagonal", "fieldIDs": []base.WorkspaceFieldID{}}}}},
			{"invalid align", record{"sections": []record{{"id": "s1", "title": "S", "direction": "horizontal", "align": "center", "fieldIDs": []base.WorkspaceFieldID{}}}}},
			{"invalid labelPosition", record{"sections": []record{{"id": "s1", "title": "S", "labelPosition": "bottom", "fieldIDs": []base.WorkspaceFieldID{}}}}},
			{"invalid tone", record{"sections": []record{{"id": "s1", "title": "S", "tone": "neon", "fieldIDs": []base.WorkspaceFieldID{}}}}},
			{"invalid columns", record{"sections": []record{{"id": "s1", "title": "S", "columns": 3, "fieldIDs": []base.WorkspaceFieldID{byName["Summary"]}}}}},
			{"unknown titleFieldID", record{"titleFieldID": "fld_missing"}},
			{"too many sections", func() record {
				secs := make([]record, 21)
				for i := range secs {
					secs[i] = record{"id": "s-" + string(rune('a'+i)), "title": "T", "columns": 1, "fieldIDs": []base.WorkspaceFieldID{}}
				}
				return record{"sections": secs}
			}()},
		}
		for _, tc := range badCases {
			_, res, err := f.s.EditFields(f.ctx, wire(t, id), wire(t, f.edits(id, record{
				"op":         "tableSettings",
				"recordPage": tc.rp,
			})), "")
			if err == nil && (res == nil || res.Status == "committed") {
				t.Fatalf("case %q: expected rejection, got committed %+v", tc.name, res)
			}
		}

		previewRemoveTitle := f.fieldPreview(id, f.edits(id, record{"op": "remove", "field": byName["Summary"]}))
		if !slices.ContainsFunc(previewRemoveTitle.RecordPage, func(e model.RecordPageEffect) bool {
			return e.Part == "titleFieldID" && e.FieldID == byName["Summary"] && e.Effect == "clear"
		}) {
			t.Fatalf("expected RecordPage titleFieldID impact on deleting Summary, got %+v", previewRemoveTitle.RecordPage)
		}
		previewRemoveSecField := f.fieldPreview(id, f.edits(id, record{"op": "remove", "field": byName["Owner"]}))
		if !slices.ContainsFunc(previewRemoveSecField.RecordPage, func(e model.RecordPageEffect) bool {
			return e.Part == "section" && e.SectionID == "sec-extra" && e.FieldID == byName["Owner"] && e.Effect == "remove"
		}) {
			t.Fatalf("expected RecordPage section impact on deleting Owner, got %+v", previewRemoveSecField.RecordPage)
		}

		f.fieldCommit(id, f.edits(id, record{"op": "remove", "field": byName["Summary"]}), "")
		f.fieldCommit(id, f.edits(id, record{"op": "remove", "field": byName["Status"]}), "")
		f.fieldCommit(id, f.edits(id, record{"op": "remove", "field": byName["Owner"]}), "")
		afterDelete := f.definition(id)
		if afterDelete.RecordPage.TitleFieldID != "" {
			t.Fatalf("deleted TitleFieldID Summary should have been healed to empty, got %q", afterDelete.RecordPage.TitleFieldID)
		}
		if slices.Contains(afterDelete.RecordPage.Sections[0].FieldIDs, byName["Status"]) {
			t.Fatalf("deleted field Status still in Sections[0]: %v", afterDelete.RecordPage.Sections[0].FieldIDs)
		}
		if slices.Contains(afterDelete.RecordPage.Sections[2].FieldIDs, byName["Owner"]) {
			t.Fatalf("deleted field Owner still in Sections[2]: %v", afterDelete.RecordPage.Sections[2].FieldIDs)
		}

		f.fieldCommit(id, f.edits(id, record{"op": "tableSettings", "recordPage": nil}), "")
		if afterReset := f.definition(id); afterReset.RecordPage != nil {
			t.Fatalf("expected RecordPage nil after reset, got %+v", afterReset.RecordPage)
		}

		f.s.SetAutoIndexPolicy(AutoIndexPolicy{MaxGlobalIndexes: 64, MaxTableIndexes: 6, MinTableRows: 0})
		if err := f.s.ReconcileAutoIndexes(f.ctx, id, []AutoIndexCandidate{{FieldID: byName["Priority"], Priority: AutoIndexPriorityMatch}}); err != nil {
			t.Fatalf("ReconcileAutoIndexes: %v", err)
		}
		withAuto := f.definition(id)
		if len(withAuto.AutoIndexes) != 1 || withAuto.AutoIndexes[0].FieldID != byName["Priority"] {
			t.Fatalf("expected AutoIndexes containing Priority, got %+v", withAuto.AutoIndexes)
		}
	})
}

func TestWave2B2ViewPresentationUIRevZeroQueryRevBump(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		id, def := f.table("/data/w2b2-view-pres.data", `{
			"name":"Metrics",
			"fields":[
				{"name":"Name","kind":"text","primary":true},
				{"name":"Amount","kind":"number"},
				{"name":"Score","kind":"number"}
			]
		}`)
		nameID := def.Fields[0].ID
		amountID := def.Fields[1].ID
		scoreID := def.Fields[2].ID

		v0 := f.definition(id).DefaultView
		origQueryRev := v0.QueryRev
		origETag := v0.ViewETag

		res, err := f.s.UpdateView(f.ctx, wire(t, id), v0.View.ID, wire(t, record{
			"ifViewETag":    v0.ViewETag,
			"rowHeight":     "tall",
			"frozenFieldID": amountID,
		}), "")
		if err != nil || res.Status != "committed" {
			t.Fatalf("UpdateView presentation failed: %+v %v", res, err)
		}
		v1 := f.definition(id).DefaultView
		if v1.ViewETag == origETag {
			t.Fatalf("expected ViewETag to bump after presentation update, stayed %q", v1.ViewETag)
		}
		if v1.QueryRev != origQueryRev {
			t.Fatalf("presentation update bumped QueryRev from %q to %q (violates uiRev-only invariant)", origQueryRev, v1.QueryRev)
		}
		if v1.View.RowHeight != "tall" || v1.View.FrozenFieldID != amountID {
			t.Fatalf("unexpected view presentation fields: %+v", v1.View)
		}

		res, err = f.s.UpdateView(f.ctx, wire(t, id), v1.View.ID, wire(t, record{
			"ifViewETag":    v1.ViewETag,
			"frozenFieldID": "",
		}), "")
		if err != nil || res.Status != "committed" {
			t.Fatalf("clear frozenFieldID failed: %+v %v", res, err)
		}
		v2 := f.definition(id).DefaultView
		if v2.View.FrozenFieldID != "" {
			t.Fatalf("expected empty FrozenFieldID, got %q", v2.View.FrozenFieldID)
		}
		if v2.QueryRev != origQueryRev {
			t.Fatalf("clearing frozenFieldID bumped QueryRev from %q to %q", origQueryRev, v2.QueryRev)
		}

		res, err = f.s.UpdateView(f.ctx, wire(t, id), v2.View.ID, wire(t, record{
			"ifViewETag":    v2.ViewETag,
			"frozenFieldID": scoreID,
		}), "")
		if err != nil || res.Status != "committed" {
			t.Fatalf("refreeze Score failed: %+v %v", res, err)
		}
		f.fieldCommit(id, f.edits(id, record{"op": "remove", "field": scoreID}), "")
		v3 := f.definition(id).DefaultView
		if v3.View.FrozenFieldID != "" {
			t.Fatalf("expected FrozenFieldID cleared when frozen field deleted, got %q", v3.View.FrozenFieldID)
		}

		res, err = f.s.UpdateView(f.ctx, wire(t, id), v3.View.ID, wire(t, record{
			"ifViewETag": v3.ViewETag,
			"sort":       []model.TableSort{{Field: string(nameID), Desc: true}},
		}), "")
		if err != nil || res.Status != "committed" {
			t.Fatalf("sort update failed: %+v %v", res, err)
		}
		v4 := f.definition(id).DefaultView
		if v4.QueryRev == v3.QueryRev {
			t.Fatalf("expected sort update to bump QueryRev, stayed %q", v4.QueryRev)
		}
	})
}

func TestLegacyRecordPageStoredKeysUpgradeOnReadAndPurgeOnPatch(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		id, def := f.table("/data/w2b2-legacy-rp.data", `{
			"name":"LegacyIssues",
			"fields":[
				{"name":"Title","kind":"text","primary":true},
				{"name":"Status","kind":"select","config":{"options":[{"name":"Open"},{"name":"Done"}]}},
				{"name":"Priority","kind":"number"},
				{"name":"Notes","kind":"text"},
				{"name":"Owner","kind":"text"}
			]
		}`)
		byName := map[string]base.WorkspaceFieldID{}
		for _, field := range def.Fields {
			byName[field.Name] = field.ID
		}

		if _, err := table.Create("/data/reject-legacy.data", jsontext.Value(`{
			"name":"RejectLegacy",
			"fields":[{"name":"Title","kind":"text","primary":true}],
			"recordPage":{"showPluginPanels":false}
		}`), nil); err == nil {
			t.Fatalf("expected table.Create to reject legacy showPluginPanels key")
		}

		inserted := mustStatus(t, f.batch("", insert(id, record{"Title": "Row One", "Notes": "Original body"})), "")
		rowID := inserted.RowID

		err := store.WorkspaceWrite(f.ctx, func(tx *db.WorkspaceTx) error {
			stored, err := tx.Definition(id)
			if err != nil {
				return err
			}
			var raw map[string]any
			if err := json.Unmarshal(stored.Definition.Bytes(), &raw); err != nil {
				return err
			}
			raw["recordPage"] = map[string]any{
				"mode":             "center_modal",
				"showPluginPanels": false,
				"headerFieldIDs":   []string{string(byName["Status"]), "fld_deleted_legacy", string(byName["Owner"])},
				"bodyFieldID":      string(byName["Notes"]),
				"sections": []map[string]any{
					{
						"id":       "sec_1",
						"title":    "Main",
						"fieldIDs": []string{string(byName["Owner"]), string(byName["Priority"])},
					},
				},
			}
			encoded, err := json.Marshal(raw)
			if err != nil {
				return err
			}
			parsed, err := sqltype.ParseJSON(encoded)
			if err != nil {
				return err
			}
			stored.Definition = parsed
			return tx.UpdateWorkspaceDefinition(stored)
		})
		if err != nil {
			t.Fatalf("inject legacy recordPage JSON: %v", err)
		}

		opened := f.definition(id)
		if opened.RecordPage == nil {
			t.Fatalf("expected upgraded RecordPage, got nil")
		}
		if opened.RecordPage.Mode != "center_modal" {
			t.Fatalf("expected mode center_modal, got %q", opened.RecordPage.Mode)
		}
		if opened.RecordPage.ShowPlugins == nil || *opened.RecordPage.ShowPlugins {
			t.Fatalf("expected ShowPlugins=false from legacy showPluginPanels, got %v", opened.RecordPage.ShowPlugins)
		}
		if len(opened.RecordPage.Sections) != 3 {
			t.Fatalf("expected 3 upgraded sections (header + existing + body), got %+v", opened.RecordPage.Sections)
		}
		hdr := opened.RecordPage.Sections[0]
		if hdr.Direction != "horizontal" || hdr.ShowTitle == nil || *hdr.ShowTitle || !slices.Equal(hdr.FieldIDs, []base.WorkspaceFieldID{byName["Status"]}) {
			t.Fatalf("unexpected upgraded header section: %+v", hdr)
		}
		existing := opened.RecordPage.Sections[1]
		if existing.ID != "sec_1" || existing.Title != "Main" || !slices.Equal(existing.FieldIDs, []base.WorkspaceFieldID{byName["Owner"], byName["Priority"]}) {
			t.Fatalf("unexpected preserved existing section: %+v", existing)
		}
		body := opened.RecordPage.Sections[2]
		if body.Direction != "vertical" || body.Columns != 1 || body.LabelPosition != "top" || body.ShowTitle == nil || *body.ShowTitle || !slices.Equal(body.FieldIDs, []base.WorkspaceFieldID{byName["Notes"]}) {
			t.Fatalf("unexpected upgraded body section: %+v", body)
		}

		page := f.page(id, record{"limit": 10})
		if len(page.Items) != 1 {
			t.Fatalf("read rows from legacy table failed: %+v", page)
		}
		mustStatus(t, f.batch("", update(id, rowID, record{"Notes": "Updated body"})), "")

		f.fieldCommit(id, f.edits(id, record{
			"op":         "tableSettings",
			"recordPage": record{"showPluginPanels": true},
		}), "invalid_field")
		f.fieldCommit(id, f.edits(id, record{
			"op":         "tableSettings",
			"recordPage": record{"bodyFieldID": byName["Notes"]},
		}), "invalid_field")
		f.fieldCommit(id, f.edits(id, record{
			"op":         "tableSettings",
			"recordPage": record{"headerFieldIDs": []base.WorkspaceFieldID{byName["Status"]}},
		}), "invalid_field")

		f.fieldCommit(id, f.edits(id, record{"op": "tableSettings", "name": "LegacyIssuesUpgraded"}), "")

		var storedAfter string
		err = store.WorkspaceRead(f.ctx, func(tx *db.WorkspaceTx) error {
			stored, err := tx.Definition(id)
			if err != nil {
				return err
			}
			storedAfter = string(stored.Definition.Bytes())
			return nil
		})
		if err != nil {
			t.Fatalf("read stored definition after patch: %v", err)
		}
		for _, legacyKey := range []string{"showPluginPanels", "bodyFieldID", "headerFieldIDs"} {
			if strings.Contains(storedAfter, legacyKey) {
				t.Fatalf("expected legacy key %q purged after PATCH, got %s", legacyKey, storedAfter)
			}
		}
		if !strings.Contains(storedAfter, `"showPlugins":false`) {
			t.Fatalf("expected canonical showPlugins:false in stored definition, got %s", storedAfter)
		}

		afterPatch := f.definition(id)
		f.fieldCommit(id, f.edits(id, record{"op": "tableSettings", "recordPage": afterPatch.RecordPage}), "")
		roundTripped := f.definition(id)
		if roundTripped.DefinitionETag != afterPatch.DefinitionETag {
			t.Fatalf("expected GET->PATCH round-trip idempotency, etag changed from %q to %q", afterPatch.DefinitionETag, roundTripped.DefinitionETag)
		}
	})
}
