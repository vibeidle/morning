package http

import (
	"encoding/json/jsontext"
	"slices"
	"time"

	"github.com/vibeidle/morning/internal/morning/mcpclient"
	"github.com/vibeidle/morning/internal/morning/model"
)

// MCPServerURI identifies an MCP server resource in the request path.
type MCPServerURI struct {
	// ID is the MCP server TypeID with the mcp_ prefix.
	ID string `uri:"id" binding:"required"`
}

// MCPToolResp describes one discovered upstream MCP tool and, for saved servers, its effective and override availability modes.
type MCPToolResp struct {
	// Name is the exact upstream wire tool name.
	Name string `json:"name" binding:"required"`
	// Title is an optional human-readable display title.
	Title string `json:"title,omitempty"`
	// Description summarizes what the upstream tool does.
	Description string `json:"description,omitempty"`
	// InputSchema is the normalized JSON Schema object describing the tool arguments.
	InputSchema jsontext.Value `json:"inputSchema,omitzero" swaggertype:"object"`
	// OutputSchema is the optional JSON Schema object describing structured tool output.
	OutputSchema jsontext.Value `json:"outputSchema,omitempty" swaggertype:"object"`
	// ReadOnlyHint is the upstream informational read-only annotation, if declared.
	ReadOnlyHint *bool `json:"readOnlyHint,omitempty"`
	// EffectiveMode is the resolved availability mode after applying the server mode and any per-tool override.
	EffectiveMode string `json:"effectiveMode,omitempty" enums:"disabled,enabled,on_demand"`
	// OverrideMode is the explicit per-tool override when set; empty means inherited from the server mode.
	OverrideMode string `json:"overrideMode,omitempty" enums:"disabled,enabled,on_demand"`
}

// MCPResourceResp describes one cached static resource exposed by an MCP server.
type MCPResourceResp struct {
	// URI is the resource URI advertised by the MCP server.
	URI string `json:"uri" binding:"required"`
	// Name is the machine-readable resource name.
	Name string `json:"name" binding:"required"`
	// Title is an optional human-readable display title.
	Title string `json:"title,omitempty"`
	// Description summarizes what the resource contains.
	Description string `json:"description,omitempty"`
	// MIMEType is the optional media type advertised by the MCP server.
	MIMEType string `json:"mimeType,omitempty"`
}

// MCPResourceTemplateResp describes one cached RFC 6570 resource template exposed by an MCP server.
type MCPResourceTemplateResp struct {
	// URITemplate is the RFC 6570 URI template advertised by the MCP server.
	URITemplate string `json:"uriTemplate" binding:"required"`
	// Name is the machine-readable template name.
	Name string `json:"name" binding:"required"`
	// Title is an optional human-readable display title.
	Title string `json:"title,omitempty"`
	// Description summarizes what the resource template resolves to.
	Description string `json:"description,omitempty"`
	// MIMEType is the optional media type advertised by the MCP server.
	MIMEType string `json:"mimeType,omitempty"`
}

// MCPBindingReferenceResp summarizes one Bot or Automation referencing an MCP server.
type MCPBindingReferenceResp struct {
	// ID is the referencing Bot or Automation ID.
	ID string `json:"id" binding:"required"`
	// Name is the display name of the referencing Bot or Automation.
	Name string `json:"name" binding:"required"`
	// AllTools reports whether the binding grants access to all on_demand tools and resources on the server.
	AllTools bool `json:"allTools,omitempty"`
	// Tools lists the explicitly bound upstream tool names when allTools is false.
	Tools []string `json:"tools,omitempty"`
}

// MCPServerResp is the sanitized summary of one configured MCP server returned in list responses.
type MCPServerResp struct {
	// ID is the server-generated MCP server TypeID with the mcp_ prefix.
	ID string `json:"id" binding:"required"`
	// Slug is the unique immutable server identifier used in canonical tool names (mcp.<slug>.<tool>).
	Slug string `json:"slug" binding:"required"`
	// Name is the human-readable display name.
	Name string `json:"name" binding:"required"`
	// Description summarizes the server's purpose.
	Description string `json:"description"`
	// URL is the Streamable HTTP endpoint URL.
	URL string `json:"url" binding:"required"`
	// Mode is the server-level default availability mode; disabled overrides all per-tool overrides.
	Mode string `json:"mode" binding:"required" enums:"disabled,enabled,on_demand"`
	// Headers contains the configured static HTTP headers with values masked.
	Headers map[string]string `json:"headers" binding:"required"`
	// TimeoutSeconds is the per-call idle/no-progress timeout in seconds.
	TimeoutSeconds int64 `json:"timeoutSeconds" binding:"required"`
	// ConfigVersion increments on every configuration mutation to guard asynchronous snapshot commits.
	ConfigVersion int64 `json:"configVersion" binding:"required"`
	// ProtocolVersion is the negotiated MCP protocol version from the last successful sync.
	ProtocolVersion string `json:"protocolVersion,omitempty"`
	// ServerName is the upstream server implementation name from the last successful sync.
	ServerName string `json:"serverName,omitempty"`
	// ServerVersion is the upstream server implementation version from the last successful sync.
	ServerVersion string `json:"serverVersion,omitempty"`
	// ToolCount is the number of cached tools in the last synced snapshot.
	ToolCount int `json:"toolCount" binding:"required"`
	// OnDemandToolCount is the number of cached tools whose effective mode is currently on_demand.
	OnDemandToolCount int `json:"onDemandToolCount" binding:"required"`
	// ToolOverrideCount is the number of persisted per-tool mode overrides.
	ToolOverrideCount int `json:"toolOverrideCount" binding:"required"`
	// ResourceCount is the number of cached static resources in the last synced snapshot.
	ResourceCount int `json:"resourceCount" binding:"required"`
	// ResourceTemplateCount is the number of cached resource templates in the last synced snapshot.
	ResourceTemplateCount int `json:"resourceTemplateCount" binding:"required"`
	// ResourcesSupported reports whether the upstream server advertised MCP resources capability.
	ResourcesSupported bool `json:"resourcesSupported" binding:"required"`
	// ReferenceCount is the total number of Bots and Automations binding this server.
	ReferenceCount int `json:"referenceCount" binding:"required"`
	// SnapshotWarnings lists non-fatal truncation or degradation notices recorded during the last successful sync.
	SnapshotWarnings []string `json:"snapshotWarnings,omitempty"`
	// LastError records the redacted error message from the last failed sync, cleared on successful sync.
	LastError string `json:"lastError,omitempty"`
	// LastSyncedAt is the timestamp of the last successful snapshot sync, omitted if never synced.
	LastSyncedAt time.Time `json:"lastSyncedAt,omitzero" format:"date-time"`
	// CreatedAt is the creation time in the server's local time zone.
	CreatedAt time.Time `json:"createdAt" binding:"required" format:"date-time"`
	// UpdatedAt is the latest modification time in the server's local time zone.
	UpdatedAt time.Time `json:"updatedAt" binding:"required" format:"date-time"`
}

// MCPServersResp lists configured MCP servers.
type MCPServersResp struct {
	// Items contains all configured MCP servers.
	Items []MCPServerResp `json:"items" binding:"required"`
}

// MCPServerDetailResp is the full sanitized detail view of one MCP server, including raw toolModes,
// discovered tools/resources/templates, instructions, and referencing Bots and Automations.
type MCPServerDetailResp struct {
	// ID is the server-generated MCP server TypeID with the mcp_ prefix.
	ID string `json:"id" binding:"required"`
	// Slug is the unique immutable server identifier used in canonical tool names (mcp.<slug>.<tool>).
	Slug string `json:"slug" binding:"required"`
	// Name is the human-readable display name.
	Name string `json:"name" binding:"required"`
	// Description summarizes the server's purpose.
	Description string `json:"description"`
	// URL is the Streamable HTTP endpoint URL.
	URL string `json:"url" binding:"required"`
	// Mode is the server-level default availability mode; disabled overrides all per-tool overrides.
	Mode string `json:"mode" binding:"required" enums:"disabled,enabled,on_demand"`
	// Headers contains the configured static HTTP headers with values masked.
	Headers map[string]string `json:"headers" binding:"required"`
	// TimeoutSeconds is the per-call idle/no-progress timeout in seconds.
	TimeoutSeconds int64 `json:"timeoutSeconds" binding:"required"`
	// ConfigVersion increments on every configuration mutation to guard asynchronous snapshot commits.
	ConfigVersion int64 `json:"configVersion" binding:"required"`
	// ProtocolVersion is the negotiated MCP protocol version from the last successful sync.
	ProtocolVersion string `json:"protocolVersion,omitempty"`
	// ServerName is the upstream server implementation name from the last successful sync.
	ServerName string `json:"serverName,omitempty"`
	// ServerVersion is the upstream server implementation version from the last successful sync.
	ServerVersion string `json:"serverVersion,omitempty"`
	// ToolCount is the number of cached tools in the last synced snapshot.
	ToolCount int `json:"toolCount" binding:"required"`
	// OnDemandToolCount is the number of cached tools whose effective mode is currently on_demand.
	OnDemandToolCount int `json:"onDemandToolCount" binding:"required"`
	// ToolOverrideCount is the number of persisted per-tool mode overrides.
	ToolOverrideCount int `json:"toolOverrideCount" binding:"required"`
	// ResourceCount is the number of cached static resources in the last synced snapshot.
	ResourceCount int `json:"resourceCount" binding:"required"`
	// ResourceTemplateCount is the number of cached resource templates in the last synced snapshot.
	ResourceTemplateCount int `json:"resourceTemplateCount" binding:"required"`
	// ResourcesSupported reports whether the upstream server advertised MCP resources capability.
	ResourcesSupported bool `json:"resourcesSupported" binding:"required"`
	// ReferenceCount is the total number of Bots and Automations binding this server.
	ReferenceCount int `json:"referenceCount" binding:"required"`
	// SnapshotWarnings lists non-fatal truncation or degradation notices recorded during the last successful sync.
	SnapshotWarnings []string `json:"snapshotWarnings,omitempty"`
	// LastError records the redacted error message from the last failed sync, cleared on successful sync.
	LastError string `json:"lastError,omitempty"`
	// LastSyncedAt is the timestamp of the last successful snapshot sync, omitted if never synced.
	LastSyncedAt time.Time `json:"lastSyncedAt,omitzero" format:"date-time"`
	// CreatedAt is the creation time in the server's local time zone.
	CreatedAt time.Time `json:"createdAt" binding:"required" format:"date-time"`
	// UpdatedAt is the latest modification time in the server's local time zone.
	UpdatedAt time.Time `json:"updatedAt" binding:"required" format:"date-time"`
	// ToolModes is the raw persisted per-tool mode override map (absent key means inherit from server mode).
	ToolModes map[string]string `json:"toolModes" binding:"required"`
	// Instructions is the server instructions string from the last successful sync (truncated to 4 KiB).
	Instructions string `json:"instructions,omitempty"`
	// Tools lists all cached upstream tools along with their effective and override modes.
	Tools []MCPToolResp `json:"tools" binding:"required"`
	// Resources lists all cached static resources (excluding ui:// URIs).
	Resources []MCPResourceResp `json:"resources" binding:"required"`
	// ResourceTemplates lists all cached RFC 6570 resource templates.
	ResourceTemplates []MCPResourceTemplateResp `json:"resourceTemplates" binding:"required"`
	// Bots lists Bots currently referencing this MCP server.
	Bots []MCPBindingReferenceResp `json:"bots" binding:"required"`
	// Automations lists Automations currently referencing this MCP server.
	Automations []MCPBindingReferenceResp `json:"automations" binding:"required"`
}

// CreateMCPServerReq creates a new Streamable HTTP MCP server configuration.
type CreateMCPServerReq struct {
	// Slug is the globally unique immutable identifier (1-32 chars: lowercase letters, digits, _, -).
	Slug string `json:"slug" binding:"required"`
	// Name is the human-readable display name.
	Name string `json:"name" binding:"required"`
	// Description optionally summarizes the server's purpose.
	Description string `json:"description,omitempty"`
	// URL is the Streamable HTTP endpoint URL (http or https without userinfo).
	URL string `json:"url" binding:"required"`
	// Mode is the default availability mode (defaults to on_demand when omitted).
	Mode string `json:"mode,omitempty" enums:"disabled,enabled,on_demand"`
	// ToolModes optionally configures per-tool mode overrides (values: disabled, enabled, on_demand).
	ToolModes map[string]string `json:"toolModes,omitempty"`
	// Headers optionally configures static HTTP headers sent with every MCP request.
	Headers map[string]string `json:"headers,omitempty"`
	// TimeoutSeconds optionally configures the per-call idle/no-progress timeout (5-600, defaults to 60).
	TimeoutSeconds int64 `json:"timeoutSeconds,omitempty"`
	// Sync triggers an initial snapshot sync right after creation when true or omitted (default true).
	Sync *bool `json:"sync,omitempty"`
}

// UpdateMCPServerReq partially updates an MCP server; omitted top-level fields remain unchanged and null is rejected.
type UpdateMCPServerReq struct {
	// Name optionally updates the human-readable display name.
	Name *string `json:"name,omitempty"`
	// Description optionally updates the server description.
	Description *string `json:"description,omitempty"`
	// URL optionally updates the Streamable HTTP URL (clears cached snapshot and requires re-entering masked headers).
	URL *string `json:"url,omitempty"`
	// Mode optionally updates the default availability mode.
	Mode *string `json:"mode,omitempty" enums:"disabled,enabled,on_demand"`
	// ToolModes optionally replaces the complete per-tool override map (omitted keys revert to inherit).
	ToolModes *map[string]string `json:"toolModes,omitempty"`
	// Headers optionally replaces the complete static HTTP header map (matching masked values preserve originals unless url changed).
	Headers *map[string]string `json:"headers,omitempty"`
	// TimeoutSeconds optionally updates the per-call idle/no-progress timeout (5-600).
	TimeoutSeconds *int64 `json:"timeoutSeconds,omitempty"`
}

// MCPServerDeleteConflictResp lists Bots and Automations referencing an MCP server when deletion is blocked without force=true.
type MCPServerDeleteConflictResp struct {
	// BotIDs lists referencing Bot IDs.
	BotIDs []string `json:"botIDs" binding:"required"`
	// AutomationIDs lists referencing Automation IDs.
	AutomationIDs []string `json:"automationIDs" binding:"required"`
	// Bots lists referencing Bots with names and binding scopes.
	Bots []MCPBindingReferenceResp `json:"bots" binding:"required"`
	// Automations lists referencing Automations with names and binding scopes.
	Automations []MCPBindingReferenceResp `json:"automations" binding:"required"`
}

// ProbeMCPServerReq tests connectivity against an unsaved configuration or an existing server with optional overlaid overrides.
type ProbeMCPServerReq struct {
	// ID optionally selects an existing MCP server whose stored URL, headers, and timeout serve as defaults.
	ID string `json:"id,omitempty"`
	// Name is accepted and ignored during stateless probing (never mutates the stored server name or snapshot).
	Name *string `json:"name,omitempty"`
	// URL is the Streamable HTTP endpoint URL to probe (required when id is omitted).
	URL *string `json:"url,omitempty"`
	// Headers optionally overrides static HTTP headers (follows the same mask-preservation and URL-change rules as PUT).
	Headers *map[string]string `json:"headers,omitempty"`
	// TimeoutSeconds optionally overrides the timeout in seconds (5-600).
	TimeoutSeconds *int64 `json:"timeoutSeconds,omitempty"`
}

// ProbeMCPServerResp reports the stateless MCP connectivity probe result and discovered capabilities.
type ProbeMCPServerResp struct {
	// OK reports whether the MCP handshake and tool discovery succeeded.
	OK bool `json:"ok" binding:"required"`
	// ProtocolVersion is the negotiated MCP protocol version.
	ProtocolVersion string `json:"protocolVersion,omitempty"`
	// ServerName is the upstream server implementation name.
	ServerName string `json:"serverName,omitempty"`
	// ServerVersion is the upstream server implementation version.
	ServerVersion string `json:"serverVersion,omitempty"`
	// Instructions is the server instructions string (truncated to 4 KiB).
	Instructions string `json:"instructions,omitempty"`
	// ResourcesSupported reports whether the upstream server advertised MCP resources capability.
	ResourcesSupported bool `json:"resourcesSupported" binding:"required"`
	// Tools lists the discovered upstream tools.
	Tools []MCPToolResp `json:"tools" binding:"required"`
	// Resources lists the discovered static resources (excluding ui:// URIs).
	Resources []MCPResourceResp `json:"resources" binding:"required"`
	// ResourceTemplates lists the discovered RFC 6570 resource templates.
	ResourceTemplates []MCPResourceTemplateResp `json:"resourceTemplates" binding:"required"`
	// Warnings lists non-fatal truncation or degradation notices collected during probing.
	Warnings []string `json:"warnings,omitempty"`
	// LatencyMs is the total probe duration in milliseconds.
	LatencyMs int64 `json:"latencyMs" binding:"required"`
	// Error contains the redacted failure description when ok is false.
	Error string `json:"error,omitempty"`
}

// ReadMCPResourceReq requests a bounded admin preview of one resource URI on an enabled MCP server.
type ReadMCPResourceReq struct {
	// URI is the resource URI to read (expanded from a template when previewing a resource template; ui:// is rejected).
	URI string `json:"uri" binding:"required"`
}

// MCPResourcePreviewItemResp describes one content item returned by an MCP resource read preview.
type MCPResourcePreviewItemResp struct {
	// URI is the content item URI returned by the upstream server.
	URI string `json:"uri" binding:"required"`
	// MIMEType is the optional media type of this content item.
	MIMEType string `json:"mimeType,omitempty"`
	// Kind is "text" for UTF-8 text items or "binary" for binary blobs (raw base64 is never returned).
	Kind string `json:"kind" binding:"required" enums:"text,binary"`
	// Text contains the bounded UTF-8 text preview when kind is "text".
	Text string `json:"text,omitempty"`
	// Truncated reports whether this text item was truncated to fit the 200 KiB total response budget.
	Truncated bool `json:"truncated,omitempty"`
	// TruncatedBytes reports how many bytes were omitted from this item when truncated is true.
	TruncatedBytes int `json:"truncatedBytes,omitempty"`
	// SizeBytes is the full byte length of the underlying text or decoded binary blob.
	SizeBytes int64 `json:"sizeBytes" binding:"required"`
}

// ReadMCPResourceResp returns the bounded admin preview of one MCP resource URI.
type ReadMCPResourceResp struct {
	// URI is the requested resource URI.
	URI string `json:"uri" binding:"required"`
	// Items contains the previewed resource content items.
	Items []MCPResourcePreviewItemResp `json:"items" binding:"required"`
	// LatencyMs is the resource read duration in milliseconds.
	LatencyMs int64 `json:"latencyMs" binding:"required"`
}

// DiscoverMagpieReq optionally overrides the Magpie gateway base URL and API key for discovery.
type DiscoverMagpieReq struct {
	// BaseURL optionally overrides the gateway base URL (defaults to gateway.json or http://127.0.0.1:3425).
	BaseURL string `json:"baseURL,omitempty"`
	// APIKey optionally supplies a Magpie Bearer API key when the gateway requires authentication.
	APIKey string `json:"apiKey,omitempty"`
}

// MagpieEndpointResp describes one MCP endpoint discovered on a Magpie gateway.
type MagpieEndpointResp struct {
	// Kind classifies the discovered endpoint: standalone server, OAuth signed_in server, or hub.
	Kind string `json:"kind" binding:"required" enums:"server,signed_in,hub"`
	// Slug is the suggested immutable MCP server slug.
	Slug string `json:"slug" binding:"required"`
	// Name is the human-readable endpoint name.
	Name string `json:"name" binding:"required"`
	// URL is the full Streamable HTTP URL (without ?tools=on-demand for Hub).
	URL string `json:"url" binding:"required"`
	// Path is the endpoint path relative to the Magpie gateway base URL.
	Path string `json:"path,omitempty"`
	// Description summarizes the endpoint when provided by Magpie.
	Description string `json:"description,omitempty"`
	// SuggestedMode is the recommended initial availability mode for this endpoint.
	SuggestedMode string `json:"suggestedMode,omitempty" enums:"disabled,enabled,on_demand"`
	// ExistingServerID is populated when an MCP server with the same URL is already registered.
	ExistingServerID string `json:"existingServerID,omitempty"`
}

// DiscoverMagpieResp reports the outcome of probing a local or remote Magpie gateway.
type DiscoverMagpieResp struct {
	// Found reports whether a Magpie gateway responded at baseURL.
	Found bool `json:"found" binding:"required"`
	// RequiresKey reports whether /v1/magpie/mcp returned 401 and needs an API key.
	RequiresKey bool `json:"requiresKey,omitempty"`
	// BaseURL is the resolved Magpie gateway base URL that was probed.
	BaseURL string `json:"baseURL" binding:"required"`
	// Version is the reported Magpie gateway version.
	Version string `json:"version,omitempty"`
	// MCPHub reports whether the Magpie gateway exposes the MCP Hub endpoint.
	MCPHub bool `json:"mcpHub,omitempty"`
	// Servers lists discovered standalone built-in MCP servers.
	Servers []MagpieEndpointResp `json:"servers,omitempty"`
	// SignedIn lists discovered OAuth-proxied MCP servers.
	SignedIn []MagpieEndpointResp `json:"signedIn,omitempty"`
	// Hub describes the Magpie MCP Hub endpoint when mcpHub is true.
	Hub *MagpieEndpointResp `json:"hub,omitempty"`
	// Error contains a safe redacted error message when discovery failed or partially failed.
	Error string `json:"error,omitempty"`
}

func mcpBindingReferenceResps(refs []model.MCPBindingReference) []MCPBindingReferenceResp {
	out := make([]MCPBindingReferenceResp, 0, len(refs))
	for _, r := range refs {
		var tools []string
		if len(r.Tools) > 0 {
			tools = slices.Clone(r.Tools)
		}
		out = append(out, MCPBindingReferenceResp{
			ID:       r.ID,
			Name:     r.Name,
			AllTools: r.AllTools,
			Tools:    tools,
		})
	}
	return out
}

func probeMCPServerResp(res mcpclient.ProbeResult) ProbeMCPServerResp {
	tools := make([]MCPToolResp, 0, len(res.Snapshot.Tools))
	for _, t := range res.Snapshot.Tools {
		tools = append(tools, MCPToolResp{
			Name:         t.Name,
			Title:        t.Title,
			Description:  t.Description,
			InputSchema:  t.InputSchema,
			OutputSchema: t.OutputSchema,
			ReadOnlyHint: t.ReadOnlyHint,
		})
	}
	resources := make([]MCPResourceResp, 0, len(res.Snapshot.Resources))
	for _, r := range res.Snapshot.Resources {
		resources = append(resources, MCPResourceResp{
			URI:         r.URI,
			Name:        r.Name,
			Title:       r.Title,
			Description: r.Description,
			MIMEType:    r.MIMEType,
		})
	}
	templates := make([]MCPResourceTemplateResp, 0, len(res.Snapshot.ResourceTemplates))
	for _, rt := range res.Snapshot.ResourceTemplates {
		templates = append(templates, MCPResourceTemplateResp{
			URITemplate: rt.URITemplate,
			Name:        rt.Name,
			Title:       rt.Title,
			Description: rt.Description,
			MIMEType:    rt.MIMEType,
		})
	}
	return ProbeMCPServerResp{
		OK:                 res.OK,
		ProtocolVersion:    res.Snapshot.ProtocolVersion,
		ServerName:         res.Snapshot.ServerName,
		ServerVersion:      res.Snapshot.ServerVersion,
		Instructions:       res.Snapshot.Instructions,
		ResourcesSupported: res.Snapshot.ResourcesSupported,
		Tools:              tools,
		Resources:          resources,
		ResourceTemplates:  templates,
		Warnings:           slices.Clone(res.Snapshot.Warnings),
		LatencyMs:          res.LatencyMs,
		Error:              res.Error,
	}
}

func readMCPResourceResp(res mcpclient.ResourcePreviewResult) ReadMCPResourceResp {
	items := make([]MCPResourcePreviewItemResp, 0, len(res.Items))
	for _, it := range res.Items {
		items = append(items, MCPResourcePreviewItemResp{
			URI:            it.URI,
			MIMEType:       it.MIMEType,
			Kind:           it.Kind,
			Text:           it.Text,
			Truncated:      it.Truncated,
			TruncatedBytes: it.TruncatedBytes,
			SizeBytes:      it.SizeBytes,
		})
	}
	return ReadMCPResourceResp{
		URI:       res.URI,
		Items:     items,
		LatencyMs: res.LatencyMs,
	}
}

func magpieEndpointResp(ep mcpclient.MagpieEndpoint) MagpieEndpointResp {
	return MagpieEndpointResp{
		Kind:             ep.Kind,
		Slug:             ep.Slug,
		Name:             ep.Name,
		URL:              ep.URL,
		Path:             ep.Path,
		Description:      ep.Description,
		SuggestedMode:    ep.SuggestedMode,
		ExistingServerID: ep.ExistingServerID,
	}
}

func discoverMagpieResp(res mcpclient.MagpieDiscoverResult) DiscoverMagpieResp {
	out := DiscoverMagpieResp{
		Found:       res.Found,
		RequiresKey: res.RequiresKey,
		BaseURL:     res.BaseURL,
		Version:     res.Version,
		MCPHub:      res.MCPHub,
		Error:       res.Error,
	}
	if len(res.Servers) > 0 {
		out.Servers = make([]MagpieEndpointResp, 0, len(res.Servers))
		for _, ep := range res.Servers {
			out.Servers = append(out.Servers, magpieEndpointResp(ep))
		}
	}
	if len(res.SignedIn) > 0 {
		out.SignedIn = make([]MagpieEndpointResp, 0, len(res.SignedIn))
		for _, ep := range res.SignedIn {
			out.SignedIn = append(out.SignedIn, magpieEndpointResp(ep))
		}
	}
	if res.Hub != nil {
		hub := magpieEndpointResp(*res.Hub)
		out.Hub = &hub
	}
	return out
}
