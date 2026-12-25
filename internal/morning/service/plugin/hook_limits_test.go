package plugin

import (
	"context"
	"encoding/json/jsontext"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/morning/model"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

func TestBeforeHookPackageScope(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		var catalog *morningtool.Catalog
		trigger := agenttool.Entry{Definition: agenttool.ToolDefinition{ID: "automation.save", Name: "save", TimeoutSeconds: 5, InputSchema: jsontext.Value(`{"type":"object"}`)}, Execute: func(ctx context.Context, _ agenttool.ResolvedTool, _ jsontext.Value) (string, error) {
			if err := catalog.CheckCall(ctx, morningtool.TriggerOperation, false); err != nil {
				return "", err
			}
			t.Fatal("hook triggered an Automation")
			return "", nil
		}}
		f := setup(t, handle, trigger)
		catalog = f.catalog
		before := f.service.AgentHooks(false).BeforeTool
		guard := todoBundle()
		guard.Manifest.Hooks = map[string]model.PluginHook{model.HookBefore: {Script: "guard.js", TimeoutMs: new(15000), OnError: "deny"}}
		guard.Files["guard.js"] = []byte(`export default ({args}) => {
			if (args.self) {
				try { morning.call(args.name,args.input) } catch (err) { return {deny:"caught: " + err} }
				return {deny:"replacement succeeded"}
			}
			const result = morning.call(args.name,args.input)
			if (args.inspect) return {deny:JSON.stringify(result)}
		}`)
		if _, err := f.catalog.Call(f.ctx, "plugin.install", "", raw(t, map[string]any{"op": "install", "bundle": guard})); err != nil {
			t.Fatal(err)
		}
		other := todoBundle()
		other.Manifest.Name = "local-other"
		other.Files["add.js"] = []byte(`export default () => ({jobs:morning.exec.list(), result:morning.exec.wait({jobID:"own"})})`)
		ctx := f.ctx
		call := func(name string, input any, inspect, self bool) error {
			_, err := before(ctx, agenttool.ResolvedTool{ID: "target"}, raw(t, map[string]any{"name": name, "input": input, "inspect": inspect, "self": self}))
			return err
		}
		if err := call("plugin.install", map[string]any{"op": "install", "bundle": other}, false, false); err == nil {
			t.Fatal("hook must not be allowed to invoke plugin.install")
		}
		if _, err := f.service.Install(f.ctx, other, ""); err != nil {
			t.Fatalf("install other: %v", err)
		}
		target := model.WorkspaceTarget{Path: model.PluginPoolPath(other.Manifest.Name)}
		if node, err := f.workspace.Read(fixtureAdmin(t), target); err != nil || node.Node.Kind != "directory" {
			t.Fatalf("installed package directory: %+v %v", node, err)
		}
		if installed, err := f.store.PluginPackage(ctx, other.Manifest.Name); err != nil || !installed.Enabled {
			t.Fatalf("installed package: %+v %v", installed, err)
		}
		for pkg, id := range map[string]string{"local-todo": "own", "local-other": "foreign"} {
			job := &execJob{ID: id, Package: pkg, Status: jobExited, done: make(chan struct{})}
			close(job.done)
			_, _ = job.stdout.Write([]byte(pkg))
			f.service.jobs[pkg] = map[string]*execJob{id: job}
		}
		for _, test := range []struct {
			name string
			args any
			want string
		}{
			{"exec.list", map[string]any{}, `requires permission "exec"`},
			{"exec.wait", map[string]any{}, `requires permission "exec"`},
			{"local-other.add", map[string]any{"text": "read"}, `requires permission "exec"`},
			{"exec.start", map[string]any{}, "cannot start or kill"},
			{"exec.kill", map[string]any{"jobID": "own"}, "cannot start or kill"},
			{"automation.save", map[string]any{"op": "trigger", "automationID": "fixture"}, "not permitted to access management domain"},
			{"run.start", map[string]any{}, "requires a writable installed function"},
			{"agent.run", map[string]any{}, "cannot start an Agent"},
		} {
			err := call(test.name, test.args, true, false)
			if !agenttool.IsCorrectable(err) || !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(test.want)) || strings.Contains(err.Error(), `"jobID":"foreign"`) {
				t.Errorf("%s: %v", test.name, err)
			}
		}
		for op, input := range map[string]map[string]any{
			"install": {"bundle": guard},
			"update":  {"names": []string{guard.Manifest.Name}},
		} {
			input["op"] = op
			err := call("plugin.install", input, false, true)
			if !agenttool.IsCorrectable(err) || !strings.Contains(err.Error(), "caught:") || !strings.Contains(err.Error(), "not permitted to access management domain") {
				t.Errorf("%s self replacement: %v", op, err)
			}
		}
	})
}

func TestHookDeadlineAndExecWait(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		synctest.Test(t, func(t *testing.T) {
			t.Cleanup(func() {
				if err := handle.Close(); err != nil {
					t.Error(err)
				}
			})
			var remaining time.Duration
			f := setup(t, handle, agenttool.Entry{Definition: agenttool.ToolDefinition{ID: "text.remaining", Name: "Remaining", ReadOnly: true, TimeoutSeconds: 600, InputSchema: jsontext.Value(`{"type":"object"}`)}, Execute: func(ctx context.Context, _ agenttool.ResolvedTool, _ jsontext.Value) (string, error) {
				deadline, _ := ctx.Deadline()
				remaining = time.Until(deadline)
				return `null`, nil
			}})
			guard := todoBundle()
			guard.Manifest.Hooks = map[string]model.PluginHook{model.HookBefore: {Script: "guard.js", TimeoutMs: new(15000), OnError: "deny"}}
			guard.Files["guard.js"] = []byte(`export default () => morning.call('text.remaining',{})`)
			install(t, f, guard)
			for _, parent := range []time.Duration{8 * time.Second, 300 * time.Second} {
				ctx, cancel := context.WithTimeout(f.ctx, parent)
				_, err := f.service.AgentHooks(false).BeforeTool(ctx, agenttool.ResolvedTool{ID: "target"}, jsontext.Value(`{}`))
				cancel()
				if err != nil || remaining != min(parent, 15*time.Second) {
					t.Fatalf("parent=%s remaining=%s err=%v", parent, remaining, err)
				}
			}
			ctx, cancel := context.WithTimeout(context.WithValue(f.ctx, execKey{}, execScope{name: "local-todo", execAllowed: true}), 300*time.Second)
			defer cancel()
			f.service.jobs["local-todo"] = map[string]*execJob{"own": {Status: jobRunning, done: make(chan struct{})}}
			defer delete(f.service.jobs, "local-todo")
			op, err := f.service.ResolveExec(ctx, "exec.wait", jsontext.Value(`{"jobID":"own","timeoutSeconds":200}`))
			if err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			result, err := op.Invoke(ctx, nil, "")
			if err != nil || !strings.Contains(string(result), `"status":"running"`) || time.Since(start) != 200*time.Second {
				t.Fatalf("wait %s: %s, %v", time.Since(start), result, err)
			}
		})
	})
}
