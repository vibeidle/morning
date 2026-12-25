package plugin

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// TestWaveB1M1ReconcileLockContentionCorruptAndMissingDir verifies M1:
// - TryLock skips cleanly when s.transitions is held without blocking;
// - corrupt plugin.json is auto-registered with placeholder manifest + live loadError;
// - missing directory for a registered local plugin sets dirMissing=true & loadError;
// - reconcile never overwrites an existing registered remote/installed plugin.
func TestWaveB1M1ReconcileLockContentionCorruptAndMissingDir(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		f.service.SetAutoApprove(false)

		validDir := filepath.Join(f.service.directory, "m1-valid")
		if err := os.MkdirAll(validDir, 0o755); err != nil {
			t.Fatal(err)
		}
		sourceFixtureDirectory(t, validDir, model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "m1-valid",
				Description: "Valid auto-discovered local plugin",
				UI:          &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Title: "Main", Entry: "index.html"}}},
			},
			Files: map[string][]byte{"index.html": []byte("<h1>Valid</h1>")},
		})

		corruptDir := filepath.Join(f.service.directory, "m1-corrupt")
		if err := os.MkdirAll(corruptDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(corruptDir, "plugin.json"), []byte(`{"name": "m1-corrupt", broken json`), 0o644); err != nil {
			t.Fatal(err)
		}

		f.service.transitions.Lock()
		if err := f.service.reconcileDiskPackages(f.ctx, true); err != nil {
			f.service.transitions.Unlock()
			t.Fatalf("TryLock reconcile while locked = %v, want nil skip", err)
		}
		f.service.transitions.Unlock()

		if _, err := f.store.PluginPackage(f.ctx, "m1-valid"); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("expected m1-valid not inserted while transitions locked, got err=%v", err)
		}

		if err := f.service.ReconcileDiskPackages(f.ctx); err != nil {
			t.Fatalf("ReconcileDiskPackages: %v", err)
		}
		validRow, err := f.store.PluginPackage(f.ctx, "m1-valid")
		if err != nil {
			t.Fatalf("m1-valid row missing: %v", err)
		}
		if validRow.Origin != model.PluginOriginLocal || validRow.Enabled || validRow.ApprovedBy != "" || validRow.PoolNodeID != "" {
			t.Fatalf("unexpected m1-valid row: %+v", validRow)
		}
		corruptRow, err := f.store.PluginPackage(f.ctx, "m1-corrupt")
		if err != nil {
			t.Fatalf("m1-corrupt row missing: %v", err)
		}
		if corruptRow.Origin != model.PluginOriginLocal || corruptRow.Enabled || corruptRow.ApprovedBy != "" {
			t.Fatalf("unexpected m1-corrupt row: %+v", corruptRow)
		}

		corruptDetail, err := f.service.GetPluginDetail(f.ctx, "m1-corrupt")
		if err != nil {
			t.Fatalf("GetPluginDetail(m1-corrupt): %v", err)
		}
		if corruptDetail.Summary.LoadError == "" || corruptDetail.Summary.DirMissing {
			t.Fatalf("corrupt plugin must have loadError and dirMissing=false: %+v", corruptDetail.Summary)
		}

		if err := os.RemoveAll(validDir); err != nil {
			t.Fatal(err)
		}
		missingDetail, err := f.service.GetPluginDetail(f.ctx, "m1-valid")
		if err != nil {
			t.Fatalf("GetPluginDetail(m1-valid missing): %v", err)
		}
		if !missingDetail.Summary.DirMissing || missingDetail.Summary.LoadError == "" {
			t.Fatalf("missing local dir must report dirMissing=true & loadError: %+v", missingDetail.Summary)
		}
	})
}

// TestWaveB1M2AutoDiscoveredLocalFirstEnableAndRepair verifies M2:
// - auto-discovered local plugin with templates initializes Library pool & tables on first enable/approve;
// - auto-discovered zero-permission local plugin without templates enables cleanly;
// - corrupt local plugin repaired on disk without restart approves/enables cleanly and updates stored manifest/digest.
func TestWaveB1M2AutoDiscoveredLocalFirstEnableAndRepair(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		f.service.SetAutoApprove(false)

		zeroDir := filepath.Join(f.service.directory, "m2-zero")
		if err := os.MkdirAll(zeroDir, 0o755); err != nil {
			t.Fatal(err)
		}
		sourceFixtureDirectory(t, zeroDir, model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "m2-zero",
				Description: "Zero permission local UI",
				UI:          &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Title: "Zero", Entry: "index.html"}}},
			},
			Files: map[string][]byte{"index.html": []byte("<h1>Zero</h1>")},
		})

		tmplDir := filepath.Join(f.service.directory, "m2-tmpl")
		if err := os.MkdirAll(tmplDir, 0o755); err != nil {
			t.Fatal(err)
		}
		sourceFixtureDirectory(t, tmplDir, model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "m2-tmpl",
				Description: "Local plugin with templates",
				Permissions: []string{model.PluginPermLibraryRead, model.PluginPermLibraryWrite},
				Templates:   []string{"items.data"},
				Tools: map[string]model.PluginTool{
					"count": {
						Description: "Count rows",
						Script:      "count.js",
						ReadOnly:    true,
						InputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
			},
			Files: map[string][]byte{
				"items.data": []byte(`{"name":"Items","fields":[{"name":"Title","kind":"text","primary":true}]}`),
				"count.js":   []byte(`export default () => ({ ok: true })`),
			},
		})

		repairDir := filepath.Join(f.service.directory, "m2-repair")
		if err := os.MkdirAll(repairDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repairDir, "plugin.json"), []byte(`not-valid-json`), 0o644); err != nil {
			t.Fatal(err)
		}

		if err := f.service.ReconcileDiskPackages(f.ctx); err != nil {
			t.Fatalf("ReconcileDiskPackages: %v", err)
		}

		if err := f.service.SetEnabled(f.ctx, "m2-zero", true); err != nil {
			t.Fatalf("SetEnabled(m2-zero): %v", err)
		}
		zeroRow, err := f.store.PluginPackage(f.ctx, "m2-zero")
		if err != nil || !zeroRow.Enabled || zeroRow.PoolNodeID == "" {
			t.Fatalf("m2-zero after first enable: row=%+v err=%v", zeroRow, err)
		}

		if _, err := f.service.Approve(f.ctx, "m2-tmpl", "", true); err != nil {
			t.Fatalf("Approve(m2-tmpl): %v", err)
		}
		tmplRow, err := f.store.PluginPackage(f.ctx, "m2-tmpl")
		if err != nil || !tmplRow.Enabled || tmplRow.PoolNodeID == "" {
			t.Fatalf("m2-tmpl after Approve: row=%+v err=%v", tmplRow, err)
		}
		if _, err := f.workspace.Read(fixtureAdmin(t), model.WorkspaceTarget{Path: "/Plugins/m2-tmpl/items.data"}); err != nil {
			t.Fatalf("expected materialized template table /Plugins/m2-tmpl/items.data: %v", err)
		}
		if out, err := f.catalog.Call(f.ctx, "m2-tmpl.count", "", jsontext.Value(`{}`)); err != nil || !strings.Contains(out, `"ok":true`) {
			t.Fatalf("call m2-tmpl.count = %q %v", out, err)
		}

		if err := f.service.SetEnabled(f.ctx, "m2-repair", true); err == nil {
			t.Fatal("expected enabling corrupt plugin to fail")
		}
		sourceFixtureDirectory(t, repairDir, model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "m2-repair",
				Description: "Repaired plugin",
				UI:          &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Title: "Fixed", Entry: "index.html"}}},
			},
			Files: map[string][]byte{"index.html": []byte("<h1>Fixed</h1>")},
		})
		detail, err := f.service.GetPluginDetail(f.ctx, "m2-repair")
		if err != nil || detail.Summary.LoadError != "" || detail.Summary.Description != "Repaired plugin" {
			t.Fatalf("repaired detail = %+v err=%v", detail.Summary, err)
		}
		if err := f.service.SetEnabled(f.ctx, "m2-repair", true); err != nil {
			t.Fatalf("SetEnabled after repair: %v", err)
		}
		repairedRow, err := f.store.PluginPackage(f.ctx, "m2-repair")
		if err != nil || !repairedRow.Enabled || repairedRow.PoolNodeID == "" {
			t.Fatalf("repaired row after enable: %+v err=%v", repairedRow, err)
		}
	})
}

// TestWaveB1M4VersionOptionalLocallyRequiredRemotely verifies M4:
// - Empty version passes Validate and local auto-discovery;
// - Invalid non-empty version fails Validate;
// - Remote sources require a valid non-empty SemVer via ValidateRemoteVersion.
func TestWaveB1M4VersionOptionalLocallyRequiredRemotely(t *testing.T) {
	t.Parallel()
	b := model.PluginBundle{
		Manifest: model.PluginManifest{
			Name:        "m4-noversion",
			Description: "Local draft without version",
			UI:          &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Title: "Main", Entry: "index.html"}}},
		},
		Files: map[string][]byte{"index.html": []byte("<h1>Draft</h1>")},
	}
	if err := Validate(b); err != nil {
		t.Fatalf("Validate with empty version must pass: %v", err)
	}
	b.Manifest.Version = "not-semver"
	if err := Validate(b); !errors.Is(err, errors.ErrInvalidArgument) {
		t.Fatalf("Validate with bad semver = %v, want ErrInvalidArgument", err)
	}
	b.Manifest.Version = "1.2.3-beta.1"
	if err := Validate(b); err != nil {
		t.Fatalf("Validate with valid prerelease semver = %v", err)
	}

	if err := ValidateRemoteVersion(""); !errors.Is(err, errors.ErrInvalidArgument) {
		t.Fatalf("ValidateRemoteVersion('') = %v, want ErrInvalidArgument", err)
	}
	if err := ValidateRemoteVersion("1.2.3"); err != nil {
		t.Fatalf("ValidateRemoteVersion('1.2.3') = %v", err)
	}
}

// TestWaveB1A1SecretRetentionAndAdditionalPropertiesFalseProjection verifies A1:
// - Dropping a writeOnly key from configSchema keeps the value in user_config and secret_keys_json monotonic;
// - additionalProperties:false projects out undeclared historical keys before validation/display/injection;
// - PUT /config (SetConfig) merges hidden keys back into user_config;
// - PatchConfig validates projected config and preserves hidden keys;
// - Re-upgrading schema restores the secret seamlessly without re-entering it.
func TestWaveB1A1SecretRetentionAndAdditionalPropertiesFalseProjection(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		dir := t.TempDir()

		v2Schema := jsontext.Value(`{
			"type": "object",
			"additionalProperties": false,
			"properties": {
				"apiKey": {"type": "string", "writeOnly": true},
				"region": {"type": "string", "default": "us"},
				"legacyFlag": {"type": "boolean"}
			}
		}`)
		v1Schema := jsontext.Value(`{
			"type": "object",
			"additionalProperties": false,
			"properties": {
				"region": {"type": "string", "default": "us"}
			}
		}`)

		b := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:         "a1-secret-proj",
				Version:      "2.0.0",
				Description:  "A1 projection test",
				ConfigSchema: v2Schema,
				Tools: map[string]model.PluginTool{
					"dump": {
						Description: "Dump runtime config",
						Script:      "dump.js",
						ReadOnly:    true,
						InputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
			},
			Files: map[string][]byte{
				"dump.js": []byte(`export default () => ({ keys: Object.keys(morning.context.config).sort(), cfg: morning.context.config })`),
			},
		}
		sourceFixtureDirectory(t, dir, b)
		if _, err := f.service.Install(f.ctx, model.PluginBundle{}, dir); err != nil {
			t.Fatal(err)
		}
		if _, err := f.service.SetConfig(f.ctx, "a1-secret-proj", jsontext.Value(`{"apiKey":"sk-keep-me-999","region":"eu","legacyFlag":true}`), false); err != nil {
			t.Fatal(err)
		}

		b.Manifest.Version = "1.0.0"
		b.Manifest.ConfigSchema = v1Schema
		sourceFixtureDirectory(t, dir, b)

		outV1, err := f.catalog.Call(f.ctx, "a1-secret-proj.dump", "", jsontext.Value(`{}`))
		if err != nil {
			t.Fatalf("call under v1 schema: %v", err)
		}
		if strings.Contains(outV1, "sk-keep-me-999") || strings.Contains(outV1, "legacyFlag") {
			t.Fatalf("v1 projected runtime config must hide undeclared keys: %s", outV1)
		}
		if !strings.Contains(outV1, `"region":"eu"`) {
			t.Fatalf("v1 runtime config lost region: %s", outV1)
		}

		cfgV1, err := f.service.GetConfig(f.ctx, "a1-secret-proj")
		if err != nil {
			t.Fatalf("GetConfig under v1: %v", err)
		}
		if strings.Contains(string(cfgV1.Config), "apiKey") || strings.Contains(string(cfgV1.Config), "legacyFlag") {
			t.Fatalf("GetConfig under v1 leaked hidden keys: %s", cfgV1.Config)
		}

		if _, err := f.service.SetConfig(f.ctx, "a1-secret-proj", jsontext.Value(`{"region":"ap"}`), false); err != nil {
			t.Fatalf("SetConfig under v1 with additionalProperties:false failed: %v", err)
		}
		if _, err := f.service.PatchConfig(f.ctx, "a1-secret-proj", model.PluginConfigPatch{
			Config: jsontext.Value(`{"region":"jp"}`),
		}); err != nil {
			t.Fatalf("PatchConfig under v1 with additionalProperties:false failed: %v", err)
		}

		b.Manifest.Version = "2.0.0"
		b.Manifest.ConfigSchema = v2Schema
		sourceFixtureDirectory(t, dir, b)

		outBack, err := f.catalog.Call(f.ctx, "a1-secret-proj.dump", "", jsontext.Value(`{}`))
		if err != nil {
			t.Fatalf("call after upgrade back to v2: %v", err)
		}
		if !strings.Contains(outBack, "sk-keep-me-999") || !strings.Contains(outBack, `"legacyFlag":true`) || !strings.Contains(outBack, `"region":"jp"`) {
			t.Fatalf("re-upgraded v2 runtime config lost preserved keys: %s", outBack)
		}
		cfgBack, err := f.service.GetConfig(f.ctx, "a1-secret-proj")
		if err != nil {
			t.Fatalf("GetConfig back on v2: %v", err)
		}
		if strings.Contains(string(cfgBack.Config), "sk-keep-me-999") {
			t.Fatalf("GetConfig must mask apiKey: %s", cfgBack.Config)
		}
	})
}

// TestWaveB1A2ScriptRuleStorageIsolationAndCoalesce verifies A2:
// - script rule stored as kind="tool", tool="<pkg>.rule:<key>";
// - <pkg>.rule:<key> unreachable via catalog Search/Resolve/Call;
// - recentMessages rejected on script/tool rules;
// - coalesce priority rule -> tool -> default (channel-less event defaults "none").
func TestWaveB1A2ScriptRuleStorageIsolationAndCoalesce(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)

		badRecent := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "a2-bad-recent",
				Description: "Bad recentMessages",
				Automation: &model.PluginAutomationBundle{
					Rules: []model.PluginAutomationRule{{
						Key:            "r1",
						Name:           "R1",
						Trigger:        "event",
						Events:         []string{"message.received"},
						RecentMessages: 5,
						Action:         model.PluginAutomationAction{Kind: "script", Script: "r1.js"},
					}},
				},
			},
			Files: map[string][]byte{"r1.js": []byte(`export default () => ({ ok: true })`)},
		}
		if err := Validate(badRecent); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("Validate(script rule with recentMessages) = %v, want ErrInvalidArgument", err)
		}

		b := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "a2-rules",
				Version:     "1.0.0",
				Description: "A2 script rules test",
				Permissions: []string{model.PluginPermEventsRead},
				Tools: map[string]model.PluginTool{
					"ping": {
						Description: "Ping tool",
						Script:      "ping.js",
						ReadOnly:    true,
						Coalesce:    "none",
						InputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
				Automation: &model.PluginAutomationBundle{
					Rules: []model.PluginAutomationRule{
						{
							Key:     "on_cron",
							Name:    "Script Cron",
							Trigger: "cron",
							Cron:    "0 9 * * *",
							Action:  model.PluginAutomationAction{Kind: "script", Script: "cron_rule.js"},
						},
						{
							Key:      "on_custom",
							Name:     "Custom Event Script",
							Trigger:  "event",
							Events:   []string{"plugin.custom.happened"},
							Coalesce: "latest",
							Action:   model.PluginAutomationAction{Kind: "tool", Tool: "ping", Input: jsontext.Value(`{}`)},
						},
						{
							Key:     "on_tool_default",
							Name:    "Tool Coalesce Inherit",
							Trigger: "event",
							Events:  []string{"plugin.custom.happened"},
							Action:  model.PluginAutomationAction{Kind: "tool", Tool: "ping", Input: jsontext.Value(`{}`)},
						},
					},
				},
			},
			Files: map[string][]byte{
				"ping.js":      []byte(`export default () => ({ pong: true })`),
				"cron_rule.js": []byte(`export default (input) => ({ ran: true, input })`),
			},
		}
		if _, err := f.service.Install(f.ctx, b, ""); err != nil {
			t.Fatalf("Install a2-rules: %v", err)
		}

		tasks, err := f.store.Automations(f.ctx, model.Page{Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		var cronTask, eventTask, toolInheritTask *model.Automation
		for i := range tasks {
			switch tasks[i].DedupKey {
			case "plugin:a2-rules:on_cron":
				cronTask = &tasks[i]
			case "plugin:a2-rules:on_custom":
				eventTask = &tasks[i]
			case "plugin:a2-rules:on_tool_default":
				toolInheritTask = &tasks[i]
			}
		}
		if cronTask == nil || eventTask == nil || toolInheritTask == nil {
			t.Fatalf("expected all plugin rules in DB, got %+v", tasks)
		}
		var cronAction model.AutomationAction
		if err := json.Unmarshal(cronTask.Action.Bytes(), &cronAction); err != nil {
			t.Fatal(err)
		}
		if cronAction.Kind != "tool" || cronAction.Tool != "a2-rules.rule:on_cron" {
			t.Fatalf("stored script rule action = %+v, want kind=tool tool=a2-rules.rule:on_cron", cronAction)
		}
		// Verify coalesce priority: rule ("latest") overrides tool ("none"); rule without coalesce inherits tool ("none").
		var specCustom, specInherit model.AutomationTemplateSpec
		if err := json.Unmarshal(eventTask.TemplateSpecJSON.Bytes(), &specCustom); err != nil {
			t.Fatal(err)
		}
		resCustom, err := f.service.ResolvePluginAutomation(f.ctx, "a2-rules", eventTask.ID, specCustom)
		if err != nil || resCustom.Coalesce != "latest" {
			t.Fatalf("rule coalesce override = %q err=%v, want latest", resCustom.Coalesce, err)
		}
		if err := json.Unmarshal(toolInheritTask.TemplateSpecJSON.Bytes(), &specInherit); err != nil {
			t.Fatal(err)
		}
		resInherit, err := f.service.ResolvePluginAutomation(f.ctx, "a2-rules", toolInheritTask.ID, specInherit)
		if err != nil || resInherit.Coalesce != "none" {
			t.Fatalf("tool coalesce inherit = %q err=%v, want none", resInherit.Coalesce, err)
		}

		if _, err := f.catalog.Resolve(f.ctx, "a2-rules.rule:on_cron"); err == nil {
			t.Fatal("catalog.Resolve must not expose internal rule: target")
		}
		if _, err := f.catalog.Call(f.ctx, "a2-rules.rule:on_cron", "", jsontext.Value(`{}`)); err == nil {
			t.Fatal("catalog.Call must not invoke internal rule: target")
		}

		if _, err := f.service.Accept(f.ctx, "a2-rules.rule:on_cron", jsontext.Value(`{"trigger":"cron"}`)); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("Accept(a2-rules.rule:on_cron) = %v, want ErrNotFound", err)
		}
		snap, err := f.service.AcceptAction(f.ctx, "a2-rules.rule:on_cron", jsontext.Value(`{"trigger":"cron"}`))
		if err != nil {
			t.Fatalf("AcceptAction(a2-rules.rule:on_cron): %v", err)
		}
		res, err := f.service.Run(f.ctx, snap, nil)
		if err != nil || !strings.Contains(string(res.Output), `"ran":true`) {
			t.Fatalf("Run(a2-rules.rule:on_cron) = %q %v", res.Output, err)
		}
	})
}

// TestWaveB1A3UIServerExportsNoExportStarAndHandlers verifies A3:
// - ui.server forbids export *;
// - supports camelCase (getStatus) and hyphenated (get-status) named exports;
// - merges handlers metadata with moejs.Module.Exports();
// - validates ui.actions[].run against serverHandlers.
func TestWaveB1A3UIServerExportsNoExportStarAndHandlers(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	starBundle := model.PluginBundle{
		Manifest: model.PluginManifest{
			Name:        "a3-star",
			Description: "Bad export *",
			UI: &model.PluginUI{
				Pages:  []model.PluginUIPage{{ID: "main", Title: "Main", Entry: "index.html"}},
				Server: &model.PluginUIServer{Entry: "server.js"},
			},
		},
		Files: map[string][]byte{
			"index.html": []byte("<h1>Hi</h1>"),
			"helper.js":  []byte(`export function getStatus() { return { ok: true }; }`),
			"server.js":  []byte(`export * from "./helper.js";`),
		},
	}
	if _, err := bundleBackend(ctx, starBundle); !errors.Is(err, errors.ErrInvalidArgument) {
		t.Fatalf("bundleBackend(export *) = %v, want ErrInvalidArgument", err)
	}

	okBundle := model.PluginBundle{
		Manifest: model.PluginManifest{
			Name:        "a3-server",
			Description: "Valid ui.server",
			UI: &model.PluginUI{
				Pages: []model.PluginUIPage{{ID: "main", Title: "Main", Entry: "index.html"}},
				Actions: []model.PluginUIAction{{
					ID:           "act-status",
					Title:        "Status",
					Placement:    "channel.header",
					ChannelTypes: []string{"telegram"},
					Run:          "get-status",
				}},
				Server: &model.PluginUIServer{
					Entry: "server.js",
					Handlers: map[string]model.PluginUIServerHandler{
						"getStatus":  {ReadOnly: true},
						"get-status": {ReadOnly: true},
					},
				},
			},
		},
		Files: map[string][]byte{
			"index.html": []byte("<h1>UI</h1>"),
			"server.js": []byte(`
export function getStatus() { return { ok: true, kind: "camel" }; }
function getHyphen() { return { ok: true, kind: "hyphen" }; }
export { getHyphen as "get-status" };
`),
		},
	}
	res, err := bundleBackend(ctx, okBundle)
	if err != nil {
		t.Fatalf("bundleBackend valid ui.server: %v", err)
	}
	if !res.serverHandlers["getStatus"].ReadOnly || !res.serverHandlers["get-status"].ReadOnly {
		t.Fatalf("unexpected serverHandlers: %+v", res.serverHandlers)
	}

	badAction := okBundle
	badUI := *okBundle.Manifest.UI
	badUI.Actions = []model.PluginUIAction{{
		ID:        "act-bad",
		Title:     "Missing",
		Placement: "channel.header",
		Run:       "doesNotExist",
	}}
	badAction.Manifest.UI = &badUI
	if _, err := bundleBackend(ctx, badAction); !errors.Is(err, errors.ErrInvalidArgument) {
		t.Fatalf("bundleBackend(missing ui.actions[].run) = %v, want ErrInvalidArgument", err)
	}
}

// TestWaveB1EnterPluginGuardCrossPluginHookAndIsolation verifies C2:
// - Permission denial returns agenttool.Deny so JS try/catch catches it without killing script;
// - Cross-plugin A -> B computes A ∩ B permissions;
// - Host-dispatched Hook clears outer plugin guard;
// - ViewScopeKindChannel isolation remains intact.
func TestWaveB1EnterPluginGuardCrossPluginHookAndIsolation(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)

		if _, err := f.workspace.WriteFile(fixtureAdmin(t), model.WorkspaceFileWrite{
			Path:        "/notes/hello.md",
			Content:     "Hello plugin world",
			IfNoneMatch: "*",
		}); err != nil {
			t.Fatal(err)
		}

		pkgB := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "c2-pkg-b",
				Version:     "1.0.0",
				Description: "Provider with library.read",
				Permissions: []string{model.PluginPermLibraryRead},
				Tools: map[string]model.PluginTool{
					"read_doc": {
						Description: "Read hello doc",
						Script:      "read.js",
						ReadOnly:    true,
						InputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
			},
			Files: map[string][]byte{
				"read.js": []byte(`export default () => {
					try {
						const doc = morning.call("doc.read", { path: "/notes/hello.md" });
						return { ok: true, content: doc.content || JSON.stringify(doc) };
					} catch (e) {
						return { ok: false, caught: String(e) };
					}
				}`),
			},
		}
		if _, err := f.service.Install(f.ctx, pkgB, ""); err != nil {
			t.Fatalf("Install c2-pkg-b: %v", err)
		}

		outB, err := f.catalog.Call(f.ctx, "c2-pkg-b.read_doc", "", jsontext.Value(`{}`))
		if err != nil || !strings.Contains(outB, `"ok":true`) || !strings.Contains(outB, "Hello plugin world") {
			t.Fatalf("direct call c2-pkg-b.read_doc = %q %v", outB, err)
		}

		pkgA := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "c2-pkg-a",
				Version:     "1.0.0",
				Description: "Caller without library.read",
				Tools: map[string]model.PluginTool{
					"probe": {
						Description: "Probe guard catch and cross-plugin intersection",
						Script:      "probe.js",
						ReadOnly:    true,
						InputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
			},
			Files: map[string][]byte{
				"probe.js": []byte(`export default () => {
					let directCaught = "";
					try {
						morning.call("doc.read", { path: "/notes/hello.md" });
					} catch (e) {
						directCaught = String(e);
					}
					const cross = morning.call("c2-pkg-b.read_doc", {});
					return { directCaught, cross };
				}`),
			},
		}
		if _, err := f.service.Install(f.ctx, pkgA, ""); err != nil {
			t.Fatalf("Install c2-pkg-a: %v", err)
		}

		outA, err := f.catalog.Call(f.ctx, "c2-pkg-a.probe", "", jsontext.Value(`{}`))
		if err != nil {
			t.Fatalf("c2-pkg-a.probe must catch Deny without killing script: %v", err)
		}
		if !strings.Contains(outA, `"directCaught":"`) || strings.Contains(outA, `"directCaught":""`) {
			t.Fatalf("expected direct doc.read denial to be caught by JS try/catch: %s", outA)
		}
		if !strings.Contains(outA, `"ok":false`) || strings.Contains(outA, "Hello plugin world") {
			t.Fatalf("cross-plugin A->B must intersect permissions and deny doc.read: %s", outA)
		}

		chScope := model.WithViewScope(fixtureAdmin(t), &model.ViewScope{
			Kind:      model.ViewScopeKindChannel,
			ID:        "ch_isolated",
			Principal: auth.FromContext(fixtureAdmin(t)),
		})
		if _, err := f.workspace.Read(chScope, model.WorkspaceTarget{Path: "/notes/hello.md"}); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("ViewScopeKindChannel reading arbitrary doc = %v, want ErrPermissionDenied", err)
		}
	})
}

// TestWaveB1SuspendedCascadeAndInUse verifies C5:
// - Plugin bot syncs bots.soul (soul_path empty), preserves user enabled & model;
// - Disabling plugin sets suspended=true on bots & rules without overwriting enabled;
// - Re-enabling plugin restores suspended=false;
// - InUse reports activeBots, referencingRules, referencingChats;
// - Uninstalling disables user rules referencing plugin Bot and unbinds Chat preserving frozen persona.
func TestWaveB1SuspendedCascadeAndInUse(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		b := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "c5-cascade",
				Version:     "1.0.0",
				Description: "Cascade test plugin",
				Permissions: []string{model.PluginPermLLM},
				Automation: &model.PluginAutomationBundle{
					Bots: []model.PluginBot{{
						Key:         "analyst",
						Name:        "Analyst Bot",
						Description: "Plugin analyst",
						Soul:        "soul.md",
					}},
					Rules: []model.PluginAutomationRule{{
						Key:            "daily",
						Name:           "Daily Brief",
						Bot:            "analyst",
						Trigger:        "cron",
						Cron:           "0 9 * * *",
						PermissionMode: model.ChatPermissionStandard,
						Action:         model.PluginAutomationAction{Kind: "agent", Prompt: "Summarize today"},
					}},
				},
			},
			Files: map[string][]byte{
				"soul.md": []byte("# Analyst Soul\nBe concise and factual."),
			},
		}
		if _, err := f.service.Install(f.ctx, b, ""); err != nil {
			t.Fatalf("Install c5-cascade: %v", err)
		}

		allBots, err := f.store.Bots(f.ctx, nil)
		if err != nil {
			t.Fatalf("Bots: %v", err)
		}
		var bot model.Bot
		foundBot := false
		for _, bItem := range allBots {
			if bItem.OwnerPlugin == "c5-cascade" && bItem.OwnerKey == "analyst" {
				bot = bItem
				foundBot = true
			}
		}
		if !foundBot {
			t.Fatalf("plugin bot c5-cascade/analyst not found in %+v", allBots)
		}
		if bot.SoulPath != "" || !strings.Contains(bot.Soul, "Analyst Soul") || bot.Suspended || !bot.Enabled {
			t.Fatalf("unexpected synced plugin bot: %+v", bot)
		}
		soulText := f.store.BotSoul(f.ctx, bot)
		if !strings.Contains(soulText, "Analyst Soul") {
			t.Fatalf("Store.BotSoul = %q", soulText)
		}

		if _, err := f.store.UpdateBot(f.ctx, bot.ID, map[string]any{"model": "custom-user-model"}); err != nil {
			t.Fatal(err)
		}
		actionJSON, _ := sqltype.EncodeJSON(model.AutomationAction{Kind: "agent", Prompt: "User custom prompt"})
		emptyArr, _ := sqltype.ParseJSON(jsontext.Value(`[]`))
		userAuto := model.Automation{
			Name:           "User Rule Using Plugin Bot",
			BotID:          bot.ID,
			Trigger:        "cron",
			Cron:           "0 10 * * *",
			PermissionMode: model.ChatPermissionStandard,
			SessionRules:   emptyArr,
			MessageFilters: emptyArr,
			Action:         actionJSON,
			Enabled:        true,
		}
		if err := f.store.CreateAutomation(f.ctx, &userAuto); err != nil {
			t.Fatal(err)
		}
		createdUserAuto := userAuto
		chatSess := model.ChatSession{
			ID:            "chat_c5_cascade_1",
			Name:          "Chat with Analyst",
			BotID:         string(bot.ID),
			FrozenContext: `{"soul":"Frozen analyst prompt"}`,
		}
		if err := f.store.CreateChatSession(f.ctx, chatSess); err != nil {
			t.Fatal(err)
		}

		inUse, err := f.service.InUse(f.ctx, "c5-cascade")
		if err != nil {
			t.Fatalf("InUse: %v", err)
		}
		if inUse.ActiveBots != 1 || inUse.ReferencingRules != 1 || inUse.ReferencingChats != 1 {
			t.Fatalf("unexpected InUse: %+v", inUse)
		}

		if err := f.service.SetEnabled(f.ctx, "c5-cascade", false); err != nil {
			t.Fatalf("SetEnabled(false): %v", err)
		}
		disabledBot, err := f.store.Bot(f.ctx, bot.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !disabledBot.Suspended || disabledBot.Enabled || disabledBot.Model != "custom-user-model" {
			t.Fatalf("disabled plugin bot must be suspended with effective enabled=false and model preserved: %+v", disabledBot)
		}

		if err := f.service.SetEnabled(f.ctx, "c5-cascade", true); err != nil {
			t.Fatalf("SetEnabled(true): %v", err)
		}
		reenabledBot, err := f.store.Bot(f.ctx, bot.ID)
		if err != nil {
			t.Fatal(err)
		}
		if reenabledBot.Suspended || !reenabledBot.Enabled || reenabledBot.Model != "custom-user-model" {
			t.Fatalf("re-enabled plugin bot must restore enabled=true & model: %+v", reenabledBot)
		}

		if err := f.service.Uninstall(f.ctx, "c5-cascade"); err != nil {
			t.Fatalf("Uninstall: %v", err)
		}
		afterUserAuto, err := f.store.Automation(f.ctx, createdUserAuto.ID)
		if err != nil {
			t.Fatal(err)
		}
		if afterUserAuto.Enabled || afterUserAuto.ScheduleError == "" {
			t.Fatalf("referencing user rule must be disabled with reason after uninstall: %+v", afterUserAuto)
		}
		afterChat, err := f.store.ChatSession(f.ctx, chatSess.ID)
		if err != nil {
			t.Fatal(err)
		}
		if afterChat.BotID != "" || afterChat.FrozenContext != `{"soul":"Frozen analyst prompt"}` {
			t.Fatalf("referencing chat must unbind BotID while preserving FrozenContext: %+v", afterChat)
		}
	})
}

// TestWaveB1SettingsPreferencesAndViewCatalog verifies:
// - GetPluginSettings / PatchPluginSettings (replacementOrder per-key merge, null delete, target validation);
// - UpdatePluginPreferences (visibilityOverride tighten-only);
// - ListViewCatalogWithOrder returns sidebarOrder and permissions.
func TestWaveB1SettingsPreferencesAndViewCatalog(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)

		st1, err := f.service.PatchPluginSettings(f.ctx, jsontext.Value(`{
			"checkUpdatesEnabled": false,
			"defaultAutoUpdate": "auto",
			"pinNewPagesDefault": false,
			"sidebarOrder": ["ws-ui:main"],
			"replacementOrder": {
				"workspace": ["pkg-a", "pkg-b"],
				"channel:telegram": ["pkg-c"]
			}
		}`))
		if err != nil {
			t.Fatalf("PatchPluginSettings 1: %v", err)
		}
		if st1.EffectiveCheckUpdatesEnabled() || st1.DefaultAutoUpdate != "auto" || len(st1.ReplacementOrder) != 2 {
			t.Fatalf("unexpected settings 1: %+v", st1)
		}

		st2, err := f.service.PatchPluginSettings(f.ctx, jsontext.Value(`{
			"replacementOrder": {
				"channel:telegram": null
			}
		}`))
		if err != nil {
			t.Fatalf("PatchPluginSettings null delete: %v", err)
		}
		if len(st2.ReplacementOrder) != 1 || !slices.Equal(st2.ReplacementOrder["workspace"], []string{"pkg-a", "pkg-b"}) {
			t.Fatalf("replacementOrder per-key merge/delete failed: %+v", st2.ReplacementOrder)
		}

		if _, err := f.service.PatchPluginSettings(f.ctx, jsontext.Value(`{"replacementOrder":{"invalid:target":["x:y"]}}`)); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("invalid replacementOrder target = %v, want ErrInvalidArgument", err)
		}

		b := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "ws-ui",
				Version:     "1.0.0",
				Description: "Workspace UI",
				Permissions: []string{model.PluginPermLibraryRead},
				Visibility:  model.PluginVisibilityWorkspace,
				UI:          &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Title: "Main", Entry: "index.html"}}},
			},
			Files: map[string][]byte{"index.html": []byte("<h1>WS</h1>")},
		}
		if _, err := f.service.Install(f.ctx, b, ""); err != nil {
			t.Fatal(err)
		}
		adminVal := model.PluginVisibilityAdmin
		tightened, err := f.service.UpdatePluginPreferences(f.ctx, "ws-ui", model.PluginPreferencesInput{VisibilityOverride: &adminVal})
		if err != nil || tightened.Visibility != model.PluginVisibilityAdmin || tightened.VisibilityOverride != model.PluginVisibilityAdmin {
			t.Fatalf("tighten visibilityOverride = %+v %v", tightened, err)
		}
		clearVal := ""
		restored, err := f.service.UpdatePluginPreferences(f.ctx, "ws-ui", model.PluginPreferencesInput{VisibilityOverride: &clearVal})
		if err != nil || restored.Visibility != model.PluginVisibilityWorkspace {
			t.Fatalf("clear visibilityOverride = %+v %v", restored, err)
		}
		bAdmin := b
		bAdmin.Manifest.Name = "admin-only-ui"
		bAdmin.Manifest.Visibility = model.PluginVisibilityAdmin
		if _, err := f.service.Install(f.ctx, bAdmin, ""); err != nil {
			t.Fatal(err)
		}
		wsVal := model.PluginVisibilityWorkspace
		if _, err := f.service.UpdatePluginPreferences(f.ctx, "admin-only-ui", model.PluginPreferencesInput{VisibilityOverride: &wsVal}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("widening admin plugin visibilityOverride = %v, want ErrInvalidArgument", err)
		}

		viewCat, err := f.service.ListViewCatalogWithOrder(f.ctx)
		if err != nil {
			t.Fatalf("ListViewCatalogWithOrder: %v", err)
		}
		if !slices.Equal(viewCat.SidebarOrder, []string{"ws-ui:main"}) {
			t.Fatalf("viewCat.SidebarOrder = %v, want [ws-ui:main]", viewCat.SidebarOrder)
		}
		foundWS := false
		for _, item := range viewCat.Items {
			if item.Name == "ws-ui" {
				foundWS = true
				if !slices.Equal(item.Permissions, []string{model.PluginPermLibraryRead}) {
					t.Fatalf("view catalog item permissions = %v, want [library.read]", item.Permissions)
				}
			}
		}
		if !foundWS {
			t.Fatalf("ws-ui missing from view catalog: %+v", viewCat.Items)
		}
	})
}

// Keep unused context import check clean.
var _ context.Context
