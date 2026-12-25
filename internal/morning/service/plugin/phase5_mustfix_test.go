package plugin

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestPhase5MustFixM1M2M3BoardConvertSafetyAndRuntimeSymbols(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		fixture := setup(t, handle)
		fixture.service.SetAutoApprove(false)
		chatCtx := interactiveChatCtx(fixture.ctx, "chat_m1m2m3")

		created, err := fixture.service.CreateLocal(chatCtx, PluginCreateInput{
			Name:       "m1-board",
			Title:      "M1 Board",
			Visibility: model.PluginVisibilityAdmin,
			UI: &model.PluginUI{
				Pages: []model.PluginUIPage{
					{ID: "main", Title: "Main Board", Board: "board.json"},
				},
			},
			Files: map[string]string{
				"board.json": `{"version":1,"widgets":[]}`,
			},
		})
		if err != nil {
			t.Fatalf("CreateLocal m1-board: %v", err)
		}

		manifestPath := filepath.Join(created.DirPath, "plugin.json")
		rawManifest, err := os.ReadFile(manifestPath)
		if err != nil {
			t.Fatal(err)
		}
		escalated := strings.Replace(string(rawManifest), `"admin"`, `"workspace"`, 1)
		if escalated == string(rawManifest) {
			t.Fatalf("expected visibility admin in manifest: %s", rawManifest)
		}
		if err := os.WriteFile(manifestPath, []byte(escalated), 0o644); err != nil {
			t.Fatal(err)
		}

		if _, err := fixture.service.GetBoard(fixture.ctx, created.Package, "main"); !errors.Is(err, ErrApprovalRequired) {
			t.Fatalf("M1: expected ErrApprovalRequired from GetBoard after unapproved visibility escalation, got %v", err)
		}
		if _, err := fixture.service.ConvertBoardToCode(fixture.ctx, created.Package, "main"); !errors.Is(err, ErrApprovalRequired) {
			t.Fatalf("M1: ConvertBoardToCode must reject unapproved escalation, got %v", err)
		}

		fixture.service.SetAutoApprove(true)
		createdM2, err := fixture.service.CreateLocal(chatCtx, PluginCreateInput{
			Name:  "m2-collide",
			Title: "M2 Collide",
			UI: &model.PluginUI{
				Pages: []model.PluginUIPage{
					{ID: "other1", Title: "Other 1", Entry: "index.html"},
					{ID: "other2", Title: "Other 2", Entry: "pages/main.html"},
					{ID: "main", Title: "Board Main", Board: "board.json"},
				},
			},
			Templates: []string{"tables/summary.data"},
			ConfigSchema: jsontext.Value(`{
				"type": "object",
				"properties": {
					"srcTable": {
						"type": "object",
						"title": "Source",
						"format": "morning-table",
						"x-morning-access": "read",
						"x-morning-public": true
					}
				}
			}`),
			Files: map[string]string{
				"index.html":          `<!doctype html><html><body>KEEP_OTHER_1</body></html>`,
				"pages/main.html":     `<!doctype html><html><body>KEEP_OTHER_2</body></html>`,
				"tables/summary.data": `{"name":"Summary","fields":[{"name":"Title","kind":"text","primary":true}]}`,
				"board.json": `{
					"version": 1,
					"widgets": [
						{"id": "w_kpi", "type": "kpi", "title": "Count", "span": 6, "op": "count", "tableID": {"$config": "srcTable"}},
						{"id": "w_tbl", "type": "table", "title": "Rows", "span": 12, "viewID": "view_custom", "tableID": {"$template": "tables/summary.data"}}
					]
				}`,
			},
		})
		if err != nil {
			t.Fatalf("CreateLocal m2-collide: %v", err)
		}

		conv, err := fixture.service.ConvertBoardToCode(fixture.ctx, createdM2.Package, "main")
		if err != nil {
			t.Fatalf("M2/M3 ConvertBoardToCode: %v", err)
		}
		if conv.Entry != "pages/main-2.html" {
			t.Fatalf("M2: expected unused entry pages/main-2.html, got %q", conv.Entry)
		}
		other1, _ := os.ReadFile(filepath.Join(createdM2.DirPath, "index.html"))
		other2, _ := os.ReadFile(filepath.Join(createdM2.DirPath, "pages/main.html"))
		if !strings.Contains(string(other1), "KEEP_OTHER_1") || !strings.Contains(string(other2), "KEEP_OTHER_2") {
			t.Fatalf("M2: existing page HTML was overwritten")
		}

		convertedHTML, err := os.ReadFile(filepath.Join(createdM2.DirPath, conv.Entry))
		if err != nil {
			t.Fatal(err)
		}
		htmlStr := string(convertedHTML)
		if !strings.Contains(htmlStr, `"$config":"srcTable"`) || !strings.Contains(htmlStr, `"$template":"tables/summary.data"`) {
			t.Fatalf("M3: converted HTML must preserve symbolic references, got: %s", htmlStr)
		}
		if hardcodedNodeIDPattern.MatchString(htmlStr) {
			t.Fatalf("M3: converted HTML must not hardcode concrete node IDs")
		}
		if strings.Contains(htmlStr, `as: "v"`) || !strings.Contains(htmlStr, `name: "value"`) || !strings.Contains(htmlStr, `stats.items`) || !strings.Contains(htmlStr, `win.items`) || !strings.Contains(htmlStr, `view: widget.viewID`) {
			t.Fatalf("M3: converted HTML missing expected stats/window wire contract (name/items/view)")
		}

		viewCfg, err := fixture.service.ViewConfig(fixture.ctx, createdM2.Package)
		if err != nil {
			t.Fatalf("M3 ViewConfig: %v", err)
		}
		if viewCfg.Templates["tables/summary.data"] == "" {
			t.Fatalf("M3: expected ViewConfig.Templates to expose template table node ID, got %+v", viewCfg)
		}

		hardcodedID := string(base.NewWorkspaceNodeID())
		if err := os.WriteFile(filepath.Join(createdM2.DirPath, "index.html"), []byte(`<!doctype html><html><body>`+hardcodedID+`</body></html>`), 0o644); err != nil {
			t.Fatal(err)
		}
		expRes, err := fixture.service.ExportPackage(fixture.ctx, createdM2.Package, "json")
		if err != nil {
			t.Fatalf("M3 ExportPackage: %v", err)
		}
		if !slicesContainsSubstring(expRes.Warnings, hardcodedID) {
			t.Fatalf("M3: expected export warning for hardcoded node ID %s in code file, got %+v", hardcodedID, expRes.Warnings)
		}
	})
}

func TestPhase5MustFixM4M5M6ExportRelationsColumnsAndDefaultScrub(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f1 := setup(t, handle)
		f1.service.SetAutoApprove(true)
		wsCtx1 := auth.WithPrincipal(f1.ctx, &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true})

		relBundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name: "rel-templates", Description: "Test fixture",
				Version:   "1.0.0",
				Templates: []string{"tasks.data", "people.data"},
				ConfigSchema: jsontext.Value(`{
					"type": "object",
					"properties": {
						"crmTable": {
							"type": "object",
							"title": "CRM",
							"format": "morning-table",
							"x-morning-access": "read",
							"default": {"table": "node_01k00000000000000000000000"}
						},
						"weeklyGoal": {
							"type": "number",
							"default": 20
						}
					}
				}`),
				Config: jsontext.Value(`{"weeklyGoal": 20}`),
			},
			Files: map[string][]byte{
				"tasks.data":  []byte(`{"name":"Tasks","fields":[{"name":"Title","kind":"text","primary":true},{"name":"People","kind":"relation","config":{"table":{"template":"people.data"},"multiple":true}}]}`),
				"people.data": []byte(`{"name":"People","fields":[{"name":"Name","kind":"text","primary":true},{"name":"Tasks","kind":"relation","config":{"table":{"template":"tasks.data"}}}]}`),
			},
		}
		if _, err := f1.service.Install(f1.ctx, relBundle, ""); err != nil {
			t.Fatalf("M4 install source: %v", err)
		}
		expRel, err := f1.service.ExportPackage(f1.ctx, "rel-templates", "json")
		if err != nil {
			t.Fatalf("M4 ExportPackage: %v", err)
		}
		if !strings.Contains(string(expRel.Bundle.Files["tasks.data"]), `{"template":"people.data"}`) ||
			!strings.Contains(string(expRel.Bundle.Files["people.data"]), `{"template":"tasks.data"}`) {
			t.Fatalf("M4: expected sibling relation template syntax, got tasks=%s people=%s", expRel.Bundle.Files["tasks.data"], expRel.Bundle.Files["people.data"])
		}
		if strings.Contains(string(expRel.Bundle.Manifest.ConfigSchema), "node_01k00000000000000000000000") {
			t.Fatalf("M6: resource binding default leaked in configSchema: %s", expRel.Bundle.Manifest.ConfigSchema)
		}
		if !strings.Contains(string(expRel.Bundle.Manifest.ConfigSchema), `"default":20`) || !strings.Contains(string(expRel.Bundle.Manifest.Config), `"weeklyGoal":20`) {
			t.Fatalf("M6: ordinary weeklyGoal default should be preserved: schema=%s config=%s", expRel.Bundle.Manifest.ConfigSchema, expRel.Bundle.Manifest.Config)
		}

		databasetest.RunBackends(t, func(t *testing.T, handle2 *database.Handle) {
			f2 := setup(t, handle2)
			if _, err := f2.service.Install(f2.ctx, expRel.Bundle, ""); err != nil {
				t.Fatalf("M4: bidirectional exported package failed to install on clean instance: %v", err)
			}
		})

		tbl1Res, err := f1.workspace.CreateTable(wsCtx1, jsontext.Value(`{
			"path": "/data/scores.data",
			"fields": [
				{"name": "Item", "kind": "text", "primary": true},
				{"name": "Score", "kind": "number"},
				{"name": "Stage", "kind": "select", "config": {"options": [{"name": "Open"}, {"name": "Won"}]}}
			]
		}`), "")
		if err != nil {
			t.Fatalf("M5 CreateTable scores: %v", err)
		}
		tbl1ID := tbl1Res.Items[0].NodeID
		var scoreFldID, stageFldID string
		if err := f1.store.WorkspaceRead(f1.ctx, func(tx *db.WorkspaceTx) error {
			defRow, dErr := tx.Definition(tbl1ID)
			if dErr != nil {
				return dErr
			}
			def, decErr := defRow.Definition.Decode[model.TableDefinition]()
			if decErr != nil {
				return decErr
			}
			for _, fld := range def.Fields {
				if fld.Name == "Score" {
					scoreFldID = string(fld.ID)
				}
				if fld.Name == "Stage" {
					stageFldID = string(fld.ID)
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		var legacyID base.WorkspaceNodeID
		if err := f1.store.WorkspaceWrite(f1.ctx, func(tx *db.WorkspaceTx) error {
			content := `{
				"version": 1,
				"widgets": [
					{
						"id": "w_sum",
						"type": "bar",
						"title": "Score by Stage",
						"span": 6,
						"op": "sum",
						"tableID": "` + string(tbl1ID) + `",
						"fieldID": "` + scoreFldID + `",
						"groupByFieldID": "` + stageFldID + `",
						"filter": {"field": "` + stageFldID + `", "op": "isNotEmpty"}
					},
					{
						"id": "w_tbl",
						"type": "table",
						"title": "Score Table",
						"span": 6,
						"tableID": "` + string(tbl1ID) + `",
						"viewID": "view_01k00000000000000000000001"
					}
				]
			}`
			n, cErr := tx.CreateNode("/Score Legacy", "dashboard", content)
			if cErr != nil {
				return cErr
			}
			legacyID = n.ID
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		mig, err := f1.service.MigrateLegacyDashboard(f1.ctx, legacyID, "score-migrated")
		if err != nil {
			t.Fatalf("M5 MigrateLegacyDashboard: %v", err)
		}
		expMig, err := f1.service.ExportPackage(f1.ctx, mig.Name, "json")
		if err != nil {
			t.Fatalf("M5 ExportPackage migrated: %v", err)
		}
		exportedBoard := string(expMig.Bundle.Files["board.json"])
		if strings.Contains(exportedBoard, scoreFldID) || strings.Contains(exportedBoard, stageFldID) {
			t.Fatalf("M5: exported migrated board still contains old field IDs: %s", exportedBoard)
		}
		if !strings.Contains(exportedBoard, `"field":"Score"`) || !strings.Contains(exportedBoard, `"field":"Stage"`) {
			t.Fatalf("M5: expected generalized field names Score and Stage in exported board: %s", exportedBoard)
		}
		if !slicesContainsSubstring(expMig.Warnings, "view_01k00000000000000000000001") {
			t.Fatalf("M5: expected warning for non-portable viewID, got %+v", expMig.Warnings)
		}

		databasetest.RunBackends(t, func(t *testing.T, handle2 *database.Handle) {
			f2 := setup(t, handle2)
			wsCtx2 := auth.WithPrincipal(f2.ctx, &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true})
			if _, err := f2.service.Install(f2.ctx, expMig.Bundle, ""); err != nil {
				t.Fatalf("M5 install migrated export on instance 2: %v", err)
			}
			tbl2Res, err := f2.workspace.CreateTable(wsCtx2, jsontext.Value(`{
				"path": "/data/scores-v2.data",
				"fields": [
					{"name": "Item", "kind": "text", "primary": true},
					{"name": "Score", "kind": "number"},
					{"name": "Stage", "kind": "select", "config": {"options": [{"name": "Open"}]}}
				]
			}`), "")
			if err != nil {
				t.Fatal(err)
			}
			tbl2ID := tbl2Res.Items[0].NodeID
			var score2ID, stage2ID string
			_ = f2.store.WorkspaceRead(f2.ctx, func(tx *db.WorkspaceTx) error {
				defRow, _ := tx.Definition(tbl2ID)
				def, _ := defRow.Definition.Decode[model.TableDefinition]()
				for _, fld := range def.Fields {
					if fld.Name == "Score" {
						score2ID = string(fld.ID)
					}
					if fld.Name == "Stage" {
						stage2ID = string(fld.ID)
					}
				}
				return nil
			})
			cfg2, err := f2.service.GetConfig(f2.ctx, mig.Name)
			if err != nil {
				t.Fatal(err)
			}
			patchRaw, _ := json.Marshal(map[string]any{"table1": map[string]any{"table": string(tbl2ID)}})
			if _, err := f2.service.PatchConfig(f2.ctx, mig.Name, model.PluginConfigPatch{
				Config:               jsontext.Value(patchRaw),
				IfMatchConfigVersion: cfg2.ConfigVersion,
			}); err != nil {
				t.Fatal(err)
			}
			board2, err := f2.service.GetBoard(f2.ctx, mig.Name, "main")
			if err != nil {
				t.Fatal(err)
			}
			if board2.BindingRequired || !strings.Contains(string(board2.ResolvedBoard), score2ID) || !strings.Contains(string(board2.ResolvedBoard), stage2ID) {
				t.Fatalf("M5: expected instance 2 board to resolve Score=%s Stage=%s, got %+v", score2ID, stage2ID, board2)
			}
		})
	})
}

func TestPhase5MustFixM8M9M11BindingEscalationBoardSearchAndInUse(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		fixture := setup(t, handle)
		fixture.service.SetAutoApprove(true)
		wsCtx := auth.WithPrincipal(fixture.ctx, &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true})
		chatCtx := interactiveChatCtx(fixture.ctx, "chat_m8m9m11")

		tblRes, err := fixture.workspace.CreateTable(wsCtx, jsontext.Value(`{
			"path": "/data/m8.data",
			"fields": [{"name": "Name", "kind": "text", "primary": true}]
		}`), "")
		if err != nil {
			t.Fatal(err)
		}
		tableID := string(tblRes.Items[0].NodeID)

		created, err := fixture.service.CreateLocal(chatCtx, PluginCreateInput{
			Name:       "m8-board",
			Title:      "M8 Board",
			Visibility: model.PluginVisibilityWorkspace,
			UI: &model.PluginUI{
				Pages: []model.PluginUIPage{{ID: "main", Title: "Operations Overview", Board: "board.json"}},
			},
			ConfigSchema: jsontext.Value(`{
				"type": "object",
				"required": ["t"],
				"properties": {
					"t": {
						"type": "object",
						"title": "Table",
						"format": "morning-table",
						"x-morning-access": "read",
						"x-morning-public": true
					}
				}
			}`),
			Files: map[string]string{
				"board.json": `{"version":1,"description":"Shared workspace KPI board","widgets":[{"id":"w1","type":"kpi","title":"Weekly Rollup","span":6,"op":"count","tableID":{"$config":"t"}}]}`,
			},
		})
		if err != nil {
			t.Fatal(err)
		}

		cfg, err := fixture.service.GetConfig(fixture.ctx, created.Package)
		if err != nil {
			t.Fatal(err)
		}
		patchRaw, _ := json.Marshal(map[string]any{"t": map[string]any{"table": tableID}})
		if _, err := fixture.service.PatchConfig(fixture.ctx, created.Package, model.PluginConfigPatch{
			Config:               jsontext.Value(patchRaw),
			IfMatchConfigVersion: cfg.ConfigVersion,
		}); err != nil {
			t.Fatal(err)
		}

		resRead, err := fixture.service.GetBoard(fixture.ctx, created.Package, "main")
		if err != nil || resRead.BindingRequired {
			t.Fatalf("M8: expected bound read board, got %+v err=%v", resRead, err)
		}

		manifestPath := filepath.Join(created.DirPath, "plugin.json")
		rawManifest, err := os.ReadFile(manifestPath)
		if err != nil {
			t.Fatal(err)
		}
		upgraded := strings.Replace(string(rawManifest), `"x-morning-access":"read"`, `"x-morning-access":"write"`, 1)
		if err := os.WriteFile(manifestPath, []byte(upgraded), 0o644); err != nil {
			t.Fatal(err)
		}

		resEscalated, err := fixture.service.GetBoard(fixture.ctx, created.Package, "main")
		if err != nil {
			t.Fatalf("M8 GetBoard after schema update: %v", err)
		}
		if resEscalated.BindingRequired {
			t.Fatalf("v6 declarative board config should resolve without legacy binding confirmation, got %+v", resEscalated)
		}

		adminOnlyBoard := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name: "admin-only-board", Description: "Test fixture",
				Version:    "1.0.0",
				Visibility: model.PluginVisibilityAdmin,
				UI: &model.PluginUI{
					Pages: []model.PluginUIPage{{ID: "secret", Title: "Admin Board", Board: "board.json"}},
				},
			},
			Files: map[string][]byte{
				"board.json": []byte(`{"version":1,"widgets":[{"id":"ws","type":"kpi","title":"Confidential Revenue","span":6}]}`),
			},
		}
		if _, err := fixture.service.Install(fixture.ctx, adminOnlyBoard, ""); err != nil {
			t.Fatal(err)
		}

		viewerCtx := auth.WithPrincipal(context.Background(), &auth.Principal{
			Subject:       "viewer-key",
			Kind:          auth.APIKey,
			APIKeyID:      "viewer-key",
			WorkspaceRead: true,
		})
		searchVisible, err := fixture.workspace.Search(viewerCtx, model.ContentSearch{Query: "Weekly Rollup"})
		if err != nil {
			t.Fatalf("M9 viewer workspace search: %v", err)
		}
		if len(searchVisible.Items) != 1 || searchVisible.Items[0].Reference != "/plugins/m8-board/main" || searchVisible.Items[0].Kind != "dashboard" {
			t.Fatalf("M9: expected workspace board search hit /plugins/m8-board/main, got %+v", searchVisible.Items)
		}
		searchHidden, err := fixture.workspace.Search(viewerCtx, model.ContentSearch{Query: "Confidential Revenue"})
		if err != nil {
			t.Fatalf("M9 viewer hidden search: %v", err)
		}
		if len(searchHidden.Items) != 0 {
			t.Fatalf("M9: non-admin must not see admin-only board in workspace search, got %+v", searchHidden.Items)
		}

		autoBundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "m11-auto",
				Version:     "1.0.0",
				Description: "M11 automation test",
				Tools: map[string]model.PluginTool{
					"tick": {Script: "fn.js", Description: "Tick", ReadOnly: true, InputSchema: jsontext.Value(`{"type":"object"}`), OutputSchema: jsontext.Value(`{"type":"object"}`)},
				},
				Automation: &model.PluginAutomationBundle{Rules: []model.PluginAutomationRule{{
					Key:             "hourly",
					Name:            "Hourly",
					Trigger:         "interval",
					IntervalSeconds: 3600,
					Action:          model.PluginAutomationAction{Kind: "tool", Tool: "tick"},
				}}},
			},
			Files: map[string][]byte{"fn.js": []byte(`export default () => ({ ok: true });`)},
		}
		if _, err := fixture.service.Install(fixture.ctx, autoBundle, ""); err != nil {
			t.Fatal(err)
		}

		assessBefore, err := fixture.service.AssessPluginToolApproval(fixture.ctx, "plugin.control", jsontext.Value(`{"op":"disable","name":"m11-auto"}`))
		if err != nil {
			t.Fatalf("M11 AssessPluginToolApproval: %v", err)
		}
		if !assessBefore.RequiresApproval || !strings.Contains(string(assessBefore.InUse), `"activeAutomations":1`) {
			t.Fatalf("M11: expected pre-op approval with activeAutomations=1, got %+v", assessBefore)
		}

		if err := fixture.service.SetEnabled(fixture.ctx, "m11-auto", false); err != nil {
			t.Fatal(err)
		}
		usageDisabled, err := fixture.service.InUse(fixture.ctx, "m11-auto")
		if err != nil {
			t.Fatal(err)
		}
		if usageDisabled.ActiveAutomations != 0 {
			t.Fatalf("M11: disabled plugin must report 0 activeAutomations, got %+v", usageDisabled)
		}
		list, err := fixture.service.ManagementList(fixture.ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range list {
			if item.Name == "m11-auto" && (item.InUse == nil || item.InUse.ActiveAutomations != 0) {
				t.Fatalf("M11: ManagementList disabled plugin must report 0 activeAutomations, got %+v", item.InUse)
			}
		}
	})
}

func slicesContainsSubstring(items []string, needle string) bool {
	for _, s := range items {
		if strings.Contains(s, needle) {
			return true
		}
	}
	return false
}
