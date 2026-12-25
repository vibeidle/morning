package plugin

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/event"
	"github.com/vibeidle/morning/internal/base/pluginview"
	"github.com/vibeidle/morning/internal/morning/model"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
)

func decodePluginChangedEvents(raw []event.Event) []model.PluginChanged {
	var out []model.PluginChanged
	for _, ev := range raw {
		if ev.Type != event.PluginChanged {
			continue
		}
		var payload model.PluginChanged
		if json.Unmarshal(ev.Data, &payload) == nil {
			out = append(out, payload)
		}
	}
	return out
}

func interactiveChatCtx(baseCtx context.Context, sessionID string) context.Context {
	return morningtool.WithAccess(baseCtx, morningtool.Access{
		ChatSessionID: sessionID,
		ChatMessageID: "msg_1",
		Subject:       "local_admin",
		Management:    true,
	})
}

func TestPhase3BCreateReadEditGitUndoAndNoDuplicateEvents(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		fixture := setup(t, handle)
		pub := &recordingPublisher{}
		fixture.service.SetPublisher(pub)
		fixture.service.watchInterval = 40 * time.Millisecond
		fixture.service.watchDebounce = 20 * time.Millisecond
		fixture.service.StartWatcher(fixture.ctx)
		t.Cleanup(fixture.service.Close)

		chatCtx := interactiveChatCtx(fixture.ctx, "chat_sess_3b")

		createArgs := raw(t, map[string]any{
			"title":       "Weekly Stats Board",
			"description": "Live weekly stats",
			"icon":        "trending-up",
			"ui": map[string]any{
				"pages": []map[string]any{
					{"id": "main", "title": "Weekly Stats", "entry": "src/index.html"},
				},
			},
			"configSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"apiToken": map[string]any{"type": "string", "writeOnly": true},
					"goal":     map[string]any{"type": "number", "default": 10},
				},
			},
			"files": map[string]string{
				"src/index.html": `<!doctype html><html><head><link rel="stylesheet" href="./style.css"></head><body><h1>Stats v0</h1></body></html>`,
				"src/style.css":  `body { color: #111; }`,
			},
		})
		createOut, err := fixture.catalog.Call(chatCtx, "plugin.create", "", createArgs)
		if err != nil {
			t.Fatalf("plugin.create failed: %v", err)
		}
		var created PluginCreateResult
		if err := json.Unmarshal([]byte(createOut), &created); err != nil {
			t.Fatalf("unmarshal create result: %v", err)
		}
		if created.Package != "weekly-stats-board" || created.Origin != model.PluginOriginLocal || created.UIDigest == "" {
			t.Fatalf("unexpected create result: %+v", created)
		}
		if created.PageURL != "/plugins/weekly-stats-board/main" {
			t.Fatalf("unexpected pageURL: %q", created.PageURL)
		}
		if _, err := os.Stat(filepath.Join(created.DirPath, ".git")); err != nil {
			t.Fatalf("expected git init on create: %v", err)
		}

		if _, err := fixture.service.SetConfig(fixture.ctx, created.Package, jsontext.Value(`{"apiToken":"super-secret-value-999"}`), false); err != nil {
			t.Fatalf("SetConfig secret failed: %v", err)
		}

		readOut, err := fixture.catalog.Call(chatCtx, "plugin.read", "", raw(t, map[string]any{
			"name":      created.Package,
			"path":      "src/index.html",
			"startLine": 1,
			"endLine":   5,
			"search":    "Stats v0",
		}))
		if err != nil {
			t.Fatalf("plugin.read failed: %v", err)
		}
		if strings.Contains(readOut, "super-secret-value-999") {
			t.Fatalf("plugin.read leaked writeOnly secret: %s", readOut)
		}
		var readRes PluginReadResult
		if err := json.Unmarshal([]byte(readOut), &readRes); err != nil {
			t.Fatalf("unmarshal read result: %v", err)
		}
		if readRes.File == nil || !strings.Contains(readRes.File.Content, "1: ") || len(readRes.Matches) == 0 {
			t.Fatalf("expected file slice and search match: %+v", readRes)
		}

		if _, err := fixture.catalog.Call(chatCtx, "plugin.create", "", raw(t, map[string]any{
			"name":  created.Package,
			"title": "Duplicate",
			"ui":    map[string]any{"pages": []map[string]any{{"id": "main", "title": "Dup", "entry": "index.html"}}},
			"files": map[string]string{"index.html": "<html></html>"},
		})); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("expected conflict for duplicate package name, got %v", err)
		}

		if _, err := fixture.catalog.Call(chatCtx, "plugin.edit", "", raw(t, map[string]any{
			"name":          created.Package,
			"ifMatchDigest": readRes.Digest,
			"ops": []map[string]any{
				{"op": "putFile", "path": ".bin/run.sh", "content": "#!/bin/sh\necho hi"},
			},
		})); err == nil {
			t.Fatalf("expected N4 error when writing ignored path .bin/run.sh")
		}

		pub.take()
		digest := readRes.Digest
		for i := 1; i <= 5; i++ {
			oldColor := "#111"
			if i > 1 {
				oldColor = "#22" + string(rune('0'+i-1))
			}
			newColor := "#22" + string(rune('0'+i))
			editOut, err := fixture.catalog.Call(chatCtx, "plugin.edit", "", raw(t, map[string]any{
				"name":          created.Package,
				"ifMatchDigest": digest,
				"summary":       "Update CSS color",
				"ops": []map[string]any{
					{"op": "replace", "path": "src/style.css", "oldText": oldColor, "newText": newColor},
				},
			}))
			if err != nil {
				t.Fatalf("edit %d failed: %v", i, err)
			}
			var editRes PluginEditResult
			if err := json.Unmarshal([]byte(editOut), &editRes); err != nil {
				t.Fatalf("unmarshal edit %d: %v", i, err)
			}
			if !editRes.CSSOnly {
				t.Fatalf("edit %d expected cssOnly=true", i)
			}
			digest = editRes.Digest
		}

		time.Sleep(180 * time.Millisecond)
		events := decodePluginChangedEvents(pub.take())
		if len(events) != 5 {
			t.Fatalf("expected exactly 5 deduplicated plugin.changed events after 5 edits, got %d: %+v", len(events), events)
		}
		for _, ev := range events {
			if ev.SourceSessionID != "chat_sess_3b" || !ev.CSSOnly {
				t.Fatalf("unexpected plugin.changed payload: %+v", ev)
			}
		}

		undoRes, err := fixture.service.UndoLocal(fixture.ctx, created.Package)
		if err != nil {
			t.Fatalf("UndoLocal failed: %v", err)
		}
		cssAfterUndo, err := os.ReadFile(filepath.Join(created.DirPath, "src/style.css"))
		if err != nil {
			t.Fatalf("read css after undo: %v", err)
		}
		if !strings.Contains(string(cssAfterUndo), "#224") || !undoRes.CanUndo {
			t.Fatalf("expected undo to revert #225 -> #224 with canUndo=true, got css=%q res=%+v", string(cssAfterUndo), undoRes)
		}

		if err := os.WriteFile(filepath.Join(created.DirPath, "src/style.css"), []byte("body { color: #999; }"), 0o644); err != nil {
			t.Fatalf("external edit failed: %v", err)
		}
		if _, err := fixture.catalog.Call(chatCtx, "plugin.edit", "", raw(t, map[string]any{
			"name":          created.Package,
			"ifMatchDigest": undoRes.Digest,
			"ops": []map[string]any{
				{"op": "putFile", "path": "src/style.css", "content": "body { color: #000; }"},
			},
		})); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("expected conflict after external IDE edit, got %v", err)
		}
		cssStillExternal, _ := os.ReadFile(filepath.Join(created.DirPath, "src/style.css"))
		if !strings.Contains(string(cssStillExternal), "#999") {
			t.Fatalf("external IDE edit was overwritten: %q", string(cssStillExternal))
		}
	})
}

func TestPhase3BUIOnlyEditDoesNotInterruptInFlightFunction(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		fixture := setup(t, handle)
		fixture.service.SetAutoApprove(true)
		chatCtx := interactiveChatCtx(fixture.ctx, "chat_inflight")

		createReq := PluginCreateInput{
			Name:        "hybrid-app",
			Title:       "Hybrid App",
			Permissions: []string{model.PluginPermLibraryRead},
			UI: &model.PluginUI{
				Pages: []model.PluginUIPage{{ID: "main", Title: "Main", Entry: "src/index.html"}},
			},
			Files: map[string]string{
				"src/index.html": `<!doctype html><html><head><link rel="stylesheet" href="./style.css"></head><body><h1>v1</h1></body></html>`,
				"src/style.css":  `h1 { color: red; }`,
				"src/fn.js":      `export default async () => ({ ok: true })`,
			},
		}
		if _, err := fixture.catalog.Call(chatCtx, "plugin.create", "", raw(t, createReq)); err == nil {
			t.Fatalf("expected privileged plugin.create via Chat to require pre-write approval")
		}
		created, err := fixture.service.CreateLocal(chatCtx, createReq)
		if err != nil {
			t.Fatalf("CreateLocal hybrid-app: %v", err)
		}

		patched, err := fixture.service.EditLocal(chatCtx, PluginEditInput{
			Name:          "hybrid-app",
			IfMatchDigest: created.Digest,
			Ops: []PluginEditOp{
				{
					Op: "patchManifest",
					Patch: raw(t, map[string]any{
						"tools": map[string]any{
							"slow": map[string]any{
								"script":       "src/fn.js",
								"description":  "Slow function",
								"readOnly":     true,
								"inputSchema":  map[string]any{"type": "object"},
								"outputSchema": map[string]any{"type": "object"},
							},
						},
					}),
				},
			},
		})
		if err != nil {
			t.Fatalf("add function via patchManifest: %v", err)
		}

		admitted, err := fixture.service.admitCall(fixture.ctx, "hybrid-app", false)
		if err != nil {
			t.Fatalf("admitCall: %v", err)
		}
		defer admitted.release()

		editCSSOut, err := fixture.catalog.Call(chatCtx, "plugin.edit", "", raw(t, map[string]any{
			"name":          "hybrid-app",
			"ifMatchDigest": patched.Digest,
			"ops": []map[string]any{
				{"op": "replace", "path": "src/style.css", "oldText": "red", "newText": "blue"},
				{"op": "replace", "path": "src/index.html", "oldText": "v1", "newText": "v2"},
			},
		}))
		if err != nil {
			t.Fatalf("UI-only edit while function in flight failed: %v", err)
		}
		if editCSSOut == "" {
			t.Fatalf("expected non-empty edit output")
		}
		if err := admitted.ctx.Err(); err != nil {
			t.Fatalf("in-flight call context was canceled by UI-only edit: %v", err)
		}
	})
}

func TestPhase3BForkClearsSensitiveStateAndWarnsOnHooks(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		fixture := setup(t, handle)
		fixture.service.SetAutoApprove(true)

		bundle := todoBundle()
		bundle.Manifest.Name = "origin-hooked"
		bundle.Manifest.Hooks = map[string]model.PluginHook{
			model.HookAfter: {Script: "src/hook.js"},
		}
		bundle.Files["src/hook.js"] = []byte(`export default async () => ({})`)
		bundle.Manifest.UI = &model.PluginUI{
			Pages:   []model.PluginUIPage{{ID: "main", Title: "Main", Entry: "src/index.html"}},
			Panels:  []model.PluginUIPanel{{ID: "side", Slot: "entity.detail", Title: "Side", Entry: "src/index.html"}},
			Actions: []model.PluginUIAction{{ID: "act", Placement: "table.toolbar", Title: "Act", Open: "main"}},
		}
		bundle.Files["src/index.html"] = []byte(`<!doctype html><html><body>hi</body></html>`)
		bundle.Manifest.ConfigSchema = jsontext.Value(`{"type":"object","properties":{"secret":{"type":"string","writeOnly":true},"label":{"type":"string","default":"a"}}}`)
		install(t, fixture, bundle)

		if _, err := fixture.service.SetConfig(fixture.ctx, "origin-hooked", jsontext.Value(`{"secret":"top-secret-key","label":"custom"}`), false); err != nil {
			t.Fatalf("SetConfig: %v", err)
		}
		if _, err := fixture.service.SetPinnedPages(fixture.ctx, "origin-hooked", []string{"main"}); err != nil {
			t.Fatalf("SetPinnedPages: %v", err)
		}
		if _, err := fixture.service.SetAcceptedMounts(fixture.ctx, "origin-hooked", model.PluginAcceptedMounts{
			Panels:  []model.PluginAcceptedPanelMount{{PanelID: "side", Slot: "entity.detail"}},
			Actions: []model.PluginAcceptedActionMount{{ActionID: "act", Placement: "table.toolbar"}},
		}); err != nil {
			t.Fatalf("SetAcceptedMounts: %v", err)
		}

		fixture.service.SetAutoApprove(false)
		forkRes, err := fixture.service.ForkPackage(fixture.ctx, "origin-hooked", "forked-copy")
		if err != nil {
			t.Fatalf("ForkPackage failed: %v", err)
		}
		if forkRes.Origin != model.PluginOriginLocal || forkRes.ForkedFrom.Name != "origin-hooked" {
			t.Fatalf("unexpected fork metadata: %+v", forkRes)
		}
		if !forkRes.ApprovalRequired || forkRes.Enabled {
			t.Fatalf("privileged fork without pre-approval must stay disabled pending approval: %+v", forkRes)
		}
		if len(forkRes.Warnings) == 0 {
			t.Fatalf("expected duplicate hooks warning when forking enabled plugin with hooks")
		}

		row, err := fixture.service.packageRow(fixture.ctx, "forked-copy")
		if err != nil {
			t.Fatalf("lookup forked row: %v", err)
		}
		if strings.Contains(string(row.UserConfig.Bytes()), "top-secret-key") {
			t.Fatalf("fork leaked writeOnly secret: %s", string(row.UserConfig.Bytes()))
		}
		if len(row.PinnedPagesJSON.Bytes()) != 0 || len(row.AcceptedMountsJSON.Bytes()) != 0 {
			t.Fatalf("fork must clear pins and mounts: pins=%s mounts=%s", row.PinnedPagesJSON.Bytes(), row.AcceptedMountsJSON.Bytes())
		}

		chatCtx := interactiveChatCtx(fixture.ctx, "chat_edit_installed")
		if _, err := fixture.catalog.Call(chatCtx, "plugin.edit", "", raw(t, map[string]any{
			"name":          "origin-hooked",
			"ifMatchDigest": "any",
			"ops":           []map[string]any{{"op": "putFile", "path": "src/a.txt", "content": "x"}},
		})); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("expected permission_denied editing installed plugin, got %v", err)
		}
	})
}

func TestPhase3BKeepLastGoodRenderAndMountInvalidation(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		fixture := setup(t, handle)
		chatCtx := interactiveChatCtx(fixture.ctx, "chat_klgr")

		createOut, err := fixture.catalog.Call(chatCtx, "plugin.create", "", raw(t, map[string]any{
			"name":  "klgr-demo",
			"title": "KLGR Demo",
			"ui": map[string]any{
				"pages":   []map[string]any{{"id": "main", "title": "Main", "entry": "src/index.html"}},
				"panels":  []map[string]any{{"id": "card", "slot": "entity.detail", "title": "Card", "entry": "src/index.html"}},
				"actions": []map[string]any{{"id": "btn", "placement": "table.toolbar", "title": "Btn", "open": "main"}},
			},
			"files": map[string]string{
				"src/index.html": `<!doctype html><html><body><p>GOOD_V1</p></body></html>`,
			},
		}))
		if err != nil {
			t.Fatalf("create klgr-demo: %v", err)
		}
		var created PluginCreateResult
		_ = json.Unmarshal([]byte(createOut), &created)

		doc1, err := fixture.service.ViewDocument(fixture.ctx, "klgr-demo", "main", created.UIDigest, "")
		if err != nil || doc1 == nil {
			t.Fatalf("ViewDocument good v1 failed: %v", err)
		}

		if err := os.WriteFile(filepath.Join(created.DirPath, "plugin.json"), []byte(`{broken json`), 0o644); err != nil {
			t.Fatal(err)
		}
		fixture.service.evictBundle("klgr-demo")

		list, err := fixture.service.ManagementList(fixture.ctx)
		if err != nil {
			t.Fatalf("ManagementList failed: %v", err)
		}
		var found *model.PluginSummary
		for i := range list {
			if list[i].Name == "klgr-demo" {
				found = &list[i]
			}
		}
		if found == nil || found.UI == nil || found.UI.Digest != created.UIDigest || found.ViewError == "" {
			t.Fatalf("expected Keep Last Good Render digest + viewError in ManagementList, got %+v", found)
		}
		docFallback, err := fixture.service.ViewDocument(fixture.ctx, "klgr-demo", "main", created.UIDigest, "")
		if err != nil || docFallback == nil {
			t.Fatalf("expected ViewDocument to serve last good render on broken edit, got %v", err)
		}

		restarted := New(fixture.store, fixture.catalog, fixture.runtime, fixture.workspace, fixture.service.directory)
		if _, err := restarted.ViewDocument(fixture.ctx, "klgr-demo", "main", created.UIDigest, ""); err == nil {
			t.Fatalf("expected error after service restart clears in-memory last good render")
		}

		goodManifestBytes, _ := marshalManifestForDisk(model.PluginManifest{
			Name: "klgr-demo", Description: "Test fixture",
			Version: "0.1.0-local",
			Title:   "KLGR Demo",
			UI: &model.PluginUI{
				Pages:   []model.PluginUIPage{{ID: "main", Title: "Main", Entry: "src/index.html"}},
				Panels:  []model.PluginUIPanel{{ID: "card", Slot: "entity.detail", Title: "Card", Entry: "src/index.html"}},
				Actions: []model.PluginUIAction{{ID: "btn", Placement: "table.toolbar", Title: "Btn", Open: "main"}},
			},
		})
		_ = os.WriteFile(filepath.Join(created.DirPath, "plugin.json"), goodManifestBytes, 0o644)
		fixture.service.evictBundle("klgr-demo")

		if _, err := fixture.service.SetAcceptedMounts(fixture.ctx, "klgr-demo", model.PluginAcceptedMounts{
			Panels:  []model.PluginAcceptedPanelMount{{PanelID: "card", Slot: "entity.detail"}},
			Actions: []model.PluginAcceptedActionMount{{ActionID: "btn", Placement: "table.toolbar"}},
		}); err != nil {
			t.Fatalf("SetAcceptedMounts: %v", err)
		}

		readNow, err := fixture.service.ReadPackage(fixture.ctx, PluginReadInput{Name: "klgr-demo"})
		if err != nil {
			t.Fatal(err)
		}
		mountChangeOps := []PluginEditOp{
			{
				Op: "patchManifest",
				Patch: raw(t, map[string]any{
					"ui": map[string]any{
						"pages":   []map[string]any{{"id": "main", "title": "Main", "entry": "src/index.html"}},
						"panels":  []map[string]any{{"id": "card", "slot": "record.detail", "title": "Card", "entry": "src/index.html"}},
						"actions": []map[string]any{{"id": "btn", "placement": "row.menu", "title": "Btn", "open": "main"}},
					},
				}),
			},
		}
		if _, err := fixture.catalog.Call(chatCtx, "plugin.edit", "", raw(t, map[string]any{
			"name":          "klgr-demo",
			"ifMatchDigest": readNow.Digest,
			"ops":           mountChangeOps,
		})); err == nil {
			t.Fatalf("expected mount slot/placement escalation to require approval")
		}
		fixture.service.SetAutoApprove(true)
		if _, err := fixture.service.EditLocal(chatCtx, PluginEditInput{
			Name:          "klgr-demo",
			IfMatchDigest: readNow.Digest,
			Ops:           mountChangeOps,
		}); err != nil {
			t.Fatalf("change panel slot & action placement: %v", err)
		}
		listAfter, err := fixture.service.ManagementList(fixture.ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range listAfter {
			if item.Name == "klgr-demo" {
				if len(item.AcceptedMounts.Panels) != 0 || len(item.AcceptedMounts.Actions) != 0 {
					t.Fatalf("expected mounts to invalidate after slot/placement change, got %+v", item.AcceptedMounts)
				}
			}
		}

		_ = pluginview.Snapshot{}
	})
}

func TestPhase3BInitialReadTablesRequireConfirmation(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		fixture := setup(t, handle)
		admin := fixtureAdmin(t)
		createdTable, err := fixture.workspace.CreateTable(admin, jsontext.Value(`{"path":"/Projects","fields":[{"name":"Title","kind":"text","primary":true}]}`), "")
		if err != nil {
			t.Fatalf("create table: %v", err)
		}
		node, err := fixture.workspace.Read(admin, model.WorkspaceTarget{Path: "/Projects"})
		if err != nil || createdTable.Status != "committed" {
			t.Fatalf("read table: %v %+v", err, createdTable)
		}

		chatCtx := interactiveChatCtx(fixture.ctx, "chat_bind")
		createOut, err := fixture.catalog.Call(chatCtx, "plugin.create", "", raw(t, map[string]any{
			"name":              "projects-board",
			"title":             "Projects Board",
			"initialReadTables": []string{string(node.Node.ID)},
			"ui": map[string]any{
				"pages": []map[string]any{{"id": "main", "title": "Board", "entry": "src/index.html"}},
			},
			"files": map[string]string{
				"src/index.html": `<!doctype html><html><body>Projects</body></html>`,
			},
		}))
		if err != nil {
			t.Fatalf("plugin.create with initialReadTables failed: %v", err)
		}
		var created PluginCreateResult
		_ = json.Unmarshal([]byte(createOut), &created)
		if created.Package != "projects-board" {
			t.Fatalf("unexpected created result: %+v", created)
		}
		cfgBefore, err := fixture.service.GetConfig(fixture.ctx, "projects-board")
		if err != nil {
			t.Fatalf("GetConfig: %v", err)
		}
		if _, err := fixture.service.PatchConfig(fixture.ctx, "projects-board", model.PluginConfigPatch{
			Config:               cfgBefore.Config,
			IfMatchConfigVersion: cfgBefore.ConfigVersion,
		}); err != nil {
			t.Fatalf("PatchConfig: %v", err)
		}
		if _, err := fixture.service.ResolveViewPackage(fixture.ctx, "projects-board"); err != nil {
			t.Fatalf("ResolveViewPackage: %v", err)
		}
	})
}

func TestPhase3BBackgroundCallerRejectedOnAuthoringTools(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		fixture := setup(t, handle)
		bgCtx := morningtool.WithAccess(fixture.ctx, morningtool.Access{
			RunID:      "run_bg_1",
			Subject:    "local_admin",
			Management: true,
		})
		for _, tc := range []struct {
			tool string
			args map[string]any
		}{
			{"plugin.create", map[string]any{"title": "Bg", "files": map[string]string{"index.html": "<html></html>"}, "ui": map[string]any{"pages": []map[string]any{{"id": "m", "title": "M", "entry": "index.html"}}}}},
			{"plugin.edit", map[string]any{"name": "x", "ifMatchDigest": "d", "ops": []map[string]any{{"op": "putFile", "path": "a.txt", "content": "1"}}}},
			{"plugin.fork", map[string]any{"source": "x", "newName": "y"}},
		} {
			if _, err := fixture.catalog.Call(bgCtx, tc.tool, "", raw(t, tc.args)); !errors.Is(err, errors.ErrPermissionDenied) {
				t.Fatalf("expected permission_denied for background %s, got %v", tc.tool, err)
			}
		}
	})
}
