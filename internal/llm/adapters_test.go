package llm

import (
	"cmp"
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

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// adapterCase describes a protocol's fake upstream: one tool call followed by final content.
type adapterCase struct {
	protocol string
	path     string
	auth     func(http.Header) bool
	// first is the response with a reasoning signature and tool call; second is the final content, and stream selects SSE.
	first, second func(stream bool) (string, string)
	// replayed checks whether the second request replays the signature; other is content that must not appear across models.
	signature string
	usage     Usage
}

func adapterCases() []adapterCase {
	return []adapterCase{
		{
			protocol: "openai-completions", path: "/chat/completions",
			auth: func(h http.Header) bool { return h.Get("Authorization") == "Bearer secret" },
			first: func(stream bool) (string, string) {
				if stream {
					return "text/event-stream", "data: {\"id\":\"c1\",\"model\":\"m\",\"choices\":[{\"delta\":{\"reasoning_content\":\"SIGNED-THOUGHT\"}}]}\n\n" +
						"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"function\":{\"name\":\"fs_read\",\"arguments\":\"{\\\"q\\\":\"}}]}}]}\n\n" +
						"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"1}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\n" +
						"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":4,\"prompt_tokens_details\":{\"cached_tokens\":3}}}\n\ndata: [DONE]\n\n"
				}
				return "application/json", `{"id":"c1","model":"m","choices":[{"finish_reason":"tool_calls","message":{"content":null,"reasoning_content":"SIGNED-THOUGHT","tool_calls":[{"id":"call_1","function":{"name":"fs_read","arguments":"{\"q\":1}"}}]}}],"usage":{"prompt_tokens":10,"completion_tokens":4,"prompt_tokens_details":{"cached_tokens":3}}}`
			},
			second: func(stream bool) (string, string) {
				if stream {
					return "text/event-stream", "data: {\"choices\":[{\"delta\":{\"content\":\"do\"}}]}\n\ndata: {\"choices\":[{\"delta\":{\"content\":\"ne\"},\"finish_reason\":\"stop\"}]}\n\n"
				}
				return "application/json", `{"id":"c2","choices":[{"finish_reason":"stop","message":{"content":"done"}}]}`
			},
			signature: "SIGNED-THOUGHT", usage: Usage{Input: 10, Output: 4, CacheRead: 3, Total: 14},
		},
		{
			protocol: "anthropic-messages", path: "/messages",
			auth: func(h http.Header) bool {
				return h.Get("x-api-key") == "secret" && h.Get("anthropic-version") != "" && h.Get("Authorization") == ""
			},
			first: func(stream bool) (string, string) {
				if stream {
					return "text/event-stream", "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"a1\",\"model\":\"m\",\"usage\":{\"input_tokens\":7,\"cache_read_input_tokens\":3,\"output_tokens\":1}}}\n\n" +
						"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"thinking\",\"thinking\":\"\",\"signature\":\"\"}}\n\n" +
						"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"plan\"}}\n\n" +
						"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"signature_delta\",\"signature\":\"SIGNED-THOUGHT\"}}\n\n" +
						"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"tool_use\",\"id\":\"call_1\",\"name\":\"fs_read\",\"input\":{}}}\n\n" +
						"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"q\\\":1}\"}}\n\n" +
						"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"},\"usage\":{\"output_tokens\":4}}\n\n" +
						"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
				}
				return "application/json", `{"id":"a1","model":"m","stop_reason":"tool_use","content":[{"type":"thinking","thinking":"plan","signature":"SIGNED-THOUGHT"},{"type":"tool_use","id":"call_1","name":"fs_read","input":{"q":1}}],"usage":{"input_tokens":7,"cache_read_input_tokens":3,"output_tokens":4}}`
			},
			second: func(stream bool) (string, string) {
				if stream {
					return "text/event-stream", "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"a2\",\"usage\":{\"input_tokens\":1}}}\n\n" +
						"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
						"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"done\"}}\n\n" +
						"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"}}\n\n" +
						"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
				}
				return "application/json", `{"id":"a2","stop_reason":"end_turn","content":[{"type":"text","text":"done"}]}`
			},
			signature: "SIGNED-THOUGHT", usage: Usage{Input: 10, Output: 4, CacheRead: 3, Total: 14},
		},
		{
			protocol: "google-gemini", path: "/models/m:generateContent",
			auth: func(h http.Header) bool { return h.Get("x-goog-api-key") == "secret" && h.Get("Authorization") == "" },
			first: func(stream bool) (string, string) {
				body := `{"responseId":"g1","modelVersion":"m","candidates":[{"finishReason":"STOP","content":{"role":"model","parts":[{"text":"plan","thought":true},{"functionCall":{"name":"fs_read","args":{"q":1}},"thoughtSignature":"SIGNED-THOUGHT"}]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":2,"thoughtsTokenCount":2,"cachedContentTokenCount":3,"totalTokenCount":14}}`
				if stream {
					return "text/event-stream", "data: " + body + "\n\n"
				}
				return "application/json", body
			},
			second: func(stream bool) (string, string) {
				if stream {
					return "text/event-stream", "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"do\"}]}}]}\n\ndata: {\"candidates\":[{\"finishReason\":\"STOP\",\"content\":{\"parts\":[{\"text\":\"ne\"}]}}]}\n\n"
				}
				return "application/json", `{"candidates":[{"finishReason":"STOP","content":{"parts":[{"text":"done"}]}}]}`
			},
			signature: "SIGNED-THOUGHT", usage: Usage{Input: 10, Output: 4, CacheRead: 3, Reasoning: 2, Total: 14},
		},
	}
}

func adapterModel(protocol, baseURL string) ResolvedModel {
	m := testModel(baseURL)
	m.Protocol, m.ForwardID, m.ProviderID = protocol, "m", "p"
	m.SchemaMode = "prompt"
	return m
}

// TestAdapterToolRoundTrip completes a tool round trip over real HTTP: authentication headers, call parsing, signature replay, and usage normalization.
func TestAdapterToolRoundTrip(t *testing.T) {
	t.Parallel()
	for _, tc := range adapterCases() {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%v", tc.protocol, stream), func(t *testing.T) {
				var bodies []string
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					want := tc.path
					if tc.protocol == "google-gemini" && stream {
						want = "/models/m:streamGenerateContent"
					}
					if r.URL.Path != want || !tc.auth(r.Header) {
						t.Errorf("wrong path or auth: %s %v", r.URL.Path, r.Header)
					}
					bodies = append(bodies, readAll(r))
					respond := tc.first
					if len(bodies) > 1 {
						respond = tc.second
					}
					kind, body := respond(stream)
					w.Header().Set("Content-Type", kind)
					fmt.Fprint(w, body)
				}))
				defer server.Close()
				m := adapterModel(tc.protocol, server.URL)
				m.Info.Streaming = stream
				client := New(server.Client(), secret)
				tools := []Tool{{Name: "fs_read", Parameters: jsontext.Value(`{"type":"object"}`)}}
				input := []Message{TextMessage(RoleUser, "question")}
				var deltas strings.Builder
				first, err := client.Generate(t.Context(), Request{Model: m, Instructions: "system rule", Messages: input, Tools: tools}, func(e Event) error { deltas.WriteString(e.Delta); return nil })
				if err != nil {
					t.Fatal(err)
				}
				if len(first.ToolCalls) != 1 || first.ToolCalls[0].Name != "fs_read" || string(first.ToolCalls[0].Arguments) != `{"q":1}` {
					t.Fatalf("tool call not decoded: %+v", first.ToolCalls)
				}
				if first.Usage == nil || *first.Usage != tc.usage {
					t.Fatalf("usage not normalized: %+v", first.Usage)
				}
				if first.Message.Origin == nil || *first.Message.Origin != OriginOf(m) {
					t.Fatal("origin not recorded")
				}
				if !strings.Contains(bodies[0], `"name":"fs_read"`) || !strings.Contains(bodies[0], "system rule") || !strings.Contains(bodies[0], "question") {
					t.Fatal("instructions or input missing", bodies[0])
				}
				history := append(input, first.Message, ToolMessage(first.ToolCalls[0], "answer-731", nil))
				m.Compat.ReplayReasoning = true
				final, err := client.Generate(t.Context(), Request{Model: m, Messages: history, Tools: tools, DisableTools: true}, func(e Event) error { deltas.WriteString(e.Delta); return nil })
				if err != nil || final.Text != "done" || len(final.ToolCalls) != 0 {
					t.Fatal("final round failed", final, err)
				}
				if stream && !strings.HasSuffix(deltas.String(), "done") {
					t.Fatal("text deltas not emitted", deltas.String())
				}
				if !strings.Contains(bodies[1], `"name":"fs_read"`) || !strings.Contains(bodies[1], tc.signature) || !strings.Contains(bodies[1], "answer-731") {
					t.Fatal("same-model replay lost signature or tool result", bodies[1])
				}
				other := m
				other.ForwardID = "other-model"
				body, err := RequestBody(Request{Model: other, Messages: history, Tools: tools})
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(body), "SIGNED-THOUGHT") || strings.Contains(string(body), "plan") || !strings.Contains(string(body), "fs_read") || !strings.Contains(string(body), "answer-731") {
					t.Fatal("cross-model replay leaked reasoning or lost the exchange", string(body))
				}
			})
		}
	}
}

func secret(context.Context, ResolvedModel) (string, error) { return "secret", nil }

func readAll(r *http.Request) string {
	raw, _ := io.ReadAll(r.Body)
	return string(raw)
}

// TestStructuredOutputModes covers three structured output modes: native uses protocol fields, tool forces a synthetic tool and converts its result to text, and prompt only adds instructions.
func TestStructuredOutputModes(t *testing.T) {
	t.Parallel()
	schema := jsontext.Value(`{"type":"object","properties":{"ok":{"type":"boolean"}},"required":["ok"]}`)
	responses := map[string]string{
		"openai-completions": `{"choices":[{"finish_reason":"tool_calls","message":{"tool_calls":[{"id":"c","function":{"name":"final_result","arguments":"{\"ok\":true}"}}]}}]}`,
		"anthropic-messages": `{"stop_reason":"tool_use","content":[{"type":"tool_use","id":"c","name":"final_result","input":{"ok":true}}]}`,
		"google-gemini":      `{"candidates":[{"finishReason":"STOP","content":{"parts":[{"functionCall":{"name":"final_result","args":{"ok":true}}}]}}]}`,
		"openai-responses":   `{"status":"completed","output":[{"type":"function_call","call_id":"c","name":"final_result","arguments":"{\"ok\":true}"}]}`,
	}
	native := map[string]string{"openai-completions": `"response_format"`, "google-gemini": `"responseJsonSchema"`, "openai-responses": `"json_schema"`}
	for protocol, answer := range responses {
		t.Run(protocol, func(t *testing.T) {
			var body string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body = readAll(r)
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, answer)
			}))
			defer server.Close()
			m := adapterModel(protocol, server.URL)
			m.SchemaMode = "tool"
			r, err := New(server.Client(), secret).Generate(t.Context(), Request{Model: m, Messages: []Message{TextMessage(RoleUser, "q")}, OutputSchema: schema, DisableTools: true}, nil)
			if err != nil || r.Text != `{"ok":true}` || len(r.ToolCalls) != 0 {
				t.Fatalf("schema tool not converted to text: %+v %v", r, err)
			}
			if len(r.Message.Parts) != 1 || r.Message.Parts[0].Type != PartText || len(r.Message.Parts[0].Native) != 0 {
				t.Fatal("schema tool call must not be replayed as an unanswered call", r.Message.Parts)
			}
			if !strings.Contains(body, "final_result") || !strings.Contains(body, `"ok"`) {
				t.Fatal("schema tool not sent", body)
			}
			mixed := schemaResponse(Request{Model: m, OutputSchema: schema}, Response{ToolCalls: []ToolCall{{ID: "a", Name: "lookup", Arguments: jsontext.Value(`{}`)}, {ID: "b", Name: SchemaToolName, Arguments: jsontext.Value(`{"ok":true}`)}}, Message: Message{Role: RoleAssistant, Parts: []Part{{Type: PartToolCall, ToolCall: &ToolCall{ID: "b", Name: SchemaToolName, Arguments: jsontext.Value(`{"ok":true}`)}, Native: jsontext.Value(`{"functionCall":{},"thoughtSignature":"sig"}`)}, {Type: PartToolCall, ToolCall: &ToolCall{ID: "a", Name: "lookup", Arguments: jsontext.Value(`{}`)}, Native: jsontext.Value(`{"functionCall":{}}`)}}}})
			if len(mixed.ToolCalls) != 1 || mixed.ToolCalls[0].Name != "lookup" || mixed.Text != "" || len(mixed.Message.Parts) != 1 {
				t.Fatal("mixed schema and tool calls handled incorrectly", mixed)
			}
			if mixed.Message.Parts[0].Native != nil {
				t.Fatal("native block kept after dropping a signed schema call", mixed.Message.Parts[0])
			}
			if field, ok := native[protocol]; ok {
				m.SchemaMode = "native"
				encoded, err := RequestBody(Request{Model: m, Messages: []Message{TextMessage(RoleUser, "q")}, OutputSchema: schema})
				if err != nil || !strings.Contains(string(encoded), field) || strings.Contains(string(encoded), "final_result") {
					t.Fatal("native schema not encoded", string(encoded), err)
				}
			}
			m.SchemaMode = "prompt"
			encoded, err := RequestBody(Request{Model: m, Messages: []Message{TextMessage(RoleUser, "q")}, OutputSchema: schema})
			if err != nil || !strings.Contains(string(encoded), "JSON Schema") || strings.Contains(string(encoded), "final_result") {
				t.Fatal("prompt schema not encoded", string(encoded), err)
			}
		})
	}
	if _, err := (ModelsConfig{Providers: []ProviderConfig{testProvider("a", "anthropic", "https://example.test", ModelConfig{ID: "m", Kind: "llm", ContextWindow: 1000, SchemaMode: "native"})}}).Resolve("a/m"); err == nil {
		t.Fatal("anthropic native schema accepted")
	}
	toolCalling := true
	resolved, err := (ModelsConfig{Providers: []ProviderConfig{testProvider("a", "anthropic", "https://example.test", ModelConfig{ID: "m", Kind: "llm", ContextWindow: 1000, ToolCalling: &toolCalling})}}).Resolve("a/m")
	if err != nil || resolved.SchemaMode != "tool" {
		t.Fatal("anthropic default schema mode", resolved.SchemaMode, err)
	}
}

// TestInterruptedStreamsKeepPartialOutput interrupts a stream mid-argument: received content is retained, but the call cannot execute.
func TestInterruptedStreamsKeepPartialOutput(t *testing.T) {
	t.Parallel()
	streams := map[string]func(string) (Response, error){
		"completions": func(s string) (Response, error) { return readCompletionsStream(strings.NewReader(s), nil) },
		"anthropic":   func(s string) (Response, error) { return readAnthropicStream(strings.NewReader(s), nil) },
		"gemini":      func(s string) (Response, error) { return readGeminiStream(strings.NewReader(s), nil) },
	}
	inputs := map[string]string{
		"completions": "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\ndata: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c\",\"function\":{\"name\":\"lookup\",\"arguments\":\"{\\\"q\\\":\"}}]}}]}\n\n",
		"anthropic": "data: {\"type\":\"message_start\",\"message\":{\"id\":\"a\"}}\n\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"partial\"}}\n\n" +
			"data: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"tool_use\",\"id\":\"c\",\"name\":\"lookup\",\"input\":{}}}\n\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"q\\\":\"}}\n\n",
		"gemini": "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"partial\"}]}}]}\n\n",
	}
	for name, read := range streams {
		t.Run(name, func(t *testing.T) {
			r, err := read(inputs[name])
			if err == nil || r.Status != "interrupted" || r.Text != "partial" || len(r.ToolCalls) != 0 {
				t.Fatalf("interrupted stream: %+v %v", r, err)
			}
			for _, p := range r.Message.Parts {
				if p.Type == PartToolCall && p.ToolCall != nil {
					t.Fatal("partial tool call became executable")
				}
			}
		})
	}
}

// TestProtocolConversationRules fixes each protocol's message order and identity requirements.
func TestProtocolConversationRules(t *testing.T) {
	t.Parallel()
	call := ToolCall{ID: "fc_123:abc/def", Name: "lookup", Arguments: jsontext.Value(`{}`)}
	history := []Message{
		TextMessage(RoleUser, "q"),
		{Role: RoleAssistant, Parts: []Part{{Type: PartToolCall, ToolCall: &call}}},
		ToolMessage(call, "result", nil),
		TextMessage(RoleUser, "steer"),
	}
	decode := func(protocol string) map[string]jsontext.Value {
		body, err := RequestBody(Request{Model: adapterModel(protocol, "https://example.test"), Messages: history})
		if err != nil {
			t.Fatal(protocol, err)
		}
		var fields map[string]jsontext.Value
		if err := json.Unmarshal(body, &fields); err != nil {
			t.Fatal(err)
		}
		return fields
	}
	// Anthropic: normalize call identities, place tool results first in the same user turn, and strictly alternate roles.
	var messages []struct {
		Role    string `json:"role"`
		Content []struct {
			Type      string `json:"type"`
			ID        string `json:"id"`
			ToolUseID string `json:"tool_use_id"`
		} `json:"content"`
	}
	if err := json.Unmarshal(decode("anthropic-messages")["messages"], &messages); err != nil {
		t.Fatal(err)
	}
	if len(messages) != 3 || messages[2].Role != "user" || messages[2].Content[0].Type != "tool_result" || messages[2].Content[1].Type != "text" {
		t.Fatalf("anthropic turn order: %+v", messages)
	}
	if id := messages[1].Content[0].ID; id != messages[2].Content[0].ToolUseID || !anthropicToolID.MatchString(id) {
		t.Fatal("anthropic tool id not normalized consistently", id)
	}
	// Gemini: functionResponse does not share a turn with subsequent text; calls from other models carry a placeholder signature.
	var contents []struct {
		Role  string           `json:"role"`
		Parts []map[string]any `json:"parts"`
	}
	if err := json.Unmarshal(decode("google-gemini")["contents"], &contents); err != nil {
		t.Fatal(err)
	}
	if len(contents) != 4 || contents[2].Parts[0]["functionResponse"] == nil || len(contents[2].Parts) != 1 || contents[3].Parts[0]["text"] != "steer" {
		t.Fatalf("gemini function response turn: %+v", contents)
	}
	if contents[1].Parts[0]["thoughtSignature"] != geminiSkipSignature {
		t.Fatal("foreign gemini call lacks placeholder signature")
	}
	// Completions: system instructions come first, and tool results carry call identities.
	var chat []map[string]any
	body, _ := RequestBody(Request{Model: adapterModel("openai-completions", "https://example.test"), Instructions: "rule", Messages: history})
	var fields map[string]jsontext.Value
	_ = json.Unmarshal(body, &fields)
	if err := json.Unmarshal(fields["messages"], &chat); err != nil || chat[0]["role"] != "system" || chat[3]["tool_call_id"] != call.ID {
		t.Fatalf("completions messages: %+v", chat)
	}
}

// TestReasoningLevels maps unified reasoning levels to each protocol's parameters.
func TestReasoningLevels(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		protocol, format, level, want string
		forward                       string
	}{
		{"openai-completions", "", "high", `"reasoning_effort":"high"`, ""},
		{"openai-completions", "thinking-type", "off", `"thinking":{"type":"disabled"}`, ""},
		{"openai-completions", "enable-thinking", "medium", `"thinking_budget":8192`, ""},
		{"openai-completions", "openrouter", "low", `"reasoning":{"effort":"low"}`, ""},
		{"anthropic-messages", "", "medium", `"budget_tokens":8192`, ""},
		{"google-gemini", "", "off", `"thinkingBudget":0`, "gemini-2.5-flash"},
		{"google-gemini", "", "off", `"thinkingBudget":128`, "gemini-2.5-pro"},
	} {
		t.Run(tc.protocol+"/"+tc.format+"/"+tc.level, func(t *testing.T) {
			m := adapterModel(tc.protocol, "https://example.test")
			m.Reasoning, m.Compat.ThinkingFormat = tc.level, tc.format
			m.ForwardID = cmp.Or(tc.forward, m.ForwardID)
			m.Info.MaxOutputTokens = 32000
			body, err := RequestBody(Request{Model: m, Messages: []Message{TextMessage(RoleUser, "q")}})
			if err != nil || !strings.Contains(string(body), tc.want) {
				t.Fatal(string(body), err)
			}
		})
	}
	m := adapterModel("anthropic-messages", "https://example.test")
	m.Reasoning, m.Info.MaxOutputTokens = "high", 1500
	if _, err := RequestBody(Request{Model: m, Messages: []Message{TextMessage(RoleUser, "q")}}); err == nil {
		t.Fatal("reasoning budget accepted without room for the answer")
	}
}

// TestProtocolMediaBlocks encodes media using each protocol's block types and explicitly reports unread media when unsupported.
func TestProtocolMediaBlocks(t *testing.T) {
	t.Parallel()
	image := MediaRef{Media: base.Media{Type: base.MediaTypeImage, URL: "media://file/a", MIMEType: "image/png"}}
	voice := MediaRef{Media: base.Media{Type: base.MediaTypeVoice, URL: "media://file/b", MIMEType: "audio/wav"}}
	for protocol, want := range map[string][]string{
		"openai-completions": {`"image_url"`, `"input_audio"`},
		"anthropic-messages": {`"type":"base64"`, unsupportedMediaText},
		"google-gemini":      {`"inlineData"`, `"audio/wav"`},
	} {
		t.Run(protocol, func(t *testing.T) {
			m := adapterModel(protocol, "https://example.test")
			m.Info.InputModalities = []string{ModalityText, ModalityImage, ModalityAudio}
			wire, _, err := PrepareMedia(t.Context(), Request{Model: m, Messages: []Message{UserMessage("look", []MediaRef{image, voice})}}, func(_ context.Context, ref MediaRef) (MediaData, error) {
				return MediaData{Data: "data:" + ref.Media.MIMEType + ";base64,AAAA"}, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			body, err := RequestBody(wire)
			if err != nil {
				t.Fatal(err)
			}
			for _, w := range want {
				if !strings.Contains(string(body), w) {
					t.Fatalf("missing %s in %s", w, body)
				}
			}
		})
	}
}

// TestDiscoverModelLists reads upstream model lists by preset with a single GET and protocol-consistent authentication headers.
func TestDiscoverModelLists(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		preset, path, body string
		want               []string
	}{
		{"openai", "/v1/models", `{"data":[{"id":"gpt-5"},{"id":"gpt-5"},{"id":"o4-mini"}]}`, []string{"gpt-5", "o4-mini"}},
		{"anthropic", "/v1/models", `{"data":[{"id":"claude-sonnet-4-5-20250929","display_name":"Claude Sonnet 4.5"}]}`, []string{"claude-sonnet-4-5-20250929"}},
		{"gemini", "/v1/models", `{"models":[{"name":"models/gemini-2.5-pro","supportedGenerationMethods":["generateContent"]},{"name":"models/embedding-001","supportedGenerationMethods":["embedContent"]}]}`, []string{"gemini-2.5-pro"}},
		{"ollama", "/api/tags", `{"models":[{"name":"qwen3:8b","model":"qwen3:8b"}]}`, []string{"qwen3:8b"}},
	} {
		t.Run(tc.preset, func(t *testing.T) {
			preset, _ := PresetFor(tc.preset)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != tc.path {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				}
				wantAuth, wantAnthropic, wantGemini := "Bearer secret", "", ""
				if tc.preset == "anthropic" {
					wantAuth, wantAnthropic = "", "secret"
					if r.Header.Get("anthropic-version") != "2023-06-01" {
						t.Error("missing Anthropic protocol version")
					}
				} else if tc.preset == "gemini" {
					wantAuth, wantGemini = "", "secret"
				}
				if r.Header.Get("Authorization") != wantAuth || r.Header.Get("x-api-key") != wantAnthropic || r.Header.Get("x-goog-api-key") != wantGemini {
					t.Error("model discovery authentication does not match protocol")
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, tc.body)
			}))
			defer server.Close()
			models, err := New(server.Client(), nil).Discover(t.Context(), preset, server.URL+"/v1", "secret")
			if err != nil {
				t.Fatal(err)
			}
			got := []string{}
			for _, m := range models {
				got = append(got, m.ID)
			}
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("models = %v, want %v", got, tc.want)
			}
		})
	}
	bedrock, _ := PresetFor("bedrock")
	if _, err := New(nil, nil).Discover(t.Context(), bedrock, "https://example.test", ""); err == nil {
		t.Fatal("provider without model list accepted")
	}
}

// TestCatalogMatch matches upstream names to built-in data after removing provider prefixes and differences in dates and version separators.
func TestCatalogMatch(t *testing.T) {
	t.Parallel()
	for upstream, want := range map[string]string{
		"claude-sonnet-4-5-20250929":  "claude-sonnet-4.5",
		"anthropic/claude-sonnet-4.5": "claude-sonnet-4.5",
		"gemini-2.5-pro":              "gemini-2.5-pro",
		"typesafe/jev-router":         "jev-router",
	} {
		if info, ok := CatalogMatch(upstream); !ok || info.ID != want {
			t.Errorf("%s matched %q, want %q", upstream, info.ID, want)
		}
	}
	if _, ok := CatalogMatch("unknown-local-model"); ok {
		t.Fatal("unknown model matched")
	}
	for _, id := range []string{"qwen3:8b", "org/my.model", "pie/auto/gpt-6.3-astra", "anthropic/claude-opus-4.5"} {
		if got := SuggestedModelID(id); got != id {
			t.Fatalf("SuggestedModelID(%q) = %q, want verbatim", id, got)
		}
	}
	if got := SuggestedModelID("bad model/v1*"); got != "bad-model/v1" || !ValidModelID(got) {
		t.Fatalf("SuggestedModelID fallback = %q, want bad-model/v1", got)
	}
	if got := SuggestedModelID(" /..// "); got != "model" || !ValidModelID(got) {
		t.Fatalf("SuggestedModelID empty fallback = %q, want model", got)
	}
}

// TestNoRedirectWithKey does not follow redirects: the standard library does not strip Anthropic and Gemini authentication headers across sites.
func TestNoRedirectWithKey(t *testing.T) {
	t.Parallel()
	leaked := false
	calls := 0
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		leaked = r.Header.Get("x-api-key") != ""
	}))
	defer target.Close()
	response, err := target.Client().Get(target.URL)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if calls != 1 || leaked {
		t.Fatal("redirect observer did not see the control request", calls, leaked)
	}
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer origin.Close()
	m := adapterModel(ProtocolAnthropic, origin.URL)
	_, err = New(origin.Client(), secret).Generate(t.Context(), Request{Model: m, Messages: []Message{TextMessage(RoleUser, "q")}}, nil)
	if err == nil || leaked || calls != 1 {
		t.Error("generation followed a redirect", err, leaked, calls)
	}
	preset, _ := PresetFor("custom-anthropic")
	if _, err := New(origin.Client(), nil).Discover(t.Context(), preset, origin.URL, "secret"); err == nil || leaked || calls != 1 {
		t.Fatal("model list followed a redirect", err, leaked, calls)
	}
}

// TestResolveGuards covers protocol constraints during resolution: credential headers, explicit thinking parameters, and preset structured-output defaults.
func TestResolveGuards(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"X-Goog-Api-Key", "x-auth-token", "Api-Key", "Anthropic-Version"} {
		if (Header{Name: name, Value: "v"}).Validate() == nil {
			t.Fatal("credential or protocol header accepted", name)
		}
	}
	if (Header{Name: "Anthropic-Beta", Value: "v"}).Validate() != nil {
		t.Fatal("ordinary header rejected")
	}
	claude := ProviderConfig{ID: "c", Preset: "anthropic", Protocol: ProtocolAnthropic, BaseURL: "https://api.anthropic.com/v1", HasKey: true}
	thinking := ModelConfig{ID: "claude-sonnet-4.5", Parameters: []ModelParameter{{Name: "thinking", Value: jsontext.Value(`{"type":"enabled","budget_tokens":2048}`)}}}
	if resolved, err := (ModelsConfig{}).ProviderModel(claude, thinking); err != nil || resolved.SchemaMode != "prompt" {
		t.Fatalf("thinking parameter without explicit schemaMode must fall back to prompt, got (%q, %v)", resolved.SchemaMode, err)
	}
	explicitToolThinking := thinking
	explicitToolThinking.SchemaMode = "tool"
	if _, err := (ModelsConfig{}).ProviderModel(claude, explicitToolThinking); err == nil {
		t.Fatal("explicit schemaMode=tool accepted with thinking parameter")
	}
	thinking.Parameters[0].Value = jsontext.Value(`{"type":"disabled"}`)
	if _, err := (ModelsConfig{}).ProviderModel(claude, thinking); err != nil {
		t.Fatal("disabled thinking rejected", err)
	}
	deepseek, _ := PresetFor("deepseek")
	p := ProviderConfig{ID: "d", Preset: deepseek.ID, Protocol: deepseek.Protocol, Compat: deepseek.Compat, BaseURL: deepseek.BaseURLs[0], HasKey: true}
	if m, err := (ModelsConfig{}).ProviderModel(p, ModelConfig{ID: "deepseek-chat"}); err != nil || m.SchemaMode != "native" {
		t.Fatal("deepseek preset schema default", m.SchemaMode, err)
	}
}

func TestCandidatesRejectionReason(t *testing.T) {
	t.Parallel()
	ark := ProviderConfig{ID: "ark", Preset: "volcengine", Protocol: ProtocolResponses, BaseURL: "https://ark.cn-beijing.volces.com/api/v3", HasKey: true, Weight: 1,
		Models: []ModelConfig{{ID: "doubao-unlisted"}}}
	cfg := ModelsConfig{Providers: []ProviderConfig{ark}}
	got, err := cfg.Candidates("doubao-unlisted", Requirements{Kind: KindLLM, Tools: true})
	if err != nil || got[0].Info.ContextWindow != UnknownModel.ContextWindow || !got[0].Info.ToolCalling || !slices.Contains(got[0].Info.Assumed, "contextWindow") || !slices.Contains(got[0].Info.Assumed, "toolCalling") {
		t.Fatal("unknown model defaults", got, err)
	}
	if got[0].Info.Accepts(ModalityImage) {
		t.Fatal("unknown model assumed to accept images")
	}
	no := false
	cfg.Providers[0].Models[0].ToolCalling = &no
	cfg.Providers[0].Models[0].ContextWindow = 256000
	if m, err := cfg.Candidates("doubao-unlisted", Requirements{Kind: KindLLM}); err != nil || m[0].Info.ContextWindow != 256000 || slices.Contains(m[0].Info.Assumed, "contextWindow") || slices.Contains(m[0].Info.Assumed, "toolCalling") {
		t.Fatal("declared capabilities not applied", m, err)
	}
	_, err = cfg.Candidates("doubao-unlisted", Requirements{Kind: KindLLM, Tools: true})
	if err == nil || !strings.Contains(errors.Describe(err).Detail, "ark/doubao-unlisted: tool calling") {
		t.Fatal("rejection reason missing", err)
	}
	known := ProviderConfig{ID: "o", Preset: "openai", Protocol: ProtocolResponses, BaseURL: "https://api.openai.com/v1", HasKey: true, Weight: 1, Models: []ModelConfig{{ID: knownModels[0].ID}}}
	if m, err := (ModelsConfig{}).ProviderModel(known, known.Models[0]); err != nil || len(m.Info.Assumed) != 0 {
		t.Fatal("catalog model marked as assumed", m.Info.Assumed, err)
	}
}
