package plugin

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestPhase5BoardCRUDImmutabilityConvertAndMigrate(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		fixture := setup(t, handle)
		pub := &recordingPublisher{}
		fixture.service.SetPublisher(pub)
		chatCtx := interactiveChatCtx(fixture.ctx, "chat_phase5_board")

		wsCtx := auth.WithPrincipal(fixture.ctx, &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true})
		tblRes, err := fixture.workspace.CreateTable(wsCtx, jsontext.Value(`{
			"path": "/data/projects.data",
			"fields": [
				{"name": "Title", "kind": "text", "primary": true},
				{"name": "Score", "kind": "number"}
			]
		}`), "")
		if err != nil {
			t.Fatalf("CreateTable projects: %v", err)
		}
		projectsTableID := string(tblRes.Items[0].NodeID)

		boardJSON := `{
			"version": 1,
			"description": "Ops board",
			"widgets": [
				{
					"id": "w_kpi",
					"type": "kpi",
					"title": "Projects Count",
					"span": 4,
					"op": "count",
					"tableID": {"$config": "projectsTable"}
				},
				{
					"id": "w_tpl",
					"type": "bar",
					"title": "Weekly Rollup",
					"span": 8,
					"op": "count",
					"tableID": {"$template": "tables/summary.data"}
				}
			]
		}`
		tplJSON := `{"name":"Summary","fields":[{"name":"Week","kind":"text","primary":true},{"name":"Total","kind":"number"}]}`

		created, err := fixture.service.CreateLocal(chatCtx, PluginCreateInput{
			Name:  "ops-board",
			Title: "Ops Board",
			UI: &model.PluginUI{
				Pages: []model.PluginUIPage{
					{ID: "main", Title: "Ops Board", Board: "board.json"},
				},
			},
			Templates: []string{"tables/summary.data"},
			ConfigSchema: jsontext.Value(`{
				"type": "object",
				"required": ["projectsTable"],
				"properties": {
					"projectsTable": {
						"type": "object",
						"title": "Projects Table",
						"format": "morning-table",
						"x-morning-access": "read",
						"x-morning-public": true
					}
				}
			}`),
			Files: map[string]string{
				"board.json":          boardJSON,
				"tables/summary.data": tplJSON,
			},
		})
		if err != nil {
			t.Fatalf("CreateLocal board plugin: %v", err)
		}

		resBefore, err := fixture.service.GetBoard(fixture.ctx, created.Package, "main")
		if err != nil {
			t.Fatalf("GetBoard before bind: %v", err)
		}
		if !resBefore.BindingRequired || len(resBefore.MissingBindings) != 1 || resBefore.MissingBindings[0] != "$config:projectsTable" {
			t.Fatalf("expected binding_required for $config:projectsTable, got %+v", resBefore)
		}
		if !resBefore.Editable || resBefore.Origin != model.PluginOriginLocal {
			t.Fatalf("expected editable local board, got %+v", resBefore)
		}

		cfgBefore, err := fixture.service.GetConfig(fixture.ctx, created.Package)
		if err != nil {
			t.Fatalf("GetConfig: %v", err)
		}
		patchCfg, _ := json.Marshal(map[string]any{
			"projectsTable": map[string]any{"table": projectsTableID},
		})
		if _, err := fixture.service.PatchConfig(fixture.ctx, created.Package, model.PluginConfigPatch{
			Config:               jsontext.Value(patchCfg),
			IfMatchConfigVersion: cfgBefore.ConfigVersion,
		}); err != nil {
			t.Fatalf("PatchConfig confirm: %v", err)
		}

		resAfter, err := fixture.service.GetBoard(fixture.ctx, created.Package, "main")
		if err != nil {
			t.Fatalf("GetBoard after bind: %v", err)
		}
		if resAfter.BindingRequired || len(resAfter.MissingBindings) != 0 {
			t.Fatalf("expected bindings resolved, got %+v", resAfter)
		}
		if !strings.Contains(string(resAfter.ResolvedBoard), projectsTableID) {
			t.Fatalf("expected resolvedBoard to contain concrete tableID %s: %s", projectsTableID, resAfter.ResolvedBoard)
		}

		updatedBoard := jsontext.Value(`{
			"version": 1,
			"description": "Ops board v2",
			"widgets": [
				{"id": "w_kpi", "type": "kpi", "title": "Total Projects", "span": 6, "op": "count", "tableID": {"$config": "projectsTable"}},
				{"id": "w_tbl", "type": "table", "title": "Recent Rows", "span": 12, "limit": 10, "tableID": {"$template": "tables/summary.data"}}
			]
		}`)
		if _, err := fixture.service.PutBoard(fixture.ctx, created.Package, "main", model.PluginBoardWriteInput{
			IfMatchDigest: "wrong-digest",
			Board:         updatedBoard,
		}); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("expected conflict on stale ifMatchDigest, got %v", err)
		}

		pub.take()
		putRes, err := fixture.service.PutBoard(fixture.ctx, created.Package, "main", model.PluginBoardWriteInput{
			IfMatchDigest: resAfter.Digest,
			Board:         updatedBoard,
		})
		if err != nil {
			t.Fatalf("PutBoard: %v", err)
		}
		if putRes.Digest == resAfter.Digest {
			t.Fatalf("expected digest to advance after PutBoard")
		}
		if events := decodePluginChangedEvents(pub.take()); len(events) == 0 || events[len(events)-1].Digest != putRes.Digest {
			t.Fatalf("expected plugin.changed with new digest, got %+v", events)
		}

		installedBundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name: "immutable-board", Description: "Test fixture",
				Version: "1.0.0",
				UI: &model.PluginUI{
					Pages: []model.PluginUIPage{{ID: "main", Title: "Immutable", Board: "board.json"}},
				},
			},
			Files: map[string][]byte{
				"board.json": []byte(`{"version":1,"widgets":[]}`),
			},
		}
		if _, err := fixture.service.Install(fixture.ctx, installedBundle, ""); err != nil {
			t.Fatalf("Install immutable-board: %v", err)
		}
		immBoard, err := fixture.service.GetBoard(fixture.ctx, "immutable-board", "main")
		if err != nil {
			t.Fatalf("GetBoard immutable: %v", err)
		}
		if immBoard.Editable {
			t.Fatalf("expected installed board Editable=false")
		}
		if _, err := fixture.service.PutBoard(fixture.ctx, "immutable-board", "main", model.PluginBoardWriteInput{
			IfMatchDigest: immBoard.Digest,
			Board:         jsontext.Value(`{"version":1,"widgets":[]}`),
		}); !errors.Is(err, errors.ErrPermissionDenied) || !strings.Contains(err.Error(), "Fork") {
			t.Fatalf("expected Fork permission error for installed board, got %v", err)
		}
		if _, err := fixture.service.ConvertBoardToCode(fixture.ctx, "immutable-board", "main"); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("expected ConvertBoardToCode to reject installed plugin, got %v", err)
		}

		convRes, err := fixture.service.ConvertBoardToCode(fixture.ctx, created.Package, "main")
		if err != nil {
			t.Fatalf("ConvertBoardToCode: %v", err)
		}
		if convRes.RiskLevel == "" || convRes.Entry != "index.html" {
			t.Fatalf("unexpected ConvertBoardToCode result: %+v", convRes)
		}
		doc, err := fixture.service.ViewDocument(fixture.ctx, created.Package, "main", convRes.UIDigest, "")
		if err != nil {
			t.Fatalf("ViewDocument on converted HTML failed: %v", err)
		}
		if doc == nil {
			t.Fatalf("expected non-nil prepared document")
		}
		readAfterConv, err := fixture.service.ReadPackage(chatCtx, PluginReadInput{Name: created.Package, Path: "index.html"})
		if err != nil {
			t.Fatalf("ReadPackage index.html: %v", err)
		}
		if !strings.Contains(readAfterConv.File.Content, "morningKit.chart") || !strings.Contains(readAfterConv.File.Content, "mk-table") {
			t.Fatalf("expected converted HTML to use morningKit.chart and mk-table")
		}

		var legacyNodeID base.WorkspaceNodeID
		if err := fixture.store.WorkspaceWrite(fixture.ctx, func(tx *db.WorkspaceTx) error {
			n, cErr := tx.CreateNode("/Legacy Ops", "dashboard", `{"version":1,"description":"Legacy","widgets":[{"id":"w1","type":"kpi","title":"Count","span":6,"op":"count","tableID":"`+projectsTableID+`"}]}`)
			if cErr != nil {
				return cErr
			}
			legacyNodeID = n.ID
			return nil
		}); err != nil {
			t.Fatalf("create legacy dashboard node: %v", err)
		}

		migRes, err := fixture.service.MigrateLegacyDashboard(fixture.ctx, legacyNodeID, "legacy-ops-app")
		if err != nil {
			t.Fatalf("MigrateLegacyDashboard: %v", err)
		}
		if migRes.Name != "legacy-ops-app" || migRes.PageURL != "/plugins/legacy-ops-app/main" || migRes.NeedsConfig {
			t.Fatalf("unexpected migrate result: %+v", migRes)
		}
		migBoard, err := fixture.service.GetBoard(fixture.ctx, "legacy-ops-app", "main")
		if err != nil {
			t.Fatalf("GetBoard migrated: %v", err)
		}
		if migBoard.BindingRequired || !strings.Contains(string(migBoard.Board), `"$config"`) || !strings.Contains(string(migBoard.ResolvedBoard), projectsTableID) {
			t.Fatalf("expected migrated board to generalize to $config and resolve tableID, got %+v", migBoard)
		}
		if err := fixture.store.WorkspaceRead(fixture.ctx, func(tx *db.WorkspaceTx) error {
			n, nErr := tx.Node(model.WorkspaceTarget{Ref: &model.WorkspaceBinding{NodeID: legacyNodeID}})
			if nErr != nil || n.Kind != "dashboard" {
				t.Fatalf("legacy dashboard node must remain intact, got %+v err=%v", n, nErr)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
}

func TestPhase5ExportSanitizationLiveTemplateAndCrossInstanceInstall(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f1 := setup(t, handle)
		chatCtx := interactiveChatCtx(f1.ctx, "chat_export")

		wsCtx1 := auth.WithPrincipal(f1.ctx, &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true})
		boundTblRes, err := f1.workspace.CreateTable(wsCtx1, jsontext.Value(`{
			"path": "/data/crm.data",
			"fields": [
				{"name": "Account", "kind": "text", "primary": true},
				{"name": "Stage", "kind": "select", "config": {"options": [{"name": "Open"}, {"name": "Won"}]}}
			]
		}`), "")
		if err != nil {
			t.Fatalf("create bound table: %v", err)
		}
		boundTableID := string(boundTblRes.Items[0].NodeID)

		unboundTblRes, err := f1.workspace.CreateTable(wsCtx1, jsontext.Value(`{
			"path": "/data/unbound.data",
			"fields": [{"name": "Note", "kind": "text", "primary": true}]
		}`), "")
		if err != nil {
			t.Fatalf("create unbound table: %v", err)
		}
		unboundTableID := string(unboundTblRes.Items[0].NodeID)

		created, err := f1.service.CreateLocal(chatCtx, PluginCreateInput{
			Name:  "crm-tracker",
			Title: "CRM Tracker",
			UI: &model.PluginUI{
				Pages: []model.PluginUIPage{{ID: "main", Title: "CRM", Board: "board.json"}},
			},
			Templates: []string{"tables/metrics.data"},
			ConfigSchema: jsontext.Value(`{
				"type": "object",
				"required": ["crmTable"],
				"properties": {
					"crmTable": {
						"type": "object",
						"title": "CRM Table",
						"format": "morning-table",
						"x-morning-access": "read",
						"x-morning-public": true
					},
					"apiSecret": {
						"type": "string",
						"title": "API Secret",
						"writeOnly": true
					},
					"goal": {
						"type": "number",
						"default": 50
					}
				}
			}`),
			Files: map[string]string{
				"board.json":          `{"version":1,"widgets":[]}`,
				"tables/metrics.data": `{"name":"Metrics","fields":[{"name":"Period","kind":"text","primary":true}]}`,
			},
		})
		if err != nil {
			t.Fatalf("CreateLocal crm-tracker: %v", err)
		}

		var tplTableID base.WorkspaceNodeID
		if err := f1.store.WorkspaceRead(f1.ctx, func(tx *db.WorkspaceTx) error {
			bindings, bErr := tx.PluginTemplates(created.Package, "")
			if bErr != nil || len(bindings) != 1 {
				t.Fatalf("expected 1 template binding, got %+v err=%v", bindings, bErr)
			}
			tplTableID = bindings[0].TableNodeID
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		var updatedDefRow model.WorkspaceDefinition
		if err := f1.store.WorkspaceRead(f1.ctx, func(tx *db.WorkspaceTx) error {
			defRow, dErr := tx.Definition(tplTableID)
			if dErr != nil {
				return dErr
			}
			def, decErr := defRow.Definition.Decode[model.TableDefinition]()
			if decErr != nil {
				return decErr
			}
			def.Fields = append(def.Fields, model.TableField{
				ID:   base.NewWorkspaceFieldID(),
				Name: "Revenue",
				Kind: "number",
				Config: model.TableFieldConfig{
					Format: "plain",
				},
			})
			enc, _ := json.Marshal(def)
			defRow.Definition = mustSQLJSON(t, enc)
			updatedDefRow = defRow
			return nil
		}); err != nil {
			t.Fatalf("read live table definition: %v", err)
		}
		if err := handle.Write().Model(&model.WorkspaceDefinition{}).Where("node_id = ?", tplTableID).Update("definition", updatedDefRow.Definition).Error; err != nil {
			t.Fatalf("update live table definition: %v", err)
		}
		if err := f1.store.WorkspaceWrite(f1.ctx, func(tx *db.WorkspaceTx) error {
			return tx.InsertRowsBatch([]model.WorkspaceRow{{
				ID:       base.NewWorkspaceRowID(),
				TableID:  tplTableID,
				Values:   mustSQLJSON(t, []byte(`{"Period":"SECRET_BUSINESS_ROW_2026"}`)),
				Revision: 1,
			}})
		}); err != nil {
			t.Fatalf("insert business row: %v", err)
		}

		cfg, err := f1.service.GetConfig(f1.ctx, created.Package)
		if err != nil {
			t.Fatal(err)
		}
		patchRaw, _ := json.Marshal(map[string]any{
			"crmTable":  map[string]any{"table": boundTableID},
			"apiSecret": "SUPER_SECRET_TOKEN_XYZ",
		})
		if _, err := f1.service.PatchConfig(f1.ctx, created.Package, model.PluginConfigPatch{
			Config:               jsontext.Value(patchRaw),
			IfMatchConfigVersion: cfg.ConfigVersion,
		}); err != nil {
			t.Fatalf("PatchConfig: %v", err)
		}
		if _, err := f1.service.SetPinnedPages(f1.ctx, created.Package, []string{"main"}); err != nil {
			t.Fatalf("SetPinnedPages: %v", err)
		}

		boardCur, err := f1.service.GetBoard(f1.ctx, created.Package, "main")
		if err != nil {
			t.Fatal(err)
		}
		concreteBoard := jsontext.Value(`{
			"version": 1,
			"widgets": [
				{"id": "w1", "type": "kpi", "title": "Bound CRM", "span": 4, "op": "count", "tableID": "` + boundTableID + `"},
				{"id": "w2", "type": "kpi", "title": "Own Metrics", "span": 4, "op": "count", "tableID": "` + string(tplTableID) + `"},
				{"id": "w3", "type": "kpi", "title": "Hardcoded", "span": 4, "op": "count", "tableID": "` + unboundTableID + `"}
			]
		}`)
		if _, err := f1.service.PutBoard(f1.ctx, created.Package, "main", model.PluginBoardWriteInput{
			IfMatchDigest: boardCur.Digest,
			Board:         concreteBoard,
		}); err != nil {
			t.Fatalf("PutBoard concrete IDs: %v", err)
		}

		exp, err := f1.service.ExportPackage(f1.ctx, created.Package, "zip")
		if err != nil {
			t.Fatalf("ExportPackage: %v", err)
		}
		expJSON, _ := json.Marshal(exp.Bundle)
		expStr := string(expJSON)
		for _, forbidden := range []string{"SUPER_SECRET_TOKEN_XYZ", "SECRET_BUSINESS_ROW_2026", boundTableID, string(tplTableID)} {
			if strings.Contains(expStr, forbidden) {
				t.Fatalf("export leaked instance data %q: %s", forbidden, expStr)
			}
		}
		if exp.Bundle.Manifest.Engines == nil || exp.Bundle.Manifest.Engines.Morning == "" {
			t.Fatalf("expected engines.morning auto-filled")
		}
		if !strings.Contains(string(exp.Bundle.Files["tables/metrics.data"]), `"Revenue"`) {
			t.Fatalf("expected regenerated template to include live Revenue column: %s", exp.Bundle.Files["tables/metrics.data"])
		}
		exportedBoardStr := string(exp.Bundle.Files["board.json"])
		if !strings.Contains(exportedBoardStr, `"$config":"crmTable"`) || !strings.Contains(exportedBoardStr, `"$template":"tables/metrics.data"`) {
			t.Fatalf("expected generalized $config and $template in exported board.json: %s", exportedBoardStr)
		}
		if len(exp.Warnings) == 0 || !strings.Contains(exp.Warnings[0], unboundTableID) {
			t.Fatalf("expected warning for hardcoded unbound table %s, got %+v", unboundTableID, exp.Warnings)
		}
		zipBytes, err := base64.StdEncoding.DecodeString(exp.ZipBase64)
		if err != nil {
			t.Fatalf("decode zipBase64: %v", err)
		}
		zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
		if err != nil || len(zr.File) < 3 {
			t.Fatalf("expected valid zip archive with >=3 entries, err=%v count=%d", err, len(zr.File))
		}

		databasetest.RunBackends(t, func(t *testing.T, handle2 *database.Handle) {
			f2 := setup(t, handle2)
			if _, err := f2.service.Install(f2.ctx, exp.Bundle, ""); err != nil {
				t.Fatalf("install exported bundle on isolated instance: %v", err)
			}
			wsCtx2 := auth.WithPrincipal(f2.ctx, &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true})
			newTblRes, err := f2.workspace.CreateTable(wsCtx2, jsontext.Value(`{
				"path": "/data/new-crm.data",
				"fields": [{"name": "Account", "kind": "text", "primary": true}]
			}`), "")
			if err != nil {
				t.Fatalf("create table on instance 2: %v", err)
			}
			newTableID := string(newTblRes.Items[0].NodeID)
			cfg2, err := f2.service.GetConfig(f2.ctx, exp.Name)
			if err != nil {
				t.Fatalf("GetConfig on instance 2: %v", err)
			}
			rebindRaw, _ := json.Marshal(map[string]any{
				"crmTable": map[string]any{"table": newTableID},
			})
			if _, err := f2.service.PatchConfig(f2.ctx, exp.Name, model.PluginConfigPatch{
				Config:               jsontext.Value(rebindRaw),
				IfMatchConfigVersion: cfg2.ConfigVersion,
			}); err != nil {
				t.Fatalf("PatchConfig on instance 2: %v", err)
			}
			board2, err := f2.service.GetBoard(f2.ctx, exp.Name, "main")
			if err != nil {
				t.Fatalf("GetBoard on instance 2: %v", err)
			}
			if board2.BindingRequired || !strings.Contains(string(board2.ResolvedBoard), newTableID) {
				t.Fatalf("expected instance 2 board resolved with newTableID %s, got %+v", newTableID, board2)
			}
		})
	})
}

func TestPhase5InUseCatalogAndInspectVisibility(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		fixture := setup(t, handle)
		fixture.service.SetAutoApprove(true)

		privBundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "admin-rollup",
				Version:     "1.0.0",
				Visibility:  model.PluginVisibilityAdmin,
				Description: "Admin only analytics",
				Templates:   []string{"tables/agg.data"},
				Tools: map[string]model.PluginTool{
					"run": {
						Script:       "fn.js",
						ReadOnly:     true,
						InputSchema:  jsontext.Value(`{"type":"object"}`),
						OutputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
				Automation: &model.PluginAutomationBundle{Rules: []model.PluginAutomationRule{
					{
						Key:             "hourly",
						Name:            "Hourly Rollup",
						Trigger:         "interval",
						IntervalSeconds: 3600,
						Action: model.PluginAutomationAction{
							Kind: "tool",
							Tool: "run",
						},
					},
				}},
				UI: &model.PluginUI{
					Pages:   []model.PluginUIPage{{ID: "main", Title: "Admin Page", Entry: "index.html"}},
					Panels:  []model.PluginUIPanel{{ID: "side", Slot: "entity.detail", Title: "Side", Entry: "index.html"}},
					Actions: []model.PluginUIAction{{ID: "act", Placement: "table.toolbar", Title: "Act", Open: "main"}},
				},
			},
			Files: map[string][]byte{
				"fn.js":           []byte(`export default () => ({ ok: true });`),
				"index.html":      []byte(`<!doctype html><html><body>Admin</body></html>`),
				"tables/agg.data": []byte(`{"name":"Agg","fields":[{"name":"Key","kind":"text","primary":true}]}`),
			},
		}
		if _, err := fixture.service.Install(fixture.ctx, privBundle, ""); err != nil {
			t.Fatalf("Install admin-rollup: %v", err)
		}
		if _, err := fixture.service.SetPinnedPages(fixture.ctx, "admin-rollup", []string{"main"}); err != nil {
			t.Fatalf("SetPinnedPages: %v", err)
		}
		if _, err := fixture.service.SetAcceptedMounts(fixture.ctx, "admin-rollup", model.PluginAcceptedMounts{
			Panels:  []model.PluginAcceptedPanelMount{{PanelID: "side", Slot: "entity.detail"}},
			Actions: []model.PluginAcceptedActionMount{{ActionID: "act", Placement: "table.toolbar"}},
		}); err != nil {
			t.Fatalf("SetAcceptedMounts: %v", err)
		}

		wsBundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "team-board",
				Version:     "0.2.0",
				Visibility:  model.PluginVisibilityWorkspace,
				Description: "Workspace visible board",
				UI: &model.PluginUI{
					Pages: []model.PluginUIPage{{ID: "main", Title: "Team Board", Board: "board.json"}},
				},
			},
			Files: map[string][]byte{
				"board.json": []byte(`{"version":1,"widgets":[]}`),
			},
		}
		if _, err := fixture.service.Install(fixture.ctx, wsBundle, ""); err != nil {
			t.Fatalf("Install team-board: %v", err)
		}

		usage, err := fixture.service.InUse(fixture.ctx, "admin-rollup")
		if err != nil {
			t.Fatalf("InUse: %v", err)
		}
		if usage.ActiveAutomations != 1 || usage.PinnedPages != 1 || usage.AcceptedMounts != 2 || usage.OwnTables != 1 {
			t.Fatalf("unexpected InUse counts: %+v", usage)
		}

		fixture.service.RecordViewLog("team-board", "main", "error", "board.json:1", "Widget query failed")

		wsCtx := auth.WithPrincipal(fixture.ctx, &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true})
		if _, err := fixture.workspace.CreateTable(wsCtx, jsontext.Value(`{
			"path": "/data/shared.data",
			"fields": [{"name": "Item", "kind": "text", "primary": true}]
		}`), ""); err != nil {
			t.Fatalf("CreateTable shared: %v", err)
		}

		adminInspect, err := fixture.service.InspectRuntime(fixture.ctx)
		if err != nil {
			t.Fatalf("InspectRuntime admin: %v", err)
		}
		if adminInspect.BridgeAPIVersion == "" || len(adminInspect.Slots.PanelSlots) == 0 || len(adminInspect.ThemeCSSVariables) == 0 {
			t.Fatalf("incomplete admin inspect result: %+v", adminInspect)
		}
		if len(adminInspect.ReadableTables) < 2 {
			t.Fatalf("expected readable tables in admin inspect, got %+v", adminInspect.ReadableTables)
		}
		if len(adminInspect.VisiblePlugins) != 2 {
			t.Fatalf("expected admin to see both plugins, got %+v", adminInspect.VisiblePlugins)
		}

		viewerCtx := auth.WithPrincipal(context.Background(), &auth.Principal{
			Subject:       "viewer-key",
			Kind:          auth.APIKey,
			APIKeyID:      "viewer-key",
			WorkspaceRead: true,
		})
		viewerInspect, err := fixture.service.InspectRuntime(viewerCtx)
		if err != nil {
			t.Fatalf("InspectRuntime viewer: %v", err)
		}
		if len(viewerInspect.VisiblePlugins) != 1 || viewerInspect.VisiblePlugins[0].Name != "team-board" {
			t.Fatalf("non-admin must only see workspace plugin team-board, got %+v", viewerInspect.VisiblePlugins)
		}

		if _, ok, err := fixture.service.MentionContext(viewerCtx, "admin-rollup"); err != nil || ok {
			t.Fatalf("non-admin MentionContext must hide admin plugin, got ok=%v err=%v", ok, err)
		}
		mentionInfo, ok, err := fixture.service.MentionContext(fixture.ctx, "team-board")
		if err != nil || !ok || len(mentionInfo.RecentErrors) != 1 || !strings.Contains(mentionInfo.RecentErrors[0], "Widget query failed") {
			t.Fatalf("expected MentionContext with recent error, got ok=%v info=%+v err=%v", ok, mentionInfo, err)
		}

		hits := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits++
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"version": 1,
				"generated": "2026-12-24T00:00:00Z",
				"plugins": [
					{"name":"good-gh","repo":"vibeidle/good-gh","spec":"github:vibeidle/good-gh","description":"GitHub plugin","version":"1.2.0","stars":42,"changelog":"Added weekly chart"},
					{"name":"good-npm","spec":"npm:@morning/weather@1.0.0","description":"NPM plugin","version":"1.0.0","stars":7},
					{"name":"good-https","spec":"https://plugins.example/release.json","description":"HTTP(S) manifest plugin","version":"2.0.0","stars":11},
					{"name":"bad-bare-npm","spec":"@morning/weather@1.0.0","description":"Should drop bare scoped npm"},
					{"name":"bad-npm-scheme","spec":"npm://weather","description":"Should drop npm://"},
					{"name":"bad-scheme","spec":"ftp://evil.example/plugin.tar.gz","description":"Should drop"},
					{"name":"bad-userinfo","spec":"https://user:pass@evil.example/plugin.tar.gz","description":"Should drop"},
					{"name":"bad-local","spec":"/etc/passwd","description":"Should drop"},
					{"name":"../bad-name","spec":"github:vibeidle/bad","description":"Should drop"}
				]
			}`))
		}))
		defer srv.Close()

		fixture.service.SetCatalogSource(srv.URL)
		cat, err := fixture.service.ListCommunityCatalog(fixture.ctx)
		if err != nil {
			t.Fatalf("ListCommunityCatalog mock server: %v", err)
		}
		if cat.Disabled || len(cat.Plugins) != 3 {
			t.Fatalf("expected 3 validated catalog plugins, got %+v", cat)
		}
		if cat.Plugins[0].Name != "good-gh" || cat.Plugins[0].Spec != "vibeidle/good-gh" || cat.Plugins[0].Changelog != "Added weekly chart" {
			t.Fatalf("unexpected first catalog entry: %+v", cat.Plugins[0])
		}
		if cat.Plugins[1].Name != "good-npm" || cat.Plugins[1].Spec != "npm:@morning/weather@1.0.0" {
			t.Fatalf("unexpected second catalog entry: %+v", cat.Plugins[1])
		}
		if cat.Plugins[2].Name != "good-https" || cat.Plugins[2].Spec != "https://plugins.example/release.json" {
			t.Fatalf("unexpected third catalog entry: %+v", cat.Plugins[2])
		}

		prevHits := hits
		fixture.service.SetCatalogSource("")
		catDefault, err := fixture.service.ListCommunityCatalog(fixture.ctx)
		if err != nil {
			t.Fatalf("ListCommunityCatalog default unset: %v", err)
		}
		if catDefault.Disabled || len(catDefault.Plugins) != 0 || hits != prevHits {
			t.Fatalf("expected empty unset catalog with 0 HTTP requests, got %+v hits=%d", catDefault, hits-prevHits)
		}

		fixture.service.SetCatalogSource("off")
		catOff, err := fixture.service.ListCommunityCatalog(fixture.ctx)
		if err != nil {
			t.Fatalf("ListCommunityCatalog off: %v", err)
		}
		if !catOff.Disabled || len(catOff.Plugins) != 0 || hits != prevHits {
			t.Fatalf("expected disabled catalog with 0 HTTP requests, got %+v hits=%d", catOff, hits-prevHits)
		}
	})
}

func mustSQLJSON(t *testing.T, raw []byte) sqltype.JSON {
	t.Helper()
	parsed, err := sqltype.ParseJSON(raw)
	if err != nil {
		t.Fatalf("parse json: %v", err)
	}
	return parsed
}
