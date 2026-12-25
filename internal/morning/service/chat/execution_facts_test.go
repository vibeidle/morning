package chat

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/plugin"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	runtime "github.com/vibeidle/morning/internal/script"
	scriptmodel "github.com/vibeidle/morning/internal/script/model"
	"github.com/vibeidle/morning/pkg/database"
)

func installChatRuntime(t *testing.T, fixture *turnFixture, _ *database.Handle, directory string) (*plugin.Service, *morningtool.Catalog) {
	t.Helper()
	packages := plugin.New(fixture.store, fixture.catalog, fixture.engine, fixture.library, directory)
	packages.SetAutoApprove(true)
	t.Cleanup(packages.Close)
	fixture.catalog.SetInstalledFunctions(packages)
	return packages, fixture.catalog
}

func TestFailedExecuteKeepsOriginalReceipt(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		step := 0
		fixture := newTurnFixture(t, store, handle, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			step++
			if step == 1 {
				return toolCallsResponse(llm.ToolCall{ID: "write", Name: "execute", Arguments: jsontext.Value(`{"code":"export default () => { morning.call('doc.write',{path:'/data/note.md',content:'survives',requestID:morning.requestID()}); throw Error('after commit') }"}`)}), nil
			}
			return llm.Response{Status: "completed", Text: "Script wrote the note before failing.", Message: llm.TextMessage(llm.RoleAssistant, "Script wrote the note before failing.")}, nil
		})
		_, catalog := installChatRuntime(t, fixture, handle, t.TempDir())
		fixture.service.settings = turnSettings{`{"maxSteps":3}`}
		var live model.Submessage
		turn, err := fixture.service.Start(t.Context(), fixture.subject, fixture.ref, model.OutboxContentItem{Type: base.MessageTypeText, Content: "Save the note"}, func(event model.ChatEvent) {
			if block := event.Submessage; block != nil && block.Type == model.SubmessageTypeTool {
				live = *block
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		fixture.wait(t, turn)
		ctx := morningtool.WithAccess(t.Context(), morningtool.Access{Subject: fixture.subject, Management: true})
		file, err := catalog.Call(ctx, "doc.read", "", jsontext.Value(`{"path":"/data/note.md"}`))
		if err != nil || !strings.Contains(file, "survives") {
			t.Fatal("committed note missing", file, err)
		}
		var toolBlocks []model.Submessage
		for _, block := range turnBlocks(t, store, fixture.ref, turn.MessageID).Items {
			if block.Type == model.SubmessageTypeTool {
				toolBlocks = append(toolBlocks, block)
			}
		}
		if len(toolBlocks) != 1 || toolBlocks[0].ID != live.ID {
			t.Fatalf("expected the live tool block in history: %+v, live %s", toolBlocks, live.ID)
		}
		var original, receiptID string
		for name, block := range map[string]model.Submessage{"live": live, "rebuilt": toolBlocks[0]} {
			data, err := block.DecodeSubmessageData()
			if err != nil || block.Status != model.MessageStatusFailed || !strings.Contains(data.Error, "after commit") {
				t.Errorf("%s: status=%s error=%q: %v", name, block.Status, data.Error, err)
			}
			var receipt runtime.Result
			if err := json.Unmarshal([]byte(data.Output), &receipt); err != nil || receipt.ReceiptID == "" || !receipt.WriteAttempted {
				t.Errorf("%s: not an execution receipt: %q (%v)", name, data.Output, err)
				continue
			}
			if original != "" && data.Output != original {
				t.Errorf("live and rebuilt receipts differ: %q != %q", data.Output, original)
			}
			original, receiptID = data.Output, receipt.ReceiptID
		}
		if t.Failed() {
			return
		}
		out, err := catalog.Call(ctx, "system.audit", "", jsontext.Value(fmt.Sprintf(`{"kind":"script_receipt","id":%q}`, receiptID)))
		var records []scriptmodel.Record
		if err != nil || json.Unmarshal([]byte(out), &records) != nil || len(records) != 2 || records[1].ParentID != receiptID || records[1].Name != "doc.write" || records[1].Status != "succeeded" {
			t.Fatal("cannot trace the original write", out, err)
		}
		var write model.WorkspaceWriteResult
		if err := json.Unmarshal([]byte(records[1].Output), &write); err != nil || write.RequestID == "" || write.Status != "committed" {
			t.Fatal("missing child write receipt", records[1].Output, err)
		}
	})
}

func TestChatReopensOriginalInstalledExecution(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		const arguments = `{"table":{"path":"/Plugins/retention/needs.data"}}`
		const purpose = "Inspect retention requests"
		step := 0
		fixture := newTurnFixture(t, store, handle, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			step++
			removed := strings.Contains(req.Messages[len(req.Messages)-1].Text(), "Plugin entry removed: retention.scan")
			if !strings.Contains(req.Instructions, purpose) || (step > 3) != removed {
				t.Errorf("turn %d: wrong executable purpose in prompt or delta", step)
			}
			switch step {
			case 1:
				return toolCallsResponse(llm.ToolCall{ID: "direct", Name: "call", Arguments: jsontext.Value(`{"name":"retention.scan","args":` + arguments + `}`)}), nil
			case 2:
				return toolCallsResponse(llm.ToolCall{ID: "nested", Name: "execute", Arguments: jsontext.Value(`{"code":"export default args=>{morning.call('retention.scan',args);return 42}","input":` + arguments + `}`)}), nil
			default:
				return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "Finished.")}, nil
			}
		})
		packages, catalog := installChatRuntime(t, fixture, handle, t.TempDir())
		fixture.service.settings = turnSettings{`{"permissionMode":"full_access","maxSteps":4,"timeoutSeconds":60}`}
		fn := model.PluginTool{Description: purpose, ChatEntry: purpose, Script: "scan.js", Parameters: map[string]string{"table": "table"}, InputSchema: jsontext.Value(`{"type":"object","required":["table"]}`), OutputSchema: jsontext.Value(`{"type":"object"}`)}
		bundle := model.PluginBundle{Manifest: model.PluginManifest{Name: "retention", Version: "1.0.0", Description: "Retention scanner", Permissions: []string{model.PluginPermLibraryRead, model.PluginPermLibraryWrite}, Tools: map[string]model.PluginTool{"scan": fn}, Templates: []string{"needs.data"}}, Files: map[string][]byte{"needs.data": []byte(`{"name":"Needs","fields":[{"name":"need","kind":"text","primary":true}],"initialView":{"name":"List","fieldOrder":["need"]}}`), "scan.js": []byte(`export default input=>{const table=input.table.ref.nodeID;const first=morning.call('table.upsert',{table,requestID:morning.context.requestID,rows:[{need:'support'}]}).items[0];return morning.call('table.batch',{requestID:morning.requestID(),items:[{kind:'checkRow',table,row:first.rowID,etag:first.etag},{kind:'insert',table,rows:[{need:'temporary'}],refs:['tmp']},{kind:'delete',table,rows:[{row:{batchRef:'tmp'}}]}]})}`)}}
		ctx := morningtool.WithAccess(t.Context(), morningtool.Access{Subject: fixture.subject, Management: true})
		if _, err := packages.Install(ctx, bundle, ""); err != nil {
			t.Fatal(err)
		}
		turn := fixture.send(t, "Inspect the selected table directly and inside a script.")
		fixture.wait(t, turn)
		bundle.Files["scan.js"] = []byte(`export default ()=>({different:true})`)
		if _, err := packages.Install(ctx, bundle, ""); err != nil {
			t.Fatal(err)
		}
		if err := packages.SetEnabled(ctx, "retention", false); err != nil {
			t.Fatal(err)
		}
		fixture.wait(t, fixture.send(t, "Which entries are installed now?"))
		page, err := store.Submessages(ctx, model.SubmessageQuery{SessionID: fixture.ref.SessionID, MessageID: turn.MessageID})
		if err != nil {
			t.Fatal(err)
		}
		var direct, nested model.SubmessageData
		for _, block := range page.Items {
			data, err := block.DecodeSubmessageData()
			if err != nil {
				t.Fatal(err)
			}
			switch data.Name {
			case "retention.scan":
				direct = data
			case "execute":
				nested = data
			}
		}
		var receipt model.WorkspaceWriteResult
		if direct.ScriptReceiptID == "" || json.Unmarshal([]byte(direct.Output), &receipt) != nil || receipt.Status != "committed" || len(receipt.Items) != 3 || receipt.Items[0].Action != "checkRow" || receipt.Items[0].Status != "unchanged" || receipt.Items[0].RowID == "" || receipt.Items[1].RowID == "" || receipt.Items[1].RowID != receipt.Items[2].RowID || receipt.Items[2].Action != "delete" {
			t.Fatalf("reopened original result: %s, ID %s", direct.Output, direct.ScriptReceiptID)
		}
		if len(direct.Targets) != 2 || direct.Targets[0].Ref.NodeID != receipt.Items[0].NodeID || direct.Targets[1].Ref.AdmissionPath != "/Plugins/retention" || direct.Targets[1].Ref.NodeID == "" || direct.Targets[0].RowID != "" || direct.Targets[0].Ref.RowID != "" || direct.Targets[1].RowID != "" || direct.Targets[1].Ref.RowID != "" {
			t.Fatalf("selected Chat targets must not include checked or deleted rows: %+v", direct.Targets)
		}
		var root struct {
			ReceiptID string `json:"receiptID"`
			Output    int    `json:"output"`
		}
		if json.Unmarshal([]byte(nested.Output), &root) != nil || root.Output != 42 || root.ReceiptID == direct.ScriptReceiptID || nested.ScriptReceiptID != "" {
			t.Fatalf("nested execution returned %s", nested.Output)
		}
		for _, id := range []string{direct.ScriptReceiptID, root.ReceiptID} {
			out, err := catalog.Call(ctx, "system.audit", "", jsontext.Value(fmt.Sprintf(`{"kind":"script_receipt","id":%q}`, id)))
			var tree []scriptmodel.Record
			if err != nil || json.Unmarshal([]byte(out), &tree) != nil {
				t.Fatal(id, err)
			}
			parent := ""
			proof := ""
			for _, record := range tree {
				if record.RootID != id {
					t.Fatal("wrong tree", record.ID)
				}
				if len(record.Targets) > 0 {
					var targets []model.ExecutionTarget
					if json.Unmarshal(record.Targets, &targets) != nil || !slices.Equal(targets, direct.Targets) {
						t.Fatal("wrong bound context", record.Targets)
					}
					parent = record.ID
				}
				if record.Name == "table.batch" {
					proof = record.ParentID
					if id == direct.ScriptReceiptID {
						var original model.WorkspaceWriteResult
						if json.Unmarshal([]byte(record.Output), &original) != nil || original.RequestID != receipt.RequestID {
							t.Fatal("unrelated write receipt", record.Output)
						}
					}
				}
			}
			if proof == "" || parent != proof || id == root.ReceiptID && parent == id {
				t.Fatalf("misattributed child %s, owner %s, root %s", proof, parent, id)
			}
		}
	})
}

func TestChatPromptIsolatesInvalidDevDeclaration(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		fixture := newTurnFixture(t, store, handle, echoPromptEntries("control.read", "draft.read"))
		packages, _ := installChatRuntime(t, fixture, handle, t.TempDir())
		fixture.service.SetAgentHooks(packages.AgentHooks)
		ctx := morningtool.WithAccess(t.Context(), morningtool.Access{Subject: fixture.subject, Management: true})
		installPromptControl(t, ctx, packages)
		directory := t.TempDir()
		manifest := filepath.Join(directory, "plugin.json")
		const valid = `{"name":"draft","version":"1.0.0","description":"Draft plugin","tools":{"read":{"script":"read.js","description":"Read a draft","chatEntry":"Read the draft","inputSchema":{"type":"object"},"outputSchema":true,"readOnly":true}}}`
		if err := os.WriteFile(manifest, []byte(valid), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(directory, "read.js"), []byte(`export default () => 1`), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := packages.Install(ctx, model.PluginBundle{}, directory); err != nil {
			t.Fatal(err)
		}
		for _, item := range []struct{ manifest, entries string }{
			{valid, "control.read, draft.read"},
			{`{"name":"draft",`, "control.read"},
			{strings.Replace(valid, "read.js", "missing.js", 1), "control.read"},
		} {
			if err := os.WriteFile(manifest, []byte(item.manifest), 0600); err != nil {
				t.Fatal(err)
			}
			fixture.checkPromptEntries(t, model.MessageStatusSucceeded, item.entries)
		}
	})
}
