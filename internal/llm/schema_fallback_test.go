package llm

import (
	"encoding/json/jsontext"
	"testing"

	"github.com/vibeidle/morning/pkg/errors"
)

func TestSchemaModeAutoFallbackWithReasoning(t *testing.T) {
	t.Parallel()

	t.Run("anthropic model reasoning falls back to prompt when schemaMode omitted", func(t *testing.T) {
		cfg := ModelsConfig{
			Default: "claude-sonnet-4.5",
			Providers: []ProviderConfig{{
				ID:       "ant",
				Preset:   "anthropic",
				Protocol: ProtocolAnthropic,
				BaseURL:  "https://api.anthropic.com/v1",
				HasKey:   true,
				Weight:   1,
				Models: []ModelConfig{{
					ID:        "claude-sonnet-4.5",
					Reasoning: "medium",
				}},
			}},
		}
		if err := cfg.Validate(); err != nil {
			t.Fatalf("Validate() failed for Anthropic reasoning without explicit schemaMode: %v", err)
		}
		resolved, err := cfg.ProviderModel(cfg.Providers[0], cfg.Providers[0].Models[0])
		if err != nil {
			t.Fatalf("ProviderModel() failed: %v", err)
		}
		if resolved.SchemaMode != "prompt" {
			t.Fatalf("SchemaMode = %q, want prompt", resolved.SchemaMode)
		}
		selected, err := cfg.Resolve("claude-sonnet-4.5")
		if err != nil {
			t.Fatalf("Resolve() failed: %v", err)
		}
		if selected.SchemaMode != "prompt" {
			t.Fatalf("Resolve().SchemaMode = %q, want prompt", selected.SchemaMode)
		}
	})

	t.Run("anthropic provider defaultReasoning falls back to prompt when schemaMode omitted", func(t *testing.T) {
		p := ProviderConfig{
			ID:       "ant",
			Preset:   "anthropic",
			Protocol: ProtocolAnthropic,
			BaseURL:  "https://api.anthropic.com/v1",
			HasKey:   true,
			Weight:   1,
			Compat:   Compat{DefaultReasoning: "medium"},
			Models:   []ModelConfig{{ID: "claude-sonnet-4.5"}},
		}
		resolved, err := (ModelsConfig{Providers: []ProviderConfig{p}}).ProviderModel(p, p.Models[0])
		if err != nil {
			t.Fatalf("ProviderModel() failed: %v", err)
		}
		if resolved.SchemaMode != "prompt" {
			t.Fatalf("SchemaMode = %q, want prompt", resolved.SchemaMode)
		}
	})

	t.Run("anthropic explicit thinking parameter falls back to prompt when schemaMode omitted", func(t *testing.T) {
		p := ProviderConfig{
			ID:       "ant",
			Preset:   "anthropic",
			Protocol: ProtocolAnthropic,
			BaseURL:  "https://api.anthropic.com/v1",
			HasKey:   true,
			Weight:   1,
		}
		m := ModelConfig{
			ID:         "claude-sonnet-4.5",
			Parameters: []ModelParameter{{Name: "thinking", Value: jsontext.Value(`{"type":"enabled","budget_tokens":2048}`)}},
		}
		resolved, err := (ModelsConfig{}).ProviderModel(p, m)
		if err != nil {
			t.Fatalf("ProviderModel() failed: %v", err)
		}
		if resolved.SchemaMode != "prompt" {
			t.Fatalf("SchemaMode = %q, want prompt", resolved.SchemaMode)
		}
	})

	t.Run("ThinkingNoForcedTool model without native schema falls back to prompt when reasoning active", func(t *testing.T) {
		deepseek, ok := PresetFor("deepseek")
		if !ok {
			t.Fatal("deepseek preset missing")
		}
		p := ProviderConfig{
			ID:       "ds",
			Preset:   deepseek.ID,
			Protocol: deepseek.Protocol,
			Compat:   deepseek.Compat,
			BaseURL:  deepseek.BaseURLs[0],
			HasKey:   true,
			Weight:   1,
			Models: []ModelConfig{{
				ID:        "deepseek-r1",
				Reasoning: "medium",
			}},
		}
		cfg := ModelsConfig{Default: "deepseek-r1", Providers: []ProviderConfig{p}}
		if err := cfg.Validate(); err != nil {
			t.Fatalf("Validate() failed for DeepSeek ThinkingNoForcedTool reasoning: %v", err)
		}
		resolved, err := cfg.ProviderModel(p, p.Models[0])
		if err != nil {
			t.Fatalf("ProviderModel() failed: %v", err)
		}
		if resolved.Info.StructuredOutput {
			t.Fatalf("test assumption violated: deepseek-r1 should have StructuredOutput=false")
		}
		if resolved.SchemaMode != "prompt" {
			t.Fatalf("SchemaMode = %q, want prompt", resolved.SchemaMode)
		}
	})

	t.Run("explicit schemaMode=tool with reasoning still returns ErrInvalidArgument", func(t *testing.T) {
		ant := ProviderConfig{
			ID:       "ant",
			Preset:   "anthropic",
			Protocol: ProtocolAnthropic,
			BaseURL:  "https://api.anthropic.com/v1",
			HasKey:   true,
			Weight:   1,
		}
		_, err := (ModelsConfig{}).ProviderModel(ant, ModelConfig{
			ID:         "claude-sonnet-4.5",
			Reasoning:  "medium",
			SchemaMode: "tool",
		})
		if !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("explicit Anthropic schemaMode=tool with reasoning: err = %v, want ErrInvalidArgument", err)
		}

		antCompatTool := ant
		antCompatTool.Compat.SchemaMode = "tool"
		_, err = (ModelsConfig{}).ProviderModel(antCompatTool, ModelConfig{
			ID:        "claude-sonnet-4.5",
			Reasoning: "medium",
		})
		if !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("explicit Anthropic compat.schemaMode=tool with reasoning: err = %v, want ErrInvalidArgument", err)
		}

		deepseek, _ := PresetFor("deepseek")
		ds := ProviderConfig{
			ID:       "ds",
			Preset:   deepseek.ID,
			Protocol: deepseek.Protocol,
			Compat:   deepseek.Compat,
			BaseURL:  deepseek.BaseURLs[0],
			HasKey:   true,
			Weight:   1,
		}
		_, err = (ModelsConfig{}).ProviderModel(ds, ModelConfig{
			ID:         "deepseek-r1",
			Reasoning:  "medium",
			SchemaMode: "tool",
		})
		if !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("explicit DeepSeek schemaMode=tool with reasoning: err = %v, want ErrInvalidArgument", err)
		}
	})
}
