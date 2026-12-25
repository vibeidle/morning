package workspace

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"uuid"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
)

func TestFieldFullTextViewImpact(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		fixture := fixture(t, store, handle)
		id, definition := fixture.table("/data/full-text.data", `{"fields":[{"name":"A","kind":"text"},{"name":"Note","kind":"text"}],"fullText":["Note"]}`)
		row := mustStatus(t, fixture.batch("", insert(id, record{"A": "12", "Note": "needle"})), "")
		addView := func(name, operator string) model.WorkspaceWriteItem {
			t.Helper()
			result, err := fixture.s.CreateView(fixture.ctx, wire(t, id), wire(t, record{"name": name, "filter": record{"op": operator, "field": "Note", "value": "needle"}}), "")
			if err != nil {
				t.Fatal(err)
			}
			view := mustStatus(t, result, "")
			if items := fixture.page(id, record{"view": view.ViewID}).Items; len(items) != 1 || items[0].RowID != row.RowID {
				t.Fatal("search view did not find its row", items)
			}
			return view
		}
		first := addView("Before preview", "text.search")
		request := fixture.edits(id, record{"op": "convert", "field": "A", "to": record{"kind": "number"}}, record{"op": "tableSettings", "fullText": []string{}})
		impact := fixture.fieldPreview(id, request)
		want := model.ViewEffect{ID: first.ViewID, Name: "Before preview", Part: "filter", FieldID: definition.Fields[1].ID, Effect: "needsRepair"}
		if !slices.Equal(impact.Views, []model.ViewEffect{want}) {
			t.Errorf("removing fullText: views=%+v, want %+v", impact.Views, want)
		}
		second := addView("After preview", "text.search")
		fixture.fieldCommit(id, request, "")
		for _, original := range []model.WorkspaceWriteItem{first, second} {
			view, err := fixture.s.ReadView(fixture.ctx, wire(t, id), original.ViewID)
			if err != nil || view.Status != "needsRepair" {
				t.Fatalf("definition edit did not repairably invalidate view %s: %+v, %v", original.ViewID, view, err)
			}
		}
		independent := addView("Exact match", "eq")
		if items := fixture.page(id, record{"view": independent.ViewID}).Items; len(items) != 1 || items[0].RowID != row.RowID {
			t.Fatal("removing fullText broke a non-search filter", items)
		}
	})
}

func TestFieldConfirmationByteBoundary(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		fixture := fixture(t, store, handle)
		const limit = 1 << 20
		neighbor := strings.Repeat("old-", 128)
		id, _ := fixture.table("/data/bytes.data", fmt.Sprintf(`{"fields":[{"name":"Keep","kind":"text"},{"name":%q,"kind":"text"}]}`, neighbor))
		configure := record{"op": "configure", "field": "Keep", "description": ""}
		request := fixture.edits(id, configure, record{"op": "remove", "field": neighbor})
		description := strings.Repeat("x", limit-256-len(wire(t, request)))
		configure["description"] = description
		impact := fixture.fieldPreview(id, request)
		confirmed := confirmation(request, impact, true)
		requestSize, forcedSize := len(wire(t, request)), len(wire(t, confirmed))
		if len(impact.Blockers) != 0 || requestSize > limit || forcedSize > limit {
			t.Fatal("definition and forced request must fit the envelope", requestSize, forcedSize, impact.Blockers)
		}
		_, receipt, err := fixture.s.EditFields(fixture.ctx, wire(t, id), wire(t, confirmed), "")
		if err != nil || receipt == nil {
			t.Fatalf("same definition, request=%d bytes, forced=%d bytes: %v", requestSize, forcedSize, err)
		}
		mustStatus(t, *receipt, "")
		after := fixture.definition(id)
		if len(after.Fields) != 1 || after.Fields[0].Description != description {
			t.Fatal("legal definition was not applied in full")
		}
		configure["description"] = ""
		oversize := fixture.edits(id, configure, record{"op": "configure", "field": "Keep", "description": "small final value"})
		configure["description"] = strings.Repeat("x", limit+1-len(wire(t, oversize["ops"])))
		_, receipt, err = fixture.s.EditFields(fixture.ctx, wire(t, id), wire(t, oversize), "")
		failure := business(err)
		if receipt != nil || failure == nil || failure.Code != "limit_exceeded" || failure.Layer != "definition" || failure.Actual == nil || *failure.Actual != limit+1 || failure.Limit == nil || *failure.Limit != limit {
			t.Fatal("oversized submitted operations did not report the payload size", receipt, failure)
		}
		result := fixture.fieldCommit(id, fixture.edits(id, record{"op": "add", "field": record{"name": strings.Repeat("n", 1024), "kind": "text"}}), "limit_exceeded")
		if result.Error.Layer != "definition" || result.Error.Actual == nil || *result.Error.Actual <= limit || fixture.definition(id).DefinitionETag != after.DefinitionETag {
			t.Fatal("oversized final definition was not rejected atomically", result.Error)
		}
	})
}

func TestFieldTransientViewNeighbor(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		for _, anchor := range []string{"existing", "new"} {
			t.Run(anchor, func(t *testing.T) {
				fixture := fixture(t, store, handle)
				id, definition := fixture.table("/data/"+anchor+".data", `{"fields":[{"name":"A","kind":"text"},{"name":"B","kind":"text"},{"name":"C","kind":"text"}]}`)
				custom, err := fixture.s.CreateView(fixture.ctx, wire(t, id), wire(t, record{"name": "Reversed", "fieldOrder": []string{"C", "B", "A"}, "widths": record{"C": 301, "B": 155}, "hidden": []string{"A"}}), "")
				if err != nil {
					t.Fatal(err)
				}
				customID := mustStatus(t, custom, "").ViewID
				add := func(name, side, neighbor string) record {
					return record{"op": "add", "field": record{"name": name, "kind": "text"}, "position": record{side: neighbor}}
				}
				ops := []record{add("X", "before", "B")}
				if anchor == "new" {
					ops = []record{add("Temporary", "before", "B"), add("X", "after", "Temporary"), {"op": "remove", "field": "Temporary"}}
				}
				request := fixture.edits(id, append(ops, record{"op": "remove", "field": "B"})...)
				impact := fixture.fieldPreview(id, request)
				fixture.fieldCommit(id, confirmation(request, impact, false), "")
				after := fixture.definition(id)
				if len(after.Fields) != 3 || after.Fields[1].Name != "X" {
					t.Fatalf("definition lost ordered insertion: %+v", after.Fields)
				}
				first, inserted, last := definition.Fields[0].ID, after.Fields[1].ID, definition.Fields[2].ID
				view, err := fixture.s.ReadView(fixture.ctx, wire(t, id), customID)
				if err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(after.DefaultView.View.FieldOrder, []base.WorkspaceFieldID{first, inserted, last}) || !slices.Equal(view.View.FieldOrder, []base.WorkspaceFieldID{last, inserted, first}) {
					t.Fatalf("X did not replace its neighbor in each view: default=%v, reversed=%v; A=%s X=%s C=%s", after.DefaultView.View.FieldOrder, view.View.FieldOrder, first, inserted, last)
				}
				if len(impact.Views) != 4 || len(view.View.Widths) != 1 || view.View.Widths[last] != 301 || !slices.Equal(view.View.Hidden, []base.WorkspaceFieldID{first}) {
					t.Fatal("expected only X inserted and B removed in each layout", impact.Views, view.View)
				}
			})
		}
	})
}

func TestFieldConversionNewOptions(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		for _, targetKind := range []string{"select", "multiSelect"} {
			t.Run(targetKind, func(t *testing.T) {
				fixture := fixture(t, store, handle)
				id, _ := fixture.table("/data/"+targetKind+".data", `{"fields":[{"name":"Label","kind":"text"}]}`)
				mustStatus(t, fixture.batch("", insert(id, record{"Label": "Open"}, record{"Label": "Other"})), "")
				dictionary := []record{{"name": "Open", "color": "blue"}, {"name": "Unused"}}
				convert := record{"op": "convert", "field": "Label", "to": record{"kind": targetKind, "config": record{"options": dictionary}}}
				roundTrip := fixture.edits(id, convert, record{"op": "convert", "field": "Label", "to": record{"kind": "text"}})
				if options := fixture.fieldPreview(id, roundTrip).NewOptions; len(options) != 0 {
					t.Errorf("final text field cannot publish temporary options %v", options)
				}
				request := fixture.edits(id, convert)
				impact := fixture.fieldPreview(id, request)
				fixture.fieldCommit(id, confirmation(request, impact, targetKind == "multiSelect"), "")
				options := fixture.definition(id).Fields[0].Config.Options
				var names []string
				for _, option := range options {
					names = append(names, option.Name)
					if option.ID.Validate() != nil || option.Name == "Open" && option.Color != "blue" {
						t.Fatal("option lost identity or color", option)
					}
				}
				want := []string{"Open", "Unused"}
				if targetKind == "select" {
					want = []string{"Open", "Other", "Unused"}
				}
				reported := slices.Clone(impact.NewOptions)
				slices.Sort(reported)
				slices.Sort(names)
				if !slices.Equal(reported, want) || !slices.Equal(names, want) {
					t.Errorf("options from empty dictionary: preview=%v committed=%v want=%v", reported, names, want)
				}
				nextKind := "select"
				if targetKind == "select" {
					nextKind = "multiSelect"
				}
				request = fixture.edits(id, record{"op": "convert", "field": "Label", "to": record{"kind": nextKind}})
				impact = fixture.fieldPreview(id, request)
				fixture.fieldCommit(id, confirmation(request, impact, false), "")
				if len(impact.NewOptions) != 0 || !slices.Equal(options, fixture.definition(id).Fields[0].Config.Options) {
					t.Fatal("existing dictionary reported as new or replaced", impact.NewOptions)
				}
			})
		}
	})
}

func TestFieldDropStaleTableGuard(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		fixture := fixture(t, store, handle)
		id, definition := fixture.table("/data/drop-guard.data", `{"fields":[{"name":"Name","kind":"text"}]}`)
		before := fixture.definition(id)
		row := mustStatus(t, fixture.batch("", insert(id, record{"Name": "keep"})), "")
		afterInsert := fixture.definition(id)
		if afterInsert.TableETag != before.TableETag || afterInsert.DefinitionETag != before.DefinitionETag {
			t.Fatal("row insertion must not change table or definition guards")
		}
		moved, err := fixture.s.Move(fixture.ctx, model.WorkspaceMove{
			RequestID:   uuid.NewV7().String(),
			Path:        "/data/drop-guard.data",
			IfMatch:     before.TableETag,
			Destination: "/data/drop-guard-moved.data",
		})
		if err != nil || moved.Status != "committed" {
			t.Fatalf("move table: %+v %v", moved, err)
		}
		after := fixture.definition(id)
		if after.TableETag == before.TableETag || after.DefinitionETag != before.DefinitionETag {
			t.Fatal("move should change only the table guard")
		}
		request := record{"ops": []record{{"op": "dropTable"}}, "ifDefinitionETag": before.DefinitionETag, "ifTableMatch": before.TableETag}
		impact, receipt, err := fixture.s.EditFields(fixture.ctx, wire(t, id), wire(t, request), "")
		if impact != nil || receipt == nil || receipt.Status != "failed" || receipt.Error == nil || receipt.Error.Code != "etag_conflict" || receipt.Error.CurrentETag != after.TableETag {
			t.Fatalf("stale drop must return the current table ETag in a failed receipt: impact=%+v receipt=%+v error=%v", impact, receipt, err)
		}
		if fixture.definition(id).TableETag != after.TableETag || fixture.row(row.RowID).ETag() != row.ETag || string(fixture.values(row.RowID)[definition.Fields[0].ID]) != `"keep"` {
			t.Fatal("rejected drop changed the table or its row")
		}
	})
}
