package task

import (
	"context"
	"encoding/json/jsontext"
	"strings"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/agent"
	agentdb "github.com/vibeidle/morning/internal/agent/db"
	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/admin"
	"github.com/vibeidle/morning/internal/morning/service/ai"
	"github.com/vibeidle/morning/internal/morning/service/apikey"
	"github.com/vibeidle/morning/internal/morning/service/events"
	"github.com/vibeidle/morning/internal/morning/service/setting"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

type recoveryModelFunc func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error)

func (f recoveryModelFunc) Generate(ctx context.Context, req llm.Request, emit func(llm.Event) error) (llm.Response, error) {
	return f(ctx, req, emit)
}

func TestAutomationAgentRecoversFromReadOnlyUnavailable(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		agentStore := agentdb.New(h)
		if err := agentStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		agents := agent.NewService(agentStore)
		t.Cleanup(agents.Close)

		hub, err := events.New()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = hub.Close() })

		keys := apikey.New(store)
		accounts, err := admin.New(ctx, store, nil, keys, "", "")
		if err != nil {
			t.Fatal(err)
		}
		service := windowFixture(t, h, store, emptyChannels{}, nil, &recordingPublisher{})
		service.accounts = accounts
		ws := workspace.New(store, nil)
		if err := ws.Initialize(ctx); err != nil {
			t.Fatal(err)
		}

		reg, err := agenttool.NewRegistry(nil)
		if err != nil {
			t.Fatal(err)
		}
		settings := setting.New(store)
		aiSvc := ai.New(store, settings, reg, nil)
		catalog := morningtool.NewCatalog(accounts, aiSvc, reg, nil)
		if err := reg.Register(catalog.Entries()...); err != nil {
			t.Fatal(err)
		}
		readCalls := 0
		if err := reg.Register(agenttool.Entry{
			Definition: agenttool.ToolDefinition{ID: "doc.read", Name: "Probe read", ReadOnly: true, TimeoutSeconds: 5, InputSchema: jsontext.Value(`{"type":"object"}`)},
			Execute: func(context.Context, agenttool.ResolvedTool, jsontext.Value) (string, error) {
				readCalls++
				if readCalls == 1 {
					return "", errors.ErrUnavailable.New("upstream temporarily down")
				}
				return `{"status":"healthy"}`, nil
			},
		}); err != nil {
			t.Fatal(err)
		}

		fixedModel := llm.ResolvedModel{
			ModelID:    "fixture-agent-model",
			ProviderID: "fixture",
			Protocol:   "openai-responses",
			Info:       llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, ToolCalling: true},
		}
		step := 0
		modelFn := recoveryModelFunc(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			step++
			switch step {
			case 1:
				c := llm.ToolCall{ID: "c1", Name: "call", Arguments: jsontext.Value(`{"name":"doc.read","args":{}}`)}
				return llm.Response{Status: "completed", ToolCalls: []llm.ToolCall{c}, Message: llm.Message{Role: llm.RoleAssistant, Parts: []llm.Part{{Type: llm.PartToolCall, ToolCall: &c}}}}, nil
			case 2:
				last := req.Messages[len(req.Messages)-1]
				if last.Role != llm.RoleTool || !last.IsError || !strings.Contains(last.Text(), "upstream temporarily down") {
					t.Errorf("step 2 did not see read-only unavailable error: %+v", last)
				}
				c := llm.ToolCall{ID: "c2", Name: "call", Arguments: jsontext.Value(`{"name":"doc.read","args":{}}`)}
				return llm.Response{Status: "completed", ToolCalls: []llm.ToolCall{c}, Message: llm.Message{Role: llm.RoleAssistant, Parts: []llm.Part{{Type: llm.PartToolCall, ToolCall: &c}}}}, nil
			default:
				return llm.Response{Status: "completed", Text: "Recovered after retry.", Message: llm.TextMessage(llm.RoleAssistant, "Recovered after retry.")}, nil
			}
		})

		service.SetSkills(aiSvc)
		service.SetAgentRuntime(catalog, fixedResources{model: fixedModel}, modelFn, agents, nil)

		rule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:           new("Recovery agent"),
			PermissionMode: new(model.ChatPermissionStandard),
			Action: &model.AutomationAction{
				Kind:     "agent",
				Prompt:   "Check probe.read and report status.",
				MaxSteps: 6,
			},
		})
		if err != nil {
			t.Fatalf("create automation: %v", err)
		}
		run, err := service.Start(ctx, auth.LocalAdmin, rule.ID)
		if err != nil {
			t.Fatalf("start automation: %v", err)
		}
		waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if err := service.engine.Wait(waitCtx, run.ID); err != nil {
			t.Fatal(err)
		}
		finished, err := service.records.Run(ctx, run.ID)
		if err != nil || finished.Status != "succeeded" {
			t.Fatalf("expected automation agent run to recover and succeed, got status=%q err=%v", finished.Status, err)
		}
		if readCalls != 2 {
			t.Fatalf("readCalls = %d, want 2", readCalls)
		}
	})
}
