package task

import (
	"context"
	"encoding/json/jsontext"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/agent"
	agentdb "github.com/vibeidle/morning/internal/agent/db"
	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/ai"
	botservice "github.com/vibeidle/morning/internal/morning/service/bot"
	"github.com/vibeidle/morning/internal/morning/service/plugin"
	scriptservice "github.com/vibeidle/morning/internal/morning/service/script"
	"github.com/vibeidle/morning/internal/morning/service/setting"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	scriptdb "github.com/vibeidle/morning/internal/script/db"
	workflowdb "github.com/vibeidle/morning/internal/workflow/db"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// TestWaveB3Probe1AgentScriptRulesAndHookIsolation verifies Probe 1 end-to-end:
//  1. A plugin declaring only permissions ["llm", "channels.read"] runs an agent rule that reads
//     a channel message successfully and attempts doc.write, receiving a Deny tool error without crashing;
//  2. Adding a plugin script rule triggers cleanly via task.Service and lists without error;
//  3. Another plugin's tool.before hook declaring ["llm"] runs cleanly even when triggered from
//     an outer plugin that does not hold "llm".
func TestWaveB3Probe1AgentScriptRulesAndHookIsolation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		agentStore := agentdb.New(h)
		if err := agentStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		agents := agent.NewService(agentStore)
		t.Cleanup(agents.Close)

		tasks := windowFixture(t, h, store, nil, nil, &recordingPublisher{})
		ws := workspace.New(store, nil)
		if err := ws.Initialize(ctx); err != nil {
			t.Fatal(err)
		}

		var messageReadCount atomic.Int32
		entries := append([]agenttool.Entry{}, morningtool.WorkspaceEntries(tasks.accounts, ws)...)
		entries = append(entries, morningtool.AutomationEntries(tasks.accounts, tasks, nil)...)
		entries = append(entries,
			agenttool.Entry{
				Definition: agenttool.ToolDefinition{
					ID:             "message.read",
					Name:           "Read message",
					ReadOnly:       true,
					TimeoutSeconds: 5,
					InputSchema:    jsontext.Value(`{"type":"object"}`),
				},
				Execute: func(context.Context, agenttool.ResolvedTool, jsontext.Value) (string, error) {
					messageReadCount.Add(1)
					return `{"id":"msg_1","content":"hello from channel"}`, nil
				},
			},
		)
		reg, err := agenttool.NewRegistry(entries)
		if err != nil {
			t.Fatal(err)
		}
		settings := setting.New(store)
		aiSvc := ai.New(store, settings, reg, nil)
		catalog := morningtool.NewCatalog(tasks.accounts, aiSvc, reg, nil)
		if err := reg.Register(catalog.Entries()...); err != nil {
			t.Fatal(err)
		}

		fixedModel := llm.ResolvedModel{
			ModelID:    "probe1-model",
			ProviderID: "fixture",
			Protocol:   "openai-responses",
			Info:       llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, ToolCalling: true},
		}

		var (
			stepMu          sync.Mutex
			agentStep       int
			sawDocWriteDeny bool
			hookLLMCalls    atomic.Int32
		)
		modelFn := recoveryModelFunc(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			if len(req.Messages) > 0 && strings.Contains(req.Messages[len(req.Messages)-1].Text(), "HOOK_LLM_PING") {
				hookLLMCalls.Add(1)
				return llm.Response{Status: "completed", Text: "hook-ok", Message: llm.TextMessage(llm.RoleAssistant, "hook-ok")}, nil
			}
			stepMu.Lock()
			agentStep++
			cur := agentStep
			stepMu.Unlock()
			switch cur {
			case 1:
				c := llm.ToolCall{ID: "c1", Name: "call", Arguments: jsontext.Value(`{"name":"message.read","args":{}}`)}
				return llm.Response{Status: "completed", ToolCalls: []llm.ToolCall{c}, Message: llm.Message{Role: llm.RoleAssistant, Parts: []llm.Part{{Type: llm.PartToolCall, ToolCall: &c}}}}, nil
			case 2:
				last := req.Messages[len(req.Messages)-1]
				if last.Role != llm.RoleTool || last.IsError || !strings.Contains(last.Text(), "hello from channel") {
					t.Errorf("step 2 expected successful message.read output, got %+v", last)
				}
				c := llm.ToolCall{ID: "c2", Name: "call", Arguments: jsontext.Value(`{"name":"doc.write","args":{"path":"/notes/forbidden.md","content":"nope"}}`)}
				return llm.Response{Status: "completed", ToolCalls: []llm.ToolCall{c}, Message: llm.Message{Role: llm.RoleAssistant, Parts: []llm.Part{{Type: llm.PartToolCall, ToolCall: &c}}}}, nil
			default:
				last := req.Messages[len(req.Messages)-1]
				if last.Role == llm.RoleTool && last.IsError && strings.Contains(last.Text(), "library.write") {
					stepMu.Lock()
					sawDocWriteDeny = true
					stepMu.Unlock()
				}
				return llm.Response{Status: "completed", Text: "Finished safely after doc.write denial.", Message: llm.TextMessage(llm.RoleAssistant, "Finished safely after doc.write denial.")}, nil
			}
		})

		rt := scriptservice.New(catalog, fixedResources{model: fixedModel}, modelFn, agents, scriptdb.New(h))
		rt.SetTables(ws)
		t.Cleanup(rt.Close)

		plugins := plugin.New(store, catalog, rt, ws, t.TempDir())
		plugins.SetAutoApprove(true)
		catalog.SetInstalledFunctions(plugins)
		tasks.SetInstalledFunctions(plugins)
		tasks.SetScriptRunner(rt)
		tasks.SetSkills(aiSvc)
		tasks.SetAgentRuntime(catalog, fixedResources{model: fixedModel}, modelFn, agents, plugins.AgentHooks)

		managerCtx := morningtool.WithAccess(ctx, morningtool.Access{Subject: auth.LocalAdmin, Management: true})
		adminCtx := auth.WithPrincipal(managerCtx, &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})

		hookPlugin := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "probe1-hook-llm",
				Version:     "1.0.0",
				Description: "Hook plugin requiring llm permission",
				Permissions: []string{model.PluginPermLLM},
				Hooks: map[string]model.PluginHook{
					model.HookBefore: {
						Script:    "before.js",
						OnError:   "deny",
						Tools:     []string{"message.read"},
						TimeoutMs: new(5000),
					},
				},
			},
			Files: map[string][]byte{
				"before.js": []byte(`export default ({args}) => {
					const out = morning.llm.generate({ prompt: "HOOK_LLM_PING" });
					if (!out || !out.text) {
						return { deny: "hook llm failed" };
					}
					return { replaceArgs: args };
				}`),
			},
		}
		if _, err := plugins.Install(managerCtx, hookPlugin, ""); err != nil {
			t.Fatalf("install hookPlugin: %v", err)
		}

		agentAndScriptPlugin := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "probe1-agent",
				Version:     "1.0.0",
				Description: "Agent + script rules with llm + channels.read only",
				Permissions: []string{model.PluginPermLLM, model.PluginPermChannelsRead},
				Automation: &model.PluginAutomationBundle{
					Rules: []model.PluginAutomationRule{
						{
							Key:            "agent_rule",
							Name:           "Agent Reader",
							Trigger:        "manual",
							PermissionMode: model.ChatPermissionFullAccess,
							Action:         model.PluginAutomationAction{Kind: "agent", Prompt: "Read messages and try doc.write"},
						},
						{
							Key:            "script_rule",
							Name:           "Script Trigger",
							Trigger:        "manual",
							PermissionMode: model.ChatPermissionStandard,
							Action:         model.PluginAutomationAction{Kind: "script", Script: "rules/script.js"},
						},
					},
				},
			},
			Files: map[string][]byte{
				"rules/script.js": []byte(`export default () => ({ triggered: true, kind: "script" })`),
			},
		}
		if _, err := plugins.Install(managerCtx, agentAndScriptPlugin, ""); err != nil {
			t.Fatalf("install agentAndScriptPlugin: %v", err)
		}

		outerNoLLM := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "probe1-outer-nollm",
				Version:     "1.0.0",
				Description: "Outer plugin without llm permission",
				Permissions: []string{model.PluginPermChannelsRead},
				Tools: map[string]model.PluginTool{
					"read_via_hook": {
						Description: "Read message while hook requiring llm runs",
						Script:      "outer.js",
						ReadOnly:    true,
						InputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
			},
			Files: map[string][]byte{
				"outer.js": []byte(`export default () => morning.call("message.read", {})`),
			},
		}
		if _, err := plugins.Install(managerCtx, outerNoLLM, ""); err != nil {
			t.Fatalf("install outerNoLLM: %v", err)
		}

		outerCtx, outerRelease, err := plugins.EnterPlugin(adminCtx, "probe1-outer-nollm")
		if err != nil {
			t.Fatalf("EnterPlugin(probe1-outer-nollm): %v", err)
		}
		beforeOut, beforeErr := plugins.AgentHooks(false).BeforeTool(outerCtx, agenttool.ResolvedTool{
			ID:          "message.read",
			InputSchema: jsontext.Value(`{"type":"object"}`),
		}, jsontext.Value(`{}`))
		outerRelease()
		if beforeErr != nil || string(beforeOut) != `{}` || hookLLMCalls.Load() < 1 {
			t.Fatalf("tool.before hook needing llm was injured by outer plugin without llm: out=%q err=%v hookLLMCalls=%d", beforeOut, beforeErr, hookLLMCalls.Load())
		}

		agentAuto, err := store.AutomationByDedupKey(adminCtx, model.PluginAutomationDedupKey("probe1-agent", "agent_rule"))
		if err != nil {
			t.Fatalf("find agent_rule: %v", err)
		}
		agentRun, err := tasks.Start(adminCtx, auth.LocalAdmin, agentAuto.ID)
		if err != nil {
			t.Fatalf("Start agent_rule: %v", err)
		}
		if err := tasks.engine.Wait(adminCtx, agentRun.ID); err != nil {
			t.Fatalf("Wait agent_rule: %v", err)
		}
		wfStore := workflowdb.New(h)
		finishedAgent, err := wfStore.Run(adminCtx, agentRun.ID)
		if err != nil {
			t.Fatalf("wfStore.Run(agent): %v", err)
		}
		if finishedAgent.Status != "succeeded" {
			t.Fatalf("agent rule status = %q, want succeeded (error=%q)", finishedAgent.Status, finishedAgent.Error)
		}
		if messageReadCount.Load() < 1 || !sawDocWriteDeny {
			t.Fatalf("agent rule assertions failed: messageRead=%d sawDocWriteDeny=%v", messageReadCount.Load(), sawDocWriteDeny)
		}
		if _, err := ws.Read(adminCtx, model.WorkspaceTarget{Path: "/notes/forbidden.md"}); err == nil {
			t.Fatal("denied doc.write must not have created /notes/forbidden.md")
		}

		scriptAuto, err := store.AutomationByDedupKey(adminCtx, model.PluginAutomationDedupKey("probe1-agent", "script_rule"))
		if err != nil {
			t.Fatalf("find script_rule: %v", err)
		}
		scriptRun, err := tasks.Start(adminCtx, auth.LocalAdmin, scriptAuto.ID)
		if err != nil {
			t.Fatalf("Start script_rule: %v", err)
		}
		if err := tasks.engine.Wait(adminCtx, scriptRun.ID); err != nil {
			t.Fatalf("Wait script_rule: %v", err)
		}
		finishedScript, err := wfStore.Run(adminCtx, scriptRun.ID)
		if err != nil {
			t.Fatalf("wfStore.Run(script): %v", err)
		}
		if finishedScript.Status != "succeeded" {
			t.Fatalf("script rule status = %q, want succeeded (error=%q)", finishedScript.Status, finishedScript.Error)
		}

		listed, err := store.Automations(adminCtx, model.Page{Limit: 100})
		if err != nil || len(listed) < 2 {
			t.Fatalf("store.Automations failed or missing script rule: count=%d err=%v", len(listed), err)
		}
	})
}

// TestWaveB3Probe3DisableAndUninstallCascade verifies Probe 3 end-to-end:
// Chat bound to plugin Bot + queued outbox target + running agent Run ->
// disabling the plugin stops all three; uninstalling disables user rules referencing
// the Bot with an explicit reason and unbinds the Chat while preserving FrozenContext.
func TestWaveB3Probe3DisableAndUninstallCascade(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		agentStore := agentdb.New(h)
		if err := agentStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		agents := agent.NewService(agentStore)
		t.Cleanup(agents.Close)

		entered := make(chan struct{})
		canceled := make(chan struct{})
		release := make(chan struct{})
		var closeOnce sync.Once
		releaseAll := func() { closeOnce.Do(func() { close(release) }) }
		defer releaseAll()

		fixedModel := llm.ResolvedModel{
			ModelID:    "probe3-model",
			ProviderID: "fixture",
			Protocol:   "openai-responses",
			Info:       llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, ToolCalling: true},
		}
		blockingModel := recoveryModelFunc(func(runCtx context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			close(entered)
			<-runCtx.Done()
			close(canceled)
			<-release
			return llm.Response{}, context.Cause(runCtx)
		})

		f := newPhase3CFixture(t, h, store, nil)
		settings := setting.New(store)
		aiSvc := ai.New(store, settings, nil, nil)
		f.tasks.SetSkills(aiSvc)
		f.tasks.SetAgentRuntime(f.catalog, fixedResources{model: fixedModel}, blockingModel, agents, nil)

		bots := botservice.New(store, f.tasks.engine, f.tasks, ReconcileBotSchedule)
		bots.SetWorkspace(f.ws)
		f.tasks.SetBotStopCascade(bots.FinishDisableCascade)
		f.plugins.SetBotStopCascade(bots.FinishDisableCascades)

		b := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "probe3-cascade",
				Version:     "1.0.0",
				Description: "Probe 3 disable and uninstall cascade",
				Permissions: []string{model.PluginPermLLM},
				Automation: &model.PluginAutomationBundle{
					Bots: []model.PluginBot{{Key: "ops", Name: "Ops Bot", Soul: "soul.md"}},
					Rules: []model.PluginAutomationRule{{
						Key:            "agent_job",
						Name:           "Agent Job",
						Bot:            "ops",
						Trigger:        "manual",
						PermissionMode: model.ChatPermissionStandard,
						Action:         model.PluginAutomationAction{Kind: "agent", Prompt: "Run long job"},
					}},
				},
			},
			Files: map[string][]byte{"soul.md": []byte("# Ops Bot Soul")},
		}
		if _, err := f.plugins.Install(f.ctx, b, ""); err != nil {
			t.Fatalf("install probe3-cascade: %v", err)
		}

		allBots, err := store.Bots(f.admin, nil)
		if err != nil || len(allBots) != 1 {
			t.Fatalf("expected 1 plugin bot, got %+v err=%v", allBots, err)
		}
		bot := allBots[0]

		chatSess := model.ChatSession{
			ID:            "chat_probe3_1",
			Name:          "Ops Chat",
			BotID:         string(bot.ID),
			FrozenContext: `{"soul":"Frozen Ops Persona"}`,
		}
		if err := store.CreateChatSession(f.admin, chatSess); err != nil {
			t.Fatalf("CreateChatSession: %v", err)
		}

		ch, err := store.SaveInfo(f.admin, model.Channel{ChannelType: "mock", AccountID: "probe3-ch", Finger: "fixture"})
		if err != nil {
			t.Fatalf("SaveInfo channel: %v", err)
		}
		outboxID := string(base.NewOutboxID())
		candContents, _ := sqltype.EncodeJSON([]map[string]string{{"type": "text", "content": "queued reply"}})
		outboxTask := &model.Outbox{
			ID:         outboxID,
			Requested:  model.OutboxRequestedSend,
			AuthorKind: model.OutboxAuthorRun,
			AuthorID:   string(base.NewRunID()),
			Reason:     "probe3 queued send",
			BotID:      string(bot.ID),
		}
		if _, err := store.CreateOutbox(
			f.admin,
			outboxTask,
			[]model.OutboxTarget{{ChannelID: string(ch.ID), SessionID: "s1"}},
			[]model.OutboxCandidate{{Position: 0, Contents: candContents}},
		); err != nil {
			t.Fatalf("CreateOutbox: %v", err)
		}

		agentAuto, err := store.AutomationByDedupKey(f.admin, model.PluginAutomationDedupKey("probe3-cascade", "agent_job"))
		if err != nil {
			t.Fatalf("AutomationByDedupKey: %v", err)
		}
		run, err := f.tasks.Start(f.admin, auth.LocalAdmin, agentAuto.ID)
		if err != nil {
			t.Fatalf("Start agent_job: %v", err)
		}
		select {
		case <-entered:
		case <-time.After(10 * time.Second):
			t.Fatal("in-flight agent Run did not start")
		}

		if err := f.plugins.SetEnabled(f.ctx, "probe3-cascade", false); err != nil {
			t.Fatalf("SetEnabled(false): %v", err)
		}

		select {
		case <-canceled:
		case <-time.After(5 * time.Second):
			t.Fatal("plugin disable did not cancel in-flight agent Run")
		}
		releaseAll()

		if err := f.tasks.engine.Wait(f.admin, run.ID); err != nil {
			t.Fatalf("Wait canceled agent Run: %v", err)
		}
		wfStore := workflowdb.New(h)
		finishedRun, err := wfStore.Run(f.admin, run.ID)
		if err != nil || finishedRun.Status != "canceled" {
			t.Fatalf("in-flight agent Run status = %q (err=%v), want canceled", finishedRun.Status, err)
		}

		disabledBot, err := store.Bot(f.admin, bot.ID)
		if err != nil || !disabledBot.Suspended || disabledBot.Enabled || disabledBot.StopEpoch < 1 {
			t.Fatalf("bot not suspended with bumped stop_epoch on plugin disable: %+v err=%v", disabledBot, err)
		}
		outboxAfter, err := store.OutboxTaskWithTargets(f.admin, outboxID)
		if err != nil || len(outboxAfter.Targets) != 1 || outboxAfter.Targets[0].Status != model.OutboxTargetStatusCanceled {
			t.Fatalf("queued outbox target not canceled on plugin disable: %+v err=%v", outboxAfter, err)
		}

		actionJSON, _ := sqltype.EncodeJSON(model.AutomationAction{Kind: "agent", Prompt: "User custom rule"})
		emptyArr, _ := sqltype.ParseJSON(jsontext.Value(`[]`))
		userRule := model.Automation{
			Name:           "User Rule Referencing Ops Bot",
			BotID:          bot.ID,
			Trigger:        "cron",
			Cron:           "0 10 * * *",
			PermissionMode: model.ChatPermissionStandard,
			SessionRules:   emptyArr,
			MessageFilters: emptyArr,
			Action:         actionJSON,
			Enabled:        true,
		}
		if err := store.CreateAutomation(f.admin, &userRule); err != nil {
			t.Fatalf("CreateAutomation user rule: %v", err)
		}

		if err := f.plugins.Uninstall(f.ctx, "probe3-cascade"); err != nil {
			t.Fatalf("Uninstall probe3-cascade: %v", err)
		}

		userRuleAfter, err := store.Automation(f.admin, userRule.ID)
		if err != nil || userRuleAfter.Enabled || userRuleAfter.ScheduleError == "" {
			t.Fatalf("user rule must be disabled with reason after uninstall: %+v err=%v", userRuleAfter, err)
		}
		chatAfter, err := store.ChatSession(f.admin, chatSess.ID)
		if err != nil || chatAfter.BotID != "" || chatAfter.FrozenContext != `{"soul":"Frozen Ops Persona"}` {
			t.Fatalf("chat session must unbind BotID while preserving FrozenContext: %+v err=%v", chatAfter, err)
		}
	})
}
