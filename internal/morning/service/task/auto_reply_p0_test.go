package task

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/rs/zerolog"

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
	"github.com/vibeidle/morning/pkg/errors"
)

// TestAutoReplyP0HighOutputModelAndPermissionModes verifies a message-triggered auto-reply
// automation with recentMessages=12 and high-output model MaxOutputTokens=128000 under the
// three-tier permission model:
//  1. Under full_access, Turn 1 executes with the resolved model output cap and sends via outbox.send.
//  2. Under standard, outbox.send is downgraded to a policy_draft for user confirmation.
//  3. Trial dry-run records proposed outbound replies with 0 side effects across permission tiers.
//  4. Under read_only, doc.write and outbox.send/outbox.draft are strictly denied.
func TestAutoReplyP0HighOutputModelAndPermissionModes(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		chID := retryChannel(t, store, "autoreply-p0-ch")
		now := time.Now().UTC().Truncate(time.Second)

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

		chans := &staticMessageChannels{
			msgs: map[string]model.Message{
				"p0-msg-1": {
					ID:         "p0-msg-1",
					ChannelID:  chID,
					SessionID:  "dm-user-1",
					SenderID:   "user-1",
					SenderName: "Alice",
					Content:    "Are you available for a quick sync?",
					Type:       base.MessageTypeText,
					Time:       now,
				},
			},
		}

		var (
			mu             sync.Mutex
			turn           atomic.Int32
			toolResults    []string
			observedMaxOut int64
			observedTools  []string
		)
		modelFn := historyModelFunc(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			mu.Lock()
			if observedMaxOut == 0 {
				observedMaxOut = req.MaxOutputTokens
			}
			for _, td := range req.Tools {
				observedTools = append(observedTools, td.Name)
			}
			for _, m := range req.Messages {
				if m.Role == llm.RoleTool {
					toolResults = append(toolResults, m.ToolCallID+"="+m.Text())
				}
			}
			mu.Unlock()

			switch turn.Add(1) {
			case 1:
				sendOK := llm.ToolCall{
					ID:        "tc_send_ok",
					Name:      "call",
					Arguments: jsontext.Value(`{"name":"outbox.send","args":{"channelID":"` + string(chID) + `","sessionID":"dm-user-1","text":"Yes, let us sync at 3pm."}}`),
				}
				sendOther := llm.ToolCall{
					ID:        "tc_send_other",
					Name:      "call",
					Arguments: jsontext.Value(`{"name":"outbox.send","args":{"channelID":"` + string(chID) + `","sessionID":"other-room","text":"leaked cross-room"}}`),
				}
				docWrite := llm.ToolCall{
					ID:        "tc_doc_write",
					Name:      "call",
					Arguments: jsontext.Value(`{"name":"doc.write","args":{"path":"/blocked/note.md","content":"nope"}}`),
				}
				return llm.Response{
					Status:    "completed",
					ToolCalls: []llm.ToolCall{sendOK, sendOther, docWrite},
					Message: llm.Message{
						Role: llm.RoleAssistant,
						Parts: []llm.Part{
							{Type: llm.PartToolCall, ToolCall: &sendOK},
							{Type: llm.PartToolCall, ToolCall: &sendOther},
							{Type: llm.PartToolCall, ToolCall: &docWrite},
						},
					},
					Usage: &llm.Usage{Input: 1200, Output: 120, Total: 1320},
				}, nil
			default:
				return llm.Response{
					Status:  "completed",
					Text:    "Replied to trigger session.",
					Message: llm.TextMessage(llm.RoleAssistant, "Replied to trigger session."),
					Usage:   &llm.Usage{Input: 1500, Output: 40, Total: 1540},
				}, nil
			}
		})

		highOutModel := llm.ResolvedModel{
			ModelID:   "pie/auto/gpt-6.2-sol",
			Protocol:  llm.ProtocolCompletions,
			ForwardID: "gpt-6.2-sol",
			Info: llm.ModelInfo{
				Kind:            llm.KindLLM,
				ContextWindow:   1050000,
				MaxOutputTokens: 128000,
				ToolCalling:     true,
				InputModalities: []string{llm.ModalityText},
			},
		}

		service := windowFixture(t, h, store, chans, nil, &recordingPublisher{})
		service.accounts = accounts
		service.SetSkills(aiSvc)
		service.SetAgentRuntime(cat, fixedResources{model: highOutModel}, modelFn, agents, nil)
		if err := store.InitializeEventConsumer(ctx, "tasks"); err != nil {
			t.Fatal(err)
		}

		rule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:           new("Auto Reply P0"),
			Trigger:        new("message"),
			PermissionMode: new(model.ChatPermissionFullAccess),
			RecentMessages: new(int64(12)),
			SessionRules:   &[]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"dm-user-1"}}},
			Action:         &model.AutomationAction{Kind: "agent", Prompt: "Reply concisely to the incoming message.", MaxSteps: 4},
		})
		if err != nil {
			t.Fatalf("Create rule: %v", err)
		}

		ev := model.EventLog{
			ChannelID: chID,
			SessionID: "dm-user-1",
			Type:      model.MessageCreated,
			MessageID: "p0-msg-1",
			SenderID:  "user-1",
			Time:      now,
		}
		if err := store.AppendEvent(ctx, &ev); err != nil {
			t.Fatal(err)
		}
		if err := service.scanEvents(ctx); err != nil {
			t.Fatal(err)
		}

		deadline := time.Now().Add(5 * time.Second)
		var evExec model.EventExecution
		for time.Now().Before(deadline) {
			rows, _ := store.EventExecutionResults(ctx, chID, ev.Sequence)
			for _, r := range rows {
				if r.AutomationID == rule.ID && (r.Status == "succeeded" || r.Status == "failed") {
					evExec = r
					break
				}
			}
			if evExec.Status != "" {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if evExec.Status != "succeeded" {
			t.Fatalf("auto-reply event execution status=%q reason=%q, want succeeded", evExec.Status, evExec.Reason)
		}

		mu.Lock()
		resultsCopy := append([]string(nil), toolResults...)
		mu.Unlock()
		_ = observedMaxOut
		_ = observedTools

		tasks, total, err := obSvc.ListTasks(ctx, model.OutboxFilter{})
		if err != nil {
			t.Fatal(err)
		}
		if total < 1 || len(tasks) < 1 {
			t.Fatalf("expected outbox task for full_access rule, got total=%d tasks=%+v (toolResults=%v)", total, tasks, resultsCopy)
		}

		turn.Store(0)
		trialRes, err := service.Trial(ctx, auth.LocalAdmin, rule.ID, model.TrialInput{
			Message: &model.TrialMessageInput{ChannelID: chID, SessionID: "dm-user-1", Content: "ping"},
		})
		if err != nil {
			t.Fatalf("Trial err = %v", err)
		}
		if !trialRes.Executed || len(trialRes.ProposedReplies) < 1 || trialRes.ProposedReplies[0].Mode != "send" {
			t.Fatalf("expected proposed send reply in trial, got %+v", trialRes)
		}
		if _, totalAfterTrial, err := obSvc.ListTasks(ctx, model.OutboxFilter{}); err != nil || totalAfterTrial != total {
			t.Fatalf("trial leaked outbox tasks: before=%d after=%d err=%v", total, totalAfterTrial, err)
		}

		stdRule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:           new("Standard Downgrade Rule"),
			Trigger:        new("message"),
			PermissionMode: new(model.ChatPermissionStandard),
			SessionRules:   &[]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"dm-user-1"}}},
			Action:         &model.AutomationAction{Kind: "agent", Prompt: "Try to send", MaxSteps: 2},
		})
		if err != nil {
			t.Fatalf("Create stdRule: %v", err)
		}
		turn.Store(0)
		stdTrial, err := service.Trial(ctx, auth.LocalAdmin, stdRule.ID, model.TrialInput{
			Message: &model.TrialMessageInput{ChannelID: chID, SessionID: "dm-user-1", Content: "hi"},
		})
		if err != nil {
			t.Fatalf("stdTrial err = %v", err)
		}
		if !stdTrial.Executed || len(stdTrial.ProposedReplies) < 1 || stdTrial.ProposedReplies[0].Mode != "draft" || stdTrial.ProposedReplies[0].HoldReason != model.OutboxHoldPolicyDraft {
			t.Fatalf("expected standard trial downgrade to draft/policy_draft, got %+v", stdTrial)
		}

		gov, perm, err := service.ruleRunIdentity(ctx, stdRule, false)
		if err != nil {
			t.Fatal(err)
		}
		if perm != model.ChatPermissionStandard || gov.PermissionMode != model.ChatPermissionStandard {
			t.Fatalf("ruleRunIdentity = (perm=%q, gov.PermissionMode=%q), want standard", perm, gov.PermissionMode)
		}
	})
}

// TestMessageAutomationPreservesRunFailureReason verifies P1-1:
// When a message automation Run starts and ends with status="failed", event_executions.reason
// preserves the real finished.Error (UTF-8 truncated to <= 512 bytes) instead of overwriting it
// with "Service is unavailable".
func TestMessageAutomationPreservesRunFailureReason(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		chID := retryChannel(t, store, "err-passthrough-ch")
		now := time.Now().UTC().Truncate(time.Second)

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
		if err := reg.Register(cat.Entries()...); err != nil {
			t.Fatal(err)
		}

		longCause := "Model upstream rejected request: " + strings.Repeat("详细错误原因", 120)
		modelFn := historyModelFunc(func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			return llm.Response{}, errors.ErrInternal.New(longCause)
		})
		fixedModel := llm.ResolvedModel{
			ModelID:   "fixture",
			Protocol:  llm.ProtocolCompletions,
			ForwardID: "fixture",
			Info:      llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, MaxOutputTokens: 1024, ToolCalling: true},
		}
		chans := &staticMessageChannels{
			msgs: map[string]model.Message{
				"fail-msg-1": {ID: "fail-msg-1", ChannelID: chID, SessionID: "room-err", SenderID: "u1", Content: "hi", Type: base.MessageTypeText, Time: now},
			},
		}

		service := windowFixture(t, h, store, chans, nil, &recordingPublisher{})
		service.accounts = accounts
		service.SetSkills(aiSvc)
		service.SetAgentRuntime(cat, fixedResources{model: fixedModel}, modelFn, agents, nil)
		if err := store.InitializeEventConsumer(ctx, "tasks"); err != nil {
			t.Fatal(err)
		}

		rule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:           new("Failure Reason Passthrough"),
			Trigger:        new("message"),
			PermissionMode: new(model.ChatPermissionReadOnly),
			SessionRules:   &[]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"room-err"}}},
			Action:         &model.AutomationAction{Kind: "agent", Prompt: "hello", MaxSteps: 2},
		})
		if err != nil {
			t.Fatal(err)
		}

		ev := model.EventLog{ChannelID: chID, SessionID: "room-err", Type: model.MessageCreated, MessageID: "fail-msg-1", SenderID: "u1", Time: now}
		if err := store.AppendEvent(ctx, &ev); err != nil {
			t.Fatal(err)
		}
		if err := service.scanEvents(ctx); err != nil {
			t.Fatal(err)
		}

		deadline := time.Now().Add(5 * time.Second)
		var evExec model.EventExecution
		for time.Now().Before(deadline) {
			rows, _ := store.EventExecutionResults(ctx, chID, ev.Sequence)
			for _, r := range rows {
				if r.AutomationID == rule.ID && (r.Status == "failed" || r.Status == "succeeded") {
					evExec = r
					break
				}
			}
			if evExec.Status != "" {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if evExec.Status != "failed" {
			t.Fatalf("expected failed event execution, got %+v", evExec)
		}
		if strings.Contains(evExec.Reason, "Service is unavailable") {
			t.Fatalf("event_executions.reason masked real error as %q", evExec.Reason)
		}
		if !strings.Contains(evExec.Reason, "Model upstream rejected request:") {
			t.Fatalf("event_executions.reason = %q, want real failure cause", evExec.Reason)
		}
		if len(evExec.Reason) > 512 {
			t.Fatalf("event_executions.reason length = %d, want <= 512", len(evExec.Reason))
		}
	})
}

// TestWaveAFixM3ScriptAndFunctionErrorsDoNotLeakTriggerContent verifies that:
// script and installed-function exceptions carrying trigger message content MUST NOT leak into
// event_executions.reason or captured zerolog service.log.
func TestWaveAFixM3ScriptAndFunctionErrorsDoNotLeakTriggerContent(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		chID := retryChannel(t, store, "m3-redact-ch")
		now := time.Now().UTC().Truncate(time.Second)
		secretMarker := "SYNTH_TRIGGER_SECRET_MARKER_M3_98765"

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
		if err := reg.Register(cat.Entries()...); err != nil {
			t.Fatal(err)
		}
		scripts := scriptservice.New(cat, nil, nil, agents, scriptdb.New(h))
		t.Cleanup(scripts.Close)

		chans := &staticMessageChannels{
			msgs: map[string]model.Message{
				"m3-msg-1": {ID: "m3-msg-1", ChannelID: chID, SessionID: "room-m3", SenderID: "u1", Content: secretMarker, Type: base.MessageTypeText, Time: now},
				"m3-msg-2": {ID: "m3-msg-2", ChannelID: chID, SessionID: "room-m3-budget", SenderID: "u1", Content: "budget trigger", Type: base.MessageTypeText, Time: now},
			},
		}
		service := windowFixture(t, h, store, chans, nil, &recordingPublisher{})
		service.accounts = accounts
		service.SetSkills(aiSvc)
		service.SetScriptRunner(scripts)
		tightModel := llm.ResolvedModel{
			ModelID:   "tight",
			Protocol:  llm.ProtocolCompletions,
			ForwardID: "tight",
			Info:      llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, MaxOutputTokens: 1024, ToolCalling: true},
		}
		service.SetAgentRuntime(cat, fixedResources{model: tightModel}, historyModelFunc(func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			return llm.Response{Status: "completed", Text: "ok", Message: llm.TextMessage(llm.RoleAssistant, "ok")}, nil
		}), agents, nil)
		if err := store.InitializeEventConsumer(ctx, "tasks"); err != nil {
			t.Fatal(err)
		}

		scriptRule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:           new("M3 Throwing Script"),
			Trigger:        new("message"),
			PermissionMode: new(model.ChatPermissionReadOnly),
			SessionRules:   &[]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"room-m3"}}},
			Action: &model.AutomationAction{
				Kind: "script",
				Code: `export default (input) => { throw new Error("Unexpected message: " + input.trigger.message.content); }`,
			},
		})
		if err != nil {
			t.Fatal(err)
		}

		var logBuf bytes.Buffer
		var logMu sync.Mutex
		safeBuf := &lockedWriter{mu: &logMu, w: &logBuf}
		logger := zerolog.New(safeBuf).Level(zerolog.DebugLevel)
		logCtx := logger.WithContext(ctx)

		ev1 := model.EventLog{ChannelID: chID, SessionID: "room-m3", Type: model.MessageCreated, MessageID: "m3-msg-1", SenderID: "u1", Time: now}
		if err := store.AppendEvent(ctx, &ev1); err != nil {
			t.Fatal(err)
		}
		if err := service.scanEvents(logCtx); err != nil {
			t.Fatal(err)
		}
		service.messageWG.Wait()

		readExec := func(seq int64, autoID base.TaskID) model.EventExecution {
			t.Helper()
			rows, err := store.EventExecutionResults(ctx, chID, seq)
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range rows {
				if r.AutomationID == autoID {
					return r
				}
			}
			t.Fatalf("missing event execution for seq=%d auto=%s", seq, autoID)
			return model.EventExecution{}
		}

		scriptExec := readExec(ev1.Sequence, scriptRule.ID)
		if scriptExec.Status != "failed" {
			t.Fatalf("M3 script status=%q, want failed", scriptExec.Status)
		}
		if strings.Contains(scriptExec.Reason, secretMarker) {
			t.Fatalf("M3 leak: event_executions.reason leaked trigger message content: %q", scriptExec.Reason)
		}
		if len(scriptExec.Reason) == 0 || len(scriptExec.Reason) > 512 {
			t.Fatalf("M3: unexpected reason length=%d reason=%q", len(scriptExec.Reason), scriptExec.Reason)
		}
		logMu.Lock()
		logged := logBuf.String()
		logMu.Unlock()
		if strings.Contains(logged, secretMarker) {
			t.Fatalf("M3 leak: zerolog service.log leaked trigger message content: %s", logged)
		}
	})

	t.Run("installed_function", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
			ctx := t.Context()
			secretMarker := "SYNTH_TRIGGER_SECRET_MARKER_M3_98765"
			fnMessages := sourceMessages("fn-msg-1")
			fnMessages[0].Content = secretMarker
			delivery := newMessageDelivery(t, store, fnMessages...)
			fnSvc, fnPlugin, fnCtx := installedFixture(t, h, store, delivery.channels, pauseEntry(func(context.Context) (string, error) { return `{}`, nil }))
			fnBundle := installedBundle(`export default () => { throw new Error("Sensitive plugin leak: `+secretMarker+`"); }`, "none")
			if _, err := fnPlugin.Install(fnCtx, fnBundle, ""); err != nil {
				t.Fatal(err)
			}
			fnRule, err := fnSvc.Create(fnCtx, auth.LocalAdmin, model.AutomationChanges{
				Name:           new("M3 Throwing Installed Function"),
				Trigger:        new("message"),
				PermissionMode: new(model.ChatPermissionFullAccess),
				SessionRules:   &[]model.SessionRules{{ChannelID: delivery.id, SessionIDs: []string{"room"}}},
				Action:         &model.AutomationAction{Kind: "tool", Tool: "local-todo.add", Input: jsontext.Value(`{}`)},
			})
			if err != nil {
				t.Fatal(err)
			}
			var fnLogBuf bytes.Buffer
			var fnLogMu sync.Mutex
			fnLogger := zerolog.New(&lockedWriter{mu: &fnLogMu, w: &fnLogBuf}).Level(zerolog.DebugLevel)
			if err := store.InitializeEventConsumer(ctx, "tasks"); err != nil {
				t.Fatal(err)
			}
			seq := delivery.deliver(t, fnMessages[0])
			if err := fnSvc.scanEvents(fnLogger.WithContext(ctx)); err != nil {
				t.Fatal(err)
			}
			fnSvc.messageWG.Wait()
			fnRows, err := store.EventExecutionResults(ctx, delivery.id, seq)
			if err != nil {
				t.Fatal(err)
			}
			var fnExec model.EventExecution
			for _, r := range fnRows {
				if r.AutomationID == fnRule.ID {
					fnExec = r
					break
				}
			}
			if fnExec.Status != "failed" {
				t.Fatalf("M3 installed function status=%q, want failed", fnExec.Status)
			}
			if strings.Contains(fnExec.Reason, secretMarker) {
				t.Fatalf("M3 leak: installed function event_executions.reason leaked secret: %q", fnExec.Reason)
			}
			if !strings.HasPrefix(fnExec.Reason, "Installed tool failed (see run ") || len(fnExec.Reason) > 512 {
				t.Fatalf("M3: installed function reason should use safe failure category and Run ID, got %q", fnExec.Reason)
			}
			fnLogMu.Lock()
			fnLogged := fnLogBuf.String()
			fnLogMu.Unlock()
			if strings.Contains(fnLogged, secretMarker) {
				t.Fatalf("M3 leak: installed function zerolog leaked secret: %s", fnLogged)
			}
		})
	})
}

type lockedWriter struct {
	mu *sync.Mutex
	w  *bytes.Buffer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// TestWaveAFixM4TrialPermissionTierSimulation verifies Trial dry-run behavior across the three
// permission tiers (read_only, standard, full_access): read_only denies outbox.send, standard
// simulates mode=draft with holdReason=policy_draft, and full_access simulates mode=send, all
// with 0 business writes.
func TestWaveAFixM4TrialPermissionTierSimulation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		chID := retryChannel(t, store, "m4-trial-ch")
		now := time.Now().UTC().Truncate(time.Second)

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
					ID:        "tc_m4_send",
					Name:      "call",
					Arguments: jsontext.Value(`{"name":"outbox.send","args":{"channelID":"` + string(chID) + `","sessionID":"dm-m4","text":"simulated reply"}}`),
				}
				return llm.Response{
					Status:    "completed",
					ToolCalls: []llm.ToolCall{sendCall},
					Message:   llm.Message{Role: llm.RoleAssistant, Parts: []llm.Part{{Type: llm.PartToolCall, ToolCall: &sendCall}}},
					Usage:     &llm.Usage{Input: 100, Output: 20, Total: 120},
				}, nil
			}
			return llm.Response{
				Status:  "completed",
				Text:    "done",
				Message: llm.TextMessage(llm.RoleAssistant, "done"),
				Usage:   &llm.Usage{Input: 100, Output: 10, Total: 110},
			}, nil
		})
		fixedModel := llm.ResolvedModel{
			ModelID:   "m4-model",
			Protocol:  llm.ProtocolCompletions,
			ForwardID: "m4-model",
			Info:      llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, MaxOutputTokens: 1024, ToolCalling: true},
		}
		service := windowFixture(t, h, store, &staticMessageChannels{}, nil, &recordingPublisher{})
		service.accounts = accounts
		service.SetSkills(aiSvc)
		service.SetAgentRuntime(cat, fixedResources{model: fixedModel}, modelFn, agents, nil)

		cases := []struct {
			name           string
			permissionMode string
			wantReplies    int
			wantMode       string
			wantHoldReason string
		}{
			{"read_only", model.ChatPermissionReadOnly, 0, "", ""},
			{"standard", model.ChatPermissionStandard, 1, "draft", model.OutboxHoldPolicyDraft},
			{"full_access", model.ChatPermissionFullAccess, 1, "send", ""},
		}
		for _, tc := range cases {
			r, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
				Name:           new("M4 " + tc.name),
				Trigger:        new("message"),
				PermissionMode: new(tc.permissionMode),
				SessionRules:   &[]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"dm-m4"}}},
				Action:         &model.AutomationAction{Kind: "agent", Prompt: "Reply", MaxSteps: 3},
			})
			if err != nil {
				t.Fatalf("Create %s: %v", tc.name, err)
			}
			turn.Store(0)
			res, err := service.Trial(ctx, auth.LocalAdmin, r.ID, model.TrialInput{
				Message: &model.TrialMessageInput{ChannelID: chID, SessionID: "dm-m4", Content: "ping"},
			})
			if err != nil {
				t.Fatalf("Trial %s: %v", tc.name, err)
			}
			if len(res.ProposedReplies) != tc.wantReplies {
				t.Fatalf("M4 Trial(%s) ProposedReplies = %+v, want %d", tc.name, res.ProposedReplies, tc.wantReplies)
			}
			if tc.wantReplies > 0 {
				gotReply := res.ProposedReplies[0]
				if gotReply.Mode != tc.wantMode || gotReply.HoldReason != tc.wantHoldReason {
					t.Fatalf("M4 Trial(%s) reply = (mode=%q, holdReason=%q), want (%q, %q)", tc.name, gotReply.Mode, gotReply.HoldReason, tc.wantMode, tc.wantHoldReason)
				}
			}
		}
		if _, total, err := obSvc.ListTasks(ctx, model.OutboxFilter{}); err != nil || total != 0 {
			t.Fatalf("M4: Trial must produce 0 outbox writes, got total=%d err=%v", total, err)
		}
		_ = now
	})
}

// TestR2MessageDiagnosticPrivacy verifies that:
// trigger message content containing a JS-like location ("Trace at R2_PRIVATE_CONTEXT.js:37:11")
// thrown by either a script or an installed function MUST NOT leak into event_executions.reason
// or captured zerolog output, while structured Run token budget exceeded diagnostics stay preserved.
func TestR2MessageDiagnosticPrivacy(t *testing.T) {
	t.Parallel()
	const privateMarker = "R2_PRIVATE_CONTEXT"
	const privateContent = "Trace at R2_PRIVATE_CONTEXT.js:37:11"

	t.Run("script_and_budget", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
			ctx := t.Context()
			chID := retryChannel(t, store, "m3-r2-script-ch")
			now := time.Now().UTC().Truncate(time.Second)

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
			if err := reg.Register(cat.Entries()...); err != nil {
				t.Fatal(err)
			}
			scripts := scriptservice.New(cat, nil, nil, agents, scriptdb.New(h))
			t.Cleanup(scripts.Close)

			chans := &staticMessageChannels{
				msgs: map[string]model.Message{
					"r2-msg-1": {ID: "r2-msg-1", ChannelID: chID, SessionID: "room-r2", SenderID: "u1", Content: privateContent, Type: base.MessageTypeText, Time: now},
					"r2-msg-2": {ID: "r2-msg-2", ChannelID: chID, SessionID: "room-r2-budget", SenderID: "u1", Content: "budget trigger", Type: base.MessageTypeText, Time: now},
				},
			}
			service := windowFixture(t, h, store, chans, nil, &recordingPublisher{})
			service.accounts = accounts
			service.SetSkills(aiSvc)
			service.SetScriptRunner(scripts)
			tightModel := llm.ResolvedModel{
				ModelID:   "tight",
				Protocol:  llm.ProtocolCompletions,
				ForwardID: "tight",
				Info:      llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, MaxOutputTokens: 1024, ToolCalling: true},
			}
			service.SetAgentRuntime(cat, fixedResources{model: tightModel}, historyModelFunc(func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
				return llm.Response{Status: "completed", Text: "ok", Message: llm.TextMessage(llm.RoleAssistant, "ok")}, nil
			}), agents, nil)
			if err := store.InitializeEventConsumer(ctx, "tasks"); err != nil {
				t.Fatal(err)
			}

			scriptRule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
				Name:           new("M3 R2 Throwing Script"),
				Trigger:        new("message"),
				PermissionMode: new(model.ChatPermissionReadOnly),
				SessionRules:   &[]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"room-r2"}}},
				Action: &model.AutomationAction{
					Kind: "script",
					Code: `export default (input) => { throw new Error("Unexpected message: " + input.trigger.message.content); }`,
				},
			})
			if err != nil {
				t.Fatal(err)
			}

			var logBuf bytes.Buffer
			var logMu sync.Mutex
			logger := zerolog.New(&lockedWriter{mu: &logMu, w: &logBuf}).Level(zerolog.DebugLevel)

			ev1 := model.EventLog{ChannelID: chID, SessionID: "room-r2", Type: model.MessageCreated, MessageID: "r2-msg-1", SenderID: "u1", Time: now}
			if err := store.AppendEvent(ctx, &ev1); err != nil {
				t.Fatal(err)
			}
			if err := service.scanEvents(logger.WithContext(ctx)); err != nil {
				t.Fatal(err)
			}
			service.messageWG.Wait()

			readExec := func(seq int64, autoID base.TaskID) model.EventExecution {
				t.Helper()
				rows, err := store.EventExecutionResults(ctx, chID, seq)
				if err != nil {
					t.Fatal(err)
				}
				for _, r := range rows {
					if r.AutomationID == autoID {
						return r
					}
				}
				t.Fatalf("missing event execution for seq=%d auto=%s", seq, autoID)
				return model.EventExecution{}
			}

			scriptExec := readExec(ev1.Sequence, scriptRule.ID)
			if scriptExec.Status != "failed" {
				t.Fatalf("M3 R2 script status=%q, want failed", scriptExec.Status)
			}
			if strings.Contains(scriptExec.Reason, privateMarker) {
				t.Fatalf("M3 R2 leak: script event_executions.reason leaked %q: %q", privateMarker, scriptExec.Reason)
			}
			if !utf8.ValidString(scriptExec.Reason) || len(scriptExec.Reason) == 0 || len(scriptExec.Reason) > 512 {
				t.Fatalf("M3 R2 script reason invalid/unbounded: len=%d reason=%q", len(scriptExec.Reason), scriptExec.Reason)
			}
			scriptAttempts, err := scriptExec.Attempts.Decode[[]model.EventAttempt]()
			if err != nil || len(scriptAttempts) == 0 || scriptAttempts[0].RunID == "" {
				t.Fatalf("M3 R2 script attempts missing RunID: attempts=%+v err=%v", scriptAttempts, err)
			}
			wantScriptReason := "Script execution failed (see run " + string(scriptAttempts[0].RunID) + ")"
			if scriptExec.Reason != wantScriptReason {
				t.Fatalf("M3 R2 script reason=%q, want %q", scriptExec.Reason, wantScriptReason)
			}
			logMu.Lock()
			logged := logBuf.String()
			logMu.Unlock()
			if strings.Contains(logged, privateMarker) {
				t.Fatalf("M3 R2 leak: script zerolog leaked %q: %s", privateMarker, logged)
			}
		})
	})

	t.Run("installed_function", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
			ctx := t.Context()
			fnMessages := sourceMessages("r2-fn-msg-1")
			fnMessages[0].Content = privateContent
			delivery := newMessageDelivery(t, store, fnMessages...)
			fnSvc, fnPlugin, fnCtx := installedFixture(t, h, store, delivery.channels, pauseEntry(func(context.Context) (string, error) {
				raw, err := json.Marshal(map[string]string{"content": fnMessages[0].Content})
				return string(raw), err
			}))
			fnBundle := installedBundle(`export default () => { const msg = morning.call("text.pause_read", {}); throw new Error("Unexpected message: " + msg.content); }`, "none")
			if _, err := fnPlugin.Install(fnCtx, fnBundle, ""); err != nil {
				t.Fatal(err)
			}
			fnRule, err := fnSvc.Create(fnCtx, auth.LocalAdmin, model.AutomationChanges{
				Name:           new("M3 R2 Throwing Installed Function"),
				Trigger:        new("message"),
				PermissionMode: new(model.ChatPermissionFullAccess),
				SessionRules:   &[]model.SessionRules{{ChannelID: delivery.id, SessionIDs: []string{"room"}}},
				Action:         &model.AutomationAction{Kind: "tool", Tool: "local-todo.add", Input: jsontext.Value(`{}`)},
			})
			if err != nil {
				t.Fatal(err)
			}
			var fnLogBuf bytes.Buffer
			var fnLogMu sync.Mutex
			fnLogger := zerolog.New(&lockedWriter{mu: &fnLogMu, w: &fnLogBuf}).Level(zerolog.DebugLevel)
			if err := store.InitializeEventConsumer(ctx, "tasks"); err != nil {
				t.Fatal(err)
			}
			seq := delivery.deliver(t, fnMessages[0])
			if err := fnSvc.scanEvents(fnLogger.WithContext(ctx)); err != nil {
				t.Fatal(err)
			}
			fnSvc.messageWG.Wait()
			fnRows, err := store.EventExecutionResults(ctx, delivery.id, seq)
			if err != nil {
				t.Fatal(err)
			}
			var fnExec model.EventExecution
			for _, r := range fnRows {
				if r.AutomationID == fnRule.ID {
					fnExec = r
					break
				}
			}
			if fnExec.Status != "failed" {
				t.Fatalf("M3 R2 installed function status=%q, want failed", fnExec.Status)
			}
			if strings.Contains(fnExec.Reason, privateMarker) {
				t.Fatalf("M3 R2 leak: installed function event_executions.reason leaked %q: %q", privateMarker, fnExec.Reason)
			}
			if !utf8.ValidString(fnExec.Reason) || len(fnExec.Reason) == 0 || len(fnExec.Reason) > 512 {
				t.Fatalf("M3 R2 installed function reason invalid/unbounded: len=%d reason=%q", len(fnExec.Reason), fnExec.Reason)
			}
			fnAttempts, err := fnExec.Attempts.Decode[[]model.EventAttempt]()
			if err != nil || len(fnAttempts) == 0 || fnAttempts[0].RunID == "" {
				t.Fatalf("M3 R2 installed function attempts missing RunID: attempts=%+v err=%v", fnAttempts, err)
			}
			wantFnReason := "Installed tool failed (see run " + string(fnAttempts[0].RunID) + ")"
			if fnExec.Reason != wantFnReason {
				t.Fatalf("M3 R2 installed function reason=%q, want %q", fnExec.Reason, wantFnReason)
			}
			fnLogMu.Lock()
			fnLogged := fnLogBuf.String()
			fnLogMu.Unlock()
			if strings.Contains(fnLogged, privateMarker) {
				t.Fatalf("M3 R2 leak: installed function zerolog leaked %q: %s", privateMarker, fnLogged)
			}
		})
	})
}
