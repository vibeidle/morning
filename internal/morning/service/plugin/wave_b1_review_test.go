package plugin

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/pluginview"
	"github.com/vibeidle/morning/internal/morning/model"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
)

// TestWaveB1ReviewM1DisabledMetadataRefreshPreservesConcurrentConfig verifies that:
// refreshing a disabled local plugin's metadata during GetPluginDetail must not overwrite
// a concurrently committed SetConfig value in user_config.
func TestWaveB1ReviewM1DisabledMetadataRefreshPreservesConcurrentConfig(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		f.service.SetAutoApprove(false)

		pkgName := "m1-race-cfg"
		dir := filepath.Join(f.service.directory, pkgName)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		b := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        pkgName,
				Description: "v1 description",
				ConfigSchema: jsontext.Value(`{
					"type": "object",
					"properties": {
						"region": {"type": "string"},
						"secret": {"type": "string", "writeOnly": true}
					}
				}`),
				UI: &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Title: "Main", Entry: "index.html"}}},
			},
			Files: map[string][]byte{"index.html": []byte("<h1>v1</h1>")},
		}
		sourceFixtureDirectory(t, dir, b)
		if err := f.service.ReconcileDiskPackages(f.ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := f.service.SetConfig(f.ctx, pkgName, jsontext.Value(`{"region":"old","secret":"sk-old-1"}`), false); err != nil {
			t.Fatal(err)
		}

		b.Manifest.Description = "v2 description changed on disk"
		sourceFixtureDirectory(t, dir, b)

		paused := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		f.service.now = func() time.Time {
			if strings.Contains(string(debug.Stack()), "refreshDisabledLocalMetadata") {
				once.Do(func() {
					close(paused)
					<-release
				})
			}
			return time.Now()
		}

		detailDone := make(chan error, 1)
		go func() {
			_, err := f.service.GetPluginDetail(f.ctx, pkgName)
			detailDone <- err
		}()

		select {
		case <-paused:
		case <-time.After(5 * time.Second):
			t.Fatal("detail refresh did not reach clock hook")
		}

		putCfg, err := f.service.SetConfig(f.ctx, pkgName, jsontext.Value(`{"region":"new","secret":"sk-new-2"}`), false)
		if err != nil {
			close(release)
			t.Fatalf("concurrent SetConfig: %v", err)
		}
		if !strings.Contains(string(putCfg.Config), `"region":"new"`) {
			close(release)
			t.Fatalf("concurrent SetConfig returned %s", putCfg.Config)
		}
		close(release)
		if err := <-detailDone; err != nil {
			t.Fatalf("GetPluginDetail: %v", err)
		}

		afterCfg, err := f.service.GetConfig(f.ctx, pkgName)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(afterCfg.Config), `"region":"new"`) {
			t.Fatalf("disabled metadata refresh overwrote concurrent SetConfig: got %s, want region=new", afterCfg.Config)
		}
		row, err := f.store.PluginPackage(f.ctx, pkgName)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(row.UserConfig.Bytes()), `"sk-new-2"`) {
			t.Fatalf("concurrent secret lost after disabled metadata refresh: %s", string(row.UserConfig.Bytes()))
		}
	})
}

// TestWaveB1ReviewM2DisabledOrPendingInstallUpdateAndApproveFalseSuspendBots verifies that:
// unapproved install, Approve(enable=false), and disabled-state update must all keep Bots/Rules suspended=true
// (preserving user enabled/model) and run stop cascades on disable, restoring only on re-enable.
func TestWaveB1ReviewM2DisabledOrPendingInstallUpdateAndApproveFalseSuspendBots(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		f.service.SetAutoApprove(false)

		srcDir := t.TempDir()
		b := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "m2-bot-susp",
				Version:     "1.0.0",
				Description: "M2 bot suspension test",
				Permissions: []string{model.PluginPermLLM},
				Automation: &model.PluginAutomationBundle{
					Bots: []model.PluginBot{{Key: "helper", Name: "Helper Bot", Description: "Bot", Soul: "soul.md"}},
					Rules: []model.PluginAutomationRule{{
						Key:            "daily",
						Name:           "Daily",
						Bot:            "helper",
						Trigger:        "cron",
						Cron:           "0 9 * * *",
						PermissionMode: model.ChatPermissionStandard,
						Action:         model.PluginAutomationAction{Kind: "agent", Prompt: "Summarize"},
					}},
				},
			},
			Files: map[string][]byte{"soul.md": []byte("# Helper v1")},
		}
		sourceFixtureDirectory(t, srcDir, b)

		if _, err := f.service.InstallSource(f.ctx, srcDir); err != nil {
			t.Fatalf("InstallSource pending approval: %v", err)
		}
		pkgRow, err := f.store.PluginPackage(f.ctx, "m2-bot-susp")
		if err != nil || pkgRow.Enabled {
			t.Fatalf("expected pending package enabled=false, got %+v err=%v", pkgRow, err)
		}
		bots, err := f.store.Bots(f.ctx, nil)
		if err != nil || len(bots) != 1 {
			t.Fatalf("expected 1 plugin bot, got %+v err=%v", bots, err)
		}
		bot := bots[0]
		if !bot.Suspended || bot.Enabled || !bot.RawEnabled() {
			t.Fatalf("unapproved install bot must be suspended=true, effective enabled=false, raw enabled=true: %+v", bot)
		}
		autos, err := f.store.Automations(f.ctx, model.Page{Limit: 100})
		if err != nil || len(autos) != 1 || !autos[0].Suspended || !autos[0].Enabled {
			t.Fatalf("unapproved install rule must be suspended=true, raw enabled=true: %+v err=%v", autos, err)
		}

		if _, err := f.service.Approve(f.ctx, "m2-bot-susp", "", true); err != nil {
			t.Fatalf("Approve(enable=true): %v", err)
		}
		if _, err := f.store.UpdateBot(f.ctx, bot.ID, map[string]any{"model": "user-pinned-model"}); err != nil {
			t.Fatal(err)
		}
		activeBot, err := f.store.Bot(f.ctx, bot.ID)
		if err != nil || activeBot.Suspended || !activeBot.Enabled {
			t.Fatalf("expected active bot after Approve(true): %+v err=%v", activeBot, err)
		}

		if _, err := f.service.Approve(f.ctx, "m2-bot-susp", "", false); err != nil {
			t.Fatalf("Approve(enable=false): %v", err)
		}
		afterApproveFalse, err := f.store.Bot(f.ctx, bot.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !afterApproveFalse.Suspended || afterApproveFalse.Enabled || !afterApproveFalse.RawEnabled() || afterApproveFalse.StopEpoch <= activeBot.StopEpoch {
			t.Fatalf("Approve(enable=false) must suspend bot and bump stop_epoch: before=%+v after=%+v", activeBot, afterApproveFalse)
		}

		b.Manifest.Version = "1.1.0"
		b.Files["soul.md"] = []byte("# Helper v1.1")
		sourceFixtureDirectory(t, srcDir, b)
		f.service.SetAutoApprove(true)
		if _, err := f.service.InstallSource(f.ctx, srcDir); err != nil {
			t.Fatalf("update while disabled: %v", err)
		}
		afterDisabledUpdate, err := f.store.Bot(f.ctx, bot.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !afterDisabledUpdate.Suspended || afterDisabledUpdate.Enabled || !afterDisabledUpdate.RawEnabled() || afterDisabledUpdate.Model != "user-pinned-model" {
			t.Fatalf("disabled update must keep bot suspended=true and preserve user model: %+v", afterDisabledUpdate)
		}
		autosAfterUpdate, err := f.store.Automations(f.ctx, model.Page{Limit: 100})
		if err != nil || len(autosAfterUpdate) != 1 || !autosAfterUpdate[0].Suspended {
			t.Fatalf("disabled update must keep rule suspended=true: %+v err=%v", autosAfterUpdate, err)
		}

		if err := f.service.SetEnabled(f.ctx, "m2-bot-susp", true); err != nil {
			t.Fatalf("SetEnabled(true): %v", err)
		}
		restored, err := f.store.Bot(f.ctx, bot.ID)
		if err != nil || restored.Suspended || !restored.Enabled || restored.Model != "user-pinned-model" || !strings.Contains(restored.Soul, "v1.1") {
			t.Fatalf("re-enable must restore active bot with updated soul and preserved model: %+v err=%v", restored, err)
		}
	})
}

// TestWaveB1ReviewM4AgentVisibleFalseAllowsAdminAndSamePackageBlocksAgent verifies that:
// agentVisible=false tools must remain callable by direct admin HTTP/CLI and same-package scripts,
// while hidden from Agent search and rejected for Agent callers.
func TestWaveB1ReviewM4AgentVisibleFalseAllowsAdminAndSamePackageBlocksAgent(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		falseVal := false
		b := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "m4-vis",
				Version:     "1.0.0",
				Description: "Visibility boundary test",
				Tools: map[string]model.PluginTool{
					"visible": {
						Description: "Public visible tool",
						Script:      "visible.js",
						ReadOnly:    true,
						InputSchema: jsontext.Value(`{"type":"object"}`),
					},
					"private": {
						Description:  "Internal helper tool",
						Script:       "private.js",
						ReadOnly:     true,
						AgentVisible: &falseVal,
						InputSchema:  jsontext.Value(`{"type":"object"}`),
					},
					"wrapper": {
						Description: "Calls own private tool",
						Script:      "wrapper.js",
						ReadOnly:    true,
						InputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
			},
			Files: map[string][]byte{
				"visible.js": []byte(`export default () => ({ from: "visible" })`),
				"private.js": []byte(`export default () => ({ from: "private" })`),
				"wrapper.js": []byte(`export default () => morning.call("m4-vis.private", {})`),
			},
		}
		if _, err := f.service.Install(f.ctx, b, ""); err != nil {
			t.Fatalf("Install m4-vis: %v", err)
		}

		adminCtx := model.WithToolCaller(f.ctx, auth.LocalAdmin, auth.LocalAdmin)
		if out, err := f.catalog.Call(adminCtx, "m4-vis.private", "", jsontext.Value(`{}`)); err != nil || !strings.Contains(out, `"from":"private"`) {
			t.Fatalf("direct admin call to agentVisible=false tool failed: out=%q err=%v", out, err)
		}
		if out, err := f.catalog.Call(adminCtx, "m4-vis.wrapper", "", jsontext.Value(`{}`)); err != nil || !strings.Contains(out, `"from":"private"`) {
			t.Fatalf("same-package wrapper calling private tool (admin) failed: out=%q err=%v", out, err)
		}

		agentCtx := model.WithToolCaller(
			morningtool.WithAccess(f.ctx, morningtool.Access{Subject: auth.LocalAdmin, Management: true, ChatSessionID: "chat_m4"}),
			"agent_run",
			"run_m4",
		)
		if out, err := f.catalog.Call(agentCtx, "m4-vis.wrapper", "", jsontext.Value(`{}`)); err != nil || !strings.Contains(out, `"from":"private"`) {
			t.Fatalf("same-package wrapper calling private tool inside agent turn failed: out=%q err=%v", out, err)
		}
		if _, err := f.catalog.Resolve(agentCtx, "m4-vis.private"); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("agent Resolve(m4-vis.private) = %v, want ErrNotFound", err)
		}
		if _, err := f.catalog.Call(agentCtx, "m4-vis.private", "", jsontext.Value(`{}`)); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("agent Call(m4-vis.private) = %v, want ErrNotFound", err)
		}
		searchRes, err := f.catalog.Search(agentCtx, model.ToolQuery{Q: "m4-vis"})
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range searchRes.Items {
			if item.Name == "m4-vis.private" {
				t.Fatalf("agentVisible=false tool must not appear in catalog Search Items: %+v", searchRes)
			}
		}
		for _, item := range searchRes.More {
			if item.Name == "m4-vis.private" {
				t.Fatalf("agentVisible=false tool must not appear in catalog Search More: %+v", searchRes)
			}
		}
	})
}

// TestWaveB1ReviewM6PluginDetailBotPreservesRawEnabledWhenSuspended verifies that:
// GetPluginDetail must apply ApplyEffectiveState so suspended plugin Bots still report RawEnabled()=true.
func TestWaveB1ReviewM6PluginDetailBotPreservesRawEnabledWhenSuspended(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		b := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "m6-detail-bot",
				Version:     "1.0.0",
				Description: "M6 detail raw enabled test",
				Permissions: []string{model.PluginPermLLM},
				Automation: &model.PluginAutomationBundle{
					Bots: []model.PluginBot{{Key: "analyst", Name: "Analyst", Soul: "soul.md"}},
				},
			},
			Files: map[string][]byte{"soul.md": []byte("# Soul")},
		}
		if _, err := f.service.Install(f.ctx, b, ""); err != nil {
			t.Fatal(err)
		}
		if err := f.service.SetEnabled(f.ctx, "m6-detail-bot", false); err != nil {
			t.Fatal(err)
		}
		detail, err := f.service.GetPluginDetail(f.ctx, "m6-detail-bot")
		if err != nil || len(detail.AutomationGroups) != 1 {
			t.Fatalf("GetPluginDetail = %+v err=%v", detail, err)
		}
		gotBot := detail.AutomationGroups[0].Bot
		if !gotBot.Suspended || !gotBot.RawEnabled() || gotBot.Enabled {
			t.Fatalf("detail bot must have suspended=true, RawEnabled()=true, effective Enabled=false: %+v", gotBot)
		}
	})
}

// TestWaveB1ReviewM8UIServerExclusiveHelperDoesNotChangeUIDigest verifies that:
// editing a helper imported exclusively by ui.server must not change ui.digest,
// while editing a helper also imported by a UI page must update ui.digest.
func TestWaveB1ReviewM8UIServerExclusiveHelperDoesNotChangeUIDigest(t *testing.T) {
	t.Parallel()
	makeBundle := func(exclusiveVal, sharedVal string) model.PluginBundle {
		return model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "m8-uidigest",
				Version:     "1.0.0",
				Description: "M8 digest isolation test",
				UI: &model.PluginUI{
					Pages:  []model.PluginUIPage{{ID: "main", Title: "Main", Entry: "index.html"}},
					Server: &model.PluginUIServer{Entry: "server.ts"},
				},
			},
			Files: map[string][]byte{
				"index.html": []byte(`<script type="module" src="./app.ts"></script>`),
				"app.ts":     []byte(`import { SHARED } from "./shared.ts"; console.log(SHARED);`),
				"shared.ts":  []byte(`export const SHARED = "` + sharedVal + `";`),
				"helper.ts":  []byte(`export const SECRET_CONST = ` + exclusiveVal + `;`),
				"server.ts":  []byte(`import { SECRET_CONST } from "./helper.ts"; import { SHARED } from "./shared.ts"; export function getStatus() { return { c: SECRET_CONST, s: SHARED }; }`),
			},
		}
	}

	snap1, err := uiSnapshot(makeBundle("1", "a"))
	if err != nil {
		t.Fatalf("uiSnapshot 1: %v", err)
	}
	snap2, err := uiSnapshot(makeBundle("2", "a"))
	if err != nil {
		t.Fatalf("uiSnapshot 2: %v", err)
	}
	if snap1.digest != snap2.digest {
		t.Fatalf("editing ui.server-exclusive helper.ts changed ui.digest: %s != %s", snap1.digest, snap2.digest)
	}

	snap3, err := uiSnapshot(makeBundle("2", "b"))
	if err != nil {
		t.Fatalf("uiSnapshot 3: %v", err)
	}
	if snap2.digest == snap3.digest {
		t.Fatalf("editing UI-referenced shared.ts must change ui.digest: %s", snap3.digest)
	}
}

// TestWaveB1ReviewM9ListAndReadBinaryUTF8Parity verifies that:
// a non-UTF-8 binary file without NUL bytes (0xff 0xfe 0xfd 0xfc) must report previewable=false
// in BOTH ListPluginFiles and ReadPluginFile.
func TestWaveB1ReviewM9ListAndReadBinaryUTF8Parity(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		f.service.SetAutoApprove(false)
		dir := filepath.Join(f.service.directory, "m9-bin")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		sourceFixtureDirectory(t, dir, model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "m9-bin",
				Description: "Binary parity test",
				UI:          &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Title: "Main", Entry: "index.html"}}},
			},
			Files: map[string][]byte{
				"index.html": []byte("<h1>Hi</h1>"),
				"image.bin":  {0xff, 0xfe, 0xfd, 0xfc},
			},
		})
		if err := f.service.ReconcileDiskPackages(f.ctx); err != nil {
			t.Fatal(err)
		}
		list, err := f.service.ListPluginFiles(f.ctx, "m9-bin")
		if err != nil {
			t.Fatal(err)
		}
		foundBin := false
		for _, item := range list.Files {
			if item.Path == "image.bin" {
				foundBin = true
				if item.Previewable {
					t.Fatalf("ListPluginFiles reported previewable=true for non-UTF-8 image.bin: %+v", item)
				}
			}
		}
		if !foundBin {
			t.Fatalf("image.bin missing from ListPluginFiles: %+v", list.Files)
		}
		content, err := f.service.ReadPluginFile(f.ctx, "m9-bin", "image.bin")
		if err != nil {
			t.Fatal(err)
		}
		if content.Previewable || content.Reason != "binary" {
			t.Fatalf("ReadPluginFile(image.bin) = %+v, want previewable=false reason=binary", content)
		}
	})
}

// TestWaveB1ReviewM10MorningViewSkillStrictValidation verifies that:
// morning-view built-in skill contains no retired v1 manifest terms and its JSON examples
// pass strict v6 manifest and board validation.
func TestWaveB1ReviewM10MorningViewSkillStrictValidation(t *testing.T) {
	t.Parallel()
	sk := MorningViewBuiltinSkill()
	for _, forbidden := range []string{`"execution":`, `"surfaces":`, `"functions":`, `"sandboxed-ui"`, `kind:"function"`} {
		if strings.Contains(sk.Content, forbidden) {
			t.Fatalf("morning-view skill still references retired v1 protocol %q", forbidden)
		}
	}
	blockRe := regexp.MustCompile("(?s)```json\\s*(.*?)\\s*```")
	matches := blockRe.FindAllStringSubmatch(sk.Content, -1)
	if len(matches) < 2 {
		t.Fatalf("expected JSON examples in morning-view skill, found %d", len(matches))
	}
	validatedManifest := false
	validatedBoard := false
	for _, m := range matches {
		raw := strings.TrimSpace(m[1])
		if strings.Contains(raw, `"metrics-view"`) {
			var mf model.PluginManifest
			if err := decodeManifest([]byte(raw), &mf); err != nil {
				t.Fatalf("morning-view manifest example failed strict decodeManifest: %v", err)
			}
			bundle := model.PluginBundle{
				Manifest: mf,
				Files: map[string][]byte{
					"index.html": []byte("<h1>Metrics</h1>"),
					"server.js":  []byte(`export function getStatus() { return { ok: true }; }`),
				},
			}
			if err := Validate(bundle); err != nil {
				t.Fatalf("morning-view manifest example failed Validate: %v", err)
			}
			if _, err := bundleBackend(context.Background(), bundle); err != nil {
				t.Fatalf("morning-view manifest example failed bundleBackend: %v", err)
			}
			validatedManifest = true
		}
		if strings.Contains(raw, `"widgets"`) {
			var doc map[string]any
			if err := json.Unmarshal([]byte(raw), &doc); err != nil {
				t.Fatalf("morning-view board example invalid JSON: %v", err)
			}
			boardBundle := model.PluginBundle{
				Manifest: model.PluginManifest{
					Name:        "board-example",
					Description: "Board example validation",
					Permissions: []string{model.PluginPermLibraryRead},
					ConfigSchema: jsontext.Value(`{
						"type": "object",
						"properties": {
							"sourceTable": {"type": "object", "format": "morning-table", "x-morning-access": "read"}
						}
					}`),
					UI: &model.PluginUI{
						Pages: []model.PluginUIPage{{ID: "main", Title: "Board", Board: "board.json"}},
					},
				},
				Files: map[string][]byte{"board.json": []byte(raw)},
			}
			if err := Validate(boardBundle); err != nil {
				t.Fatalf("morning-view board example failed strict Validate: %v", err)
			}
			validatedBoard = true
		}
	}
	if !validatedManifest || !validatedBoard {
		t.Fatalf("expected both manifest (%v) and board (%v) examples validated", validatedManifest, validatedBoard)
	}
}

// TestWaveB1ReviewR2M2AutoApproveFirstEnableLocalActivatesBotsAndRules verifies that:
// when plugin_auto_approve is enabled, first-enabling an auto-discovered local package with no
// ApprovedBy must clear suspended on its current-version Bots and Rules.
func TestWaveB1ReviewR2M2AutoApproveFirstEnableLocalActivatesBotsAndRules(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		f.service.SetAutoApprove(true)

		pkgName := "r2-m2-auto"
		dir := filepath.Join(f.service.directory, pkgName)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		sourceFixtureDirectory(t, dir, model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        pkgName,
				Description: "Auto-approve first enable local plugin",
				Permissions: []string{model.PluginPermLLM},
				Tools: map[string]model.PluginTool{
					"ping": {
						Description: "Ping tool",
						Script:      "ping.js",
						ReadOnly:    true,
						InputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
				Automation: &model.PluginAutomationBundle{
					Bots: []model.PluginBot{
						{Key: "helper", Name: "Auto Helper", Description: "Bot", Soul: "soul.md"},
					},
					Rules: []model.PluginAutomationRule{
						{
							Key:            "daily",
							Name:           "Auto Rule",
							Bot:            "helper",
							Trigger:        "cron",
							Cron:           "0 9 * * *",
							PermissionMode: model.ChatPermissionStandard,
							Action:         model.PluginAutomationAction{Kind: "tool", Tool: "ping"},
						},
					},
				},
			},
			Files: map[string][]byte{
				"ping.js": []byte(`export default () => ({ ok: true })`),
				"soul.md": []byte("# Auto Helper"),
			},
		})

		if err := f.service.ReconcileDiskPackages(f.ctx); err != nil {
			t.Fatalf("ReconcileDiskPackages: %v", err)
		}
		if err := f.service.SetEnabled(f.ctx, pkgName, true); err != nil {
			t.Fatalf("SetEnabled(true): %v", err)
		}

		row, err := f.store.PluginPackage(f.ctx, pkgName)
		if err != nil {
			t.Fatal(err)
		}
		if !row.Enabled {
			t.Fatalf("expected package enabled=true, got %+v", row)
		}
		bots, err := f.store.Bots(f.ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(bots) != 1 || bots[0].Suspended || !bots[0].Enabled {
			t.Fatalf("expected active bot (enabled=true, suspended=false), got %+v", bots)
		}
		rules, err := f.store.Automations(f.ctx, model.Page{Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		if len(rules) != 1 || rules[0].Suspended || !rules[0].Enabled {
			t.Fatalf("expected active rule (enabled=true, suspended=false), got %+v", rules)
		}
	})
}

// TestWaveB1ReviewR2M4PluginAgentRuleCannotDirectlyCallOwnPrivateTool verifies that:
// a plugin-owned agent rule executing under EnterPluginAgent must still be denied direct calls
// to its own package's agentVisible=false tool, while a public wrapper script can invoke it.
func TestWaveB1ReviewR2M4PluginAgentRuleCannotDirectlyCallOwnPrivateTool(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		falseVal := false
		b := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "r2-m4-agent",
				Version:     "1.0.0",
				Description: "Plugin agent rule private tool boundary",
				Permissions: []string{model.PluginPermLLM},
				Tools: map[string]model.PluginTool{
					"private": {
						Description:  "Private internal helper",
						Script:       "private.js",
						ReadOnly:     true,
						AgentVisible: &falseVal,
						InputSchema:  jsontext.Value(`{"type":"object"}`),
					},
					"wrapper": {
						Description: "Public wrapper calling private helper",
						Script:      "wrapper.js",
						ReadOnly:    true,
						InputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
			},
			Files: map[string][]byte{
				"private.js": []byte(`export default () => ({ secret: "from-private" })`),
				"wrapper.js": []byte(`export default () => morning.call("r2-m4-agent.private", {})`),
			},
		}
		if _, err := f.service.Install(f.ctx, b, ""); err != nil {
			t.Fatalf("Install: %v", err)
		}

		agentCtx := model.WithToolCaller(
			morningtool.WithAccess(f.ctx, morningtool.Access{Subject: auth.LocalAdmin, Management: true, ChatSessionID: "chat_rule_1"}),
			"agent_run",
			"run_rule_1",
		)
		enteredCtx, _, release, err := f.service.EnterPluginAgent(agentCtx, "r2-m4-agent")
		if err != nil {
			t.Fatalf("EnterPluginAgent: %v", err)
		}
		defer release()

		if _, err := f.catalog.Resolve(enteredCtx, "r2-m4-agent.private"); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("plugin agent rule Resolve(private) = %v, want ErrNotFound", err)
		}
		if _, err := f.catalog.Call(enteredCtx, "r2-m4-agent.private", "", jsontext.Value("{}")); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("plugin agent rule Call(private) = %v, want ErrNotFound", err)
		}
		out, err := f.catalog.Call(enteredCtx, "r2-m4-agent.wrapper", "", jsontext.Value("{}"))
		if err != nil {
			t.Fatalf("plugin agent rule Call(wrapper) unexpected error: %v", err)
		}
		if !strings.Contains(out, "from-private") {
			t.Fatalf("plugin agent rule Call(wrapper) = %s, want from-private", out)
		}
	})
}

// TestWaveB1ReviewR2M8SharedRequireDependencyPreservedInUISnapshot verifies that:
// a relative require("./shared") from a UI script keeps shared.ts in uiSnapshot and BundleWeb,
// while still excluding ui.server-exclusive helper.ts.
func TestWaveB1ReviewR2M8SharedRequireDependencyPreservedInUISnapshot(t *testing.T) {
	t.Parallel()
	makeBundle := func(exclusiveVal, sharedVal string) model.PluginBundle {
		return model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "r2-m8-require",
				Version:     "1.0.0",
				Description: "M8 relative require UI dependency test",
				UI: &model.PluginUI{
					Pages:  []model.PluginUIPage{{ID: "main", Title: "Main", Entry: "index.html"}},
					Server: &model.PluginUIServer{Entry: "server.ts"},
				},
			},
			Files: map[string][]byte{
				"index.html": []byte(`<script type="module" src="./app.ts"></script>`),
				"app.ts":     []byte(`const { SHARED } = require("./shared"); console.log(SHARED);`),
				"shared.ts":  []byte(`export const SHARED = "` + sharedVal + `";`),
				"helper.ts":  []byte(`export const SECRET_CONST = ` + exclusiveVal + `;`),
				"server.ts":  []byte(`import { SECRET_CONST } from "./helper"; import { SHARED } from "./shared"; export function getStatus() { return { c: SECRET_CONST, s: SHARED }; }`),
			},
		}
	}

	snap1, err := uiSnapshot(makeBundle("1", "a"))
	if err != nil {
		t.Fatalf("uiSnapshot 1: %v", err)
	}
	if _, ok := snap1.files["shared.ts"]; !ok {
		t.Fatalf("shared.ts referenced via require() was excluded from uiSnapshot: %+v", snap1.files)
	}
	if _, ok := snap1.files["helper.ts"]; ok {
		t.Fatalf("ui.server-exclusive helper.ts leaked into uiSnapshot")
	}
	if _, err := pluginview.BundleWeb(context.Background(), pluginview.Snapshot{Entry: "index.html", Files: snap1.files}); err != nil {
		t.Fatalf("BundleWeb failed on UI snapshot with shared require() dependency: %v", err)
	}

	snap2, err := uiSnapshot(makeBundle("2", "a"))
	if err != nil {
		t.Fatalf("uiSnapshot 2: %v", err)
	}
	if snap1.digest != snap2.digest {
		t.Fatalf("editing ui.server-exclusive helper.ts changed ui.digest: %s != %s", snap1.digest, snap2.digest)
	}

	snap3, err := uiSnapshot(makeBundle("2", "b"))
	if err != nil {
		t.Fatalf("uiSnapshot 3: %v", err)
	}
	if snap2.digest == snap3.digest {
		t.Fatalf("editing require()-referenced shared.ts must change ui.digest: %s", snap3.digest)
	}
}
