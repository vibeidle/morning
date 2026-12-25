package workspace

import (
	"encoding/json/v2"
	"testing"
	"uuid"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
)

func TestRunCollectorCommitPointAggregationReplayAndMove(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		svc := New(store, nil)
		if err := svc.Initialize(ctx); err != nil {
			t.Fatal(err)
		}

		collector := model.NewRunCollector()
		runCtx := model.WithRunCollector(ctx, collector)

		mkdirPatch := "*** Begin Patch\n*** Request ID: " + uuid.NewV7().String() + "\n*** Add Directory: /reports\n*** End Patch\n"
		if res, err := svc.ApplyPatch(runCtx, mkdirPatch); err != nil || res.Status != "committed" {
			t.Fatalf("mkdir patch: %+v %v", res, err)
		}
		if len(collector.Outputs()) != 0 {
			t.Fatalf("directory mkdir unexpectedly recorded as output: %+v", collector.Outputs())
		}

		writeReqID := uuid.NewV7().String()
		writeRes, err := svc.WriteFile(runCtx, model.WorkspaceFileWrite{
			RequestID:   writeReqID,
			Path:        "/reports/draft",
			Content:     "# Draft\nLine 1\n",
			IfNoneMatch: "*",
		})
		if err != nil || writeRes.Status != "committed" {
			t.Fatalf("write draft: %+v %v", writeRes, err)
		}
		docID := writeRes.Items[0].NodeID

		replayWrite, err := svc.WriteFile(runCtx, model.WorkspaceFileWrite{
			RequestID:   writeReqID,
			Path:        "/reports/draft",
			Content:     "# Draft\nLine 1\n",
			IfNoneMatch: "*",
		})
		if err != nil || replayWrite.Status != "committed" {
			t.Fatalf("replay write: %+v %v", replayWrite, err)
		}

		editRes, err := svc.EditDocument(runCtx, model.WorkspaceDocumentEdit{
			RequestID: uuid.NewV7().String(),
			Path:      "/reports/draft",
			Edits:     []model.WorkspaceTextEdit{{OldText: "Line 1", NewText: "Line 1 updated"}},
		})
		if err != nil || editRes.Status != "committed" {
			t.Fatalf("edit draft: %+v %v", editRes, err)
		}

		moveRes, err := svc.Move(runCtx, model.WorkspaceMove{
			RequestID:   uuid.NewV7().String(),
			Path:        "/reports/draft",
			IfMatch:     editRes.Items[0].ETag,
			Destination: "/reports/final",
		})
		if err != nil || moveRes.Status != "committed" {
			t.Fatalf("move draft: %+v %v", moveRes, err)
		}

		tblRes, err := svc.CreateTable(runCtx, []byte(`{"path":"/reports/items","fields":[{"name":"Title","kind":"text","primary":true}]}`), "")
		if err != nil || tblRes.Status != "committed" {
			t.Fatalf("create table: %+v %v", tblRes, err)
		}
		tblID := tblRes.Items[0].NodeID
		target, _ := json.Marshal(string(tblID))

		insertReqID := uuid.NewV7().String()
		insertBody, _ := json.Marshal(map[string]any{
			"requestID": insertReqID,
			"rows":      []map[string]any{{"Title": "Item A"}, {"Title": "Item B"}},
		})
		insRes, err := svc.Insert(runCtx, target, insertBody, "")
		if err != nil || insRes.Status != "committed" {
			t.Fatalf("insert rows: %+v %v", insRes, err)
		}
		insReplay, err := svc.Insert(runCtx, target, insertBody, "")
		if err != nil || insReplay.Status != "committed" {
			t.Fatalf("replay insert: %+v %v", insReplay, err)
		}

		rowID := insRes.Items[0].RowID
		updBody, _ := json.Marshal(map[string]any{
			"requestID": uuid.NewV7().String(),
			"updates":   []map[string]any{{"row": string(rowID), "set": map[string]any{"Title": "Item A updated"}}},
		})
		if updRes, err := svc.Update(runCtx, target, updBody, ""); err != nil || updRes.Status != "committed" {
			t.Fatalf("update row: %+v %v", updRes, err)
		}

		failBody, _ := json.Marshal(map[string]any{
			"requestID": uuid.NewV7().String(),
			"rows":      []map[string]any{{"NonExistentField": "boom"}},
		})
		if failRes, err := svc.Insert(runCtx, target, failBody, ""); err == nil && failRes.Status != "failed" {
			t.Fatalf("expected invalid field insert to fail, got status=%q err=%v", failRes.Status, err)
		}

		if got := collector.InsertedRows(); got != 2 {
			t.Fatalf("collector.InsertedRows() = %d, want 2", got)
		}
		outputs := collector.Outputs()
		if len(outputs) != 2 {
			t.Fatalf("collector.Outputs() len = %d, want 2: %+v", len(outputs), outputs)
		}
		if outputs[0].NodeID != docID || outputs[0].Kind != "document" || outputs[0].Path != "/reports/final" {
			t.Fatalf("unexpected doc output: %+v", outputs[0])
		}
		if outputs[1].NodeID != tblID || outputs[1].Kind != "table" || outputs[1].Path != "/reports/items" || outputs[1].Inserted != 2 || outputs[1].Updated != 1 {
			t.Fatalf("unexpected table output: %+v", outputs[1])
		}
	})
}

func TestRunCollectorDirectoryMoveAndRecursiveDelete(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		svc := New(store, nil)
		if err := svc.Initialize(ctx); err != nil {
			t.Fatal(err)
		}

		if res, err := svc.WriteFile(ctx, model.WorkspaceFileWrite{
			RequestID:   uuid.NewV7().String(),
			Path:        "/reports/untouched",
			Content:     "Pre-existing doc",
			IfNoneMatch: "*",
		}); err != nil || res.Status != "committed" {
			t.Fatalf("seed untouched doc: %+v %v", res, err)
		}

		collector := model.NewRunCollector()
		runCtx := model.WithRunCollector(ctx, collector)

		docRes, err := svc.WriteFile(runCtx, model.WorkspaceFileWrite{
			RequestID:   uuid.NewV7().String(),
			Path:        "/reports/final",
			Content:     "# Final Report\n",
			IfNoneMatch: "*",
		})
		if err != nil || docRes.Status != "committed" {
			t.Fatalf("write final: %+v %v", docRes, err)
		}
		docID := docRes.Items[0].NodeID

		tblRes, err := svc.CreateTable(runCtx, []byte(`{"path":"/reports/items","fields":[{"name":"Title","kind":"text","primary":true}]}`), "")
		if err != nil || tblRes.Status != "committed" {
			t.Fatalf("create table: %+v %v", tblRes, err)
		}
		tblID := tblRes.Items[0].NodeID
		target, _ := json.Marshal(string(tblID))
		insBody, _ := json.Marshal(map[string]any{
			"requestID": uuid.NewV7().String(),
			"rows":      []map[string]any{{"Title": "Row 1"}, {"Title": "Row 2"}},
		})
		if insRes, err := svc.Insert(runCtx, target, insBody, ""); err != nil || insRes.Status != "committed" {
			t.Fatalf("insert rows: %+v %v", insRes, err)
		}

		dirView, err := svc.Read(runCtx, model.WorkspaceTarget{Path: "/reports"})
		if err != nil {
			t.Fatalf("read /reports: %v", err)
		}
		moveDirRes, err := svc.Move(runCtx, model.WorkspaceMove{
			RequestID:   uuid.NewV7().String(),
			Path:        "/reports",
			IfMatch:     dirView.ETag,
			Destination: "/moved",
		})
		if err != nil || moveDirRes.Status != "committed" {
			t.Fatalf("move /reports -> /moved: %+v %v", moveDirRes, err)
		}

		outputs := collector.Outputs()
		if len(outputs) != 2 {
			t.Fatalf("after dir move, outputs len = %d, want 2 (no directories, no untouched files): %+v", len(outputs), outputs)
		}
		if outputs[0].NodeID != docID || outputs[0].Path != "/moved/final" || outputs[0].Kind != "document" {
			t.Fatalf("unexpected doc output after dir move: %+v", outputs[0])
		}
		if outputs[1].NodeID != tblID || outputs[1].Path != "/moved/items" || outputs[1].Kind != "table" || outputs[1].Inserted != 2 {
			t.Fatalf("unexpected table output after dir move: %+v", outputs[1])
		}

		movedView, err := svc.Read(runCtx, model.WorkspaceTarget{Path: "/moved"})
		if err != nil {
			t.Fatalf("read /moved: %v", err)
		}
		preview, _, err := svc.DeleteSubtree(runCtx, model.WorkspaceSubtreeDelete{
			NodeID:       movedView.Node.ID,
			ExpectedPath: "/moved",
			Preview:      true,
		}, "")
		if err != nil || preview == nil || preview.ETag == "" {
			t.Fatalf("preview deleteSubtree: %+v %v", preview, err)
		}
		_, delRes, err := svc.DeleteSubtree(runCtx, model.WorkspaceSubtreeDelete{
			NodeID:       movedView.Node.ID,
			ExpectedPath: "/moved",
			IfMatch:      preview.ETag,
		}, uuid.NewV7().String())
		if err != nil || delRes.Status != "committed" {
			t.Fatalf("deleteSubtree /moved: %+v %v", delRes, err)
		}

		if got := collector.Outputs(); len(got) != 0 {
			t.Fatalf("after recursive delete, expected empty outputs, got: %+v", got)
		}
		if got := collector.InsertedRows(); got != 2 {
			t.Fatalf("historical InsertedRows should be preserved after recursive delete: got %d, want 2", got)
		}
	})
}

func TestRunCollectorRecencyOrderAndTableSchemaViewDeleteMutations(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		svc := New(store, nil)
		if err := svc.Initialize(ctx); err != nil {
			t.Fatal(err)
		}

		tblRes, err := svc.CreateTable(ctx, []byte(`{"path":"/existing/ledger","fields":[{"name":"Title","kind":"text","primary":true}]}`), "")
		if err != nil || tblRes.Status != "committed" {
			t.Fatalf("seed table: %+v %v", tblRes, err)
		}
		tblID := tblRes.Items[0].NodeID
		target, _ := json.Marshal(string(tblID))
		insBody, _ := json.Marshal(map[string]any{
			"requestID": uuid.NewV7().String(),
			"rows":      []map[string]any{{"Title": "Keep"}, {"Title": "RemoveMe"}},
		})
		insRes, err := svc.Insert(ctx, target, insBody, "")
		if err != nil || insRes.Status != "committed" {
			t.Fatalf("seed rows: %+v %v", insRes, err)
		}
		rowToDelete := insRes.Items[1].RowID
		rowToDeleteETag := insRes.Items[1].ETag

		cOrder := model.NewRunCollector()
		orderCtx := model.WithRunCollector(ctx, cOrder)
		resA, err := svc.WriteFile(orderCtx, model.WorkspaceFileWrite{RequestID: uuid.NewV7().String(), Path: "/docs/A", Content: "A v1", IfNoneMatch: "*"})
		if err != nil || resA.Status != "committed" {
			t.Fatalf("write A: %+v %v", resA, err)
		}
		resB, err := svc.WriteFile(orderCtx, model.WorkspaceFileWrite{RequestID: uuid.NewV7().String(), Path: "/docs/B", Content: "B v1", IfNoneMatch: "*"})
		if err != nil || resB.Status != "committed" {
			t.Fatalf("write B: %+v %v", resB, err)
		}
		if editA, err := svc.EditDocument(orderCtx, model.WorkspaceDocumentEdit{
			RequestID: uuid.NewV7().String(),
			Path:      "/docs/A",
			Edits:     []model.WorkspaceTextEdit{{OldText: "A v1", NewText: "A v2"}},
		}); err != nil || editA.Status != "committed" {
			t.Fatalf("edit A: %+v %v", editA, err)
		}
		orderOuts := cOrder.Outputs()
		if len(orderOuts) != 2 || orderOuts[0].Path != "/docs/B" || orderOuts[1].Path != "/docs/A" {
			t.Fatalf("recency order = %+v, want [/docs/B, /docs/A]", orderOuts)
		}

		cSchema := model.NewRunCollector()
		schemaCtx := model.WithRunCollector(ctx, cSchema)
		schemaBody, _ := json.Marshal(map[string]any{
			"requestID":        uuid.NewV7().String(),
			"ifDefinitionETag": tblRes.Items[0].DefinitionETag,
			"ops": []map[string]any{
				{"op": "add", "field": map[string]any{"name": "Notes", "kind": "text"}},
			},
		})
		if _, editRes, err := svc.EditFields(schemaCtx, target, schemaBody, ""); err != nil || editRes == nil || editRes.Status != "committed" {
			t.Fatalf("add column: %+v %v", editRes, err)
		}
		schemaOuts := cSchema.Outputs()
		if len(schemaOuts) != 1 || schemaOuts[0].NodeID != tblID || schemaOuts[0].Kind != "table" || schemaOuts[0].Path != "/existing/ledger" || schemaOuts[0].Inserted != 0 {
			t.Fatalf("schema edit outputs = %+v, want single table with inserted=0", schemaOuts)
		}
		if cSchema.InsertedRows() != 0 {
			t.Fatalf("schema edit InsertedRows = %d, want 0", cSchema.InsertedRows())
		}

		cView := model.NewRunCollector()
		viewCtx := model.WithRunCollector(ctx, cView)
		viewBody, _ := json.Marshal(map[string]any{
			"requestID": uuid.NewV7().String(),
			"name":      "Filtered View",
		})
		if viewRes, err := svc.CreateView(viewCtx, target, viewBody, ""); err != nil || viewRes.Status != "committed" {
			t.Fatalf("create view: %+v %v", viewRes, err)
		}
		viewOuts := cView.Outputs()
		if len(viewOuts) != 1 || viewOuts[0].NodeID != tblID || viewOuts[0].Inserted != 0 {
			t.Fatalf("view edit outputs = %+v, want single table with inserted=0", viewOuts)
		}

		cDel := model.NewRunCollector()
		delCtx := model.WithRunCollector(ctx, cDel)
		delBody, _ := json.Marshal(map[string]any{
			"requestID": uuid.NewV7().String(),
			"rows":      []map[string]any{{"row": string(rowToDelete), "etag": rowToDeleteETag}},
		})
		if delRes, err := svc.Delete(delCtx, target, delBody, ""); err != nil || delRes.Status != "committed" {
			t.Fatalf("delete row: %+v %v", delRes, err)
		}
		delOuts := cDel.Outputs()
		if len(delOuts) != 1 || delOuts[0].NodeID != tblID || delOuts[0].Inserted != 0 {
			t.Fatalf("row delete outputs = %+v, want single table with inserted=0", delOuts)
		}

		cCheck := model.NewRunCollector()
		checkCtx := model.WithRunCollector(ctx, cCheck)
		checkBody, _ := json.Marshal(map[string]any{
			"requestID": uuid.NewV7().String(),
			"items":     []map[string]any{{"kind": "check", "table": string(tblID)}},
		})
		if checkRes, err := svc.ApplyBatch(checkCtx, checkBody, ""); err != nil || checkRes.Status != "committed" {
			t.Fatalf("check batch: %+v %v", checkRes, err)
		}
		if got := cCheck.Outputs(); len(got) != 0 {
			t.Fatalf("read-only check produced outputs: %+v", got)
		}
	})
}
