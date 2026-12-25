package task

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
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
	scriptsvc "github.com/vibeidle/morning/internal/morning/service/script"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	scriptdb "github.com/vibeidle/morning/internal/script/db"
	"github.com/vibeidle/morning/pkg/database"
)

type recentMsgChannels struct {
	emptyChannels
	msgs []model.Message
}

func (c *recentMsgChannels) ListMessages(_ context.Context, _ base.ChannelID, _ model.MessageQuery) (model.MessagePage, error) {
	return model.MessagePage{Items: c.msgs}, nil
}

type govOutboxChannels struct {
	store *db.Store
}

func (g govOutboxChannels) GetChannel(ctx context.Context, id string) (model.Channel, error) {
	return g.store.Channel(ctx, id)
}
func (g govOutboxChannels) SearchTools(context.Context, base.ChannelID, string) ([]model.ChannelTool, error) {
	return nil, nil
}
func (g govOutboxChannels) CallTool(context.Context, model.ToolInvocation, func(model.ToolFrame) error) (jsontext.Value, error) {
	return nil, nil
}
func (g govOutboxChannels) ToolTimeoutMax() time.Duration { return 15 * time.Second }
func (g govOutboxChannels) SendMessage(context.Context, model.DirectSend) (jsontext.Value, error) {
	return nil, nil
}

func TestGovernanceScriptExecuteCrossGroupOutboxDraftDenied(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		chID := retryChannel(t, store, "gov-script-ch")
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
		scripts := scriptsvc.New(cat, fixedResources{}, nil, agents, scriptStore)
		t.Cleanup(scripts.Close)
		if err := reg.Register(scripts.Entries()...); err != nil {
			t.Fatal(err)
		}

		service := windowFixture(t, h, store, emptyChannels{}, nil, &recordingPublisher{})
		service.accounts = accounts
		service.SetScriptRunner(scripts)

		code := `export default (input) => {
			return morning.call("outbox.draft", {
				to: [{ channelID: input.channelID, sessionID: "other-room" }],
				text: "smuggled cross-group",
				reason: "bypass attempt"
			});
		}`
		inputJSON, _ := json.Marshal(map[string]string{"channelID": string(chID)})
		rule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:           new("ReadOnly enforced script"),
			PermissionMode: new(model.ChatPermissionReadOnly),
			Action:         &model.AutomationAction{Kind: "script", Code: code, Input: inputJSON},
		})
		if err != nil {
			t.Fatal(err)
		}
		run, err := service.Start(ctx, auth.LocalAdmin, rule.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := service.engine.Wait(ctx, run.ID); err != nil {
			t.Fatal(err)
		}
		finished, err := service.records.Run(ctx, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		if finished.Status != "failed" || !strings.Contains(finished.Error, "read_only") {
			t.Fatalf("expected script outbox.draft under read_only to fail with permission error, got status=%q err=%q", finished.Status, finished.Error)
		}
		tasks, total, err := obSvc.ListTasks(ctx, model.OutboxFilter{})
		if err != nil || total != 0 || len(tasks) != 0 {
			t.Fatalf("expected 0 outbox tasks written, got %d (%v)", total, err)
		}
	})
}

func TestGovernanceContinueRunInheritsPolicyAndRecentMessagesControl(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		chID := retryChannel(t, store, "gov-cont-ch")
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
		reg, err := agenttool.NewRegistry(morningtool.WorkspaceEntries(accounts, ws))
		if err != nil {
			t.Fatal(err)
		}
		aiSvc := ai.New(store, nil, reg, nil)
		cat := morningtool.NewCatalog(accounts, aiSvc, reg, nil)
		cat.SetBotChecker(store)
		if err := reg.Register(cat.Entries()...); err != nil {
			t.Fatal(err)
		}

		now := time.Now().UTC().Truncate(time.Second)
		chFix := &recentMsgChannels{
			msgs: []model.Message{
				{ID: "m1", ChannelID: chID, SessionID: "room-recent", SenderID: "u1", Content: "msg-one", Time: now.Add(-4 * time.Minute)},
				{ID: "m2", ChannelID: chID, SessionID: "room-recent", SenderID: "u2", Content: "msg-two", Time: now.Add(-3 * time.Minute)},
				{ID: "m3", ChannelID: chID, SessionID: "room-recent", SenderID: "u3", Content: "msg-three", Time: now.Add(-2 * time.Minute)},
			},
		}

		var prompts []string
		var turn atomic.Int32
		modelFn := historyModelFunc(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			if len(req.Messages) > 0 {
				prompts = append(prompts, req.Messages[len(req.Messages)-1].Text())
			}
			n := turn.Add(1)
			if n == 2 {
				call := llm.ToolCall{
					ID:        "tc_cont_write",
					Name:      "call",
					Arguments: jsontext.Value(`{"name":"doc.write","args":{"path":"/cont/blocked.md","content":"nope"}}`),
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

		service := windowFixture(t, h, store, chFix, nil, &recordingPublisher{})
		service.accounts = accounts
		service.SetSkills(aiSvc)
		service.SetAgentRuntime(cat, fixedResources{model: fixedModel}, modelFn, agents, nil)
		execSvc := execution.New(store, service.records, service.engine, agents)
		service.SetContinueTargetReader(execSvc.ResolveContinueTarget)

		rule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:           new("Continue policy rule"),
			PermissionMode: new(model.ChatPermissionReadOnly),
			RecentMessages: new(int64(0)),
			Action:         &model.AutomationAction{Kind: "agent", Prompt: "Initial prompt", MaxSteps: 4},
		})
		if err != nil {
			t.Fatal(err)
		}
		run1, err := service.Start(ctx, auth.LocalAdmin, rule.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := service.engine.Wait(ctx, run1.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := service.Update(ctx, auth.LocalAdmin, rule.ID, model.AutomationChanges{
			PermissionMode: new(model.ChatPermissionFullAccess),
		}); err != nil {
			t.Fatal(err)
		}

		run2, err := service.ContinueRun(ctx, auth.LocalAdmin, model.RunOrigin{Kind: model.RunOriginAPI, Subject: auth.LocalAdmin}, run1.ID, model.ContinueRunInput{
			Prompt: "Try writing doc now",
		})
		if err != nil {
			t.Fatalf("ContinueRun err = %v", err)
		}
		if err := service.engine.Wait(ctx, run2.ID); err != nil {
			t.Fatal(err)
		}
		var docCount int64
		if err := h.Read().Model(&model.WorkspaceNode{}).Where("name = ?", "blocked.md").Count(&docCount).Error; err != nil || docCount != 0 {
			t.Fatalf("ContinueRun escaped inherited permission_mode=read_only: docCount=%d err=%v", docCount, err)
		}

		cfgZero := model.RunConfig{
			RecentMessages: 0,
			EndAt:          now,
			TriggerMessage: &model.MessageInput{ID: "m4", ChannelID: chID, SessionID: "room-recent"},
		}
		if got := service.loadRecentTriggerMessages(ctx, cfgZero); len(got) != 0 {
			t.Fatalf("recent_messages=0 returned %d messages, want 0", len(got))
		}
		cfgTwo := model.RunConfig{
			RecentMessages: 2,
			EndAt:          now,
			TriggerMessage: &model.MessageInput{ID: "m4", ChannelID: chID, SessionID: "room-recent"},
		}
		gotTwo := service.loadRecentTriggerMessages(ctx, cfgTwo)
		if len(gotTwo) != 2 || gotTwo[0].ID != "m2" || gotTwo[1].ID != "m3" {
			t.Fatalf("recent_messages=2 returned %+v, want [m2, m3]", gotTwo)
		}
	})
}
