package plugin

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

func TestBundleConcurrentImportsRace(t *testing.T) {
	t.Parallel()
	files := map[string][]byte{
		"functions/common.js": []byte(`export function tag(name) { return "mod:" + name; }`),
		"view/shared.js":      []byte(`export function uiTag(name) { return "ui:" + name; }`),
	}
	var serverImports, serverExports, uiImports, uiUses []string
	for i := 1; i <= 12; i++ {
		modName := fmt.Sprintf("handler%02d", i)
		files[fmt.Sprintf("functions/%s.js", modName)] = fmt.Appendf(nil,
			`import { tag } from "./common.js"; export default function %s() { return tag(%q); }`, modName, modName)
		serverImports = append(serverImports, fmt.Sprintf(`import %s from "./%s.js";`, modName, modName))
		serverExports = append(serverExports, modName)

		uiMod := fmt.Sprintf("part%02d", i)
		files[fmt.Sprintf("view/%s.js", uiMod)] = fmt.Appendf(nil,
			`import { uiTag } from "./shared.js"; export const value = uiTag(%q);`, uiMod)
		uiImports = append(uiImports, fmt.Sprintf(`import { value as v%02d } from "./%s.js";`, i, uiMod))
		uiUses = append(uiUses, fmt.Sprintf("v%02d", i))
	}
	files["functions/server.js"] = []byte(strings.Join(serverImports, "\n") + "\nexport { " + strings.Join(serverExports, ", ") + " };\n")
	files["view/app.js"] = []byte(strings.Join(uiImports, "\n") + "\nconsole.log([" + strings.Join(uiUses, ", ") + "]);\n")

	bundle := model.PluginBundle{
		Manifest: model.PluginManifest{
			Name:        "concurrent-mods",
			Version:     "1.0.0",
			Description: "Concurrent 12-module import graph for race testing",
			UI: &model.PluginUI{
				Pages:  []model.PluginUIPage{{ID: "main", Title: "Main", Entry: "view/app.js"}},
				Server: &model.PluginUIServer{Entry: "functions/server.js"},
			},
		},
		Files: files,
	}

	for iter := range 5 {
		res, err := bundleBackend(t.Context(), bundle)
		if err != nil {
			t.Fatalf("iter %d bundleBackend failed: %v", iter, err)
		}
		if len(res.serverHandlers) != 12 {
			t.Fatalf("iter %d expected 12 server handlers, got %d", iter, len(res.serverHandlers))
		}
		for i := 1; i <= 12; i++ {
			want := fmt.Sprintf("functions/handler%02d.js", i)
			if !res.deps[want] {
				t.Fatalf("iter %d missing backend dep %s", iter, want)
			}
		}
		uiDeps := uiScriptDependencyFiles(bundle, "view/app.js")
		if len(uiDeps) < 14 {
			t.Fatalf("iter %d expected >=14 ui deps (entry + shared + 12 parts), got %d: %v", iter, len(uiDeps), uiDeps)
		}
		for i := 1; i <= 12; i++ {
			want := fmt.Sprintf("view/part%02d.js", i)
			if !uiDeps[want] {
				t.Fatalf("iter %d missing ui dep %s", iter, want)
			}
		}
	}
}

func TestPluginDetailScanFindingsEnginesAndSuspendedHistory(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)

		v2 := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "scan-history-pkg",
				Version:     "2.0.0",
				Description: "v2 with hook, bot, and standalone rule",
				Engines:     &model.PluginEngines{Morning: ">=0.1.0"},
				Permissions: []string{model.PluginPermLLM, model.PluginPermChannelsRead},
				Hooks: map[string]model.PluginHook{
					"agent.prepare": {Script: "hooks/prepare.js"},
				},
				Automation: &model.PluginAutomationBundle{
					Bots: []model.PluginBot{
						{Key: "analyst", Name: "Analyst Bot", Soul: "bots/analyst.md"},
					},
					Rules: []model.PluginAutomationRule{
						{
							Key:     "bot-daily",
							Name:    "Bot Daily Rule",
							Bot:     "analyst",
							Trigger: "manual",
							Action:  model.PluginAutomationAction{Kind: "agent", Prompt: "Summarize"},
						},
						{
							Key:     "standalone-check",
							Name:    "Standalone Rule",
							Trigger: "manual",
							Action:  model.PluginAutomationAction{Kind: "agent", Prompt: "Check"},
						},
					},
				},
			},
			Files: map[string][]byte{
				"hooks/prepare.js": []byte(`export default function () { return {}; }`),
				"bots/analyst.md":  []byte(`You are an analyst bot.`),
			},
		}
		if _, err := f.service.Install(f.ctx, v2, ""); err != nil {
			t.Fatalf("install v2: %v", err)
		}

		detailV2, err := f.service.GetPluginDetail(f.ctx, "scan-history-pkg")
		if err != nil {
			t.Fatalf("GetPluginDetail v2: %v", err)
		}
		if detailV2.Summary.Engines == nil || detailV2.Summary.Engines.Morning != ">=0.1.0" {
			t.Fatalf("expected engines.morning >=0.1.0, got %+v", detailV2.Summary.Engines)
		}
		if len(detailV2.ScanFindings) == 0 {
			t.Fatalf("expected real scanFindings for hook plugin, got empty")
		}
		if len(detailV2.AutomationGroups) != 1 || !detailV2.AutomationGroups[0].InCurrentManifest || detailV2.AutomationGroups[0].Bot.Suspended {
			t.Fatalf("expected 1 active in-manifest bot group, got %+v", detailV2.AutomationGroups)
		}
		if len(detailV2.StandaloneRules) != 1 || !detailV2.StandaloneRules[0].InCurrentManifest || detailV2.StandaloneRules[0].Suspended {
			t.Fatalf("expected 1 active in-manifest standalone rule, got %+v", detailV2.StandaloneRules)
		}

		v1 := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "scan-history-pkg",
				Version:     "1.0.0",
				Description: "v1 without automations",
				Engines:     &model.PluginEngines{Morning: ">=0.1.0"},
				Skills:      []model.PluginSkill{{ID: "helper", Name: "Helper", File: "skills/helper.md"}},
			},
			Files: map[string][]byte{
				"skills/helper.md": []byte("# Helper skill\n"),
			},
		}
		if _, err := f.service.Install(f.ctx, v1, ""); err != nil {
			t.Fatalf("rollback v1: %v", err)
		}

		detailV1, err := f.service.GetPluginDetail(f.ctx, "scan-history-pkg")
		if err != nil {
			t.Fatalf("GetPluginDetail v1: %v", err)
		}
		if detailV1.ScanFindings == nil {
			t.Fatalf("expected non-nil empty ScanFindings slice for clean scanned v1")
		}
		if len(detailV1.AutomationGroups) != 1 {
			t.Fatalf("expected 1 historical suspended bot group after rollback, got %d", len(detailV1.AutomationGroups))
		}
		grp := detailV1.AutomationGroups[0]
		if grp.InCurrentManifest || !grp.Bot.Suspended {
			t.Fatalf("expected historical bot group suspended=true inCurrentManifest=false, got inManifest=%v suspended=%v", grp.InCurrentManifest, grp.Bot.Suspended)
		}
		if !grp.Bot.RawEnabled() {
			t.Fatalf("expected user enabled toggle preserved on suspended bot")
		}
		if len(grp.Rules) != 1 || grp.Rules[0].InCurrentManifest || !grp.Rules[0].Suspended {
			t.Fatalf("expected 1 suspended historical group rule, got %+v", grp.Rules)
		}
		if len(detailV1.StandaloneRules) != 1 || detailV1.StandaloneRules[0].InCurrentManifest || !detailV1.StandaloneRules[0].Suspended {
			t.Fatalf("expected 1 suspended historical standalone rule, got %+v", detailV1.StandaloneRules)
		}

		if _, err := f.service.Install(f.ctx, v2, ""); err != nil {
			t.Fatalf("upgrade back to v2: %v", err)
		}
		detailRestored, err := f.service.GetPluginDetail(f.ctx, "scan-history-pkg")
		if err != nil {
			t.Fatalf("GetPluginDetail restored: %v", err)
		}
		if len(detailRestored.AutomationGroups) != 1 || !detailRestored.AutomationGroups[0].InCurrentManifest || detailRestored.AutomationGroups[0].Bot.Suspended {
			t.Fatalf("expected restored bot group active, got %+v", detailRestored.AutomationGroups)
		}
		if len(detailRestored.StandaloneRules) != 1 || !detailRestored.StandaloneRules[0].InCurrentManifest || detailRestored.StandaloneRules[0].Suspended {
			t.Fatalf("expected restored standalone rule active, got %+v", detailRestored.StandaloneRules)
		}

		pkgDir := filepath.Join(f.service.directory, "scan-history-pkg")
		if err := os.RemoveAll(pkgDir); err != nil {
			t.Fatalf("remove dir: %v", err)
		}
		detailMissing, err := f.service.GetPluginDetail(f.ctx, "scan-history-pkg")
		if err != nil {
			t.Fatalf("GetPluginDetail dirMissing: %v", err)
		}
		if !detailMissing.Summary.DirMissing || detailMissing.ScanFindings != nil {
			t.Fatalf("expected dirMissing=true and ScanFindings=nil, got dirMissing=%v findings=%v", detailMissing.Summary.DirMissing, detailMissing.ScanFindings)
		}
	})
}

func TestPreviewSourceReadmeChangelogAndAvailableVersions(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)

		mkBundle := func(ver, readme, changelog string) []byte {
			return buildTestTarGz(t, "preview-dist", model.PluginBundle{
				Manifest: model.PluginManifest{
					Name:        "preview-dist",
					Version:     ver,
					Description: "Short summary only",
					Engines:     &model.PluginEngines{Morning: ">=0.1.0"},
					Skills:      []model.PluginSkill{{ID: "tip", Name: "Tip", File: "skills/tip.md"}},
				},
				Files: map[string][]byte{
					"skills/tip.md": []byte("# Tip\n"),
					"README.md":     []byte(readme),
					"CHANGELOG.md":  []byte(changelog),
				},
			}, 0)
		}

		tar100 := mkBundle("1.0.0", "# Preview Dist 1.0.0\nDetailed stable README.", "## 1.0.0\n- Stable release")
		tar200b := mkBundle("2.0.0-beta.1", "# Preview Dist Beta\nDetailed beta README.", "## 2.0.0-beta.1\n- Beta features")
		tar090 := mkBundle("0.9.0", "# Preview Dist 0.9.0\nLegacy README.", "## 0.9.0\n- Initial")

		var srv *httptest.Server
		srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/manifest.json":
				doc := map[string]any{
					"schemaVersion": 1,
					"name":          "preview-dist",
					"channels":      map[string]string{"latest": "1.0.0", "beta": "2.0.0-beta.1"},
					"versions": []map[string]any{
						{"version": "2.0.0-beta.1", "publishedAt": "2026-12-24T00:00:00Z", "changelog": "Beta manifest note", "archive": map[string]string{"url": srv.URL + "/2.0.0-beta.1.tar.gz", "integrity": ComputeSRI256(tar200b)}},
						{"version": "1.0.0", "publishedAt": "2026-12-20T00:00:00Z", "changelog": "Stable manifest note", "archive": map[string]string{"url": srv.URL + "/1.0.0.tar.gz", "integrity": ComputeSRI256(tar100)}},
						{"version": "0.9.0", "publishedAt": "2026-12-10T00:00:00Z", "changelog": "Legacy note", "archive": map[string]string{"url": srv.URL + "/0.9.0.tar.gz", "integrity": ComputeSRI256(tar090)}},
					},
				}
				rawDoc, _ := json.Marshal(doc)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(rawDoc)
			case "/1.0.0.tar.gz":
				_, _ = w.Write(tar100)
			case "/2.0.0-beta.1.tar.gz":
				_, _ = w.Write(tar200b)
			case "/0.9.0.tar.gz":
				_, _ = w.Write(tar090)
			case "/direct.tar.gz":
				_, _ = w.Write(tar100)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		previewBeta, err := f.service.PreviewSource(f.ctx, srv.URL+"/manifest.json#beta")
		if err != nil {
			t.Fatalf("PreviewSource beta: %v", err)
		}
		if previewBeta.Version != "2.0.0-beta.1" {
			t.Fatalf("expected 2.0.0-beta.1, got %q", previewBeta.Version)
		}
		if !strings.Contains(previewBeta.Readme, "Detailed beta README") {
			t.Fatalf("expected real beta README, got %q", previewBeta.Readme)
		}
		if !strings.Contains(previewBeta.Changelog, "Beta features") {
			t.Fatalf("expected real beta CHANGELOG, got %q", previewBeta.Changelog)
		}
		if previewBeta.Channels["latest"] != "1.0.0" || previewBeta.Channels["beta"] != "2.0.0-beta.1" {
			t.Fatalf("unexpected channels: %+v", previewBeta.Channels)
		}
		if len(previewBeta.AvailableVersions) != 3 {
			t.Fatalf("expected 3 available versions, got %d", len(previewBeta.AvailableVersions))
		}
		if previewBeta.Engines == nil || previewBeta.Engines.Morning != ">=0.1.0" {
			t.Fatalf("expected engines >=0.1.0, got %+v", previewBeta.Engines)
		}

		previewDirect, err := f.service.PreviewSource(f.ctx, srv.URL+"/direct.tar.gz")
		if err != nil {
			t.Fatalf("PreviewSource direct archive: %v", err)
		}
		if !strings.Contains(previewDirect.Readme, "Detailed stable README") {
			t.Fatalf("expected README for direct archive, got %q", previewDirect.Readme)
		}
		if len(previewDirect.AvailableVersions) != 0 || len(previewDirect.Channels) != 0 {
			t.Fatalf("expected empty versions/channels for direct archive, got versions=%v channels=%v", previewDirect.AvailableVersions, previewDirect.Channels)
		}
	})
}

func TestParsePluginCatalogExtendedMetadata(t *testing.T) {
	t.Parallel()
	rawCatalog := []byte(`{
		"version": 1,
		"generated": "2026-12-25T00:00:00Z",
		"plugins": [
			{
				"name": "chat-radar",
				"spec": "https://plugins.example/chat-radar/manifest.json",
				"description": "Real-time chat radar",
				"version": "1.0.0",
				"category": "messaging",
				"keywords": ["discord", "alerts", "discord", "  "],
				"updatedAt": "2026-12-24T12:00:00Z",
				"engines": { "morning": ">=0.2.0" },
				"stars": 42
			}
		]
	}`)
	cat, err := ParsePluginCatalog(rawCatalog)
	if err != nil {
		t.Fatalf("ParsePluginCatalog: %v", err)
	}
	if len(cat.Plugins) != 1 {
		t.Fatalf("expected 1 plugin, got %d", len(cat.Plugins))
	}
	entry := cat.Plugins[0]
	if entry.Category != "messaging" || entry.UpdatedAt != "2026-12-24T12:00:00Z" {
		t.Fatalf("unexpected category/updatedAt: %+v", entry)
	}
	if !slices.Equal(entry.Keywords, []string{"discord", "alerts"}) {
		t.Fatalf("unexpected keywords: %+v", entry.Keywords)
	}
	if entry.Engines == nil || entry.Engines.Morning != ">=0.2.0" {
		t.Fatalf("unexpected engines: %+v", entry.Engines)
	}
}

func TestPatchPluginSettingsNativeReplacementSentinel(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)

		stNative, err := f.service.PatchPluginSettings(f.ctx, jsontext.Value(`{
			"replacementOrder": {
				"workspace": ["$native"]
			}
		}`))
		if err != nil {
			t.Fatalf("PatchPluginSettings $native: %v", err)
		}
		if !slices.Equal(stNative.ReplacementOrder["workspace"], []string{model.PluginReplacementNative}) {
			t.Fatalf("expected workspace=[$native], got %+v", stNative.ReplacementOrder)
		}

		loaded, err := f.service.GetPluginSettings(f.ctx)
		if err != nil {
			t.Fatalf("GetPluginSettings: %v", err)
		}
		if !slices.Equal(loaded.ReplacementOrder["workspace"], []string{model.PluginReplacementNative}) {
			t.Fatalf("persisted native sentinel lost: %+v", loaded.ReplacementOrder)
		}

		stPkgNamedNative, err := f.service.PatchPluginSettings(f.ctx, jsontext.Value(`{
			"replacementOrder": {
				"workspace": ["native", "other"]
			}
		}`))
		if err != nil {
			t.Fatalf("PatchPluginSettings package named native: %v", err)
		}
		if !slices.Equal(stPkgNamedNative.ReplacementOrder["workspace"], []string{"native", "other"}) {
			t.Fatalf("expected package named native preserved distinctly from $native, got %+v", stPkgNamedNative.ReplacementOrder)
		}

		stReset, err := f.service.PatchPluginSettings(f.ctx, jsontext.Value(`{
			"replacementOrder": {
				"workspace": null
			}
		}`))
		if err != nil {
			t.Fatalf("PatchPluginSettings reset null: %v", err)
		}
		if _, exists := stReset.ReplacementOrder["workspace"]; exists {
			t.Fatalf("expected workspace key deleted on null reset, got %+v", stReset.ReplacementOrder)
		}
	})
}

func TestWaveFR2BackendM1M8M9(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)

		toolBundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "r2-tool-meta",
				Version:     "1.0.0",
				Description: "Tool script and redactInput in PluginDetail",
				Tools: map[string]model.PluginTool{
					"secret_op": {
						Description: "Runs with secret input",
						Script:      "custom/secret_impl.js",
						InputSchema: jsontext.Value(`{"type":"object","properties":{"token":{"type":"string"}}}`),
						RedactInput: true,
					},
					"plain_op": {
						Description: "Runs with plain input",
						Script:      "custom/plain_impl.js",
						InputSchema: jsontext.Value(`{"type":"object","properties":{"query":{"type":"string"}}}`),
						RedactInput: false,
					},
				},
			},
			Files: map[string][]byte{
				"custom/secret_impl.js": []byte(`export default () => ({ ok: true })`),
				"custom/plain_impl.js":  []byte(`export default () => ({ ok: true })`),
			},
		}
		if _, err := f.service.Install(f.ctx, toolBundle, ""); err != nil {
			t.Fatalf("install toolBundle: %v", err)
		}
		detail, err := f.service.GetPluginDetail(f.ctx, "r2-tool-meta")
		if err != nil {
			t.Fatalf("GetPluginDetail: %v", err)
		}
		if len(detail.Summary.Tools) != 2 {
			t.Fatalf("expected 2 tools, got %d", len(detail.Summary.Tools))
		}
		var sawSecret, sawPlain bool
		for _, tl := range detail.Summary.Tools {
			switch tl.Name {
			case "r2-tool-meta.secret_op":
				if tl.Script != "custom/secret_impl.js" || !tl.RedactInput {
					t.Fatalf("unexpected secret_op summary: %+v", tl)
				}
				sawSecret = true
			case "r2-tool-meta.plain_op":
				if tl.Script != "custom/plain_impl.js" || tl.RedactInput {
					t.Fatalf("unexpected plain_op summary: %+v", tl)
				}
				sawPlain = true
			}
		}
		if !sawSecret || !sawPlain {
			t.Fatalf("missing expected tools: %+v", detail.Summary.Tools)
		}

		bigPad := make([]byte, 1536*1024)
		var lcg uint32 = 0x12345678
		for i := range bigPad {
			lcg = lcg*1664525 + 1013904223
			bigPad[i] = byte(lcg >> 24)
		}
		largeZip := buildTestTarGz(t, "big-direct", model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "big-direct",
				Version:     "1.0.0",
				Description: "Large direct archive > 1 MiB",
				Skills:      []model.PluginSkill{{ID: "s1", Name: "S1", File: "skills/s1.md"}},
			},
			Files: map[string][]byte{
				"skills/s1.md":   []byte("# S1\n"),
				"assets/pad.bin": bigPad,
			},
		}, 0)
		if len(largeZip) <= maxReleaseManifest {
			t.Fatalf("expected compressed test archive > %d bytes, got %d", maxReleaseManifest, len(largeZip))
		}
		largeZipV2 := buildTestTarGz(t, "big-direct", model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "big-direct",
				Version:     "1.1.0",
				Description: "Large direct archive v2 > 1 MiB",
				Skills:      []model.PluginSkill{{ID: "s1", Name: "S1", File: "skills/s1.md"}},
			},
			Files: map[string][]byte{
				"skills/s1.md":   []byte("# S1 v2\n"),
				"assets/pad.bin": bigPad,
			},
		}, 0)
		serveV2 := false
		archiveSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if serveV2 {
				_, _ = w.Write(largeZipV2)
				return
			}
			_, _ = w.Write(largeZip)
		}))
		defer archiveSrv.Close()

		for _, suffix := range []string{"/file.zip?build=stable", "/download/42"} {
			if _, err := f.service.InstallSource(f.ctx, archiveSrv.URL+suffix); err != nil {
				t.Fatalf("install large direct archive %s: %v", suffix, err)
			}
			vers, err := f.service.ListPluginVersions(f.ctx, "big-direct")
			if err != nil {
				t.Fatalf("ListPluginVersions for large direct archive %s must not error: %v", suffix, err)
			}
			if vers.SupportsVersions || !vers.DirectArchive {
				t.Fatalf("expected supportsVersions=false directArchive=true for %s, got %+v", suffix, vers)
			}
			serveV2 = true
			updates, err := f.service.CheckUpdates(f.ctx)
			if err != nil {
				t.Fatalf("CheckUpdates %s: %v", suffix, err)
			}
			if updates["big-direct"].State != "available" || !updates["big-direct"].DirectArchive {
				t.Fatalf("expected available directArchive update for %s, got %+v", suffix, updates["big-direct"])
			}
			serveV2 = false
			if err := f.service.Uninstall(f.ctx, "big-direct"); err != nil {
				t.Fatalf("uninstall big-direct: %v", err)
			}
		}

		shaRel := "1111111111111111111111111111111111111111"
		shaMain := "2222222222222222222222222222222222222222"
		relTar := buildTestTarGz(t, "gh-pin-demo", model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "gh-pin-demo",
				Version:     "1.0.0",
				Description: "GitHub release pin demo",
				Skills:      []model.PluginSkill{{ID: "s1", Name: "S1", File: "skills/s1.md"}},
			},
			Files: map[string][]byte{"skills/s1.md": []byte("# S1\n")},
		}, 0)
		ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/repos/acme/demo":
				_, _ = w.Write([]byte(`{"default_branch":"main"}`))
			case "/repos/acme/demo/releases":
				_, _ = w.Write([]byte(`[{"tag_name":"v1.0.0","published_at":"2026-12-20T00:00:00Z","body":"Release 1.0.0"}]`))
			case "/repos/acme/demo/commits/v1.0.0":
				_, _ = w.Write([]byte(`{"sha":"` + shaRel + `"}`))
			case "/repos/acme/demo/commits/main":
				_, _ = w.Write([]byte(`{"sha":"` + shaMain + `"}`))
			case "/acme/demo/tar.gz/refs/tags/v1.0.0", "/acme/demo/tar.gz/" + shaRel, "/acme/demo/tar.gz/" + shaMain:
				_, _ = w.Write(relTar)
			default:
				http.NotFound(w, r)
			}
		}))
		defer ghSrv.Close()

		tr := newPluginHTTPTransport()
		tr.Proxy = nil
		f.service.sources = sourceResolver{githubAPI: ghSrv.URL, githubArchive: ghSrv.URL, githubWeb: ghSrv.URL, transport: tr}

		if _, err := f.service.InstallSource(f.ctx, "github:acme/demo#v1.0.0"); err != nil {
			t.Fatalf("InstallSource github release tag: %v", err)
		}
		rowPinned, err := f.store.PluginPackage(f.ctx, "gh-pin-demo")
		if err != nil {
			t.Fatalf("PluginPackage pinned: %v", err)
		}
		if rowPinned.Source.Spec != "github:acme/demo#v1.0.0" || rowPinned.Source.Revision != "v1.0.0" {
			t.Fatalf("installing github release tag must keep readable tag pin, got spec=%q rev=%q", rowPinned.Source.Spec, rowPinned.Source.Revision)
		}
		if err := f.service.Uninstall(f.ctx, "gh-pin-demo"); err != nil {
			t.Fatalf("uninstall gh-pin-demo: %v", err)
		}

		if _, err := f.service.InstallSource(f.ctx, "github:acme/demo#main"); err != nil {
			t.Fatalf("InstallSource github branch: %v", err)
		}
		rowBranch, err := f.store.PluginPackage(f.ctx, "gh-pin-demo")
		if err != nil {
			t.Fatalf("PluginPackage branch: %v", err)
		}
		if rowBranch.Source.Spec != "github:acme/demo#main" {
			t.Fatalf("installing github branch must stay tracking #main, got %q", rowBranch.Source.Spec)
		}
		if err := f.service.Uninstall(f.ctx, "gh-pin-demo"); err != nil {
			t.Fatalf("uninstall gh-pin-demo: %v", err)
		}

		subTar := buildTestTarGz(t, "repo-root/plugins/sub", model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "gh-sub-demo",
				Version:     "2.0.0",
				Description: "GitHub slash-branch subdir demo",
				Skills:      []model.PluginSkill{{ID: "s1", Name: "S1", File: "skills/s1.md"}},
			},
			Files: map[string][]byte{"skills/s1.md": []byte("# Sub\n")},
		}, 0)
		shaSlash := "3333333333333333333333333333333333333333"
		ghSubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.EscapedPath() {
			case "/repos/acme/tree/releases":
				_, _ = w.Write([]byte(`[{"tag_name":"2.0.0","published_at":"2026-12-20T00:00:00Z","body":"Release 2.0.0"}]`))
			case "/repos/acme/tree/commits/release%2Fv2", "/repos/acme/tree/commits/v1.2.x":
				_, _ = w.Write([]byte(`{"sha":"` + shaSlash + `"}`))
			case "/acme/tree/tar.gz/" + shaSlash:
				_, _ = w.Write(subTar)
			default:
				http.NotFound(w, r)
			}
		}))
		defer ghSubSrv.Close()
		f.service.sources = sourceResolver{githubAPI: ghSubSrv.URL, githubArchive: ghSubSrv.URL, githubWeb: ghSubSrv.URL, transport: tr}

		previewSub, err := f.service.PreviewSource(f.ctx, "https://github.com/acme/tree/tree/release/v2/plugins/sub")
		if err != nil {
			t.Fatalf("PreviewSource slash-branch subdir: %v", err)
		}
		if previewSub.Source == nil || previewSub.Source.Subdir != "plugins/sub" {
			t.Fatalf("expected PreviewSource.Source.Subdir='plugins/sub', got %+v", previewSub.Source)
		}
		if _, err := f.service.InstallSource(f.ctx, "github:acme/tree/plugins/sub#v1.2.x"); err != nil {
			t.Fatalf("InstallSource version-prefixed tracking branch: %v", err)
		}
		rowTrackBranch, err := f.store.PluginPackage(f.ctx, "gh-sub-demo")
		if err != nil {
			t.Fatalf("PluginPackage tracking branch: %v", err)
		}
		if rowTrackBranch.Source.Spec != "github:acme/tree/plugins/sub#v1.2.x" {
			t.Fatalf("version-prefixed branch must stay tracking ref, got %q", rowTrackBranch.Source.Spec)
		}
	})
}
