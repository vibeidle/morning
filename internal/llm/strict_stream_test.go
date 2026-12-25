package llm

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vibeidle/morning/pkg/errors"
)

const strictTestSchema = `{"type":"object","required":["a"],"additionalProperties":false,"properties":{"a":{"type":"string"},"b":{"type":"string"}}}`
const strictTestConverted = `{"additionalProperties":false,"properties":{"a":{"type":"string"},"b":{"type":["string","null"]}},"required":["a","b"],"type":"object"}`

// TestStrictRequestBodies covers Responses/Completions, native/tool, Strict, and convertibility combinations, plus original schemas for Anthropic/Gemini.
func TestStrictRequestBodies(t *testing.T) {
	t.Parallel()
	convertible := jsontext.Value(strictTestSchema)
	inconvertible := jsontext.Value(`{"type":"object","properties":{"m":{"type":"object"}}}`)
	for _, protocol := range []string{ProtocolResponses, ProtocolCompletions} {
		for _, mode := range []string{"native", "tool"} {
			for _, strict := range []bool{false, true} {
				for _, ok := range []bool{true, false} {
					t.Run(fmt.Sprintf("%s/%s/strict=%v/convertible=%v", protocol, mode, strict, ok), func(t *testing.T) {
						schema, want := convertible, strict
						if !ok {
							schema, want = inconvertible, false
						}
						m := adapterModel(protocol, "https://example.test")
						m.SchemaMode = mode
						raw, err := RequestBody(Request{Model: m, Messages: []Message{TextMessage(RoleUser, "q")}, Tools: []Tool{{Name: "lookup", Parameters: jsontext.Value(`{"type":"object"}`)}}, OutputSchema: schema, Strict: strict})
						if err != nil {
							t.Fatal(err)
						}
						body := string(raw)
						sent := string(schema)
						if want {
							sent = strictTestConverted
						}
						if !strings.Contains(body, sent) {
							t.Fatalf("expected schema %s in %s", sent, body)
						}
						if want == strings.Contains(body, string(inconvertible)) && !ok {
							t.Fatalf("inconvertible schema must be sent as is: %s", body)
						}
						if mode == "native" {
							if got := strings.Contains(body, `"strict":true`); got != want {
								t.Fatalf("strict=%v want %v: %s", got, want, body)
							}
							return
						}
						// In tool mode, only final_result carries strict; ordinary tools remain unchanged.
						var fields struct {
							Tools []map[string]any `json:"tools"`
						}
						if err := json.Unmarshal(raw, &fields); err != nil {
							t.Fatal(err)
						}
						for _, tool := range fields.Tools {
							fn := tool
							if inner, ok := tool["function"].(map[string]any); ok {
								fn = inner
							}
							strictValue, has := fn["strict"]
							switch fn["name"] {
							case "lookup":
								if protocol == ProtocolCompletions && has || protocol == ProtocolResponses && strictValue != false {
									t.Fatalf("business tool strict changed: %v", fn)
								}
							case "final_result":
								if strictValue != want {
									t.Fatalf("final_result strict = %v want %v", strictValue, want)
								}
							}
						}
					})
				}
			}
		}
	}
	for protocol, mode := range map[string]string{ProtocolAnthropic: "tool", ProtocolGemini: "native"} {
		m := adapterModel(protocol, "https://example.test")
		m.SchemaMode = mode
		raw, err := RequestBody(Request{Model: m, Messages: []Message{TextMessage(RoleUser, "q")}, OutputSchema: convertible, Strict: true})
		if err != nil || !strings.Contains(string(raw), strictTestSchema) || strings.Contains(string(raw), `"strict"`) {
			t.Fatal(protocol, "schema must be sent as is", string(raw), err)
		}
	}
}

// TestVolcenginePresetUsesSubsetStrict checks that the Ark preset has no dedicated strict switch; business Strict uses subset conversion.
func TestVolcenginePresetUsesSubsetStrict(t *testing.T) {
	t.Parallel()
	cfg := ModelsConfig{Providers: []ProviderConfig{testProvider("ark", "volcengine", "https://example.com/v1", ModelConfig{ID: "m", Kind: "llm", ContextWindow: 262144})}}
	m, err := cfg.Resolve("ark/m")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := RequestBody(Request{Model: m, OutputSchema: jsontext.Value(strictTestSchema), Strict: true})
	if err != nil || !strings.Contains(string(raw), strictTestConverted) || !strings.Contains(string(raw), `"strict":true`) {
		t.Fatal(string(raw), err)
	}
	raw, err = RequestBody(Request{Model: m, OutputSchema: jsontext.Value(strictTestSchema)})
	if err != nil || !strings.Contains(string(raw), `"strict":false`) {
		t.Fatal("non strict request", string(raw), err)
	}
}

// TestDeepSeekSchemaMode checks the native preset default: thinking enabled, including empty reasoning, rejects tool; reasoning=off permits it.
func TestDeepSeekSchemaMode(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		reasoning string
		mode      string
		params    []ModelParameter
		wantErr   bool
	}{
		{"default native", "", "", nil, false},
		{"tool with empty reasoning", "", "tool", nil, true},
		{"tool with high reasoning", "high", "tool", nil, true},
		{"tool with reasoning off", "off", "tool", nil, false},
		{"tool with explicit thinking disabled", "", "tool", []ModelParameter{{Name: "thinking", Value: jsontext.Value(`{"type":"disabled"}`)}}, false},
		{"tool with explicit thinking enabled", "", "tool", []ModelParameter{{Name: "thinking", Value: jsontext.Value(`{"type":"enabled"}`)}}, true},
		{"tool with reasoning_effort none", "", "tool", []ModelParameter{{Name: "reasoning_effort", Value: jsontext.Value(`"none"`)}}, false},
		{"native with thinking on", "high", "native", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := ModelsConfig{Providers: []ProviderConfig{testProvider("d", "deepseek", "https://api.deepseek.com", ModelConfig{ID: "m", Kind: "llm", ContextWindow: 128000, SchemaMode: tc.mode, Reasoning: tc.reasoning, Parameters: tc.params})}}
			m, err := cfg.ProviderModel(cfg.Providers[0], cfg.Providers[0].Models[0])
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if err == nil && tc.mode == "" && m.SchemaMode != "native" {
				t.Fatal("deepseek default must be native", m.SchemaMode)
			}
		})
	}
}

// sseServer returns a Responses test upstream that replays SSE according to body content.
func responsesSSE(text string) string {
	done, _ := json.Marshal(map[string]any{"id": "r", "model": "m", "status": "completed", "usage": map[string]int{"input_tokens": 5, "output_tokens": 2}, "output": []any{map[string]any{"type": "message", "content": []any{map[string]string{"type": "output_text", "text": text}}}}})
	delta, _ := json.Marshal(map[string]any{"type": "response.output_text.delta", "delta": text})
	return "data: " + string(delta) + "\n\ndata: {\"type\":\"response.completed\",\"response\":" + string(done) + "}\n\n"
}

// TestStreamedStructuredNullsDropped checks streaming structured output: content passes validation, optional nulls are removed at the shared output boundary, usage is retained, and Message keeps raw output.
func TestStreamedStructuredNullsDropped(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Stream bool `json:"stream"`
		}
		_ = json.UnmarshalRead(r.Body, &body)
		if !body.Stream || r.Header.Get("Accept") != "text/event-stream" {
			t.Error("request must stream")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, responsesSSE(`{"a":"x","b":null}`))
	}))
	defer server.Close()
	m := testModel(server.URL)
	var deltas strings.Builder
	r, err := New(server.Client(), nil).Generate(t.Context(), Request{Model: m, OutputSchema: jsontext.Value(strictTestSchema), Strict: true}, func(e Event) error { deltas.WriteString(e.Delta); return nil })
	if err != nil {
		t.Fatal(err)
	}
	if r.Text != `{"a":"x"}` || deltas.String() != `{"a":"x","b":null}` || r.Usage == nil || r.Usage.Input != 5 {
		t.Fatalf("text=%q deltas=%q usage=%+v", r.Text, deltas.String(), r.Usage)
	}
	if !strings.Contains(r.Message.Parts[0].Text, `"b":null`) {
		t.Fatal("message must keep the raw model output", r.Message.Parts)
	}
}

// TestStreamedToolSchemaResult checks streaming tool mode: final_result arguments become text with optional nulls removed.
func TestStreamedToolSchemaResult(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		done := `{"id":"r","status":"completed","output":[{"type":"function_call","call_id":"c","name":"final_result","arguments":"{\"a\":\"x\",\"b\":null}"}]}`
		fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"response\":"+done+"}\n\n")
	}))
	defer server.Close()
	m := testModel(server.URL)
	m.SchemaMode = "tool"
	r, err := New(server.Client(), nil).Generate(t.Context(), Request{Model: m, OutputSchema: jsontext.Value(strictTestSchema), Strict: true, DisableTools: true}, nil)
	if err != nil || r.Text != `{"a":"x"}` || len(r.ToolCalls) != 0 {
		t.Fatalf("%+v %v", r, err)
	}
}

// TestStreamFailures covers streaming upstream 4xx/5xx responses, interruptions, and ctx timeouts.
func TestStreamFailures(t *testing.T) {
	t.Parallel()
	for _, status := range []int{400, 500} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
			fmt.Fprint(w, "secret-body")
		}))
		_, err := New(server.Client(), nil).Generate(t.Context(), Request{Model: testModel(server.URL)}, nil)
		server.Close()
		if err == nil || !strings.Contains(err.Error(), fmt.Sprint(status)) || strings.Contains(err.Error(), "secret-body") {
			t.Fatalf("status %d: %v", status, err)
		}
	}
	dropped := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"par\"}\n\n")
	}))
	r, err := New(dropped.Client(), nil).Generate(t.Context(), Request{Model: testModel(dropped.URL)}, nil)
	dropped.Close()
	if err == nil || r.Status != "interrupted" || r.Text != "par" {
		t.Fatalf("mid-stream disconnect: %+v %v", r, err)
	}
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"x\"}\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer slow.Close()
	cause := errors.ErrUpstreamTimeout.New("request time limit")
	ctx, cancel := context.WithTimeoutCause(t.Context(), 100*time.Millisecond, cause)
	defer cancel()
	_, err = New(slow.Client(), nil).Generate(ctx, Request{Model: testModel(slow.URL)}, nil)
	if !errors.Is(err, cause) {
		t.Fatalf("context cause lost: %v", err)
	}
}

// TestStreamedProtocols checks streaming request shapes and tool call parsing for Completions/Anthropic/Gemini.
func TestStreamedProtocols(t *testing.T) {
	t.Parallel()
	for _, tc := range adapterCases() {
		t.Run(tc.protocol, func(t *testing.T) {
			var path, accept string
			var stream bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				path, accept = r.URL.RequestURI(), r.Header.Get("Accept")
				var body struct {
					Stream bool `json:"stream"`
				}
				_ = json.UnmarshalRead(r.Body, &body)
				stream = body.Stream
				kind, text := tc.first(true)
				w.Header().Set("Content-Type", kind)
				fmt.Fprint(w, text)
			}))
			defer server.Close()
			m := adapterModel(tc.protocol, server.URL)
			m.Info.Streaming = true
			r, err := New(server.Client(), secret).Generate(t.Context(), Request{Model: m, Messages: []Message{TextMessage(RoleUser, "q")}, Tools: []Tool{{Name: "lookup", Parameters: jsontext.Value(`{"type":"object"}`)}}}, nil)
			if err != nil || len(r.ToolCalls) != 1 || r.Usage == nil || *r.Usage != tc.usage {
				t.Fatalf("%+v %v", r, err)
			}
			if accept != "text/event-stream" {
				t.Fatal("accept header", accept)
			}
			if tc.protocol == ProtocolGemini {
				if path != "/models/m:streamGenerateContent?alt=sse" {
					t.Fatal("gemini path", path)
				}
			} else if !stream {
				t.Fatal("stream flag missing")
			}
		})
	}
}
