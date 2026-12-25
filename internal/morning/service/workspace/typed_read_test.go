package workspace

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	basehttp "github.com/vibeidle/morning/internal/base/http"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace/table"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func (f writerFixture) exact(id base.WorkspaceNodeID, input record) model.ExactResult {
	f.t.Helper()
	r, err := f.s.Exact(f.ctx, wire(f.t, id), wire(f.t, input))
	if err != nil {
		f.t.Fatal(err)
	}
	return r
}
func (f writerFixture) page(id base.WorkspaceNodeID, input record) model.RowsPage {
	f.t.Helper()
	r, err := f.s.Rows(f.ctx, wire(f.t, id), wire(f.t, input))
	if err != nil {
		f.t.Fatal(err)
	}
	return r
}
func (f writerFixture) stats(id base.WorkspaceNodeID, input record) model.StatsPage {
	f.t.Helper()
	r, err := f.s.Stats(f.ctx, wire(f.t, id), wire(f.t, input))
	if err != nil {
		f.t.Fatal(err)
	}
	return r
}

func TestFullCellEnvelope(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		id, def := f.table("/data/large.data", `{"fields":[{"name":"text","kind":"text"},{"name":"raw","kind":"text"}]}`)
		for _, field := range def.Fields {
			cell := func(pad string) jsontext.Value {
				return wire(t, "<&>"+pad)
			}
			header, err := sqltype.EncodeJSON(record{string(field.ID): cell("")})
			if err != nil {
				t.Fatal(err)
			}
			val := cell(strings.Repeat("x", table.MaxRowBytes-len(header.Bytes())-1))
			r := f.batch("", insert(id, record{string(field.ID): val}))
			item := mustStatus(t, r, "")
			if err := store.WorkspaceWrite(f.ctx, func(tx *db.WorkspaceTx) error { return tx.ReceiptCapacity(time.Now().Add(8*24*time.Hour), 0) }); err != nil {
				t.Fatal(err)
			}
			if numberOf(t, h.Read(), "workspace_receipts", "request_id=?", r.RequestID) != 0 {
				t.Fatal("expired receipt retained")
			}
			input := record{"rows": []any{item.RowID}, "fields": []any{field.ID}}
			if _, err := f.s.Exact(f.ctx, wire(t, id), wire(t, input)); business(err) == nil || business(err).Code != "limit_exceeded" {
				t.Fatalf("ordinary exact admitted oversize item: %v", err)
			}
			if _, err := f.s.Rows(f.ctx, wire(t, id), wire(t, record{"fields": []any{field.ID}, "filter": record{"op": "isNotEmpty", "field": field.ID}})); business(err) == nil || business(err).Code != "limit_exceeded" {
				t.Fatalf("ordinary page without previewText admitted oversize row: %v", err)
			}
			previewPage, err := f.s.Rows(f.ctx, wire(t, id), wire(t, record{"fields": []any{field.ID}, "filter": record{"op": "isNotEmpty", "field": field.ID}, "previewText": true}))
			if err != nil || len(previewPage.Items) != 1 || !slices.Contains(previewPage.Items[0].TruncatedFields, string(field.ID)) {
				t.Fatalf("previewText page should return bounded truncated preview for oversize first row: page=%+v err=%v", previewPage, err)
			}
			if size, sErr := successBytes(previewPage); sErr != nil || size > table.MaxRowBytes {
				t.Fatalf("truncated preview page exceeded MaxRowBytes: size=%d err=%v", size, sErr)
			}
			input["cellOnly"] = true
			result := f.exact(id, input)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest("POST", "/", nil)
			basehttp.Success(c, result)
			if rec.Code != 200 || rec.Body.Len() > 258<<10 || bytes.Contains(rec.Body.Bytes(), []byte(`\u003c`)) || bytes.Contains(rec.Body.Bytes(), []byte(`"display"`)) {
				t.Fatalf("cell envelope: HTTP %d, %d bytes", rec.Code, rec.Body.Len())
			}
			var actual struct {
				Data model.ExactResult `json:"data"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &actual); err != nil {
				t.Fatal(err)
			}
			got := actual.Data.Items[0].Row.Values[string(field.ID)]
			a, err := sqltype.ParseJSON(got)
			if err != nil {
				t.Fatal(err)
			}
			b, err := sqltype.ParseJSON(val)
			if err != nil || !bytes.Equal(a.Bytes(), b.Bytes()) {
				t.Fatal("response lost canonical cell")
			}
			t.Logf("kind=%s successBodyBytes=%d", field.Kind, rec.Body.Len())
			up := update(id, item.RowID, record{string(field.ID): val})
			up["updates"].([]record)[0]["expect"] = record{string(field.ID): got}
			checked := mustStatus(t, f.batch("", up), "")
			if checked.Status != "unchanged" || checked.ETag != item.ETag {
				t.Fatal("copied cell failed expect")
			}
		}
	})
}

func TestFullKeyset(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		id, _ := f.table("/data/ordered.data", `{"fields":[{"name":"title","kind":"text"}],"indexes":[{"name":"by title","fields":["title"]}]}`)
		prefix := strings.Repeat("界", 64)
		r := f.batch("", insert(id, record{"title": prefix + "z"}, record{"title": prefix + "a"}, record{"title": prefix + "b"}))
		mustStatus(t, r, "")
		sort := []record{{"field": "title"}}
		sorted := f.page(id, record{"sort": sort, "limit": 1})
		if sorted.Items[0].RowID != r.Items[1].RowID {
			t.Fatal("prefix replaced sort")
		}
		next := f.page(id, record{"sort": sort, "after": sorted.Pagination.AfterCursor})
		if len(next.Items) != 2 || next.Items[0].RowID != r.Items[2].RowID || next.Items[1].RowID != r.Items[0].RowID {
			t.Fatal("lost full boundary")
		}
		for i, v := range r.Items {
			if err := h.Write().Model(&model.WorkspaceRow{}).Where("id=?", v.RowID).UpdateColumn("position", int64(1<<58)+int64(i)).Error; err != nil {
				t.Fatal(err)
			}
		}
		manual := f.page(id, record{"limit": 1})
		beyond := f.page(id, record{"after": manual.Pagination.AfterCursor})
		if len(beyond.Items) != 2 || beyond.Items[0].RowID != r.Items[1].RowID {
			t.Fatal("BIGINT boundary rounded")
		}
		incoming := insert(id, record{"title": "inserted"})
		incoming["position"] = record{"after": r.Items[0].RowID}
		mustStatus(t, f.batch("", incoming), "")
		_, err := f.s.Rows(f.ctx, wire(t, id), wire(t, record{"after": manual.Pagination.AfterCursor}))
		if err == nil || business(err) == nil || business(err).Code != "cursor_stale" || !strings.Contains(err.Error(), "renumbered") {
			t.Fatalf("obsolete manual coordinate: %v", err)
		}
		if len(f.page(id, record{"after": sorted.Pagination.AfterCursor, "sort": sort}).Items) != 2 {
			t.Fatal("explicit cursor invalidated by renumber")
		}
		last := f.page(id, record{"before": "END", "limit": 1})
		if len(last.Items) != 1 || last.Pagination.HasMoreAfter || !last.Pagination.HasMoreBefore {
			t.Fatal(last)
		}
		anchor := f.page(id, record{"before": last.Pagination.BeforeCursor, "limit": 1})
		mustStatus(t, f.batch("", exactDelete(id, r.Items[2])), "")
		empty := f.page(id, record{"after": anchor.Pagination.AfterCursor})
		if len(empty.Items) != 0 || empty.Pagination.HasMoreAfter || empty.Pagination.BeforeCursor != anchor.Pagination.AfterCursor {
			t.Fatal("empty strict sides", empty)
		}
	})
}

func TestStatsAndSearchProjection(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		id, def := f.table("/data/status.data", `{"fields":[{"name":"Status","kind":"select","config":{"options":[{"name":"New"},{"name":"Won"}]}},{"name":"Size","kind":"number"},{"name":"Skills","kind":"multiSelect","config":{"options":[{"name":"Go"},{"name":"SQL"}]}},{"name":"Title","kind":"text","primary":true}],"fullText":["Status","Skills"],"indexes":[{"name":"ordered","fields":["Status"]}]}`)
		r := f.batch("", insert(id, record{"Status": "New", "Size": 11, "Skills": []string{"Go", "SQL"}}, record{"Status": "Won", "Size": 2}, record{"Title": "other"}))
		mustStatus(t, r, "")
		shorthand := record{"Status": "New", "Size": record{"gt": 10, "lte": 50}, "Skills": record{"hasAll": []string{"Go", "SQL"}}}
		ast := record{"op": "and", "args": []record{{"field": "Status", "op": "is", "value": "New"}, {"field": "Size", "op": "gt", "value": 10}, {"field": "Size", "op": "lte", "value": 50}, {"field": "Skills", "op": "hasAll", "values": []string{"Go", "SQL"}}}}
		for _, query := range []record{{"where": shorthand}, {"filter": ast}} {
			query["fields"] = []string{"Status"}
			query["includeCount"] = true
			page := f.page(id, query)
			if page.Total == nil || *page.Total != 1 || len(page.Fields) != 1 || len(page.Items) != 1 || page.Items[0].RowID != r.Items[0].RowID || len(page.Items[0].Values) != 1 {
				t.Fatal(page)
			}
		}
		measures := []record{{"name": "n", "op": "count"}, {"name": "s", "op": "sum", "field": "Size"}, {"name": "avg", "op": "avg", "field": "Size"}}
		group := f.stats(id, record{"aggregate": measures, "groupBy": []string{"Status"}})
		if len(group.Items) != 3 || len(group.Items[1]) != 4 || group.Items[1]["s"] != float64(11) || group.Items[1]["rowID"] != nil {
			t.Fatal(group)
		}
		empty := f.stats(id, record{"aggregate": measures, "filter": record{"field": "Size", "op": "gt", "value": 100}})
		if len(empty.Items) != 1 || empty.Items[0]["n"] != float64(0) || empty.Items[0]["s"] != nil || empty.Items[0]["avg"] != nil {
			t.Fatal(empty)
		}
		if len(f.stats(id, record{"aggregate": measures, "groupBy": []string{"Size"}, "filter": record{"field": "Size", "op": "gt", "value": 100}}).Items) != 0 {
			t.Fatal("grouped empty subtotal")
		}
		for chunk := range 2 {
			rows := make([]record, 60)
			for i := range rows {
				rows[i] = record{"Title": fmt.Sprintf("other%d", chunk*60+i)}
			}
			mustStatus(t, f.batch("", insert(id, rows...)), "")
		}
		want := mustStatus(t, f.batch("", insert(id, record{"Title": "needle beyond first page"})), "")
		p := f.page(id, record{"titleContains": "needle", "limit": 1})
		if len(p.Items) != 1 || p.Items[0].RowID != want.RowID {
			t.Fatal("title filter scanned only the first page")
		}
		lex := func(word string) model.RowsPage {
			return f.page(id, record{"filter": record{"field": "Status", "op": "text.search", "value": word}})
		}
		if len(lex("New").Items) != 1 || len(lex("New SQL").Items) != 0 {
			t.Fatal("lexical terms crossed fields")
		}
		f.editDefinition(id, func(d *model.TableDefinition) {
			d.Fields[0].Config.Options[0].Name = "Following"
			slices.Reverse(d.Fields[0].Config.Options)
		})
		if len(lex("New").Items) != 0 {
			t.Fatal("stale label remained")
		}
		ordered := f.page(id, record{"where": record{"Status": record{"isNotEmpty": true}}, "sort": []record{{"field": "Status"}}})
		if len(ordered.Items) != 2 || ordered.Items[0].RowID != r.Items[1].RowID || ordered.Items[1].RowID != r.Items[0].RowID {
			t.Fatal("select used old option order", ordered.Items)
		}
		hit := lex("Following")
		if len(hit.Items) != 1 || hit.Items[0].ETag != r.Items[0].ETag {
			t.Fatal("changed label rewrote row or failed refresh")
		}
		res, err := f.s.Search(f.ctx, model.ContentSearch{Query: "Following SQL", Table: &model.WorkspaceTarget{Ref: &model.WorkspaceBinding{NodeID: id}}})
		if err != nil || len(res.Items) != 1 || res.Items[0].RowID != r.Items[0].RowID || len(res.Items[0].Hits) != 2 {
			t.Fatal(res, err)
		}
		for _, term := range []string{"Won SQL", "needle"} {
			result, err := f.s.Search(f.ctx, model.ContentSearch{Query: term, Table: &model.WorkspaceTarget{Ref: &model.WorkspaceBinding{NodeID: id}}})
			if err != nil || len(result.Items) != 0 {
				t.Fatal("other rows or unselected fields satisfied lexical terms", term, result, err)
			}
		}
		if len(f.page(id, record{"fields": []string{string(def.Fields[1].ID)}}).Fields) != 1 {
			t.Fatal("bad projection")
		}
	})
}

func (f writerFixture) editDefinition(id base.WorkspaceNodeID, edit func(*model.TableDefinition), insertions ...ViewInsertion) {
	f.t.Helper()
	err := f.store.WorkspaceWrite(f.ctx, func(tx *db.WorkspaceTx) error {
		d, err := tx.Definition(id)
		if err != nil {
			return err
		}
		before, err := table.Open(id, d.ETag(), d.Definition.Bytes())
		if err != nil {
			return err
		}
		def := before.Definition()
		edit(&def)
		d.Revision++
		d.Definition, err = sqltype.EncodeJSON(def)
		if err != nil {
			return err
		}
		after, err := table.Open(id, d.ETag(), d.Definition.Bytes())
		if err != nil {
			return err
		}
		if err := tx.UpdateWorkspaceDefinition(d); err != nil {
			return err
		}
		return RefreshDefinitionReads(tx, before, after, insertions)
	})
	if err != nil {
		f.t.Fatal(err)
	}
}

func TestDeletedManualBoundary(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		f := fixture(t, store, handle)
		for _, direction := range []string{"after", "before"} {
			t.Run(direction, func(t *testing.T) {
				id, _ := f.table("/data/"+direction+".data", `{"fields":[{"name":"n","kind":"number"}]}`)
				inserted := f.batch("", insert(id, record{"n": 1}, record{"n": 2}, record{"n": 3}, record{"n": 4}))
				mustStatus(t, inserted, "")
				query := record{"limit": 2}
				if direction == "before" {
					query["before"] = "END"
				}
				rows, err := f.s.Rows(f.ctx, wire(t, id), wire(t, query))
				if err != nil {
					t.Fatal(err)
				}
				anchor, cursor := 1, rows.Pagination.AfterCursor
				want := []base.WorkspaceRowID{inserted.Items[2].RowID, inserted.Items[3].RowID}
				if direction == "before" {
					anchor, cursor = 2, rows.Pagination.BeforeCursor
					want = []base.WorkspaceRowID{inserted.Items[0].RowID, inserted.Items[1].RowID}
				}
				if cursor == "" {
					t.Fatal("missing continuation")
				}
				mustStatus(t, f.batch("", exactDelete(id, inserted.Items[anchor])), "")
				page, err := f.s.Rows(f.ctx, wire(t, id), wire(t, record{direction: cursor}))
				var got []base.WorkspaceRowID
				for _, row := range page.Items {
					got = append(got, row.RowID)
				}
				if err != nil || !slices.Equal(got, want) || page.Pagination.HasMoreBefore != (direction == "after") || page.Pagination.HasMoreAfter != (direction == "before") {
					t.Fatalf("deleted %s boundary: rows=%v want=%v pagination=%+v err=%v", direction, got, want, page.Pagination, err)
				}
			})
		}
	})
}

func TestActuallyExecutedView(t *testing.T) {
	t.Parallel()
	independentHandles(t, func(t *testing.T, store *db.Store, handle, peer *database.Handle) {
		f := fixture(t, store, handle)
		id, def := f.table("/data/sales.data", sampleDefinition)
		target := wire(t, id)
		created := mustStatus(t, f.batch("", insert(id, record{"Code": "a", "Status": "Following"}, record{"Code": "b", "Status": "Won"})), "")
		filter := func(status string) record { return record{"field": "Status", "op": "is", "value": status} }
		made, err := f.s.CreateView(f.ctx, target, wire(t, record{"name": "leads", "filter": filter("Following")}), "")
		if err != nil {
			t.Fatal(err)
		}
		view := mustStatus(t, made, "").ViewID
		first, err := f.s.ReadView(f.ctx, target, view)
		if err != nil {
			t.Fatal(err)
		}
		updated, err := New(db.New(peer), nil).UpdateView(f.ctx, target, view, wire(t, record{"ifViewETag": first.ViewETag, "filter": filter("Won")}), "")
		if err != nil {
			t.Fatal(err)
		}
		second := mustStatus(t, updated, "").ViewETag
		page, err := f.s.Rows(f.ctx, target, wire(t, record{"view": view, "fields": []string{"Code"}}))
		if err != nil {
			t.Fatal(err)
		}
		if first.ViewETag == second || page.ViewETag != second || page.ViewID != view || len(page.Items) != 1 || page.Items[0].RowID == created.RowID || string(page.Items[0].Values[string(def.Fields[3].ID)]) != `"b"` {
			t.Fatalf("stale view execution: %+v", page)
		}
		empty, err := f.s.Rows(f.ctx, target, wire(t, record{"view": view, "filter": filter("Following")}))
		if err != nil || empty.ViewID != view || empty.ViewETag != second || len(empty.Items) != 0 {
			t.Fatalf("empty view: %+v %v", empty, err)
		}
		plain, err := f.s.Rows(f.ctx, target, jsontext.Value(`{"fields":[]}`))
		if err != nil || plain.ViewID != "" || plain.ViewETag != "" || len(plain.Items) != 2 || len(plain.Items[0].Values) != 0 {
			t.Fatalf("without view: %+v %v", plain, err)
		}
		exact, err := f.s.Exact(f.ctx, target, wire(t, record{"rows": []base.WorkspaceRowID{created.RowID}, "fields": []string{}}))
		if err != nil || exact.TableID != id || exact.DefinitionETag != page.DefinitionETag || len(exact.Fields) != 0 {
			t.Fatalf("exact metadata: %+v %v", exact, err)
		}
	})
}

func TestExactAndRelatedDisplays(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		targets, def := f.table("/data/targets.data", `{"fields":[{"name":"Code","kind":"text","primary":true},{"name":"More","kind":"text"}]}`)
		r := f.batch("", insert(targets, record{"Code": "A", "More": "private"}, record{"Code": "B"}))
		mustStatus(t, r, "")
		a, b := r.Items[0].RowID, r.Items[1].RowID
		batch := f.exact(targets, record{"rows": []any{b, a, b, base.NewWorkspaceRowID()}})
		if len(batch.Items) != 4 || batch.Items[0].Row.RowID != b || batch.Items[1].Row.RowID != a || batch.Items[2].Row.RowID != b || batch.Items[3].Error.Code != "not_found" {
			t.Fatal(batch)
		}
		source, sd := f.table("/data/links.data", fmt.Sprintf(`{"fields":[{"name":"Link","kind":"relation","config":{"table":%q,"multiple":true}},{"name":"Evidence","kind":"text"},{"name":"File","kind":"file"}]}`, targets))
		doc, err := f.s.WriteFile(f.ctx, model.WorkspaceFileWrite{RequestID: uuid.NewV7().String(), Path: "/data/a.md", IfNoneMatch: "*", Content: "hello"})
		if err != nil {
			t.Fatal(err)
		}
		file := mustStatus(t, doc, "")
		channel := "morning://channels/" + string(base.NewChannelID()) + "/sessions/s/messages/"
		m1 := channel + "1"
		src := mustStatus(t, f.batch("", insert(source, record{"Link": []any{a, a}, "Evidence": m1, "File": file.NodeID})), "")
		saved, err := f.s.CreateView(f.ctx, wire(t, source), wire(t, record{"name": "Target A", "filter": record{"field": "Link", "op": "hasAny", "values": []base.WorkspaceRowID{a}}}), "")
		if err != nil {
			t.Fatal(err)
		}
		byTarget := mustStatus(t, saved, "").ViewID
		check := func(title, path string) {
			t.Helper()
			query := record{"filter": record{"field": "Evidence", "op": "eq", "value": m1}, "includeCount": true, "expand": []string{string(sd.Fields[0].ID)}}
			page := f.page(source, query)
			if len(page.Items) != 1 || *page.Total != 1 || page.Items[0].RowID != src.RowID {
				t.Fatal(page)
			}
			row := page.Items[0]
			var ex []model.ExactItem
			if err := json.Unmarshal(row.Expanded[string(sd.Fields[0].ID)], &ex); err != nil || len(ex) != 2 || ex[0].Row.RowID != a || ex[1].Row.RowID != a || len(ex[0].Row.Values) != 1 || string(ex[0].Row.Values[string(def.Fields[0].ID)]) != fmt.Sprintf("%q", title) {
				t.Fatal(ex, err)
			}
			var message string
			if err := json.Unmarshal(row.Values[string(sd.Fields[1].ID)], &message); err != nil || message != m1 {
				t.Fatal(message, err)
			}
			if page.Refs == nil || page.Refs.Files[file.NodeID].Path != path || page.Refs.Files[file.NodeID].Kind != "document" || page.Refs.Rows[a].Title != title || page.Refs.Rows[a].TableID != targets {
				t.Fatalf("unexpected refs: %+v", page.Refs)
			}
		}
		check("A", "/data/a.md")
		moved, err := f.s.Move(f.ctx, model.WorkspaceMove{RequestID: uuid.NewV7().String(), Path: "/data/a.md", IfMatch: file.ETag, Destination: "/data/b.md"})
		if err != nil {
			t.Fatal(err)
		}
		mustStatus(t, moved, "")
		mustStatus(t, f.batch("", update(targets, a, record{"Code": "Changed"})), "")
		check("Changed", "/data/b.md")
		newA := mustStatus(t, f.batch("", insert(targets, record{"Code": "A"})), "")
		mustStatus(t, f.batch("", insert(source, record{"Link": []any{newA.RowID}})), "")
		linked := f.page(source, record{"view": byTarget})
		if len(linked.Items) != 1 || linked.Items[0].RowID != src.RowID {
			t.Fatal("saved relation predicate followed a reused title", linked)
		}
		for _, fields := range []any{[]string{"More"}, "all"} {
			read := f.exact(source, record{"rows": []any{src.RowID}, "expand": []record{{"field": "Link", "fields": fields}}})
			if !strings.Contains(string(read.Items[0].Row.Expanded[string(sd.Fields[0].ID)]), "private") {
				t.Fatal("lost requested expansion")
			}
		}
	})
}

func TestViewDependencyLifecycle(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		id, def := f.table("/data/views.data", sampleDefinition)
		target := wire(t, id)
		views, err := f.s.ListViews(f.ctx, target)
		if err != nil || len(views) != 1 || !views[0].IsDefault {
			t.Fatal(views, err)
		}
		defaultView := views[0]
		all := stringIDs([]base.WorkspaceFieldID{def.Fields[5].ID, def.Fields[2].ID, def.Fields[4].ID, def.Fields[1].ID, def.Fields[0].ID, def.Fields[3].ID})
		r, err := f.s.CreateView(f.ctx, target, wire(t, record{"name": "Custom", "fieldOrder": all, "hidden": []string{"Amount"}, "widths": record{"Status": 17}, "filter": record{"field": "Status", "op": "is", "value": "Following"}}), "")
		if err != nil {
			t.Fatal(err)
		}
		custom := mustStatus(t, r, "")
		other, err := f.s.ReadView(f.ctx, target, defaultView.ID)
		if err != nil || other.ViewETag != defaultView.ViewETag || other.View.Widths[def.Fields[0].ID] != 0 || slices.Contains(other.View.Hidden, def.Fields[5].ID) {
			t.Fatal(other, err)
		}
		noop, err := f.s.UpdateView(f.ctx, target, custom.ViewID, wire(t, record{"ifViewETag": custom.ViewETag, "widths": record{"Status": 17}}), "")
		if err != nil || mustStatus(t, noop, "").ViewETag != custom.ViewETag {
			t.Fatal(noop, err)
		}
		extra := base.NewWorkspaceFieldID()
		f.editDefinition(id, func(d *model.TableDefinition) {
			d.Fields = append(d.Fields, model.TableField{ID: extra, Name: "New Field", Kind: "text"})
			d.Fields[0].Name = "Phase"
		}, ViewInsertion{Field: extra, After: def.Fields[2].ID})
		page := f.page(id, record{"view": custom.ViewID})
		if slices.IndexFunc(page.Fields, func(h model.TableFieldHeader) bool { return h.ID == extra }) != 2 || slices.ContainsFunc(page.Fields, func(h model.TableFieldHeader) bool { return h.ID == def.Fields[1].ID }) {
			t.Fatal("view order", page.Fields)
		}
		f.editDefinition(id, func(d *model.TableDefinition) { d.Fields[0].Config.Options = d.Fields[0].Config.Options[1:] })
		damaged, err := f.s.ReadView(f.ctx, target, custom.ViewID)
		if err != nil || damaged.Status != "needsRepair" || len(damaged.Issues) != 1 || damaged.Issues[0].FieldID != def.Fields[0].ID || damaged.Issues[0].LastName != "Phase" || !strings.Contains(string(damaged.View.Filter), string(def.Fields[0].Config.Options[0].ID)) {
			t.Fatal(damaged, err)
		}
		if _, err := f.s.Rows(f.ctx, target, wire(t, record{"view": custom.ViewID})); business(err) == nil || business(err).Code != "view_needs_repair" {
			t.Fatal("broken view broadened", err)
		}
		duplicate, err := f.s.DuplicateView(f.ctx, target, custom.ViewID, "copy", "")
		if err != nil {
			t.Fatal(err)
		}
		mustStatus(t, duplicate, "view_needs_repair")
		width, err := f.s.UpdateView(f.ctx, target, custom.ViewID, wire(t, record{"ifViewETag": damaged.ViewETag, "widths": record{"Phase": 100000}}), "")
		if err != nil {
			t.Fatal(err)
		}
		widthTag := mustStatus(t, width, "").ViewETag
		resized, err := f.s.ReadView(f.ctx, target, custom.ViewID)
		if err != nil || resized.Status != "needsRepair" || resized.Issues[0] != damaged.Issues[0] || resized.View.Widths[def.Fields[0].ID] != 100000 {
			t.Fatal("resizing repaired a predicate", resized, err)
		}
		fixed, err := f.s.UpdateView(f.ctx, target, custom.ViewID, wire(t, record{"ifViewETag": widthTag, "filter": nil}), "")
		if err != nil {
			t.Fatal(err)
		}
		mustStatus(t, fixed, "")
		f.page(id, record{"view": custom.ViewID})
		copyReceipt, err := f.s.DuplicateView(f.ctx, target, custom.ViewID, "Alphabetical first", "")
		if err != nil {
			t.Fatal(err)
		}
		duplicateID := mustStatus(t, copyReceipt, "").ViewID
		copyView, err := f.s.ReadView(f.ctx, target, duplicateID)
		if err != nil || copyView.IsDefault || copyView.View.Widths[def.Fields[0].ID] != 100000 || !slices.Equal(copyView.View.Hidden, resized.View.Hidden) || !slices.Equal(copyView.View.FieldOrder, resized.View.FieldOrder) {
			t.Fatal("duplicate did not preserve independent layout", copyView, err)
		}
		old, err := f.s.ReadView(f.ctx, target, defaultView.ID)
		if err != nil {
			t.Fatal(err)
		}
		del, err := f.s.DeleteView(f.ctx, target, old.View.ID, old.ViewETag, "")
		if err != nil {
			t.Fatal(err)
		}
		item := mustStatus(t, del, "")
		nextID := min(custom.ViewID, duplicateID)
		survivor, err := f.s.ReadView(f.ctx, target, nextID)
		if err != nil || !survivor.IsDefault || item.DefaultViewID != nextID || item.DefaultViewETag != survivor.ViewETag {
			t.Fatal(item, survivor, err)
		}
		otherView, err := f.s.ReadView(f.ctx, target, max(custom.ViewID, duplicateID))
		if err != nil {
			t.Fatal(err)
		}
		removed, err := f.s.DeleteView(f.ctx, target, otherView.View.ID, otherView.ViewETag, "")
		if err != nil {
			t.Fatal(err)
		}
		mustStatus(t, removed, "")
		last, err := f.s.DeleteView(f.ctx, target, nextID, survivor.ViewETag, "")
		if err != nil {
			t.Fatal(err)
		}
		mustStatus(t, last, "last_view")
	})
}

func TestRowsPaginationQueryBoundsAndParity(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		var countQueries bool
		var rowSelects, existProbes int
		hook := "test:b3_rows_query_counter"
		recordSQL := func(tx *gorm.DB) {
			if !countQueries {
				return
			}
			sqlText := tx.Statement.SQL.String()
			if !strings.Contains(sqlText, "workspace_rows") {
				return
			}
			rowSelects++
			if strings.HasPrefix(sqlText, "SELECT 1 FROM workspace_rows") {
				existProbes++
			}
		}
		if err := h.Read().Callback().Query().After("gorm:query").Register(hook, recordSQL); err != nil {
			t.Fatal(err)
		}
		if err := h.Read().Callback().Row().After("gorm:row").Register(hook, recordSQL); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = h.Read().Callback().Query().Remove(hook)
			_ = h.Read().Callback().Row().Remove(hook)
		})

		runCounted := func(id base.WorkspaceNodeID, req record) (model.RowsPage, int, int) {
			t.Helper()
			rowSelects, existProbes = 0, 0
			countQueries = true
			page := f.page(id, req)
			countQueries = false
			return page, rowSelects, existProbes
		}
		rowIDs := func(page model.RowsPage) []base.WorkspaceRowID {
			out := make([]base.WorkspaceRowID, len(page.Items))
			for i, item := range page.Items {
				out[i] = item.RowID
			}
			return out
		}

		emptyID, _ := f.table("/data/empty-page.data", `{"fields":[{"name":"n","kind":"number"}]}`)
		for _, req := range []record{{"limit": 2}, {"before": "END", "limit": 2}} {
			p, selects, probes := runCounted(emptyID, req)
			if len(p.Items) != 0 || p.Pagination.HasMoreBefore || p.Pagination.HasMoreAfter || selects != 1 || probes != 0 {
				t.Fatalf("empty table %v: page=%+v selects=%d probes=%d", req, p, selects, probes)
			}
		}

		id, _ := f.table("/data/paged.data", `{"fields":[{"name":"n","kind":"number"}]}`)
		inserted := f.batch("", insert(id, record{"n": 1}, record{"n": 2}, record{"n": 3}, record{"n": 4}, record{"n": 5}))
		mustStatus(t, inserted, "")
		ids := make([]base.WorkspaceRowID, 5)
		for i, item := range inserted.Items {
			ids[i] = item.RowID
		}

		p1, selects, probes := runCounted(id, record{"limit": 2})
		if !slices.Equal(rowIDs(p1), ids[0:2]) || p1.Pagination.HasMoreBefore || !p1.Pagination.HasMoreAfter || p1.Pagination.AfterCursor == "" || selects != 1 || probes != 0 {
			t.Fatalf("first forward page: rows=%v pag=%+v selects=%d probes=%d", rowIDs(p1), p1.Pagination, selects, probes)
		}

		p2, selects, probes := runCounted(id, record{"after": p1.Pagination.AfterCursor, "limit": 2})
		if !slices.Equal(rowIDs(p2), ids[2:4]) || !p2.Pagination.HasMoreBefore || !p2.Pagination.HasMoreAfter || selects != 2 || probes != 1 {
			t.Fatalf("middle forward page: rows=%v pag=%+v selects=%d probes=%d", rowIDs(p2), p2.Pagination, selects, probes)
		}

		p3, selects, probes := runCounted(id, record{"after": p2.Pagination.AfterCursor, "limit": 2})
		if !slices.Equal(rowIDs(p3), ids[4:5]) || !p3.Pagination.HasMoreBefore || p3.Pagination.HasMoreAfter || selects != 2 || probes != 1 {
			t.Fatalf("last forward page: rows=%v pag=%+v selects=%d probes=%d", rowIDs(p3), p3.Pagination, selects, probes)
		}

		b1, selects, probes := runCounted(id, record{"before": "END", "limit": 2})
		if !slices.Equal(rowIDs(b1), ids[3:5]) || !b1.Pagination.HasMoreBefore || b1.Pagination.HasMoreAfter || selects != 1 || probes != 0 {
			t.Fatalf("END backward page: rows=%v pag=%+v selects=%d probes=%d", rowIDs(b1), b1.Pagination, selects, probes)
		}

		b2, selects, probes := runCounted(id, record{"before": b1.Pagination.BeforeCursor, "limit": 2})
		if !slices.Equal(rowIDs(b2), ids[1:3]) || !b2.Pagination.HasMoreBefore || !b2.Pagination.HasMoreAfter || selects != 2 || probes != 1 {
			t.Fatalf("middle backward page: rows=%v pag=%+v selects=%d probes=%d", rowIDs(b2), b2.Pagination, selects, probes)
		}

		b3, selects, probes := runCounted(id, record{"before": b2.Pagination.BeforeCursor, "limit": 2})
		if !slices.Equal(rowIDs(b3), ids[0:1]) || b3.Pagination.HasMoreBefore || !b3.Pagination.HasMoreAfter || selects != 2 || probes != 1 {
			t.Fatalf("first backward page: rows=%v pag=%+v selects=%d probes=%d", rowIDs(b3), b3.Pagination, selects, probes)
		}

		mustStatus(t, f.batch("", exactDelete(id, inserted.Items[4])), "")
		emptyAfter, selects, probes := runCounted(id, record{"after": p2.Pagination.AfterCursor, "limit": 2})
		if len(emptyAfter.Items) != 0 || emptyAfter.Pagination.HasMoreAfter || !emptyAfter.Pagination.HasMoreBefore || emptyAfter.Pagination.BeforeCursor != p2.Pagination.AfterCursor || probes != 1 {
			t.Fatalf("empty page after deleted tail: page=%+v selects=%d probes=%d", emptyAfter, selects, probes)
		}

		mustStatus(t, f.batch("", exactDelete(id, inserted.Items[0]), exactDelete(id, inserted.Items[1])), "")
		deletedPrefix, selects, probes := runCounted(id, record{"after": p1.Pagination.AfterCursor, "limit": 2})
		if !slices.Equal(rowIDs(deletedPrefix), ids[2:4]) || deletedPrefix.Pagination.HasMoreBefore || deletedPrefix.Pagination.HasMoreAfter || probes != 1 {
			t.Fatalf("deleted prefix forward page: rows=%v pag=%+v selects=%d probes=%d", rowIDs(deletedPrefix), deletedPrefix.Pagination, selects, probes)
		}

		trimID, _ := f.table("/data/trim-page.data", `{"fields":[{"name":"payload","kind":"text"}]}`)
		chunk := strings.Repeat("a", 110<<10)
		trimRows := f.batch("", insert(trimID, record{"payload": chunk}, record{"payload": chunk}, record{"payload": chunk}))
		mustStatus(t, trimRows, "")
		tids := []base.WorkspaceRowID{trimRows.Items[0].RowID, trimRows.Items[1].RowID, trimRows.Items[2].RowID}

		tf1, selects, probes := runCounted(trimID, record{"limit": 10})
		if !slices.Equal(rowIDs(tf1), tids[0:2]) || tf1.Pagination.HasMoreBefore || !tf1.Pagination.HasMoreAfter || tf1.Pagination.AfterCursor == "" || selects != 1 || probes != 0 {
			t.Fatalf("trimmed first forward page: rows=%v pag=%+v selects=%d probes=%d", rowIDs(tf1), tf1.Pagination, selects, probes)
		}
		tf2, selects, probes := runCounted(trimID, record{"after": tf1.Pagination.AfterCursor, "limit": 10})
		if !slices.Equal(rowIDs(tf2), tids[2:3]) || !tf2.Pagination.HasMoreBefore || tf2.Pagination.HasMoreAfter || probes != 1 {
			t.Fatalf("trimmed second forward page: rows=%v pag=%+v selects=%d probes=%d", rowIDs(tf2), tf2.Pagination, selects, probes)
		}

		tb1, selects, probes := runCounted(trimID, record{"before": "END", "limit": 10})
		if !slices.Equal(rowIDs(tb1), tids[1:3]) || !tb1.Pagination.HasMoreBefore || tb1.Pagination.HasMoreAfter || tb1.Pagination.BeforeCursor == "" || selects != 1 || probes != 0 {
			t.Fatalf("trimmed END backward page: rows=%v pag=%+v selects=%d probes=%d", rowIDs(tb1), tb1.Pagination, selects, probes)
		}
		tb2, selects, probes := runCounted(trimID, record{"before": tb1.Pagination.BeforeCursor, "limit": 10})
		if !slices.Equal(rowIDs(tb2), tids[0:1]) || tb2.Pagination.HasMoreBefore || !tb2.Pagination.HasMoreAfter || probes != 1 {
			t.Fatalf("trimmed second backward page: rows=%v pag=%+v selects=%d probes=%d", rowIDs(tb2), tb2.Pagination, selects, probes)
		}

		envTrimID, _ := f.table("/data/env-trim-page.data", `{"fields":[{"name":"payload","kind":"text"}]}`)
		envChunk := strings.Repeat("b", (128<<10)-160)
		envRows := f.batch("", insert(envTrimID, record{"payload": envChunk}, record{"payload": envChunk}))
		mustStatus(t, envRows, "")
		eids := []base.WorkspaceRowID{envRows.Items[0].RowID, envRows.Items[1].RowID}

		ef1, selects, probes := runCounted(envTrimID, record{"limit": 10})
		if !slices.Equal(rowIDs(ef1), eids[0:1]) || ef1.Pagination.HasMoreBefore || !ef1.Pagination.HasMoreAfter || ef1.Pagination.AfterCursor == "" || selects != 1 || probes != 0 {
			t.Fatalf("envelope-trimmed forward page: rows=%v pag=%+v selects=%d probes=%d", rowIDs(ef1), ef1.Pagination, selects, probes)
		}
		ef2, selects, probes := runCounted(envTrimID, record{"after": ef1.Pagination.AfterCursor, "limit": 10})
		if !slices.Equal(rowIDs(ef2), eids[1:2]) || !ef2.Pagination.HasMoreBefore || ef2.Pagination.HasMoreAfter || probes != 1 {
			t.Fatalf("envelope-trimmed second forward page: rows=%v pag=%+v selects=%d probes=%d", rowIDs(ef2), ef2.Pagination, selects, probes)
		}

		eb1, selects, probes := runCounted(envTrimID, record{"before": "END", "limit": 10})
		if !slices.Equal(rowIDs(eb1), eids[1:2]) || !eb1.Pagination.HasMoreBefore || eb1.Pagination.HasMoreAfter || eb1.Pagination.BeforeCursor == "" || selects != 1 || probes != 0 {
			t.Fatalf("envelope-trimmed backward page: rows=%v pag=%+v selects=%d probes=%d", rowIDs(eb1), eb1.Pagination, selects, probes)
		}
		eb2, selects, probes := runCounted(envTrimID, record{"before": eb1.Pagination.BeforeCursor, "limit": 10})
		if !slices.Equal(rowIDs(eb2), eids[0:1]) || eb2.Pagination.HasMoreBefore || !eb2.Pagination.HasMoreAfter || probes != 1 {
			t.Fatalf("envelope-trimmed second backward page: rows=%v pag=%+v selects=%d probes=%d", rowIDs(eb2), eb2.Pagination, selects, probes)
		}
	})
}
