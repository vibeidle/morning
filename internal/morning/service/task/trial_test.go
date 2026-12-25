package task

import (
	"context"
	"encoding/json/jsontext"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/agent"
	agentdb "github.com/vibeidle/morning/internal/agent/db"
	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/admin"
	"github.com/vibeidle/morning/internal/morning/service/ai"
	"github.com/vibeidle/morning/internal/morning/service/apikey"
	"github.com/vibeidle/morning/internal/morning/service/execution"
	"github.com/vibeidle/morning/internal/morning/service/outbox"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	runtime "github.com/vibeidle/morning/internal/script"
	workflowmodel "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

type spyScriptRunner struct {
	calls atomic.Int32
}

func (s *spyScriptRunner) Run(context.Context, runtime.Request) (runtime.Result, error) {
	s.calls.Add(1)
	return runtime.Result{Output: jsontext.Value(`{"executed":true}`)}, nil
}

func TestStartBlocksMessageAndEventAndTrialDryRunZeroSideEffects(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		chID := retryChannel(t, store, "trial-ch")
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

		var turn atomic.Int32
		modelFn := historyModelFunc(func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			if turn.Add(1) == 1 {
				sendCall := llm.ToolCall{
					ID:        "tc_trial_send",
					Name:      "call",
					Arguments: jsontext.Value(`{"name":"outbox.send","args":{"channelID":"` + string(chID) + `","sessionID":"room-1","text":"Simulated reply bubble"}}`),
				}
				docCall := llm.ToolCall{
					ID:        "tc_trial_doc",
					Name:      "call",
					Arguments: jsontext.Value(`{"name":"doc.write","args":{"path":"/trial/should-not-exist.md","content":"dry"}}`),
				}
				return llm.Response{
					Status:    "completed",
					ToolCalls: []llm.ToolCall{sendCall, docCall},
					Message: llm.Message{
						Role: llm.RoleAssistant,
						Parts: []llm.Part{
							{Type: llm.PartToolCall, ToolCall: &sendCall},
							{Type: llm.PartToolCall, ToolCall: &docCall},
						},
					},
					Usage: &llm.Usage{Input: 120, Output: 30, Total: 150},
				}, nil
			}
			return llm.Response{
				Status:  "completed",
				Text:    "Trial completed safely.",
				Message: llm.TextMessage(llm.RoleAssistant, "Trial completed safely."),
				Usage:   &llm.Usage{Input: 80, Output: 20, Total: 100},
			}, nil
		})
		fixedModel := llm.ResolvedModel{
			ModelID:   "fixture",
			Protocol:  "openai-responses",
			ForwardID: "fixture",
			Info:      llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, ToolCalling: true},
		}

		service := windowFixture(t, h, store, emptyChannels{}, nil, &recordingPublisher{})
		service.accounts = accounts
		spyScripts := &spyScriptRunner{}
		service.SetScriptRunner(spyScripts)
		service.SetSkills(aiSvc)
		service.SetAgentRuntime(cat, fixedResources{model: fixedModel}, modelFn, agents, nil)
		execSvc := execution.New(store, service.records, service.engine, agents)

		msgRule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:           new("Auto reply agent"),
			Trigger:        new("message"),
			PermissionMode: new(model.ChatPermissionStandard),
			SessionRules:   &[]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"room-1"}}},
			Action:         &model.AutomationAction{Kind: "agent", Prompt: "Reply helpfully", MaxSteps: 4},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := service.Start(ctx, auth.LocalAdmin, msgRule.ID); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("Start on message rule err = %v, want ErrInvalidArgument", err)
		}

		evScriptRule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:         new("Event script"),
			Trigger:      new("event"),
			Events:       &[]string{"slack.database.changed"},
			SessionRules: &[]model.SessionRules{{ChannelID: chID, SessionIDs: []string{}}},
			Action:       &model.AutomationAction{Kind: "script", Code: `export default () => ({ sideEffect: true })`},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := service.Start(ctx, auth.LocalAdmin, evScriptRule.ID); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("Start on event rule err = %v, want ErrInvalidArgument", err)
		}

		scriptTrial, err := service.Trial(ctx, auth.LocalAdmin, evScriptRule.ID, model.TrialInput{
			Event: &model.TrialEventInput{ChannelID: chID, Type: "slack.database.changed"},
		})
		if err != nil {
			t.Fatalf("Trial on script rule err = %v", err)
		}
		if scriptTrial.Executed || spyScripts.calls.Load() != 0 {
			t.Fatalf("script trial must not execute script: executed=%v calls=%d", scriptTrial.Executed, spyScripts.calls.Load())
		}
		if !scriptTrial.Matched || len(scriptTrial.Steps) < 3 {
			t.Fatalf("expected decision chain with >=3 steps and matched=true, got %+v", scriptTrial)
		}

		agentTrial, err := service.Trial(ctx, auth.LocalAdmin, msgRule.ID, model.TrialInput{
			Message: &model.TrialMessageInput{
				ChannelID: chID,
				SessionID: "room-1",
				MessageID: "msg-sample-1",
				SenderID:  "user-1",
				Content:   "Hello bot!",
			},
		})
		if err != nil {
			t.Fatalf("Trial on agent rule err = %v", err)
		}
		if !agentTrial.Matched || !agentTrial.Executed || agentTrial.RunID == "" {
			t.Fatalf("expected agent trial executed with runID, got %+v", agentTrial)
		}
		if len(agentTrial.ProposedReplies) != 1 || agentTrial.ProposedReplies[0].Mode != "draft" || agentTrial.ProposedReplies[0].HoldReason != model.OutboxHoldPolicyDraft {
			t.Fatalf("expected 1 proposed reply downgraded to draft, got %+v", agentTrial.ProposedReplies)
		}
		if len(agentTrial.ProposedActions) != 1 || agentTrial.ProposedActions[0].Tool != "doc.write" {
			t.Fatalf("expected 1 proposed action (doc.write), got %+v", agentTrial.ProposedActions)
		}

		if tasks, total, err := obSvc.ListTasks(ctx, model.OutboxFilter{}); err != nil || total != 0 || len(tasks) != 0 {
			t.Fatalf("trial leaked %d outbox tasks (%v)", total, err)
		}
		var docCount int64
		if err := h.Read().Model(&model.WorkspaceNode{}).Where("name = ?", "should-not-exist.md").Count(&docCount).Error; err != nil || docCount != 0 {
			t.Fatalf("trial leaked workspace doc: count=%d err=%v", docCount, err)
		}
		sessState, err := store.AutomationSessionState(ctx, msgRule.ID, chID, "room-1")
		if err != nil || sessState.LastProcessedAt != nil {
			t.Fatalf("trial mutated session watermark: %+v err=%v", sessState, err)
		}

		defaultRuns, err := execSvc.Runs(ctx, workflowmodel.RunFilter{}, "", "", 50)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range defaultRuns {
			if r.ID == agentTrial.RunID {
				t.Fatalf("trial run %s leaked into default Runs list", r.ID)
			}
		}
		trialRuns, err := execSvc.Runs(ctx, workflowmodel.RunFilter{RunKinds: []string{model.RunKindTrial}}, "", "", 50)
		if err != nil || len(trialRuns) != 1 || trialRuns[0].ID != agentTrial.RunID || trialRuns[0].RunKind != model.RunKindTrial {
			t.Fatalf("explicit trial filter = %+v (err=%v), want [%s]", trialRuns, err, agentTrial.RunID)
		}

		removed, err := service.PruneTrialRuns(ctx, time.Now().UTC().Add(48*time.Hour))
		if err != nil || removed != 1 {
			t.Fatalf("PruneTrialRuns removed=%d err=%v, want 1", removed, err)
		}
	})
}

// TestTrialEventPreservesExplicitSessionIDWithEmptyDataObject verifies M5:
// Trial preserves explicit event.sessionID even when non-empty data "{}" is provided.
func TestTrialEventPreservesExplicitSessionIDWithEmptyDataObject(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		chID := retryChannel(t, store, "trial-m5")
		service := windowFixture(t, h, store, emptyChannels{}, nil, &recordingPublisher{})
		service.SetScriptRunner(&spyScriptRunner{})

		rule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:         new("VIP Event Rule"),
			Trigger:      new("event"),
			Events:       &[]string{"slack.database.changed", "subsession.updated"},
			SessionRules: &[]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"vip"}}},
			Action:       &model.AutomationAction{Kind: "script", Code: `export default () => ({})`},
		})
		if err != nil {
			t.Fatal(err)
		}

		cases := []struct {
			name        string
			evType      string
			sessionID   string
			data        jsontext.Value
			wantMatched bool
		}{
			{"custom_other_session_with_empty_obj", "slack.database.changed", "other", jsontext.Value(`{}`), false},
			{"custom_vip_session_with_empty_obj", "slack.database.changed", "vip", jsontext.Value(`{}`), true},
			{"custom_channel_level_with_empty_obj", "slack.database.changed", "", jsontext.Value(`{}`), true},
			{"subsession_vip_with_empty_obj", "subsession.updated", "vip", jsontext.Value(`{}`), true},
			{"subsession_other_with_empty_obj", "subsession.updated", "other", jsontext.Value(`{}`), false},
			{"subsession_missing_session_with_empty_obj", "subsession.updated", "", jsontext.Value(`{}`), false},
		}
		for _, tc := range cases {
			got, err := service.Trial(ctx, auth.LocalAdmin, rule.ID, model.TrialInput{
				Event: &model.TrialEventInput{
					ChannelID: chID,
					Type:      tc.evType,
					SessionID: tc.sessionID,
					Data:      tc.data,
				},
			})
			if err != nil {
				t.Fatalf("%s: Trial err = %v", tc.name, err)
			}
			if got.Matched != tc.wantMatched {
				t.Fatalf("%s: Matched = %v, want %v (steps=%+v)", tc.name, got.Matched, tc.wantMatched, got.Steps)
			}
		}
	})
}
