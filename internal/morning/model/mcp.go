package model

import (
	"encoding/json/jsontext"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/net/http/httpguts"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// MCPServer availability modes for server defaults and per-tool overrides.
const (
	MCPServerModeDisabled = "disabled"
	MCPServerModeEnabled  = "enabled"
	MCPServerModeOnDemand = "on_demand"
	MCPToolModeInherit    = "inherit"
)

// MCPServer configuration limits.
const (
	MCPServerDefaultTimeoutSeconds int64 = 60
	MCPServerMinTimeoutSeconds     int64 = 5
	MCPServerMaxTimeoutSeconds     int64 = 600
	MCPServerMaxHeaders            int   = 32
	MCPServerMaxNameRunes          int   = 128
	MCPServerMaxDescriptionRunes   int   = 500
	MCPServerMaxURLLength          int   = 4096
)

// ValidMCPServerMode reports whether mode is one of disabled, enabled, or on_demand.
func ValidMCPServerMode(mode string) bool {
	switch mode {
	case MCPServerModeDisabled, MCPServerModeEnabled, MCPServerModeOnDemand:
		return true
	default:
		return false
	}
}

// ValidMCPServerSlug reports whether slug matches ^[a-z0-9][a-z0-9_-]{0,31}$ (1-32 chars, no dots).
func ValidMCPServerSlug(slug string) bool {
	if len(slug) < 1 || len(slug) > 32 {
		return false
	}
	first := slug[0]
	if !(('a' <= first && first <= 'z') || ('0' <= first && first <= '9')) {
		return false
	}
	for i := 1; i < len(slug); i++ {
		c := slug[i]
		if !(('a' <= c && c <= 'z') || ('0' <= c && c <= '9') || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

// ParseMCPServerTool splits a canonical external MCP tool name "mcp.<slug>.<rawName>" into slug and rawName.
// Built-in mcp tools such as "mcp.list" or "mcp.resource_read" have only one dot and return ok=false.
func ParseMCPServerTool(name string) (slug, rawName string, ok bool) {
	rest, hasPrefix := strings.CutPrefix(name, "mcp.")
	if !hasPrefix {
		return "", "", false
	}
	slug, rawName, hasDot := strings.Cut(rest, ".")
	if !hasDot || slug == "" || rawName == "" {
		return "", "", false
	}
	return slug, rawName, true
}

// IsMCPServerTool reports whether name identifies an external MCP Server tool ("mcp.<slug>.<rawName>").
func IsMCPServerTool(name string) bool {
	_, _, ok := ParseMCPServerTool(name)
	return ok
}

// EffectiveMCPToolMode computes the effective availability mode for a tool on an MCP Server.
// A disabled server overrides all per-tool overrides.
func EffectiveMCPToolMode(serverMode string, toolModes map[string]string, toolName string) string {
	if serverMode == MCPServerModeDisabled {
		return MCPServerModeDisabled
	}
	if override, ok := toolModes[toolName]; ok && ValidMCPServerMode(override) {
		return override
	}
	return serverMode
}

// MCPServer stores an external Streamable HTTP MCP Server configuration and its cached capability snapshot.
type MCPServer struct {
	ID             base.MCPServerID `json:"id" gorm:"column:id;type:text;primaryKey"`
	Slug           string           `json:"slug" gorm:"column:slug;type:text;not null;uniqueIndex:idx_mcp_servers_slug"`
	Name           string           `json:"name" gorm:"column:name;type:text;not null"`
	Description    string           `json:"description" gorm:"column:description;type:text;not null;default:''"`
	URL            string           `json:"url" gorm:"column:url;type:text;not null"`
	Mode           string           `json:"mode" gorm:"column:mode;type:text;not null;default:'on_demand'"`
	ToolModesJSON  sqltype.JSON     `json:"-" gorm:"column:tool_modes_json;type:json;not null;default:'{}'"`
	HeadersJSON    sqltype.JSON     `json:"-" gorm:"column:headers_json;type:json;not null;default:'{}'"`
	TimeoutSeconds int64            `json:"timeoutSeconds" gorm:"column:timeout_seconds;type:bigint;not null;default:60"`
	ConfigVersion  int64            `json:"configVersion" gorm:"column:config_version;type:bigint;not null;default:1"`
	SnapshotJSON   sqltype.JSON     `json:"-" gorm:"column:snapshot_json;type:json;not null;default:'{}'"`
	LastSyncedAt   time.Time        `json:"lastSyncedAt,omitzero" gorm:"column:last_synced_at;type:time"`
	LastError      string           `json:"lastError,omitempty" gorm:"column:last_error;type:text;not null;default:''"`
	CreatedAt      time.Time        `json:"createdAt" gorm:"column:created_at;type:time;not null"`
	UpdatedAt      time.Time        `json:"updatedAt" gorm:"column:updated_at;type:time;not null"`
}

// TableName fixes the table name.
func (MCPServer) TableName() string { return "mcp_servers" }

// ToolModes returns the decoded per-tool mode override map, defaulting to an empty map on NULL or invalid JSON.
func (s MCPServer) ToolModes() map[string]string {
	if s.ToolModesJSON.IsSQLNull() {
		return map[string]string{}
	}
	m, err := s.ToolModesJSON.Decode[map[string]string]()
	if err != nil || m == nil {
		return map[string]string{}
	}
	return m
}

// Headers returns the decoded static HTTP header map, defaulting to an empty map on NULL or invalid JSON.
func (s MCPServer) Headers() map[string]string {
	if s.HeadersJSON.IsSQLNull() {
		return map[string]string{}
	}
	m, err := s.HeadersJSON.Decode[map[string]string]()
	if err != nil || m == nil {
		return map[string]string{}
	}
	return m
}

// Snapshot returns the decoded cached MCPSnapshot, defaulting to an empty snapshot on NULL or invalid JSON.
func (s MCPServer) Snapshot() MCPSnapshot {
	if s.SnapshotJSON.IsSQLNull() {
		return MCPSnapshot{}
	}
	snap, err := s.SnapshotJSON.Decode[MCPSnapshot]()
	if err != nil {
		return MCPSnapshot{}
	}
	return snap
}

// MCPSnapshot caches discovered protocol metadata, instructions, tools, resources, templates, and non-fatal sync warnings.
type MCPSnapshot struct {
	ProtocolVersion    string                    `json:"protocolVersion,omitempty"`
	ServerName         string                    `json:"serverName,omitempty"`
	ServerVersion      string                    `json:"serverVersion,omitempty"`
	Instructions       string                    `json:"instructions,omitempty"`
	ResourcesSupported bool                      `json:"resourcesSupported,omitempty"`
	Tools              []MCPToolMeta             `json:"tools,omitempty"`
	Resources          []MCPResourceMeta         `json:"resources,omitempty"`
	ResourceTemplates  []MCPResourceTemplateMeta `json:"resourceTemplates,omitempty"`
	Warnings           []string                  `json:"warnings,omitempty"`
}

// MCPToolMeta describes one cached upstream MCP tool.
type MCPToolMeta struct {
	Name         string         `json:"name"`
	Title        string         `json:"title,omitempty"`
	Description  string         `json:"description,omitempty"`
	InputSchema  jsontext.Value `json:"inputSchema,omitzero"`
	OutputSchema jsontext.Value `json:"outputSchema,omitempty"`
	ReadOnlyHint *bool          `json:"readOnlyHint,omitempty"`
}

// MCPResourceMeta describes one cached upstream MCP static resource.
type MCPResourceMeta struct {
	URI         string `json:"uri"`
	Name        string `json:"name"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	MIMEType    string `json:"mimeType,omitempty"`
}

// MCPResourceTemplateMeta describes one cached upstream MCP resource template.
type MCPResourceTemplateMeta struct {
	URITemplate string `json:"uriTemplate"`
	Name        string `json:"name"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	MIMEType    string `json:"mimeType,omitempty"`
}

// MCPBinding grants a Bot or Automation access to on_demand tools (and resources when AllTools is true) on one MCP Server.
type MCPBinding struct {
	ServerID base.MCPServerID `json:"serverID"`
	AllTools bool             `json:"allTools,omitempty"`
	Tools    []string         `json:"tools,omitempty"`
}

// MCPBindingReference summarizes a Bot or Automation referencing an MCP Server for detail views and delete conflicts.
type MCPBindingReference struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	AllTools bool     `json:"allTools,omitempty"`
	Tools    []string `json:"tools,omitempty"`
}

// MCPServerChanges carries partial update fields for an MCPServer; nil fields are preserved unchanged.
// ToolModes replaces the full override map, while ToolModePatch merges individual tool keys
// ("inherit" deletes an override); setting both is rejected.
type MCPServerChanges struct {
	Name             *string
	Description      *string
	URL              *string
	Mode             *string
	ToolModes        *map[string]string
	ToolModePatch    *map[string]string
	Headers          *map[string]string
	TimeoutSeconds   *int64
	RejectIfDisabled bool `json:"-"`
}

// DecodeMCPBindings parses a JSON column of MCP bindings, returning a non-nil empty slice on NULL or invalid JSON.
func DecodeMCPBindings(raw sqltype.JSON) []MCPBinding {
	if raw.IsSQLNull() {
		return []MCPBinding{}
	}
	items, err := raw.Decode[[]MCPBinding]()
	if err != nil || items == nil {
		return []MCPBinding{}
	}
	return items
}

// ValidateMCPURL checks that raw is a valid http or https URL with a non-empty host and no userinfo.
func ValidateMCPURL(raw string) error {
	if raw == "" || strings.TrimSpace(raw) != raw || len(raw) > MCPServerMaxURLLength || !utf8.ValidString(raw) {
		return errors.ErrInvalidArgument.New("MCP server URL must be a valid http or https URL.")
	}
	if strings.ContainsFunc(raw, func(r rune) bool { return r < 32 || r == 127 }) {
		return errors.ErrInvalidArgument.New("MCP server URL cannot contain control characters.")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return errors.ErrInvalidArgument.New("MCP server URL must be a valid http or https URL.")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return errors.ErrInvalidArgument.New("MCP server URL scheme must be http or https.")
	}
	if u.Opaque != "" || u.Host == "" || u.Hostname() == "" {
		return errors.ErrInvalidArgument.New("MCP server URL must include a non-empty host.")
	}
	if u.User != nil {
		return errors.ErrInvalidArgument.New("MCP server URL must not contain userinfo credentials.")
	}
	return nil
}

func isForbiddenMCPHeader(name string) bool {
	lower := strings.ToLower(name)
	switch lower {
	case "host", "content-length", "mcp-session-id", "mcp-protocol-version", "origin":
		return true
	}
	return strings.HasPrefix(lower, "sec-fetch-")
}

// ValidateMCPHeaders checks header count (<=32), RFC 7230 token/value validity, case-insensitive uniqueness, and forbidden header names.
func ValidateMCPHeaders(headers map[string]string) error {
	if len(headers) > MCPServerMaxHeaders {
		return errors.ErrInvalidArgument.Newf("MCP server headers cannot exceed %d entries.", MCPServerMaxHeaders)
	}
	seen := make(map[string]struct{}, len(headers))
	for k, v := range headers {
		if !httpguts.ValidHeaderFieldName(k) {
			return errors.ErrInvalidArgument.Newf("Invalid MCP HTTP header name %q.", k)
		}
		if isForbiddenMCPHeader(k) {
			return errors.ErrInvalidArgument.Newf("MCP HTTP header %q is reserved and cannot be configured.", k)
		}
		lower := strings.ToLower(k)
		if _, dup := seen[lower]; dup {
			return errors.ErrInvalidArgument.Newf("Duplicate MCP HTTP header %q.", k)
		}
		seen[lower] = struct{}{}
		if !httpguts.ValidHeaderFieldValue(v) || strings.ContainsRune(v, 0) {
			return errors.ErrInvalidArgument.Newf("Invalid MCP HTTP header value for %q.", k)
		}
	}
	return nil
}

// MaskMCPHeaders returns a copy of headers with values masked via MaskKey while preserving header keys.
func MaskMCPHeaders(headers map[string]string) map[string]string {
	out := make(map[string]string, len(headers))
	for k, v := range headers {
		out[k] = MaskKey(v)
	}
	return out
}

// MergeMCPHeaders merges an incoming complete header map against existing stored headers.
// Missing keys are removed; values matching MaskKey(existing) retain the original value unless urlChanged is true,
// in which case any preserved mask returns ErrInvalidArgument so old credentials cannot leak to a new URL.
func MergeMCPHeaders(existing, incoming map[string]string, urlChanged bool) (map[string]string, error) {
	if err := ValidateMCPHeaders(incoming); err != nil {
		return nil, err
	}
	existingByLower := make(map[string]string, len(existing))
	for k, v := range existing {
		existingByLower[strings.ToLower(k)] = v
	}
	merged := make(map[string]string, len(incoming))
	for k, v := range incoming {
		oldVal, existed := existingByLower[strings.ToLower(k)]
		if existed && oldVal != "" && v == MaskKey(oldVal) {
			if urlChanged {
				return nil, errors.ErrInvalidArgument.Newf("Header %q must be re-entered when changing the MCP server URL.", k)
			}
			merged[k] = oldVal
			continue
		}
		merged[k] = v
	}
	return merged, nil
}

// ValidateMCPToolModes validates per-tool mode overrides and returns a clean copy.
// Every key must be non-empty without NUL, and every value must be disabled, enabled, or on_demand.
func ValidateMCPToolModes(toolModes map[string]string) (map[string]string, error) {
	out := make(map[string]string, len(toolModes))
	for k, v := range toolModes {
		if strings.TrimSpace(k) == "" || strings.ContainsRune(k, 0) {
			return nil, errors.ErrInvalidArgument.New("MCP tool mode override key must be non-empty.")
		}
		if !ValidMCPServerMode(v) {
			return nil, errors.ErrInvalidArgument.Newf("Invalid MCP tool mode %q for tool %q.", v, k)
		}
		out[k] = v
	}
	return out, nil
}

// ValidateMCPToolModePatch validates a partial per-tool mode patch and returns a clean copy.
// Every key must be non-empty without NUL, and every value must be disabled, enabled, on_demand, or inherit.
func ValidateMCPToolModePatch(patch map[string]string) (map[string]string, error) {
	out := make(map[string]string, len(patch))
	for k, v := range patch {
		if strings.TrimSpace(k) == "" || strings.ContainsRune(k, 0) {
			return nil, errors.ErrInvalidArgument.New("MCP tool mode override key must be non-empty.")
		}
		if v != MCPToolModeInherit && !ValidMCPServerMode(v) {
			return nil, errors.ErrInvalidArgument.Newf("Invalid MCP tool mode %q for tool %q.", v, k)
		}
		out[k] = v
	}
	return out, nil
}

// NormalizeMCPBindings validates and normalizes MCP bindings for a Bot or Automation.
// Server IDs must be valid and unique. When AllTools is true, Tools is cleared; when AllTools is false,
// Tools is trimmed, blank-filtered, deduplicated, and required to be non-empty.
// Tool existence against any cached server snapshot is intentionally not checked.
func NormalizeMCPBindings(bindings []MCPBinding) ([]MCPBinding, error) {
	if len(bindings) == 0 {
		return []MCPBinding{}, nil
	}
	seenServers := make(map[base.MCPServerID]struct{}, len(bindings))
	out := make([]MCPBinding, 0, len(bindings))
	for _, b := range bindings {
		if err := b.ServerID.Validate(); err != nil {
			return nil, err
		}
		if _, dup := seenServers[b.ServerID]; dup {
			return nil, errors.ErrInvalidArgument.Newf("Duplicate MCP server binding %q.", b.ServerID)
		}
		seenServers[b.ServerID] = struct{}{}
		if b.AllTools {
			out = append(out, MCPBinding{
				ServerID: b.ServerID,
				AllTools: true,
			})
			continue
		}
		seenTools := make(map[string]struct{}, len(b.Tools))
		tools := make([]string, 0, len(b.Tools))
		for _, raw := range b.Tools {
			if strings.ContainsRune(raw, 0) {
				return nil, errors.ErrInvalidArgument.New("MCP bound tool name cannot contain NUL.")
			}
			name := strings.TrimSpace(raw)
			if name == "" {
				continue
			}
			if _, dup := seenTools[name]; dup {
				continue
			}
			seenTools[name] = struct{}{}
			tools = append(tools, name)
		}
		if len(tools) == 0 {
			return nil, errors.ErrInvalidArgument.Newf("MCP binding for %s must specify at least one tool when allTools is false.", b.ServerID)
		}
		out = append(out, MCPBinding{
			ServerID: b.ServerID,
			AllTools: false,
			Tools:    tools,
		})
	}
	return out, nil
}

// ValidateMCPSlug checks that slug matches the MCP server slug format.
func ValidateMCPSlug(slug string) error {
	if !ValidMCPServerSlug(strings.TrimSpace(slug)) {
		return errors.ErrInvalidArgument.New("MCP server slug must match ^[a-z0-9][a-z0-9_-]{0,31}$.")
	}
	return nil
}

// ValidateMCPName checks that name is non-blank, contains no NUL bytes, and stays within the rune limit.
func ValidateMCPName(raw string) error {
	name := strings.TrimSpace(raw)
	if name == "" || len([]rune(name)) > MCPServerMaxNameRunes || strings.ContainsRune(name, 0) {
		return errors.ErrInvalidArgument.Newf("MCP server name must be between 1 and %d characters.", MCPServerMaxNameRunes)
	}
	return nil
}

// ValidateMCPDescription checks that description contains no NUL bytes and stays within the rune limit.
func ValidateMCPDescription(desc string) error {
	if len([]rune(desc)) > MCPServerMaxDescriptionRunes || strings.ContainsRune(desc, 0) {
		return errors.ErrInvalidArgument.Newf("MCP server description must be at most %d characters.", MCPServerMaxDescriptionRunes)
	}
	return nil
}

// ValidateMCPTimeoutSeconds checks that timeoutSeconds is within the allowed range.
func ValidateMCPTimeoutSeconds(timeout int64) error {
	if timeout < MCPServerMinTimeoutSeconds || timeout > MCPServerMaxTimeoutSeconds {
		return errors.ErrInvalidArgument.Newf("MCP server timeoutSeconds must be between %d and %d.", MCPServerMinTimeoutSeconds, MCPServerMaxTimeoutSeconds)
	}
	return nil
}

// ValidateMCPServer validates domain invariants on an MCPServer before creation.
func ValidateMCPServer(row *MCPServer) error {
	if row == nil {
		return errors.ErrInvalidArgument.New("MCP server is required.")
	}
	row.Slug = strings.TrimSpace(row.Slug)
	row.Name = strings.TrimSpace(row.Name)
	row.URL = strings.TrimSpace(row.URL)
	if err := ValidateMCPSlug(row.Slug); err != nil {
		return err
	}
	if err := ValidateMCPName(row.Name); err != nil {
		return err
	}
	if err := ValidateMCPDescription(row.Description); err != nil {
		return err
	}
	if err := ValidateMCPURL(row.URL); err != nil {
		return err
	}
	if row.Mode == "" {
		row.Mode = MCPServerModeOnDemand
	}
	if !ValidMCPServerMode(row.Mode) {
		return errors.ErrInvalidArgument.Newf("Invalid MCP server mode %q.", row.Mode)
	}
	if row.TimeoutSeconds == 0 {
		row.TimeoutSeconds = MCPServerDefaultTimeoutSeconds
	}
	if err := ValidateMCPTimeoutSeconds(row.TimeoutSeconds); err != nil {
		return err
	}
	return nil
}

// ValidateMCPServerChanges validates only the non-nil fields supplied in a partial MCPServer update.
func ValidateMCPServerChanges(c MCPServerChanges) error {
	if c.Name != nil {
		if err := ValidateMCPName(*c.Name); err != nil {
			return err
		}
	}
	if c.Description != nil {
		if err := ValidateMCPDescription(*c.Description); err != nil {
			return err
		}
	}
	if c.URL != nil {
		if err := ValidateMCPURL(strings.TrimSpace(*c.URL)); err != nil {
			return err
		}
	}
	if c.Mode != nil && !ValidMCPServerMode(*c.Mode) {
		return errors.ErrInvalidArgument.Newf("Invalid MCP server mode %q.", *c.Mode)
	}
	if c.ToolModes != nil && c.ToolModePatch != nil {
		return errors.ErrInvalidArgument.New("MCP toolModes and toolModePatch cannot both be set.")
	}
	if c.ToolModes != nil {
		if _, err := ValidateMCPToolModes(*c.ToolModes); err != nil {
			return err
		}
	}
	if c.ToolModePatch != nil {
		if _, err := ValidateMCPToolModePatch(*c.ToolModePatch); err != nil {
			return err
		}
	}
	if c.Headers != nil {
		if err := ValidateMCPHeaders(*c.Headers); err != nil {
			return err
		}
	}
	if c.TimeoutSeconds != nil {
		if err := ValidateMCPTimeoutSeconds(*c.TimeoutSeconds); err != nil {
			return err
		}
	}
	return nil
}
