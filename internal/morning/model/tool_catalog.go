package model

import (
	"encoding/json/jsontext"
	"slices"
	"strings"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
)

// HostToolNamespace reports a script host namespace; plugin packages cannot use it.
func HostToolNamespace(name string) bool {
	return base.HostToolNamespace(name)
}

// HostToolName reports an operation the script host serves itself rather than through the catalog.
func HostToolName(name string) bool {
	switch name {
	case "llm.generate", "agent.run", "text.markdownLinks", "text.fold", "schema.validate", "table.outputSchema", "run.start",
		"exec.start", "exec.wait", "exec.kill", "exec.list", "exec.startService", "exec.stopService", "exec.listServices",
		"views.post", "http.fetch", "kv.get", "kv.list", "kv.set", "kv.patch", "kv.delete", "events.emit", "events.list", "system.notify":
		return true
	}
	return false
}

func PluginToolName(name string) bool {
	return strings.Contains(name, ".") && !ReservedPackageNamespace(name)
}

// BuiltinDomains lists the built-in catalog domains in capability-map order; each built-in tool is <domain>.<action>.
var BuiltinDomains = base.BuiltinDomains

// DirectTools are the frozen first-turn tools; they are the only built-in names without a domain.
var DirectTools = []string{"search", "call", "execute", "ask_user"}

// BuiltinToolNamespace reports a dotted built-in catalog tool such as doc.edit, reached through call({name}).
func BuiltinToolNamespace(name string) bool {
	segment, action, ok := strings.Cut(name, ".")
	return ok && action != "" && slices.Contains(BuiltinDomains, segment)
}

// ReservedPackageNamespace reports a first segment no plugin package may use, so <package>.<function> never shadows a host or built-in name.
func ReservedPackageNamespace(name string) bool {
	return base.ReservedPackageNamespace(name)
}

// CatalogTool describes a callable function without granting authority to execute it.
type CatalogTool struct {
	// Name is the semantic name; Channel extension tools keep their source name and set Channel.
	Name string `json:"name"`
	// Channel identifies the online Channel declaring an extension tool; call it with call({channel, name}).
	Channel string `json:"channel,omitempty"`
	Source  string `json:"source"`
	Builtin bool   `json:"builtin"`
	// Domain is the discovery grouping: a builtin domain, the plugin package, or channel.
	Domain string `json:"domain,omitempty"`
	// Description explains the operation.
	Description string `json:"description"`
	// Tags are extra discovery keywords such as synonyms.
	Tags       []string `json:"tags,omitempty"`
	ChatEntry  string   `json:"chatEntry,omitempty"`
	OutputKind string   `json:"outputKind,omitempty"`
	// InputKind is json for function objects or raw for custom text.
	InputKind string `json:"inputKind"`
	// Format describes raw input when InputKind is raw.
	Format *llm.ToolFormat `json:"format,omitempty"`
	// InputSchema validates the argument object.
	InputSchema jsontext.Value `json:"inputSchema,omitzero"`
	// ReadOnly is the current target declaration's effect category.
	ReadOnly bool `json:"readOnly"`
	// OutputSchema is the declared result shape, omitted when the implementation declares none.
	OutputSchema jsontext.Value `json:"outputSchema,omitempty"`
}

// ToolQuery selects catalog entries: exact names, or keywords narrowed by domain, effect kind and Channel.
type ToolQuery struct {
	// Names lists 1 to 5 exact names whose complete declarations are returned.
	Names []string `json:"names,omitempty"`
	// Q holds 1 to 8 keywords matched against names, tags and descriptions.
	Q string `json:"q,omitempty"`
	// Domain keeps only entries of one discovery domain.
	Domain string `json:"domain,omitempty"`
	// Kind keeps read or write entries.
	Kind string `json:"kind,omitempty"`
	// Channel keeps the extension tools of one Channel, by ID, alias or name.
	Channel string `json:"channel,omitempty"`
}

// ToolSummary is a one-line pointer to a lower-ranked match; fetch its schema with names.
type ToolSummary struct {
	Name     string `json:"name"`
	Channel  string `json:"channel,omitempty"`
	ReadOnly bool   `json:"readOnly"`
	Summary  string `json:"summary"`
}

// ToolSearch contains bounded discovery results; callers narrow the query when truncated.
type ToolSearch struct {
	// Items contains the complete declarations of at most 5 best matches.
	Items []CatalogTool `json:"items"`
	// More summarizes matches 6 to 20 in rank order.
	More []ToolSummary `json:"more,omitempty"`
	// Missing lists requested names that are absent, offline or unauthorized.
	Missing []string `json:"missing,omitempty"`
	// Truncated indicates matches beyond the 20th.
	Truncated bool `json:"truncated"`
}

// CapabilityMap is the schema-free list of dynamic capabilities a Chat session freezes into its instructions.
type CapabilityMap struct {
	Plugins  []CapabilityPlugin  `json:"plugins"`
	Channels []CapabilityChannel `json:"channels"`
	MCP      []CapabilityMCP     `json:"mcp,omitempty"`
}

// CapabilityPlugin is an installed function offered as a Chat entry.
type CapabilityPlugin struct {
	Name    string `json:"name"`
	Purpose string `json:"purpose"`
}

// CapabilityChannel is an online Channel and the extension tools it declares.
type CapabilityChannel struct {
	ID    string   `json:"id"`
	Name  string   `json:"name,omitempty"`
	Tools []string `json:"tools"`
}

// CapabilityMCP summarizes a visible external MCP Server and its caller-accessible tool count.
type CapabilityMCP struct {
	Slug         string `json:"slug"`
	Name         string `json:"name"`
	ToolCount    int    `json:"toolCount"`
	HasResources bool   `json:"hasResources,omitempty"`
	Summary      string `json:"summary,omitempty"`
}
