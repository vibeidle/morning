package plugin

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

const specWeeklyFollowupManifestJSON = `{
  "name": "weekly-followup",
  "version": "0.1.0-local",
  "engines": { "morning": ">=0.9.0" },
  "permissions": ["library.read", "library.write", "channels.read"],
  "visibility": "workspace",
  "title": "每周跟进统计台",
  "description": "汇总项目表与工作群每周跟进完成率",
  "ui": {
    "pages": [
      { "id": "main", "title": "每周跟进统计台", "icon": "bar-chart-3", "entry": "src/index.html" }
    ],
    "panels": [],
    "actions": []
  },
  "templates": ["tables/weekly_summary.data"],
  "automation": {
    "rules": [
      {
        "key": "nightly_rollup",
        "name": "每日汇总跟进率",
        "trigger": "cron",
        "cron": "0 23 * * *",
        "permissionMode": "standard",
        "action": {
          "kind": "tool",
          "tool": "rollup",
          "input": {
            "targetTable": { "$template": "tables/weekly_summary.data" },
            "projects": { "$config": "projectsTable" }
          }
        }
      }
    ]
  },
  "tools": {
    "rollup": {
      "script": "src/rollup.ts",
      "description": "按项目表与群消息写入周汇总行",
      "readOnly": false,
      "parameters": { "targetTable": "table" },
      "inputSchema": {
        "type": "object",
        "required": ["targetTable", "projects"],
        "properties": {
          "projects": { "type": "object" }
        }
      },
      "outputSchema": {
        "type": "object",
        "properties": { "written": { "type": "integer" } }
      }
    }
  },
  "configSchema": {
    "type": "object",
    "required": ["projectsTable"],
    "properties": {
      "projectsTable": {
        "type": "object",
        "title": "关联项目表",
        "format": "morning-table",
        "x-morning-access": "read",
        "x-morning-public": true,
        "x-morning-fields": [
          { "alias": "status", "title": "状态列", "kind": "select", "required": true },
          { "alias": "owner", "title": "负责人列", "kind": "identity", "required": false }
        ]
      },
      "workChannels": {
        "type": "array",
        "title": "统计的Discord群/渠道",
        "items": { "type": "string", "format": "morning-channel" },
        "x-morning-access": "read",
        "x-morning-public": true
      },
      "weeklyGoal": {
        "type": "number",
        "title": "周目标单数",
        "default": 20,
        "x-morning-public": true
      },
      "webhookSecret": {
        "type": "string",
        "title": "外部密钥",
        "writeOnly": true
      }
    }
  },
  "config": { "weeklyGoal": 20 }
}`

func writeWeeklyFollowupFixtureDir(t *testing.T, dir, pkgName string) {
	t.Helper()
	manifest := strings.Replace(specWeeklyFollowupManifestJSON, `"name": "weekly-followup"`, `"name": "`+pkgName+`"`, 1)
	files := map[string]string{
		"plugin.json":                manifest,
		"src/index.html":             `<!doctype html><html><body><h1>Weekly</h1></body></html>`,
		"src/rollup.ts":              `export default (input: { targetTable: unknown; projects: unknown }) => ({ written: 1 });`,
		"tables/weekly_summary.data": `{"name":"Weekly Summary","fields":[{"name":"title","kind":"text","primary":true},{"name":"detail","kind":"text"}]}`,
	}
	for rel, content := range files {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPhase3CSpecWeeklyFollowupValidateInstallAndUninstall(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		f.service.SetAutoApprove(true)

		dir := t.TempDir()
		writeWeeklyFollowupFixtureDir(t, dir, "weekly-followup")

		bundle, err := ReadDirectory(dir)
		if err != nil {
			t.Fatalf("ReadDirectory SPEC §1.1 weekly-followup failed: %v", err)
		}
		if err := Validate(bundle); err != nil {
			t.Fatalf("Validate SPEC §1.1 weekly-followup failed: %v", err)
		}
		if _, err := f.service.Install(f.ctx, bundle, ""); err != nil {
			t.Fatalf("Install SPEC §1.1 weekly-followup failed: %v", err)
		}

		autos, err := f.store.AutomationsByOwnerPlugin(f.ctx, "weekly-followup")
		if err != nil {
			t.Fatalf("AutomationsByOwnerPlugin: %v", err)
		}
		if len(autos) != 1 {
			t.Fatalf("got %d automations, want 1", len(autos))
		}
		auto := autos[0]
		if auto.OwnerPlugin != "weekly-followup" {
			t.Fatalf("OwnerPlugin = %q, want weekly-followup", auto.OwnerPlugin)
		}
		if auto.DedupKey != "plugin:weekly-followup:nightly_rollup" {
			t.Fatalf("DedupKey = %q, want plugin:weekly-followup:nightly_rollup", auto.DedupKey)
		}
		if auto.Subject != auth.LocalAdmin {
			t.Fatalf("Subject = %q, want %q", auto.Subject, auth.LocalAdmin)
		}
		if auto.Trigger != "cron" || auto.Cron != "0 23 * * *" || auto.PermissionMode != model.ChatPermissionStandard || !auto.Enabled {
			t.Fatalf("unexpected synced automation fields: %+v", auto)
		}
		if auto.NextRunAt.IsZero() {
			t.Fatal("expected non-zero NextRunAt for enabled cron automation")
		}
		spec, err := auto.TemplateSpecJSON.Decode[model.AutomationTemplateSpec]()
		if err != nil {
			t.Fatalf("decode TemplateSpecJSON: %v", err)
		}
		if spec.Package != "weekly-followup" || spec.Key != "nightly_rollup" || spec.Action.Tool != "rollup" {
			t.Fatalf("unexpected template spec: %+v", spec)
		}
		if !strings.Contains(string(spec.Action.Input), `"$template"`) || !strings.Contains(string(spec.Action.Input), `"$config"`) {
			t.Fatalf("TemplateSpecJSON lost symbolic refs: %s", string(spec.Action.Input))
		}
		act, err := auto.Action.Decode[model.BoundAutomationAction]()
		if err != nil {
			t.Fatalf("decode concrete Action: %v", err)
		}
		if act.Kind != "tool" || act.Tool != "weekly-followup.rollup" {
			t.Fatalf("concrete Action = %+v, want weekly-followup.rollup", act)
		}

		if err := f.service.Uninstall(f.ctx, "weekly-followup"); err != nil {
			t.Fatalf("Uninstall: %v", err)
		}
		remaining, err := f.store.AutomationsByOwnerPlugin(f.ctx, "weekly-followup")
		if err != nil {
			t.Fatalf("AutomationsByOwnerPlugin after uninstall: %v", err)
		}
		if len(remaining) != 0 {
			t.Fatalf("expected 0 remaining automations after uninstall, got %d", len(remaining))
		}
		if _, err := f.store.Automation(f.ctx, auto.ID); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("Automation after uninstall = %v, want ErrNotFound", err)
		}
	})
}

func TestPhase3CManifestAutomationValidationRules(t *testing.T) {
	t.Parallel()
	baseBundle := func() model.PluginBundle {
		dir := t.TempDir()
		writeWeeklyFollowupFixtureDir(t, dir, "weekly-followup")
		b, err := ReadDirectory(dir)
		if err != nil {
			t.Fatalf("ReadDirectory: %v", err)
		}
		return b
	}

	t.Run("reject cross-package function name", func(t *testing.T) {
		b := baseBundle()
		b.Manifest.Automation.Rules[0].Action.Tool = "other.fn"
		if err := Validate(b); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("Validate(other.fn) = %v, want ErrInvalidArgument", err)
		}
	})

	t.Run("reject self-prefixed dotted function name", func(t *testing.T) {
		b := baseBundle()
		b.Manifest.Automation.Rules[0].Action.Tool = "weekly-followup.rollup"
		if err := Validate(b); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("Validate(weekly-followup.rollup) = %v, want ErrInvalidArgument", err)
		}
	})

	t.Run("reject undeclared local function name", func(t *testing.T) {
		b := baseBundle()
		b.Manifest.Automation.Rules[0].Action.Tool = "missing"
		if err := Validate(b); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("Validate(missing) = %v, want ErrInvalidArgument", err)
		}
	})

	t.Run("reject agent rule without llm permission", func(t *testing.T) {
		b := baseBundle()
		b.Manifest.Permissions = nil
		b.Manifest.Tools = nil
		b.Manifest.Automation = &model.PluginAutomationBundle{Rules: []model.PluginAutomationRule{{
			Key:     "ping",
			Name:    "Ping",
			Trigger: "cron",
			Cron:    "0 9 * * *",
			Action:  model.PluginAutomationAction{Kind: "agent", Prompt: "Check status"},
		}}}
		if err := Validate(b); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("Validate(agent rule without llm permission) = %v, want ErrInvalidArgument", err)
		}
	})

	t.Run("reject duplicate automation keys", func(t *testing.T) {
		b := baseBundle()
		b.Manifest.Automation.Rules = append(b.Manifest.Automation.Rules, b.Manifest.Automation.Rules[0])
		if err := Validate(b); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("Validate(duplicate key) = %v, want ErrInvalidArgument", err)
		}
	})

	t.Run("reject undeclared template ref", func(t *testing.T) {
		b := baseBundle()
		b.Manifest.Automation.Rules[0].Action.Input = jsontext.Value(`{"targetTable":{"$template":"tables/nope.data"}}`)
		if err := Validate(b); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("Validate(undeclared $template) = %v, want ErrInvalidArgument", err)
		}
	})

	t.Run("reject writeOnly config ref", func(t *testing.T) {
		b := baseBundle()
		b.Manifest.Automation.Rules[0].Action.Input = jsontext.Value(`{"targetTable":{"$template":"tables/weekly_summary.data"},"projects":{"$config":"webhookSecret"}}`)
		if err := Validate(b); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("Validate(writeOnly $config) = %v, want ErrInvalidArgument", err)
		}
	})

	t.Run("forked package targets forked function", func(t *testing.T) {
		dir := t.TempDir()
		writeWeeklyFollowupFixtureDir(t, dir, "weekly-followup-fork")
		b, err := ReadDirectory(dir)
		if err != nil {
			t.Fatalf("ReadDirectory fork: %v", err)
		}
		if b.Manifest.Automation.Rules[0].Action.Tool != "rollup" {
			t.Fatalf("short name = %q, want rollup", b.Manifest.Automation.Rules[0].Action.Tool)
		}
		bound := buildBoundActionFromManifest(b.Manifest.Name, b.Manifest.Automation.Rules[0].Key, b.Manifest.Automation.Rules[0].Action)
		if bound.Tool != "weekly-followup-fork.rollup" {
			t.Fatalf("fork bound tool = %q, want weekly-followup-fork.rollup", bound.Tool)
		}
	})
}

func TestPhase3CSyncPreservesUserSwitchAndSchedulePhaseAcrossFiveUpdates(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		f.service.SetAutoApprove(true)

		makeBundle := func(version, titleSuffix string, includeSecond bool, intervalSec int64) model.PluginBundle {
			autos := []model.PluginAutomationRule{
				{
					Key:             "poll_every_hour",
					Name:            "Hourly Poll " + titleSuffix,
					Trigger:         "interval",
					IntervalSeconds: intervalSec,
					PermissionMode:  model.ChatPermissionStandard,
					Action:          model.PluginAutomationAction{Kind: "tool", Tool: "run", Input: jsontext.Value(`{}`)},
				},
			}
			if includeSecond {
				autos = append(autos, model.PluginAutomationRule{
					Key:            "nightly_digest",
					Name:           "Nightly Digest " + titleSuffix,
					Trigger:        "cron",
					Cron:           "0 23 * * *",
					PermissionMode: model.ChatPermissionReadOnly,
					Action:         model.PluginAutomationAction{Kind: "tool", Tool: "run", Input: jsontext.Value(`{}`)},
				})
			}
			return model.PluginBundle{
				Manifest: model.PluginManifest{
					Name:        "phase3c-sync",
					Version:     version,
					Description: "Sync test " + titleSuffix,
					Automation:  &model.PluginAutomationBundle{Rules: autos},
					Tools: map[string]model.PluginTool{
						"run": {
							Description:  "Run",
							Script:       "run.js",
							ReadOnly:     true,
							InputSchema:  jsontext.Value(`{"type":"object"}`),
							OutputSchema: jsontext.Value(`{"type":"object"}`),
						},
					},
				},
				Files: map[string][]byte{
					"run.js": []byte(`export default () => ({v:` + `"` + version + `"` + `})`),
				},
			}
		}

		if _, err := f.service.Install(f.ctx, makeBundle("1.0.0", "v0", true, 3600), ""); err != nil {
			t.Fatalf("initial install: %v", err)
		}
		hourlyBefore, err := f.store.AutomationByDedupKey(f.ctx, model.PluginAutomationDedupKey("phase3c-sync", "poll_every_hour"))
		if err != nil {
			t.Fatalf("lookup hourly: %v", err)
		}
		nightlyBefore, err := f.store.AutomationByDedupKey(f.ctx, model.PluginAutomationDedupKey("phase3c-sync", "nightly_digest"))
		if err != nil {
			t.Fatalf("lookup nightly: %v", err)
		}
		initialNextRun := hourlyBefore.NextRunAt
		if initialNextRun.IsZero() {
			t.Fatal("initial hourly NextRunAt is zero")
		}

		if err := f.store.UpdateAutomation(f.ctx, nightlyBefore.ID, map[string]any{"enabled": false, "next_run_at": time.Time{}}); err != nil {
			t.Fatalf("disable nightly: %v", err)
		}

		for i := 1; i <= 5; i++ {
			time.Sleep(15 * time.Millisecond)
			ver := "1.0." + string(rune('0'+i))
			if _, err := f.service.Install(f.ctx, makeBundle(ver, ver, true, 3600), ""); err != nil {
				t.Fatalf("reinstall %d: %v", i, err)
			}
		}

		hourlyAfter, err := f.store.AutomationByDedupKey(f.ctx, model.PluginAutomationDedupKey("phase3c-sync", "poll_every_hour"))
		if err != nil {
			t.Fatalf("lookup hourly after 5 updates: %v", err)
		}
		nightlyAfter, err := f.store.AutomationByDedupKey(f.ctx, model.PluginAutomationDedupKey("phase3c-sync", "nightly_digest"))
		if err != nil {
			t.Fatalf("lookup nightly after 5 updates: %v", err)
		}
		if nightlyAfter.Enabled {
			t.Fatal("user-disabled automation was re-enabled after 5 package updates")
		}
		if !hourlyAfter.NextRunAt.Equal(initialNextRun) {
			t.Fatalf("non-schedule updates shifted interval next_run_at: got %v, want %v", hourlyAfter.NextRunAt, initialNextRun)
		}
		if hourlyAfter.Name != "Hourly Poll 1.0.5" || nightlyAfter.Name != "Nightly Digest 1.0.5" {
			t.Fatalf("non-schedule name diff did not sync: hourly=%q nightly=%q", hourlyAfter.Name, nightlyAfter.Name)
		}

		if _, err := f.service.Install(f.ctx, makeBundle("2.0.0", "v2", false, 1800), ""); err != nil {
			t.Fatalf("schedule-change + remove-key install: %v", err)
		}
		hourlyResched, err := f.store.AutomationByDedupKey(f.ctx, model.PluginAutomationDedupKey("phase3c-sync", "poll_every_hour"))
		if err != nil {
			t.Fatalf("lookup hourly after schedule change: %v", err)
		}
		if hourlyResched.EverySeconds != 1800 || hourlyResched.NextRunAt.Equal(initialNextRun) {
			t.Fatalf("schedule change did not recalculate next_run_at: every=%d next=%v initial=%v", hourlyResched.EverySeconds, hourlyResched.NextRunAt, initialNextRun)
		}
		if digestRow, err := f.store.AutomationByDedupKey(f.ctx, model.PluginAutomationDedupKey("phase3c-sync", "nightly_digest")); err != nil || !digestRow.Suspended {
			t.Fatalf("removed manifest automation key must be suspended: row=%+v err=%v", digestRow, err)
		}

		caps := ExtractCapabilities(makeBundle("2.0.0", "v2", false, 1800), "", scanBundle(makeBundle("2.0.0", "v2", false, 1800)), nil)
		rawCaps, err := json.Marshal(caps)
		if err != nil || !strings.Contains(string(rawCaps), "poll_every_hour") {
			t.Fatalf("ExtractCapabilities missing automation key: %s (%v)", string(rawCaps), err)
		}
	})
}

func TestPhase3CM4BuiltinAutomationScheduledOnFirstBootAndCleanedOnEmptyUpgrade(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		builtinWithAuto := fstest.MapFS{
			"builtin-auto/plugin.json": &fstest.MapFile{Data: []byte(`{
				"name": "builtin-auto",
				"version": "1.0.0",
				"description": "Built-in with automation",
				"automation": {
					"rules": [{
						"key": "hourly_tick",
						"name": "Builtin Tick",
						"trigger": "cron",
						"cron": "0 * * * *",
						"permissionMode": "read_only",
						"action": {"kind": "tool", "tool": "ping", "input": {}}
					}]
				},
				"tools": {
					"ping": {
						"description": "Ping",
						"script": "ping.js",
						"readOnly": true,
						"inputSchema": {"type": "object"},
						"outputSchema": {"type": "object"}
					}
				}
			}`)},
			"builtin-auto/ping.js": &fstest.MapFile{Data: []byte(`export default () => ({ ok: true })`)},
		}
		f.service.SetBuiltinFS(builtinWithAuto)
		if err := f.service.Initialize(f.ctx); err != nil {
			t.Fatalf("Initialize v1 builtin: %v", err)
		}

		autos, err := f.store.AutomationsByOwnerPlugin(f.ctx, "builtin-auto")
		if err != nil || len(autos) != 1 {
			t.Fatalf("AutomationsByOwnerPlugin v1 = %d (err=%v), want 1", len(autos), err)
		}
		now := sqltype.NormalizeTime(time.Now())
		if err := f.store.UpdateAutomation(f.ctx, autos[0].ID, map[string]any{"next_run_at": sqltype.NormalizeTime(now.Add(-time.Minute))}); err != nil {
			t.Fatalf("set due next_run_at: %v", err)
		}
		due, err := f.store.ScheduledAutomations(f.ctx, now)
		if err != nil {
			t.Fatalf("ScheduledAutomations first boot: %v", err)
		}
		if len(due) != 1 || due[0].ID != autos[0].ID {
			t.Fatalf("ScheduledAutomations first boot = %+v, want 1 row (%s)", due, autos[0].ID)
		}

		if err := f.service.SetEnabled(f.ctx, "builtin-auto", false); err != nil {
			t.Fatalf("disable builtin: %v", err)
		}
		if err := f.service.SetEnabled(f.ctx, "builtin-auto", true); err != nil {
			t.Fatalf("re-enable builtin: %v", err)
		}

		builtinWithoutAuto := fstest.MapFS{
			"builtin-auto/plugin.json": &fstest.MapFile{Data: []byte(`{
				"name": "builtin-auto",
				"version": "2.0.0",
				"description": "Built-in without automation",
				"tools": {
					"ping": {
						"description": "Ping",
						"script": "ping.js",
						"readOnly": true,
						"inputSchema": {"type": "object"},
						"outputSchema": {"type": "object"}
					}
				}
			}`)},
			"builtin-auto/ping.js": &fstest.MapFile{Data: []byte(`export default () => ({ ok: true })`)},
		}
		f.service.SetBuiltinFS(builtinWithoutAuto)
		if err := f.service.Initialize(f.ctx); err != nil {
			t.Fatalf("Initialize v2 builtin: %v", err)
		}

		afterUpgrade, err := f.store.AutomationsByOwnerPlugin(f.ctx, "builtin-auto")
		if err != nil || len(afterUpgrade) != 1 || !afterUpgrade[0].Suspended {
			t.Fatalf("AutomationsByOwnerPlugin after empty upgrade must be suspended: %+v (err=%v)", afterUpgrade, err)
		}
		dueAfter, err := f.store.ScheduledAutomations(f.ctx, time.Time{})
		if err != nil {
			t.Fatalf("ScheduledAutomations after empty upgrade: %v", err)
		}
		for _, row := range dueAfter {
			if row.OwnerPlugin == "builtin-auto" {
				t.Fatalf("stale builtin automation still scheduled after empty upgrade: %+v", row)
			}
		}
	})
}

func TestResolvePluginAutomationReadOnlySkipsDevReloadWrites(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		f.service.SetAutoApprove(true)

		dir := t.TempDir()
		writeWeeklyFollowupFixtureDir(t, dir, "weekly-ro-dev")
		bundle, err := ReadDirectory(dir)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.service.Install(f.ctx, bundle, dir); err != nil {
			t.Fatal(err)
		}

		pkgBefore, err := f.store.PluginPackage(f.ctx, "weekly-ro-dev")
		if err != nil {
			t.Fatal(err)
		}
		autosBefore, err := f.store.AutomationsByOwnerPlugin(f.ctx, "weekly-ro-dev")
		if err != nil || len(autosBefore) != 1 {
			t.Fatalf("AutomationsByOwnerPlugin = %d, %v", len(autosBefore), err)
		}
		autoBefore := autosBefore[0]
		spec, err := autoBefore.TemplateSpecJSON.Decode[model.AutomationTemplateSpec]()
		if err != nil {
			t.Fatal(err)
		}

		modifiedManifest := strings.Replace(specWeeklyFollowupManifestJSON, `"name": "weekly-followup"`, `"name": "weekly-ro-dev"`, 1)
		modifiedManifest = strings.Replace(modifiedManifest, `"name": "每日汇总跟进率"`, `"name": "改名后的规则"`, 1)
		if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(modifiedManifest), 0o644); err != nil {
			t.Fatal(err)
		}

		// Count any DB writes during ResolvePluginAutomationReadOnly (must be 0).
		var writes int
		cbName := "test:count_writes_ro_plugin_eval"
		countWrite := func(_ *gorm.DB) { writes++ }
		_ = h.Write().Callback().Create().Before("gorm:create").Register(cbName, countWrite)
		_ = h.Write().Callback().Update().Before("gorm:update").Register(cbName, countWrite)
		_ = h.Write().Callback().Delete().Before("gorm:delete").Register(cbName, countWrite)
		t.Cleanup(func() {
			_ = h.Write().Callback().Create().Remove(cbName)
			_ = h.Write().Callback().Update().Remove(cbName)
			_ = h.Write().Callback().Delete().Remove(cbName)
		})

		_, _ = f.service.ResolvePluginAutomationReadOnly(f.ctx, "weekly-ro-dev", autoBefore.ID, spec)

		if writes != 0 {
			t.Fatalf("ResolvePluginAutomationReadOnly performed %d DB write(s), want 0", writes)
		}
		pkgAfter, err := f.store.PluginPackage(f.ctx, "weekly-ro-dev")
		if err != nil {
			t.Fatal(err)
		}
		if pkgAfter.Digest != pkgBefore.Digest {
			t.Fatalf("plugin digest mutated during read-only eval: %q -> %q", pkgBefore.Digest, pkgAfter.Digest)
		}
		autoAfter, err := f.store.Automation(f.ctx, autoBefore.ID)
		if err != nil {
			t.Fatal(err)
		}
		if autoAfter.Name != autoBefore.Name {
			t.Fatalf("automation name mutated during read-only eval: %q -> %q", autoBefore.Name, autoAfter.Name)
		}
	})
}

func TestPluginAutomationMaxStepsBoundsAndManifestV1Locked(t *testing.T) {
	t.Parallel()
	perms := model.NewPluginPermissionSet([]string{model.PluginPermLLM})
	ruleWith := func(steps int64) model.PluginAutomationRule {
		return model.PluginAutomationRule{
			Key: "agent_rule",
			Action: model.PluginAutomationAction{
				Kind:     "agent",
				Prompt:   "Analyze session",
				MaxSteps: steps,
			},
		}
	}
	if err := validateAutomationRuleAction(model.PluginManifest{}, ruleWith(200), perms, nil, nil, nil); err != nil {
		t.Fatalf("internal validateAutomationRuleAction maxSteps=200 failed: %v", err)
	}
	if err := validateAutomationRuleAction(model.PluginManifest{}, ruleWith(257), perms, nil, nil, nil); err == nil {
		t.Fatal("internal validateAutomationRuleAction maxSteps=257 unexpectedly succeeded")
	}

	manifest64 := []byte(`{"name":"agent-steps-v1","version":"0.1.0","engines":{"morning":">=0.9.0"},"permissions":["llm"],"visibility":"workspace","title":"Agent Steps","description":"Verify v1 maxSteps contract","automation":{"rules":[{"key":"r1","name":"R1","trigger":"manual","action":{"kind":"agent","prompt":"hi","maxSteps":64}}]}}`)
	if err := validateManifestShape(manifest64); err != nil {
		t.Fatalf("manifest v1 maxSteps=64 should pass: %v", err)
	}
	manifest65 := []byte(`{"name":"agent-steps-v1","version":"0.1.0","engines":{"morning":">=0.9.0"},"permissions":["llm"],"visibility":"workspace","title":"Agent Steps","description":"Verify v1 maxSteps contract","automation":{"rules":[{"key":"r1","name":"R1","trigger":"manual","action":{"kind":"agent","prompt":"hi","maxSteps":65}}]}}`)
	if err := validateManifestShape(manifest65); err == nil {
		t.Fatal("manifest v1 maxSteps=65 must remain rejected to preserve v1 contract")
	}
}
