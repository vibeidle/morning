package plugin

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/pluginview"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
)

func TestPhase3BMustFixM1ReadAndForkNeverLeakSecrets(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		fixture := setup(t, handle)
		chatCtx := interactiveChatCtx(fixture.ctx, "sess_m1")

		const manifestSecret = "sk-manifest-default-secret-999"
		const schemaSecret = "sk-schema-default-secret-888"
		const userSecret = "sk-user-override-secret-777"

		created, err := fixture.service.CreateLocal(chatCtx, PluginCreateInput{
			Name:  "secret-guard-app",
			Title: "Secret Guard",
			UI: &model.PluginUI{
				Pages: []model.PluginUIPage{{ID: "main", Title: "Main", Entry: "src/index.html"}},
			},
			ConfigSchema: raw(t, map[string]any{
				"type": "object",
				"properties": map[string]any{
					"apiKey": map[string]any{"type": "string", "writeOnly": true, "default": schemaSecret},
					"label":  map[string]any{"type": "string", "default": "public-label"},
				},
			}),
			Config: raw(t, map[string]any{"apiKey": manifestSecret, "label": "public-label"}),
			Files: map[string]string{
				"src/index.html": `<!doctype html><html><body>ok</body></html>`,
			},
		})
		if err != nil {
			t.Fatalf("CreateLocal failed: %v", err)
		}
		if _, err := fixture.service.SetConfig(fixture.ctx, created.Package, raw(t, map[string]any{
			"apiKey": userSecret,
			"label":  "custom-label",
		}), false); err != nil {
			t.Fatalf("SetConfig failed: %v", err)
		}

		readRes, err := fixture.service.ReadPackage(fixture.ctx, PluginReadInput{
			Name:   created.Package,
			Path:   "plugin.json",
			Search: "sk-",
		})
		if err != nil {
			t.Fatalf("ReadPackage failed: %v", err)
		}
		serializedRead, _ := json.Marshal(readRes)
		for _, secret := range []string{manifestSecret, schemaSecret, userSecret} {
			if strings.Contains(string(serializedRead), secret) {
				t.Fatalf("ReadPackage leaked secret %q: %s", secret, string(serializedRead))
			}
		}

		diskManifestPath := filepath.Join(created.DirPath, "plugin.json")
		rawManifest, err := os.ReadFile(diskManifestPath)
		if err != nil {
			t.Fatalf("read disk manifest: %v", err)
		}
		unmarked := strings.ReplaceAll(string(rawManifest), `"writeOnly":true`, `"writeOnly":false`)
		if err := os.WriteFile(diskManifestPath, []byte(unmarked), 0o644); err != nil {
			t.Fatalf("rewrite disk manifest: %v", err)
		}

		readAfterIDE, err := fixture.service.ReadPackage(fixture.ctx, PluginReadInput{
			Name:   created.Package,
			Path:   "plugin.json",
			Search: "sk-",
		})
		if err != nil {
			t.Fatalf("ReadPackage after IDE unmark failed: %v", err)
		}
		serializedAfterIDE, _ := json.Marshal(readAfterIDE)
		for _, secret := range []string{manifestSecret, schemaSecret, userSecret} {
			if strings.Contains(string(serializedAfterIDE), secret) {
				t.Fatalf("ReadPackage after IDE unmark leaked secret %q: %s", secret, string(serializedAfterIDE))
			}
		}

		forkArgs := raw(t, map[string]any{"source": created.Package, "newName": "secret-guard-fork"})
		assess, err := fixture.service.AssessPluginToolApproval(chatCtx, "plugin.fork", forkArgs)
		if err != nil {
			t.Fatalf("AssessPluginToolApproval(fork) failed: %v", err)
		}
		forked, err := fixture.service.ForkPackage(chatCtx, created.Package, "secret-guard-fork")
		if err != nil {
			t.Fatalf("ForkPackage failed: %v", err)
		}
		if len(assess.ApprovedTargets) != 1 || assess.ApprovedTargets[0].Digest != forked.Digest {
			t.Fatalf("fork approval digest %+v != actual fork digest %s", assess.ApprovedTargets, forked.Digest)
		}
		forkManifestBytes, err := os.ReadFile(filepath.Join(fixture.service.directory, "secret-guard-fork", "plugin.json"))
		if err != nil {
			t.Fatalf("read forked manifest: %v", err)
		}
		forkRow, err := fixture.service.packageRow(fixture.ctx, "secret-guard-fork")
		if err != nil {
			t.Fatalf("load forked row: %v", err)
		}
		for _, secret := range []string{manifestSecret, schemaSecret, userSecret} {
			if strings.Contains(string(forkManifestBytes), secret) {
				t.Fatalf("forked plugin.json leaked secret %q", secret)
			}
			if strings.Contains(string(forkRow.UserConfig.Bytes()), secret) {
				t.Fatalf("forked user_config leaked secret %q", secret)
			}
		}
	})
}

func TestPhase3BMustFixM2SandboxedUINonUIEditRequiresApproval(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		fixture := setup(t, handle)
		fixture.service.SetAutoApprove(false)
		chatCtx := interactiveChatCtx(fixture.ctx, "sess_m2")

		created, err := fixture.service.CreateLocal(chatCtx, PluginCreateInput{
			Name:  "ui-approval-app",
			Title: "UI Approval",
			UI: &model.PluginUI{
				Pages: []model.PluginUIPage{{ID: "main", Title: "Main", Entry: "src/index.html"}},
			},
			ConfigSchema: raw(t, map[string]any{
				"type": "object",
				"properties": map[string]any{
					"mode": map[string]any{"type": "string", "default": "light"},
				},
			}),
			Config: raw(t, map[string]any{"mode": "light"}),
			Files: map[string]string{
				"src/index.html": `<!doctype html><html><head><link rel="stylesheet" href="./style.css"></head><body>ok</body></html>`,
				"src/style.css":  `body { color: #111; }`,
			},
		})
		if err != nil {
			t.Fatalf("CreateLocal failed: %v", err)
		}

		uiEdit, err := fixture.service.EditLocal(chatCtx, PluginEditInput{
			Name:          created.Package,
			IfMatchDigest: created.Digest,
			Ops: []PluginEditOp{
				{Op: "replace", Path: "src/style.css", OldText: "#111", NewText: "#222"},
			},
		})
		if err != nil {
			t.Fatalf("pure UI edit should succeed without approval, got: %v", err)
		}

		configPatchArgs := raw(t, map[string]any{
			"name":          created.Package,
			"ifMatchDigest": uiEdit.Digest,
			"ops": []map[string]any{
				{"op": "patchManifest", "patch": map[string]any{"config": map[string]any{"mode": "dark"}}},
			},
		})
		assess, err := fixture.service.AssessPluginToolApproval(chatCtx, "plugin.edit", configPatchArgs)
		if err != nil {
			t.Fatalf("AssessPluginToolApproval(manifest.config) failed: %v", err)
		}
		if !assess.RequiresApproval || !assess.DisableSessionAllow {
			t.Fatalf("sandboxed-ui manifest.config edit must require approval with session allow disabled: %+v", assess)
		}
		if _, err := fixture.service.EditLocal(chatCtx, PluginEditInput{
			Name:          created.Package,
			IfMatchDigest: uiEdit.Digest,
			Ops: []PluginEditOp{
				{Op: "patchManifest", Patch: raw(t, map[string]any{"config": map[string]any{"mode": "dark"}})},
			},
		}); !errors.Is(err, ErrApprovalRequired) {
			t.Fatalf("sandboxed-ui manifest.config edit without approval must fail ErrApprovalRequired, got: %v", err)
		}

		if _, err := fixture.service.EditLocal(chatCtx, PluginEditInput{
			Name:          created.Package,
			IfMatchDigest: uiEdit.Digest,
			Ops: []PluginEditOp{
				{Op: "putFile", Path: "unreferenced.txt", Content: "extra"},
			},
		}); !errors.Is(err, ErrApprovalRequired) {
			t.Fatalf("sandboxed-ui non-UI file write without approval must fail ErrApprovalRequired, got: %v", err)
		}
	})
}

func TestPhase3BMustFixM3IgnoredTempDirectoryRejected(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		fixture := setup(t, handle)
		chatCtx := interactiveChatCtx(fixture.ctx, "sess_m3")

		if _, err := fixture.service.CreateLocal(chatCtx, PluginCreateInput{
			Name:  "bad-tmp-dir",
			Title: "Bad Tmp Dir",
			UI: &model.PluginUI{
				Pages: []model.PluginUIPage{{ID: "main", Title: "Main", Entry: "src/index.html"}},
			},
			Files: map[string]string{
				"src/index.html":        `<!doctype html><html><body>ok</body></html>`,
				"scratch.tmp/notes.txt": `ignored`,
			},
		}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("CreateLocal with scratch.tmp/notes.txt must fail ErrInvalidArgument, got: %v", err)
		}

		created, err := fixture.service.CreateLocal(chatCtx, PluginCreateInput{
			Name:  "clean-tmp-check",
			Title: "Clean",
			UI: &model.PluginUI{
				Pages: []model.PluginUIPage{{ID: "main", Title: "Main", Entry: "src/index.html"}},
			},
			Files: map[string]string{
				"src/index.html": `<!doctype html><html><body>ok</body></html>`,
			},
		})
		if err != nil {
			t.Fatalf("CreateLocal failed: %v", err)
		}
		if _, err := fixture.service.EditLocal(chatCtx, PluginEditInput{
			Name:          created.Package,
			IfMatchDigest: created.Digest,
			Ops: []PluginEditOp{
				{Op: "putFile", Path: "scratch.tmp/notes.txt", Content: "ignored"},
			},
		}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("EditLocal writing scratch.tmp/notes.txt must fail ErrInvalidArgument, got: %v", err)
		}
	})
}

func TestPhase3BMustFixM4BuildRaceProtectsIDEAndDisable(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		fixture := setup(t, handle)
		chatCtx := interactiveChatCtx(fixture.ctx, "sess_m4")

		created, err := fixture.service.CreateLocal(chatCtx, PluginCreateInput{
			Name:  "race-guard-app",
			Title: "Race Guard",
			UI: &model.PluginUI{
				Pages: []model.PluginUIPage{{ID: "main", Title: "Main", Entry: "src/index.html"}},
			},
			Files: map[string]string{
				"src/index.html": `<!doctype html><html><body>v1</body></html>`,
			},
		})
		if err != nil {
			t.Fatalf("CreateLocal failed: %v", err)
		}

		var hookOnce sync.Once
		fixture.service.viewBundleFn = func(ctx context.Context, snap pluginview.Snapshot) (*pluginview.PreparedDocument, error) {
			doc, bErr := pluginview.BundleWeb(ctx, snap)
			hookOnce.Do(func() {
				_ = os.WriteFile(filepath.Join(created.DirPath, "src", "index.html"), []byte(`<!doctype html><html><body>IDE-SAVE</body></html>`), 0o644)
			})
			return doc, bErr
		}
		if _, err := fixture.service.EditLocal(chatCtx, PluginEditInput{
			Name:          created.Package,
			IfMatchDigest: created.Digest,
			Ops: []PluginEditOp{
				{Op: "replace", Path: "src/index.html", OldText: "v1", NewText: "chat-v2"},
			},
		}); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("EditLocal during concurrent IDE save must return ErrConflict, got: %v", err)
		}
		diskAfterIDE, _ := os.ReadFile(filepath.Join(created.DirPath, "src", "index.html"))
		if !strings.Contains(string(diskAfterIDE), "IDE-SAVE") {
			t.Fatalf("IDE save was overwritten: %s", string(diskAfterIDE))
		}

		fixture.service.viewBundleFn = nil
		readRes, err := fixture.service.ReadPackage(fixture.ctx, PluginReadInput{Name: created.Package})
		if err != nil {
			t.Fatalf("ReadPackage failed: %v", err)
		}
		var disableOnce sync.Once
		fixture.service.viewBundleFn = func(ctx context.Context, snap pluginview.Snapshot) (*pluginview.PreparedDocument, error) {
			doc, bErr := pluginview.BundleWeb(ctx, snap)
			disableOnce.Do(func() {
				_ = fixture.service.SetEnabled(fixture.ctx, created.Package, false)
			})
			return doc, bErr
		}
		if _, err := fixture.service.EditLocal(chatCtx, PluginEditInput{
			Name:          created.Package,
			IfMatchDigest: readRes.Digest,
			Ops: []PluginEditOp{
				{Op: "replace", Path: "src/index.html", OldText: "IDE-SAVE", NewText: "chat-v3"},
			},
		}); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("EditLocal during concurrent SetEnabled(false) must return ErrConflict, got: %v", err)
		}
		rowAfter, err := fixture.service.packageRow(fixture.ctx, created.Package)
		if err != nil {
			t.Fatalf("packageRow failed: %v", err)
		}
		if rowAfter.Enabled {
			t.Fatalf("disabled plugin was resurrected to enabled=true")
		}
	})
}

func TestPhase3BMustFixM5RollbackOnCancelAndGitIndexLock(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		fixture := setup(t, handle)
		chatCtx := interactiveChatCtx(fixture.ctx, "sess_m5")

		created, err := fixture.service.CreateLocal(chatCtx, PluginCreateInput{
			Name:  "rollback-app",
			Title: "Rollback App",
			UI: &model.PluginUI{
				Pages: []model.PluginUIPage{{ID: "main", Title: "Main", Entry: "src/index.html"}},
			},
			Files: map[string]string{
				"src/index.html": `<!doctype html><html><head><link rel="stylesheet" href="./style.css"></head><body>v1</body></html>`,
				"src/style.css":  `body { color: #111; }`,
			},
		})
		if err != nil {
			t.Fatalf("CreateLocal failed: %v", err)
		}

		cancelCtx, cancel := context.WithCancel(chatCtx)
		fixture.service.viewBundleFn = func(ctx context.Context, snap pluginview.Snapshot) (*pluginview.PreparedDocument, error) {
			doc, bErr := pluginview.BundleWeb(ctx, snap)
			cancel()
			return doc, bErr
		}
		if _, err := fixture.service.EditLocal(cancelCtx, PluginEditInput{
			Name:          created.Package,
			IfMatchDigest: created.Digest,
			Ops: []PluginEditOp{
				{Op: "replace", Path: "src/index.html", OldText: "v1", NewText: "v2"},
				{Op: "replace", Path: "src/style.css", OldText: "#111", NewText: "#222"},
			},
		}); err == nil {
			t.Fatal("expected canceled EditLocal to fail")
		}
		fixture.service.viewBundleFn = nil
		htmlAfterCancel, _ := os.ReadFile(filepath.Join(created.DirPath, "src", "index.html"))
		cssAfterCancel, _ := os.ReadFile(filepath.Join(created.DirPath, "src", "style.css"))
		if !strings.Contains(string(htmlAfterCancel), "v1") || !strings.Contains(string(cssAfterCancel), "#111") {
			t.Fatalf("canceled edit left partial disk updates: html=%q css=%q", htmlAfterCancel, cssAfterCancel)
		}

		if _, ok := gitExecutable(); !ok {
			return
		}
		edited, err := fixture.service.EditLocal(chatCtx, PluginEditInput{
			Name:          created.Package,
			IfMatchDigest: created.Digest,
			Ops: []PluginEditOp{
				{Op: "replace", Path: "src/style.css", OldText: "#111", NewText: "#222"},
			},
		})
		if err != nil {
			t.Fatalf("EditLocal v2 failed: %v", err)
		}

		lockPath := filepath.Join(created.DirPath, ".git", "index.lock")
		if err := os.WriteFile(lockPath, []byte("locked"), 0o644); err != nil {
			t.Fatalf("write index.lock: %v", err)
		}
		if _, err := fixture.service.EditLocal(chatCtx, PluginEditInput{
			Name:          created.Package,
			IfMatchDigest: edited.Digest,
			Ops: []PluginEditOp{
				{Op: "replace", Path: "src/style.css", OldText: "#222", NewText: "#333"},
			},
		}); err == nil {
			t.Fatal("expected EditLocal to fail when .git/index.lock is held")
		}
		cssAfterLockedEdit, _ := os.ReadFile(filepath.Join(created.DirPath, "src", "style.css"))
		if !strings.Contains(string(cssAfterLockedEdit), "#222") {
			t.Fatalf("failed git commit did not roll back disk file: %s", cssAfterLockedEdit)
		}
		rowAfterLockedEdit, _ := fixture.service.packageRow(fixture.ctx, created.Package)
		if rowAfterLockedEdit.Digest != edited.Digest {
			t.Fatalf("failed git commit did not roll back DB digest: got %s want %s", rowAfterLockedEdit.Digest, edited.Digest)
		}

		if _, err := fixture.service.UndoLocal(fixture.ctx, created.Package); err == nil {
			t.Fatal("expected UndoLocal to fail when .git/index.lock is held")
		}
		cssAfterLockedUndo, _ := os.ReadFile(filepath.Join(created.DirPath, "src", "style.css"))
		if !strings.Contains(string(cssAfterLockedUndo), "#222") {
			t.Fatalf("failed git undo left disk reverted: %s", cssAfterLockedUndo)
		}
		_ = os.Remove(lockPath)
		if !gitCanUndo(fixture.ctx, created.DirPath) {
			t.Fatal("failed git undo must restore HEAD so commit history remains intact")
		}
	})
}

func TestPhase3BMustFixM6GitPreservesIgnoreStagedAndUntrackedFiles(t *testing.T) {
	t.Parallel()
	gitBin, ok := gitExecutable()
	if !ok {
		t.Skip("git binary not available")
	}
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		fixture := setup(t, handle)
		chatCtx := interactiveChatCtx(fixture.ctx, "sess_m6")

		created, err := fixture.service.CreateLocal(chatCtx, PluginCreateInput{
			Name:  "git-safe-app",
			Title: "Git Safe",
			UI: &model.PluginUI{
				Pages: []model.PluginUIPage{{ID: "main", Title: "Main", Entry: "src/index.html"}},
			},
			Files: map[string]string{
				"src/index.html": `<!doctype html><html><head><link rel="stylesheet" href="./style.css"></head><body>v1</body></html>`,
				"src/style.css":  `body { color: #111; }`,
			},
		})
		if err != nil {
			t.Fatalf("CreateLocal failed: %v", err)
		}

		gitignorePath := filepath.Join(created.DirPath, ".gitignore")
		if err := os.WriteFile(gitignorePath, []byte("*.log\n"), 0o644); err != nil {
			t.Fatalf("write .gitignore: %v", err)
		}
		if _, err := runGitLiteral(fixture.ctx, gitBin, created.DirPath, "add", "--", ".gitignore"); err != nil {
			t.Fatalf("git add .gitignore: %v", err)
		}
		if _, err := runGit(fixture.ctx, gitBin, created.DirPath, "commit", "-m", "track gitignore"); err != nil {
			t.Fatalf("git commit .gitignore: %v", err)
		}

		stagedPath := filepath.Join(created.DirPath, "user-staged.txt")
		if err := os.WriteFile(stagedPath, []byte("keep-staged"), 0o644); err != nil {
			t.Fatalf("write user-staged.txt: %v", err)
		}
		if _, err := runGitLiteral(fixture.ctx, gitBin, created.DirPath, "add", "--", "user-staged.txt"); err != nil {
			t.Fatalf("git add user-staged.txt: %v", err)
		}

		readBeforeEdit, err := fixture.service.ReadPackage(fixture.ctx, PluginReadInput{Name: created.Package})
		if err != nil {
			t.Fatalf("ReadPackage failed: %v", err)
		}
		edited, err := fixture.service.EditLocal(chatCtx, PluginEditInput{
			Name:          created.Package,
			IfMatchDigest: readBeforeEdit.Digest,
			Ops: []PluginEditOp{
				{Op: "replace", Path: "src/style.css", OldText: "#111", NewText: "#222"},
			},
		})
		if err != nil {
			t.Fatalf("EditLocal failed: %v", err)
		}
		_ = edited

		treeOut, err := runGit(fixture.ctx, gitBin, created.DirPath, "ls-tree", "-r", "--name-only", "HEAD")
		if err != nil {
			t.Fatalf("git ls-tree: %v", err)
		}
		if !strings.Contains(string(treeOut), ".gitignore") {
			t.Fatalf("EditLocal removed tracked .gitignore from HEAD: %s", string(treeOut))
		}
		if strings.Contains(string(treeOut), "user-staged.txt") {
			t.Fatalf("EditLocal erroneously committed unrelated user-staged.txt: %s", string(treeOut))
		}

		notesPath := filepath.Join(created.DirPath, "notes.txt")
		if err := os.WriteFile(notesPath, []byte("my local notes"), 0o644); err != nil {
			t.Fatalf("write notes.txt: %v", err)
		}

		if _, err := fixture.service.UndoLocal(fixture.ctx, created.Package); err != nil {
			t.Fatalf("UndoLocal failed: %v", err)
		}
		notesData, err := os.ReadFile(notesPath)
		if err != nil || string(notesData) != "my local notes" {
			t.Fatalf("UndoLocal deleted or modified untracked notes.txt: data=%q err=%v", notesData, err)
		}
		cssAfterUndo, _ := os.ReadFile(filepath.Join(created.DirPath, "src", "style.css"))
		if !strings.Contains(string(cssAfterUndo), "#111") {
			t.Fatalf("UndoLocal did not revert style.css: %s", cssAfterUndo)
		}
		stagedCheck, _ := runGit(fixture.ctx, gitBin, created.DirPath, "status", "--porcelain")
		if !strings.Contains(string(stagedCheck), "A  user-staged.txt") {
			t.Fatalf("UndoLocal lost unrelated staged user-staged.txt: %s", string(stagedCheck))
		}

		readBeforeEdit2, _ := fixture.service.ReadPackage(fixture.ctx, PluginReadInput{Name: created.Package})
		if _, err := fixture.service.EditLocal(chatCtx, PluginEditInput{
			Name:          created.Package,
			IfMatchDigest: readBeforeEdit2.Digest,
			Ops: []PluginEditOp{
				{Op: "replace", Path: "src/style.css", OldText: "#111", NewText: "#333"},
			},
		}); err != nil {
			t.Fatalf("EditLocal #2 failed: %v", err)
		}
		if err := os.WriteFile(filepath.Join(created.DirPath, "src", "style.css"), []byte(`body { color: #999; }`), 0o644); err != nil {
			t.Fatalf("modify style.css locally: %v", err)
		}
		if _, err := fixture.service.UndoLocal(fixture.ctx, created.Package); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("UndoLocal with conflicting local edit must fail ErrConflict, got: %v", err)
		}
		cssPreserved, _ := os.ReadFile(filepath.Join(created.DirPath, "src", "style.css"))
		if !strings.Contains(string(cssPreserved), "#999") {
			t.Fatalf("conflicting undo did not preserve local edit: %s", cssPreserved)
		}
	})
}

func TestPhase3BMustFixM7InitialReadTablesNeverReusesWriteBinding(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		fixture := setup(t, handle)
		admin := fixtureAdmin(t)
		if _, err := fixture.workspace.CreateTable(admin, jsontext.Value(`{"path":"/Finance Ledger","fields":[{"name":"Title","kind":"text","primary":true}]}`), ""); err != nil {
			t.Fatalf("create table: %v", err)
		}
		node, err := fixture.workspace.Read(admin, model.WorkspaceTarget{Path: "/Finance Ledger"})
		if err != nil {
			t.Fatalf("read table: %v", err)
		}
		tableID := node.Node.ID
		chatCtx := interactiveChatCtx(fixture.ctx, "sess_m7")

		created, err := fixture.service.CreateLocal(chatCtx, PluginCreateInput{
			Name:  "readonly-binding-app",
			Title: "Readonly Binding",
			UI: &model.PluginUI{
				Pages: []model.PluginUIPage{{ID: "main", Title: "Main", Entry: "src/index.html"}},
			},
			ConfigSchema: raw(t, map[string]any{
				"type": "object",
				"properties": map[string]any{
					"writeTarget": map[string]any{
						"type":             "object",
						"format":           "morning-table",
						"x-morning-access": "write",
						"x-morning-public": true,
					},
				},
			}),
			InitialReadTables: []string{string(tableID)},
			Files: map[string]string{
				"src/index.html": `<!doctype html><html><body><script>fetch("https://api.example.com/v1")</script></body></html>`,
			},
		})
		if err != nil {
			t.Fatalf("CreateLocal failed: %v", err)
		}
		cfg, err := fixture.service.GetConfig(fixture.ctx, created.Package)
		if err != nil {
			t.Fatalf("GetConfig failed: %v", err)
		}
		if len(cfg.ExternalDomains) != 1 || cfg.ExternalDomains[0] != "api.example.com" {
			t.Fatalf("expected scanned external domain api.example.com, got %+v", cfg.ExternalDomains)
		}
		if _, err := fixture.service.PatchConfig(fixture.ctx, created.Package, model.PluginConfigPatch{
			Config:               cfg.Config,
			IfMatchConfigVersion: cfg.ConfigVersion,
		}); err != nil {
			t.Fatalf("PatchConfig failed: %v", err)
		}
	})
}

func TestPhase3BMustFixM11KeepLastGoodAcrossReloadAndManagementList(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		fixture := setup(t, handle)
		chatCtx := interactiveChatCtx(fixture.ctx, "sess_m11")

		created, err := fixture.service.CreateLocal(chatCtx, PluginCreateInput{
			Name:  "last-good-strict",
			Title: "Last Good Strict",
			UI: &model.PluginUI{
				Pages: []model.PluginUIPage{{ID: "main", Title: "Main", Entry: "src/index.html"}},
			},
			Files: map[string]string{
				"src/index.html": `<!doctype html><html><body><div id="ok">good-v1</div></body></html>`,
			},
		})
		if err != nil {
			t.Fatalf("CreateLocal failed: %v", err)
		}
		goodDoc, err := fixture.service.ViewDocument(fixture.ctx, created.Package, "main", created.UIDigest, "")
		if err != nil || goodDoc == nil {
			t.Fatalf("initial ViewDocument failed: %v", err)
		}

		brokenHTML := `<!doctype html><html><body><script src="./missing.js"></script></body></html>`
		if err := os.WriteFile(filepath.Join(created.DirPath, "src", "index.html"), []byte(brokenHTML), 0o644); err != nil {
			t.Fatalf("write broken html: %v", err)
		}

		fixture.service.pollWatchedOnce(fixture.ctx)

		mgmt, err := fixture.service.ManagementList(fixture.ctx)
		if err != nil {
			t.Fatalf("ManagementList failed: %v", err)
		}
		var found *model.PluginSummary
		for i := range mgmt {
			if mgmt[i].Name == created.Package {
				found = &mgmt[i]
			}
		}
		if found == nil {
			t.Fatal("broken local plugin disappeared from ManagementList")
		}
		if found.ViewError == "" {
			t.Fatal("ManagementList cleared viewError after missing script build failure")
		}
		if found.UI == nil || found.UI.Digest != created.UIDigest {
			t.Fatalf("ManagementList replaced last good UIDigest: got %+v want %s", found.UI, created.UIDigest)
		}

		catalog, err := fixture.service.ListViewCatalog(fixture.ctx)
		if err != nil {
			t.Fatalf("ListViewCatalog failed: %v", err)
		}
		var catItem *model.PluginViewCatalogItem
		for i := range catalog {
			if catalog[i].Name == created.Package {
				catItem = &catalog[i]
			}
		}
		if catItem == nil || catItem.ViewError == "" || catItem.UI == nil || catItem.UI.Digest != created.UIDigest {
			t.Fatalf("ListViewCatalog did not preserve last good digest and error: %+v", catItem)
		}

		fallbackDoc, err := fixture.service.ViewDocument(fixture.ctx, created.Package, "main", created.UIDigest, "")
		if err != nil || fallbackDoc == nil {
			t.Fatalf("ViewDocument must continue serving last good render after broken edit: %v", err)
		}
	})
}

func TestPhase3BMustFixM12WatchRefcountAndRenewalPastTTL(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		fixture := setup(t, handle)
		pub := &recordingPublisher{}
		fixture.service.SetPublisher(pub)
		now := time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC)
		fixture.service.now = func() time.Time { return now }
		fixture.service.watchDebounce = -1

		chatCtx := interactiveChatCtx(fixture.ctx, "sess_m12")
		created, err := fixture.service.CreateLocal(chatCtx, PluginCreateInput{
			Name:  "watch-renew-app",
			Title: "Watch Renew",
			UI: &model.PluginUI{
				Pages: []model.PluginUIPage{{ID: "main", Title: "Main", Entry: "src/index.html"}},
			},
			Files: map[string]string{
				"src/index.html": `<!doctype html><html><body>v0</body></html>`,
			},
		})
		if err != nil {
			t.Fatalf("CreateLocal failed: %v", err)
		}
		pub.take()

		fixture.service.WatchPackage(created.Package)
		now = now.Add(15 * time.Minute)
		if err := os.WriteFile(filepath.Join(created.DirPath, "src", "index.html"), []byte(`<!doctype html><html><body>v1-updated</body></html>`), 0o644); err != nil {
			t.Fatalf("write v1: %v", err)
		}
		fixture.service.pollWatchedOnce(fixture.ctx)
		if got := decodePluginChangedEvents(pub.take()); len(got) != 1 {
			t.Fatalf("expected WatchPackage refcount to keep watching past 10m TTL, got %+v", got)
		}

		fixture.service.UnwatchPackage(created.Package)
		now = now.Add(8 * time.Minute)
		if _, err := fixture.service.ViewConfig(fixture.ctx, created.Package); err != nil {
			t.Fatalf("ViewConfig renewal failed: %v", err)
		}
		now = now.Add(5 * time.Minute)
		if err := os.WriteFile(filepath.Join(created.DirPath, "src", "index.html"), []byte(`<!doctype html><html><body>v2-renewed-after-ttl</body></html>`), 0o644); err != nil {
			t.Fatalf("write v2: %v", err)
		}
		fixture.service.pollWatchedOnce(fixture.ctx)
		if got := decodePluginChangedEvents(pub.take()); len(got) != 1 {
			t.Fatalf("expected ViewConfig renewal to extend watch past original 10m TTL, got %+v", got)
		}
	})
}

func TestPhase3BMustFixM14MorningViewSkillMatchesRealBridgeAPI(t *testing.T) {
	t.Parallel()
	skill := MorningViewBuiltinSkill()
	forbidden := []string{
		"morning.ready(",
		"morning.http(",
		"window.morning.http",
		"morning.config.get",
		"kv.put(",
		"morning.events.on(",
	}
	for _, fake := range forbidden {
		if strings.Contains(skill.Content, fake) {
			t.Fatalf("morning-view skill references non-existent API %q", fake)
		}
	}
	required := []string{
		"morning.api.get",
		"morning.api.post",
		"morning.kv.set",
		"morning.onEvent",
		"morning.table.queryWindow",
		"/api/v1/views/plugin/",
	}
	for _, real := range required {
		if !strings.Contains(skill.Content, real) {
			t.Fatalf("morning-view skill missing real API reference %q", real)
		}
	}
}

func TestPhase3BMustFixM16ChineseTitleSlugStableAndDistinct(t *testing.T) {
	t.Parallel()
	s1a := slugifyPluginTitle("周报")
	s1b := slugifyPluginTitle("周报")
	s2 := slugifyPluginTitle("月报")
	if s1a != s1b {
		t.Fatalf("slugifyPluginTitle not deterministic: %q != %q", s1a, s1b)
	}
	if s1a == s2 {
		t.Fatalf("distinct Chinese titles collided to same slug %q", s1a)
	}
	if !id.ValidPackageName(s1a) || !id.ValidPackageName(s2) {
		t.Fatalf("generated slugs must be valid package names: %q, %q", s1a, s2)
	}

	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		fixture := setup(t, handle)
		chatCtx := interactiveChatCtx(fixture.ctx, "sess_m16")
		for _, title := range []string{"周报", "月报"} {
			createArgs := raw(t, map[string]any{
				"title": title,
				"ui": map[string]any{
					"pages": []map[string]any{{"id": "main", "title": title, "entry": "src/index.html"}},
				},
				"files": map[string]string{
					"src/index.html": `<!doctype html><html><body>` + title + `</body></html>`,
				},
			})
			assess, err := fixture.service.AssessPluginToolApproval(chatCtx, "plugin.create", createArgs)
			if err != nil {
				t.Fatalf("AssessPluginToolApproval(%q) failed: %v", title, err)
			}
			var in PluginCreateInput
			if err := json.Unmarshal(createArgs, &in); err != nil {
				t.Fatalf("unmarshal createArgs: %v", err)
			}
			created, err := fixture.service.CreateLocal(chatCtx, in)
			if err != nil {
				t.Fatalf("CreateLocal(%q) failed: %v", title, err)
			}
			if len(assess.ApprovedTargets) != 1 || assess.ApprovedTargets[0].Name != created.Package {
				t.Fatalf("approval target name %+v != created package %q", assess.ApprovedTargets, created.Package)
			}
		}
	})
}
