package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/lexical"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// TestWorkspaceSearchMillionRows measures real service reads over a generated, fictional single-field corpus.
func TestWorkspaceSearchMillionRows(t *testing.T) {
	t.Parallel()
	if os.Getenv("MORNING_TEST_DATABASE_LOAD") != "1" {
		t.Skip("set MORNING_TEST_DATABASE_LOAD=1 for the 1M-row lexical search benchmark")
	}
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		const count = 1_000_000
		load := func() string {
			out, e := exec.CommandContext(t.Context(), "uptime").CombinedOutput()
			if e != nil {
				return fmt.Sprintf("unavailable (%v)", e)
			}
			return strings.TrimSpace(string(out))
		}
		t.Logf("environment backend=%s go=%s os=%s arch=%s cpus=%d load=%s", h.Backend(), runtime.Version(), runtime.GOOS, runtime.GOARCH, runtime.NumCPU(), load())
		var version string
		versionSQL := "SELECT sqlite_version()"
		if h.Backend() == database.PostgreSQL {
			versionSQL = "SELECT version()"
		}
		if e := h.Read().Raw(versionSQL).Scan(&version).Error; e != nil {
			t.Fatal(e)
		}
		t.Logf("databaseVersion=%s", version)
		f := fixture(t, store, h)
		path := "/data/search-benchmark.data"
		nodeID, spec := f.table(path, `{"name":"Fictional search benchmark","fields":[{"name":"body","kind":"text"}],"fullText":["body"]}`)
		field := string(spec.Fields[0].ID)
		var e error
		now := time.Now().UTC()
		texts := []string{"commonword", "decileword commonword", "rareword decileword commonword"}
		values := make([]sqltype.JSON, len(texts))
		fields := make([]sqltype.JSON, len(texts))
		tokens := make([]string, len(texts))
		for i, text := range texts {
			values[i], e = sqltype.EncodeJSON(map[string]string{field: text})
			if e != nil {
				t.Fatal(e)
			}
			fields[i], e = sqltype.EncodeJSON(map[string]string{field: text})
			if e != nil {
				t.Fatal(e)
			}
			fragments, e := lexical.Fragments(text)
			if e != nil || len(fragments) != 1 {
				t.Fatalf("single-fragment fixture: %v %v", fragments, e)
			}
			tokens[i] = fragments[0].Tokens
		}
		for start := 0; start < count; start += 1000 {
			rows := make([]model.WorkspaceRow, 1000)
			objects := make([]model.SearchObject, 1000)
			fragments := make([]model.SearchFragment, 1000)
			for j := range rows {
				i := start + j
				bucket := 0
				if i%10 == 0 {
					bucket = 1
				}
				if i%1000 == 0 {
					bucket = 2
				}
				id := base.NewWorkspaceRowID()
				rows[j] = model.WorkspaceRow{ID: id, TableID: nodeID, Values: values[bucket], Position: int64(i+1) << 20, Revision: 1, CreatedAt: now, UpdatedAt: now, CreatedBy: "benchmark", UpdatedBy: "benchmark"}
				objects[j] = model.SearchObject{Key: string(id), Kind: "row", NodeID: nodeID, RowID: id, Title: spec.Name, Reference: "morning://tables/" + string(nodeID) + "/rows/" + string(id), Fields: fields[bucket]}
				fragments[j] = model.SearchFragment{ObjectKey: string(id), Field: field, Text: texts[bucket], Tokens: tokens[bucket]}
			}
			if e := h.Write().WithContext(t.Context()).Transaction(func(tx *gorm.DB) error {
				if e := tx.CreateInBatches(rows, 100).Error; e != nil {
					return e
				}
				if e := tx.CreateInBatches(objects, 100).Error; e != nil {
					return e
				}
				return tx.CreateInBatches(fragments, 100).Error
			}); e != nil {
				t.Fatal(e)
			}
		}
		if e := h.Write().Exec("ANALYZE").Error; e != nil {
			t.Fatal(e)
		}
		for _, tc := range []struct {
			q         string
			hits      int
			selective bool
		}{{"rareword", 1000, true}, {"decileword", 100000, false}, {"commonword", 1000000, false}, {"rareword commonword", 1000, true}, {"decileword commonword", 100000, false}} {
			total, e := f.s.Stats(f.ctx, wire(t, nodeID), wire(t, record{"filter": record{"op": "text.search", "field": "body", "value": tc.q}, "aggregate": []record{{"name": "hits", "op": "count"}}}))
			if e != nil {
				failure, ok := e.(*model.WorkspaceError)
				if tc.selective || !errors.Is(e, context.DeadlineExceeded) && (!ok || failure.Code != "limit_exceeded") {
					t.Fatalf("query %q count failed: %v", tc.q, e)
				}
				t.Logf("query=%q expectedHits=%d count=explicit_budget_error error=%v", tc.q, tc.hits, e)
			}
			if e == nil && (len(total.Items) != 1 || total.Items[0]["hits"] != float64(tc.hits)) {
				t.Fatalf("query %q count got %v want %d", tc.q, total.Items, tc.hits)
			}
			samples := []time.Duration{}
			completed, timeouts := 0, 0
			before := load()
			for range 50 {
				start := time.Now()
				result, e := f.s.Search(f.ctx, model.ContentSearch{Query: tc.q, Table: &model.WorkspaceTarget{Path: path}, Limit: 100})
				elapsed := time.Since(start)
				samples = append(samples, elapsed)
				if e != nil {
					failure, ok := e.(*model.WorkspaceError)
					if !errors.Is(e, context.DeadlineExceeded) && (!ok || failure.Code != "canceled" && failure.Code != "limit_exceeded") {
						t.Fatalf("query %q unexpected error: %v", tc.q, e)
					}
					timeouts++
					if tc.selective {
						t.Errorf("selective query %q failed: %v", tc.q, e)
					}
					continue
				}
				completed++
				if len(result.Items) != 100 || !result.Pagination.HasMoreAfter || result.Pagination.HasMoreBefore {
					t.Fatalf("query %q truncated or invalid page: %+v", tc.q, result)
				}
			}
			slices.Sort(samples)
			p95 := samples[47]
			t.Logf("backend=%s rows=%d query=%q hits=%d samples=%d completed=%d explicitBudgetErrors=%d p95=%s loadBefore=%q loadAfter=%q cache=warm_single_reader_no_writes", h.Backend(), count, tc.q, tc.hits, len(samples), completed, timeouts, p95, before, load())
			if tc.selective && p95 > 100*time.Millisecond {
				t.Errorf("query %q p95 %s exceeds 100ms", tc.q, p95)
			}
		}
	})
}
