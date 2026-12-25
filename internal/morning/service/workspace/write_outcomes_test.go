package workspace

import (
	"bytes"
	"encoding/json/jsontext"
	"fmt"
	"reflect"
	"testing"
	"uuid"

	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace/table"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func TestConditionalDeleteChecksWholeSet(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		for _, sourceFirst := range []bool{true, false} {
			t.Run(fmt.Sprintf("sourceFirst=%t", sourceFirst), func(t *testing.T) {
				fixture := fixture(t, store, handle)
				path := fmt.Sprintf("/data/self-%t.data", sourceFirst)
				var node model.WorkspaceNode
				err := store.WorkspaceWrite(fixture.ctx, func(tx *db.WorkspaceTx) error {
					var err error
					node, err = tx.CreateNode(path, "table", "")
					if err != nil {
						return err
					}
					snapshot, err := table.Create(path, jsontext.Value(fmt.Sprintf(`{"fields":[{"name":"Name","kind":"text"},{"name":"link","kind":"relation","config":{"table":%q}}]}`, node.ID)), tx)
					if err != nil {
						return err
					}
					definition, err := sqltype.EncodeJSON(snapshot.Definition())
					if err != nil {
						return err
					}
					return tx.CreateDefinition(model.WorkspaceDefinition{NodeID: node.ID, Definition: definition, Revision: 1})
				})
				if err != nil {
					t.Fatal(err)
				}
				rows := fixture.batch("", insert(node.ID, record{"Name": "first"}, record{"Name": "second"}))
				mustStatus(t, rows, "")
				source, target := rows.Items[0].RowID, rows.Items[1].RowID
				if !sourceFirst {
					source, target = target, source
				}
				mustStatus(t, fixture.batch("", update(node.ID, source, record{"link": target})), "")
				remove := record{"kind": "table_delete", "table": node.ID, "filter": record{"all": true}, "maxRows": 2, "expectedCount": 2}
				blocked := fixture.batch("", remove)
				if rows := numberOf(t, handle.Read(), "workspace_rows", "table_id=?", node.ID); rows != 2 {
					t.Fatalf("delete with an outstanding reference: status=%s, rows=%d, want 2", blocked.Status, rows)
				}
				mustStatus(t, blocked, "reference_in_use")
				if edges := numberOf(t, handle.Read(), "workspace_relations", "source_id=? AND row_id=?", source, target); edges != 1 {
					t.Fatalf("refused delete left %d edges, want 1", edges)
				}
				unlinked := fixture.batch("", update(node.ID, source, record{"link": nil}), remove)
				mustStatus(t, unlinked, "")
				if len(unlinked.Items[1].RowIDs) != 2 || numberOf(t, handle.Read(), "workspace_rows", "table_id=?", node.ID) != 0 {
					t.Fatal("explicit unlink did not allow deleting both rows", unlinked.Items)
				}
			})
		}
	})
}

func TestCellGuardPrecedesNewValueAdmission(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		fixture := fixture(t, store, handle)
		target, definition := fixture.table("/data/guards.data", sampleDefinition)
		original := mustStatus(t, fixture.batch("", insert(target, record{"Code": "A", "Amount": 12})), "")
		for _, observed := range []int{11, 12} {
			t.Run(fmt.Sprintf("expect=%d", observed), func(t *testing.T) {
				id := uuid.NewV7().String()
				change := update(target, original.RowID, record{"note": "pasted\x00text"})
				guard := record{"Amount": observed}
				change["updates"].([]record)[0]["expect"] = guard
				result, err := fixture.s.ApplyBatch(fixture.ctx, wire(t, record{"items": []record{change}}), id)
				if err != nil {
					t.Fatalf("wanted a persisted field diagnostic, got %v", err)
				}
				if observed == 11 {
					mustStatus(t, result, "cell_conflict")
					if result.Error.RowID != original.RowID || result.Error.CurrentETag != original.ETag || !bytes.Equal(result.Error.Current, wire(t, record{string(definition.Fields[1].ID): 12})) {
						t.Fatal("missing observed conflict facts", result.Error)
					}
				} else {
					mustStatus(t, result, "invalid_value")
					if result.Error.FieldID != definition.Fields[4].ID || result.Error.FieldPath != "/updates/0/set/note" {
						t.Fatal("NUL was not rejected at the new cell", result.Error)
					}
				}
				stored, err := fixture.s.Receipt(fixture.ctx, id)
				if err != nil || stored.RequestID != id || !reflect.DeepEqual(stored, result) {
					t.Fatal("receipt differs from the returned failure", stored, err)
				}
				guard["Amount"] = jsontext.Value(fmt.Sprintf("%d.0", observed))
				if replay := fixture.batch(id, change); !reflect.DeepEqual(replay, stored) {
					t.Fatal("equivalent input did not replay", replay)
				}
				change["updates"].([]record)[0]["set"] = record{"note": "other\x00text"}
				_, err = fixture.s.ApplyBatch(fixture.ctx, wire(t, record{"items": []record{change}}), id)
				if failure := business(err); failure == nil || failure.Code != "idempotency_conflict" {
					t.Fatal("changed intent should conflict with the stored receipt", err)
				}
			})
		}
		if fixture.row(original.RowID).ETag() != original.ETag {
			t.Fatal("failed edits changed the row")
		}
	})
}

func TestDocumentDeletedAfterUnchangedPatch(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		fixture := fixture(t, store, handle)
		const path = "/data/temporary.md"
		seed, err := fixture.s.WriteFile(fixture.ctx, model.WorkspaceFileWrite{Path: path, Content: "same\n", IfNoneMatch: "*"})
		if err != nil {
			t.Fatal(err)
		}
		document := mustStatus(t, seed, "")
		noop := record{"kind": "patch", "patch": "*** Begin Patch\n*** Update File: " + path + "\n*** If Match: " + document.ETag + "\n@@\n-same\n+same\n*** End Patch"}
		remove := record{"kind": "patch", "patch": "*** Begin Patch\n*** Delete File: " + path + "\n*** If Match: " + document.ETag + "\n*** End Patch"}
		if control := mustStatus(t, fixture.batch("", noop), ""); control.Status != "unchanged" || control.ETag != document.ETag {
			t.Fatal("equal patch changed the guard", control)
		}
		result := fixture.batch("", noop, remove)
		mustStatus(t, result, "")
		if result.Items[0].Status != "unchanged" || result.Items[1].Status != "applied" || result.Items[0].ETag != "" || result.Items[1].ETag != "" || numberOf(t, handle.Read(), "workspace_nodes", "id=?", document.NodeID) != 0 {
			t.Fatal("deleted document was presented as a live result", result.Items)
		}
		unexpected := model.WorkspaceWriteResult{Items: []model.WorkspaceWriteItem{document}}
		err = store.WorkspaceWrite(fixture.ctx, func(tx *db.WorkspaceTx) error { return finalizeDocuments(tx, &unexpected) })
		if failure := business(err); failure == nil || failure.Code != "not_found" || unexpected.Items[0].Status != "failed" {
			t.Fatal("missing document without a delete in this unit was ignored", err, unexpected.Items)
		}
	})
}

func TestWriteLowerLimitDiagnostics(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		fixture := fixture(t, store, handle)
		target, _ := fixture.table("/data/limits.data", sampleDefinition)
		for _, check := range []struct {
			name, layer, unit string
			items             []record
		}{
			{"items", "batch", "items", []record{}},
			{"insertRows", "table", "operations", []record{insert(target)}},
			{"updates", "table", "operations", []record{{"kind": "table_update", "table": target, "updates": []record{}}}},
			{"deleteRows", "table", "operations", []record{{"kind": "table_delete", "table": target, "rows": []record{}}}},
			{"maxRows", "deleteWhere", "rows", []record{{"kind": "table_delete", "table": target, "filter": record{"all": true}, "maxRows": 0}}},
			{"operands", "filter", "operands", []record{{"kind": "table_delete", "table": target, "filter": record{"field": "Code", "op": "in", "values": []string{}}, "maxRows": 1}}},
		} {
			t.Run(check.name, func(t *testing.T) {
				result, err := fixture.s.ApplyBatch(fixture.ctx, wire(t, record{"items": check.items}), "")
				failure := result.Error
				if err != nil {
					failure = business(err)
				}
				if failure == nil || failure.Code != "limit_exceeded" || failure.Layer != check.layer || failure.Unit != check.unit || failure.Actual == nil || failure.Limit == nil {
					t.Fatalf("want %s/%s boundary, got %+v, err=%v", check.layer, check.unit, failure, err)
				}
				if *failure.Actual != 0 || *failure.Limit != 1 {
					t.Fatalf("%s/%s actual=%d limit=%d, want 0/1", failure.Layer, failure.Unit, *failure.Actual, *failure.Limit)
				}
			})
		}
	})
}
