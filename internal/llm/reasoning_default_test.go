package llm

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"testing"
)

func TestApplyDefaultReasoningDegradesSafely(t *testing.T) {
	t.Parallel()

	thinkingOpenAI := ResolvedModel{
		ModelID:   "openai/o3",
		Protocol:  ProtocolResponses,
		ForwardID: "o3",
		Info:      ModelInfo{Kind: KindLLM, ContextWindow: 128000, Thinking: true, ToolCalling: true},
	}
	if got := ApplyDefaultReasoning(thinkingOpenAI, "medium"); got.Reasoning != "medium" {
		t.Fatalf("thinking model with empty reasoning got %q, want medium", got.Reasoning)
	}

	nonThinking := ResolvedModel{
		ModelID:   "openai/gpt-4o",
		Protocol:  ProtocolResponses,
		ForwardID: "gpt-4o",
		Info:      ModelInfo{Kind: KindLLM, ContextWindow: 128000, Thinking: false, ToolCalling: true},
	}
	if got := ApplyDefaultReasoning(nonThinking, "medium"); got.Reasoning != "" {
		t.Fatalf("non-thinking model must stay empty reasoning, got %q", got.Reasoning)
	}
	if _, err := RequestBody(Request{Model: ApplyDefaultReasoning(nonThinking, "medium"), Messages: []Message{UserMessage("hi", nil)}}); err != nil {
		t.Fatalf("RequestBody on degraded non-thinking model failed: %v", err)
	}

	explicitOff := thinkingOpenAI
	explicitOff.Reasoning = "off"
	if got := ApplyDefaultReasoning(explicitOff, "medium"); got.Reasoning != "off" {
		t.Fatalf("explicit reasoning=off must not be overridden, got %q", got.Reasoning)
	}

	withParam := thinkingOpenAI
	withParam.Parameters = []ModelParameter{{Name: "reasoning", Value: jsontext.Value(`{"effort":"low"}`)}}
	if got := ApplyDefaultReasoning(withParam, "medium"); got.Reasoning != "" {
		t.Fatalf("explicit provider reasoning param must not be overridden, got %q", got.Reasoning)
	}

	smallAnthropic := ResolvedModel{
		ModelID:   "anthropic/claude-small",
		Protocol:  ProtocolAnthropic,
		ForwardID: "claude-small",
		Info:      ModelInfo{Kind: KindLLM, ContextWindow: 128000, MaxOutputTokens: 1500, Thinking: true, ToolCalling: true},
	}
	degradedAnthropic := ApplyDefaultReasoning(smallAnthropic, "medium")
	if degradedAnthropic.Reasoning != "" {
		t.Fatalf("Anthropic model with maxOutputTokens < 2048 must degrade cleanly, got %q", degradedAnthropic.Reasoning)
	}
	if _, err := RequestBody(Request{Model: degradedAnthropic, Messages: []Message{UserMessage("hi", nil)}}); err != nil {
		t.Fatalf("RequestBody on degraded small Anthropic model failed: %v", err)
	}
}

func TestResolveCatalogFallbackAndDefaultReasoning(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		upstream string
		wantID   string
		thinking bool
	}{
		{upstream: "pie/auto/gpt-6.2-sol", wantID: "gpt-6.2-sol", thinking: true},
		{upstream: "pie/auto/gpt-6.2-sol-pro", wantID: "gpt-6.2-sol-pro", thinking: true},
		{upstream: "vendor/tier/openai/gpt-4o", wantID: "gpt-4o", thinking: false},
	} {
		info, ok := CatalogMatch(tc.upstream)
		if !ok || info.ID != tc.wantID || info.Thinking != tc.thinking {
			t.Fatalf("CatalogMatch(%q) = (%+v, %v), want id=%q thinking=%v", tc.upstream, info, ok, tc.wantID, tc.thinking)
		}
	}

	thinkingFalse := false
	cfg := ModelsConfig{
		Providers: []ProviderConfig{{
			ID:       "custom-responses",
			Preset:   "custom-responses",
			Protocol: ProtocolResponses,
			BaseURL:  "https://gateway.example.com/v1",
			HasKey:   true,
			Weight:   1,
			Models: []ModelConfig{
				{ID: "auto-gpt-6.2-sol", ForwardID: "pie/auto/gpt-6.2-sol"},
				{ID: "auto-gpt-6.2-sol-off", ForwardID: "pie/auto/gpt-6.2-sol", Thinking: &thinkingFalse},
				{ID: "alias-gpt-4o", ForwardID: "pie/auto/gpt-4o"},
				{ID: "unknown-alias", ForwardID: "pie/auto/unlisted-model-x"},
			},
		}},
	}

	resolved, err := cfg.Resolve("custom-responses/auto-gpt-6.2-sol")
	if err != nil {
		t.Fatalf("Resolve(auto-gpt-6.2-sol): %v", err)
	}
	if !resolved.Info.Thinking {
		t.Fatalf("expected Thinking=true via CatalogMatch fallback, got %+v", resolved.Info)
	}
	withReasoning := ApplyDefaultReasoning(resolved, "medium")
	if withReasoning.Reasoning != "medium" {
		t.Fatalf("ApplyDefaultReasoning = %q, want medium", withReasoning.Reasoning)
	}
	body, err := RequestBody(Request{Model: withReasoning, Messages: []Message{UserMessage("hi", nil)}})
	if err != nil {
		t.Fatalf("RequestBody: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(body, &parsed); err != nil {
		t.Fatalf("unmarshal body: %v", err)
	}
	reasoningMap, ok := parsed["reasoning"].(map[string]any)
	if !ok || reasoningMap["effort"] != "medium" {
		t.Fatalf("expected reasoning.effort=medium in request body, got %s", string(body))
	}

	resolvedOff, err := cfg.Resolve("custom-responses/auto-gpt-6.2-sol-off")
	if err != nil {
		t.Fatalf("Resolve(auto-gpt-6.2-sol-off): %v", err)
	}
	if got := ApplyDefaultReasoning(resolvedOff, "medium"); got.Reasoning != "" {
		t.Fatalf("explicit thinking=false must block default reasoning, got %q", got.Reasoning)
	}

	resolved4o, err := cfg.Resolve("custom-responses/alias-gpt-4o")
	if err != nil {
		t.Fatalf("Resolve(alias-gpt-4o): %v", err)
	}
	if resolved4o.Info.Thinking {
		t.Fatalf("gpt-4o must stay Thinking=false")
	}
	if got := ApplyDefaultReasoning(resolved4o, "medium"); got.Reasoning != "" {
		t.Fatalf("non-thinking gpt-4o must stay empty reasoning, got %q", got.Reasoning)
	}

	resolvedUnknown, err := cfg.Resolve("custom-responses/unknown-alias")
	if err != nil {
		t.Fatalf("Resolve(unknown-alias): %v", err)
	}
	if resolvedUnknown.Info.Thinking {
		t.Fatalf("unknown model must stay Thinking=false")
	}
	if got := ApplyDefaultReasoning(resolvedUnknown, "medium"); got.Reasoning != "" {
		t.Fatalf("unknown model must stay empty reasoning, got %q", got.Reasoning)
	}
}

func TestApplyChatReasoning(t *testing.T) {
	t.Parallel()

	thinkingModel := ResolvedModel{
		ModelID:    "openai/o3",
		Protocol:   ProtocolResponses,
		ForwardID:  "o3",
		SchemaMode: "native",
		Info:       ModelInfo{Kind: KindLLM, ContextWindow: 128000, MaxOutputTokens: 16384, Thinking: true, ToolCalling: true},
	}

	presetMed := thinkingModel
	presetMed.Reasoning = "medium"
	if got := ApplyChatReasoning(presetMed, ""); got.Reasoning != "medium" {
		t.Fatalf("empty level must preserve preset reasoning, got %q, want medium", got.Reasoning)
	}

	if got := ApplyChatReasoning(presetMed, "ultra"); got.Reasoning != "medium" {
		t.Fatalf("invalid level must preserve preset reasoning, got %q, want medium", got.Reasoning)
	}

	presetHigh := thinkingModel
	presetHigh.Reasoning = "high"
	if got := ApplyChatReasoning(presetHigh, "off"); got.Reasoning != "off" {
		t.Fatalf("explicit off must override preset high, got %q, want off", got.Reasoning)
	}

	volcOff := ResolvedModel{
		ModelID:    "volc/doubao-seed",
		Protocol:   ProtocolCompletions,
		ForwardID:  "doubao-seed",
		Compat:     Compat{ThinkingFormat: "thinking-type", DefaultReasoning: "off", ThinkingNoForcedTool: true},
		SchemaMode: "tool",
		Reasoning:  "off",
		Info:       ModelInfo{Kind: KindLLM, ContextWindow: 128000, MaxOutputTokens: 16384, Thinking: true, ToolCalling: true},
	}
	gotVolc := ApplyChatReasoning(volcOff, "high")
	if gotVolc.Reasoning != "high" {
		t.Fatalf("explicit high must override preset off, got %q, want high", gotVolc.Reasoning)
	}
	if gotVolc.SchemaMode != "prompt" {
		t.Fatalf("ThinkingNoForcedTool + tool schemaMode with high reasoning got %q, want prompt", gotVolc.SchemaMode)
	}

	nonThinking := ResolvedModel{
		ModelID:    "openai/gpt-4o",
		Protocol:   ProtocolResponses,
		ForwardID:  "gpt-4o",
		SchemaMode: "native",
		Info:       ModelInfo{Kind: KindLLM, ContextWindow: 128000, Thinking: false, ToolCalling: true},
	}
	if got := ApplyChatReasoning(nonThinking, "high"); got.Reasoning != "" {
		t.Fatalf("non-thinking model must ignore explicit reasoning, got %q", got.Reasoning)
	}
	if _, err := RequestBody(Request{Model: ApplyChatReasoning(nonThinking, "high"), Messages: []Message{UserMessage("hi", nil)}}); err != nil {
		t.Fatalf("RequestBody on non-thinking model failed: %v", err)
	}

	smallAnthropic := ResolvedModel{
		ModelID:    "anthropic/claude-small",
		Protocol:   ProtocolAnthropic,
		ForwardID:  "claude-small",
		SchemaMode: "tool",
		Info:       ModelInfo{Kind: KindLLM, ContextWindow: 128000, MaxOutputTokens: 1500, Thinking: true, ToolCalling: true},
	}
	degradedAnthropic := ApplyChatReasoning(smallAnthropic, "high")
	if degradedAnthropic.Reasoning != "" || degradedAnthropic.SchemaMode != "tool" {
		t.Fatalf("small Anthropic model non-off must degrade safely, got reasoning=%q schemaMode=%q", degradedAnthropic.Reasoning, degradedAnthropic.SchemaMode)
	}
	smallAnthropicPreset := smallAnthropic
	smallAnthropicPreset.Reasoning = "low"
	if got := ApplyChatReasoning(smallAnthropicPreset, "off"); got.Reasoning != "off" || got.SchemaMode != "tool" {
		t.Fatalf("small Anthropic model explicit off must apply, got reasoning=%q schemaMode=%q", got.Reasoning, got.SchemaMode)
	}

	largeAnthropic := smallAnthropic
	largeAnthropic.Info.MaxOutputTokens = 8192
	if got := ApplyChatReasoning(largeAnthropic, "medium"); got.Reasoning != "medium" || got.SchemaMode != "prompt" {
		t.Fatalf("Anthropic tool schema with medium reasoning got reasoning=%q schemaMode=%q, want medium/prompt", got.Reasoning, got.SchemaMode)
	}
	if got := ApplyChatReasoning(largeAnthropic, "off"); got.Reasoning != "off" || got.SchemaMode != "tool" {
		t.Fatalf("Anthropic tool schema with off reasoning got reasoning=%q schemaMode=%q, want off/tool", got.Reasoning, got.SchemaMode)
	}

	for _, paramName := range []string{"reasoning", "thinking", "reasoning_effort", "enable_thinking", "thinkingConfig"} {
		withParam := thinkingModel
		withParam.Parameters = []ModelParameter{{Name: paramName, Value: jsontext.Value(`{"enabled":true}`)}}
		if got := ApplyChatReasoning(withParam, "high"); got.Reasoning != "" {
			t.Fatalf("explicit provider param %q must not be overridden, got %q", paramName, got.Reasoning)
		}
	}
}

func TestApplyExecutionPreferences(t *testing.T) {
	t.Parallel()

	baseModel := ResolvedModel{
		ModelID:    "openai/gpt-6-sol",
		Protocol:   ProtocolResponses,
		ForwardID:  "gpt-6-sol",
		SchemaMode: "native",
		Reasoning:  "low",
		Info: ModelInfo{
			Kind:            KindLLM,
			ContextWindow:   200000,
			MaxOutputTokens: 16384,
			Thinking:        true,
			Fast:            true,
			ReasoningLevels: []string{"off", "low", "medium", "high", "xhigh"},
			ToolCalling:     true,
		},
	}

	gotDefaultOnly := ApplyExecutionPreferences(baseModel, ExecutionPreferences{
		Reasoning:         "high",
		OverrideReasoning: false,
		Fast:              true,
	})
	if gotDefaultOnly.Reasoning != "low" || !gotDefaultOnly.Fast {
		t.Fatalf("default-only with existing preset = (reasoning:%q fast:%v), want (low, true)", gotDefaultOnly.Reasoning, gotDefaultOnly.Fast)
	}

	noPreset := baseModel
	noPreset.Reasoning = ""
	gotFallback := ApplyExecutionPreferences(noPreset, ExecutionPreferences{
		Reasoning:         "max",
		OverrideReasoning: false,
		Fast:              true,
	})
	if gotFallback.Reasoning != "xhigh" || !gotFallback.Fast {
		t.Fatalf("default-only without preset = (reasoning:%q fast:%v), want (xhigh, true)", gotFallback.Reasoning, gotFallback.Fast)
	}

	gotOverride := ApplyExecutionPreferences(baseModel, ExecutionPreferences{
		Reasoning:         "max",
		OverrideReasoning: true,
		Fast:              false,
	})
	if gotOverride.Reasoning != "xhigh" || gotOverride.Fast {
		t.Fatalf("override with fitted level and fast=false = (reasoning:%q fast:%v), want (xhigh, false)", gotOverride.Reasoning, gotOverride.Fast)
	}

	nonThinking := baseModel
	nonThinking.Reasoning = ""
	nonThinking.Info.Thinking = false
	nonThinking.Info.Fast = false
	gotNonThinking := ApplyExecutionPreferences(nonThinking, ExecutionPreferences{
		Reasoning:         "high",
		OverrideReasoning: true,
		Fast:              true,
	})
	if gotNonThinking.Reasoning != "" || gotNonThinking.Fast {
		t.Fatalf("non-thinking non-fast = (reasoning:%q fast:%v), want ('', false)", gotNonThinking.Reasoning, gotNonThinking.Fast)
	}

	withExplicitParams := baseModel
	withExplicitParams.Reasoning = ""
	withExplicitParams.Parameters = []ModelParameter{
		{Name: "reasoning", Value: jsontext.Value(`{"effort":"low"}`)},
		{Name: "service_tier", Value: jsontext.Value(`"flex"`)},
	}
	gotExplicit := ApplyExecutionPreferences(withExplicitParams, ExecutionPreferences{
		Reasoning:         "high",
		OverrideReasoning: true,
		Fast:              true,
	})
	if gotExplicit.Reasoning != "" || gotExplicit.Fast {
		t.Fatalf("explicit provider params = (reasoning:%q fast:%v), want ('', false)", gotExplicit.Reasoning, gotExplicit.Fast)
	}

	smallAnthropic := ResolvedModel{
		ModelID:    "anthropic/claude-small",
		Protocol:   ProtocolAnthropic,
		ForwardID:  "claude-3-7-sonnet",
		SchemaMode: "tool",
		Info:       ModelInfo{Kind: KindLLM, ContextWindow: 128000, MaxOutputTokens: 1500, Thinking: true, ToolCalling: true},
	}
	if got := ApplyExecutionPreferences(smallAnthropic, ExecutionPreferences{Reasoning: "high", OverrideReasoning: true}); got.Reasoning != "" || got.SchemaMode != "tool" {
		t.Fatalf("small legacy anthropic = (reasoning:%q schema:%q), want ('', tool)", got.Reasoning, got.SchemaMode)
	}

	adaptiveAnthropic := smallAnthropic
	adaptiveAnthropic.ForwardID = "claude-opus-4-6"
	if got := ApplyExecutionPreferences(adaptiveAnthropic, ExecutionPreferences{Reasoning: "high", OverrideReasoning: true}); got.Reasoning != "high" || got.SchemaMode != "prompt" {
		t.Fatalf("small adaptive anthropic = (reasoning:%q schema:%q), want (high, prompt)", got.Reasoning, got.SchemaMode)
	}
}
