package http

import (
	"encoding/json/v2"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/service/workspace/table"
	"github.com/vibeidle/morning/pkg/database"
)

func TestWave1bRowsWindowEndpoint(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := newTablePortFixture(t, store, h)

		relPath, _ := f.create(t, tableWire{
			"path": "/data/w1b-rel.data",
			"fields": []tableWire{
				{"name": "Label", "kind": "text", "primary": true},
			},
		})
		relInsert := committed(t, f.resource(t, "POST", relPath+"/rows", tableWire{
			"rows": []tableWire{{"Label": "Target Alpha"}},
		}))
		relRowID := relInsert.Items[0].RowID
		relTableID := relInsert.Items[0].NodeID

		mainPath, created := f.create(t, tableWire{
			"path": "/data/w1b-window.data",
			"fields": []tableWire{
				{"name": "Title", "kind": "text", "primary": true},
				{"name": "Body", "kind": "text"},
				{"name": "Ref", "kind": "relation", "config": tableWire{"table": string(relTableID)}},
			},
		})
		longText := strings.Repeat("中文长文本测试段落ABC123", 120)
		rows := make([]tableWire, 100)
		for i := range 100 {
			rows[i] = tableWire{
				"Title": fmt.Sprintf("Row %03d", i),
				"Body":  fmt.Sprintf("#%03d:%s", i, longText),
				"Ref":   string(relRowID),
			}
		}
		committed(t, f.resource(t, "POST", mainPath+"/rows", tableWire{"rows": rows}))

		raw := f.envelope(t, http.MethodPost, "/workspace"+mainPath+"/rows/window", tableWire{
			"view":             created.DefaultViewID,
			"offset":           0,
			"limit":            100,
			"cellPreviewBytes": 512,
			"includeCount":     true,
			"includeRefs":      true,
		}, "", "synthetic", http.StatusOK)

		if len(raw) > table.MaxRowBytes {
			t.Fatalf("window response size = %d bytes, exceeds MaxRowBytes (%d)", len(raw), table.MaxRowBytes)
		}

		var env struct {
			Data struct {
				TableID        string              `json:"tableID"`
				ViewID         string              `json:"viewID"`
				ViewETag       string              `json:"viewETag"`
				QueryRev       string              `json:"queryRev"`
				DefinitionETag string              `json:"definitionETag"`
				OptionsRev     int64               `json:"optionsRev"`
				Items          []TableRowValueResp `json:"items"`
				Refs           *WorkspaceRefsResp  `json:"refs"`
				Total          *int64              `json:"total"`
				Offset         int                 `json:"offset"`
				NextOffset     *int                `json:"nextOffset"`
				HasMore        bool                `json:"hasMore"`
			} `json:"data"`
		}
		if err := json.Unmarshal(raw, &env); err != nil {
			t.Fatalf("unmarshal window response: %v", err)
		}
		d := env.Data
		if d.Total == nil || *d.Total != 100 {
			t.Fatalf("total = %v, want 100", d.Total)
		}
		if d.DefinitionETag == "" || d.QueryRev == "" || d.ViewID != string(created.DefaultViewID) {
			t.Fatalf("missing version tags: defETag=%q queryRev=%q viewID=%q", d.DefinitionETag, d.QueryRev, d.ViewID)
		}
		if len(d.Items) != 100 {
			t.Fatalf("expected all 100 truncated preview rows in one window call, got %d (hasMore=%v, nextOffset=%v)", len(d.Items), d.HasMore, d.NextOffset)
		}
		if d.HasMore || d.NextOffset != nil {
			t.Fatalf("expected hasMore=false after reading all 100 rows, got hasMore=%v nextOffset=%v", d.HasMore, d.NextOffset)
		}
		if d.Refs == nil || d.Refs.Rows[string(relRowID)].Title != "Target Alpha" {
			t.Fatalf("expected resolved relation ref in window response, got %+v", d.Refs)
		}
		for i, item := range d.Items {
			if len(item.TruncatedFields) == 0 {
				t.Fatalf("row %d expected truncatedFields to record truncated Body", i)
			}
			for _, k := range item.TruncatedFields {
				val, ok := item.Values[k].(string)
				if !ok || !utf8.ValidString(val) || len(val) > 512 {
					t.Fatalf("row %d field %s invalid preview: validUTF8=%v len=%d", i, k, utf8.ValidString(val), len(val))
				}
			}
		}

		untruncated := f.envelope(t, http.MethodPost, "/workspace"+mainPath+"/rows/window", tableWire{
			"offset":           0,
			"limit":            100,
			"cellPreviewBytes": 0,
			"includeCount":     true,
		}, "", "synthetic", http.StatusOK)
		if len(untruncated) > table.MaxRowBytes {
			t.Fatalf("untruncated window response size = %d bytes, exceeds MaxRowBytes (%d)", len(untruncated), table.MaxRowBytes)
		}
		var env2 struct {
			Data struct {
				Items      []TableRowValueResp `json:"items"`
				Offset     int                 `json:"offset"`
				NextOffset *int                `json:"nextOffset"`
				HasMore    bool                `json:"hasMore"`
			} `json:"data"`
		}
		if err := json.Unmarshal(untruncated, &env2); err != nil {
			t.Fatal(err)
		}
		if len(env2.Data.Items) == 0 || !env2.Data.HasMore || env2.Data.NextOffset == nil || *env2.Data.NextOffset != len(env2.Data.Items) {
			t.Fatalf("budget-trimmed window expected partial page with nextOffset=%d, got len=%d hasMore=%v nextOffset=%v", len(env2.Data.Items), len(env2.Data.Items), env2.Data.HasMore, env2.Data.NextOffset)
		}

		legacy := f.envelope(t, http.MethodPost, "/workspace"+mainPath+"/rows/query", tableWire{
			"limit": 10,
		}, "", "synthetic", http.StatusOK)
		if len(legacy) == 0 {
			t.Fatal("empty legacy /rows/query response")
		}
	})
}

func TestWave1bRowsWindowSingleRowLargeRefsBudget(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := newTablePortFixture(t, store, h)

		relPath, _ := f.create(t, tableWire{
			"path": "/data/w1b-bigref-targets.data",
			"fields": []tableWire{
				{"name": "Label", "kind": "text", "primary": true},
			},
		})
		bigLabel := strings.Repeat("X", 30000)
		targetRows := make([]tableWire, 12)
		for i := range targetRows {
			targetRows[i] = tableWire{"Label": fmt.Sprintf("T%02d-%s", i, bigLabel)}
		}
		relInsert := committed(t, f.resource(t, "POST", relPath+"/rows", tableWire{"rows": targetRows}))
		relTableID := relInsert.Items[0].NodeID
		relIDs := make([]string, len(relInsert.Items))
		for i, item := range relInsert.Items {
			relIDs[i] = string(item.RowID)
		}

		mainPath, _ := f.create(t, tableWire{
			"path": "/data/w1b-bigref-main.data",
			"fields": []tableWire{
				{"name": "Score", "kind": "number", "primary": true},
				{"name": "Links", "kind": "relation", "config": tableWire{"table": string(relTableID), "multiple": true}},
			},
		})
		committed(t, f.resource(t, "POST", mainPath+"/rows", tableWire{
			"rows": []tableWire{
				{"Score": 1, "Links": relIDs},
				{"Score": 2, "Links": []string{relIDs[0]}},
			},
		}))

		raw1 := f.envelope(t, http.MethodPost, "/workspace"+mainPath+"/rows/window", tableWire{
			"offset":       0,
			"limit":        10,
			"includeRefs":  true,
			"includeCount": true,
		}, "", "synthetic", http.StatusOK)
		if len(raw1) > table.MaxRowBytes {
			t.Fatalf("single-row large-refs window response size = %d bytes, exceeds MaxRowBytes (%d)", len(raw1), table.MaxRowBytes)
		}
		var env1 struct {
			Data struct {
				Items       []TableRowValueResp `json:"items"`
				Refs        *WorkspaceRefsResp  `json:"refs"`
				RefsOmitted bool                `json:"refsOmitted"`
				Total       *int64              `json:"total"`
				HasMore     bool                `json:"hasMore"`
				NextOffset  *int                `json:"nextOffset"`
			} `json:"data"`
		}
		if err := json.Unmarshal(raw1, &env1); err != nil {
			t.Fatal(err)
		}
		if len(env1.Data.Items) != 1 || env1.Data.Refs != nil || !env1.Data.RefsOmitted || !env1.Data.HasMore || env1.Data.NextOffset == nil || *env1.Data.NextOffset != 1 {
			t.Fatalf("single-row large-refs page 1 = len:%d refsNil:%v refsOmitted:%v hasMore:%v nextOffset:%v", len(env1.Data.Items), env1.Data.Refs == nil, env1.Data.RefsOmitted, env1.Data.HasMore, env1.Data.NextOffset)
		}

		raw2 := f.envelope(t, http.MethodPost, "/workspace"+mainPath+"/rows/window", tableWire{
			"offset":      *env1.Data.NextOffset,
			"limit":       10,
			"includeRefs": true,
		}, "", "synthetic", http.StatusOK)
		if len(raw2) > table.MaxRowBytes {
			t.Fatalf("page 2 size = %d > MaxRowBytes", len(raw2))
		}
		var env2 struct {
			Data struct {
				Items       []TableRowValueResp `json:"items"`
				Refs        *WorkspaceRefsResp  `json:"refs"`
				RefsOmitted bool                `json:"refsOmitted"`
				HasMore     bool                `json:"hasMore"`
			} `json:"data"`
		}
		if err := json.Unmarshal(raw2, &env2); err != nil {
			t.Fatal(err)
		}
		if len(env2.Data.Items) != 1 || env2.Data.HasMore || env2.Data.Refs == nil || env2.Data.RefsOmitted {
			t.Fatalf("page 2 = len:%d hasMore:%v refsOmitted:%v refs:%+v", len(env2.Data.Items), env2.Data.HasMore, env2.Data.RefsOmitted, env2.Data.Refs)
		}
	})
}
