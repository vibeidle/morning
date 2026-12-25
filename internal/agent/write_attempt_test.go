package agent_test

import (
	"context"
	"encoding/json/jsontext"
	"slices"
	"testing"

	"github.com/vibeidle/morning/internal/agent"
	"github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestWriteAttemptBoundary(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"schema rejection", "BeforeTool rejection", "final round", "earlier write then rejection", "canceled rejection", "canceled finalization", "AfterTool failure"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			req := request("perform writes", "")
			req.Tools = []tool.ResolvedTool{{ID: "write", TimeoutSeconds: 1, InputSchema: jsontext.Value(`{"type":"object","properties":{"target":{"type":"string"}},"required":["target"],"additionalProperties":false}`)}}
			calls := []llm.ToolCall{{ID: "rejected", Name: "write", Arguments: jsontext.Value(`{"target":"missing"}`)}}
			wantAttempt := false
			var wantEffects []string
			switch scenario {
			case "schema rejection":
				calls[0].Arguments = jsontext.Value(`{"target":7}`)
			case "BeforeTool rejection":
				req.Hooks.BeforeTool = func(context.Context, tool.ResolvedTool, jsontext.Value) (jsontext.Value, error) {
					return nil, errors.ErrPermissionDenied
				}
			case "final round":
				req.MaxSteps = 1
			case "earlier write then rejection":
				calls = append([]llm.ToolCall{{ID: "committed", Name: "write", Arguments: jsontext.Value(`{"target":"known"}`)}}, calls...)
				wantAttempt = true
				wantEffects = []string{"committed"}
			case "canceled rejection":
				wantAttempt = true
			case "canceled finalization":
				wantAttempt = true
				req.Hooks.ToolResult = func(context.Context, agent.ToolProjection) { cancel() }
			case "AfterTool failure":
				calls[0].Arguments = jsontext.Value(`{"target":"known"}`)
				req.Hooks.AfterTool = func(_ context.Context, _ tool.ResolvedTool, out agent.ToolResult) (agent.ToolResult, error) {
					return out, errors.ErrInternal
				}
				wantAttempt = true
				wantEffects = []string{"committed"}
			}
			var effects []string
			tools := executeFunc(func(_ context.Context, _ tool.ResolvedTool, args jsontext.Value) (string, error) {
				if string(args) == `{"target":"missing"}` {
					if scenario == "canceled rejection" {
						cancel()
					}
					return "", tool.Correctable(errors.ErrNotFound.New("Reference is unavailable"))
				}
				effects = append(effects, "committed")
				return "effect committed", nil
			})
			model := generateFunc(func(_ context.Context, r llm.Request, _ func(llm.Event) error) (llm.Response, error) {
				for _, message := range r.Messages {
					if message.Role == llm.RoleTool {
						return llm.Response{}, llm.ErrTransient.New("Provider unavailable")
					}
				}
				return callsResponse(calls...), nil
			})
			result, err := agent.New(model, tools).Run(ctx, req, nil)
			if err == nil || result.WriteAttempted != wantAttempt || !slices.Equal(effects, wantEffects) {
				t.Fatalf("attempt=%v want=%v effects=%v error=%v", result.WriteAttempted, wantAttempt, effects, err)
			}
		})
	}
}
