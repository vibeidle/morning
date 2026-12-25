package workspace

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	stderrors "errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"gorm.io/gorm"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
)

func TestAuditInstantPredicatePrecision(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		f := fixture(t, store, handle)
		id, def := f.table("/data/instants.data", `{"fields":[{"name":"created","kind":"createdAt"},{"name":"updated","kind":"updatedAt"},{"name":"date","kind":"date","config":{"withTime":true}}]}`)
		item := mustStatus(t, f.batch("", insert(id, record{"date": "2026-11-01T00:00:00.000000001Z"})), "")
		read := f.exact(id, record{"rows": []any{item.RowID}}).Items[0].Row
		var equality record
		for _, field := range def.Fields[:2] {
			var stamp time.Time
			if err := json.Unmarshal(read.Values[string(field.ID)], &stamp); err != nil {
				t.Fatal(err)
			}
			later := stamp.Add(time.Nanosecond)
			q := func(op string, value time.Time) record { return record{"op": op, "field": field.ID, "value": value} }
			equality = q("eq", later)
			for _, predicate := range []record{q("eq", stamp), equality, {"op": "in", "field": field.ID, "values": []time.Time{later}}, {"op": "range", "field": field.ID, "start": later, "end": later.Add(time.Microsecond)}} {
				p := f.page(id, record{"filter": predicate})
				if len(p.Items) != 1 || p.Items[0].RowID != item.RowID {
					t.Errorf("%s %s did not include stored audit instant %s", field.Kind, predicate["op"], stamp)
				}
			}
			if p := f.page(id, record{"filter": q("lt", later)}); len(p.Items) != 0 {
				t.Errorf("%s lt(T+1ns) included its own public instant", field.Kind)
			}
			_, err := f.s.Rows(f.ctx, wire(t, id), wire(t, record{"filter": record{"op": "range", "field": field.ID, "start": stamp, "end": later}}))
			if fail := business(err); fail == nil || fail.Code != "invalid_field" {
				t.Errorf("%s admitted a range with equal microsecond endpoints: %v", field.Kind, err)
			}
		}
		for _, test := range []struct {
			instant string
			count   int
		}{{"2026-11-01T00:00:00.000000001Z", 1}, {"2026-11-01T00:00:00.000000002Z", 0}} {
			p := f.page(id, record{"filter": record{"field": "date", "op": "eq", "value": test.instant}})
			if len(p.Items) != test.count {
				t.Fatal("ordinary date lost nanosecond precision", test, p.Items)
			}
		}
		deleted, err := f.s.Delete(f.ctx, wire(t, id), wire(t, record{"filter": equality, "maxRows": 1, "expectedCount": 1}), "")
		if err != nil {
			t.Fatal(err)
		}
		result := mustStatus(t, deleted, "")
		if len(result.RowIDs) != 1 || result.RowIDs[0] != item.RowID || len(f.page(id, record{}).Items) != 0 {
			t.Fatal("delete did not match audit predicate", result)
		}
	})
}

func TestExactMissingRowPositionAndStorageFault(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		f := fixture(t, store, handle)
		targets, _ := f.table("/data/targets.data", `{"fields":[{"name":"code","kind":"text"}]}`)
		rows := f.batch("", insert(targets, record{"code": "keep"}, record{"code": "remove"}))
		mustStatus(t, rows, "")
		source, _ := f.table("/data/source.data", fmt.Sprintf(`{"fields":[{"name":"Link","kind":"relation","config":{"table":%q}},{"name":"part","kind":"number"}]}`, targets))
		keep, target := rows.Items[0].RowID, rows.Items[1].RowID
		links := f.batch("", insert(source, record{"Link": keep, "part": 1}, record{"Link": target, "part": 1}))
		mustStatus(t, links, "")
		live, removed := links.Items[0].RowID, links.Items[1].RowID
		request := func(rowID base.WorkspaceRowID) jsontext.Value {
			return wire(t, record{"rows": []base.WorkspaceRowID{live, rowID, live}})
		}
		check := func(present bool) {
			t.Helper()
			result, err := f.s.Exact(f.ctx, wire(t, source), request(removed))
			if err != nil || len(result.Items) != 3 {
				t.Errorf("Exact lost live/missing/live: items=%d err=%v", len(result.Items), err)
				return
			}
			for _, index := range []int{0, 2} {
				if item := result.Items[index]; item.Row == nil || item.Row.RowID != live || item.Error != nil {
					t.Errorf("Exact item %d: %+v", index, item)
				}
			}
			middle := result.Items[1]
			if present {
				if middle.Row == nil || middle.Row.RowID != removed {
					t.Fatal(middle)
				}
			} else if middle.Row != nil || middle.Error == nil || middle.Error.Code != "not_found" {
				t.Fatal(middle)
			}
		}
		check(true)
		mustStatus(t, f.batch("", exactDelete(source, links.Items[1])), "")
		check(false)
		mustStatus(t, f.batch("", exactDelete(targets, rows.Items[1])), "")
		check(false)
		fault := stderrors.New("unavailable target row storage")
		callbacks := handle.Read().Callback().Query()
		if err := callbacks.Before("gorm:query").Register("exact_row_fault", func(tx *gorm.DB) {
			if tx.Statement.Table == "workspace_rows" {
				tx.AddError(fault)
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := callbacks.Remove("exact_row_fault"); err != nil {
				t.Error(err)
			}
		})
		got, err := f.s.Exact(f.ctx, wire(t, source), request(live))
		if !stderrors.Is(err, fault) || len(got.Items) != 0 {
			t.Fatal("storage fault disguised as locator miss", got, err)
		}
	})
}

func TestContinuationAfterFieldRemoval(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		f := fixture(t, store, handle)
		id, def := f.table("/data/revision.data", `{"fields":[{"name":"count","kind":"number"},{"name":"extra","kind":"number"}]}`)
		mustStatus(t, f.batch("", insert(id, record{"count": 1}, record{"count": 2})), "")
		extra := string(def.Fields[1].ID)
		rows := record{"limit": 1, "fields": []string{extra}}
		stats := record{"limit": 1, "groupBy": []string{"count", extra}, "aggregate": []record{{"op": "count", "name": "n"}}, "before": "END"}
		after, before := f.page(id, rows).Pagination.AfterCursor, f.stats(id, stats).Pagination.BeforeCursor
		if after == "" || before == "" {
			t.Fatal("missing page boundaries")
		}
		f.editDefinition(id, func(d *model.TableDefinition) { d.Fields = d.Fields[:1] })
		check := func(label, code string, err error) {
			t.Helper()
			if reason := business(err); reason == nil || reason.Code != code {
				t.Errorf("%s: expected %s, got %v", label, code, err)
			}
		}
		rows["after"], stats["before"] = after, before
		_, err := f.s.Rows(f.ctx, wire(t, id), wire(t, rows))
		check("continued rows", "cursor_stale", err)
		_, err = f.s.Stats(f.ctx, wire(t, id), wire(t, stats))
		check("continued groups", "cursor_stale", err)
		delete(rows, "after")
		stats["before"] = "END"
		_, err = f.s.Rows(f.ctx, wire(t, id), wire(t, rows))
		check("fresh rows", "unknown_field", err)
		_, err = f.s.Stats(f.ctx, wire(t, id), wire(t, stats))
		check("fresh groups", "unknown_field", err)
	})
}

func TestPredicateCorrectionAtEachPort(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		f := fixture(t, store, handle)
		id, _ := f.table("/data/diagnostics.data", `{"fields":[{"name":"raw","kind":"createdBy"},{"name":"text","kind":"text"}],"fullText":["text"]}`)
		one := mustStatus(t, f.batch("", insert(id, record{"text": "needle"})), "")
		filter := record{"field": "raw", "op": "prefix", "value": "false"}
		target := wire(t, id)
		check := func(port string, err error) {
			t.Helper()
			var got model.TableDiagnostic
			if err == nil || json.Unmarshal(wire(t, err), &got) != nil || got.Code != "unsupported_operator" || got.FieldPath != "/filter/op" || !slices.Equal(got.AllowedOps, []string{"exists", "isMissing", "isNull", "isEmpty", "isNotEmpty", "eq", "in"}) {
				t.Errorf("%s code=%s path=%s allowedOps=%v", port, got.Code, got.FieldPath, got.AllowedOps)
			}
		}
		_, err := f.s.Rows(f.ctx, target, wire(t, record{"filter": filter}))
		check("Rows", err)
		_, err = f.s.Search(f.ctx, model.ContentSearch{Query: "needle", Table: &model.WorkspaceTarget{Ref: &model.WorkspaceBinding{NodeID: id}}, Filter: wire(t, filter)})
		check("Search", err)
		view, err := f.s.CreateView(f.ctx, target, wire(t, record{"name": "broken", "filter": filter}), "")
		if err != nil {
			t.Fatal(err)
		}
		mustStatus(t, view, "unsupported_operator")
		check("CreateView", view.Error)
		deleted, err := f.s.Delete(f.ctx, target, wire(t, record{"filter": filter, "maxRows": 1}), "")
		if err != nil {
			t.Fatal(err)
		}
		mustStatus(t, deleted, "unsupported_operator")
		check("Delete", deleted.Error)
		if rows := f.page(id, record{}); len(rows.Items) != 1 || rows.Items[0].RowID != one.RowID {
			t.Fatal("rejected delete removed a row", rows)
		}
		_, err = f.s.Stats(f.ctx, target, wire(t, record{"groupBy": []string{"unknown"}, "aggregate": []record{{"op": "count", "name": "n"}}}))
		if reason := business(err); reason == nil || reason.Code != "unknown_field" || reason.FieldPath != "/groupBy/0" {
			t.Errorf("fresh Stats expected unknown_field at /groupBy/0, got %v", err)
		}
	})
}
