package workspace

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
	"uuid"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func TestW1AFinalGatePGCrossTableRelationTOCTOU(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		if h.Backend() != database.PostgreSQL {
			return
		}
		f := fixture(t, store, h)
		tableA, defA := f.table("/data/m1-a.data", `{"name":"Targets","fields":[{"name":"Title","kind":"text"}]}`)
		tableB, defB := f.table("/data/m1-b.data", fmt.Sprintf(`{"name":"Sources","fields":[{"name":"Title","kind":"text"},{"name":"Ref","kind":"relation","config":{"table":%q}}]}`, tableA))
		refFieldID := defB.Fields[1].ID
		_ = defA

		for _, order := range []string{"insert_ref_first", "delete_target_first"} {
			t.Run(order, func(t *testing.T) {
				insA := mustStatus(t, f.batch("", insert(tableA, record{"Title": "target-" + order})), "")
				insB := mustStatus(t, f.batch("", insert(tableB, record{"Title": "source-" + order})), "")
				targetRowID := insA.RowID
				sourceRowID := insB.RowID

				firstDone := make(chan struct{})
				releaseFirst := make(chan struct{})

				var wg sync.WaitGroup
				var errA, errB error
				wg.Add(2)

				if order == "insert_ref_first" {
					go func() {
						defer wg.Done()
						errB = store.WorkspaceTableWrite(f.ctx, tableB, func(tx *db.WorkspaceTx) error {
							err := tx.ReplaceRelationsBatch([]string{string(sourceRowID)}, []model.WorkspaceRelation{{
								SourceTableID: tableB,
								FieldID:       refFieldID,
								SourceID:      string(sourceRowID),
								NodeID:        tableA,
								RowID:         targetRowID,
							}}, false)
							close(firstDone)
							if err != nil {
								return err
							}
							<-releaseFirst
							return nil
						})
					}()
					<-firstDone
					go func() {
						defer wg.Done()
						errA = store.WorkspaceTableWrite(f.ctx, tableA, func(tx *db.WorkspaceTx) error {
							return tx.DeleteRows(tableA, targetRowID)
						})
					}()
					time.Sleep(150 * time.Millisecond)
					close(releaseFirst)
				} else {
					go func() {
						defer wg.Done()
						errA = store.WorkspaceTableWrite(f.ctx, tableA, func(tx *db.WorkspaceTx) error {
							err := tx.DeleteRows(tableA, targetRowID)
							close(firstDone)
							if err != nil {
								return err
							}
							<-releaseFirst
							return nil
						})
					}()
					<-firstDone
					go func() {
						defer wg.Done()
						errB = store.WorkspaceTableWrite(f.ctx, tableB, func(tx *db.WorkspaceTx) error {
							return tx.ReplaceRelationsBatch([]string{string(sourceRowID)}, []model.WorkspaceRelation{{
								SourceTableID: tableB,
								FieldID:       refFieldID,
								SourceID:      string(sourceRowID),
								NodeID:        tableA,
								RowID:         targetRowID,
							}}, false)
						})
					}()
					time.Sleep(150 * time.Millisecond)
					close(releaseFirst)
				}
				wg.Wait()

				if errA == nil && errB == nil {
					t.Fatalf("%s: BOTH transactions committed — created dangling relation!", order)
				}
				if order == "insert_ref_first" {
					if errB != nil {
						t.Fatalf("insert_ref_first: expected TxB to commit, got %v", errB)
					}
					if fErr := business(errA); fErr == nil || fErr.Code != "reference_in_use" {
						t.Fatalf("insert_ref_first: expected TxA reference_in_use, got %v", errA)
					}
				} else {
					if errA != nil {
						t.Fatalf("delete_target_first: expected TxA to commit, got %v", errA)
					}
					if fErr := business(errB); fErr == nil || fErr.Code != "not_found" {
						t.Fatalf("delete_target_first: expected TxB not_found, got %v", errB)
					}
				}

				var dangling int64
				if err := h.Read().Raw(`SELECT COUNT(*) FROM workspace_relations rel WHERE rel.node_id = ? AND rel.row_id = ? AND NOT EXISTS (SELECT 1 FROM workspace_rows r WHERE r.table_id = rel.node_id AND r.id = rel.row_id)`, tableA, targetRowID).Scan(&dangling).Error; err != nil {
					t.Fatal(err)
				}
				if dangling != 0 {
					t.Fatalf("%s: found %d dangling workspace_relations rows", order, dangling)
				}
			})
		}
	})
}

func TestW1AFinalGatePGConcurrentIdentityRefCount(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		if h.Backend() != database.PostgreSQL {
			return
		}
		f := fixture(t, store, h)
		ch, err := store.EnsureChannel(f.ctx, "discord", "m2-acct")
		if err != nil {
			t.Fatal(err)
		}
		aliceURI := fmt.Sprintf("morning://channels/%s/contacts/alice-m2", ch.ID)
		bobURI := fmt.Sprintf("morning://channels/%s/contacts/bob-m2", ch.ID)
		now := sqltype.NormalizeTime(time.Now())
		for _, item := range []struct {
			uri, sid string
		}{
			{aliceURI, "alice-m2"},
			{bobURI, "bob-m2"},
		} {
			if err := h.Write().Create(&model.Identity{
				IdentityURI: item.uri,
				ChannelID:   ch.ID,
				Kind:        "contact",
				SourceID:    item.sid,
				CreatedAt:   now,
				UpdatedAt:   now,
			}).Error; err != nil {
				t.Fatal(err)
			}
		}

		tableA, defA := f.table("/data/m2-a.data", `{"name":"M2A","fields":[{"name":"Owner","kind":"identity"}]}`)
		tableB, defB := f.table("/data/m2-b.data", `{"name":"M2B","fields":[{"name":"Owner","kind":"identity"}]}`)
		fieldA := defA.Fields[0].ID
		fieldB := defB.Fields[0].ID

		rowA := mustStatus(t, f.batch("", insert(tableA, record{})), "").RowID
		rowB := mustStatus(t, f.batch("", insert(tableB, record{})), "").RowID

		ready := make(chan struct{}, 2)
		goAll := make(chan struct{})
		var wg sync.WaitGroup
		var errA, errB error
		wg.Add(2)
		go func() {
			defer wg.Done()
			errA = store.WorkspaceTableWrite(f.ctx, tableA, func(tx *db.WorkspaceTx) error {
				ready <- struct{}{}
				<-goAll
				return tx.ReplaceWorkspaceRowIdentityRefsBatch(tableA, []base.WorkspaceRowID{rowA}, []model.WorkspaceIdentityRef{
					{IdentityURI: aliceURI, NodeID: tableA, FieldID: fieldA, RowID: rowA},
					{IdentityURI: bobURI, NodeID: tableA, FieldID: fieldA, RowID: rowA},
				}, false)
			})
		}()
		go func() {
			defer wg.Done()
			errB = store.WorkspaceTableWrite(f.ctx, tableB, func(tx *db.WorkspaceTx) error {
				ready <- struct{}{}
				<-goAll
				return tx.ReplaceWorkspaceRowIdentityRefsBatch(tableB, []base.WorkspaceRowID{rowB}, []model.WorkspaceIdentityRef{
					{IdentityURI: bobURI, NodeID: tableB, FieldID: fieldB, RowID: rowB},
					{IdentityURI: aliceURI, NodeID: tableB, FieldID: fieldB, RowID: rowB},
				}, false)
			})
		}()
		<-ready
		<-ready
		close(goAll)
		wg.Wait()
		if errA != nil || errB != nil {
			t.Fatalf("concurrent identity ref inserts failed: errA=%v errB=%v", errA, errB)
		}

		for _, u := range []string{aliceURI, bobURI} {
			var ident model.Identity
			if err := h.Read().Where("identity_uri = ?", u).First(&ident).Error; err != nil {
				t.Fatal(err)
			}
			if ident.RefCount != 2 {
				t.Fatalf("after concurrent inserts %s ref_count = %d, want 2", u, ident.RefCount)
			}
		}

		ready2 := make(chan struct{}, 2)
		goAll2 := make(chan struct{})
		wg.Add(2)
		go func() {
			defer wg.Done()
			errA = store.WorkspaceTableWrite(f.ctx, tableA, func(tx *db.WorkspaceTx) error {
				ready2 <- struct{}{}
				<-goAll2
				return tx.DeleteRows(tableA, rowA)
			})
		}()
		go func() {
			defer wg.Done()
			errB = store.WorkspaceTableWrite(f.ctx, tableB, func(tx *db.WorkspaceTx) error {
				ready2 <- struct{}{}
				<-goAll2
				return tx.DeleteRows(tableB, rowB)
			})
		}()
		<-ready2
		<-ready2
		close(goAll2)
		wg.Wait()
		if errA != nil || errB != nil {
			t.Fatalf("concurrent identity ref deletes failed: errA=%v errB=%v", errA, errB)
		}

		for _, u := range []string{aliceURI, bobURI} {
			var ident model.Identity
			if err := h.Read().Where("identity_uri = ?", u).First(&ident).Error; err != nil {
				t.Fatal(err)
			}
			if ident.RefCount != 0 {
				t.Fatalf("after concurrent deletes %s ref_count = %d, want 0", u, ident.RefCount)
			}
		}
	})
}

func TestW1AFinalGateSchemaJobNumberParity(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		id, def := f.table("/data/m3-parity.data", `{"name":"NumParity","fields":[{"name":"Label","kind":"text"},{"name":"Raw","kind":"text"},{"name":"Num","kind":"number"}]}`)
		rawFieldKey := string(def.Fields[1].ID)
		numFieldKey := string(def.Fields[2].ID)

		cases := []struct {
			label   string
			raw     string
			wantNum string
		}{
			{"order20", "12345678901234567890", ""},
			{"exp20", "1e20", ""},
			{"underflow", "1e-400", ""},
			{"overflowPG", "10000000000e299", ""},
			{"lossyFrac", "0.1234567890123456789", ""},
			{"intAbove2p53", "9007199254740993", ""},
			{"negZero", "-0", "0"},
			{"padded", " 42 ", ""},
			{"hugeExp", "1e999", ""},
			{"safeMaxInt", "9007199254740991", "9007199254740991"},
			{"plainFloat", "42.5", "42.5"},
		}
		rows := make([]record, len(cases))
		for i, tc := range cases {
			rows[i] = record{"Label": tc.label, "Raw": tc.raw}
		}
		rows = append(rows,
			record{"Label": "tinyNum", "Num": 0.00000015},
			record{"Label": "smallNum", "Num": 0.00001},
			record{"Label": "intNum", "Num": 42},
			record{"Label": "decNum", "Num": 3.14},
		)
		ins := f.batch("", insert(id, rows...))
		mustStatus(t, ins, "")

		req := f.edits(id, record{"op": "convert", "field": "Raw", "to": record{"kind": "number"}})
		impact := f.fieldPreview(id, req)
		if !impact.RequiresClear || impact.Counts.Convertible != 3 || impact.Counts.ClearCount != 8 {
			t.Fatalf("[%s] preview mismatch: requiresClear=%v convertible=%d clear=%d (want true, 3, 8)",
				h.Backend(), impact.RequiresClear, impact.Counts.Convertible, impact.Counts.ClearCount)
		}
		req["force"] = true
		req["ifTableMatch"] = impact.TableETag
		f.fieldCommit(id, req, "")

		exact, err := f.s.Exact(f.ctx, wire(t, id), wire(t, record{"rows": func() []base.WorkspaceRowID {
			out := make([]base.WorkspaceRowID, len(cases))
			for i := range cases {
				out[i] = ins.Items[i].RowID
			}
			return out
		}()}))
		if err != nil {
			t.Fatal(err)
		}
		for i, tc := range cases {
			got := string(exact.Items[i].Row.Values[rawFieldKey])
			if got != tc.wantNum {
				t.Fatalf("[%s] text->number %s (%q): got %q, want %q", h.Backend(), tc.label, tc.raw, got, tc.wantNum)
			}
		}

		numToTextReq := f.edits(id, record{"op": "convert", "field": "Num", "to": record{"kind": "text"}})
		f.fieldCommit(id, numToTextReq, "")

		numRowIDs := []base.WorkspaceRowID{
			ins.Items[len(cases)].RowID,
			ins.Items[len(cases)+1].RowID,
			ins.Items[len(cases)+2].RowID,
			ins.Items[len(cases)+3].RowID,
		}
		numExact, err := f.s.Exact(f.ctx, wire(t, id), wire(t, record{"rows": numRowIDs}))
		if err != nil {
			t.Fatal(err)
		}
		wantTexts := []string{`"0.00000015"`, `"0.00001"`, `"42"`, `"3.14"`}
		for i, want := range wantTexts {
			got := string(numExact.Items[i].Row.Values[numFieldKey])
			if got != want {
				t.Fatalf("[%s] number->text row %d: got %q, want %q", h.Backend(), i, got, want)
			}
		}
	})
}

func TestW1AFinalGateFilePatch100SectionsAndFullSyncItems(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)

		reqID := uuid.NewV7().String()
		var patch100 strings.Builder
		fmt.Fprintf(&patch100, "*** Begin Patch\n*** Request ID: %s\n", reqID)
		for i := range 100 {
			fmt.Fprintf(&patch100, "*** Add File: /data/m4-%03d.md\n+line %d\n", i, i)
		}
		patch100.WriteString("*** End Patch\n")
		res, err := f.s.ApplyPatch(f.ctx, patch100.String())
		if err != nil || res.Status != "committed" || len(res.Items) != 100 {
			t.Fatalf("[%s] 100-section default file-atomic patch failed: status=%s items=%d err=%v", h.Backend(), res.Status, len(res.Items), err)
		}
		for i, item := range res.Items {
			if item.Status != "applied" || item.NodeID == "" || item.ETag == "" || item.Added != 1 {
				t.Fatalf("[%s] 100-section sync item[%d] missing fields: %+v", h.Backend(), i, item)
			}
		}
		var persisted model.WorkspaceReceipt
		if err := h.Read().Where("request_id = ?", reqID).First(&persisted).Error; err != nil {
			t.Fatal(err)
		}
		if len(persisted.Result.Bytes()) >= model.MaxWorkspaceReceiptSummaryBytes {
			t.Fatalf("[%s] terminal receipt = %d bytes, want < %d", h.Backend(), len(persisted.Result.Bytes()), model.MaxWorkspaceReceiptSummaryBytes)
		}

		updateReqID := uuid.NewV7().String()
		var upd strings.Builder
		fmt.Fprintf(&upd, "*** Begin Patch\n*** Request ID: %s\n", updateReqID)
		for i := range 5 {
			fmt.Fprintf(&upd, "*** Update File: /data/m4-%03d.md\n*** If Match: %s\n@@\n-line %d\n+updated [link](m4-099.md)\n", i, res.Items[i].ETag, i)
		}
		upd.WriteString("*** End Patch\n")
		updRes, err := f.s.ApplyPatch(f.ctx, upd.String())
		if err != nil || updRes.Status != "committed" || len(updRes.Items) != 5 {
			t.Fatalf("[%s] multi-section file update failed: status=%s items=%d err=%v", h.Backend(), updRes.Status, len(updRes.Items), err)
		}
		for i, item := range updRes.Items {
			if len(item.Ranges) == 0 || item.NodeID == "" || item.Added == 0 || item.Deleted == 0 {
				t.Fatalf("[%s] sync item[%d] lost full fields (Ranges/NodeID/Added/Deleted): %+v", h.Backend(), i, item)
			}
		}
	})
}

func TestW1AFinalGateDeleteSubtreeCleansAutoIndexes(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		f.s.SetAutoIndexPolicy(AutoIndexPolicy{MaxGlobalIndexes: 64, MaxTableIndexes: 6, MinTableRows: 5})

		dirRes, err := f.s.ApplyPatch(f.ctx, fmt.Sprintf("*** Begin Patch\n*** Request ID: %s\n*** Add Directory: /data/c2sub\n*** End Patch\n", uuid.NewV7().String()))
		if err != nil || dirRes.Status != "committed" {
			t.Fatalf("create dir: %+v %v", dirRes, err)
		}
		dirID := dirRes.Items[0].NodeID

		tid, def := f.table("/data/c2sub/items.data", `{"name":"C2Items","fields":[{"name":"Score","kind":"number"}]}`)
		rows := make([]record, 5)
		for i := range rows {
			rows[i] = record{"Score": i + 1}
		}
		mustStatus(t, f.batch("", insert(tid, rows...)), "")
		if err := f.s.ReconcileAutoIndexes(f.ctx, tid, []AutoIndexCandidate{{FieldID: def.Fields[0].ID, Priority: AutoIndexPriorityMatch}}); err != nil {
			t.Fatal(err)
		}
		idxName := db.WorkspaceAutoIndexName(tid, def.Fields[0].ID)

		preview, _, err := f.s.DeleteSubtree(f.ctx, model.WorkspaceSubtreeDelete{
			NodeID:       dirID,
			ExpectedPath: "/data/c2sub",
			Preview:      true,
		}, "")
		if err != nil || preview == nil {
			t.Fatalf("preview subtree: %+v %v", preview, err)
		}
		_, delRes, err := f.s.DeleteSubtree(f.ctx, model.WorkspaceSubtreeDelete{
			NodeID:       dirID,
			ExpectedPath: "/data/c2sub",
			IfMatch:      preview.ETag,
		}, uuid.NewV7().String())
		if err != nil || delRes.Status != "committed" {
			t.Fatalf("delete subtree: %+v %v", delRes, err)
		}

		tracked, err := store.ListWorkspaceAutoIndexes(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range tracked {
			if item.TableID == tid || item.Name == idxName {
				t.Fatalf("[%s] DeleteSubtree left stale workspace_auto_indexes metadata: %+v", h.Backend(), item)
			}
		}
		var physCount int64
		if h.Backend() == database.PostgreSQL {
			if err := h.Read().Raw(`SELECT COUNT(*) FROM pg_indexes WHERE schemaname = current_schema() AND indexname = ?`, idxName).Scan(&physCount).Error; err != nil {
				t.Fatal(err)
			}
		} else {
			if err := h.Read().Raw(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = ?`, idxName).Scan(&physCount).Error; err != nil {
				t.Fatal(err)
			}
		}
		if physCount != 0 {
			t.Fatalf("[%s] DeleteSubtree left orphaned physical index %s", h.Backend(), idxName)
		}

		cancelCtx, cancel := context.WithCancel(f.ctx)
		cancel()
		if err := store.ExecAutoIndexDDL(cancelCtx, db.NewWorkspaceSQL(h.Backend()).AutoIndexDropDDL(idxName)); err != nil {
			t.Fatalf("[%s] ExecAutoIndexDDL with canceled parent ctx should complete cleanly via WithoutCancel, got: %v", h.Backend(), err)
		}
	})
}
