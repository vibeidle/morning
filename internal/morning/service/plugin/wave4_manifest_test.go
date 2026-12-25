package plugin

import (
	"encoding/json/jsontext"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

func TestWave4ManifestDatabaseSlotsAndActionOpenXorRun(t *testing.T) {
	t.Parallel()

	baseFiles := map[string][]byte{
		"ui/table-view.html":   []byte("<!doctype html><html><body>table</body></html>"),
		"ui/widget.html":       []byte("<!doctype html><html><body>widget</body></html>"),
		"ui/record.html":       []byte("<!doctype html><html><body>record</body></html>"),
		"server.js":            []byte("export async function sync() { return { ok: true }; }"),
		"functions/catalog.js": []byte("export default async function() { return { ok: true }; }"),
	}
	baseFuncs := map[string]model.PluginTool{
		"catalog_only": {
			Description:  "Catalog only function",
			Script:       "functions/catalog.js",
			InputSchema:  jsontext.Value(`{"type":"object"}`),
			OutputSchema: jsontext.Value(`{"type":"object"}`),
			ReadOnly:     true,
		},
	}
	baseServer := &model.PluginUIServer{
		Entry:    "server.js",
		Handlers: map[string]model.PluginUIServerHandler{"sync": {ReadOnly: false}},
	}

	t.Run("accepts all 3 new panel slots, 3 new action placements, and open-XOR-run", func(t *testing.T) {
		b := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "acme-db",
				Version:     "1.0.0",
				Description: "Database plugin",
				Tools:       baseFuncs,
				UI: &model.PluginUI{
					Server: baseServer,
					Panels: []model.PluginUIPanel{
						{ID: "kanban-pro", Slot: "table.view", Entry: "ui/table-view.html", Title: "Kanban Pro"},
						{ID: "kpi-card", Slot: "dashboard.widget", Entry: "ui/widget.html", Title: "KPI Card"},
						{ID: "record-audit", Slot: "record.detail", Entry: "ui/record.html", Title: "Audit Log"},
					},
					Actions: []model.PluginUIAction{
						{ID: "open-view", Placement: "table.toolbar", Title: "Open Pro", Open: "kanban-pro"},
						{ID: "run-sync", Placement: "table.toolbar", Title: "Sync Now", Run: "sync"},
						{ID: "row-sync", Placement: "row.menu", Title: "Sync Row", Run: "sync"},
						{ID: "rec-audit", Placement: "record.header", Title: "Audit", Open: "record-audit"},
					},
				},
			},
			Files: baseFiles,
		}
		if err := Validate(b); err != nil {
			t.Fatalf("expected valid database plugin manifest, got: %v", err)
		}
		preview := buildPluginPreview(b, bundleDigest(b), nil, "", 0, scanBundle(b))
		if len(preview.Panels) != 3 || len(preview.Actions) != 4 {
			t.Fatalf("unexpected preview: %+v", preview)
		}
		if preview.Actions[1].Run != "sync" || preview.Actions[1].Open != "" {
			t.Fatalf("expected run='sync' in preview action, got: %+v", preview.Actions[1])
		}
	})

	badCases := []struct {
		name    string
		ui      *model.PluginUI
		wantErr string
	}{
		{
			name: "action with both open and run rejected",
			ui: &model.PluginUI{
				Panels:  []model.PluginUIPanel{{ID: "p1", Slot: "table.view", Entry: "ui/table-view.html", Title: "P1"}},
				Actions: []model.PluginUIAction{{ID: "a1", Placement: "table.toolbar", Title: "Both", Open: "p1", Run: "sync"}},
			},
		},
		{
			name: "action with neither open nor run rejected",
			ui: &model.PluginUI{
				Panels:  []model.PluginUIPanel{{ID: "p1", Slot: "table.view", Entry: "ui/table-view.html", Title: "P1"}},
				Actions: []model.PluginUIAction{{ID: "a1", Placement: "table.toolbar", Title: "Neither"}},
			},
		},
		{
			name: "action run targeting unknown function rejected",
			ui: &model.PluginUI{
				Actions: []model.PluginUIAction{{ID: "a1", Placement: "row.menu", Title: "Missing", Run: "nonexistent"}},
			},
			wantErr: "ui.server",
		},
		{
			name: "action run targeting non-view function rejected",
			ui: &model.PluginUI{
				Actions: []model.PluginUIAction{{ID: "a1", Placement: "record.header", Title: "CatalogOnly", Run: "catalog_only"}},
			},
			wantErr: "ui.server",
		},
		{
			name: "unknown panel slot rejected",
			ui: &model.PluginUI{
				Panels: []model.PluginUIPanel{{ID: "p1", Slot: "table.footer", Entry: "ui/table-view.html", Title: "Bad"}},
			},
		},
		{
			name: "unknown action placement rejected",
			ui: &model.PluginUI{
				Actions: []model.PluginUIAction{{ID: "a1", Placement: "table.footer", Title: "Bad", Run: "sync"}},
			},
		},
		{
			name: "run action on channel.header rejected",
			ui: &model.PluginUI{
				Actions: []model.PluginUIAction{{ID: "a1", Placement: "channel.header", Title: "BadRun", Run: "sync"}},
			},
		},
		{
			name: "run action on session.menu rejected",
			ui: &model.PluginUI{
				Actions: []model.PluginUIAction{{ID: "a1", Placement: "session.menu", Title: "BadRun", Run: "sync"}},
			},
		},
		{
			name: "run action on message.menu rejected",
			ui: &model.PluginUI{
				Actions: []model.PluginUIAction{{ID: "a1", Placement: "message.menu", Title: "BadRun", Run: "sync"}},
			},
		},
	}

	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			b := model.PluginBundle{
				Manifest: model.PluginManifest{
					Name:        "acme-bad",
					Version:     "1.0.0",
					Description: "Bad manifest",
					Tools:       baseFuncs,
					UI:          tc.ui,
				},
				Files: baseFiles,
			}
			err := Validate(b)
			if err == nil {
				t.Fatalf("case %q: expected validation error, got nil", tc.name)
			}
			if tc.wantErr != "" && !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("case %q: expected error containing %q, got %v", tc.name, tc.wantErr, err)
			}
		})
	}

	t.Run("validateUI rejects run on channel placements directly", func(t *testing.T) {
		for _, placement := range []string{"channel.header", "session.menu", "message.menu"} {
			m := model.PluginManifest{
				Name:        "acme-bad-chan-run",
				Version:     "1.0.0",
				Description: "Bad channel run",
				Tools:       baseFuncs,
				UI: &model.PluginUI{
					Server:  baseServer,
					Actions: []model.PluginUIAction{{ID: "a1", Placement: placement, Title: "Bad", Run: "sync"}},
				},
			}
			err := validateUI(m)
			if err == nil || !strings.Contains(err.Error(), "database placements") {
				t.Fatalf("placement %q: expected database placements error, got %v", placement, err)
			}
		}
	})

	t.Run("manifest JSON schema rejects run on channel placements", func(t *testing.T) {
		raw := []byte(`{"name":"acme-bad-chan-run","version":"1.0.0","description":"Bad","ui":{"actions":[{"id":"a1","placement":"channel.header","title":"Bad","run":"sync"}]}}`)
		var m model.PluginManifest
		if err := decodeManifest(raw, &m); err == nil {
			t.Fatalf("expected manifestSchema to reject run on channel.header, got nil")
		}
	})
}

func TestWave4DatabaseSlotsViewDocumentAndRunActionCallView(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		if err := f.service.Initialize(f.ctx); err != nil {
			t.Fatal(err)
		}

		dbPlugin := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "acme-slots",
				Version:     "1.0.0",
				Description: "DB slots test plugin",
				UI: &model.PluginUI{
					Server: &model.PluginUIServer{
						Entry:    "server.js",
						Handlers: map[string]model.PluginUIServerHandler{"ping": {ReadOnly: true}},
					},
					Panels: []model.PluginUIPanel{
						{ID: "tv", Slot: "table.view", Entry: "ui/panel.html", Title: "TV"},
						{ID: "dw", Slot: "dashboard.widget", Entry: "ui/panel.html", Title: "DW"},
						{ID: "rd", Slot: "record.detail", Entry: "ui/panel.html", Title: "RD"},
					},
					Actions: []model.PluginUIAction{
						{ID: "act-run", Placement: "table.toolbar", Title: "Ping", Run: "ping"},
					},
				},
			},
			Files: map[string][]byte{
				"ui/panel.html": []byte(`<!doctype html><html><body>ok</body></html>`),
				"server.js":     []byte(`export async function ping(input) { return { pong: true, tableID: input.tableID || "" }; }`),
			},
		}
		install(t, f, dbPlugin)
		digest := viewDigest(t, f, "acme-slots")

		for _, panelID := range []string{"tv", "dw", "rd"} {
			doc, err := f.service.ViewDocument(f.ctx, "acme-slots", panelID, digest, "")
			if err != nil || doc == nil {
				t.Fatalf("ViewDocument(%s, ref='') failed: %v", panelID, err)
			}
		}

		out, err := f.service.CallView(f.ctx, "acme-slots", "ping", "", jsontext.Value(`{"tableID":"node_1"}`))
		if err != nil || !strings.Contains(out, `"pong":true`) {
			t.Fatalf("CallView(ping, ref='') failed: out=%s err=%v", out, err)
		}

		runOnly := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "acme-runonly",
				Version:     "1.0.0",
				Description: "Run-only action plugin",
				UI: &model.PluginUI{
					Server: &model.PluginUIServer{
						Entry:    "server.js",
						Handlers: map[string]model.PluginUIServerHandler{"sync": {ReadOnly: true}},
					},
					Actions: []model.PluginUIAction{
						{ID: "row-sync", Placement: "row.menu", Title: "Sync Row", Run: "sync"},
					},
				},
			},
			Files: map[string][]byte{
				"server.js": []byte(`export async function sync() { return { synced: 1 }; }`),
			},
		}
		install(t, f, runOnly)
		list, err := f.service.ManagementList(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		foundRunAction := false
		for _, item := range list {
			if item.Name == "acme-runonly" && item.UI != nil && len(item.UI.Actions) == 1 && item.UI.Actions[0].Run == "sync" {
				foundRunAction = true
			}
		}
		if !foundRunAction {
			t.Fatalf("expected run-only action in ManagementList UI summary")
		}
		runOut, err := f.service.CallView(f.ctx, "acme-runonly", "sync", "", jsontext.Value(`{}`))
		if err != nil || !strings.Contains(runOut, `"synced":1`) {
			t.Fatalf("CallView on run-only plugin failed: out=%s err=%v", runOut, err)
		}
	})
}
