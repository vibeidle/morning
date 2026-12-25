package task

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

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
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
)

func TestAgentAutomationResolvesBuiltinAndSkipsDisabledSkills(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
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
		service := windowFixture(t, h, store, emptyChannels{}, nil, &recordingPublisher{})
		service.accounts = accounts
		ws := workspace.New(store, nil)
		if err := ws.Initialize(ctx); err != nil {
			t.Fatal(err)
		}
		registry, err := agenttool.NewRegistry(morningtool.WorkspaceEntries(accounts, ws))
		if err != nil {
			t.Fatal(err)
		}
		aiSvc := ai.New(store, nil, registry, nil)
		aiSvc.RegisterBuiltinSkill(model.Skill{
			ID:      base.SkillID("builtin-guide"),
			Name:    "Builtin Guide",
			Content: "BUILTIN_MARKER_BODY",
		})
		if err := aiSvc.CreateSkill(ctx, &model.Skill{
			ID:       base.SkillID("disabled-guide"),
			Name:     "Disabled Guide",
			Content:  "DISABLED_MARKER_BODY",
			Disabled: true,
		}); err != nil {
			t.Fatal(err)
		}
		catalog := morningtool.NewCatalog(accounts, aiSvc, registry, nil)
		if err := registry.Register(catalog.Entries()...); err != nil {
			t.Fatal(err)
		}

		var capturedInstructions string
		var modelCalls atomic.Int32
		modelFn := historyModelFunc(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			modelCalls.Add(1)
			capturedInstructions = req.Instructions
			return llm.Response{
				Status:  "completed",
				Text:    "Done.",
				Message: llm.TextMessage(llm.RoleAssistant, "Done."),
				Usage:   &llm.Usage{Input: 10, Output: 5, Total: 15},
			}, nil
		})

		service.SetSkills(aiSvc)
		service.SetAgentRuntime(
			catalog,
			fixedResources{model: llm.ResolvedModel{ModelID: "fixture", Protocol: "openai-responses", ForwardID: "fixture", Info: llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, ToolCalling: true}}},
			modelFn,
			agents,
			nil,
		)

		rule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name: new("Builtin skill agent"),
			Action: &model.AutomationAction{
				Kind:     "agent",
				Prompt:   "Run check with /builtin-guide and /disabled-guide.",
				MaxSteps: 4,
			},
		})
		if err != nil {
			t.Fatalf("create agent automation with builtin skill: %v", err)
		}
		run, err := service.Start(ctx, auth.LocalAdmin, rule.ID)
		if err != nil {
			t.Fatalf("start agent automation: %v", err)
		}
		if err := service.engine.Wait(ctx, run.ID); err != nil {
			t.Fatal(err)
		}
		finished, err := service.records.Run(ctx, run.ID)
		if err != nil || finished.Status != "succeeded" {
			t.Fatalf("agent run finished=%+v err=%v", finished, err)
		}
		if !strings.Contains(capturedInstructions, "BUILTIN_MARKER_BODY") {
			t.Fatalf("expected builtin skill content in instructions, got %s", capturedInstructions)
		}
		if strings.Contains(capturedInstructions, "DISABLED_MARKER_BODY") {
			t.Fatalf("disabled skill content must be skipped, got %s", capturedInstructions)
		}
		if gotCalls := modelCalls.Load(); gotCalls != 1 {
			t.Fatalf("expected 1 model call for valid+disabled skills run, got %d", gotCalls)
		}

		t.Run("deleted_skill_is_skipped", func(t *testing.T) {
			if err := aiSvc.CreateSkill(ctx, &model.Skill{
				ID:      base.SkillID("ephemeral-guide"),
				Name:    "Ephemeral Guide",
				Content: "EPHEMERAL_MARKER_BODY",
			}); err != nil {
				t.Fatalf("create ephemeral skill: %v", err)
			}
			deletedRule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
				Name: new("Deleted skill agent"),
				Action: &model.AutomationAction{
					Kind:     "agent",
					Prompt:   "Run check with /builtin-guide and /ephemeral-guide.",
					MaxSteps: 4,
				},
			})
			if err != nil {
				t.Fatalf("create agent automation with ephemeral skill: %v", err)
			}
			if err := aiSvc.DeleteSkill(ctx, base.SkillID("ephemeral-guide")); err != nil {
				t.Fatalf("delete ephemeral skill: %v", err)
			}

			modelCalls.Store(0)
			capturedInstructions = ""
			deletedRun, err := service.Start(ctx, auth.LocalAdmin, deletedRule.ID)
			if err != nil {
				t.Fatalf("start agent automation with deleted skill: %v", err)
			}
			if err := service.engine.Wait(ctx, deletedRun.ID); err != nil {
				t.Fatal(err)
			}
			finishedRun, err := service.records.Run(ctx, deletedRun.ID)
			if err != nil {
				t.Fatalf("read finished run: %v", err)
			}
			if finishedRun.Status != "succeeded" {
				t.Fatalf("expected agent run with deleted inline skill to succeed by skipping it, got %+v", finishedRun)
			}
			if !strings.Contains(capturedInstructions, "BUILTIN_MARKER_BODY") {
				t.Fatalf("expected remaining builtin skill in instructions, got %q", capturedInstructions)
			}
			if strings.Contains(capturedInstructions, "EPHEMERAL_MARKER_BODY") {
				t.Fatalf("deleted skill body must not appear in instructions, got %q", capturedInstructions)
			}
			if gotCalls := modelCalls.Load(); gotCalls != 1 {
				t.Fatalf("expected 1 model call when deleted skill is skipped, got %d", gotCalls)
			}
		})

		t.Run("external_skill_inline_execution_and_uninstall", func(t *testing.T) {
			chID := base.NewChannelID()
			chTriage := base.SkillID("channel." + string(chID) + ".triage")
			pluginSkills := []model.Skill{
				{ID: "acme.triage", Name: "Acme Triage", Content: "ACME_TRIAGE_BODY", Source: model.SkillSourcePlugin, Origin: "acme", OriginID: "acme", ReadOnly: true},
				{ID: "acme.unique-rule", Name: "Unique Rule", Content: "UNIQUE_RULE_BODY", Source: model.SkillSourcePlugin, Origin: "acme", OriginID: "acme", ReadOnly: true},
			}
			channelSkills := []model.Skill{
				{ID: chTriage, Name: "Discord Triage", Content: "DISCORD_TRIAGE_BODY", Source: model.SkillSourceChannel, Origin: "Discord", OriginID: string(chID), ReadOnly: true},
			}
			aiSvc.SetExternalSkills(
				func(context.Context) ([]model.Skill, error) { return slices.Clone(pluginSkills), nil },
				func(context.Context) ([]model.Skill, error) { return slices.Clone(channelSkills), nil },
			)

			pluginRule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
				Name: new("Plugin inline skill"),
				Action: &model.AutomationAction{
					Kind:   "agent",
					Prompt: "Run /acme.triage.",
				},
			})
			if err != nil {
				t.Fatalf("create automation with inline external skill: %v", err)
			}

			modelCalls.Store(0)
			capturedInstructions = ""
			extRun, err := service.Start(ctx, auth.LocalAdmin, pluginRule.ID)
			if err != nil {
				t.Fatalf("start external skill automation: %v", err)
			}
			if err := service.engine.Wait(ctx, extRun.ID); err != nil {
				t.Fatal(err)
			}
			waitRunCallbacks(t, service.engine, extRun.ID)
			if !strings.Contains(capturedInstructions, "ACME_TRIAGE_BODY") {
				t.Fatalf("expected external skill content in instructions, got %q", capturedInstructions)
			}

			pluginSkills = nil
			modelCalls.Store(0)
			capturedInstructions = ""
			missingRun, err := service.Start(ctx, auth.LocalAdmin, pluginRule.ID)
			if err != nil {
				t.Fatalf("start missing external skill automation: %v", err)
			}
			if err := service.engine.Wait(ctx, missingRun.ID); err != nil {
				t.Fatal(err)
			}
			finishedMissing, err := service.records.Run(ctx, missingRun.ID)
			if err != nil || finishedMissing.Status != "succeeded" {
				t.Fatalf("uninstalled external skill run = %+v, err=%v, want succeeded", finishedMissing, err)
			}
			if modelCalls.Load() != 1 {
				t.Fatalf("expected 1 model call after external skill is uninstalled, got %d", modelCalls.Load())
			}
			if strings.Contains(capturedInstructions, "ACME_TRIAGE_BODY") {
				t.Fatalf("uninstalled external skill body must not appear in instructions, got %q", capturedInstructions)
			}
		})
	})
}
