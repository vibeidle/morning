package workspace

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"strings"
	"testing"
	"uuid"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
)

// TestWave4DashboardLifecycleAndKindEnumGuard covers AC-1 and P-K1 across SQLite and PostgreSQL 18.
func TestWave4DashboardLifecycleAndKindEnumGuard(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)

		if err := store.WorkspaceWrite(f.ctx, func(w *db.WorkspaceTx) error {
			_, err := w.CreateNode("/analytics", "directory", "")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		tableID, def := f.table("/analytics/Sales", `{
			"name": "Sales",
			"fields": [
				{"name": "Deal", "kind": "text", "primary": true},
				{"name": "Amount", "kind": "number"}
			]
		}`)
		docRes, err := f.s.WriteFile(f.ctx, model.WorkspaceFileWrite{
			RequestID:   uuid.NewV7().String(),
			Path:        "/analytics/Notes",
			Content:     "Quarterly memo",
			IfNoneMatch: "*",
		})
		if err != nil || docRes.Status != "committed" {
			t.Fatalf("create document failed: %v %+v", err, docRes)
		}

		dashSpec := model.DashboardSpec{
			Version:     1,
			Description: "Executive revenue pulseboard",
			Widgets: []model.DashboardWidget{
				{
					ID:      "w1",
					Type:    "kpi",
					Title:   "Pipeline Volume",
					Span:    6,
					TableID: string(tableID),
					FieldID: string(def.Fields[1].ID),
					Op:      "sum",
				},
			},
		}
		dashJSON, err := json.Marshal(dashSpec)
		if err != nil {
			t.Fatal(err)
		}
		createRes, err := f.s.WriteFile(f.ctx, model.WorkspaceFileWrite{
			RequestID:   uuid.NewV7().String(),
			Path:        "/analytics/RevenueBoard",
			Kind:        "dashboard",
			Content:     string(dashJSON),
			IfNoneMatch: "*",
		})
		if err != nil || createRes.Status != "committed" {
			t.Fatalf("create dashboard failed: %v %+v", err, createRes)
		}
		dashID := createRes.Items[0].NodeID
		dashETag := createRes.Items[0].ETag

		dashView, err := f.s.Read(f.ctx, model.WorkspaceTarget{Path: "/analytics/RevenueBoard"})
		if err != nil {
			t.Fatalf("read dashboard failed: %v", err)
		}
		if dashView.Node.Kind != "dashboard" || dashView.Node.ID != dashID || !strings.Contains(dashView.Node.Content, "Pipeline Volume") {
			t.Fatalf("unexpected dashboard view: %+v", dashView)
		}
		if dashView.ETag != dashETag {
			t.Fatalf("expected ETag %q, got %q", dashETag, dashView.ETag)
		}

		if err := store.WorkspaceRead(f.ctx, func(w *db.WorkspaceTx) error {
			dirNode, err := w.Node(model.WorkspaceTarget{Path: "/analytics"})
			if err != nil {
				return err
			}
			children, err := w.ChildrenWithSize(dirNode.ID, "", 100)
			if err != nil {
				return err
			}
			for _, child := range children {
				if child.Node().Content != "" {
					t.Fatalf("ChildrenWithSize() leaked content for %s (%s)", child.Name, child.Kind)
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		listed, err := f.s.List(f.ctx, model.WorkspaceTarget{Path: "/analytics"}, "", 100)
		if err != nil {
			t.Fatal(err)
		}
		if len(listed) != 3 {
			t.Fatalf("expected 3 children in /analytics, got %d", len(listed))
		}
		for _, item := range listed {
			if item.Node.Content != "" {
				t.Fatalf("List() leaked content for %s (%s)", item.Path, item.Node.Kind)
			}
		}

		for _, kind := range []string{"directory", "document", "table", "dashboard"} {
			matches, err := f.s.FindNodesByKind(f.ctx, kind, "", 100)
			if err != nil {
				t.Fatalf("FindNodesByKind(%q) failed: %v", kind, err)
			}
			if len(matches) == 0 {
				t.Fatalf("FindNodesByKind(%q) returned 0 matches", kind)
			}
			for _, m := range matches {
				if m.Kind != kind {
					t.Fatalf("FindNodesByKind(%q) returned wrong kind %q", kind, m.Kind)
				}
			}
		}
		if _, err := f.s.FindNodesByKind(f.ctx, "unknown_kind", "", 10); err == nil {
			t.Fatalf("expected invalid_field for unknown kind")
		}

		nonAdminCtx := auth.WithPrincipal(t.Context(), auth.NewAPIKeyPrincipal(auth.APIKeyGrant{
			ID:            "ak_reader",
			WorkspaceRead: true,
		}))
		for _, q := range []string{"RevenueBoard", "pulseboard", "Pipeline"} {
			adminHits, err := f.s.Search(f.ctx, model.ContentSearch{Query: q})
			if err != nil {
				t.Fatalf("admin search %q failed: %v", q, err)
			}
			if !slices.ContainsFunc(adminHits.Items, func(it model.ContentSearchItem) bool {
				return it.Kind == "dashboard" && it.Path == "/analytics/RevenueBoard"
			}) {
				t.Fatalf("admin search %q did not match dashboard: %+v", q, adminHits.Items)
			}

			readerHits, err := f.s.Search(nonAdminCtx, model.ContentSearch{Query: q})
			if err != nil {
				t.Fatalf("non-admin search %q failed: %v", q, err)
			}
			if !slices.ContainsFunc(readerHits.Items, func(it model.ContentSearchItem) bool {
				return it.Kind == "dashboard" && it.Path == "/analytics/RevenueBoard"
			}) {
				t.Fatalf("non-admin default search %q did not match dashboard: %+v", q, readerHits.Items)
			}
		}
		explicitDashHits, err := f.s.Search(nonAdminCtx, model.ContentSearch{Query: "pulseboard", Kinds: []string{"dashboard"}})
		if err != nil || len(explicitDashHits.Items) != 1 || explicitDashHits.Items[0].Kind != "dashboard" {
			t.Fatalf("explicit dashboard kind search failed: %v %+v", err, explicitDashHits)
		}

		dashSpec.Description = "Updated pulseboard"
		updatedJSON, _ := json.Marshal(dashSpec)
		updRes, err := f.s.WriteFile(f.ctx, model.WorkspaceFileWrite{
			RequestID: uuid.NewV7().String(),
			Path:      "/analytics/RevenueBoard",
			Kind:      "dashboard",
			Content:   string(updatedJSON),
			IfMatch:   dashETag,
		})
		if err != nil || updRes.Status != "committed" {
			t.Fatalf("update dashboard failed: %v %+v", err, updRes)
		}
		dashETag = updRes.Items[0].ETag

		crossRes, err := f.s.WriteFile(f.ctx, model.WorkspaceFileWrite{
			RequestID: uuid.NewV7().String(),
			Path:      "/analytics/RevenueBoard",
			Kind:      "document",
			Content:   "hello",
			IfMatch:   dashETag,
		})
		if err == nil && crossRes.Status == "committed" {
			t.Fatalf("expected cross-kind write dashboard->document to fail")
		}

		bigPayload := `{"version":1,"description":"` + strings.Repeat("a", model.MaxDashboardSpecBytes) + `","widgets":[]}`
		bigRes, err := f.s.WriteFile(f.ctx, model.WorkspaceFileWrite{
			RequestID:   uuid.NewV7().String(),
			Path:        "/analytics/TooBig",
			Kind:        "dashboard",
			Content:     bigPayload,
			IfNoneMatch: "*",
		})
		if err == nil && bigRes.Status == "committed" {
			t.Fatalf("expected >256KiB dashboard to fail")
		}

		badRes, err := f.s.WriteFile(f.ctx, model.WorkspaceFileWrite{
			RequestID:   uuid.NewV7().String(),
			Path:        "/analytics/InvalidJSON",
			Kind:        "dashboard",
			Content:     `not-json`,
			IfNoneMatch: "*",
		})
		if err == nil && badRes.Status == "committed" {
			t.Fatalf("expected invalid JSON dashboard to fail")
		}

		patchUpdate := "*** Begin Patch\n*** Request ID: " + uuid.NewV7().String() + "\n*** Update File: /analytics/RevenueBoard\n*** If Match: " + dashETag + "\n@@\n-Updated\n+Hacked\n*** End Patch\n"
		patchRes, err := f.s.ApplyPatch(f.ctx, patchUpdate)
		if err == nil && patchRes.Status == "committed" {
			t.Fatalf("expected ApplyPatch update on dashboard to fail, got committed")
		}
		if patchRes.Items[0].Error == nil || patchRes.Items[0].Error.Code != "invalid_field" {
			t.Fatalf("expected invalid_field on dashboard patch update, got err=%v item=%+v", err, patchRes.Items[0])
		}
		editRes, err := f.s.EditDocument(f.ctx, model.WorkspaceDocumentEdit{
			RequestID: uuid.NewV7().String(),
			Path:      "/analytics/RevenueBoard",
			Edits:     []model.WorkspaceTextEdit{{OldText: "Updated", NewText: "X"}},
			IfMatch:   dashETag,
		})
		if err == nil && editRes.Status == "committed" {
			t.Fatalf("expected EditDocument on dashboard to fail")
		}

		tblRead := f.definition(tableID)
		f.fieldCommit(tableID, record{
			"requestID":        uuid.NewV7().String(),
			"ifDefinitionETag": tblRead.DefinitionETag,
			"ifTableMatch":     tblRead.TableETag,
			"ops":              []record{{"op": "dropTable"}},
		}, "")
		afterDrop, err := f.s.Read(f.ctx, model.WorkspaceTarget{Path: "/analytics/RevenueBoard"})
		if err != nil || afterDrop.Node.Kind != "dashboard" {
			t.Fatalf("dashboard should remain readable after backing table dropped: %v", err)
		}

		moveRes, err := f.s.Move(f.ctx, model.WorkspaceMove{
			RequestID:   uuid.NewV7().String(),
			Path:        "/analytics/RevenueBoard",
			IfMatch:     dashETag,
			Destination: "/analytics/ExecPulse",
		})
		if err != nil || moveRes.Status != "committed" {
			t.Fatalf("move dashboard failed: %v %+v", err, moveRes)
		}
		dashETag = moveRes.Items[0].ETag
		renamedHits, err := f.s.Search(f.ctx, model.ContentSearch{Query: "ExecPulse", Kinds: []string{"dashboard"}})
		if err != nil || len(renamedHits.Items) != 1 || renamedHits.Items[0].Title != "ExecPulse" {
			t.Fatalf("expected search index updated on rename, got %v %+v", err, renamedHits)
		}

		patchDelete := "*** Begin Patch\n*** Request ID: " + uuid.NewV7().String() + "\n*** Delete File: /analytics/ExecPulse\n*** If Match: " + dashETag + "\n*** End Patch\n"
		delRes, err := f.s.ApplyPatch(f.ctx, patchDelete)
		if err != nil || delRes.Status != "committed" {
			t.Fatalf("expected ApplyPatch delete on dashboard to succeed, got err=%v res=%+v", err, delRes)
		}
		afterDelHits, err := f.s.Search(f.ctx, model.ContentSearch{Query: "ExecPulse", Kinds: []string{"dashboard"}})
		if err != nil || len(afterDelHits.Items) != 0 {
			t.Fatalf("expected search index cleaned on dashboard delete, got %v %+v", err, afterDelHits)
		}

		subCreate, err := f.s.WriteFile(f.ctx, model.WorkspaceFileWrite{
			RequestID:   uuid.NewV7().String(),
			Path:        "/dashdir/SubBoard",
			Kind:        "dashboard",
			Content:     `{"version":1,"description":"Subtree board unique42","widgets":[]}`,
			IfNoneMatch: "*",
		})
		if err != nil || subCreate.Status != "committed" {
			t.Fatalf("create subtree dashboard failed: %v %+v", err, subCreate)
		}
		dirView, err := f.s.Read(f.ctx, model.WorkspaceTarget{Path: "/dashdir"})
		if err != nil {
			t.Fatal(err)
		}
		preview, _, err := f.s.DeleteSubtree(f.ctx, model.WorkspaceSubtreeDelete{
			NodeID:       dirView.Node.ID,
			ExpectedPath: "/dashdir",
			Preview:      true,
		}, "")
		if err != nil || preview == nil || preview.Count != 2 {
			t.Fatalf("subtree preview failed: %v %+v", err, preview)
		}
		_, subDelRes, err := f.s.DeleteSubtree(f.ctx, model.WorkspaceSubtreeDelete{
			NodeID:       dirView.Node.ID,
			ExpectedPath: "/dashdir",
			IfMatch:      preview.ETag,
		}, uuid.NewV7().String())
		if err != nil || subDelRes.Status != "committed" {
			t.Fatalf("subtree delete failed: %v %+v", err, subDelRes)
		}
		subHits, err := f.s.Search(f.ctx, model.ContentSearch{Query: "unique42", Kinds: []string{"dashboard"}})
		if err != nil || len(subHits.Items) != 0 {
			t.Fatalf("expected subtree search cleanup, got %v %+v", err, subHits)
		}
	})
}

func TestWave4NativeQuarterDateTrunc(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		if err := store.WorkspaceWrite(f.ctx, func(w *db.WorkspaceTx) error {
			_, err := w.CreateNode("/quarter", "directory", "")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		tableID, def := f.table("/quarter/Deals", `{
			"name": "Deals",
			"fields": [
				{"name": "Deal", "kind": "text", "primary": true},
				{"name": "Amount", "kind": "number"},
				{"name": "Owner", "kind": "text"},
				{"name": "ClosedDate", "kind": "date"},
				{"name": "OccurredAt", "kind": "date", "config": {"withTime": true}}
			]
		}`)
		closedFID := string(def.Fields[3].ID)
		occFID := string(def.Fields[4].ID)
		rows := []record{
			{"Deal": "Jan-1", "Amount": 10, "Owner": "alice", "ClosedDate": "2026-01-15", "OccurredAt": "2026-01-15T12:00:00Z"},
		}
		for i := range 9 {
			owner := "alice"
			if i >= 4 {
				owner = "bob"
			}
			rows = append(rows, record{
				"Deal":       "Feb-" + string(rune('1'+i)),
				"Amount":     20,
				"Owner":      owner,
				"ClosedDate": "2026-02-10",
				"OccurredAt": "2026-02-10T12:00:00Z",
			})
		}
		rows = append(rows,
			record{"Deal": "Apr-1", "Amount": 100, "Owner": "alice", "ClosedDate": "2026-04-01", "OccurredAt": "2026-04-01T02:00:00Z"},
			record{"Deal": "Oct-1", "Amount": 50, "Owner": "carol", "ClosedDate": "2026-10-20", "OccurredAt": "2026-10-20T18:00:00Z"},
		)
		mustStatus(t, f.batch("", insert(tableID, rows...)), "")

		dateOnlyRes := f.stats(tableID, record{
			"groupBy": []record{{"field": "ClosedDate", "dateTrunc": "quarter"}},
			"aggregate": []record{
				{"name": "cnt", "op": "count"},
				{"name": "total", "op": "sum", "field": "Amount"},
				{"name": "avgAmt", "op": "avg", "field": "Amount"},
				{"name": "distinctOwners", "op": "countDistinct", "field": "Owner"},
				{"name": "minAmt", "op": "min", "field": "Amount"},
				{"name": "maxAmt", "op": "max", "field": "Amount"},
			},
			"orderBy": []record{{"field": "ClosedDate", "source": "group"}},
		})
		if len(dateOnlyRes.Items) != 3 {
			t.Fatalf("expected 3 date-only quarter buckets, got %+v", dateOnlyRes.Items)
		}
		q1 := dateOnlyRes.Items[0]
		q1Group := q1["group"].(map[string]jsontext.Value)
		if string(q1Group[closedFID]) != `"2026-Q1"` {
			t.Fatalf("expected 2026-Q1 key, got %+v", q1Group)
		}
		if q1["cnt"] != float64(10) || q1["total"] != float64(190) || q1["avgAmt"] != float64(19) || q1["distinctOwners"] != float64(2) || q1["minAmt"] != float64(10) || q1["maxAmt"] != float64(20) {
			t.Fatalf("unexpected Q1 quarter aggregates (must compute avg=19 and countDistinct=2 at quarter granularity): %+v", q1)
		}
		q2Group := dateOnlyRes.Items[1]["group"].(map[string]jsontext.Value)
		q4Group := dateOnlyRes.Items[2]["group"].(map[string]jsontext.Value)
		if string(q2Group[closedFID]) != `"2026-Q2"` || string(q4Group[closedFID]) != `"2026-Q4"` {
			t.Fatalf("unexpected subsequent quarter keys: %+v", dateOnlyRes.Items)
		}

		nyRes := f.stats(tableID, record{
			"groupBy": []record{{"field": "OccurredAt", "dateTrunc": "quarter", "timezone": "America/New_York"}},
			"aggregate": []record{
				{"name": "cnt", "op": "count"},
				{"name": "avgAmt", "op": "avg", "field": "Amount"},
				{"name": "distinctOwners", "op": "countDistinct", "field": "Owner"},
			},
			"orderBy": []record{{"field": "OccurredAt", "source": "group"}},
		})
		if len(nyRes.Items) != 2 {
			t.Fatalf("expected 2 America/New_York quarter buckets (2026-04-01T02:00:00Z is 2026-03-31 22:00 EDT in Q1), got %+v", nyRes.Items)
		}
		nyQ1 := nyRes.Items[0]["group"].(map[string]jsontext.Value)
		nyQ4 := nyRes.Items[1]["group"].(map[string]jsontext.Value)
		if string(nyQ1[occFID]) != `"2026-Q1"` || nyRes.Items[0]["cnt"] != float64(11) || nyRes.Items[0]["distinctOwners"] != float64(2) {
			t.Fatalf("unexpected NY Q1 bucket: %+v", nyRes.Items[0])
		}
		if string(nyQ4[occFID]) != `"2026-Q4"` || nyRes.Items[1]["cnt"] != float64(1) {
			t.Fatalf("unexpected NY Q4 bucket: %+v", nyRes.Items[1])
		}
	})
}
