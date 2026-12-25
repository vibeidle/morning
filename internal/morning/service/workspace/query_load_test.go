package workspace

import (
	"os"
	"runtime"
	"slices"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// TestWorkspaceQueryMillionRows is an opt-in, synthetic acceptance benchmark, excluded from routine checks.
func TestWorkspaceQueryMillionRows(t *testing.T) {
	t.Parallel()
	if os.Getenv("MORNING_TEST_DATABASE_LOAD") != "1" {
		t.Skip("set MORNING_TEST_DATABASE_LOAD=1 for the 1M-row workspace query benchmark")
	}
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		const rowCount = 1_000_000
		t.Logf("environment go=%s os=%s arch=%s cpu=%d backend=%s", runtime.Version(), runtime.GOOS, runtime.GOARCH, runtime.NumCPU(), h.Backend())
		f := fixture(t, store, h)
		tid, def := f.table("/data/benchmark.data", `{"fields":[{"name":"score","kind":"number"},{"name":"bucket","kind":"number"}],"indexes":[{"name":"score","fields":["score"]},{"name":"bucket_score","fields":["bucket","score"]}]}`)
		now := time.Now().UTC()
		for start := 0; start < rowCount; start += 1000 {
			rows := make([]model.WorkspaceRow, 1000)
			for j := range rows {
				score := start + j
				values, e := sqltype.EncodeJSON(map[base.WorkspaceFieldID]int{def.Fields[0].ID: score, def.Fields[1].ID: score % 16})
				if e != nil {
					t.Fatal(e)
				}
				id := base.NewWorkspaceRowID()
				rows[j] = model.WorkspaceRow{ID: id, TableID: tid, Values: values, Position: int64(score+1) << 20, Revision: 1, CreatedAt: now, UpdatedAt: now, CreatedBy: "benchmark", UpdatedBy: "benchmark"}
			}
			if e := h.Write().WithContext(t.Context()).CreateInBatches(rows, 100).Error; e != nil {
				t.Fatal(e)
			}
		}
		if e := h.Write().Exec("ANALYZE workspace_rows").Error; e != nil {
			t.Fatal(e)
		}
		queries := []record{
			{"op": "eq", "field": "score", "value": 0}, {"op": "eq", "field": "score", "value": 500000}, {"op": "and", "args": []record{{"op": "eq", "field": "bucket", "value": 15}, {"op": "range", "field": "score", "start": 999999, "end": 1000000}}}, {"op": "eq", "field": "score", "value": 1000000},
		}
		for i, filter := range queries {
			queryJSON := wire(t, record{"filter": filter, "fields": []string{"score", "bucket"}})
			samples := []time.Duration{}
			for range 50 {
				start := time.Now()
				out, e := f.s.Rows(f.ctx, wire(t, tid), queryJSON)
				elapsed := time.Since(start)
				want := 1
				if i == 3 {
					want = 0
				}
				if e != nil || len(out.Items) != want {
					t.Fatalf("query %d correctness: %+v %v", i, out, e)
				}
				samples = append(samples, elapsed)
			}
			slices.Sort(samples)
			p95 := samples[47]
			t.Logf("backend=%s rows=%d fixedQuery=%s samples=50 hits=%d p95=%s load=single_reader/no_writes cold_cache=not_claimed", h.Backend(), rowCount, queryJSON, map[bool]int{true: 0, false: 50}[i == 3], p95)
			if p95 > 100*time.Millisecond {
				t.Errorf("query %d p95 %s exceeds 100ms", i, p95)
			}
		}
		t.Logf("backend=%s rowCount=%d hitDistribution=150_hits/50_misses; per-query samples and p95 above", h.Backend(), rowCount)
	})
}
