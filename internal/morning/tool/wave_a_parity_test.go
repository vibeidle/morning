package tool_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	stderrors "errors"
	"strings"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/agent"
	agentdb "github.com/vibeidle/morning/internal/agent/db"
	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/admin"
	"github.com/vibeidle/morning/internal/morning/service/ai"
	"github.com/vibeidle/morning/internal/morning/service/apikey"
	"github.com/vibeidle/morning/internal/morning/service/attention"
	botservice "github.com/vibeidle/morning/internal/morning/service/bot"
	chatservice "github.com/vibeidle/morning/internal/morning/service/chat"
	executionservice "github.com/vibeidle/morning/internal/morning/service/execution"
	"github.com/vibeidle/morning/internal/morning/service/outbox"
	"github.com/vibeidle/morning/internal/morning/service/pendingaction"
	taskservice "github.com/vibeidle/morning/internal/morning/service/task"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/internal/workflow"
	workflowdb "github.com/vibeidle/morning/internal/workflow/db"
	workflowmodel "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

type parityOutboxChannels struct{ store *db.Store }

func (c parityOutboxChannels) GetChannel(ctx context.Context, id string) (model.Channel, error) {
	return c.store.Channel(ctx, id)
}
func (c parityOutboxChannels) SearchTools(context.Context, base.ChannelID, string) ([]model.ChannelTool, error) {
	return nil, nil
}
func (c parityOutboxChannels) CallTool(context.Context, model.ToolInvocation, func(model.ToolFrame) error) (jsontext.Value, error) {
	return nil, nil
}
func (c parityOutboxChannels) ToolTimeoutMax() time.Duration { return 15 * time.Second }

type parityChatSettings struct{}

func (parityChatSettings) Get(context.Context, string) (string, error)       { return `{}`, nil }
func (parityChatSettings) Set(context.Context, string, string, string) error { return nil }

// TestWaveAMorningChatFullParity verifies all Wave A Morning Chat tools and parity extensions
// across SQLite and PostgreSQL 18:
//   - bot.list / bot.save (create/update/delete + 409 references) / bot.lifecycle (disable/enable + two-phase CAS approval without deadlock)
//   - attention.list / pending_action.act (approve/reject/resolve + double-layer background run block)
//   - automation.save (schema fields + permissionMode) / automation.list (botID + onceConsumedAt) / automation.trial (in standardWriteAllowlist)
//   - run.list (botID, originKind, hideQuiet filters + output fields)
//   - chat.session (botID on create) / chat.list (botID output + filter)
//   - outbox.list (comma-separated status, botID, requested, q, summary counts) / outbox.act (op=resolve + background run block)
func TestWaveAMorningChatFullParity(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		ch, err := store.EnsureChannel(ctx, "discord", "parity-ch")
		if err != nil {
			t.Fatal(err)
		}

		wfStore := workflowdb.New(h)
		if err := wfStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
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
		ws := workspace.New(store, nil)
		if err := ws.Initialize(ctx); err != nil {
			t.Fatal(err)
		}

		engine, err := workflow.New(ctx, wfStore, 4, 4, func(error) {})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(engine.Close)
		execSvc := executionservice.New(store, wfStore, engine, agents)
		obSvc := outbox.New(store, nil, time.Second, nil)
		taskSvc := taskservice.New(store, accounts, nil, engine, wfStore, nil, 0)
		botSvc := botservice.New(store, engine, taskSvc, taskservice.ReconcileBotSchedule)
		reg, err := agenttool.NewRegistry(nil)
		if err != nil {
			t.Fatal(err)
		}
		aiSvc := ai.New(store, nil, reg, nil)
		chatSvc := chatservice.New(store, parityChatSettings{}, accounts, aiSvc, nil, nil, reg, agents, nil)
		attSvc := attention.New(store, accounts, obSvc, chatSvc)
		paSvc := pendingaction.New(store, accounts, nil, nil)

		for _, entries := range [][]agenttool.Entry{
			morningtool.WorkspaceEntries(accounts, ws),
			morningtool.BotEntries(accounts, botSvc),
			morningtool.AutomationEntries(accounts, taskSvc, execSvc),
			morningtool.AttentionEntries(accounts, attSvc),
			morningtool.PendingActionEntries(accounts, paSvc),
			morningtool.ChatEntries(accounts, chatSvc),
			morningtool.OutboxEntries(accounts, obSvc, parityOutboxChannels{store: store}),
		} {
			if err := reg.Register(entries...); err != nil {
				t.Fatal(err)
			}
		}
		cat := morningtool.NewCatalog(accounts, aiSvc, reg, nil)
		cat.SetOutboxReader(obSvc)
		cat.SetBotChecker(store)
		cat.SetPendingActionEnqueuer(paSvc)
		paSvc.SetCatalog(cat)
		if err := reg.Register(cat.Entries()...); err != nil {
			t.Fatal(err)
		}

		adminCtx := morningtool.WithAccess(ctx, morningtool.Access{
			Subject:       auth.LocalAdmin,
			Management:    true,
			ChatSessionID: "chat-mgmt-1",
			ExecutionID:   "chat-mgmt-1",
		})

		if err := morningtool.CheckChatPermission(model.ChatPermissionStandard, "bot.save", false); err == nil {
			t.Fatal("bot.save must NOT be in standardWriteAllowlist")
		}
		if err := morningtool.CheckChatPermission(model.ChatPermissionStandard, "bot.lifecycle", false); err == nil {
			t.Fatal("bot.lifecycle must NOT be in standardWriteAllowlist")
		}
		if err := morningtool.CheckChatPermission(model.ChatPermissionStandard, "pending_action.act", false); err == nil {
			t.Fatal("pending_action.act must NOT be in standardWriteAllowlist")
		}
		if err := morningtool.CheckChatPermission(model.ChatPermissionStandard, "automation.trial", false); err != nil {
			t.Fatalf("automation.trial must be in standardWriteAllowlist, got %v", err)
		}

		rawBot, err := cat.Call(adminCtx, "bot.save", "", jsontext.Value(`{
			"op": "create",
			"name": "Ops Desk",
			"description": "Operations assistant",
			"model": "gpt-6.2-sol"
		}`))
		if err != nil {
			t.Fatalf("bot.save create: %v", err)
		}
		var createdBot struct {
			ID              base.BotID `json:"id"`
			Slug            string     `json:"slug"`
			SoulPath        string     `json:"soulPath"`
			AutomationCount int64      `json:"automationCount"`
		}
		if err := json.Unmarshal([]byte(rawBot), &createdBot); err != nil || createdBot.ID == "" || createdBot.Slug != "Ops-Desk" || createdBot.SoulPath != "/bots/Ops-Desk/SOUL" {
			t.Fatalf("unexpected bot.save create output: %s (err=%v)", rawBot, err)
		}
		if strings.Contains(rawBot, `"stopEpoch"`) {
			t.Fatalf("bot.save output must not contain stopEpoch: %s", rawBot)
		}
		if _, err := cat.Call(adminCtx, "bot.save", "", jsontext.Value(`{"op":"update","botID":"`+string(createdBot.ID)+`","description":"Updated ops assistant"}`)); err != nil {
			t.Fatalf("bot.save update: %v", err)
		}

		rawSess, err := cat.Call(adminCtx, "chat.session", "", jsontext.Value(`{"op":"create","name":"Ops Session","botID":"`+string(createdBot.ID)+`"}`))
		if err != nil {
			t.Fatalf("chat.session create with botID: %v", err)
		}
		var createdSess struct {
			ID    string `json:"id"`
			BotID string `json:"botID"`
		}
		if err := json.Unmarshal([]byte(rawSess), &createdSess); err != nil || createdSess.BotID != string(createdBot.ID) {
			t.Fatalf("chat.session output = %s (err=%v), want botID=%s", rawSess, err, createdBot.ID)
		}
		if _, err := cat.Call(adminCtx, "chat.session", "", jsontext.Value(`{"op":"create","name":"Unbound Session"}`)); err != nil {
			t.Fatalf("chat.session create unbound: %v", err)
		}
		rawSessList, err := cat.Call(adminCtx, "chat.list", "", jsontext.Value(`{"kind":"sessions","botID":"`+string(createdBot.ID)+`"}`))
		if err != nil {
			t.Fatalf("chat.list filter by botID: %v", err)
		}
		var sessListResp struct {
			Items []struct {
				ID    string `json:"id"`
				BotID string `json:"botID"`
			} `json:"items"`
		}
		if err := json.Unmarshal([]byte(rawSessList), &sessListResp); err != nil || len(sessListResp.Items) != 1 || sessListResp.Items[0].ID != createdSess.ID {
			t.Fatalf("chat.list(botID) = %s (err=%v), want 1 item %s", rawSessList, err, createdSess.ID)
		}

		rawAuto, err := cat.Call(adminCtx, "automation.save", "", jsontext.Value(`{
			"op": "create",
			"name": "Ops Monitor",
			"botID": "`+string(createdBot.ID)+`",
			"trigger": "message",
			"permissionMode": "full_access",
			"sessionRules": [{"channelID":"`+string(ch.ID)+`","sessionIDs":["room-1"]}],
			"action": {"kind":"script","code":"export default () => ({ ok: true })"}
		}`))
		if err != nil {
			t.Fatalf("automation.save create: %v", err)
		}
		var createdAuto struct {
			ID base.TaskID `json:"id"`
		}
		if err := json.Unmarshal([]byte(rawAuto), &createdAuto); err != nil || createdAuto.ID == "" {
			t.Fatalf("unexpected automation.save output: %s (err=%v)", rawAuto, err)
		}

		consumedAt := sqltype.NormalizeTime(time.Now().Add(-time.Minute))
		if err := h.Write().WithContext(ctx).Model(&model.Automation{}).Where("id = ?", createdAuto.ID).Update("once_consumed_at", consumedAt).Error; err != nil {
			t.Fatal(err)
		}
		rawAutoList, err := cat.Call(adminCtx, "automation.list", "", jsontext.Value(`{"botID":"`+string(createdBot.ID)+`"}`))
		if err != nil {
			t.Fatalf("automation.list(botID): %v", err)
		}
		if !strings.Contains(rawAutoList, string(createdAuto.ID)) || !strings.Contains(rawAutoList, `"onceConsumedAt"`) {
			t.Fatalf("automation.list(botID) missing id or onceConsumedAt: %s", rawAutoList)
		}

		rawTrial, err := cat.Call(adminCtx, "automation.trial", "", jsontext.Value(`{"automationID":"`+string(createdAuto.ID)+`","channelID":"`+string(ch.ID)+`","sessionID":"room-1","message":"hello"}`))
		if err != nil {
			t.Fatalf("automation.trial: %v", err)
		}
		if !strings.Contains(rawTrial, `"matched":true`) {
			t.Fatalf("automation.trial unexpected output: %s", rawTrial)
		}

		rawBotDetail, err := cat.Call(adminCtx, "bot.list", "", jsontext.Value(`{"botID":"`+string(createdBot.ID)+`"}`))
		if err != nil {
			t.Fatalf("bot.list(botID): %v", err)
		}
		var botDetail struct {
			BoundAutomationIDs  []string `json:"boundAutomationIDs"`
			BoundChatSessionIDs []string `json:"boundChatSessionIDs"`
		}
		if err := json.Unmarshal([]byte(rawBotDetail), &botDetail); err != nil || len(botDetail.BoundAutomationIDs) != 1 || len(botDetail.BoundChatSessionIDs) != 1 {
			t.Fatalf("bot.list(botID) refs = %s (err=%v)", rawBotDetail, err)
		}

		if _, err := cat.Call(adminCtx, "bot.save", "", jsontext.Value(`{"op":"delete","botID":"`+string(createdBot.ID)+`"}`)); err == nil {
			t.Fatal("expected bot.save delete conflict when references exist")
		} else {
			withData, ok := stderrors.AsType[interface {
				error
				Data() map[string]any
			}](err)
			if !ok {
				t.Fatalf("bot.save delete conflict missing WithData wrapper: err=%v", err)
			}
			data := withData.Data()
			if data == nil || data["automationIDs"] == nil || data["chatSessionIDs"] == nil {
				t.Fatalf("bot.save delete conflict missing WithData references: err=%v data=%v", err, data)
			}
		}

		cfgJSON, _ := sqltype.EncodeJSON(model.RunConfig{Name: "Ops Bot Reply"})
		botRun := workflowmodel.Run{
			ID:           base.NewRunID(),
			AutomationID: string(createdAuto.ID),
			BotID:        string(createdBot.ID),
			OriginKind:   model.RunOriginMessage,
			Title:        "Ops Bot Reply",
			Summary:      "Replied to alert",
			Config:       cfgJSON,
			Status:       "succeeded",
			StartedAt:    time.Now().UTC(),
			FinishedAt:   time.Now().UTC(),
		}
		if err := h.Write().WithContext(ctx).Create(&botRun).Error; err != nil {
			t.Fatal(err)
		}
		quietRun := workflowmodel.Run{
			ID:           base.NewRunID(),
			AutomationID: string(createdAuto.ID),
			BotID:        string(createdBot.ID),
			OriginKind:   model.RunOriginMessage,
			Title:        "Quiet Tick",
			Config:       cfgJSON,
			Status:       "succeeded",
			StartedAt:    time.Now().UTC(),
			FinishedAt:   time.Now().UTC(),
		}
		if err := h.Write().WithContext(ctx).Create(&quietRun).Error; err != nil {
			t.Fatal(err)
		}
		rawRuns, err := cat.Call(adminCtx, "run.list", "", jsontext.Value(`{"botID":"`+string(createdBot.ID)+`","originKind":"message","hideQuiet":true}`))
		if err != nil {
			t.Fatalf("run.list: %v", err)
		}
		var runsResp struct {
			Items []struct {
				ID         base.RunID `json:"id"`
				BotID      string     `json:"botID"`
				OriginKind string     `json:"originKind"`
				Title      string     `json:"title"`
			} `json:"items"`
		}
		if err := json.Unmarshal([]byte(rawRuns), &runsResp); err != nil || len(runsResp.Items) != 1 || runsResp.Items[0].ID != botRun.ID || runsResp.Items[0].BotID != string(createdBot.ID) || runsResp.Items[0].OriginKind != model.RunOriginMessage || runsResp.Items[0].Title != "Ops Bot Reply" {
			t.Fatalf("run.list(botID,originKind,hideQuiet) = %s (err=%v)", rawRuns, err)
		}

		obDraft, err := obSvc.CreateTask(ctx, model.OutboxDraft{
			Name:       "UncertainOpsAlert",
			Targets:    []model.OutboxTarget{{ChannelID: string(ch.ID), SessionID: "room-1"}},
			Candidates: []model.OutboxCandidateDraft{{Contents: []model.OutboxContentItem{{Type: base.MessageTypeText, Content: "alert"}}}},
			Requested:  model.OutboxRequestedDraft,
			Reason:     "ops-alert-reason",
			AuthorKind: model.OutboxAuthorRun,
			AuthorID:   string(botRun.ID),
			RunID:      string(botRun.ID),
			BotID:      string(createdBot.ID),
			Authorized: true,
			Subject:    auth.LocalAdmin,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := h.Write().WithContext(ctx).Model(&model.Outbox{}).Where("id = ?", obDraft.ID).Updates(map[string]any{"status": model.OutboxStatusFailed, "failed_count": 1}).Error; err != nil {
			t.Fatal(err)
		}
		if err := h.Write().WithContext(ctx).Model(&model.OutboxTarget{}).Where("outbox_id = ?", obDraft.ID).Updates(map[string]any{"status": model.OutboxTargetStatusFailed, "outcome_unknown": true}).Error; err != nil {
			t.Fatal(err)
		}
		rawObList, err := cat.Call(adminCtx, "outbox.list", "", jsontext.Value(`{"status":"draft,failed","botID":"`+string(createdBot.ID)+`","requested":"draft","q":"UncertainOps"}`))
		if err != nil {
			t.Fatalf("outbox.list: %v", err)
		}
		if !strings.Contains(rawObList, obDraft.ID) || !strings.Contains(rawObList, `"failedCount":1`) || !strings.Contains(rawObList, `"totalCount":1`) {
			t.Fatalf("outbox.list output missing expected summary fields: %s", rawObList)
		}

		bgCtx := morningtool.WithAccess(ctx, morningtool.Access{
			Subject:      auth.LocalAdmin,
			Management:   true,
			ExecutionID:  string(botRun.ID),
			RunID:        botRun.ID,
			AutomationID: createdAuto.ID,
			BotID:        createdBot.ID,
		})
		bgPolicyCtx := morningtool.WithRunPolicy(bgCtx, morningtool.RunPolicy{
			BotID:          createdBot.ID,
			HasBot:         true,
			AutomationID:   createdAuto.ID,
			RunID:          botRun.ID,
			PermissionMode: model.ChatPermissionFullAccess,
			IsBackground:   true,
		})
		if _, err := cat.Call(bgPolicyCtx, "outbox.act", "", jsontext.Value(`{"op":"resolve","outboxID":"`+obDraft.ID+`","note":"bg"}`)); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("background outbox.act resolve (policy) err = %v, want ErrPermissionDenied", err)
		}
		if _, err := cat.Call(bgCtx, "outbox.act", "", jsontext.Value(`{"op":"resolve","outboxID":"`+obDraft.ID+`","note":"bg"}`)); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("background outbox.act resolve (handler) err = %v, want ErrPermissionDenied", err)
		}
		if _, err := cat.Call(adminCtx, "outbox.act", "", jsontext.Value(`{"op":"resolve","outboxID":"`+obDraft.ID+`","action":"mark_resolved","note":"checked manually"}`)); err != nil {
			t.Fatalf("admin outbox.act resolve: %v", err)
		}

		disableArgs := jsontext.Value(`{"op":"disable","botID":"` + string(createdBot.ID) + `"}`)
		disableDigest, _ := morningtool.CanonicalArgsDigest(disableArgs)
		disableTool, err := cat.ResolveTarget(adminCtx, "bot.lifecycle", "")
		if err != nil {
			t.Fatalf("ResolveTarget bot.lifecycle: %v", err)
		}
		paLifecycle, _, err := paSvc.EnqueuePendingAction(ctx, morningtool.PendingActionEnqueueInput{
			RunID:            botRun.ID,
			AutomationID:     createdAuto.ID,
			BotID:            createdBot.ID,
			BotStopEpoch:     0,
			ToolID:           "bot.lifecycle",
			ToolTitle:        disableTool.Name,
			DescriptorDigest: morningtool.DescriptorDigest(disableTool, ""),
			Governance: &model.RunGovernance{
				BotID:          createdBot.ID,
				BotStopEpoch:   0,
				HasBot:         true,
				AutomationID:   createdAuto.ID,
				PermissionMode: model.ChatPermissionStandard,
				IsBackground:   true,
			},
			Args:       disableArgs,
			ArgsDigest: disableDigest,
		})
		if err != nil {
			t.Fatalf("EnqueuePendingAction bot.lifecycle: %v", err)
		}
		docArgs := jsontext.Value(`{"path":"/notes/pa-test.md","content":"hello"}`)
		docDigest, _ := morningtool.CanonicalArgsDigest(docArgs)
		docTool, err := cat.ResolveTarget(adminCtx, "doc.write", "")
		if err != nil {
			t.Fatal(err)
		}
		paReject, _, err := paSvc.EnqueuePendingAction(ctx, morningtool.PendingActionEnqueueInput{
			RunID:            botRun.ID,
			AutomationID:     createdAuto.ID,
			BotID:            createdBot.ID,
			BotStopEpoch:     0,
			ToolID:           "doc.write",
			ToolTitle:        docTool.Name,
			DescriptorDigest: morningtool.DescriptorDigest(docTool, ""),
			Args:             docArgs,
			ArgsDigest:       docDigest,
		})
		if err != nil {
			t.Fatal(err)
		}

		rawAtt, err := cat.Call(adminCtx, "attention.list", "", jsontext.Value(`{"bucket":"action","botID":"`+string(createdBot.ID)+`"}`))
		if err != nil {
			t.Fatalf("attention.list: %v", err)
		}
		if !strings.Contains(rawAtt, string(paLifecycle.ID)) || !strings.Contains(rawAtt, string(paReject.ID)) {
			t.Fatalf("attention.list(action) missing pending actions: %s", rawAtt)
		}

		if _, err := cat.Call(bgPolicyCtx, "pending_action.act", "", jsontext.Value(`{"op":"approve","actionID":"`+string(paReject.ID)+`"}`)); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("background pending_action.act (policy) err = %v, want ErrPermissionDenied", err)
		}
		if _, err := cat.Call(bgCtx, "pending_action.act", "", jsontext.Value(`{"op":"approve","actionID":"`+string(paReject.ID)+`"}`)); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("background pending_action.act (handler) err = %v, want ErrPermissionDenied", err)
		}

		if _, err := cat.Call(adminCtx, "pending_action.act", "", jsontext.Value(`{"op":"reject","actionID":"`+string(paReject.ID)+`","reason":"not needed"}`)); err != nil {
			t.Fatalf("pending_action.act reject: %v", err)
		}

		rawApproved, err := cat.Call(adminCtx, "pending_action.act", "", jsontext.Value(`{"op":"approve","actionID":"`+string(paLifecycle.ID)+`"}`))
		if err != nil {
			t.Fatalf("pending_action.act approve bot.lifecycle disable failed (deadlock/conflict?): %v", err)
		}
		if !strings.Contains(rawApproved, `"state":"succeeded"`) {
			t.Fatalf("expected bot.lifecycle disable pending_action to succeed via CAS, got: %s", rawApproved)
		}
		disabledBot, err := botSvc.Get(ctx, createdBot.ID)
		if err != nil || disabledBot.Enabled || disabledBot.StopEpoch < 1 {
			t.Fatalf("expected bot disabled with bumped stop_epoch, got %+v (err=%v)", disabledBot, err)
		}

		rawEnabled, err := cat.Call(adminCtx, "bot.lifecycle", "", jsontext.Value(`{"op":"enable","botID":"`+string(createdBot.ID)+`"}`))
		if err != nil {
			t.Fatalf("bot.lifecycle enable: %v", err)
		}
		if !strings.Contains(rawEnabled, `"enabled":true`) {
			t.Fatalf("expected bot re-enabled, got: %s", rawEnabled)
		}
	})
}

// TestWaveAFixM1M5M6M7M11ParityRegressions covers M1, M5, M6, M7, and M11 on SQLite and PostgreSQL 18.
func TestWaveAFixM1M5M6M7M11ParityRegressions(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		ch, err := store.EnsureChannel(ctx, "discord", "wavea-fix-ch")
		if err != nil {
			t.Fatal(err)
		}

		wfStore := workflowdb.New(h)
		if err := wfStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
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
		ws := workspace.New(store, nil)
		if err := ws.Initialize(ctx); err != nil {
			t.Fatal(err)
		}
		engine, err := workflow.New(ctx, wfStore, 4, 4, func(error) {})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(engine.Close)
		execSvc := executionservice.New(store, wfStore, engine, agents)
		obSvc := outbox.New(store, nil, time.Second, nil)
		taskSvc := taskservice.New(store, accounts, nil, engine, wfStore, nil, 0)
		botSvc := botservice.New(store, engine, taskSvc, taskservice.ReconcileBotSchedule)
		reg, err := agenttool.NewRegistry(nil)
		if err != nil {
			t.Fatal(err)
		}
		aiSvc := ai.New(store, nil, reg, nil)
		chatSvc := chatservice.New(store, parityChatSettings{}, accounts, aiSvc, nil, nil, reg, agents, nil)
		attSvc := attention.New(store, accounts, obSvc, chatSvc)
		paSvc := pendingaction.New(store, accounts, nil, nil)

		for _, entries := range [][]agenttool.Entry{
			morningtool.WorkspaceEntries(accounts, ws),
			morningtool.BotEntries(accounts, botSvc),
			morningtool.AutomationEntries(accounts, taskSvc, execSvc),
			morningtool.AttentionEntries(accounts, attSvc),
			morningtool.PendingActionEntries(accounts, paSvc),
			morningtool.ChatEntries(accounts, chatSvc),
			morningtool.OutboxEntries(accounts, obSvc, parityOutboxChannels{store: store}),
		} {
			if err := reg.Register(entries...); err != nil {
				t.Fatal(err)
			}
		}
		cat := morningtool.NewCatalog(accounts, aiSvc, reg, nil)
		cat.SetOutboxReader(obSvc)
		cat.SetBotChecker(store)
		cat.SetPendingActionEnqueuer(paSvc)
		paSvc.SetCatalog(cat)
		if err := reg.Register(cat.Entries()...); err != nil {
			t.Fatal(err)
		}

		adminCtx := morningtool.WithAccess(ctx, morningtool.Access{
			Subject:       auth.LocalAdmin,
			Management:    true,
			ChatSessionID: "chat-fix-1",
			ChatMessageID: "msg-fix-1",
			ExecutionID:   "chat-fix-1",
		})

		if _, err := cat.Call(adminCtx, "bot.save", "", jsontext.Value(`{"op":"create","slug":"forbidden-slug","name":"Slug Bot"}`)); !errors.Is(err, errors.ErrInvalidArgument) || !agenttool.IsCorrectable(err) {
			t.Fatalf("bot.save create with client slug err = %v (correctable=%v), want Correctable ErrInvalidArgument", err, agenttool.IsCorrectable(err))
		}

		rawBot, err := cat.Call(adminCtx, "bot.save", "", jsontext.Value(`{
			"op": "create",
			"name": "Wave A Fix Bot"
		}`))
		if err != nil {
			t.Fatalf("bot.save create: %v", err)
		}
		var createdBot struct {
			ID base.BotID `json:"id"`
		}
		if err := json.Unmarshal([]byte(rawBot), &createdBot); err != nil || createdBot.ID == "" {
			t.Fatalf("unmarshal created bot: %v (%s)", err, rawBot)
		}

		rawBotDetail, err := cat.Call(adminCtx, "bot.list", "", jsontext.Value(`{"botID":"`+string(createdBot.ID)+`"}`))
		if err != nil {
			t.Fatalf("bot.list detail: %v", err)
		}
		var detailMap map[string]any
		if err := json.Unmarshal([]byte(rawBotDetail), &detailMap); err != nil {
			t.Fatal(err)
		}
		if _, hasAuto := detailMap["boundAutomationIDs"]; !hasAuto {
			t.Fatalf("M11: bot.list detail omitted boundAutomationIDs when empty: %s", rawBotDetail)
		}
		if _, hasChat := detailMap["boundChatSessionIDs"]; !hasChat {
			t.Fatalf("M11: bot.list detail omitted boundChatSessionIDs when empty: %s", rawBotDetail)
		}

		rawS1, err := cat.Call(adminCtx, "chat.session", "", jsontext.Value(`{"op":"create","name":"Bot Sess 1","botID":"`+string(createdBot.ID)+`"}`))
		if err != nil {
			t.Fatalf("create chat session 1: %v", err)
		}
		rawS2, err := cat.Call(adminCtx, "chat.session", "", jsontext.Value(`{"op":"create","name":"Bot Sess 2","botID":"`+string(createdBot.ID)+`"}`))
		if err != nil {
			t.Fatalf("create chat session 2: %v", err)
		}
		if _, err := cat.Call(adminCtx, "chat.session", "", jsontext.Value(`{"op":"create","name":"Unbound Sess"}`)); err != nil {
			t.Fatalf("create unbound chat session: %v", err)
		}
		var s1, s2 struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal([]byte(rawS1), &s1)
		_ = json.Unmarshal([]byte(rawS2), &s2)

		if _, err := cat.Call(adminCtx, "chat.list", "", jsontext.Value(`{"kind":"sessions","botID":"`+string(createdBot.ID)+`","limit":-1}`)); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("M7: chat.list limit=-1 err = %v, want ErrInvalidArgument", err)
		}
		if _, err := cat.Call(adminCtx, "chat.list", "", jsontext.Value(`{"kind":"sessions","botID":"`+string(createdBot.ID)+`","limit":501}`)); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("M7: chat.list limit=501 err = %v, want ErrInvalidArgument", err)
		}

		type chatPageResp struct {
			Items []struct {
				ID    string `json:"id"`
				BotID string `json:"botID"`
			} `json:"items"`
			Pagination base.Pagination `json:"pagination"`
		}
		rawP1, err := cat.Call(adminCtx, "chat.list", "", jsontext.Value(`{"kind":"sessions","botID":"`+string(createdBot.ID)+`","limit":1}`))
		if err != nil {
			t.Fatalf("M7: chat.list page 1: %v", err)
		}
		var p1 chatPageResp
		if err := json.Unmarshal([]byte(rawP1), &p1); err != nil {
			t.Fatal(err)
		}
		if len(p1.Items) != 1 || p1.Items[0].BotID != string(createdBot.ID) || !p1.Pagination.HasMoreAfter || p1.Pagination.AfterCursor == "" {
			t.Fatalf("M7: chat.list page 1 got %s, want 1 bot session with has_more_after=true and after_cursor", rawP1)
		}

		rawP2, err := cat.Call(adminCtx, "chat.list", "", jsontext.Value(`{"kind":"sessions","botID":"`+string(createdBot.ID)+`","limit":1,"cursor":"`+p1.Pagination.AfterCursor+`"}`))
		if err != nil {
			t.Fatalf("M7: chat.list page 2: %v", err)
		}
		var p2 chatPageResp
		if err := json.Unmarshal([]byte(rawP2), &p2); err != nil {
			t.Fatal(err)
		}
		if len(p2.Items) != 1 || p2.Items[0].BotID != string(createdBot.ID) || p2.Items[0].ID == p1.Items[0].ID || p2.Pagination.HasMoreAfter || !p2.Pagination.HasMoreBefore || p2.Pagination.BeforeCursor == "" {
			t.Fatalf("M7: chat.list page 2 got %s, want second distinct bot session with has_more_after=false, has_more_before=true", rawP2)
		}

		rawBack, err := cat.Call(adminCtx, "chat.list", "", jsontext.Value(`{"kind":"sessions","botID":"`+string(createdBot.ID)+`","limit":1,"before":"`+p2.Pagination.BeforeCursor+`"}`))
		if err != nil {
			t.Fatalf("M7: chat.list backward: %v", err)
		}
		var pBack chatPageResp
		if err := json.Unmarshal([]byte(rawBack), &pBack); err != nil {
			t.Fatal(err)
		}
		if len(pBack.Items) != 1 || pBack.Items[0].ID != p1.Items[0].ID || pBack.Pagination.HasMoreBefore || !pBack.Pagination.HasMoreAfter {
			t.Fatalf("M7: chat.list backward got %s, want first session %s", rawBack, p1.Items[0].ID)
		}

		obFailed, err := obSvc.CreateTask(ctx, model.OutboxDraft{
			Name:    "PartialFailM6",
			Targets: []model.OutboxTarget{{ChannelID: string(ch.ID), SessionID: "room-m6"}},
			Candidates: []model.OutboxCandidateDraft{{
				Contents: []model.OutboxContentItem{
					{Type: base.MessageTypeText, Content: "part-0"},
					{Type: base.MessageTypeText, Content: "part-1"},
				},
			}},
			Requested:  model.OutboxRequestedDraft,
			Reason:     "m6-partial-reason",
			AuthorKind: model.OutboxAuthorPrincipal,
			AuthorID:   auth.LocalAdmin,
			Authorized: true,
			Subject:    auth.LocalAdmin,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := h.Write().WithContext(ctx).Model(&model.Outbox{}).Where("id = ?", obFailed.ID).Updates(map[string]any{"status": model.OutboxStatusFailed, "failed_count": 1, "selected_candidate": int64(0)}).Error; err != nil {
			t.Fatal(err)
		}
		if err := h.Write().WithContext(ctx).Model(&model.OutboxTarget{}).Where("outbox_id = ?", obFailed.ID).Updates(map[string]any{"status": model.OutboxTargetStatusFailed, "outcome_unknown": true}).Error; err != nil {
			t.Fatal(err)
		}

		resolveArgs := jsontext.Value(`{"op":"resolve","outboxID":"` + obFailed.ID + `","action":"create_remaining_draft","selectedContentIndexes":[0],"requestID":"req-m6-1","note":"resend first part"}`)
		bgCtx := morningtool.WithAccess(ctx, morningtool.Access{
			Subject:      auth.LocalAdmin,
			Management:   true,
			RunID:        base.NewRunID(),
			AutomationID: base.NewTaskID(),
			BotID:        createdBot.ID,
		})
		if _, err := cat.Call(bgCtx, "outbox.act", "", resolveArgs); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("M6: background outbox.act resolve create_remaining_draft err = %v, want ErrPermissionDenied", err)
		}

		rawRes1, err := cat.Call(adminCtx, "outbox.act", "", resolveArgs)
		if err != nil {
			t.Fatalf("M6: admin outbox.act resolve create_remaining_draft: %v", err)
		}
		var res1 struct {
			Task struct {
				OutboxID string `json:"outboxID"`
			} `json:"task"`
			Draft struct {
				OutboxID string `json:"outboxID"`
			} `json:"draft"`
		}
		if err := json.Unmarshal([]byte(rawRes1), &res1); err != nil || res1.Draft.OutboxID == "" {
			t.Fatalf("M6: expected created draft, got %s (err=%v)", rawRes1, err)
		}
		rawRes2, err := cat.Call(adminCtx, "outbox.act", "", resolveArgs)
		if err != nil {
			t.Fatalf("M6: replay outbox.act resolve create_remaining_draft: %v", err)
		}
		var res2 struct {
			Draft struct {
				OutboxID string `json:"outboxID"`
			} `json:"draft"`
		}
		if err := json.Unmarshal([]byte(rawRes2), &res2); err != nil || res2.Draft.OutboxID != res1.Draft.OutboxID {
			t.Fatalf("M6: replay returned different draft: first=%s second=%s", res1.Draft.OutboxID, res2.Draft.OutboxID)
		}
		if allOutbox, total, err := obSvc.ListTasks(ctx, model.OutboxFilter{}); err != nil || total != 2 || len(allOutbox) != 2 {
			t.Fatalf("M6: expected exactly 2 outbox rows (original + 1 remaining draft), got total=%d err=%v", total, err)
		}

		autoRow, err := taskSvc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:           new("M5 Rule"),
			BotID:          &createdBot.ID,
			Trigger:        new("manual"),
			PermissionMode: new(model.ChatPermissionFullAccess),
			Action:         &model.AutomationAction{Kind: "script", Code: `export default () => ({ ok: true })`},
		})
		if err != nil {
			t.Fatal(err)
		}

		disableArgs := jsontext.Value(`{"op":"disable","botID":"` + string(createdBot.ID) + `"}`)
		disableDigest, _ := morningtool.CanonicalArgsDigest(disableArgs)
		disableTool, err := cat.ResolveTarget(adminCtx, "bot.lifecycle", "")
		if err != nil {
			t.Fatal(err)
		}
		paDisable, _, err := paSvc.EnqueuePendingAction(ctx, morningtool.PendingActionEnqueueInput{
			RunID:            base.NewRunID(),
			AutomationID:     autoRow.ID,
			BotID:            createdBot.ID,
			BotStopEpoch:     0,
			ToolID:           "bot.lifecycle",
			ToolTitle:        disableTool.Name,
			DescriptorDigest: morningtool.DescriptorDigest(disableTool, ""),
			Governance: &model.RunGovernance{
				BotID:          createdBot.ID,
				BotStopEpoch:   0,
				HasBot:         true,
				AutomationID:   autoRow.ID,
				PermissionMode: model.ChatPermissionStandard,
				IsBackground:   true,
			},
			Args:       disableArgs,
			ArgsDigest: disableDigest,
		})
		if err != nil {
			t.Fatalf("M5: enqueue bot.lifecycle disable: %v", err)
		}

		permFn := func(context.Context) string { return model.ChatPermissionStandard }
		stdChatCtx := morningtool.WithPermissionModeFunc(adminCtx, permFn)
		stdChatCtx = morningtool.WithCallGuard(stdChatCtx, morningtool.ChatPermissionGuard(permFn))
		approveArgs := jsontext.Value(`{"op":"approve","actionID":"` + string(paDisable.ID) + `","requestID":"req-m5-chat-std"}`)
		_, err = cat.Call(stdChatCtx, "pending_action.act", "", approveArgs)
		deferred, ok := stderrors.AsType[*agenttool.Deferred](err)
		if !ok || deferred == nil || deferred.ToolID != "pending_action.act" {
			t.Fatalf("M5: expected Deferred approval card for pending_action.act in standard mode, got err=%v", err)
		}

		paTool, err := cat.ResolveTarget(adminCtx, "pending_action.act", "")
		if err != nil {
			t.Fatal(err)
		}
		execStdCtx := morningtool.WithExpectedDescriptorDigest(stdChatCtx, deferred.DescriptorDigest)
		callID := base.NewToolCallID()
		rawApproveOut, err := cat.ExecuteWithCallID(execStdCtx, paTool, approveArgs, callID, deferred.ArgsDigest)
		if err != nil {
			t.Fatalf("M5: ExecuteWithCallID(pending_action.act approve) under standard guard failed: %v", err)
		}
		if !strings.Contains(rawApproveOut, `"state":"succeeded"`) {
			t.Fatalf("M5: expected pending_action state=succeeded, got %s", rawApproveOut)
		}
		disabledBot, err := botSvc.Get(ctx, createdBot.ID)
		if err != nil || disabledBot.Enabled || disabledBot.StopEpoch < 1 {
			t.Fatalf("M5: expected bot disabled after standard-mode Chat approval of pending_action.act, got %+v (err=%v)", disabledBot, err)
		}
		if _, err := cat.ExecuteWithCallID(execStdCtx, paTool, approveArgs, callID, deferred.ArgsDigest); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("M5: reusing one-shot callID must fail with ErrPermissionDenied, got %v", err)
		}
	})
}

// TestR2BotSaveSchemaValidationBeforeApproval verifies M11 on SQLite and PostgreSQL 18:
// bot.save JSON Schema rejects invalid create/update/delete payloads BEFORE Chat standard-mode
// approval generates a doomed Deferred card, while allowing valid create, slug-less update, and botID-only delete.
func TestR2BotSaveSchemaValidationBeforeApproval(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()

		wfStore := workflowdb.New(h)
		if err := wfStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		engine, err := workflow.New(ctx, wfStore, 2, 2, func(error) {})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(engine.Close)

		keys := apikey.New(store)
		accounts, err := admin.New(ctx, store, nil, keys, "", "")
		if err != nil {
			t.Fatal(err)
		}
		taskSvc := taskservice.New(store, accounts, nil, engine, wfStore, nil, 0)
		botSvc := botservice.New(store, engine, taskSvc, taskservice.ReconcileBotSchedule)
		reg, err := agenttool.NewRegistry(morningtool.BotEntries(accounts, botSvc))
		if err != nil {
			t.Fatal(err)
		}
		aiSvc := ai.New(store, nil, reg, nil)
		cat := morningtool.NewCatalog(accounts, aiSvc, reg, nil)
		cat.SetBotChecker(store)
		if err := reg.Register(cat.Entries()...); err != nil {
			t.Fatal(err)
		}

		adminCtx := morningtool.WithAccess(ctx, morningtool.Access{
			Subject:       auth.LocalAdmin,
			Management:    true,
			ChatSessionID: "chat-r2-m11",
			ChatMessageID: "msg-r2-m11",
			ExecutionID:   "chat-r2-m11",
		})
		desc, err := cat.Resolve(adminCtx, "bot.save")
		if err != nil {
			t.Fatalf("Resolve bot.save: %v", err)
		}
		schema, err := agenttool.CompileSchema(desc.InputSchema)
		if err != nil {
			t.Fatalf("CompileSchema bot.save: %v", err)
		}

		invalidCases := []struct {
			name string
			raw  string
		}{
			{"create_with_slug", `{"op":"create","slug":"test","name":"R2"}`},
			{"create_with_avatar", `{"op":"create","name":"R2","avatar":"shield"}`},
			{"create_missing_name", `{"op":"create"}`},
			{"create_empty_name", `{"op":"create","name":""}`},
			{"create_whitespace_name", `{"op":"create","name":"   "}`},
			{"create_with_botID", `{"op":"create","botID":"bot_1","name":"R2"}`},
			{"update_with_slug", `{"op":"update","botID":"bot_1","slug":"new-slug"}`},
			{"update_with_avatar", `{"op":"update","botID":"bot_1","avatar":"shield"}`},
			{"update_with_soul", `{"op":"update","botID":"bot_1","soul":"# changed"}`},
			{"update_missing_botID", `{"op":"update","name":"Updated"}`},
			{"update_empty_botID", `{"op":"update","botID":"","name":"Updated"}`},
			{"update_bare_no_fields", `{"op":"update","botID":"bot_1"}`},
			{"delete_missing_botID", `{"op":"delete"}`},
			{"delete_empty_botID", `{"op":"delete","botID":""}`},
			{"delete_extra_field", `{"op":"delete","botID":"bot_1","name":"Extra"}`},
		}
		for _, tc := range invalidCases {
			if err := agenttool.ValidateJSON(schema, jsontext.Value(tc.raw)); err == nil {
				t.Fatalf("M11 ValidateJSON(%s) = nil, want schema validation error for %s", tc.name, tc.raw)
			}
		}

		validCases := []struct {
			name string
			raw  string
		}{
			{"create_valid", `{"op":"create","name":"R2","soul":"# R2\nHelper"}`},
			{"update_without_slug", `{"op":"update","botID":"bot_1","name":"Updated"}`},
			{"delete_botID_only", `{"op":"delete","botID":"bot_1"}`},
		}
		for _, tc := range validCases {
			if err := agenttool.ValidateJSON(schema, jsontext.Value(tc.raw)); err != nil {
				t.Fatalf("M11 ValidateJSON(%s) unexpected error for %s: %v", tc.name, tc.raw, err)
			}
		}

		permFn := func(context.Context) string { return model.ChatPermissionStandard }
		stdChatCtx := morningtool.WithPermissionModeFunc(adminCtx, permFn)
		stdChatCtx = morningtool.WithCallGuard(stdChatCtx, morningtool.ChatPermissionGuard(permFn))

		for _, tc := range []struct {
			name    string
			raw     string
			wantErr string
		}{
			{"create_with_slug", `{"op":"create","slug":"test","name":"R2"}`, ""},
			{"create_with_avatar", `{"op":"create","name":"R2","avatar":"shield"}`, "unexpected avatar"},
			{"create_missing_name", `{"op":"create"}`, ""},
			{"create_with_botID", `{"op":"create","botID":"bot_1","name":"R2"}`, ""},
			{"update_missing_botID", `{"op":"update","name":"Updated"}`, ""},
			{"delete_missing_botID", `{"op":"delete"}`, ""},
		} {
			_, err := cat.Call(stdChatCtx, "bot.save", "", jsontext.Value(tc.raw))
			if deferred, isDeferred := stderrors.AsType[*agenttool.Deferred](err); isDeferred && deferred != nil {
				t.Fatalf("M11 violation (%s): standard-mode Call generated Deferred approval card for invalid args %s", tc.name, tc.raw)
			}
			if !errors.Is(err, errors.ErrInvalidArgument) || !agenttool.IsCorrectable(err) {
				t.Fatalf("M11 (%s): Call(%s) err = %v (correctable=%v), want correctable ErrInvalidArgument", tc.name, tc.raw, err, agenttool.IsCorrectable(err))
			}
			if tc.wantErr != "" && !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("M11 (%s): Call(%s) err = %q, want substring %q", tc.name, tc.raw, err.Error(), tc.wantErr)
			}
		}

		for _, tc := range validCases {
			_, err := cat.Call(stdChatCtx, "bot.save", "", jsontext.Value(tc.raw))
			deferred, isDeferred := stderrors.AsType[*agenttool.Deferred](err)
			if !isDeferred || deferred == nil || deferred.ToolID != "bot.save" {
				t.Fatalf("M11 (%s): standard-mode Call(%s) expected Deferred approval card, got err=%v", tc.name, tc.raw, err)
			}
		}
	})
}

func TestAutomationSaveSendersThroughCatalogCall(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()

		wfStore := workflowdb.New(h)
		if err := wfStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		engine, err := workflow.New(ctx, wfStore, 2, 2, func(error) {})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(engine.Close)

		ch, err := store.EnsureChannel(ctx, "test", "senders-ch")
		if err != nil {
			t.Fatal(err)
		}
		keys := apikey.New(store)
		accounts, err := admin.New(ctx, store, nil, keys, "", "")
		if err != nil {
			t.Fatal(err)
		}
		taskSvc := taskservice.New(store, accounts, nil, engine, wfStore, nil, 0)
		reg, err := agenttool.NewRegistry(morningtool.AutomationEntries(accounts, taskSvc, nil))
		if err != nil {
			t.Fatal(err)
		}
		aiSvc := ai.New(store, nil, reg, nil)
		cat := morningtool.NewCatalog(accounts, aiSvc, reg, nil)
		if err := reg.Register(cat.Entries()...); err != nil {
			t.Fatal(err)
		}

		adminCtx := morningtool.WithAccess(ctx, morningtool.Access{
			Subject:       auth.LocalAdmin,
			Management:    true,
			ChatSessionID: "chat-senders",
			ChatMessageID: "msg-senders",
			ExecutionID:   "chat-senders",
		})

		baseArgs := func(name, sendersJSON string) jsontext.Value {
			return jsontext.Value(`{"op":"create","name":"` + name + `","trigger":"message","sessionRules":[{"channelID":"` + string(ch.ID) + `","sessionIDs":["room-1"]}],"action":{"kind":"script","code":"export default () => ({})"},"senders":` + sendersJSON + `}`)
		}

		for _, tc := range []struct {
			name    string
			senders string
		}{
			{"empty_object", `{}`},
			{"empty_allow", `{"allow":[]}`},
			{"null_allow", `{"allow":null}`},
			{"valid_identity_uri", `{"allow":["morning://channels/` + string(ch.ID) + `/contacts/contact_synth_1"]}`},
		} {
			if _, err := cat.Call(adminCtx, "automation.save", "", baseArgs("Rule "+tc.name, tc.senders)); err != nil {
				t.Fatalf("Catalog.Call automation.save (%s) unexpected error: %v", tc.name, err)
			}
		}

		_, err = cat.Call(adminCtx, "automation.save", "", baseArgs("Rule bare_id", `{"allow":["uid_abc"]}`))
		if err == nil {
			t.Fatal("Catalog.Call automation.save with bare sender ID succeeded, want error")
		}
		if !strings.Contains(err.Error(), "uid_abc") || !strings.Contains(err.Error(), "morning://channels/") {
			t.Fatalf("bare sender ID error = %q, want both %q and %q", err.Error(), "uid_abc", "morning://channels/")
		}
		if strings.Contains(err.Error(), "(pattern)") {
			t.Fatalf("bare sender ID error was intercepted by schema pattern instead of service validation: %q", err.Error())
		}
	})
}

func TestWBAutomationSaveRejectsSkillIDsAndBotAskListedReadOnly(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		wfStore := workflowdb.New(h)
		if err := wfStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		engine, err := workflow.New(ctx, wfStore, 2, 2, func(error) {})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(engine.Close)

		keys := apikey.New(store)
		accounts, err := admin.New(ctx, store, nil, keys, "", "")
		if err != nil {
			t.Fatal(err)
		}
		taskSvc := taskservice.New(store, accounts, nil, engine, wfStore, nil, 0)
		t.Cleanup(taskSvc.Close)
		botSvc := botservice.New(store, engine, taskSvc, taskservice.ReconcileBotSchedule)
		reg, err := agenttool.NewRegistry(nil)
		if err != nil {
			t.Fatal(err)
		}
		aiSvc := ai.New(store, nil, reg, nil)
		cat := morningtool.NewCatalog(accounts, aiSvc, reg, nil)
		cat.SetBotChecker(store)
		for _, entries := range [][]agenttool.Entry{
			morningtool.BotEntries(accounts, botSvc),
			morningtool.AutomationEntries(accounts, taskSvc, nil),
			cat.Entries(),
		} {
			if err := reg.Register(entries...); err != nil {
				t.Fatal(err)
			}
		}

		adminCtx := morningtool.WithAccess(ctx, morningtool.Access{
			Subject:       auth.LocalAdmin,
			Management:    true,
			ChatSessionID: "chat-wb",
			ExecutionID:   "chat-wb",
		})

		resolvedAsk, err := cat.Resolve(adminCtx, "bot.ask")
		if err != nil {
			t.Fatalf("Resolve bot.ask: %v", err)
		}
		if !resolvedAsk.ReadOnly || !resolvedAsk.ManagementOnly {
			t.Fatalf("bot.ask ReadOnly=%v ManagementOnly=%v, want true/true", resolvedAsk.ReadOnly, resolvedAsk.ManagementOnly)
		}

		nonMgmtCtx := morningtool.WithAccess(ctx, morningtool.Access{
			Subject:    auth.LocalAdmin,
			Management: false,
		})
		if _, err := cat.Call(nonMgmtCtx, "bot.ask", "", jsontext.Value(`{"botID":"bot_00000000000000000000000001","prompt":"hi"}`)); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("non-management catalog.Call bot.ask err = %v, want ErrPermissionDenied", err)
		}

		workerKey, err := keys.Create(ctx, &model.APIKey{Name: "Non-admin worker", Admin: false})
		if err != nil {
			t.Fatalf("create non-admin key: %v", err)
		}
		nonAdminCtx := morningtool.WithAccess(ctx, morningtool.Access{
			Subject:    string(workerKey.ID),
			Management: true,
		})
		if _, err := cat.Call(nonAdminCtx, "bot.ask", "", jsontext.Value(`{"botID":"bot_000000000000000000000001","prompt":"hi"}`)); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("non-admin catalog.Call bot.ask err = %v, want ErrPermissionDenied", err)
		}

		if _, err := cat.Call(adminCtx, "automation.save", "", jsontext.Value(`{"op":"create","name":"Reject skillIDs","trigger":"manual","action":{"kind":"agent","prompt":"Run","skillIDs":["demo"]}}`)); err == nil {
			t.Fatal("automation.save with action.skillIDs succeeded, want decode error")
		}

		out, err := cat.Call(adminCtx, "automation.save", "", jsontext.Value(`{"op":"create","name":"Inline skill","trigger":"manual","action":{"kind":"agent","prompt":"Run /demo"}}`))
		if err != nil {
			t.Fatalf("automation.save with inline skill failed: %v", err)
		}
		if !strings.Contains(out, "/demo") {
			t.Fatalf("automation.save output missing inline skill prompt: %s", out)
		}
	})
}
