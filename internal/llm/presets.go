package llm

import "slices"

// Preset is a provider preset containing protocol, default address, compatibility options, and model-list discovery method. Adding a provider only adds data.
type Preset struct {
	// ID identifies the preset and is stored on the provider.
	ID string `json:"id"`
	// Name is the display name.
	Name string `json:"name"`
	// Protocol is the wire protocol adapter.
	Protocol string `json:"protocol"`
	// BaseURLs lists candidate addresses, with the first as default; custom presets leave it empty and require an address.
	BaseURLs []string `json:"baseURLs"`
	// KeyRequired reports whether an API Key is required.
	KeyRequired bool `json:"keyRequired"`
	// ModelList selects upstream model listing: openai, anthropic, gemini, ollama, or empty for unsupported discovery.
	ModelList string `json:"modelList"`
	// Compat contains default compatibility options for new providers.
	Compat Compat `json:"compat"`
}

// Wire protocols. Presets and compatibility options express provider differences without adding protocols.
const (
	ProtocolResponses   = "openai-responses"
	ProtocolCompletions = "openai-completions"
	ProtocolAnthropic   = "anthropic-messages"
	ProtocolGemini      = "google-gemini"
	// ProtocolSystemOne is the System One decision protocol: POST {base}/systemone, accepting only decision models.
	ProtocolSystemOne = "systemone"
)

// presets contains built-in provider presets with addresses from their public documentation.
var presets = []Preset{
	{ID: "magpie", Name: "magpie", Protocol: ProtocolCompletions, BaseURLs: []string{"http://127.0.0.1:3425/v1"}, KeyRequired: false, ModelList: "openai"},
	{ID: "new-api", Name: "New API", Protocol: ProtocolCompletions, KeyRequired: true, ModelList: "openai"},
	{ID: "openai", Name: "OpenAI", Protocol: ProtocolResponses, BaseURLs: []string{"https://api.openai.com/v1"}, KeyRequired: true, ModelList: "openai"},
	{ID: "anthropic", Name: "Anthropic", Protocol: ProtocolAnthropic, BaseURLs: []string{"https://api.anthropic.com/v1"}, KeyRequired: true, ModelList: "anthropic"},
	{ID: "gemini", Name: "Google Gemini", Protocol: ProtocolGemini, BaseURLs: []string{"https://generativelanguage.googleapis.com/v1beta"}, KeyRequired: true, ModelList: "gemini"},
	{ID: "openrouter", Name: "OpenRouter", Protocol: ProtocolCompletions, BaseURLs: []string{"https://openrouter.ai/api/v1"}, KeyRequired: true, ModelList: "openai", Compat: Compat{ThinkingFormat: "openrouter"}},
	{ID: "volcengine", Name: "Volcengine Ark", Protocol: ProtocolResponses, BaseURLs: []string{"https://ark.cn-beijing.volces.com/api/v3", "https://ark.ap-southeast.bytepluses.com/api/v3"}, KeyRequired: true, ModelList: "openai", Compat: Compat{ThinkingFormat: "thinking-type", DefaultReasoning: "off", DisablePromptCacheKey: true}},
	{ID: "deepseek", Name: "DeepSeek", Protocol: ProtocolCompletions, BaseURLs: []string{"https://api.deepseek.com"}, KeyRequired: true, ModelList: "openai", Compat: Compat{ThinkingFormat: "thinking-type", ReplayReasoning: true, ThinkingNoForcedTool: true}},
	{ID: "dashscope", Name: "Alibaba Cloud Model Studio", Protocol: ProtocolCompletions, BaseURLs: []string{"https://dashscope.aliyuncs.com/compatible-mode/v1", "https://dashscope-intl.aliyuncs.com/compatible-mode/v1"}, KeyRequired: true, ModelList: "openai", Compat: Compat{ThinkingFormat: "enable-thinking"}},
	{ID: "ollama", Name: "Ollama", Protocol: ProtocolCompletions, BaseURLs: []string{"http://127.0.0.1:11434/v1"}, ModelList: "ollama"},
	{ID: "bedrock", Name: "Amazon Bedrock (OpenAI compatible)", Protocol: ProtocolCompletions, BaseURLs: []string{"https://bedrock-runtime.us-east-1.amazonaws.com/openai/v1"}, KeyRequired: true},
	{ID: "custom-responses", Name: "Custom OpenAI Responses", Protocol: ProtocolResponses, ModelList: "openai"},
	{ID: "custom-completions", Name: "Custom OpenAI Chat Completions", Protocol: ProtocolCompletions, ModelList: "openai"},
	{ID: "custom-anthropic", Name: "Custom Anthropic Messages", Protocol: ProtocolAnthropic, ModelList: "anthropic"},
	{ID: "custom-gemini", Name: "Custom Google Gemini", Protocol: ProtocolGemini, ModelList: "gemini"},
	{ID: "custom-systemone", Name: "Custom System One", Protocol: ProtocolSystemOne, KeyRequired: true},
}

// Presets returns a copy of the built-in presets.
func Presets() []Preset {
	out := slices.Clone(presets)
	for i := range out {
		out[i].BaseURLs = slices.Clone(out[i].BaseURLs)
	}
	return out
}

// PresetFor finds a preset by ID.
func PresetFor(id string) (Preset, bool) {
	for _, p := range presets {
		if p.ID == id {
			p.BaseURLs = slices.Clone(p.BaseURLs)
			return p, true
		}
	}
	return Preset{}, false
}
