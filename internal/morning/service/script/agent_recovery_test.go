package script

import (
	"context"
	"encoding/json/jsontext"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/vibeidle/morning/internal/agent"
	agentdb "github.com/vibeidle/morning/internal/agent/db"
	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/model"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	runtime "github.com/vibeidle/morning/internal/script"
	scriptdb "github.com/vibeidle/morning/internal/script/db"
	runtimemodel "github.com/vibeidle/morning/internal/script/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
)

type scriptTestModel func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error)

func (f scriptTestModel) Generate(ctx context.Context, req llm.Request, emit func(llm.Event) error) (llm.Response, error) {
	return f(ctx, req, emit)
}

type fixedScriptModels struct{ resolved llm.ResolvedModel }

func (m fixedScriptModels) SelectModel(context.Context, string, llm.Requirements) (llm.ResolvedModel, error) {
	return m.resolved, nil
}

type blockingAuditRecords struct {
	*scriptdb.Store
	blockName   string
	blockStatus string
}

func (r blockingAuditRecords) Save(ctx context.Context, row runtimemodel.Record) error {
	if row.Name == r.blockName && row.Status == r.blockStatus {
		<-ctx.Done()
		return ctx.Err()
	}
	return r.Store.Save(ctx, row)
}

func TestMorningAgentRunToolTimeoutAndWriteFailureRecoverWhileBudgetStops(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		synctest.Test(t, func(t *testing.T) {
			t.Cleanup(func() {
				if err := h.Close(); err != nil {
					t.Error(err)
				}
			})
			ctx := t.Context()
			agentStore := agentdb.New(h)
			if err := agentStore.Migrate(ctx); err != nil {
				t.Fatal(err)
			}
			agents := agent.NewService(agentStore)
			defer agents.Close()
			scriptStore := scriptdb.New(h)
			if err := scriptStore.Migrate(ctx); err != nil {
				t.Fatal(err)
			}

			reg, err := agenttool.NewRegistry(nil)
			if err != nil {
				t.Fatal(err)
			}
			writes := 0
			if err := reg.Register(
				agenttool.Entry{
					Definition: agenttool.ToolDefinition{ID: "slow_read", Name: "Slow read", ReadOnly: true, TimeoutSeconds: 1, InputSchema: jsontext.Value(`{"type":"object"}`)},
					Execute: func(ctx context.Context, _ agenttool.ResolvedTool, _ jsontext.Value) (string, error) {
						<-ctx.Done()
						return "", ctx.Err()
					},
				},
				agenttool.Entry{
					Definition: agenttool.ToolDefinition{ID: "flaky_write", Name: "Flaky write", ReadOnly: false, TimeoutSeconds: 5, InputSchema: jsontext.Value(`{"type":"object"}`)},
					Execute: func(context.Context, agenttool.ResolvedTool, jsontext.Value) (string, error) {
						writes++
						return `{"partial":true}`, errors.ErrConflict.New("conflict after write")
					},
				},
				agenttool.Entry{
					Definition: agenttool.ToolDefinition{ID: "huge_read", Name: "Huge read", ReadOnly: true, TimeoutSeconds: 5, InputSchema: jsontext.Value(`{"type":"object"}`)},
					Execute: func(context.Context, agenttool.ResolvedTool, jsontext.Value) (string, error) {
						return `"` + strings.Repeat("x", 5<<20) + `"`, nil
					},
				},
			); err != nil {
				t.Fatal(err)
			}

			acct := &accounts{principal: auth.Principal{Subject: "admin-1", Kind: auth.LocalAdmin}}
			catalog := morningtool.NewCatalog(acct, resources{reg}, reg, nil)
			resolvedModel := llm.ResolvedModel{ModelID: "test-model", ProviderID: "fixture", Protocol: "openai-responses", Info: llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, ToolCalling: true}}

			var phase int
			var seenWriteMsg string
			modelFn := scriptTestModel(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
				phase++
				switch req.Messages[0].Text() {
				case "timeout_then_write_fail":
					switch phase {
					case 1:
						c := llm.ToolCall{ID: "t1", Name: "slow_read", Arguments: jsontext.Value(`{}`)}
						return llm.Response{Status: "completed", ToolCalls: []llm.ToolCall{c}, Message: llm.Message{Role: llm.RoleAssistant, Parts: []llm.Part{{Type: llm.PartToolCall, ToolCall: &c}}}}, nil
					case 2:
						c := llm.ToolCall{ID: "t2", Name: "flaky_write", Arguments: jsontext.Value(`{}`)}
						return llm.Response{Status: "completed", ToolCalls: []llm.ToolCall{c}, Message: llm.Message{Role: llm.RoleAssistant, Parts: []llm.Part{{Type: llm.PartToolCall, ToolCall: &c}}}}, nil
					default:
						seenWriteMsg = req.Messages[len(req.Messages)-1].Text()
						return llm.Response{Status: "completed", Text: "handled both failures", Message: llm.TextMessage(llm.RoleAssistant, "handled both failures")}, nil
					}
				case "exceed_budget":
					c := llm.ToolCall{ID: "b1", Name: "huge_read", Arguments: jsontext.Value(`{}`)}
					return llm.Response{Status: "completed", ToolCalls: []llm.ToolCall{c}, Message: llm.Message{Role: llm.RoleAssistant, Parts: []llm.Part{{Type: llm.PartToolCall, ToolCall: &c}}}}, nil
				default:
					return llm.Response{Status: "completed", Text: "ok", Message: llm.TextMessage(llm.RoleAssistant, "ok")}, nil
				}
			})

			svc := New(catalog, fixedScriptModels{resolvedModel}, modelFn, agents, scriptStore)
			defer svc.Close()

			runCtx := morningtool.WithAccess(ctx, morningtool.Access{Subject: "admin-1", Management: true})
			res, err := svc.Run(runCtx, runtime.Request{
				Code: `export default () => morning.agent.run({prompt:"timeout_then_write_fail", tools:["slow_read","flaky_write"], maxSteps:4})`,
			})
			if err != nil {
				t.Fatalf("morning.agent.run should recover from tool timeout and write error, got err=%v", err)
			}
			if !res.WriteAttempted || writes != 1 {
				t.Fatalf("expected WriteAttempted=true and writes=1, got WriteAttempted=%v writes=%d", res.WriteAttempted, writes)
			}
			if !strings.Contains(string(res.Output), "handled both failures") {
				t.Fatalf("unexpected output: %s", res.Output)
			}
			if !strings.HasPrefix(seenWriteMsg, "Note: this tool failed after execution started and side effects may have occurred;") {
				t.Fatalf("write-after error inside morning.agent.run missing prepended warning: %q", seenWriteMsg)
			}

			_, budgetErr := svc.Run(runCtx, runtime.Request{
				Code: `export default () => morning.agent.run({prompt:"exceed_budget", tools:["huge_read"], maxSteps:4})`,
			})
			if !errors.Is(budgetErr, errors.ErrResourceExhausted) {
				t.Fatalf("expected script budget exhaustion to stop morning.agent.run, got %v", budgetErr)
			}

			_, directErr := svc.Run(runCtx, runtime.Request{
				Code: `export default () => { try { morning.call("flaky_write", {}); } catch (e) {} return "should-not-continue"; }`,
			})
			if !errors.Is(directErr, errors.ErrConflict) {
				t.Fatalf("direct JS morning.call should still fail-stop, got %v", directErr)
			}
		})
	})
}

func TestMorningAgentRunAuditSaveTimeoutTerminatesScript(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		synctest.Test(t, func(t *testing.T) {
			t.Cleanup(func() {
				if err := h.Close(); err != nil {
					t.Error(err)
				}
			})
			ctx := t.Context()
			agentStore := agentdb.New(h)
			if err := agentStore.Migrate(ctx); err != nil {
				t.Fatal(err)
			}
			agents := agent.NewService(agentStore)
			defer agents.Close()
			scriptStore := scriptdb.New(h)
			if err := scriptStore.Migrate(ctx); err != nil {
				t.Fatal(err)
			}

			reg, err := agenttool.NewRegistry(nil)
			if err != nil {
				t.Fatal(err)
			}
			var probeCalls, secondCalls int
			if err := reg.Register(
				agenttool.Entry{
					Definition: agenttool.ToolDefinition{ID: "probe_op", Name: "Probe op", ReadOnly: false, TimeoutSeconds: 15, InputSchema: jsontext.Value(`{"type":"object"}`)},
					Execute: func(context.Context, agenttool.ResolvedTool, jsontext.Value) (string, error) {
						probeCalls++
						return `{"ok":true}`, nil
					},
				},
				agenttool.Entry{
					Definition: agenttool.ToolDefinition{ID: "after_op", Name: "After op", ReadOnly: true, TimeoutSeconds: 5, InputSchema: jsontext.Value(`{"type":"object"}`)},
					Execute: func(context.Context, agenttool.ResolvedTool, jsontext.Value) (string, error) {
						secondCalls++
						return `{"ok":true}`, nil
					},
				},
			); err != nil {
				t.Fatal(err)
			}

			acct := &accounts{principal: auth.Principal{Subject: "admin-1", Kind: auth.LocalAdmin}}
			catalog := morningtool.NewCatalog(acct, resources{reg}, reg, nil)
			resolvedModel := llm.ResolvedModel{ModelID: "test-model", ProviderID: "fixture", Protocol: "openai-responses", Info: llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, ToolCalling: true}}

			modelSteps := 0
			modelFn := scriptTestModel(func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
				modelSteps++
				if modelSteps == 1 {
					c1 := llm.ToolCall{ID: "p1", Name: "probe_op", Arguments: jsontext.Value(`{}`)}
					c2 := llm.ToolCall{ID: "p2", Name: "after_op", Arguments: jsontext.Value(`{}`)}
					return llm.Response{Status: "completed", ToolCalls: []llm.ToolCall{c1, c2}, Message: llm.Message{Role: llm.RoleAssistant, Parts: []llm.Part{{Type: llm.PartToolCall, ToolCall: &c1}, {Type: llm.PartToolCall, ToolCall: &c2}}}}, nil
				}
				return llm.Response{Status: "completed", Text: "continued", Message: llm.TextMessage(llm.RoleAssistant, "continued")}, nil
			})

			records := blockingAuditRecords{Store: scriptStore, blockName: "probe_op", blockStatus: "succeeded"}
			svc := New(catalog, fixedScriptModels{resolvedModel}, modelFn, agents, records)
			defer svc.Close()

			runCtx := morningtool.WithAccess(ctx, morningtool.Access{Subject: "admin-1", Management: true})
			_, err = svc.Run(runCtx, runtime.Request{
				Code: `export default () => morning.agent.run({prompt:"run probe", tools:["probe_op","after_op"], maxSteps:4})`,
			})
			if err == nil || errors.Describe(err).Kind != errors.Internal {
				t.Fatalf("expected audit save timeout to terminate with internal error, got %v", err)
			}
			if probeCalls != 1 || secondCalls != 0 || modelSteps != 1 {
				t.Fatalf("audit save timeout must stop subsequent tools and model calls: probeCalls=%d secondCalls=%d modelSteps=%d", probeCalls, secondCalls, modelSteps)
			}
		})
	})
}

func TestMorningAgentRunToolPanicSettlesChildReceiptAndPreservesWrite(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		ctx := t.Context()
		agentStore := agentdb.New(h)
		if err := agentStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		agents := agent.NewService(agentStore)
		defer agents.Close()
		scriptStore := scriptdb.New(h)
		if err := scriptStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}

		reg, err := agenttool.NewRegistry(nil)
		if err != nil {
			t.Fatal(err)
		}
		panicCalls := 0
		if err := reg.Register(agenttool.Entry{
			Definition: agenttool.ToolDefinition{ID: "panic_write", Name: "Panic write", ReadOnly: false, TimeoutSeconds: 5, InputSchema: jsontext.Value(`{"type":"object"}`)},
			Execute: func(context.Context, agenttool.ResolvedTool, jsontext.Value) (string, error) {
				panicCalls++
				panic("unexpected crash after write")
			},
		}); err != nil {
			t.Fatal(err)
		}

		acct := &accounts{principal: auth.Principal{Subject: "admin-1", Kind: auth.LocalAdmin}}
		catalog := morningtool.NewCatalog(acct, resources{reg}, reg, nil)
		resolvedModel := llm.ResolvedModel{ModelID: "test-model", ProviderID: "fixture", Protocol: "openai-responses", Info: llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, ToolCalling: true}}

		steps := 0
		var seenMsg string
		modelFn := scriptTestModel(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			steps++
			if steps == 1 {
				c := llm.ToolCall{ID: "pw1", Name: "panic_write", Arguments: jsontext.Value(`{}`)}
				return llm.Response{Status: "completed", ToolCalls: []llm.ToolCall{c}, Message: llm.Message{Role: llm.RoleAssistant, Parts: []llm.Part{{Type: llm.PartToolCall, ToolCall: &c}}}}, nil
			}
			seenMsg = req.Messages[len(req.Messages)-1].Text()
			return llm.Response{Status: "completed", Text: "recovered after panic", Message: llm.TextMessage(llm.RoleAssistant, "recovered after panic")}, nil
		})

		svc := New(catalog, fixedScriptModels{resolvedModel}, modelFn, agents, scriptStore)
		defer svc.Close()

		runCtx := morningtool.WithAccess(ctx, morningtool.Access{Subject: "admin-1", Management: true})
		res, err := svc.Run(runCtx, runtime.Request{
			Code: `export default () => morning.agent.run({prompt:"run panic write", tools:["panic_write"], maxSteps:4})`,
		})
		if err != nil || !res.WriteAttempted || panicCalls != 1 {
			t.Fatalf("expected recovery with preserved WriteAttempted: res=%+v panicCalls=%d err=%v", res, panicCalls, err)
		}
		if !strings.HasPrefix(seenMsg, "Note: this tool failed after execution started and side effects may have occurred;") {
			t.Fatalf("missing prepended warning after nested panic: %q", seenMsg)
		}
		rows, err := scriptStore.Receipt(ctx, res.ReceiptID, owner("admin-1"))
		if err != nil {
			t.Fatal(err)
		}
		var sawExecute, sawAgentRun, sawChild bool
		for _, row := range rows {
			switch row.Name {
			case "execute":
				sawExecute = true
				if row.Status != "succeeded" || !row.WriteAttempted {
					t.Fatalf("execute receipt = %+v, want succeeded + writeAttempted", row)
				}
			case "agent.run":
				sawAgentRun = true
				if row.Status != "succeeded" || !row.WriteAttempted {
					t.Fatalf("agent.run receipt = %+v, want succeeded + writeAttempted", row)
				}
			case "panic_write":
				sawChild = true
				if row.Status != "failed" || !row.WriteAttempted {
					t.Fatalf("panic_write child receipt = %+v, want failed + writeAttempted", row)
				}
			}
		}
		if !sawExecute || !sawAgentRun || !sawChild {
			t.Fatalf("missing receipt records: execute=%v agentRun=%v child=%v rows=%+v", sawExecute, sawAgentRun, sawChild, rows)
		}
	})
}

func TestDirectJSCallReadOnlyChannelUnavailableStops(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		ctx := t.Context()
		agentStore := agentdb.New(h)
		if err := agentStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		agents := agent.NewService(agentStore)
		defer agents.Close()
		scriptStore := scriptdb.New(h)
		if err := scriptStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}

		reg, err := agenttool.NewRegistry(nil)
		if err != nil {
			t.Fatal(err)
		}
		chID := base.NewChannelID()
		ch := &channels{
			id: chID,
			tools: []model.ChannelTool{
				{ChannelID: chID, Name: "archive.read", Online: true, ReadOnly: true, Description: "Read archive", InputSchema: jsontext.Value(`{"type":"object"}`)},
			},
			callErr: errors.ErrUnavailable.New("channel disconnected"),
		}
		acct := &accounts{principal: auth.Principal{Subject: "admin-1", Kind: auth.LocalAdmin}}
		catalog := morningtool.NewCatalog(acct, resources{reg}, reg, ch)
		resolvedModel := llm.ResolvedModel{ModelID: "test-model", ProviderID: "fixture", Protocol: "openai-responses", Info: llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, ToolCalling: true}}
		svc := New(catalog, fixedScriptModels{resolvedModel}, nil, agents, scriptStore)
		defer svc.Close()

		runCtx := morningtool.WithAccess(ctx, morningtool.Access{Subject: "admin-1", Management: true})
		res, err := svc.Run(runCtx, runtime.Request{
			Code:  `export default (input) => { try { morning.call("archive.read", {}, {channel: input.ch}); } catch (e) {} return "continued"; }`,
			Input: jsontext.Value(`{"ch":"` + string(chID) + `"}`),
		})
		if err == nil || errors.Describe(err).Kind != errors.Unavailable {
			t.Fatalf("direct JS read-only channel disconnect must fail-stop with Unavailable: res=%+v err=%v", res, err)
		}
		if string(res.Output) == `"continued"` || len(ch.calls) != 1 {
			t.Fatalf("direct JS should not continue after channel disconnect: output=%s calls=%d", res.Output, len(ch.calls))
		}
	})
}
