package http

import "encoding/json/jsontext"

// CatalogToolResp is a semantic function declaration, never a permission grant.
type CatalogToolResp struct {
	// Name identifies the function; a Channel extension tool keeps its source name.
	Name string `json:"name"`
	// Channel is the Channel ID declaring an extension tool; pass it to call.
	Channel string `json:"channel,omitempty"`
	// Source identifies the declaring package, Channel ID, or builtin/configured registry.
	Source string `json:"source" binding:"required"`
	// Builtin marks capabilities supplied by the application.
	Builtin bool `json:"builtin"`
	// Domain is the discovery grouping: a builtin domain, the plugin package, or channel.
	Domain string `json:"domain,omitempty"`
	// Description describes the operation.
	Description string `json:"description"`
	// Tags are extra discovery keywords such as synonyms.
	Tags []string `json:"tags,omitempty"`
	// ChatEntry is the optional purpose offered on a Chat turn.
	ChatEntry string `json:"chatEntry,omitempty"`
	// OutputKind is a discovery hint, not proof of a write.
	OutputKind string `json:"outputKind,omitempty" enums:"value,run,report,table"`
	// InputKind is json for function objects or raw for custom text.
	InputKind string `json:"inputKind" enums:"json,raw"`
	// Format describes raw input when InputKind is raw.
	Format *ToolFormatResp `json:"format,omitempty"`
	// InputSchema validates the argument object.
	InputSchema jsontext.Value `json:"inputSchema,omitzero" swaggertype:"object"`
	// ReadOnly indicates the absence of target side effects.
	ReadOnly bool `json:"readOnly"`
	// OutputSchema is omitted when the target has not declared a result schema.
	OutputSchema jsontext.Value `json:"outputSchema,omitempty" swaggertype:"object"`
}

// ToolSummaryResp is a one-line pointer to a lower-ranked match.
type ToolSummaryResp struct {
	// Name identifies the function.
	Name string `json:"name" binding:"required"`
	// Channel is set for a Channel extension tool.
	Channel string `json:"channel,omitempty"`
	// ReadOnly indicates the absence of target side effects.
	ReadOnly bool `json:"readOnly"`
	// Summary is the first sentence of the description.
	Summary string `json:"summary" binding:"required"`
}

// ToolSearchResp is a bounded catalog result.
type ToolSearchResp struct {
	// Items contains the complete declarations of at most 5 best matches or the requested names.
	Items []CatalogToolResp `json:"items"`
	// More summarizes matches 6 to 20 in rank order.
	More []ToolSummaryResp `json:"more"`
	// Missing lists requested names that are absent, offline or unauthorized.
	Missing []string `json:"missing,omitempty"`
	// Truncated means the query must be narrowed to see additional matches.
	Truncated bool `json:"truncated"`
}

// CallFunctionReq supplies only a target name and its arguments, never caller authority.
type CallFunctionReq struct {
	// RequestKey correlates redelivery of an installed function that explicitly starts a Run.
	RequestKey string `json:"requestKey,omitempty"`
	// Name is the discovered semantic name, or the source tool name when Channel is set.
	Name string `json:"name" binding:"required"`
	// Channel selects a Channel extension tool by Channel ID, alias or name.
	Channel string `json:"channel,omitempty"`
	// Args is a function argument object or a JSON string carrying exact raw input, validated by the target.
	Args jsontext.Value `json:"args" binding:"required" swaggertype:"object" extensions:"x-json-value"`
}

// CallFunctionResp retains the target's exact output, including partial output on failure.
type CallFunctionResp struct {
	// Output is target text or serialized JSON, identical to the Agent-visible tool result before budget truncation.
	Output string `json:"output"`
}
