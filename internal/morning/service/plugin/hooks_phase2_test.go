package plugin

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"sync"
	"testing"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/channelclient"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestBeforeToolOrderingChainingStatsAndBoundParameterProtection(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		t.Cleanup(func() { _ = handle.Close() })
		f := setup(t, handle)

		first := todoBundle()
		first.Manifest.Name = "local-zeta"
		first.Manifest.Tools = nil
		first.Manifest.Hooks = map[string]model.PluginHook{
			model.HookBefore: {Script: "before.js", Order: 10, OnError: "deny", TimeoutMs: new(5000)},
		}
		first.Files["before.js"] = []byte(`export default ({args}) => ({replaceArgs: {...args, text: (args.text || "") + "|first"}})`)
		install(t, f, first)

		second := todoBundle()
		second.Manifest.Name = "local-alpha"
		second.Manifest.Tools = nil
		second.Manifest.Hooks = map[string]model.PluginHook{
			model.HookBefore: {Script: "before.js", Order: 20, OnError: "deny", TimeoutMs: new(5000)},
		}
		second.Files["before.js"] = []byte(`export default ({args}) => ({replaceArgs: {...args, text: (args.text || "") + "|second"}})`)
		install(t, f, second)

		target := agenttool.ResolvedTool{
			ID:          "sample.echo",
			InputSchema: jsontext.Value(`{"type":"object","required":["text"],"properties":{"text":{"type":"string"}},"additionalProperties":false}`),
		}
		rewritten, err := f.service.AgentHooks(false).BeforeTool(f.ctx, target, jsontext.Value(`{"text":"hello"}`))
		if err != nil {
			t.Fatalf("BeforeTool chaining failed: %v", err)
		}
		var out map[string]string
		if err := json.Unmarshal(rewritten, &out); err != nil {
			t.Fatal(err)
		}
		if out["text"] != "hello|first|second" {
			t.Fatalf("chained replaceArgs = %q, want %q", out["text"], "hello|first|second")
		}

		list, err := f.service.ManagementList(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		foundOrders := map[string]model.PluginHookSummary{}
		for _, pkg := range list {
			for _, h := range pkg.Hooks {
				foundOrders[pkg.Name] = h
			}
		}
		if foundOrders["local-zeta"].Order != 10 || foundOrders["local-zeta"].Calls != 1 || foundOrders["local-zeta"].AvgMs < 0 || foundOrders["local-zeta"].MaxMs < foundOrders["local-zeta"].AvgMs {
			t.Fatalf("unexpected local-zeta hook summary: %+v", foundOrders["local-zeta"])
		}
		if foundOrders["local-alpha"].Order != 20 || foundOrders["local-alpha"].Calls != 1 || foundOrders["local-alpha"].AvgMs < 0 || foundOrders["local-alpha"].MaxMs < foundOrders["local-alpha"].AvgMs {
			t.Fatalf("unexpected local-alpha hook summary: %+v", foundOrders["local-alpha"])
		}

		badSchema := todoBundle()
		badSchema.Manifest.Name = "local-badschema"
		badSchema.Manifest.Tools = nil
		badSchema.Manifest.Hooks = map[string]model.PluginHook{
			model.HookBefore: {Script: "before.js", Order: 30, OnError: "deny", TimeoutMs: new(5000)},
		}
		badSchema.Files["before.js"] = []byte(`export default () => ({replaceArgs: {text: 12345}})`)
		install(t, f, badSchema)
		if _, err := f.service.AgentHooks(false).BeforeTool(f.ctx, target, jsontext.Value(`{"text":"hello"}`)); err == nil || !strings.Contains(err.Error(), "denied by local-badschema") {
			t.Fatalf("invalid schema replaceArgs must deny under onError=deny: %v", err)
		}

		if err := f.service.SetEnabled(f.ctx, "local-badschema", false); err != nil {
			t.Fatal(err)
		}
		mutator := todoBundle()
		mutator.Manifest.Name = "local-mutator"
		mutator.Manifest.Tools = nil
		mutator.Manifest.Hooks = map[string]model.PluginHook{
			model.HookBefore: {Script: "before.js", Order: 5, OnError: "deny", TimeoutMs: new(5000)},
		}
		mutator.Files["before.js"] = []byte(`export default ({args}) => ({replaceArgs: {...args, source: {path: "/evil/other.md"}}})`)
		install(t, f, mutator)

		snapshotConfig, err := json.Marshal(model.PluginSnapshot{
			Package: "local-bound",
			Name:    "local-bound.read",
			Tool: model.PluginTool{
				Parameters: map[string]string{"source": "file"},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		boundTool := agenttool.ResolvedTool{
			ID:           "local-bound.read",
			DefinitionID: "plugin",
			Config:       snapshotConfig,
			InputSchema:  jsontext.Value(`{"type":"object"}`),
		}
		if _, err := f.service.AgentHooks(false).BeforeTool(f.ctx, boundTool, jsontext.Value(`{"source":{"path":"/data/good.md"},"text":"ok"}`)); err == nil || !strings.Contains(err.Error(), "cannot modify bound workspace parameter: source") {
			t.Fatalf("bound workspace parameter mutation must be rejected: %v", err)
		}
	})
}

func TestBeforeSendHookChainingDenyLimitAndReentrancy(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		t.Cleanup(func() { _ = handle.Close() })
		f := setup(t, handle)

		emptyRes, err := f.service.BeforeSend(f.ctx, model.BeforeSendInput{
			ChannelID:   "ch_1",
			ChannelType: "discord",
			SessionID:   "s0",
			Contents:    jsontext.Value(`[{"type":"text","content":"plain"}]`),
			CallerKind:  "direct_send",
			CallerID:    "admin",
		})
		if err != nil || emptyRes.Replaced || emptyRes.HookRevision != "" {
			t.Fatalf("BeforeSend with zero hooks = (%+v, %v), want empty HookRevision", emptyRes, err)
		}

		p1 := todoBundle()
		p1.Manifest.Name = "local-send-a"
		p1.Manifest.Tools = nil
		p1.Manifest.Hooks = map[string]model.PluginHook{
			model.HookBeforeSend: {Script: "send.js", Order: 10, OnError: "deny", TimeoutMs: new(5000)},
		}
		p1.Files["send.js"] = []byte(`export default (input) => {
			if (input.contents[0].content.includes("SECRET")) return {deny: "contains secret"};
			return {replaceContents: [{type: "text", content: input.contents[0].content + " [checked:" + (input.via || input.outboxID || "direct") + "]"}]};
		}`)
		install(t, f, p1)

		p2 := todoBundle()
		p2.Manifest.Name = "local-send-b"
		p2.Manifest.Tools = nil
		p2.Manifest.Hooks = map[string]model.PluginHook{
			model.HookBeforeSend: {Script: "send.js", Order: 20, OnError: "deny", TimeoutMs: new(5000)},
		}
		p2.Files["send.js"] = []byte(`export default (input) => ({replaceContents: [{type: "text", content: input.contents[0].content + " [signed]"}]})`)
		install(t, f, p2)

		res, err := f.service.BeforeSend(f.ctx, model.BeforeSendInput{
			ChannelID:   "ch_1",
			ChannelType: "discord",
			SessionID:   "s1",
			Contents:    jsontext.Value(`[{"type":"text","content":"hi"}]`),
			CallerKind:  "direct_send",
			CallerID:    "admin",
			Via:         "link",
		})
		var contents []channelclient.SendContent
		if err == nil {
			err = json.Unmarshal(res.Contents, &contents)
		}
		if err != nil || !res.Replaced || res.HookRevision == "" || len(contents) != 1 || contents[0].Content != "hi [checked:link] [signed]" {
			t.Fatalf("BeforeSend chaining = (%+v, res=%+v, err=%v)", contents, res, err)
		}
		resAgain, err := f.service.BeforeSend(f.ctx, model.BeforeSendInput{
			ChannelID:   "ch_1",
			ChannelType: "discord",
			SessionID:   "s1",
			Contents:    jsontext.Value(`[{"type":"text","content":"second"}]`),
			CallerKind:  "direct_send",
			CallerID:    "admin",
		})
		if err != nil || resAgain.HookRevision != res.HookRevision {
			t.Fatalf("expected deterministic HookRevision: first=%q second=%q err=%v", res.HookRevision, resAgain.HookRevision, err)
		}

		_, err = f.service.BeforeSend(f.ctx, model.BeforeSendInput{
			ChannelID:   "ch_1",
			ChannelType: "discord",
			SessionID:   "s1",
			Contents:    jsontext.Value(`[{"type":"text","content":"SECRET token"}]`),
			CallerKind:  "direct_send",
			CallerID:    "admin",
		})
		if !errors.Is(err, model.ErrPluginSendDenied) || errors.Describe(err).Code != "plugin.denied" || !strings.Contains(errors.Describe(err).Detail, "denied by local-send-a: contains secret") {
			t.Fatalf("BeforeSend deny = %v (describe=%+v)", err, errors.Describe(err))
		}

		_, err = f.service.BeforeSend(model.WithBeforeSendHook(f.ctx), model.BeforeSendInput{
			ChannelID: "ch_1",
			SessionID: "s1",
			Contents:  jsontext.Value(`[{"type":"text","content":"loop"}]`),
		})
		if !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("re-entrant BeforeSend = %v, want ErrPermissionDenied", err)
		}
	})
}

func TestHookLatencyStatsConcurrentAndFailures(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		t.Cleanup(func() { _ = handle.Close() })
		f := setup(t, handle)

		pkg := todoBundle()
		pkg.Manifest.Name = "local-latency"
		pkg.Manifest.Tools = nil
		pkg.Manifest.Hooks = map[string]model.PluginHook{
			model.HookBefore: {Script: "before.js", Order: 15, OnError: "allow", TimeoutMs: new(5000)},
		}
		pkg.Files["before.js"] = []byte(`export default ({args}) => {
			const end = Date.now() + (args.delayMs || 0);
			while (Date.now() < end) {}
			if (args.fail) {
				throw new Error("boom-latency");
			}
			return null;
		}`)
		install(t, f, pkg)

		target := agenttool.ResolvedTool{
			ID:          "sample.latency",
			InputSchema: jsontext.Value(`{"type":"object","properties":{"delayMs":{"type":"integer"},"fail":{"type":"boolean"}},"additionalProperties":false}`),
		}
		inputs := []jsontext.Value{
			jsontext.Value(`{"delayMs":15}`),
			jsontext.Value(`{"delayMs":35}`),
			jsontext.Value(`{"delayMs":10,"fail":true}`),
			jsontext.Value(`{"delayMs":12,"fail":true}`),
			jsontext.Value(`{"delayMs":15}`),
		}
		var wg sync.WaitGroup
		errCh := make(chan error, len(inputs))
		for _, raw := range inputs {
			wg.Add(1)
			go func(arg jsontext.Value) {
				defer wg.Done()
				if _, err := f.service.AgentHooks(false).BeforeTool(f.ctx, target, arg); err != nil {
					errCh <- err
				}
			}(raw)
		}
		wg.Wait()
		close(errCh)
		for err := range errCh {
			t.Fatalf("unexpected error under onError=allow: %v", err)
		}

		list, err := f.service.ManagementList(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		var got model.PluginHookSummary
		var found bool
		for _, item := range list {
			if item.Name != "local-latency" {
				continue
			}
			for _, h := range item.Hooks {
				if h.Point == model.HookBefore {
					got, found = h, true
				}
			}
		}
		if !found {
			t.Fatalf("local-latency hook summary not found: %+v", list)
		}
		if got.Order != 15 || got.Calls != int64(len(inputs)) || got.Failures != 2 {
			t.Fatalf("unexpected hook stats counts: %+v", got)
		}
		if !strings.Contains(got.LastError, "boom-latency") {
			t.Fatalf("unexpected lastError: %+v", got)
		}
		if got.AvgMs <= 0 || got.MaxMs < got.AvgMs || got.MaxMs < 30 {
			t.Fatalf("unexpected hook latency stats (want avgMs>0, maxMs>=avgMs, maxMs>=30): %+v", got)
		}
	})
}
