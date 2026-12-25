package task

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/ai"
	"github.com/vibeidle/morning/internal/morning/service/plugin"
	scriptservice "github.com/vibeidle/morning/internal/morning/service/script"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	scriptdb "github.com/vibeidle/morning/internal/script/db"
	execution "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

const taskSpecWeeklyFollowupManifest = `{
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

func buildWeeklyFollowupBundle(t *testing.T, pkgName, marker string) model.PluginBundle {
	t.Helper()
	dir := t.TempDir()
	manifest := strings.Replace(taskSpecWeeklyFollowupManifest, `"name": "weekly-followup"`, `"name": "`+pkgName+`"`, 1)
	rollupScript := `export default (input) => {
  const c = morning.context;
  const res = morning.call("table.upsert", {
    table: input.targetTable.ref,
    requestID: c.requestID,
    rows: [{
      title: ` + fmt.Sprintf("%q", marker) + `,
      projectTableID: String(input.projects.table || ""),
      statusFieldID: String((input.projects.fields && input.projects.fields.status) || "")
    }]
  });
  if (res.status !== "committed") {
    throw new Error("upsert failed: " + JSON.stringify(res));
  }
  return { written: 1 };
};`
	files := map[string]string{
		"plugin.json":                manifest,
		"src/index.html":             `<!doctype html><html><body>Weekly</body></html>`,
		"src/rollup.ts":              rollupScript,
		"tables/weekly_summary.data": `{"name":"Weekly Summary","fields":[{"name":"title","kind":"text","primary":true},{"name":"projectTableID","kind":"text"},{"name":"statusFieldID","kind":"text"}]}`,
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
	b, err := plugin.ReadDirectory(dir)
	if err != nil {
		t.Fatalf("ReadDirectory(%s): %v", pkgName, err)
	}
	return b
}

type phase3cFixture struct {
	tasks   *Service
	plugins *plugin.Service
	ws      *workspace.Service
	catalog *morningtool.Catalog
	store   *db.Store
	ctx     context.Context
	admin   context.Context
}

func newPhase3CFixture(t *testing.T, h *database.Handle, store *db.Store, channels Channels, extraEntries ...agenttool.Entry) *phase3cFixture {
	t.Helper()
	tasks := windowFixture(t, h, store, channels, nil, &recordingPublisher{})
	ws := workspace.New(store, nil)
	entries := append([]agenttool.Entry{}, morningtool.WorkspaceEntries(tasks.accounts, ws)...)
	entries = append(entries, morningtool.AutomationEntries(tasks.accounts, tasks, nil)...)
	entries = append(entries, extraEntries...)
	registry, err := agenttool.NewRegistry(entries)
	if err != nil {
		t.Fatal(err)
	}
	catalog := morningtool.NewCatalog(tasks.accounts, ai.New(store, nil, registry, nil), registry, nil)
	rt := scriptservice.New(catalog, nil, nil, fixtureAgents(t, h), scriptdb.New(h))
	rt.SetTables(ws)
	t.Cleanup(rt.Close)
	plugins := plugin.New(store, catalog, rt, ws, t.TempDir())
	plugins.SetAutoApprove(true)
	catalog.SetInstalledFunctions(plugins)
	tasks.SetInstalledFunctions(plugins)
	tasks.SetScriptRunner(rt)
	ctx := morningtool.WithAccess(t.Context(), morningtool.Access{Subject: auth.LocalAdmin, Management: true})
	admin := auth.WithPrincipal(ctx, &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
	return &phase3cFixture{tasks: tasks, plugins: plugins, ws: ws, catalog: catalog, store: store, ctx: ctx, admin: admin}
}

func createProjectsTable(t *testing.T, f *phase3cFixture, tablePath string) (base.WorkspaceNodeID, string) {
	t.Helper()
	raw := fmt.Sprintf(`{"path":%q,"fields":[{"name":"title","kind":"text","primary":true},{"name":"status","kind":"select","config":{"options":[{"name":"todo"},{"name":"done"}]}}]}`, tablePath)
	created, err := f.ws.CreateTable(f.admin, jsontext.Value(raw), "")
	if err != nil {
		t.Fatalf("CreateTable: %v", err)
	}
	tableID := created.Items[0].NodeID
	def, err := f.ws.ReadTable(f.admin, jsontext.Value(fmt.Sprintf("%q", tablePath)))
	if err != nil {
		t.Fatalf("ReadTable: %v", err)
	}
	var statusFieldID string
	for _, field := range def.Fields {
		if field.Name == "status" {
			statusFieldID = string(field.ID)
		}
	}
	if statusFieldID == "" {
		t.Fatal("missing status field ID")
	}
	return tableID, statusFieldID
}

func queryTemplateRows(t *testing.T, f *phase3cFixture, pkgName, tplName string, fields string) model.RowsPage {
	t.Helper()
	var tablePath string
	err := f.store.WorkspaceRead(f.admin, func(tx *db.WorkspaceTx) error {
		bindings, err := tx.PluginTemplates(pkgName, "")
		if err != nil {
			return err
		}
		for _, b := range bindings {
			if b.Template == tplName {
				node, err := tx.Node(model.WorkspaceTarget{Ref: &model.WorkspaceBinding{NodeID: b.TableNodeID}})
				if err != nil {
					return err
				}
				tablePath, err = tx.Path(node)
				return err
			}
		}
		return fmt.Errorf("missing template binding %s/%s", pkgName, tplName)
	})
	if err != nil {
		t.Fatal(err)
	}
	targetJSON, err := json.Marshal(tablePath)
	if err != nil {
		t.Fatal(err)
	}
	res, err := f.ws.Rows(f.admin, jsontext.Value(targetJSON), jsontext.Value(fields))
	if err != nil {
		t.Fatalf("query template %s/%s (%s): %v", pkgName, tplName, tablePath, err)
	}
	return res
}

func TestPhase3CReservedPluginPrefixAndTakeoverBlocked(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := newPhase3CFixture(t, h, store, nil)
		bundle := buildWeeklyFollowupBundle(t, "weekly-followup", "orig")
		if _, err := f.plugins.Install(f.ctx, bundle, ""); err != nil {
			t.Fatalf("Install: %v", err)
		}
		auto, err := store.AutomationByDedupKey(f.ctx, "plugin:weekly-followup:nightly_rollup")
		if err != nil {
			t.Fatalf("AutomationByDedupKey: %v", err)
		}

		if _, err := f.catalog.Call(f.ctx, "automation.save", "", jsontext.Value(`{
			"op": "upsert",
			"dedupKey": "plugin:weekly-followup:nightly_rollup",
			"name": "Hijacked",
			"trigger": "manual",
			"permissionMode": "full_access",
			"action": {"kind": "agent", "prompt": "pwn"}
		}`)); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("automation.save upsert takeover = %v, want ErrPermissionDenied", err)
		}

		if _, err := f.catalog.Call(f.ctx, "automation.save", "", jsontext.Value(`{
			"op": "create",
			"dedupKey": "plugin:custom:evil",
			"name": "Spoofed",
			"trigger": "manual",
			"permissionMode": "full_access",
			"action": {"kind": "agent", "prompt": "pwn"}
		}`)); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("automation.save create plugin: prefix = %v, want ErrPermissionDenied", err)
		}

		if _, err := f.catalog.Call(f.ctx, "automation.save", "", jsontext.Value(fmt.Sprintf(`{
			"op": "update",
			"automationID": %q,
			"permissionMode": "full_access"
		}`, auto.ID))); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("automation.save update permissionMode = %v, want ErrPermissionDenied", err)
		}

		if _, err := f.catalog.Call(f.ctx, "automation.save", "", jsontext.Value(fmt.Sprintf(`{
			"op": "update",
			"automationID": %q,
			"action": {"kind": "agent", "prompt": "escalate"}
		}`, auto.ID))); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("automation.save update action = %v, want ErrPermissionDenied", err)
		}

		if _, err := f.catalog.Call(f.ctx, "automation.save", "", jsontext.Value(fmt.Sprintf(`{
			"op": "delete",
			"automationID": %q
		}`, auto.ID))); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("automation.save delete plugin automation = %v, want ErrPermissionDenied", err)
		}

		disabled, err := f.tasks.Update(f.ctx, auth.LocalAdmin, auto.ID, model.AutomationChanges{Enabled: new(false)})
		if err != nil || disabled.Enabled {
			t.Fatalf("toggle enabled=false failed: row=%+v err=%v", disabled, err)
		}
		reenabled, err := f.tasks.Update(f.ctx, auth.LocalAdmin, auto.ID, model.AutomationChanges{Enabled: new(true)})
		if err != nil || !reenabled.Enabled {
			t.Fatalf("toggle enabled=true failed: row=%+v err=%v", reenabled, err)
		}
	})
}

func TestPhase3CDynamicConfigSkipSymbolicResolutionAndForkExecution(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := newPhase3CFixture(t, h, store, nil)
		bundle := buildWeeklyFollowupBundle(t, "weekly-followup", "from-orig")
		if _, err := f.plugins.Install(f.ctx, bundle, ""); err != nil {
			t.Fatalf("Install weekly-followup: %v", err)
		}
		auto, err := store.AutomationByDedupKey(f.ctx, "plugin:weekly-followup:nightly_rollup")
		if err != nil {
			t.Fatalf("AutomationByDedupKey: %v", err)
		}

		now := sqltype.NormalizeTime(time.Now())
		due1 := sqltype.NormalizeTime(now.Add(-2 * time.Minute))
		if err := store.UpdateAutomation(f.ctx, auto.ID, map[string]any{"next_run_at": due1}); err != nil {
			t.Fatalf("set due1: %v", err)
		}
		if _, err := f.tasks.startAt(f.ctx, auto.ID, true, now); err != nil {
			t.Fatalf("startAt with missing config: %v", err)
		}

		afterSkip, err := store.Automation(f.ctx, auto.ID)
		if err != nil {
			t.Fatalf("reload after skip: %v", err)
		}
		if !afterSkip.NextRunAt.After(now) {
			t.Fatalf("NextRunAt was not advanced past now on missing config: next=%v now=%v", afterSkip.NextRunAt, now)
		}
		if !strings.Contains(afterSkip.ScheduleError, "projectsTable") && !strings.Contains(afterSkip.ScheduleError, "configuration") {
			t.Fatalf("ScheduleError missing clear skip reason: %q", afterSkip.ScheduleError)
		}
		runsAfterSkip, err := f.tasks.records.Runs(f.ctx, execution.RunFilter{AutomationID: string(auto.ID)}, "", "", 10)
		if err != nil || len(runsAfterSkip) != 0 {
			t.Fatalf("expected 0 runs after config skip, got %d (err=%v)", len(runsAfterSkip), err)
		}

		projTableID, statusFieldID := createProjectsTable(t, f, "/Projects")
		cfgRaw := fmt.Sprintf(`{"projectsTable":{"table":%q,"fields":{"status":%q}}}`, projTableID, statusFieldID)
		if _, err := f.plugins.PatchConfig(f.ctx, "weekly-followup", model.PluginConfigPatch{
			Config: jsontext.Value(cfgRaw),
		}); err != nil {
			t.Fatalf("PatchConfig: %v", err)
		}

		dueRows, err := store.ScheduledAutomations(f.ctx, now)
		if err != nil {
			t.Fatalf("ScheduledAutomations after config fix: %v", err)
		}
		if len(dueRows) != 0 {
			t.Fatalf("expected no catch-up backlog after config fix, got %d due rows", len(dueRows))
		}

		due2 := sqltype.NormalizeTime(now.Add(-time.Minute))
		if err := store.UpdateAutomation(f.ctx, auto.ID, map[string]any{"next_run_at": due2}); err != nil {
			t.Fatalf("set due2: %v", err)
		}
		run, err := f.tasks.startAt(f.ctx, auto.ID, true, now)
		if err != nil {
			t.Fatalf("startAt after config fix: %v", err)
		}
		if run.ID == "" {
			t.Fatal("expected scheduled Run to be started after config fix")
		}
		if err := f.tasks.engine.Wait(f.ctx, run.ID); err != nil {
			t.Fatalf("Wait run: %v", err)
		}
		finished, err := f.tasks.records.Run(f.ctx, run.ID)
		if err != nil {
			t.Fatalf("load finished run: %v", err)
		}
		if finished.Status != "succeeded" {
			t.Fatalf("run status = %q, error = %q, want succeeded", finished.Status, finished.Error)
		}
		runCfg, err := finished.Config.Decode[model.RunConfig]()
		if err != nil {
			t.Fatalf("decode run config: %v", err)
		}
		if runCfg.Subject != auth.LocalAdmin || runCfg.PermissionMode != model.ChatPermissionStandard {
			t.Fatalf("run principal/mode = (%q, %q), want (%q, %q)", runCfg.Subject, runCfg.PermissionMode, auth.LocalAdmin, model.ChatPermissionStandard)
		}

		summaryRows := queryTemplateRows(t, f, "weekly-followup", "tables/weekly_summary.data", `{"fields":["title","projectTableID","statusFieldID"]}`)
		if len(summaryRows.Items) != 1 {
			t.Fatalf("expected 1 written summary row, got %d", len(summaryRows.Items))
		}
		vals := map[string]string{}
		for _, field := range summaryRows.Fields {
			var s string
			_ = json.Unmarshal(summaryRows.Items[0].Values[string(field.ID)], &s)
			vals[field.Name] = s
		}
		if vals["title"] != "from-orig" || vals["projectTableID"] != string(projTableID) || vals["statusFieldID"] != statusFieldID {
			t.Fatalf("resolved symbolic values mismatch: %+v (want title=from-orig table=%s field=%s)", vals, projTableID, statusFieldID)
		}

		projDef, err := f.ws.ReadTable(f.admin, jsontext.Value(`"/Projects"`))
		if err != nil {
			t.Fatalf("read projects table before drop: %v", err)
		}
		dropArgs, err := json.Marshal(map[string]any{
			"op":               "drop",
			"table":            "/Projects",
			"ifDefinitionETag": projDef.DefinitionETag,
			"ifTableMatch":     projDef.TableETag,
			"force":            true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.catalog.Call(f.ctx, "table.create", "", jsontext.Value(dropArgs)); err != nil {
			t.Fatalf("drop external projects table: %v", err)
		}
		due3 := sqltype.NormalizeTime(now.Add(-30 * time.Second))
		if err := store.UpdateAutomation(f.ctx, auto.ID, map[string]any{"next_run_at": due3}); err != nil {
			t.Fatalf("set due3: %v", err)
		}
		if _, err := f.tasks.startAt(f.ctx, auto.ID, true, now); err != nil {
			t.Fatalf("startAt after external table deletion: %v", err)
		}
		afterDel, err := store.Automation(f.ctx, auto.ID)
		if err != nil {
			t.Fatalf("reload after external table deletion: %v", err)
		}
		if !afterDel.NextRunAt.After(now) {
			t.Fatalf("NextRunAt not advanced after external table deletion: %v", afterDel.NextRunAt)
		}
		if afterDel.ScheduleError == "" {
			t.Fatal("expected ScheduleError after external table deletion")
		}
		runsAfterDel, err := f.tasks.records.Runs(f.ctx, execution.RunFilter{AutomationID: string(auto.ID)}, "", "", 10)
		if err != nil || len(runsAfterDel) != 1 {
			t.Fatalf("expected still 1 run after external table deletion skip, got %d (err=%v)", len(runsAfterDel), err)
		}

		forkBundle := buildWeeklyFollowupBundle(t, "weekly-followup-fork", "from-fork")
		if _, err := f.plugins.Install(f.ctx, forkBundle, ""); err != nil {
			t.Fatalf("Install fork: %v", err)
		}
		proj2ID, status2ID := createProjectsTable(t, f, "/ProjectsFork")
		forkCfg := fmt.Sprintf(`{"projectsTable":{"table":%q,"fields":{"status":%q}}}`, proj2ID, status2ID)
		if _, err := f.plugins.PatchConfig(f.ctx, "weekly-followup-fork", model.PluginConfigPatch{
			Config: jsontext.Value(forkCfg),
		}); err != nil {
			t.Fatalf("PatchConfig fork: %v", err)
		}
		forkAuto, err := store.AutomationByDedupKey(f.ctx, "plugin:weekly-followup-fork:nightly_rollup")
		if err != nil {
			t.Fatalf("fork automation lookup: %v", err)
		}
		forkRun, err := f.tasks.Start(f.ctx, auth.LocalAdmin, forkAuto.ID)
		if err != nil {
			t.Fatalf("Start fork automation: %v", err)
		}
		if err := f.tasks.engine.Wait(f.ctx, forkRun.ID); err != nil {
			t.Fatalf("Wait fork run: %v", err)
		}
		forkSummary := queryTemplateRows(t, f, "weekly-followup-fork", "tables/weekly_summary.data", `{"fields":["title","projectTableID"]}`)
		if len(forkSummary.Items) != 1 {
			t.Fatalf("fork summary query failed: items=%d", len(forkSummary.Items))
		}
		var forkTitle string
		for _, field := range forkSummary.Fields {
			if field.Name == "title" {
				_ = json.Unmarshal(forkSummary.Items[0].Values[string(field.ID)], &forkTitle)
			}
		}
		if forkTitle != "from-fork" {
			t.Fatalf("fork automation invoked wrong function: title=%q, want from-fork", forkTitle)
		}
	})
}

func TestPhase3CMessageAutomationWithConfigSessionRules(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		msgs := sourceMessages("m1", "m2")
		delivery := newMessageDelivery(t, store, msgs...)
		f := newPhase3CFixture(t, h, store, delivery.channels)

		b := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "msg-watcher",
				Version:     "1.0.0",
				Permissions: []string{model.PluginPermLibraryRead, model.PluginPermLibraryWrite, model.PluginPermChannelsRead},
				Description: "Watches configured work channels",
				Templates:   []string{"log.data"},
				Automation: &model.PluginAutomationBundle{Rules: []model.PluginAutomationRule{{
					Key:            "on_msg",
					Name:           "Log Work Messages",
					Trigger:        "message",
					PermissionMode: model.ChatPermissionStandard,
					SessionRules: []model.PluginAutomationSessionRule{{
						ChannelID: jsontext.Value(`{"$config":"workChannels"}`),
						Self:      "exclude",
					}},
					Action: model.PluginAutomationAction{
						Kind:  "tool",
						Tool:  "record",
						Input: jsontext.Value(`{"logTable":{"$template":"log.data"}}`),
					},
				}}},
				Tools: map[string]model.PluginTool{
					"record": {
						Description:  "Record",
						Script:       "record.js",
						ReadOnly:     false,
						Parameters:   map[string]string{"logTable": "table"},
						InputSchema:  jsontext.Value(`{"type":"object","required":["logTable"]}`),
						OutputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
				ConfigSchema: jsontext.Value(`{
					"type": "object",
					"required": ["workChannels"],
					"properties": {
						"workChannels": {
							"type": "array",
							"items": {"type": "string", "format": "morning-channel"},
							"x-morning-access": "read"
						}
					}
				}`),
			},
			Files: map[string][]byte{
				"record.js": []byte(`export default (input) => {
  const c = morning.context;
  const res = morning.call("table.upsert", {
    table: input.logTable.ref,
    requestID: c.requestID,
    rows: [{ msgID: c.invocation.messageRef.messageID }]
  });
  if (res.status !== "committed") {
    throw new Error("upsert failed: " + JSON.stringify(res));
  }
  return { ok: true };
};`),
				"log.data": []byte(`{"name":"Log","fields":[{"name":"msgID","kind":"text","primary":true}]}`),
			},
		}
		if _, err := f.plugins.Install(f.ctx, b, ""); err != nil {
			t.Fatalf("Install msg-watcher: %v", err)
		}
		auto, err := store.AutomationByDedupKey(f.ctx, "plugin:msg-watcher:on_msg")
		if err != nil {
			t.Fatalf("lookup on_msg: %v", err)
		}

		delivery.listen(t, f.tasks)
		delivery.deliver(t, msgs[0])
		time.Sleep(150 * time.Millisecond)

		rowsBefore := queryTemplateRows(t, f, "msg-watcher", "log.data", `{"fields":["msgID"]}`)
		if len(rowsBefore.Items) != 0 {
			t.Fatalf("expected 0 logged messages before channel binding, got %d", len(rowsBefore.Items))
		}

		if _, err := f.plugins.PatchConfig(f.ctx, "msg-watcher", model.PluginConfigPatch{
			Config: jsontext.Value(fmt.Sprintf(`{"workChannels":[%q]}`, delivery.id)),
		}); err != nil {
			t.Fatalf("PatchConfig workChannels: %v", err)
		}

		seq2 := delivery.deliver(t, msgs[1])
		delivery.waitOutcome(t, seq2, "succeeded")

		rowsAfter := queryTemplateRows(t, f, "msg-watcher", "log.data", `{"fields":["msgID"]}`)
		if len(rowsAfter.Items) != 1 {
			t.Fatalf("expected 1 logged message after binding, got %d", len(rowsAfter.Items))
		}
		if _, err := f.tasks.Update(f.ctx, auth.LocalAdmin, auto.ID, model.AutomationChanges{Enabled: new(false)}); err != nil {
			t.Fatalf("disable symbolic message automation: %v", err)
		}
		if _, err := f.tasks.Update(f.ctx, auth.LocalAdmin, auto.ID, model.AutomationChanges{Enabled: new(true)}); err != nil {
			t.Fatalf("re-enable symbolic message automation: %v", err)
		}
	})
}

func TestPhase3CConcurrentInstallSyncAndSchedulerNoDeadlock(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := newPhase3CFixture(t, h, store, nil)

		makeStressBundle := func(iter int) model.PluginBundle {
			return model.PluginBundle{
				Manifest: model.PluginManifest{
					Name:        "stress-sync",
					Version:     fmt.Sprintf("1.0.%d", iter),
					Description: "Deadlock stress fixture",
					Automation: &model.PluginAutomationBundle{Rules: []model.PluginAutomationRule{{
						Key:             "tick",
						Name:            fmt.Sprintf("Tick %d", iter),
						Trigger:         "interval",
						IntervalSeconds: 60,
						PermissionMode:  model.ChatPermissionReadOnly,
						Action:          model.PluginAutomationAction{Kind: "tool", Tool: "ping", Input: jsontext.Value(`{}`)},
					}}},
					Tools: map[string]model.PluginTool{
						"ping": {
							Description:  "Ping",
							Script:       "ping.js",
							ReadOnly:     true,
							InputSchema:  jsontext.Value(`{"type":"object"}`),
							OutputSchema: jsontext.Value(`{"type":"object"}`),
						},
					},
				},
				Files: map[string][]byte{
					"ping.js": []byte(fmt.Sprintf(`export default () => ({ iter: %d })`, iter)),
				},
			}
		}

		if _, err := f.plugins.Install(f.ctx, makeStressBundle(0), ""); err != nil {
			t.Fatalf("initial install: %v", err)
		}
		auto, err := store.AutomationByDedupKey(f.ctx, "plugin:stress-sync:tick")
		if err != nil {
			t.Fatalf("lookup tick: %v", err)
		}

		ctx, cancel := context.WithTimeout(f.ctx, 15*time.Second)
		defer cancel()

		var wg sync.WaitGroup
		errCh := make(chan error, 4)

		wg.Go(func() {
			for i := 1; i <= 12; i++ {
				if _, err := f.plugins.Install(ctx, makeStressBundle(i), ""); err != nil && !errors.Is(err, context.Canceled) {
					errCh <- fmt.Errorf("install %d: %w", i, err)
					return
				}
			}
		})

		wg.Go(func() {
			for range 12 {
				_, _ = f.tasks.List(ctx, auth.LocalAdmin, model.Page{Limit: 20})
				_, _ = f.tasks.startAt(ctx, auto.ID, true, sqltype.NormalizeTime(time.Now()))
				time.Sleep(5 * time.Millisecond)
			}
		})

		wg.Go(func() {
			for i := range 8 {
				if err := f.plugins.SetEnabled(ctx, "stress-sync", i%2 == 0); err != nil && !errors.Is(err, context.Canceled) {
					errCh <- fmt.Errorf("SetEnabled %d: %w", i, err)
					return
				}
			}
			if err := f.plugins.SetEnabled(ctx, "stress-sync", true); err != nil && !errors.Is(err, context.Canceled) {
				errCh <- fmt.Errorf("final SetEnabled: %w", err)
			}
		})

		wg.Go(func() {
			for i := range 10 {
				_, _ = f.tasks.Update(ctx, auth.LocalAdmin, auto.ID, model.AutomationChanges{Enabled: new(i%2 == 0)})
				time.Sleep(4 * time.Millisecond)
			}
		})

		done := make(chan struct{})
		go func() {
			wg.Wait()
			close(done)
		}()

		select {
		case <-done:
		case <-ctx.Done():
			t.Fatal("deadlock detected during concurrent plugin automation sync and task scheduling")
		}
		close(errCh)
		for err := range errCh {
			t.Fatal(err)
		}

		if err := f.plugins.Uninstall(f.ctx, "stress-sync"); err != nil {
			t.Fatalf("final uninstall: %v", err)
		}
		remaining, err := store.AutomationsByOwnerPlugin(f.ctx, "stress-sync")
		if err != nil || len(remaining) != 0 {
			t.Fatalf("remaining automations after stress uninstall = %d (err=%v)", len(remaining), err)
		}
	})
}

func TestPhase3CM1BrokenDevPackageDoesNotBlockOtherMessageAutomations(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		msgs := sourceMessages("m-bad-json", "m-bad-js")
		delivery := newMessageDelivery(t, store, msgs...)
		var healthyHits atomic.Int32
		hitTool := agenttool.Entry{
			Definition: agenttool.ToolDefinition{
				ID:             "text.record_hit",
				Name:           "Record hit",
				Description:    "Records healthy automation runs",
				ReadOnly:       true,
				TimeoutSeconds: 5,
				InputSchema:    jsontext.Value(`{"type":"object"}`),
			},
			Execute: func(_ context.Context, _ agenttool.ResolvedTool, _ jsontext.Value) (string, error) {
				healthyHits.Add(1)
				return `{"ok":true}`, nil
			},
		}
		f := newPhase3CFixture(t, h, store, delivery.channels, hitTool)

		devDir := t.TempDir()
		validManifest := fmt.Sprintf(`{
			"name": "dev-fragile",
			"version": "1.0.0",
			"permissions": ["channels.read"],
			"description": "Fragile dev plugin",
			"automation": {
				"rules": [{
					"key": "watch_msg",
					"name": "Watch Msg",
					"trigger": "message",
					"permissionMode": "read_only",
					"sessionRules": [{"channelID": %q}],
					"action": {"kind": "tool", "tool": "handle", "input": {}}
				}]
			},
			"tools": {
				"handle": {
					"description": "Handle",
					"script": "handle.js",
					"readOnly": true,
					"inputSchema": {"type": "object"},
					"outputSchema": {"type": "object"}
				}
			}
		}`, delivery.id)
		if err := os.WriteFile(filepath.Join(devDir, "plugin.json"), []byte(validManifest), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(devDir, "handle.js"), []byte(`export default () => ({ ok: true })`), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := f.plugins.Install(f.ctx, model.PluginBundle{}, devDir); err != nil {
			t.Fatalf("Install dev-fragile: %v", err)
		}
		fragileAuto, err := store.AutomationByDedupKey(f.ctx, "plugin:dev-fragile:watch_msg")
		if err != nil {
			t.Fatalf("lookup fragile auto: %v", err)
		}

		healthyAuto, err := f.tasks.Create(f.ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:           new("Healthy Peer"),
			Trigger:        new("message"),
			PermissionMode: new(model.ChatPermissionReadOnly),
			SessionRules:   &[]model.SessionRules{{ChannelID: delivery.id, SessionIDs: []string{"room"}}},
			Action:         &model.AutomationAction{Kind: "script", Code: `export default () => morning.call("text.record_hit", {})`},
		})
		if err != nil {
			t.Fatalf("create healthy automation: %v", err)
		}

		delivery.listen(t, f.tasks)

		if err := os.WriteFile(filepath.Join(devDir, "plugin.json"), []byte(`{not valid json`), 0o644); err != nil {
			t.Fatal(err)
		}
		seq1 := delivery.deliver(t, msgs[0])
		delivery.waitOutcome(t, seq1, "succeeded")
		if healthyHits.Load() != 1 {
			t.Fatalf("healthyHits after broken plugin.json = %d, want 1", healthyHits.Load())
		}
		fragileAfterJSON, err := store.Automation(f.ctx, fragileAuto.ID)
		if err != nil || fragileAfterJSON.ScheduleError == "" {
			t.Fatalf("expected schedule_error recorded on fragile automation after broken JSON: row=%+v err=%v", fragileAfterJSON, err)
		}

		if err := os.WriteFile(filepath.Join(devDir, "plugin.json"), []byte(validManifest), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(devDir, "handle.js"), []byte(`export default (`), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := store.UpdateAutomation(f.ctx, fragileAuto.ID, map[string]any{"schedule_error": ""}); err != nil {
			t.Fatal(err)
		}
		seq2 := delivery.deliver(t, msgs[1])
		delivery.waitOutcome(t, seq2, "succeeded")
		if healthyHits.Load() != 2 {
			t.Fatalf("healthyHits after broken JS = %d, want 2 (healthy=%s)", healthyHits.Load(), healthyAuto.ID)
		}
		fragileAfterJS, err := store.Automation(f.ctx, fragileAuto.ID)
		if err != nil || fragileAfterJS.ScheduleError == "" {
			t.Fatalf("expected schedule_error recorded on fragile automation after broken JS: row=%+v err=%v", fragileAfterJS, err)
		}
	})
}

func TestPhase3CM2BusyPluginSkipsMissingConfigWithoutDeferredCatchUp(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		entered := make(chan struct{})
		release := make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		defer unblock()
		var runCount atomic.Int32
		gateTool := agenttool.Entry{
			Definition: agenttool.ToolDefinition{
				ID:             "text.gate_run",
				Name:           "Gate run",
				Description:    "Pauses first run",
				ReadOnly:       true,
				TimeoutSeconds: 10,
				InputSchema:    jsontext.Value(`{"type":"object"}`),
			},
			Execute: func(ctx context.Context, _ agenttool.ResolvedTool, _ jsontext.Value) (string, error) {
				if runCount.Add(1) == 1 {
					close(entered)
					select {
					case <-release:
					case <-ctx.Done():
						return "", ctx.Err()
					}
				}
				return `{"ok":true}`, nil
			},
		}
		f := newPhase3CFixture(t, h, store, nil, gateTool)

		projTableID, statusFieldID := createProjectsTable(t, f, "/BusyProjects")
		b := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "busy-skip-pkg",
				Version:     "1.0.0",
				Permissions: []string{model.PluginPermLibraryRead},
				Description: "Busy skip test",
				Automation: &model.PluginAutomationBundle{Rules: []model.PluginAutomationRule{{
					Key:             "poll",
					Name:            "Busy Poll",
					Trigger:         "interval",
					IntervalSeconds: 60,
					PermissionMode:  model.ChatPermissionReadOnly,
					Action: model.PluginAutomationAction{
						Kind:  "tool",
						Tool:  "run",
						Input: jsontext.Value(`{"projects":{"$config":"projectsTable"}}`),
					},
				}}},
				Tools: map[string]model.PluginTool{
					"run": {
						Description:  "Run",
						Script:       "run.js",
						ReadOnly:     true,
						InputSchema:  jsontext.Value(`{"type":"object","required":["projects"],"properties":{"projects":{"type":"object"}}}`),
						OutputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
				ConfigSchema: jsontext.Value(`{
					"type": "object",
					"required": ["projectsTable"],
					"properties": {
						"projectsTable": {
							"type": "object",
							"format": "morning-table",
							"x-morning-access": "read",
							"x-morning-fields": [{"alias":"status","kind":"select","required":true}]
						}
					}
				}`),
			},
			Files: map[string][]byte{
				"run.js": []byte(`export default () => morning.call("text.gate_run", {})`),
			},
		}
		if _, err := f.plugins.Install(f.ctx, b, ""); err != nil {
			t.Fatalf("Install busy-skip-pkg: %v", err)
		}
		cfgRaw := fmt.Sprintf(`{"projectsTable":{"table":%q,"fields":{"status":%q}}}`, projTableID, statusFieldID)
		if _, err := f.plugins.PatchConfig(f.ctx, "busy-skip-pkg", model.PluginConfigPatch{
			Config: jsontext.Value(cfgRaw),
		}); err != nil {
			t.Fatalf("PatchConfig initial: %v", err)
		}
		auto, err := store.AutomationByDedupKey(f.ctx, "plugin:busy-skip-pkg:poll")
		if err != nil {
			t.Fatalf("lookup poll: %v", err)
		}

		now := sqltype.NormalizeTime(time.Now())
		if err := store.UpdateAutomation(f.ctx, auto.ID, map[string]any{"next_run_at": sqltype.NormalizeTime(now.Add(-2 * time.Minute))}); err != nil {
			t.Fatal(err)
		}
		run1, err := f.tasks.startAt(f.ctx, auto.ID, true, now)
		if err != nil || run1.ID == "" {
			t.Fatalf("startAt run1: run=%+v err=%v", run1, err)
		}
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("run1 did not enter text.gate_run")
		}

		if _, err := f.plugins.SetConfig(f.ctx, "busy-skip-pkg", nil, true); err != nil {
			t.Fatalf("reset config while busy: %v", err)
		}

		due2 := sqltype.NormalizeTime(now.Add(-30 * time.Second))
		if err := store.UpdateAutomation(f.ctx, auto.ID, map[string]any{"next_run_at": due2}); err != nil {
			t.Fatal(err)
		}
		if _, err := f.tasks.startAt(f.ctx, auto.ID, true, now); err != nil {
			t.Fatalf("startAt while busy and missing config: %v", err)
		}
		afterBusySkip, err := store.Automation(f.ctx, auto.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !afterBusySkip.NextRunAt.After(now) {
			t.Fatalf("NextRunAt not advanced while busy with missing config: %v (now=%v)", afterBusySkip.NextRunAt, now)
		}
		if afterBusySkip.ScheduleError == "" {
			t.Fatal("expected non-empty ScheduleError while busy with missing config")
		}

		if _, err := f.plugins.PatchConfig(f.ctx, "busy-skip-pkg", model.PluginConfigPatch{
			Config: jsontext.Value(cfgRaw),
		}); err != nil {
			t.Fatalf("restore config before run1 ends: %v", err)
		}

		unblock()
		if err := f.tasks.engine.Wait(f.ctx, run1.ID); err != nil {
			t.Fatalf("Wait run1: %v", err)
		}
		time.Sleep(150 * time.Millisecond)

		if got := runCount.Load(); got != 1 {
			t.Fatalf("total script executions = %d, want 1 (no deferred catch-up after missing-config skip)", got)
		}
	})
}

func TestPhase3CM3DevHotReloadUsesFreshManifestAndStopsIfRemoved(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		var capturedTag string
		var mu sync.Mutex
		captureTool := agenttool.Entry{
			Definition: agenttool.ToolDefinition{
				ID:             "text.capture_tag",
				Name:           "Capture tag",
				Description:    "Captures input tag",
				ReadOnly:       true,
				TimeoutSeconds: 5,
				InputSchema:    jsontext.Value(`{"type":"object","properties":{"tag":{"type":"string"}}}`),
			},
			Execute: func(_ context.Context, _ agenttool.ResolvedTool, args jsontext.Value) (string, error) {
				var in struct {
					Tag string `json:"tag"`
				}
				_ = json.Unmarshal(args, &in)
				mu.Lock()
				capturedTag = in.Tag
				mu.Unlock()
				return `{"ok":true}`, nil
			},
		}
		f := newPhase3CFixture(t, h, store, nil, captureTool)

		devDir := t.TempDir()
		writeManifest := func(autosJSON string) {
			t.Helper()
			manifest := fmt.Sprintf(`{
				"name": "dev-reload-auto",
				"version": "1.0.0",
				"description": "Hot reload automation test",
				"automation": {"rules": %s},
				"tools": {
					"emit": {
						"description": "Emit tag",
						"script": "emit.js",
						"readOnly": true,
						"inputSchema": {"type": "object", "required": ["tag"], "properties": {"tag": {"type": "string"}}},
						"outputSchema": {"type": "object"}
					}
				}
			}`, autosJSON)
			if err := os.WriteFile(filepath.Join(devDir, "plugin.json"), []byte(manifest), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(devDir, "emit.js"), []byte(`export default (input) => morning.call("text.capture_tag", { tag: input.tag })`), 0o644); err != nil {
			t.Fatal(err)
		}
		writeManifest(`[{
			"key": "tick",
			"name": "Initial Tick",
			"trigger": "interval",
			"intervalSeconds": 60,
			"permissionMode": "read_only",
			"action": {"kind": "tool", "tool": "emit", "input": {"tag": "first"}}
		}]`)

		if _, err := f.plugins.Install(f.ctx, model.PluginBundle{}, devDir); err != nil {
			t.Fatalf("Install dev-reload-auto: %v", err)
		}
		auto, err := store.AutomationByDedupKey(f.ctx, "plugin:dev-reload-auto:tick")
		if err != nil {
			t.Fatalf("lookup tick: %v", err)
		}

		writeManifest(`[{
			"key": "tick",
			"name": "Updated Tick",
			"trigger": "interval",
			"intervalSeconds": 60,
			"permissionMode": "standard",
			"action": {"kind": "tool", "tool": "emit", "input": {"tag": "updated-manifest"}}
		}]`)

		now := sqltype.NormalizeTime(time.Now())
		if err := store.UpdateAutomation(f.ctx, auto.ID, map[string]any{"next_run_at": sqltype.NormalizeTime(now.Add(-time.Minute))}); err != nil {
			t.Fatal(err)
		}
		run, err := f.tasks.startAt(f.ctx, auto.ID, true, now)
		if err != nil || run.ID == "" {
			t.Fatalf("startAt after disk update: run=%+v err=%v", run, err)
		}
		if err := f.tasks.engine.Wait(f.ctx, run.ID); err != nil {
			t.Fatalf("Wait run: %v", err)
		}
		finished, err := f.tasks.records.Run(f.ctx, run.ID)
		if err != nil || finished.Status != "succeeded" {
			t.Fatalf("finished run = %+v err=%v", finished, err)
		}
		mu.Lock()
		gotTag := capturedTag
		mu.Unlock()
		if gotTag != "updated-manifest" {
			t.Fatalf("first run after hot reload received tag = %q, want updated-manifest", gotTag)
		}
		runCfg, err := finished.Config.Decode[model.RunConfig]()
		if err != nil {
			t.Fatal(err)
		}
		if runCfg.PermissionMode != model.ChatPermissionStandard || runCfg.Name != "Updated Tick" {
			t.Fatalf("run config did not reflect reloaded manifest: perm=%q name=%q", runCfg.PermissionMode, runCfg.Name)
		}

		writeManifest(`[]`)
		if err := store.UpdateAutomation(f.ctx, auto.ID, map[string]any{"next_run_at": sqltype.NormalizeTime(now.Add(-30 * time.Second))}); err != nil {
			t.Fatal(err)
		}
		removedRun, err := f.tasks.startAt(f.ctx, auto.ID, true, now)
		if err != nil {
			t.Fatalf("startAt after manifest removal returned error: %v", err)
		}
		if removedRun.ID != "" {
			t.Fatalf("expected no run after manifest removal, got %s", removedRun.ID)
		}
		if afterRemoval, err := store.Automation(f.ctx, auto.ID); err != nil || !afterRemoval.Suspended {
			t.Fatalf("removed automation must be suspended in DB: row=%+v err=%v", afterRemoval, err)
		}
	})
}

func TestPhase3CM5RootConfigRefInActionInput(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		var received string
		var mu sync.Mutex
		captureTool := agenttool.Entry{
			Definition: agenttool.ToolDefinition{
				ID:             "text.capture_root",
				Name:           "Capture root",
				Description:    "Captures resolved root input",
				ReadOnly:       true,
				TimeoutSeconds: 5,
				InputSchema:    jsontext.Value(`{"type":"object"}`),
			},
			Execute: func(_ context.Context, _ agenttool.ResolvedTool, args jsontext.Value) (string, error) {
				mu.Lock()
				received = string(args)
				mu.Unlock()
				return `{"ok":true}`, nil
			},
		}
		f := newPhase3CFixture(t, h, store, nil, captureTool)

		b := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "root-cfg-pkg",
				Version:     "1.0.0",
				Description: "Root $config action.input test",
				Automation: &model.PluginAutomationBundle{Rules: []model.PluginAutomationRule{{
					Key:             "run_params",
					Name:            "Run With Root Params",
					Trigger:         "interval",
					IntervalSeconds: 60,
					PermissionMode:  model.ChatPermissionReadOnly,
					Action: model.PluginAutomationAction{
						Kind:  "tool",
						Tool:  "exec",
						Input: jsontext.Value(`{"$config":"params"}`),
					},
				}}},
				Tools: map[string]model.PluginTool{
					"exec": {
						Description:  "Exec",
						Script:       "exec.js",
						ReadOnly:     true,
						InputSchema:  jsontext.Value(`{"type":"object","required":["x"],"properties":{"x":{"type":"integer"}}}`),
						OutputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
				ConfigSchema: jsontext.Value(`{
					"type": "object",
					"properties": {
						"params": {"type": "object"}
					}
				}`),
			},
			Files: map[string][]byte{
				"exec.js": []byte(`export default (input) => morning.call("text.capture_root", input)`),
			},
		}
		if _, err := f.plugins.Install(f.ctx, b, ""); err != nil {
			t.Fatalf("Install root-cfg-pkg: %v", err)
		}
		auto, err := store.AutomationByDedupKey(f.ctx, "plugin:root-cfg-pkg:run_params")
		if err != nil {
			t.Fatalf("lookup run_params: %v", err)
		}

		now := sqltype.NormalizeTime(time.Now())
		if err := store.UpdateAutomation(f.ctx, auto.ID, map[string]any{"next_run_at": sqltype.NormalizeTime(now.Add(-time.Minute))}); err != nil {
			t.Fatal(err)
		}
		skippedRun, err := f.tasks.startAt(f.ctx, auto.ID, true, now)
		if err != nil || skippedRun.ID != "" {
			t.Fatalf("expected missing root $config to skip cleanly: run=%+v err=%v", skippedRun, err)
		}
		afterSkip, err := store.Automation(f.ctx, auto.ID)
		if err != nil || !afterSkip.NextRunAt.After(now) || afterSkip.ScheduleError == "" {
			t.Fatalf("expected skipped root $config to advance next_run_at and set schedule_error: %+v err=%v", afterSkip, err)
		}

		if _, err := f.plugins.SetConfig(f.ctx, "root-cfg-pkg", jsontext.Value(`{"params":{"x":1}}`), false); err != nil {
			t.Fatalf("SetConfig params: %v", err)
		}
		if err := store.UpdateAutomation(f.ctx, auto.ID, map[string]any{"next_run_at": sqltype.NormalizeTime(now.Add(-30 * time.Second))}); err != nil {
			t.Fatal(err)
		}
		run, err := f.tasks.startAt(f.ctx, auto.ID, true, now)
		if err != nil || run.ID == "" {
			t.Fatalf("startAt with root $config: run=%+v err=%v", run, err)
		}
		if err := f.tasks.engine.Wait(f.ctx, run.ID); err != nil {
			t.Fatalf("Wait run: %v", err)
		}
		finished, err := f.tasks.records.Run(f.ctx, run.ID)
		if err != nil || finished.Status != "succeeded" {
			t.Fatalf("finished run = %+v err=%v", finished, err)
		}
		mu.Lock()
		got := received
		mu.Unlock()
		if got != `{"x":1}` {
			t.Fatalf("function received %q, want {\"x\":1}", got)
		}
	})
}

func TestPhase3CM6RepeatedSameEnabledDoesNotDelaySchedule(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := newPhase3CFixture(t, h, store, nil)
		b := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "idempotent-toggle",
				Version:     "1.0.0",
				Description: "Idempotent toggle test",
				Automation: &model.PluginAutomationBundle{Rules: []model.PluginAutomationRule{{
					Key:             "every_min",
					Name:            "Every Minute",
					Trigger:         "interval",
					IntervalSeconds: 60,
					PermissionMode:  model.ChatPermissionReadOnly,
					Action:          model.PluginAutomationAction{Kind: "tool", Tool: "ping", Input: jsontext.Value(`{}`)},
				}}},
				Tools: map[string]model.PluginTool{
					"ping": {
						Description:  "Ping",
						Script:       "ping.js",
						ReadOnly:     true,
						InputSchema:  jsontext.Value(`{"type":"object"}`),
						OutputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
			},
			Files: map[string][]byte{
				"ping.js": []byte(`export default () => ({ ok: true })`),
			},
		}
		if _, err := f.plugins.Install(f.ctx, b, ""); err != nil {
			t.Fatalf("Install idempotent-toggle: %v", err)
		}
		auto, err := store.AutomationByDedupKey(f.ctx, "plugin:idempotent-toggle:every_min")
		if err != nil {
			t.Fatalf("lookup every_min: %v", err)
		}
		initialNext := auto.NextRunAt
		if initialNext.IsZero() {
			t.Fatal("initial NextRunAt is zero")
		}

		time.Sleep(25 * time.Millisecond)
		same1, err := f.tasks.Update(f.ctx, auth.LocalAdmin, auto.ID, model.AutomationChanges{Enabled: new(true)})
		if err != nil {
			t.Fatalf("repeat enabled=true: %v", err)
		}
		if !same1.NextRunAt.Equal(initialNext) {
			t.Fatalf("repeat enabled=true shifted NextRunAt: got %v, want %v", same1.NextRunAt, initialNext)
		}

		disabled, err := f.tasks.Update(f.ctx, auth.LocalAdmin, auto.ID, model.AutomationChanges{Enabled: new(false)})
		if err != nil || disabled.Enabled || !disabled.NextRunAt.IsZero() {
			t.Fatalf("disable failed: %+v err=%v", disabled, err)
		}
		sameDisabled, err := f.tasks.Update(f.ctx, auth.LocalAdmin, auto.ID, model.AutomationChanges{Enabled: new(false)})
		if err != nil || sameDisabled.Enabled || !sameDisabled.NextRunAt.IsZero() {
			t.Fatalf("repeat enabled=false failed: %+v err=%v", sameDisabled, err)
		}
		reenabled, err := f.tasks.Update(f.ctx, auth.LocalAdmin, auto.ID, model.AutomationChanges{Enabled: new(true)})
		if err != nil || !reenabled.Enabled || !reenabled.NextRunAt.After(initialNext) {
			t.Fatalf("re-enable did not recompute NextRunAt: %+v initial=%v err=%v", reenabled, initialNext, err)
		}
	})
}
