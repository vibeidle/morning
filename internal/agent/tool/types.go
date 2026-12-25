package tool

import (
	"encoding/json/jsontext"

	"github.com/vibeidle/morning/internal/llm"
)

// ToolDefinition contains implementation metadata registered in code; it belongs to agent/tool and is not a database table.
type ToolDefinition struct {
	// Kind is function (also the zero value) or custom raw text.
	Kind string `json:"kind,omitempty"`

	// Format constrains model-generated custom input; the registered parser remains authoritative.
	Format *llm.ToolFormat `json:"format,omitempty"`

	// ID is the implementation's semantic ID, such as search_messages or httptool.
	ID string `json:"id"`

	// Domain is the stable display grouping key for a built-in capability.
	Domain string `json:"domain,omitempty"`

	// Name is the display name.
	Name string `json:"name"`

	// Description describes the capability's purpose.
	Description string `json:"description"`

	// Tags are extra discovery keywords such as synonyms; they grant nothing.
	Tags []string `json:"tags,omitempty"`

	// ManagementOnly permits only trusted Chat requests; the built-in implementation declares it, and ordinary tasks cannot call it even when listed in ToolIDs.
	ManagementOnly bool `json:"managementOnly"`

	// RequiresConfig requires a configured instance when true; when false, the tool can be selected directly by ID.
	RequiresConfig bool `json:"requiresConfig"`

	// ConfigSchema is the installation configuration JSON Schema; it is empty when no configuration is required.
	ConfigSchema jsontext.Value `json:"configSchema"`

	// InputSchema is the default call argument schema; templates can derive an instance schema from validated Config.
	InputSchema jsontext.Value `json:"inputSchema"`

	// ReadOnly reports whether a built-in capability is read-only; templates determine the instance category from valid Config, never from model call arguments.
	ReadOnly bool `json:"readOnly"`

	// TimeoutSeconds is the default per-call limit; it must be positive and is bounded by the remaining Run time.
	TimeoutSeconds int64 `json:"timeoutSeconds"`
}

// HTTPToolConfig configures the httptool template without extending all Tool values.
type HTTPToolConfig struct {
	// URL is the fixed HTTP(S) address.
	URL string `json:"url"`

	// Method is the fixed HTTP method.
	Method string `json:"method"`

	// Headers is an array of non-sensitive request headers.
	Headers []llm.Header `json:"headers"`

	// CredentialRef references authentication and may be empty when unnecessary; the host limits allowed references.
	CredentialRef string `json:"credentialRef"`

	// InputSchema is the call argument JSON Schema accepted by this endpoint; configure it once, then tasks select the tool directly.
	InputSchema jsontext.Value `json:"inputSchema"`

	// ReadOnly reports whether the endpoint is read-only; POST/GET alone cannot express all business semantics.
	ReadOnly bool `json:"readOnly"`

	// TimeoutSeconds is the per-call limit; 0 uses the template default.
	TimeoutSeconds int64 `json:"timeoutSeconds"`
}

// ResolvedTool is the complete tool value for one execution and belongs to agent/tool.
type ResolvedTool struct {
	// Kind is function (also the zero value) or custom raw text.
	Kind string `json:"kind,omitempty"`

	// Format is the custom input format sent to the model.
	Format *llm.ToolFormat `json:"format,omitempty"`

	// ID is the semantic ToolID actually executed.
	ID string `json:"id"`

	// DefinitionID identifies the registered implementation; for ordinary built-in tools, it equals ID.
	DefinitionID string `json:"definitionID"`

	// Name is the instance display name.
	Name string `json:"name"`

	// Description is the effective purpose description for this call.
	Description string `json:"description"`

	// InputSchema is the final argument structure derived from the template and Config.
	InputSchema   jsontext.Value `json:"inputSchema"`
	DisplaySchema jsontext.Value `json:"-"`

	// Config is frozen configuration; it is empty for ordinary built-in tools and contains no raw credentials.
	Config jsontext.Value `json:"config,omitempty"`

	// ManagementOnly is determined by the registered implementation; calls still require a trusted entry point and current user authorization, never model arguments.
	ManagementOnly bool `json:"managementOnly"`

	// ReadOnly is the tool's effect category for this call.
	ReadOnly bool `json:"readOnly"`

	// TimeoutSeconds is the per-call limit. Installed functions inherit the caller's deadline; outside a Run a root without one gets 120 seconds.
	TimeoutSeconds int64 `json:"timeoutSeconds"`
}

func (t ResolvedTool) ModelParameters() jsontext.Value {
	if len(t.DisplaySchema) > 0 {
		return t.DisplaySchema
	}
	return t.InputSchema
}
