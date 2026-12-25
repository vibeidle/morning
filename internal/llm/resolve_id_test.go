package llm

import (
	"testing"

	"github.com/vibeidle/morning/pkg/errors"
)

func TestValidProviderIDAndValidModelID(t *testing.T) {
	t.Parallel()

	validProviders := []string{
		"openai",
		"my-provider",
		"p1",
		"p_1",
		"a",
		"provider.v1",
		"OpenAI_2-test.ok",
	}
	for _, id := range validProviders {
		if !ValidProviderID(id) {
			t.Errorf("ValidProviderID(%q) = false, want true", id)
		}
	}

	invalidProviders := []string{
		"",
		".hidden",
		"-dash",
		".",
		"..",
		"a..b",
		"a/b",
		"qwen3:32b",
		"claude@2025",
		"bad id",
		"a\tb",
		"a\nb",
		"a\x00b",
		"a*b",
		`a\b`,
		"a?b",
		"a#b",
		"a%b",
		"模型",
	}
	for _, id := range invalidProviders {
		if ValidProviderID(id) {
			t.Errorf("ValidProviderID(%q) = true, want false", id)
		}
	}

	validModels := []string{
		"gpt-5.2",
		"pie/auto/gpt-6.3-astra",
		"anthropic/claude-opus-4.5",
		"openai/gpt-5.2",
		"qwen3:32b",
		"meta-llama/llama-3.3-70b-instruct:free",
		"claude-opus-4@20250514",
		"a/b_c.d-e:1@2",
		"relay/pie/auto/gpt-6.3-astra",
		"v1..2",
	}
	for _, id := range validModels {
		if !ValidModelID(id) {
			t.Errorf("ValidModelID(%q) = false, want true", id)
		}
	}

	invalidModels := []string{
		"",
		" ",
		"a b",
		"a\tb",
		"a\nb",
		"a\rb",
		"a\x00b",
		"a\x1fb",
		"a\x7fb",
		"/leading",
		"trailing/",
		"/",
		"a//b",
		".",
		"..",
		"./a",
		"a/.",
		"a/../b",
		"../a",
		"a/..",
		"a*b",
		`a\b`,
		`a"b`,
		"a'b",
		"a?b",
		"a#b",
		"a%b",
		"模型/v1",
		"gpt-5.2 ",
	}
	for _, id := range invalidModels {
		if ValidModelID(id) {
			t.Errorf("ValidModelID(%q) = true, want false", id)
		}
	}

	for _, p := range validProviders {
		for _, m := range validModels {
			ref := p + "/" + m
			if !ValidModelID(ref) {
				t.Errorf("ValidModelID(%q) = false for valid provider %q + model %q", ref, p, m)
			}
		}
	}
}

func TestModelsConfigValidateAndCandidatesSlashIDs(t *testing.T) {
	t.Parallel()

	t.Run("validate accepts slash colon at model IDs and rejects invalid provider IDs", func(t *testing.T) {
		cfg := ModelsConfig{
			Default: "pie/auto/gpt-6.3-astra",
			Providers: []ProviderConfig{
				testProvider("relay", "custom-completions", "https://relay.example.test/v1",
					ModelConfig{ID: "pie/auto/gpt-6.3-astra", Kind: KindLLM, ContextWindow: 128000},
					ModelConfig{ID: "anthropic/claude-opus-4.5"},
					ModelConfig{ID: "qwen3:32b", Kind: KindLLM, ContextWindow: 32768},
					ModelConfig{ID: "claude-opus-4@20250514", Kind: KindLLM, ContextWindow: 200000},
				),
			},
		}
		if err := cfg.Validate(); err != nil {
			t.Fatalf("Validate() failed for valid slash/colon/at models: %v", err)
		}

		for _, badProvider := range []string{"bad/id", "-bad", ".bad", "bad..id", "bad:id", "bad@id"} {
			badCfg := ModelsConfig{
				Providers: []ProviderConfig{
					testProvider(badProvider, "custom-completions", "https://relay.example.test/v1",
						ModelConfig{ID: "gpt-5.2"},
					),
				},
			}
			if err := badCfg.Validate(); !errors.Is(err, errors.ErrInvalidArgument) {
				t.Errorf("Validate() with provider %q = %v, want ErrInvalidArgument", badProvider, err)
			}
		}
	})

	t.Run("candidates routes bare slash IDs and explicit provider/slash-model IDs", func(t *testing.T) {
		zeroWeight := testProvider("relay", "custom-completions", "https://relay.example.test/v1",
			ModelConfig{ID: "pie/auto/gpt-6.3-astra", Kind: KindLLM, ContextWindow: 128000},
			ModelConfig{ID: "meta-llama/llama-3.3-70b-instruct:free", Kind: KindLLM, ContextWindow: 131072},
		)
		zeroWeight.Weight = 0

		weighted := testProvider("primary", "custom-completions", "https://primary.example.test/v1",
			ModelConfig{ID: "pie/auto/gpt-6.3-astra", Kind: KindLLM, ContextWindow: 128000},
		)

		disabled := testProvider("off", "custom-completions", "https://off.example.test/v1",
			ModelConfig{ID: "pie/auto/gpt-6.3-astra", Kind: KindLLM, ContextWindow: 128000},
		)
		disabled.Disabled = true

		cfg := ModelsConfig{
			Default:   "pie/auto/gpt-6.3-astra",
			Providers: []ProviderConfig{zeroWeight, weighted, disabled},
		}

		got, err := cfg.Candidates("pie/auto/gpt-6.3-astra", Requirements{Kind: KindLLM})
		if err != nil || len(got) != 1 || got[0].ProviderID != "primary" || got[0].ForwardID != "pie/auto/gpt-6.3-astra" || got[0].ModelID != "pie/auto/gpt-6.3-astra" {
			t.Fatalf("bare slash Candidates = (%+v, %v), want primary", got, err)
		}

		explicit, err := cfg.Candidates("relay/pie/auto/gpt-6.3-astra", Requirements{Kind: KindLLM})
		if err != nil || len(explicit) != 1 || explicit[0].ProviderID != "relay" || explicit[0].ForwardID != "pie/auto/gpt-6.3-astra" {
			t.Fatalf("explicit weight=0 Candidates = (%+v, %v), want relay", explicit, err)
		}

		explicitColon, err := cfg.Candidates("relay/meta-llama/llama-3.3-70b-instruct:free", Requirements{Kind: KindLLM})
		if err != nil || len(explicitColon) != 1 || explicitColon[0].ProviderID != "relay" || explicitColon[0].ForwardID != "meta-llama/llama-3.3-70b-instruct:free" {
			t.Fatalf("explicit colon Candidates = (%+v, %v), want relay", explicitColon, err)
		}

		if _, err := cfg.Candidates("off/pie/auto/gpt-6.3-astra", Requirements{Kind: KindLLM}); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("explicit disabled provider Candidates err = %v, want ErrNotFound", err)
		}

		if _, err := cfg.Candidates("unknown-vendor/some-model", Requirements{Kind: KindLLM}); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("unknown bare slash model err = %v, want ErrNotFound", err)
		}

		for _, badRef := range []string{"/bad", "a//b", "a/../b", "bad*"} {
			if _, err := cfg.Candidates(badRef, Requirements{Kind: KindLLM}); !errors.Is(err, errors.ErrInvalidArgument) {
				t.Errorf("Candidates(%q) err = %v, want ErrInvalidArgument", badRef, err)
			}
		}
	})

	t.Run("exact bare model ID takes precedence over provider prefix collision", func(t *testing.T) {
		providerPie := testProvider("pie", "custom-completions", "https://pie.example.test/v1",
			ModelConfig{ID: "auto/gpt-6.3-astra", Kind: KindLLM, ContextWindow: 128000},
		)
		providerOther := testProvider("other", "custom-completions", "https://other.example.test/v1",
			ModelConfig{ID: "pie/auto/gpt-6.3-astra", Kind: KindLLM, ContextWindow: 128000},
		)
		cfg := ModelsConfig{Providers: []ProviderConfig{providerPie, providerOther}}

		got, err := cfg.Candidates("pie/auto/gpt-6.3-astra", Requirements{Kind: KindLLM})
		if err != nil || len(got) != 1 || got[0].ProviderID != "other" || got[0].ForwardID != "pie/auto/gpt-6.3-astra" {
			t.Fatalf("exact bare precedence = (%+v, %v), want provider other", got, err)
		}

		cfg.Providers[1].Disabled = true
		if _, err := cfg.Candidates("pie/auto/gpt-6.3-astra", Requirements{Kind: KindLLM}); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("disabled exact bare model should not fall through to provider prefix: err=%v", err)
		}
	})
}
