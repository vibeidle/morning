package task

import (
	"context"
	"encoding/json/jsontext"
	"sync"
	"testing"
	"time"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	botservice "github.com/vibeidle/morning/internal/morning/service/bot"
	workflowdb "github.com/vibeidle/morning/internal/workflow/db"
	"github.com/vibeidle/morning/pkg/database"
)

// TestWaveB1ReviewM5DetachBotIgnoresRemovedHistoricalRules verifies that:
// removing a rule on plugin update leaves its historical row suspended=true with the same bot_id;
// DetachBot and GetPluginDetail must include only rules present in the current manifest.
func TestWaveB1ReviewM5DetachBotIgnoresRemovedHistoricalRules(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := newPhase3CFixture(t, h, store, nil)
		b := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "m5-hist-rules",
				Version:     "1.0.0",
				Description: "M5 historical rules test",
				Permissions: []string{model.PluginPermLLM},
				Automation: &model.PluginAutomationBundle{
					Bots: []model.PluginBot{{Key: "analyst", Name: "Analyst", Soul: "soul.md"}},
					Rules: []model.PluginAutomationRule{
						{
							Key:            "daily",
							Name:           "Daily",
							Bot:            "analyst",
							Trigger:        "cron",
							Cron:           "0 9 * * *",
							PermissionMode: model.ChatPermissionStandard,
							Action:         model.PluginAutomationAction{Kind: "agent", Prompt: "Daily summary"},
						},
						{
							Key:            "obsolete",
							Name:           "Obsolete",
							Bot:            "analyst",
							Trigger:        "cron",
							Cron:           "0 18 * * *",
							PermissionMode: model.ChatPermissionStandard,
							Action:         model.PluginAutomationAction{Kind: "agent", Prompt: "Old summary"},
						},
					},
				},
			},
			Files: map[string][]byte{"soul.md": []byte("# Analyst")},
		}
		if _, err := f.plugins.Install(f.ctx, b, ""); err != nil {
			t.Fatalf("Install v1: %v", err)
		}

		b.Manifest.Version = "2.0.0"
		b.Manifest.Automation.Rules = b.Manifest.Automation.Rules[:1]
		if _, err := f.plugins.Install(f.ctx, b, ""); err != nil {
			t.Fatalf("Install v2 removing obsolete rule: %v", err)
		}

		detail, err := f.plugins.GetPluginDetail(f.ctx, "m5-hist-rules")
		if err != nil || len(detail.AutomationGroups) != 1 {
			t.Fatalf("GetPluginDetail = %+v err=%v", detail, err)
		}
		grp := detail.AutomationGroups[0]
		if grp.TotalRuleCount != 1 || len(grp.Rules) != 2 {
			t.Fatalf("detail automationGroups must count only current rules while keeping suspended history visible: %+v", grp)
		}
		var sawDaily, sawObsolete bool
		for _, r := range grp.Rules {
			switch r.Key {
			case "daily":
				if !r.InCurrentManifest || r.Suspended {
					t.Fatalf("daily rule must be current and active: %+v", r)
				}
				sawDaily = true
			case "obsolete":
				if r.InCurrentManifest || !r.Suspended {
					t.Fatalf("obsolete rule must be historical and suspended: %+v", r)
				}
				sawObsolete = true
			}
		}
		if !sawDaily || !sawObsolete {
			t.Fatalf("expected both daily and obsolete rules in detail, got %+v", grp.Rules)
		}

		botID := grp.Bot.ID
		detached, err := f.tasks.DetachBot(f.admin, auth.LocalAdmin, botID)
		if err != nil {
			t.Fatalf("DetachBot with removed historical rule must succeed: %v", err)
		}
		if len(detached.Automations) != 1 || detached.Automations[0].Name != "Daily" {
			t.Fatalf("expected only current rule 'Daily' detached, got %+v", detached.Automations)
		}
		origAfter, err := store.Bot(f.admin, botID)
		if err != nil || origAfter.Enabled {
			t.Fatalf("original bot must be disabled after detach: %+v err=%v", origAfter, err)
		}
	})
}

// TestWaveFReviewM17DetachBotIgnoresHistoricalScriptRule verifies that a removed historical
// script rule stays visible as suspended without polluting HasScriptRules or blocking DetachBot.
func TestWaveFReviewM17DetachBotIgnoresHistoricalScriptRule(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := newPhase3CFixture(t, h, store, nil)
		b := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "m17-hist-script",
				Version:     "1.0.0",
				Description: "M17 historical script rule test",
				Permissions: []string{model.PluginPermLLM},
				Automation: &model.PluginAutomationBundle{
					Bots: []model.PluginBot{{Key: "analyst", Name: "Analyst", Soul: "soul.md"}},
					Rules: []model.PluginAutomationRule{
						{
							Key:            "daily",
							Name:           "Daily",
							Bot:            "analyst",
							Trigger:        "cron",
							Cron:           "0 9 * * *",
							PermissionMode: model.ChatPermissionStandard,
							Action:         model.PluginAutomationAction{Kind: "agent", Prompt: "Daily summary"},
						},
						{
							Key:            "legacy_script",
							Name:           "Legacy Script",
							Bot:            "analyst",
							Trigger:        "manual",
							PermissionMode: model.ChatPermissionStandard,
							Action:         model.PluginAutomationAction{Kind: "script", Script: "scripts/legacy.js"},
						},
					},
				},
			},
			Files: map[string][]byte{
				"soul.md":           []byte("# Analyst"),
				"scripts/legacy.js": []byte(`export default () => ({ ok: true })`),
			},
		}
		if _, err := f.plugins.Install(f.ctx, b, ""); err != nil {
			t.Fatalf("Install v1: %v", err)
		}

		b.Manifest.Version = "2.0.0"
		b.Manifest.Automation.Rules = b.Manifest.Automation.Rules[:1]
		delete(b.Files, "scripts/legacy.js")
		if _, err := f.plugins.Install(f.ctx, b, ""); err != nil {
			t.Fatalf("Install v2 removing script rule: %v", err)
		}

		detail, err := f.plugins.GetPluginDetail(f.ctx, "m17-hist-script")
		if err != nil || len(detail.AutomationGroups) != 1 {
			t.Fatalf("GetPluginDetail = %+v err=%v", detail, err)
		}
		grp := detail.AutomationGroups[0]
		if grp.HasScriptRules {
			t.Fatalf("historical suspended script rule must not set HasScriptRules: %+v", grp)
		}
		if grp.TotalRuleCount != 1 || grp.EnabledRuleCount != 1 {
			t.Fatalf("expected TotalRuleCount=1 EnabledRuleCount=1, got %+v", grp)
		}
		if len(grp.Rules) != 2 {
			t.Fatalf("expected 2 rules (1 current + 1 suspended historical), got %+v", grp.Rules)
		}

		detached, err := f.tasks.DetachBot(f.admin, auth.LocalAdmin, grp.Bot.ID)
		if err != nil {
			t.Fatalf("DetachBot must succeed when only removed historical rule is script: %v", err)
		}
		if len(detached.Automations) != 1 || detached.Automations[0].Name != "Daily" {
			t.Fatalf("expected only current rule 'Daily' detached, got %+v", detached.Automations)
		}
	})
}

// TestWaveB1ReviewM11DetachBotCancelsInFlightRun verifies that:
// wiring SetBotStopCascade and starting a blocking Run under a plugin Bot's rule,
// DetachBot must cancel the in-flight Run so its status transitions to canceled.
func TestWaveB1ReviewM11DetachBotCancelsInFlightRun(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		entered := make(chan struct{})
		canceled := make(chan struct{})
		release := make(chan struct{})
		var closeOnce sync.Once
		releaseAll := func() { closeOnce.Do(func() { close(release) }) }
		defer releaseAll()

		pauseTool := agenttool.Entry{
			Definition: agenttool.ToolDefinition{
				ID:             "text.m11_pause",
				Name:           "Pause for M11 detach",
				Description:    "Blocks until context cancellation",
				ReadOnly:       true,
				TimeoutSeconds: 30,
				InputSchema:    jsontext.Value(`{"type":"object"}`),
			},
			Execute: func(ctx context.Context, _ agenttool.ResolvedTool, _ jsontext.Value) (string, error) {
				close(entered)
				<-ctx.Done()
				close(canceled)
				<-release
				return `{}`, context.Cause(ctx)
			},
		}

		f := newPhase3CFixture(t, h, store, nil, pauseTool)
		bots := botservice.New(store, f.tasks.engine, f.tasks, ReconcileBotSchedule)
		bots.SetWorkspace(f.ws)
		f.tasks.SetBotStopCascade(bots.FinishDisableCascade)
		f.plugins.SetBotStopCascade(bots.FinishDisableCascades)

		b := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "m11-cancel-run",
				Version:     "1.0.0",
				Description: "M11 in-flight run cancel test",
				Tools: map[string]model.PluginTool{
					"wait": {
						Description: "Calls blocking tool",
						Script:      "wait.js",
						ReadOnly:    true,
						InputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
				Automation: &model.PluginAutomationBundle{
					Bots: []model.PluginBot{{Key: "worker", Name: "Worker Bot", Soul: "soul.md"}},
					Rules: []model.PluginAutomationRule{{
						Key:            "manual_wait",
						Name:           "Manual Wait",
						Bot:            "worker",
						Trigger:        "manual",
						PermissionMode: model.ChatPermissionStandard,
						Action:         model.PluginAutomationAction{Kind: "tool", Tool: "wait", Input: jsontext.Value(`{}`)},
					}},
				},
			},
			Files: map[string][]byte{
				"soul.md": []byte("# Worker"),
				"wait.js": []byte(`export default () => morning.call("text.m11_pause", {})`),
			},
		}
		if _, err := f.plugins.Install(f.ctx, b, ""); err != nil {
			t.Fatalf("Install m11-cancel-run: %v", err)
		}

		allBots, err := store.Bots(f.admin, nil)
		if err != nil || len(allBots) != 1 {
			t.Fatalf("expected 1 plugin bot, got %+v err=%v", allBots, err)
		}
		botID := allBots[0].ID
		autos, err := store.Automations(f.admin, model.Page{Limit: 100})
		if err != nil || len(autos) != 1 {
			t.Fatalf("expected 1 plugin rule, got %+v err=%v", autos, err)
		}

		run, err := f.tasks.Start(f.admin, auth.LocalAdmin, autos[0].ID)
		if err != nil {
			t.Fatalf("Start run: %v", err)
		}
		select {
		case <-entered:
		case <-time.After(10 * time.Second):
			t.Fatal("in-flight run did not enter blocking tool")
		}

		detached, err := f.tasks.DetachBot(f.admin, auth.LocalAdmin, botID)
		if err != nil {
			t.Fatalf("DetachBot: %v", err)
		}
		if detached.Bot.ID == "" || len(detached.Automations) != 1 {
			t.Fatalf("unexpected detach result: %+v", detached)
		}

		select {
		case <-canceled:
		case <-time.After(5 * time.Second):
			t.Fatal("DetachBot post-commit stop cascade did not cancel in-flight Run")
		}
		releaseAll()

		wfStore := workflowdb.New(h)
		if err := f.tasks.engine.Wait(f.admin, run.ID); err != nil {
			t.Fatalf("Wait canceled run: %v", err)
		}
		cur, err := wfStore.Run(f.admin, run.ID)
		if err != nil {
			t.Fatalf("wfStore.Run: %v", err)
		}
		if cur.Status != "canceled" {
			t.Fatalf("expected in-flight Run status=canceled after DetachBot, got %q", cur.Status)
		}
	})
}
