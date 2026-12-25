package workspace_test

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func TestMultiViewLayoutsAndNeedsRepairDiagnostics(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := admin(t)
		svc := workspace.New(store, nil)
		if err := svc.Initialize(ctx); err != nil {
			t.Fatal(err)
		}

		createReq := jsontext.Value(`{
			"path": "/tasks.data",
			"name": "Tasks",
			"fields": [
				{"name": "Title", "kind": "text", "primary": true},
				{"name": "Status", "kind": "select", "config": {"options": [
					{"name": "Open", "color": "blue"},
					{"name": "Done", "color": "green"}
				]}},
				{"name": "AltStatus", "kind": "select", "config": {"options": [
					{"name": "Todo", "color": "blue"}
				]}},
				{"name": "Tags", "kind": "multiSelect", "config": {"options": [
					{"name": "Urgent", "color": "red"}
				]}},
				{"name": "Due", "kind": "date"},
				{"name": "Created", "kind": "createdAt"}
			]
		}`)
		res, err := svc.CreateTable(ctx, createReq, "")
		if err != nil {
			t.Fatalf("CreateTable: %v", err)
		}
		tableID := res.Items[0].NodeID
		target, _ := json.Marshal(tableID)

		read, err := svc.ReadTable(ctx, target)
		if err != nil {
			t.Fatal(err)
		}
		fieldID := func(name string) base.WorkspaceFieldID {
			for _, f := range read.Fields {
				if f.Name == name {
					return f.ID
				}
			}
			t.Fatalf("missing field %s", name)
			return ""
		}
		statusID := fieldID("Status")
		altStatusID := fieldID("AltStatus")
		tagsID := fieldID("Tags")
		dueID := fieldID("Due")
		createdID := fieldID("Created")

		if r, err := svc.CreateView(ctx, target, jsontext.Value(`{"name":"BadBoardMissing","layout":"board"}`), ""); err == nil && r.Status != "failed" {
			t.Fatalf("expected board without groupByFieldID to fail, got %+v", r)
		}
		if r, err := svc.CreateView(ctx, target, jsontext.Value(`{"name":"BadBoardMulti","layout":"board","groupByFieldID":"`+string(tagsID)+`"}`), ""); err == nil && r.Status != "failed" {
			t.Fatalf("expected board with multiSelect groupByFieldID to fail, got %+v", r)
		}
		if r, err := svc.CreateView(ctx, target, jsontext.Value(`{"name":"BadBoardText","layout":"board","groupByFieldID":"Title"}`), ""); err == nil && r.Status != "failed" {
			t.Fatalf("expected board with text groupByFieldID to fail, got %+v", r)
		}

		boardRes, err := svc.CreateView(ctx, target, jsontext.Value(`{"name":"Board","layout":"board","groupByFieldID":"Status"}`), "")
		if err != nil {
			t.Fatalf("CreateView board: %v", err)
		}
		boardID := boardRes.Items[0].ViewID
		boardView, err := svc.ReadView(ctx, target, boardID)
		if err != nil {
			t.Fatal(err)
		}
		if boardView.View.Layout != "board" || boardView.View.GroupByFieldID != statusID || boardView.Status != "ready" {
			t.Fatalf("unexpected board view: %+v", boardView)
		}

		if r, err := svc.CreateView(ctx, target, jsontext.Value(`{"name":"BadTimeline","layout":"timeline","dateFieldID":"Title"}`), ""); err == nil && r.Status != "failed" {
			t.Fatalf("expected timeline with text dateFieldID to fail, got %+v", r)
		}
		tlNoDateRes, err := svc.CreateView(ctx, target, jsontext.Value(`{"name":"TimelineDefault","layout":"timeline"}`), "")
		if err != nil {
			t.Fatalf("CreateView timeline without dateFieldID: %v", err)
		}
		tlNoDate, err := svc.ReadView(ctx, target, tlNoDateRes.Items[0].ViewID)
		if err != nil || tlNoDate.View.Layout != "timeline" || tlNoDate.View.DateFieldID != "" || tlNoDate.Status != "ready" {
			t.Fatalf("unexpected default timeline view: %+v, err=%v", tlNoDate, err)
		}
		tlAuditRes, err := svc.CreateView(ctx, target, jsontext.Value(`{"name":"TimelineCreated","layout":"timeline","dateFieldID":"`+string(createdID)+`"}`), "")
		if err != nil {
			t.Fatalf("CreateView timeline with createdAt: %v", err)
		}
		tlAudit, err := svc.ReadView(ctx, target, tlAuditRes.Items[0].ViewID)
		if err != nil || tlAudit.View.DateFieldID != createdID {
			t.Fatalf("unexpected createdAt timeline view: %+v, err=%v", tlAudit, err)
		}
		tlDueRes, err := svc.CreateView(ctx, target, jsontext.Value(`{"name":"TimelineDue","layout":"timeline","dateFieldID":"Due"}`), "")
		if err != nil {
			t.Fatalf("CreateView timeline with Due: %v", err)
		}
		tlDueID := tlDueRes.Items[0].ViewID

		read, _ = svc.ReadTable(ctx, target)
		convertStatusReq, _ := json.Marshal(map[string]any{
			"ifDefinitionETag": read.DefinitionETag,
			"ifTableMatch":     read.TableETag,
			"force":            true,
			"ops": []any{
				map[string]any{
					"op":    "convert",
					"field": string(statusID),
					"to":    map[string]any{"kind": "text"},
				},
			},
		})
		if _, _, err := svc.EditFields(ctx, target, convertStatusReq, ""); err != nil {
			t.Fatalf("convert Status to text: %v", err)
		}
		boardView, err = svc.ReadView(ctx, target, boardID)
		if err != nil {
			t.Fatal(err)
		}
		if boardView.Status != "needsRepair" || len(boardView.Issues) == 0 ||
			boardView.Issues[0].Code != "view_needs_repair" || boardView.Issues[0].FieldPath != "/groupByFieldID" || boardView.Issues[0].FieldID != statusID {
			t.Fatalf("expected view_needs_repair on /groupByFieldID, got: %+v", boardView)
		}

		repairBoardReq, _ := json.Marshal(map[string]any{
			"ifViewETag":     boardView.ViewETag,
			"groupByFieldID": string(altStatusID),
		})
		if _, err := svc.UpdateView(ctx, target, boardID, repairBoardReq, ""); err != nil {
			t.Fatalf("repair board view: %v", err)
		}
		boardView, err = svc.ReadView(ctx, target, boardID)
		if err != nil || boardView.Status != "ready" || len(boardView.Issues) != 0 || boardView.View.GroupByFieldID != altStatusID {
			t.Fatalf("expected repaired ready board view, got: %+v, err=%v", boardView, err)
		}

		read, _ = svc.ReadTable(ctx, target)
		if _, err := svc.Insert(ctx, target, jsontext.Value(`{"rows":[{"Title":"T1","Due":"2026-12-10"}]}`), ""); err != nil {
			t.Fatal(err)
		}
		read, _ = svc.ReadTable(ctx, target)
		removeDueReq, _ := json.Marshal(map[string]any{
			"ifDefinitionETag": read.DefinitionETag,
			"ifTableMatch":     read.TableETag,
			"force":            true,
			"ops": []any{
				map[string]any{"op": "remove", "field": string(dueID)},
			},
		})
		if _, _, err := svc.EditFields(ctx, target, removeDueReq, ""); err != nil {
			t.Fatalf("remove Due field: %v", err)
		}
		tlDue, err := svc.ReadView(ctx, target, tlDueID)
		if err != nil {
			t.Fatal(err)
		}
		if tlDue.Status != "needsRepair" || len(tlDue.Issues) == 0 ||
			tlDue.Issues[0].Code != "view_needs_repair" || tlDue.Issues[0].FieldPath != "/dateFieldID" || tlDue.Issues[0].FieldID != dueID {
			t.Fatalf("expected view_needs_repair on /dateFieldID, got: %+v", tlDue)
		}

		readRow := func(id base.WorkspaceRowID) (model.WorkspaceRow, map[base.WorkspaceFieldID]jsontext.Value) {
			t.Helper()
			var row model.WorkspaceRow
			err := store.WorkspaceRead(ctx, func(tx *db.WorkspaceTx) error {
				var rows []model.WorkspaceRow
				var e error
				if id != "" {
					rows, e = tx.WorkspaceRowsByID(tableID, []base.WorkspaceRowID{id})
				} else {
					rows, e = tx.QueryWorkspaceRows("r.table_id = ?", []any{tableID}, "r.updated_at DESC, r.id ASC", 10)
				}
				if e != nil {
					return e
				}
				if len(rows) != 1 {
					t.Fatalf("expected 1 row, got %d", len(rows))
				}
				row = rows[0]
				return nil
			})
			if err != nil {
				t.Fatalf("WorkspaceRead row: %v", err)
			}
			vals, err := row.Values.Decode[map[base.WorkspaceFieldID]jsontext.Value]()
			if err != nil {
				t.Fatalf("decode row values: %v", err)
			}
			return row, vals
		}

		firstRow, _ := readRow("")

		repairTLReq, _ := json.Marshal(map[string]any{
			"ifViewETag":  tlDue.ViewETag,
			"dateFieldID": nil,
		})
		if _, err := svc.UpdateView(ctx, target, tlDueID, repairTLReq, ""); err != nil {
			t.Fatalf("repair timeline view: %v", err)
		}
		tlDue, err = svc.ReadView(ctx, target, tlDueID)
		if err != nil || tlDue.Status != "ready" || tlDue.View.DateFieldID != "" || len(tlDue.Issues) != 0 {
			t.Fatalf("expected repaired ready timeline view, got: %+v, err=%v", tlDue, err)
		}

		read, _ = svc.ReadTable(ctx, target)
		altID := fieldID("AltStatus")
		rowID := firstRow.ID
		setReq, _ := json.Marshal(map[string]any{
			"updates": []any{map[string]any{
				"row": string(rowID),
				"set": map[string]any{string(altID): "Todo"},
			}},
		})
		if _, err := svc.Update(ctx, target, setReq, ""); err != nil {
			t.Fatalf("update: %v", err)
		}
		unsetReq, _ := json.Marshal(map[string]any{
			"updates": []any{map[string]any{
				"row":   string(rowID),
				"unset": []string{string(altID)},
			}},
		})
		if _, err := svc.Update(ctx, target, unsetReq, ""); err != nil {
			t.Fatalf("unset: %v", err)
		}
		_, valsAfter := readRow(rowID)
		if _, exists := valsAfter[altID]; exists {
			t.Fatalf("expected AltStatus cell to be cleared")
		}
	})
}

func TestInPlaceLayoutSwitchAutoClearsForbiddenFields(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := admin(t)
		svc := workspace.New(store, nil)
		if err := svc.Initialize(ctx); err != nil {
			t.Fatal(err)
		}

		createReq := jsontext.Value(`{
			"path": "/roadmap.data",
			"name": "Roadmap",
			"fields": [
				{"name": "Title", "kind": "text", "primary": true},
				{"name": "Status", "kind": "select", "config": {"options": [{"name": "Todo", "color": "blue"}]}},
				{"name": "Start", "kind": "date"},
				{"name": "End", "kind": "date"},
				{"name": "Cover", "kind": "attachment"}
			]
		}`)
		res, err := svc.CreateTable(ctx, createReq, "")
		if err != nil {
			t.Fatalf("CreateTable: %v", err)
		}
		tableID := res.Items[0].NodeID
		target, _ := json.Marshal(tableID)
		read, err := svc.ReadTable(ctx, target)
		if err != nil {
			t.Fatal(err)
		}
		fieldID := func(name string) base.WorkspaceFieldID {
			for _, f := range read.Fields {
				if f.Name == name {
					return f.ID
				}
			}
			t.Fatalf("missing field %s", name)
			return ""
		}
		statusID := fieldID("Status")
		startID := fieldID("Start")
		endID := fieldID("End")
		coverID := fieldID("Cover")

		boardRes, err := svc.CreateView(ctx, target, jsontext.Value(`{
			"name": "Flexible",
			"layout": "board",
			"groupByFieldID": "`+string(statusID)+`",
			"coverFieldID": "`+string(coverID)+`"
		}`), "")
		if err != nil {
			t.Fatalf("CreateView board: %v", err)
		}
		vid := boardRes.Items[0].ViewID
		v0, err := svc.ReadView(ctx, target, vid)
		if err != nil {
			t.Fatal(err)
		}

		patchToTable, _ := json.Marshal(map[string]any{
			"ifViewETag": v0.ViewETag,
			"layout":     "table",
		})
		if _, err := svc.UpdateView(ctx, target, vid, patchToTable, ""); err != nil {
			t.Fatalf("board -> table failed: %v", err)
		}
		v1, err := svc.ReadView(ctx, target, vid)
		if err != nil {
			t.Fatal(err)
		}
		if v1.View.Layout != "table" || v1.View.GroupByFieldID != "" || v1.View.CoverFieldID != "" {
			t.Fatalf("expected clean table layout after switch, got %+v", v1.View)
		}
		if v1.QueryRev == v0.QueryRev {
			t.Fatalf("expected QueryRev bump on layout switch, stayed %q", v1.QueryRev)
		}

		patchToGantt, _ := json.Marshal(map[string]any{
			"ifViewETag":     v1.ViewETag,
			"layout":         "gantt",
			"dateFieldID":    string(startID),
			"endDateFieldID": string(endID),
			"groupByFieldID": string(statusID),
			"ganttScale":     "week",
			"ganttRowMode":   "all_rows",
		})
		if _, err := svc.UpdateView(ctx, target, vid, patchToGantt, ""); err != nil {
			t.Fatalf("table -> gantt failed: %v", err)
		}
		v2, err := svc.ReadView(ctx, target, vid)
		if err != nil {
			t.Fatal(err)
		}
		if v2.View.Layout != "gantt" || v2.View.DateFieldID != startID || v2.View.EndDateFieldID != endID || v2.View.GroupByFieldID != statusID || v2.View.GanttScale != "week" || v2.View.GanttRowMode != "all_rows" {
			t.Fatalf("unexpected gantt view: %+v", v2.View)
		}

		patchToCal, _ := json.Marshal(map[string]any{
			"ifViewETag":   v2.ViewETag,
			"layout":       "calendar",
			"calendarMode": "week",
		})
		if _, err := svc.UpdateView(ctx, target, vid, patchToCal, ""); err != nil {
			t.Fatalf("gantt -> calendar failed: %v", err)
		}
		v3, err := svc.ReadView(ctx, target, vid)
		if err != nil {
			t.Fatal(err)
		}
		if v3.View.Layout != "calendar" || v3.View.DateFieldID != startID || v3.View.EndDateFieldID != endID || v3.View.CalendarMode != "week" || v3.View.GroupByFieldID != "" || v3.View.GanttScale != "" || v3.View.GanttRowMode != "" {
			t.Fatalf("unexpected calendar view after gantt switch: %+v", v3.View)
		}

		patchCalToTable, _ := json.Marshal(map[string]any{
			"ifViewETag": v3.ViewETag,
			"layout":     "table",
		})
		if _, err := svc.UpdateView(ctx, target, vid, patchCalToTable, ""); err != nil {
			t.Fatalf("calendar -> table failed: %v", err)
		}
		v4, err := svc.ReadView(ctx, target, vid)
		if err != nil {
			t.Fatal(err)
		}
		if v4.View.Layout != "table" || v4.View.DateFieldID != "" || v4.View.EndDateFieldID != "" || v4.View.CalendarMode != "" {
			t.Fatalf("unexpected table view after calendar switch: %+v", v4.View)
		}

		badPatch, _ := json.Marshal(map[string]any{
			"ifViewETag":     v4.ViewETag,
			"layout":         "table",
			"groupByFieldID": string(statusID),
		})
		if r, err := svc.UpdateView(ctx, target, vid, badPatch, ""); err == nil && r.Status != "failed" {
			t.Fatalf("expected explicit forbidden field to fail, got %+v", r)
		}

		err = store.WorkspaceWrite(ctx, func(tx *db.WorkspaceTx) error {
			stored, err := tx.TableView(tableID, vid)
			if err != nil {
				return err
			}
			raw, err := sqltype.ParseJSON([]byte(`{"layout":"table","fieldOrder":[],"hidden":[],"widths":{},"sort":[],"summaryOps":{"` + string(statusID) + `":"count"}}`))
			if err != nil {
				return err
			}
			stored.LayoutState = raw
			return tx.SaveTableView(stored, false)
		})
		if err != nil {
			t.Fatalf("inject legacy summaryOps JSON: %v", err)
		}
		if _, err := svc.ReadView(ctx, target, vid); err != nil {
			t.Fatalf("ReadView with legacy summaryOps JSON failed: %v", err)
		}
	})
}

func TestViewDiagnosticsReportsForbiddenFieldsAndLayoutEnums(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := admin(t)
		svc := workspace.New(store, nil)
		if err := svc.Initialize(ctx); err != nil {
			t.Fatal(err)
		}

		res, err := svc.CreateTable(ctx, jsontext.Value(`{
			"path": "/corrupt-view-diag.data",
			"name": "CorruptViewDiag",
			"fields": [
				{"name": "Title", "kind": "text", "primary": true},
				{"name": "Status", "kind": "select", "config": {"options": [{"name": "Open"}]}},
				{"name": "Start", "kind": "date"},
				{"name": "End", "kind": "date"},
				{"name": "Cover", "kind": "attachment"}
			]
		}`), "")
		if err != nil {
			t.Fatal(err)
		}
		tableID := res.Items[0].NodeID
		target, _ := json.Marshal(tableID)
		tbl, err := svc.ReadTable(ctx, target)
		if err != nil {
			t.Fatal(err)
		}
		fieldID := func(name string) base.WorkspaceFieldID {
			for _, f := range tbl.Fields {
				if f.Name == name {
					return f.ID
				}
			}
			t.Fatalf("missing field %s", name)
			return ""
		}
		statusID := fieldID("Status")
		startID := fieldID("Start")
		endID := fieldID("End")
		coverID := fieldID("Cover")
		vid := tbl.DefaultView.View.ID

		corruptLayout, err := sqltype.EncodeJSON(model.TableViewLayout{
			Layout:         "table",
			FieldOrder:     tbl.DefaultView.View.FieldOrder,
			Hidden:         []base.WorkspaceFieldID{},
			Widths:         map[base.WorkspaceFieldID]int{},
			Sort:           []model.TableSort{},
			GroupByFieldID: statusID,
			DateFieldID:    startID,
			EndDateFieldID: endID,
			CoverFieldID:   coverID,
			CalendarMode:   "week",
			GanttScale:     "month",
			GanttRowMode:   "visible_horizon",
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.WorkspaceWrite(ctx, func(tx *db.WorkspaceTx) error {
			stored, err := tx.TableView(tableID, vid)
			if err != nil {
				return err
			}
			stored.LayoutState = corruptLayout
			return tx.SaveTableView(stored, false)
		}); err != nil {
			t.Fatal(err)
		}

		corruptRead, err := svc.ReadView(ctx, target, vid)
		if err != nil {
			t.Fatal(err)
		}
		if corruptRead.Status != "needsRepair" {
			t.Fatalf("expected needsRepair for table view with forbidden fields, got status=%q issues=%+v", corruptRead.Status, corruptRead.Issues)
		}
		issuePaths := map[jsontext.Pointer]bool{}
		for _, iss := range corruptRead.Issues {
			issuePaths[iss.FieldPath] = true
		}
		for _, expectedPath := range []jsontext.Pointer{
			"/groupByFieldID",
			"/dateFieldID",
			"/endDateFieldID",
			"/coverFieldID",
			"/calendarMode",
			"/ganttScale",
			"/ganttRowMode",
		} {
			if !issuePaths[expectedPath] {
				t.Fatalf("expected diagnostic issue for %s, got issues=%+v", expectedPath, corruptRead.Issues)
			}
		}

		repairPatch, _ := json.Marshal(map[string]any{
			"ifViewETag":     corruptRead.ViewETag,
			"groupByFieldID": nil,
			"dateFieldID":    nil,
			"endDateFieldID": nil,
			"coverFieldID":   nil,
			"calendarMode":   "",
			"ganttScale":     "",
			"ganttRowMode":   "",
		})
		if _, err := svc.UpdateView(ctx, target, vid, repairPatch, ""); err != nil {
			t.Fatalf("repair corrupt table view failed: %v", err)
		}
		repaired, err := svc.ReadView(ctx, target, vid)
		if err != nil {
			t.Fatal(err)
		}
		if repaired.Status != "ready" || len(repaired.Issues) != 0 {
			t.Fatalf("expected repaired view ready with 0 issues, got status=%q issues=%+v", repaired.Status, repaired.Issues)
		}

		corruptCalLayout, err := sqltype.EncodeJSON(model.TableViewLayout{
			Layout:       "calendar",
			FieldOrder:   tbl.DefaultView.View.FieldOrder,
			Hidden:       []base.WorkspaceFieldID{},
			Widths:       map[base.WorkspaceFieldID]int{},
			Sort:         []model.TableSort{},
			DateFieldID:  startID,
			CalendarMode: "decade",
			CoverFieldID: coverID,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.WorkspaceWrite(ctx, func(tx *db.WorkspaceTx) error {
			stored, err := tx.TableView(tableID, vid)
			if err != nil {
				return err
			}
			stored.LayoutState = corruptCalLayout
			return tx.SaveTableView(stored, false)
		}); err != nil {
			t.Fatal(err)
		}
		corruptCalRead, err := svc.ReadView(ctx, target, vid)
		if err != nil {
			t.Fatal(err)
		}
		if corruptCalRead.Status != "needsRepair" {
			t.Fatalf("expected needsRepair for calendar view with invalid enum + forbidden coverFieldID, got %+v", corruptCalRead)
		}
		calPaths := map[jsontext.Pointer]bool{}
		for _, iss := range corruptCalRead.Issues {
			calPaths[iss.FieldPath] = true
		}
		if !calPaths["/calendarMode"] || !calPaths["/coverFieldID"] {
			t.Fatalf("expected /calendarMode and /coverFieldID issues, got %+v", corruptCalRead.Issues)
		}
	})
}
