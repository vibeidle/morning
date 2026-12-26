package workspace

import (
	"encoding/json/v2"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	"gorm.io/gorm"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
)

func TestW1A3O1DropColumnCleansFourSideTablesAndBudget(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		chID := base.NewChannelID()
		if err := h.Write().Create(&model.Channel{ID: chID, ChannelType: "discord", Name: "TestCh"}).Error; err != nil {
			t.Fatal(err)
		}
		identityURI := uri.FormatIdentityURI(string(chID), model.IdentityKindContact, "alice")

		targetID, _ := f.table("/data/w1a3-target.data", `{"name":"Targets","fields":[{"name":"Name","kind":"text","primary":true}]}`)
		targetIns := mustStatus(t, f.batch("", insert(targetID, record{"Name": "TargetRow"})), "")
		targetRowID := targetIns.RowID
		targetETag := targetIns.ETag

		srcID, srcDef := f.table("/data/w1a3-source.data", fmt.Sprintf(`{
			"name":"Sources",
			"fields":[
				{"name":"Title","kind":"text","primary":true},
				{"name":"Notes","kind":"text"},
				{"name":"Rel","kind":"relation","config":{"table":%q}},
				{"name":"Owner","kind":"identity"},
				{"name":"Tags","kind":"multiSelect","config":{"options":[{"name":"A"},{"name":"B"}]}}
			],
			"fullText":["Title","Notes"]
		}`, targetID))
		notesFieldID := srcDef.Fields[1].ID
		relFieldID := srcDef.Fields[2].ID
		ownerFieldID := srcDef.Fields[3].ID
		tagsFieldID := srcDef.Fields[4].ID

		bigNotes := "uniquedropneedle " + strings.Repeat("n", 100<<10)
		srcIns := mustStatus(t, f.batch("", insert(srcID, record{
			"Title": "Row1",
			"Notes": bigNotes,
			"Rel":   targetRowID,
			"Owner": identityURI,
			"Tags":  []string{"A", "B"},
		})), "")
		srcRowID := srcIns.RowID

		var rowUpdates atomic.Int64
		cbName := "w1a3_drop_row_updates_" + uuid.NewV7().String()
		track := func(tx *gorm.DB) {
			if tx.Statement == nil {
				return
			}
			sql := strings.ToLower(tx.Statement.SQL.String())
			if strings.Contains(sql, "update") && strings.Contains(sql, "workspace_rows") {
				rowUpdates.Add(1)
			}
		}
		_ = h.Write().Callback().Update().After("gorm:update").Register(cbName, track)
		_ = h.Write().Callback().Raw().After("gorm:raw").Register(cbName, track)
		t.Cleanup(func() {
			_ = h.Write().Callback().Update().Remove(cbName)
			_ = h.Write().Callback().Raw().Remove(cbName)
		})

		forceEdit := func(tableID base.WorkspaceNodeID, ops ...record) record {
			req := f.edits(tableID, ops...)
			req["force"] = true
			req["ifTableMatch"] = f.definition(tableID).TableETag
			return req
		}

		rowUpdates.Store(0)
		f.fieldCommit(srcID, forceEdit(srcID, record{"op": "remove", "field": string(relFieldID)}), "")
		if got := rowUpdates.Load(); got != 0 {
			t.Fatalf("O(1) drop relation executed %d UPDATE workspace_rows, want 0", got)
		}
		if got := numberOf(t, h.Read(), "workspace_relations", "source_table_id=? AND field_id=?", srcID, relFieldID); got != 0 {
			t.Fatalf("workspace_relations still has %d rows for dropped field", got)
		}
		delTarget := f.batch("", record{"kind": "table_delete", "table": targetID, "rows": []record{{"row": targetRowID, "etag": targetETag}}})
		mustStatus(t, delTarget, "")

		rowUpdates.Store(0)
		f.fieldCommit(srcID, forceEdit(srcID, record{"op": "remove", "field": string(ownerFieldID)}), "")
		if got := rowUpdates.Load(); got != 0 {
			t.Fatalf("O(1) drop identity executed %d UPDATE workspace_rows, want 0", got)
		}
		refs, err := f.s.IdentityReferencesMany(f.ctx, []string{identityURI}, model.Page{Limit: 10})
		if err != nil {
			t.Fatalf("IdentityReferencesMany: %v", err)
		}
		if len(refs) != 0 {
			t.Fatalf("expected 0 identity backlinks after dropping identity column, got %d", len(refs))
		}
		var refCount int64
		if err := h.Read().Model(&model.Identity{}).Where("identity_uri = ?", identityURI).Pluck("ref_count", &refCount).Error; err != nil {
			t.Fatal(err)
		}
		if refCount != 0 {
			t.Fatalf("identities.ref_count = %d, want 0", refCount)
		}

		rowUpdates.Store(0)
		f.fieldCommit(srcID, forceEdit(srcID, record{"op": "remove", "field": string(tagsFieldID)}), "")
		if got := rowUpdates.Load(); got != 0 {
			t.Fatalf("O(1) drop multiSelect executed %d UPDATE workspace_rows, want 0", got)
		}
		if got := numberOf(t, h.Read(), "workspace_members", "table_id=? AND field_id=?", srcID, tagsFieldID); got != 0 {
			t.Fatalf("workspace_members still has %d rows for dropped field", got)
		}

		rowUpdates.Store(0)
		f.fieldCommit(srcID, forceEdit(srcID, record{"op": "remove", "field": string(notesFieldID)}), "")
		if got := rowUpdates.Load(); got != 0 {
			t.Fatalf("O(1) drop fullText Notes executed %d UPDATE workspace_rows, want 0", got)
		}
		searchRes, err := f.s.Search(f.ctx, model.ContentSearch{Query: "uniquedropneedle", Table: &model.WorkspaceTarget{Ref: &model.WorkspaceBinding{NodeID: srcID}}})
		if err != nil {
			t.Fatalf("search after dropping Notes: %v", err)
		}
		if len(searchRes.Items) != 0 {
			t.Fatalf("search still matched dropped Notes field: %+v", searchRes.Items)
		}
		addBigReq := f.edits(srcID, record{"op": "add", "field": record{"name": "Big", "kind": "text"}})
		f.fieldCommit(srcID, addBigReq, "")
		bigPayload := strings.Repeat("b", 220<<10)
		upd := f.batch("", update(srcID, srcRowID, record{"Big": bigPayload}))
		mustStatus(t, upd, "")
		afterCells := f.values(srcRowID)
		for _, droppedID := range []base.WorkspaceFieldID{notesFieldID, relFieldID, ownerFieldID, tagsFieldID} {
			if _, stillPresent := afterCells[droppedID]; stillPresent {
				t.Fatalf("orphan key %s still present after subsequent row update", droppedID)
			}
		}
	})
}

func TestW1A3ChunkedSetBasedConvertAndMerge10kRows(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		id, def := f.table("/data/w1a3-10k.data", `{
			"name":"TenK",
			"fields":[
				{"name":"Val","kind":"text"},
				{"name":"Status","kind":"select","config":{"options":[{"name":"OptA"},{"name":"OptB"},{"name":"OptC"}]}}
			],
			"fullText":[]
		}`)
		valFieldID := def.Fields[0].ID
		statusFieldID := def.Fields[1].ID
		optA := def.Fields[1].Config.Options[0].ID
		optB := def.Fields[1].Config.Options[1].ID
		optC := def.Fields[1].Config.Options[2].ID

		isLoad := os.Getenv("MORNING_TEST_DATABASE_LOAD") == "1"
		totalRows := 200
		chunkSize := 200
		if isLoad {
			totalRows = 10000
			chunkSize = 1000
		}
		var sampleMissing, sampleNull, sampleValid, sampleInvalid base.WorkspaceRowID
		for chunkStart := 0; chunkStart < totalRows; chunkStart += chunkSize {
			batch := make([]record, chunkSize)
			for j := range batch {
				idx := chunkStart + j
				row := record{}
				switch idx % 4 {
				case 0:
					row["Status"] = "OptA"
				case 1:
					row["Val"] = nil
					row["Status"] = nil
				case 2:
					row["Val"] = fmt.Sprintf("%d.5", idx)
					row["Status"] = "OptB"
				case 3:
					row["Val"] = "N/A"
					if idx%8 == 3 {
						row["Status"] = "OptC"
					}
				}
				batch[j] = row
			}
			res, err := f.s.Insert(f.ctx, wire(t, id), wire(t, record{"rows": batch}), uuid.NewV7().String())
			if err != nil || res.Status != "committed" {
				t.Fatalf("seed chunk %d failed: %+v %v", chunkStart, res, err)
			}
			if chunkStart == 0 {
				sampleMissing = res.Items[0].RowID
				sampleNull = res.Items[1].RowID
				sampleValid = res.Items[2].RowID
				sampleInvalid = res.Items[3].RowID
			}
		}

		var tempTableUsed atomic.Int64
		cbName := "w1a3_no_temp_table_" + uuid.NewV7().String()
		_ = h.Write().Callback().Raw().After("gorm:raw").Register(cbName, func(tx *gorm.DB) {
			if tx.Statement != nil && strings.Contains(strings.ToLower(tx.Statement.SQL.String()), "workspace_field_rewrite") {
				tempTableUsed.Add(1)
			}
		})
		t.Cleanup(func() {
			_ = h.Write().Callback().Raw().Remove(cbName)
		})

		convReq := f.edits(id, record{"op": "convert", "field": string(valFieldID), "to": record{"kind": "number"}})
		convReq["force"] = true
		convReq["ifTableMatch"] = f.definition(id).TableETag
		start := time.Now()
		f.fieldCommit(id, convReq, "")
		convDur := time.Since(start)
		t.Logf("[%s] %d-row text->number duration = %v", h.Backend(), totalRows, convDur)
		if tempTableUsed.Load() != 0 {
			t.Fatalf("text->number used legacy temp table workspace_field_rewrite (%d times)", tempTableUsed.Load())
		}
		if isLoad && !raceDetectorEnabled && convDur >= time.Second {
			t.Fatalf("%d-row text->number took %v, want < 1s", totalRows, convDur)
		}

		if _, ok := f.values(sampleMissing)[valFieldID]; ok {
			t.Fatalf("missing row unexpectedly gained Val key")
		}
		if raw, ok := f.values(sampleNull)[valFieldID]; !ok || string(raw) != "null" {
			t.Fatalf("JSON null row Val = (%q, %v), want (\"null\", true)", string(raw), ok)
		}
		if raw, ok := f.values(sampleValid)[valFieldID]; !ok || raw.Kind() != '0' {
			t.Fatalf("valid numeric row Val = (%q, %v), want JSON number 2.5", string(raw), ok)
		} else {
			var num float64
			if err := json.Unmarshal(raw, &num); err != nil || num != 2.5 {
				t.Fatalf("valid numeric row Val decoded = (%v, %v), want 2.5", num, err)
			}
		}
		if _, ok := f.values(sampleInvalid)[valFieldID]; ok {
			t.Fatalf("invalid text row Val was not cleared to missing")
		}

		mergeReq := f.edits(id, record{
			"op":    "configure",
			"field": string(statusFieldID),
			"optionOps": []record{
				{"op": "merge", "id": string(optA), "into": string(optB)},
			},
		})
		mergeReq["force"] = true
		mergeReq["ifTableMatch"] = f.definition(id).TableETag
		start = time.Now()
		f.fieldCommit(id, mergeReq, "")
		mergeDur := time.Since(start)
		t.Logf("[%s] %d-row optionOps:merge duration = %v", h.Backend(), totalRows, mergeDur)
		if tempTableUsed.Load() != 0 {
			t.Fatalf("optionOps:merge used legacy temp table workspace_field_rewrite")
		}
		if isLoad && !raceDetectorEnabled && mergeDur >= time.Second {
			t.Fatalf("%d-row optionOps:merge took %v, want < 1s", totalRows, mergeDur)
		}
		if raw, ok := f.values(sampleMissing)[statusFieldID]; !ok || string(raw) != fmt.Sprintf("%q", optB) {
			t.Fatalf("merged OptA row Status = (%q, %v), want %q", string(raw), ok, optB)
		}
		if raw, ok := f.values(sampleNull)[statusFieldID]; !ok || string(raw) != "null" {
			t.Fatalf("JSON null row Status = (%q, %v), want (\"null\", true)", string(raw), ok)
		}
		if raw, ok := f.values(sampleInvalid)[statusFieldID]; !ok || string(raw) != fmt.Sprintf("%q", optC) {
			t.Fatalf("untouched OptC row Status = (%q, %v), want %q", string(raw), ok, optC)
		}
	})
}

func TestW1A3ViewIssuesAutoRecoverB6(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		id, def := f.table("/data/w1a3-b6-view.data", `{
			"name":"Schedule",
			"fields":[
				{"name":"Title","kind":"text","primary":true},
				{"name":"Due","kind":"date"}
			]
		}`)
		dueFieldID := def.Fields[1].ID

		created, err := f.s.CreateView(f.ctx, wire(t, id), wire(t, record{
			"name":        "Roadmap",
			"layout":      "timeline",
			"dateFieldID": string(dueFieldID),
		}), uuid.NewV7().String())
		if err != nil || created.Status != "committed" {
			t.Fatalf("CreateView timeline failed: %+v %v", created, err)
		}
		viewID := created.Items[0].ViewID

		toText := f.edits(id, record{"op": "convert", "field": string(dueFieldID), "to": record{"kind": "text"}})
		toText["force"] = true
		toText["ifTableMatch"] = f.definition(id).TableETag
		f.fieldCommit(id, toText, "")
		vAfterText, err := f.s.ReadView(f.ctx, wire(t, id), viewID)
		if err != nil {
			t.Fatal(err)
		}
		if vAfterText.Status != "needsRepair" || len(vAfterText.Issues) == 0 {
			t.Fatalf("expected view needsRepair after date->text, got status=%s issues=%+v", vAfterText.Status, vAfterText.Issues)
		}

		toDate := f.edits(id, record{"op": "convert", "field": string(dueFieldID), "to": record{"kind": "date"}})
		toDate["force"] = true
		toDate["ifTableMatch"] = f.definition(id).TableETag
		f.fieldCommit(id, toDate, "")
		vAfterDate, err := f.s.ReadView(f.ctx, wire(t, id), viewID)
		if err != nil {
			t.Fatal(err)
		}
		if vAfterDate.Status != "ready" || len(vAfterDate.Issues) != 0 {
			t.Fatalf("B6 sticky view issue: expected status=ready and 0 issues after text->date, got status=%s issues=%+v", vAfterDate.Status, vAfterDate.Issues)
		}
	})
}
