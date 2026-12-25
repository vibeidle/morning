package chat

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/agent"
	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	"github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/channelclient"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestBeforeToolReplaceArgsPersistsAndReplaysAcrossCrashRecovery(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		var modelCalls, targetCalls atomic.Int32
		var observedText string
		echo := tool.Entry{
			Definition: tool.ToolDefinition{
				ID:             "fixture_echo",
				Name:           "Echo",
				Description:    "Echo text",
				TimeoutSeconds: 10,
				InputSchema:    jsontext.Value(`{"type":"object","required":["text"],"properties":{"text":{"type":"string"}},"additionalProperties":false}`),
			},
			Execute: func(_ context.Context, _ tool.ResolvedTool, raw jsontext.Value) (string, error) {
				targetCalls.Add(1)
				var in struct {
					Text string `json:"text"`
				}
				if err := json.Unmarshal(raw, &in); err != nil {
					return "", err
				}
				observedText = in.Text
				return "echo:" + in.Text, nil
			},
		}
		generate := compactionModel(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			step := modelCalls.Add(1)
			if step == 1 {
				return toolCallsResponse(toolCallFor(req, "c1", "fixture_echo", jsontext.Value(`{"text":"raw"}`))), nil
			}
			return llm.Response{Status: "completed", Text: "finished", Message: llm.TextMessage(llm.RoleAssistant, "finished")}, nil
		})
		f, packages, _, _, ctx := hookFixture(t, store, h, generate, echo)
		res := restartResources{turnResources: turnResources{f.service.tools}}
		f.service.resources = res
		f.service.settings = turnSettings{`{"permissionMode":"full_access","maxSteps":3,"timeoutSeconds":10}`}

		bundle := hookBundle("local-rewriter", map[string]model.PluginHook{
			model.HookBefore: {Script: "before.js", TimeoutMs: new(5000), Tools: []string{"fixture_echo"}, OnError: "deny"},
		}, map[string][]byte{
			"before.js": []byte(`export default ({args}) => ({replaceArgs: {text: args.text + "+rewritten"}})`),
		})
		putHookBundle(t, ctx, packages, bundle)

		var crashed atomic.Bool
		if err := h.Write().Callback().Update().Before("gorm:update").Register("test:crash_after_replace_hook", func(tx *gorm.DB) {
			if fields, ok := tx.Statement.Dest.(map[string]any); ok && tx.Statement.Table == "agent_session_entries" && fields["status"] == "running" && fields["started_at"] != nil && crashed.CompareAndSwap(false, true) {
				runtime.Goexit()
			}
		}); err != nil {
			t.Fatal(err)
		}

		run := f.send(t, "echo with rewrite")
		f.wait(t, run)
		if !crashed.Load() || targetCalls.Load() != 0 {
			t.Fatalf("expected crash after tool.before replaceArgs before tool execution: crashed=%v targetCalls=%d", crashed.Load(), targetCalls.Load())
		}

		entries, err := f.agents.Store().Entries(ctx, run.AgentSessionID, run.InputEntryID, 0, 0, 30)
		if err != nil {
			t.Fatal(err)
		}
		var savedReplace bool
		for _, entry := range entries {
			if entry.Role != "tool" {
				continue
			}
			for _, rec := range hookRecords(t, entry) {
				if rec.Package == "local-rewriter" && rec.Decision == "replace" && len(rec.Output) > 0 {
					savedReplace = true
				}
			}
		}
		if !savedReplace {
			t.Fatalf("HookRecord.Output was not persisted for durable tool.before replace")
		}

		restarted := rebuildChat(t, f, h, f.service.accounts, f.service.resources, generate)
		if err := restarted.RecoverTurns(t.Context()); err != nil {
			t.Fatal(err)
		}
		f.wait(t, run)
		if targetCalls.Load() != 1 || observedText != "raw+rewritten" {
			t.Fatalf("crash recovery did not replay recorded replaceArgs: targetCalls=%d observedText=%q", targetCalls.Load(), observedText)
		}
		list, err := packages.ManagementList(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(list) != 1 || len(list[0].Hooks) != 1 || list[0].Hooks[0].Calls != 1 {
			t.Fatalf("expected hook to execute exactly once and replay from HookRecord.Output: %+v", list)
		}
	})
}

func TestBeforeToolDurableCrashRecoveryAllDecisionsAndOrderedChaining(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name             string
		hook1Script      string
		wantDecision     string
		wantHook2Calls   int32
		wantHook2Seen    string
		wantTargetCalls  int32
		wantObservedText string
		wantToolError    string
	}{
		{
			name:             "replace_chains_into_second_hook_in_order",
			hook1Script:      `export default ({args}) => { morning.call("text.hook1_tick", {}); return {replaceArgs: {text: args.text + "+step1"}}; }`,
			wantDecision:     "replace",
			wantHook2Calls:   1,
			wantHook2Seen:    "raw+step1",
			wantTargetCalls:  1,
			wantObservedText: "raw+step1+step2",
		},
		{
			name:             "allow_replays_without_mutating_args",
			hook1Script:      `export default () => { morning.call("text.hook1_tick", {}); return {}; }`,
			wantDecision:     "allow",
			wantHook2Calls:   1,
			wantHook2Seen:    "raw",
			wantTargetCalls:  1,
			wantObservedText: "raw+step2",
		},
		{
			name:            "deny_replays_veto_without_running_later_hook_or_tool",
			hook1Script:     `export default () => { morning.call("text.hook1_tick", {}); return {deny: "blocked by policy"}; }`,
			wantDecision:    "deny",
			wantHook2Calls:  0,
			wantTargetCalls: 0,
			wantToolError:   "denied by local-zeta: blocked by policy",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
				var modelCalls, hook1Calls, hook2Calls, targetCalls atomic.Int32
				var hook2Seen, observedText atomic.Value
				var lastToolMessage atomic.Value

				hook1Tick := tool.Entry{
					Definition: tool.ToolDefinition{
						ID:             "text.hook1_tick",
						Name:           "Hook1Tick",
						Description:    "Record hook 1 execution",
						TimeoutSeconds: 10,
						ReadOnly:       true,
						InputSchema:    jsontext.Value(`{"type":"object","additionalProperties":false}`),
					},
					Execute: func(context.Context, tool.ResolvedTool, jsontext.Value) (string, error) {
						hook1Calls.Add(1)
						return `{"ok":true}`, nil
					},
				}
				hook2Probe := tool.Entry{
					Definition: tool.ToolDefinition{
						ID:             "text.hook2_probe",
						Name:           "Hook2Probe",
						Description:    "Record hook 2 observed text",
						TimeoutSeconds: 10,
						ReadOnly:       true,
						InputSchema:    jsontext.Value(`{"type":"object","required":["seen"],"properties":{"seen":{"type":"string"}},"additionalProperties":false}`),
					},
					Execute: func(_ context.Context, _ tool.ResolvedTool, raw jsontext.Value) (string, error) {
						hook2Calls.Add(1)
						var in struct {
							Seen string `json:"seen"`
						}
						if err := json.Unmarshal(raw, &in); err != nil {
							return "", err
						}
						hook2Seen.Store(in.Seen)
						return `{"ok":true}`, nil
					},
				}
				echo := tool.Entry{
					Definition: tool.ToolDefinition{
						ID:             "fixture_echo",
						Name:           "Echo",
						Description:    "Echo text",
						TimeoutSeconds: 10,
						InputSchema:    jsontext.Value(`{"type":"object","required":["text"],"properties":{"text":{"type":"string"}},"additionalProperties":false}`),
					},
					Execute: func(_ context.Context, _ tool.ResolvedTool, raw jsontext.Value) (string, error) {
						targetCalls.Add(1)
						var in struct {
							Text string `json:"text"`
						}
						if err := json.Unmarshal(raw, &in); err != nil {
							return "", err
						}
						observedText.Store(in.Text)
						return "echo:" + in.Text, nil
					},
				}
				generate := compactionModel(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
					for _, msg := range req.Messages {
						if msg.Role == llm.RoleTool {
							lastToolMessage.Store(msg)
						}
					}
					if modelCalls.Add(1) == 1 {
						return toolCallsResponse(toolCallFor(req, "c1", "fixture_echo", jsontext.Value(`{"text":"raw"}`))), nil
					}
					return llm.Response{Status: "completed", Text: "finished", Message: llm.TextMessage(llm.RoleAssistant, "finished")}, nil
				})

				f, packages, _, _, ctx := hookFixture(t, store, h, generate, hook1Tick, hook2Probe, echo)
				res := restartResources{turnResources: turnResources{f.service.tools}}
				f.service.resources = res
				f.service.settings = turnSettings{`{"permissionMode":"full_access","maxSteps":3,"timeoutSeconds":10}`}

				putHookBundle(t, ctx, packages, hookBundle("local-zeta", map[string]model.PluginHook{
					model.HookBefore: {Script: "before.js", Order: 1, TimeoutMs: new(5000), Tools: []string{"fixture_echo"}, OnError: "deny"},
				}, map[string][]byte{
					"before.js": []byte(tc.hook1Script),
				}))
				putHookBundle(t, ctx, packages, hookBundle("local-alpha", map[string]model.PluginHook{
					model.HookBefore: {Script: "before.js", Order: 2, TimeoutMs: new(5000), Tools: []string{"fixture_echo"}, OnError: "deny"},
				}, map[string][]byte{
					"before.js": []byte(`export default ({args}) => { morning.call("text.hook2_probe", {seen: args.text}); return {replaceArgs: {text: args.text + "+step2"}}; }`),
				}))

				var crashed atomic.Bool
				if err := h.Write().Callback().Update().After("gorm:update").Register("test:crash_after_hook1_"+tc.name, func(tx *gorm.DB) {
					if tx.Statement.Table != "agent_session_entries" {
						return
					}
					fields, ok := tx.Statement.Dest.(map[string]any)
					if !ok {
						return
					}
					raw, ok := fields["hooks"].(sqltype.JSON)
					if !ok {
						return
					}
					recs, err := raw.Decode[[]agentmodel.HookRecord]()
					if err != nil {
						return
					}
					for _, rec := range recs {
						if rec.Package == "local-zeta" && rec.Decision == tc.wantDecision && !rec.FinishedAt.IsZero() && crashed.CompareAndSwap(false, true) {
							runtime.Goexit()
						}
					}
				}); err != nil {
					t.Fatal(err)
				}

				run := f.send(t, "run ordered durable hooks")
				f.wait(t, run)
				if !crashed.Load() {
					t.Fatalf("expected crash immediately after hook #1 persisted decision=%q", tc.wantDecision)
				}
				if hook1Calls.Load() != 1 || hook2Calls.Load() != 0 || targetCalls.Load() != 0 {
					t.Fatalf("unexpected pre-recovery counts: hook1=%d hook2=%d target=%d", hook1Calls.Load(), hook2Calls.Load(), targetCalls.Load())
				}

				entries, err := f.agents.Store().Entries(ctx, run.AgentSessionID, run.InputEntryID, 0, 0, 30)
				if err != nil {
					t.Fatal(err)
				}
				var foundHook1 bool
				for _, entry := range entries {
					if entry.Role != "tool" {
						continue
					}
					for _, rec := range hookRecords(t, entry) {
						if rec.Package == "local-zeta" && rec.Decision == tc.wantDecision && !rec.FinishedAt.IsZero() {
							foundHook1 = true
							if tc.wantDecision == "replace" && len(rec.Output) == 0 {
								t.Fatalf("expected persisted Output on replace HookRecord: %+v", rec)
							}
						}
					}
				}
				if !foundHook1 {
					t.Fatalf("missing persisted finished HookRecord for local-zeta decision=%q", tc.wantDecision)
				}

				restarted := rebuildChat(t, f, h, f.service.accounts, f.service.resources, generate)
				if err := restarted.RecoverTurns(t.Context()); err != nil {
					t.Fatal(err)
				}
				f.wait(t, run)

				if hook1Calls.Load() != 1 {
					t.Fatalf("hook #1 re-executed during replay: hook1Calls=%d, want 1", hook1Calls.Load())
				}
				if hook2Calls.Load() != tc.wantHook2Calls {
					t.Fatalf("hook2Calls=%d, want %d", hook2Calls.Load(), tc.wantHook2Calls)
				}
				if tc.wantHook2Seen != "" {
					seen, _ := hook2Seen.Load().(string)
					if seen != tc.wantHook2Seen {
						t.Fatalf("hook #2 received %q, want %q", seen, tc.wantHook2Seen)
					}
				}
				if targetCalls.Load() != tc.wantTargetCalls {
					t.Fatalf("targetCalls=%d, want %d", targetCalls.Load(), tc.wantTargetCalls)
				}
				if tc.wantObservedText != "" {
					got, _ := observedText.Load().(string)
					if got != tc.wantObservedText {
						t.Fatalf("tool received %q, want %q", got, tc.wantObservedText)
					}
				}
				if tc.wantToolError != "" {
					toolMsg, _ := lastToolMessage.Load().(llm.Message)
					if !toolMsg.IsError || !strings.Contains(toolMsg.Text(), tc.wantToolError) {
						t.Fatalf("replayed deny tool result = %+v, want error containing %q", toolMsg, tc.wantToolError)
					}
				}
			})
		})
	}
}

func TestBeforeSendDetachedFromAgentToolCallDurableHookBoundary(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		type sendOutcome struct {
			contents jsontext.Value
			replaced bool
			err      error
		}
		var (
			modelCalls atomic.Int32
			sawDurable atomic.Bool
			outcomes   [3]sendOutcome
			disableErr error
		)
		var packagesRef atomic.Pointer[struct {
			beforeSend func(context.Context, model.BeforeSendInput) (model.BeforeSendResult, error)
			disable    func() error
		}]

		batchSend := tool.Entry{
			Definition: tool.ToolDefinition{
				ID:             "batch_send_probe",
				Name:           "BatchSendProbe",
				Description:    "Invoke BeforeSend multiple times inside one durable tool call",
				TimeoutSeconds: 10,
				InputSchema:    jsontext.Value(`{"type":"object","additionalProperties":false}`),
			},
			Execute: func(execCtx context.Context, _ tool.ResolvedTool, _ jsontext.Value) (string, error) {
				sawDurable.Store(agent.DurableHooks(execCtx))
				ref := packagesRef.Load()

				res1, e1 := ref.beforeSend(execCtx, model.BeforeSendInput{
					ChannelID:   "ch_1",
					ChannelType: "discord",
					SessionID:   "s1",
					Contents:    jsontext.Value(`[{"type":"text","content":"hello"}]`),
					CallerKind:  "agent",
					CallerID:    "agent_1",
				})
				outcomes[0] = sendOutcome{contents: res1.Contents, replaced: res1.Replaced, err: e1}

				res2, e2 := ref.beforeSend(execCtx, model.BeforeSendInput{
					ChannelID:   "ch_1",
					ChannelType: "discord",
					SessionID:   "s2",
					Contents:    jsontext.Value(`[{"type":"text","content":"secret plan"}]`),
					CallerKind:  "agent",
					CallerID:    "agent_1",
				})
				outcomes[1] = sendOutcome{contents: res2.Contents, replaced: res2.Replaced, err: e2}

				disableErr = ref.disable()

				res3, e3 := ref.beforeSend(execCtx, model.BeforeSendInput{
					ChannelID:   "ch_1",
					ChannelType: "discord",
					SessionID:   "s3",
					Contents:    jsontext.Value(`[{"type":"text","content":"secret after disable"}]`),
					CallerKind:  "agent",
					CallerID:    "agent_1",
				})
				outcomes[2] = sendOutcome{contents: res3.Contents, replaced: res3.Replaced, err: e3}

				return `{"ok":true}`, nil
			},
		}

		generate := compactionModel(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			if modelCalls.Add(1) == 1 {
				return toolCallsResponse(toolCallFor(req, "c1", "batch_send_probe", jsontext.Value(`{}`))), nil
			}
			return llm.Response{Status: "completed", Text: "done", Message: llm.TextMessage(llm.RoleAssistant, "done")}, nil
		})

		f, packages, _, _, ctx := hookFixture(t, store, h, generate, batchSend)
		f.service.settings = turnSettings{`{"permissionMode":"full_access","maxSteps":4,"timeoutSeconds":10}`}
		packagesRef.Store(&struct {
			beforeSend func(context.Context, model.BeforeSendInput) (model.BeforeSendResult, error)
			disable    func() error
		}{
			beforeSend: packages.BeforeSend,
			disable:    func() error { return packages.SetEnabled(ctx, "local-send-guard", false) },
		})

		putHookBundle(t, ctx, packages, hookBundle("local-send-guard", map[string]model.PluginHook{
			model.HookBeforeSend: {Script: "before-send.js", TimeoutMs: new(5000), OnError: "deny"},
		}, map[string][]byte{
			"before-send.js": []byte(`export default ({contents}) => {
				const text = (contents && contents[0] && contents[0].content) || "";
				if (text.includes("secret")) {
					return {deny: "contains secret"};
				}
				return {replaceContents: [{type: "text", content: text + " [signed]"}]};
			}`),
		}))

		run := f.send(t, "run two sends inside one durable tool call")
		f.wait(t, run)

		if !sawDurable.Load() {
			t.Fatalf("expected batch_send_probe Execute context to carry durable hook boundary")
		}
		if disableErr != nil {
			t.Fatalf("SetEnabled(false) failed: %v", disableErr)
		}

		if outcomes[0].err != nil || !outcomes[0].replaced {
			t.Fatalf("send[0] unexpected result: replaced=%v err=%v", outcomes[0].replaced, outcomes[0].err)
		}
		var got0 []channelclient.SendContent
		if err := json.Unmarshal(outcomes[0].contents, &got0); err != nil || len(got0) != 1 || got0[0].Content != "hello [signed]" {
			t.Fatalf("send[0] contents = %s (%v), want hello [signed]", outcomes[0].contents, err)
		}

		if !errors.Is(outcomes[1].err, model.ErrPluginSendDenied) || !strings.Contains(outcomes[1].err.Error(), "contains secret") || outcomes[1].replaced {
			t.Fatalf("send[1] should be denied without replaying send[0]: contents=%s replaced=%v err=%v", outcomes[1].contents, outcomes[1].replaced, outcomes[1].err)
		}

		if outcomes[2].err != nil || outcomes[2].replaced {
			t.Fatalf("send[2] after disabling plugin should pass through unmodified: replaced=%v err=%v", outcomes[2].replaced, outcomes[2].err)
		}
		var got2 []channelclient.SendContent
		if err := json.Unmarshal(outcomes[2].contents, &got2); err != nil || len(got2) != 1 || got2[0].Content != "secret after disable" {
			t.Fatalf("send[2] contents = %s (%v), want secret after disable", outcomes[2].contents, err)
		}

		entries, err := f.agents.Store().Entries(ctx, run.AgentSessionID, run.InputEntryID, 0, 0, 30)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			for _, rec := range hookRecords(t, entry) {
				if rec.Point == model.HookBeforeSend {
					t.Fatalf("unexpected durable HookRecord persisted for message.before_send: %+v", rec)
				}
			}
		}
	})
}
