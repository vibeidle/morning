package workspace

import (
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"uuid"

	"gorm.io/gorm"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func TestW1A4SelectIndexDetachedFromCaseAndSortPreserved(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		id, def := f.table("/data/w1a4-select.data", `{
			"name":"Stages",
			"fields":[
				{"name":"Name","kind":"text","primary":true},
				{"name":"Status","kind":"select","config":{"options":[{"name":"A"},{"name":"B"},{"name":"C"}]}}
			],
			"indexes":[{"name":"by_status","fields":["Status"]}]
		}`)
		statusField := def.Fields[1]
		optA := statusField.Config.Options[0].ID
		optC := statusField.Config.Options[2].ID

		mustStatus(t, f.batch("", insert(id,
			record{"Name": "rA", "Status": "A"},
			record{"Name": "rB", "Status": "B"},
			record{"Name": "rC", "Status": "C"},
		)), "")

		var ddlCount atomic.Int64
		cbName := "w1a4_select_ddl_" + uuid.NewV7().String()
		_ = h.Write().Callback().Raw().After("gorm:raw").Register(cbName, func(tx *gorm.DB) {
			if tx.Statement == nil {
				return
			}
			sql := strings.ToUpper(tx.Statement.SQL.String())
			if strings.Contains(sql, "CREATE INDEX") || strings.Contains(sql, "DROP INDEX") {
				ddlCount.Add(1)
			}
		})
		t.Cleanup(func() {
			_ = h.Write().Callback().Raw().Remove(cbName)
		})

		ddlCount.Store(0)
		addD, err := f.s.Insert(f.ctx, wire(t, id), wire(t, record{
			"rows":          []record{{"Name": "rD", "Status": "D"}},
			"createOptions": true,
		}), uuid.NewV7().String())
		if err != nil || addD.Status != "committed" {
			t.Fatalf("createOptions insert failed: %+v %v", addD, err)
		}
		if got := ddlCount.Load(); got != 0 {
			t.Fatalf("createOptions on indexed select triggered %d DROP/CREATE INDEX DDL, want 0", got)
		}

		ddlCount.Store(0)
		moveReq := f.edits(id, record{
			"op":    "configure",
			"field": string(statusField.ID),
			"optionOps": []record{
				{"op": "move", "id": string(optC), "before": string(optA)},
			},
		})
		f.fieldCommit(id, moveReq, "")
		if got := ddlCount.Load(); got != 0 {
			t.Fatalf("reordering indexed select options triggered %d DROP/CREATE INDEX DDL, want 0", got)
		}

		page, err := f.s.Rows(f.ctx, wire(t, id), wire(t, record{
			"sort":   []record{{"field": "Status"}},
			"fields": []string{"Name"},
			"keys":   "name",
		}))
		if err != nil {
			t.Fatalf("Rows sorted by Status failed: %v", err)
		}
		gotNames := make([]string, len(page.Items))
		for i, row := range page.Items {
			gotNames[i] = strings.Trim(string(row.Values["Name"]), `"`)
		}
		want := []string{"rC", "rA", "rB", "rD"}
		if fmt.Sprint(gotNames) != fmt.Sprint(want) {
			t.Fatalf("sorted names = %v, want %v", gotNames, want)
		}
	})
}

func TestW1A4AutoIndexPolicy64AndThresholdsAndPGConcurrently(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		f.s.SetAutoIndexPolicy(AutoIndexPolicy{
			MaxGlobalIndexes: 64,
			MaxTableIndexes:  6,
			MinTableRows:     20,
		})

		var pgNonConcurrentDDL atomic.Int64
		var pgConcurrentDDL atomic.Int64
		if h.Backend() == database.PostgreSQL {
			cbName := "w1a4_pg_concurrently_" + uuid.NewV7().String()
			_ = h.Write().Callback().Raw().After("gorm:raw").Register(cbName, func(tx *gorm.DB) {
				if tx.Statement == nil {
					return
				}
				sql := strings.ToUpper(tx.Statement.SQL.String())
				if strings.Contains(sql, "WSAI_") && (strings.Contains(sql, "CREATE INDEX") || strings.Contains(sql, "DROP INDEX")) {
					if strings.Contains(sql, "CONCURRENTLY") {
						pgConcurrentDDL.Add(1)
					} else {
						pgNonConcurrentDDL.Add(1)
					}
				}
			})
			t.Cleanup(func() {
				_ = h.Write().Callback().Raw().Remove(cbName)
			})
		}

		for ti := range 20 {
			tid, def := f.table(fmt.Sprintf("/data/w1a4-small-%02d.data", ti), `{"name":"Small","fields":[{"name":"K","kind":"text"},{"name":"N","kind":"number"}]}`)
			rows := make([]record, 10)
			for r := range rows {
				rows[r] = record{"K": fmt.Sprintf("k-%d", r), "N": r}
			}
			res, err := f.s.Insert(f.ctx, wire(t, tid), wire(t, record{"rows": rows}), uuid.NewV7().String())
			if err != nil || res.Status != "committed" {
				t.Fatalf("seed small table %d: %v", ti, err)
			}
			if err := f.s.ReconcileAutoIndexes(f.ctx, tid, []AutoIndexCandidate{
				{FieldID: def.Fields[0].ID, Priority: AutoIndexPriorityMatch},
				{FieldID: def.Fields[1].ID, Priority: AutoIndexPriorityView},
			}); err != nil {
				t.Fatalf("reconcile small table %d: %v", ti, err)
			}
		}
		if count := countPhysicalAutoIndexes(t, h); count != 0 {
			t.Fatalf("small tables (< MinTableRows) created %d auto indexes, want 0", count)
		}

		// 2. 15 eligible tables (20 rows each, 8 candidate columns each = 120 candidates):
		//    per-table must stay <= 6, global total must stay <= 64, and LRU must evict coldest.
		var firstTableID base.WorkspaceNodeID
		var lastTableID base.WorkspaceNodeID
		for ti := range 15 {
			tid, def := f.table(fmt.Sprintf("/data/w1a4-big-%02d.data", ti), `{
				"name":"Big",
				"fields":[
					{"name":"F0","kind":"text"},{"name":"F1","kind":"number"},
					{"name":"F2","kind":"text"},{"name":"F3","kind":"number"},
					{"name":"F4","kind":"text"},{"name":"F5","kind":"number"},
					{"name":"F6","kind":"text"},{"name":"F7","kind":"number"}
				],
				"fullText":[]
			}`)
			if ti == 0 {
				firstTableID = tid
			}
			lastTableID = tid
			rows := make([]record, 20)
			for r := range rows {
				rows[r] = record{"F0": fmt.Sprintf("v-%d", r), "F1": r}
			}
			res, err := f.s.Insert(f.ctx, wire(t, tid), wire(t, record{"rows": rows}), uuid.NewV7().String())
			if err != nil || res.Status != "committed" {
				t.Fatalf("seed big table %d: %v", ti, err)
			}
			cands := make([]AutoIndexCandidate, 8)
			for c := range 8 {
				cands[c] = AutoIndexCandidate{FieldID: def.Fields[c].ID, Priority: AutoIndexPriorityView}
			}
			if err := f.s.ReconcileAutoIndexes(f.ctx, tid, cands); err != nil {
				t.Fatalf("reconcile big table %d: %v", ti, err)
			}
			perTable := numberOf(t, h.Read(), "workspace_auto_indexes", "table_id=?", tid)
			if perTable > 6 {
				t.Fatalf("table %d has %d auto indexes, want <= 6", ti, perTable)
			}
			total := countPhysicalAutoIndexes(t, h)
			if total > 64 {
				t.Fatalf("global physical auto indexes = %d after table %d, want <= 64", total, ti)
			}
		}
		finalTotal := countPhysicalAutoIndexes(t, h)
		if finalTotal != 64 {
			t.Fatalf("expected global physical auto indexes saturated at 64, got %d", finalTotal)
		}
		if got := numberOf(t, h.Read(), "workspace_auto_indexes", "table_id=?", lastTableID); got != 6 {
			t.Fatalf("latest table auto indexes = %d, want 6", got)
		}
		if got := numberOf(t, h.Read(), "workspace_auto_indexes", "table_id=?", firstTableID); got >= 6 {
			t.Fatalf("oldest table should have been LRU evicted, still has %d auto indexes", got)
		}
		if h.Backend() == database.PostgreSQL {
			if pgNonConcurrentDDL.Load() != 0 {
				t.Fatalf("PG executed %d non-CONCURRENTLY wsai_ DDL statements, want 0", pgNonConcurrentDDL.Load())
			}
			if pgConcurrentDDL.Load() == 0 {
				t.Fatalf("PG expected CONCURRENTLY wsai_ DDL statements, got 0")
			}
		}
	})
}

func TestW1A4SQLiteOrderByConstantPrefixTrimNoTempBTree(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		id, def := f.table("/data/w1a4-eqp.data", `{
			"name":"Metrics",
			"fields":[
				{"name":"Name","kind":"text","primary":true},
				{"name":"Score","kind":"number"}
			],
			"fullText":[]
		}`)
		scoreField := def.Fields[1]
		rows := make([]record, 1000)
		for i := range rows {
			rows[i] = record{"Name": fmt.Sprintf("m-%04d", i), "Score": i}
		}
		res, err := f.s.Insert(f.ctx, wire(t, id), wire(t, record{"rows": rows}), uuid.NewV7().String())
		if err != nil || res.Status != "committed" {
			t.Fatalf("seed 1000 rows: %v", err)
		}

		if err := f.s.ReconcileAutoIndexes(f.ctx, id, []AutoIndexCandidate{
			{FieldID: scoreField.ID, Priority: AutoIndexPriorityView},
		}); err != nil {
			t.Fatalf("reconcile Score auto index: %v", err)
		}
		idxName := db.WorkspaceAutoIndexName(id, scoreField.ID)

		// Capture SQL emitted by Rows(filter: Score >= 900, sort: [Score ASC]).
		var capturedSQL string
		var capturedArgs []any
		if h.Backend() == database.SQLite {
			cbName := "w1a4_capture_query_" + uuid.NewV7().String()
			_ = h.Read().Callback().Query().After("gorm:query").Register(cbName, func(tx *gorm.DB) {
				if tx.Statement == nil {
					return
				}
				sql := tx.Statement.SQL.String()
				if strings.Contains(sql, "workspace_rows AS r") && strings.Contains(sql, "ORDER BY") {
					capturedSQL = sql
					capturedArgs = append([]any(nil), tx.Statement.Vars...)
				}
			})
			t.Cleanup(func() {
				_ = h.Read().Callback().Query().Remove(cbName)
			})
		}

		page, err := f.s.Rows(f.ctx, wire(t, id), wire(t, record{
			"filter": record{"op": "gte", "field": "Score", "value": 900},
			"sort":   []record{{"field": "Score"}},
			"limit":  10,
			"keys":   "name",
		}))
		if err != nil {
			t.Fatalf("Rows failed: %v", err)
		}
		if len(page.Items) != 10 {
			t.Fatalf("got %d rows, want 10", len(page.Items))
		}
		if got := string(page.Items[0].Values["Score"]); got != "900" {
			t.Fatalf("first row Score = %s, want 900", got)
		}

		if h.Backend() == database.SQLite {
			if capturedSQL == "" {
				t.Fatalf("failed to capture Rows SQL")
			}
			var plans []struct {
				Detail string `gorm:"column:detail"`
			}
			if err := h.Read().Raw("EXPLAIN QUERY PLAN "+capturedSQL, capturedArgs...).Scan(&plans).Error; err != nil {
				t.Fatalf("EXPLAIN QUERY PLAN failed: %v\nSQL: %s", err, capturedSQL)
			}
			var lines []string
			for _, p := range plans {
				lines = append(lines, p.Detail)
			}
			joined := strings.Join(lines, "\n")
			t.Logf("[sqlite] EXPLAIN QUERY PLAN:\n%s", joined)
			if !strings.Contains(joined, idxName) {
				t.Fatalf("expected EXPLAIN QUERY PLAN to use %s, got:\n%s", idxName, joined)
			}
			if strings.Contains(strings.ToUpper(joined), "USE TEMP B-TREE FOR ORDER BY") {
				t.Fatalf("SQLite fell back to USE TEMP B-TREE FOR ORDER BY:\n%s\nSQL: %s", joined, capturedSQL)
			}
		}
	})
}

func TestW1A4DualDBNumberParityAt2Pow53Plus1(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		id, def := f.table("/data/w1a4-num-parity.data", `{
			"name":"BigInts",
			"fields":[
				{"name":"Label","kind":"text","primary":true},
				{"name":"Num","kind":"number"}
			],
			"fullText":[]
		}`)
		labelID := def.Fields[0].ID
		numID := def.Fields[1].ID

		j1, err := sqltype.ParseJSON([]byte(fmt.Sprintf(`{%q:"a1",%q:9007199254740992}`, labelID, numID)))
		if err != nil {
			t.Fatal(err)
		}
		j2, err := sqltype.ParseJSON([]byte(fmt.Sprintf(`{%q:"a2",%q:9007199254740993}`, labelID, numID)))
		if err != nil {
			t.Fatal(err)
		}
		r1 := model.WorkspaceRow{
			ID:        base.NewWorkspaceRowID(),
			TableID:   id,
			Position:  1000,
			Values:    j1,
			Revision:  1,
			CreatedBy: "test",
			UpdatedBy: "test",
		}
		r2 := model.WorkspaceRow{
			ID:        base.NewWorkspaceRowID(),
			TableID:   id,
			Position:  2000,
			Values:    j2,
			Revision:  1,
			CreatedBy: "test",
			UpdatedBy: "test",
		}
		if err := h.Write().Create(&r1).Error; err != nil {
			t.Fatal(err)
		}
		if err := h.Write().Create(&r2).Error; err != nil {
			t.Fatal(err)
		}
		page, err := f.s.Rows(f.ctx, wire(t, id), wire(t, record{
			"sort":   []record{{"field": "Num", "desc": true}, {"field": "Label", "desc": false}},
			"fields": []string{"Label"},
			"keys":   "name",
		}))
		if err != nil {
			t.Fatalf("Rows failed: %v", err)
		}
		got := []string{
			strings.Trim(string(page.Items[0].Values["Label"]), `"`),
			strings.Trim(string(page.Items[1].Values["Label"]), `"`),
		}
		if got[0] != "a1" || got[1] != "a2" {
			t.Fatalf("[%s] IEEE-754 parity failed at 2^53+1: got %v, want [a1 a2]", h.Backend(), got)
		}
	})
}

func countPhysicalAutoIndexes(t *testing.T, h *database.Handle) int {
	t.Helper()
	var count int64
	if h.Backend() == database.PostgreSQL {
		if err := h.Read().Raw(`SELECT COUNT(*) FROM pg_indexes WHERE schemaname = current_schema() AND indexname LIKE 'wsai_%'`).Scan(&count).Error; err != nil {
			t.Fatal(err)
		}
	} else {
		if err := h.Read().Raw(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name LIKE 'wsai_%'`).Scan(&count).Error; err != nil {
			t.Fatal(err)
		}
	}
	return int(count)
}
