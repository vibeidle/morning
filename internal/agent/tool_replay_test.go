package agent_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/agent"
	agentdb "github.com/vibeidle/morning/internal/agent/db"
	"github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestFailedToolReplayReachesProvider(t *testing.T) {
	t.Parallel()
	for _, protocol := range []string{"anthropic-messages", "openai-responses", "openai-completions"} {
		t.Run(protocol, func(t *testing.T) {
			databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
				store := agentdb.New(h)
				service := agent.NewService(store)
				defer service.Close()
				session, err := store.Resolve(t.Context(), "", "", "")
				if err != nil {
					t.Fatal(err)
				}
				req := request("try lookup", "")
				req.Tools = []tool.ResolvedTool{{ID: "lookup", ReadOnly: true, TimeoutSeconds: 1, InputSchema: jsontext.Value(`{"type":"object"}`)}}
				model := generateFunc(func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error) {
					return callsResponse(llm.ToolCall{ID: "denied", Name: "lookup", Arguments: jsontext.Value(`{}`)}, llm.ToolCall{ID: "unexecuted", Name: "lookup", Arguments: jsontext.Value(`{}`)}), nil
				})
				tools := executeFunc(func(context.Context, tool.ResolvedTool, jsontext.Value) (string, error) {
					return "", errors.ErrPermissionDenied.New("Permission revoked")
				})
				if _, err := service.Run(t.Context(), agent.Call{SessionID: session.ID, Request: req, Model: model, Tools: tools}); err == nil {
					t.Fatal("permission failure hidden")
				}
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var body map[string]jsontext.Value
					if err := json.UnmarshalRead(r.Body, &body); err != nil {
						t.Error(err)
						w.WriteHeader(400)
						return
					}
					seen := map[string]string{}
					switch protocol {
					case "anthropic-messages":
						var messages []struct {
							Content []struct {
								Type    string         `json:"type"`
								ID      string         `json:"tool_use_id"`
								IsError bool           `json:"is_error"`
								Content jsontext.Value `json:"content"`
							} `json:"content"`
						}
						if err := json.Unmarshal(body["messages"], &messages); err != nil {
							t.Error(err)
						}
						for _, m := range messages {
							for _, p := range m.Content {
								if p.Type == "tool_result" {
									if !p.IsError {
										t.Error("Anthropic lost is_error", p.ID)
									}
									if _, ok := seen[p.ID]; ok {
										t.Error("duplicate result", p.ID)
									}
									seen[p.ID] = string(p.Content)
								}
							}
						}
						fmt.Fprint(w, `{"id":"reply","type":"message","role":"assistant","model":"test","content":[{"type":"text","text":"next answer"}],"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":2}}`)
					case "openai-responses":
						var input []struct {
							Type   string `json:"type"`
							ID     string `json:"call_id"`
							Output string `json:"output"`
						}
						if err := json.Unmarshal(body["input"], &input); err != nil {
							t.Error(err)
						}
						for _, p := range input {
							if p.Type == "function_call_output" {
								if _, ok := seen[p.ID]; ok {
									t.Error("duplicate result", p.ID)
								}
								seen[p.ID] = p.Output
							}
						}
						fmt.Fprint(w, `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"next answer"}]}]}`)
					default:
						var messages []struct {
							Role    string `json:"role"`
							ID      string `json:"tool_call_id"`
							Content string `json:"content"`
						}
						if err := json.Unmarshal(body["messages"], &messages); err != nil {
							t.Error(err)
						}
						for _, m := range messages {
							if m.Role == "tool" {
								if _, ok := seen[m.ID]; ok {
									t.Error("duplicate result", m.ID)
								}
								seen[m.ID] = m.Content
							}
						}
						fmt.Fprint(w, `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"next answer"}}]}`)
					}
					if len(seen) != 2 || !strings.Contains(seen["denied"], "Permission revoked") || !strings.Contains(seen["unexecuted"], "not executed") {
						t.Errorf("provider replay=%v", seen)
					}
				}))
				defer server.Close()
				next := request("next message", "")
				next.Model.Model.Protocol = protocol
				next.Model.Model.BaseURL = server.URL
				next.Model.Model.Info.Kind = llm.KindLLM
				result, err := service.Run(t.Context(), agent.Call{SessionID: session.ID, Request: next, Model: llm.New(server.Client(), nil)})
				if err != nil || result.Response.Text != "next answer" {
					t.Fatalf("next turn=%q err=%v", result.Response.Text, err)
				}
			})
		})
	}
}
