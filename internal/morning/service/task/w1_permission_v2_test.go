package task

import (
	"context"
	"encoding/json/jsontext"
	"strings"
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
	"github.com/vibeidle/morning/internal/morning/service/admin"
	"github.com/vibeidle/morning/internal/morning/service/ai"
	"github.com/vibeidle/morning/internal/morning/service/apikey"
	"github.com/vibeidle/morning/internal/morning/service/execution"
	"github.com/vibeidle/morning/internal/morning/service/outbox"
	"github.com/vibeidle/morning/internal/morning/service/pendingaction"
	scriptsvc "github.com/vibeidle/morning/internal/morning/service/script"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	scriptdb "github.com/vibeidle/morning/internal/script/db"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func TestW1GroupLimitsNoBotCapKeepsSinglePerRule(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		svc := windowFixture(t, h, store, emptyChannels{}, nil, &recordingPublisher{})
		ruleID := base.NewTaskID()

		single := svc.groupLimitsFor(ctx, ruleID, true)
		if len(single) != 1 || single["rule:"+string(ruleID)] != 1 {
			t.Fatalf("groupLimitsFor(singlePerRule=true) = %v, want only rule:<id>=1", single)
		}
		for k := range single {
			if strings.HasPrefix(k, "bot:") {
				t.Fatalf("groupLimitsFor must not emit removed bot concurrency key: %v", single)
			}
		}

		multi := svc.groupLimitsFor(ctx, ruleID, false)
		if len(multi) != 0 {
			t.Fatalf("groupLimitsFor(singlePerRule=false) = %v, want empty", multi)
		}
	})
}

func TestW1DirectOneOffRunNilGovernanceAndInvocation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		agentStore := agentdb.New(h)
		if err := agentStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		scriptStore := scriptdb.New(h)
		if err := scriptStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		agents := agent.NewService(agentStore)
		t.Cleanup(agents.Close)

		keys := apikey.New(store)
		accounts, err := admin.New(ctx, store, nil, keys, "", "")
		if err != nil {
			t.Fatal(err)
		}
		reg, err := agenttool.NewRegistry(nil)
		if err != nil {
			t.Fatal(err)
		}
		aiSvc := ai.New(store, nil, reg, nil)
		cat := morningtool.NewCatalog(accounts, aiSvc, reg, nil)
		if err := reg.Register(cat.Entries()...); err != nil {
			t.Fatal(err)
		}
		scripts := scriptsvc.New(cat, fixedResources{}, nil, agents, scriptStore)
		t.Cleanup(scripts.Close)

		svc := windowFixture(t, h, store, emptyChannels{}, nil, &recordingPublisher{})
		svc.accounts = accounts
		svc.SetScriptRunner(scripts)

		runID := base.NewRunID()
		rawCfg, err := sqltype.EncodeJSON(model.RunConfig{
			Name:       "Direct One-Off No Governance No Invocation",
			Subject:    auth.LocalAdmin,
			Origin:     model.RunOrigin{Kind: model.RunOriginAPI, Subject: auth.LocalAdmin},
			Action:     &model.AutomationAction{Kind: "script", Code: `export default () => ({ direct: true })`},
			Governance: nil,
			Invocation: nil,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := svc.AdmitOneOff(ctx, model.RunAssignment{
			ID:         runID,
			Lane:       string(runID),
			Subject:    auth.LocalAdmin,
			OriginKind: model.RunOriginAPI,
			Config:     rawCfg,
		}, nil); err != nil {
			t.Fatalf("AdmitOneOff err = %v", err)
		}
		waitRunTerminal(t, ctx, svc, runID)
		saved, err := svc.records.Run(ctx, runID)
		if err != nil || saved.Status != "succeeded" {
			t.Fatalf("direct one-off run status=%q err=%q (loadErr=%v)", saved.Status, saved.Error, err)
		}
	})
}

func TestW1LegacyEmptyPermissionContinuationStaysStandard(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		chID := retryChannel(t, store, "w1-legacy-cont-ch")
		agentStore := agentdb.New(h)
		if err := agentStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		agents := agent.NewService(agentStore)
		t.Cleanup(agents.Close)

		keys := apikey.New(store)
		accounts, err := admin.New(ctx, store, nil, keys, "", "")
		if err != nil {
			t.Fatal(err)
		}
		obSvc := outbox.New(store, nil, time.Second, nil)
		reg, err := agenttool.NewRegistry(morningtool.OutboxEntries(accounts, obSvc, govOutboxChannels{store: store}))
		if err != nil {
			t.Fatal(err)
		}
		aiSvc := ai.New(store, nil, reg, nil)
		cat := morningtool.NewCatalog(accounts, aiSvc, reg, nil)
		cat.SetOutboxReader(obSvc)
		cat.SetBotChecker(store)
		if err := reg.Register(cat.Entries()...); err != nil {
			t.Fatal(err)
		}

		var turn atomic.Int32
		modelFn := historyModelFunc(func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			if turn.Add(1) == 2 {
				call := llm.ToolCall{
					ID:        "tc_legacy_send",
					Name:      "call",
					Arguments: jsontext.Value(`{"name":"outbox.send","args":{"channelID":"` + string(chID) + `","sessionID":"room-1","text":"legacy continuation"}}`),
				}
				return llm.Response{
					Status:    "completed",
					ToolCalls: []llm.ToolCall{call},
					Message:   llm.Message{Role: llm.RoleAssistant, Parts: []llm.Part{{Type: llm.PartToolCall, ToolCall: &call}}},
				}, nil
			}
			return llm.Response{
				Status:  "completed",
				Text:    "done",
				Message: llm.TextMessage(llm.RoleAssistant, "done"),
			}, nil
		})
		fixedModel := llm.ResolvedModel{
			ModelID:   "fixture",
			Protocol:  "openai-responses",
			ForwardID: "fixture",
			Info:      llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, ToolCalling: true},
		}

		svc := windowFixture(t, h, store, emptyChannels{}, nil, &recordingPublisher{})
		svc.accounts = accounts
		svc.SetSkills(aiSvc)
		svc.SetAgentRuntime(cat, fixedResources{model: fixedModel}, modelFn, agents, nil)
		execSvc := execution.New(store, svc.records, svc.engine, agents)
		svc.SetContinueTargetReader(execSvc.ResolveContinueTarget)

		rule, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:           new("Legacy Cont Rule"),
			PermissionMode: new(model.ChatPermissionFullAccess),
			Action:         &model.AutomationAction{Kind: "agent", Prompt: "initial", MaxSteps: 4},
		})
		if err != nil {
			t.Fatal(err)
		}
		run1, err := svc.Start(ctx, auth.LocalAdmin, rule.ID)
		if err != nil {
			t.Fatal(err)
		}
		waitRunTerminal(t, ctx, svc, run1.ID)

		savedRun1, err := svc.records.Run(ctx, run1.ID)
		if err != nil {
			t.Fatal(err)
		}
		cfg1, err := savedRun1.Config.Decode[model.RunConfig]()
		if err != nil {
			t.Fatal(err)
		}
		cfg1.PermissionMode = ""
		cfg1.Governance = nil
		legacyRaw, err := sqltype.EncodeJSON(cfg1)
		if err != nil {
			t.Fatal(err)
		}
		if err := h.Write().WithContext(ctx).Table("runs").Where("id = ?", run1.ID).Update("config", legacyRaw).Error; err != nil {
			t.Fatal(err)
		}

		run2, err := svc.ContinueRun(ctx, auth.LocalAdmin, model.RunOrigin{Kind: model.RunOriginAPI, Subject: auth.LocalAdmin}, run1.ID, model.ContinueRunInput{
			Prompt: "send now",
		})
		if err != nil {
			t.Fatalf("ContinueRun err = %v", err)
		}
		waitRunTerminal(t, ctx, svc, run2.ID)

		tasks, total, err := obSvc.ListTasks(ctx, model.OutboxFilter{})
		if err != nil || total != 1 || len(tasks) != 1 {
			t.Fatalf("expected 1 outbox task from continuation, got total=%d tasks=%+v err=%v", total, tasks, err)
		}
		if tasks[0].Status != model.OutboxStatusDraft || tasks[0].HoldReason != model.OutboxHoldPolicyDraft {
			t.Fatalf("legacy empty-mode continuation widened to full_access! status=%q holdReason=%q, want draft/policy_draft", tasks[0].Status, tasks[0].HoldReason)
		}
	})
}

func TestW1ThreeTierBackgroundE2E(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		chID := retryChannel(t, store, "w1-tiers-ch")
		agentStore := agentdb.New(h)
		if err := agentStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		scriptStore := scriptdb.New(h)
		if err := scriptStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		agents := agent.NewService(agentStore)
		t.Cleanup(agents.Close)

		keys := apikey.New(store)
		accounts, err := admin.New(ctx, store, nil, keys, "", "")
		if err != nil {
			t.Fatal(err)
		}
		ws := workspace.New(store, nil)
		if err := ws.Initialize(ctx); err != nil {
			t.Fatal(err)
		}
		obSvc := outbox.New(store, nil, time.Second, nil)

		svc := windowFixture(t, h, store, emptyChannels{}, nil, &recordingPublisher{})
		svc.accounts = accounts

		reg, err := agenttool.NewRegistry(morningtool.WorkspaceEntries(accounts, ws))
		if err != nil {
			t.Fatal(err)
		}
		if err := reg.Register(morningtool.OutboxEntries(accounts, obSvc, govOutboxChannels{store: store})...); err != nil {
			t.Fatal(err)
		}
		if err := reg.Register(morningtool.AutomationEntries(accounts, svc, nil)...); err != nil {
			t.Fatal(err)
		}
		aiSvc := ai.New(store, nil, reg, nil)
		cat := morningtool.NewCatalog(accounts, aiSvc, reg, nil)
		cat.SetOutboxReader(obSvc)
		cat.SetBotChecker(store)
		paSvc := pendingaction.New(store, accounts, cat, nil)
		cat.SetPendingActionEnqueuer(paSvc)
		if err := reg.Register(cat.Entries()...); err != nil {
			t.Fatal(err)
		}
		scripts := scriptsvc.New(cat, fixedResources{}, nil, agents, scriptStore)
		t.Cleanup(scripts.Close)
		svc.SetScriptRunner(scripts)

		roRule, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:           new("RO Rule"),
			PermissionMode: new(model.ChatPermissionReadOnly),
			Action:         &model.AutomationAction{Kind: "script", Code: `export default () => morning.call("doc.write", { path: "/ro/blocked.md", content: "nope" })`},
		})
		if err != nil {
			t.Fatal(err)
		}
		roRun, err := svc.Start(ctx, auth.LocalAdmin, roRule.ID)
		if err != nil {
			t.Fatal(err)
		}
		waitRunTerminal(t, ctx, svc, roRun.ID)
		roSaved, err := svc.records.Run(ctx, roRun.ID)
		if err != nil || roSaved.Status != "failed" || !strings.Contains(roSaved.Error, "read_only") {
			t.Fatalf("read_only doc.write run = (status=%q, err=%q), want failed with read_only", roSaved.Status, roSaved.Error)
		}

		stdRule, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:           new("STD Rule"),
			PermissionMode: new(model.ChatPermissionStandard),
			Action: &model.AutomationAction{
				Kind: "script",
				Code: `export default () => {
					const sent = morning.call("outbox.send", { channelID: "` + string(chID) + `", sessionID: "room-std", text: "needs confirm" });
					const queued = morning.call("automation.save", { op: "create", name: "Queued By Std", trigger: "manual", action: { kind: "script", code: "export default () => ({})" } });
					return { sent, queued };
				}`,
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		stdRun, err := svc.Start(ctx, auth.LocalAdmin, stdRule.ID)
		if err != nil {
			t.Fatal(err)
		}
		waitRunTerminal(t, ctx, svc, stdRun.ID)
		stdSaved, err := svc.records.Run(ctx, stdRun.ID)
		if err != nil || stdSaved.Status != "succeeded" {
			t.Fatalf("standard run status=%q err=%q, want succeeded", stdSaved.Status, stdSaved.Error)
		}
		tasks, _, err := obSvc.ListTasks(ctx, model.OutboxFilter{})
		if err != nil || len(tasks) != 1 || tasks[0].Requested != model.OutboxRequestedDraft || tasks[0].Status != model.OutboxStatusDraft || tasks[0].HoldReason != model.OutboxHoldPolicyDraft {
			t.Fatalf("standard outbox.send tasks = %+v (err=%v), want 1 requested=draft status=draft holdReason=policy_draft", tasks, err)
		}
		draftTasks, _, err := obSvc.ListTasks(ctx, model.OutboxFilter{Requested: model.OutboxRequestedDraft})
		if err != nil || len(draftTasks) != 1 || draftTasks[0].ID != tasks[0].ID {
			t.Fatalf("ListTasks(Requested=draft) = %+v (err=%v), want task %s", draftTasks, err, tasks[0].ID)
		}
		pendingRows, err := store.PendingActionsForRun(ctx, stdRun.ID)
		if err != nil || len(pendingRows) != 1 || pendingRows[0].ToolID != "automation.save" {
			t.Fatalf("standard automation.save pending_actions = %+v (err=%v), want 1 pending automation.save", pendingRows, err)
		}
		govSnap, err := pendingRows[0].GovernanceJSON.Decode[model.RunGovernance]()
		if err != nil || govSnap.PermissionMode != model.ChatPermissionStandard {
			t.Fatalf("pending_action GovernanceJSON.PermissionMode = %q (err=%v), want standard", govSnap.PermissionMode, err)
		}

		fullRule, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:           new("FULL Rule"),
			PermissionMode: new(model.ChatPermissionFullAccess),
			Action: &model.AutomationAction{
				Kind: "script",
				Code: `export default () => morning.call("outbox.send", { channelID: "` + string(chID) + `", sessionID: "room-full", text: "send immediately" })`,
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		fullRun, err := svc.Start(ctx, auth.LocalAdmin, fullRule.ID)
		if err != nil {
			t.Fatal(err)
		}
		waitRunTerminal(t, ctx, svc, fullRun.ID)
		fullSaved, err := svc.records.Run(ctx, fullRun.ID)
		if err != nil || fullSaved.Status != "succeeded" {
			t.Fatalf("full_access run status=%q err=%q, want succeeded", fullSaved.Status, fullSaved.Error)
		}
		tasks, _, err = obSvc.ListTasks(ctx, model.OutboxFilter{Statuses: []string{model.OutboxStatusPending}})
		if err != nil || len(tasks) != 1 || tasks[0].Requested != model.OutboxRequestedSend || tasks[0].HoldReason != "" {
			t.Fatalf("full_access outbox.send pending tasks = %+v (err=%v), want 1 requested=send pending with empty holdReason", tasks, err)
		}
	})
}
