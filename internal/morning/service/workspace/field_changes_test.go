package workspace

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"uuid"

	"gorm.io/gorm"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
)

func (f writerFixture) fieldPreview(id base.WorkspaceNodeID, req record) *model.TableImpact {
	f.t.Helper()
	input := maps.Clone(req)
	input["preview"] = true
	impact, receipt, err := f.s.EditFields(f.ctx, wire(f.t, id), wire(f.t, input), "")
	if err != nil || impact == nil || receipt != nil {
		f.t.Fatalf("preview: %+v %+v %v", impact, receipt, err)
	}
	return impact
}

func (f writerFixture) definition(ref any) model.TableRead {
	f.t.Helper()
	out, err := f.s.ReadTable(f.ctx, wire(f.t, ref))
	if err != nil {
		f.t.Fatal(err)
	}
	return out
}
func (f writerFixture) edits(id base.WorkspaceNodeID, ops ...record) record {
	return record{"ifDefinitionETag": f.definition(id).DefinitionETag, "ops": ops}
}
func confirmation(input record, impact *model.TableImpact, clear bool) record {
	req := maps.Clone(input)
	delete(req, "preview")
	if clear {
		req["force"] = true
		if impact != nil {
			req["ifTableMatch"] = impact.TableETag
		}
	}
	return req
}
func (f writerFixture) values(id base.WorkspaceRowID) cells {
	f.t.Helper()
	out, err := f.row(id).Values.Decode[cells]()
	if err != nil {
		f.t.Fatal(err)
	}
	return out
}

func TestFieldConversionEffectGuards(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		id, def := f.table("/data/Amounts.data", `{"fields":[{"name":"Amount","kind":"text"},{"name":"Note","kind":"text"}],"fullText":["Amount"],"indexes":[{"name":"amountNote","fields":["Amount","Note"]}]}`)
		field := def.Fields[0].ID
		r := f.batch("", insert(id, record{"Amount": "12"}, record{"Amount": "3.5"}, record{"Amount": "about 50k"}, record{"Amount": nil}, record{}))
		mustStatus(t, r, "")
		want := []string{`"12"`, `"3.5"`, `"about 50k"`, "null", ""}
		assert := func(want []string) {
			t.Helper()
			for i, item := range r.Items {
				cell := f.values(item.RowID)[field]
				if string(cell) != want[i] {
					t.Fatalf("row %d: %s want %s", i, cell, want[i])
				}
			}
		}
		req := f.edits(id, record{"op": "convert", "field": "Amount", "to": record{"kind": "number"}})
		receipts := numberOf(t, h.Read(), "workspace_receipts", "1=1")
		impact := f.fieldPreview(id, req)
		c := impact.Counts
		if c.Rows != 5 || c.Convertible != 2 || c.Unconvertible != 1 || c.ClearCount != 1 || c.Null != 1 || c.Missing != 1 || c.Stored != 4 || c.AffectedRows != 3 || !impact.RequiresClear || len(impact.Samples) != 5 || impact.Samples[0].RowID != r.Items[2].RowID || len(impact.FullText) != 1 || impact.FullText[0].Effect != "remove" || len(impact.Indexes) != 1 || impact.Indexes[0].Effect != "rebuild" {
			t.Fatalf("impact: %+v", impact)
		}
		assert(want)
		if numberOf(t, h.Read(), "workspace_receipts", "1=1") != receipts {
			t.Fatal("preview persisted receipt")
		}
		mustStatus(t, f.batch("", update(id, r.Items[2].RowID, record{"Amount": "pending"})), "")
		f.fieldCommit(id, confirmation(req, impact, false), "force_required")
		want[2] = `"pending"`
		assert(want)
		impact = f.fieldPreview(id, req)
		mustStatus(t, f.batch("", update(id, r.Items[4].RowID, record{"Note": "unrelated"})), "")
		view := f.definition(id).DefaultView
		result, err := f.s.UpdateView(f.ctx, wire(t, id), view.View.ID, wire(t, record{"ifViewETag": view.ViewETag, "widths": record{string(def.Fields[1].ID): 305}}), "")
		if err != nil {
			t.Fatal(err)
		}
		mustStatus(t, result, "")
		refused := f.fieldCommit(id, confirmation(req, impact, false), "force_required")
		assert(want)
		stale := confirmation(req, impact, true)
		stale["ifTableMatch"] = string(id) + "-999"
		f.fieldCommit(id, stale, "etag_conflict")
		f.fieldCommit(id, confirmation(req, impact, true), "")
		_ = refused
		assert([]string{"12", "35e-1", "", "null", ""})
		if f.definition(id).DefaultView.View.Widths[def.Fields[1].ID] != 305 || string(f.values(r.Items[4].RowID)[def.Fields[1].ID]) != `"unrelated"` {
			t.Fatal("unrelated changes lost")
		}
	})
}

func TestConversionRefusalAndForceAffectOnlyIncompatibleRows(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		id, definition := f.table("/data/force.data", `{"fields":[{"name":"Value","kind":"text"}]}`)
		inserted := f.batch("", insert(id, record{"Value": "12"}, record{"Value": "abc"}, record{}))
		mustStatus(t, inserted, "")
		request := f.edits(id, record{"op": "convert", "field": "Value", "to": record{"kind": "number"}})
		refused := f.fieldCommit(id, request, "force_required")
		if refused.Error == nil || refused.Error.Impact == nil || refused.Error.Impact.Counts.AffectedRows != 1 || refused.Error.Impact.Counts.ClearCount != 1 || f.definition(id).Fields[0].Kind != "text" {
			t.Fatalf("refusal lacks the precise impact or changed the definition: error=%+v impact=%+v kind=%s", refused.Error, refused.Error.Impact, f.definition(id).Fields[0].Kind)
		}
		if !slices.ContainsFunc(refused.Error.Impact.Samples, func(sample model.ImpactSample) bool {
			return sample.RowID == inserted.Items[1].RowID && string(sample.Before) == `"abc"` && sample.AfterMissing
		}) {
			t.Fatalf("refusal omits the incompatible cell: %+v", refused.Error.Impact.Samples)
		}
		for i, expected := range []string{`"12"`, `"abc"`, ""} {
			if got := string(f.values(inserted.Items[i].RowID)[definition.Fields[0].ID]); got != expected {
				t.Fatalf("refusal changed row %d to %s", i, got)
			}
		}
		request["force"] = true
		request["ifTableMatch"] = refused.Error.Impact.TableETag
		applied := f.fieldCommit(id, request, "")
		if applied.Status != "committed" || f.definition(id).Fields[0].Kind != "number" {
			t.Fatalf("forced conversion not committed: %+v", applied)
		}
		first := f.values(inserted.Items[0].RowID)[definition.Fields[0].ID]
		if string(first) != "12" || f.values(inserted.Items[1].RowID)[definition.Fields[0].ID] != nil || f.values(inserted.Items[2].RowID)[definition.Fields[0].ID] != nil {
			t.Fatalf("force did not preserve only convertible values: %s", first)
		}
	})
}

func TestFieldAuditClearance(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		for _, tc := range []struct {
			name   string
			rows   []record
			stored int
		}{{"null", []record{{"A": nil}}, 1}, {"missing", []record{{}, {}}, 0}} {
			t.Run(tc.name, func(t *testing.T) {
				id, def := f.table("/data/"+tc.name+".data", `{"fields":[{"name":"A","kind":"text"}]}`)
				fid := def.Fields[0].ID
				r := f.batch("", insert(id, tc.rows...))
				mustStatus(t, r, "")
				req := f.edits(id, record{"op": "convert", "field": "A", "to": record{"kind": "updatedAt"}})
				impact := f.fieldPreview(id, req)
				c := impact.Counts
				if c.Null != tc.stored || c.Missing != len(tc.rows)-tc.stored || c.Stored != tc.stored || c.Unconvertible != 0 || c.ClearCount != tc.stored || c.TakeoverCount != len(tc.rows) || impact.RequiresClear != (tc.stored > 0) {
					t.Fatalf("real clearance differs: %+v", impact)
				}
				if tc.stored > 0 {
					if !bytes.Contains(impact.Samples[0].After, []byte(`"atCommit":true`)) {
						t.Fatalf("future timestamp guessed: %s", impact.Samples[0].After)
					}
					f.fieldCommit(id, confirmation(req, impact, false), "force_required")
					if string(f.values(r.Items[0].RowID)[fid]) != "null" {
						t.Fatal("stored null swept without consent")
					}
				}
				f.fieldCommit(id, confirmation(req, impact, tc.stored > 0), "")
				for _, it := range r.Items {
					row := f.row(it.RowID)
					if f.values(it.RowID)[fid] != nil || row.CreatedBy == "" {
						t.Fatal("removed audit or retained cell")
					}
					exact, err := f.s.Exact(f.ctx, wire(t, id), wire(t, record{"rows": []any{row.ID}, "includeMeta": true}))
					if err != nil {
						t.Fatal(err)
					}
					v := exact.Items[0].Row
					if v == nil || !bytes.Equal(v.Values[string(fid)], wire(t, v.Meta.UpdatedAt)) {
						t.Fatalf("projection not real audit: %+v", v)
					}
				}
			})
		}
	})
}

func TestFieldOptionDictionaryAndDeletion(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		id, def := f.table("/data/options.data", `{"fields":[{"name":"Status","kind":"text"},{"name":"Tags","kind":"multiSelect","config":{"options":[{"name":"one"},{"name":"two"}]}}],"fullText":["Status"],"indexes":[{"name":"byStatus","fields":["Status"]}]}`)
		fid := def.Fields[0].ID
		rows := make([]record, 101)
		for i := range rows {
			rows[i] = record{"Status": fmt.Sprintf("opt %03d", 100-i)}
		}
		rows[0]["Tags"], rows[1]["Tags"] = []string{"one"}, []string{"two", "one"}
		first := f.batch("", insert(id, rows[:100]...))
		mustStatus(t, first, "")
		mustStatus(t, f.batch("", insert(id, rows[100])), "")
		req := f.edits(id, record{"op": "convert", "field": "Status", "to": record{"kind": "select"}})
		impact := f.fieldPreview(id, req)
		if impact.Counts.Convertible != 101 || len(impact.NewOptions) != 101 || impact.NewOptions[0] != "opt 000" || impact.NewOptions[100] != "opt 100" || len(impact.Samples) != 5 {
			t.Fatalf("short dictionary: %+v", impact)
		}
		f.fieldCommit(id, confirmation(req, impact, false), "")
		opts := f.definition(id).Fields[0].Config.Options
		if len(opts) != 101 {
			t.Fatalf("got %d options", len(opts))
		}
		seen := map[base.WorkspaceOptionID]bool{}
		for i, opt := range opts {
			if seen[opt.ID] || opt.ID.Validate() != nil || opt.Name != fmt.Sprintf("opt %03d", i) {
				t.Fatalf("invalid ordered dictionary: %+v", opt)
			}
			seen[opt.ID] = true
		}
		selected := opts[1].ID
		second := mustStatus(t, f.batch("", insert(id, record{"Status": selected})), "")
		key := first.Items[99].RowID
		etag := f.row(key).ETag()
		cfg := func(ops ...record) record {
			return f.edits(id, record{"op": "configure", "field": "Status", "optionOps": ops})
		}
		r := f.fieldCommit(id, cfg(record{"op": "patch", "id": selected, "name": "Following", "color": "blue"}, record{"op": "move", "id": selected, "before": nil}), "")
		if !slices.Equal(r.Items[0].OptionIDs, []base.WorkspaceOptionID{selected, selected}) {
			t.Fatal(r.Items)
		}
		page := f.page(id, record{"filter": record{"field": "Status", "op": "is", "value": selected}})
		if len(page.Items) != 2 || f.row(key).ETag() != etag || f.row(second.RowID).ETag() != second.ETag {
			t.Fatal("rename/reorder rewrote rows or lost selection")
		}
		if got := f.definition(id).Fields[0].Config.Options[100]; got.ID != selected || got.Name != "Following" || got.Color != "blue" {
			t.Fatal(got)
		}
		req = cfg(record{"op": "remove", "id": selected})
		impact = f.fieldPreview(id, req)
		if impact.Action != "removeOption" || impact.Counts.AffectedRows != 2 || !impact.RequiresClear {
			t.Fatal(impact)
		}
		refused := f.fieldCommit(id, req, "force_required")
		if refused.Error.Impact == nil || refused.Error.Impact.Counts.AffectedRows != 2 || string(f.values(key)[fid]) != fmt.Sprintf("%q", selected) {
			t.Fatalf("option removal did not preserve the selected cells: %+v", refused.Error.Impact)
		}
		f.fieldCommit(id, confirmation(req, impact, true), "")
		if f.values(key)[fid] != nil || f.values(second.RowID)[fid] != nil {
			t.Fatal("single removal did not unset")
		}
		made := f.fieldCommit(id, cfg(record{"op": "add", "name": "opt 001"}), "")
		if made.Items[0].OptionIDs[0] == selected {
			t.Fatal("old option ID reused")
		}
		old := f.batch("", record{"kind": "table_update", "table": id, "updates": []record{{"row": key, "expect": record{"Status": selected}, "set": record{"Status": "opt 001"}}}})
		mustStatus(t, old, "cell_conflict")
		if !slices.Contains(old.Error.CurrentMissing, fid) {
			t.Fatal(old.Error)
		}
		tags := def.Fields[1]
		req = f.edits(id, record{"op": "configure", "field": "Tags", "optionOps": []record{{"op": "remove", "id": tags.Config.Options[0].ID}}})
		impact = f.fieldPreview(id, req)
		if impact.Counts.AffectedRows != 2 {
			t.Fatal(impact)
		}
		f.fieldCommit(id, confirmation(req, impact, true), "")
		if string(f.values(first.Items[0].RowID)[tags.ID]) != "[]" || !bytes.Equal(f.values(first.Items[1].RowID)[tags.ID], wire(t, []any{tags.Config.Options[1].ID})) {
			t.Fatal("multi-selection ordering or empty list lost")
		}
	})
}

func (f writerFixture) fieldCommit(id base.WorkspaceNodeID, req record, code string) model.WorkspaceWriteResult {
	f.t.Helper()
	impact, receipt, err := f.s.EditFields(f.ctx, wire(f.t, id), wire(f.t, req), "")
	if err != nil || impact != nil || receipt == nil {
		f.t.Fatalf("commit: %+v %+v %v", impact, receipt, err)
	}
	mustStatus(f.t, *receipt, code)
	return *receipt
}

func TestFieldPlanDistinctRows(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		id, def := f.table("/data/multi.data", `{"fields":[{"name":"A","kind":"text"},{"name":"B","kind":"text"}]}`)
		row := mustStatus(t, f.batch("", insert(id, record{"A": "12", "B": "bad"})), "")
		tag := f.page(id, record{}).DefinitionETag
		req := record{"ifDefinitionETag": tag, "ops": []record{{"op": "convert", "field": "A", "to": record{"kind": "number"}}, {"op": "convert", "field": "B", "to": record{"kind": "number"}}}}
		impact := f.fieldPreview(id, req)
		counts := impact.Counts
		if impact.Action != "editFields" || len(impact.Actions) != 2 || len(impact.Samples) != 1 || impact.Samples[0].RowID != row.RowID || counts.Rows != 1 || counts.AffectedRows != 1 || counts.Convertible != 1 || counts.Unconvertible != 1 || counts.ClearCount != 1 || !impact.RequiresClear || impact.Actions[0].Counts.Convertible != 1 || impact.Actions[1].Counts.Unconvertible != 1 {
			t.Fatalf("two cells, one row: %+v", impact)
		}
		req["force"] = true
		req["ifTableMatch"] = impact.TableETag
		f.fieldCommit(id, req, "")
		got, err := f.row(row.RowID).Values.Decode[cells]()
		if err != nil || string(got[def.Fields[0].ID]) != "12" || got[def.Fields[1].ID] != nil {
			t.Fatalf("committed cells: %v %v", got, err)
		}
	})
}

func TestFieldDefinitionLimitsAndVersions(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		id, def := f.table("/data/wide.data", `{"fields":[{"name":"Payload","kind":"text"},{"name":"Audit","kind":"createdBy"}]}`)
		many := make([]record, 100)
		for i := range many {
			many[i] = record{"Payload": fmt.Sprint(i)}
		}
		for range 5 {
			mustStatus(t, f.batch("", insert(id, many...)), "")
		}
		last := mustStatus(t, f.batch("", insert(id, record{"Payload": nil})), "")
		req := f.edits(id, record{"op": "remove", "field": "Payload"})
		impact := f.fieldPreview(id, req)
		if impact.Counts.Rows != 501 || impact.Counts.AffectedRows != 501 || impact.Counts.Stored != 501 || len(impact.Samples) != 5 || !impact.RequiresClear {
			t.Fatal(impact)
		}
		f.fieldCommit(id, confirmation(req, impact, true), "")
		exactAfterDrop, err := f.s.Exact(f.ctx, wire(t, id), wire(t, record{"rows": []any{last.RowID}}))
		if err != nil || len(exactAfterDrop.Items) != 1 || exactAfterDrop.Items[0].Row == nil || exactAfterDrop.Items[0].Row.Values[string(def.Fields[0].ID)] != nil || f.definition(id).Primary != nil {
			t.Fatal("removed field still projected or fake primary", err)
		}
		d := f.definition(id)
		unchanged := f.fieldCommit(id, f.edits(id, record{"op": "rename", "field": "Audit", "name": "Audit"}), "")
		if unchanged.Items[0].Status != "unchanged" || f.definition(id).TableETag != d.TableETag {
			t.Fatal("no-op advanced version")
		}
		newField := f.fieldCommit(id, f.edits(id, record{"op": "add", "field": record{"name": "Labels", "kind": "text"}}), "").Items[0].FieldID
		if newField.Validate() != nil || f.values(last.RowID)[newField] != nil {
			t.Fatal("adding a field did not leave existing cells missing")
		}
		req = f.edits(id, record{"op": "convert", "field": "Audit", "to": record{"kind": "text"}})
		impact = f.fieldPreview(id, req)
		if impact.Counts.Convertible != 501 || impact.Counts.Stored != 0 {
			t.Fatal(impact)
		}
		f.fieldCommit(id, f.edits(id, record{"op": "tableSettings", "name": "New name"}), "")
		bad := f.fieldCommit(id, confirmation(req, impact, true), "etag_conflict")
		if bad.Error.CurrentETag != f.definition(id).DefinitionETag {
			t.Fatal(bad.Error)
		}
	})
}

func TestFieldStrongEdgesAndDisplaySnapshots(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		target, _ := f.table("/data/target.data", `{"fields":[{"name":"Title","kind":"text","primary":true}]}`)
		rid := mustStatus(t, f.batch("", insert(target, record{"Title": "Earlier"})), "").RowID
		source, def := f.table("/data/source.data", fmt.Sprintf(`{"fields":[{"name":"Links","kind":"relation","config":{"table":%q,"multiple":true}},{"name":"Cells","kind":"text"}]}`, target))
		row := mustStatus(t, f.batch("", insert(source, record{"Links": []any{rid, rid}, "Cells": "12"})), "")
		req := f.edits(source, record{"op": "convert", "field": "Links", "to": record{"kind": "text"}}, record{"op": "convert", "field": "Cells", "to": record{"kind": "text"}})
		impact := f.fieldPreview(source, req)
		mustStatus(t, f.batch("", update(target, rid, record{"Title": "Later"})), "")
		f.fieldCommit(source, confirmation(req, impact, false), "")
		got := f.values(row.RowID)
		if string(got[def.Fields[0].ID]) != `"[\"Later\",\"Later\"]"` || string(got[def.Fields[1].ID]) != `"12"` {
			t.Fatal("lost repetitions, identity or JSON string quotes", got)
		}
		if numberOf(t, h.Read(), "workspace_members", "table_id=?", source) != 0 || numberOf(t, h.Read(), "workspace_relations", "source_table_id=?", source) != 0 {
			t.Fatal("stale relation declaration or cell edges")
		}
		f.fieldCommit(target, f.edits(target, record{"op": "tableSettings", "primary": nil}), "")
		f.fieldCommit(source, f.edits(source, record{"op": "add", "field": record{"name": "Single", "kind": "relation", "config": record{"table": target}}}), "")
		linked := mustStatus(t, f.batch("", update(source, row.RowID, record{"Single": rid})), "")
		req = f.edits(source, record{"op": "convert", "field": "Single", "to": record{"kind": "text"}})
		impact = f.fieldPreview(source, req)
		f.fieldCommit(source, confirmation(req, impact, false), "")
		if impact.Counts.AffectedRows != 1 || f.row(linked.RowID).ETag() != linked.ETag || numberOf(t, h.Read(), "workspace_relations", "source_table_id=?", source) != 0 {
			t.Fatal("fallback title equaled the old ID but a strong edge survived or row ETag changed")
		}
		d := f.definition(target)
		drop := record{"ops": []record{{"op": "dropTable"}}, "ifDefinitionETag": d.DefinitionETag, "ifTableMatch": d.TableETag}
		impact = f.fieldPreview(target, drop)
		f.fieldCommit(target, confirmation(drop, impact, false), "")
		if !bytes.Equal(got[def.Fields[0].ID], f.values(row.RowID)[def.Fields[0].ID]) {
			t.Fatal("one-time display followed a deleted target")
		}
	})
}

func TestFieldOptionDiagnosticsAndWholeDefinition(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		long := strings.Repeat("L", 33<<10)
		opts := []record{{"name": long}, {"name": "Won"}}
		created, err := f.s.CreateTable(f.ctx, wire(t, record{"path": "/data/descriptions.data", "fields": []record{{"name": "A/B", "kind": "select", "description": long, "config": record{"options": opts}}}}), "")
		if err != nil {
			t.Fatal(err)
		}
		id := mustStatus(t, created, "").NodeID
		d := f.definition(id)
		field := d.Fields[0]
		if len(field.Config.Options) != 2 || field.Config.Options[0].Name != long || field.Description != long {
			t.Fatal("whole field truncated")
		}
		one := mustStatus(t, f.batch("", insert(id, record{"A/B": "Won"})), "")
		bad := f.batch("", update(id, one.RowID, record{"A/B": "typo"}))
		mustStatus(t, bad, "unknown_option")
		if bad.Error.FieldPath != "/updates/0/set/A~1B" || bad.Error.FieldID != field.ID || bad.Error.TableID != id || bad.Error.DefinitionETag != d.DefinitionETag || bad.Error.OptionsPage == nil || bad.Error.OptionsPage.Complete || bad.Error.OptionsPage.Total != 2 || bad.Error.Hint == "" {
			t.Fatalf("unfetchable option page: %+v", bad.Error)
		}
	})
}

func TestFieldSameDefinitionDifferentCells(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		id, def := f.table("/data/roundtrip.data", `{"fields":[{"name":"A","kind":"text"}],"indexes":[{"name":"a","fields":["A"]}],"fullText":["A"]}`)
		row := mustStatus(t, f.batch("", insert(id, record{"A": "not reversible"})), "")
		beforeHits, err := f.s.Search(f.ctx, model.ContentSearch{Query: "reversible", Table: &model.WorkspaceTarget{Ref: &model.WorkspaceBinding{NodeID: id}}})
		if err != nil || len(beforeHits.Items) != 1 || beforeHits.Items[0].RowID != row.RowID {
			t.Fatalf("expected initial hit before roundtrip clear: %+v %v", beforeHits, err)
		}
		d := f.definition(id)
		req := f.edits(id, record{"op": "convert", "field": "A", "to": record{"kind": "number"}}, record{"op": "convert", "field": "A", "to": record{"kind": "text"}})
		impact := f.fieldPreview(id, req)
		if !impact.RequiresClear || impact.Counts.AffectedRows != 1 {
			t.Fatal(impact)
		}
		f.fieldCommit(id, confirmation(req, impact, true), "")
		next := f.definition(id)
		if next.DefinitionETag != d.DefinitionETag || next.TableETag == d.TableETag || len(next.Indexes) != 1 || len(next.FullText) != 1 || f.values(row.RowID)[def.Fields[0].ID] != nil || f.row(row.RowID).ETag() == row.ETag {
			t.Fatal("same final definition skipped a consented rewrite or lost final dependencies", next)
		}
		afterHits, err := f.s.Search(f.ctx, model.ContentSearch{Query: "reversible", Table: &model.WorkspaceTarget{Ref: &model.WorkspaceBinding{NodeID: id}}})
		if err != nil || len(afterHits.Items) != 0 {
			t.Fatalf("cleared roundtrip cell remained searchable: %+v %v", afterHits, err)
		}
	})
}

func TestFieldStaleOutsideSamples(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		id, _ := f.table("/data/hidden-impact.data", `{"fields":[{"name":"X","kind":"text"}]}`)
		rows := make([]record, 9)
		for i := range rows {
			rows[i] = record{"X": "bad"}
		}
		r := f.batch("", insert(id, rows...))
		mustStatus(t, r, "")
		req := f.edits(id, record{"op": "convert", "field": "X", "to": record{"kind": "number"}})
		impact := f.fieldPreview(id, req)
		outside := r.Items[8].RowID
		if impact.Counts.ClearCount != 9 || len(impact.Samples) != 5 || slices.ContainsFunc(impact.Samples, func(s model.ImpactSample) bool { return s.RowID == outside }) {
			t.Fatal(impact)
		}
		mustStatus(t, f.batch("", update(id, outside, record{"X": "pending"})), "")
		rejected := f.fieldCommit(id, confirmation(req, impact, false), "force_required")
		if rejected.Error == nil || rejected.Error.Impact == nil || rejected.Error.Impact.Counts.ClearCount != 9 || f.definition(id).Fields[0].Kind != "text" {
			t.Fatalf("lossy refusal omitted impact or changed definition: %+v", rejected.Error)
		}
		if f.definition(id).Fields[0].Kind != "text" {
			t.Fatal("stale conversion partially applied")
		}
	})
}

func TestFieldDefinitionByteLimit(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		big, _ := f.table("/data/bytes.data", `{"fields":[{"name":"Text","kind":"text"}]}`)
		for index := range 5 {
			mustStatus(t, f.batch("", insert(big, record{"Text": fmt.Sprintf("%d", index) + strings.Repeat("a", 215<<10)})), "")
		}
		before := f.definition(big)
		req := f.edits(big, record{"op": "convert", "field": "Text", "to": record{"kind": "select"}})
		impact, receipt, err := f.s.EditFields(f.ctx, wire(t, big), wire(t, req), "")
		if impact != nil || receipt == nil || receipt.Status != "failed" || receipt.Error == nil || receipt.Error.Code != "limit_exceeded" || receipt.Error.Layer != "definition" || receipt.Error.Actual == nil || *receipt.Error.Actual <= 1<<20 || f.definition(big).DefinitionETag != before.DefinitionETag {
			t.Fatalf("incomplete dictionary accepted: %+v %+v %v", impact, receipt, err)
		}
	})
}

func TestFieldIdentityViewsAndFinalSettings(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		made, err := f.s.CreateTable(f.ctx, wire(t, record{"path": "/data/views.data"}), "")
		if err != nil {
			t.Fatal(err)
		}
		item := mustStatus(t, made, "")
		id := item.NodeID
		d := f.definition(id)
		if d.Primary == nil || *d.Primary != d.Fields[0].ID || d.DefaultView.View.ID != item.DefaultViewID || d.DefaultView.ViewETag != item.DefaultViewETag {
			t.Fatal(d)
		}
		add := func(name, kind string) record {
			return record{"op": "add", "field": record{"name": name, "kind": kind}}
		}
		insert := add("A/B", "text")
		insert["position"] = record{"before": "Name"}
		r := f.fieldCommit(id, f.edits(id, insert, add("A%2FB", "text")), "")
		original, jsonID := r.Items[0].FieldID, r.Items[1].FieldID
		oldTag := r.Items[1].DefinitionETag
		rename := f.fieldCommit(id, f.edits(id, record{"op": "rename", "field": original, "name": "Renamed"}, add("A/B", "number")), "")
		namesake := rename.Items[1].FieldID
		d = f.definition(id)
		if namesake == original || original != rename.Items[0].FieldID || d.DefinitionETag == oldTag || d.Fields[0].Name != "Renamed" || d.Fields[0].ID != original || d.Fields[2].Name != "A%2FB" || d.Fields[2].ID != jsonID || d.Fields[3].Name != "A/B" || d.Fields[3].ID != namesake || slices.Contains(d.DefaultView.View.Hidden, jsonID) {
			t.Fatalf("names or layout confused: %+v", d)
		}
		f.fieldCommit(id, f.edits(id, record{"op": "tableSettings", "indexes": []record{{"name": "composite", "fields": []string{"Renamed", "A/B"}}}, "fullText": []string{"Renamed"}, "primary": original}), "")
		row := mustStatus(t, f.batch("", record{"kind": "table_insert", "table": id, "rows": []record{{"Renamed": "label", "A/B": 4}}}), "")
		contains := func(title string) int { return len(f.page(id, record{"titleContains": title}).Items) }
		if contains("label") != 1 {
			t.Fatal("transferred primary not visible")
		}
		f.fieldCommit(id, f.edits(id, record{"op": "tableSettings", "primary": nil}), "")
		if contains("label") != 0 || contains(string(row.RowID)) != 1 {
			t.Fatal("clearing primary did not restore the row ID title")
		}
		v := f.definition(id).DefaultView
		changed, err := f.s.UpdateView(f.ctx, wire(t, id), v.View.ID, wire(t, record{"ifViewETag": v.ViewETag, "hidden": []any{namesake}, "widths": record{string(namesake): 321, string(original): 99}}), "")
		if err != nil {
			t.Fatal(err)
		}
		mustStatus(t, changed, "")
		filtered, err := f.s.CreateView(f.ctx, wire(t, id), wire(t, record{"name": "Filtered", "filter": record{"field": "Renamed", "op": "eq", "value": "label"}, "sort": []record{{"field": "Renamed"}}}), "")
		if err != nil {
			t.Fatal(err)
		}
		viewID := mustStatus(t, filtered, "").ViewID
		req := f.edits(id, record{"op": "remove", "field": original})
		impact := f.fieldPreview(id, req)
		if len(impact.Indexes) != 1 || impact.Indexes[0].Name != "composite" || impact.Indexes[0].Effect != "remove" || len(impact.FullText) != 1 || impact.FullText[0].Effect != "remove" || !slices.ContainsFunc(impact.Views, func(effect model.ViewEffect) bool {
			return effect.ID == viewID && effect.Part == "filter" && effect.Effect == "needsRepair"
		}) {
			t.Fatal(impact)
		}
		f.fieldCommit(id, confirmation(req, impact, true), "")
		now := f.definition(id)
		broken, err := f.s.ReadView(f.ctx, wire(t, id), viewID)
		if err != nil {
			t.Fatal(err)
		}
		exactAfterRemove, err := f.s.Exact(f.ctx, wire(t, id), wire(t, record{"rows": []any{row.RowID}}))
		if err != nil {
			t.Fatal(err)
		}
		if now.DefaultView.View.Widths[namesake] != 321 || !slices.Contains(now.DefaultView.View.Hidden, namesake) || slices.Contains(now.DefaultView.View.FieldOrder, original) || now.DefaultView.View.Widths[original] != 0 || len(now.Indexes) != 0 || len(now.FullText) != 0 || broken.Status != "needsRepair" || !bytes.Contains(broken.View.Filter, []byte(original)) || len(broken.Issues) != 2 || broken.Issues[0].LastName != "Renamed" || exactAfterRemove.Items[0].Row.Values[string(original)] != nil {
			t.Fatalf("layout or saved predicate lost: %+v %+v", now, broken)
		}
		out, err := f.s.Rows(f.ctx, wire(t, id), wire(t, record{"view": viewID}))
		if business(err) == nil || business(err).Code != "view_needs_repair" || len(out.Items) != 0 {
			t.Fatal("broken view broadened", out, err)
		}
	})
}

func TestFieldDropPathAndDependents(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		if err := store.WorkspaceWrite(f.ctx, func(tx *db.WorkspaceTx) error { _, err := tx.CreateNode("/data/group", "directory", ""); return err }); err != nil {
			t.Fatal(err)
		}
		location := "/data/group/a.data"
		id, _ := f.table(location, `{"fields":[{"name":"Name","kind":"text"}]}`)
		ref, _ := f.table("/data/other.data", fmt.Sprintf(`{"fields":[{"name":"payload","kind":"text"},{"name":"Ref","kind":"relation","config":{"multiple":true,"table":%q}}]}`, id))
		d := f.definition(id)
		req := record{"ops": []record{{"op": "dropTable"}}, "ifDefinitionETag": d.DefinitionETag, "ifTableMatch": d.TableETag, "expectedPath": location}
		impact := f.fieldPreview(id, req)
		if len(impact.Dependents) != 1 || impact.Dependents[0].TableID != ref || impact.Dependents[0].Reason != "relation_declaration" || len(impact.Blockers) != 1 || impact.RequiresClear {
			t.Fatal(impact)
		}
		f.fieldCommit(id, confirmation(req, impact, true), "reference_in_use")
		if f.definition(id).ID != id {
			t.Fatal("drop deleted target")
		}
		remove := f.edits(ref, record{"op": "remove", "field": "Ref"})
		f.fieldCommit(ref, confirmation(remove, f.fieldPreview(ref, remove), false), "")
		impact = f.fieldPreview(id, req)
		if len(impact.Blockers) != 0 {
			t.Fatal(impact)
		}
		dir, err := f.s.Read(f.ctx, model.WorkspaceTarget{Path: "/data/group"})
		if err != nil {
			t.Fatal(err)
		}
		moved, err := f.s.Move(f.ctx, model.WorkspaceMove{RequestID: uuid.NewV7().String(), Path: dir.Path, IfMatch: dir.ETag, Destination: "/data/moved"})
		if err != nil {
			t.Fatal(err)
		}
		mustStatus(t, moved, "")
		if err := store.WorkspaceWrite(f.ctx, func(tx *db.WorkspaceTx) error { _, err := tx.CreateNode("/data/group", "directory", ""); return err }); err != nil {
			t.Fatal(err)
		}
		replacement, _ := f.table(location, `{"fields":[{"name":"other","kind":"text"}]}`)
		f.fieldCommit(id, confirmation(req, impact, false), "path_conflict")
		if f.definition(id).Path != "/data/moved/a.data" || f.definition(location).ID != replacement {
			t.Fatal("drop retargeted a replacement")
		}
		now := f.definition(id)
		req["expectedPath"], req["ifTableMatch"] = now.Path, now.TableETag
		good := confirmation(req, f.fieldPreview(id, req), false)
		good["requestID"] = uuid.NewV7().String()
		dropped := f.fieldCommit(id, good, "")
		if replay := f.fieldCommit(id, good, ""); replay.RequestID != dropped.RequestID || replay.Items[0].NodeID != id || replay.Items[0].Action != "dropTable" {
			t.Fatalf("drop replay %+v", replay)
		}
		if _, err = f.s.ReadTable(f.ctx, wire(t, id)); err == nil || f.definition(location).ID != replacement {
			t.Fatal("wrong drop target")
		}
	})
}

func TestFieldLateFailureAndCancellation(t *testing.T) {
	t.Parallel()
	independentHandles(t, func(t *testing.T, store *db.Store, h, peer *database.Handle) {
		f := fixture(t, store, h)
		id, def := f.table("/data/rollback.data", `{"fields":[{"name":"Value","kind":"text"},{"name":"Keep","kind":"text"}],"indexes":[{"name":"pair","fields":["Keep","Value"]}],"fullText":["Value"]}`)
		r := f.batch("", insert(id, record{"Value": "12"}, record{"Value": "not a number"}, record{"Value": nil}))
		mustStatus(t, r, "")
		req := f.edits(id, record{"op": "convert", "field": "Value", "to": record{"kind": "number"}})
		impact := f.fieldPreview(id, req)
		good := confirmation(req, impact, true)
		ctx, cancel := context.WithCancel(f.ctx)
		defer cancel()
		cancelNow := false
		fault := "field_receipt_failure"
		if err := h.Write().Callback().Create().After("gorm:create").Register(fault, func(tx *gorm.DB) {
			if tx.Statement.Table != "workspace_receipts" {
				return
			}
			record, ok := tx.Statement.Dest.(*model.WorkspaceReceipt)
			if !ok || !strings.Contains(string(record.Result.Bytes()), `"committed":true`) {
				return
			}
			if cancelNow {
				cancel()
			} else {
				tx.AddError(model.WorkspaceFailure("storage_error", "Injected after rewriting fields, indexes and views"))
			}
		}); err != nil {
			t.Fatal(err)
		}
		f.fieldCommit(id, good, "storage_error")
		cancelNow = true
		_, receipt, err := f.s.EditFields(ctx, wire(t, id), wire(t, good), "")
		if err == nil || receipt != nil && receipt.Status == "committed" {
			t.Fatal("canceled definition committed", receipt, err)
		}
		if err = h.Write().Callback().Create().Remove(fault); err != nil {
			t.Fatal(err)
		}
		independent := fixture(t, db.New(peer), peer)
		if independent.definition(id).DefinitionETag != impact.DefinitionETag || independent.definition(id).TableETag != impact.TableETag {
			t.Fatal("rollback leaked version")
		}
		for i, it := range r.Items {
			row := independent.row(it.RowID)
			if row.ETag() != it.ETag || string(independent.values(it.RowID)[def.Fields[0].ID]) != []string{`"12"`, `"not a number"`, `null`}[i] {
				t.Fatal("partial value sweep", row)
			}
		}
		if count := len(independent.page(id, record{"filter": record{"op": "text.search", "field": "Value", "value": "number"}}).Items); count != 1 {
			t.Fatal("rollback lost lexical data", count)
		}
		name := db.WorkspaceIndexName(id, "pair")
		query := "SELECT count(*) FROM sqlite_master WHERE name=?"
		if peer.Backend() == database.PostgreSQL {
			query = "SELECT count(*) FROM pg_indexes WHERE schemaname=current_schema() AND indexname=?"
		}
		var count int
		if err := peer.Read().Raw(query, name).Scan(&count).Error; err != nil || count != 1 {
			t.Fatal("missing physical index", err, count)
		}
		_, err = independent.s.Rows(ctx, wire(t, id), jsontext.Value(`{}`))
		if !errors.Is(err, context.Canceled) {
			t.Fatal("cancellation hidden", err)
		}
		f.fieldCommit(id, good, "")
	})
}

func TestTableSettingsRenameAtomic(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		id, def := f.table("/data/Orders", `{"fields":[{"name":"Title","kind":"text","primary":true},{"name":"Code","kind":"text"}]}`)
		f.table("/data/Archive", `{"fields":[{"name":"Title","kind":"text","primary":true}]}`)
		codeFieldID := def.Fields[1].ID

		before := f.definition(id)
		res := f.fieldCommit(id, f.edits(id, record{"op": "tableSettings", "name": "Enterprise Orders", "primary": string(codeFieldID)}), "")
		if res.Status != "committed" || res.Items[0].Status != "applied" {
			t.Fatalf("rename commit failed: %+v", res)
		}
		if res.Items[0].DefinitionETag == "" || res.Items[0].DefinitionETag == before.DefinitionETag {
			t.Fatalf("rename did not advance definition ETag: before=%q after=%q", before.DefinitionETag, res.Items[0].DefinitionETag)
		}
		after := f.definition(id)
		if after.Name != "Enterprise Orders" || after.Path != "/data/Enterprise Orders" || after.DefinitionETag != res.Items[0].DefinitionETag {
			t.Fatalf("unexpected table after rename: %+v", after)
		}
		if !after.Fields[1].Primary || after.Fields[0].Primary {
			t.Fatalf("primary did not switch atomically with rename: %+v", after.Fields)
		}
		nodeRead, err := f.s.Read(f.ctx, model.WorkspaceTarget{Ref: &model.WorkspaceBinding{NodeID: id}})
		if err != nil || nodeRead.Path != "/data/Enterprise Orders" || nodeRead.Node.Name != "Enterprise Orders" {
			t.Fatalf("node read after rename: %+v err=%v", nodeRead, err)
		}

		f.fieldCommit(id, f.edits(id, record{"op": "tableSettings", "name": "Archive", "primary": string(def.Fields[0].ID)}), "key_conflict")
		afterConflict := f.definition(id)
		if afterConflict.Name != "Enterprise Orders" || afterConflict.Path != "/data/Enterprise Orders" || !afterConflict.Fields[1].Primary {
			t.Fatalf("conflict did not roll back atomically: %+v", afterConflict)
		}

		f.fieldCommit(id, f.edits(id, record{"op": "tableSettings", "name": "bad/name"}), "invalid_field")
		if got := f.definition(id); got.Name != "Enterprise Orders" || got.Path != "/data/Enterprise Orders" {
			t.Fatalf("invalid slash name mutated table: %+v", got)
		}

		revert := f.fieldCommit(id, f.edits(id,
			record{"op": "tableSettings", "name": "Temp Name"},
			record{"op": "tableSettings", "name": "Enterprise Orders"},
		), "")
		if revert.Status != "committed" {
			t.Fatalf("rename-then-revert failed: %+v", revert)
		}
		if got := f.definition(id); got.Name != "Enterprise Orders" || got.Path != "/data/Enterprise Orders" {
			t.Fatalf("unexpected state after rename-then-revert: %+v", got)
		}

		rootID, _ := f.table("/RootOrders", `{"fields":[{"name":"Title","kind":"text","primary":true}]}`)
		f.fieldCommit(rootID, f.edits(rootID, record{"op": "tableSettings", "name": "Root Renamed"}), "")
		if got := f.definition(rootID); got.Name != "Root Renamed" || got.Path != "/Root Renamed" {
			t.Fatalf("root table rename failed: %+v", got)
		}
	})
}
