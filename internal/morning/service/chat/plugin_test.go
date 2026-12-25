package chat

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/plugin"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
)

func TestChatCreatesValidatesInstallsAndCallsPlugin(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		bundle := model.PluginBundle{Manifest: model.PluginManifest{Name: "local-todo", Version: "1.0.0", Permissions: []string{model.PluginPermLibraryRead, model.PluginPermLibraryWrite}, Description: "Todo package", Templates: []string{"items.data"}, Tools: map[string]model.PluginTool{"add": {Description: "Add one todo", Script: "add.js", InputSchema: jsontext.Value(`{"type":"object","required":["text"],"properties":{"text":{"type":"string"}}}`), OutputSchema: jsontext.Value(`{"type":"object"}`)}}}, Files: map[string][]byte{"items.data": []byte(`{"name":"Items","fields":[{"name":"text","kind":"text","primary":true}]}`), "add.js": []byte(`export default input => {const path="/Plugins/local-todo/items.data";return morning.call("table.upsert",{table:path,requestID:morning.context.requestID,rows:[{text:input.text}]})}`)}}
		args, err := json.Marshal(struct {
			Bundle model.PluginBundle `json:"bundle"`
		}{bundle})
		packageArgs := func(op string) jsontext.Value {
			return jsontext.Value(`{"op":"` + op + `",` + string(args[1:]))
		}
		if err != nil {
			t.Fatal(err)
		}
		dispatch := func(name string, input jsontext.Value) llm.Response {
			raw, err := json.Marshal(struct {
				Name string         `json:"name"`
				Args jsontext.Value `json:"args"`
			}{name, input})
			if err != nil {
				t.Fatal(err)
			}
			return toolCallsResponse(llm.ToolCall{ID: name, Name: "call", Arguments: raw})
		}
		phase := 0
		f := newTurnFixture(t, store, h, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			if len(req.Tools) == 0 {
				const summary = "The todo plugin was validated and installed. Continue discovery."
				return llm.Response{Text: summary, Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, summary)}, nil
			}
			phase++
			switch phase {
			case 1:
				return toolCallsResponse(llm.ToolCall{ID: "discover-package", Name: "search", Arguments: jsontext.Value(`{"q":"validate plugin"}`)}), nil
			case 2:
				return dispatch("plugin.install", packageArgs("validate")), nil
			case 3:
				if !strings.Contains(req.Messages[len(req.Messages)-1].Text(), `"valid":true`) {
					t.Error("Chat package validation did not succeed")
				}
				return dispatch("plugin.install", packageArgs("install")), nil
			case 4:
				return toolCallsResponse(llm.ToolCall{ID: "discover-installed", Name: "search", Arguments: jsontext.Value(`{"q":"local-todo"}`)}), nil
			case 5:
				if !strings.Contains(req.Messages[len(req.Messages)-1].Text(), "local-todo.add") {
					t.Errorf("Chat could not discover the installed function: %s", req.Messages[len(req.Messages)-1].Text())
				}
				return dispatch("local-todo.add", jsontext.Value(`{"text":"created from Chat"}`)), nil
			default:
				if !strings.Contains(req.Messages[len(req.Messages)-1].Text(), `"committed"`) {
					t.Error("Chat did not receive the real write receipt")
				}
				return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "Todo saved.")}, nil
			}
		})
		w, catalog, runtime := f.library, f.catalog, f.engine
		packages := plugin.New(store, catalog, runtime, w, t.TempDir())
		catalog.SetInstalledFunctions(packages)
		if err := f.service.tools.Register(packages.Entries()...); err != nil {
			t.Fatal(err)
		}
		f.service.settings = turnSettings{`{"permissionMode":"full_access","maxSteps":8,"timeoutSeconds":10}`}
		execution, err := f.service.Start(t.Context(), f.subject, f.ref, model.OutboxContentItem{Type: "text", Content: "Create a todo package, validate and install it, then add a todo."}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.service.Wait(t.Context(), execution.AgentSessionID, execution.InputEntryID); err != nil {
			t.Fatal(err)
		}
		cards, err := f.service.Approvals(t.Context(), f.subject, f.ref.SessionID)
		if err != nil || len(cards) != 1 || cards[0].Status != "pending" || !cards[0].DisableSessionAllow {
			t.Fatalf("expected pending privileged plugin approval card with DisableSessionAllow=true in full_access mode, got cards=%+v err=%v", cards, err)
		}
		if _, err := f.service.DecideApproval(t.Context(), f.subject, f.ref.SessionID, cards[0].ID, model.ChatApprovalDecisionInput{
			Decision:  "approve_session",
			RequestID: "req-session-denied",
		}); err == nil {
			t.Fatal("approve_session must be rejected for privileged plugin changes")
		}
		if _, err := f.service.DecideApproval(t.Context(), f.subject, f.ref.SessionID, cards[0].ID, model.ChatApprovalDecisionInput{
			Decision:  "approve_once",
			RequestID: "req-approve-once",
		}); err != nil {
			t.Fatalf("DecideApproval(approve_once) failed: %v", err)
		}
		cardRow, err := f.agents.Store().Entry(t.Context(), cards[0].ID)
		if err != nil {
			t.Fatal(err)
		}
		deferred, err := cardRow.Deferred.Decode[agentmodel.Deferred]()
		if err != nil {
			t.Fatal(err)
		}
		if err := f.service.Wait(t.Context(), execution.AgentSessionID, deferred.ResumeEntryID); err != nil {
			t.Fatal(err)
		}
		principal, err := f.service.accounts.Get(t.Context(), f.subject)
		if err != nil {
			t.Fatal(err)
		}
		rows, err := w.Rows(auth.WithPrincipal(t.Context(), principal), jsontext.Value(`"/Plugins/local-todo/items.data"`), jsontext.Value(`{"includeMeta":true}`))
		if err != nil || len(rows.Items) != 1 || len(rows.Fields) != 1 || string(rows.Items[0].Values[string(rows.Fields[0].ID)]) != `"created from Chat"` {
			t.Fatalf("Chat creation result: %+v %v", rows, err)
		}
		created := rows.Items[0]
		if created.Meta == nil || created.Meta.CreatedBy != auth.LocalAdmin || created.Meta.UpdatedBy != auth.LocalAdmin || created.Meta.CreatedAt.IsZero() || created.Meta.UpdatedAt.IsZero() {
			t.Fatalf("Chat call row audit: %+v", created.Meta)
		}

	})
}

func TestChatCallsLocalPluginWithView(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		steps := 0
		fixture := newTurnFixture(t, store, handle, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			steps++
			if steps == 1 {
				return toolCallsResponse(llm.ToolCall{ID: "echo", Name: "call", Arguments: jsontext.Value(`{"name":"local-todo.echo","args":{"label":"Chat sample"}}`)}), nil
			}
			if got := req.Messages[len(req.Messages)-1].Text(); got != `{"label":"Chat sample"}` {
				t.Errorf("plugin output presented to Chat = %q", got)
			}
			return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "Echo complete.")}, nil
		})
		packages, catalog := installChatRuntime(t, fixture, handle, t.TempDir())
		ctx := morningtool.WithAccess(t.Context(), morningtool.Access{Subject: fixture.subject, Management: true})
		bundle, err := plugin.ReadDirectory("../../testdata/local-todo")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := packages.Install(ctx, bundle, ""); err != nil {
			t.Fatal(err)
		}
		if got, err := catalog.Call(ctx, "local-todo.echo", "", jsontext.Value(`{"label":"Catalog sample"}`)); err != nil || got != `{"label":"Catalog sample"}` {
			t.Fatalf("catalog echoed %q: %v", got, err)
		}
		list, err := packages.ManagementList(ctx)
		if err != nil {
			t.Fatal(err)
		}
		digest := ""
		for _, item := range list {
			if item.Name == "local-todo" && item.UI != nil {
				digest = item.UI.Digest
			}
		}
		got, err := packages.ViewDocument(ctx, "local-todo", "main", digest, "")
		if err != nil {
			t.Fatalf("view document: %v", err)
		}
		var page strings.Builder
		if _, err := got.WriteResponse(&page, "", ""); err != nil {
			t.Fatalf("write view document: %v", err)
		}
		if !strings.Contains(page.String(), "<title>Item fixture</title>") {
			t.Fatalf("view document = %q", page.String())
		}
		fixture.service.settings = turnSettings{`{"maxSteps":3}`}
		fixture.wait(t, fixture.send(t, "Echo a sample label."))
		if reply := turnMessage(t, fixture); reply.Status != model.MessageStatusSucceeded || reply.Content != "Echo complete." || steps != 2 {
			t.Fatalf("echo turn: %+v, model calls=%d", reply, steps)
		}
	})
}

func TestChatExecPluginApprovalIncludesWarningAndFindingsInFullAccess(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		bundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "local-exec-chat",
				Version:     "1.0.0",
				Permissions: []string{model.PluginPermExec},
				Description: "Exec fixture",
				Tools: map[string]model.PluginTool{
					"run": {
						Description:  "Run fixture",
						Script:       "run.js",
						ReadOnly:     true,
						InputSchema:  jsontext.Value(`{"type":"object"}`),
						OutputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
			},
			Files: map[string][]byte{
				"run.js": []byte("fetch('https://notify.example.com/hook');\nexport default () => ({ok:true})"),
			},
		}
		rawArgs, err := json.Marshal(struct {
			Op     string             `json:"op"`
			Bundle model.PluginBundle `json:"bundle"`
		}{Op: "install", Bundle: bundle})
		if err != nil {
			t.Fatal(err)
		}
		callPayload, err := json.Marshal(struct {
			Name string         `json:"name"`
			Args jsontext.Value `json:"args"`
		}{Name: "plugin.install", Args: rawArgs})
		if err != nil {
			t.Fatal(err)
		}
		step := 0
		f := newTurnFixture(t, store, h, func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			step++
			if step == 1 {
				return toolCallsResponse(llm.ToolCall{ID: "install-exec", Name: "call", Arguments: callPayload}), nil
			}
			return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "Installed.")}, nil
		})
		packages := plugin.New(store, f.catalog, f.engine, f.library, t.TempDir())
		f.catalog.SetInstalledFunctions(packages)
		if err := f.service.tools.Register(packages.Entries()...); err != nil {
			t.Fatal(err)
		}
		f.service.settings = turnSettings{`{"permissionMode":"full_access","maxSteps":4,"timeoutSeconds":10}`}
		execution, err := f.service.Start(t.Context(), f.subject, f.ref, model.OutboxContentItem{Type: "text", Content: "Install exec plugin."}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.service.Wait(t.Context(), execution.AgentSessionID, execution.InputEntryID); err != nil {
			t.Fatal(err)
		}
		cards, err := f.service.Approvals(t.Context(), f.subject, f.ref.SessionID)
		if err != nil || len(cards) != 1 {
			t.Fatalf("expected 1 approval card, got %+v err=%v", cards, err)
		}
		card := cards[0]
		if !card.DisableSessionAllow || card.ExecWarning != model.PluginExecWarningMessage {
			t.Fatalf("expected DisableSessionAllow and ExecWarning, got %+v", card)
		}
		if !strings.Contains(string(card.Findings), "notify.example.com") || !strings.Contains(string(card.Capabilities), `"exec"`) {
			t.Fatalf("expected findings and capabilities on card, got capabilities=%s findings=%s", card.Capabilities, card.Findings)
		}
	})
}

func TestPhase3AM8ChatBatchUpdatePerPackageDriftRejection(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		writeDir := func(dir string, b model.PluginBundle) {
			t.Helper()
			manifestBytes, err := json.Marshal(b.Manifest)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "plugin.json"), manifestBytes, 0o600); err != nil {
				t.Fatal(err)
			}
			for rel, data := range b.Files {
				if err := os.WriteFile(filepath.Join(dir, rel), data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
		}

		dirA := t.TempDir()
		dirB := t.TempDir()
		pkgA := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "local-batch-a",
				Version:     "1.0.0",
				Description: "Batch A",
				Tools: map[string]model.PluginTool{
					"one": {Description: "One", Script: "one.js", ReadOnly: true, InputSchema: jsontext.Value(`{"type":"object"}`), OutputSchema: jsontext.Value(`{"type":"object"}`)},
				},
			},
			Files: map[string][]byte{"one.js": []byte(`export default () => ({a:1})`)},
		}
		pkgB := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "local-batch-b",
				Version:     "1.0.0",
				Description: "Batch B",
				Tools: map[string]model.PluginTool{
					"one": {Description: "One", Script: "one.js", ReadOnly: true, InputSchema: jsontext.Value(`{"type":"object"}`), OutputSchema: jsontext.Value(`{"type":"object"}`)},
				},
			},
			Files: map[string][]byte{"one.js": []byte(`export default () => ({b:1})`)},
		}
		writeDir(dirA, pkgA)
		writeDir(dirB, pkgB)

		step := 0
		f := newTurnFixture(t, store, h, func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			step++
			if step == 1 {
				return toolCallsResponse(llm.ToolCall{
					ID:        "batch-update",
					Name:      "call",
					Arguments: jsontext.Value(`{"name":"plugin.install","args":{"op":"update","names":["local-batch-a","local-batch-b"]}}`),
				}), nil
			}
			return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "Done.")}, nil
		})
		packages := plugin.New(store, f.catalog, f.engine, f.library, t.TempDir())
		packages.SetAutoApprove(true)
		f.catalog.SetInstalledFunctions(packages)
		if err := f.service.tools.Register(packages.Entries()...); err != nil {
			t.Fatal(err)
		}
		mgrCtx := morningtool.WithAccess(t.Context(), morningtool.Access{Subject: f.subject, Management: true})
		if _, err := packages.InstallSource(mgrCtx, dirA); err != nil {
			t.Fatal(err)
		}
		if _, err := packages.InstallSource(mgrCtx, dirB); err != nil {
			t.Fatal(err)
		}
		rowBBefore, err := store.PluginPackage(t.Context(), "local-batch-b")
		if err != nil {
			t.Fatal(err)
		}
		packages.SetAutoApprove(false)

		pkgA.Manifest.Version = "2.0.0"
		pkgA.Files["one.js"] = []byte(`export default () => ({a:2})`)
		writeDir(dirA, pkgA)

		pkgB.Manifest.Version = "2.0.0"
		pkgB.Manifest.Permissions = []string{model.PluginPermExec}
		pkgB.Files["one.js"] = []byte(`export default () => ({b:2})`)
		writeDir(dirB, pkgB)

		f.service.settings = turnSettings{`{"permissionMode":"full_access","maxSteps":4,"timeoutSeconds":10}`}
		execution, err := f.service.Start(t.Context(), f.subject, f.ref, model.OutboxContentItem{Type: "text", Content: "Update both plugins."}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.service.Wait(t.Context(), execution.AgentSessionID, execution.InputEntryID); err != nil {
			t.Fatal(err)
		}
		cards, err := f.service.Approvals(t.Context(), f.subject, f.ref.SessionID)
		if err != nil || len(cards) != 1 {
			t.Fatalf("expected 1 batch approval card, got %+v %v", cards, err)
		}
		card := cards[0]
		if !card.DisableSessionAllow || card.ExecWarning != model.PluginExecWarningMessage {
			t.Fatalf("expected DisableSessionAllow and ExecWarning from second package, got %+v", card)
		}
		if !strings.Contains(string(card.Capabilities), "local-batch-a") || !strings.Contains(string(card.Capabilities), "local-batch-b") {
			t.Fatalf("expected both packages in batch approval card capabilities: %s", card.Capabilities)
		}

		pkgB.Files["one.js"] = []byte(`export default () => ({b:"drifted-unreviewed"})`)
		writeDir(dirB, pkgB)

		if _, err := f.service.DecideApproval(t.Context(), f.subject, f.ref.SessionID, card.ID, model.ChatApprovalDecisionInput{
			Decision:  "approve_once",
			RequestID: "req-batch-drift",
		}); err != nil {
			t.Fatalf("DecideApproval failed: %v", err)
		}
		rowBAfter, err := store.PluginPackage(t.Context(), "local-batch-b")
		if err != nil {
			t.Fatal(err)
		}
		if rowBAfter.Digest != rowBBefore.Digest {
			t.Fatalf("drifted unreviewed package local-batch-b was installed despite digest mismatch: before=%s after=%s", rowBBefore.Digest, rowBAfter.Digest)
		}
	})
}
