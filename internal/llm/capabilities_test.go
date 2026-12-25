package llm

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestValidReasoningSevenLevels(t *testing.T) {
	t.Parallel()
	for _, valid := range []string{"", "off", "minimal", "low", "medium", "high", "xhigh", "max"} {
		if !ValidReasoning(valid) {
			t.Errorf("ValidReasoning(%q) = false, want true", valid)
		}
	}
	for _, invalid := range []string{"none", "light", "extra_high", "ultra", "persistent", "extreme", "HIGH"} {
		if ValidReasoning(invalid) {
			t.Errorf("ValidReasoning(%q) = true, want false", invalid)
		}
	}
}

func TestNearestReasoningLevel(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		want      string
		supported []string
		expect    string
	}{
		{"exact_match", "xhigh", []string{"low", "medium", "high", "xhigh", "max"}, "xhigh"},
		{"exact_off", "off", []string{"off", "low", "medium", "high"}, "off"},
		{"tie_breaks_higher", "medium", []string{"low", "high"}, "high"},
		{"tie_breaks_higher_unsorted", "medium", []string{"high", "low"}, "high"},
		{"never_downgrades_to_off", "minimal", []string{"off", "low", "medium"}, "low"},
		{"only_off_returns_empty_for_non_off", "low", []string{"off"}, ""},
		{"only_off_returns_off_for_off", "off", []string{"off"}, "off"},
		{"off_on_no_off_model_fits_lowest", "off", []string{"low", "medium", "high"}, "low"},
		{"max_fits_down_to_high", "max", []string{"low", "medium", "high"}, "high"},
		{"minimal_fits_up_to_low", "minimal", []string{"low", "medium", "high"}, "low"},
		{"empty_supported_returns_empty", "high", nil, ""},
		{"invalid_want_returns_empty", "ultra", []string{"low", "high"}, ""},
		{"empty_want_returns_empty", "", []string{"low", "high"}, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := NearestReasoningLevel(tc.want, tc.supported); got != tc.expect {
				t.Fatalf("NearestReasoningLevel(%q, %v) = %q, want %q", tc.want, tc.supported, got, tc.expect)
			}
		})
	}
}

func TestDiscoverReasoningLevelsAndServiceTiers(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"data": [
				{
					"id": "magpie-flat",
					"name": "Magpie Flat",
					"reasoning": true,
					"reasoning_levels": ["ultra", "max", "extra_high", "light", "none", "persistent", "medium", "low"],
					"service_tiers": [{"id": "priority", "name": "Fast", "description": "Priority processing"}]
				},
				{
					"id": "magpie-objects",
					"name": "Magpie Objects",
					"reasoning": true,
					"supported_reasoning_levels": [{"effort": "high"}, {"effort": "minimal"}, {"effort": "ultra"}],
					"service_tiers": ["standard", "fast"]
				},
				{
					"id": "magpie-standard-only",
					"name": "Magpie Standard",
					"reasoning": false,
					"service_tiers": [{"id": "flex", "name": "Flex"}]
				}
			]
		}`))
	}))
	defer srv.Close()

	client := New(srv.Client(), nil)
	preset, _ := PresetFor("magpie")
	models, err := client.Discover(context.Background(), preset, srv.URL, "")
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	byID := map[string]UpstreamModel{}
	for _, m := range models {
		byID[m.ID] = m
	}

	flat := byID["magpie-flat"]
	wantFlat := []string{"off", "low", "medium", "xhigh", "max"}
	if flat.ReasoningLevels == nil || !slices.Equal(*flat.ReasoningLevels, wantFlat) {
		t.Fatalf("magpie-flat reasoningLevels = %v, want %v", flat.ReasoningLevels, wantFlat)
	}
	if flat.Fast == nil || !*flat.Fast {
		t.Fatalf("magpie-flat fast = %v, want true", flat.Fast)
	}

	obj := byID["magpie-objects"]
	wantObj := []string{"minimal", "high"}
	if obj.ReasoningLevels == nil || !slices.Equal(*obj.ReasoningLevels, wantObj) {
		t.Fatalf("magpie-objects reasoningLevels = %v, want %v", obj.ReasoningLevels, wantObj)
	}
	if obj.Fast == nil || !*obj.Fast {
		t.Fatalf("magpie-objects fast = %v, want true", obj.Fast)
	}

	std := byID["magpie-standard-only"]
	if std.ReasoningLevels != nil {
		t.Fatalf("magpie-standard-only reasoningLevels = %v, want nil", std.ReasoningLevels)
	}
	if std.Fast != nil {
		t.Fatalf("magpie-standard-only fast = %v, want nil", std.Fast)
	}
}

func TestCatalogAndConnectionResolution(t *testing.T) {
	t.Parallel()

	catalogChecks := []struct {
		id         string
		wantLevels []string
		wantFast   bool
	}{
		{"claude-opus-5.5", []string{"low", "medium", "high", "xhigh", "max"}, true},
		{"claude-sonnet-5.5", []string{"low", "medium", "high", "xhigh", "max"}, false},
		{"gpt-6-sol", []string{"off", "low", "medium", "high", "xhigh", "max"}, true},
		{"gpt-6.2-sol", []string{"low", "medium", "high", "xhigh", "max"}, true},
		{"gpt-4.1", nil, true},
		{"gemini-3.5-flash", []string{"minimal", "low", "medium", "high"}, false},
		{"o3", []string{"low", "medium", "high"}, true},
	}
	for _, tc := range catalogChecks {
		info := Info(tc.id)
		if info.Kind != KindLLM {
			t.Fatalf("Info(%q) missing from catalog", tc.id)
		}
		if !slices.Equal(info.ReasoningLevels, tc.wantLevels) {
			t.Errorf("catalog Info(%q).ReasoningLevels = %v, want %v", tc.id, info.ReasoningLevels, tc.wantLevels)
		}
		if info.Fast != tc.wantFast {
			t.Errorf("catalog Info(%q).Fast = %v, want %v", tc.id, info.Fast, tc.wantFast)
		}
	}

	openaiOfficial := ProviderConfig{ID: "oa", Preset: "openai", Protocol: ProtocolResponses, BaseURL: "https://api.openai.com/v1", HasKey: true, Weight: 1}
	openaiProxy := ProviderConfig{ID: "oa-proxy", Preset: "openai", Protocol: ProtocolResponses, BaseURL: "https://proxy.example.com/v1", HasKey: true, Weight: 1}
	anthropicOfficial := ProviderConfig{ID: "ant", Preset: "anthropic", Protocol: ProtocolAnthropic, BaseURL: "https://api.anthropic.com/v1", HasKey: true, Weight: 1}
	anthropicRelay := ProviderConfig{ID: "ant-relay", Preset: "custom-anthropic", Protocol: ProtocolAnthropic, BaseURL: "https://relay.example.com/v1", HasKey: true, Weight: 1}
	openrouter := ProviderConfig{ID: "or", Preset: "openrouter", Protocol: ProtocolCompletions, BaseURL: "https://openrouter.ai/api/v1", HasKey: true, Weight: 1, Compat: Compat{ThinkingFormat: "openrouter"}}
	bedrock := ProviderConfig{ID: "br", Preset: "bedrock", Protocol: ProtocolCompletions, BaseURL: "https://bedrock-runtime.us-east-1.amazonaws.com/openai/v1", HasKey: true, Weight: 1}
	magpie := ProviderConfig{ID: "mp", Preset: "magpie", Protocol: ProtocolCompletions, BaseURL: "http://127.0.0.1:3425/v1", Weight: 1}
	gemini := ProviderConfig{ID: "gem", Preset: "gemini", Protocol: ProtocolGemini, BaseURL: "https://generativelanguage.googleapis.com/v1beta", HasKey: true, Weight: 1}
	systemOne := ProviderConfig{ID: "sys", Preset: "custom-systemone", Protocol: ProtocolSystemOne, BaseURL: "https://systemone.example.com/v1", HasKey: true, Weight: 1}
	deepseek := ProviderConfig{ID: "ds", Preset: "deepseek", Protocol: ProtocolCompletions, BaseURL: "https://api.deepseek.com", HasKey: true, Weight: 1, Compat: Compat{ThinkingFormat: "thinking-type", ReplayReasoning: true, ThinkingNoForcedTool: true}}

	cfg := ModelsConfig{}
	for _, tc := range []struct {
		name     string
		provider ProviderConfig
		modelID  string
	}{
		{"openai_official", openaiOfficial, "gpt-6-sol"},
		{"openai_proxy", openaiProxy, "gpt-6-sol"},
		{"openrouter", openrouter, "gpt-6-sol"},
		{"magpie", magpie, "gpt-6-sol"},
		{"anthropic_official", anthropicOfficial, "claude-opus-5.5"},
		{"anthropic_relay", anthropicRelay, "claude-opus-5.5"},
		{"bedrock", bedrock, "claude-opus-5.5"},
	} {
		if r, err := cfg.ProviderModel(tc.provider, ModelConfig{ID: tc.modelID}); err != nil || !r.Info.Fast || slices.Contains(r.Info.Assumed, "fast") {
			t.Fatalf("%s %s fast = %v assumed=%v (err=%v), want true (not assumed)", tc.name, tc.modelID, r.Info.Fast, r.Info.Assumed, err)
		}
	}
	if r, err := cfg.ProviderModel(anthropicOfficial, ModelConfig{ID: "claude-sonnet-5.5"}); err != nil || r.Info.Fast {
		t.Fatalf("anthropic official claude-sonnet-5.5 fast = %v (err=%v), want false", r.Info.Fast, err)
	}

	yes, no := true, false
	if r, err := cfg.ProviderModel(openaiOfficial, ModelConfig{ID: "gpt-6-sol", Fast: &no}); err != nil || r.Info.Fast || slices.Contains(r.Info.Assumed, "fast") {
		t.Fatalf("openai official explicit fast=false: fast=%v assumed=%v err=%v", r.Info.Fast, r.Info.Assumed, err)
	}
	if r, err := cfg.ProviderModel(magpie, ModelConfig{ID: "gpt-6-sol", Fast: &no}); err != nil || r.Info.Fast || slices.Contains(r.Info.Assumed, "fast") {
		t.Fatalf("magpie explicit fast=false: fast=%v assumed=%v err=%v", r.Info.Fast, r.Info.Assumed, err)
	}
	if r, err := cfg.ProviderModel(magpie, ModelConfig{ID: "unknown-fast", Fast: &yes}); err != nil || !r.Info.Fast || slices.Contains(r.Info.Assumed, "fast") {
		t.Fatalf("magpie uncataloged explicit fast=true: fast=%v assumed=%v err=%v", r.Info.Fast, r.Info.Assumed, err)
	}
	if r, err := cfg.ProviderModel(anthropicRelay, ModelConfig{ID: "unknown-fast", Fast: &yes}); err != nil || !r.Info.Fast || slices.Contains(r.Info.Assumed, "fast") {
		t.Fatalf("anthropic relay uncataloged explicit fast=true: fast=%v assumed=%v err=%v", r.Info.Fast, r.Info.Assumed, err)
	}
	if r, err := cfg.ProviderModel(gemini, ModelConfig{ID: "gpt-6-sol"}); err != nil || r.Info.Fast || slices.Contains(r.Info.Assumed, "fast") {
		t.Fatalf("gemini catalog-fast model: fast=%v assumed=%v err=%v, want false and not assumed", r.Info.Fast, r.Info.Assumed, err)
	}
	if r, err := cfg.ProviderModel(gemini, ModelConfig{ID: "gemini-3.5-flash", Fast: &yes}); err != nil || r.Info.Fast || slices.Contains(r.Info.Assumed, "fast") {
		t.Fatalf("gemini explicit fast=true: fast=%v assumed=%v err=%v, want false and not assumed", r.Info.Fast, r.Info.Assumed, err)
	}
	if r, err := cfg.ProviderModel(gemini, ModelConfig{ID: "unknown-gemini"}); err != nil || r.Info.Fast || slices.Contains(r.Info.Assumed, "fast") {
		t.Fatalf("gemini uncataloged model: fast=%v assumed=%v err=%v, want false and not assumed", r.Info.Fast, r.Info.Assumed, err)
	}
	if r, err := cfg.ProviderModel(systemOne, ModelConfig{ID: "jev-custom", Kind: KindDecision, Fast: &yes}); err != nil || r.Info.Fast || slices.Contains(r.Info.Assumed, "fast") {
		t.Fatalf("systemone explicit fast=true: fast=%v assumed=%v err=%v, want false and not assumed", r.Info.Fast, r.Info.Assumed, err)
	}
	if r, err := cfg.ProviderModel(systemOne, ModelConfig{ID: "jev-custom", Kind: KindDecision}); err != nil || r.Info.Fast || slices.Contains(r.Info.Assumed, "fast") {
		t.Fatalf("systemone uncataloged model: fast=%v assumed=%v err=%v, want false and not assumed", r.Info.Fast, r.Info.Assumed, err)
	}

	if r, err := cfg.ProviderModel(deepseek, ModelConfig{ID: "deepseek-v4-flash"}); err != nil || !slices.Equal(r.Info.ReasoningLevels, []string{"off", "high"}) {
		t.Fatalf("deepseek thinking-type reasoningLevels = %v (err=%v), want [off high]", r.Info.ReasoningLevels, err)
	}

	if r, err := cfg.ProviderModel(openaiOfficial, ModelConfig{ID: "unknown-thinker", Thinking: &yes}); err != nil {
		t.Fatalf("unknown-thinker: %v", err)
	} else {
		if !slices.Equal(r.Info.ReasoningLevels, []string{"off", "low", "medium", "high"}) {
			t.Fatalf("unknown-thinker levels = %v, want [off low medium high]", r.Info.ReasoningLevels)
		}
		if !slices.Contains(r.Info.Assumed, "reasoningLevels") {
			t.Fatalf("unknown-thinker assumed = %v, want reasoningLevels included", r.Info.Assumed)
		}
		if !slices.Contains(r.Info.Assumed, "fast") {
			t.Fatalf("unknown-thinker assumed = %v, want fast included", r.Info.Assumed)
		}
	}

	if r, err := cfg.ProviderModel(openaiOfficial, ModelConfig{ID: "unknown-plain"}); err != nil {
		t.Fatalf("unknown-plain: %v", err)
	} else {
		if len(r.Info.ReasoningLevels) != 0 {
			t.Fatalf("unknown-plain levels = %v, want empty", r.Info.ReasoningLevels)
		}
		if slices.Contains(r.Info.Assumed, "reasoningLevels") {
			t.Fatalf("unknown-plain assumed = %v, must NOT contain reasoningLevels", r.Info.Assumed)
		}
	}

	customLevels := []string{"max", "low", "low", "minimal"}
	if r, err := cfg.ProviderModel(openaiOfficial, ModelConfig{ID: "unknown-thinker", Thinking: &yes, ReasoningLevels: &customLevels}); err != nil {
		t.Fatalf("explicit reasoningLevels: %v", err)
	} else {
		if !slices.Equal(r.Info.ReasoningLevels, []string{"minimal", "low", "max"}) {
			t.Fatalf("explicit reasoningLevels = %v, want [minimal low max]", r.Info.ReasoningLevels)
		}
		if slices.Contains(r.Info.Assumed, "reasoningLevels") {
			t.Fatalf("explicit reasoningLevels must not be assumed: %v", r.Info.Assumed)
		}
	}
	badLevels := []string{"low", "ultra"}
	if _, err := cfg.ProviderModel(openaiOfficial, ModelConfig{ID: "unknown-thinker", Thinking: &yes, ReasoningLevels: &badLevels}); err == nil {
		t.Fatal("expected error for invalid reasoningLevels entry 'ultra'")
	}
}

func TestApplyChatReasoningFittingAndAdaptiveExemption(t *testing.T) {
	t.Parallel()

	o3 := ResolvedModel{
		ModelID:   "openai/o3",
		Protocol:  ProtocolResponses,
		ForwardID: "o3",
		Info:      ModelInfo{Kind: KindLLM, ContextWindow: 200000, Thinking: true, ReasoningLevels: []string{"low", "medium", "high"}, ToolCalling: true},
	}
	if got := ApplyChatReasoning(o3, "max"); got.Reasoning != "high" {
		t.Fatalf("o3 max fitted = %q, want high", got.Reasoning)
	}
	if got := ApplyChatReasoning(o3, "minimal"); got.Reasoning != "low" {
		t.Fatalf("o3 minimal fitted = %q, want low", got.Reasoning)
	}

	onlyOff := o3
	onlyOff.Reasoning = "off"
	onlyOff.Info.ReasoningLevels = []string{"off"}
	if got := ApplyChatReasoning(onlyOff, "high"); got.Reasoning != "off" {
		t.Fatalf("only-off model with high request got %q, want unchanged off", got.Reasoning)
	}

	smallAdaptive := ResolvedModel{
		ModelID:    "anthropic/claude-opus-4.6",
		Protocol:   ProtocolAnthropic,
		ForwardID:  "claude-opus-4-6",
		SchemaMode: "tool",
		Info:       ModelInfo{Kind: KindLLM, ContextWindow: 200000, MaxOutputTokens: 1500, Thinking: true, ReasoningLevels: []string{"low", "medium", "high", "max"}, ToolCalling: true},
	}
	if got := ApplyChatReasoning(smallAdaptive, "max"); got.Reasoning != "max" || got.SchemaMode != "prompt" {
		t.Fatalf("ApplyChatReasoning on small Claude 4.6 adaptive = reasoning:%q schemaMode:%q, want max/prompt", got.Reasoning, got.SchemaMode)
	}
	if got := ApplyDefaultReasoning(smallAdaptive, "high"); got.Reasoning != "high" || got.SchemaMode != "prompt" {
		t.Fatalf("ApplyDefaultReasoning on small Claude 4.6 adaptive = reasoning:%q schemaMode:%q, want high/prompt", got.Reasoning, got.SchemaMode)
	}
}

func TestEmptyReasoningLevelsFallsBackAndFits(t *testing.T) {
	t.Parallel()

	yes := true
	empty := []string{}
	cfg := ModelsConfig{
		Providers: []ProviderConfig{
			{
				ID:       "oa",
				Preset:   "openai",
				Protocol: ProtocolResponses,
				BaseURL:  "https://api.openai.com/v1",
				HasKey:   true,
				Weight:   1,
				Models: []ModelConfig{
					{ID: "o3", ReasoningLevels: &empty},
					{ID: "unknown-thinker", Thinking: &yes, ReasoningLevels: &empty},
					{ID: "unknown-plain", ReasoningLevels: &empty},
				},
			},
		},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}

	cands, err := cfg.Candidates("o3", Requirements{Kind: KindLLM, Tools: true})
	if err != nil || len(cands) != 1 {
		t.Fatalf("Candidates(o3) = (%d, %v), want 1", len(cands), err)
	}
	o3 := cands[0]
	wantO3 := []string{"low", "medium", "high"}
	if !slices.Equal(o3.Info.ReasoningLevels, wantO3) {
		t.Fatalf("o3 with empty reasoningLevels resolved to %v, want %v", o3.Info.ReasoningLevels, wantO3)
	}
	if slices.Contains(o3.Info.Assumed, "reasoningLevels") {
		t.Fatalf("o3 catalog reasoningLevels must not be assumed: %v", o3.Info.Assumed)
	}

	for _, tc := range []struct {
		name  string
		apply func(ResolvedModel, string) ResolvedModel
	}{
		{"ApplyChatReasoning", ApplyChatReasoning},
		{"ApplyDefaultReasoning", ApplyDefaultReasoning},
	} {
		fitted := tc.apply(o3, "max")
		if fitted.Reasoning != "high" {
			t.Fatalf("%s(o3, max).Reasoning = %q, want high", tc.name, fitted.Reasoning)
		}
		body, err := RequestBody(Request{Model: fitted, Messages: []Message{UserMessage("hi", nil)}})
		if err != nil {
			t.Fatalf("%s RequestBody: %v", tc.name, err)
		}
		var parsed map[string]any
		if err := json.Unmarshal(body, &parsed); err != nil {
			t.Fatalf("%s unmarshal: %v", tc.name, err)
		}
		rMap, _ := parsed["reasoning"].(map[string]any)
		if rMap["effort"] != "high" {
			t.Fatalf("%s request reasoning.effort = %v, want high", tc.name, rMap["effort"])
		}
	}

	unknownThinker, err := cfg.ResolveProviderModel("oa", "unknown-thinker", true)
	if err != nil {
		t.Fatalf("ResolveProviderModel(unknown-thinker): %v", err)
	}
	wantFallback := []string{"off", "low", "medium", "high"}
	if !slices.Equal(unknownThinker.Info.ReasoningLevels, wantFallback) {
		t.Fatalf("unknown-thinker with empty reasoningLevels = %v, want %v", unknownThinker.Info.ReasoningLevels, wantFallback)
	}
	if !slices.Contains(unknownThinker.Info.Assumed, "reasoningLevels") {
		t.Fatalf("unknown-thinker with empty reasoningLevels assumed = %v, want reasoningLevels included", unknownThinker.Info.Assumed)
	}
	if got := ApplyChatReasoning(unknownThinker, "max"); got.Reasoning != "high" {
		t.Fatalf("unknown-thinker fitted max = %q, want high", got.Reasoning)
	}

	unknownPlain, err := cfg.ResolveProviderModel("oa", "unknown-plain", true)
	if err != nil {
		t.Fatalf("ResolveProviderModel(unknown-plain): %v", err)
	}
	if len(unknownPlain.Info.ReasoningLevels) != 0 || slices.Contains(unknownPlain.Info.Assumed, "reasoningLevels") {
		t.Fatalf("unknown-plain with empty reasoningLevels = levels:%v assumed:%v, want empty and not assumed", unknownPlain.Info.ReasoningLevels, unknownPlain.Info.Assumed)
	}
}

func TestApplyChatFastAndWireProtocols(t *testing.T) {
	t.Parallel()

	fastModel := ResolvedModel{
		ModelID:   "openai/gpt-6-sol",
		Protocol:  ProtocolResponses,
		ForwardID: "gpt-6-sol",
		Info:      ModelInfo{Kind: KindLLM, ContextWindow: 128000, Thinking: true, Fast: true, ReasoningLevels: []string{"off", "low", "medium", "high", "xhigh", "max"}, ToolCalling: true},
	}
	if got := ApplyChatFast(fastModel, true); !got.Fast {
		t.Fatal("ApplyChatFast(fastModel, true) did not set Fast=true")
	}
	if got := ApplyChatFast(fastModel, false); got.Fast {
		t.Fatal("ApplyChatFast(fastModel, false) must set Fast=false")
	}
	nonFast := fastModel
	nonFast.Info.Fast = false
	if got := ApplyChatFast(nonFast, true); got.Fast {
		t.Fatal("ApplyChatFast on non-fast model must remain Fast=false")
	}
	withTier := fastModel
	withTier.Parameters = []ModelParameter{{Name: "service_tier", Value: jsontext.Value(`"flex"`)}}
	if got := ApplyChatFast(withTier, true); got.Fast {
		t.Fatal("ApplyChatFast with explicit service_tier must remain Fast=false")
	}

	for _, tc := range []struct {
		level      string
		wantEffort string
	}{
		{"off", "none"},
		{"minimal", "minimal"},
		{"low", "low"},
		{"medium", "medium"},
		{"high", "high"},
		{"xhigh", "xhigh"},
		{"max", "max"},
	} {
		m := fastModel
		m.Reasoning = tc.level
		m.Fast = true
		body, err := RequestBody(Request{Model: m, Messages: []Message{UserMessage("hi", nil)}})
		if err != nil {
			t.Fatalf("Responses RequestBody(%s): %v", tc.level, err)
		}
		var parsed map[string]any
		if err := json.Unmarshal(body, &parsed); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		rMap, _ := parsed["reasoning"].(map[string]any)
		if rMap["effort"] != tc.wantEffort {
			t.Fatalf("Responses %s effort = %v, want %q", tc.level, rMap["effort"], tc.wantEffort)
		}
		if parsed["service_tier"] != "priority" {
			t.Fatalf("Responses fast service_tier = %v, want priority", parsed["service_tier"])
		}
	}

	comp := ResolvedModel{
		ModelID:   "openai/gpt-6-sol",
		Protocol:  ProtocolCompletions,
		ForwardID: "gpt-6-sol",
		Reasoning: "xhigh",
		Fast:      true,
		Info:      ModelInfo{Kind: KindLLM, ContextWindow: 128000, MaxOutputTokens: 128000, Thinking: true, Fast: true, ToolCalling: true},
	}
	body, err := RequestBody(Request{Model: comp, Messages: []Message{UserMessage("hi", nil)}})
	if err != nil {
		t.Fatalf("Completions RequestBody: %v", err)
	}
	var parsed map[string]any
	_ = json.Unmarshal(body, &parsed)
	if parsed["reasoning_effort"] != "xhigh" || parsed["service_tier"] != "priority" {
		t.Fatalf("Completions default xhigh+fast = %s", string(body))
	}

	for _, tc := range []struct {
		level      string
		maxOut     int64
		wantBudget float64
	}{
		{"minimal", 64000, 1024},
		{"xhigh", 64000, 32768},
		{"max", 128000, 64000},
		{"max", 32000, 32768},
	} {
		qwen := comp
		qwen.Fast = false
		qwen.Compat = Compat{ThinkingFormat: "enable-thinking"}
		qwen.Reasoning = tc.level
		qwen.Info.MaxOutputTokens = tc.maxOut
		b, err := RequestBody(Request{Model: qwen, Messages: []Message{UserMessage("hi", nil)}})
		if err != nil {
			t.Fatalf("Qwen %s: %v", tc.level, err)
		}
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		if m["thinking_budget"] != tc.wantBudget {
			t.Fatalf("Qwen %s (maxOut=%d) thinking_budget = %v, want %v", tc.level, tc.maxOut, m["thinking_budget"], tc.wantBudget)
		}
	}

	for _, tc := range []struct {
		name         string
		extraHeaders []Header
		wantBeta     string
	}{
		{"standalone", nil, "fast-mode-2026-02-01"},
		{"merged", []Header{{Name: "anthropic-beta", Value: "interleaved-thinking-2025-05-14"}}, "interleaved-thinking-2025-05-14,fast-mode-2026-02-01"},
		{"deduped", []Header{{Name: "anthropic-beta", Value: "fast-mode-2026-02-01,interleaved-thinking-2025-05-14"}}, "fast-mode-2026-02-01,interleaved-thinking-2025-05-14"},
	} {
		t.Run("anthropic_fast_"+tc.name, func(t *testing.T) {
			var gotBeta string
			var gotBody map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotBeta = strings.Join(r.Header.Values("anthropic-beta"), ",")
				_ = json.UnmarshalRead(r.Body, &gotBody)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"id":"msg_1","model":"claude-opus-5-5","stop_reason":"end_turn","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":1,"output_tokens":1}}`))
			}))
			defer srv.Close()

			antModel := ResolvedModel{
				ModelID:   "anthropic/claude-opus-5.5",
				Protocol:  ProtocolAnthropic,
				BaseURL:   srv.URL,
				Headers:   tc.extraHeaders,
				ForwardID: "claude-opus-5-5",
				Reasoning: "xhigh",
				Fast:      true,
				Info:      ModelInfo{Kind: KindLLM, ContextWindow: 1000000, MaxOutputTokens: 128000, Thinking: true, Fast: true, Streaming: false, ToolCalling: true},
			}
			client := New(srv.Client(), func(context.Context, ResolvedModel) (string, error) { return "test-key", nil })
			if _, err := client.Generate(context.Background(), Request{Model: antModel, Messages: []Message{UserMessage("hi", nil)}}, nil); err != nil {
				t.Fatalf("Generate: %v", err)
			}
			if gotBody["speed"] != "fast" {
				t.Fatalf("Anthropic body speed = %v, want fast", gotBody["speed"])
			}
			if gotBeta != tc.wantBeta {
				t.Fatalf("Anthropic anthropic-beta header = %q, want %q", gotBeta, tc.wantBeta)
			}
			oc, _ := gotBody["output_config"].(map[string]any)
			if oc["effort"] != "xhigh" {
				t.Fatalf("Anthropic output_config.effort = %v, want xhigh", oc["effort"])
			}
		})
	}
}
