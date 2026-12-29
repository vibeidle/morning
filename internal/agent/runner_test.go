package agent

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/llm"
)

type resultTools struct{}

func (resultTools) Execute(context.Context, tool.ResolvedTool, jsontext.Value) (string, error) {
	return "done", nil
}

// TestSchemaModes verifies that both constraint modes preserve the tool loop, strict result validation, and stopping on the first failure.
func TestSchemaModes(t *testing.T) {
	t.Parallel()
	const schema = `{"type":"object","required":["answer"],"additionalProperties":false,"properties":{"answer":{"type":"integer"},"notes":{"type":"array","items":{"type":"object","properties":{"text":{"type":"string"}},"additionalProperties":false}}}}`
	for _, tc := range []struct {
		protocol, mode string
		strict         bool
	}{
		{"openai-responses", "native", false}, {"openai-responses", "prompt", false},
		{"openai-responses", "native", true}, {"openai-responses", "prompt", true},
	} {
		mode := tc.mode
		sent := jsontext.Value(schema)
		if tc.strict && mode == "native" {
			sent = jsontext.Value(`{"additionalProperties":false,"properties":{"answer":{"type":"integer"},"notes":{"anyOf":[{"items":{"additionalProperties":false,"properties":{"text":{"type":["string","null"]}},"required":["text"],"type":"object"},"type":"array"},{"type":"null"}]}},"required":["answer","notes"],"type":"object"}`)
		}
		for _, valid := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/%s/strict=%v/valid=%v", tc.protocol, mode, tc.strict, valid), func(t *testing.T) {
				calls := 0
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls++
					var req struct {
						Input        []jsontext.Value `json:"input"`
						Instructions string           `json:"instructions"`
						Thinking     jsontext.Value   `json:"thinking"`
						Text         struct {
							Verbosity string `json:"verbosity"`
							Format    struct {
								Type   string         `json:"type"`
								Strict *bool          `json:"strict"`
								Schema jsontext.Value `json:"schema"`
							} `json:"format"`
						} `json:"text"`
					}
					if err := json.UnmarshalRead(r.Body, &req); err != nil {
						t.Error(err)
					}
					if string(req.Thinking) != `{"type":"enabled"}` || req.Text.Verbosity != "low" || (mode == "prompt" && (req.Text.Format.Type != "text" || len(req.Text.Format.Schema) != 0 || !strings.Contains(req.Instructions, schema))) || (mode == "native" && (req.Text.Format.Type != "json_schema" || string(req.Text.Format.Schema) != string(sent))) {
						t.Error("schema strategy or configured text parameter lost")
					}
					if mode == "native" && (req.Text.Format.Strict == nil || *req.Text.Format.Strict != tc.strict) || mode == "prompt" && req.Text.Format.Strict != nil {
						t.Error("provider strict strategy lost")
					}
					if calls == 1 {
						fmt.Fprint(w, `{"status":"completed","output":[{"type":"function_call","call_id":"lookup","name":"lookup","arguments":"{}"}]}`)
						return
					}
					if len(req.Input) != 2 || !strings.Contains(string(req.Input[1]), `"output":"done"`) {
						t.Errorf("tool result missing from model request: %s", req.Input)
					}
					value := `{"answer":42}`
					if !valid {
						value = `{"answer":"wrong"}`
					}
					body, err := json.Marshal(map[string]any{"status": "completed", "output": []any{map[string]any{"type": "message", "content": []any{map[string]string{"type": "output_text", "text": value}}}}})
					if err != nil {
						t.Error(err)
					}
					_, _ = w.Write(body)
				}))
				defer server.Close()
				tools := resultTools{}
				m := llm.ResolvedModel{Protocol: tc.protocol, BaseURL: server.URL, ForwardID: "test", SchemaMode: mode, Info: llm.ModelInfo{Kind: "llm", ContextWindow: 8192, ToolCalling: true}, Parameters: []llm.ModelParameter{{Name: "text", Value: jsontext.Value(`{"verbosity":"low"}`)}, {Name: "thinking", Value: jsontext.Value(`{"type":"enabled"}`)}}}
				_, err := New(llm.New(server.Client(), nil), tools).Run(t.Context(), Request{MaxSteps: 2, TimeoutSeconds: 5, Model: llm.Request{Model: m, OutputSchema: jsontext.Value(schema), Strict: tc.strict}, Tools: []tool.ResolvedTool{{ID: "lookup", InputSchema: jsontext.Value(`{"type":"object"}`), TimeoutSeconds: 1}}}, nil)
				if !valid && err != nil && (!strings.Contains(err.Error(), "/answer") || !strings.Contains(err.Error(), "type") || strings.Contains(err.Error(), "wrong")) {
					t.Fatal("schema detail not safely propagated", err)
				}
				if (err == nil) != valid {
					t.Fatalf("valid=%v error=%v model requests=%d", valid, err, calls)
				}
			})
		}
	}
}

// TestLoopLimits checks that real HTTP model outputs cannot bypass tool selection, argument, or round boundaries.
func TestLoopLimits(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, toolName, args string
		steps                int64
		management           bool
		wantHTTP             int
	}{
		{"unselected", "other", `{}`, 2, false, 2},
		{"invalid-arguments", "selected", `{"x":"wrong"}`, 2, false, 2},
		{"tool-count", "selected", `{"x":1}`, 2, false, 2},
		{"step-limit", "selected", `{"x":1}`, 1, false, 1},
		{"management-tool", "selected", `{"x":1}`, 2, true, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			requests := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				var request struct {
					ToolChoice string `json:"tool_choice"`
				}
				if err := json.UnmarshalRead(r.Body, &request); err != nil {
					t.Error(err)
				}
				if (request.ToolChoice == "none") != (int64(requests) == test.steps) {
					t.Error("final-round tool restriction was not sent to model")
				}
				item := map[string]any{"type": "function_call", "call_id": "c", "name": test.toolName, "arguments": test.args}
				output := []any{item}
				if test.name == "tool-count" {
					for range MaxToolCalls {
						output = append(output, item)
					}
				}
				body, err := json.Marshal(map[string]any{"id": "r", "status": "completed", "output": output})
				if err != nil {
					t.Error(err)
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, string(body))
			}))
			defer server.Close()
			var toolRequests []string
			toolServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				toolRequests = append(toolRequests, string(body))
				fmt.Fprint(w, "done")
			}))
			defer toolServer.Close()
			selected, err := tool.ResolveHTTP("selected", "selected", "", tool.HTTPToolConfig{URL: toolServer.URL, Method: "POST", InputSchema: jsontext.Value(`{"type":"object"}`)})
			if err != nil {
				t.Fatal(err)
			}
			tools := &tool.HTTP{Client: toolServer.Client()}
			if result, err := tools.Execute(t.Context(), selected, jsontext.Value(`{"x":1}`)); err != nil || result != "done" || !slices.Equal(toolRequests, []string{`{"x":1}`}) {
				t.Fatalf("tool HTTP control: %q, %v, requests=%v", result, err, toolRequests)
			}
			selected.InputSchema = jsontext.Value(`{"type":"object","properties":{"x":{"type":"integer"}},"required":["x"]}`)
			selected.ManagementOnly = test.management
			runner := New(llm.New(server.Client(), nil), tools)
			_, err = runner.Run(t.Context(), Request{MaxSteps: test.steps, TimeoutSeconds: 5, Tools: []tool.ResolvedTool{selected}, Model: llm.Request{Model: llm.ResolvedModel{Protocol: "openai-responses", BaseURL: server.URL, ForwardID: "test", Info: llm.ModelInfo{Kind: "llm", ContextWindow: 128000, ToolCalling: true}}}}, nil)
			if err == nil || !slices.Equal(toolRequests, []string{`{"x":1}`}) || requests != test.wantHTTP {
				t.Fatalf("err=%v tool HTTP requests=%v model requests=%d", err, toolRequests, requests)
			}
		})
	}
}

// TestSchemaToolModeThroughRunner uses a synthetic result tool in a real tool loop: execute business tools first, then deliver and validate the result through a synthetic call.
func TestSchemaToolModeThroughRunner(t *testing.T) {
	t.Parallel()
	const schema = `{"type":"object","required":["answer"],"additionalProperties":false,"properties":{"answer":{"type":"integer"}}}`
	for _, valid := range []bool{true, false} {
		t.Run(fmt.Sprint(valid), func(t *testing.T) {
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				var req struct {
					Messages []map[string]any `json:"messages"`
					Tools    []struct {
						Function struct {
							Name string `json:"name"`
						} `json:"function"`
					} `json:"tools"`
					ToolChoice jsontext.Value `json:"tool_choice"`
				}
				if err := json.UnmarshalRead(r.Body, &req); err != nil {
					t.Error(err)
				}
				if len(req.Tools) != 2 || req.Tools[1].Function.Name != "final_result" {
					t.Error("schema tool missing beside business tools", req.Tools)
				}
				w.Header().Set("Content-Type", "application/json")
				if calls == 1 {
					if len(req.ToolChoice) != 0 {
						t.Error("schema tool forced while business tools are available")
					}
					fmt.Fprint(w, `{"choices":[{"finish_reason":"tool_calls","message":{"tool_calls":[{"id":"t1","function":{"name":"lookup","arguments":"{}"}}]}}]}`)
					return
				}
				if !strings.Contains(string(req.ToolChoice), "final_result") {
					t.Error("final round did not force the schema tool", string(req.ToolChoice))
				}
				if len(req.Messages) != 4 || req.Messages[3]["role"] != "tool" || req.Messages[3]["content"] != "done" {
					t.Errorf("tool result missing from model messages: %+v", req.Messages)
				}
				answer := `{\"answer\":42}`
				if !valid {
					answer = `{\"answer\":\"no\"}`
				}
				fmt.Fprintf(w, `{"choices":[{"finish_reason":"tool_calls","message":{"tool_calls":[{"id":"t2","function":{"name":"final_result","arguments":"%s"}}]}}]}`, answer)
			}))
			defer server.Close()
			tools := resultTools{}
			m := llm.ResolvedModel{Protocol: "openai-completions", BaseURL: server.URL, ForwardID: "test", SchemaMode: "tool", Info: llm.ModelInfo{Kind: "llm", ContextWindow: 8192, ToolCalling: true}}
			result, err := New(llm.New(server.Client(), nil), tools).Run(t.Context(), Request{MaxSteps: 2, TimeoutSeconds: 5, Model: llm.Request{Model: m, OutputSchema: jsontext.Value(schema), Messages: []llm.Message{llm.TextMessage(llm.RoleUser, "q")}}, Tools: []tool.ResolvedTool{{ID: "lookup", InputSchema: jsontext.Value(`{"type":"object"}`), TimeoutSeconds: 1}}}, nil)
			if (err == nil) != valid {
				t.Fatalf("valid=%v err=%v model requests=%d", valid, err, calls)
			}
			if valid && result.Response.Text != `{"answer":42}` {
				t.Fatal("schema result not delivered as final text", result.Response.Text)
			}
		})
	}
}

type cacheKeyModelFunc func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error)

func (f cacheKeyModelFunc) Generate(ctx context.Context, req llm.Request, emit func(llm.Event) error) (llm.Response, error) {
	return f(ctx, req, emit)
}

func TestRunnerPropagatesCacheKeyAcrossTurns(t *testing.T) {
	t.Parallel()
	var seenKeys []string
	step := 0
	model := cacheKeyModelFunc(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
		seenKeys = append(seenKeys, req.CacheKey)
		step++
		if step == 1 {
			call := llm.ToolCall{ID: "tc_1", Name: "lookup", Arguments: jsontext.Value(`{}`)}
			return llm.Response{
				Status:    "completed",
				ToolCalls: []llm.ToolCall{call},
				Message:   llm.Message{Role: llm.RoleAssistant, Parts: []llm.Part{{Type: llm.PartToolCall, ToolCall: &call}}},
			}, nil
		}
		return llm.Response{Status: "completed", Text: "done", Message: llm.TextMessage(llm.RoleAssistant, "done")}, nil
	})
	runner := New(model, resultTools{})
	res, err := runner.Run(t.Context(), Request{
		MaxSteps: 4,
		Tools:    []tool.ResolvedTool{{ID: "lookup", InputSchema: jsontext.Value(`{"type":"object"}`), TimeoutSeconds: 5}},
		Model: llm.Request{
			Model: llm.ResolvedModel{
				ModelID:   "m",
				Protocol:  llm.ProtocolResponses,
				ForwardID: "m",
				Info:      llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, ToolCalling: true},
			},
			Instructions: "Use lookup.",
			Messages:     []llm.Message{llm.TextMessage(llm.RoleUser, "go")},
			CacheKey:     "chat:cht_stable",
		},
	}, nil)
	if err != nil {
		t.Fatalf("Runner.Run: %v", err)
	}
	if res.Steps != 2 || len(seenKeys) != 2 {
		t.Fatalf("steps=%d seenKeys=%v, want 2", res.Steps, seenKeys)
	}
	for i, k := range seenKeys {
		if k != "chat:cht_stable" {
			t.Fatalf("turn %d CacheKey = %q, want %q", i+1, k, "chat:cht_stable")
		}
	}
}
