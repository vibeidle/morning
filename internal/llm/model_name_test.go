package llm

import (
	"strings"
	"testing"
)

func TestCleanModelName(t *testing.T) {
	t.Parallel()

	cases := []struct {
		in   string
		want string
	}{
		{"OpenAI: GPT-6.2 Sol", "GPT-6.2 Sol"},
		{"OpenAI: o3", "o3"},
		{"Anthropic: Claude Opus 5.5", "Claude Opus 5.5"},
		{"Google: Gemini 2.5 Pro", "Gemini 2.5 Pro"},
		{"Google: Gemma 4 26B A4B ", "Gemma 4 26B A4B"},
		{"DeepSeek: DeepSeek V3", "DeepSeek V3"},
		{"DeepSeek: R1", "DeepSeek R1"},
		{"DeepSeek: R1 0528", "DeepSeek R1 0528"},
		{"DeepSeek: V3.2", "DeepSeek V3.2"},
		{"DeepSeek: V2.5", "DeepSeek V2.5"},
		{"Mistral: Codestral 2508", "Codestral 2508"},
		{"Cohere: Command A", "Command A"},
		{"Meta: Llama 3.3 70B Instruct", "Llama 3.3 70B Instruct"},
		{"Qwen: Qwen3 Max", "Qwen3 Max"},
		{"SpaceXAI: Grok 4.20", "Grok 4.20"},
		{"Mistral Large", "Mistral Large"},
		{"  Mistral Large  ", "Mistral Large"},
		{"llama3.2:latest", "llama3.2:latest"},
		{"", ""},
	}
	for _, tc := range cases {
		got := CleanModelName(tc.in)
		if got != tc.want {
			t.Errorf("CleanModelName(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if again := CleanModelName(got); again != got {
			t.Errorf("CleanModelName not idempotent for %q: second call = %q", got, again)
		}
	}
}

func TestKnownModelsHaveCleanDisplayNames(t *testing.T) {
	t.Parallel()

	for _, m := range knownModels {
		if strings.Contains(m.Name, ": ") {
			t.Errorf("knownModels[%q].Name = %q still contains vendor prefix", m.ID, m.Name)
		}
		if strings.TrimSpace(m.Name) != m.Name {
			t.Errorf("knownModels[%q].Name = %q has leading or trailing whitespace", m.ID, m.Name)
		}
		if clean := CleanModelName(m.Name); clean != m.Name {
			t.Errorf("knownModels[%q].Name = %q differs from CleanModelName = %q", m.ID, m.Name, clean)
		}
	}
}
