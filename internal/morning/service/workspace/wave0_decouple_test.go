package workspace

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
	"uuid"

	"gorm.io/gorm"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace/table"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func TestWave0NoTableTouchLivelockOnRowAndViewWrites(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		id, def := f.table("/data/w02-livelock.data", `{"name":"Tasks","fields":[{"name":"Notes","kind":"text"},{"name":"Title","kind":"text"}]}`)
		ins := f.batch("", insert(id,
			record{"Notes": "10", "Title": "One"},
			record{"Notes": "bad-text", "Title": "Two"},
		))
		mustStatus(t, ins, "")

		req := f.edits(id, record{"op": "convert", "field": "Notes", "to": record{"kind": "number"}})
		impact := f.fieldPreview(id, req)
		if !impact.RequiresClear || impact.TableETag == "" {
			t.Fatalf("expected lossy preview with tableETag, got %+v", impact)
		}
		savedTableETag := impact.TableETag

		r1 := mustStatus(t, f.batch("", insert(id, record{"Notes": "20", "Title": "Three"})), "")
		mustStatus(t, f.batch("", update(id, r1.RowID, record{"Title": "Three-A"})), "")
		mustStatus(t, f.batch("", update(id, ins.Items[0].RowID, record{"Notes": "11"})), "")
		r2 := mustStatus(t, f.batch("", insert(id, record{"Notes": "also-bad", "Title": "Four"})), "")
		mustStatus(t, f.batch("", record{"kind": "table_delete", "table": id, "rows": []record{{"row": r1.RowID, "etag": f.row(r1.RowID).ETag()}}}), "")

		view := f.definition(id).DefaultView
		viewRes, err := f.s.UpdateView(f.ctx, wire(t, id), view.View.ID, wire(t, record{
			"ifViewETag": view.ViewETag,
			"widths":     record{string(def.Fields[0].ID): 240},
		}), "")
		if err != nil || viewRes.Status != "committed" {
			t.Fatalf("UpdateView widths failed: %+v %v", viewRes, err)
		}

		if got := f.definition(id).TableETag; got != savedTableETag {
			t.Fatalf("row/view writes bumped TableETag from %q to %q (causes S2 livelock)", savedTableETag, got)
		}

		req["force"] = true
		req["ifTableMatch"] = savedTableETag
		f.fieldCommit(id, req, "")
		if got := f.definition(id).Fields[0].Kind; got != "number" {
			t.Fatalf("Notes kind = %q, want number", got)
		}
		if f.values(r2.RowID)[def.Fields[0].ID] != nil {
			t.Fatalf("expected incompatible live row value to be cleared")
		}

		id2, def2 := f.table("/data/w02-drop.data", `{"name":"DropMe","fields":[{"name":"Name","kind":"text"}]}`)
		beforeDrop := f.definition(id2)
		mustStatus(t, f.batch("", insert(id2, record{"Name": "row1"})), "")
		v2 := f.definition(id2).DefaultView
		if _, err := f.s.UpdateView(f.ctx, wire(t, id2), v2.View.ID, wire(t, record{
			"ifViewETag": v2.ViewETag,
			"widths":     record{string(def2.Fields[0].ID): 180},
		}), ""); err != nil {
			t.Fatalf("UpdateView widths on drop table: %v", err)
		}
		dropReq := record{
			"ops":              []record{{"op": "dropTable"}},
			"ifDefinitionETag": beforeDrop.DefinitionETag,
			"ifTableMatch":     beforeDrop.TableETag,
		}
		f.fieldCommit(id2, dropReq, "")

		if err := f.store.WorkspaceWrite(f.ctx, func(tx *db.WorkspaceTx) error {
			_, err := tx.CreateNode("/data/sub", "directory", "")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		id3, _ := f.table("/data/sub/w02-move.data", `{"name":"MoveMe","fields":[{"name":"Name","kind":"text"}]}`)
		beforeMove := f.definition(id3)
		parentNode, err := f.s.Read(f.ctx, model.WorkspaceTarget{Path: "/data/sub"})
		if err != nil {
			t.Fatal(err)
		}
		moveRes, err := f.s.Move(f.ctx, model.WorkspaceMove{
			RequestID:   uuid.NewV7().String(),
			Path:        "/data/sub",
			IfMatch:     parentNode.ETag,
			Destination: "/data/sub-renamed",
		})
		if err != nil || moveRes.Status != "committed" {
			t.Fatalf("move parent directory: %+v %v", moveRes, err)
		}
		afterMove := f.definition(id3)
		if afterMove.TableETag == beforeMove.TableETag {
			t.Fatalf("directory move must bump descendant table TableETag, stayed %q", afterMove.TableETag)
		}
		staleDrop := record{
			"ops":              []record{{"op": "dropTable"}},
			"ifDefinitionETag": beforeMove.DefinitionETag,
			"ifTableMatch":     beforeMove.TableETag,
		}
		refused := f.fieldCommit(id3, staleDrop, "etag_conflict")
		if refused.Error == nil || refused.Error.CurrentETag != afterMove.TableETag {
			t.Fatalf("expected etag_conflict with %q after directory move, got %+v", afterMove.TableETag, refused.Error)
		}
	})
}

func TestWave0OptionsRevisionPreventsCursorStale(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		id, _ := f.table("/data/w03-options.data", `{"name":"Tickets","fields":[{"name":"Title","kind":"text","primary":true},{"name":"Status","kind":"select","config":{"options":[{"name":"Open","color":"blue"},{"name":"Closed","color":"green"}]}}]}`)

		rows := make([]record, 25)
		for i := range rows {
			rows[i] = record{"Title": fmt.Sprintf("Ticket %02d", i+1), "Status": "Open"}
		}
		mustStatus(t, f.batch("", insert(id, rows...)), "")

		beforeDef := f.definition(id)
		if beforeDef.OptionsRev != 0 {
			t.Fatalf("initial TableRead.OptionsRev = %d, want 0", beforeDef.OptionsRev)
		}
		page1, err := f.s.Rows(f.ctx, wire(t, id), wire(t, record{"compact": true, "limit": 10}))
		if err != nil {
			t.Fatalf("page1: %v", err)
		}
		if page1.OptionsRev != 0 {
			t.Fatalf("initial RowsPage.OptionsRev = %d, want 0", page1.OptionsRev)
		}
		if len(page1.Items) != 10 || !page1.Pagination.HasMoreAfter || page1.Pagination.AfterCursor == "" {
			t.Fatalf("unexpected page1: len=%d pagination=%+v", len(page1.Items), page1.Pagination)
		}

		insNew := insert(id, record{"Title": "Ticket 26", "Status": "Escalated"})
		insNew["createOptions"] = true
		insRes := mustStatus(t, f.batch("", insNew), "")
		if len(insRes.CreatedOptions) != 1 || insRes.CreatedOptions[0].Name != "Escalated" {
			t.Fatalf("expected CreatedOptions=[Escalated], got %+v", insRes.CreatedOptions)
		}

		addOptReq := f.edits(id, record{
			"op":        "configure",
			"field":     "Status",
			"optionOps": []record{{"op": "add", "name": "Archived"}},
		})
		addOptRes := f.fieldCommit(id, addOptReq, "")
		if len(addOptRes.Items) != 1 || addOptRes.Items[0].Status != "applied" || len(addOptRes.Items[0].OptionIDs) != 1 {
			t.Fatalf("expected applied add option op, got %+v", addOptRes.Items)
		}
		archivedOptID := addOptRes.Items[0].OptionIDs[0]

		afterAddDef := f.definition(id)
		if afterAddDef.DefinitionETag != beforeDef.DefinitionETag {
			t.Fatalf("append-only options bumped DefinitionETag: %q -> %q", beforeDef.DefinitionETag, afterAddDef.DefinitionETag)
		}
		if afterAddDef.OptionsRev != 2 {
			t.Fatalf("after 2 option appends TableRead.OptionsRev = %d, want 2", afterAddDef.OptionsRev)
		}
		optNames := make([]string, 0, len(afterAddDef.Fields[1].Config.Options))
		for _, opt := range afterAddDef.Fields[1].Config.Options {
			optNames = append(optNames, opt.Name)
		}
		if !slices.Contains(optNames, "Escalated") || !slices.Contains(optNames, "Archived") {
			t.Fatalf("new options missing from definition: %v", optNames)
		}

		page2, err := f.s.Rows(f.ctx, wire(t, id), wire(t, record{
			"compact": true,
			"limit":   10,
			"after":   page1.Pagination.AfterCursor,
		}))
		if err != nil {
			t.Fatalf("page2 after option add must not return cursor_stale, got: %v", err)
		}
		if len(page2.Items) != 10 {
			t.Fatalf("expected 10 items on page2, got %d", len(page2.Items))
		}
		if page2.OptionsRev != 2 {
			t.Fatalf("page2.OptionsRev = %d, want 2", page2.OptionsRev)
		}
		var firstTitle string
		if err := json.Unmarshal(page2.Items[0].Values[string(afterAddDef.Fields[0].ID)], &firstTitle); err != nil || firstTitle != "Ticket 11" {
			t.Fatalf("unexpected first item on page2: %q (%v)", firstTitle, err)
		}

		removeReq := f.edits(id, record{
			"op":        "configure",
			"field":     "Status",
			"optionOps": []record{{"op": "remove", "id": archivedOptID}},
		})
		f.fieldCommit(id, removeReq, "")
		afterRemoveDef := f.definition(id)
		if afterRemoveDef.DefinitionETag == beforeDef.DefinitionETag {
			t.Fatalf("removing option must bump DefinitionETag, stayed %q", afterRemoveDef.DefinitionETag)
		}
		_, staleErr := f.s.Rows(f.ctx, wire(t, id), jsontext.Value(wire(t, record{
			"compact": true,
			"limit":   10,
			"after":   page1.Pagination.AfterCursor,
		})))
		if problem := business(staleErr); problem == nil || problem.Code != "cursor_stale" {
			t.Fatalf("expected cursor_stale after option removal, got %v", staleErr)
		}
	})
}

func TestWave0ViewQueryRevSplitAndPagination(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		ch, err := store.EnsureChannel(f.ctx, "test", "w04-ch")
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(f.ctx, model.Contact{ChannelID: ch.ID, ID: "bob", Name: "Bob"}); err != nil {
			t.Fatal(err)
		}
		bobURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "bob")

		id, def := f.table("/data/w04-queryrev.data", `{"name":"Deals","fields":[{"name":"Title","kind":"text","primary":true},{"name":"Score","kind":"number"},{"name":"Owner","kind":"identity"}]}`)
		rows := make([]record, 15)
		for i := range rows {
			rows[i] = record{"Title": fmt.Sprintf("Deal %02d", i+1), "Score": i + 1, "Owner": bobURI}
		}
		mustStatus(t, f.batch("", insert(id, rows...)), "")

		initial := f.definition(id)
		vid := initial.DefaultView.View.ID
		initViewETag := initial.DefaultView.ViewETag
		initQueryRev := initial.DefaultView.QueryRev
		if initQueryRev == "" {
			t.Fatalf("expected non-empty initial queryRev on DefaultView: %+v", initial.DefaultView)
		}
		if len(initial.Views) != 1 || initial.Views[0].QueryRev != initQueryRev {
			t.Fatalf("expected Views[0].QueryRev=%q, got %+v", initQueryRev, initial.Views)
		}

		skelP1, err := f.s.Rows(f.ctx, wire(t, id), wire(t, record{"view": vid, "fields": []string{}, "limit": 5, "includeCount": true}))
		if err != nil {
			t.Fatalf("skelP1: %v", err)
		}
		if skelP1.QueryRev != initQueryRev {
			t.Fatalf("skelP1.QueryRev = %q, want %q", skelP1.QueryRev, initQueryRev)
		}
		fullP1, err := f.s.Rows(f.ctx, wire(t, id), wire(t, record{"view": vid, "limit": 5}))
		if err != nil {
			t.Fatalf("fullP1: %v", err)
		}
		if fullP1.QueryRev != initQueryRev {
			t.Fatalf("fullP1.QueryRev = %q, want %q", fullP1.QueryRev, initQueryRev)
		}

		res, err := f.s.UpdateView(f.ctx, wire(t, id), vid, wire(t, record{
			"ifViewETag": initViewETag,
			"widths":     record{string(def.Fields[0].ID): 320},
			"fieldOrder": []string{string(def.Fields[1].ID), string(def.Fields[0].ID), string(def.Fields[2].ID)},
		}), "")
		if err != nil || res.Status != "committed" {
			t.Fatalf("UpdateView presentation failed: %+v %v", res, err)
		}
		afterPres := f.definition(id)
		if afterPres.DefaultView.ViewETag == initViewETag {
			t.Fatalf("expected viewETag to bump on widths/fieldOrder edit, stayed %q", initViewETag)
		}
		if afterPres.DefaultView.QueryRev != initQueryRev {
			t.Fatalf("expected queryRev unchanged on widths/fieldOrder edit: %q -> %q", initQueryRev, afterPres.DefaultView.QueryRev)
		}

		skelP2, err := f.s.Rows(f.ctx, wire(t, id), wire(t, record{"view": vid, "fields": []string{}, "limit": 5, "includeCount": false, "after": skelP1.Pagination.AfterCursor}))
		if err != nil {
			t.Fatalf("skelP2 after presentation edit failed: %v", err)
		}
		if len(skelP2.Items) != 5 || skelP2.QueryRev != initQueryRev {
			t.Fatalf("unexpected skelP2: len=%d queryRev=%q", len(skelP2.Items), skelP2.QueryRev)
		}
		fullP2, err := f.s.Rows(f.ctx, wire(t, id), wire(t, record{"view": vid, "limit": 5, "after": fullP1.Pagination.AfterCursor}))
		if err != nil {
			t.Fatalf("fullP2 after presentation edit failed: %v", err)
		}
		if len(fullP2.Items) != 5 || fullP2.QueryRev != initQueryRev {
			t.Fatalf("unexpected fullP2: len=%d queryRev=%q", len(fullP2.Items), fullP2.QueryRev)
		}

		refs, err := f.s.IdentityReferencesMany(f.ctx, []string{bobURI}, model.Page{Limit: 1})
		if err != nil || len(refs) != 1 || len(refs[0].PreviewFields) < 2 || refs[0].PreviewFields[0].Name != "Score" || refs[0].PreviewFields[1].Name != "Title" {
			t.Fatalf("expected IdentityReferencesMany PreviewFields ordered [Score, Title], got %+v (err=%v)", refs, err)
		}

		resFilter, err := f.s.UpdateView(f.ctx, wire(t, id), vid, wire(t, record{
			"ifViewETag": afterPres.DefaultView.ViewETag,
			"filter":     record{"field": "Score", "op": "gt", "value": 5},
		}), "")
		if err != nil || resFilter.Status != "committed" {
			t.Fatalf("UpdateView filter failed: %+v %v", resFilter, err)
		}
		afterFilter := f.definition(id)
		if afterFilter.DefaultView.ViewETag == afterPres.DefaultView.ViewETag {
			t.Fatalf("expected viewETag bump on filter edit")
		}
		if afterFilter.DefaultView.QueryRev == initQueryRev {
			t.Fatalf("expected queryRev bump on filter edit, stayed %q", initQueryRev)
		}
		_, staleErr := f.s.Rows(f.ctx, wire(t, id), wire(t, record{"view": vid, "fields": []string{}, "limit": 5, "after": skelP1.Pagination.AfterCursor}))
		if problem := business(staleErr); problem == nil || problem.Code != "cursor_stale" {
			t.Fatalf("expected cursor_stale after filter change, got %v", staleErr)
		}
	})
}

func TestWave0ChildrenOmitsContent(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		bigContent := strings.Repeat("Large markdown document body line.\n", 400)
		var parentID base.WorkspaceNodeID
		if err := store.WorkspaceWrite(f.ctx, func(tx *db.WorkspaceTx) error {
			parent, err := tx.Node(model.WorkspaceTarget{Path: "/data"})
			if err != nil {
				return err
			}
			parentID = parent.ID
			_, err = tx.CreateNode("/data/big-doc.md", "document", bigContent)
			return err
		}); err != nil {
			t.Fatal(err)
		}

		var sqlSeen []string
		cbName := "w05_children_sql_check"
		capture := func(tx *gorm.DB) {
			if tx.Statement != nil && strings.Contains(strings.ToLower(tx.Statement.SQL.String()), "workspace_nodes") {
				sqlSeen = append(sqlSeen, tx.Statement.SQL.String())
			}
		}
		if err := h.Read().Callback().Query().After("gorm:query").Register(cbName, capture); err != nil {
			t.Fatal(err)
		}
		if err := h.Read().Callback().Row().After("gorm:row").Register(cbName, capture); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = h.Read().Callback().Query().Remove(cbName)
			_ = h.Read().Callback().Row().Remove(cbName)
		})

		var children []db.WorkspaceNodeListRow
		if err := store.WorkspaceRead(f.ctx, func(tx *db.WorkspaceTx) error {
			var err error
			children, err = tx.ChildrenWithSize(parentID, "", 10)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if len(children) != 1 || children[0].Name != "big-doc.md" {
			t.Fatalf("unexpected children: %+v", children)
		}
		if children[0].Node().Content != "" {
			t.Fatalf("WorkspaceTx.ChildrenWithSize loaded content (%d bytes); must omit content", len(children[0].Node().Content))
		}
		if len(sqlSeen) == 0 {
			t.Fatalf("expected SQL query on workspace_nodes")
		}
		for _, q := range sqlSeen {
			lower := strings.ToLower(q)
			withoutOctetLen := strings.ReplaceAll(lower, "octet_length(content)", "")
			if strings.Contains(lower, "select *") || strings.Contains(withoutOctetLen, "content") {
				t.Fatalf("ChildrenWithSize SQL must not select raw content column: %s", q)
			}
		}
	})
}

func TestWave0Exact100LongTextTruncatesSafelyWithoutLimitExceeded(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		id, def := f.table("/data/w05-longtext.data", `{"name":"LongNotes","fields":[{"name":"Title","kind":"text","primary":true},{"name":"Body","kind":"text"}]}`)
		titleID := string(def.Fields[0].ID)
		bodyID := string(def.Fields[1].ID)

		longBody := strings.Repeat("中文长文本摘要记录ABC123-", 110)
		if len(longBody) < 3500 {
			t.Fatalf("fixture body too short: %d", len(longBody))
		}
		rows := make([]record, 100)
		for i := range rows {
			rows[i] = record{"Title": fmt.Sprintf("Row %03d", i+1), "Body": longBody}
		}
		ins := f.batch("", insert(id, rows...))
		mustStatus(t, ins, "")
		rowIDs := make([]base.WorkspaceRowID, len(ins.Items))
		for i, item := range ins.Items {
			rowIDs[i] = item.RowID
		}

		if _, defErr := f.s.Exact(f.ctx, wire(t, id), wire(t, record{
			"rows":   rowIDs,
			"fields": []string{titleID, bodyID},
		})); business(defErr) == nil || business(defErr).Code != "limit_exceeded" {
			t.Fatalf("Exact(100) without previewText must fail with limit_exceeded, got: %v", defErr)
		}
		exact100, err := f.s.Exact(f.ctx, wire(t, id), wire(t, record{
			"rows":        rowIDs,
			"fields":      []string{titleID, bodyID},
			"previewText": true,
		}))
		if err != nil {
			t.Fatalf("Exact(100) must not fail with limit_exceeded, got: %v", err)
		}
		if len(exact100.Items) != 100 {
			t.Fatalf("Exact(100) items = %d, want 100", len(exact100.Items))
		}
		if size, sErr := successBytes(exact100); sErr != nil || size > table.MaxRowBytes {
			t.Fatalf("Exact(100) payload size = %d (err=%v), exceeds MaxRowBytes %d", size, sErr, table.MaxRowBytes)
		}
		for i, item := range exact100.Items {
			if item.Row == nil || item.Error != nil {
				t.Fatalf("Exact(100)[%d] missing row or has error: %+v", i, item)
			}
			var gotTitle, gotBody string
			if err := json.Unmarshal(item.Row.Values[titleID], &gotTitle); err != nil || gotTitle != fmt.Sprintf("Row %03d", i+1) {
				t.Fatalf("Exact(100)[%d] Title = %q (err=%v), want intact title", i, gotTitle, err)
			}
			if err := json.Unmarshal(item.Row.Values[bodyID], &gotBody); err != nil {
				t.Fatalf("Exact(100)[%d] unmarshal Body: %v", i, err)
			}
			if !utf8.ValidString(gotBody) || len(gotBody) == 0 || len(gotBody) >= len(longBody) {
				t.Fatalf("Exact(100)[%d] Body not validly truncated: valid=%v len=%d orig=%d", i, utf8.ValidString(gotBody), len(gotBody), len(longBody))
			}
			if !slices.Contains(item.Row.TruncatedFields, bodyID) || slices.Contains(item.Row.TruncatedFields, titleID) {
				t.Fatalf("Exact(100)[%d] TruncatedFields = %v, want [%s]", i, item.Row.TruncatedFields, bodyID)
			}
		}

		exact1, err := f.s.Exact(f.ctx, wire(t, id), wire(t, record{
			"rows":   []base.WorkspaceRowID{rowIDs[0]},
			"fields": []string{titleID, bodyID},
		}))
		if err != nil {
			t.Fatalf("Exact(1) failed: %v", err)
		}
		var fullBody string
		if err := json.Unmarshal(exact1.Items[0].Row.Values[bodyID], &fullBody); err != nil || fullBody != longBody {
			t.Fatalf("Exact(1) must return full untruncated text: len=%d want=%d err=%v", len(fullBody), len(longBody), err)
		}
		if len(exact1.Items[0].Row.TruncatedFields) != 0 {
			t.Fatalf("Exact(1) must not mark TruncatedFields, got %v", exact1.Items[0].Row.TruncatedFields)
		}

		bigID, bigDef := f.table("/data/w05-huge-first.data", `{"name":"HugeFirst","fields":[{"name":"Body","kind":"text"}]}`)
		bigFieldID := string(bigDef.Fields[0].ID)
		header, err := sqltype.EncodeJSON(record{bigFieldID: ""})
		if err != nil {
			t.Fatal(err)
		}
		hugeVal := strings.Repeat("中", (table.MaxRowBytes-len(header.Bytes())-10)/3)
		mustStatus(t, f.batch("", insert(bigID, record{bigFieldID: hugeVal})), "")
		if _, defPageErr := f.s.Rows(f.ctx, wire(t, bigID), wire(t, record{"fields": []string{bigFieldID}, "limit": 10})); business(defPageErr) == nil || business(defPageErr).Code != "limit_exceeded" {
			t.Fatalf("Rows first-row > MaxRowBytes without previewText must fail with limit_exceeded, got: %v", defPageErr)
		}
		page, err := f.s.Rows(f.ctx, wire(t, bigID), wire(t, record{"fields": []string{bigFieldID}, "limit": 10, "previewText": true}))
		if err != nil {
			t.Fatalf("Rows first-row > MaxRowBytes must truncate preview instead of failing, got: %v", err)
		}
		if len(page.Items) != 1 || !slices.Contains(page.Items[0].TruncatedFields, bigFieldID) {
			t.Fatalf("expected 1 truncated item, got %+v", page.Items)
		}
		var preview string
		if err := json.Unmarshal(page.Items[0].Values[bigFieldID], &preview); err != nil || !utf8.ValidString(preview) || len(preview) == 0 {
			t.Fatalf("invalid UTF-8 preview: len=%d valid=%v err=%v", len(preview), utf8.ValidString(preview), err)
		}
		if size, sErr := successBytes(page); sErr != nil || size > table.MaxRowBytes {
			t.Fatalf("Rows page size = %d (err=%v), exceeds MaxRowBytes", size, sErr)
		}
	})
}

func TestWave0TruncateJSONStringEscapedAndUTF8Bounds(t *testing.T) {
	t.Parallel()
	escapedLT := jsontext.Value(`"` + strings.Repeat(`\u003c`, 220_000) + `"`)
	for _, capBytes := range []int{250_000, 100_000, 64, 10, 2} {
		enc, truncated := truncateJSONStringToBytes(escapedLT, capBytes)
		if len(enc) > capBytes {
			t.Fatalf("escapedLT cap=%d: len(enc)=%d > capBytes", capBytes, len(enc))
		}
		var got string
		if err := json.Unmarshal(enc, &got); err != nil || !utf8.ValidString(got) {
			t.Fatalf("escapedLT cap=%d: invalid json/utf8: err=%v valid=%v", capBytes, err, utf8.ValidString(got))
		}
		if capBytes == 250_000 && (truncated || len(got) != 220_000) {
			t.Fatalf("escapedLT cap=250000: expected compact non-truncated 220000 chars, got truncated=%v len=%d", truncated, len(got))
		}
		if capBytes < 220_002 && !truncated {
			t.Fatalf("escapedLT cap=%d: expected truncated=true", capBytes)
		}
	}

	samples := []string{
		strings.Repeat(`\"`+"\n\x01"+`<`, 1_000),
		strings.Repeat("中文🚀🔥🎉\\\"<>\n\t", 500),
		"a🚀中\\\"\n<🔥",
	}
	for si, sample := range samples {
		raw, err := json.Marshal(sample)
		if err != nil {
			t.Fatalf("sample %d marshal: %v", si, err)
		}
		for _, capBytes := range []int{2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 64, 1024} {
			enc, truncated := truncateJSONStringToBytes(jsontext.Value(raw), capBytes)
			if len(enc) > capBytes && len(raw) > capBytes {
				t.Fatalf("sample %d cap=%d: len(enc)=%d > capBytes", si, capBytes, len(enc))
			}
			var got string
			if err := json.Unmarshal(enc, &got); err != nil || !utf8.ValidString(got) {
				t.Fatalf("sample %d cap=%d: invalid json/utf8: err=%v valid=%v", si, capBytes, err, utf8.ValidString(got))
			}
			if !strings.HasPrefix(sample, got) {
				t.Fatalf("sample %d cap=%d: decoded value is not a prefix of original", si, capBytes)
			}
			if !truncated && got != sample {
				t.Fatalf("sample %d cap=%d: truncated=false but value changed (%d != %d)", si, capBytes, len(got), len(sample))
			}
		}
	}
}

func TestWave0EscapedLongTextExact100AndRowsFirstRow(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		id, def := f.table("/data/w05-escaped.data", `{"name":"EscapedNotes","fields":[{"name":"Title","kind":"text","primary":true},{"name":"Body","kind":"text"}]}`)
		titleID := string(def.Fields[0].ID)
		bodyID := string(def.Fields[1].ID)

		mixed := strings.Repeat(`<script>\"中文🚀🔥`+"\n\t"+`\\`, 140)
		rows := make([]record, 100)
		for i := range rows {
			rows[i] = record{"Title": fmt.Sprintf("Esc %03d", i+1), "Body": mixed}
		}
		ins := f.batch("", insert(id, rows...))
		mustStatus(t, ins, "")
		rowIDs := make([]base.WorkspaceRowID, len(ins.Items))
		for i, item := range ins.Items {
			rowIDs[i] = item.RowID
		}

		exact100, err := f.s.Exact(f.ctx, wire(t, id), wire(t, record{
			"rows":        rowIDs,
			"fields":      []string{titleID, bodyID},
			"previewText": true,
		}))
		if err != nil {
			t.Fatalf("Exact(100) escaped text failed: %v", err)
		}
		if len(exact100.Items) != 100 {
			t.Fatalf("Exact(100) items = %d, want 100", len(exact100.Items))
		}
		if size, sErr := successBytes(exact100); sErr != nil || size > table.MaxRowBytes {
			t.Fatalf("Exact(100) size = %d (err=%v), exceeds MaxRowBytes %d", size, sErr, table.MaxRowBytes)
		}
		for i, item := range exact100.Items {
			var gotBody string
			if err := json.Unmarshal(item.Row.Values[bodyID], &gotBody); err != nil || !utf8.ValidString(gotBody) || len(gotBody) == 0 || !strings.HasPrefix(mixed, gotBody) {
				t.Fatalf("Exact(100)[%d] invalid truncated escaped body: valid=%v len=%d err=%v", i, utf8.ValidString(gotBody), len(gotBody), err)
			}
			if !slices.Contains(item.Row.TruncatedFields, bodyID) {
				t.Fatalf("Exact(100)[%d] missing truncatedFields for Body: %v", i, item.Row.TruncatedFields)
			}
		}

		exact1, err := f.s.Exact(f.ctx, wire(t, id), wire(t, record{
			"rows":   []base.WorkspaceRowID{rowIDs[0]},
			"fields": []string{titleID, bodyID},
		}))
		if err != nil {
			t.Fatalf("Exact(1) escaped text failed: %v", err)
		}
		var fullBody string
		if err := json.Unmarshal(exact1.Items[0].Row.Values[bodyID], &fullBody); err != nil || fullBody != mixed {
			t.Fatalf("Exact(1) must preserve full escaped text: len=%d want=%d err=%v", len(fullBody), len(mixed), err)
		}

		bigID, bigDef := f.table("/data/w05-escaped-first.data", `{"name":"EscapedFirst","fields":[{"name":"Body","kind":"text"}]}`)
		bigFieldID := string(bigDef.Fields[0].ID)
		unit := `\"` + "\n" + `中文🚀`
		unitEnc, err := json.Marshal(unit)
		if err != nil {
			t.Fatal(err)
		}
		encUnitLen := len(unitEnc) - 2
		header, err := sqltype.EncodeJSON(record{bigFieldID: ""})
		if err != nil {
			t.Fatal(err)
		}
		hugeEscaped := strings.Repeat(unit, (table.MaxRowBytes-len(header.Bytes())-10)/encUnitLen)
		mustStatus(t, f.batch("", insert(bigID, record{bigFieldID: hugeEscaped})), "")
		page, err := f.s.Rows(f.ctx, wire(t, bigID), wire(t, record{"fields": []string{bigFieldID}, "limit": 10, "previewText": true}))
		if err != nil {
			t.Fatalf("Rows first-row escaped text failed: %v", err)
		}
		if len(page.Items) != 1 || !slices.Contains(page.Items[0].TruncatedFields, bigFieldID) {
			t.Fatalf("expected 1 truncated escaped item, got %+v", page.Items)
		}
		var preview string
		if err := json.Unmarshal(page.Items[0].Values[bigFieldID], &preview); err != nil || !utf8.ValidString(preview) || len(preview) == 0 || !strings.HasPrefix(hugeEscaped, preview) {
			t.Fatalf("invalid Rows escaped preview: len=%d valid=%v err=%v", len(preview), utf8.ValidString(preview), err)
		}
		if size, sErr := successBytes(page); sErr != nil || size > table.MaxRowBytes {
			t.Fatalf("Rows escaped page size = %d (err=%v), exceeds MaxRowBytes", size, sErr)
		}

		ltID, ltDef := f.table("/data/w05-lt-escaped.data", `{"name":"LTNotes","fields":[{"name":"Body","kind":"text"}]}`)
		ltFieldID := string(ltDef.Fields[0].ID)
		ltVal := strings.Repeat("<", 40_000)
		ltIns := f.batch("", insert(ltID, record{ltFieldID: ltVal}, record{ltFieldID: ltVal}, record{ltFieldID: ltVal}, record{ltFieldID: ltVal}, record{ltFieldID: ltVal}, record{ltFieldID: ltVal}, record{ltFieldID: ltVal}, record{ltFieldID: ltVal}))
		mustStatus(t, ltIns, "")
		ltRowIDs := make([]base.WorkspaceRowID, len(ltIns.Items))
		for i, item := range ltIns.Items {
			ltRowIDs[i] = item.RowID
		}
		ltExact, err := f.s.Exact(f.ctx, wire(t, ltID), wire(t, record{
			"rows":        ltRowIDs,
			"fields":      []string{ltFieldID},
			"previewText": true,
		}))
		if err != nil {
			t.Fatalf("Exact(8) of 40k '<' rows failed: %v", err)
		}
		if size, sErr := successBytes(ltExact); sErr != nil || size > table.MaxRowBytes {
			t.Fatalf("Exact(8) '<' size = %d (err=%v), exceeds MaxRowBytes", size, sErr)
		}
		for i, item := range ltExact.Items {
			var got string
			if err := json.Unmarshal(item.Row.Values[ltFieldID], &got); err != nil || !utf8.ValidString(got) || len(got) == 0 || !strings.HasPrefix(ltVal, got) {
				t.Fatalf("Exact(8) '<'[%d] invalid: len=%d err=%v", i, len(got), err)
			}
		}
	})
}
