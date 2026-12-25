package workspace

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"uuid"

	"github.com/rs/zerolog"
	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace/table"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

type record = map[string]any

func wire(t *testing.T, value any) jsontext.Value {
	t.Helper()
	v, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

type writerFixture struct {
	t     *testing.T
	ctx   context.Context
	s     *Service
	store *db.Store
	h     *database.Handle
}

func fixture(t *testing.T, store *db.Store, h *database.Handle) writerFixture {
	return writerFixture{t, auth.WithPrincipal(t.Context(), &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin}), New(store, nil), store, h}
}

func independentHandles(t *testing.T, test func(*testing.T, *db.Store, *database.Handle, *database.Handle)) {
	t.Helper()
	databasetest.RunConfig(t, func(t *testing.T, config database.Config) {
		open := func() *database.Handle {
			t.Helper()
			h, err := database.Open(t.Context(), config, zerolog.Nop())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := h.Close(); err != nil {
					t.Error(err)
				}
			})
			return h
		}
		writer := open()
		store := db.New(writer)
		if err := store.Migrate(t.Context()); err != nil {
			t.Fatal(err)
		}
		dbtest.SeedWorkspaceDirectories(t, store)
		test(t, store, writer, open())
	})
}

const sampleDefinition = `{"fields":[{"name":"Status","kind":"select","config":{"options":[{"name":"Following"},{"name":"Won"}]}},{"name":"Amount","kind":"number"},{"name":"skills","kind":"multiSelect"},{"name":"Code","kind":"text"},{"name":"note","kind":"text"},{"name":"raw","kind":"text"}],"fullText":["note","skills"]}`

func (f writerFixture) table(path, spec string) (base.WorkspaceNodeID, model.TableDefinition) {
	f.t.Helper()
	var node model.WorkspaceNode
	var def model.TableDefinition
	err := f.store.WorkspaceWrite(f.ctx, func(tx *db.WorkspaceTx) error {
		snap, err := table.Create(path, jsontext.Value(spec), tx)
		if err != nil {
			return err
		}
		def = snap.Definition()
		node, err = tx.CreateNode(path, "table", "")
		if err != nil {
			return err
		}
		raw, err := sqltype.EncodeJSON(def)
		if err != nil {
			return err
		}
		_, err = InitializeTable(tx, model.WorkspaceDefinition{NodeID: node.ID, Definition: raw, Revision: 1}, nil)
		return err
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return node.ID, def
}
func (f writerFixture) batch(id string, items ...record) model.WorkspaceWriteResult {
	f.t.Helper()
	return f.run(wire(f.t, record{"items": items}), id)
}
func (f writerFixture) run(raw jsontext.Value, id string) model.WorkspaceWriteResult {
	f.t.Helper()
	r, err := f.s.ApplyBatch(f.ctx, raw, id)
	if err != nil {
		f.t.Fatal(err)
	}
	return r
}
func mustStatus(t *testing.T, r model.WorkspaceWriteResult, code string) model.WorkspaceWriteItem {
	t.Helper()
	if len(r.Items) == 0 || r.Committed == nil || !r.Persisted || code == "" && (r.Status != "committed" || !*r.Committed) || code != "" && (r.Status != "failed" || *r.Committed || r.Error == nil || r.Error.Code != code) {
		t.Fatalf("receipt %s committed=%v reason=%v items=%+v, want %q", r.Status, r.Committed, r.Error, r.Items, code)
	}
	return r.Items[0]
}
func insert(id base.WorkspaceNodeID, rows ...record) record {
	return record{"kind": "table_insert", "table": id, "rows": rows}
}
func update(id base.WorkspaceNodeID, row any, set record) record {
	return record{"kind": "table_update", "table": id, "updates": []record{{"row": row, "set": set}}}
}
func exactDelete(id base.WorkspaceNodeID, item model.WorkspaceWriteItem) record {
	return record{"kind": "table_delete", "table": id, "rows": []record{{"row": item.RowID, "etag": item.ETag}}}
}
func numberOf(t *testing.T, tx *gorm.DB, table string, where string, args ...any) int64 {
	t.Helper()
	var count int64
	if err := tx.Table(table).Where(where, args...).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	return count
}
func (f writerFixture) row(id base.WorkspaceRowID) model.WorkspaceRow {
	f.t.Helper()
	var row model.WorkspaceRow
	q := f.h.Read()
	if f.h.Backend() == database.SQLite {
		q = q.Select(`id, table_id, json("values") AS "values", position, revision, created_at, updated_at, created_by, updated_by`)
	}
	if err := q.First(&row, "id=?", id).Error; err != nil {
		f.t.Fatal(err)
	}
	return row
}

func TestCellGuardsAndCommitValues(t *testing.T) {
	t.Parallel()
	independentHandles(t, func(t *testing.T, store *db.Store, h, peer *database.Handle) {
		f := fixture(t, store, h)
		tid, def := f.table("/data/Customers.data", sampleDefinition)
		status, amount := def.Fields[0], def.Fields[1]
		original := mustStatus(t, f.batch("", insert(tid, record{"Status": "Following", "Amount": 12, "Code": "A"})), "")
		if len(original.Values) != 0 {
			t.Fatal("insert returned whole row")
		}
		write := func(field string, expected, newValue any) record {
			up := update(tid, original.RowID, record{field: newValue})
			up["updates"].([]record)[0]["expect"] = record{field: expected}
			return up
		}
		race := func(a, b record) []model.WorkspaceWriteResult {
			start := make(chan struct{})
			var wg sync.WaitGroup
			var ready sync.WaitGroup
			ready.Add(2)
			result := make([]model.WorkspaceWriteResult, 2)
			errs := make([]error, 2)
			for index, item := range []record{a, b} {
				raw := wire(t, record{"items": []record{item}})
				wg.Go(func() {
					svc := New(db.New([]*database.Handle{h, peer}[index]), nil)
					ready.Done()
					<-start
					result[index], errs[index] = svc.ApplyBatch(f.ctx, raw, "")
				})
			}
			ready.Wait()
			close(start)
			wg.Wait()
			if errs[0] != nil || errs[1] != nil {
				t.Fatal(errs)
			}
			return result
		}
		for _, r := range race(write("Status", status.Config.Options[0].ID, "Won"), write("Amount", 12, 13)) {
			mustStatus(t, r, "")
		}
		row := f.row(original.RowID)
		stored, e := row.Values.Decode[map[string]jsontext.Value]()
		if e != nil || string(stored[string(status.ID)]) != fmt.Sprintf("%q", status.Config.Options[1].ID) || string(stored[string(amount.ID)]) != "13" {
			t.Fatalf("lost independent edit: %s %v", row.Values.Bytes(), e)
		}
		wins, losses := 0, 0
		for _, r := range race(write("Amount", 13, 14), write("Amount", 13, 15)) {
			if r.Status == "committed" {
				wins++
				continue
			}
			losses++
			mustStatus(t, r, "cell_conflict")
			var conflict map[string]int
			if e := json.Unmarshal(r.Error.Current, &conflict); e != nil || len(conflict) != 1 || conflict[string(amount.ID)] < 14 || r.Error.RowID != original.RowID || r.Error.CurrentETag == "" || r.Error.DefinitionETag == "" {
				t.Fatalf("conflict leaked or lost facts: %+v", r.Error)
			}
		}
		if wins != 1 || losses != 1 {
			t.Fatal(wins, losses)
		}
		created := 0
		left, right := update(tid, original.RowID, record{"skills": []string{" Go "}}), update(tid, original.RowID, record{"skills": []string{"Go"}})
		left["createOptions"], right["createOptions"] = true, true
		var dictionary jsontext.Value
		for _, r := range race(left, right) {
			item := mustStatus(t, r, "")
			created += len(item.CreatedOptions)
			if dictionary != nil && !bytes.Equal(dictionary, item.Values) {
				t.Fatal("racing option names produced different IDs")
			}
			dictionary = item.Values
		}
		if created != 1 {
			t.Fatal("expected exactly one host-created option", created)
		}
		prior := f.row(original.RowID)
		edit := update(tid, original.RowID, record{"Amount": 16})
		edit["returning"] = record{"fields": []string{"Code", "Amount"}}
		changed := mustStatus(t, f.batch("", edit), "")
		old, _ := prior.Values.Decode[cells]()
		var previous, current cells
		if json.Unmarshal(changed.Old, &previous) != nil || json.Unmarshal(changed.Values, &current) != nil || len(previous) != 1 || !bytes.Equal(previous[amount.ID], old[amount.ID]) || len(current) != 2 || string(current[def.Fields[3].ID]) != `"A"` {
			t.Fatalf("old/returning: %s %s", changed.Old, changed.Values)
		}
		edit["returning"] = record{"fields": []string{}}
		same := mustStatus(t, f.batch("", edit), "")
		if same.Status != "unchanged" || same.ETag != changed.ETag || string(same.Values) != string(wire(t, record{string(amount.ID): 16})) {
			t.Fatal(same)
		}
		bad := write("note", nil, "x")
		mismatch := f.batch("", bad)
		mustStatus(t, mismatch, "cell_conflict")
		if !slices.Equal(mismatch.Error.CurrentMissing, []base.WorkspaceFieldID{def.Fields[4].ID}) {
			t.Fatal(mismatch.Error)
		}
		setNull := update(tid, original.RowID, record{"note": nil})
		setNull["updates"].([]record)[0]["expectMissing"] = []string{"note"}
		null := mustStatus(t, f.batch("", setNull), "")
		if !slices.Equal(null.OldMissing, []base.WorkspaceFieldID{def.Fields[4].ID}) {
			t.Fatal(null)
		}
		unset := record{"kind": "table_update", "table": tid, "updates": []record{{"row": original.RowID, "unset": []string{"note", "Status"}, "expect": record{"note": nil}}}}
		cleared := mustStatus(t, f.batch("", unset), "")
		if !strings.Contains(string(cleared.Old), "null") || string(cleared.Values) != "{}" {
			t.Fatal(cleared)
		}
		oldOptionID := status.Config.Options[0].ID
		def.Fields[0].Config.Options[0].ID = base.NewWorkspaceOptionID()
		publish := func(rev int64) {
			t.Helper()
			if err := store.WorkspaceWrite(f.ctx, func(tx *db.WorkspaceTx) error {
				raw, err := sqltype.EncodeJSON(def)
				if err != nil {
					return err
				}
				return tx.UpdateWorkspaceDefinition(model.WorkspaceDefinition{NodeID: tid, Definition: raw, Revision: rev})
			}); err != nil {
				t.Fatal(err)
			}
		}
		publish(2)
		stale := write(string(status.ID), oldOptionID, "unrecognized")
		r := f.batch("", stale)
		mustStatus(t, r, "cell_conflict")
		if !slices.Equal(r.Error.CurrentMissing, []base.WorkspaceFieldID{status.ID}) {
			t.Fatal(r.Error)
		}
		unknown := f.batch("", update(tid, original.RowID, record{"Status": "typo"}))
		mustStatus(t, unknown, "unknown_option")
		if !slices.Equal(unknown.Error.ValidOptions, []string{"Following", "Won"}) || unknown.Error.OptionsPage == nil || !unknown.Error.OptionsPage.Complete {
			t.Fatal(unknown.Error)
		}
		def.Fields = def.Fields[1:]
		publish(3)
		mustStatus(t, f.batch("", stale), "schema_changed")
		for _, bad := range []record{{"kind": "table_delete", "table": tid, "filter": record{"all": true}, "maxRows": 1, "returning": record{"fields": []string{}}}, {"kind": "check", "table": tid, "returning": nil}} {
			if _, err := f.s.ApplyBatch(f.ctx, wire(t, record{"items": []record{bad}}), ""); err == nil {
				t.Fatal("unexpected returning accepted")
			}
		}
	})
}

func TestNeutralPasteAndMethodAtomicity(t *testing.T) {
	for _, scenario := range []string{"paste", "method"} {
		for _, fail := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/fail=%t", scenario, fail), func(t *testing.T) {
				t.Parallel()
				independentHandles(t, func(t *testing.T, store *db.Store, h, peer *database.Handle) {
					f := fixture(t, store, h)
					a, def := f.table("/data/observations.data", strings.Replace(sampleDefinition, `"kind":"text"}],"fullText"`, `"kind":"text"},{"name":"file","kind":"file"}],"fullText"`, 1))
					b, _ := f.table("/data/assertions.data", sampleDefinition)
					c, _ := f.table("/data/issues.data", sampleDefinition)
					makeRows := func(n int) []record {
						out := make([]record, n)
						for i := range out {
							out[i] = record{"Code": fmt.Sprint(i), "Amount": 12}
						}
						return out
					}
					var items []record
					var unloaded model.WorkspaceWriteItem
					expected := 101
					if scenario == "paste" {
						seed := f.batch("", insert(a, makeRows(100)...))
						mustStatus(t, seed, "")
						unloaded = seed.Items[99]
						updates := make([]record, 99)
						for i := range updates {
							updates[i] = record{"row": seed.Items[i].RowID, "expect": record{"Amount": 12}, "set": record{"Amount": 13, "Status": "Confirmed", "note": "checkpoint token"}}
						}
						items = []record{{"kind": "table_update", "table": a, "updates": updates, "createOptions": true}, insert(a, record{"Code": "append"})}
						expected = 100
					} else {
						first := insert(a, makeRows(40)...)
						first["rows"].([]record)[0]["Status"] = "Confirmed"
						doc, e := f.s.WriteFile(f.ctx, model.WorkspaceFileWrite{Path: "/data/source.md", RequestID: uuid.NewV7().String(), IfNoneMatch: "*", Content: "source"})
						if e != nil {
							t.Fatal(e)
						}
						first["rows"].([]record)[0]["file"] = mustStatus(t, doc, "").NodeID
						first["rows"].([]record)[0]["skills"] = []string{"Ledger"}
						first["rows"].([]record)[0]["note"] = "checkpoint token"
						first["createOptions"] = true
						items = []record{first, insert(b, makeRows(60)...), insert(c, record{"Code": "issue"})}
					}
					if fail {
						items[len(items)-1]["rows"].([]record)[0]["Amount"] = "not a number"
					}
					id := uuid.NewV7().String()
					err := peer.Read().Connection(func(read *gorm.DB) error {
						read = read.Session(&gorm.Session{NewDB: true})
						before := numberOf(t, read, "workspace_rows", "1=1")
						receipts := numberOf(t, read, "workspace_receipts", "1=1")
						var priorGen model.SearchGeneration
						if err := read.First(&priorGen).Error; err != nil {
							return err
						}
						r := f.batch(id, items...)
						if fail {
							mustStatus(t, r, "invalid_number")
							if r.Items[0].Status != "rolled_back" || r.Items[0].RowID != "" || r.Items[len(r.Items)-1].Status != "failed" {
								t.Fatal(r.Items[0], r.Items[len(r.Items)-1])
							}
						} else {
							mustStatus(t, r, "")
							if len(r.Items) != expected {
								t.Fatalf("got %d operations want %d", len(r.Items), expected)
							}
						}
						rows := numberOf(t, read, "workspace_rows", "1=1")
						hits := numberOf(t, read, "search_fragments", "text LIKE ?", "%checkpoint token%")
						var definition model.WorkspaceDefinition
						if err := read.First(&definition, "node_id=?", a).Error; err != nil {
							return err
						}
						var receipt model.WorkspaceReceipt
						if err := read.First(&receipt, "principal=? AND request_id=?", auth.LocalAdmin, id).Error; err != nil {
							return err
						}
						recorded, err := receipt.Result.Decode[model.WorkspaceWriteResult]()
						if err != nil {
							return err
						}
						if recorded.Status != r.Status || numberOf(t, read, "workspace_receipts", "1=1") != receipts+1 {
							t.Fatal("not exactly one terminal receipt", recorded.Status)
						}
						changed := numberOf(t, read, "workspace_rows", "table_id=? AND revision > 1", a)
						members := numberOf(t, read, "workspace_members", "table_id=?", a)
						edges := numberOf(t, read, "workspace_relations", "source_table_id=?", a)
						var gen model.SearchGeneration
						if err := read.First(&gen).Error; err != nil {
							return err
						}
						if unloaded.RowID != "" {
							var kept model.WorkspaceRow
							if err := read.Select("id, table_id, revision").First(&kept, "id=?", unloaded.RowID).Error; err != nil || kept.ETag() != unloaded.ETag {
								t.Fatal("unloaded row overwritten", err)
							}
						}
						if fail {
							if rows != before || hits != 0 || changed != 0 || members != 0 || edges != 0 || gen.Revision != priorGen.Revision || strings.Contains(string(definition.Definition.Bytes()), "Confirmed") {
								t.Fatalf("rollback leaked: rows=%d (before %d), changed=%d, search=%d, members=%d edges=%d corpus=%d->%d definition=%s", rows, before, changed, hits, members, edges, priorGen.Revision, gen.Revision, definition.Definition.Bytes())
							}
						} else if rows != 101 || hits < 1 || gen.Revision <= priorGen.Revision || scenario == "method" && (members != 1 || edges != 1) || !strings.Contains(string(definition.Definition.Bytes()), "Confirmed") || scenario == "paste" && changed != 99 {
							t.Fatalf("committed wrong rows=%d changed=%d hits=%d status=%s", rows, changed, hits, def.Fields[0].Name)
						}
						return nil
					})
					if err != nil {
						t.Fatal(err)
					}
				})
			})
		}
	}
}

func TestNeutralReplayAndLayerLimits(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		tid, def := f.table("/data/rows.data", sampleDefinition)
		id := uuid.NewV7().String()
		item := insert(tid, record{"Code": "A", "skills": []string{"Go"}, "Status": def.Fields[0].Config.Options[0].ID})
		item["createOptions"] = true
		item["returning"] = record{"fields": []string{"Status", "skills"}}
		saved := mustStatus(t, f.batch(id, item), "")
		if len(saved.CreatedOptions) != 1 || saved.CreatedOptions[0].Name != "Go" || saved.DefinitionETag == "" {
			t.Fatal(saved)
		}
		checked := f.batch("", record{"kind": "check", "table": tid}, record{"kind": "checkRow", "table": tid, "row": saved.RowID, "etag": saved.ETag})
		mustStatus(t, checked, "")
		if checked.Items[0].Status != "unchanged" || checked.Items[1].ETag != saved.ETag || checked.Items[1].Status != "unchanged" {
			t.Fatal(checked)
		}
		mustStatus(t, f.batch("", insert(tid, record{"Code": "A", "Amount": "wrong"})), "invalid_number")
		before := strings.Repeat("before", 15000)
		after := strings.Repeat("after", 18000)
		start := mustStatus(t, f.batch("", update(tid, saved.RowID, record{"note": before})), "")
		if start.ETag == saved.ETag {
			t.Fatal("write did not change version")
		}
		request := uuid.NewV7().String()
		next := update(tid, saved.RowID, record{"note": after})
		changed := f.batch(request, next)
		mustStatus(t, changed, "")
		if !bytes.Contains(changed.Items[0].Old, []byte(before)) || !bytes.Contains(changed.Items[0].Values, []byte(after)) {
			t.Fatal("synchronous write lost full values")
		}
		again := f.batch(request, next)
		if again.Status != "committed" || len(again.Items) != 1 || again.Items[0].RowID != changed.Items[0].RowID || again.Items[0].ETag != changed.Items[0].ETag || len(wire(t, again)) >= model.MaxWorkspaceReceiptSummaryBytes {
			t.Fatal("lost-response replay failed", again.Status, len(wire(t, again)))
		}
		bound := record{"kind": "table_delete", "table": tid, "filter": record{"all": true}, "maxRows": 100, "expectedCount": 0}
		mustStatus(t, f.batch("", bound), "count_mismatch")
		remove := exactDelete(tid, again.Items[0])
		deleted := mustStatus(t, f.batch("", remove), "")
		if deleted.Action != "delete" || deleted.RowID != saved.RowID || deleted.ETag != "" {
			t.Fatal(deleted)
		}
		zero := mustStatus(t, f.batch("", bound), "")
		if zero.Count == nil || *zero.Count != 0 || zero.Status != "unchanged" {
			t.Fatal(zero)
		}
		historical := mustStatus(t, f.batch(id, item), "")
		if historical.ETag != saved.ETag || !bytes.Equal(historical.Values, saved.Values) {
			t.Fatal("lost historical facts")
		}
		_, err := f.s.ApplyBatch(f.ctx, wire(t, record{"items": []record{bound}}), id)
		if failure := business(err); failure == nil || failure.Code != "idempotency_conflict" {
			t.Fatal(err)
		}
		missing := record{"kind": "check", "table": "/data/absent.data"}
		r := f.batch("", missing)
		mustStatus(t, r, "not_found")
		if r.Items[0].Error == nil || r.Items[0].Error.Code != "not_found" {
			t.Fatal(r)
		}
		many := make([]record, 101)
		for i := range many {
			many[i] = record{"row": base.NewWorkspaceRowID(), "etag": "observed"}
		}
		_, err = f.s.Delete(f.ctx, wire(t, tid), wire(t, record{"rows": many}), "")
		if failure := business(err); failure == nil || failure.Code != "limit_exceeded" || failure.Actual == nil || *failure.Actual != 101 {
			t.Fatal(err)
		}
		for _, name := range []string{"progress", "ifUncovered"} {
			_, err = f.s.ApplyBatch(f.ctx, wire(t, record{"items": []record{missing}, name: nil}), "")
			if err == nil {
				t.Fatal(name)
			}
		}
	})
}

func TestWorkspaceHostRequestIdentity(t *testing.T) {
	origin := model.RequestOrigin{EntryID: string(base.NewAgentEntryID()), ToolCallID: "call-1"}
	derived := model.DeriveRequestID(origin, 0)
	ctx := model.WithDefaultRequestID(t.Context(), derived)
	got, e := EffectiveRequestID(ctx, "", "")
	if e != nil || got != derived {
		t.Fatal(got, e)
	}
	next := model.DeriveRequestID(origin, 1)
	nested, e := EffectiveRequestID(model.WithDefaultRequestID(ctx, next), "", "")
	if e != nil || nested == got {
		t.Fatal(nested, e)
	}
	if _, e := EffectiveRequestID(ctx, got, nested); e == nil {
		t.Fatal("mismatched header accepted")
	}
	seen := map[string]bool{got: true}
	for range 2 {
		v, err := EffectiveRequestID(model.WithToolCaller(t.Context(), "script_call", string(base.NewToolCallID())), "", "")
		if seen[v] || err != nil {
			t.Fatal(v, err)
		}
		seen[v] = true
	}
}
