package llm

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestGeminiThinkingLevelWireProtocol(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name      string
		forwardID string
		reasoning string
		wantLevel string
	}{
		{"gemini 3.5 flash minimal", "gemini-3.5-flash", "minimal", "minimal"},
		{"gemini 3.5 flash low", "gemini-3.5-flash", "low", "low"},
		{"gemini 3.5 flash medium", "gemini-3.5-flash", "medium", "medium"},
		{"gemini 3.5 flash high", "gemini-3.5-flash", "high", "high"},
		{"gemini 3.5 flash xhigh maps to high", "gemini-3.5-flash", "xhigh", "high"},
		{"gemini 3.5 flash max maps to high", "gemini-3.5-flash", "max", "high"},
		{"gemini 3.5 flash off maps to low", "gemini-3.5-flash", "off", "low"},
		{"models prefix gemini 3", "models/gemini-3.5-flash", "high", "high"},
		{"vendor prefix gemini 3", "google/gemini-3.5-flash", "medium", "medium"},
		{"gemini 4 pro high", "gemini-4-pro", "high", "high"},
		{"gemini 4 pro off maps to low", "gemini-4-pro", "off", "low"},
		{"gemini 5 pro medium", "gemini-5-pro", "medium", "medium"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var captured string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				captured = readAll(r)
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"candidates":[{"finishReason":"STOP","content":{"parts":[{"text":"ok"}]}}]}`)
			}))
			defer server.Close()

			m := adapterModel(ProtocolGemini, server.URL)
			m.ForwardID = tc.forwardID
			m.Reasoning = tc.reasoning

			if _, err := New(server.Client(), secret).Generate(t.Context(), Request{Model: m, Messages: []Message{TextMessage(RoleUser, "q")}}, nil); err != nil {
				t.Fatalf("Generate failed: %v", err)
			}

			var body map[string]any
			if err := json.Unmarshal([]byte(captured), &body); err != nil {
				t.Fatalf("unmarshal captured request: %v (raw=%s)", err, captured)
			}
			gc, _ := body["generationConfig"].(map[string]any)
			tcObj, ok := gc["thinkingConfig"].(map[string]any)
			if !ok {
				t.Fatalf("missing generationConfig.thinkingConfig in %s", captured)
			}
			if tcObj["thinkingLevel"] != tc.wantLevel {
				t.Errorf("thinkingLevel = %v, want %q (raw=%s)", tcObj["thinkingLevel"], tc.wantLevel, captured)
			}
			if _, hasBudget := tcObj["thinkingBudget"]; hasBudget {
				t.Errorf("Gemini >=3 must not send thinkingBudget (raw=%s)", captured)
			}
		})
	}
}

func TestGeminiLegacyBudgetAndExplicitParameterPrecedence(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name       string
		forwardID  string
		reasoning  string
		wantBudget float64
	}{
		{"gemini 2.5 pro medium", "gemini-2.5-pro", "medium", 8192},
		{"gemini 2.5 pro off", "gemini-2.5-pro", "off", 128},
		{"gemini 2.5 flash off", "gemini-2.5-flash", "off", 0},
		{"gemini 2.5 flash high", "gemini-2.5-flash", "high", 24576},
		{"models prefix 2.5 pro", "models/gemini-2.5-pro", "low", 2048},
		{"gemini 2.0 flash low", "gemini-2.0-flash", "low", 2048},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := adapterModel(ProtocolGemini, "https://example.test")
			m.ForwardID = tc.forwardID
			m.Reasoning = tc.reasoning

			raw, err := RequestBody(Request{Model: m, Messages: []Message{TextMessage(RoleUser, "q")}})
			if err != nil {
				t.Fatalf("RequestBody: %v", err)
			}
			var body map[string]any
			if err := json.Unmarshal(raw, &body); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			gc, _ := body["generationConfig"].(map[string]any)
			tcObj, ok := gc["thinkingConfig"].(map[string]any)
			if !ok || tcObj["thinkingBudget"] != tc.wantBudget {
				t.Errorf("%s thinkingConfig = %v, want thinkingBudget=%v (raw=%s)", tc.forwardID, gc["thinkingConfig"], tc.wantBudget, string(raw))
			}
			if _, hasLevel := tcObj["thinkingLevel"]; hasLevel {
				t.Errorf("%s must not send thinkingLevel (raw=%s)", tc.forwardID, string(raw))
			}
		})
	}

	t.Run("explicit Parameters thinkingConfig takes precedence on Gemini >=3", func(t *testing.T) {
		m := adapterModel(ProtocolGemini, "https://example.test")
		m.ForwardID = "gemini-4-pro"
		m.Reasoning = "high"
		m.Parameters = []ModelParameter{{Name: "thinkingConfig", Value: jsontext.Value(`{"thinkingLevel":"low","includeThoughts":true}`)}}

		raw, err := RequestBody(Request{Model: m, Messages: []Message{TextMessage(RoleUser, "q")}})
		if err != nil {
			t.Fatalf("RequestBody: %v", err)
		}
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		gc, _ := body["generationConfig"].(map[string]any)
		tcObj, ok := gc["thinkingConfig"].(map[string]any)
		if !ok || tcObj["thinkingLevel"] != "low" || tcObj["includeThoughts"] != true {
			t.Errorf("explicit thinkingConfig must win, got %s", string(raw))
		}
	})
}
