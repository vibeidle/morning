package task

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/internal/morning/service/execution"
	"github.com/vibeidle/morning/internal/morning/service/plugin"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/internal/morningcli/integration/testsource"
	runtime "github.com/vibeidle/morning/internal/script"
	scriptmodel "github.com/vibeidle/morning/internal/script/model"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestGetRunPreservesPackageJSON(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		fixture := newPluginFixture(t, store, handle)
		worker := fixture.bundle.Manifest.Tools["check"]
		worker.OutputSchema = jsontext.Value(`true`)
		fixture.bundle.Manifest.Tools["check"] = worker
		fixture.bundle.Files["create.js"] = []byte(`export default input => morning.call('run.start',{function:'local-followup.check',input})`)
		fixture.bundle.Files["check.js"] = []byte(`export default input => input.value`)
		fixture.install(t)
		queries := execution.New(store, fixture.s.records, nil, nil)
		if err := fixture.registry.Register(morningtool.AutomationEntries(fixture.s.accounts, fixture.s, queries)...); err != nil {
			t.Fatal(err)
		}
		for _, value := range []string{`42`, `""`, `[]`, `{}`, `null`, `false`} {
			out, err := fixture.catalog.Call(fixture.ctx, "local-followup.create", "", jsontext.Value(`{"value":`+value+`}`))
			var receipt model.RunReceipt
			if err != nil || json.Unmarshal([]byte(out), &receipt) != nil {
				t.Fatal(out, err)
			}
			waitAssignment(t, store, receipt.RunID, "succeeded")
			out, err = fixture.catalog.Call(fixture.ctx, "run.list", "", jsontext.Value(fmt.Sprintf(`{"runID":%q}`, receipt.RunID)))
			var run struct {
				Result jsontext.Value `json:"result"`
			}
			if err != nil || json.Unmarshal([]byte(out), &run) != nil {
				t.Fatal(out, err)
			}
			if string(run.Result) != value {
				t.Errorf("package returned %s; run.list result present=%t, value=%q", value, run.Result != nil, string(run.Result))
			}
		}
	})
}

type beforeSourceRead struct {
	plugin.Runtime
	ready, release chan struct{}
}

func (barrier beforeSourceRead) Run(ctx context.Context, req runtime.Request) (runtime.Result, error) {
	if req.Filename == "check.js" {
		select {
		case barrier.ready <- struct{}{}:
		case <-ctx.Done():
			return runtime.Result{}, ctx.Err()
		}
		select {
		case <-barrier.release:
		case <-ctx.Done():
			return runtime.Result{}, ctx.Err()
		}
	}
	return barrier.Runtime.Run(ctx, req)
}

func TestWorkerReadsLiveUnderCurrentAuthority(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ready, release := make(chan struct{}), make(chan struct{})
		t.Cleanup(func() { close(release) })
		fixture := pluginFixtureWithRuntime(t, store, handle, func(real plugin.Runtime) plugin.Runtime { return beforeSourceRead{real, ready, release} })
		if err := fixture.registry.Register(morningtool.MessageEntries(fixture.s.accounts, fixture.s.channels.(*channel.Service))...); err != nil {
			t.Fatal(err)
		}
		if err := fixture.registry.Register(morningtool.AutomationEntries(fixture.s.accounts, fixture.s, execution.New(store, fixture.s.records, nil, nil))...); err != nil {
			t.Fatal(err)
		}
		fixture.bundle.Files["create.js"] = []byte(fmt.Sprintf(`export default ()=>morning.call('run.start',{function:'local-followup.check',input:{pair:{channelID:%q,sessionID:%q}}})`, fixture.channel, testsource.SessionID))
		fixture.bundle.Files["check.js"] = []byte(`export default input=>({id:morning.call('message.read',{...input.pair,messageID:'m3'}).id})`)
		fixture.install(t)
		key, err := fixture.keys.Create(t.Context(), &model.APIKey{Name: "source reader", Status: model.APIKeyStatusActive, Admin: true})
		if err != nil {
			t.Fatal(err)
		}
		ctx := morningtool.WithAccess(t.Context(), morningtool.Access{Subject: string(key.ID), Management: true, ExecutionID: string(base.NewAgentSessionID())})
		start := func() base.RunID {
			t.Helper()
			out, err := fixture.catalog.Call(ctx, "local-followup.create", "", jsontext.Value(`{}`))
			var receipt model.RunReceipt
			if err != nil || json.Unmarshal([]byte(out), &receipt) != nil {
				t.Fatal(out, err)
			}
			select {
			case <-ready:
			case <-t.Context().Done():
				t.Fatal(t.Context().Err())
			}
			return receipt.RunID
		}
		finish := func(id base.RunID, status string) model.RunAssignment {
			t.Helper()
			release <- struct{}{}
			return waitAssignment(t, store, id, status)
		}
		recent := start()
		before, err := fixture.catalog.Call(ctx, "run.list", "", jsontext.Value(fmt.Sprintf(`{"runID":%q}`, recent)))
		var active struct {
			Status string         `json:"status"`
			Result jsontext.Value `json:"result"`
			model.ExecutionFacts
		}
		if err != nil || json.Unmarshal([]byte(before), &active) != nil || active.Status != "running" || active.Result != nil || active.ScriptReceiptID != "" {
			t.Fatal("admission presented as completed work", before, err)
		}
		fixture.source.AppendMessages(channelmodel.Message{ID: "m3", Time: fixture.anchor.Add(time.Second), SessionID: testsource.SessionID, SenderID: "alice", Type: "text", Content: "newer"})
		completed := finish(recent, "succeeded")
		content, err := fixture.s.records.Content(t.Context(), completed.ResultContentID)
		if err != nil || content.Data != `{"id":"m3"}` {
			t.Fatal(content.Data, err)
		}
		denied := start()
		if err := store.UpdateAPIKeyFields(t.Context(), key.ID, map[string]any{"admin": false}); err != nil {
			t.Fatal(err)
		}
		row := finish(denied, "failed")
		cfg, err := row.Config.Decode[model.RunConfig]()
		if err != nil || len(cfg.Invocation.Sources) != 0 || !strings.Contains(strings.ToLower(row.Reason), "permission") {
			t.Fatal("revoked read did not fail under current authority", row.Reason, err)
		}
	})
}

func TestPlainRunAndOriginalWriteHistory(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		fixture := newPluginFixture(t, store, handle)
		queries := execution.New(store, fixture.s.records, nil, nil)
		if err := fixture.registry.Register(append(morningtool.AutomationEntries(fixture.s.accounts, fixture.s, queries), fixture.catalog.Entries()...)...); err != nil {
			t.Fatal(err)
		}
		entry := model.PluginTool{Script: "scan.js", Description: "Start a retention scan", ChatEntry: "Collect support requests", OutputKind: "run", Parameters: map[string]string{"table": "table"}, InputSchema: jsontext.Value(`{"type":"object","required":["table"],"properties":{"mode":{"type":"string"}}}`), OutputSchema: jsontext.Value(`{"type":"object"}`)}
		worker := entry
		worker.Script = "fill.js"
		worker.AgentVisible = new(false)
		worker.ChatEntry = ""
		worker.OutputKind = "table"
		worker.PartialStatus = true
		worker.OutputSchema = jsontext.Value(`{"type":"object","properties":{"status":{"type":"string"}}}`)
		fixture.bundle = model.PluginBundle{Manifest: model.PluginManifest{Name: "retention", Version: "1.0.0", Description: "Retention scanner", Permissions: []string{model.PluginPermLibraryRead, model.PluginPermLibraryWrite}, Tools: map[string]model.PluginTool{"scan": entry, "fill": worker}, Templates: []string{"needs.data"}}, Files: map[string][]byte{"needs.data": []byte(`{"name":"Needs","fields":[{"name":"need","kind":"text","primary":true}],"initialView":{"name":"List","fieldOrder":["need"]}}`), "scan.js": []byte(`export default input=>morning.call('run.start',{function:'retention.fill',input})`), "fill.js": []byte(`export default input=>{if(morning.context.invocation.sources?.length)throw Error('invented material');const table=input.table.ref.nodeID;const saved=morning.call('table.upsert',{table,requestID:morning.context.requestID,rows:[{need:'support'}]});const first=saved.items[0];const receipt=morning.call('table.batch',{requestID:morning.requestID(),items:[{kind:'check',table},{kind:'checkRow',table,row:first.rowID,etag:first.etag},{kind:'insert',table,rows:[{need:'temporary'}],refs:['tmp']},{kind:'delete',table,rows:[{row:{batchRef:'tmp'}}]}]});return {status:'partial',inserted:2,limitations:['room B unavailable'],receipt}}`)}}
		fixture.install(t)
		const input = `{"table":{"path":"/Plugins/retention/needs.data"}}`
		call := func(ctx context.Context, name, args string) string {
			t.Helper()
			out, err := fixture.catalog.Call(ctx, name, "", jsontext.Value(args))
			if err != nil {
				t.Fatal(name, out, err)
			}
			return out
		}
		found := call(fixture.ctx, "search", `{"q":"retention.scan"}`)
		if !strings.Contains(found, "Collect support requests") || strings.Contains(found, "retention.fill") {
			t.Fatal(found)
		}
		start := func(key, args string) model.RunReceipt {
			t.Helper()
			ctx := morningtool.WithAccess(t.Context(), morningtool.Access{Subject: auth.LocalAdmin, Management: true, RequestKey: key, ExecutionID: string(base.NewAgentSessionID())})
			dispatcher, err := fixture.registry.Resolve("call", "call", "", "", nil)
			if err != nil {
				t.Fatal(err)
			}
			target, bound, err := fixture.catalog.ResolveCall(ctx, dispatcher, jsontext.Value(`{"name":"retention.scan","args":`+args+`}`))
			if err != nil {
				t.Fatal(err)
			}
			out, err := fixture.catalog.Execute(ctx, target, bound)
			if err != nil {
				t.Fatal(out, err)
			}
			var receipt model.RunReceipt
			if err := json.Unmarshal([]byte(out), &receipt); err != nil || string(receipt.Summary) != "{}" {
				t.Fatal(out, err)
			}
			return receipt
		}
		first := start("first", input)
		waitAssignment(t, store, first.RunID, "partial")
		if again := start("first", input); again.RunID != first.RunID {
			t.Fatal("replay created a second run", again)
		}
		changed := `{"table":{"path":"/Plugins/retention/needs.data"},"mode":"changed"}`
		ctx := morningtool.WithAccess(t.Context(), morningtool.Access{Subject: auth.LocalAdmin, Management: true, RequestKey: "first"})
		if _, err := fixture.catalog.Call(ctx, "retention.scan", "", jsontext.Value(changed)); !errors.Is(err, errors.ErrConflict) {
			t.Fatal("requestKey accepted different arguments", err)
		}
		worker.PartialStatus = false
		fixture.bundle.Manifest.Tools["fill"] = worker
		fixture.install(t)
		second := start("second", changed)
		row := waitAssignment(t, store, second.RunID, "succeeded")
		cfg, err := row.Config.Decode[model.RunConfig]()
		if err != nil || len(cfg.Sessions) != 0 || len(cfg.Invocation.Sources) != 0 {
			t.Fatal("source scope was invented", err)
		}
		if err := fixture.p.SetEnabled(fixture.ctx, "retention", false); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(call(fixture.ctx, "search", `{"q":"retention.scan"}`), `"retention.scan"`) {
			t.Fatal("disabled package listed")
		}
		if _, err := fixture.catalog.Call(fixture.ctx, "retention.scan", "", jsontext.Value(input)); err == nil {
			t.Fatal("disabled entry executed")
		}
		out := call(fixture.ctx, "run.list", fmt.Sprintf(`{"runID":%q}`, first.RunID))
		var history struct {
			model.ExecutionFacts
			Status string
			Result struct {
				Status      string
				Inserted    int
				Limitations []string
				Receipt     model.WorkspaceWriteResult
			}
		}
		if err := json.Unmarshal([]byte(out), &history, json.MatchCaseInsensitiveNames(true)); err != nil || history.ScriptReceiptID == "" || history.Status != "partial" || history.Result.Inserted != 2 || history.Result.Status != "partial" || !slices.Equal(history.Result.Limitations, []string{"room B unavailable"}) {
			t.Fatal(out, err)
		}
		if len(history.Targets) != 2 || history.Targets[0].RowID != "" || history.Targets[0].Ref.AdmissionPath != "/Plugins/retention/needs.data" || history.Targets[1].Ref.AdmissionPath != "/Plugins/retention" {
			t.Fatalf("selected targets must contain the bound table and package directory, not checked or deleted rows: %+v", history.Targets)
		}
		tree := call(fixture.ctx, "system.audit", fmt.Sprintf(`{"kind":"script_receipt","id":%q}`, history.ScriptReceiptID))
		var records []scriptmodel.Record
		if err := json.Unmarshal([]byte(tree), &records); err != nil {
			t.Fatal(err)
		}
		var original model.WorkspaceWriteResult
		for _, record := range records {
			if record.Name == "table.batch" && record.ParentID == history.ScriptReceiptID {
				if err := json.Unmarshal([]byte(record.Output), &original); err != nil {
					t.Fatal(err)
				}
			}
		}
		items := original.Items
		if original.RequestID != history.Result.Receipt.RequestID || original.Status != "committed" || len(items) != 4 || items[0].Action != "check" || items[0].Status != "unchanged" || items[1].Action != "checkRow" || items[1].Status != "unchanged" || items[1].RowID == "" || items[2].Action != "insert" || items[2].Status != "applied" || items[3].Action != "delete" || items[3].Status != "applied" || items[3].RowID == "" || items[2].RowID != items[3].RowID {
			t.Fatalf("lost original check, checked row, insert or deletion: %+v", original)
		}
		var count int64
		if err := handle.Read().Model(&model.WorkspaceRow{}).Where("table_id = ?", history.Targets[0].Ref.NodeID).Count(&count).Error; err != nil || count != 2 {
			t.Fatalf("expected one surviving row per independent admission, got %d (%v)", count, err)
		}
	})
}
