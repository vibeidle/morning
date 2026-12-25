package plugin

import (
	"encoding/json/jsontext"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func TestM4SyncAutomationsOnEditUndoAndWatcherReload(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		f.service.SetAutoApprove(true)

		initialManifest := `{
  "name": "m4-auto-sync",
  "version": "1.0.0",
  "title": "M4 Sync",
  "description": "M4 automation sync test",
  "tools": {
    "run": {
      "script": "src/run.js",
      "description": "Run job",
      "readOnly": true,
      "inputSchema": {"type": "object"},
      "outputSchema": {"type": "object"}
    }
  },
  "automation": {
    "rules": [
      {
        "key": "nightly",
        "name": "Nightly Rollup",
        "trigger": "cron",
        "cron": "0 23 * * *",
        "action": {"kind": "tool", "tool": "run", "input": {}}
      }
    ]
  }
}`
		created, err := f.service.CreateLocal(f.ctx, PluginCreateInput{
			Name:        "m4-auto-sync",
			Title:       "M4 Sync",
			Description: "M4 automation sync test",
			UI:          &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "Main"}}},
			Files: map[string]string{
				"index.html": "<h1>M4</h1>",
				"src/run.js": `export default () => ({ ok: true });`,
			},
		})
		if err != nil {
			t.Fatalf("CreateLocal: %v", err)
		}
		initEdit, err := f.service.EditLocal(f.ctx, PluginEditInput{
			Name:          created.Package,
			IfMatchDigest: created.Digest,
			Ops: []PluginEditOp{{
				Op:    "patchManifest",
				Patch: jsontext.Value(`{"tools":{"run":{"script":"src/run.js","description":"Run job","readOnly":true,"inputSchema":{"type":"object"},"outputSchema":{"type":"object"}}},"automation":{"rules":[{"key":"nightly","name":"Nightly Rollup","trigger":"cron","cron":"0 23 * * *","action":{"kind":"tool","tool":"run"}}]}}`),
			}},
			Summary: "Add initial automation",
		})
		if err != nil {
			t.Fatalf("EditLocal(initial automation): %v", err)
		}

		listAutos := func(pkg string) []model.Automation {
			t.Helper()
			rows, err := f.store.AutomationsByOwnerPlugin(f.ctx, pkg)
			if err != nil {
				t.Fatal(err)
			}
			return rows
		}

		rows := listAutos(created.Package)
		if len(rows) != 1 || rows[0].Cron != "0 23 * * *" {
			t.Fatalf("initial automations = %+v, want 1 row with cron 0 23 * * *", rows)
		}

		if err := f.store.UpdateAutomation(f.ctx, rows[0].ID, map[string]any{"enabled": false}); err != nil {
			t.Fatalf("disable automation manually: %v", err)
		}

		edit1, err := f.service.EditLocal(f.ctx, PluginEditInput{
			Name:          created.Package,
			IfMatchDigest: initEdit.Digest,
			Ops: []PluginEditOp{{
				Op:    "patchManifest",
				Patch: jsontext.Value(`{"automation":{"rules":[{"key":"nightly","name":"Morning Rollup","trigger":"cron","cron":"0 9 * * *","action":{"kind":"tool","tool":"run"}},{"key":"extra","name":"Extra Rollup","trigger":"cron","cron":"5 5 * * *","action":{"kind":"tool","tool":"run"}}]}}`),
			}},
			Summary: "Update cron and add automation",
		})
		if err != nil {
			t.Fatalf("EditLocal(update+add): %v", err)
		}

		rowsAfterEdit1 := listAutos(created.Package)
		if len(rowsAfterEdit1) != 2 {
			t.Fatalf("automations after edit1 = %+v, want 2 rows", rowsAfterEdit1)
		}
		byKey := map[string]model.Automation{}
		for _, r := range rowsAfterEdit1 {
			byKey[r.DedupKey] = r
		}
		nightly := byKey[model.PluginAutomationDedupKey(created.Package, "nightly")]
		extra := byKey[model.PluginAutomationDedupKey(created.Package, "extra")]
		if nightly.Cron != "0 9 * * *" || nightly.Enabled {
			t.Fatalf("nightly after edit1 = cron:%q enabled:%v, want cron 0 9 * * * and enabled=false preserved", nightly.Cron, nightly.Enabled)
		}
		if extra.Cron != "5 5 * * *" {
			t.Fatalf("extra after edit1 = %+v, want cron 5 5 * * *", extra)
		}

		if _, err := f.service.EditLocal(f.ctx, PluginEditInput{
			Name:          created.Package,
			IfMatchDigest: edit1.Digest,
			Ops: []PluginEditOp{{
				Op:    "patchManifest",
				Patch: jsontext.Value(`{"automation": {"rules": []}}`),
			}},
			Summary: "Delete all automations",
		}); err != nil {
			t.Fatalf("EditLocal(delete all): %v", err)
		}
		for _, r := range listAutos(created.Package) {
			if !r.Suspended {
				t.Fatalf("removed automation must be suspended, got %+v", r)
			}
		}

		if _, err := f.service.UndoLocal(f.ctx, created.Package); err != nil {
			t.Fatalf("UndoLocal: %v", err)
		}
		rowsAfterUndo := listAutos(created.Package)
		if len(rowsAfterUndo) != 2 {
			t.Fatalf("automations after UndoLocal = %+v, want 2 restored rows", rowsAfterUndo)
		}

		devDir := filepath.Join(t.TempDir(), "dev-watch-auto")
		if err := os.MkdirAll(filepath.Join(devDir, "src"), 0o755); err != nil {
			t.Fatal(err)
		}
		devManifestV1 := strings.ReplaceAll(initialManifest, "m4-auto-sync", "m4-dev-watch")
		if err := os.WriteFile(filepath.Join(devDir, "plugin.json"), []byte(devManifestV1), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(devDir, "src", "run.js"), []byte(`export default () => ({ ok: true });`), 0o600); err != nil {
			t.Fatal(err)
		}
		devBundle, err := ReadDirectory(devDir)
		if err != nil {
			t.Fatalf("ReadDirectory: %v", err)
		}
		if _, err := f.service.Install(f.ctx, devBundle, devDir); err != nil {
			t.Fatalf("Install dev: %v", err)
		}
		if devRows := listAutos("m4-dev-watch"); len(devRows) != 1 || devRows[0].Cron != "0 23 * * *" {
			t.Fatalf("initial dev automations = %+v, want 0 23 * * *", devRows)
		}

		devManifestV2 := strings.Replace(devManifestV1, "0 23 * * *", "0 7 * * *", 1)
		if err := os.WriteFile(filepath.Join(devDir, "plugin.json"), []byte(devManifestV2), 0o600); err != nil {
			t.Fatal(err)
		}
		sig, sigOK := statDirectory(devDir, f.service.statMeta)
		f.service.syncWatchedPackage(f.ctx, "m4-dev-watch", sig, sigOK)
		if devRows2 := listAutos("m4-dev-watch"); len(devRows2) != 1 || devRows2[0].Cron != "0 7 * * *" {
			t.Fatalf("dev automations after watcher reload = %+v, want 0 7 * * *", devRows2)
		}
	})
}

func TestM6CreateAndForkGracefullyFallbackWhenGitStubFails(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell stub test")
	}
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		stubDir := t.TempDir()
		stubGit := filepath.Join(stubDir, "git")
		script := "#!/bin/sh\nmkdir -p .git\necho 'xcode-select: note: No developer tools were found' >&2\nexit 1\n"
		if err := os.WriteFile(stubGit, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", stubDir+string(os.PathListSeparator)+os.Getenv("PATH"))

		f := setup(t, h)
		f.service.SetAutoApprove(true)

		created, err := f.service.CreateLocal(f.ctx, PluginCreateInput{
			Name:        "m6-nogit",
			Title:       "No Git Plugin",
			Description: "No git plugin",
			UI:          &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "Main"}}},
			Files: map[string]string{
				"index.html": "<h1>Hello v1</h1>",
			},
		})
		if err != nil {
			t.Fatalf("CreateLocal with failing git stub failed: %v", err)
		}

		pkgDir := created.DirPath
		if _, err := os.Stat(filepath.Join(pkgDir, ".git")); !os.IsNotExist(err) {
			t.Fatalf("half-created .git directory should be removed on init failure, stat err=%v", err)
		}
		if gitCanUndo(f.ctx, pkgDir) {
			t.Fatal("gitCanUndo must be false when git init failed")
		}

		if _, err := f.service.EditLocal(f.ctx, PluginEditInput{
			Name:          created.Package,
			IfMatchDigest: created.Digest,
			Ops:           []PluginEditOp{{Op: "putFile", Path: "index.html", Content: "<h1>Hello v2</h1>"}},
			Summary:       "Edit without git",
		}); err != nil {
			t.Fatalf("subsequent EditLocal after git stub fallback failed: %v", err)
		}
		if gitCanUndo(f.ctx, pkgDir) {
			t.Fatal("gitCanUndo must remain false when git is unavailable")
		}

		forked, err := f.service.ForkPackage(f.ctx, created.Package, "m6-nogit-fork")
		if err != nil {
			t.Fatalf("ForkPackage with failing git stub failed: %v", err)
		}
		forkRow, err := f.store.PluginPackage(f.ctx, forked.Name)
		if err != nil {
			t.Fatal(err)
		}
		forkDir := f.service.packageDirectory(forkRow)
		if _, err := os.Stat(filepath.Join(forkDir, ".git")); !os.IsNotExist(err) {
			t.Fatalf("half-created .git directory in forked plugin should be removed, stat err=%v", err)
		}
		if gitCanUndo(f.ctx, forkDir) {
			t.Fatal("gitCanUndo must be false for forked plugin when git stub failed")
		}
	})
}

func TestM8UIOnlyImportedTSModulesDoNotTriggerApproval(t *testing.T) {
	t.Parallel()
	baseManifest := model.PluginManifest{
		Name:    "m8-multi-tsx",
		Version: "1.0.0",
		UI: &model.PluginUI{
			Pages: []model.PluginUIPage{{ID: "main", Entry: "src/main.tsx", Title: "App"}},
		},
		Tools: map[string]model.PluginTool{
			"run": {
				Description:  "Backend function",
				Script:       "functions/run.js",
				ReadOnly:     true,
				InputSchema:  jsontext.Value(`{"type":"object"}`),
				OutputSchema: jsontext.Value(`{"type":"object"}`),
			},
		},
	}

	oldBundle := model.PluginBundle{
		Manifest: baseManifest,
		Files: map[string][]byte{
			"src/main.tsx":     []byte(`import { greeting } from "./a"; import { shared } from "./shared"; export default function App() { return <div>{greeting}{shared}</div>; }`),
			"src/a.ts":         []byte(`export const greeting = "hello v1";`),
			"src/shared.ts":    []byte(`export const shared = "shared v1";`),
			"functions/run.js": []byte(`import { shared } from "../src/shared"; export default () => ({ shared });`),
		},
	}
	oldDigest := bundleDigest(oldBundle)
	oldCaps := ExtractCapabilities(oldBundle, oldDigest, scanBundle(oldBundle), nil)
	capsJSON, err := sqltype.EncodeJSON(oldCaps)
	if err != nil {
		t.Fatal(err)
	}
	manifestJSON, err := sqltype.EncodeJSON(baseManifest)
	if err != nil {
		t.Fatal(err)
	}
	oldRow := &model.PluginPackage{
		Name:                     baseManifest.Name,
		Origin:                   model.PluginOriginLocal,
		Enabled:                  true,
		Digest:                   oldDigest,
		Manifest:                 manifestJSON,
		ApprovedBy:               "admin",
		ApprovedCapabilitiesJSON: capsJSON,
		UpdatedAt:                time.Now().UTC(),
	}

	uiOnlyEdit := model.PluginBundle{
		Manifest: baseManifest,
		Files: map[string][]byte{
			"src/main.tsx":     oldBundle.Files["src/main.tsx"],
			"src/a.ts":         []byte(`export const greeting = "hello v2";`),
			"src/shared.ts":    oldBundle.Files["src/shared.ts"],
			"functions/run.js": oldBundle.Files["functions/run.js"],
		},
	}
	assessUI, err := AssessBundleChange(oldRow, &oldBundle, uiOnlyEdit)
	if err != nil {
		t.Fatalf("AssessBundleChange(ui-only): %v", err)
	}
	if assessUI.RequiresApproval {
		t.Fatalf("editing UI-only imported module src/a.ts must NOT require approval, got %+v", assessUI)
	}

	sharedEdit := model.PluginBundle{
		Manifest: baseManifest,
		Files: map[string][]byte{
			"src/main.tsx":     oldBundle.Files["src/main.tsx"],
			"src/a.ts":         oldBundle.Files["src/a.ts"],
			"src/shared.ts":    []byte(`export const shared = "shared v2";`),
			"functions/run.js": oldBundle.Files["functions/run.js"],
		},
	}
	assessShared, err := AssessBundleChange(oldRow, &oldBundle, sharedEdit)
	if err != nil {
		t.Fatalf("AssessBundleChange(shared): %v", err)
	}
	if !assessShared.RequiresApproval || !assessShared.DisableSessionAllow {
		t.Fatalf("editing module shared with backend must require approval with DisableSessionAllow, got %+v", assessShared)
	}
}

func TestInspectRuntimeIncludesPhase4BridgePrimitives(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		res, err := f.service.InspectRuntime(f.ctx)
		if err != nil {
			t.Fatalf("InspectRuntime: %v", err)
		}
		for _, want := range []string{"morning.ui.setRoute", "morning.ui.askAssistant", "morning.kv.list", "morning.kv.patch"} {
			if !slices.Contains(res.BridgePrimitives, want) {
				t.Fatalf("InspectRuntime BridgePrimitives missing %q: %+v", want, res.BridgePrimitives)
			}
		}
	})
}

func TestRestoreDBRowPreservesDisabledAutomationState(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		f.service.SetAutoApprove(true)

		created, err := f.service.CreateLocal(f.ctx, PluginCreateInput{
			Name:        "local-rollback-auto",
			Title:       "Rollback Auto",
			Description: "Rollback disabled automation state test",
			UI:          &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "Main"}}},
			Files: map[string]string{
				"index.html":        "<h1>Rollback</h1>",
				"functions/tick.js": `export default () => ({ ok: true });`,
			},
		})
		if err != nil {
			t.Fatalf("CreateLocal: %v", err)
		}
		if _, err := f.service.EditLocal(f.ctx, PluginEditInput{
			Name:          created.Package,
			IfMatchDigest: created.Digest,
			Ops: []PluginEditOp{{
				Op:    "patchManifest",
				Patch: jsontext.Value(`{"tools":{"tick":{"script":"functions/tick.js","description":"Tick","readOnly":true,"inputSchema":{"type":"object"},"outputSchema":{"type":"object"}}},"automation":{"rules":[{"key":"nightly","name":"Nightly Job","trigger":"cron","cron":"0 2 * * *","action":{"kind":"tool","tool":"tick"}}]}}`),
			}},
			Summary: "Add nightly automation",
		}); err != nil {
			t.Fatalf("EditLocal: %v", err)
		}

		autos, err := f.store.AutomationsByOwnerPlugin(f.ctx, created.Package)
		if err != nil || len(autos) != 1 {
			t.Fatalf("expected 1 automation, got %d %v", len(autos), err)
		}
		autoID := autos[0].ID
		if err := f.store.UpdateAutomation(f.ctx, autoID, map[string]any{"enabled": false}); err != nil {
			t.Fatalf("disable automation: %v", err)
		}

		origRow, err := f.store.PluginPackage(f.ctx, created.Package)
		if err != nil {
			t.Fatalf("PluginPackage: %v", err)
		}
		oldBundle, err := ReadDirectory(filepath.Join(f.service.directory, created.Package))
		if err != nil {
			t.Fatalf("ReadDirectory: %v", err)
		}

		if err := f.store.WorkspaceWrite(f.ctx, func(tx *db.WorkspaceTx) error {
			return tx.DeletePluginAutomation(autoID)
		}); err != nil {
			t.Fatalf("simulate edit deleting automation: %v", err)
		}

		prevEnabled := map[string]bool{
			model.PluginAutomationDedupKey(created.Package, "nightly"): false,
		}
		if err := f.service.restoreDBRow(origRow, oldBundle, false, map[string]struct{}{}, prevEnabled); err != nil {
			t.Fatalf("restoreDBRow: %v", err)
		}

		restored, err := f.store.AutomationsByOwnerPlugin(f.ctx, created.Package)
		if err != nil {
			t.Fatalf("AutomationsByOwnerPlugin after restore: %v", err)
		}
		if len(restored) != 1 {
			t.Fatalf("expected 1 restored automation, got %d", len(restored))
		}
		if restored[0].Enabled {
			t.Fatalf("restoreDBRow must preserve user-disabled enabled=false state, got enabled=true")
		}
	})
}
