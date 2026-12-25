package agent_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/agent"
	"github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/pkg/errors"
)

const rawPatch = "*** Begin Patch\n*** Request ID: 019abcde-1234-7000-8000-000000000001\n*** Add File: /中文.md\n+引号\"和反斜杠\\保持原样\n*** End Patch"

// rawFixture registers a controlled parser and executor, not the workspace patch implementation.
func rawFixture(t *testing.T, execute func(string) (string, error)) (tool.ResolvedTool, agent.Tools) {
	t.Helper()
	registry, err := tool.NewRegistry([]tool.Entry{{
		Definition: tool.ToolDefinition{ID: "fs_apply_patch", Kind: llm.ToolCustom, Description: "Apply a raw patch.", TimeoutSeconds: 1},
		ParseInput: func(input string) error {
			if strings.Contains(input, "invalid syntax") {
				return errors.ErrInvalidArgument.New("Invalid patch syntax")
			}
			return nil
		},
		Execute: func(_ context.Context, _ tool.ResolvedTool, args jsontext.Value) (string, error) {
			var input string
			if err := json.Unmarshal(args, &input); err != nil {
				return "", err
			}
			return execute(input)
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	selected, err := registry.Resolve("fs_apply_patch", "fs_apply_patch", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	return selected, executeFunc(func(ctx context.Context, selected tool.ResolvedTool, args jsontext.Value) (string, error) {
		return registry.Execute(ctx, selected, args, true, false)
	})
}

func rawProviderReply(t *testing.T, w http.ResponseWriter, protocol, text string, custom bool) {
	t.Helper()
	var body any
	switch protocol {
	case llm.ProtocolResponses:
		item := map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]string{"type": "output_text", "text": text}}}
		if custom {
			item = map[string]any{"type": "custom_tool_call", "call_id": "raw-call", "name": "fs_apply_patch", "input": text}
		}
		body = map[string]any{"id": "response", "status": "completed", "output": []any{item}}
	case llm.ProtocolCompletions:
		message := map[string]any{"role": "assistant", "content": text}
		finish := "stop"
		if custom {
			message = map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "raw-call", "type": "custom", "custom": map[string]string{"name": "fs_apply_patch", "input": text}}}}
			finish = "tool_calls"
		}
		body = map[string]any{"choices": []any{map[string]any{"finish_reason": finish, "message": message}}}
	case llm.ProtocolAnthropic:
		body = map[string]any{"id": "response", "type": "message", "role": "assistant", "stop_reason": "end_turn", "content": []any{map[string]string{"type": "text", "text": text}}}
	case llm.ProtocolGemini:
		body = map[string]any{"candidates": []any{map[string]any{"finishReason": "STOP", "content": map[string]any{"role": "model", "parts": []any{map[string]string{"text": text}}}}}}
	}
	if err := json.MarshalWrite(w, body); err != nil {
		t.Error(err)
	}
}

func rawRequest(protocol, url string, selected tool.ResolvedTool) agent.Request {
	req := request("edit the document", "")
	req.Model.Model = llm.ResolvedModel{Protocol: protocol, BaseURL: url, ForwardID: "fixture", CustomTools: protocol == llm.ProtocolResponses || protocol == llm.ProtocolCompletions, Info: llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, ToolCalling: true}}
	req.Model.TextTool = selected.ID
	req.Tools = []tool.ResolvedTool{selected}
	return req
}

func TestRawToolsPreserveBytesAndPairResults(t *testing.T) {
	t.Parallel()
	for _, protocol := range []string{llm.ProtocolResponses, llm.ProtocolCompletions, llm.ProtocolAnthropic, llm.ProtocolGemini} {
		t.Run(protocol, func(t *testing.T) {
			var effects []string
			selected, executor := rawFixture(t, func(input string) (string, error) { effects = append(effects, input); return "fixture applied", nil })
			n := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n++
				var body map[string]any
				if err := json.UnmarshalRead(r.Body, &body); err != nil {
					t.Error(err)
				}
				native := protocol == llm.ProtocolResponses || protocol == llm.ProtocolCompletions
				if n == 1 {
					rawProviderReply(t, w, protocol, rawPatch, native)
					return
				}
				raw, err := json.Marshal(body)
				if err != nil {
					t.Error(err)
				}
				if !strings.Contains(string(raw), "fixture applied") {
					t.Errorf("result missing: %s", raw)
				}
				if !native && (strings.Contains(string(raw), "tool_use") || strings.Contains(string(raw), "functionCall")) {
					t.Errorf("fabricated native call: %s", raw)
				}
				rawProviderReply(t, w, protocol, "finished", false)
			}))
			defer server.Close()
			result, err := agent.New(llm.New(server.Client(), nil), executor).Run(t.Context(), rawRequest(protocol, server.URL, selected), nil)
			if err != nil || !result.WriteAttempted || !slices.Equal(effects, []string{rawPatch}) {
				t.Fatalf("effects=%q attempted=%v error=%v", effects, result.WriteAttempted, err)
			}
			var recorded llm.ToolCall
			for _, m := range result.Messages {
				for _, p := range m.Parts {
					if p.ToolCall != nil {
						recorded = *p.ToolCall
					}
				}
			}
			if recorded.Name != "fs_apply_patch" || recorded.Input != rawPatch || recorded.Kind != llm.ToolCustom || recorded.Transport == "" {
				t.Fatalf("recorded=%+v", recorded)
			}
		})
	}
}

func TestTextToolGuardsAndCorrections(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"incomplete envelope", "missing request ID", "syntax error", "fenced", "commentary", "disabled", "final schema only", "hook denied", "unselected", "read only", "final round", "truncated", "mixed calls"} {
		t.Run(scenario, func(t *testing.T) {
			var effects []string
			selected, executor := rawFixture(t, func(input string) (string, error) { effects = append(effects, input); return "applied", nil })
			n := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n++
				if n > 1 {
					next := "finished"
					if scenario == "incomplete envelope" || scenario == "missing request ID" || scenario == "syntax error" {
						next = rawPatch
					}
					rawProviderReply(t, w, llm.ProtocolAnthropic, next, false)
					if n > 2 {
						t.Error("unexpected correction round")
					}
					return
				}
				text := rawPatch
				switch scenario {
				case "incomplete envelope":
					text = strings.TrimSuffix(text, "*** End Patch")
				case "missing request ID":
					text = strings.Replace(text, "*** Request ID: 019abcde-1234-7000-8000-000000000001\n", "", 1)
				case "syntax error":
					text = strings.Replace(text, "*** Add File:", "invalid syntax", 1)
				case "fenced":
					text = "```patch\n" + text + "\n```"
				case "commentary":
					text = "Example:\n" + text
				case "truncated":
					encoded, _ := json.Marshal(text)
					fmt.Fprintf(w, `{"stop_reason":"max_tokens","content":[{"type":"text","text":%s}]}`, encoded)
					return
				case "mixed calls":
					encoded, _ := json.Marshal(text)
					fmt.Fprintf(w, `{"stop_reason":"tool_use","content":[{"type":"text","text":%s},{"type":"tool_use","id":"other","name":"unselected","input":{}}]}`, encoded)
					return
				}
				rawProviderReply(t, w, llm.ProtocolAnthropic, text, false)
			}))
			defer server.Close()
			req := rawRequest(llm.ProtocolAnthropic, server.URL, selected)
			req.MaxSteps = 3
			switch scenario {
			case "disabled":
				req.Model.DisableTools = true
			case "final schema only":
				req.Model.DisableTools = true
				req.Model.Model.SchemaMode = "tool"
				req.Model.OutputSchema = jsontext.Value(`{"type":"object"}`)
			case "hook denied":
				req.Hooks.BeforeTool = func(context.Context, tool.ResolvedTool, jsontext.Value) (jsontext.Value, error) {
					return nil, errors.ErrPermissionDenied
				}
			case "unselected":
				req.Tools = nil
			case "read only":
				req.ReadOnly = true
				req.Tools = nil
			case "final round":
				req.MaxSteps = 1
			}
			req.Hooks.AfterTool = func(_ context.Context, _ tool.ResolvedTool, out agent.ToolResult) (agent.ToolResult, error) {
				return out, errors.ErrInternal.New("Stop after observed effect")
			}
			result, err := agent.New(llm.New(server.Client(), nil), executor).Run(t.Context(), req, nil)
			corrective := scenario == "incomplete envelope" || scenario == "missing request ID" || scenario == "syntax error"
			if corrective {
				if !slices.Equal(effects, []string{rawPatch}) || !result.WriteAttempted || n != 2 {
					t.Fatalf("correction effects=%q attempted=%v rounds=%d error=%v", effects, result.WriteAttempted, n, err)
				}
				if scenario != "syntax error" && !slices.ContainsFunc(result.Messages, func(m llm.Message) bool { return m.Role == llm.RoleHost }) {
					t.Fatal("host feedback missing")
				}
			} else if len(effects) != 0 || result.WriteAttempted {
				t.Fatalf("guard %s wrote %q error=%v", scenario, effects, err)
			}
		})
	}
}
