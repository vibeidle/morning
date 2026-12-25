package llm

import (
	"context"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/vibeidle/morning/pkg/errors"
)

// systemOneModel is a test decision model snapshot with a caller-provided address.
func systemOneModel(baseURL string) ResolvedModel {
	return ResolvedModel{Protocol: ProtocolSystemOne, BaseURL: baseURL + "/v1", ForwardID: "pie/typesafe/jev-latest", Info: ModelInfo{Kind: KindDecision, ContextWindow: 32000}}
}

// TestDecideRequestShape checks the request path, authentication, state, and single noul question, then decodes the answer and usage.
func TestDecideRequestShape(t *testing.T) {
	t.Parallel()
	state := map[string]string{"goal": "客户交付群", "new_messages": "[10-21 09:00] Alice: 改到周五"}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/systemone" {
			t.Errorf("decision request = %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer secret" {
			t.Errorf("authorization = %q", got)
		}
		if got := r.Header.Get("Content-Type"); got != "application/json" {
			t.Errorf("content type = %q", got)
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
			http.Error(w, "read", http.StatusBadRequest)
			return
		}
		var body struct {
			Model     string            `json:"model"`
			State     map[string]string `json:"state"`
			Questions map[string]struct {
				Type         string `json:"type"`
				Instructions string `json:"instructions"`
			} `json:"questions"`
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("decision body: %v (%s)", err, raw)
			http.Error(w, "decode", http.StatusBadRequest)
			return
		}
		if body.Model != "pie/typesafe/jev-latest" {
			t.Errorf("model = %q", body.Model)
		}
		if len(body.State) != len(state) || body.State["goal"] != state["goal"] || body.State["new_messages"] != state["new_messages"] {
			t.Errorf("state = %+v", body.State)
		}
		question, ok := body.Questions[decisionQuestion]
		if len(body.Questions) != 1 || !ok || question.Type != "noul" || question.Instructions == "" {
			t.Errorf("questions = %+v", body.Questions)
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"model":"jev-1.14.0","answers":{"record":{"type":"noul","noul":0.82}},"usage":{"input_tokens":546,"output_tokens":57}}`)
	}))
	defer upstream.Close()
	keys := func(context.Context, ResolvedModel) (string, error) { return "secret", nil }
	got, err := New(upstream.Client(), keys).Decide(t.Context(), systemOneModel(upstream.URL), state, "Decide whether `new_messages` matter.")
	if err != nil {
		t.Fatal(err)
	}
	if got.Kind != KindDecision || got.Score != 0.82 || got.Model != "jev-1.14.0" {
		t.Fatalf("decision = %+v", got)
	}
	if got.Usage == nil || got.Usage.Input != 546 || got.Usage.Output != 57 || got.Usage.Total != 603 {
		t.Fatalf("decision usage = %+v", got.Usage)
	}
}

// TestDecideErrors returns upstream errors for non-2xx responses, missing noul answers, and non-JSON responses without including content in error descriptions.
func TestDecideErrors(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		status  int
		body    string
		wantErr string
	}{
		{name: "http error", status: http.StatusServiceUnavailable, body: `{"error":{"message":"secret-upstream-body"}}`, wantErr: "503"},
		{name: "missing answer", status: http.StatusOK, body: `{"answers":{}}`, wantErr: "noul"},
		{name: "empty answer", status: http.StatusOK, body: `{"answers":{"record":{}}}`, wantErr: "noul"},
		{name: "null answer", status: http.StatusOK, body: `{"answers":{"record":null}}`, wantErr: "noul"},
		{name: "null score", status: http.StatusOK, body: `{"answers":{"record":{"type":"noul","noul":null}}}`, wantErr: "noul"},
		{name: "wrong type", status: http.StatusOK, body: `{"answers":{"record":{"type":"score","noul":0}}}`, wantErr: "noul"},
		{name: "out of range", status: http.StatusOK, body: `{"answers":{"record":{"type":"noul","noul":1.5}}}`, wantErr: "noul"},
		{name: "invalid json", status: http.StatusOK, body: `not json`, wantErr: "JSON"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			}))
			defer upstream.Close()
			_, err := New(upstream.Client(), nil).Decide(t.Context(), systemOneModel(upstream.URL), map[string]string{"goal": "g"}, "question")
			if err == nil || !errors.Is(err, errors.ErrUpstream) {
				t.Fatalf("decision error = %v", err)
			}
			report := errors.Describe(err)
			message := report.Message + " " + report.Detail
			if !strings.Contains(message, tc.wantErr) || strings.Contains(message, "secret-upstream-body") {
				t.Fatalf("error message = %q", message)
			}
		})
	}
}

// TestDecideTimeout checks the decision call's fixed timeout, returning a context error rather than waiting for upstream.
// It runs serially because its synctest bubble owns the timers and goroutines.
func TestDecideTimeout(t *testing.T) {
	for _, slow := range []bool{false, true} {
		t.Run(map[bool]string{false: "response", true: "deadline"}[slow], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const timeout = 5 * time.Second
				client := &http.Client{Transport: decisionTransport(func(r *http.Request) (*http.Response, error) {
					if slow {
						select {
						case <-r.Context().Done():
							return nil, r.Context().Err()
						case <-time.After(2 * timeout):
						}
					}
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"answers":{"record":{"type":"noul","noul":0.5}}}`))}, nil
				})}
				got, err := New(client, nil).Decide(t.Context(), systemOneModel("http://decision.test"), map[string]string{"goal": "g"}, "question")
				if slow {
					if !errors.Is(err, context.DeadlineExceeded) {
						t.Fatalf("timeout error = %v", err)
					}
				} else if err != nil || got.Score != 0.5 {
					t.Fatalf("response before deadline = %+v, %v", got, err)
				}
			})
		})
	}
}

// TestDecideRejectsNonDecision disallows generative models for decision calls and sends no request when state or instructions are missing.
func TestDecideRejectsNonDecision(t *testing.T) {
	t.Parallel()
	requests := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		io.WriteString(w, `{"answers":{"record":{"type":"noul","noul":0.5}}}`)
	}))
	defer upstream.Close()
	client := New(upstream.Client(), nil)
	model := systemOneModel(upstream.URL)
	model.Info.Kind = KindLLM
	if _, err := client.Decide(t.Context(), model, map[string]string{"goal": "g"}, "question"); !errors.Is(err, errors.ErrInvalidArgument) {
		t.Fatalf("llm model accepted for decision: %v", err)
	}
	if _, err := client.Decide(t.Context(), systemOneModel(upstream.URL), nil, "question"); !errors.Is(err, errors.ErrInvalidArgument) {
		t.Fatalf("empty state accepted: %v", err)
	}
	if _, err := client.Decide(t.Context(), systemOneModel(upstream.URL), map[string]string{"goal": "g"}, " "); !errors.Is(err, errors.ErrInvalidArgument) {
		t.Fatalf("empty instructions accepted: %v", err)
	}
	if requests != 0 {
		t.Fatalf("invalid decision sent %d requests", requests)
	}
}

// TestDecisionKindRequiresSystemOne checks that systemone accepts only decision models and decision models can use only systemone.
func TestDecisionKindRequiresSystemOne(t *testing.T) {
	t.Parallel()
	preset, ok := PresetFor("custom-systemone")
	if !ok || preset.Protocol != ProtocolSystemOne || len(preset.BaseURLs) != 0 || !preset.KeyRequired || preset.ModelList != "" {
		t.Fatalf("custom-systemone preset = %+v", preset)
	}
	decision := ProviderConfig{ID: "d", Preset: preset.ID, Protocol: preset.Protocol, BaseURL: "http://127.0.0.1:3425/v1", HasKey: true, Weight: 1}
	cfg := ModelsConfig{Providers: []ProviderConfig{decision}}
	if _, err := cfg.Candidates("decide", Requirements{Kind: KindDecision}); err == nil {
		t.Fatal("model without a declaration resolved as a decision model")
	}
	declared := decision
	declared.Models = []ModelConfig{{ID: "decide", Kind: KindDecision}}
	cfg = ModelsConfig{Providers: []ProviderConfig{declared}}
	resolved, err := cfg.Candidates("decide", Requirements{Kind: KindDecision})
	if err != nil || resolved[0].Info.Kind != KindDecision || resolved[0].Info.ContextWindow != 32000 {
		t.Fatalf("decision model = %+v %v", resolved, err)
	}
	if resolved[0].Info.Streaming || resolved[0].Info.ToolCalling || resolved[0].SchemaMode != "prompt" {
		t.Fatalf("decision capabilities = %+v", resolved[0].Info)
	}
	if _, err := cfg.Candidates("decide", Requirements{Kind: KindLLM}); err == nil {
		t.Fatal("decision model resolved for generation")
	}
	completions := ProviderConfig{ID: "c", Preset: "custom-completions", Protocol: ProtocolCompletions, BaseURL: "https://example.test", Models: []ModelConfig{{ID: "chat", Kind: KindDecision, ContextWindow: 8000}}}
	if _, err := (ModelsConfig{Providers: []ProviderConfig{completions}}).Candidates("chat", Requirements{}); err == nil {
		t.Fatal("decision model accepted on completions protocol")
	}
	generation := decision
	generation.Models = []ModelConfig{{ID: "chat", Kind: KindLLM, ContextWindow: 8000}}
	if _, err := (ModelsConfig{Providers: []ProviderConfig{generation}}).Candidates("chat", Requirements{}); err == nil {
		t.Fatal("generation model accepted on systemone protocol")
	}
	if err := (ModelsConfig{Providers: []ProviderConfig{declared}}).Validate(); err != nil {
		t.Fatalf("decision config rejected: %v", err)
	}
	if err := (ModelsConfig{Default: "decide", Providers: []ProviderConfig{declared}}).Validate(); err == nil {
		t.Fatal("decision model accepted as the default execution model")
	}
}
