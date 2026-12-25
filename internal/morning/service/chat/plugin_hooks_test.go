package chat

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"testing/synctest"
	"time"
	"uuid"

	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	"github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/plugin"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func hookFixture(t *testing.T, store *db.Store, h *database.Handle, generate compactionModel, extra ...tool.Entry) (*turnFixture, *plugin.Service, *morningtool.Catalog, *workspace.Service, context.Context) {
	t.Helper()
	f := newTurnFixture(t, store, h, generate, withScriptModel(generate))
	if len(extra) > 0 {
		if err := f.service.tools.Register(extra...); err != nil {
			t.Fatal(err)
		}
	}
	w, catalog, scripts := f.library, f.catalog, f.engine
	packages := plugin.New(store, catalog, scripts, w, t.TempDir())
	packages.SetAutoApprove(true)
	packages.SetBuiltinFS(fstest.MapFS{})
	catalog.SetInstalledFunctions(packages)
	scripts.SetAgentHooks(packages.AgentHooks)
	f.service.SetAgentHooks(packages.AgentHooks)
	ctx := morningtool.WithAccess(auth.WithPrincipal(t.Context(), &auth.Principal{Subject: f.subject, Kind: auth.LocalAdmin}), morningtool.Access{Subject: f.subject, Management: true})
	return f, packages, catalog, w, ctx
}

func hookBundle(name string, hooks map[string]model.PluginHook, files map[string][]byte) model.PluginBundle {
	return model.PluginBundle{Manifest: model.PluginManifest{Name: name, Version: "1.0.0", Description: name + " hook", Permissions: []string{model.PluginPermLibraryRead, model.PluginPermLibraryWrite, model.PluginPermLLM}, Hooks: hooks}, Files: files}
}

func TestChatInstalledFunctionDeadline(t *testing.T) {
	t.Parallel()
	for _, scenario := range []struct {
		name, settings, status, failure string
		elapsed                         time.Duration
	}{
		{"default", `{"permissionMode":"full_access"}`, "failed", errors.ErrDeadlineExceeded.Error(), 1800 * time.Second},
		{"long", `{"permissionMode":"full_access","timeoutSeconds":1900}`, "succeeded", "", 1850 * time.Second},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
				synctest.Test(t, func(t *testing.T) {
					t.Cleanup(func() {
						if err := handle.Close(); err != nil {
							t.Error(err)
						}
					})
					var elapsed time.Duration
					pause := hookTestTool("text.pause", func(ctx context.Context, _ tool.ResolvedTool, _ jsontext.Value) (string, error) {
						start := time.Now()
						defer func() { elapsed = time.Since(start) }()
						select {
						case <-ctx.Done():
							return "", ctx.Err()
						case <-time.After(1850 * time.Second):
							return `{}`, nil
						}
					})
					pause.Definition.TimeoutSeconds = 1900
					fixture, packages, _, _, ctx := hookFixture(t, store, handle, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
						if last := req.Messages[len(req.Messages)-1]; last.Role == llm.RoleTool {
							if last.IsError || last.Text() != `{}` {
								t.Errorf("installed function result: %+v", last)
							}
							return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "done")}, nil
						}
						return toolCallsResponse(llm.ToolCall{ID: "installed", Name: "call", Arguments: jsontext.Value(`{"name":"local-runner.run","args":{}}`)}), nil
					}, pause)
					installHookAgent(t, ctx, packages, `export default () => morning.call('text.pause',{})`)
					fixture.service.settings = turnSettings{scenario.settings}
					fixture.wait(t, fixture.send(t, "Run the installed function"))
					turn := turnMessage(t, fixture)
					if failure := turnOf(t, turn).Turn.Error; elapsed != scenario.elapsed || turn.Status != scenario.status || failure != scenario.failure {
						t.Fatalf("elapsed %s, status %s, error %q", elapsed, turn.Status, failure)
					}
				})
			})
		})
	}
}

func putHookBundle(t *testing.T, ctx context.Context, p *plugin.Service, b model.PluginBundle) {
	t.Helper()
	if _, err := p.Install(ctx, b, ""); err != nil {
		t.Fatal(err)
	}
}

func hookTestTool(name string, execute func(context.Context, tool.ResolvedTool, jsontext.Value) (string, error)) tool.Entry {
	return tool.Entry{Definition: tool.ToolDefinition{ID: name, Name: "Fixture " + name, Description: "Hook fixture", ReadOnly: true, TimeoutSeconds: 5, InputSchema: jsontext.Value(`{"type":"object"}`)}, Execute: execute}
}

func hookRecords(t *testing.T, row agentmodel.Entry) []agentmodel.HookRecord {
	t.Helper()
	if row.Hooks.IsSQLNull() {
		return nil
	}
	list, err := row.Hooks.Decode[[]agentmodel.HookRecord]()
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func installHookAgent(t *testing.T, ctx context.Context, packages *plugin.Service, source string) {
	t.Helper()
	bundle := hookBundle("local-runner", nil, map[string][]byte{"run.js": []byte(source)})
	bundle.Manifest.Tools = map[string]model.PluginTool{"run": {
		Script: "run.js", Parameters: map[string]string{"guardTable": "table"}, InputSchema: jsontext.Value(`{"type":"object"}`), OutputSchema: jsontext.Value(`{"type":"object"}`),
	}}
	putHookBundle(t, ctx, packages, bundle)
}

func assertGuardedTools(t *testing.T, ctx context.Context, f *turnFixture, w *workspace.Service, entries []agentmodel.Entry, archive llm.Message, digits llm.Message, requestID string) {
	t.Helper()
	if !archive.IsError || !strings.Contains(archive.Text(), "denied by local-glossary: archive is locked") || digits.IsError || strings.Contains(digits.Text(), "1234") || !strings.Contains(digits.Text(), "phone ****") {
		t.Fatalf("model saw archive=%+v digits=%+v", archive, digits)
	}
	if receipt, err := w.Receipt(ctx, requestID); !workspaceMissing(err) {
		t.Fatalf("expected no receipt for denied write: %+v %v", receipt, err)
	}
	if node, err := w.Read(ctx, model.WorkspaceTarget{Path: "/data/archive/a.md"}); !workspaceMissing(err) {
		t.Fatalf("expected no file for denied write: %+v %v", node, err)
	}
	var denied, replaced bool
	for _, entry := range entries {
		switch entry.ProviderCallID {
		case "archive":
			hooks := hookRecords(t, entry)
			denied = entry.Status == "failed" && len(hooks) == 1 && hooks[0].Decision == "deny" && hooks[0].Package == "local-glossary" && strings.Contains(entry.Error, "denied by local-glossary: archive is locked")
		case "digits":
			original, err := f.agents.Store().Content(ctx, entry.ContentID)
			if err != nil {
				t.Fatal(err)
			}
			shown, err := f.agents.Store().Content(ctx, entry.ModelContentID)
			if err != nil {
				t.Fatal(err)
			}
			replaced = entry.Status == "succeeded" && strings.Contains(original.Data, "phone 1234") && strings.Contains(shown.Data, "phone ****") && !strings.Contains(shown.Data, "1234")
		}
	}
	if !denied || !replaced {
		t.Fatalf("tool records lost the denial or original and replaced outputs: denied=%v replaced=%v entries=%+v", denied, replaced, entries)
	}
}

func TestPluginHooksChatAndScript(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		archiveID := uuid.NewV7().String()
		archivePath := "/data/archive/a.md"
		mode, step := "enabled", 0
		var archiveResult, digitsResult llm.Message
		var modelCalls int
		fake := compactionModel(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			modelCalls++
			if len(req.Messages) > 0 && req.Messages[0].Text() == "private judgement" {
				if !req.DisableTools || len(req.Tools) != 0 {
					t.Error("hook judgement allowed tools")
				}
				return llm.Response{Status: "completed", Text: "approved"}, nil
			}
			step++
			count := strings.Count(req.Instructions, "fixture glossary")
			if mode != "disabled" && count != 1 || mode == "disabled" && count != 0 {
				t.Errorf("step %d (%s): incorrect glossary count %d", step, mode, count)
			}
			if mode != "read-only script" && step == 1 {
				return toolCallsResponse(
					toolCallFor(req, "archive", "doc.write", jsontext.Value(fmt.Sprintf(`{"path":%q,"requestID":%q,"content":"archive fixture"}`, archivePath, archiveID))),
					toolCallFor(req, "digits", "text.fixture_digits", jsontext.Value(`{}`)),
				), nil
			}
			for _, msg := range req.Messages {
				switch msg.ToolCallID {
				case "archive":
					archiveResult = msg
				case "digits":
					digitsResult = msg
				}
			}
			return llm.Response{Status: "completed", Text: "done", Message: llm.TextMessage(llm.RoleAssistant, "done")}, nil
		})
		f, packages, catalog, w, ctx := hookFixture(t, store, h, fake, hookTestTool("text.fixture_digits", func(context.Context, tool.ResolvedTool, jsontext.Value) (string, error) { return "phone 1234", nil }))
		f.service.settings = turnSettings{`{"maxSteps":3,"timeoutSeconds":10}`}
		if result, err := w.ApplyPatch(ctx, "*** Begin Patch\n*** Request ID: "+uuid.NewV7().String()+"\n*** Atomic: patch\n*** Add Directory: /data/glossary\n*** Add Directory: /data/archive\n*** Add File: /data/glossary/terms.md\n+fixture glossary\n*** End Patch"); err != nil || result.Status != "committed" {
			t.Fatalf("seed glossary and archive: %+v %v", result, err)
		}
		bundle := hookBundle("local-glossary", map[string]model.PluginHook{
			model.HookPrepare: {Script: "prepare.ts"},
			model.HookBefore:  {Script: "before.js", Tools: []string{"doc.write"}, OnError: "deny"},
			model.HookAfter:   {Script: "after.js", Tools: []string{"text.fixture_digits"}},
		}, map[string][]byte{
			"prepare.ts": []byte(`import { path } from "./terms"; export default ({step}) => ({appendInstructions: morning.call("doc.read",{path}).content, appendMessages:[{role:"user",parts:[{type:"text",text:"hook message step " + step}]}]});`),
			"terms.ts":   []byte(`export const path = "/data/glossary/terms.md";`),
			"before.js":  []byte(`export default ({args,readOnly}) => { if (!readOnly && args.path.startsWith("/data/archive/")) return {deny:"archive is locked"}; };`),
			"after.js":   []byte(`export default ({output}) => ({replaceOutput:output.replace(/[0-9]/g,"*")});`),
			"run.js":     []byte(`export default () => morning.agent.run({prompt:"installed function",maxSteps:1});`),
		})
		bundle.Manifest.Tools = map[string]model.PluginTool{"run": {Script: "run.js", Parameters: map[string]string{"guardTable": "table"}, InputSchema: jsontext.Value(`{"type":"object"}`), OutputSchema: jsontext.Value(`{"type":"object"}`), ReadOnly: true}}
		putHookBundle(t, ctx, packages, bundle)
		installHookAgent(t, ctx, packages, `export default () => morning.agent.run({prompt:"writable installed function",tools:["doc.write","text.fixture_digits"],maxSteps:3});`)
		putHookBundle(t, ctx, packages, hookBundle("local-later", map[string]model.PluginHook{
			model.HookPrepare: {Script: "prepare.js"}, model.HookBefore: {Script: "before.js", Tools: []string{"doc.write"}, OnError: "deny"},
		}, map[string][]byte{
			"prepare.js": []byte(`export default ({step}) => {if(step===1) {if(morning.llm.generate({prompt:"private judgement"}).text !== "approved") throw Error("judgement lost");} throw Error("prepare fixture failed");};`),
			"before.js":  []byte(`export default () => ({});`),
		}))
		start := func() []agentmodel.Entry {
			t.Helper()
			execution, err := f.service.Start(ctx, f.subject, f.ref, model.OutboxContentItem{Type: "text", Content: "Test Hook boundaries"}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := f.service.Wait(ctx, execution.AgentSessionID, execution.InputEntryID); err != nil {
				t.Fatal(err)
			}
			entries, err := f.agents.Store().Entries(ctx, execution.AgentSessionID, execution.InputEntryID, 0, 0, 30)
			if err != nil {
				t.Fatal(err)
			}
			return entries
		}
		entries := start()
		if modelCalls != 3 || step != 2 {
			t.Fatalf("Chat did not complete both steps and one private judgement: calls=%d step=%d", modelCalls, step)
		}
		assertGuardedTools(t, ctx, f, w, entries, archiveResult, digitsResult, archiveID)
		assertPrepareSnapshots(t, ctx, f, entries, true)
		visibleRows, err := f.service.entryRows(ctx, f.ref.SessionID, "fixture", entries, nil)
		if err != nil {
			t.Fatal(err)
		}
		var deniedRow, originalOutput bool
		for _, row := range visibleRows {
			if row.Type != model.SubmessageTypeTool {
				continue
			}
			data, err := row.DecodeSubmessageData()
			if err != nil {
				t.Fatal(err)
			}
			if data.CallID == "archive" {
				deniedRow = row.Status == "failed" && strings.Contains(data.Error, "denied by local-glossary: archive is locked")
			}
			if data.CallID == "digits" {
				originalOutput = data.Output == "phone 1234"
			}
		}
		if !deniedRow || !originalOutput {
			t.Fatalf("Chat lost denial or original result: %v %v", deniedRow, originalOutput)
		}
		startScript := func(function string) []agentmodel.Entry {
			t.Helper()
			before, err := f.agents.Store().Sessions(ctx, "", "", 30)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := catalog.Call(ctx, function, "", jsontext.Value(`{}`)); err != nil {
				t.Fatal(err)
			}
			after, err := f.agents.Store().Sessions(ctx, "", "", 30)
			if err != nil || len(after) != len(before)+1 {
				t.Fatalf("hook judgement should not create session; sessions %d -> %d: %v", len(before), len(after), err)
			}
			index := slices.IndexFunc(after, func(session agentmodel.Session) bool {
				return !slices.ContainsFunc(before, func(previous agentmodel.Session) bool { return previous.ID == session.ID })
			})
			if index < 0 {
				t.Fatal("missing new script Agent session")
			}
			entries, err := f.agents.Store().Entries(ctx, after[index].ID, "", 0, 0, 30)
			if err != nil {
				t.Fatal(err)
			}
			return entries
		}
		mode, step = "read-only script", 0
		assertPrepareSnapshots(t, ctx, f, startScript("local-glossary.run"), true)
		mode, step = "writable script", 0
		archiveResult, digitsResult = llm.Message{}, llm.Message{}
		entries = startScript("local-runner.run")
		assertPrepareSnapshots(t, ctx, f, entries, true)
		assertGuardedTools(t, ctx, f, w, entries, archiveResult, digitsResult, archiveID)
		for _, name := range []string{"local-glossary", "local-later"} {
			if err := packages.SetEnabled(ctx, name, false); err != nil {
				t.Fatal(err)
			}
		}
		mode, step = "disabled", 0
		assertPrepareSnapshots(t, ctx, f, start(), false)
		if receipt, err := w.Receipt(ctx, archiveID); err != nil || receipt.Status != "committed" || archiveResult.IsError {
			t.Fatalf("disabled guard still blocked archive: %+v %v", receipt, err)
		}
		step, archiveID = 0, uuid.NewV7().String()
		archivePath = "/Plugins/local-runner/b.md"
		archiveResult, digitsResult = llm.Message{}, llm.Message{}
		entries = startScript("local-runner.run")
		assertPrepareSnapshots(t, ctx, f, entries, false)
		if receipt, err := w.Receipt(ctx, archiveID); err != nil || receipt.Status != "committed" || archiveResult.IsError || digitsResult.IsError || !strings.Contains(digitsResult.Text(), "phone 1234") {
			t.Fatalf("disabled hooks still affected script: receipt=%+v err=%v archive=%+v digits=%+v", receipt, err, archiveResult, digitsResult)
		}
		for _, entry := range entries {
			if len(hookRecords(t, entry)) != 0 || entry.Role == "tool" && entry.ModelContentID != "" {
				t.Fatalf("disabled hooks changed a script entry: %+v", entry)
			}
		}
	})
}

func assertPrepareSnapshots(t *testing.T, ctx context.Context, f *turnFixture, entries []agentmodel.Entry, enabled bool) {
	t.Helper()
	if len(entries) < 2 {
		t.Fatalf("missing Agent entries: %+v", entries)
	}
	var requests int
	for _, row := range entries {
		if row.Role != "assistant" {
			continue
		}
		requests++
		body, err := f.agents.Store().Content(ctx, row.RequestContentID)
		if err != nil {
			t.Fatal(err)
		}
		var snapshot agentmodel.RequestSnapshot
		if err := json.Unmarshal([]byte(body.Data), &snapshot); err != nil {
			t.Fatal(err)
		}
		found := 0
		for _, input := range snapshot.Inputs {
			part, err := f.agents.Store().Content(ctx, input.ContentID)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(part.Data, "hook message step") {
				found++
			}
		}
		if strings.Contains(string(snapshot.Parameters), "fixture glossary") != enabled || found != map[bool]int{false: 0, true: 1}[enabled] {
			t.Errorf("hook additions missing from actual request or persisted across steps: %s, appended messages=%d", snapshot.Parameters, found)
		}
	}
	hooks := hookRecords(t, entries[0])
	if enabled {
		if len(hooks) != requests*2 || hooks[0].Point != model.HookPrepare || hooks[0].Decision != "append" || hooks[0].Epoch == "" || hooks[1].Decision != "error" {
			t.Fatalf("prepare records = %+v for %d requests", hooks, requests)
		}
	} else if len(hooks) != 0 {
		t.Fatalf("disabled hooks ran: %+v", hooks)
	}
}

func TestPluginHookUpdateCancelsOnlyInvocation(t *testing.T) {
	t.Parallel()
	t.Run("Chat", func(t *testing.T) { testPluginHookUpdate(t, false) })
	t.Run("InstalledFunction", func(t *testing.T) { testPluginHookUpdate(t, true) })
}

func testPluginHookUpdate(t *testing.T, script bool) {
	t.Helper()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		entered := make(chan struct{})
		paused := hookTestTool("text.fixture_pause", func(ctx context.Context, _ tool.ResolvedTool, _ jsontext.Value) (string, error) {
			close(entered)
			<-ctx.Done()
			return "", ctx.Err()
		})
		calls := 0
		step := 0
		f, packages, catalog, w, ctx := hookFixture(t, store, h, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			step++
			if step == 2 {
				last := req.Messages[len(req.Messages)-1]
				if !last.IsError || !strings.Contains(last.Text(), "plugin was updated") {
					t.Errorf("update denial lost: %+v", last)
				}
			}
			if step <= 2 {
				return toolCallsResponse(toolCallFor(req, fmt.Sprint(step), "text.fixture_target", jsontext.Value(`{}`))), nil
			}
			return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "turn continued")}, nil
		}, paused, hookTestTool("text.fixture_target", func(context.Context, tool.ResolvedTool, jsontext.Value) (string, error) {
			calls++
			return "target ran", nil
		}))
		f.service.settings = turnSettings{`{"maxSteps":4,"timeoutSeconds":15}`}
		bundle := hookBundle("local-guard", map[string]model.PluginHook{model.HookBefore: {Script: "before.js", TimeoutMs: new(10000), Tools: []string{"text.fixture_target"}, OnError: "deny"}}, map[string][]byte{
			"rows.data": []byte(`{"name":"Rows","fields":[{"name":"text","kind":"text"}]}`),
			"before.js": []byte(`export default () => {morning.call("table.upsert",{table:"/Plugins/local-guard/rows.data",rows:[{text:"kept"}]}); morning.call("text.fixture_pause",{});};`),
		})
		bundle.Manifest.Templates = []string{"rows.data"}
		putHookBundle(t, ctx, packages, bundle)
		wait, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		var sessionID base.AgentSessionID
		var inputID base.AgentEntryID
		var await func() error
		if script {
			installHookAgent(t, ctx, packages, `export default () => morning.agent.run({prompt:"Update while waiting",tools:["text.fixture_target"],maxSteps:4});`)
			done := make(chan error, 1)
			go func() {
				_, err := catalog.Call(wait, "local-runner.run", "", jsontext.Value(`{"guardTable":{"path":"/Plugins/local-guard/rows.data"}}`))
				done <- err
			}()
			await = func() error {
				select {
				case err := <-done:
					return err
				case <-wait.Done():
					return wait.Err()
				}
			}
		} else {
			execution, err := f.service.Start(ctx, f.subject, f.ref, model.OutboxContentItem{Type: "text", Content: "Update while waiting"}, nil)
			if err != nil {
				t.Fatal(err)
			}
			sessionID, inputID = execution.AgentSessionID, execution.InputEntryID
			await = func() error { return f.service.Wait(wait, sessionID, inputID) }
		}
		select {
		case <-entered:
		case <-wait.Done():
			t.Fatal("old guard did not reach write-followed-by-pause barrier")
		}
		if script {
			sessions, err := f.agents.Store().Sessions(ctx, "", "", 30)
			if err != nil || len(sessions) != 1 {
				t.Fatalf("expected only the installed function's Agent session: %+v %v", sessions, err)
			}
			sessionID = sessions[0].ID
		}
		entries, err := f.agents.Store().Entries(ctx, sessionID, inputID, 0, 0, 30)
		if err != nil {
			t.Fatal(err)
		}
		live := hookRecords(t, entries[len(entries)-1])
		if len(live) != 1 || live[0].WriteStatus != "unknown" || live[0].StartedAt.IsZero() || !live[0].FinishedAt.IsZero() || len(live[0].Writes) != 1 || len(live[0].Writes[0].RowIDs) != 1 {
			t.Fatalf("running write was not durably accounted: %+v", live)
		}
		bundle.Manifest.Version = "2.0.0"
		bundle.Files["before.js"] = []byte(`export default () => {morning.call("table.upsert",{table:"/Plugins/local-guard/rows.data",rows:[{text:"new code"}]});};`)
		putHookBundle(t, ctx, packages, bundle)
		if err := await(); err != nil {
			t.Fatal(err)
		}
		entries, err = f.agents.Store().Entries(ctx, sessionID, inputID, 0, 0, 30)
		if err != nil {
			t.Fatal(err)
		}
		var terminal []agentmodel.HookRecord
		for _, row := range entries {
			if row.Role == "tool" {
				terminal = append(terminal, hookRecords(t, row)...)
			}
		}
		if calls != 1 || step != 3 || len(terminal) != 2 || terminal[0].Decision != "deny" || terminal[0].FinishedAt.IsZero() || terminal[0].WriteStatus != "unknown" || terminal[1].Decision != "allow" || terminal[0].Epoch == "" || terminal[0].Epoch != terminal[1].Epoch {
			t.Fatalf("canceled hook affected turn or next invocation: calls=%d step=%d records=%+v", calls, step, terminal)
		}
		completed := terminal[1]
		if completed.StartedAt.IsZero() || completed.FinishedAt.IsZero() || completed.WriteStatus != "completed" || len(completed.Writes) != 1 || len(completed.Writes[0].RowIDs) != 1 || live[0].Writes[0].RequestID == completed.Writes[0].RequestID {
			t.Fatalf("new hook write did not finish with its own references: %+v", completed)
		}
		if terminal[0].StartedAt.IsZero() || len(terminal[0].Writes) != 1 || terminal[0].Writes[0].RequestID != live[0].Writes[0].RequestID || !slices.Equal(terminal[0].Writes[0].RowIDs, live[0].Writes[0].RowIDs) {
			t.Fatalf("canceled hook lost provisional write references: %+v", terminal[0])
		}
		for _, record := range terminal {
			ref := record.Writes[0]
			receipt, err := w.Receipt(ctx, ref.RequestID)
			if err != nil || receipt.Status != "committed" || len(receipt.Items) != 1 || receipt.Items[0].RowID != ref.RowIDs[0] {
				t.Fatalf("hook write reference does not identify a committed row: %+v %v", receipt, err)
			}
		}
	})
}

func TestPluginGuardFailurePolicy(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		var timedOut bool
		pause := hookTestTool("text.fixture_deadline", func(ctx context.Context, _ tool.ResolvedTool, _ jsontext.Value) (string, error) {
			<-ctx.Done()
			timedOut = ctx.Err() == context.DeadlineExceeded
			return "", ctx.Err()
		})
		var calls, step int
		var outcome llm.Message
		f, packages, _, _, ctx := hookFixture(t, store, h, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			if len(req.Messages) > 0 && req.Messages[0].Text() == "nested must not start" {
				t.Error("a hook started a nested Agent")
				return llm.Response{Status: "completed", Text: "invalid nested invocation"}, nil
			}
			step++
			if step == 1 {
				return toolCallsResponse(toolCallFor(req, "guarded", "text.fixture_target", jsontext.Value(`{}`))), nil
			}
			outcome = req.Messages[len(req.Messages)-1]
			return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "continued")}, nil
		}, pause, hookTestTool("text.fixture_target", func(context.Context, tool.ResolvedTool, jsontext.Value) (string, error) {
			calls++
			return "target ran", nil
		}))
		f.service.settings = turnSettings{`{"maxSteps":3,"timeoutSeconds":10}`}
		for _, scenario := range []struct {
			name, code, onError, failure string
			timeout                      bool
		}{
			{"throw", `throw Error("fixture throws");`, "deny", "fixture throws", false},
			{"throw allowed", `throw Error("fixture throws");`, "allow", "fixture throws", false},
			{"timeout", `morning.call("text.fixture_deadline", {});`, "deny", "hook timed out", true},
			{"timeout allowed", `morning.call("text.fixture_deadline", {});`, "allow", "hook timed out", true},
			{"nested Agent", `morning.agent.run({prompt:"nested must not start",maxSteps:1});`, "deny", "cannot start an Agent", false},
		} {
			t.Run(scenario.name, func(t *testing.T) {
				calls, step, timedOut = 0, 0, false
				putHookBundle(t, ctx, packages, hookBundle("local-guard", map[string]model.PluginHook{
					model.HookBefore: {Script: "before.js", TimeoutMs: new(250), Tools: []string{"text.fixture_target"}, OnError: scenario.onError},
				}, map[string][]byte{"before.js": []byte(`export default () => {` + scenario.code + `};`)}))
				execution, err := f.service.Start(ctx, f.subject, f.ref, model.OutboxContentItem{Type: "text", Content: scenario.name}, nil)
				if err != nil {
					t.Fatal(err)
				}
				if err := f.service.Wait(ctx, execution.AgentSessionID, execution.InputEntryID); err != nil {
					t.Fatal(err)
				}
				if timedOut != scenario.timeout || step != 2 {
					t.Fatalf("guard deadline or continuation lost: %v %d", timedOut, step)
				}
				if scenario.onError == "allow" {
					if calls != 1 || outcome.IsError || outcome.Text() != "target ran" {
						t.Fatalf("fail-open guard did not allow tool: %d %+v", calls, outcome)
					}
				} else if calls != 0 || !outcome.IsError || !strings.Contains(outcome.Text(), "denied by local-guard:") || !strings.Contains(outcome.Text(), scenario.failure) {
					t.Fatalf("failed guard did not deny tool: %d %+v", calls, outcome)
				}
			})
		}
		listing, err := packages.ManagementList(ctx)
		index := slices.IndexFunc(listing, func(pkg model.PluginSummary) bool { return pkg.Name == "local-guard" })
		if err != nil || index < 0 || len(listing[index].Hooks) != 1 || listing[index].Hooks[0].Failures != 5 || !strings.Contains(listing[index].Hooks[0].LastError, "cannot start an Agent") {
			t.Fatalf("management hook failure statistics: %+v %v", listing, err)
		}
	})
}
