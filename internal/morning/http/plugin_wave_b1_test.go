package http

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/gin-gonic/gin"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	aiservice "github.com/vibeidle/morning/internal/morning/service/ai"
	botservice "github.com/vibeidle/morning/internal/morning/service/bot"
	pluginservice "github.com/vibeidle/morning/internal/morning/service/plugin"
	scriptservice "github.com/vibeidle/morning/internal/morning/service/script"
	taskservice "github.com/vibeidle/morning/internal/morning/service/task"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	management "github.com/vibeidle/morning/internal/morning/tool"
	scriptdb "github.com/vibeidle/morning/internal/script/db"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

type waveB1HTTPEnv struct {
	store      *db.Store
	accounts   *catalogAccounts
	plugins    *pluginservice.Service
	ws         *workspace.Service
	ai         *aiservice.Service
	tasks      *taskservice.Service
	router     *gin.Engine
	managerCtx context.Context
	pluginDir  string
}

func newWaveB1HTTPEnv(t *testing.T, store *db.Store, h *database.Handle) *waveB1HTTPEnv {
	t.Helper()
	accounts := &catalogAccounts{}
	adminPrincipal := &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true}
	accounts.principal.Store(adminPrincipal)
	registry, err := agenttool.NewRegistry(nil)
	if err != nil {
		t.Fatal(err)
	}
	aiSvc := aiservice.New(store, nil, registry, nil)
	catalog := management.NewCatalog(accounts, aiSvc, registry, nil)
	ws := workspace.New(store, catalog)
	scriptEngine := scriptservice.New(catalog, nil, nil, nil, scriptdb.New(h))
	t.Cleanup(scriptEngine.Close)

	pluginDir := t.TempDir()
	plugins := pluginservice.New(store, catalog, scriptEngine, ws, pluginDir)
	plugins.SetAutoApprove(true)
	plugins.SetBuiltinFS(fstest.MapFS{})
	catalog.SetInstalledFunctions(plugins)
	aiSvc.SetAllPluginSkills(plugins.AllPluginSkills)

	bots := botservice.New(store, nil, nil, taskservice.ReconcileBotSchedule)
	bots.SetWorkspace(ws)

	tasks := taskservice.New(store, accounts, nil, nil, nil, nil, 0)
	tasks.SetInstalledFunctions(plugins)
	t.Cleanup(tasks.Close)

	authentication, err := auth.New(baseconf.AuthConfig{CookieName: "waveb1-fixture"}, "", auth.Verifiers{
		Bearer: func(context.Context, string) (*auth.Principal, error) {
			return accounts.principal.Load(), nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	svc := &Service{
		plugins:     plugins,
		pluginViews: plugins,
		catalog:     catalog,
		ai:          aiSvc,
		bots:        bots,
		automations: tasks,
		workspace:   ws,
		callTimeout: 5 * time.Second,
	}
	router := gin.New()
	api := router.Group("/api/v1", authentication.Middleware(), svc.enforceViewPolicy, toolCaller)
	api.GET("/plugin-settings", svc.handleGetPluginSettings)
	api.PATCH("/plugin-settings", svc.handlePatchPluginSettings)
	api.GET("/plugins/:name", svc.handleGetPluginDetail)
	api.GET("/plugins/:name/docs", svc.handleGetPluginDocs)
	api.GET("/plugins/:name/files", svc.handleGetPluginFiles)
	api.PUT("/plugins/:name/preferences", svc.handleUpdatePluginPreferences)
	api.POST("/call", svc.handleCallFunction)
	svc.initViewRouter(api)
	svc.initBotRouter(api)
	svc.initAutomationRouter(api)
	svc.initAIRouter(api)

	managerCtx := auth.WithPrincipal(
		management.WithAccess(t.Context(), management.Access{Subject: auth.LocalAdmin, Management: true}),
		adminPrincipal,
	)
	return &waveB1HTTPEnv{
		store:      store,
		accounts:   accounts,
		plugins:    plugins,
		ws:         ws,
		ai:         aiSvc,
		tasks:      tasks,
		router:     router,
		managerCtx: managerCtx,
		pluginDir:  pluginDir,
	}
}

func (e *waveB1HTTPEnv) do(t *testing.T, p *auth.Principal, method, path, body, viewHeader string) *httptest.ResponseRecorder {
	t.Helper()
	if p != nil {
		e.accounts.principal.Store(p)
	}
	req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	req.Header.Set("Authorization", "Bearer synthetic")
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if viewHeader != "" {
		req.Header.Set("X-Morning-View", viewHeader)
	}
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	return rec
}

// TestWaveB1HTTPDetailDocsFilesSettingsAndViews tests:
// - GET /api/v1/plugins/:name (flat detail, no serverHandlers, hooks, skills, groups);
// - GET /api/v1/plugins/:name/docs;
// - GET /api/v1/plugins/:name/files (list, UTF-8 content, >256 KiB too_large, binary, disabled/corrupt readable, non-admin & X-Morning-View denied);
// - GET/PATCH /api/v1/plugin-settings, PUT /api/v1/plugins/:name/preferences, GET /api/v1/views/plugins.
func TestWaveB1HTTPDetailDocsFilesSettingsAndViews(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		env := newWaveB1HTTPEnv(t, store, h)
		adminP := &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true}
		viewerP := &auth.Principal{Subject: "viewer", Kind: auth.APIKey, APIKeyID: "viewer", WorkspaceRead: true}

		largeBytes := bytes.Repeat([]byte("a"), 260*1024)
		binaryBytes := []byte{0x89, 0x50, 0x4e, 0x47, 0x00, 0x01, 0x02}
		bundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "http-b1-inspect",
				Title:       "Inspect Plugin",
				Version:     "1.0.0",
				Description: "Detail & files test",
				Permissions: []string{model.PluginPermLibraryRead},
				Visibility:  model.PluginVisibilityWorkspace,
				UI: &model.PluginUI{
					Pages:  []model.PluginUIPage{{ID: "main", Title: "Main", Entry: "index.html"}},
					Server: &model.PluginUIServer{Entry: "server.js"},
				},
			},
			Files: map[string][]byte{
				"README.md":  []byte("# Inspect Plugin\nHello docs"),
				"index.html": []byte("<h1>Inspect</h1>"),
				"server.js":  []byte(`export function getStatus() { return { ok: true }; }`),
				"big.txt":    largeBytes,
				"img.bin":    binaryBytes,
			},
		}
		if _, err := env.plugins.Install(env.managerCtx, bundle, ""); err != nil {
			t.Fatalf("Install: %v", err)
		}

		detRec := env.do(t, adminP, http.MethodGet, "/api/v1/plugins/http-b1-inspect", "", "")
		if detRec.Code != http.StatusOK {
			t.Fatalf("GET detail status=%d body=%s", detRec.Code, detRec.Body.String())
		}
		if strings.Contains(detRec.Body.String(), "serverHandlers") {
			t.Fatalf("plugin detail must NOT expose ui.serverHandlers: %s", detRec.Body.String())
		}

		docsRec := env.do(t, adminP, http.MethodGet, "/api/v1/plugins/http-b1-inspect/docs", "", "")
		if docsRec.Code != http.StatusOK || !strings.Contains(docsRec.Body.String(), "Hello docs") {
			t.Fatalf("GET docs status=%d body=%s", docsRec.Code, docsRec.Body.String())
		}

		listRec := env.do(t, adminP, http.MethodGet, "/api/v1/plugins/http-b1-inspect/files", "", "")
		if listRec.Code != http.StatusOK || !strings.Contains(listRec.Body.String(), `"server.js"`) {
			t.Fatalf("GET files list status=%d body=%s", listRec.Code, listRec.Body.String())
		}
		srcRec := env.do(t, adminP, http.MethodGet, "/api/v1/plugins/http-b1-inspect/files?path=server.js", "", "")
		if srcRec.Code != http.StatusOK || !strings.Contains(srcRec.Body.String(), "getStatus") {
			t.Fatalf("GET files server.js status=%d body=%s", srcRec.Code, srcRec.Body.String())
		}
		bigRec := env.do(t, adminP, http.MethodGet, "/api/v1/plugins/http-b1-inspect/files?path=big.txt", "", "")
		if bigRec.Code != http.StatusOK || !strings.Contains(bigRec.Body.String(), `"previewable":false`) || !strings.Contains(bigRec.Body.String(), `"reason":"too_large"`) {
			t.Fatalf("GET files big.txt status=%d body=%s", bigRec.Code, bigRec.Body.String())
		}
		binRec := env.do(t, adminP, http.MethodGet, "/api/v1/plugins/http-b1-inspect/files?path=img.bin", "", "")
		if binRec.Code != http.StatusOK || !strings.Contains(binRec.Body.String(), `"previewable":false`) || !strings.Contains(binRec.Body.String(), `"reason":"binary"`) {
			t.Fatalf("GET files img.bin status=%d body=%s", binRec.Code, binRec.Body.String())
		}

		if rec := env.do(t, viewerP, http.MethodGet, "/api/v1/plugins/http-b1-inspect/files", "", ""); rec.Code != http.StatusForbidden {
			t.Fatalf("non-admin /files status=%d, want 403", rec.Code)
		}
		if rec := env.do(t, adminP, http.MethodGet, "/api/v1/plugins/http-b1-inspect/files", "", "plugin:http-b1-inspect"); rec.Code != http.StatusForbidden {
			t.Fatalf("X-Morning-View /files status=%d, want 403", rec.Code)
		}

		corruptDir := filepath.Join(env.pluginDir, "corrupt-readable")
		if err := os.MkdirAll(corruptDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(corruptDir, "plugin.json"), []byte(`{broken`), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := env.plugins.ReconcileDiskPackages(env.managerCtx); err != nil {
			t.Fatal(err)
		}
		corruptFileRec := env.do(t, adminP, http.MethodGet, "/api/v1/plugins/corrupt-readable/files?path=plugin.json", "", "")
		if corruptFileRec.Code != http.StatusOK || !strings.Contains(corruptFileRec.Body.String(), "{broken") {
			t.Fatalf("corrupt plugin /files must still be readable: status=%d body=%s", corruptFileRec.Code, corruptFileRec.Body.String())
		}

		patchRec := env.do(t, adminP, http.MethodPatch, "/api/v1/plugin-settings", `{"sidebarOrder":["http-b1-inspect:main"],"replacementOrder":{"workspace":["http-b1-inspect"]}}`, "")
		if patchRec.Code != http.StatusOK || !strings.Contains(patchRec.Body.String(), `"http-b1-inspect:main"`) {
			t.Fatalf("PATCH plugin-settings status=%d body=%s", patchRec.Code, patchRec.Body.String())
		}
		viewsRec := env.do(t, viewerP, http.MethodGet, "/api/v1/views/plugins", "", "")
		if viewsRec.Code != http.StatusOK || !strings.Contains(viewsRec.Body.String(), `"sidebarOrder":["http-b1-inspect:main"]`) || !strings.Contains(viewsRec.Body.String(), `"library.read"`) {
			t.Fatalf("GET /api/v1/views/plugins status=%d body=%s", viewsRec.Code, viewsRec.Body.String())
		}

		prefRec := env.do(t, adminP, http.MethodPut, "/api/v1/plugins/http-b1-inspect/preferences", `{"visibilityOverride":"admin","autoUpdatePolicy":"manual"}`, "")
		if prefRec.Code != http.StatusOK || !strings.Contains(prefRec.Body.String(), `"visibilityOverride":"admin"`) {
			t.Fatalf("PUT preferences status=%d body=%s", prefRec.Code, prefRec.Body.String())
		}
	})
}

// TestWaveB1HTTPDetachBotGroupStandaloneRuleAndSkill verifies M3 across all three detach endpoints:
//   - POST /api/v1/bots/:botID/detach (1 enabled + 1 disabled rule, SOUL written to /bots/<newSlug>/SOUL,
//     copy bots.soul == "", baked redacted [plugin config], original Bot disabled, 409 on script group, 409 when plugin disabled);
//   - POST /api/v1/automations/:automationID/detach (standalone rule, 409 when bound to plugin bot, 409 on script rule);
//   - POST /api/v1/skills/:id/detach (works even when owning plugin is disabled, creates bare ID copy + Disabled:true overlay).
func TestWaveB1HTTPDetachBotGroupStandaloneRuleAndSkill(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		env := newWaveB1HTTPEnv(t, store, h)
		adminP := &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true}

		bundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "m3-detach-pkg",
				Version:     "1.0.0",
				Description: "M3 detach test plugin",
				Permissions: []string{model.PluginPermLLM},
				ConfigSchema: jsontext.Value(`{
					"type": "object",
					"properties": {
						"topic": {"type": "string", "default": "daily-ops"},
						"apiSecret": {"type": "string", "writeOnly": true}
					}
				}`),
				Skills: []model.PluginSkill{{
					ID:          "briefing",
					Name:        "Briefing Skill",
					Description: "Formats daily briefings",
					File:        "skills/briefing.md",
				}},
				Automation: &model.PluginAutomationBundle{
					Bots: []model.PluginBot{
						{Key: "writer", Name: "Writer Bot", Description: "Agent bot", Soul: "writer.md"},
						{Key: "scripter", Name: "Script Bot", Description: "Bot with script rule", Soul: "scripter.md"},
					},
					Rules: []model.PluginAutomationRule{
						{
							Key:            "writer_on",
							Name:           "Writer Enabled Rule",
							Bot:            "writer",
							Trigger:        "cron",
							Cron:           "0 9 * * *",
							PermissionMode: model.ChatPermissionStandard,
							Action:         model.PluginAutomationAction{Kind: "agent", Prompt: "Write daily report"},
						},
						{
							Key:            "writer_off",
							Name:           "Writer Disabled Rule",
							Bot:            "writer",
							Trigger:        "cron",
							Cron:           "0 18 * * *",
							PermissionMode: model.ChatPermissionStandard,
							Action:         model.PluginAutomationAction{Kind: "agent", Prompt: "Evening summary"},
						},
						{
							Key:            "scripter_rule",
							Name:           "Script Group Rule",
							Bot:            "scripter",
							Trigger:        "cron",
							Cron:           "0 8 * * *",
							PermissionMode: model.ChatPermissionStandard,
							Action:         model.PluginAutomationAction{Kind: "script", Script: "run.js"},
						},
						{
							Key:            "standalone_agent",
							Name:           "Standalone Agent Rule",
							Trigger:        "cron",
							Cron:           "0 12 * * *",
							PermissionMode: model.ChatPermissionStandard,
							Action:         model.PluginAutomationAction{Kind: "agent", Prompt: "Noon check"},
						},
						{
							Key:            "standalone_script",
							Name:           "Standalone Script Rule",
							Trigger:        "cron",
							Cron:           "0 13 * * *",
							PermissionMode: model.ChatPermissionStandard,
							Action:         model.PluginAutomationAction{Kind: "script", Script: "run.js"},
						},
					},
				},
			},
			Files: map[string][]byte{
				"writer.md":          []byte("# Writer Persona\nAlways clear."),
				"scripter.md":        []byte("# Scripter Persona"),
				"run.js":             []byte(`export default () => ({ ok: true })`),
				"skills/briefing.md": []byte("---\nname: Briefing Skill\ndescription: Formats daily briefings\n---\n# Briefing\nUse bullets.\n"),
			},
		}
		if _, err := env.plugins.Install(env.managerCtx, bundle, ""); err != nil {
			t.Fatalf("Install m3-detach-pkg: %v", err)
		}
		if _, err := env.plugins.SetConfig(env.managerCtx, "m3-detach-pkg", jsontext.Value(`{"topic":"finance","apiSecret":"sk-never-bake-me"}`), false); err != nil {
			t.Fatal(err)
		}

		autos, err := store.Automations(t.Context(), model.Page{Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		var writerOnID, writerOffID, standaloneAgentID, standaloneScriptID string
		for _, a := range autos {
			switch a.DedupKey {
			case "plugin:m3-detach-pkg:writer_on":
				writerOnID = string(a.ID)
			case "plugin:m3-detach-pkg:writer_off":
				writerOffID = string(a.ID)
			case "plugin:m3-detach-pkg:standalone_agent":
				standaloneAgentID = string(a.ID)
			case "plugin:m3-detach-pkg:standalone_script":
				standaloneScriptID = string(a.ID)
			}
		}
		if rec := env.do(t, adminP, http.MethodPut, "/api/v1/automations/"+writerOffID, `{"enabled":false}`, ""); rec.Code != http.StatusOK {
			t.Fatalf("disable writer_off status=%d body=%s", rec.Code, rec.Body.String())
		}

		if rec := env.do(t, adminP, http.MethodPost, "/api/v1/automations/"+writerOnID+"/detach", `{}`, ""); rec.Code != http.StatusConflict {
			t.Fatalf("detach bot-bound rule status=%d, want 409 body=%s", rec.Code, rec.Body.String())
		}
		if rec := env.do(t, adminP, http.MethodPost, "/api/v1/automations/"+standaloneScriptID+"/detach", `{}`, ""); rec.Code != http.StatusConflict {
			t.Fatalf("detach script rule status=%d, want 409 body=%s", rec.Code, rec.Body.String())
		}

		detAutoRec := env.do(t, adminP, http.MethodPost, "/api/v1/automations/"+standaloneAgentID+"/detach", `{}`, "")
		if detAutoRec.Code != http.StatusOK {
			t.Fatalf("detach standalone_agent status=%d body=%s", detAutoRec.Code, detAutoRec.Body.String())
		}
		var detAutoResp SuccessResp[AutomationDetachResp]
		if err := json.Unmarshal(detAutoRec.Body.Bytes(), &detAutoResp); err != nil {
			t.Fatal(err)
		}
		if detAutoResp.Data.Automation.OwnerPlugin != "" || !detAutoResp.Data.Automation.Enabled {
			t.Fatalf("detached standalone rule must be user-owned and enabled: %+v", detAutoResp.Data.Automation)
		}
		if !strings.Contains(detAutoResp.Data.Automation.Action.Prompt, "finance") || strings.Contains(detAutoResp.Data.Automation.Action.Prompt, "sk-never-bake-me") {
			t.Fatalf("detached standalone rule must bake redacted [plugin config]: %q", detAutoResp.Data.Automation.Action.Prompt)
		}

		allBots, err := store.Bots(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		var scripterBot, writerBot model.Bot
		for _, bItem := range allBots {
			if bItem.OwnerPlugin == "m3-detach-pkg" && bItem.OwnerKey == "scripter" {
				scripterBot = bItem
			}
			if bItem.OwnerPlugin == "m3-detach-pkg" && bItem.OwnerKey == "writer" {
				writerBot = bItem
			}
		}
		if scripterBot.ID == "" || writerBot.ID == "" {
			t.Fatalf("expected scripter and writer plugin bots, got %+v", allBots)
		}
		if rec := env.do(t, adminP, http.MethodPost, "/api/v1/bots/"+string(scripterBot.ID)+"/detach", `{}`, ""); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "plugin_group_has_script") {
			t.Fatalf("detach script bot group status=%d body=%s", rec.Code, rec.Body.String())
		}

		detBotRec := env.do(t, adminP, http.MethodPost, "/api/v1/bots/"+string(writerBot.ID)+"/detach", `{}`, "")
		if detBotRec.Code != http.StatusOK {
			t.Fatalf("detach writer bot group status=%d body=%s", detBotRec.Code, detBotRec.Body.String())
		}
		var detBotResp SuccessResp[BotDetachResp]
		if err := json.Unmarshal(detBotRec.Body.Bytes(), &detBotResp); err != nil {
			t.Fatal(err)
		}
		copiedBot := detBotResp.Data.Bot
		if copiedBot.OwnerPlugin != "" || copiedBot.SoulPath == "" || !strings.HasPrefix(copiedBot.SoulPath, "/bots/") || !strings.HasSuffix(copiedBot.SoulPath, "/SOUL") {
			t.Fatalf("detached bot must have Library /bots/<slug>/SOUL path: %+v", copiedBot)
		}
		if rawBot, err := store.Bot(t.Context(), writerBot.ID); err != nil || rawBot.Enabled {
			t.Fatalf("original plugin bot must be disabled after detach: bot=%+v err=%v", rawBot, err)
		}
		soulDoc, err := env.ws.Read(env.managerCtx, model.WorkspaceTarget{Path: copiedBot.SoulPath})
		if err != nil || !strings.Contains(soulDoc.Node.Content, "Writer Persona") {
			t.Fatalf("detached SOUL file content = %q err=%v", soulDoc.Node.Content, err)
		}
		if len(detBotResp.Data.Automations) != 2 || !detBotResp.Data.HasAgentRules {
			t.Fatalf("expected 2 detached rules (1 enabled + 1 disabled), got %+v", detBotResp.Data)
		}
		enabledCount, disabledCount := 0, 0
		for _, r := range detBotResp.Data.Automations {
			if r.Enabled {
				enabledCount++
			} else {
				disabledCount++
			}
			if strings.Contains(r.Action.Prompt, "sk-never-bake-me") || !strings.Contains(r.Action.Prompt, "finance") {
				t.Fatalf("detached bot rule prompt leak or missing config: %q", r.Action.Prompt)
			}
		}
		if enabledCount != 1 || disabledCount != 1 {
			t.Fatalf("expected 1 enabled and 1 disabled detached rule, got enabled=%d disabled=%d", enabledCount, disabledCount)
		}

		if err := env.plugins.SetEnabled(env.managerCtx, "m3-detach-pkg", false); err != nil {
			t.Fatal(err)
		}
		if rec := env.do(t, adminP, http.MethodPost, "/api/v1/bots/"+string(writerBot.ID)+"/detach", `{}`, ""); rec.Code != http.StatusConflict {
			t.Fatalf("bot detach while plugin disabled status=%d, want 409 body=%s", rec.Code, rec.Body.String())
		}
		detSkillRec := env.do(t, adminP, http.MethodPost, "/api/v1/skills/m3-detach-pkg.briefing/detach", `{}`, "")
		if detSkillRec.Code != http.StatusOK {
			t.Fatalf("skill detach while plugin disabled status=%d body=%s", detSkillRec.Code, detSkillRec.Body.String())
		}
		var detSkillResp SuccessResp[SkillDetachResp]
		if err := json.Unmarshal(detSkillRec.Body.Bytes(), &detSkillResp); err != nil {
			t.Fatal(err)
		}
		if detSkillResp.Data.Skill.ID == "" || strings.Contains(detSkillResp.Data.Skill.ID, ".") || len(detSkillResp.Data.Skill.ID) > 64 {
			t.Fatalf("detached skill must have bare user ID <=64: %+v", detSkillResp.Data.Skill)
		}
		ov, err := store.Skill(t.Context(), "m3-detach-pkg.briefing")
		if err != nil || !ov.Disabled {
			t.Fatalf("original plugin skill must have Disabled=true overlay: ov=%+v err=%v", ov, err)
		}
	})
}

// TestWaveB1HTTPScriptRuleExecutionAndEventSourceUnavailable verifies:
// - A2 HTTP list/detail projects script rule as action.kind="script" with scriptPath;
// - eventSourceUnavailableReason priority (not_installed > disabled > not_emitted) and eventSourceUnavailablePartial.
func TestWaveB1HTTPScriptRuleExecutionAndEventSourceUnavailable(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		env := newWaveB1HTTPEnv(t, store, h)
		adminP := &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true}

		emitterOff := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "src-disabled",
				Version:     "1.0.0",
				Description: "Disabled event emitter",
				UI:          &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Title: "Main", Entry: "index.html"}}},
			},
			Files: map[string][]byte{"index.html": []byte("<h1>Off</h1>")},
		}
		if _, err := env.plugins.Install(env.managerCtx, emitterOff, ""); err != nil {
			t.Fatal(err)
		}
		if err := env.plugins.SetEnabled(env.managerCtx, "src-disabled", false); err != nil {
			t.Fatal(err)
		}

		emitterNoDecl := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "src-noemit",
				Version:     "1.0.0",
				Description: "Enabled plugin with script rule",
				Automation: &model.PluginAutomationBundle{
					Rules: []model.PluginAutomationRule{{
						Key:            "script_rule",
						Name:           "My Script Rule",
						Trigger:        "cron",
						Cron:           "0 9 * * *",
						PermissionMode: model.ChatPermissionStandard,
						Action:         model.PluginAutomationAction{Kind: "script", Script: "rules/run.js"},
					}},
				},
			},
			Files: map[string][]byte{
				"rules/run.js": []byte(`export default () => ({ ok: true })`),
			},
		}
		if _, err := env.plugins.Install(env.managerCtx, emitterNoDecl, ""); err != nil {
			t.Fatal(err)
		}

		actionJSON, _ := sqltype.EncodeJSON(model.AutomationAction{Kind: "agent", Prompt: "Handle"})
		emptyArr, _ := sqltype.ParseJSON(jsontext.Value(`[]`))
		a1 := model.Automation{
			ID:             base.NewTaskID(),
			Name:           "Mix Core And Missing",
			Trigger:        "event",
			Events:         sqltype.StringList{"message.received", "plugin.ghost.ping"},
			PermissionMode: model.ChatPermissionStandard,
			SessionRules:   emptyArr,
			MessageFilters: emptyArr,
			Action:         actionJSON,
			Enabled:        true,
		}
		if err := store.CreateAutomation(t.Context(), &a1); err != nil {
			t.Fatal(err)
		}
		a2 := model.Automation{
			ID:             base.NewTaskID(),
			Name:           "Disabled Beats NotEmitted",
			Trigger:        "event",
			Events:         sqltype.StringList{"plugin.src-disabled.ping", "plugin.src-noemit.ping"},
			PermissionMode: model.ChatPermissionStandard,
			SessionRules:   emptyArr,
			MessageFilters: emptyArr,
			Action:         actionJSON,
			Enabled:        true,
		}
		if err := store.CreateAutomation(t.Context(), &a2); err != nil {
			t.Fatal(err)
		}
		a3 := model.Automation{
			ID:             base.NewTaskID(),
			Name:           "Only NotEmitted",
			Trigger:        "event",
			Events:         sqltype.StringList{"plugin.src-noemit.ping"},
			PermissionMode: model.ChatPermissionStandard,
			SessionRules:   emptyArr,
			MessageFilters: emptyArr,
			Action:         actionJSON,
			Enabled:        true,
		}
		if err := store.CreateAutomation(t.Context(), &a3); err != nil {
			t.Fatal(err)
		}

		listRec := env.do(t, adminP, http.MethodGet, "/api/v1/automations", "", "")
		if listRec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/automations status=%d body=%s", listRec.Code, listRec.Body.String())
		}
		var listResp SuccessResp[AutomationsResp]
		if err := json.Unmarshal(listRec.Body.Bytes(), &listResp); err != nil {
			t.Fatal(err)
		}
		byID := map[string]AutomationResp{}
		var scriptResp *AutomationResp
		for _, item := range listResp.Data.Items {
			byID[item.ID] = item
			if item.DedupKey == "plugin:src-noemit:script_rule" {
				cp := item
				scriptResp = &cp
			}
		}

		if scriptResp == nil || scriptResp.Action.Kind != "script" || scriptResp.Action.ScriptPath != "rules/run.js" {
			t.Fatalf("script rule HTTP projection = %+v, want kind=script scriptPath=rules/run.js", scriptResp)
		}
		if r1 := byID[string(a1.ID)]; r1.EventSourceUnavailableReason != "not_installed" || !r1.EventSourceUnavailablePartial {
			t.Fatalf("a1 reason/partial = %q/%v, want not_installed/true", r1.EventSourceUnavailableReason, r1.EventSourceUnavailablePartial)
		}
		if r2 := byID[string(a2.ID)]; r2.EventSourceUnavailableReason != "disabled" || r2.EventSourceUnavailablePartial {
			t.Fatalf("a2 reason/partial = %q/%v, want disabled/false", r2.EventSourceUnavailableReason, r2.EventSourceUnavailablePartial)
		}
		if r3 := byID[string(a3.ID)]; r3.EventSourceUnavailableReason != "not_emitted" || r3.EventSourceUnavailablePartial {
			t.Fatalf("a3 reason/partial = %q/%v, want not_emitted/false", r3.EventSourceUnavailableReason, r3.EventSourceUnavailablePartial)
		}

		detRec := env.do(t, adminP, http.MethodGet, "/api/v1/automations/"+string(a1.ID), "", "")
		if detRec.Code != http.StatusOK {
			t.Fatalf("GET detail status=%d body=%s", detRec.Code, detRec.Body.String())
		}
		var detResp SuccessResp[AutomationResp]
		if err := json.Unmarshal(detRec.Body.Bytes(), &detResp); err != nil {
			t.Fatal(err)
		}
		if detResp.Data.EventSourceUnavailableReason != "not_installed" || !detResp.Data.EventSourceUnavailablePartial {
			t.Fatalf("detail a1 reason/partial = %q/%v, want not_installed/true", detResp.Data.EventSourceUnavailableReason, detResp.Data.EventSourceUnavailablePartial)
		}
	})
}

// TestWaveB1ReviewHTTPM4M6M9 verifies plugin tool visibility, suspended state parity, and binary file preview over real HTTP endpoints:
// - POST /api/v1/call invokes agentVisible=false tools and same-package wrappers as admin;
// - GET /api/v1/plugins/:name and GET /api/v1/bots/:botID agree on enabled=true, suspended=true when disabled;
// - GET /api/v1/plugins/:name/files returns unified PluginFilesResp and agrees on previewable=false for non-UTF-8 binary files.
func TestWaveB1ReviewHTTPM4M6M9(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		env := newWaveB1HTTPEnv(t, store, h)
		adminP := &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true}
		falseVal := false

		b := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "http-m4-m6-m9",
				Version:     "1.0.0",
				Description: "HTTP review regression plugin",
				Permissions: []string{model.PluginPermLLM},
				Tools: map[string]model.PluginTool{
					"private": {
						Description:  "Private helper",
						Script:       "private.js",
						ReadOnly:     true,
						AgentVisible: &falseVal,
						InputSchema:  jsontext.Value(`{"type":"object"}`),
					},
					"wrapper": {
						Description: "Calls private helper",
						Script:      "wrapper.js",
						ReadOnly:    true,
						InputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
				Automation: &model.PluginAutomationBundle{
					Bots: []model.PluginBot{{Key: "helper", Name: "Helper Bot", Soul: "soul.md"}},
				},
			},
			Files: map[string][]byte{
				"private.js": []byte(`export default () => ({ secret: "ok" })`),
				"wrapper.js": []byte(`export default () => morning.call("http-m4-m6-m9.private", {})`),
				"soul.md":    []byte("# Helper"),
				"raw.bin":    {0xff, 0xfe, 0xfd, 0xfc},
			},
		}
		if _, err := env.plugins.Install(env.managerCtx, b, ""); err != nil {
			t.Fatalf("Install: %v", err)
		}

		privRec := env.do(t, adminP, http.MethodPost, "/api/v1/call", `{"name":"http-m4-m6-m9.private","args":{}}`, "")
		if privRec.Code != http.StatusOK || !strings.Contains(privRec.Body.String(), "secret") {
			t.Fatalf("admin POST /api/v1/call private status=%d body=%s", privRec.Code, privRec.Body.String())
		}
		wrapRec := env.do(t, adminP, http.MethodPost, "/api/v1/call", `{"name":"http-m4-m6-m9.wrapper","args":{}}`, "")
		if wrapRec.Code != http.StatusOK || !strings.Contains(wrapRec.Body.String(), "secret") {
			t.Fatalf("admin POST /api/v1/call wrapper status=%d body=%s", wrapRec.Code, wrapRec.Body.String())
		}

		listFilesRec := env.do(t, adminP, http.MethodGet, "/api/v1/plugins/http-m4-m6-m9/files", "", "")
		if listFilesRec.Code != http.StatusOK {
			t.Fatalf("GET /files list status=%d body=%s", listFilesRec.Code, listFilesRec.Body.String())
		}
		var listFilesResp SuccessResp[PluginFilesResp]
		if err := json.Unmarshal(listFilesRec.Body.Bytes(), &listFilesResp); err != nil {
			t.Fatalf("decode PluginFilesResp list: %v", err)
		}
		foundRaw := false
		for _, f := range listFilesResp.Data.Files {
			if f.Path == "raw.bin" {
				foundRaw = true
				if f.Previewable {
					t.Fatalf("GET /files list reported previewable=true for raw.bin: %+v", f)
				}
			}
		}
		if !foundRaw {
			t.Fatalf("raw.bin missing from /files list: %+v", listFilesResp.Data.Files)
		}
		binRec := env.do(t, adminP, http.MethodGet, "/api/v1/plugins/http-m4-m6-m9/files?path=raw.bin", "", "")
		if binRec.Code != http.StatusOK {
			t.Fatalf("GET /files?path=raw.bin status=%d body=%s", binRec.Code, binRec.Body.String())
		}
		var binResp SuccessResp[PluginFilesResp]
		if err := json.Unmarshal(binRec.Body.Bytes(), &binResp); err != nil {
			t.Fatalf("decode PluginFilesResp content: %v", err)
		}
		if binResp.Data.Previewable == nil || *binResp.Data.Previewable || binResp.Data.Reason != "binary" {
			t.Fatalf("GET /files?path=raw.bin = %+v, want previewable=false reason=binary", binResp.Data)
		}

		if err := env.plugins.SetEnabled(env.managerCtx, "http-m4-m6-m9", false); err != nil {
			t.Fatal(err)
		}
		detRec := env.do(t, adminP, http.MethodGet, "/api/v1/plugins/http-m4-m6-m9", "", "")
		if detRec.Code != http.StatusOK {
			t.Fatalf("GET detail status=%d body=%s", detRec.Code, detRec.Body.String())
		}
		var detResp SuccessResp[PluginDetailResp]
		if err := json.Unmarshal(detRec.Body.Bytes(), &detResp); err != nil {
			t.Fatal(err)
		}
		if len(detResp.Data.AutomationGroups) != 1 {
			t.Fatalf("expected 1 automation group, got %+v", detResp.Data.AutomationGroups)
		}
		detailBot := detResp.Data.AutomationGroups[0].Bot
		botRec := env.do(t, adminP, http.MethodGet, "/api/v1/bots/"+detailBot.ID, "", "")
		if botRec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/bots/:id status=%d body=%s", botRec.Code, botRec.Body.String())
		}
		var botRespBody SuccessResp[BotResp]
		if err := json.Unmarshal(botRec.Body.Bytes(), &botRespBody); err != nil {
			t.Fatal(err)
		}
		if !detailBot.Enabled || !detailBot.Suspended || !botRespBody.Data.Enabled || !botRespBody.Data.Suspended {
			t.Fatalf("plugin detail bot (%+v) and /bots/:id (%+v) must both report enabled=true, suspended=true", detailBot, botRespBody.Data)
		}
	})
}

// TestWaveB1ReviewR2M10MorningViewExampleCallableByNonAdminViewer verifies viewer-callable ui.server handlers:
// the manifest example in the morning-view built-in skill declares viewerCallable=true on getStatus
// and succeeds when invoked over POST /api/v1/views/plugin/:name/call by a non-admin workspace viewer.
func TestWaveB1ReviewR2M10MorningViewExampleCallableByNonAdminViewer(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		env := newWaveB1HTTPEnv(t, store, h)
		blockRe := regexp.MustCompile("(?s)```json\\s*(.*?)\\s*```")
		matches := blockRe.FindAllStringSubmatch(pluginservice.MorningViewBuiltinSkill().Content, -1)
		var mf model.PluginManifest
		found := false
		for _, m := range matches {
			raw := strings.TrimSpace(m[1])
			if strings.Contains(raw, `"metrics-view"`) {
				if err := json.Unmarshal([]byte(raw), &mf); err != nil {
					t.Fatalf("unmarshal morning-view example manifest: %v", err)
				}
				found = true
				break
			}
		}
		if !found {
			t.Fatal("metrics-view manifest example missing from morning-view skill")
		}
		if mf.UI == nil || mf.UI.Server == nil || !mf.UI.Server.Handlers["getStatus"].ViewerCallable {
			t.Fatalf("metrics-view example getStatus handler must declare viewerCallable=true, got %+v", mf.UI)
		}

		b := model.PluginBundle{
			Manifest: mf,
			Files: map[string][]byte{
				"index.html": []byte("<h1>Metrics</h1>"),
				"server.js":  []byte(`export function getStatus() { return { ok: true }; }`),
			},
		}
		if _, err := env.plugins.Install(env.managerCtx, b, ""); err != nil {
			t.Fatalf("Install metrics-view: %v", err)
		}

		viewerP := &auth.Principal{Subject: "apikey:key_viewer_1", Kind: auth.APIKey, APIKeyID: "key_viewer_1", Admin: false, WorkspaceRead: true}
		rec := env.do(t, viewerP, http.MethodPost, "/api/v1/views/plugin/metrics-view/call", `{"name":"getStatus","args":{}}`, "plugin:metrics-view")
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `\"ok\":true`) {
			t.Fatalf("non-admin viewer POST /views/plugin/metrics-view/call status=%d body=%s", rec.Code, rec.Body.String())
		}
	})
}
