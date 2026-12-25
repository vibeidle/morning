package workspace

import (
	"context"
	"encoding/json/jsontext"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
	"uuid"

	"gorm.io/gorm"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace/table"
	"github.com/vibeidle/morning/pkg/database"
)

func TestTypedLiteralKeysAndPresence(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		id, def := f.table("/data/literal.data", `{"fields":[{"name":"a/b","kind":"text"},{"name":"j","kind":"text"},{"name":"n","kind":"number"},{"name":"date","kind":"date","config":{"withTime":true}}]}`)
		r := f.batch("", insert(id, record{"a/b": "unknown", "j": "", "n": 0, "date": "2026-11-16T10:00:00+08:00"}, record{"a/b": "2026-11-16T02:00:00Z", "j": nil, "n": nil}, record{"a/b": "0", "j": "false"}))
		mustStatus(t, r, "")
		for i, text := range []string{"unknown", "2026-11-16T02:00:00Z"} {
			x := f.exact(id, record{"rows": []any{r.Items[i].RowID}})
			p := f.page(id, record{"filter": record{"field": "a/b", "op": "eq", "value": text}})
			if x.Items[0].Row.RowID != r.Items[i].RowID || len(p.Items) != 1 || p.Items[0].RowID != r.Items[i].RowID {
				t.Fatal(text, x, p)
			}
		}
		zero, null, missing := r.Items[0].RowID, r.Items[1].RowID, r.Items[2].RowID
		for _, tc := range []struct {
			filter record
			want   []base.WorkspaceRowID
		}{
			{record{"op": "exists", "field": "n"}, []base.WorkspaceRowID{zero, null}},
			{record{"op": "isNull", "field": "n"}, []base.WorkspaceRowID{null}},
			{record{"op": "isMissing", "field": "n"}, []base.WorkspaceRowID{missing}},
			{record{"op": "eq", "field": "n", "value": 0}, []base.WorkspaceRowID{zero}},
			{record{"op": "not", "args": []record{{"op": "eq", "field": "n", "value": 0}}}, []base.WorkspaceRowID{null, missing}},
			{record{"op": "eq", "field": "date", "value": "2026-11-16T02:00:00Z"}, []base.WorkspaceRowID{zero}},
		} {
			var got []base.WorkspaceRowID
			for _, row := range f.page(id, record{"filter": tc.filter}).Items {
				got = append(got, row.RowID)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("filter %v returned rows %v, want %v", tc.filter, got, tc.want)
			}
		}
		for _, query := range []record{{"filter": record{"field": "j", "op": "hasAll", "values": []string{"a"}}}, {"filter": record{"all": true, "field": "n"}}, {"filter": record{"op": "not", "args": []any{}}}, {"filter": record{"field": "n", "op": "range", "start": 2, "end": 1}}, {"where": record{"n": 1, string(def.Fields[2].ID): 1}}, {"where": record{}, "filter": record{"all": true}}} {
			if _, err := f.s.Rows(f.ctx, wire(t, id), wire(t, query)); err == nil {
				t.Fatal("invalid query accepted", query)
			}
		}
		if _, err := table.Create("/data/bad.data", jsontext.Value(`{"fields":[{"name":"j","kind":"json"}]}`), nil); err == nil {
			t.Fatal("retired JSON field kind accepted")
		}
		for _, value := range []any{nil, "", "plain"} {
			req := record{"updates": []record{{"row": r.Items[0].RowID, "set": record{"j": value}}}}
			request := uuid.NewV7().String()
			updated, err := f.s.Update(f.ctx, wire(t, id), wire(t, req), request)
			if err != nil {
				t.Fatal(err)
			}
			mustStatus(t, updated, "")
			got := f.exact(id, record{"rows": []any{r.Items[0].RowID}, "fields": []string{"j"}})
			if string(got.Items[0].Row.Values[string(def.Fields[1].ID)]) != string(wire(t, value)) {
				t.Fatal("discarded text value", got)
			}
			_, err = f.s.Update(f.ctx, wire(t, id), wire(t, record{"updates": []record{{"row": r.Items[0].RowID, "unset": []string{"j"}}}}), request)
			if business(err) == nil || business(err).Code != "idempotency_conflict" {
				t.Fatalf("clearing a field reused the explicit value receipt: %v", err)
			}
		}
		for i, want := range []string{"0", "null", ""} {
			input := record{"rows": []any{r.Items[i].RowID}, "fields": []any{def.Fields[2].ID}, "cellOnly": true}
			exactRes := f.exact(id, input)
			row := exactRes.Items[0].Row
			if string(row.Values[string(def.Fields[2].ID)]) != want || exactRes.Refs != nil || row.Meta != nil || row.RowID != r.Items[i].RowID {
				t.Fatal("cellOnly changed presence or identity", row)
			}
		}
		for _, input := range []record{{"rows": []any{r.Items[0].RowID}, "fields": []string{"n"}, "cellOnly": true}, {"rows": []any{record{"key": record{"a/b": "unknown"}}}, "fields": []any{def.Fields[2].ID}, "cellOnly": true}, {"rows": []any{r.Items[0].RowID}, "fields": []any{def.Fields[2].ID}, "cellOnly": true, "includeMeta": true}, {"rows": []any{r.Items[0].RowID}, "view": "Table"}} {
			if _, err := f.s.Exact(f.ctx, wire(t, id), wire(t, input)); err == nil {
				t.Fatal("accepted mixed exact request", input)
			}
		}
	})
}

func TestSearchRowRollbackAndSelection(t *testing.T) {
	t.Parallel()
	independentHandles(t, func(t *testing.T, store *db.Store, h, peer *database.Handle) {
		f := fixture(t, store, h)
		id, def := f.table("/data/rowfailure.data", `{"fields":[{"name":"word","kind":"text"},{"name":"other","kind":"text"}],"fullText":["word"]}`)
		observer := fixture(t, db.New(peer), peer)
		r := mustStatus(t, f.batch("", insert(id, record{"word": "beforeToken", "other": "laterToken"})), "")
		fail := true
		cb := h.Write().Callback().Create()
		if err := cb.Before("gorm:create").Register("typed_search_receipt_failure", func(tx *gorm.DB) {
			if fail && tx.Statement.Table == "workspace_receipts" {
				tx.AddError(fmt.Errorf("fixture receipt fault"))
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := cb.Remove("typed_search_receipt_failure"); err != nil {
				t.Error(err)
			}
		})
		input := wire(t, record{"updates": []record{{"row": r.RowID, "expect": record{"word": "beforeToken"}, "set": record{"word": "afterToken"}}}})
		result, err := f.s.Update(f.ctx, wire(t, id), input, "")
		if err == nil || result.Status == "committed" {
			t.Fatal(result, err)
		}
		hits := func(text string) int {
			t.Helper()
			res, e := observer.s.Search(f.ctx, model.ContentSearch{Query: text, Table: &model.WorkspaceTarget{Ref: &model.WorkspaceBinding{NodeID: id}}})
			if e != nil {
				t.Fatal(e)
			}
			return len(res.Items)
		}
		check := func(word string, expected int) {
			t.Helper()
			if n := hits(word); n != expected {
				t.Fatalf("search %q: got %d want %d", word, n, expected)
			}
		}
		row := observer.exact(id, record{"rows": []any{r.RowID}}).Items[0].Row
		if row.ETag != r.ETag || string(row.Values[string(def.Fields[0].ID)]) != `"beforeToken"` {
			t.Fatal(row)
		}
		check("beforeToken", 1)
		check("afterToken", 0)
		fail = false
		result, err = f.s.Update(f.ctx, wire(t, id), input, "")
		if err != nil {
			t.Fatal(err)
		}
		mustStatus(t, result, "")
		check("beforeToken", 0)
		check("afterToken", 1)
		check("laterToken", 0)
		f.editDefinition(id, func(d *model.TableDefinition) { d.FullText = []base.WorkspaceFieldID{def.Fields[1].ID} })
		check("afterToken", 0)
		check("laterToken", 1)
		predicate := record{"op": "text.search", "field": "other", "value": "laterToken"}
		made, err := f.s.CreateView(f.ctx, wire(t, id), wire(t, record{"name": "selected", "filter": predicate}), "")
		if err != nil {
			t.Fatal(err)
		}
		view := mustStatus(t, made, "")
		if len(f.page(id, record{"view": view.ViewID}).Items) != 1 {
			t.Fatal("saved lexical predicate lost")
		}
		mustStatus(t, f.batch("", record{"kind": "table_delete", "table": id, "filter": predicate, "maxRows": 1}), "")
		check("laterToken", 0)
	})
}

func TestTypedGroupPages(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		id, def := f.table("/data/groups.data", `{"fields":[{"name":"n","kind":"number"},{"name":"when","kind":"createdAt"},{"name":"flag","kind":"checkbox"}]}`)
		r := f.batch("", insert(id, record{}, record{"n": nil, "flag": false}, record{"n": 0, "flag": true}, record{"n": 0, "flag": true}))
		mustStatus(t, r, "")
		q := record{"aggregate": []record{{"name": "count", "op": "count"}}, "groupBy": []string{"n"}, "limit": 1, "before": "END"}
		for _, expect := range []string{"0", "null", ""} {
			p := f.stats(id, q)
			if len(p.Items) != 1 {
				t.Fatal(p)
			}
			g := p.Items[0]["group"].(map[string]jsontext.Value)
			if string(g[string(def.Fields[0].ID)]) != expect {
				t.Fatal(p, expect)
			}
			q["before"] = p.Pagination.BeforeCursor
			if expect == "0" && p.Items[0]["count"] != float64(2) {
				t.Fatal(p)
			}
		}
		for _, name := range []string{"when", "flag"} {
			p := f.stats(id, record{"aggregate": []record{{"name": "n", "op": "count"}}, "groupBy": []string{name}})
			if len(p.Items) == 0 {
				t.Fatal(name, p)
			}
			page := f.page(id, record{"sort": []record{{"field": name}}, "limit": 2})
			if len(f.page(id, record{"sort": []record{{"field": name}}, "after": page.Pagination.AfterCursor}).Items) != 2 {
				t.Fatal("lost audit/boolean boundary", name)
			}
		}
		mustStatus(t, f.batch("", insert(id, record{"n": 9007199254740991}, record{"n": 1})), "")
		if _, err := f.s.Stats(f.ctx, wire(t, id), wire(t, record{"aggregate": []record{{"name": "sum", "op": "sum", "field": "n"}}})); business(err) == nil || business(err).Code != "out_of_range" {
			t.Fatalf("unsafe statistic: %v", err)
		}
	})
}

func TestExactIdentityAndWriterGuards(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		id, def := f.table("/data/guards.data", sampleDefinition)
		before := mustStatus(t, f.batch("", insert(id, record{"Code": "A", "Amount": 2, "raw": `{"note":"old","active":true}`})), "")
		up := update(id, before.RowID, record{"Amount": 0, "raw": `{"note":"","active":false}`})
		up["updates"].([]record)[0]["expect"] = record{"Amount": 2}
		current := mustStatus(t, f.batch("", up), "")
		mustStatus(t, f.batch("", exactDelete(id, before)), "etag_conflict")
		row := f.exact(id, record{"rows": []any{before.RowID}}).Items[0].Row
		if row.RowID != before.RowID || row.ETag != current.ETag || string(row.Values[string(def.Fields[1].ID)]) != "0" || string(row.Values[string(def.Fields[5].ID)]) != `"{\"note\":\"\",\"active\":false}"` {
			t.Fatal(row)
		}
		second := mustStatus(t, f.batch("", insert(id, record{"Code": "B"})), "")
		unchanged := update(id, second.RowID, record{"Code": "B"})
		unchanged["updates"].([]record)[0]["expect"] = record{"Code": "B"}
		if got := mustStatus(t, f.batch("", unchanged), ""); got.ETag != second.ETag || got.Status != "unchanged" {
			t.Fatal(got)
		}
		ordinary := record{"row": second.RowID, "set": record{"Code": "B"}, "expect": record{"Code": "B"}}
		dup := f.batch("", record{"kind": "table_update", "table": id, "updates": []record{ordinary, ordinary}})
		mustStatus(t, dup, "invalid_field")
		inserted := insert(id, record{"Code": "new"})
		inserted["refs"] = []string{"new"}
		locked := update(id, record{"batchRef": "new"}, record{"Amount": 201})
		success := f.batch("", inserted, locked)
		item := mustStatus(t, success, "")
		final := f.exact(id, record{"rows": []any{item.RowID}}).Items[0].Row
		if final.ETag != item.ETag || final.ETag != success.Items[1].ETag || string(final.Values[string(def.Fields[1].ID)]) != "201" {
			t.Fatal(final, success.Items)
		}
		inserted["rows"] = []record{{"Code": "rolled back"}}
		locked["updates"].([]record)[0]["expect"] = record{"Amount": 9}
		failed := f.batch("", inserted, locked)
		mustStatus(t, failed, "cell_conflict")
		if failed.Items[0].Status != "rolled_back" || len(f.page(id, record{"filter": record{"field": "Code", "op": "eq", "value": "rolled back"}}).Items) != 0 {
			t.Fatal(failed)
		}
		var node model.WorkspaceNode
		if err := h.Read().Where("id=?", id).Take(&node).Error; err != nil {
			t.Fatal(err)
		}
		moved, err := f.s.Move(f.ctx, model.WorkspaceMove{RequestID: uuid.NewV7().String(), Path: "/data/guards.data", IfMatch: db.WorkspaceETag(node), Destination: "/data/moved.data"})
		if err != nil {
			t.Fatal(err)
		}
		mustStatus(t, moved, "")
		f.table("/data/guards.data", sampleDefinition)
		bound, err := f.s.Exact(f.ctx, wire(t, record{"nodeID": id, "admissionPath": "/data/guards.data"}), wire(t, record{"rows": []any{item.RowID}}))
		if err != nil || bound.TableID != id || bound.Items[0].Row.ETag != final.ETag {
			t.Fatal(bound, err)
		}
	})
}

func TestTypedDeleteWhereMatchesPreview(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		id, _ := f.table("/data/delete.data", `{"fields":[{"name":"amount","kind":"number"}]}`)
		r := f.batch("", insert(id, record{"amount": 100}, record{"amount": 100}))
		mustStatus(t, r, "")
		filter := record{"op": "eq", "field": "amount", "value": 100}
		if len(f.page(id, record{"filter": filter}).Items) != 2 {
			t.Fatal("wrong preview")
		}
		third := mustStatus(t, f.batch("", insert(id, record{"amount": 100})), "")
		del := func(maxRows, count int) model.WorkspaceWriteResult {
			body := record{"filter": filter, "maxRows": maxRows}
			if count >= 0 {
				body["expectedCount"] = count
			}
			res, err := f.s.Delete(f.ctx, wire(t, id), wire(t, body), "")
			if err != nil {
				t.Fatal(err)
			}
			return res
		}
		mustStatus(t, del(2, -1), "limit_exceeded")
		if len(f.page(id, record{"filter": filter}).Items) != 3 {
			t.Fatal("bounded delete removed a prefix")
		}
		mustStatus(t, f.batch("", exactDelete(id, r.Items[0]), exactDelete(id, r.Items[1])), "")
		fourth := mustStatus(t, f.batch("", insert(id, record{"amount": 100})), "")
		mustStatus(t, del(4, 3), "count_mismatch")
		item := mustStatus(t, del(4, 2), "")
		if len(item.RowIDs) != 2 || !slices.Contains(item.RowIDs, third.RowID) || !slices.Contains(item.RowIDs, fourth.RowID) || len(f.page(id, record{}).Items) != 0 {
			t.Fatal("delete froze preview identities", item)
		}
	})
}

func TestWorkspaceDefinitionSerializesOtherWrites(t *testing.T) {
	t.Parallel()
	independentHandles(t, func(t *testing.T, store *db.Store, h, peer *database.Handle) {
		f := fixture(t, store, h)
		id, def := f.table("/data/lock.data", `{"fields":[{"name":"customer","kind":"text"}]}`)
		one := mustStatus(t, f.batch("", insert(id, record{"customer": "before"})), "")
		previous := f.page(id, record{})
		target := wire(t, id)
		input := wire(t, record{"ifDefinitionETag": previous.DefinitionETag, "rows": []record{{"customer": "concurrent"}}})
		ctx, cancel := context.WithTimeout(f.ctx, 4*time.Second)
		defer cancel()
		staged, observed := make(chan struct{}), make(chan struct{})
		callbacks := h.Write().Callback().Update()
		if err := callbacks.After("gorm:update").Register("staged_definition_read", func(tx *gorm.DB) {
			if tx.Statement.Table == "workspace_definitions" {
				close(staged)
				select {
				case <-observed:
				case <-ctx.Done():
					tx.AddError(ctx.Err())
				}
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := callbacks.Remove("staged_definition_read"); err != nil {
				t.Error(err)
			}
		})
		type outcome struct {
			page    model.RowsPage
			receipt model.WorkspaceWriteResult
			err     error
		}
		done := make(chan outcome, 1)
		go func() {
			var out outcome
			defer func() { done <- out }()
			select {
			case <-staged:
			case <-ctx.Done():
				out.err = ctx.Err()
				return
			}
			other := New(db.New(peer), nil)
			out.page, out.err = other.Rows(ctx, target, jsontext.Value(`{"fields":["customer"]}`))
			close(observed)
			if out.err == nil {
				out.receipt, out.err = other.Insert(ctx, target, input, "")
			}
		}()
		f.editDefinition(id, func(d *model.TableDefinition) { d.Fields[0].Name = "client" })
		out := <-done
		if out.err != nil || out.page.DefinitionETag != previous.DefinitionETag || len(out.page.Items) != 1 || out.page.Items[0].RowID != one.RowID {
			t.Fatalf("uncommitted definition escaped: %+v %v", out.page, out.err)
		}
		mustStatus(t, out.receipt, "schema_changed")
		current := f.page(id, record{"fields": []string{"client"}})
		if current.DefinitionETag == previous.DefinitionETag || len(current.Items) != 1 || current.Items[0].ETag != one.ETag || string(current.Items[0].Values[string(def.Fields[0].ID)]) != `"before"` {
			t.Fatal("stale row or rename rewrote values", current)
		}
	})
}

func TestTableLocationGuard(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		if err := store.WorkspaceWrite(f.ctx, func(tx *db.WorkspaceTx) error { _, err := tx.CreateNode("/data/team", "directory", ""); return err }); err != nil {
			t.Fatal(err)
		}
		id, _ := f.table("/data/team/tasks.data", sampleDefinition)
		unchanged, _ := f.table("/data/other.data", sampleDefinition)
		node := func(id base.WorkspaceNodeID) model.WorkspaceNode {
			t.Helper()
			var n model.WorkspaceNode
			if err := h.Read().First(&n, "id=?", id).Error; err != nil {
				t.Fatal(err)
			}
			return n
		}
		version := node(id)
		other := db.WorkspaceETag(node(unchanged))
		rows := f.page(id, record{})
		result, err := f.s.Move(f.ctx, model.WorkspaceMove{RequestID: uuid.NewV7().String(), Path: "/data/team", IfMatch: db.WorkspaceETag(node(version.ParentID)), Destination: "/data/moved"})
		if err != nil {
			t.Fatal(err)
		}
		mustStatus(t, result, "")
		if db.WorkspaceETag(node(id)) == db.WorkspaceETag(version) || db.WorkspaceETag(node(unchanged)) != other || f.page(id, record{}).DefinitionETag != rows.DefinitionETag {
			t.Fatal("moving ancestor did not isolate the table location guard")
		}
		movedVersion := db.WorkspaceETag(node(id))
		f.editDefinition(id, func(d *model.TableDefinition) { d.Name = "Current tasks" })
		if db.WorkspaceETag(node(id)) == movedVersion || f.page(id, record{}).DefinitionETag == rows.DefinitionETag {
			t.Fatal("definition edit did not invalidate the destructive guard")
		}
	})
}

func TestTypedOrderAndIndexPlan(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		id, _ := f.table("/data/index.data", `{"fields":[{"name":"size","kind":"number"},{"name":"key","kind":"text"},{"name":"words","kind":"text"}],"fullText":["words"],"indexes":[{"name":"size","fields":["size"]},{"name":"long key","fields":["key"]}]}`)
		prefix := strings.Repeat("界", 64)
		rows := []record{{"size": nil, "key": prefix + "a", "words": "planterm"}, {"key": prefix + "b"}, {"size": 0}, {"size": 0}}
		for n := range 32 {
			rows = append(rows, record{"size": n + 1})
		}
		r := f.batch("", insert(id, rows...))
		mustStatus(t, r, "")
		var statement string
		var params []any
		callbacks := h.Read().Callback().Query()
		if err := h.Write().Exec("ANALYZE workspace_rows").Error; err != nil {
			t.Fatal(err)
		}
		if err := callbacks.After("gorm:query").Register("typed_index_plan", func(tx *gorm.DB) {
			if _, ok := tx.Statement.Dest.(*[]model.WorkspaceRow); ok {
				statement = tx.Statement.SQL.String()
				params = slices.Clone(tx.Statement.Vars)
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := callbacks.Remove("typed_index_plan"); err != nil {
				t.Error(err)
			}
		})
		ftsIndex := "VIRTUAL TABLE INDEX"
		if h.Backend() == database.PostgreSQL {
			ftsIndex = "idx_search_vector"
		}
		for _, tc := range []struct {
			field, op, index string
			v                any
			row              base.WorkspaceRowID
		}{{"size", "eq", db.WorkspaceIndexName(id, "size"), 17, r.Items[20].RowID}, {"key", "eq", db.WorkspaceIndexName(id, "long key"), prefix + "b", r.Items[1].RowID}, {"words", "text.search", ftsIndex, "planterm", r.Items[0].RowID}} {
			page := f.page(id, record{"filter": record{"op": tc.op, "field": tc.field, "value": tc.v}})
			if len(page.Items) != 1 || page.Items[0].RowID != tc.row {
				t.Fatal("wrong residual", page)
			}
			err := h.Read().Transaction(func(tx *gorm.DB) error {
				prefix := "EXPLAIN QUERY PLAN "
				if h.Backend() == database.PostgreSQL {
					prefix = "EXPLAIN "
					if err := tx.Exec("SET LOCAL enable_seqscan = off").Error; err != nil {
						return err
					}
				}
				plan, err := tx.Statement.ConnPool.QueryContext(t.Context(), prefix+statement, params...)
				if err != nil {
					return err
				}
				defer plan.Close()
				var details []string
				for plan.Next() {
					var line string
					if h.Backend() == database.PostgreSQL {
						err = plan.Scan(&line)
					} else {
						var id, parent, flags int
						err = plan.Scan(&id, &parent, &flags, &line)
					}
					if err != nil {
						return err
					}
					details = append(details, line)
				}
				if err := plan.Err(); err != nil {
					return err
				}
				text := strings.Join(details, "\n")
				if !strings.Contains(text, tc.index) {
					t.Fatalf("missing declared index: %s", text)
				}
				t.Log(text)
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		sort := []record{{"field": "size"}}
		page := f.page(id, record{"sort": sort, "limit": 4})
		if page.Items[0].RowID != r.Items[1].RowID || page.Items[1].RowID != r.Items[0].RowID || page.Items[2].RowID >= page.Items[3].RowID {
			t.Fatal("missing/null/tie order", page.Items)
		}
		for _, q := range []record{{"after": page.Pagination.AfterCursor, "fields": []string{}, "sort": sort}, {"after": page.Pagination.AfterCursor, "sort": []record{{"field": "size", "desc": true}}}, {"after": "END"}, {"after": "!!!!"}} {
			if _, err := f.s.Rows(f.ctx, wire(t, id), wire(t, q)); err == nil {
				t.Fatal("accepted mismatched/malformed cursor", q)
			}
		}
		big := strings.Repeat("x", 9000)
		mustStatus(t, f.batch("", insert(id, record{"key": big + "a"}, record{"key": big + "b"})), "")
		if _, err := f.s.Rows(f.ctx, wire(t, id), wire(t, record{"filter": record{"op": "prefix", "field": "key", "value": big}, "sort": []record{{"field": "key"}}, "limit": 1})); business(err) == nil || business(err).Code != "limit_exceeded" {
			t.Fatal("unusable next cursor", err)
		}
	})
}
