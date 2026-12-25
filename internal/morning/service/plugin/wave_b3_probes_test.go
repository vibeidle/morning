package plugin

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
)

// TestWaveB3Probe2RollbackNoTriggerAndSecretSwitchModelRetention verifies Probe 2 end-to-end:
// v2 with all 3 rule kinds (agent, script, tool) + Bot + writeOnly secret -> disable rule & set Bot model ->
// roll back to v1 (additionalProperties:false, without v2 rules/Bot) -> zero trigger, NeedsConfig=false,
// zero plaintext secret across GetConfig, ViewConfig, runtime script, and script audit receipt ->
// save config once in v1 -> upgrade back to v2 -> user rule switch, Bot model, and writeOnly secret all preserved.
func TestWaveB3Probe2RollbackNoTriggerAndSecretSwitchModelRetention(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		f.service.SetAutoApprove(true)

		pkgName := "probe2-rollback"
		secretVal := "SK_PROBE2_ULTRA_SECRET_9911"
		dir := t.TempDir()

		v2Schema := jsontext.Value(`{
			"type": "object",
			"additionalProperties": false,
			"properties": {
				"apiKey": {"type": "string", "writeOnly": true},
				"region": {"type": "string", "default": "us"},
				"v2Only": {"type": "boolean"}
			}
		}`)
		v1Schema := jsontext.Value(`{
			"type": "object",
			"additionalProperties": false,
			"properties": {
				"region": {"type": "string", "default": "us"}
			}
		}`)

		v2Bundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:         pkgName,
				Version:      "2.0.0",
				Description:  "Probe 2 v2 bundle",
				Permissions:  []string{model.PluginPermLLM, model.PluginPermEventsRead},
				ConfigSchema: v2Schema,
				Config:       jsontext.Value(`{"region":"us"}`),
				UI: &model.PluginUI{
					Pages: []model.PluginUIPage{{ID: "main", Title: "Main", Entry: "index.html"}},
				},
				Tools: map[string]model.PluginTool{
					"dump": {
						Description: "Inspect effective config",
						Script:      "dump.js",
						ReadOnly:    true,
						InputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
				Automation: &model.PluginAutomationBundle{
					Bots: []model.PluginBot{{Key: "helper", Name: "Helper Bot", Soul: "soul.md"}},
					Rules: []model.PluginAutomationRule{
						{
							Key:            "r_agent",
							Name:           "Agent Rule",
							Bot:            "helper",
							Trigger:        "manual",
							PermissionMode: model.ChatPermissionStandard,
							Action:         model.PluginAutomationAction{Kind: "agent", Prompt: "Summarize"},
						},
						{
							Key:            "r_script",
							Name:           "Script Rule",
							Trigger:        "manual",
							PermissionMode: model.ChatPermissionStandard,
							Action:         model.PluginAutomationAction{Kind: "script", Script: "rule.js"},
						},
						{
							Key:            "r_tool",
							Name:           "Tool Rule",
							Trigger:        "manual",
							PermissionMode: model.ChatPermissionStandard,
							Action:         model.PluginAutomationAction{Kind: "tool", Tool: "dump", Input: jsontext.Value(`{}`)},
						},
					},
				},
			},
			Files: map[string][]byte{
				"index.html": []byte("<h1>v2</h1>"),
				"soul.md":    []byte("# Helper v2"),
				"dump.js":    []byte(`export default () => ({ keys: Object.keys(morning.context.config).sort(), cfg: morning.context.config })`),
				"rule.js":    []byte(`export default () => ({ ok: true })`),
			},
		}

		sourceFixtureDirectory(t, dir, v2Bundle)
		if _, err := f.service.InstallSource(f.ctx, dir); err != nil {
			t.Fatalf("install v2: %v", err)
		}
		if _, err := f.service.SetConfig(f.ctx, pkgName, jsontext.Value(`{"apiKey":"`+secretVal+`","region":"eu","v2Only":true}`), false); err != nil {
			t.Fatalf("SetConfig v2: %v", err)
		}

		botsV2, err := f.store.Bots(f.ctx, nil)
		if err != nil || len(botsV2) != 1 {
			t.Fatalf("expected 1 plugin bot, got %+v err=%v", botsV2, err)
		}
		botID := botsV2[0].ID
		if _, err := f.store.UpdateBot(f.ctx, botID, map[string]any{"model": "custom-probe2-model"}); err != nil {
			t.Fatalf("UpdateBot model: %v", err)
		}

		toolRuleRow, err := f.store.AutomationByDedupKey(f.ctx, model.PluginAutomationDedupKey(pkgName, "r_tool"))
		if err != nil {
			t.Fatalf("AutomationByDedupKey(r_tool): %v", err)
		}
		if err := f.store.UpdateAutomation(f.ctx, toolRuleRow.ID, map[string]any{"enabled": false}); err != nil {
			t.Fatalf("disable r_tool: %v", err)
		}

		v1Bundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:         pkgName,
				Version:      "1.0.0",
				Description:  "Probe 2 v1 rollback bundle",
				ConfigSchema: v1Schema,
				Config:       jsontext.Value(`{"region":"us"}`),
				UI: &model.PluginUI{
					Pages: []model.PluginUIPage{{ID: "main", Title: "Main", Entry: "index.html"}},
				},
				Tools: map[string]model.PluginTool{
					"dump": {
						Description: "Inspect effective config",
						Script:      "dump.js",
						ReadOnly:    true,
						InputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
			},
			Files: map[string][]byte{
				"index.html": []byte("<h1>v1</h1>"),
				"dump.js":    []byte(`export default () => ({ keys: Object.keys(morning.context.config).sort(), cfg: morning.context.config })`),
			},
		}
		sourceFixtureDirectory(t, dir, v1Bundle)
		if _, err := f.service.InstallSourceWithOptions(f.ctx, dir, model.PluginInstallSourceOptions{Overwrite: true}); err != nil {
			t.Fatalf("rollback to v1: %v", err)
		}

		detailV1, err := f.service.GetPluginDetail(f.ctx, pkgName)
		if err != nil {
			t.Fatalf("GetPluginDetail v1: %v", err)
		}
		if detailV1.Summary.NeedsConfig {
			t.Fatalf("rolled-back v1 must not enter NeedsConfig=true: %+v", detailV1.Summary)
		}

		botV1, err := f.store.Bot(f.ctx, botID)
		if err != nil || !botV1.Suspended || botV1.Enabled {
			t.Fatalf("removed bot on v1 rollback must be suspended: %+v err=%v", botV1, err)
		}
		for _, ruleKey := range []string{"r_agent", "r_script", "r_tool"} {
			row, rErr := f.store.AutomationByDedupKey(f.ctx, model.PluginAutomationDedupKey(pkgName, ruleKey))
			if rErr != nil || !row.Suspended {
				t.Fatalf("removed rule %s must be suspended on rollback: row=%+v err=%v", ruleKey, row, rErr)
			}
			var spec model.AutomationTemplateSpec
			if err := json.Unmarshal(row.TemplateSpecJSON.Bytes(), &spec); err != nil {
				t.Fatalf("decode spec %s: %v", ruleKey, err)
			}
			if _, err := f.service.ResolvePluginAutomation(f.ctx, pkgName, row.ID, spec); err == nil {
				t.Fatalf("removed rule %s must not resolve/trigger on v1 rollback", ruleKey)
			}
		}

		cfgV1, err := f.service.GetConfig(f.ctx, pkgName)
		if err != nil {
			t.Fatalf("GetConfig v1: %v", err)
		}
		if strings.Contains(string(cfgV1.Config), secretVal) || strings.Contains(string(cfgV1.Config), "apiKey") {
			t.Fatalf("GetConfig v1 leaked old secret: %s", cfgV1.Config)
		}

		viewCfgV1, err := f.service.ViewConfig(fixtureAdmin(t), pkgName)
		if err != nil {
			t.Fatalf("ViewConfig v1: %v", err)
		}
		viewCfgBytes, _ := json.Marshal(viewCfgV1)
		if strings.Contains(string(viewCfgBytes), secretVal) || strings.Contains(string(viewCfgBytes), "apiKey") {
			t.Fatalf("ViewConfig v1 leaked old secret: %s", string(viewCfgBytes))
		}

		snapV1, err := f.service.Accept(f.ctx, pkgName+".dump", jsontext.Value(`{}`))
		if err != nil {
			t.Fatalf("Accept dump v1: %v", err)
		}
		runV1, err := f.service.Run(f.ctx, snapV1, nil)
		if err != nil {
			t.Fatalf("Run dump v1: %v", err)
		}
		if strings.Contains(string(runV1.Output), secretVal) || strings.Contains(string(runV1.Output), "apiKey") {
			t.Fatalf("runtime script v1 leaked old secret: %s", runV1.Output)
		}
		receiptV1, err := f.runtime.ScriptReceipt(f.ctx, runV1.ReceiptID)
		if err != nil {
			t.Fatalf("ScriptReceipt v1: %v", err)
		}
		if strings.Contains(string(receiptV1), secretVal) {
			t.Fatalf("script audit receipt v1 leaked old secret: %s", receiptV1)
		}

		if _, err := f.service.SetConfig(f.ctx, pkgName, jsontext.Value(`{"region":"ap"}`), false); err != nil {
			t.Fatalf("SetConfig in v1: %v", err)
		}

		sourceFixtureDirectory(t, dir, v2Bundle)
		if _, err := f.service.InstallSourceWithOptions(f.ctx, dir, model.PluginInstallSourceOptions{Overwrite: true}); err != nil {
			t.Fatalf("upgrade back to v2: %v", err)
		}

		botBack, err := f.store.Bot(f.ctx, botID)
		if err != nil || botBack.Suspended || !botBack.Enabled || botBack.Model != "custom-probe2-model" {
			t.Fatalf("bot model/active state not preserved after upgrade back to v2: %+v err=%v", botBack, err)
		}
		toolRuleBack, err := f.store.AutomationByDedupKey(f.ctx, model.PluginAutomationDedupKey(pkgName, "r_tool"))
		if err != nil || toolRuleBack.Suspended || toolRuleBack.Enabled {
			t.Fatalf("user disabled switch on r_tool not preserved after upgrade back to v2: %+v err=%v", toolRuleBack, err)
		}
		agentRuleBack, err := f.store.AutomationByDedupKey(f.ctx, model.PluginAutomationDedupKey(pkgName, "r_agent"))
		if err != nil || agentRuleBack.Suspended || !agentRuleBack.Enabled {
			t.Fatalf("r_agent should be active after upgrade back to v2: %+v err=%v", agentRuleBack, err)
		}

		snapBack, err := f.service.Accept(f.ctx, pkgName+".dump", jsontext.Value(`{}`))
		if err != nil {
			t.Fatalf("Accept dump v2: %v", err)
		}
		runBack, err := f.service.Run(f.ctx, snapBack, nil)
		if err != nil {
			t.Fatalf("Run dump v2: %v", err)
		}
		if !strings.Contains(string(runBack.Output), secretVal) || !strings.Contains(string(runBack.Output), `"region":"ap"`) || !strings.Contains(string(runBack.Output), `"v2Only":true`) {
			t.Fatalf("upgraded v2 runtime config did not restore preserved keys: %s", runBack.Output)
		}
		cfgBack, err := f.service.GetConfig(f.ctx, pkgName)
		if err != nil {
			t.Fatalf("GetConfig v2: %v", err)
		}
		if strings.Contains(string(cfgBack.Config), secretVal) {
			t.Fatalf("GetConfig v2 must mask writeOnly apiKey: %s", cfgBack.Config)
		}
	})
}

// TestWaveB3Probe4And6Corners covers remaining Probe 4 & Probe 6 edge cases:
//   - Probe 4: response body at exact 1 MiB - 1 B succeeds cleanly;
//   - Probe 6: uninstalling an auto-discovered managed local plugin deletes its plugins/<name> directory;
//   - Probe 6: pinned HTTP(S) version (#2.0.0) reports state="pinned" with zero HTTP requests,
//     and #beta channel tracks 200 -> 304 without re-downloading archives;
//   - Probe 6: ui.server export matrix rejects default-only modules at bundle time and rejects non-function exports at call time.
func TestWaveB3Probe4And6Corners(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		f.service.SetAutoApprove(true)

		defaultOnly := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "srv-default-only",
				Description: "Invalid ui.server with only default export",
				UI: &model.PluginUI{
					Pages:  []model.PluginUIPage{{ID: "main", Title: "Main", Entry: "index.html"}},
					Server: &model.PluginUIServer{Entry: "server.js"},
				},
			},
			Files: map[string][]byte{
				"index.html": []byte("<h1>Hi</h1>"),
				"server.js":  []byte(`export default function onlyDefault() { return { ok: true }; }`),
			},
		}
		if _, err := bundleBackend(t.Context(), defaultOnly); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("ui.server default-only err = %v, want ErrInvalidArgument", err)
		}

		nonFnPkg := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "srv-nonfn",
				Version:     "1.0.0",
				Description: "Non-function ui.server export",
				UI: &model.PluginUI{
					Pages:  []model.PluginUIPage{{ID: "main", Title: "Main", Entry: "index.html"}},
					Server: &model.PluginUIServer{Entry: "server.js"},
				},
			},
			Files: map[string][]byte{
				"index.html": []byte("<h1>Hi</h1>"),
				"server.js":  []byte(`export const notAFunction = 42; export function okFn() { return { ok: true }; }`),
			},
		}
		if _, err := f.service.Install(f.ctx, nonFnPkg, ""); err != nil {
			t.Fatalf("Install srv-nonfn: %v", err)
		}
		if out, err := f.service.CallView(f.ctx, "srv-nonfn", "okFn", "", jsontext.Value(`{}`)); err != nil || !strings.Contains(out, `"ok":true`) {
			t.Fatalf("CallView okFn = %q err=%v", out, err)
		}
		if _, err := f.service.CallView(f.ctx, "srv-nonfn", "notAFunction", "", jsontext.Value(`{}`)); err == nil {
			t.Fatal("CallView on non-function export must return an error")
		}

		localDir := filepath.Join(f.service.directory, "auto-delete-local")
		if err := os.MkdirAll(localDir, 0o755); err != nil {
			t.Fatal(err)
		}
		sourceFixtureDirectory(t, localDir, model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "auto-delete-local",
				Description: "Auto-discovered local plugin without version",
				UI:          &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Title: "Local", Entry: "index.html"}}},
			},
			Files: map[string][]byte{"index.html": []byte("<h1>Local</h1>")},
		})
		if err := f.service.ReconcileDiskPackages(f.ctx); err != nil {
			t.Fatalf("ReconcileDiskPackages: %v", err)
		}
		if err := f.service.Uninstall(f.ctx, "auto-delete-local"); err != nil {
			t.Fatalf("Uninstall auto-delete-local: %v", err)
		}
		if _, err := os.Stat(localDir); !os.IsNotExist(err) {
			t.Fatalf("expected managed local dir deleted on uninstall, stat err=%v", err)
		}

		v1Bundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "chan-state",
				Version:     "1.0.0",
				Description: "v1",
				Permissions: []string{model.PluginPermNet},
				Tools: map[string]model.PluginTool{
					"fetch_minus1": {Description: "Fetch 1 MiB - 1 B", Script: "f.js", ReadOnly: true, InputSchema: jsontext.Value(`{"type":"object"}`)},
				},
			},
			Files: map[string][]byte{"f.js": []byte(`export default input => { const r = morning.http.fetch(input.url); return { ok: r.ok, len: r.body.length }; }`)},
		}
		betaBundle := v1Bundle
		betaBundle.Manifest.Version = "2.0.0-beta.1"
		betaBundle.Manifest.Description = "beta"

		v1Tar := buildTestTarGz(t, "", v1Bundle, 0)
		betaTar := buildTestTarGz(t, "", betaBundle, 0)

		var (
			mu           sync.Mutex
			manifestHits atomic.Int32
			notModHits   atomic.Int32
			archiveHits  atomic.Int32
			etagVal      = `"chan-etag-1"`
		)
		var srv *httptest.Server
		srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/minus-1":
				_, _ = w.Write([]byte(strings.Repeat("Z", maxHTTPFetchResponseBytes-1)))
			case "/manifest.json":
				manifestHits.Add(1)
				mu.Lock()
				curETag := etagVal
				mu.Unlock()
				if r.Header.Get("If-None-Match") == curETag {
					notModHits.Add(1)
					w.Header().Set("ETag", curETag)
					w.WriteHeader(http.StatusNotModified)
					return
				}
				w.Header().Set("ETag", curETag)
				w.Header().Set("Content-Type", "application/json")
				doc := ReleaseManifestV1{
					SchemaVersion: 1,
					Name:          "chan-state",
					Channels:      map[string]string{"latest": "1.0.0", "beta": "2.0.0-beta.1"},
					Versions: []ReleaseManifestVersion{
						{Version: "2.0.0-beta.1", Archive: ReleaseManifestArchive{URL: srv.URL + "/beta.tar.gz", Integrity: ComputeSRI256(betaTar)}},
						{Version: "1.0.0", Archive: ReleaseManifestArchive{URL: srv.URL + "/v1.tar.gz", Integrity: ComputeSRI256(v1Tar)}},
					},
				}
				rawDoc, _ := json.Marshal(doc)
				_, _ = w.Write(rawDoc)
			case "/v1.tar.gz":
				archiveHits.Add(1)
				_, _ = w.Write(v1Tar)
			case "/beta.tar.gz":
				archiveHits.Add(1)
				_, _ = w.Write(betaTar)
			default:
				_, _ = io.WriteString(w, "ok")
			}
		}))
		defer srv.Close()

		tr := newPluginHTTPTransport()
		tr.Proxy = nil
		f.service.sources.transport = tr
		f.service.httpFetchTransport = tr

		manifestURL := srv.URL + "/manifest.json"
		if _, err := f.service.InstallSource(f.ctx, manifestURL+"#1.0.0"); err != nil {
			t.Fatalf("InstallSource pinned #1.0.0: %v", err)
		}

		snap, err := f.service.Accept(f.ctx, "chan-state.fetch_minus1", raw(t, map[string]any{"url": srv.URL + "/minus-1"}))
		if err != nil {
			t.Fatalf("Accept fetch_minus1: %v", err)
		}
		res, err := f.service.Run(f.ctx, snap, nil)
		if err != nil {
			t.Fatalf("Run fetch_minus1: %v", err)
		}
		var out struct {
			OK  bool `json:"ok"`
			Len int  `json:"len"`
		}
		if err := json.Unmarshal(res.Output, &out); err != nil || !out.OK || out.Len != maxHTTPFetchResponseBytes-1 {
			t.Fatalf("1 MiB - 1 B fetch output = %s err=%v", res.Output, err)
		}

		hitsBeforePinned := manifestHits.Load()
		uPinned, err := f.service.CheckUpdates(f.ctx)
		if err != nil || uPinned["chan-state"].State != "pinned" || manifestHits.Load() != hitsBeforePinned {
			t.Fatalf("pinned CheckUpdates = %+v manifestHits delta=%d err=%v", uPinned, manifestHits.Load()-hitsBeforePinned, err)
		}

		swBeta, err := f.service.SwitchPluginVersion(f.ctx, "chan-state", model.PluginSwitchVersionOptions{Target: "beta"})
		if err != nil || !swBeta.Switched || swBeta.SourceSpec != manifestURL+"#beta" {
			t.Fatalf("SwitchPluginVersion(beta) = %+v err=%v", swBeta, err)
		}
		archBeforeBetaCheck := archiveHits.Load()
		uBeta200, err := f.service.CheckUpdates(f.ctx)
		if err != nil || uBeta200["chan-state"].State != "current" || archiveHits.Load() != archBeforeBetaCheck {
			t.Fatalf("beta 200 check = %+v archDelta=%d err=%v", uBeta200, archiveHits.Load()-archBeforeBetaCheck, err)
		}
		notModBefore := notModHits.Load()
		uBeta304, err := f.service.CheckUpdates(f.ctx)
		if err != nil || uBeta304["chan-state"].State != "current" || notModHits.Load() <= notModBefore || archiveHits.Load() != archBeforeBetaCheck {
			t.Fatalf("beta 304 check = %+v notMod=%d archDelta=%d err=%v", uBeta304, notModHits.Load()-notModBefore, archiveHits.Load()-archBeforeBetaCheck, err)
		}
	})
}
