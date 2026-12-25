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
	"github.com/vibeidle/morning/pkg/database"
)

type sqlCounter struct {
	total        atomic.Int64
	members      atomic.Int64
	relations    atomic.Int64
	identityRefs atomic.Int64
	searchObjs   atomic.Int64
	searchFrags  atomic.Int64
	searchGen    atomic.Int64
}

func (c *sqlCounter) reset() {
	c.total.Store(0)
	c.members.Store(0)
	c.relations.Store(0)
	c.identityRefs.Store(0)
	c.searchObjs.Store(0)
	c.searchFrags.Store(0)
	c.searchGen.Store(0)
}

func attachSQLCounter(t *testing.T, h *database.Handle) *sqlCounter {
	t.Helper()
	counter := &sqlCounter{}
	tag := "w1a2_sql_counter_" + uuid.NewV7().String()
	recordSQL := func(tx *gorm.DB) {
		if tx.Statement == nil {
			return
		}
		raw := strings.ToLower(tx.Statement.SQL.String())
		if raw == "" {
			return
		}
		counter.total.Add(1)
		if strings.Contains(raw, "workspace_members") {
			counter.members.Add(1)
		}
		if strings.Contains(raw, "workspace_relations") {
			counter.relations.Add(1)
		}
		if strings.Contains(raw, "workspace_identity_refs") {
			counter.identityRefs.Add(1)
		}
		if strings.Contains(raw, "search_objects") {
			counter.searchObjs.Add(1)
		}
		if strings.Contains(raw, "search_fragments") {
			counter.searchFrags.Add(1)
		}
		if strings.Contains(raw, "search_generation") {
			counter.searchGen.Add(1)
		}
	}
	cb := h.Write().Callback()
	_ = cb.Create().After("gorm:create").Register(tag, recordSQL)
	_ = cb.Query().After("gorm:query").Register(tag, recordSQL)
	_ = cb.Update().After("gorm:update").Register(tag, recordSQL)
	_ = cb.Delete().After("gorm:delete").Register(tag, recordSQL)
	_ = cb.Row().After("gorm:row").Register(tag, recordSQL)
	_ = cb.Raw().After("gorm:raw").Register(tag, recordSQL)
	t.Cleanup(func() {
		_ = cb.Create().Remove(tag)
		_ = cb.Query().Remove(tag)
		_ = cb.Update().Remove(tag)
		_ = cb.Delete().Remove(tag)
		_ = cb.Row().Remove(tag)
		_ = cb.Raw().Remove(tag)
	})
	return counter
}

func TestW1A2BatchInsertSQLCountAndIncrementalSideTables(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		id, def := f.table("/data/w1a2-batch.data", `{
			"name":"BatchItems",
			"fields":[
				{"name":"Key","kind":"text","primary":true},
				{"name":"Status","kind":"select","config":{"options":[{"name":"Open"},{"name":"Closed"}]}},
				{"name":"Tags","kind":"multiSelect","config":{"options":[{"name":"Alpha"},{"name":"Beta"}]}},
				{"name":"Source","kind":"message"},
				{"name":"Score","kind":"number"}
			],
			"fullText":["Key"]
		}`)
		_ = def

		counter := attachSQLCounter(t, h)
		rows := make([]record, 500)
		for i := range rows {
			rows[i] = record{
				"Key":    fmt.Sprintf("item-%04d", i),
				"Status": "Open",
				"Tags":   []string{"Alpha", "Beta"},
				"Score":  i,
			}
		}
		counter.reset()
		res, err := f.s.Insert(f.ctx, wire(t, id), wire(t, record{"rows": rows}), uuid.NewV7().String())
		if err != nil || res.Status != "committed" || len(res.Items) != 500 {
			t.Fatalf("batch insert 500 failed: status=%s len=%d err=%v", res.Status, len(res.Items), err)
		}
		insertSQL := counter.total.Load()
		t.Logf("[%s] 500-row batch insert SQL count = %d (members=%d relations=%d idrefs=%d searchObj=%d searchFrag=%d searchGen=%d)",
			h.Backend(), insertSQL, counter.members.Load(), counter.relations.Load(), counter.identityRefs.Load(),
			counter.searchObjs.Load(), counter.searchFrags.Load(), counter.searchGen.Load())
		if insertSQL >= 30 {
			t.Fatalf("500-row batch insert executed %d SQL statements, want < 30", insertSQL)
		}
		if got := numberOf(t, h.Read(), "workspace_rows", "table_id=?", id); got != 500 {
			t.Fatalf("workspace_rows count = %d, want 500", got)
		}
		if got := numberOf(t, h.Read(), "workspace_members", "table_id=?", id); got != 1000 {
			t.Fatalf("workspace_members count = %d, want 1000", got)
		}

		updates := make([]record, 100)
		for i := range updates {
			updates[i] = record{
				"row": res.Items[i].RowID,
				"set": record{"Score": 1000 + i},
			}
		}
		counter.reset()
		updRes, err := f.s.Update(f.ctx, wire(t, id), wire(t, record{"updates": updates}), uuid.NewV7().String())
		if err != nil || updRes.Status != "committed" || len(updRes.Items) != 100 {
			t.Fatalf("scalar batch update failed: status=%s len=%d err=%v", updRes.Status, len(updRes.Items), err)
		}
		if counter.members.Load() != 0 || counter.relations.Load() != 0 || counter.identityRefs.Load() != 0 ||
			counter.searchObjs.Load() != 0 || counter.searchFrags.Load() != 0 || counter.searchGen.Load() != 0 {
			t.Fatalf("pure scalar update touched side tables: members=%d relations=%d idrefs=%d searchObj=%d searchFrag=%d searchGen=%d",
				counter.members.Load(), counter.relations.Load(), counter.identityRefs.Load(),
				counter.searchObjs.Load(), counter.searchFrags.Load(), counter.searchGen.Load())
		}
		if updSQL := counter.total.Load(); updSQL >= 20 {
			t.Fatalf("100-row scalar batch update executed %d SQL statements, want < 20", updSQL)
		}
	})
}

func TestW1A2SetMatchAndMatchModeUpdateOnly(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		id, def := f.table("/data/w1a2-match.data", `{
			"name":"MatchItems",
			"fields":[
				{"name":"Key","kind":"text","primary":true},
				{"name":"Score","kind":"number"},
				{"name":"Status","kind":"select","config":{"options":[{"name":"Open"},{"name":"Closed"}]}}
			]
		}`)
		scoreField := def.Fields[1].ID

		initial := make([]record, 100)
		for i := range initial {
			initial[i] = record{"Key": fmt.Sprintf("k-%03d", i), "Score": 1, "Status": "Open"}
		}
		ins, err := f.s.Insert(f.ctx, wire(t, id), wire(t, record{"rows": initial}), uuid.NewV7().String())
		if err != nil || ins.Status != "committed" {
			t.Fatalf("seed 100 failed: %+v %v", ins, err)
		}

		mixed := make([]record, 200)
		for i := range mixed {
			mixed[i] = record{"Key": fmt.Sprintf("k-%03d", i), "Score": 2}
		}
		res, err := f.s.Insert(f.ctx, wire(t, id), wire(t, record{
			"rows":      mixed,
			"match":     []string{"Key"},
			"matchMode": "update_only",
		}), uuid.NewV7().String())
		if err != nil || res.Status != "committed" || len(res.Items) != 200 {
			t.Fatalf("update_only match failed: status=%s len=%d err=%v", res.Status, len(res.Items), err)
		}
		applied, unchangedMiss := 0, 0
		for i, item := range res.Items {
			if i < 100 {
				if item.Action != "update" || item.Status != "applied" || item.RowID != ins.Items[i].RowID {
					t.Fatalf("hit item[%d] = %+v, want update/applied for %s", i, item, ins.Items[i].RowID)
				}
				applied++
			} else {
				if item.Status != "unchanged" || item.RowID != "" {
					t.Fatalf("miss item[%d] = %+v, want unchanged with empty RowID", i, item)
				}
				unchangedMiss++
			}
		}
		if applied != 100 || unchangedMiss != 100 {
			t.Fatalf("applied=%d unchangedMiss=%d, want 100/100", applied, unchangedMiss)
		}
		if got := numberOf(t, h.Read(), "workspace_rows", "table_id=?", id); got != 100 {
			t.Fatalf("row count after update_only = %d, want 100", got)
		}
		if got := string(f.values(ins.Items[0].RowID)[scoreField]); got != "2" {
			t.Fatalf("updated row Score = %s, want 2", got)
		}

		dupRes, err := f.s.Insert(f.ctx, wire(t, id), wire(t, record{
			"rows": []record{
				{"Key": "dup-same-batch", "Score": 10},
				{"Key": "dup-same-batch", "Score": 20},
			},
			"match": []string{"Key"},
		}), uuid.NewV7().String())
		if err != nil || dupRes.Status != "committed" || len(dupRes.Items) != 2 {
			t.Fatalf("in-batch dup upsert failed: %+v %v", dupRes, err)
		}
		if dupRes.Items[0].RowID == "" || dupRes.Items[0].RowID != dupRes.Items[1].RowID {
			t.Fatalf("in-batch dup items should share RowID: %+v", dupRes.Items)
		}
		if got := string(f.values(dupRes.Items[0].RowID)[scoreField]); got != "20" {
			t.Fatalf("in-batch dup final Score = %s, want 20", got)
		}
		if got := numberOf(t, h.Read(), "workspace_rows", "table_id=?", id); got != 101 {
			t.Fatalf("row count after in-batch dup = %d, want 101", got)
		}

		ambigSeed, err := f.s.Insert(f.ctx, wire(t, id), wire(t, record{
			"rows": []record{
				{"Key": "ambig-key", "Score": 1},
				{"Key": "ambig-key", "Score": 2},
			},
		}), uuid.NewV7().String())
		if err != nil || ambigSeed.Status != "committed" {
			t.Fatalf("seed ambig rows: %+v %v", ambigSeed, err)
		}
		ambigRes, err := f.s.Insert(f.ctx, wire(t, id), wire(t, record{
			"rows":  []record{{"Key": "ambig-key", "Score": 3}},
			"match": []string{"Key"},
		}), uuid.NewV7().String())
		if err != nil || ambigRes.Status != "failed" || ambigRes.Error == nil || ambigRes.Error.Code != "ambiguous_match" {
			t.Fatalf("expected ambiguous_match, got res=%+v err=%v", ambigRes, err)
		}
	})
}

func TestW1A2IdentityRefCompositeIndex(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, _ *db.Store, h *database.Handle) {
		var cols []string
		sql := "SELECT name FROM pragma_index_info(?) ORDER BY seqno"
		if h.Backend() == database.PostgreSQL {
			sql = "SELECT a.attname FROM pg_index i CROSS JOIN LATERAL unnest(i.indkey) WITH ORDINALITY AS k(attnum,ord) JOIN pg_attribute a ON a.attrelid=i.indrelid AND a.attnum=k.attnum WHERE i.indexrelid=to_regclass(?) ORDER BY k.ord"
		}
		if err := h.Read().Raw(sql, "idx_workspace_identity_ref_node_field").Scan(&cols).Error; err != nil {
			t.Fatalf("inspect index: %v", err)
		}
		if len(cols) != 2 || cols[0] != "node_id" || cols[1] != "field_id" {
			t.Fatalf("idx_workspace_identity_ref_node_field columns = %v, want [node_id field_id]", cols)
		}
		_ = base.WorkspaceNodeID("")
	})
}
