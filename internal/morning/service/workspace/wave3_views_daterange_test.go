package workspace_test

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	"github.com/vibeidle/morning/pkg/database"
)

func TestWave3ViewTypeRegistryAndRevSeparation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := admin(t)
		svc := workspace.New(store, nil)
		if err := svc.Initialize(ctx); err != nil {
			t.Fatal(err)
		}

		var hasPluginReserved bool
		for _, want := range []string{"table", "board", "timeline", "calendar", "gantt", "plugin"} {
			spec, ok := workspace.LookupViewType(want)
			if !ok {
				t.Fatalf("missing view type %q in registry", want)
			}
			if spec.Name == "plugin" && spec.ReservedForPlugin && spec.Enabled {
				hasPluginReserved = true
			}
		}
		if !hasPluginReserved {
			t.Fatalf("expected reserved plugin slot in registry")
		}

		createReq := jsontext.Value(`{
			"path": "/roadmap.data",
			"name": "Roadmap",
			"fields": [
				{"name": "Title", "kind": "text", "primary": true},
				{"name": "Stage", "kind": "select", "config": {"options": [
					{"name": "Plan", "color": "gray"},
					{"name": "Build", "color": "blue"}
				]}},
				{"name": "Tags", "kind": "multiSelect", "config": {"options": [{"name": "P0", "color": "red"}]}},
				{"name": "Start", "kind": "date"},
				{"name": "End", "kind": "date"},
				{"name": "BackupDate", "kind": "date"},
				{"name": "Cover", "kind": "attachment"},
				{"name": "Created", "kind": "createdAt"}
			]
		}`)
		res, err := svc.CreateTable(ctx, createReq, "")
		if err != nil {
			t.Fatalf("CreateTable: %v", err)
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
		stageID := fieldID("Stage")
		tagsID := fieldID("Tags")
		startID := fieldID("Start")
		endID := fieldID("End")
		backupDateID := fieldID("BackupDate")
		coverID := fieldID("Cover")

		if r, err := svc.CreateView(ctx, target, jsontext.Value(`{"name":"PluginBad","layout":"plugin"}`), ""); err == nil && r.Status != "failed" {
			t.Fatalf("expected plugin layout to be rejected until Wave 4, got %+v", r)
		}
		if r, err := svc.CreateView(ctx, target, jsontext.Value(`{"name":"CalMissingDate","layout":"calendar"}`), ""); err == nil && r.Status != "failed" {
			t.Fatalf("expected calendar without dateFieldID to fail, got %+v", r)
		}
		if r, err := svc.CreateView(ctx, target, jsontext.Value(`{"name":"CalBadGroup","layout":"calendar","dateFieldID":"Start","groupByFieldID":"Stage"}`), ""); err == nil && r.Status != "failed" {
			t.Fatalf("expected calendar with groupByFieldID to fail, got %+v", r)
		}
		if r, err := svc.CreateView(ctx, target, jsontext.Value(`{"name":"GanttMissingDate","layout":"gantt"}`), ""); err == nil && r.Status != "failed" {
			t.Fatalf("expected gantt without dateFieldID to fail, got %+v", r)
		}
		if r, err := svc.CreateView(ctx, target, jsontext.Value(`{"name":"GanttBadMultiGroup","layout":"gantt","dateFieldID":"Start","groupByFieldID":"`+string(tagsID)+`"}`), ""); err == nil && r.Status != "failed" {
			t.Fatalf("expected gantt with multiSelect groupByFieldID to fail, got %+v", r)
		}
		if r, err := svc.CreateView(ctx, target, jsontext.Value(`{"name":"BoardBadCover","layout":"board","groupByFieldID":"Stage","coverFieldID":"Title"}`), ""); err == nil && r.Status != "failed" {
			t.Fatalf("expected board with non-attachment coverFieldID to fail, got %+v", r)
		}

		boardRes, err := svc.CreateView(ctx, target, jsontext.Value(`{"name":"Board","layout":"board","groupByFieldID":"Stage","coverFieldID":"Cover"}`), "")
		if err != nil {
			t.Fatalf("CreateView board: %v", err)
		}
		boardID := boardRes.Items[0].ViewID
		boardView, err := svc.ReadView(ctx, target, boardID)
		if err != nil {
			t.Fatal(err)
		}
		if boardView.View.CoverFieldID != coverID {
			t.Fatalf("expected board coverFieldID=%s, got %+v", coverID, boardView.View)
		}

		clearCoverReq, _ := json.Marshal(map[string]any{"ifViewETag": boardView.ViewETag, "coverFieldID": nil})
		if _, err := svc.UpdateView(ctx, target, boardID, clearCoverReq, ""); err != nil {
			t.Fatalf("clear coverFieldID: %v", err)
		}
		boardView2, err := svc.ReadView(ctx, target, boardID)
		if err != nil {
			t.Fatal(err)
		}
		if boardView2.View.CoverFieldID != "" || boardView2.ViewETag == boardView.ViewETag || boardView2.QueryRev != boardView.QueryRev {
			t.Fatalf("coverFieldID must only bump uiRev, not queryRev: before=%+v after=%+v", boardView, boardView2)
		}

		setCoverReq, _ := json.Marshal(map[string]any{"ifViewETag": boardView2.ViewETag, "coverFieldID": string(coverID)})
		if _, err := svc.UpdateView(ctx, target, boardID, setCoverReq, ""); err != nil {
			t.Fatalf("re-set coverFieldID: %v", err)
		}

		calRes, err := svc.CreateView(ctx, target, jsontext.Value(`{"name":"Calendar","layout":"calendar","dateFieldID":"Start","endDateFieldID":"End","calendarMode":"month"}`), "")
		if err != nil {
			t.Fatalf("CreateView calendar: %v", err)
		}
		calID := calRes.Items[0].ViewID
		calView, err := svc.ReadView(ctx, target, calID)
		if err != nil {
			t.Fatal(err)
		}
		if calView.View.Layout != "calendar" || calView.View.DateFieldID != startID || calView.View.EndDateFieldID != endID || calView.View.CalendarMode != "month" {
			t.Fatalf("unexpected calendar view: %+v", calView)
		}

		calModeReq, _ := json.Marshal(map[string]any{"ifViewETag": calView.ViewETag, "calendarMode": "week"})
		if _, err := svc.UpdateView(ctx, target, calID, calModeReq, ""); err != nil {
			t.Fatalf("update calendarMode: %v", err)
		}
		calView2, err := svc.ReadView(ctx, target, calID)
		if err != nil {
			t.Fatal(err)
		}
		if calView2.View.CalendarMode != "week" || calView2.ViewETag == calView.ViewETag || calView2.QueryRev != calView.QueryRev {
			t.Fatalf("calendarMode must only bump uiRev, not queryRev: before=%+v after=%+v", calView, calView2)
		}

		calClearEndReq, _ := json.Marshal(map[string]any{"ifViewETag": calView2.ViewETag, "endDateFieldID": nil})
		if _, err := svc.UpdateView(ctx, target, calID, calClearEndReq, ""); err != nil {
			t.Fatalf("clear endDateFieldID: %v", err)
		}
		calView3, err := svc.ReadView(ctx, target, calID)
		if err != nil {
			t.Fatal(err)
		}
		if calView3.View.EndDateFieldID != "" || calView3.QueryRev == calView2.QueryRev {
			t.Fatalf("endDateFieldID change must bump queryRev: before=%+v after=%+v", calView2, calView3)
		}

		ganttRes, err := svc.CreateView(ctx, target, jsontext.Value(`{"name":"Gantt","layout":"gantt","dateFieldID":"Start","endDateFieldID":"End","groupByFieldID":"Stage","ganttScale":"week","ganttRowMode":"all_rows"}`), "")
		if err != nil {
			t.Fatalf("CreateView gantt: %v", err)
		}
		ganttID := ganttRes.Items[0].ViewID
		ganttView, err := svc.ReadView(ctx, target, ganttID)
		if err != nil {
			t.Fatal(err)
		}
		if ganttView.View.Layout != "gantt" || ganttView.View.DateFieldID != startID || ganttView.View.EndDateFieldID != endID || ganttView.View.GroupByFieldID != stageID || ganttView.View.GanttScale != "week" || ganttView.View.GanttRowMode != "all_rows" {
			t.Fatalf("unexpected gantt view: %+v", ganttView)
		}

		ganttUIReq, _ := json.Marshal(map[string]any{"ifViewETag": ganttView.ViewETag, "ganttScale": "quarter", "ganttRowMode": "visible_horizon"})
		if _, err := svc.UpdateView(ctx, target, ganttID, ganttUIReq, ""); err != nil {
			t.Fatalf("update gantt UI prefs: %v", err)
		}
		ganttView2, err := svc.ReadView(ctx, target, ganttID)
		if err != nil {
			t.Fatal(err)
		}
		if ganttView2.View.GanttScale != "quarter" || ganttView2.View.GanttRowMode != "visible_horizon" || ganttView2.ViewETag == ganttView.ViewETag || ganttView2.QueryRev != ganttView.QueryRev {
			t.Fatalf("ganttScale/ganttRowMode must only bump uiRev, not queryRev: before=%+v after=%+v", ganttView, ganttView2)
		}

		ganttUngroupReq, _ := json.Marshal(map[string]any{"ifViewETag": ganttView2.ViewETag, "groupByFieldID": nil})
		if _, err := svc.UpdateView(ctx, target, ganttID, ganttUngroupReq, ""); err != nil {
			t.Fatalf("clear gantt groupByFieldID: %v", err)
		}
		ganttView3, err := svc.ReadView(ctx, target, ganttID)
		if err != nil {
			t.Fatal(err)
		}
		if ganttView3.View.GroupByFieldID != "" || ganttView3.QueryRev == ganttView2.QueryRev {
			t.Fatalf("clearing gantt groupByFieldID must succeed and bump queryRev: before=%+v after=%+v", ganttView2, ganttView3)
		}

		ganttGroupedRes, err := svc.CreateView(ctx, target, jsontext.Value(`{"name":"GanttGrouped","layout":"gantt","dateFieldID":"Start","groupByFieldID":"Stage"}`), "")
		if err != nil {
			t.Fatalf("CreateView grouped gantt: %v", err)
		}
		ganttGroupedID := ganttGroupedRes.Items[0].ViewID
		tbl, _ = svc.ReadTable(ctx, target)
		previewRemoveStage, _ := json.Marshal(map[string]any{
			"ifDefinitionETag": tbl.DefinitionETag,
			"preview":          true,
			"ops":              []any{map[string]any{"op": "remove", "field": string(stageID)}},
		})
		impact, _, err := svc.EditFields(ctx, target, previewRemoveStage, "")
		if err != nil {
			t.Fatalf("preview remove Stage: %v", err)
		}
		foundGanttRemove := false
		for _, ve := range impact.Views {
			if ve.ID == ganttGroupedID && ve.Part == "groupByFieldID" && ve.FieldID == stageID {
				if ve.Effect != "remove" {
					t.Fatalf("expected gantt optional groupByFieldID preview effect 'remove', got %+v", ve)
				}
				foundGanttRemove = true
			}
		}
		if !foundGanttRemove {
			t.Fatalf("expected gantt groupByFieldID remove effect in preview, got %+v", impact.Views)
		}

		tbl, _ = svc.ReadTable(ctx, target)
		removeEndAndCover, _ := json.Marshal(map[string]any{
			"ifDefinitionETag": tbl.DefinitionETag,
			"ifTableMatch":     tbl.TableETag,
			"force":            true,
			"ops": []any{
				map[string]any{"op": "remove", "field": string(endID)},
				map[string]any{"op": "remove", "field": string(coverID)},
			},
		})
		if _, _, err := svc.EditFields(ctx, target, removeEndAndCover, ""); err != nil {
			t.Fatalf("remove End and Cover: %v", err)
		}

		boardAfterDel, err := svc.ReadView(ctx, target, boardID)
		if err != nil {
			t.Fatal(err)
		}
		if boardAfterDel.Status != "ready" || boardAfterDel.View.CoverFieldID != "" || len(boardAfterDel.Issues) != 0 {
			t.Fatalf("deleting Cover should auto-clear coverFieldID without needsRepair, got %+v", boardAfterDel)
		}
		ganttAfterDel, err := svc.ReadView(ctx, target, ganttID)
		if err != nil {
			t.Fatal(err)
		}
		if ganttAfterDel.Status != "ready" || ganttAfterDel.View.EndDateFieldID != "" || len(ganttAfterDel.Issues) != 0 {
			t.Fatalf("deleting End should auto-clear endDateFieldID without needsRepair, got %+v", ganttAfterDel)
		}

		tbl, _ = svc.ReadTable(ctx, target)
		removeStart, _ := json.Marshal(map[string]any{
			"ifDefinitionETag": tbl.DefinitionETag,
			"ifTableMatch":     tbl.TableETag,
			"force":            true,
			"ops":              []any{map[string]any{"op": "remove", "field": string(startID)}},
		})
		if _, _, err := svc.EditFields(ctx, target, removeStart, ""); err != nil {
			t.Fatalf("remove Start: %v", err)
		}

		calBroken, err := svc.ReadView(ctx, target, calID)
		if err != nil {
			t.Fatal(err)
		}
		if calBroken.Status != "needsRepair" || len(calBroken.Issues) == 0 || calBroken.Issues[0].Code != "view_needs_repair" || calBroken.Issues[0].FieldPath != "/dateFieldID" || calBroken.Issues[0].FieldID != startID {
			t.Fatalf("expected calendar view_needs_repair on /dateFieldID, got %+v", calBroken)
		}
		ganttBroken, err := svc.ReadView(ctx, target, ganttID)
		if err != nil {
			t.Fatal(err)
		}
		if ganttBroken.Status != "needsRepair" || len(ganttBroken.Issues) == 0 || ganttBroken.Issues[0].Code != "view_needs_repair" || ganttBroken.Issues[0].FieldPath != "/dateFieldID" || ganttBroken.Issues[0].FieldID != startID {
			t.Fatalf("expected gantt view_needs_repair on /dateFieldID, got %+v", ganttBroken)
		}

		repairCal, _ := json.Marshal(map[string]any{"ifViewETag": calBroken.ViewETag, "dateFieldID": string(backupDateID)})
		if _, err := svc.UpdateView(ctx, target, calID, repairCal, ""); err != nil {
			t.Fatalf("repair calendar: %v", err)
		}
		calFixed, err := svc.ReadView(ctx, target, calID)
		if err != nil || calFixed.Status != "ready" || calFixed.View.DateFieldID != backupDateID || len(calFixed.Issues) != 0 {
			t.Fatalf("expected repaired calendar view, got %+v, err=%v", calFixed, err)
		}
	})
}

func TestWave3WindowDateRangeOverlapDualDB(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := admin(t)
		svc := workspace.New(store, nil)
		if err := svc.Initialize(ctx); err != nil {
			t.Fatal(err)
		}

		createReq := jsontext.Value(`{
			"path": "/schedule.data",
			"name": "Schedule",
			"fields": [
				{"name": "Title", "kind": "text", "primary": true},
				{"name": "Team", "kind": "select", "config": {"options": [
					{"name": "Core", "color": "blue"},
					{"name": "Ops", "color": "green"}
				]}},
				{"name": "StartDay", "kind": "date"},
				{"name": "EndDay", "kind": "date"},
				{"name": "StartAt", "kind": "date", "config": {"withTime": true}},
				{"name": "EndAt", "kind": "date", "config": {"withTime": true}},
				{"name": "Created", "kind": "createdAt"}
			]
		}`)
		res, err := svc.CreateTable(ctx, createReq, "")
		if err != nil {
			t.Fatalf("CreateTable: %v", err)
		}
		tableID := res.Items[0].NodeID
		target, _ := json.Marshal(tableID)

		insertRows := jsontext.Value(`{"rows":[
			{"Title":"before_window","Team":"Core","StartDay":"2026-02-01","EndDay":"2026-02-28","StartAt":"2026-02-15T10:00:00Z","EndAt":"2026-02-28T23:59:59Z"},
			{"Title":"left_touch_from","Team":"Core","StartDay":"2026-02-20","EndDay":"2026-03-01","StartAt":"2026-02-20T09:00:00Z","EndAt":"2026-03-01T00:00:00Z"},
			{"Title":"left_overlap","Team":"Ops","StartDay":"2026-02-25","EndDay":"2026-03-05","StartAt":"2026-02-25T12:00:00Z","EndAt":"2026-03-05T12:00:00Z"},
			{"Title":"inside_full","Team":"Core","StartDay":"2026-03-10","EndDay":"2026-03-15","StartAt":"2026-03-10T08:30:00+08:00","EndAt":"2026-03-15T18:00:00+08:00"},
			{"Title":"spans_entire","Team":"Core","StartDay":"2026-01-01","EndDay":"2026-12-31","StartAt":"2026-01-01T00:00:00Z","EndAt":"2026-12-31T23:59:59Z"},
			{"Title":"right_overlap","Team":"Ops","StartDay":"2026-03-31","EndDay":"2026-04-10","StartAt":"2026-03-31T23:00:00Z","EndAt":"2026-04-10T01:00:00Z"},
			{"Title":"at_to_excluded","Team":"Core","StartDay":"2026-04-01","EndDay":"2026-04-05","StartAt":"2026-04-01T00:00:00Z","EndAt":"2026-04-05T00:00:00Z"},
			{"Title":"only_start_in","Team":"Core","StartDay":"2026-03-12","StartAt":"2026-03-12T10:00:00Z"},
			{"Title":"only_start_out","Team":"Core","StartDay":"2026-04-02","StartAt":"2026-04-02T10:00:00Z"},
			{"Title":"only_end_in","Team":"Core","EndDay":"2026-03-20","EndAt":"2026-03-20T10:00:00Z"},
			{"Title":"only_end_out","Team":"Core","EndDay":"2026-02-27","EndAt":"2026-02-27T10:00:00Z"},
			{"Title":"inverted_start_in","Team":"Core","StartDay":"2026-03-18","EndDay":"2026-02-10","StartAt":"2026-03-18T09:00:00Z","EndAt":"2026-02-10T09:00:00Z"},
			{"Title":"inverted_start_out","Team":"Core","StartDay":"2026-04-10","EndDay":"2026-03-15","StartAt":"2026-04-10T09:00:00Z","EndAt":"2026-03-15T09:00:00Z"},
			{"Title":"undated","Team":"Ops"}
		]}`)
		if _, err := svc.Insert(ctx, target, insertRows, ""); err != nil {
			t.Fatalf("Insert: %v", err)
		}

		queryTitles := func(req map[string]any) []string {
			t.Helper()
			req["fields"] = []string{"Title"}
			req["keys"] = "name"
			req["limit"] = 100
			raw, _ := json.Marshal(req)
			win, err := svc.Window(ctx, target, raw)
			if err != nil {
				t.Fatalf("Window(%s): %v", string(raw), err)
			}
			titles := make([]string, 0, len(win.Items))
			for _, item := range win.Items {
				var title string
				if err := json.Unmarshal(item.Values["Title"], &title); err != nil {
					t.Fatalf("unmarshal title: %v", err)
				}
				titles = append(titles, title)
			}
			slices.Sort(titles)
			return titles
		}

		gotSingleDay := queryTitles(map[string]any{
			"dateRange": map[string]any{
				"startField": "StartDay",
				"from":       "2026-03-01",
				"to":         "2026-04-01",
			},
		})
		wantSingleDay := []string{"inside_full", "inverted_start_in", "only_start_in", "right_overlap"}
		if !slices.Equal(gotSingleDay, wantSingleDay) {
			t.Fatalf("single date-only mismatch:\ngot:  %v\nwant: %v", gotSingleDay, wantSingleDay)
		}

		gotSingleDayUndated := queryTitles(map[string]any{
			"dateRange": map[string]any{
				"startField":     "StartDay",
				"from":           "2026-03-01",
				"to":             "2026-04-01",
				"includeUndated": true,
			},
		})
		wantSingleDayUndated := []string{"inside_full", "inverted_start_in", "only_end_in", "only_end_out", "only_start_in", "right_overlap", "undated"}
		if !slices.Equal(gotSingleDayUndated, wantSingleDayUndated) {
			t.Fatalf("single date-only includeUndated mismatch:\ngot:  %v\nwant: %v", gotSingleDayUndated, wantSingleDayUndated)
		}

		gotDualDay := queryTitles(map[string]any{
			"dateRange": map[string]any{
				"startField": "StartDay",
				"endField":   "EndDay",
				"from":       "2026-03-01T00:00:00Z",
				"to":         "2026-04-01T00:00:00Z",
			},
		})
		wantDualDay := []string{"inside_full", "inverted_start_in", "left_overlap", "left_touch_from", "only_end_in", "only_start_in", "right_overlap", "spans_entire"}
		if !slices.Equal(gotDualDay, wantDualDay) {
			t.Fatalf("dual date-only mismatch:\ngot:  %v\nwant: %v", gotDualDay, wantDualDay)
		}

		gotDualDayUndated := queryTitles(map[string]any{
			"dateRange": map[string]any{
				"startField":     "StartDay",
				"endField":       "EndDay",
				"from":           "2026-03-01",
				"to":             "2026-04-01",
				"includeUndated": true,
			},
		})
		wantDualDayUndated := append(slices.Clone(wantDualDay), "undated")
		slices.Sort(wantDualDayUndated)
		if !slices.Equal(gotDualDayUndated, wantDualDayUndated) {
			t.Fatalf("dual date-only includeUndated mismatch:\ngot:  %v\nwant: %v", gotDualDayUndated, wantDualDayUndated)
		}

		gotDualTimed := queryTitles(map[string]any{
			"dateRange": map[string]any{
				"startField": "StartAt",
				"endField":   "EndAt",
				"from":       "2026-03-01T00:00:00Z",
				"to":         "2026-04-01T00:00:00Z",
			},
		})
		if !slices.Equal(gotDualTimed, wantDualDay) {
			t.Fatalf("dual timed date mismatch:\ngot:  %v\nwant: %v", gotDualTimed, wantDualDay)
		}

		gotFiltered := queryTitles(map[string]any{
			"filter": map[string]any{"field": "Team", "op": "is", "value": "Ops"},
			"dateRange": map[string]any{
				"startField": "StartDay",
				"endField":   "EndDay",
				"from":       "2026-03-01",
				"to":         "2026-04-01",
			},
		})
		wantFiltered := []string{"left_overlap", "right_overlap"}
		if !slices.Equal(gotFiltered, wantFiltered) {
			t.Fatalf("filtered dual dateRange mismatch:\ngot:  %v\nwant: %v", gotFiltered, wantFiltered)
		}

		now := time.Now().UTC()
		gotAudit := queryTitles(map[string]any{
			"dateRange": map[string]any{
				"startField": "Created",
				"from":       now.Add(-5 * time.Minute).Format(time.RFC3339),
				"to":         now.Add(5 * time.Minute).Format(time.RFC3339),
			},
		})
		if len(gotAudit) != 14 {
			t.Fatalf("expected all 14 rows created within +-5m, got %d: %v", len(gotAudit), gotAudit)
		}

		gotMixed := queryTitles(map[string]any{
			"dateRange": map[string]any{
				"startField": "StartDay",
				"endField":   "Created",
				"from":       now.Add(-5 * time.Minute).Format(time.RFC3339),
				"to":         now.Add(5 * time.Minute).Format(time.RFC3339),
			},
		})
		if len(gotMixed) != 14 {
			t.Fatalf("expected all 14 rows in mixed date-only+createdAt overlap, got %d: %v", len(gotMixed), gotMixed)
		}

		if _, err := svc.Insert(ctx, target, jsontext.Value(`{"rows":[{"Title":"submicro","Team":"Core","StartAt":"2026-03-01T00:00:00.0000009Z"}]}`), ""); err != nil {
			t.Fatalf("Insert submicro: %v", err)
		}
		gotSubmicro := queryTitles(map[string]any{
			"filter": map[string]any{"field": "Title", "op": "eq", "value": "submicro"},
			"dateRange": map[string]any{
				"startField": "StartAt",
				"endField":   "EndDay",
				"from":       "2026-03-01T00:00:00.000001Z",
				"to":         "2026-03-02T00:00:00Z",
			},
		})
		if len(gotSubmicro) != 0 {
			t.Fatalf("expected submicro .0000009Z truncated to .000000Z to be excluded on both SQLite and PG 18, got %v", gotSubmicro)
		}

		badRequests := []jsontext.Value{
			jsontext.Value(`{"dateRange":{"startField":"Title","from":"2026-03-01","to":"2026-04-01"}}`),
			jsontext.Value(`{"dateRange":{"startField":"StartDay","endField":"Title","from":"2026-03-01","to":"2026-04-01"}}`),
			jsontext.Value(`{"dateRange":{"startField":"StartDay","from":"2026-04-01","to":"2026-03-01"}}`),
			jsontext.Value(`{"dateRange":{"startField":"StartDay","from":"2026-03-01","to":"2026-03-01"}}`),
			jsontext.Value(`{"dateRange":{"startField":"StartDay","from":"not-a-date","to":"2026-04-01"}}`),
			jsontext.Value(`{"dateRange":{"startField":"StartDay","from":"2026-03-01","to":"2026-04-01","extra":1}}`),
		}
		for _, bad := range badRequests {
			if _, err := svc.Window(ctx, target, bad); err == nil {
				t.Fatalf("expected invalid dateRange to fail: %s", string(bad))
			}
		}
	})
}
