package task

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/agent"
	agentdb "github.com/vibeidle/morning/internal/agent/db"
	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelclient"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/admin"
	"github.com/vibeidle/morning/internal/morning/service/ai"
	"github.com/vibeidle/morning/internal/morning/service/apikey"
	"github.com/vibeidle/morning/internal/morning/service/execution"
	"github.com/vibeidle/morning/internal/morning/service/outbox"
	scriptservice "github.com/vibeidle/morning/internal/morning/service/script"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	scriptdb "github.com/vibeidle/morning/internal/script/db"
	workflowmodel "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
)

// TestScenarioADebouncedScriptEndToEnd verifies the full Scenario A (soul-api replacement) journey
// across both SQLite and PostgreSQL 18:
// 3 rapid messages coalesced by real debounceSeconds into 1 Run -> message-triggered script ->
// Promise.all two parallel:true LLM calls -> outbox.draft -> auto-mkdir table.create & table.upsert ->
// automation.save(op:"upsert", dedupKey, trigger:"once", scriptPath) -> morning.log ->
// complete timeline on GET /api/v1/runs/{runID}/trace.
func TestScenarioADebouncedScriptEndToEnd(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		now := time.Now().UTC().Truncate(time.Second)

		msgs := []channelclient.MessageResp{
			{ID: "vip-msg-1", SessionID: "vip-room", SenderID: "customer_a", Type: "text", Content: "Hi, checking on our renewal", Time: now},
			{ID: "vip-msg-2", SessionID: "vip-room", SenderID: "customer_a", Type: "text", Content: "Also need seat expansion quote", Time: now.Add(time.Second)},
			{ID: "vip-msg-3", SessionID: "vip-room", SenderID: "customer_a", Type: "text", Content: "Please reply before Friday", Time: now.Add(2 * time.Second)},
		}
		delivery := newMessageDelivery(t, store, msgs...)

		agentStore := agentdb.New(h)
		if err := agentStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		agents := agent.NewService(agentStore)
		t.Cleanup(agents.Close)

		scriptStore := scriptdb.New(h)
		if err := scriptStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}

		keys := apikey.New(store)
		accounts, err := admin.New(ctx, store, nil, keys, "", "")
		if err != nil {
			t.Fatal(err)
		}

		outboxSvc := outbox.New(store, nil, time.Second, delivery.hub)
		outboxSvc.SetAccounts(accounts)

		service := windowFixture(t, h, store, delivery.channels, nil, &recordingPublisher{})
		service.accounts = accounts

		ws := workspace.New(store, nil)
		if err := ws.Initialize(ctx); err != nil {
			t.Fatal(err)
		}
		adminCtx := auth.WithPrincipal(ctx, &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})

		registry, err := agenttool.NewRegistry(morningtool.WorkspaceEntries(accounts, ws))
		if err != nil {
			t.Fatal(err)
		}
		execSvc := execution.New(store, service.records, service.engine, agents)
		execSvc.SetScriptStore(scriptStore)
		if err := registry.Register(morningtool.AutomationEntries(accounts, service, execSvc)...); err != nil {
			t.Fatal(err)
		}
		if err := registry.Register(morningtool.OutboxEntries(accounts, outboxSvc, testOutboxChannels{})...); err != nil {
			t.Fatal(err)
		}
		aiSvc := ai.New(store, nil, registry, nil)
		catalog := morningtool.NewCatalog(accounts, aiSvc, registry, nil)
		if err := registry.Register(catalog.Entries()...); err != nil {
			t.Fatal(err)
		}
		seedCtx := morningtool.WithAccess(ctx, morningtool.Access{Subject: auth.LocalAdmin, Management: true})
		coldPingDoc, err := json.Marshal(map[string]any{
			"path":    "/scripts/cold_ping",
			"content": "# VIP Cold Ping\n\n```ts\nexport default (input) => ({ reminded: true, source: input })\n```\n",
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := catalog.Call(seedCtx, "doc.write", "", coldPingDoc); err != nil {
			t.Fatalf("seed /scripts/cold_ping: %v", err)
		}

		var mu sync.Mutex
		var llmPrompts []string
		fixedModel := llm.ResolvedModel{
			ModelID:   "fixture",
			Protocol:  "openai-responses",
			ForwardID: "fixture",
			Info:      llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, ToolCalling: true},
		}
		modelFn := historyModelFunc(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			prompt := req.Messages[0].Parts[0].Text
			mu.Lock()
			llmPrompts = append(llmPrompts, prompt)
			mu.Unlock()
			txt := "ans:" + prompt
			return llm.Response{
				Status:  "completed",
				Text:    txt,
				Message: llm.TextMessage(llm.RoleAssistant, txt),
				Usage:   &llm.Usage{Input: 12, Output: 6, Total: 18},
			}, nil
		})

		scripts := scriptservice.New(catalog, fixedResources{model: fixedModel}, modelFn, agents, scriptStore)
		t.Cleanup(scripts.Close)
		scripts.SetTables(ws)
		if err := registry.Register(scripts.Entries()...); err != nil {
			t.Fatal(err)
		}
		service.SetScriptRunner(scripts)

		futureAt := time.Now().Add(4 * time.Hour).UTC().Format(time.RFC3339)
		const tablePath = "/collections/vip/followup/state"
		const dedupKey = "scenario-a:vip-room"
		scriptCode := `export default async (input) => {
			const msg = input.trigger.message;
			morning.log("scenario_a_start", { messageID: msg.id, sessionID: msg.sessionID });
			const [intent, tone] = await Promise.all([
				morning.llm.generate({ parallel: true, prompt: "intent:" + msg.id }),
				morning.llm.generate({ parallel: true, prompt: "tone:" + msg.id }),
			]);
			const draft = morning.call("outbox.draft", {
				to: [{ channelID: msg.channelID, sessionID: msg.sessionID }],
				text: intent.text + " | " + tone.text,
				reason: "vip-renewal-followup",
			});
			morning.call("table.create", {
				table: input.tablePath,
				fields: [
					{ name: "Session", kind: "text", primary: true },
					{ name: "LastMessageID", kind: "text" },
					{ name: "DraftID", kind: "text" },
				],
			});
			const upserted = morning.call("table.upsert", {
				table: input.tablePath,
				rows: [{ Session: msg.sessionID, LastMessageID: msg.id, DraftID: draft.outboxID }],
			});
			const timer = morning.call("automation.save", {
				op: "upsert",
				dedupKey: input.dedupKey,
				name: "VIP cold ping",
				trigger: "once",
				at: input.futureAt,
				action: { kind: "script", scriptPath: "/scripts/cold_ping" },
			});
			morning.log("scenario_a_done", { draftID: draft.outboxID, timerID: timer.id, tableStatus: upserted.status });
			return {
				triggerMessageID: msg.id,
				intent: intent.text,
				tone: tone.text,
				draftID: draft.outboxID,
				timerID: timer.id,
			};
		}`

		inputJSON, err := json.Marshal(map[string]any{
			"tablePath": tablePath,
			"dedupKey":  dedupKey,
			"futureAt":  futureAt,
		})
		if err != nil {
			t.Fatal(err)
		}

		rule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:            new("Scenario A VIP followup"),
			Trigger:         new("message"),
			DebounceSeconds: new(int64(1)),
			PermissionMode:  new(model.ChatPermissionFullAccess),
			SessionRules:    &[]model.SessionRules{{ChannelID: delivery.id, SessionIDs: []string{"vip-room"}}},
			Action:          &model.AutomationAction{Kind: "script", Code: scriptCode, Input: inputJSON},
		})
		if err != nil {
			t.Fatalf("create scenario A rule: %v", err)
		}

		delivery.listen(t, service)

		for i, m := range msgs {
			delivery.deliver(t, m)
			if i < len(msgs)-1 {
				time.Sleep(150 * time.Millisecond)
			}
		}

		deadline := time.Now().Add(15 * time.Second)
		var runs []workflowmodel.Run
		for time.Now().Before(deadline) {
			runs, err = service.records.Runs(ctx, workflowmodel.RunFilter{AutomationID: string(rule.ID)}, "", "", 10)
			if err != nil {
				t.Fatal(err)
			}
			if len(runs) > 0 && runs[0].Status != "running" && runs[0].Status != "pending" {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if len(runs) != 1 {
			t.Fatalf("expected exactly 1 debounced Run for 3 rapid messages, got %d (%+v)", len(runs), runs)
		}
		run := runs[0]
		if run.Status != "succeeded" {
			var cfg model.RunConfig
			_ = json.Unmarshal(run.Config.Bytes(), &cfg)
			recs, _ := scriptStore.RecordsByRoot(ctx, cfg.ScriptReceiptID)
			t.Fatalf("scenario A run status = %q err = %q records = %+v", run.Status, run.Error, recs)
		}

		content, err := service.records.Content(ctx, run.ResultContentID)
		if err != nil {
			t.Fatal(err)
		}
		var out struct {
			TriggerMessageID string `json:"triggerMessageID"`
			Intent           string `json:"intent"`
			Tone             string `json:"tone"`
			DraftID          string `json:"draftID"`
			TimerID          string `json:"timerID"`
		}
		if err := json.Unmarshal([]byte(content.Data), &out); err != nil {
			t.Fatalf("unmarshal run output %q: %v", content.Data, err)
		}
		if out.TriggerMessageID != "vip-msg-3" {
			t.Fatalf("triggerMessageID = %q, want vip-msg-3", out.TriggerMessageID)
		}
		if out.Intent != "ans:intent:vip-msg-3" || out.Tone != "ans:tone:vip-msg-3" {
			t.Fatalf("unexpected parallel LLM outputs: %+v", out)
		}
		if out.DraftID == "" || out.TimerID == "" {
			t.Fatalf("missing draftID or timerID in output: %+v", out)
		}
		mu.Lock()
		gotPrompts := len(llmPrompts)
		mu.Unlock()
		if gotPrompts != 2 {
			t.Fatalf("expected 2 parallel LLM prompts, got %d", gotPrompts)
		}

		draftRow, err := store.OutboxTask(ctx, out.DraftID)
		if err != nil || draftRow.Status != model.OutboxStatusDraft {
			t.Fatalf("unexpected outbox draft: %+v err=%v", draftRow, err)
		}
		candidates, err := store.OutboxCandidates(ctx, out.DraftID)
		if err != nil || len(candidates) != 1 || !strings.Contains(string(candidates[0].Contents.Bytes()), "ans:intent:vip-msg-3") {
			t.Fatalf("unexpected outbox draft candidates: %+v err=%v", candidates, err)
		}

		targetRaw, _ := json.Marshal(tablePath)
		rowsPage, err := ws.Rows(adminCtx, targetRaw, jsontext.Value(`{"limit":10}`))
		if err != nil || len(rowsPage.Items) != 1 {
			t.Fatalf("expected 1 row in auto-created table %s, got %+v err=%v", tablePath, rowsPage, err)
		}

		timerRow, err := store.AutomationByDedupKey(ctx, dedupKey)
		if err != nil || timerRow.Trigger != "once" {
			t.Fatalf("expected upserted once timer by dedupKey, got %+v err=%v", timerRow, err)
		}
		var timerAction model.AutomationAction
		if err := json.Unmarshal(timerRow.Action.Bytes(), &timerAction); err != nil {
			t.Fatalf("decode timer action: %v", err)
		}
		if timerAction.Kind != "script" || timerAction.ScriptPath != "/scripts/cold_ping" {
			t.Fatalf("timer action = %+v, want kind=script scriptPath=/scripts/cold_ping", timerAction)
		}

		traceHandler := newRunTraceHandler(t, accounts, keys, delivery.channels, execSvc)
		traceResp := fetchRunTrace(t, traceHandler, run.ID)
		if traceResp.Run.Status != "succeeded" {
			t.Fatalf("trace run status = %q, want succeeded", traceResp.Run.Status)
		}
		nodeCounts := map[string]int{}
		for _, node := range traceResp.Timeline {
			nodeCounts[node.Name]++
		}
		for wantName, wantCount := range map[string]int{
			"log":             2,
			"llm.generate":    2,
			"outbox.draft":    1,
			"table.create":    1,
			"table.upsert":    1,
			"automation.save": 1,
		} {
			if nodeCounts[wantName] != wantCount {
				t.Fatalf("trace timeline node %q count = %d, want %d (all counts: %+v)", wantName, nodeCounts[wantName], wantCount, nodeCounts)
			}
		}

		time.Sleep(250 * time.Millisecond)
		runsAfter, err := service.records.Runs(ctx, workflowmodel.RunFilter{AutomationID: string(rule.ID)}, "", "", 10)
		if err != nil || len(runsAfter) != 1 {
			t.Fatalf("expected 1 total debounced run, got %d (%v)", len(runsAfter), err)
		}
	})
}
