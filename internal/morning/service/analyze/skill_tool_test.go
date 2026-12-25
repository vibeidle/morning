package analyze_test

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"testing"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	aiservice "github.com/vibeidle/morning/internal/morning/service/ai"
	"github.com/vibeidle/morning/internal/morning/service/analyze"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
)

func TestAnalyzeSummarySkillTableQueryCursorPaginationAndReportConflict(t *testing.T) {
	t.Parallel()
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := morningtool.WithAccess(t.Context(), morningtool.Access{
			Subject:    auth.LocalAdmin,
			Management: true,
		})
		ai := aiservice.New(store, nil, nil, nil)
		ws := workspace.New(store, nil)
		svc := analyze.New(nil, nil, nil, ws, nil, ai)
		if err := svc.EnsureDefaultSkills(ctx); err != nil {
			t.Fatalf("EnsureDefaultSkills: %v", err)
		}
		skill, err := ai.Skill(ctx, analyze.SkillAnalyzeSummaryID)
		if err != nil {
			t.Fatalf("read skill: %v", err)
		}
		if strings.Contains(skill.Content, `"after"`) || !strings.Contains(skill.Content, `"cursor"`) {
			t.Fatalf("analyze-summary skill must instruct table.query pagination with cursor, not after")
		}

		entries := map[string]agenttool.Entry{}
		for _, e := range morningtool.WorkspaceEntries(morningtool.APIKeyAccounts(nil), ws) {
			entries[e.Definition.ID] = e
		}
		invoke := func(id string, args any) (string, error) {
			entry, ok := entries[id]
			if !ok {
				t.Fatalf("tool %s not registered", id)
			}
			raw, err := json.Marshal(args)
			if err != nil {
				t.Fatalf("marshal %s args: %v", id, err)
			}
			schema, err := agenttool.CompileSchema(entry.Definition.InputSchema)
			if err != nil {
				t.Fatalf("compile %s schema: %v", id, err)
			}
			if err := agenttool.ValidateJSON(schema, jsontext.Value(raw)); err != nil {
				return "", err
			}
			return entry.Execute(ctx, agenttool.ResolvedTool{ID: id}, raw)
		}

		const ledgerPath = "/collections/demo/Analysis Log"
		if _, err := invoke("table.create", map[string]any{
			"table": ledgerPath,
			"fields": []map[string]any{
				{"name": "start", "kind": "text", "primary": true},
				{"name": "end", "kind": "text"},
				{"name": "topic", "kind": "text"},
				{"name": "reportPath", "kind": "text"},
			},
		}); err != nil {
			t.Fatalf("table.create: %v", err)
		}
		if _, err := invoke("table.upsert", map[string]any{
			"table": ledgerPath,
			"rows": []map[string]any{
				{"start": "2026-12-01", "end": "2026-12-03", "topic": "Window 1", "reportPath": "/collections/demo/2026-12-03_Report"},
				{"start": "2026-12-04", "end": "2026-12-06", "topic": "Window 2", "reportPath": "/collections/demo/2026-12-06_Report"},
			},
		}); err != nil {
			t.Fatalf("table.upsert: %v", err)
		}

		rawPage1, err := invoke("table.query", map[string]any{
			"table": ledgerPath,
			"limit": 1,
		})
		if err != nil {
			t.Fatalf("table.query page 1: %v", err)
		}
		var page1 model.RowsPage
		if err := json.Unmarshal([]byte(rawPage1), &page1); err != nil {
			t.Fatalf("unmarshal page 1: %v", err)
		}
		if len(page1.Items) != 1 || !page1.Pagination.HasMoreAfter || page1.Pagination.AfterCursor == "" {
			t.Fatalf("unexpected page 1: items=%d pagination=%+v", len(page1.Items), page1.Pagination)
		}

		if _, err := invoke("table.query", map[string]any{
			"table": ledgerPath,
			"limit": 1,
			"after": page1.Pagination.AfterCursor,
		}); err == nil {
			t.Fatalf("expected table.query schema to reject unknown parameter 'after'")
		}

		rawPage2, err := invoke("table.query", map[string]any{
			"table":  ledgerPath,
			"limit":  1,
			"cursor": page1.Pagination.AfterCursor,
		})
		if err != nil {
			t.Fatalf("table.query page 2 with cursor: %v", err)
		}
		var page2 model.RowsPage
		if err := json.Unmarshal([]byte(rawPage2), &page2); err != nil {
			t.Fatalf("unmarshal page 2: %v", err)
		}
		if len(page2.Items) != 1 || page2.Pagination.HasMoreAfter {
			t.Fatalf("unexpected page 2: items=%d pagination=%+v", len(page2.Items), page2.Pagination)
		}
		if page2.Items[0].RowID == page1.Items[0].RowID {
			t.Fatalf("page 2 returned duplicate row %s", page2.Items[0].RowID)
		}

		const reportPath = "/collections/demo/2026-12-08_Report"
		rawWrite1, err := invoke("doc.write", map[string]any{
			"path":    reportPath,
			"content": "# Existing Report\nOriginal body.",
		})
		if err != nil {
			t.Fatalf("doc.write initial: %v", err)
		}
		var receipt1 struct {
			Status    string `json:"status"`
			Committed bool   `json:"committed"`
		}
		if err := json.Unmarshal([]byte(rawWrite1), &receipt1); err != nil || !receipt1.Committed {
			t.Fatalf("initial doc.write did not commit: %s (%v)", rawWrite1, err)
		}
		rawConflict, err := invoke("doc.write", map[string]any{
			"path":    reportPath,
			"content": "# Overwrite Without IfMatch",
		})
		if err != nil {
			t.Fatalf("doc.write conflict call errored: %v", err)
		}
		var conflictReceipt struct {
			Status    string `json:"status"`
			Committed bool   `json:"committed"`
		}
		if err := json.Unmarshal([]byte(rawConflict), &conflictReceipt); err != nil {
			t.Fatalf("unmarshal conflict receipt: %v", err)
		}
		if conflictReceipt.Committed || conflictReceipt.Status != "failed" {
			t.Fatalf("expected failed uncommitted doc.write receipt on key conflict, got: %s", rawConflict)
		}
	})
}
