package model

import "github.com/vibeidle/morning/internal/llm"

// ProviderInput contains all writable provider fields; nil APIKey preserves the current value, and an empty string clears it.
type ProviderInput struct {
	// Name is the display name.
	Name string
	// Preset is the provider preset, which determines the protocol.
	Preset string
	// BaseURL is the upstream base URL.
	BaseURL string
	// APIKey is the new key; nil preserves the current value.
	APIKey *string
	// Compat contains protocol compatibility options.
	Compat llm.Compat
	// Disabled is the disabled state.
	Disabled bool
	// Weight is the automatic routing weight.
	Weight int64
	// Headers contains the complete non-sensitive request headers.
	Headers []llm.Header
	// Models contains the complete model declarations.
	Models []llm.ModelConfig
}

// ProviderUpdate is a partial provider update; nil preserves the current value, and provided arrays replace the whole array.
type ProviderUpdate struct {
	// Name is the display name.
	Name *string
	// Preset is the provider preset.
	Preset *string
	// BaseURL is the upstream base URL.
	BaseURL *string
	// APIKey is the new key; an empty string clears it.
	APIKey *string
	// Compat contains the complete compatibility options.
	Compat *llm.Compat
	// Disabled is the disabled state.
	Disabled *bool
	// Weight is the automatic routing weight.
	Weight *int64
	// Headers contains the complete non-sensitive request headers.
	Headers *[]llm.Header
	// Models contains the complete model declarations.
	Models *[]llm.ModelConfig
}

// DiscoveryInput selects a saved provider or an unsaved form; form fields override saved values.
type DiscoveryInput struct {
	// ProviderID identifies a saved provider; empty uses only the form.
	ProviderID string
	// Preset is the form preset, or "auto" to detect the provider protocol from BaseURL and APIKey.
	Preset string
	// BaseURL is the form URL.
	BaseURL string
	// APIKey is the form key; nil uses the saved value.
	APIKey *string
	// LocalMagpie probes the fixed local Magpie gateway (http://127.0.0.1:3425/v1) without credentials.
	LocalMagpie bool
	// Models contains the form's current models; nil uses the saved value.
	Models *[]llm.ModelConfig
}

// AvailableModel aggregates configured models; it does not indicate upstream health.
type AvailableModel struct {
	// Info is built-in information; see Providers for each provider's effective capabilities.
	Info llm.ModelInfo `json:"info"`

	// Providers contains each provider's effective capabilities and local configuration state.
	Providers []ModelConnection `json:"providers"`
}

// ModelConnection describes a logical model's effective capabilities on one provider.
type ModelConnection struct {
	// ProviderID is the provider reference name.
	ProviderID string `json:"providerID"`

	// ProviderName is the provider display name.
	ProviderName string `json:"providerName"`

	// Disabled reports whether it is disabled.
	Disabled bool `json:"disabled"`

	// Weight is the automatic routing weight.
	Weight int64 `json:"weight"`

	// Info contains this provider's effective capabilities.
	Info llm.ModelInfo `json:"info"`
}

// ModelCheck is the result of an actual call; it does not create a Run or modify configuration.
type ModelCheck struct {
	// ModelID is the requested model.
	ModelID string `json:"modelID"`

	// ProviderID is the provider actually tested.
	ProviderID string `json:"providerID"`

	// Success reports whether this minimal call succeeded.
	Success bool `json:"success"`

	// DurationMilliseconds is the duration of this call.
	DurationMilliseconds int64 `json:"durationMilliseconds"`

	// Error is safe error information; raw upstream text is not returned.
	Error string `json:"error,omitempty"`
}

// DiscoveredModel is an upstream model and its status in local configuration.
type DiscoveredModel struct {
	// Upstream is the model returned by the upstream provider.
	Upstream llm.UpstreamModel
	// Status is new when unconfigured or existing when configured.
	Status string
	// Model is the suggested model declaration: the current declaration if configured, otherwise filled from built-in information.
	Model llm.ModelConfig
	// Known reports whether a matching model was found in built-in information.
	Known bool
	// Info contains the suggested declaration's effective capabilities.
	Info llm.ModelInfo
}

// ModelSelectOptions configures model selection with optional provider pinning, capability requirements, and execution preferences.
type ModelSelectOptions struct {
	// Ref is the logical model ID or explicit provider/model reference; empty uses the instance default.
	Ref string
	// PinnedProvider prefers this provider ID when it still satisfies Ref and Needs, without advancing weighted routing state.
	PinnedProvider string
	// Needs constrains candidate models by kind, tool calling, or input modality.
	Needs llm.Requirements
	// Preferences applies optional reasoning and fast-mode adaptations after candidate selection.
	Preferences llm.ExecutionPreferences
}

// Discovery compares an upstream model list with local configuration.
type Discovery struct {
	// DetectedPreset is the preset resolved or auto-detected for this discovery.
	DetectedPreset string
	// DetectedBaseURL is the normalized base URL used for this discovery.
	DetectedBaseURL string
	// Models contains upstream models sorted by ID.
	Models []DiscoveredModel
	// Removed contains configured model declarations absent from the upstream list.
	Removed []llm.ModelConfig
}
