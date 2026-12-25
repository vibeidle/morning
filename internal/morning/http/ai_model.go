package http

import (
	"encoding/json/jsontext"
	"time"
)

// ModelsResp aggregates configured logical models without probing availability.
type ModelsResp struct {
	// Items contains model capabilities and providers sorted by model ID.
	Items []AvailableModelResp `json:"items" binding:"required"`
}

// ModelPresetsResp contains built-in provider presets.
type ModelPresetsResp struct {
	// Items contains presets in display order.
	Items []ModelPresetResp `json:"items" binding:"required"`
}

// ModelPresetResp describes a provider preset: protocol, candidate URLs, and support for fetching a model list.
type ModelPresetResp struct {
	// ID is the preset identity.
	ID string `json:"id" binding:"required"`
	// Name is the display name.
	Name string `json:"name" binding:"required"`
	// Protocol is the wire protocol: systemone is the System One decision protocol and accepts only decision models.
	Protocol string `json:"protocol" binding:"required" enums:"openai-responses,openai-completions,anthropic-messages,google-gemini,systemone"`
	// BaseURLs contains candidate URLs, with the first as the default; empty for a custom preset.
	BaseURLs []string `json:"baseURLs" binding:"required"`
	// KeyRequired indicates whether an API Key is required.
	KeyRequired bool `json:"keyRequired" binding:"required"`
	// CanListModels indicates support for fetching the upstream model list.
	CanListModels bool `json:"canListModels" binding:"required"`
	// Compat contains default compatibility options for a new provider.
	Compat ModelCompat `json:"compat" binding:"required"`
}

// ModelCompat describes known differences between implementations of the same protocol.
type ModelCompat struct {
	// ThinkingFormat is the reasoning parameter format: empty uses the protocol standard; thinking-type is for Ark and DeepSeek, enable-thinking for Tongyi, and openrouter for OpenRouter. Anthropic and Gemini ignore it.
	ThinkingFormat string `json:"thinkingFormat" enums:",thinking-type,enable-thinking,openrouter"`
	// DefaultReasoning is the level used when the model has no reasoning level set; empty keeps the provider default.
	DefaultReasoning string `json:"defaultReasoning" enums:",off,minimal,low,medium,high,xhigh,max"`
	// ReplayReasoning sends reasoning_content back when the same model continues a tool call (DeepSeek thinking mode).
	ReplayReasoning bool `json:"replayReasoning"`
	// ThinkingNoForcedTool means the provider rejects forced tool_choice when thinking is enabled, so schemaMode=tool is rejected during resolution (DeepSeek thinking mode).
	ThinkingNoForcedTool bool `json:"thinkingNoForcedTool"`
	// SchemaMode is the default structured output mode when the model has none set; empty derives it from model capabilities (native for DeepSeek).
	SchemaMode string `json:"schemaMode" enums:",native,tool,prompt"`
	// DisablePromptCacheKey omits prompt_cache_key on OpenAI Responses requests for compatible endpoints that do not support it.
	DisablePromptCacheKey bool `json:"disablePromptCacheKey,omitempty"`
}

// CreateModelProviderReq creates a model provider; the preset determines its protocol.
type CreateModelProviderReq struct {
	// ID is the reference name for explicit provider/model references; it cannot contain slashes, duplicates return a conflict, and it cannot change after creation.
	ID string `json:"id" binding:"required"`
	// Name is the display name; omission uses the preset name.
	Name string `json:"name"`
	// Preset is the provider preset ID; see GET /modelpresets.
	Preset string `json:"preset" binding:"required"`
	// BaseURL is the upstream API base URL; omission uses the preset default.
	BaseURL string `json:"baseURL"`
	// APIKey is the plaintext key; it must be configured before execution if the preset requires one.
	APIKey string `json:"apiKey"`
	// Compat contains compatibility options; omission uses preset defaults.
	Compat *ModelCompat `json:"compat"`
	// Disabled disables normal execution while still allowing explicit connectivity tests.
	Disabled bool `json:"disabled"`
	// Weight is the automatic routing weight, defaulting to 1; 0 allows only explicit selection.
	Weight *int64 `json:"weight" minimum:"0" maximum:"1000000"`
	// Headers is an array of nonsensitive request headers.
	Headers []ModelHeader `json:"headers"`
	// Models contains model declarations, unique by modelID.
	Models []ProviderModelConfig `json:"models"`
}

// UpdateModelProviderReq preserves omitted top-level fields, replaces supplied arrays completely, and rejects top-level null values.
// Providers imported from environment variables cannot change their preset, URL, or key.
type UpdateModelProviderReq struct {
	// Name is the display name and must not be empty.
	Name *string `json:"name"`
	// Preset is the provider preset; changing it switches the protocol.
	Preset *string `json:"preset"`
	// BaseURL is the upstream base URL.
	BaseURL *string `json:"baseURL"`
	// APIKey is the new key; omission preserves the existing value, and an empty string clears it.
	APIKey *string `json:"apiKey"`
	// Compat contains the complete compatibility options.
	Compat *ModelCompat `json:"compat"`
	// Disabled is the disabled state.
	Disabled *bool `json:"disabled"`
	// Weight is the routing weight; 0 excludes the provider from automatic selection.
	Weight *int64 `json:"weight"`
	// Headers is the complete request header array.
	Headers *[]ModelHeader `json:"headers"`
	// Models is the complete model declaration array.
	Models *[]ProviderModelConfig `json:"models"`
}

// ModelProviderResp is a model provider; keys are returned only as masks.
type ModelProviderResp struct {
	// ID is the reference name.
	ID string `json:"id" binding:"required"`
	// Name is the display name.
	Name string `json:"name" binding:"required"`
	// Preset is the provider preset ID.
	Preset string `json:"preset" binding:"required"`
	// Protocol is the wire protocol determined by the preset; systemone accepts only decision models.
	Protocol string `json:"protocol" binding:"required" enums:"openai-responses,openai-completions,anthropic-messages,google-gemini,systemone"`
	// BaseURL is the upstream API base URL.
	BaseURL string `json:"baseURL" binding:"required"`
	// APIKey is the masked key: keys at least 12 characters long retain the first and last 4 characters, with the rest replaced by *; empty if unset.
	APIKey string `json:"apiKey" binding:"required"`
	// Compat contains compatibility options.
	Compat ModelCompat `json:"compat" binding:"required"`
	// Disabled disables normal execution while still allowing explicit connectivity tests.
	Disabled bool `json:"disabled" binding:"required"`
	// Weight is the automatic routing weight; 0 allows only explicit selection.
	Weight int64 `json:"weight" binding:"required" minimum:"0" maximum:"1000000"`
	// Headers is an array of nonsensitive request headers.
	Headers []ModelHeader `json:"headers" binding:"required"`
	// Models contains model declarations, unique by modelID.
	Models []ProviderModelConfig `json:"models" binding:"required"`
	// Source is empty for creation through the page or API; env means imported from MORNING_MODEL_PROVIDERS at startup, overwriting connection fields from the environment on each startup.
	Source string `json:"source" binding:"required" enums:",env"`
	// CreatedAt is in the server's local time zone.
	CreatedAt time.Time `json:"createdAt" binding:"required" format:"date-time"`
	// UpdatedAt is in the server's local time zone.
	UpdatedAt time.Time `json:"updatedAt" binding:"required" format:"date-time"`
}

// ModelProvidersResp lists model providers.
type ModelProvidersResp struct {
	// Items is sorted by reference name.
	Items []ModelProviderResp `json:"items" binding:"required"`
}

// AvailableModelResp contains public information and provider differences without promising current health.
type AvailableModelResp struct {
	// Info contains built-in information; unknown models have only an ID.
	Info ModelInfoResp `json:"info" binding:"required"`
	// Providers contains each provider's effective capabilities and configuration status.
	Providers []ModelConnectionResp `json:"providers" binding:"required"`
}

// ModelConnectionResp describes a provider's actual configuration for this model.
type ModelConnectionResp struct {
	// ProviderID is the provider reference name.
	ProviderID string `json:"providerID" binding:"required"`
	// ProviderName is the provider's display name.
	ProviderName string `json:"providerName" binding:"required"`
	// Disabled indicates whether it is disabled.
	Disabled bool `json:"disabled" binding:"required"`
	// Weight is the automatic routing weight; 0 excludes participation.
	Weight int64 `json:"weight" binding:"required"`
	// Info contains capabilities with this provider's declarations applied.
	Info ModelInfoResp `json:"info" binding:"required"`
}

// ModelCheckReq makes a real minimal model call, which may incur provider charges.
type ModelCheckReq struct {
	// ModelID is the required logical model ID; providerID is specified separately.
	ModelID string `json:"modelID" binding:"required"`
	// ProviderID is optional; specifying it allows testing a disabled provider, otherwise routing uses weights.
	ProviderID string `json:"providerID"`
}

// ModelCheckResp reflects only this minimal call and does not prove that all declared capabilities have been verified.
type ModelCheckResp struct {
	// ModelID is the model tested.
	ModelID string `json:"modelID" binding:"required"`
	// ProviderID is the provider actually selected.
	ProviderID string `json:"providerID" binding:"required"`
	// Success indicates whether the model call completed successfully.
	Success bool `json:"success" binding:"required"`
	// DurationMilliseconds is the elapsed time in milliseconds.
	DurationMilliseconds int64 `json:"durationMilliseconds" binding:"required"`
	// Error is a safe error description without the original upstream text.
	Error string `json:"error,omitempty"`
}

// ModelDiscoveryReq reads the upstream model list: providerID selects a saved provider; localMagpie probes the fixed local magpie address without credentials; otherwise preset (or "auto") probes the supplied URL and key without saving them.
type ModelDiscoveryReq struct {
	// ProviderID is the saved provider; when specified, other fields only override unsaved changes.
	ProviderID string `json:"providerID"`
	// Preset is the preset from the unsaved form, or "auto" to detect the provider protocol automatically.
	Preset string `json:"preset"`
	// BaseURL is the URL from the unsaved form; omission uses the saved value or preset default.
	BaseURL string `json:"baseURL"`
	// APIKey is the key from the unsaved form; omission uses the saved value, in which case the preset and URL must match the saved values.
	APIKey *string `json:"apiKey"`
	// LocalMagpie probes the fixed local magpie gateway (http://127.0.0.1:3425/v1) without credentials.
	LocalMagpie bool `json:"localMagpie"`
	// Models contains the form's current model declarations to mark new, configured, and no-longer-listed upstream models; omission uses saved values.
	Models *[]ProviderModelConfig `json:"models"`
}

// ModelDiscoveryResp compares upstream models with local configuration.
type ModelDiscoveryResp struct {
	// DetectedPreset is the resolved or auto-detected preset ID.
	DetectedPreset string `json:"detectedPreset,omitempty"`
	// DetectedBaseURL is the normalized base URL used for discovery.
	DetectedBaseURL string `json:"detectedBaseURL,omitempty"`
	// Items contains upstream models sorted by upstreamModelID.
	Items []DiscoveredModelResp `json:"items" binding:"required"`
	// Removed contains configured models absent from the upstream list.
	Removed []ProviderModelConfig `json:"removed" binding:"required"`
}

// DiscoveredModelResp contains an upstream model and a suggested model declaration.
type DiscoveredModelResp struct {
	// UpstreamModelID is the upstream model name.
	UpstreamModelID string `json:"upstreamModelID" binding:"required"`
	// UpstreamName is the upstream display name; empty if not provided.
	UpstreamName string `json:"upstreamName,omitempty"`
	// Status is new for unconfigured models or existing for configured models.
	Status string `json:"status" binding:"required" enums:"new,existing"`
	// Known indicates a match in built-in information; if none is found, undeclared capabilities use defaults (see info.assumed).
	Known bool `json:"known" binding:"required"`
	// Model is the suggested declaration: the existing one if configured, otherwise filled from built-in information.
	Model ProviderModelConfig `json:"model" binding:"required"`
	// Info contains the suggested declaration's effective capabilities.
	Info ModelInfoResp `json:"info" binding:"required"`
}

// BusinessSettingsResp contains business settings, separate from administrator signing key settings.
type BusinessSettingsResp struct {
	// DefaultModelID is the default logical model for new executions; empty means unset.
	DefaultModelID string `json:"defaultModelID" binding:"required"`
}

// UpdateBusinessSettingsReq partially updates defaults for new Runs.
type UpdateBusinessSettingsReq struct {
	// DefaultModelID preserves the value when omitted and clears it with an empty string; provider-qualified references are rejected.
	DefaultModelID *string `json:"defaultModelID"`
}

// ModelHeader is public model configuration data, separate from execution-layer types.
type ModelHeader struct {
	// Name is the nonempty request header name.
	Name string `json:"name"`

	// Value is the request header value; same-name entries use HTTP header Add semantics, so single-value headers must be entered only once.
	Value string `json:"value"`
}

// ProviderModelConfig is a model declaration on a provider; unspecified capabilities use built-in information.
type ProviderModelConfig struct {
	// CustomTools explicitly enables native raw tools for this provider, API and model; defaults to false and is only supported by OpenAI Responses and Chat Completions.
	CustomTools bool `json:"customTools"`

	// ID is the logical model name, such as gpt-6-astra, directly referable by Task.
	ID string `json:"modelID" binding:"required"`

	// Name is an optional display name; empty uses built-in model information.
	Name string `json:"name"`

	// ForwardID is the model name passed to the provider; empty uses ID. Original provider names with slashes are allowed (such as Ark endpoints ep-...).
	ForwardID string `json:"upstreamModelID"`

	// Kind is the model kind: llm for generation, decision for decisions (only with the systemone protocol); empty uses built-in information, or llm if none is available.
	Kind string `json:"kind" enums:",llm,decision"`

	// ContextWindow overrides the actual context limit; 0 uses built-in information, defaulting to 128000 if unavailable.
	ContextWindow int64 `json:"contextWindow" minimum:"0"`

	// MaxOutputTokens overrides the maximum output per call; 0 uses built-in information. Anthropic uses 8192 if information is unavailable.
	MaxOutputTokens int64 `json:"maxOutputTokens" minimum:"0"`

	// Thinking indicates reasoning support; omission or null uses built-in information, defaulting to unsupported if unavailable. Omitted in responses if unset; it does not request reasoning.
	Thinking *bool `json:"thinking,omitempty" extensions:"x-nullable"`

	// ReasoningLevels overrides supported wire effort levels (weakest first); omission or null uses built-in information.
	ReasoningLevels *[]string `json:"reasoningLevels,omitempty" extensions:"x-nullable"`

	// Fast overrides priority-speed mode availability on this connection; omission or null uses built-in information and connection rules.
	Fast *bool `json:"fast,omitempty" extensions:"x-nullable"`

	// InputModalities is a capability listing supported input categories; omission or null uses built-in information, defaulting to text only if unavailable. An empty array means text only.
	InputModalities *[]string `json:"inputModalities,omitempty" extensions:"x-nullable"`

	// Streaming indicates streaming response support; omission or null uses built-in information, defaulting to supported if unavailable. Omitted in responses if unset.
	Streaming *bool `json:"streaming,omitempty" extensions:"x-nullable"`

	// ToolCalling indicates tool call support; omission or null uses built-in information, defaulting to supported if unavailable. Omitted in responses if unset.
	ToolCalling *bool `json:"toolCalling,omitempty" extensions:"x-nullable"`

	// SchemaMode selects structured output: native uses the protocol's native Schema; tool forces a call to the synthetic final_result tool; prompt constrains output only through prompting.
	// Empty derives the mode from capabilities: Anthropic uses tool when tools are supported; other protocols use native when information supports native Schema or is unavailable, otherwise tool if supported, then prompt. The host always validates results.
	SchemaMode string `json:"schemaMode" enums:",native,tool,prompt"`

	// Reasoning is the reasoning level; empty uses the default level in the provider's compatibility options. The adapter maps it to protocol parameters.
	Reasoning string `json:"reasoning" enums:",off,minimal,low,medium,high,xhigh,max"`

	// Parameters contains advanced provider parameters from the protocol allowlist, with unique names such as temperature and top_p; reasoning parameters and reasoning are mutually exclusive.
	Parameters []ModelParameterValue `json:"parameters"`
}

// ModelParameterValue is public model configuration data, separate from execution-layer types.
type ModelParameterValue struct {
	// Name is a parameter name accepted by the adapter, unique within a model configuration.
	Name string `json:"name"`

	// Value is the parameter's JSON value; objects have provider parameter semantics and are not another named configuration container.
	Value any `json:"value"`
}

// ModelInfoResp is public model capability information, separate from execution-layer types.
type ModelInfoResp struct {
	// ID is the unique model name in the information catalog.
	ID string `json:"id" binding:"required"`

	// Name is the model's display name.
	Name string `json:"name" binding:"required"`

	// Kind is llm or decision; empty means the information is unknown.
	Kind string `json:"kind" binding:"required" enums:",llm,decision"`

	// ContextWindow is the context limit; 0 in the built-in catalog means information is missing, while missing effective provider capabilities default to 128000.
	ContextWindow int64 `json:"contextWindow" binding:"required" minimum:"0"`

	// MaxOutputTokens is the maximum output per call; 0 means information is missing, and the protocol determines whether to send a limit.
	MaxOutputTokens int64 `json:"maxOutputTokens" binding:"required" minimum:"0"`

	// Thinking indicates reasoning support; unknown defaults to unsupported.
	Thinking bool `json:"thinking" binding:"required"`

	// ReasoningLevels lists wire effort levels the model accepts, weakest first; empty when thinking is unsupported.
	ReasoningLevels []string `json:"reasoningLevels" binding:"required"`

	// Fast reports whether priority-speed mode is available on this connection.
	Fast bool `json:"fast" binding:"required"`

	// InputModalities is a capability listing accepted input categories; text is always accepted, and unknown defaults to text only.
	InputModalities []string `json:"inputModalities" binding:"required"`

	// Streaming indicates streaming output support; unknown defaults to supported.
	Streaming bool `json:"streaming" binding:"required"`

	// ToolCalling indicates tool call support; unknown defaults to supported.
	ToolCalling bool `json:"toolCalling" binding:"required"`

	// StructuredOutput indicates native JSON Schema output support; unknown defaults to supported.
	StructuredOutput bool `json:"structuredOutput" binding:"required"`

	// Assumed lists capability field names using defaults because neither built-in information nor provider declarations exist; an empty array in the built-in catalog.
	Assumed []string `json:"assumed" binding:"required" enums:"contextWindow,toolCalling,streaming,thinking,structuredOutput,inputModalities,reasoningLevels,fast"`
}

// ModelCatalogResp is the server's built-in capability catalog; a zero window means no confirmed data is available yet.
type ModelCatalogResp struct {
	// Items is the built-in model list.
	Items []ModelInfoResp `json:"items" binding:"required"`
}

// SkillResp describes an instance-wide Skill: reusable Agent instructions, steps, and examples, not an executable tool or report.
type SkillResp struct {
	// ID is the globally unique canonical skill identifier (bare semantic ID, <package>.<local>, or channel.<channelID>.<local>).
	ID string `json:"id" binding:"required"`
	// Name is the display name.
	Name string `json:"name" binding:"required"`
	// Description describes the skill's purpose.
	Description string `json:"description" binding:"required"`
	// Content is the skill body.
	Content string `json:"content" binding:"required"`
	// Source identifies where the skill originates: builtin, user, agent, plugin, or channel.
	Source string `json:"source" binding:"required" enums:"builtin,user,agent,plugin,channel"`
	// Origin is the human-readable external source name (plugin package name or Channel display name).
	Origin string `json:"origin,omitempty"`
	// OriginID is the stable external source identity (plugin package name or Channel ID).
	OriginID string `json:"originID,omitempty"`
	// ReadOnly indicates whether the skill content is managed externally and cannot be edited or deleted locally.
	ReadOnly bool `json:"readOnly" binding:"required"`
	// Offline indicates whether a Channel skill is currently served from its persisted snapshot while the Channel is offline.
	Offline bool `json:"offline,omitempty"`
	// Disabled indicates whether the skill is disabled for new runs and Agent discovery.
	Disabled bool `json:"disabled" binding:"required"`
	// Overridden indicates whether a built-in skill has customized fields in storage.
	Overridden bool `json:"overridden" binding:"required"`
	// PluginReferenceCount reports how many enabled plugin bots or automation rules currently reference this skill.
	PluginReferenceCount int `json:"pluginReferenceCount,omitempty"`
	// CreatedAt is in the server's TZ time zone; omitted for unmodified built-in and external skills.
	CreatedAt time.Time `json:"createdAt,omitzero" format:"date-time"`
	// UpdatedAt is in the server's TZ time zone; omitted for unmodified built-in and external skills.
	UpdatedAt time.Time `json:"updatedAt,omitzero" format:"date-time"`
}

// SkillDetachResp reports the detached editable user Skill copy and the disabled original plugin Skill ID.
type SkillDetachResp struct {
	Skill              SkillResp `json:"skill" binding:"required"`
	DisabledOriginalID string    `json:"disabledOriginalID" binding:"required"`
}

// SkillsResp paginates the list by ID.
type SkillsResp struct {
	// Pagination describes available paging directions; cursors are omitted for directions with no more records.
	Pagination PaginationResp `json:"pagination" binding:"required"`
	// Items contains this page's skills.
	Items []SkillResp `json:"items" binding:"required"`
}

// CreateSkillReq saves a named skill.
type CreateSkillReq struct {
	// ID starts with a lowercase letter, followed by letters, digits, underscores, or hyphens, with a maximum of 64 bytes.
	ID string `json:"id" binding:"required"`
	// Name is a nonempty display name; duplicates are allowed.
	Name string `json:"name" binding:"required"`
	// Description is an optional purpose description.
	Description string `json:"description"`
	// Content is the nonempty skill body.
	Content string `json:"content" binding:"required"`
}

// UpdateSkillReq preserves omitted values and applies explicit zero values; null is rejected.
type UpdateSkillReq struct {
	// Name is the new display name and must not be empty.
	Name *string `json:"name"`
	// Description can be cleared.
	Description *string `json:"description"`
	// Content replaces the skill body and must not be empty.
	Content *string `json:"content"`
	// Disabled toggles whether the skill is excluded from new executions and Agent discovery.
	Disabled *bool `json:"disabled"`
}

// ToolFormatResp describes a custom raw tool input format.
type ToolFormatResp struct {
	// Type is text or grammar.
	Type string `json:"type"`
	// Syntax is lark or regex for grammar formats.
	Syntax string `json:"syntax,omitempty"`
	// Definition is the grammar source.
	Definition string `json:"definition,omitempty"`
}

// ToolResp is a built-in or configured executable tool.
type ToolResp struct {
	// Domain is the stable built-in display grouping key; absent for configured tools.
	Domain string `json:"domain,omitempty"`
	// Kind is function (also the omitted value) or custom raw text.
	Kind string `json:"kind,omitempty"`
	// Format is the optional custom input format.
	Format *ToolFormatResp `json:"format,omitempty"`

	// ID is a global semantic name and must not duplicate built-in tool or template names.
	ID string `json:"id" binding:"required"`
	// Template is the fixed template ID.
	Template string `json:"template" binding:"required"`
	// Name is the display name.
	Name string `json:"name" binding:"required"`
	// Description describes the instance's purpose.
	Description string `json:"description" binding:"required"`
	// Config is the template's configuration object; credentials use references only.
	Config jsontext.Value `json:"config" swaggertype:"object" binding:"required"`
	// CreatedAt is when a configured tool was created; omitted for built-in tools.
	CreatedAt time.Time `json:"createdAt,omitzero" format:"date-time"`
	// UpdatedAt is when a configured tool was modified; omitted for built-in tools.
	UpdatedAt time.Time `json:"updatedAt,omitzero" format:"date-time"`
	// Builtin indicates that a built-in tool cannot be modified or deleted.
	Builtin bool `json:"builtin" binding:"required"`
	// InputSchema is the argument schema for each Agent call, distinct from configSchema.
	InputSchema jsontext.Value `json:"inputSchema,omitzero" swaggertype:"object"`
	// ReadOnly indicates whether the tool is read-only, as determined by implementation and configuration.
	ReadOnly bool `json:"readOnly" binding:"required"`
	// ManagementOnly indicates whether only trusted management entry points may use the tool.
	ManagementOnly bool `json:"managementOnly" binding:"required"`
	// ChatDirect marks the fixed tools declared on every Chat turn; Chat reaches all others through search and call.
	ChatDirect bool `json:"chatDirect,omitempty"`
	// TimeoutSeconds is the time limit per call.
	TimeoutSeconds int64 `json:"timeoutSeconds" binding:"required"`
}

// ToolsResp lists configured instances.
type ToolsResp struct {
	// Pagination describes available paging directions; cursors are omitted for directions with no more records.
	Pagination PaginationResp `json:"pagination" binding:"required"`
	// Items paginates built-in and configured tools together, excluding templates.
	Items []ToolResp `json:"items" binding:"required"`
}

// CreateToolReq creates a named instance from a template.
type CreateToolReq struct {
	// ID is the globally unique semantic name.
	ID string `json:"id" binding:"required"`
	// Template is a registered configuration template.
	Template string `json:"template" binding:"required"`
	// Name is an optional display name; omission uses ID.
	Name string `json:"name"`
	// Description describes the instance's purpose.
	Description string `json:"description"`
	// Config is an object conforming to the template's ConfigSchema.
	Config jsontext.Value `json:"config" swaggertype:"object" binding:"required"`
}

// UpdateToolReq preserves omitted fields; supplying Config replaces only this instance's configuration.
type UpdateToolReq struct {
	// Name is a nonempty display name.
	Name *string `json:"name"`
	// Description is the purpose description and can be cleared.
	Description *string `json:"description"`
	// Config is the complete new configuration object; null is rejected.
	Config *jsontext.Value `json:"config" swaggertype:"object"`
}

// AIResourceURI is a semantic resource path.
type AIResourceURI struct {
	// ID is the resource's semantic name.
	ID string `uri:"id" binding:"required"`
}

// ToolTemplateResp is a read-only configuration template and cannot be executed directly.
type ToolTemplateResp struct {
	// ID is the template ID used in the template field when creating a tool.
	ID string `json:"id" binding:"required"`
	// Name is the display name.
	Name string `json:"name" binding:"required"`
	// Description describes the template's purpose.
	Description string `json:"description" binding:"required"`
	// ConfigSchema is the JSON Schema to follow when creating or updating a tool's config.
	ConfigSchema jsontext.Value `json:"configSchema" binding:"required" swaggertype:"object"`
}

// ToolTemplatesResp is the configurable template catalog, excluding built-in tools without configuration.
type ToolTemplatesResp struct {
	// Items contains templates available for creating tools.
	Items []ToolTemplateResp `json:"items" binding:"required"`
}
