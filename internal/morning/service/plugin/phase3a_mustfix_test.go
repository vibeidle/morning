package plugin

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"
	"uuid"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestPhase3AM1ConcurrentPatchAndReloadSecretCleanup(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		dir := t.TempDir()
		b := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "local-m1",
				Description: "M1 test fixture",
				Version:     "1.0.0",
				ConfigSchema: jsontext.Value(`{
					"type": "object",
					"properties": {
						"apiSecret": {"type": "string", "writeOnly": true},
						"goal": {"type": "number", "default": 1}
					}
				}`),
				Tools: map[string]model.PluginTool{
					"dump": {
						Description:  "Dump",
						Script:       "dump.js",
						ReadOnly:     true,
						InputSchema:  jsontext.Value(`{"type":"object"}`),
						OutputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
			},
			Files: map[string][]byte{
				"dump.js": []byte(`export default () => ({cfg: morning.context.config})`),
			},
		}
		sourceFixtureDirectory(t, dir, b)
		if _, err := f.service.Install(f.ctx, model.PluginBundle{}, dir); err != nil {
			t.Fatal(err)
		}
		cfg, err := f.service.SetConfig(f.ctx, "local-m1", jsontext.Value(`{"apiSecret":"sk-m1-secret","goal":2}`), false)
		if err != nil {
			t.Fatal(err)
		}
		staleVersion := cfg.ConfigVersion

		b.Manifest.ConfigSchema = jsontext.Value(`{
			"type": "object",
			"properties": {
				"apiSecret": {"type": "string"},
				"goal": {"type": "number", "default": 1}
			}
		}`)
		sourceFixtureDirectory(t, dir, b)

		out, err := f.catalog.Call(f.ctx, "local-m1.dump", "", jsontext.Value(`{}`))
		if err != nil {
			t.Fatalf("reload call failed: %v", err)
		}
		if !strings.Contains(out, "sk-m1-secret") {
			t.Fatalf("A1 reload must retain stored secret in user_config: %s", out)
		}

		afterCfg, err := f.service.GetConfig(f.ctx, "local-m1")
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(afterCfg.Config), "sk-m1-secret") {
			t.Fatalf("monotonic secret_keys_json must keep secret masked in GetConfig: %s", afterCfg.Config)
		}

		if _, err := f.service.PatchConfig(f.ctx, "local-m1", model.PluginConfigPatch{
			Config:               jsontext.Value(`{"goal":9}`),
			IfMatchConfigVersion: staleVersion,
		}); err != nil {
			t.Fatalf("PatchConfig with unchanged config version failed: %v", err)
		}
		if _, err := f.service.PatchConfig(f.ctx, "local-m1", model.PluginConfigPatch{
			Config:               jsontext.Value(`{"goal":10}`),
			IfMatchConfigVersion: staleVersion,
		}); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("stale PatchConfig after update = %v, want ErrConflict", err)
		}
		out2, err := f.catalog.Call(f.ctx, "local-m1.dump", "", jsontext.Value(`{}`))
		if err != nil || !strings.Contains(out2, `"goal":9`) || !strings.Contains(out2, "sk-m1-secret") {
			t.Fatalf("unexpected runtime config after valid patch: %s %v", out2, err)
		}
	})
}

func TestPhase3AM2BuiltinUpgradeAndRecoverySecretCleanup(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		t.Run("builtin_upgrade", func(t *testing.T) {
			f := setup(t, h)
			v1FS := fstest.MapFS{
				"m2-builtin/plugin.json": &fstest.MapFile{Data: []byte(`{
					"name": "m2-builtin",
					"version": "1.0.0",
					"description": "Builtin v1",
					"ui": {"pages": [{"id": "main", "entry": "index.html", "title": "Main"}]},
					"configSchema": {
						"type": "object",
						"properties": {
							"secretToken": {"type": "string", "writeOnly": true},
							"label": {"type": "string", "default": "v1"}
						}
					}
				}`)},
				"m2-builtin/index.html": &fstest.MapFile{Data: []byte("<h1>v1</h1>")},
			}
			f.service.SetBuiltinFS(v1FS)
			if err := f.service.Initialize(f.ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := f.service.SetConfig(f.ctx, "m2-builtin", jsontext.Value(`{"secretToken":"sk-builtin-secret","label":"keep"}`), false); err != nil {
				t.Fatal(err)
			}

			v2FS := fstest.MapFS{
				"m2-builtin/plugin.json": &fstest.MapFile{Data: []byte(`{
					"name": "m2-builtin",
					"version": "2.0.0",
					"description": "Builtin v2",
					"ui": {"pages": [{"id": "main", "entry": "index.html", "title": "Main"}]},
					"configSchema": {
						"type": "object",
						"properties": {
							"secretToken": {"type": "string"},
							"label": {"type": "string", "default": "v2"}
						}
					}
				}`)},
				"m2-builtin/index.html": &fstest.MapFile{Data: []byte("<h1>v2</h1>")},
			}
			upgraded := New(f.store, f.catalog, f.service.runtime, f.workspace, f.service.directory)
			upgraded.SetAutoApprove(true)
			upgraded.SetBuiltinFS(v2FS)
			if err := upgraded.Initialize(f.ctx); err != nil {
				t.Fatal(err)
			}
			cfg, err := upgraded.GetConfig(f.ctx, "m2-builtin")
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(cfg.Config), "sk-builtin-secret") {
				t.Fatalf("builtin upgrade leaked cleared secret in plaintext: %s", cfg.Config)
			}
			if !strings.Contains(string(cfg.Config), `"label":"keep"`) {
				t.Fatalf("builtin upgrade lost non-secret config: %s", cfg.Config)
			}
		})

		t.Run("install_recovery", func(t *testing.T) {
			f := setup(t, h)
			v1 := model.PluginBundle{
				Manifest: model.PluginManifest{
					Name: "local-m2-rec", Description: "Test fixture",
					Version: "1.0.0",
					UI:      &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "Main"}}},
					ConfigSchema: jsontext.Value(`{
						"type": "object",
						"properties": {
							"secretToken": {"type": "string", "writeOnly": true},
							"note": {"type": "string"}
						}
					}`),
				},
				Files: map[string][]byte{"index.html": []byte("<h1>v1</h1>")},
			}
			if _, err := f.service.Install(f.ctx, v1, ""); err != nil {
				t.Fatal(err)
			}
			if _, err := f.service.SetConfig(f.ctx, "local-m2-rec", jsontext.Value(`{"secretToken":"sk-recover-secret","note":"ok"}`), false); err != nil {
				t.Fatal(err)
			}

			v2 := v1
			v2.Manifest.Version = "2.0.0"
			v2.Manifest.ConfigSchema = jsontext.Value(`{
				"type": "object",
				"properties": {
					"secretToken": {"type": "string"},
					"note": {"type": "string"}
				}
			}`)
			v2Manifest, err := sqltype.EncodeJSON(v2.Manifest)
			if err != nil {
				t.Fatal(err)
			}
			oldRow, err := f.store.PluginPackage(f.ctx, "local-m2-rec")
			if err != nil {
				t.Fatal(err)
			}
			stagedRow := oldRow
			stagedRow.Manifest = v2Manifest
			stagedRow.Digest = bundleDigest(v2)
			stagedRow.UpdatedAt = sqltype.NormalizeTime(time.Now().Add(time.Second))

			stage, err := f.service.stage(stagedRow, v2, true)
			if err != nil {
				t.Fatal(err)
			}
			if err := f.service.publishFiles(stage, "local-m2-rec"); err != nil {
				t.Fatal(err)
			}

			restarted := New(f.store, f.catalog, f.service.runtime, f.workspace, f.service.directory)
			restarted.SetAutoApprove(true)
			if err := restarted.Initialize(f.ctx); err != nil {
				t.Fatal(err)
			}
			cfg, err := restarted.GetConfig(f.ctx, "local-m2-rec")
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(cfg.Config), "sk-recover-secret") {
				t.Fatalf("install recovery leaked cleared secret in plaintext: %s", cfg.Config)
			}
			if !strings.Contains(string(cfg.Config), `"note":"ok"`) {
				t.Fatalf("install recovery lost non-secret config: %s", cfg.Config)
			}
		})
	})
}

func TestPhase3AM3PluginConfigurePreservesHostBindings(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		ch, err := f.store.EnsureChannel(f.ctx, "mock", "m3-ch")
		if err != nil {
			t.Fatal(err)
		}
		b := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name: "local-m3", Description: "Test fixture",
				Version: "1.0.0",
				UI:      &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "Main"}}},
				ConfigSchema: jsontext.Value(`{
					"type": "object",
					"properties": {
						"workChannel": {"type": "string", "format": "morning-channel", "x-morning-access": "read"},
						"goal": {"type": "number", "default": 10}
					}
				}`),
			},
			Files: map[string][]byte{"index.html": []byte("<h1>M3</h1>")},
		}
		if _, err := f.service.Install(f.ctx, b, ""); err != nil {
			t.Fatal(err)
		}
		if _, err := f.service.PatchConfig(f.ctx, "local-m3", model.PluginConfigPatch{
			Config: raw(t, map[string]any{"workChannel": string(ch.ID), "goal": 12}),
		}); err != nil {
			t.Fatal(err)
		}

		if _, err := f.catalog.Call(f.ctx, "plugin.configure", "", raw(t, map[string]any{
			"name":   "local-m3",
			"config": map[string]any{"goal": 5},
		})); err != nil {
			t.Fatalf("plugin.configure normal param failed: %v", err)
		}
		cfgAfterSet, err := f.service.GetConfig(f.ctx, "local-m3")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(cfgAfterSet.Config), `"goal":5`) {
			t.Fatalf("plugin.configure lost goal: %s", cfgAfterSet.Config)
		}

		if _, err := f.catalog.Call(f.ctx, "plugin.configure", "", raw(t, map[string]any{
			"name":  "local-m3",
			"reset": true,
		})); err != nil {
			t.Fatalf("plugin.configure reset failed: %v", err)
		}
		cfgAfterReset, err := f.service.GetConfig(f.ctx, "local-m3")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(cfgAfterReset.Config), `"goal":10`) {
			t.Fatalf("plugin.configure reset failed to restore default: %s", cfgAfterReset.Config)
		}
	})
}

func TestPhase3AM4NeedsConfigAndLayer2BindingParity(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		ch, err := f.store.EnsureChannel(f.ctx, "mock", "m4-ch")
		if err != nil {
			t.Fatal(err)
		}
		adminCtx := fixtureAdmin(t)
		tblRes, err := f.workspace.CreateTable(adminCtx, jsontext.Value(`{
			"path": "/m4-projects.data",
			"fields": [
				{"name": "Title", "kind": "text", "primary": true},
				{"name": "Status", "kind": "select", "config": {"options": [{"name": "Open"}]}}
			]
		}`), "")
		if err != nil {
			t.Fatal(err)
		}
		tblID := tblRes.Items[0].NodeID
		tblDef, err := f.workspace.ReadTable(adminCtx, jsontext.Value(`"/m4-projects.data"`))
		if err != nil {
			t.Fatal(err)
		}
		statusID := ""
		for _, field := range tblDef.Fields {
			if field.Name == "Status" {
				statusID = string(field.ID)
			}
		}

		dir := t.TempDir()
		b := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name: "local-m4", Description: "Test fixture",
				Version: "1.0.0",
				UI:      &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "M4"}}},
				Config:  raw(t, map[string]any{"workChannel": string(ch.ID)}),
				ConfigSchema: jsontext.Value(`{
					"type": "object",
					"required": ["workChannel"],
					"properties": {
						"workChannel": {"type": "string", "format": "morning-channel", "x-morning-access": "read"},
						"projects": {
							"type": "object",
							"format": "morning-table",
							"x-morning-access": "read",
							"x-morning-fields": [{"alias": "status", "kind": "select", "required": true}]
						}
					}
				}`),
			},
			Files: map[string][]byte{"index.html": []byte("<h1>M4</h1>")},
		}
		sourceFixtureDirectory(t, dir, b)
		if _, err := f.service.Install(f.ctx, model.PluginBundle{}, dir); err != nil {
			t.Fatal(err)
		}

		cfg0, err := f.service.GetConfig(f.ctx, "local-m4")
		if err != nil {
			t.Fatal(err)
		}
		if !cfg0.NeedsConfig || !slices.Contains(cfg0.MissingConfig, "workChannel") {
			t.Fatalf("required binding with manifest default only must report needsConfig=true: %+v", cfg0)
		}
		if _, err := f.service.ResolveViewPackage(f.ctx, "local-m4"); err != nil {
			t.Fatal(err)
		}

		if _, err := f.service.PatchConfig(f.ctx, "local-m4", model.PluginConfigPatch{
			Config: raw(t, map[string]any{
				"workChannel": string(ch.ID),
				"projects":    map[string]any{"table": string(tblID), "fields": map[string]string{"status": statusID}},
			}),
		}); err != nil {
			t.Fatal(err)
		}
		cfg1, err := f.service.GetConfig(f.ctx, "local-m4")
		if err != nil || cfg1.NeedsConfig {
			t.Fatalf("valid config must report needsConfig=false: %+v %v", cfg1, err)
		}

		b.Manifest.Config = nil
		b.Manifest.ConfigSchema = jsontext.Value(`{
			"type": "object",
			"required": ["workChannel"],
			"properties": {
				"workChannel": {"type": "object", "format": "morning-channel", "x-morning-access": "read"},
				"projects": {
					"type": "object",
					"format": "morning-table",
					"x-morning-access": "read",
					"x-morning-fields": [{"alias": "status", "kind": "number", "required": true}]
				}
			}
		}`)
		sourceFixtureDirectory(t, dir, b)

		if _, err := f.service.ResolveViewPackage(f.ctx, "local-m4"); err != nil {
			t.Fatal(err)
		}
		cfg2, err := f.service.GetConfig(f.ctx, "local-m4")
		if err != nil || !cfg2.NeedsConfig || !slices.Contains(cfg2.MissingConfig, "workChannel") || !slices.Contains(cfg2.MissingConfig, "projects") {
			t.Fatalf("expected both workChannel and projects missing after schema mismatch: %+v %v", cfg2, err)
		}
	})
}

func TestPhase3AM5DeleteDataCleansOutgoingRelationsAndBlocksIncoming(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		adminCtx := fixtureAdmin(t)
		docRes, err := f.workspace.WriteFile(adminCtx, model.WorkspaceFileWrite{
			Path:        "/m5-external.md",
			Content:     "external note",
			IfNoneMatch: "*",
		})
		if err != nil {
			t.Fatal(err)
		}

		b := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name: "local-m5-out", Description: "Test fixture",
				Version:   "1.0.0",
				Templates: []string{"items.data"},
				UI:        &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "M5"}}},
			},
			Files: map[string][]byte{
				"index.html": []byte("<h1>M5</h1>"),
				"items.data": []byte(`{"name":"Items","fields":[{"name":"Title","kind":"text","primary":true},{"name":"Doc","kind":"file"}]}`),
			},
		}
		if _, err := f.service.Install(f.ctx, b, ""); err != nil {
			t.Fatal(err)
		}
		insOut, err := f.workspace.Insert(adminCtx, jsontext.Value(`"/Plugins/local-m5-out/items.data"`), raw(t, map[string]any{
			"rows": []map[string]any{{"Title": "Row1", "Doc": "/m5-external.md"}},
		}), "")
		if err != nil || insOut.Status != "committed" {
			t.Fatalf("insert pool row with file ref failed: %+v %v", insOut, err)
		}

		extDocETag := docRes.Items[0].ETag
		delPatch1 := "*** Begin Patch\n*** Request ID: " + uuid.NewV7().String() + "\n*** Delete File: /m5-external.md\n*** If Match: " + extDocETag + "\n*** End Patch\n"
		delBlocked, err := f.workspace.ApplyPatch(adminCtx, delPatch1)
		if err != nil || delBlocked.Status != "failed" || delBlocked.Error == nil || delBlocked.Error.Code != "reference_in_use" {
			t.Fatalf("expected external doc deletion blocked before uninstall, got %+v %v", delBlocked, err)
		}

		if err := f.service.UninstallWithOptions(f.ctx, "local-m5-out", UninstallOptions{DeleteData: true}); err != nil {
			t.Fatalf("UninstallWithOptions(DeleteData=true) failed: %v", err)
		}

		delPatch2 := "*** Begin Patch\n*** Request ID: " + uuid.NewV7().String() + "\n*** Delete File: /m5-external.md\n*** If Match: " + extDocETag + "\n*** End Patch\n"
		delOK, err := f.workspace.ApplyPatch(adminCtx, delPatch2)
		if err != nil || delOK.Status != "committed" {
			t.Fatalf("external doc deletion must succeed after deleteData=true cleaned outgoing row refs: %+v %v", delOK, err)
		}

		bIn := b
		bIn.Manifest.Name = "local-m5-in"
		bIn.Files = map[string][]byte{
			"index.html": []byte("<h1>M5 In</h1>"),
			"items.data": []byte(`{"name":"Items","fields":[{"name":"Title","kind":"text","primary":true}]}`),
		}
		if _, err := f.service.Install(f.ctx, bIn, ""); err != nil {
			t.Fatal(err)
		}
		poolTblView, err := f.workspace.Read(adminCtx, model.WorkspaceTarget{Path: "/Plugins/local-m5-in/items.data"})
		if err != nil {
			t.Fatal(err)
		}
		rowRes, err := f.workspace.Insert(adminCtx, jsontext.Value(`"/Plugins/local-m5-in/items.data"`), raw(t, map[string]any{
			"rows": []map[string]any{{"Title": "Target"}},
		}), "")
		if err != nil || rowRes.Status != "committed" {
			t.Fatalf("insert pool target row failed: %+v %v", rowRes, err)
		}
		if _, err := f.workspace.CreateTable(adminCtx, raw(t, map[string]any{
			"path": "/m5-referrer.data",
			"fields": []map[string]any{
				{"name": "Name", "kind": "text", "primary": true},
				{"name": "Link", "kind": "relation", "config": map[string]any{"table": string(poolTblView.Node.ID)}},
			},
		}), ""); err != nil {
			t.Fatal(err)
		}
		insExt, err := f.workspace.Insert(adminCtx, jsontext.Value(`"/m5-referrer.data"`), raw(t, map[string]any{
			"rows": []map[string]any{{"Name": "Ext", "Link": string(rowRes.Items[0].RowID)}},
		}), "")
		if err != nil || insExt.Status != "committed" {
			t.Fatalf("insert external referrer row failed: %+v %v", insExt, err)
		}

		if err := f.service.UninstallWithOptions(f.ctx, "local-m5-in", UninstallOptions{DeleteData: true}); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("deleteData=true with external incoming ref = %v, want ErrConflict", err)
		}
	})
}

func TestPhase3AM6ControlToolCannotDeleteLocalSourceFiles(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		localName := "local-m6"
		localDir := filepath.Join(f.service.directory, localName)
		if err := os.MkdirAll(localDir, 0o755); err != nil {
			t.Fatal(err)
		}
		b := todoBundle()
		b.Manifest.Name = localName
		sourceFixtureDirectory(t, localDir, b)
		if err := f.service.reconcileDiskPackages(f.ctx, true); err != nil {
			t.Fatal(err)
		}

		if _, err := f.catalog.Call(f.ctx, "plugin.control", "", raw(t, map[string]any{
			"op":          "uninstall",
			"name":        localName,
			"deleteFiles": true,
		})); err == nil {
			t.Fatal("plugin.control must reject deleteFiles parameter")
		}
		if _, err := os.Stat(filepath.Join(localDir, "plugin.json")); err != nil {
			t.Fatalf("local source deleted on rejected call: %v", err)
		}

		if _, err := f.catalog.Call(f.ctx, "plugin.control", "", raw(t, map[string]any{
			"op":   "uninstall",
			"name": localName,
		})); err != nil {
			t.Fatalf("plugin.control uninstall failed: %v", err)
		}
		if _, err := os.Stat(localDir); !os.IsNotExist(err) {
			t.Fatalf("v6 uninstall must remove managed local plugin directory: %v", err)
		}
	})
}

func TestPhase3AM7BackendScriptChangeAndSharedUIAssetRequireApproval(t *testing.T) {
	t.Parallel()
	baseBundle := model.PluginBundle{
		Manifest: model.PluginManifest{
			Name:    "local-m7",
			Version: "1.0.0",
			Tools: map[string]model.PluginTool{
				"run": {
					Description:  "Run",
					Script:       "a.js",
					ReadOnly:     true,
					InputSchema:  jsontext.Value(`{"type":"object"}`),
					OutputSchema: jsontext.Value(`{"type":"object"}`),
				},
			},
			UI: &model.PluginUI{
				Pages: []model.PluginUIPage{{
					ID:     "main",
					Entry:  "index.html",
					Title:  "M7",
					Assets: []string{"shared.js", "pure-ui.js"},
				}},
			},
		},
		Files: map[string][]byte{
			"a.js":       []byte(`import { val } from "./shared.js"; export default () => ({v: val})`),
			"b.js":       []byte(`export default () => ({v: "switched"})`),
			"shared.js":  []byte(`export const val = "orig";`),
			"pure-ui.js": []byte(`console.log("ui v1");`),
			"index.html": []byte("<h1>M7</h1>"),
		},
	}
	caps := ExtractCapabilities(baseBundle, bundleDigest(baseBundle), scanBundle(baseBundle), nil)
	capsJSON, err := sqltype.EncodeJSON(caps)
	if err != nil {
		t.Fatal(err)
	}
	oldRow := &model.PluginPackage{
		Name:                     "local-m7",
		ApprovedBy:               auth.LocalAdmin,
		ApprovedCapabilitiesJSON: capsJSON,
	}

	switchedScript := baseBundle
	switchedScript.Manifest.Tools = map[string]model.PluginTool{
		"run": {
			Description:  "Run",
			Script:       "b.js",
			ReadOnly:     true,
			InputSchema:  jsontext.Value(`{"type":"object"}`),
			OutputSchema: jsontext.Value(`{"type":"object"}`),
		},
	}
	assessScript, err := AssessBundleChange(oldRow, &baseBundle, switchedScript)
	if err != nil || !assessScript.RequiresApproval || !assessScript.DisableSessionAllow {
		t.Fatalf("changing function script pointer must require approval: %+v %v", assessScript, err)
	}

	sharedChanged := baseBundle
	sharedChanged.Files = map[string][]byte{
		"a.js":       baseBundle.Files["a.js"],
		"b.js":       baseBundle.Files["b.js"],
		"shared.js":  []byte(`export const val = "mutated";`),
		"pure-ui.js": baseBundle.Files["pure-ui.js"],
		"index.html": baseBundle.Files["index.html"],
	}
	assessShared, err := AssessBundleChange(oldRow, &baseBundle, sharedChanged)
	if err != nil || !assessShared.RequiresApproval || !assessShared.DisableSessionAllow {
		t.Fatalf("modifying UI asset imported by backend script must require approval: %+v %v", assessShared, err)
	}

	pureUIChanged := baseBundle
	pureUIChanged.Files = map[string][]byte{
		"a.js":       baseBundle.Files["a.js"],
		"b.js":       baseBundle.Files["b.js"],
		"shared.js":  baseBundle.Files["shared.js"],
		"pure-ui.js": []byte(`console.log("ui v2");`),
		"index.html": baseBundle.Files["index.html"],
	}
	assessUI, err := AssessBundleChange(oldRow, &baseBundle, pureUIChanged)
	if err != nil || assessUI.RequiresApproval {
		t.Fatalf("modifying purely UI asset with no backend import must not require approval: %+v %v", assessUI, err)
	}
}

func TestPhase3AM8BatchUpdateAssessesAllPackages(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		dirA := t.TempDir()
		dirB := t.TempDir()
		pkgA := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "local-m8-a",
				Description: "M8 A",
				Version:     "1.0.0",
				Tools: map[string]model.PluginTool{
					"one": {Description: "One", Script: "one.js", ReadOnly: true, InputSchema: jsontext.Value(`{"type":"object"}`), OutputSchema: jsontext.Value(`{"type":"object"}`)},
				},
			},
			Files: map[string][]byte{"one.js": []byte(`export default () => ({a:1})`)},
		}
		pkgB := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "local-m8-b",
				Description: "M8 B",
				Version:     "1.0.0",
				Tools: map[string]model.PluginTool{
					"one": {Description: "One", Script: "one.js", ReadOnly: true, InputSchema: jsontext.Value(`{"type":"object"}`), OutputSchema: jsontext.Value(`{"type":"object"}`)},
				},
			},
			Files: map[string][]byte{"one.js": []byte(`export default () => ({b:1})`)},
		}
		sourceFixtureDirectory(t, dirA, pkgA)
		sourceFixtureDirectory(t, dirB, pkgB)
		if _, err := f.service.InstallSource(f.ctx, dirA); err != nil {
			t.Fatal(err)
		}
		if _, err := f.service.InstallSource(f.ctx, dirB); err != nil {
			t.Fatal(err)
		}
		f.service.SetAutoApprove(false)

		pkgA.Manifest.Version = "2.0.0"
		pkgA.Files["one.js"] = []byte(`export default () => ({a:2})`)
		sourceFixtureDirectory(t, dirA, pkgA)

		pkgB.Manifest.Version = "2.0.0"
		pkgB.Manifest.Permissions = []string{model.PluginPermExec}
		pkgB.Files["one.js"] = []byte(`export default () => ({b:2})`)
		sourceFixtureDirectory(t, dirB, pkgB)

		assess, err := f.service.AssessPluginToolApproval(f.ctx, "plugin.install", raw(t, map[string]any{
			"op":    "update",
			"names": []string{"local-m8-a", "local-m8-b"},
		}))
		if err != nil {
			t.Fatal(err)
		}
		if !assess.RequiresApproval || !assess.DisableSessionAllow || assess.ExecWarning != model.PluginExecWarningMessage {
			t.Fatalf("batch assessment missed second package exec warning: %+v", assess)
		}
		if len(assess.ApprovedTargets) != 2 {
			t.Fatalf("expected 2 frozen ApprovedTargets, got %+v", assess.ApprovedTargets)
		}
		var capsObj struct {
			Packages []struct {
				Name   string `json:"name"`
				Digest string `json:"digest"`
			} `json:"packages"`
		}
		if err := json.Unmarshal(assess.Capabilities, &capsObj); err != nil || len(capsObj.Packages) != 2 {
			t.Fatalf("expected both packages in batch capabilities, got %s %v", assess.Capabilities, err)
		}
	})
}

func TestPhase3AM10SandboxedUIVisibilityEscalationPausesReloadAndRemount(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		f.service.SetAutoApprove(false)

		dir := t.TempDir()
		b := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name: "local-m10", Description: "Test fixture",
				Version:    "1.0.0",
				Visibility: model.PluginVisibilityAdmin,
				UI:         &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "M10"}}},
			},
			Files: map[string][]byte{"index.html": []byte("<h1>Admin Only</h1>")},
		}
		sourceFixtureDirectory(t, dir, b)
		if _, err := f.service.Install(f.ctx, model.PluginBundle{}, dir); err != nil {
			t.Fatalf("initial sandboxed-ui admin dev mount: %v", err)
		}
		rowBefore, err := f.store.PluginPackage(f.ctx, "local-m10")
		if err != nil {
			t.Fatal(err)
		}

		b.Manifest.Visibility = model.PluginVisibilityWorkspace
		sourceFixtureDirectory(t, dir, b)
		if _, err := f.service.ResolveViewPackage(f.ctx, "local-m10"); !errors.Is(err, ErrApprovalRequired) {
			t.Fatalf("live reload admin->workspace = %v, want ErrApprovalRequired", err)
		}
		rowAfterHot, err := f.store.PluginPackage(f.ctx, "local-m10")
		if err != nil || rowAfterHot.Digest != rowBefore.Digest {
			t.Fatalf("hot reload changed digest on visibility escalation: before=%s after=%s err=%v", rowBefore.Digest, rowAfterHot.Digest, err)
		}

		if _, err := f.service.Install(f.ctx, model.PluginBundle{}, dir); !errors.Is(err, ErrApprovalRequired) {
			t.Fatalf("remount admin->workspace = %v, want ErrApprovalRequired", err)
		}
		rowAfterRemount, err := f.store.PluginPackage(f.ctx, "local-m10")
		if err != nil || rowAfterRemount.Digest != rowBefore.Digest {
			t.Fatalf("remount changed digest on visibility escalation: before=%s after=%s err=%v", rowBefore.Digest, rowAfterRemount.Digest, err)
		}

		b.Manifest.Visibility = ""
		sourceFixtureDirectory(t, dir, b)
		if _, err := f.service.ResolveViewPackage(f.ctx, "local-m10"); !errors.Is(err, ErrApprovalRequired) {
			t.Fatalf("live reload admin->default(workspace) = %v, want ErrApprovalRequired", err)
		}

		approved, err := f.service.Approve(f.ctx, "local-m10", "", true)
		if err != nil || approved.Capabilities.Visibility != model.PluginVisibilityWorkspace {
			t.Fatalf("Approve after visibility escalation = %+v %v", approved, err)
		}
		if pkg, err := f.service.ResolveViewPackage(f.ctx, "local-m10"); err != nil || pkg.Row.EffectiveVisibility(pkg.Manifest) != model.PluginVisibilityWorkspace {
			t.Fatalf("ResolveViewPackage after approval = %+v %v", pkg, err)
		}
	})
}

var _ auth.Principal
var _ db.Store
