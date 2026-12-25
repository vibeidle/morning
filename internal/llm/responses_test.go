package llm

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
)

func testModel(baseURL string) ResolvedModel {
	return ResolvedModel{ModelID: "gpt-6-astra", ProviderID: "test", Protocol: "openai-responses", BaseURL: baseURL, ForwardID: "gpt-6-astra", Info: ModelInfo{Kind: "llm", ContextWindow: 128000, ToolCalling: true, Streaming: true}}
}

func TestResponsesHTTP(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, stream string
		wantError    bool
	}{
		{"complete", "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"r1\",\"model\":\"actual\",\"status\":\"completed\",\"instructions\":\"echoed\",\"tools\":[{\"type\":\"function\",\"name\":\"echoed\"}],\"output\":[{\"type\":\"message\",\"content\":[{\"type\":\"output_text\",\"text\":\"hello\"}]}],\"usage\":{\"input_tokens\":7,\"output_tokens\":2}}}\n\n", false},
		{"missing-terminal", "", true},
		{"incomplete", "data: {\"type\":\"response.incomplete\",\"response\":{\"id\":\"r1\",\"status\":\"incomplete\",\"output\":[]}}\n\n", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			requests := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				if r.URL.Path != "/responses" || r.Header.Get("Authorization") != "Bearer test-secret" {
					t.Error("incorrect model request")
				}
				var body map[string]jsontext.Value
				if err := json.UnmarshalRead(r.Body, &body); err != nil {
					t.Error(err)
				}
				if _, ok := body["max_output_tokens"]; ok {
					t.Error("output limit must be omitted")
				}
				if string(body["store"]) != "false" || string(body["stream"]) != "true" {
					t.Error("incorrect persistence or streaming flag")
				}
				if string(body["thinking"]) != `{"type":"disabled"}` {
					t.Error("provider thinking parameter was not forwarded")
				}
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "\n: keepalive\n\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"hello\"}\n\n"+test.stream)
			}))
			defer server.Close()
			m := testModel(server.URL)
			m.Parameters = []ModelParameter{{Name: "thinking", Value: jsontext.Value(`{"type":"disabled"}`)}}
			client := New(server.Client(), func(context.Context, ResolvedModel) (string, error) { return "test-secret", nil })
			var text string
			r, err := client.Generate(t.Context(), Request{Model: m, Messages: []Message{TextMessage(RoleUser, "hello")}}, func(ev Event) error { text += ev.Delta; return nil })
			if (err != nil) != test.wantError {
				t.Fatalf("error=%v", err)
			}
			if requests != 1 || text != "hello" {
				t.Fatalf("requests=%d text=%q", requests, text)
			}
			if !test.wantError && (r.Text != "hello" || r.Model != "actual" || r.Usage == nil || r.Usage.Input != 7) {
				t.Fatalf("incorrect response: %+v", r)
			}
			if !test.wantError && (strings.Contains(string(r.Metadata), "echoed") || !strings.Contains(string(r.Metadata), `"usage"`)) {
				t.Fatal("metadata must keep the response envelope without echoed request fields", string(r.Metadata))
			}
			if test.name == "missing-terminal" && (len(r.Message.Parts) != 1 || !strings.Contains(string(r.Message.Parts[0].Native), "hello")) {
				t.Fatal("interrupted stream discarded received text")
			}
		})
	}
}

func TestInterruptedToolStream(t *testing.T) {
	t.Parallel()
	stream := "data: {\"type\":\"response.output_item.added\",\"output_index\":0,\"item\":{\"type\":\"function_call\",\"call_id\":\"c\",\"name\":\"lookup\",\"arguments\":\"\"}}\n\n" +
		"data: {\"type\":\"response.function_call_arguments.delta\",\"output_index\":0,\"delta\":\"{\\\"x\\\":\"}\n\n"
	r, err := readStream(strings.NewReader(stream), nil)
	if err == nil || len(r.ToolCalls) != 0 || len(r.Message.Parts) != 1 || r.Message.Parts[0].ToolCall != nil {
		t.Fatal("partial tool call treated as executable or lost")
	}
	var item struct {
		Arguments string `json:"arguments"`
	}
	if err := json.Unmarshal(r.Message.Parts[0].Native, &item); err != nil || item.Arguments != `{"x":` {
		t.Fatal("partial tool arguments not preserved")
	}
}

// testProvider constructs a keyed provider from a preset, using preset compatibility defaults.
func testProvider(id, preset, baseURL string, models ...ModelConfig) ProviderConfig {
	p, _ := PresetFor(preset)
	return ProviderConfig{ID: id, Preset: preset, Protocol: p.Protocol, Compat: p.Compat, BaseURL: baseURL, HasKey: true, Weight: 1, Models: models}
}

func TestResolveSnapshot(t *testing.T) {
	t.Parallel()
	c := ModelsConfig{Default: "logical", Providers: []ProviderConfig{
		testProvider("first", "volcengine", "https://example.com/v1", ModelConfig{ID: "logical", Kind: "llm", ForwardID: "vendor/model", SchemaMode: "prompt", ContextWindow: 128000, Parameters: []ModelParameter{{Name: "temperature", Value: jsontext.Value(`0.1`)}}}),
		{ID: "unused", Weight: 1, Preset: "openai", Protocol: "openai-responses", BaseURL: "https://example.com/v1", Models: []ModelConfig{{ID: "logical", Kind: "llm", ForwardID: "vendor/model", SchemaMode: "prompt", ContextWindow: 128000, Parameters: []ModelParameter{{Name: "temperature", Value: jsontext.Value(`0.1`)}}}}},
		{ID: "second", Disabled: true, Preset: "openai", Protocol: "openai-responses", HasKey: true, BaseURL: "https://example.com/v1", Models: []ModelConfig{{ID: "logical", Kind: "llm", ContextWindow: 128000}}},
	}}
	c.Providers = slices.Delete(c.Providers, 1, 2)
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	m, err := c.Resolve("")
	if err != nil {
		t.Fatal(err)
	}
	c.Providers[0].Models[0].Parameters[0].Value[0] = '9'
	c.Providers[0].Models[0].SchemaMode = "native"
	if m.Protocol != "openai-responses" || m.Compat.ThinkingFormat != "thinking-type" || m.SchemaMode != "prompt" || m.ProviderID != "first" || m.ForwardID != "vendor/model" || string(m.Parameters[0].Value) != "0.1" {
		t.Fatal("resolution is not a snapshot")
	}
	if _, err := c.Resolve("second/logical"); err == nil {
		t.Fatal("disabled provider accepted")
	}
}

// TestInputBudgetBeforeHTTP covers text costs in actual requests; rejection neither contacts the provider nor rewrites input.
func TestInputBudgetBeforeHTTP(t *testing.T) {
	t.Parallel()
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		fmt.Fprint(w, `{"id":"budget-ok","status":"completed","output":[]}`)
	}))
	defer server.Close()
	large := strings.Repeat("预算abc😀", 4000)
	quoted, err := json.Marshal(large)
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"instructions", "input", "tool", "schema", "parameters", "valid"} {
		t.Run(part, func(t *testing.T) {
			m := testModel(server.URL)
			m.Info.ContextWindow = 4096
			req := Request{Model: m, Messages: []Message{TextMessage(RoleUser, "hi")}}
			switch part {
			case "instructions":
				req.Instructions = large
			case "input":
				req.Messages = []Message{TextMessage(RoleUser, large)}
			case "tool":
				req.Tools = []Tool{{Name: "lookup", Description: large, Parameters: jsontext.Value(`{"type":"object"}`)}}
			case "schema":
				req.OutputSchema = jsontext.Value(`{"type":"string","description":` + string(quoted) + `}`)
			case "parameters":
				req.Model.Parameters = []ModelParameter{{Name: "text", Value: jsontext.Value(`{"format":{"type":"json_schema","name":"result","schema":{"type":"string","description":` + string(quoted) + `}}}`)}}
			}
			before := requests
			input := req.Messages[0].Text()
			_, err := New(server.Client(), nil).Generate(t.Context(), req, nil)
			if part == "valid" {
				if err != nil || requests != before+1 {
					t.Fatal("fitting request rejected", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "input exceeds budget") || requests != before {
				t.Fatal("oversized request reached provider", part, err, requests)
			}
			if req.Messages[0].Text() != input {
				t.Fatal("budget check rewrote original messages")
			}
		})
	}
}

func BenchmarkReadStreamLongOutput(b *testing.B) {
	for _, size := range []int{32 << 10, 128 << 10} {
		b.Run(fmt.Sprintf("%dKiB", size>>10), func(b *testing.B) {
			var stream strings.Builder
			stream.WriteString("data: {\"type\":\"response.output_item.added\",\"output_index\":0,\"item\":{\"type\":\"message\",\"content\":[]}}\n\n")
			for range size / 32 {
				stream.WriteString("data: {\"type\":\"response.output_text.delta\",\"output_index\":0,\"content_index\":0,\"delta\":\"0123456789abcdef0123456789abcdef\"}\n\n")
			}
			input := stream.String()
			b.SetBytes(int64(size))
			b.ReportAllocs()
			for b.Loop() {
				result, err := readStream(strings.NewReader(input), nil)
				if err == nil || len(result.Text) != size || len(result.Message.Parts) != 1 {
					b.Fatal("interrupted output was lost", err)
				}
			}
		})
	}
}

func TestInterruptedStreamPreservesIndexedContent(t *testing.T) {
	t.Parallel()
	stream := strings.Join([]string{
		`data: {"type":"response.output_item.added","output_index":4,"item":{"type":"message","id":"message-id","content":[{"type":"output_text","text":"prefix:"}],"provider_field":"preserved"}}`,
		`data: {"type":"response.output_text.delta","output_index":4,"content_index":0,"delta":"A"}`,
		`data: {"type":"response.output_text.delta","output_index":4,"content_index":1,"delta":"B"}`,
		`data: {"type":"response.output_text.delta","output_index":4,"content_index":0,"delta":"C"}`,
		`data: {"type":"response.refusal.delta","output_index":4,"content_index":2,"delta":"No"}`,
		`data: {"type":"response.output_item.added","output_index":2,"item":{"type":"function_call","call_id":"c","name":"lookup","arguments":"{\"x\":"}}`,
		`data: {"type":"response.function_call_arguments.delta","output_index":2,"delta":"1"}`,
		`data: {"type":"response.output_item.added","output_index":6,"item":{"type":"reasoning","encrypted_content":"initial"}}`,
		`data: {"type":"response.output_item.done","output_index":6,"item":{"type":"reasoning","encrypted_content":"final"}}`,
	}, "\n\n") + "\n\n"
	result, err := readStream(strings.NewReader(stream), nil)
	if err == nil || result.Status != "interrupted" || result.Text != "ABCNo" || len(result.Message.Parts) != 3 || len(result.ToolCalls) != 0 {
		t.Fatal("interrupted stream lost indexed content or enabled a partial tool", result, err)
	}
	var call struct {
		Arguments string `json:"arguments"`
	}
	if err := json.Unmarshal(result.Message.Parts[0].Native, &call); err != nil || call.Arguments != `{"x":1` {
		t.Fatal("tool argument fragments lost", string(result.Message.Parts[0].Native), err)
	}
	var message struct {
		ID            string `json:"id"`
		ProviderField string `json:"provider_field"`
		Content       []struct {
			Text    string `json:"text"`
			Refusal string `json:"refusal"`
		} `json:"content"`
	}
	if err := json.Unmarshal(result.Message.Parts[1].Native, &message); err != nil || message.ID != "message-id" || message.ProviderField != "preserved" || len(message.Content) != 3 || message.Content[0].Text != "prefix:AC" || message.Content[1].Text != "B" || message.Content[2].Refusal != "No" {
		t.Fatal("message fragments or metadata lost", string(result.Message.Parts[1].Native), err)
	}
	if string(result.Message.Parts[2].Native) != `{"type":"reasoning","encrypted_content":"final"}` || result.Message.Parts[2].Type != PartReasoning {
		t.Fatal("completed item was replaced with its partial form")
	}
}

func TestStreamInvalidContentKeepsReceivedOutput(t *testing.T) {
	t.Parallel()
	for _, content := range []string{`null`, `{"type":"message","content":[null]}`, `{"type":"message","content":[]}`} {
		stream := "data: {\"type\":\"response.output_item.added\",\"output_index\":0,\"item\":" + content + "}\n\n" +
			"data: {\"type\":\"response.output_text.delta\",\"output_index\":0,\"content_index\":1,\"delta\":\"received\"}\n\n"
		result, err := readStream(strings.NewReader(stream), nil)
		if err == nil || result.Text != "received" || len(result.Message.Parts) != 1 {
			t.Fatal("invalid content must fail without losing received text", result, err)
		}
	}
}

func TestStreamMultilineEventLimit(t *testing.T) {
	t.Parallel()
	readers := []io.Reader{strings.NewReader("data: {\"type\":\"response.output_text.delta\",\"delta\":\"received\"}\n\n")}
	line := "data: " + strings.Repeat(" ", 1<<20) + "\n"
	for range 33 {
		readers = append(readers, strings.NewReader(line))
	}
	result, err := readStream(io.MultiReader(readers...), nil)
	if err == nil || !strings.Contains(err.Error(), "event exceeds 32 MiB") {
		t.Fatal("multiline event bypassed the frame limit", err)
	}
	if result.Status != "interrupted" || result.Text != "received" || len(result.Message.Parts) != 1 {
		t.Fatal("oversized event discarded previously received output", result)
	}
}

func TestVolcengineDefaultThinking(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		protocol   string
		parameters []ModelParameter
		want       string
	}{
		{"ark-default", "volcengine", nil, `{"type":"disabled"}`},
		{"ark-explicit", "volcengine", []ModelParameter{{Name: "thinking", Value: jsontext.Value(`{"type":"enabled"}`)}}, `{"type":"enabled"}`},
		{"ark-reasoning", "volcengine", []ModelParameter{{Name: "reasoning", Value: jsontext.Value(`{"effort":"low"}`)}}, ""},
		{"other-preset", "openai", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := ModelsConfig{Providers: []ProviderConfig{testProvider("p", tc.protocol, "https://example.com/v1", ModelConfig{ID: "m", Kind: "llm", ContextWindow: 262144, Parameters: tc.parameters})}}
			resolved, err := config.Resolve("p/m")
			if err != nil {
				t.Fatal(err)
			}
			raw, err := RequestBody(Request{Model: resolved})
			if err != nil {
				t.Fatal(err)
			}
			var body map[string]jsontext.Value
			if err := json.Unmarshal(raw, &body); err != nil {
				t.Fatal(err)
			}
			if string(body["thinking"]) != tc.want {
				t.Fatal("wrong effective thinking", string(raw))
			}
			if tc.name == "ark-reasoning" && string(body["reasoning"]) != `{"effort":"low"}` {
				t.Fatal("explicit reasoning lost")
			}
			if _, ok := body["max_output_tokens"]; ok {
				t.Fatal("unexpected output limit")
			}
			if len(config.Providers[0].Models[0].Parameters) != len(tc.parameters) {
				t.Fatal("default mutated provider configuration")
			}
		})
	}
}

func TestResponsesStreamStructuredModesAndSSEEvents(t *testing.T) {
	t.Parallel()
	schema := jsontext.Value(`{"type":"object","properties":{"ok":{"type":"boolean"}},"required":["ok"]}`)
	for _, mode := range []string{"prompt", "native"} {
		t.Run(mode, func(t *testing.T) {
			var gotBody map[string]jsontext.Value
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if err := json.UnmarshalRead(r.Body, &gotBody); err != nil {
					t.Error(err)
				}
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w,
					"event: response.output_text.delta\ndata: {\"output_index\":0,\"delta\":\"{\\\"ok\\\":\"}\n\n"+
						"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\ndata: \"output_index\":0,\"delta\":\"true}\"}\n\n"+
						"event: response.completed\ndata: {\"response\":{\"id\":\"r1\",\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"content\":[{\"type\":\"output_text\",\"text\":\"{\\\"ok\\\":true}\"}]}]}}\n\n",
				)
			}))
			defer server.Close()
			m := testModel(server.URL)
			m.SchemaMode = mode
			var deltas strings.Builder
			res, err := New(server.Client(), nil).Generate(t.Context(), Request{
				Model:        m,
				Instructions: "base",
				Messages:     []Message{TextMessage(RoleUser, "go")},
				OutputSchema: schema,
			}, func(ev Event) error {
				deltas.WriteString(ev.Delta)
				return nil
			})
			if err != nil {
				t.Fatalf("Generate(%s): %v", mode, err)
			}
			if res.Text != `{"ok":true}` || deltas.String() != `{"ok":true}` {
				t.Fatalf("unexpected text/deltas: %q / %q", res.Text, deltas.String())
			}
			if mode == "prompt" {
				if !strings.Contains(string(gotBody["instructions"]), "JSON Schema") || !strings.Contains(string(gotBody["text"]), `"type":"text"`) {
					t.Fatalf("prompt mode body mismatch: %v", gotBody)
				}
			} else if !strings.Contains(string(gotBody["text"]), `"type":"json_schema"`) {
				t.Fatalf("native mode body mismatch: %v", gotBody)
			}
		})
	}
}

func TestPromptSchemaFollowsTextEditorInstructions(t *testing.T) {
	t.Parallel()
	schema := jsontext.Value(`{"type":"object","properties":{"ok":{"type":"boolean"}},"required":["ok"]}`)
	m := testModel("https://example.test")
	m.SchemaMode = "prompt"
	m.CustomTools = false
	raw, err := RequestBody(Request{
		Model:        m,
		Instructions: "base",
		Messages:     []Message{TextMessage(RoleUser, "go")},
		TextTool:     "fs_apply_patch",
		Tools:        []Tool{{Name: "fs_apply_patch", Kind: ToolCustom, Description: "Apply a patch."}},
		OutputSchema: schema,
	})
	if err != nil {
		t.Fatal(err)
	}
	var body struct {
		Instructions string `json:"instructions"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	editorIdx := strings.Index(body.Instructions, "Begin Patch")
	schemaIdx := strings.Index(body.Instructions, "JSON Schema")
	if editorIdx < 0 || schemaIdx < 0 || editorIdx >= schemaIdx {
		t.Fatalf("expected editor instructions before prompt schema instructions, got: %q", body.Instructions)
	}
	if !strings.HasSuffix(body.Instructions, string(schema)) {
		t.Fatalf("expected instructions to end with output schema, got: %q", body.Instructions)
	}
}
