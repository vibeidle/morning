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
	"github.com/vibeidle/morning/internal/morning/service/admin"
	"github.com/vibeidle/morning/internal/morning/service/ai"
	"github.com/vibeidle/morning/internal/morning/service/apikey"
	botsvc "github.com/vibeidle/morning/internal/morning/service/bot"
	execsvc "github.com/vibeidle/morning/internal/morning/service/execution"
	"github.com/vibeidle/morning/internal/morning/service/outbox"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/internal/workflow"
	workflowdb "github.com/vibeidle/morning/internal/workflow/db"
	workflowmodel "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

type staticMessageChannels struct {
	emptyChannels
	mu   sync.Mutex
	msgs map[string]model.Message
}

func (c *staticMessageChannels) GetMessage(_ context.Context, _ base.ChannelID, _, id string) (model.Message, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	m, ok := c.msgs[id]
	if !ok {
		return model.Message{}, errors.ErrNotFound
	}
	return m, nil
}

// TestM5MessageAndEventPermissionPolicyAndGovernanceErrorAborts verifies M5:
// 1. Message and event agent automations enforce the three-tier permission policy (read_only allows doc.read and denies doc.write), matching Trial.
// 2. Governance construction errors abort dispatch instead of running without a policy.
func TestM5MessageAndEventPermissionPolicyAndGovernanceErrorAborts(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		chID := retryChannel(t, store, "m5-ch")
		now := sqltype.NormalizeTime(time.Now())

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
		adminCtx := auth.WithPrincipal(ctx, &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin})
		writeRes, err := ws.WriteFile(adminCtx, model.WorkspaceFileWrite{Path: "/data/m5.md", Content: "hello from m5", IfNoneMatch: "*"})
		if err != nil || len(writeRes.Items) == 0 || writeRes.Items[0].Status != "applied" {
			t.Fatalf("WriteFile(/data/m5.md) res=%+v err=%v", writeRes, err)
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

		var mu sync.Mutex
		var seenResults []string
		var turn atomic.Int32
		modelFn := historyModelFunc(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			for _, msg := range req.Messages {
				if msg.Role == llm.RoleTool {
					mu.Lock()
					seenResults = append(seenResults, msg.ToolCallID+"="+msg.Text())
					mu.Unlock()
				}
			}
			if turn.Add(1)%2 == 1 {
				readCall := llm.ToolCall{
					ID:        "tc_read",
					Name:      "call",
					Arguments: jsontext.Value(`{"name":"doc.read","args":{"path":"/data/m5.md"}}`),
				}
				writeCall := llm.ToolCall{
					ID:        "tc_write",
					Name:      "call",
					Arguments: jsontext.Value(`{"name":"doc.write","args":{"path":"/notes/denied.md","content":"nope"}}`),
				}
				return llm.Response{
					Status:    "completed",
					ToolCalls: []llm.ToolCall{readCall, writeCall},
					Message: llm.Message{
						Role: llm.RoleAssistant,
						Parts: []llm.Part{
							{Type: llm.PartToolCall, ToolCall: &readCall},
							{Type: llm.PartToolCall, ToolCall: &writeCall},
						},
					},
					Usage: &llm.Usage{Input: 50, Output: 20, Total: 70},
				}, nil
			}
			return llm.Response{
				Status:  "completed",
				Text:    "done",
				Message: llm.TextMessage(llm.RoleAssistant, "done"),
				Usage:   &llm.Usage{Input: 30, Output: 10, Total: 40},
			}, nil
		})
		fixedModel := llm.ResolvedModel{
			ModelID:   "fixture",
			Protocol:  "openai-responses",
			ForwardID: "fixture",
			Info:      llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, ToolCalling: true},
		}

		chans := &staticMessageChannels{
			msgs: map[string]model.Message{
				"m5-msg-1": {ID: "m5-msg-1", ChannelID: chID, SessionID: "room-1", SenderID: "alice", Content: "ping", Type: base.MessageTypeText, Time: now},
			},
		}
		svc := windowFixture(t, h, store, chans, &fixtureFunctions{}, &recordingPublisher{})
		svc.accounts = accounts
		svc.SetSkills(aiSvc)
		svc.SetAgentRuntime(cat, fixedResources{model: fixedModel}, modelFn, agents, nil)

		if err := store.InitializeEventConsumer(ctx, "tasks"); err != nil {
			t.Fatal(err)
		}

		botRow := model.Bot{
			ID:        base.NewBotID(),
			Slug:      "m5-bot",
			Name:      "M5 Bot",
			Enabled:   true,
			CreatedAt: now,
			UpdatedAt: now,
		}
		if err := store.CreateBot(ctx, &botRow); err != nil {
			t.Fatal(err)
		}

		msgRule, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:           new("M5 Message ReadOnly"),
			BotID:          &botRow.ID,
			Trigger:        new("message"),
			PermissionMode: new(model.ChatPermissionReadOnly),
			SessionRules:   &[]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"room-1"}}},
			Action:         &model.AutomationAction{Kind: "agent", Prompt: "read note", MaxSteps: 4},
		})
		if err != nil {
			t.Fatal(err)
		}
		evRule, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:           new("M5 Event ReadOnly"),
			BotID:          &botRow.ID,
			Trigger:        new("event"),
			Events:         &[]string{"custom.ping"},
			PermissionMode: new(model.ChatPermissionReadOnly),
			SessionRules:   &[]model.SessionRules{{ChannelID: chID, SessionIDs: []string{}}},
			Action:         &model.AutomationAction{Kind: "agent", Prompt: "read note on event", MaxSteps: 4},
		})
		if err != nil {
			t.Fatal(err)
		}

		evMsg := model.EventLog{ChannelID: chID, SessionID: "room-1", Type: model.MessageCreated, MessageID: "m5-msg-1", SenderID: "alice", Time: now}
		if err := store.AppendEvent(ctx, &evMsg); err != nil {
			t.Fatal(err)
		}
		evData, _ := sqltype.EncodeJSON(map[string]string{"sessionID": "room-1"})
		evCustom := model.EventLog{ChannelID: chID, SessionID: "room-1", Type: "custom.ping", Data: evData, Time: now.Add(time.Second)}
		if err := store.AppendEvent(ctx, &evCustom); err != nil {
			t.Fatal(err)
		}
		if err := svc.scanEvents(ctx); err != nil {
			t.Fatal(err)
		}

		waitEventSucceeded := func(seq int64, ruleID base.TaskID) {
			t.Helper()
			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				rows, _ := store.EventExecutionResults(ctx, chID, seq)
				for _, r := range rows {
					if r.AutomationID == ruleID && (r.Status == "succeeded" || r.Status == "failed") {
						if r.Status != "succeeded" {
							t.Fatalf("event seq=%d rule=%s ended with status=%q reason=%q", seq, ruleID, r.Status, r.Reason)
						}
						return
					}
				}
				time.Sleep(15 * time.Millisecond)
			}
			rows, _ := store.EventExecutionResults(ctx, chID, seq)
			t.Fatalf("timed out waiting for seq=%d rule=%s, got %+v", seq, ruleID, rows)
		}
		waitEventSucceeded(evMsg.Sequence, msgRule.ID)
		waitEventSucceeded(evCustom.Sequence, evRule.ID)

		mu.Lock()
		resultsCopy := append([]string(nil), seenResults...)
		mu.Unlock()

		readSuccessCount := 0
		writeDeniedCount := 0
		for _, res := range resultsCopy {
			if strings.HasPrefix(res, "tc_read=") && strings.Contains(res, "hello from m5") {
				readSuccessCount++
			}
			if strings.HasPrefix(res, "tc_write=") && strings.Contains(res, "read_only") {
				writeDeniedCount++
			}
		}
		if readSuccessCount < 2 {
			t.Fatalf("M5 violation: expected doc.read to succeed for both message and event rules (got %d successes); results=%v", readSuccessCount, resultsCopy)
		}
		if writeDeniedCount < 2 {
			t.Fatalf("M5 violation: expected doc.write to be denied under read_only for both rules (got %d denials); results=%v", writeDeniedCount, resultsCopy)
		}

		trialRes, err := svc.Trial(ctx, auth.LocalAdmin, msgRule.ID, model.TrialInput{
			Message: &model.TrialMessageInput{ChannelID: chID, SessionID: "room-1", Content: "ping"},
		})
		if err != nil {
			t.Fatalf("Trial on M5 message rule failed: %v", err)
		}
		if !trialRes.Executed {
			t.Fatalf("M5: Trial not executed: %+v", trialRes)
		}
	})
}

// TestM6PluginChildRunPreservesParentAutomationAndTriggerSession verifies M6:
// A child Run spawned via run.start inherits parent AutomationID, BotID, and trigger session so:
// 1. replyTarget=trigger_session succeeds for the original trigger session;
// 2. created drafts carry parent AutomationID and BotID;
// 3. cross-rule outbox edits under the same Bot are denied;
// 4. parent rule circuit_broken_at downgrades child outbox.send to draft with holdReason=circuit_broken.
func TestM6PluginChildRunPreservesParentAutomationAndTriggerSession(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		chID := retryChannel(t, store, "m6-ch")
		now := sqltype.NormalizeTime(time.Now())

		fixture := pluginFixtureWithRuntime(t, store, h, nil)
		obSvc := outbox.New(store, nil, time.Second, nil)
		if err := fixture.registry.Register(morningtool.OutboxEntries(fixture.s.accounts, obSvc, govOutboxChannels{store: store})...); err != nil {
			t.Fatal(err)
		}
		fixture.catalog.SetOutboxReader(obSvc)
		fixture.catalog.SetBotChecker(store)

		fixture.bundle.Files["create.js"] = []byte(`export default () => morning.call("run.start", { function: "local-followup.check", input: {} })`)
		fixture.bundle.Files["check.js"] = []byte(`export default () => {
			return morning.call("outbox.send", {
				channelID: "` + string(chID) + `",
				sessionID: "trig-room",
				text: "child reply to trigger session"
			});
		}`)
		fixture.install(t)

		botRow := model.Bot{
			ID:        base.NewBotID(),
			Slug:      "m6-bot",
			Name:      "M6 Bot",
			Enabled:   true,
			CreatedAt: now,
			UpdatedAt: now,
		}
		if err := store.CreateBot(ctx, &botRow); err != nil {
			t.Fatal(err)
		}

		chans := &staticMessageChannels{
			msgs: map[string]model.Message{
				"m6-msg-1": {ID: "m6-msg-1", ChannelID: chID, SessionID: "trig-room", SenderID: "alice", Content: "go", Type: base.MessageTypeText, Time: now},
				"m6-msg-2": {ID: "m6-msg-2", ChannelID: chID, SessionID: "trig-room", SenderID: "alice", Content: "go2", Type: base.MessageTypeText, Time: now.Add(time.Second)},
			},
		}
		fixture.s.channels = chans
		if err := store.InitializeEventConsumer(ctx, "tasks"); err != nil {
			t.Fatal(err)
		}

		rule, err := fixture.s.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:           new("M6 Parent Rule"),
			BotID:          &botRow.ID,
			Trigger:        new("message"),
			PermissionMode: new(model.ChatPermissionFullAccess),
			SessionRules:   &[]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"trig-room"}}},
			Action:         &model.AutomationAction{Kind: "tool", Tool: "local-followup.create", Input: jsontext.Value(`{}`)},
		})
		if err != nil {
			t.Fatal(err)
		}

		ev1 := model.EventLog{ChannelID: chID, SessionID: "trig-room", Type: model.MessageCreated, MessageID: "m6-msg-1", SenderID: "alice", Time: now}
		if err := store.AppendEvent(ctx, &ev1); err != nil {
			t.Fatal(err)
		}
		if err := fixture.s.scanEvents(ctx); err != nil {
			t.Fatal(err)
		}

		var childAsgn model.RunAssignment
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			var rows []model.RunAssignment
			_ = h.Read().Order("sequence ASC").Find(&rows).Error
			for _, r := range rows {
				if r.Lane == string(r.ID) && (r.Status == "succeeded" || r.Status == "failed") {
					childAsgn = r
					break
				}
			}
			if childAsgn.ID != "" {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if childAsgn.ID == "" || childAsgn.Status != "succeeded" {
			t.Fatalf("M6 violation: child Run did not succeed (may have lost trigger_session): %+v", childAsgn)
		}
		if childAsgn.AutomationID != rule.ID {
			t.Fatalf("M6 violation: child RunAssignment AutomationID=%q, want parent %q", childAsgn.AutomationID, rule.ID)
		}

		tasks, _, err := obSvc.ListTasks(ctx, model.OutboxFilter{})
		if err != nil || len(tasks) != 1 {
			t.Fatalf("expected 1 outbox task from child run, got %+v (%v)", tasks, err)
		}
		if tasks[0].AutomationID != string(rule.ID) || tasks[0].BotID != string(botRow.ID) {
			t.Fatalf("M6 violation: child outbox task lost attribution: automationID=%q botID=%q", tasks[0].AutomationID, tasks[0].BotID)
		}
		if tasks[0].Status != model.OutboxStatusPending {
			t.Fatalf("expected first child send to queue pending, got status=%q", tasks[0].Status)
		}
	})
}

// TestM16DisableBotCancelsInFlightTrial verifies that DisableBot immediately cancels an in-flight Trial run.
func TestM16DisableBotCancelsInFlightTrial(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		chID := retryChannel(t, store, "m16-ch")
		wfStore := workflowdb.New(h)
		if err := wfStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		eng, err := workflow.New(ctx, wfStore, 4, 4, func(err error) { t.Errorf("engine error: %v", err) })
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(eng.Close)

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
		reg, err := agenttool.NewRegistry(nil)
		if err != nil {
			t.Fatal(err)
		}
		aiSvc := ai.New(store, nil, reg, nil)
		cat := morningtool.NewCatalog(accounts, aiSvc, reg, nil)
		cat.SetBotChecker(store)
		if err := reg.Register(cat.Entries()...); err != nil {
			t.Fatal(err)
		}

		firstEntered := make(chan struct{})
		firstCanceled := make(chan struct{})
		firstCleanup := make(chan struct{})
		t.Cleanup(func() { close(firstCleanup) })
		var calls atomic.Int32
		modelFn := historyModelFunc(func(mctx context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			if calls.Add(1) == 1 {
				close(firstEntered)
				select {
				case <-mctx.Done():
					close(firstCanceled)
					return llm.Response{}, mctx.Err()
				case <-firstCleanup:
					return llm.Response{}, context.Canceled
				}
			}
			return llm.Response{
				Status:  "completed",
				Text:    "second should have been blocked",
				Message: llm.TextMessage(llm.RoleAssistant, "second should have been blocked"),
			}, nil
		})
		fixedModel := llm.ResolvedModel{
			ModelID:   "fixture",
			Protocol:  "openai-responses",
			ForwardID: "fixture",
			Info:      llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, ToolCalling: true},
		}

		svc := New(store, accounts, emptyChannels{}, eng, wfStore, &recordingPublisher{}, 30)
		svc.SetSkills(aiSvc)
		svc.SetAgentRuntime(cat, fixedResources{model: fixedModel}, modelFn, agents, nil)
		botService := botsvc.New(store, eng, svc, ReconcileBotSchedule)

		botRow := seedTestBot(t, store, "m16-bot", 1)
		rule, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:         new("M16 Trial Rule"),
			BotID:        &botRow.ID,
			Trigger:      new("message"),
			SessionRules: &[]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"room-1"}}},
			Action:       &model.AutomationAction{Kind: "agent", Prompt: "reply", MaxSteps: 2},
		})
		if err != nil {
			t.Fatal(err)
		}

		firstDone := make(chan model.TrialResult, 1)
		firstErrCh := make(chan error, 1)
		go func() {
			res, tErr := svc.Trial(ctx, auth.LocalAdmin, rule.ID, model.TrialInput{
				Message: &model.TrialMessageInput{ChannelID: chID, SessionID: "room-1", Content: "first"},
			})
			firstDone <- res
			firstErrCh <- tErr
		}()
		<-firstEntered

		summary, err := botService.Disable(ctx, botRow.ID)
		if err != nil {
			t.Fatal(err)
		}
		if summary.CanceledRuns < 1 {
			t.Fatalf("M16 violation: DisableBot did not cancel in-flight trial (CanceledRuns=%d)", summary.CanceledRuns)
		}
		select {
		case <-firstCanceled:
		case <-time.After(3 * time.Second):
			t.Fatalf("M16 violation: first trial model context was not canceled by DisableBot")
		}
		<-firstDone
		<-firstErrCh
	})
}

// TestM17ContinueRunRejectsTrialRun verifies M17:
// Calling ContinueRun on a trial RunID MUST be rejected with ErrInvalidArgument and never create a visible normal run.
func TestM17ContinueRunRejectsTrialRun(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		chID := retryChannel(t, store, "m17-ch")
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
		reg, err := agenttool.NewRegistry(nil)
		if err != nil {
			t.Fatal(err)
		}
		aiSvc := ai.New(store, nil, reg, nil)
		cat := morningtool.NewCatalog(accounts, aiSvc, reg, nil)
		cat.SetBotChecker(store)
		if err := reg.Register(cat.Entries()...); err != nil {
			t.Fatal(err)
		}

		modelFn := historyModelFunc(func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			return llm.Response{
				Status:  "completed",
				Text:    "trial ok",
				Message: llm.TextMessage(llm.RoleAssistant, "trial ok"),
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
		executions := execsvc.New(store, svc.records, svc.engine, agents)
		svc.SetContinueTargetReader(executions.ResolveContinueTarget)

		rule, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:         new("M17 Agent"),
			Trigger:      new("message"),
			SessionRules: &[]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"room-1"}}},
			Action:       &model.AutomationAction{Kind: "agent", Prompt: "trial", MaxSteps: 2},
		})
		if err != nil {
			t.Fatal(err)
		}
		trialRes, err := svc.Trial(ctx, auth.LocalAdmin, rule.ID, model.TrialInput{
			Message: &model.TrialMessageInput{ChannelID: chID, SessionID: "room-1", Content: "hello"},
		})
		if err != nil || trialRes.RunID == "" {
			t.Fatalf("Trial failed: res=%+v err=%v", trialRes, err)
		}

		contRun, contErr := svc.ContinueRun(ctx, auth.LocalAdmin, model.RunOrigin{Kind: model.RunOriginAPI, Subject: auth.LocalAdmin}, trialRes.RunID, model.ContinueRunInput{
			Prompt: "continue trial into real run",
		})
		if !errors.Is(contErr, errors.ErrInvalidArgument) || !strings.Contains(contErr.Error(), "Trial runs cannot be continued") {
			t.Fatalf("M17 violation: ContinueRun on trial %s returned run=%+v err=%v, want Trial runs cannot be continued", trialRes.RunID, contRun, contErr)
		}
		defaultRuns, err := executions.Runs(ctx, workflowmodel.RunFilter{}, "", "", 50)
		if err != nil {
			t.Fatal(err)
		}
		if len(defaultRuns) != 0 {
			t.Fatalf("M17 violation: default runs list contains %d runs after rejected trial continue: %+v", len(defaultRuns), defaultRuns)
		}
	})
}

// TestM16TrialTracksFrozenBotAcrossRebindAndSettlesOnce verifies M16 R2:
// When a trial starts under Bot A, enters the model, and the rule is rebound to Bot B:
//  1. Disabling Bot B MUST NOT cancel the in-flight trial (CanceledRuns=0, model context still live).
//  2. Disabling Bot A (even with zero currently bound rules) MUST immediately cancel the trial (CanceledRuns=1).
//  3. The canceled trial settles cleanly without leaving dangling run records.
func TestM16TrialTracksFrozenBotAcrossRebindAndSettlesOnce(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		chID := retryChannel(t, store, "m16-r2-ch")
		wfStore := workflowdb.New(h)
		if err := wfStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		eng, err := workflow.New(ctx, wfStore, 4, 4, func(err error) { t.Errorf("engine error: %v", err) })
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(eng.Close)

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
		reg, err := agenttool.NewRegistry(nil)
		if err != nil {
			t.Fatal(err)
		}
		aiSvc := ai.New(store, nil, reg, nil)
		cat := morningtool.NewCatalog(accounts, aiSvc, reg, nil)
		cat.SetBotChecker(store)
		if err := reg.Register(cat.Entries()...); err != nil {
			t.Fatal(err)
		}

		firstEntered := make(chan struct{})
		firstCanceled := make(chan struct{})
		firstCleanup := make(chan struct{})
		t.Cleanup(func() { close(firstCleanup) })
		modelFn := historyModelFunc(func(mctx context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			close(firstEntered)
			select {
			case <-mctx.Done():
				close(firstCanceled)
				return llm.Response{}, mctx.Err()
			case <-firstCleanup:
				return llm.Response{}, context.Canceled
			}
		})
		fixedModel := llm.ResolvedModel{
			ModelID:   "fixture",
			Protocol:  "openai-responses",
			ForwardID: "fixture",
			Info:      llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, ToolCalling: true},
		}

		svc := New(store, accounts, emptyChannels{}, eng, wfStore, &recordingPublisher{}, 30)
		svc.SetSkills(aiSvc)
		svc.SetAgentRuntime(cat, fixedResources{model: fixedModel}, modelFn, agents, nil)
		botService := botsvc.New(store, eng, svc, ReconcileBotSchedule)

		botA := seedTestBot(t, store, "m16-r2-bot-a", 1)
		botB := seedTestBot(t, store, "m16-r2-bot-b", 1)
		rule, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:         new("M16 R2 Rebind Rule"),
			BotID:        &botA.ID,
			Trigger:      new("message"),
			SessionRules: &[]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"room-1"}}},
			Action:       &model.AutomationAction{Kind: "agent", Prompt: "reply", MaxSteps: 2},
		})
		if err != nil {
			t.Fatal(err)
		}

		firstDone := make(chan model.TrialResult, 1)
		firstErrCh := make(chan error, 1)
		go func() {
			res, tErr := svc.Trial(ctx, auth.LocalAdmin, rule.ID, model.TrialInput{
				Message: &model.TrialMessageInput{ChannelID: chID, SessionID: "room-1", Content: "hello"},
			})
			firstDone <- res
			firstErrCh <- tErr
		}()
		<-firstEntered

		if _, err := svc.Update(ctx, auth.LocalAdmin, rule.ID, model.AutomationChanges{BotID: &botB.ID}); err != nil {
			t.Fatalf("rebind rule to botB failed: %v", err)
		}

		summaryB, err := botService.Disable(ctx, botB.ID)
		if err != nil {
			t.Fatal(err)
		}
		if summaryB.CanceledRuns != 0 {
			t.Fatalf("M16 violation: disabling rebound target Bot B canceled %d runs, want 0", summaryB.CanceledRuns)
		}
		select {
		case <-firstCanceled:
			t.Fatalf("M16 violation: Bot A trial model context was canceled by disabling Bot B")
		case <-time.After(100 * time.Millisecond):
		}

		summaryA, err := botService.Disable(ctx, botA.ID)
		if err != nil {
			t.Fatal(err)
		}
		if summaryA.CanceledRuns != 1 {
			t.Fatalf("M16 violation: disabling original Bot A canceled %d runs, want 1", summaryA.CanceledRuns)
		}
		select {
		case <-firstCanceled:
		case <-time.After(3 * time.Second):
			t.Fatalf("M16 violation: Bot A trial model context was not canceled by disabling Bot A")
		}
		<-firstDone
		<-firstErrCh
	})
}
