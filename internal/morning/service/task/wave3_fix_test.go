package task

import (
	"context"
	"strings"
	"sync"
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
	"github.com/vibeidle/morning/internal/morning/service/outbox"
	scriptservice "github.com/vibeidle/morning/internal/morning/service/script"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	scriptdb "github.com/vibeidle/morning/internal/script/db"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

type recordingModelSelector struct {
	mu           sync.Mutex
	requestedIDs []string
	base         llm.ResolvedModel
}

func (r *recordingModelSelector) SelectModel(_ context.Context, id string, _ llm.Requirements) (llm.ResolvedModel, error) {
	r.mu.Lock()
	r.requestedIDs = append(r.requestedIDs, id)
	r.mu.Unlock()
	out := r.base
	if strings.TrimSpace(id) != "" {
		out.ModelID = strings.TrimSpace(id)
	}
	return out, nil
}

func (r *recordingModelSelector) lastID() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.requestedIDs) == 0 {
		return ""
	}
	return r.requestedIDs[len(r.requestedIDs)-1]
}

// TestAgentAutomationInheritsBotModelAndSoul verifies M16:
// bound agent automations (both normal Start and Trial) inherit Bot's default model when action.model is empty,
// respect explicit rule action.model override, and inject the Bot's SOUL document into system instructions.
func TestAgentAutomationInheritsBotModelAndSoul(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		chID := retryChannel(t, store, "bot-inherit-ch")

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
		reg, err := agenttool.NewRegistry(morningtool.WorkspaceEntries(accounts, ws))
		if err != nil {
			t.Fatal(err)
		}
		if err := reg.Register(morningtool.OutboxEntries(accounts, obSvc, govOutboxChannels{store: store})...); err != nil {
			t.Fatal(err)
		}
		aiSvc := ai.New(store, nil, reg, nil)
		cat := morningtool.NewCatalog(accounts, aiSvc, reg, nil)
		cat.SetOutboxReader(obSvc)
		cat.SetBotChecker(store)
		if err := reg.Register(cat.Entries()...); err != nil {
			t.Fatal(err)
		}

		bot := model.Bot{
			ID:          base.NewBotID(),
			Slug:        "duty-bot-m16",
			Name:        "Duty Bot M16",
			Description: "Handles incident triage",
			Model:       "bot-preferred-model",
			SoulPath:    "/bots/duty-bot-m16/SOUL",
			Enabled:     true,
		}
		if err := store.CreateBot(ctx, &bot); err != nil {
			t.Fatal(err)
		}
		const soulMarker = "UNIQUE-WAVE3-SOUL-DIRECTIVE-991"
		if err := store.WorkspaceWrite(ctx, func(w *db.WorkspaceTx) error {
			if err := w.EnsureParentDirectories(bot.SoulPath); err != nil {
				return err
			}
			_, err := w.CreateNode(bot.SoulPath, "document", "## Persona\nAlways include "+soulMarker+" in triage criteria.")
			return err
		}); err != nil {
			t.Fatal(err)
		}

		var reqMu sync.Mutex
		var capturedInstructions []string
		modelFn := historyModelFunc(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			reqMu.Lock()
			capturedInstructions = append(capturedInstructions, req.Instructions)
			reqMu.Unlock()
			return llm.Response{
				Status:  "completed",
				Text:    "ok",
				Message: llm.TextMessage(llm.RoleAssistant, "ok"),
				Usage:   &llm.Usage{Input: 20, Output: 10, Total: 30},
			}, nil
		})
		selector := &recordingModelSelector{
			base: llm.ResolvedModel{
				ModelID:   "instance-default",
				Protocol:  "openai-responses",
				ForwardID: "fixture",
				Info:      llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, ToolCalling: true},
			},
		}

		service := windowFixture(t, h, store, emptyChannels{}, nil, &recordingPublisher{})
		service.accounts = accounts
		scripts := scriptservice.New(cat, selector, modelFn, agents, scriptStore)
		t.Cleanup(scripts.Close)
		if err := reg.Register(scripts.Entries()...); err != nil {
			t.Fatal(err)
		}
		service.SetSkills(aiSvc)
		service.SetAgentRuntime(cat, selector, modelFn, agents, nil)

		msgRule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:         new("M16 Trial Inherit"),
			BotID:        &bot.ID,
			Trigger:      new("message"),
			SessionRules: &[]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"room-1"}}},
			Action:       &model.AutomationAction{Kind: "agent", Prompt: "Check status"},
		})
		if err != nil {
			t.Fatal(err)
		}
		trialResp, err := service.Trial(ctx, auth.LocalAdmin, msgRule.ID, model.TrialInput{
			Message: &model.TrialMessageInput{
				ChannelID: chID,
				SessionID: "room-1",
				Content:   "hello",
			},
		})
		if err != nil {
			t.Fatalf("Trial err = %v", err)
		}
		if !trialResp.Executed {
			t.Fatalf("expected trial executed, got %+v", trialResp)
		}
		if got := selector.lastID(); got != "bot-preferred-model" {
			t.Fatalf("Trial model selection = %q, want %q", got, "bot-preferred-model")
		}
		reqMu.Lock()
		firstInst := ""
		if len(capturedInstructions) > 0 {
			firstInst = capturedInstructions[len(capturedInstructions)-1]
		}
		reqMu.Unlock()
		if !strings.Contains(firstInst, soulMarker) || !strings.Contains(firstInst, bot.Name) {
			t.Fatalf("Trial instructions missing Bot SOUL/context: %q", firstInst)
		}

		manualRule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:    new("M16 Manual Override"),
			BotID:   &bot.ID,
			Trigger: new("manual"),
			Action:  &model.AutomationAction{Kind: "agent", Prompt: "Run report", Model: "rule-override-model"},
		})
		if err != nil {
			t.Fatal(err)
		}
		run, err := service.Start(ctx, auth.LocalAdmin, manualRule.ID)
		if err != nil {
			t.Fatalf("Start err = %v", err)
		}
		waitRunTerminal(t, ctx, service, run.ID)
		if got := selector.lastID(); got != "rule-override-model" {
			t.Fatalf("Manual Start model selection = %q, want %q", got, "rule-override-model")
		}
		reqMu.Lock()
		secondInst := ""
		if len(capturedInstructions) > 1 {
			secondInst = capturedInstructions[len(capturedInstructions)-1]
		}
		reqMu.Unlock()
		if !strings.Contains(secondInst, soulMarker) {
			t.Fatalf("Manual Start instructions missing Bot SOUL: %q", secondInst)
		}

		legacyBot := model.Bot{
			ID:          base.NewBotID(),
			Slug:        "legacy-duty",
			Name:        "Legacy Duty Bot",
			Description: "Legacy suffixless fallback test",
			SoulPath:    "/bots/legacy-duty/SOUL.md",
			Enabled:     true,
		}
		if err := store.CreateBot(ctx, &legacyBot); err != nil {
			t.Fatal(err)
		}
		const legacySoulMarker = "LEGACY-DOTMD-FALLBACK-SOUL-772"
		if err := store.WorkspaceWrite(ctx, func(w *db.WorkspaceTx) error {
			if err := w.EnsureParentDirectories("/bots/legacy-duty/SOUL"); err != nil {
				return err
			}
			_, err := w.CreateNode("/bots/legacy-duty/SOUL", "document", "## Legacy\nInclude "+legacySoulMarker+".")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		legacyRule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:    new("Legacy SOUL Fallback"),
			BotID:   &legacyBot.ID,
			Trigger: new("manual"),
			Action:  &model.AutomationAction{Kind: "agent", Prompt: "Check legacy soul"},
		})
		if err != nil {
			t.Fatal(err)
		}
		legacyRun, err := service.Start(ctx, auth.LocalAdmin, legacyRule.ID)
		if err != nil {
			t.Fatalf("Start legacy rule err = %v", err)
		}
		waitRunTerminal(t, ctx, service, legacyRun.ID)
		reqMu.Lock()
		legacyInst := capturedInstructions[len(capturedInstructions)-1]
		reqMu.Unlock()
		if !strings.Contains(legacyInst, legacySoulMarker) {
			t.Fatalf("Legacy Bot Start instructions missing fallback SOUL: %q", legacyInst)
		}
	})
}

// TestOnceConsumedAtDistinguishesCompletedVsManuallyDisabled verifies M14:
// manually pausing a future once rule leaves OnceConsumedAt nil, while scheduled consumption records OnceConsumedAt,
// and re-enabling with a new future time clears OnceConsumedAt.
func TestOnceConsumedAtDistinguishesCompletedVsManuallyDisabled(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		service := windowFixture(t, h, store, emptyChannels{}, nil, &recordingPublisher{})
		futureAt := time.Now().UTC().Add(48 * time.Hour).Truncate(time.Second)

		pausedRule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:    new("Paused Once M14"),
			Trigger: new("once"),
			At:      &futureAt,
			Enabled: new(true),
			Action:  &model.AutomationAction{Kind: "script", Code: `export default () => ({ ok: true })`},
		})
		if err != nil {
			t.Fatal(err)
		}
		pausedRule, err = service.Update(ctx, auth.LocalAdmin, pausedRule.ID, model.AutomationChanges{Enabled: new(false)})
		if err != nil {
			t.Fatal(err)
		}
		if pausedRule.Enabled || pausedRule.OnceConsumedAt != nil || !pausedRule.NextRunAt.IsZero() {
			t.Fatalf("manually paused once rule = enabled:%v onceConsumedAt:%v nextRunAt:%v, want false/nil/zero", pausedRule.Enabled, pausedRule.OnceConsumedAt, pausedRule.NextRunAt)
		}

		dueRule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:    new("Consumed Once M14"),
			Trigger: new("once"),
			At:      &futureAt,
			Enabled: new(true),
			Action:  &model.AutomationAction{Kind: "script", Code: `export default () => ({ ok: true })`},
		})
		if err != nil {
			t.Fatal(err)
		}
		cutoff := futureAt.Add(time.Minute)
		cfgJSON, _ := sqltype.EncodeJSON(map[string]any{"name": dueRule.Name})
		_, err = store.AdmitImmediate(ctx, model.RunAssignment{
			ID:           base.NewRunID(),
			AutomationID: dueRule.ID,
			Lane:         string(dueRule.ID),
			Subject:      auth.LocalAdmin,
			OriginKind:   model.RunOriginSchedule,
			Config:       cfgJSON,
		}, nil, func(_ context.Context, tx *db.ImmediateTx) error {
			return tx.ConsumeOnceSchedule(dueRule.ID, cutoff)
		})
		if err != nil {
			t.Fatalf("AdmitImmediate ConsumeOnceSchedule err = %v", err)
		}
		consumed, err := service.Get(ctx, auth.LocalAdmin, dueRule.ID)
		if err != nil {
			t.Fatal(err)
		}
		if consumed.Enabled || consumed.OnceConsumedAt == nil {
			t.Fatalf("consumed once rule = enabled:%v onceConsumedAt:%v, want false/non-nil", consumed.Enabled, consumed.OnceConsumedAt)
		}

		laterAt := futureAt.Add(24 * time.Hour)
		rescheduled, err := service.Update(ctx, auth.LocalAdmin, dueRule.ID, model.AutomationChanges{
			At:      &laterAt,
			Enabled: new(true),
		})
		if err != nil {
			t.Fatal(err)
		}
		if !rescheduled.Enabled || rescheduled.OnceConsumedAt != nil {
			t.Fatalf("rescheduled once rule = enabled:%v onceConsumedAt:%v, want true/nil", rescheduled.Enabled, rescheduled.OnceConsumedAt)
		}

		dueRule2, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:    new("Consumed Once R2"),
			Trigger: new("once"),
			At:      &futureAt,
			Enabled: new(true),
			Action:  &model.AutomationAction{Kind: "script", Code: `export default () => ({ ok: true })`},
		})
		if err != nil {
			t.Fatal(err)
		}
		cfgJSON2, _ := sqltype.EncodeJSON(map[string]any{"name": dueRule2.Name})
		_, err = store.AdmitImmediate(ctx, model.RunAssignment{
			ID:           base.NewRunID(),
			AutomationID: dueRule2.ID,
			Lane:         string(dueRule2.ID),
			Subject:      auth.LocalAdmin,
			OriginKind:   model.RunOriginSchedule,
			Config:       cfgJSON2,
		}, nil, func(_ context.Context, tx *db.ImmediateTx) error {
			return tx.ConsumeOnceSchedule(dueRule2.ID, cutoff)
		})
		if err != nil {
			t.Fatalf("AdmitImmediate ConsumeOnceSchedule R2 err = %v", err)
		}

		renamedOnly, err := service.Update(ctx, auth.LocalAdmin, dueRule2.ID, model.AutomationChanges{
			Name: new("Consumed Once R2 Renamed"),
		})
		if err != nil {
			t.Fatalf("Update rename-only err = %v", err)
		}
		if renamedOnly.OnceConsumedAt == nil {
			t.Fatalf("rename-only on consumed once cleared OnceConsumedAt, want preserved")
		}

		disabledNextDay := futureAt.Add(24 * time.Hour)
		rescheduledDisabled, err := service.Update(ctx, auth.LocalAdmin, dueRule2.ID, model.AutomationChanges{
			At:      &disabledNextDay,
			Enabled: new(false),
		})
		if err != nil {
			t.Fatalf("Update disabled reschedule err = %v", err)
		}
		if rescheduledDisabled.Enabled || !rescheduledDisabled.At.Equal(disabledNextDay) {
			t.Fatalf("disabled rescheduled once = enabled:%v at:%v, want false / %v", rescheduledDisabled.Enabled, rescheduledDisabled.At, disabledNextDay)
		}
		if rescheduledDisabled.OnceConsumedAt != nil {
			t.Fatalf("disabled rescheduled once kept stale OnceConsumedAt = %v, want nil", rescheduledDisabled.OnceConsumedAt)
		}
	})
}
