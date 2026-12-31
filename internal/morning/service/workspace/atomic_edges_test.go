package workspace

import (
	"bytes"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"uuid"

	"github.com/rs/zerolog"
	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func TestNeutralLinkedPatches(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		tid, _ := f.table("/data/patches.data", sampleDefinition)
		save := func(path, body string) model.WorkspaceWriteItem {
			t.Helper()
			r, e := f.s.WriteFile(f.ctx, model.WorkspaceFileWrite{Path: path, IfNoneMatch: "*", RequestID: uuid.NewV7().String(), Content: body})
			if e != nil {
				t.Fatal(e)
			}
			return mustStatus(t, r, "")
		}
		doc := save("/data/bound.md", "initial\n")
		moved, e := f.s.Move(f.ctx, model.WorkspaceMove{Path: "/data/bound.md", IfMatch: doc.ETag, Destination: "/data/now.md", RequestID: uuid.NewV7().String()})
		if e != nil {
			t.Fatal(e)
		}
		current := mustStatus(t, moved, "")
		replacement := save("/data/bound.md", "do not edit\n")
		pad := func(head, tail string) string { return head + strings.Repeat("z", 700*1024-len(head)-len(tail)) + tail }
		first := pad("*** Begin Patch\n*** Add File: /data/left.md\n+[right](/data/right.md)\n+", "\n*** Add File: /data/right.md\n+[left](/data/left.md)\n*** End Patch\n")
		second := pad("*** Begin Patch\n*** Update File: /data/bound.md\n*** If Match: "+current.ETag+"\n@@\n-initial\n+", "\n*** End Patch\n")
		unbound := record{"kind": "patch", "patch": first}
		bound := record{"kind": "patch", "patch": second, "ref": record{"nodeID": doc.NodeID, "admissionPath": "/data/bound.md"}}
		intent := record{"items": []record{unbound, bound, insert(tid, record{"Code": "P"})}}
		id := uuid.NewV7().String()
		for _, test := range []struct {
			name, patch string
			bound       bool
		}{{"inner ID", strings.Replace(first, "*** Begin Patch\n", "*** Begin Patch\n*** Request ID: "+uuid.NewV7().String()+"\n", 1), false}, {"explicit file", strings.Replace(first, "*** Begin Patch\n", "*** Begin Patch\n*** Atomic: file\n", 1), false}, {"extra bound section", strings.Replace(second, "*** End Patch", "*** Add File: /data/sneak.md\n+wrong\n*** End Patch", 1), true}} {
			target := unbound
			if test.bound {
				target = bound
			}
			original := target["patch"]
			target["patch"] = test.patch
			_, e = f.s.ApplyBatch(f.ctx, wire(t, intent), id)
			if e == nil {
				t.Fatalf("accepted %s", test.name)
			}
			target["patch"] = original
		}
		lastFailure := f.batch("", unbound, bound, insert(tid, record{"Code": "P", "Amount": "bad"}))
		mustStatus(t, lastFailure, "invalid_number")
		if lastFailure.Items[0].Status != "rolled_back" || numberOf(t, h.Read(), "workspace_nodes", "name IN ?", []string{"left.md", "right.md", "sneak.md"}) != 0 {
			t.Fatal("partial patch content")
		}
		var node model.WorkspaceNode
		if err := h.Read().First(&node, "id=?", doc.NodeID).Error; err != nil || node.Content != "initial\n" {
			t.Fatal(node.ID, err)
		}
		r := f.run(wire(t, intent), id)
		mustStatus(t, r, "")
		if len(r.Items) != 4 || r.Items[2].NodeID != doc.NodeID || *r.Items[1].SectionIndex != 1 || *r.Items[2].ItemIndex != 1 {
			t.Fatal("wrong patch section identities", r.Items)
		}
		if replay := f.run(wire(t, intent), id); !reflect.DeepEqual(replay, r) {
			t.Fatal("patch replay changed")
		}
		unbound["patch"] = strings.Replace(first, "*** Begin Patch\n", "*** Begin Patch\n*** Request ID: "+id+"\n", 1)
		if !reflect.DeepEqual(f.run(wire(t, intent), id), r) {
			t.Fatal("explicit effective ID changed patch digest")
		}
		look := func(id base.WorkspaceNodeID) string {
			t.Helper()
			var n model.WorkspaceNode
			if err := h.Read().First(&n, "id=?", id).Error; err != nil {
				t.Fatal(err)
			}
			return n.Content
		}
		if !strings.Contains(look(r.Items[0].NodeID), "morning://files/"+string(r.Items[1].NodeID)) || !strings.Contains(look(r.Items[1].NodeID), "morning://files/"+string(r.Items[0].NodeID)) || len(look(doc.NodeID)) < 699*1024 || look(replacement.NodeID) != "do not edit\n" {
			t.Fatal("links, binding or size lost")
		}
		stand, e := f.s.ApplyPatch(f.ctx, "*** Begin Patch\n*** Request ID: "+uuid.NewV7().String()+"\n*** Atomic: file\n*** Add File: /data/stand.md\n+done\n*** End Patch")
		if e != nil || stand.Atomicity != "file" || stand.Status != "committed" {
			t.Fatal(stand, e)
		}
	})
}

func TestNeutralReferencesAndPositions(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		targets, _ := f.table("/data/targets.data", sampleDefinition)
		source, def := f.table("/data/source.data", fmt.Sprintf(`{"fields":[{"name":"Links","kind":"relation","config":{"multiple":true,"table":%q}},{"name":"File","kind":"file"}]}`, targets))
		if numberOf(t, h.Read(), "workspace_relations", "source_id=? AND field_id=? AND node_id=? AND row_id=''", source, def.Fields[0].ID, targets) != 1 {
			t.Fatal("missing empty-column declaration")
		}
		first := insert(targets, record{"Code": "A"}, record{"Code": "B"})
		first["refs"] = []any{"one", nil}
		ref := record{"batchRef": "one"}
		second := insert(source, record{"Links": []any{ref, ref}})
		r := f.batch("", first, second)
		mustStatus(t, r, "")
		a, b, src := r.Items[0], r.Items[1], r.Items[2]
		if numberOf(t, h.Read(), "workspace_relations", "source_id=? AND row_id=?", src.RowID, a.RowID) != 1 || numberOf(t, h.Read(), "workspace_members", "row_id=? AND field_id=?", src.RowID, def.Fields[0].ID) != 1 || bytes.Count(f.row(src.RowID).Values.Bytes(), []byte(a.RowID)) != 2 {
			t.Fatal("membership, edges or stored repeats wrong")
		}
		over := record{"kind": "table_delete", "table": targets, "filter": record{"all": true}, "maxRows": 100}
		mustStatus(t, f.batch("", over), "reference_in_use")
		if numberOf(t, h.Read(), "workspace_rows", "table_id=?", targets) != 2 {
			t.Fatal("partial conditional delete")
		}
		mustStatus(t, f.batch("", update(source, src.RowID, record{"Links": []any{}}), exactDelete(targets, a)), "")
		if numberOf(t, h.Read(), "workspace_members", "row_id=?", src.RowID) != 0 {
			t.Fatal("stale membership")
		}
		mustStatus(t, f.batch("", insert(source, record{"Links": []any{ref}})), "not_found")
		cross := insert(source, record{})
		cross["refs"] = []string{"foreign"}
		mustStatus(t, f.batch("", cross, update(targets, record{"batchRef": "foreign"}, record{"Amount": 2})), "not_found")
		gap := insert(targets, record{"Code": "C"}, record{"Code": "D"})
		gap["position"] = record{"before": b.RowID}
		order := f.batch("", gap)
		mustStatus(t, order, "")
		if err := h.Write().Exec("UPDATE workspace_rows SET position=CASE id WHEN ? THEN 1 WHEN ? THEN 2 ELSE 3 END WHERE table_id=?", order.Items[0].RowID, order.Items[1].RowID, targets).Error; err != nil {
			t.Fatal(err)
		}
		inserted := insert(targets, record{"Code": "middle"})
		inserted["position"] = record{"after": order.Items[0].RowID}
		middle := mustStatus(t, f.batch("", inserted), "")
		var ids []base.WorkspaceRowID
		if err := h.Read().Table("workspace_rows").Where("table_id=?", targets).Order("position,id").Pluck("id", &ids).Error; err != nil || !slices.Equal(ids, []base.WorkspaceRowID{order.Items[0].RowID, middle.RowID, order.Items[1].RowID, b.RowID}) {
			t.Fatal(ids, err)
		}
		var d model.WorkspaceDefinition
		if err := h.Read().First(&d, "node_id=?", targets).Error; err != nil || d.OrderRevision != 1 || d.Revision != 1 || f.row(b.RowID).ETag() != b.ETag {
			t.Fatal(d.ETag(), d.OrderRevision, err)
		}
		noAnchor := insert(targets, record{"Code": "missing"})
		noAnchor["position"] = record{"after": src.RowID}
		mustStatus(t, f.batch("", noAnchor), "not_found")
		filtered := record{"kind": "table_delete", "table": targets, "filter": record{"field": "Code", "op": "eq", "value": "middle"}, "maxRows": 2, "expectedCount": 1}
		deleted := mustStatus(t, f.batch("", filtered), "")
		if *deleted.Count != 1 || !slices.Equal(deleted.RowIDs, []base.WorkspaceRowID{middle.RowID}) {
			t.Fatal(deleted)
		}
	})
}

func TestIndexFaultRollsBackAllProjections(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		tid, _ := f.table("/data/fault.data", sampleDefinition)
		control := mustStatus(t, f.batch("", insert(tid, record{"Code": "kept", "note": "normal token"})), "")
		var gen model.SearchGeneration
		if err := h.Read().First(&gen).Error; err != nil {
			t.Fatal(err)
		}
		if numberOf(t, h.Read(), "search_fragments", "object_key=?", control.RowID) == 0 {
			t.Fatal("fixture did not publish search")
		}
		if h.Write().Dialector.Name() == "sqlite" {
			if err := h.Write().Exec("CREATE TRIGGER injected_search_fault BEFORE INSERT ON search_fragments BEGIN SELECT RAISE(ABORT,'fixture index failure'); END").Error; err != nil {
				t.Fatal(err)
			}
		} else {
			if err := h.Write().Exec("ALTER TABLE search_fragments ADD CONSTRAINT injected_search_fault CHECK (text NOT LIKE '%reject%')").Error; err != nil {
				t.Fatal(err)
			}
		}
		fault := insert(tid, record{"Code": "new", "skills": []string{"Go"}, "note": "reject"})
		fault["createOptions"] = true
		r := f.batch("", fault, record{"kind": "check", "table": tid})
		mustStatus(t, r, "storage_error")
		if r.Items[0].RowID != "" || r.Items[1].Status != "not_executed" {
			t.Fatal(r)
		}
		var later model.SearchGeneration
		var def model.WorkspaceDefinition
		if err := h.Read().First(&later).Error; err != nil {
			t.Fatal(err)
		}
		if err := h.Read().First(&def, "node_id=?", tid).Error; err != nil {
			t.Fatal(err)
		}
		if gen.Revision != later.Revision || numberOf(t, h.Read(), "workspace_rows", "table_id=?", tid) != 1 || numberOf(t, h.Read(), "workspace_members", "table_id=?", tid) != 0 || numberOf(t, h.Read(), "search_objects", "node_id=? AND kind='row'", tid) != 1 || bytes.Contains(def.Definition.Bytes(), []byte(`"Go"`)) {
			t.Fatal("index fault leaked business state")
		}
		stored, err := f.s.Receipt(f.ctx, r.RequestID)
		if err != nil || stored.Status != "failed" {
			t.Fatal(stored.Status, err)
		}
	})
}

func TestNeutralAdmissionPathsAndHistoricalLabels(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		tid, def := f.table("/data/artifacts.data", `{"fields":[{"name":"File","kind":"file"},{"name":"Status","kind":"select","config":{"options":[{"name":"Old"}]}},{"name":"Text","kind":"text"}]}`)
		save, e := f.s.WriteFile(f.ctx, model.WorkspaceFileWrite{Path: "/data/original.md", RequestID: uuid.NewV7().String(), IfNoneMatch: "*", Content: "fixture"})
		if e != nil {
			t.Fatal(e)
		}
		doc := mustStatus(t, save, "")
		id := uuid.NewV7().String()
		op := insert(tid, record{"File": "/data/original.md", "Status": "Old"})
		op["returning"] = record{"fields": []string{"Status"}}
		run := base.NewRunID()
		key := base.NewAPIKeyID()
		keyCtx := auth.WithPrincipal(f.ctx, &auth.Principal{Subject: string(key), Kind: auth.APIKey, APIKeyID: string(key), Admin: true})
		f.ctx = model.WithWorkspaceExecution(keyCtx, model.WorkspaceExecution{RunID: run})
		result := mustStatus(t, f.batch(id, op), "")
		row := f.row(result.RowID)
		if row.CreatedBy != string(key) || row.CreatedAt.IsZero() || row.UpdatedBy != string(key) || row.UpdatedAt.IsZero() {
			t.Fatal("incorrect row audit", row.ID)
		}
		if _, e = f.s.Receipt(auth.WithPrincipal(t.Context(), &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin}), id); business(e) == nil || business(e).Code != "not_found" {
			t.Fatal("cross-principal receipt", e)
		}
		ordinary := auth.WithPrincipal(f.ctx, &auth.Principal{Kind: auth.APIKey, Subject: string(key), APIKeyID: string(key)})
		if _, e = f.s.Receipt(ordinary, id); e == nil {
			t.Fatal("ordinary key read a workspace receipt")
		}
		move, e := f.s.Move(f.ctx, model.WorkspaceMove{RequestID: uuid.NewV7().String(), Path: "/data/original.md", Destination: "/data/moved.md", IfMatch: doc.ETag})
		if e != nil {
			t.Fatal(e)
		}
		moved := mustStatus(t, move, "")
		mustStatus(t, f.batch("", update(tid, row.ID, record{"Text": "changed"})), "")
		var edge model.WorkspaceRelation
		if e = h.Read().First(&edge, "source_id=? AND field_id=?", row.ID, def.Fields[0].ID).Error; e != nil || edge.NodeID != doc.NodeID || edge.AdmissionPath != "/data/original.md" {
			t.Fatal("retained edge lost admission", edge, e)
		}
		patch := record{"kind": "patch", "patch": "*** Begin Patch\n*** Delete File: /data/moved.md\n*** If Match: " + moved.ETag + "\n*** End Patch"}
		mustStatus(t, f.batch("", patch), "reference_in_use")
		mustStatus(t, f.batch("", update(tid, row.ID, record{"File": nil}), patch), "")
		def.Fields[1].Config.Options[0].Name = "Renamed"
		if e = store.WorkspaceWrite(f.ctx, func(tx *db.WorkspaceTx) error {
			raw, err := sqltype.EncodeJSON(def)
			if err != nil {
				return err
			}
			return tx.UpdateWorkspaceDefinition(model.WorkspaceDefinition{NodeID: tid, Definition: raw, Revision: 2})
		}); e != nil {
			t.Fatal(e)
		}
		recorded, e := f.s.Receipt(f.ctx, id)
		if e != nil {
			t.Fatal(e)
		}
		actual := mustStatus(t, recorded, "")
		if !bytes.Contains(actual.Values, []byte(def.Fields[1].Config.Options[0].ID)) || bytes.Contains(actual.Values, []byte("Renamed")) || !bytes.Equal(actual.Values, result.Values) {
			t.Fatal("receipt rewrote an option's history", string(actual.Values))
		}
	})
}

func TestFreshWorkspaceRestart(t *testing.T) {
	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, cfg database.Config) {
		open := func() writerFixture {
			t.Helper()
			h, err := database.Open(t.Context(), cfg, zerolog.Nop())
			if err != nil {
				t.Fatal(err)
			}
			store := db.New(h)
			observe := func(tx *gorm.DB) {
				if tx.Statement.Table != "workspace_nodes" {
					return
				}
				for _, arg := range tx.Statement.Vars {
					if text, ok := arg.(string); ok && (text == "plugins" || text == "system" || text == "adapter") {
						t.Errorf("initializer inspected retired root: %s %v", tx.Statement.SQL.String(), tx.Statement.Vars)
					}
				}
			}
			callbacks := h.Write().Callback()
			if err = callbacks.Query().After("gorm:query").Register("fixture_root_probe", observe); err != nil {
				t.Fatal(err)
			}
			if err = callbacks.Delete().Before("gorm:delete").Register("fixture_startup_delete", func(tx *gorm.DB) {
				if tx.Statement.Table == "workspace_nodes" {
					t.Error("initializer attempted node deletion")
				}
			}); err != nil {
				t.Fatal(err)
			}
			if err = store.Migrate(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err = callbacks.Query().Remove("fixture_root_probe"); err != nil {
				t.Fatal(err)
			}
			if err = callbacks.Delete().Remove("fixture_startup_delete"); err != nil {
				t.Fatal(err)
			}
			return fixture(t, store, h)
		}
		f := open()
		dbtest.SeedWorkspaceDirectories(t, f.store)
		tid, def := f.table("/data/kept.data", sampleDefinition)
		doc, err := f.s.WriteFile(f.ctx, model.WorkspaceFileWrite{RequestID: uuid.NewV7().String(), Path: "/data/kept.md", Content: "exact\r\n", IfNoneMatch: "*"})
		if err != nil {
			t.Fatal(err)
		}
		created := mustStatus(t, doc, "")
		row := mustStatus(t, f.batch("", insert(tid, record{"Code": "K", "Amount": 12})), "")
		edit := mustStatus(t, f.batch("", update(tid, row.RowID, record{"Amount": 14})), "")
		if err = f.h.Close(); err != nil {
			t.Fatal(err)
		}
		f = open()
		t.Cleanup(func() {
			if err := f.h.Close(); err != nil {
				t.Error(err)
			}
		})
		nodes, e := f.s.List(f.ctx, model.WorkspaceTarget{Path: "/"}, "", 100)
		if e != nil {
			t.Fatal(e)
		}
		paths := []string{}
		for _, node := range nodes {
			paths = append(paths, node.Path)
		}
		if !slices.Equal(paths, []string{"/data", "/session", "/topic"}) {
			t.Fatal(paths)
		}
		var n model.WorkspaceNode
		if err := f.h.Read().First(&n, "id=?", created.NodeID).Error; err != nil || n.Content != "exact\r\n" {
			t.Fatal(n.ID, err)
		}
		actual := f.row(row.RowID)
		values, e := actual.Values.Decode[cells]()
		if e != nil || actual.TableID != tid || actual.ETag() != edit.ETag || string(values[def.Fields[1].ID]) != "14" {
			t.Fatal(actual.ID, actual.ETag(), e)
		}
		tables := map[string]string{"workspace_nodes": "id parent_id name name_digest kind content description tags revision created_at updated_at", "workspace_definitions": "node_id definition revision options_revision order_revision", "workspace_views": "id table_id name name_digest layout_state issues is_default revision query_revision", "workspace_rows": "id table_id position values revision created_at updated_at created_by updated_by", "workspace_members": "table_id field_id value_digest row_id", "workspace_relations": "source_id field_id node_id row_id source_table_id admission_path", "workspace_receipts": "principal request_id operation digest expires_at result bytes"}
		for name, columns := range tables {
			types, err := f.h.Read().Migrator().ColumnTypes(name)
			if err != nil {
				t.Fatal(err)
			}
			got := []string{}
			for _, col := range types {
				got = append(got, col.Name())
			}
			slices.Sort(got)
			want := strings.Fields(columns)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Fatal(name, got, want)
			}
		}
		for name, columns := range map[string][]string{"ux_workspace_sibling": {"parent_id", "name_digest"}, "idx_workspace_position": {"table_id", "position", "id"}, "idx_workspace_member_row": {"row_id"}, "idx_workspace_relation_target": {"node_id", "row_id"}, "idx_workspace_relation_field": {"source_table_id", "field_id"}, "ux_workspace_view_name": {"table_id", "name_digest"}, "ux_workspace_default": {"table_id"}, "idx_workspace_receipts_expiry": {"expires_at"}} {
			var got []string
			sql := "SELECT name FROM pragma_index_info(?) ORDER BY seqno"
			if f.h.Backend() == database.PostgreSQL {
				sql = "SELECT a.attname FROM pg_index i CROSS JOIN LATERAL unnest(i.indkey) WITH ORDINALITY AS k(attnum,ord) JOIN pg_attribute a ON a.attrelid=i.indrelid AND a.attnum=k.attnum WHERE i.indexrelid=to_regclass(?) ORDER BY k.ord"
			}
			if err := f.h.Read().Raw(sql, name).Scan(&got).Error; err != nil || !slices.Equal(got, columns) {
				t.Fatal(name, got, columns, err)
			}
		}
		layout, err := sqltype.ParseJSON([]byte(`{"layout":"table"}`))
		if err != nil {
			t.Fatal(err)
		}
		issues, err := sqltype.ParseJSON([]byte(`[]`))
		if err != nil {
			t.Fatal(err)
		}
		addView := func(tableID base.WorkspaceNodeID, name string, isDefault bool) error {
			return f.h.Write().Create(&model.WorkspaceTableView{ID: base.NewWorkspaceViewID(), TableID: tableID, Name: name, NameDigest: MemberDigest(name), IsDefault: isDefault, LayoutState: layout, Issues: issues, Revision: 1}).Error
		}
		if numberOf(t, f.h.Read(), "workspace_views", "table_id=? AND name='Table' AND is_default", tid) != 1 {
			t.Fatal("missing initial default view")
		}
		if err := addView(tid, "Other", true); database.Classify(err) != database.Unique {
			t.Fatal("two defaults", err)
		}
		if err := addView(tid, "Other", false); err != nil {
			t.Fatal(err)
		}
		if err := addView(tid, "Other", false); database.Classify(err) != database.Unique {
			t.Fatal("duplicate view name", err)
		}
		for _, retired := range []string{"workspace_progress_partitions", "workspace_progress_ranges"} {
			if f.h.Read().Migrator().HasTable(retired) {
				t.Fatal(retired)
			}
		}
	})
}

func TestNeutralGuardsAndFilterLimit(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		tid, def := f.table("/data/limit.data", sampleDefinition)
		start := model.WorkspaceDefinition{NodeID: tid, Revision: 1}
		newRows := make([]record, 100)
		for i := range newRows {
			newRows[i] = record{"Code": fmt.Sprint(i), "Amount": 12}
		}
		one := insert(tid, newRows...)
		one["ifDefinitionETag"] = start.ETag()
		one["createOptions"] = true
		newRows[0]["skills"] = []string{"New", "Known"}
		two := insert(tid, record{"Code": "last", "skills": []string{"Known", "New"}})
		two["ifDefinitionETag"] = start.ETag()
		r := f.batch("", one, two)
		mustStatus(t, r, "")
		if len(r.Items) != 101 || len(r.Items[0].CreatedOptions) != 2 || r.Items[0].CreatedOptions[0].Name != "New" || len(r.Items[100].CreatedOptions) != 0 {
			t.Fatalf("incorrect dictionary or item count: %d", len(r.Items))
		}
		guard := record{"kind": "table_delete", "table": tid, "filter": record{"all": true}, "maxRows": 100}
		limited := f.batch("", guard)
		mustStatus(t, limited, "limit_exceeded")
		if *limited.Error.Actual != 101 || numberOf(t, h.Read(), "workspace_rows", "table_id=?", tid) != 101 {
			t.Fatal("conditional limit removed rows")
		}
		orig := r.Items[0]
		wrong := update(tid, base.NewWorkspaceRowID(), record{"Amount": 99})
		mustStatus(t, f.batch("", wrong), "not_found")
		wrong = update(tid, orig.RowID, record{"Status": base.NewWorkspaceOptionID()})
		wrong["createOptions"] = true
		mustStatus(t, f.batch("", wrong), "unknown_option")
		checkSame := mustStatus(t, f.batch("", record{"kind": "check", "table": tid, "ifDefinitionETag": start.ETag()}), "")
		if checkSame.Status != "unchanged" || checkSame.DefinitionETag != start.ETag() {
			t.Fatalf("expected unchanged check after createOptions, got %+v", checkSame)
		}
		f.fieldCommit(tid, f.edits(tid, record{"op": "add", "field": record{"name": "Extra", "kind": "text"}}), "")
		mustStatus(t, f.batch("", record{"kind": "check", "table": tid, "ifDefinitionETag": start.ETag()}), "schema_changed")
		dirty := update(tid, orig.RowID, record{"Code": "before"})
		mustStatus(t, f.batch("", dirty), "")
		change := update(tid, orig.RowID, record{"Amount": 14})
		expect := record{"Code": "before"}
		change["updates"].([]record)[0]["expect"] = expect
		mustStatus(t, f.batch("", change), "")
		expect["Code"] = "stale"
		mustStatus(t, f.batch("", change), "cell_conflict")
		change = update(tid, orig.RowID, record{"Amount": 12, string(def.Fields[1].ID): 13})
		mustStatus(t, f.batch("", change), "invalid_field")
		ref := record{"batchRef": "fresh"}
		add := insert(tid, record{"Code": "fresh"})
		add["refs"] = []string{"fresh"}
		same := f.batch("", add, update(tid, ref, record{"Amount": 1}))
		mustStatus(t, same, "")
		if same.Items[0].ETag != same.Items[1].ETag {
			t.Fatal("stale surviving ETag")
		}
		add = insert(tid, record{"Code": "temporary"})
		add["refs"] = []string{"fresh"}
		removed := f.batch("", add, update(tid, ref, record{"Amount": 1}), record{"kind": "table_delete", "table": tid, "rows": []record{{"row": ref}}})
		mustStatus(t, removed, "")
		if removed.Items[0].ETag != "" || removed.Items[1].ETag != "" || len(removed.Items[1].Values) != 0 || removed.Items[2].RowID != removed.Items[0].RowID {
			t.Fatal("phantom after field or ETag")
		}
	})
}
