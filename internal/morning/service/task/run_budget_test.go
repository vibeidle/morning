package task

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	executionservice "github.com/vibeidle/morning/internal/morning/service/execution"
	"github.com/vibeidle/morning/internal/morning/service/plugin"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	runtime "github.com/vibeidle/morning/internal/script"
	scriptmodel "github.com/vibeidle/morning/internal/script/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

type timedWorker struct {
	plugin.Runtime
	test *testing.T
}

func (worker timedWorker) Run(ctx context.Context, req runtime.Request) (result runtime.Result, err error) {
	if req.Filename != "check.js" {
		return worker.Runtime.Run(ctx, req)
	}
	deadline, limited := ctx.Deadline()
	remaining := time.Until(deadline)
	synctest.Test(worker.test, func(t *testing.T) {
		clock := t.Context()
		if limited {
			var cancel context.CancelFunc
			clock, cancel = context.WithTimeout(clock, remaining)
			defer cancel()
		}
		result, err = runtime.New().Run(clock, req, "fixture", worker, worker, runtime.DefaultLimits())
	})
	return result, err
}

func (timedWorker) Resolve(_ context.Context, name string, _ jsontext.Value) (runtime.Operation, error) {
	if name != "wait" {
		return runtime.Operation{}, errors.ErrNotFound
	}
	return runtime.Operation{ReadOnly: true, Invoke: func(ctx context.Context, _ *runtime.State, _ string) (jsontext.Value, error) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(125 * time.Second):
			return jsontext.Value(`{"done":true}`), nil
		}
	}}, nil
}

func (timedWorker) Save(context.Context, scriptmodel.Record) error { return nil }

type stallWorker struct{ plugin.Runtime }

func (worker stallWorker) Run(ctx context.Context, req runtime.Request) (runtime.Result, error) {
	return worker.Runtime.Run(runtime.WithStallThreshold(ctx, 200*time.Millisecond), req)
}

func TestRunOwnedTreeProgress(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		fixture := pluginServices(t, store, handle, func(real plugin.Runtime) plugin.Runtime { return stallWorker{real} }, func(ctx context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			select {
			case <-ctx.Done():
				return llm.Response{}, context.Cause(ctx)
			case <-time.After(600 * time.Millisecond):
				return llm.Response{Status: "completed", Text: "ready", Message: llm.TextMessage(llm.RoleAssistant, "ready")}, nil
			}
		})
		fixture.s.runTimeoutSeconds = 0
		fixture.bundle.Manifest.Description += " llm.generate execute"
		for _, sample := range []struct{ name, code, status string }{
			{"root spin", `export default ()=>{for(;;){}}`, "failed"},
			{"nested spin", `export default ()=>morning.call('execute',{code:"export default ()=>{for(;;){}}"})`, "failed"},
			{"nested computation with model in flight", `export default async ()=>{
                const model=morning.llm.generate({parallel:true,prompt:"fixture"});
                const count=morning.call('execute',{code:"export default ()=>{const finish=Date.now()+400;while(Date.now()<finish){}return 1}"});
                if(count!==1 || (await model).text!=="ready") throw Error("incomplete work");
                return {done:true};}`, "succeeded"},
		} {
			t.Run(sample.name, func(t *testing.T) {
				fixture.bundle.Files["check.js"] = []byte(sample.code)
				fixture.install(t)
				rule, err := fixture.s.Create(fixture.ctx, auth.LocalAdmin, model.AutomationChanges{Name: new(sample.name), Action: &model.AutomationAction{Kind: "tool", Tool: "local-followup.check", Input: jsontext.Value(`{}`)}})
				if err != nil {
					t.Fatal(err)
				}
				run, err := fixture.s.Start(fixture.ctx, auth.LocalAdmin, rule.ID)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = fixture.s.engine.Cancel(run.ID) })
				ctx, cancel := context.WithTimeout(fixture.ctx, 4*time.Second)
				defer cancel()
				if err := fixture.s.engine.Wait(ctx, run.ID); err != nil {
					t.Fatal(err)
				}
				saved, err := fixture.s.records.Run(ctx, run.ID)
				if err != nil || saved.Status != sample.status || sample.status == "failed" && !strings.Contains(saved.Error, "stalled") {
					t.Fatalf("persisted Run %s, error %q (%v)", saved.Status, saved.Error, err)
				}
			})
		}
	})
}

func TestRunOwnedCancelModels(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		entered := make(chan string, 11)
		exited := make(chan string, 11)
		fixture := pluginServices(t, store, handle, nil, func(ctx context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			prompt := req.Messages[0].Text()
			entered <- prompt
			<-ctx.Done()
			exited <- prompt
			return llm.Response{}, ctx.Err()
		})
		fixture.bundle.Manifest.Description += " llm.generate agent.run"
		fixture.bundle.Files["check.js"] = []byte(`export default async ()=>{
            morning.call('doc.write',{path:"/Plugins/local-followup/committed.md",requestID:morning.requestID(),content:"before cancel"});
            await Promise.all(Array.from({length:11},(_,i)=>i===0?morning.agent.run({parallel:true,prompt:String(i),maxSteps:1}):morning.llm.generate({parallel:true,prompt:String(i)})));
            return {done:true};}`)
		fixture.install(t)
		rule, err := fixture.s.Create(fixture.ctx, auth.LocalAdmin, model.AutomationChanges{Name: new("Cancel models"), PermissionMode: new(model.ChatPermissionFullAccess), Action: &model.AutomationAction{Kind: "tool", Tool: "local-followup.check", Input: jsontext.Value(`{}`)}})
		if err != nil {
			t.Fatal(err)
		}
		run, err := fixture.s.Start(fixture.ctx, auth.LocalAdmin, rule.ID)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = fixture.s.engine.Cancel(run.ID) })
		ctx, cancel := context.WithTimeout(fixture.ctx, 5*time.Second)
		defer cancel()
		active := map[string]bool{}
		finished := make(chan struct{})
		go func() { _ = fixture.s.engine.Wait(ctx, run.ID); close(finished) }()
		for range 10 {
			select {
			case prompt := <-entered:
				active[prompt] = true
			case <-finished:
				t.Fatal("Run ended before ten model calls entered")
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		}
		if err := executionservice.New(store, fixture.s.records, fixture.s.engine, nil).Cancel(ctx, run.ID); err != nil {
			t.Fatal(err)
		}
		<-finished
		saved, err := fixture.s.records.Run(ctx, run.ID)
		if err != nil || saved.Status != "canceled" || len(active) != 10 || len(exited) != 10 || len(entered) != 0 {
			t.Fatalf("Run %s, active %d exited %d extra %d: %v", saved.Status, len(active), len(exited), len(entered), err)
		}
		var node model.WorkspaceNode
		if err := handle.Read().Where("name = ?", "committed.md").First(&node).Error; err != nil || node.Content != "before cancel" {
			t.Fatalf("committed write %q: %v", node.Content, err)
		}
	})
}

func TestRunOwnedLongWorker(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		fixture := newPluginFixture(t, store, handle)
		fixture.s.runTimeoutSeconds = 0
		fixture.bundle.Manifest.Description += " text.fold"
		fixture.bundle.Files["check.js"] = []byte(`export default ()=>{
            for(let i=0;i<298;i++) morning.call("text.fold",{values:["A"]});
            for(let i=0;i<2;i++) morning.call('doc.write',{path:"/Plugins/local-followup/piece"+i+".md",requestID:morning.requestID(),content:"m".repeat(530000)});
            return {done:true};}`)
		fixture.install(t)
		rule, err := fixture.s.Create(fixture.ctx, auth.LocalAdmin, model.AutomationChanges{Name: new("Long worker"), PermissionMode: new(model.ChatPermissionFullAccess), Action: &model.AutomationAction{Kind: "tool", Tool: "local-followup.check", Input: jsontext.Value(`{}`)}})
		if err != nil {
			t.Fatal(err)
		}
		run, err := fixture.s.Start(fixture.ctx, auth.LocalAdmin, rule.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := fixture.s.engine.Wait(fixture.ctx, run.ID); err != nil {
			t.Fatal(err)
		}
		saved, err := fixture.s.records.Run(fixture.ctx, run.ID)
		if err != nil || saved.Status != "succeeded" || !saved.DeadlineAt.IsZero() {
			t.Fatalf("Run %s deadline %v: %s (%v)", saved.Status, saved.DeadlineAt, saved.Error, err)
		}
		var rows []model.WorkspaceNode
		if err := handle.Read().Where("name IN ?", []string{"piece0.md", "piece1.md"}).Find(&rows).Error; err != nil || len(rows) != 2 {
			t.Fatalf("committed documents %d: %v", len(rows), err)
		}
		for _, row := range rows {
			if row.Content != strings.Repeat("m", 530000) {
				t.Fatalf("incomplete document %s", row.Name)
			}
		}
	})
}

func TestRunStartClaimBudget(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		fixture := pluginFixtureWithRuntime(t, store, handle, func(real plugin.Runtime) plugin.Runtime { return timedWorker{real, t} })
		fixture.bundle.Files["check.js"] = []byte(`export default ()=>morning.call('wait',{})`)
		fixture.bundle.Files["create.js"] = []byte(`export default ()=>morning.call("run.start",{function:"local-followup.check",input:{}})`)
		fixture.install(t)
		ctx, cancel := context.WithTimeout(morningtool.WithAccess(t.Context(), morningtool.Access{Subject: auth.LocalAdmin, ChatSessionID: "chat", ExecutionID: string(base.NewAgentSessionID()), Management: true}), 60*time.Second)
		defer cancel()
		for _, budget := range []int64{1800, 0, 60} {
			fixture.s.mu.Lock()
			fixture.s.runTimeoutSeconds = budget
			fixture.s.mu.Unlock()
			out, err := fixture.catalog.Call(ctx, "local-followup.create", "", jsontext.Value(`{}`))
			if err != nil {
				t.Fatal(err)
			}
			var receipt model.RunReceipt
			if err := json.Unmarshal([]byte(out), &receipt); err != nil {
				t.Fatal(err)
			}
			if err := fixture.s.engine.Wait(ctx, receipt.RunID); err != nil {
				t.Fatal(err)
			}
			saved, err := fixture.s.records.Run(ctx, receipt.RunID)
			if err != nil {
				t.Fatal(err)
			}
			if budget == 60 {
				if saved.Status != "failed" || saved.Error != "Execution deadline exceeded" {
					t.Fatalf("60s Run: %s %s", saved.Status, saved.Error)
				}
			} else if saved.Status != "succeeded" {
				t.Fatalf("%ds Run: %s %s", budget, saved.Status, saved.Error)
			}
			waitAssignment(t, store, receipt.RunID, saved.Status)
		}
		if _, err := fixture.catalog.Call(ctx, "local-followup.check", "", jsontext.Value(`{}`)); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("synchronous call: %v", err)
		}
		var count int64
		if err := handle.Read().Model(&model.RunAssignment{}).Count(&count).Error; err != nil || count != 3 {
			t.Fatalf("assignment count %d: %v", count, err)
		}
	})
}
