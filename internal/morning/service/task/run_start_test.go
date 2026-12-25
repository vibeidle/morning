package task

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"testing"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/plugin"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	runtime "github.com/vibeidle/morning/internal/script"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

type heldPoolWriter struct {
	plugin.Runtime
	release <-chan struct{}
}

func (writer heldPoolWriter) Run(ctx context.Context, req runtime.Request) (runtime.Result, error) {
	result, err := writer.Runtime.Run(ctx, req)
	if req.Filename == "check.js" && err == nil {
		select {
		case <-writer.release:
		case <-ctx.Done():
			return result, ctx.Err()
		}
	}
	return result, err
}

func TestConcurrentOneOffPoolWritesAndManualFIFO(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		release := make(chan struct{}, 2)
		fixture := pluginFixtureWithRuntime(t, store, handle, func(real plugin.Runtime) plugin.Runtime { return heldPoolWriter{real, release} })
		t.Cleanup(func() { close(release) })
		fixture.bundle.Files["create.js"] = []byte(`export default ()=>morning.call("run.start",{function:"local-followup.check",input:{}})`)
		fixture.bundle.Files["check.js"] = []byte(`export default ()=>morning.call("doc.write",{path:"/Plugins/local-followup/"+morning.context.runID+".md",requestID:morning.context.requestID,content:"done"})`)
		fixture.install(t)
		ctx := morningtool.WithAccess(t.Context(), morningtool.Access{Subject: auth.LocalAdmin, Management: true, ExecutionID: string(base.NewAgentSessionID())})
		var ids [2]base.RunID
		for index := range ids {
			out, err := fixture.catalog.Call(ctx, "local-followup.create", "", jsontext.Value(`{}`))
			if err != nil {
				t.Fatal(err)
			}
			var receipt model.RunReceipt
			if err := json.Unmarshal([]byte(out), &receipt); err != nil {
				t.Fatal(err)
			}
			ids[index] = receipt.RunID
		}
		if ids[0] == ids[1] {
			t.Fatal("distinct calls returned the same Run")
		}
		for _, id := range ids {
			assignment, err := store.Assignment(ctx, id)
			if err != nil || assignment.Status != "claimed" {
				t.Fatalf("same-pool Run %s: assignment %s, %v", id, assignment.Status, err)
			}
			run, err := fixture.s.records.Run(ctx, id)
			if err != nil || run.Status != "running" {
				t.Fatalf("same-pool Run %s: workflow %s, %v", id, run.Status, err)
			}
		}
		for range ids {
			release <- struct{}{}
		}
		for _, id := range ids {
			waitAssignment(t, store, id, "succeeded")
		}
		rule, err := fixture.s.Create(ctx, auth.LocalAdmin, model.AutomationChanges{Name: new("Manual pool writer"), PermissionMode: new(model.ChatPermissionFullAccess), Action: &model.AutomationAction{Kind: "tool", Tool: "local-followup.check", Input: jsontext.Value(`{}`)}})
		if err != nil {
			t.Fatal(err)
		}
		first, err := fixture.s.Start(ctx, auth.LocalAdmin, rule.ID)
		if err != nil || first.Status != "running" {
			t.Fatalf("first manual Run: %s, %v", first.Status, err)
		}
		second, err := fixture.s.Start(ctx, auth.LocalAdmin, rule.ID)
		if err != nil || second.Status != "queued" {
			t.Fatalf("second manual Run: %s, %v", second.Status, err)
		}
		release <- struct{}{}
		waitAssignment(t, store, first.ID, "succeeded")
		waitAssignment(t, store, second.ID, "claimed")
		release <- struct{}{}
		waitAssignment(t, store, second.ID, "succeeded")
	})
}

func TestRunStartInitialTotal(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		fixture := newPluginFixture(t, store, handle)
		fixture.bundle.Files["create.js"] = []byte(`export default units=>morning.call("run.start",{function:"local-followup.check",input:{},summary:{workUnits:units}})`)
		fixture.bundle.Files["check.js"] = []byte(`export default ()=>({done:true})`)
		fixture.install(t)
		ctx := morningtool.WithAccess(t.Context(), morningtool.Access{Subject: auth.LocalAdmin, Management: true, ExecutionID: string(base.NewAgentSessionID())})
		for _, sample := range []struct {
			name, input string
			valid       bool
		}{{"zero", `{"total":0,"meaning":"report"}`, true}} {
			t.Run(sample.name, func(t *testing.T) {
				var before, after int64
				if err := handle.Read().Model(&model.RunAssignment{}).Count(&before).Error; err != nil {
					t.Fatal(err)
				}
				out, err := fixture.catalog.Call(ctx, "local-followup.create", "", jsontext.Value(sample.input))
				if dbErr := handle.Read().Model(&model.RunAssignment{}).Count(&after).Error; dbErr != nil {
					t.Fatal(dbErr)
				}
				if !sample.valid {
					if !agenttool.IsCorrectable(err) || after != before {
						t.Errorf("assignment delta %d, error %v", after-before, err)
					}
					return
				}
				if err != nil || after != before+1 {
					t.Fatalf("zero: assignment delta %d, error %v", after-before, err)
				}
				var receipt model.RunReceipt
				if err := json.Unmarshal([]byte(out), &receipt); err != nil {
					t.Fatal(err)
				}
				waitAssignment(t, store, receipt.RunID, "succeeded")
			})
		}
	})
}

func TestRunStartRedelivery(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		fixture := newPluginFixture(t, store, handle)
		input := jsontext.Value(`{"count":48}`)
		entry := fixture.bundle.Manifest.Tools["create"]
		fixture.bundle.Files["create.js"] = []byte(`export default input=>morning.call("local-followup.plan",input)`)
		entry.Script = "plan.js"
		fixture.bundle.Manifest.Tools["plan"] = entry
		fixture.bundle.Files["plan.js"] = []byte(`export default input=>morning.call("run.start",{function:"local-followup.check",input,summary:{count:input.count}})`)
		fixture.bundle.Files["check.js"] = []byte(`export default input=>({processed:input.count})`)
		fixture.install(t)
		ctx := morningtool.WithAccess(t.Context(), morningtool.Access{Subject: auth.LocalAdmin, Management: true, ExecutionID: string(base.NewAgentSessionID()), ChatSessionID: "originating-chat", RequestKey: "original-tool-call"})
		call := func(args jsontext.Value) (string, error) {
			return fixture.catalog.Call(ctx, "local-followup.create", "", args)
		}
		first, err := call(input)
		if err != nil {
			t.Fatal(err)
		}
		var receipt struct {
			RunID   base.RunID `json:"runID"`
			Summary struct {
				Count int `json:"count"`
			} `json:"summary"`
		}
		if err := json.Unmarshal([]byte(first), &receipt); err != nil || receipt.RunID.Validate() != nil || receipt.Summary.Count != 48 {
			t.Fatalf("receipt %s: %v", first, err)
		}
		if err := fixture.s.engine.Wait(ctx, receipt.RunID); err != nil {
			t.Fatal(err)
		}
		run, err := fixture.s.records.Run(ctx, receipt.RunID)
		if err != nil || run.Status != "succeeded" {
			t.Fatalf("run %s: %s %v", run.Status, run.Error, err)
		}
		cfg, err := run.Config.Decode[model.RunConfig]()
		if err != nil || cfg.OneOff.ChatSessionID != "originating-chat" || cfg.OneOff.RootRunID != receipt.RunID || cfg.Plugin.Name != "local-followup.check" {
			t.Fatalf("accepted work %+v: %v", cfg, err)
		}
		stored, err := fixture.s.records.Content(ctx, run.ResultContentID)
		if err != nil || stored.Data != `{"processed":48}` {
			t.Fatalf("execution result %+v, %v", stored, err)
		}
		replay, err := call(input)
		var count int64
		if dbErr := handle.Read().Model(&model.RunAssignment{}).Count(&count).Error; dbErr != nil {
			t.Fatal(dbErr)
		}
		if count != 1 || replay != first || err != nil {
			t.Fatalf("redelivery created %d assignments, original %s, replay %s, error %v", count, first, replay, err)
		}
		if _, err := call(jsontext.Value(`{"recentMessages":1}`)); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("conflicting input: %v", err)
		}
	})
}

func TestOneOffChildDepthAndOnce(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		fixture := newPluginFixture(t, store, handle)
		fixture.bundle.Files["create.js"] = []byte(`export default input=>morning.call("run.start",{function:input.target,input:{}})`)
		fixture.bundle.Files["check.js"] = []byte(`export default ()=>({ok:true})`)
		fixture.install(t)
		input := jsontext.Value(`{"target":"local-followup.check"}`)
		parent := base.NewRunID()
		root := base.NewRunID()
		access := morningtool.Access{ExecutionID: string(parent), Subject: auth.LocalAdmin, Management: true, ParentRunID: parent, ParentOneOff: &model.OneOffRun{RootRunID: root, Depth: 7, ChatSessionID: "chat"}}
		call := func() (string, error) {
			return fixture.catalog.Call(morningtool.WithAccess(t.Context(), access), "local-followup.create", "", input)
		}
		out, err := call()
		if err != nil {
			t.Fatal(err)
		}
		var receipt model.RunReceipt
		if err := json.Unmarshal([]byte(out), &receipt); err != nil {
			t.Fatal(err)
		}
		row := waitAssignment(t, store, receipt.RunID, "succeeded")
		cfg, err := row.Config.Decode[model.RunConfig]()
		if err != nil || cfg.OneOff.Depth != 8 || cfg.OneOff.ParentRunID != parent || cfg.OneOff.RootRunID != root || cfg.OneOff.ChatSessionID != "chat" {
			t.Fatalf("eighth edge: %+v %s %v", cfg.OneOff, row.Reason, err)
		}
		access.ParentOneOff = cfg.OneOff
		access.ParentRunID = receipt.RunID
		if _, err := call(); err == nil || !strings.Contains(err.Error(), "eight child edges") {
			t.Fatalf("ninth edge: %v", err)
		}
		var count int64
		if err := handle.Read().Model(&model.RunAssignment{}).Count(&count).Error; err != nil || count != 1 {
			t.Fatalf("child assignments %d: %v", count, err)
		}
	})
}

func TestRunStartAuthority(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		fixture := newPluginFixture(t, store, handle)
		fixture.bundle.Files["create.js"] = []byte(`export default args=>morning.call("run.start",args)`)
		read := fixture.bundle.Manifest.Tools["create"]
		read.ReadOnly = true
		fixture.bundle.Manifest.Tools["read"] = read
		fixture.install(t)
		for _, sample := range []struct{ name, input, reason string }{
			{"read", `{"function":"local-followup.check","input":{}}`, "writable"},
			{"create", `{"function":"local-followup.check","input":{},"package":"external"}`, "Supply function"},
			{"create", `{"function":"local-followup.check","input":{},"chatSessionID":"another-chat"}`, "Supply function"},
		} {
			_, err := fixture.catalog.Call(fixture.ctx, "local-followup."+sample.name, "", jsontext.Value(sample.input))
			if err == nil || !strings.Contains(err.Error(), sample.reason) {
				t.Fatalf("%s %s: %v", sample.name, sample.input, err)
			}
		}
		var count int64
		if err := handle.Read().Model(&model.RunAssignment{}).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("admitted %d unauthorized assignments: %v", count, err)
		}
	})
}
