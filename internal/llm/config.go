package llm

import "encoding/json/jsontext"

// ModelsConfig is read-only resolution input assembled by domain services from independent resources, not persistent settings.
type ModelsConfig struct {
	// Default is the default logical model name or provider/model; empty means no default model.
	Default string `json:"default"`

	// Providers lists providers; empty means no models are configured.
	Providers []ProviderConfig `json:"providers"`
}

// ProviderConfig stores a provider and its available models; keys are read by provider identity at call time, not stored here.
type ProviderConfig struct {
	// ID is a reference name such as openrouter; it contains no slash and supports explicit provider/model references.
	ID string `json:"id"`

	// Name is the display name.
	Name string `json:"name"`

	// Preset is the provider preset ID.
	Preset string `json:"preset"`

	// Protocol is the wire protocol adapter determined by the preset, never guessed from addresses or model names.
	Protocol string `json:"protocol"`

	// Compat contains protocol compatibility options, initialized from preset defaults.
	Compat Compat `json:"compat"`

	// BaseURL is the provider API base URL.
	BaseURL string `json:"baseURL"`

	// HasKey reports whether an API Key is configured; execution is unavailable when the preset requires a missing key.
	HasKey bool `json:"hasKey"`

	// Weight is the automatic routing weight; 0 permits only explicit selection.
	Weight int64 `json:"weight"`

	// Disabled reports whether the provider is disabled; defaults to false.
	Disabled bool `json:"disabled"`

	// Headers contains additional non-sensitive request headers; empty by default.
	Headers []Header `json:"headers"`

	// Models lists this provider's available models, with IDs unique within the array.
	Models []ModelConfig `json:"models"`
}

// Header is a repeatable HTTP request header entry, not a configuration map.
type Header struct {
	// Name is the nonempty request header name.
	Name string `json:"name"`

	// Value is the request header value; duplicate names use HTTP Add semantics, so single-value headers must be specified only once.
	Value string `json:"value"`
}

// ModelConfig declares a provider model and its capabilities; unspecified capabilities use built-in data.
type ModelConfig struct {
	// CustomTools explicitly certifies native custom support for this provider, API and model; false never inherits generic tool support.
	CustomTools bool `json:"customTools"`
	// ID is the logical model name, such as gpt-6-astra, which Task can reference directly.
	ID string `json:"modelID"`

	// Name is an optional display name; empty uses built-in model data.
	Name string `json:"name"`

	// ForwardID is the model name sent to the provider; empty uses ID, and raw provider names with slashes are allowed.
	ForwardID string `json:"upstreamModelID"`

	// Kind is the model type; currently only llm. Empty uses built-in data, and uncataloged models are treated as llm.
	Kind string `json:"kind"`

	// ContextWindow overrides the actual context limit; 0 uses built-in data, or UnknownModel defaults if data is missing.
	ContextWindow int64 `json:"contextWindow"`

	// MaxOutputTokens overrides the maximum output per call; 0 uses built-in data. Protocols requiring an explicit limit use a conservative default when data is missing.
	MaxOutputTokens int64 `json:"maxOutputTokens"`

	// Thinking reports reasoning support; nil uses built-in data and does not mean reasoning is enabled for a request.
	Thinking *bool `json:"thinking"`

	// ReasoningLevels overrides supported wire effort levels (weakest first); nil uses built-in data.
	ReasoningLevels *[]string `json:"reasoningLevels"`

	// Fast overrides priority-speed mode availability on this connection; nil uses built-in data and connection rules.
	Fast *bool `json:"fast"`

	// InputModalities overrides accepted input categories; nil uses built-in data, and an empty array means text only.
	// Values are text, image, file, audio, and video, matching OpenRouter input_modalities.
	InputModalities *[]string `json:"inputModalities"`

	// Streaming reports streaming response support; nil uses built-in data.
	Streaming *bool `json:"streaming"`

	// ToolCalling reports tool call support; nil uses built-in data.
	ToolCalling *bool `json:"toolCalling"`

	// SchemaMode uses native for protocol-native Schema, tool for forced synthetic tool calls, and prompt for prompt-only constraints.
	// Empty is inferred from capabilities: anthropic-messages uses tool when tools are supported; other protocols use native when built-in data supports native Schema or is missing,
	// tool when native Schema is explicitly unsupported but tools are supported, and prompt otherwise. All results are validated by the program.
	SchemaMode string `json:"schemaMode"`

	// Reasoning is off, minimal, low, medium, high, xhigh, or max; empty uses the provider preset default. Adapters map levels to protocol parameters.
	Reasoning string `json:"reasoning"`

	// Parameters contains advanced provider parameters allowlisted by the adapter, with unique names such as temperature and top_p.
	Parameters []ModelParameter `json:"parameters"`
}

// ModelParameter stores a typed provider parameter entry.
type ModelParameter struct {
	// Name is an adapter-accepted parameter name, unique within a model configuration.
	Name string `json:"name"`

	// Value is the parameter's JSON value; objects express provider parameter semantics, not another named configuration container.
	Value jsontext.Value `json:"value"`
}

// KindLLM is a generative language model. Other kinds are added when actual consumers exist.
const KindLLM = "llm"

// KindDecision is a System One decision model that returns only yes/no probabilities, cannot generate content, and cannot serve as an execution model.
const KindDecision = "decision"

// ModelInfo describes built-in model data maintained in code, not a user configuration table.
type ModelInfo struct {
	// ID is the unique model name in the data catalog.
	ID string `json:"id"`

	// Name is the model display name.
	Name string `json:"name"`

	// Kind is the model type, currently only llm; empty means unknown data.
	Kind string `json:"kind"`

	// ContextWindow is the context limit; 0 in the catalog means missing data, resolved using UnknownModel defaults.
	ContextWindow int64 `json:"contextWindow"`

	// MaxOutputTokens is the maximum output per call; 0 means missing data, and protocols requiring an explicit limit use a conservative default.
	MaxOutputTokens int64 `json:"maxOutputTokens"`

	// Thinking is the known reasoning capability.
	Thinking bool `json:"thinking"`

	// ReasoningLevels lists wire effort levels the model accepts, weakest first, in Morning's 7-level vocabulary.
	// "off" is present only when thinking can be disabled. Empty with Thinking=true means levels are unknown and the legacy 4-level set is assumed.
	ReasoningLevels []string `json:"reasoningLevels"`

	// Fast reports whether the model supports priority-speed mode on its vendor's API (resolved per connection at runtime).
	Fast bool `json:"fast"`

	// InputModalities lists accepted input categories as a capability; nil means missing data and is treated as text only.
	// Values are text, image, file, audio, and video; text is always accepted.
	InputModalities []string `json:"inputModalities"`

	// Streaming is the known streaming output capability.
	Streaming bool `json:"streaming"`

	// ToolCalling is the known tool call capability.
	ToolCalling bool `json:"toolCalling"`

	// StructuredOutput is the known native JSON Schema output capability, used to infer the default schemaMode.
	StructuredOutput bool `json:"structuredOutput"`

	// Assumed lists capability fields still using UnknownModel defaults after resolution, with neither built-in data nor provider declarations.
	// See AssumedFields for values. It is empty in the built-in catalog and displays default markers without affecting execution.
	Assumed []string `json:"assumed"`
}

// UnknownModel supplies default capabilities when both built-in data and provider declarations are missing:
// the system depends on tool calls, so unknown models are assumed to support them, with explicit upstream errors if they do not;
// media is treated as text only because text descriptions are safer than sending unsupported media; context uses the currently common 128K;
// unknown reasoning is treated as unsupported; unknown maximum output remains 0, leaving the protocol to decide whether to send a limit.
var UnknownModel = ModelInfo{Kind: KindLLM, ContextWindow: 128000, InputModalities: []string{ModalityText}, Streaming: true, ToolCalling: true, StructuredOutput: true}

// UnknownDecision supplies defaults for uncataloged decision models: System One accepts only text and returns probability answers with a fixed shape,
// without streaming, tool calls, or structured output; context uses Jev's 32K window.
var UnknownDecision = ModelInfo{Kind: KindDecision, ContextWindow: 32000, InputModalities: []string{ModalityText}}

// AssumedFields lists capability fields that may use defaults, in a fixed order.
var AssumedFields = []string{"contextWindow", "toolCalling", "streaming", "thinking", "structuredOutput", "inputModalities", "reasoningLevels", "fast"}

// ResolvedModel stores the actual model resolved for one execution as a pure llm value without keys.
type ResolvedModel struct {
	// CustomTools is the provider-model declaration of native custom support, valid only for the two OpenAI APIs.
	CustomTools bool `json:"customTools"`
	// ModelID is the original logical reference selected by Task.
	ModelID string `json:"modelID"`

	// ProviderID is the selected provider reference name, used to read the latest key at call time.
	ProviderID string `json:"providerID"`

	// Protocol is the actual wire protocol adapter.
	Protocol string `json:"protocol"`

	// BaseURL is the actual address.
	BaseURL string `json:"baseURL"`

	// Headers contains additional headers for this call without authentication material.
	Headers []Header `json:"headers"`

	// ForwardID is the provider model name actually sent.
	ForwardID string `json:"upstreamModelID"`

	// Info is the complete capability data after overrides; the context window must be valid.
	Info ModelInfo `json:"info"`

	// SchemaMode is the frozen structured output mode for this call: native, tool, or prompt.
	SchemaMode string `json:"schemaMode"`

	// Reasoning is the reasoning level for this call; empty uses the provider default.
	Reasoning string `json:"reasoning"`

	// Fast requests priority-speed mode on the upstream API when supported for this connection.
	Fast bool `json:"fast,omitzero"`

	// Compat contains this call's protocol compatibility options.
	Compat Compat `json:"compat"`

	// Parameters contains this call's effective provider parameters.
	Parameters []ModelParameter `json:"parameters"`
}

// Compat represents known differences among implementations of the same protocol; presets supply defaults that can be adjusted on the provider.
type Compat struct {
	// ThinkingFormat is the reasoning parameter format. Empty uses the protocol standard: reasoning.effort for Responses and reasoning_effort for Completions;
	// thinking-type uses thinking.type for Ark and DeepSeek; enable-thinking uses enable_thinking/thinking_budget for Qwen;
	// openrouter uses a reasoning object. Anthropic and Gemini ignore it.
	ThinkingFormat string `json:"thinkingFormat"`
	// DefaultReasoning is used when a model has no reasoning level; empty retains the provider default. Ark defaults to off.
	DefaultReasoning string `json:"defaultReasoning"`
	// ReplayReasoning sends reasoning_content back when continuing tool calls with the same model; DeepSeek thinking mode requires it.
	ReplayReasoning bool `json:"replayReasoning"`
	// SchemaMode is the default when a model has no structured output mode; empty infers it from model capabilities.
	SchemaMode string `json:"schemaMode"`
	// ThinkingNoForcedTool rejects schemaMode=tool during resolution when the provider rejects forced tool_choice (named or required) with thinking enabled; enabled by the DeepSeek preset.
	ThinkingNoForcedTool bool `json:"thinkingNoForcedTool"`
	// DisablePromptCacheKey omits prompt_cache_key on OpenAI Responses requests for compatible endpoints that do not support it.
	DisablePromptCacheKey bool `json:"disablePromptCacheKey,omitempty"`
}

// Requirements contains capabilities actually needed for execution; routing filters first, then selects by weight.
type Requirements struct {
	// Kind is the required model kind; empty applies no filter.
	Kind string
	// Tools reports whether this execution requires tool calls.
	Tools bool
	// Input lists required input categories; empty applies no filter.
	Input string
}

// ExecutionPreferences configures optional reasoning and fast-mode adaptations applied onto a resolved model.
type ExecutionPreferences struct {
	// Reasoning requests a unified reasoning level (off, minimal, low, medium, high, xhigh, or max); empty preserves the preset.
	Reasoning string
	// OverrideReasoning controls whether a non-empty Reasoning overrides an existing model/provider preset;
	// false applies Reasoning only when the resolved model has no preset reasoning level.
	OverrideReasoning bool
	// Fast requests priority-speed mode when supported by the resolved connection and not overridden by explicit provider parameters.
	Fast bool
}
