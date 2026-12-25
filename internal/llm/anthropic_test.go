package llm

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAnthropicAdaptiveThinkingWireProtocol(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name       string
		forwardID  string
		reasoning  string
		maxOutput  int64
		wantEffort string
	}{
		{"opus 4.6 low", "claude-opus-4-6", "low", 32000, "low"},
		{"opus 4.6 medium", "claude-opus-4-6", "medium", 32000, "medium"},
		{"opus 4.6 high", "claude-opus-4-6", "high", 32000, "high"},
		{"opus 4.6 xhigh maps to max", "claude-opus-4-6", "xhigh", 32000, "max"},
		{"opus 4.6 max", "claude-opus-4-6", "max", 32000, "max"},
		{"sonnet 4.6 medium", "claude-sonnet-4-6", "medium", 32000, "medium"},
		{"sonnet 4.6 dated", "claude-sonnet-4-6-20260201", "high", 32000, "high"},
		{"slash prefix 4.6", "anthropic/claude-opus-4.6", "medium", 32000, "medium"},
		{"bedrock prefix 4.6", "anthropic.claude-sonnet-4.6-v1:0", "low", 32000, "low"},
		{"opus 4.8 high", "claude-opus-4-8", "high", 32000, "high"},
		{"opus 5.5 high", "claude-opus-5-5", "high", 32000, "high"},
		{"opus 5.5 xhigh stays xhigh", "claude-opus-5-5", "xhigh", 32000, "xhigh"},
		{"fable 5.1 medium", "claude-fable-5-1", "medium", 32000, "medium"},
		{"mythos 5 high", "claude-mythos-5", "high", 32000, "high"},
		{"adaptive does not require budget max_tokens", "claude-opus-4-6", "high", 1500, "high"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var captured string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				captured = readAll(r)
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"id":"a1","model":"`+tc.forwardID+`","stop_reason":"end_turn","content":[{"type":"text","text":"ok"}]}`)
			}))
			defer server.Close()

			m := adapterModel(ProtocolAnthropic, server.URL)
			m.ForwardID = tc.forwardID
			m.Reasoning = tc.reasoning
			m.Info.MaxOutputTokens = tc.maxOutput

			if _, err := New(server.Client(), secret).Generate(t.Context(), Request{Model: m, Messages: []Message{TextMessage(RoleUser, "q")}}, nil); err != nil {
				t.Fatalf("Generate failed: %v", err)
			}

			var body map[string]any
			if err := json.Unmarshal([]byte(captured), &body); err != nil {
				t.Fatalf("unmarshal captured request: %v (raw=%s)", err, captured)
			}
			if body["max_tokens"] != float64(tc.maxOutput) {
				t.Errorf("max_tokens = %v, want %d (raw=%s)", body["max_tokens"], tc.maxOutput, captured)
			}
			thinking, ok := body["thinking"].(map[string]any)
			if !ok {
				t.Fatalf("missing thinking object in %s", captured)
			}
			if thinking["type"] != "adaptive" {
				t.Errorf("thinking.type = %v, want adaptive (raw=%s)", thinking["type"], captured)
			}
			if thinking["display"] != "summarized" {
				t.Errorf("thinking.display = %v, want summarized (raw=%s)", thinking["display"], captured)
			}
			if _, hasBudget := thinking["budget_tokens"]; hasBudget {
				t.Errorf("adaptive thinking must not send budget_tokens (raw=%s)", captured)
			}
			oc, ok := body["output_config"].(map[string]any)
			if !ok || oc["effort"] != tc.wantEffort {
				t.Errorf("output_config = %v, want effort=%q (raw=%s)", body["output_config"], tc.wantEffort, captured)
			}
		})
	}
}

func TestAnthropicAdaptiveThinkingOffAndLegacyModels(t *testing.T) {
	t.Parallel()

	t.Run("claude 4.6 off omits thinking and budget_tokens", func(t *testing.T) {
		m := adapterModel(ProtocolAnthropic, "https://example.test")
		m.ForwardID = "claude-opus-4-6"
		m.Reasoning = "off"
		m.Info.MaxOutputTokens = 32000

		raw, err := RequestBody(Request{Model: m, Messages: []Message{TextMessage(RoleUser, "q")}})
		if err != nil {
			t.Fatalf("RequestBody: %v", err)
		}
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if _, hasThinking := body["thinking"]; hasThinking {
			t.Errorf("off on Claude 4.6 must omit thinking, got %s", string(raw))
		}
		if _, hasOC := body["output_config"]; hasOC {
			t.Errorf("off on Claude 4.6 must omit output_config, got %s", string(raw))
		}
	})

	for _, forwardID := range []string{
		"claude-sonnet-4-5",
		"claude-sonnet-4-5-20250929",
		"claude-haiku-4-5",
		"claude-opus-4-20250514",
		"claude-3-7-sonnet-20250219",
	} {
		t.Run("legacy "+forwardID+" preserves enabled budget_tokens", func(t *testing.T) {
			m := adapterModel(ProtocolAnthropic, "https://example.test")
			m.ForwardID = forwardID
			m.Reasoning = "medium"
			m.Info.MaxOutputTokens = 32000

			raw, err := RequestBody(Request{Model: m, Messages: []Message{TextMessage(RoleUser, "q")}})
			if err != nil {
				t.Fatalf("RequestBody: %v", err)
			}
			var body map[string]any
			if err := json.Unmarshal(raw, &body); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			thinking, ok := body["thinking"].(map[string]any)
			if !ok || thinking["type"] != "enabled" || thinking["budget_tokens"] != float64(8192) {
				t.Errorf("legacy %s thinking = %v, want type=enabled budget_tokens=8192 (raw=%s)", forwardID, body["thinking"], string(raw))
			}
			if _, hasOC := body["output_config"]; hasOC {
				t.Errorf("legacy %s must not send output_config, got %s", forwardID, string(raw))
			}
		})
	}

	t.Run("explicit Parameters thinking takes precedence on 4.6", func(t *testing.T) {
		m := adapterModel(ProtocolAnthropic, "https://example.test")
		m.ForwardID = "claude-opus-4-6"
		m.Reasoning = "high"
		m.Info.MaxOutputTokens = 32000
		m.Parameters = []ModelParameter{{Name: "thinking", Value: jsontext.Value(`{"type":"disabled"}`)}}

		raw, err := RequestBody(Request{Model: m, Messages: []Message{TextMessage(RoleUser, "q")}})
		if err != nil {
			t.Fatalf("RequestBody: %v", err)
		}
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		thinking, ok := body["thinking"].(map[string]any)
		if !ok || thinking["type"] != "disabled" {
			t.Errorf("explicit thinking parameter must win, got %s", string(raw))
		}
		if _, hasOC := body["output_config"]; hasOC {
			t.Errorf("explicit thinking parameter must not emit output_config, got %s", string(raw))
		}
	})

	t.Run("merges effort into existing output_config without clobbering sibling keys", func(t *testing.T) {
		m := adapterModel(ProtocolAnthropic, "https://example.test")
		m.ForwardID = "claude-opus-4-6"
		m.Reasoning = "high"
		m.Info.MaxOutputTokens = 32000
		const originalOutputConfig = `{"format":{"type":"json_schema"}}`
		m.Parameters = []ModelParameter{{Name: "output_config", Value: jsontext.Value(originalOutputConfig)}}

		raw, err := RequestBody(Request{Model: m, Messages: []Message{TextMessage(RoleUser, "q")}})
		if err != nil {
			t.Fatalf("RequestBody: %v", err)
		}
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		oc, ok := body["output_config"].(map[string]any)
		if !ok || oc["effort"] != "high" {
			t.Errorf("output_config = %v, want merged effort=high (raw=%s)", body["output_config"], string(raw))
		}
		format, ok := oc["format"].(map[string]any)
		if !ok || format["type"] != "json_schema" {
			t.Errorf("output_config.format = %v, want type=json_schema (raw=%s)", oc["format"], string(raw))
		}
		if len(m.Parameters) != 1 || string(m.Parameters[0].Value) != originalOutputConfig {
			t.Errorf("original Parameters mutated: got %+v, want unchanged %s", m.Parameters, originalOutputConfig)
		}
	})
}
