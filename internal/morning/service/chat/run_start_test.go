package chat

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"runtime"
	"slices"
	"strings"
	"testing"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/execution"
	"github.com/vibeidle/morning/internal/morning/service/plugin"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	scriptruntime "github.com/vibeidle/morning/internal/script"
	workflowdb "github.com/vibeidle/morning/internal/workflow/db"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

type pendingRunQueue struct{ *db.Store }

func (queue pendingRunQueue) AdmitOneOff(ctx context.Context, row model.RunAssignment, bind db.BindDestinations) (model.RunAssignment, error) {
	return queue.AdmitAssignment(ctx, row, bind)
}

func TestChatReceivesRunStartReceipt(t *testing.T) {
	checkChatRunReceipt(t, "", false, false)
}

func TestChatRecoversCommittedRunReceipt(t *testing.T) {
	checkChatRunReceipt(t, "after_return", false, false)
}

func TestFastRootWakeAfterReceiptAndRestart(t *testing.T) {
	checkChatRunReceipt(t, "", true, false)
}

func TestUnannouncedRootAfterRestart(t *testing.T) {
	checkChatRunReceipt(t, "", true, true)
}

func TestRecoveredRootWakeAfterRestart(t *testing.T) {
	checkChatRunReceipt(t, "after_return", true, false)
}

func TestRecoveredHiddenRootAfterRestart(t *testing.T) {
	checkChatRunReceipt(t, "after_return", true, true)
}

func TestRootInterruptedBeforeMethodResult(t *testing.T) {
	checkChatRunReceipt(t, "before_return", true, true)
}

type stopBeforeMethodResult struct{ plugin.Runtime }

func (fault stopBeforeMethodResult) Run(ctx context.Context, req scriptruntime.Request) (scriptruntime.Result, error) {
	result, err := fault.Runtime.Run(ctx, req)
	if req.Filename == "prepare.js" && err == nil {
		runtime.Goexit()
	}
	return result, err
}

type interruptAfterAdmission struct {
	morningtool.InstalledFunctions
	output string
}

func (fault *interruptAfterAdmission) Execute(ctx context.Context, selected agenttool.ResolvedTool, args jsontext.Value) (string, error) {
	output, err := fault.InstalledFunctions.Execute(ctx, selected, args)
	if err == nil && fault.output == "" {
		fault.output = output
		runtime.Goexit()
	}
	return output, err
}

func checkChatRunReceipt(t *testing.T, stopAt string, completion, hidden bool) {
	t.Helper()
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		step := 0
		var receipt model.RunReceipt
		var received string
		admitted, reply := make(chan struct{}), make(chan struct{})
		generate := compactionModel(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			step++
			if step == 1 {
				return toolCallsResponse(llm.ToolCall{ID: "start", Name: "call", Arguments: jsontext.Value(`{"name":"notes.prepare","args":{}}`)}), nil
			}
			text := req.Messages[len(req.Messages)-1].Text()
			if hidden && step > 2 {
				return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "unexpected wake")}, nil
			}
			if step == 3 && completion {
				if !strings.Contains(text, string(receipt.RunID)) || !strings.Contains(text, "run.list") {
					t.Errorf("wake prompt %q", text)
				}
				return toolCallsResponse(catalogCall("read", "run.list", jsontext.Value(`{"runID":"`+string(receipt.RunID)+`"}`))), nil
			}
			if step == 4 && completion {
				if !strings.Contains(text, `"committed":3`) || !strings.Contains(text, "one source unavailable") {
					t.Errorf("run.list material %q", text)
				}
				return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "3 committed. One source was unavailable.")}, nil
			}
			received = text
			if stopAt == "before_return" {
				if !req.Messages[len(req.Messages)-1].IsError || !strings.Contains(text, "do not assume success or retry automatically") {
					t.Errorf("uncertain method result: %q", text)
				}
			} else if hidden {
				if text != `{"done":true}` {
					t.Errorf("tool response %q", text)
				}
			} else if err := json.Unmarshal([]byte(text), &receipt); err != nil || receipt.RunID.Validate() != nil {
				t.Errorf("Chat tool response %s: %v", text, err)
			}
			if completion {
				close(admitted)
				select {
				case <-reply:
				case <-t.Context().Done():
				}
			}
			return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "I started the two planned units.")}, nil
		})
		fixture := newTurnFixture(t, store, handle, generate)
		restartConfig := restartResources{turnResources: turnResources{fixture.service.tools}}
		fixture.service.resources = restartConfig
		catalog, library, scripts := fixture.catalog, fixture.library, fixture.engine
		var installedRuntime plugin.Runtime = scripts
		if stopAt == "before_return" {
			installedRuntime = stopBeforeMethodResult{scripts}
		}
		packages := plugin.New(store, catalog, installedRuntime, library, t.TempDir())
		packages.SetAutoApprove(true)
		scripts.SetRunStarter(packages)
		packages.SetRunAdmissions(pendingRunQueue{store})
		catalog.SetInstalledFunctions(packages)
		fault := &interruptAfterAdmission{InstalledFunctions: packages}
		if stopAt == "after_return" {
			catalog.SetInstalledFunctions(fault)
		}
		function := model.PluginTool{Script: "prepare.js", InputSchema: jsontext.Value(`{"type":"object"}`), OutputSchema: jsontext.Value(`{"type":"object"}`), Description: "Plan work"}
		worker := function
		worker.Script = "work.js"
		code := `export default ()=>morning.call("run.start",{function:"notes.work",input:{},summary:{workUnits:{total:2,meaning:"update two rows"}}})`
		bundle := model.PluginBundle{Manifest: model.PluginManifest{Name: "notes", Description: "Update fixture", Version: "1.0.0", Tools: map[string]model.PluginTool{"prepare": function, "work": worker}}, Files: map[string][]byte{"prepare.js": []byte(code), "work.js": []byte(`export default ()=>{throw Error("worker ran inside the Chat turn")}`)}}
		if completion {
			leaf := worker
			leaf.Script = "leaf.js"
			bundle.Manifest.Tools["leaf"] = leaf
			bundle.Files["work.js"] = []byte(strings.Replace(code, "notes.work", "notes.leaf", 1))
			bundle.Files["leaf.js"] = []byte(`export default ()=>({done:true})`)
		}
		if hidden {
			bundle.Files["prepare.js"] = []byte(strings.Replace(code, `()=>`, `()=>{`, 1) + `;return {done:true}}`)
		}
		ctx := morningtool.WithAccess(t.Context(), morningtool.Access{Subject: fixture.subject, Management: true})
		if _, err := packages.Install(ctx, bundle, ""); err != nil {
			t.Fatal(err)
		}
		fixture.service.SetCatalog(catalog)
		fixture.service.settings = turnSettings{`{"permissionMode":"full_access","maxSteps":3,"timeoutSeconds":60}`}
		records := workflowdb.New(handle)
		executions := execution.New(store, records, nil, fixture.agents)
		if completion {
			if err := records.Migrate(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := fixture.service.tools.Register(morningtool.AutomationEntries(fixture.service.accounts, nil, executions)...); err != nil {
				t.Fatal(err)
			}
			fixture.service.settings = turnSettings{`{"permissionMode":"full_access","maxSteps":3,"timeoutSeconds":60}`}
			fixture.service.runs = executions
		}
		turn, err := fixture.service.Start(t.Context(), fixture.subject, fixture.ref, model.OutboxContentItem{Type: "text", Content: "Start the update."}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if completion {
			if stopAt != "" {
				fixture.wait(t, turn)
				restarted := rebuildChat(t, fixture, handle, fixture.service.accounts, restartConfig, generate)
				restarted.runs = executions
				if err := restarted.RecoverTurns(ctx); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case <-admitted:
			case <-t.Context().Done():
				t.Fatal(t.Context().Err())
			}
			rootID := receipt.RunID
			if hidden {
				var assignment model.RunAssignment
				if err := handle.Read().First(&assignment).Error; err != nil {
					t.Fatal(err)
				}
				rootID = assignment.ID
			}
			root, err := store.ClaimRun(ctx, string(rootID))
			if err != nil {
				t.Fatal(err)
			}
			cfg, err := root.Config.Decode[model.RunConfig]()
			if err != nil {
				t.Fatal(err)
			}
			result, err := packages.Run(morningtool.WithAccess(ctx, morningtool.Access{Subject: fixture.subject, ExecutionID: string(root.ID), ParentRunID: root.ID, ParentOneOff: cfg.OneOff}), *cfg.Plugin, cfg.Invocation)
			if err != nil {
				t.Fatal(err)
			}
			var child model.RunReceipt
			if err := json.Unmarshal(result.Output, &child); err != nil {
				t.Fatal(err)
			}
			leaf, err := store.ClaimRun(ctx, string(child.RunID))
			if err != nil {
				t.Fatal(err)
			}
			for _, assignment := range []model.RunAssignment{leaf, root} {
				run := assignment.Run()
				run.Status, run.StartedAt = "running", assignment.ClaimedAt
				if err := records.CreateRun(ctx, run); err != nil {
					t.Fatal(err)
				}
				output := workflowdb.NewContent(run.ID, "json", `{"committed":3,"limitation":"one source unavailable"}`)
				if err := records.FinishRun(ctx, run.ID, "partial", "", &output); err != nil {
					t.Fatal(err)
				}
				if err := store.SettleAssignment(ctx, run.ID, "partial", "", output.CreatedAt, output.ID, true); err != nil {
					t.Fatal(err)
				}
			}
			if err := fixture.service.reconcileRunWakes(ctx); err != nil {
				t.Fatal(err)
			}
			if rows := fixture.messages(t); len(rows) != 2 {
				t.Fatalf("fast completion interrupted initiating turn: %+v", rows)
			}
			close(reply)
			fixture.wait(t, turn)
			if stopAt == "after_return" && received != fault.output {
				t.Errorf("model received %q after recovery, method returned %q", received, fault.output)
			}
			announced, err := store.ChatMessage(ctx, fixture.ref.SessionID, turn.MessageID)
			if err != nil {
				t.Fatal(err)
			}
			payload := turnOf(t, announced)
			if hidden && len(payload.RunIDs) != 0 || !hidden && !slices.Equal(payload.RunIDs, []base.RunID{rootID}) {
				t.Errorf("announcing message has runIDs=%v (hidden=%v)", payload.RunIDs, hidden)
			}
			other, err := fixture.service.CreateSession(ctx, fixture.subject, "Y")
			if err != nil {
				t.Fatal(err)
			}
			restarted := rebuildChat(t, fixture, handle, fixture.service.accounts, restartConfig, generate)
			if err := restarted.RecoverTurns(ctx); err != nil {
				t.Fatal(err)
			}
			if hidden {
				restarted.runs = executions
				if err := restarted.reconcileRunWakes(ctx); err != nil {
					t.Fatal(err)
				}
				if active := restarted.activeTurn(fixture.ref); active != nil {
					if err := fixture.agents.Wait(ctx, active.handle); err != nil {
						t.Fatal(err)
					}
				}
				if rows := fixture.messages(t); len(rows) != 2 {
					t.Fatalf("unannounced Run started a wake: %d messages, last reply %q", len(rows), rows[len(rows)-1].Content)
				}
				if _, err := store.ChatRunDelivery(ctx, fixture.ref.SessionID, rootID); !errors.Is(err, errors.ErrNotFound) {
					t.Fatalf("admission alone reserved a delivery: %v", err)
				}
				if err := handle.Write().Create(&model.ChatRunDelivery{SessionID: fixture.ref.SessionID, RunID: rootID, Status: "pending"}).Error; err != nil {
					t.Fatal(err)
				}
				if err := restarted.reconcileRunWakes(ctx); err != nil {
					t.Fatal(err)
				}
				saved, err := store.ChatRunDelivery(ctx, fixture.ref.SessionID, rootID)
				if err != nil || saved.Status != "undeliverable" || len(fixture.messages(t)) != 2 {
					t.Fatalf("preexisting unconfirmed delivery=%s: %v", saved.Status, err)
				}
				return
			}
			if err := restarted.Listen(ctx, restarted.events, executions); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(restarted.Close)
			rows := settled(t, fixture, 4)
			if active := restarted.activeTurn(fixture.ref); active != nil {
				if err := fixture.agents.Wait(ctx, active.handle); err != nil {
					t.Fatal(err)
				}
			}
			for _, id := range []base.RunID{child.RunID, root.ID, root.ID} {
				if err := restarted.receiveRunFinished(ctx, runFinished(t, id, "failed", model.RunOrigin{Kind: model.RunOriginChat, SessionID: other.ID})); err != nil {
					t.Fatal(err)
				}
			}
			wrong, err := restarted.Messages(ctx, model.MessageQuery{SessionID: other.ID, Limit: 10})
			if err != nil || len(wrong.Items) != 0 || len(fixture.messages(t)) != 4 || step != 4 || rows[1].Content != "I started the two planned units." || rows[2].SenderID != "system" || !strings.Contains(rows[2].Content, string(root.ID)) || rows[3].Content != "3 committed. One source was unavailable." {
				t.Fatalf("root/child wakes: %+v, other %+v, calls %d: %v", rows, wrong, step, err)
			}
			return
		}
		if err := fixture.service.Wait(t.Context(), turn.AgentSessionID, turn.InputEntryID); err != nil {
			t.Fatal(err)
		}
		if stopAt == "after_return" {
			var committed model.RunReceipt
			if err := json.Unmarshal([]byte(fault.output), &committed); err != nil || step != 1 {
				t.Fatalf("before recovery: step %d, receipt %q: %v", step, fault.output, err)
			}
			if _, err := store.Assignment(t.Context(), committed.RunID); err != nil {
				t.Fatal(err)
			}
			restarted := rebuildChat(t, fixture, handle, fixture.service.accounts, restartConfig, generate)
			if err := restarted.RecoverTurns(t.Context()); err != nil {
				t.Fatal(err)
			}
			fixture.wait(t, turn)
			var count int64
			if err := handle.Read().Model(&model.RunAssignment{}).Count(&count).Error; err != nil || count != 1 || received != fault.output {
				t.Fatalf("recovered %d assignments, model saw %q, original %q: %v", count, received, fault.output, err)
			}
		}
		row, err := store.Assignment(t.Context(), receipt.RunID)
		if err != nil || row.Status != "queued" || step != 2 {
			t.Fatalf("Chat ended with Run %s, status %s, %d model calls: %v", receipt.RunID, row.Status, step, err)
		}
		entry, err := fixture.agents.Store().Entry(t.Context(), base.AgentEntryID(row.RequestKey))
		if err != nil || entry.SessionID != turn.AgentSessionID {
			t.Fatalf("original Chat tool entry: %+v, %v", entry, err)
		}
		announced, err := store.ChatMessage(ctx, fixture.ref.SessionID, turn.MessageID)
		if err != nil {
			t.Fatal(err)
		}
		payload, err := announced.Payload.Decode[model.BuiltinMessageData]()
		if err != nil || !slices.Equal(payload.RunIDs, []base.RunID{receipt.RunID}) {
			t.Fatalf("admission reply runIDs=%v, want %s: %v", payload.RunIDs, receipt.RunID, err)
		}
		var summary struct {
			WorkUnits struct {
				Total int `json:"total"`
			} `json:"workUnits"`
		}
		if err := json.Unmarshal(receipt.Summary, &summary); err != nil || summary.WorkUnits.Total != 2 {
			t.Fatalf("Chat summary %s: %v", receipt.Summary, err)
		}
	})
}
