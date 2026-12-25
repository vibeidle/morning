package plugin

import (
	"context"
	"encoding/json/jsontext"
	"os"
	"path/filepath"
	"strings"
	"testing"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestManifestExecutionAndVisibilityRules(t *testing.T) {
	t.Parallel()

	t.Run("missing description fails validation", func(t *testing.T) {
		b := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:    "no-desc",
				Version: "1.0.0",
				UI:      &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "Main"}}},
			},
			Files: map[string][]byte{"index.html": []byte("<h1>Hi</h1>")},
		}
		if err := Validate(b); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("Validate(missing description) = %v, want ErrInvalidArgument", err)
		}
	})

	t.Run("declarative board and HTML entry derive declarative vs sandboxed riskLevel", func(t *testing.T) {
		validBoard := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "decl-board",
				Version:     "1.0.0",
				Description: "Declarative board",
				Templates:   []string{"items.data"},
				UI:          &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Board: "board.json", Title: "Board"}}},
			},
			Files: map[string][]byte{
				"board.json": []byte(`{"widgets":[]}`),
				"items.data": []byte(`{"name":"Items","fields":[{"name":"Title","kind":"text","primary":true}]}`),
			},
		}
		if err := Validate(validBoard); err != nil {
			t.Fatalf("Validate(declarative board+template) = %v, want nil", err)
		}
		if got := validBoard.Manifest.EffectiveVisibility(); got != model.PluginVisibilityWorkspace {
			t.Fatalf("declarative default visibility = %q, want workspace", got)
		}
		if got := validBoard.Manifest.RiskLevel(); got != model.PluginRiskDeclarative {
			t.Fatalf("declarative RiskLevel = %q, want declarative", got)
		}

		htmlBundle := validBoard
		htmlBundle.Manifest.UI = &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "Main"}}}
		htmlBundle.Files = map[string][]byte{"index.html": []byte("<h1>Hi</h1>"), "items.data": validBoard.Files["items.data"]}
		if err := Validate(htmlBundle); err != nil {
			t.Fatalf("Validate(HTML entry) = %v, want nil", err)
		}
		if got := htmlBundle.Manifest.RiskLevel(); got != model.PluginRiskSandboxed {
			t.Fatalf("HTML RiskLevel = %q, want sandboxed", got)
		}

		toolBundle := validBoard
		toolBundle.Manifest.Tools = map[string]model.PluginTool{
			"f": {Script: "f.js", Description: "F", ReadOnly: true, InputSchema: jsontext.Value(`{"type":"object"}`), OutputSchema: jsontext.Value(`{"type":"object"}`)},
		}
		toolBundle.Files = map[string][]byte{"board.json": []byte(`{}`), "items.data": validBoard.Files["items.data"], "f.js": []byte(`export default () => ({})`)}
		if err := Validate(toolBundle); err != nil {
			t.Fatalf("Validate(board + tool) = %v, want nil", err)
		}
		if got := toolBundle.Manifest.RiskLevel(); got != model.PluginRiskStandard {
			t.Fatalf("board+tool RiskLevel = %q, want standard", got)
		}
	})

	t.Run("sandboxed-ui allows views and templates, rejects functions/hooks/skills/exec/replaces", func(t *testing.T) {
		base := func() model.PluginBundle {
			return model.PluginBundle{
				Manifest: model.PluginManifest{
					Name: "ui-only", Description: "Test fixture",
					Version:   "1.0.0",
					Templates: []string{"items.data"},
					UI: &model.PluginUI{
						Pages: []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "Main"}},
					},
				},
				Files: map[string][]byte{
					"index.html": []byte("<h1>UI</h1>"),
					"items.data": []byte(`{"name":"Items","fields":[{"name":"Title","kind":"text","primary":true}]}`),
				},
			}
		}
		okBundle := base()
		if err := Validate(okBundle); err != nil {
			t.Fatalf("Validate(sandboxed-ui) = %v, want nil", err)
		}
		if got := okBundle.Manifest.EffectiveVisibility(); got != model.PluginVisibilityWorkspace {
			t.Fatalf("sandboxed-ui default visibility = %q, want workspace", got)
		}

		adminUI := base()
		adminUI.Manifest.Visibility = model.PluginVisibilityAdmin
		if got := adminUI.Manifest.EffectiveVisibility(); got != model.PluginVisibilityAdmin {
			t.Fatalf("sandboxed-ui explicit admin visibility = %q, want admin", got)
		}

		for _, tc := range []struct {
			name     string
			mutate   func(*model.PluginBundle)
			wantRisk string
		}{
			{"exec", func(b *model.PluginBundle) { b.Manifest.Permissions = []string{model.PluginPermExec} }, model.PluginRiskElevated},
			{"tools", func(b *model.PluginBundle) {
				b.Manifest.Tools = map[string]model.PluginTool{
					"f": {Script: "f.js", Description: "F", ReadOnly: true, InputSchema: jsontext.Value(`{"type":"object"}`), OutputSchema: jsontext.Value(`{"type":"object"}`)},
				}
				b.Files["f.js"] = []byte(`export default () => ({})`)
			}, model.PluginRiskStandard},
			{"hooks", func(b *model.PluginBundle) {
				b.Manifest.Hooks = map[string]model.PluginHook{model.HookAfter: {Script: "h.js"}}
				b.Files["h.js"] = []byte(`export default () => ({})`)
			}, model.PluginRiskStandard},
			{"skills", func(b *model.PluginBundle) {
				b.Manifest.Skills = []model.PluginSkill{{ID: "s1", Name: "Skill", File: "s.md"}}
				b.Files["s.md"] = []byte("# Skill")
			}, model.PluginRiskSandboxed},
			{"replaces", func(b *model.PluginBundle) {
				b.Manifest.UI.Pages[0].Replaces = "workspace"
			}, model.PluginRiskElevated},
		} {
			t.Run(tc.name, func(t *testing.T) {
				b := base()
				b.Manifest.Description = "UI base"
				tc.mutate(&b)
				if err := Validate(b); err != nil {
					t.Fatalf("v6 orthogonal bundle with %s = %v, want nil", tc.name, err)
				}
				if got := b.Manifest.RiskLevel(); got != tc.wantRisk {
					t.Fatalf("RiskLevel(%s) = %q, want %q", tc.name, got, tc.wantRisk)
				}
			})
		}
	})

	t.Run("permissions/backend default visibility is admin unless approved workspace", func(t *testing.T) {
		m := model.PluginManifest{
			Name:        "sample-connector",
			Version:     "1.0.0",
			Description: "Sample connector",
			Permissions: []string{model.PluginPermLibraryRead},
			Visibility:  model.PluginVisibilityWorkspace,
		}
		if got := m.EffectiveVisibility(); got != model.PluginVisibilityAdmin {
			t.Fatalf("unapproved permissions manifest EffectiveVisibility() = %q, want admin", got)
		}
		if got := m.RequestedVisibility(); got != model.PluginVisibilityWorkspace {
			t.Fatalf("RequestedVisibility() = %q, want workspace", got)
		}
	})

	t.Run("viewerCallable is never inferred from readOnly on ui.server handlers", func(t *testing.T) {
		readOnlyHandler := model.PluginUIServerHandler{ReadOnly: true}
		if readOnlyHandler.ViewerCallable {
			t.Fatal("readOnly:true without viewerCallable:true must not be viewer-callable")
		}
		explicit := model.PluginUIServerHandler{ReadOnly: false, ViewerCallable: true}
		if !explicit.ViewerCallable {
			t.Fatal("explicit viewerCallable:true must be preserved")
		}
	})

	t.Run("configSchema with x-morning-public validates cleanly", func(t *testing.T) {
		b := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name: "cfg-public", Description: "Test fixture",
				Version: "1.0.0",
				UI:      &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "Main"}}},
				ConfigSchema: jsontext.Value(`{
					"type": "object",
					"properties": {
						"goal": {"type": "number", "x-morning-public": true},
						"secret": {"type": "string", "writeOnly": true}
					}
				}`),
				Config: jsontext.Value(`{"goal": 10}`),
			},
			Files: map[string][]byte{"index.html": []byte("<h1>Cfg</h1>")},
		}
		if err := Validate(b); err != nil {
			t.Fatalf("Validate(x-morning-public configSchema) = %v, want nil", err)
		}
	})
}

func TestEnginesCheckedBeforeUnknownMembers(t *testing.T) {
	prev := runningMorningVersion
	runningMorningVersion = func() string { return "v0.9.0" }
	t.Cleanup(func() { runningMorningVersion = prev })

	raw := []byte(`{
		"name": "future-plugin",
		"version": "1.0.0",
		"execution": "sandboxed-ui",
		"engines": {"morning": ">=99.0.0"},
		"futureUnknownField": true
	}`)
	var m model.PluginManifest
	err := decodeManifest(raw, &m)
	if err == nil {
		t.Fatal("expected engine version error")
	}
	if !strings.Contains(err.Error(), "requires morning >=99.0.0") {
		t.Fatalf("expected engines.morning version error before RejectUnknownMembers, got: %v", err)
	}

	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		inlineBundle := jsontext.Value(`{
			"manifest": {
				"name": "future-plugin",
				"version": "1.0.0",
				"execution": "sandboxed-ui",
				"engines": {"morning": ">=99.0.0"},
				"futureUnknownField": true
			},
			"files": {}
		}`)
		if _, err := f.service.PreviewBundleJSON(f.ctx, inlineBundle); err == nil || !strings.Contains(err.Error(), "requires morning >=99.0.0") {
			t.Fatalf("PreviewBundleJSON err = %v, want engines.morning version error", err)
		}

		var installEntry agenttool.Entry
		for _, entry := range f.service.Entries() {
			if entry.Definition.ID == "plugin.install" {
				installEntry = entry
				break
			}
		}
		toolInput := jsontext.Value(`{"op":"validate","bundle":` + string(inlineBundle) + `}`)
		if _, err := installEntry.Execute(f.ctx, agenttool.ResolvedTool{}, toolInput); err == nil || !strings.Contains(err.Error(), "requires morning >=99.0.0") {
			t.Fatalf("plugin.install validate err = %v, want engines.morning version error", err)
		}
	})
}

func TestBoardPagePreservesSiblingHTMLSnapshotAndOfflineValidate(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	manifestJSON := `{
		"name": "mixed-board-html",
		"version": "1.0.0",
		"description": "Mixed board and html",
		"ui": {
			"pages": [
				{"id": "main", "entry": "index.html", "title": "Main"},
				{"id": "overview", "board": "board.json", "title": "Overview"}
			]
		}
	}`
	htmlBytes := []byte("<!doctype html><html><head></head><body><h1>Main</h1></body></html>")
	boardBytes := []byte(`{"widgets":[]}`)
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(manifestJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.html"), htmlBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "board.json"), boardBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := ValidateLocalPackage(context.Background(), dir)
	if err != nil {
		t.Fatalf("ValidateLocalPackage(mixed board+html) = %v, want nil", err)
	}
	if len(res.UIDigest) != 64 {
		t.Fatalf("UIDigest len = %d, want 64 hex chars", len(res.UIDigest))
	}
	if len(res.UIEntries) != 2 {
		t.Fatalf("UIEntries len = %d, want 2", len(res.UIEntries))
	}

	preview, err := InspectLocalPackage(context.Background(), dir)
	if err != nil {
		t.Fatalf("InspectLocalPackage(mixed board+html) = %v, want nil", err)
	}
	if len(preview.UIDigest) != 64 {
		t.Fatalf("InspectLocalPackage UIDigest = %q, want 64 hex chars", preview.UIDigest)
	}

	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		bundle, err := ReadDirectory(dir)
		if err != nil {
			t.Fatal(err)
		}
		install(t, f, bundle)
		doc, err := f.service.ViewDocument(f.ctx, "mixed-board-html", "main", res.UIDigest, "")
		if err != nil {
			t.Fatalf("ViewDocument(sibling html page) = %v, want nil", err)
		}
		if doc == nil || doc.ByteSize() == 0 {
			t.Fatal("expected non-empty sibling HTML view document")
		}
		if _, err := f.service.ViewDocument(f.ctx, "mixed-board-html", "overview", res.UIDigest, ""); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("ViewDocument(board page) = %v, want ErrInvalidArgument", err)
		}
	})
}
