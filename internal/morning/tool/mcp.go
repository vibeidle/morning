package tool

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/mcpclient"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// MCPResolvedToolTimeoutSeconds is the outer resolved-tool deadline for external MCP tool calls:
// 10-minute hard execution cap plus 15-second connection margin.
const MCPResolvedToolTimeoutSeconds int64 = 615

const maxMCPCapabilitySummaryRunes = 160

type modelToolCallModeKey struct{}

// WithModelToolCallMode marks ctx so MCP tool and resource executions use CallModeModel formatting
// (20 KiB head+tail truncation and UpstreamError on IsError) even inside script runtime contexts
// such as morning.agent.run's agentHost.Execute.
func WithModelToolCallMode(ctx context.Context) context.Context {
	return context.WithValue(ctx, modelToolCallModeKey{}, true)
}

// IsModelToolCallMode reports whether ctx explicitly requires CallModeModel formatting.
func IsModelToolCallMode(ctx context.Context) bool {
	v, _ := ctx.Value(modelToolCallModeKey{}).(bool)
	return v
}

// MCPCallModeFrom returns CallModeScript only when running inside a script runtime without an
// explicit model-tool-call override; all other paths return CallModeModel.
func MCPCallModeFrom(ctx context.Context) mcpclient.CallMode {
	if ctx.Value(runtimeKey{}) == true && !IsModelToolCallMode(ctx) {
		return mcpclient.CallModeScript
	}
	return mcpclient.CallModeModel
}

// MCPCallMeta carries structured MCP execution metadata back to callers such as Chat
// projection without brittle error-string matching.
type MCPCallMeta struct {
	Outcome        string
	TruncatedBytes int
}

type mcpCallMetaKey struct{}

// WithMCPCallMeta attaches a per-invocation MCPCallMeta collector to ctx.
func WithMCPCallMeta(ctx context.Context) (context.Context, *MCPCallMeta) {
	meta := &MCPCallMeta{}
	return context.WithValue(ctx, mcpCallMetaKey{}, meta), meta
}

// MCPCallMetaFrom returns the per-invocation MCPCallMeta attached to ctx, or nil if absent.
func MCPCallMetaFrom(ctx context.Context) *MCPCallMeta {
	meta, _ := ctx.Value(mcpCallMetaKey{}).(*MCPCallMeta)
	return meta
}

func recordMCPCallMeta(ctx context.Context, outcome string, truncatedBytes int) {
	if meta := MCPCallMetaFrom(ctx); meta != nil {
		if outcome != "" {
			meta.Outcome = outcome
		}
		if truncatedBytes > 0 {
			meta.TruncatedBytes = truncatedBytes
		}
	}
}

// MCPBotAutomationReader reads Bot and Automation records for MCPBinding resolution.
type MCPBotAutomationReader interface {
	Bot(context.Context, base.BotID) (model.Bot, error)
	Automation(context.Context, base.TaskID) (model.Automation, error)
}

// MCPResolvedServer holds a decoded non-disabled MCP Server configuration and cached snapshot.
type MCPResolvedServer struct {
	Server    model.MCPServer
	Snapshot  model.MCPSnapshot
	ToolModes map[string]string
}

// MCPServerCreateInput holds parameters for creating a new MCP Server.
type MCPServerCreateInput struct {
	Slug           string
	Name           string
	Description    string
	URL            string
	Mode           string
	ToolModes      map[string]string
	Headers        map[string]string
	TimeoutSeconds int64
}

// MCPServerProbeInput holds parameters for a stateless, non-pooled MCP connectivity probe.
type MCPServerProbeInput struct {
	ID             base.MCPServerID   `json:"id,omitempty"`
	URL            *string            `json:"url,omitempty"`
	Headers        *map[string]string `json:"headers,omitempty"`
	TimeoutSeconds *int64             `json:"timeoutSeconds,omitempty"`
}

// MCPServerView is the sanitized summary returned by MCPAdmin.List and embedded in MCPServerDetail.
type MCPServerView struct {
	ID                    base.MCPServerID  `json:"id"`
	Slug                  string            `json:"slug"`
	Name                  string            `json:"name"`
	Description           string            `json:"description"`
	URL                   string            `json:"url"`
	Mode                  string            `json:"mode"`
	Headers               map[string]string `json:"headers"`
	TimeoutSeconds        int64             `json:"timeoutSeconds"`
	ConfigVersion         int64             `json:"configVersion"`
	ProtocolVersion       string            `json:"protocolVersion,omitempty"`
	ServerName            string            `json:"serverName,omitempty"`
	ServerVersion         string            `json:"serverVersion,omitempty"`
	ToolCount             int               `json:"toolCount"`
	OnDemandToolCount     int               `json:"onDemandToolCount"`
	ToolOverrideCount     int               `json:"toolOverrideCount"`
	ResourceCount         int               `json:"resourceCount"`
	ResourceTemplateCount int               `json:"resourceTemplateCount"`
	ResourcesSupported    bool              `json:"resourcesSupported"`
	ReferenceCount        int               `json:"referenceCount"`
	SnapshotWarnings      []string          `json:"snapshotWarnings,omitempty"`
	LastSyncedAt          time.Time         `json:"lastSyncedAt,omitzero"`
	LastError             string            `json:"lastError,omitempty"`
	CreatedAt             time.Time         `json:"createdAt"`
	UpdatedAt             time.Time         `json:"updatedAt"`
}

// MCPServerToolView describes one discovered tool along with its effective and override modes.
type MCPServerToolView struct {
	Name          string         `json:"name"`
	Title         string         `json:"title,omitempty"`
	Description   string         `json:"description,omitempty"`
	InputSchema   jsontext.Value `json:"inputSchema,omitzero"`
	OutputSchema  jsontext.Value `json:"outputSchema,omitempty"`
	ReadOnlyHint  *bool          `json:"readOnlyHint,omitempty"`
	EffectiveMode string         `json:"effectiveMode"`
	OverrideMode  string         `json:"overrideMode,omitempty"`
}

// MCPServerDetail is the full sanitized detail view returned by MCPAdmin.Get, Create, Update, and Sync.
type MCPServerDetail struct {
	MCPServerView
	Instructions      string                          `json:"instructions,omitempty"`
	ToolModes         map[string]string               `json:"toolModes"`
	Tools             []MCPServerToolView             `json:"tools"`
	Resources         []model.MCPResourceMeta         `json:"resources"`
	ResourceTemplates []model.MCPResourceTemplateMeta `json:"resourceTemplates"`
	Bots              []model.MCPBindingReference     `json:"bots"`
	Automations       []model.MCPBindingReference     `json:"automations"`
}

// MCPServerUpdateResult holds the post-update detail together with lock-consistent before/after diff metadata.
type MCPServerUpdateResult struct {
	Detail             MCPServerDetail
	BeforeMode         string
	AfterMode          string
	BeforeToolModes    map[string]string
	AfterToolModes     map[string]string
	BeforeLastSyncedAt time.Time
	BeforeLastError    string
	URLChanged         bool
	HeadersChanged     bool
}

// MCPAdmin provides administrator-only MCP server lifecycle, sync, probe, and Magpie discovery operations.
type MCPAdmin interface {
	ResolveServerID(ctx context.Context, ref string) (base.MCPServerID, error)
	List(ctx context.Context) ([]MCPServerView, error)
	Get(ctx context.Context, id base.MCPServerID) (MCPServerDetail, error)
	Create(ctx context.Context, in MCPServerCreateInput, syncNow bool) (MCPServerDetail, error)
	Update(ctx context.Context, id base.MCPServerID, changes model.MCPServerChanges) (MCPServerDetail, error)
	UpdateWithDiff(ctx context.Context, id base.MCPServerID, changes model.MCPServerChanges) (MCPServerUpdateResult, error)
	Sync(ctx context.Context, id base.MCPServerID) (MCPServerDetail, error)
	SyncIfEnabled(ctx context.Context, id base.MCPServerID) (MCPServerDetail, bool, error)
	ServerTextRedactor(ctx context.Context, id base.MCPServerID) func(string) string
	Delete(ctx context.Context, id base.MCPServerID, force bool) (bots, automations []model.MCPBindingReference, err error)
	Probe(ctx context.Context, in MCPServerProbeInput) (mcpclient.ProbeResult, error)
	DiscoverMagpie(ctx context.Context, baseURL, apiKey string) (mcpclient.MagpieDiscoverResult, error)
}

// MCPProvider supplies active MCP server metadata and executes upstream MCP tool and resource operations.
type MCPProvider interface {
	MCPBotAutomationReader
	ListActiveServers(context.Context) ([]MCPResolvedServer, error)
	CallTool(ctx context.Context, serverID base.MCPServerID, expectedConfigVersion int64, toolName string, args jsontext.Value, mode mcpclient.CallMode) (mcpclient.CallToolResult, error)
	ListResources(ctx context.Context, serverID base.MCPServerID, expectedConfigVersion int64, cursor string) (mcpclient.ListResourcesResult, error)
	ListResourceTemplates(ctx context.Context, serverID base.MCPServerID, expectedConfigVersion int64, cursor string) (mcpclient.ListResourceTemplatesResult, error)
	ReadResource(ctx context.Context, serverID base.MCPServerID, expectedConfigVersion int64, uri string, mode mcpclient.CallMode) (mcpclient.CallToolResult, error)
}

// MCPScopedServer describes one visible non-disabled MCP Server and the caller's allowed tools and resource access.
type MCPScopedServer struct {
	Server           model.MCPServer
	Snapshot         model.MCPSnapshot
	ToolModes        map[string]string
	Tools            []model.MCPToolMeta
	ToolByName       map[string]model.MCPToolMeta
	CanReadResources bool
}

// MCPScope is the caller-specific resolved MCP visibility and authorization set.
type MCPScope struct {
	Servers           []MCPScopedServer
	BySlug            map[string]*MCPScopedServer
	ByID              map[base.MCPServerID]*MCPScopedServer
	HasResourceAccess bool
}

// FindServer looks up a visible server by slug or ID.
func (s MCPScope) FindServer(ref string) (*MCPScopedServer, bool) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, false
	}
	if srv, ok := s.BySlug[ref]; ok {
		return srv, true
	}
	if srv, ok := s.ByID[base.MCPServerID(ref)]; ok {
		return srv, true
	}
	return nil, false
}

type mcpServerBindingGrant struct {
	allTools bool
	tools    map[string]struct{}
}

type mcpFrameGrant struct {
	unconstrained bool
	bindings      map[base.MCPServerID]mcpServerBindingGrant
}

func (g mcpFrameGrant) allowsOnDemandTool(serverID base.MCPServerID, toolName string) bool {
	if g.unconstrained {
		return true
	}
	grant, ok := g.bindings[serverID]
	if !ok {
		return false
	}
	if grant.allTools {
		return true
	}
	_, allowed := grant.tools[toolName]
	return allowed
}

func (g mcpFrameGrant) allowsResources(server model.MCPServer) bool {
	if server.Mode == model.MCPServerModeEnabled {
		return true
	}
	if g.unconstrained {
		return true
	}
	return g.bindings[server.ID].allTools
}

func addBindingsToGrant(dst map[base.MCPServerID]mcpServerBindingGrant, list []model.MCPBinding) {
	for _, b := range list {
		if b.ServerID == "" {
			continue
		}
		cur := dst[b.ServerID]
		if b.AllTools {
			cur.allTools = true
		} else {
			if cur.tools == nil {
				cur.tools = make(map[string]struct{}, len(b.Tools))
			}
			for _, name := range b.Tools {
				if trimmed := strings.TrimSpace(name); trimmed != "" {
					cur.tools[trimmed] = struct{}{}
				}
			}
		}
		dst[b.ServerID] = cur
	}
}

func resolveIdentityFrame(ctx context.Context, reader MCPBotAutomationReader, botID base.BotID, automationID base.TaskID) (frame mcpFrameGrant, pluginBlocked bool, err error) {
	bindings := make(map[base.MCPServerID]mcpServerBindingGrant)

	if automationID != "" {
		auto, aErr := reader.Automation(ctx, automationID)
		if aErr != nil {
			if !errors.Is(aErr, errors.ErrNotFound) {
				return mcpFrameGrant{}, false, aErr
			}
		} else {
			if auto.OwnerPlugin != "" {
				return mcpFrameGrant{}, true, nil
			}
			addBindingsToGrant(bindings, auto.DecodeMCPBindings())
		}
	}

	if botID != "" {
		bot, bErr := reader.Bot(ctx, botID)
		if bErr != nil {
			if !errors.Is(bErr, errors.ErrNotFound) {
				return mcpFrameGrant{}, false, bErr
			}
		} else {
			if bot.OwnerPlugin != "" {
				return mcpFrameGrant{}, true, nil
			}
			addBindingsToGrant(bindings, bot.DecodeMCPBindings())
		}
	}

	return mcpFrameGrant{bindings: bindings}, false, nil
}

func hasPluginCallGuard(ctx context.Context) bool {
	check, ok := ctx.Value(pluginCallGuardKey{}).(CallGuard)
	return ok && check != nil
}

// ResolveMCPScope is the single source of truth for MCP tool and resource visibility across
// Catalog.CapabilityMap, Catalog.visible, Catalog.Search, Catalog.resolveMCPTool, mcp.list, and mcp.resource_*.
func ResolveMCPScope(ctx context.Context, a Access, provider MCPProvider) (MCPScope, error) {
	empty := MCPScope{
		Servers: []MCPScopedServer{},
		BySlug:  map[string]*MCPScopedServer{},
		ByID:    map[base.MCPServerID]*MCPScopedServer{},
	}
	if provider == nil || a.ExcludeExternalMCP {
		return empty, nil
	}
	if a.principal == nil || !a.principal.IsAdmin() || a.viewerCallable {
		return empty, nil
	}
	if InPluginFunction(ctx) || hasPluginCallGuard(ctx) {
		return empty, nil
	}

	policy := RunPolicyFrom(ctx)
	var frames []mcpFrameGrant

	if policy != nil {
		for _, p := range policy.chain() {
			if p.OwnerPlugin != "" {
				return empty, nil
			}
			switch {
			case p.AutomationID != "" || p.BotID != "":
				frame, blocked, err := resolveIdentityFrame(ctx, provider, p.BotID, p.AutomationID)
				if err != nil {
					return empty, err
				}
				if blocked {
					return empty, nil
				}
				frames = append(frames, frame)
			case p.HasBot || p.IsBackground || p.RunID != "":
				frames = append(frames, mcpFrameGrant{})
			case a.ChatSessionID != "" && a.BotID == "" && a.AutomationID == "" && a.RunID == "" && a.ParentRunID == "":
				frames = append(frames, mcpFrameGrant{unconstrained: true})
			default:
				frames = append(frames, mcpFrameGrant{})
			}
		}
	}

	switch {
	case a.AutomationID != "" || a.BotID != "":
		frame, blocked, err := resolveIdentityFrame(ctx, provider, a.BotID, a.AutomationID)
		if err != nil {
			return empty, err
		}
		if blocked {
			return empty, nil
		}
		frames = append(frames, frame)
	case a.RunID != "" || a.ParentRunID != "":
		frames = append(frames, mcpFrameGrant{})
	case policy == nil:
		frames = append(frames, mcpFrameGrant{unconstrained: true})
	}

	if len(frames) == 0 {
		return empty, nil
	}

	activeServers, err := provider.ListActiveServers(ctx)
	if err != nil {
		return empty, err
	}

	out := MCPScope{
		Servers: make([]MCPScopedServer, 0, len(activeServers)),
		BySlug:  make(map[string]*MCPScopedServer, len(activeServers)),
		ByID:    make(map[base.MCPServerID]*MCPScopedServer, len(activeServers)),
	}

	for _, item := range activeServers {
		if item.Server.Mode == model.MCPServerModeDisabled {
			continue
		}

		canReadResources := item.Snapshot.ResourcesSupported
		if canReadResources {
			for _, f := range frames {
				if !f.allowsResources(item.Server) {
					canReadResources = false
					break
				}
			}
		}

		visibleTools := make([]model.MCPToolMeta, 0, len(item.Snapshot.Tools))
		toolByName := make(map[string]model.MCPToolMeta, len(item.Snapshot.Tools))
		for _, tm := range item.Snapshot.Tools {
			eff := model.EffectiveMCPToolMode(item.Server.Mode, item.ToolModes, tm.Name)
			switch eff {
			case model.MCPServerModeDisabled:
				continue
			case model.MCPServerModeEnabled:
			case model.MCPServerModeOnDemand:
				allowed := true
				for _, f := range frames {
					if !f.allowsOnDemandTool(item.Server.ID, tm.Name) {
						allowed = false
						break
					}
				}
				if !allowed {
					continue
				}
			default:
				continue
			}
			visibleTools = append(visibleTools, tm)
			toolByName[tm.Name] = tm
		}

		if len(visibleTools) == 0 && !canReadResources {
			continue
		}

		out.Servers = append(out.Servers, MCPScopedServer{
			Server:           item.Server,
			Snapshot:         item.Snapshot,
			ToolModes:        item.ToolModes,
			Tools:            visibleTools,
			ToolByName:       toolByName,
			CanReadResources: canReadResources,
		})
	}

	slices.SortFunc(out.Servers, func(left, right MCPScopedServer) int {
		return cmp.Compare(left.Server.Slug, right.Server.Slug)
	})
	for i := range out.Servers {
		srv := &out.Servers[i]
		out.BySlug[srv.Server.Slug] = srv
		out.ByID[srv.Server.ID] = srv
		if srv.CanReadResources {
			out.HasResourceAccess = true
		}
	}

	return out, nil
}

func checkUnconstrainedMCPAdmin(ctx context.Context, action string) error {
	a, ok := ctx.Value(accessKey{}).(Access)
	if !ok || a.Subject == "" || !a.Management {
		return agenttool.Deny("Only management Chat without a bound Bot or direct Admin API may " + action + ".")
	}
	if a.principal != nil && !a.principal.IsAdmin() {
		return agenttool.Deny("Only administrators may " + action + ".")
	}
	if a.viewerCallable || InPluginFunction(ctx) || hasPluginCallGuard(ctx) {
		return agenttool.Deny("Plugin and viewer contexts cannot " + action + ".")
	}
	if a.BotID != "" || a.AutomationID != "" || a.RunID != "" || a.ParentRunID != "" {
		return agenttool.Deny("Bound Bots, Automations, and background Runs cannot " + action + ".")
	}
	if policy := RunPolicyFrom(ctx); policy != nil {
		if a.ChatSessionID == "" {
			return agenttool.Deny("Governed executions cannot " + action + ".")
		}
		for _, p := range policy.chain() {
			if p.BotID != "" || p.HasBot || p.AutomationID != "" || p.RunID != "" || p.IsBackground || p.OwnerPlugin != "" {
				return agenttool.Deny("Bound Bots, Automations, and background Runs cannot " + action + ".")
			}
		}
	}
	return nil
}

// CanManageMCP enforces that only unbound management Chat or direct Admin API may manage or
// inspect all MCP server configurations.
func CanManageMCP(ctx context.Context) error {
	return checkUnconstrainedMCPAdmin(ctx, "manage MCP servers")
}

func isRuntimeContext(ctx context.Context) bool {
	return ctx.Value(runtimeKey{}) == true
}

func mcpManageRuntimeDeny() error {
	return agenttool.Deny("mcp.manage cannot run inside execute scripts or nested script agents; invoke mcp.manage directly via call.")
}

// CanWriteMCPBindings enforces that only unbound management Chat or direct Admin HTTP
// API callers may set or mutate mcpBindings on Bots or Automations.
func CanWriteMCPBindings(ctx context.Context) error {
	return checkUnconstrainedMCPAdmin(ctx, "modify mcpBindings")
}

func hasIncludeAllArg(raw jsontext.Value) bool {
	if len(raw) == 0 {
		return false
	}
	var obj struct {
		IncludeAll bool `json:"includeAll"`
	}
	if err := json.Unmarshal(raw, &obj); err != nil {
		return false
	}
	return obj.IncludeAll
}

func hasMCPBindingsArg(raw jsontext.Value) bool {
	if len(raw) == 0 {
		return false
	}
	var obj map[string]jsontext.Value
	if err := json.Unmarshal(raw, &obj); err != nil {
		return false
	}
	val, ok := obj["mcpBindings"]
	return ok && len(val) > 0 && val.Kind() != 'n'
}

func isMCPResourceBuiltin(name string) bool {
	switch name {
	case "mcp.resource_list", "mcp.resource_templates", "mcp.resource_read":
		return true
	default:
		return false
	}
}

func mcpServerSummary(description, instructions string) string {
	raw := strings.TrimSpace(description)
	if raw == "" {
		raw = strings.TrimSpace(instructions)
	}
	if raw == "" {
		return ""
	}
	raw = strings.Join(strings.Fields(raw), " ")
	if runes := []rune(raw); len(runes) > maxMCPCapabilitySummaryRunes {
		return string(runes[:maxMCPCapabilitySummaryRunes-1]) + "…"
	}
	return raw
}

func resolveResourceServer(ctx context.Context, a Access, provider MCPProvider, serverRef string) (*MCPScopedServer, error) {
	if a.ExcludeExternalMCP {
		return nil, agenttool.Deny("External MCP resources are not available from this entry point.")
	}
	if provider == nil {
		return nil, errors.ErrUnavailable.New("MCP service is unavailable.")
	}
	ref := strings.TrimSpace(serverRef)
	if ref == "" {
		return nil, agenttool.ArgumentFailure("server is required")
	}
	scope, err := ResolveMCPScope(ctx, a, provider)
	if err != nil {
		return nil, err
	}
	if srv, ok := scope.FindServer(ref); ok {
		if srv.CanReadResources {
			return srv, nil
		}
		return nil, agenttool.Deny("Resource access is not enabled for MCP server " + srv.Server.Slug + ".")
	}
	active, err := provider.ListActiveServers(ctx)
	if err != nil {
		return nil, err
	}
	for _, item := range active {
		if item.Server.Slug == ref || string(item.Server.ID) == ref {
			return nil, agenttool.Deny("MCP server " + item.Server.Slug + " is not accessible for resource reads.")
		}
	}
	return nil, errors.ErrNotFound.Newf("MCP server %q not found.", ref)
}

type mcpListInput struct {
	Server     string `json:"server"`
	IncludeAll bool   `json:"includeAll"`
}

type mcpManageInput struct {
	Op             string             `json:"op"`
	Server         string             `json:"server"`
	Slug           string             `json:"slug"`
	Name           *string            `json:"name"`
	Description    *string            `json:"description"`
	URL            *string            `json:"url"`
	Mode           *string            `json:"mode"`
	ToolModes      *map[string]string `json:"toolModes"`
	Headers        *map[string]string `json:"headers"`
	TimeoutSeconds *int64             `json:"timeoutSeconds"`
	Sync           *bool              `json:"sync"`
	Force          *bool              `json:"force"`
	BaseURL        string             `json:"baseURL"`
	APIKey         string             `json:"apiKey"`
}

type mcpToolModeChange struct {
	Name string `json:"name"`
	From string `json:"from"`
	To   string `json:"to"`
}

type mcpAdminToolSummary struct {
	Name          string `json:"name"`
	Title         string `json:"title,omitempty"`
	Description   string `json:"description,omitempty"`
	ReadOnlyHint  *bool  `json:"readOnlyHint,omitempty"`
	EffectiveMode string `json:"effectiveMode"`
	OverrideMode  string `json:"overrideMode,omitempty"`
	Callable      *bool  `json:"callable,omitempty"`
}

type mcpAdminDetail struct {
	MCPServerView
	SyncError                string                          `json:"syncError,omitempty"`
	ChangedToolModes         []mcpToolModeChange             `json:"changedToolModes,omitempty"`
	HeadersOmitted           int                             `json:"headersOmitted,omitempty"`
	SnapshotWarningsOmitted  int                             `json:"snapshotWarningsOmitted,omitempty"`
	Instructions             string                          `json:"instructions,omitempty"`
	InstructionsTruncated    bool                            `json:"instructionsTruncated,omitempty"`
	ToolModes                map[string]string               `json:"toolModes"`
	ToolModesOmitted         int                             `json:"toolModesOmitted,omitempty"`
	Tools                    []mcpAdminToolSummary           `json:"tools"`
	ToolsOmitted             int                             `json:"toolsOmitted,omitempty"`
	Resources                []model.MCPResourceMeta         `json:"resources"`
	ResourcesOmitted         int                             `json:"resourcesOmitted,omitempty"`
	ResourceTemplates        []model.MCPResourceTemplateMeta `json:"resourceTemplates"`
	ResourceTemplatesOmitted int                             `json:"resourceTemplatesOmitted,omitempty"`
	Bots                     []model.MCPBindingReference     `json:"bots"`
	BotsOmitted              int                             `json:"botsOmitted,omitempty"`
	Automations              []model.MCPBindingReference     `json:"automations"`
	AutomationsOmitted       int                             `json:"automationsOmitted,omitempty"`
}

type mcpAdminListItem struct {
	MCPServerView
	HeadersOmitted          int `json:"headersOmitted,omitzero"`
	SnapshotWarningsOmitted int `json:"snapshotWarningsOmitted,omitzero"`
}

type mcpAdminListOutput struct {
	Items          []mcpAdminListItem `json:"items"`
	ServersOmitted int                `json:"serversOmitted,omitempty"`
}

type mcpProbeToolSummary struct {
	Name         string `json:"name"`
	Title        string `json:"title,omitempty"`
	Description  string `json:"description,omitempty"`
	ReadOnlyHint *bool  `json:"readOnlyHint,omitempty"`
}

type mcpProbeOutput struct {
	OK                    bool                  `json:"ok"`
	ProtocolVersion       string                `json:"protocolVersion,omitempty"`
	ServerName            string                `json:"serverName,omitempty"`
	ServerVersion         string                `json:"serverVersion,omitempty"`
	Instructions          string                `json:"instructions,omitempty"`
	InstructionsTruncated bool                  `json:"instructionsTruncated,omitempty"`
	ResourcesSupported    bool                  `json:"resourcesSupported"`
	ToolCount             int                   `json:"toolCount"`
	Tools                 []mcpProbeToolSummary `json:"tools"`
	ToolsOmitted          int                   `json:"toolsOmitted,omitempty"`
	ResourceCount         int                   `json:"resourceCount"`
	ResourceTemplateCount int                   `json:"resourceTemplateCount,omitempty"`
	Warnings              []string              `json:"warnings,omitempty"`
	WarningsOmitted       int                   `json:"warningsOmitted,omitempty"`
	LatencyMs             int64                 `json:"latencyMs"`
	Error                 string                `json:"error,omitempty"`
}

type mcpMagpieDiscoverOutput struct {
	Found          bool                       `json:"found"`
	RequiresKey    bool                       `json:"requiresKey,omitempty"`
	BaseURL        string                     `json:"baseURL"`
	Version        string                     `json:"version,omitempty"`
	MCPHub         bool                       `json:"mcpHub,omitempty"`
	Servers        []mcpclient.MagpieEndpoint `json:"servers,omitempty"`
	SignedIn       []mcpclient.MagpieEndpoint `json:"signedIn,omitempty"`
	Hub            *mcpclient.MagpieEndpoint  `json:"hub,omitempty"`
	ServersOmitted int                        `json:"serversOmitted,omitempty"`
	Error          string                     `json:"error,omitempty"`
}

const mcpManageSchema = `{` +
	`"type":"object",` +
	`"properties":{` +
	`"op":{"enum":["create","update","sync","delete","probe","discover_magpie"]},` +
	`"server":{"type":"string","minLength":1},` +
	`"slug":{"type":"string","pattern":"^[a-z0-9][a-z0-9_-]{0,31}$"},` +
	`"name":{"type":"string","minLength":1,"maxLength":128},` +
	`"description":{"type":"string","maxLength":500},` +
	`"url":{"type":"string","minLength":1,"maxLength":4096,"pattern":"^https?://"},` +
	`"mode":{"enum":["disabled","enabled","on_demand"]},` +
	`"toolModes":{"type":"object","additionalProperties":{"enum":["disabled","enabled","on_demand","inherit"]}},` +
	`"headers":{"type":"object","maxProperties":32,"additionalProperties":{"type":"string","not":{"pattern":"\\[REDACTED\\]"}}},` +
	`"timeoutSeconds":{"type":"integer","minimum":5,"maximum":600},` +
	`"sync":{"type":"boolean"},` +
	`"force":{"type":"boolean"},` +
	`"baseURL":{"type":"string"},` +
	`"apiKey":{"type":"string","not":{"pattern":"\\[REDACTED\\]"}}` +
	`},` +
	`"required":["op"],` +
	`"additionalProperties":false,` +
	`"allOf":[` +
	`{"if":{"properties":{"op":{"const":"create"}},"required":["op"]},"then":{"required":["slug","name","url"],"properties":{"toolModes":{"type":"object","additionalProperties":{"enum":["disabled","enabled","on_demand"]}}},"not":{"anyOf":[{"required":["server"]},{"required":["force"]},{"required":["baseURL"]},{"required":["apiKey"]}]}}},` +
	`{"if":{"properties":{"op":{"const":"update"}},"required":["op"]},"then":{"required":["server"],"not":{"anyOf":[{"required":["slug"]},{"required":["force"]},{"required":["baseURL"]},{"required":["apiKey"]}]},"anyOf":[{"required":["name"]},{"required":["description"]},{"required":["url"]},{"required":["mode"]},{"required":["toolModes"]},{"required":["headers"]},{"required":["timeoutSeconds"]}]}},` +
	`{"if":{"properties":{"op":{"const":"sync"}},"required":["op"]},"then":{"required":["server"],"maxProperties":2}},` +
	`{"if":{"properties":{"op":{"const":"delete"}},"required":["op"]},"then":{"required":["server"],"not":{"anyOf":[{"required":["slug"]},{"required":["name"]},{"required":["description"]},{"required":["url"]},{"required":["mode"]},{"required":["headers"]},{"required":["toolModes"]},{"required":["timeoutSeconds"]},{"required":["sync"]},{"required":["baseURL"]},{"required":["apiKey"]}]}}},` +
	`{"if":{"properties":{"op":{"const":"probe"}},"required":["op"]},"then":{"anyOf":[{"required":["server"]},{"required":["url"]}],"not":{"anyOf":[{"required":["slug"]},{"required":["name"]},{"required":["description"]},{"required":["mode"]},{"required":["toolModes"]},{"required":["sync"]},{"required":["force"]},{"required":["baseURL"]},{"required":["apiKey"]}]}}},` +
	`{"if":{"properties":{"op":{"const":"discover_magpie"}},"required":["op"]},"then":{"not":{"anyOf":[{"required":["server"]},{"required":["slug"]},{"required":["name"]},{"required":["description"]},{"required":["url"]},{"required":["mode"]},{"required":["headers"]},{"required":["toolModes"]},{"required":["timeoutSeconds"]},{"required":["sync"]},{"required":["force"]}]}}}` +
	`]` +
	`}`

const (
	maxMCPItemDescriptionRunes  = 160
	maxMCPChangedToolModesBytes = 12 * 1024
)

func truncateMCPRunes(s string, maxRunes int) string {
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	if maxRunes <= 1 {
		return "…"
	}
	return string(runes[:maxRunes-1]) + "…"
}

func mcpEncodedSize(v any) int {
	b, err := json.Marshal(v, base.LocalTimes)
	if err != nil {
		return 0
	}
	return len(b)
}

func fitSlicePrefix[T any](orig []T, set func([]T, int), measure func() int, limit int) {
	if len(orig) == 0 || measure() <= limit {
		return
	}
	lo, hi, best := 0, len(orig), 0
	for lo <= hi {
		mid := (lo + hi) / 2
		set(orig[:mid], len(orig)-mid)
		if measure() <= limit {
			best = mid
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	set(orig[:best], len(orig)-best)
}

func shrinkMCPAdminDetail(d mcpAdminDetail) mcpAdminDetail {
	limit := mcpclient.MaxModelOutputBytes
	if mcpEncodedSize(d) <= limit {
		return d
	}
	for i := range d.Tools {
		d.Tools[i].Description = truncateMCPRunes(d.Tools[i].Description, maxMCPItemDescriptionRunes)
	}
	for i := range d.Resources {
		d.Resources[i].Description = truncateMCPRunes(d.Resources[i].Description, maxMCPItemDescriptionRunes)
	}
	for i := range d.ResourceTemplates {
		d.ResourceTemplates[i].Description = truncateMCPRunes(d.ResourceTemplates[i].Description, maxMCPItemDescriptionRunes)
	}
	if mcpEncodedSize(d) <= limit {
		return d
	}
	for i := range d.Tools {
		d.Tools[i].Description = ""
		d.Tools[i].Title = ""
	}
	for i := range d.Resources {
		d.Resources[i].Description = ""
		d.Resources[i].Title = ""
	}
	for i := range d.ResourceTemplates {
		d.ResourceTemplates[i].Description = ""
		d.ResourceTemplates[i].Title = ""
	}
	if mcpEncodedSize(d) <= limit {
		return d
	}

	prioritized := slices.Clone(d.Tools)
	slices.SortStableFunc(prioritized, func(a, b mcpAdminToolSummary) int {
		aOv := a.OverrideMode != ""
		bOv := b.OverrideMode != ""
		if aOv == bOv {
			return 0
		}
		if aOv {
			return -1
		}
		return 1
	})
	measure := func() int { return mcpEncodedSize(d) }
	fitSlicePrefix(prioritized, func(s []mcpAdminToolSummary, om int) { d.Tools, d.ToolsOmitted = s, om }, measure, limit)
	if measure() <= limit {
		return d
	}
	origTemplates := slices.Clone(d.ResourceTemplates)
	fitSlicePrefix(origTemplates, func(s []model.MCPResourceTemplateMeta, om int) {
		d.ResourceTemplates, d.ResourceTemplatesOmitted = s, om
	}, measure, limit)
	if measure() <= limit {
		return d
	}
	origResources := slices.Clone(d.Resources)
	fitSlicePrefix(origResources, func(s []model.MCPResourceMeta, om int) { d.Resources, d.ResourcesOmitted = s, om }, measure, limit)
	if measure() <= limit {
		return d
	}
	origAutos := slices.Clone(d.Automations)
	fitSlicePrefix(origAutos, func(s []model.MCPBindingReference, om int) { d.Automations, d.AutomationsOmitted = s, om }, measure, limit)
	if measure() <= limit {
		return d
	}
	origBots := slices.Clone(d.Bots)
	fitSlicePrefix(origBots, func(s []model.MCPBindingReference, om int) { d.Bots, d.BotsOmitted = s, om }, measure, limit)
	if measure() <= limit {
		return d
	}
	if len(d.ToolModes) > 0 {
		origMap := maps.Clone(d.ToolModes)
		sortedKeys := slices.Sorted(maps.Keys(origMap))
		fitSlicePrefix(sortedKeys, func(keys []string, om int) {
			next := make(map[string]string, len(keys))
			for _, k := range keys {
				next[k] = origMap[k]
			}
			d.ToolModes = next
			d.ToolModesOmitted = om
		}, measure, limit)
		if measure() <= limit {
			return d
		}
	}
	if d.Instructions != "" {
		origRunes := []rune(d.Instructions)
		lo, hi, best := 0, len(origRunes), 0
		for lo <= hi {
			mid := (lo + hi) / 2
			if mid == 0 {
				d.Instructions = ""
			} else {
				d.Instructions = string(origRunes[:mid]) + "…"
			}
			d.InstructionsTruncated = true
			if measure() <= limit {
				best = mid
				lo = mid + 1
			} else {
				hi = mid - 1
			}
		}
		if best == 0 {
			d.Instructions = ""
		} else {
			d.Instructions = string(origRunes[:best]) + "…"
		}
		d.InstructionsTruncated = true
		if measure() <= limit {
			return d
		}
	}
	if len(d.SnapshotWarnings) > 0 && measure() > limit {
		origWarnings := slices.Clone(d.SnapshotWarnings)
		fitSlicePrefix(origWarnings, func(s []string, om int) { d.SnapshotWarnings, d.SnapshotWarningsOmitted = s, om }, measure, limit)
		if measure() <= limit {
			return d
		}
	}
	if d.Description != "" && measure() > limit {
		d.Description = truncateMCPRunes(d.Description, maxMCPItemDescriptionRunes)
		if measure() > limit {
			d.Description = ""
		}
		if measure() <= limit {
			return d
		}
	}
	if len(d.Headers) > 0 && measure() > limit {
		origHeaders := maps.Clone(d.Headers)
		sortedKeys := slices.Collect(maps.Keys(origHeaders))
		slices.SortFunc(sortedKeys, func(a, b string) int {
			if c := cmp.Compare(len(a)+len(origHeaders[a]), len(b)+len(origHeaders[b])); c != 0 {
				return c
			}
			return cmp.Compare(a, b)
		})
		fitSlicePrefix(sortedKeys, func(keys []string, om int) {
			next := make(map[string]string, len(keys))
			for _, k := range keys {
				next[k] = origHeaders[k]
			}
			d.Headers = next
			d.HeadersOmitted = om
		}, measure, limit)
	}
	if measure() > limit && len([]rune(d.URL)) > 256 {
		origURL := d.URL
		origRunes := []rune(origURL)
		lo, hi, best := 1, len(origRunes)-1, 0
		for lo <= hi {
			mid := (lo + hi) / 2
			d.URL = string(origRunes[:mid]) + "…"
			if measure() <= limit {
				best = mid
				lo = mid + 1
			} else {
				hi = mid - 1
			}
		}
		if best > 0 {
			d.URL = string(origRunes[:best]) + "…"
		} else {
			d.URL = truncateMCPRunes(origURL, 256)
		}
	}
	if measure() > limit && (d.LastError != "" || d.SyncError != "") {
		origLast := d.LastError
		origSync := d.SyncError
		lastRunes := []rune(origLast)
		syncRunes := []rune(origSync)
		applyErrLimit := func(maxRunes int) {
			if len(lastRunes) > maxRunes {
				d.LastError = string(lastRunes[:maxRunes]) + "…"
			} else {
				d.LastError = origLast
			}
			if len(syncRunes) > maxRunes {
				d.SyncError = string(syncRunes[:maxRunes]) + "…"
			} else {
				d.SyncError = origSync
			}
		}
		lo, hi, best := 1, max(len(lastRunes), len(syncRunes))-1, 0
		for lo <= hi {
			mid := (lo + hi) / 2
			applyErrLimit(mid)
			if measure() <= limit {
				best = mid
				lo = mid + 1
			} else {
				hi = mid - 1
			}
		}
		if best > 0 {
			applyErrLimit(best)
		} else {
			applyErrLimit(1)
		}
	}
	if measure() > limit && d.URL != "" {
		origRunes := []rune(d.URL)
		lo, hi, best := 1, len(origRunes)-1, 0
		for lo <= hi {
			mid := (lo + hi) / 2
			d.URL = string(origRunes[:mid]) + "…"
			if measure() <= limit {
				best = mid
				lo = mid + 1
			} else {
				hi = mid - 1
			}
		}
		if best > 0 {
			d.URL = string(origRunes[:best]) + "…"
		} else {
			d.URL = "…"
		}
	}
	return d
}

func fitSharedRuneCap(minRunes, maxRunes int, apply func(int), measure func() int, limit int) {
	if minRunes < 1 {
		minRunes = 1
	}
	if maxRunes <= minRunes || measure() <= limit {
		return
	}
	lo, hi, best := minRunes, maxRunes-1, 0
	for lo <= hi {
		mid := (lo + hi) / 2
		apply(mid)
		if measure() <= limit {
			best = mid
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	if best > 0 {
		apply(best)
	} else {
		apply(minRunes)
	}
}

func shrinkMCPAdminList(items []MCPServerView) mcpAdminListOutput {
	list := make([]mcpAdminListItem, len(items))
	for i, item := range items {
		item.SnapshotWarnings = slices.Clone(item.SnapshotWarnings)
		item.Headers = maps.Clone(item.Headers)
		list[i] = mcpAdminListItem{MCPServerView: item}
	}
	out := mcpAdminListOutput{Items: list}
	limit := mcpclient.MaxModelOutputBytes
	measure := func() int { return mcpEncodedSize(out) }
	if measure() <= limit {
		return out
	}
	for i := range out.Items {
		out.Items[i].Description = truncateMCPRunes(out.Items[i].Description, maxMCPItemDescriptionRunes)
	}
	if measure() <= limit {
		return out
	}
	for i := range out.Items {
		out.Items[i].Description = ""
	}
	if measure() <= limit {
		return out
	}

	maxWarnings := 0
	origWarnings := make([][]string, len(out.Items))
	for i := range out.Items {
		origWarnings[i] = slices.Clone(out.Items[i].SnapshotWarnings)
		if len(origWarnings[i]) > maxWarnings {
			maxWarnings = len(origWarnings[i])
		}
	}
	if maxWarnings > 0 {
		applyWarnCap := func(capCount int) {
			for i := range out.Items {
				if len(origWarnings[i]) > capCount {
					out.Items[i].SnapshotWarnings = origWarnings[i][:capCount]
					out.Items[i].SnapshotWarningsOmitted = len(origWarnings[i]) - capCount
				} else {
					out.Items[i].SnapshotWarnings = origWarnings[i]
					out.Items[i].SnapshotWarningsOmitted = 0
				}
			}
		}
		lo, hi, best := 0, maxWarnings, -1
		for lo <= hi {
			mid := (lo + hi) / 2
			applyWarnCap(mid)
			if measure() <= limit {
				best = mid
				lo = mid + 1
			} else {
				hi = mid - 1
			}
		}
		if best >= 0 {
			applyWarnCap(best)
		} else {
			applyWarnCap(0)
		}
		if measure() <= limit {
			return out
		}
	}

	type headerBudgetItem struct {
		idx        int
		totalBytes int
		orig       map[string]string
		sortedKeys []string
	}
	hdrItems := make([]headerBudgetItem, 0, len(out.Items))
	for i := range out.Items {
		if len(out.Items[i].Headers) == 0 {
			continue
		}
		orig := maps.Clone(out.Items[i].Headers)
		keys := slices.Collect(maps.Keys(orig))
		total := 0
		for _, k := range keys {
			total += len(k) + len(orig[k])
		}
		slices.SortFunc(keys, func(a, b string) int {
			if c := cmp.Compare(len(a)+len(orig[a]), len(b)+len(orig[b])); c != 0 {
				return c
			}
			return cmp.Compare(a, b)
		})
		hdrItems = append(hdrItems, headerBudgetItem{idx: i, totalBytes: total, orig: orig, sortedKeys: keys})
	}
	slices.SortFunc(hdrItems, func(a, b headerBudgetItem) int {
		if c := cmp.Compare(b.totalBytes, a.totalBytes); c != 0 {
			return c
		}
		return cmp.Compare(a.idx, b.idx)
	})
	for _, hi := range hdrItems {
		if hi.totalBytes <= 512 || measure() <= limit {
			break
		}
		idx := hi.idx
		orig := hi.orig
		fitSlicePrefix(hi.sortedKeys, func(keys []string, om int) {
			next := make(map[string]string, len(keys))
			for _, k := range keys {
				next[k] = orig[k]
			}
			out.Items[idx].Headers = next
			out.Items[idx].HeadersOmitted = om
		}, measure, limit)
	}
	if measure() <= limit {
		return out
	}

	maxErrRunes := 0
	origErrs := make([][]rune, len(out.Items))
	origErrStrs := make([]string, len(out.Items))
	for i := range out.Items {
		origErrStrs[i] = out.Items[i].LastError
		origErrs[i] = []rune(out.Items[i].LastError)
		if len(origErrs[i]) > maxErrRunes {
			maxErrRunes = len(origErrs[i])
		}
	}
	if maxErrRunes > 200 {
		fitSharedRuneCap(200, maxErrRunes, func(capRunes int) {
			for i := range out.Items {
				if len(origErrs[i]) > capRunes {
					out.Items[i].LastError = string(origErrs[i][:capRunes]) + "…"
				} else {
					out.Items[i].LastError = origErrStrs[i]
				}
			}
		}, measure, limit)
		if measure() <= limit {
			return out
		}
	}

	maxURLRunes := 0
	origURLs := make([][]rune, len(out.Items))
	origURLStrs := make([]string, len(out.Items))
	for i := range out.Items {
		origURLStrs[i] = out.Items[i].URL
		origURLs[i] = []rune(out.Items[i].URL)
		if len(origURLs[i]) > maxURLRunes {
			maxURLRunes = len(origURLs[i])
		}
	}
	if maxURLRunes > 256 {
		fitSharedRuneCap(256, maxURLRunes, func(capRunes int) {
			for i := range out.Items {
				if len(origURLs[i]) > capRunes {
					out.Items[i].URL = string(origURLs[i][:capRunes]) + "…"
				} else {
					out.Items[i].URL = origURLStrs[i]
				}
			}
		}, measure, limit)
		if measure() <= limit {
			return out
		}
	}

	orig := slices.Clone(out.Items)
	fitSlicePrefix(orig, func(s []mcpAdminListItem, om int) { out.Items, out.ServersOmitted = s, om }, measure, limit)
	return out
}

func shrinkMCPProbeOutput(out mcpProbeOutput) mcpProbeOutput {
	limit := mcpclient.MaxModelOutputBytes
	measure := func() int { return mcpEncodedSize(out) }
	if measure() <= limit {
		return out
	}
	for i := range out.Tools {
		out.Tools[i].Description = truncateMCPRunes(out.Tools[i].Description, maxMCPItemDescriptionRunes)
	}
	if measure() <= limit {
		return out
	}
	for i := range out.Tools {
		out.Tools[i].Description = ""
		out.Tools[i].Title = ""
	}
	if measure() <= limit {
		return out
	}
	if len(out.Warnings) > 0 && measure() > limit {
		origWarnings := slices.Clone(out.Warnings)
		fitSlicePrefix(origWarnings, func(s []string, om int) { out.Warnings, out.WarningsOmitted = s, om }, measure, limit)
		if measure() <= limit {
			return out
		}
	}
	origTools := slices.Clone(out.Tools)
	fitSlicePrefix(origTools, func(s []mcpProbeToolSummary, om int) { out.Tools, out.ToolsOmitted = s, om }, measure, limit)
	if measure() <= limit {
		return out
	}
	if out.Instructions != "" {
		origRunes := []rune(out.Instructions)
		lo, hi, best := 0, len(origRunes), 0
		for lo <= hi {
			mid := (lo + hi) / 2
			if mid == 0 {
				out.Instructions = ""
			} else {
				out.Instructions = string(origRunes[:mid]) + "…"
			}
			out.InstructionsTruncated = true
			if measure() <= limit {
				best = mid
				lo = mid + 1
			} else {
				hi = mid - 1
			}
		}
		if best == 0 {
			out.Instructions = ""
		} else {
			out.Instructions = string(origRunes[:best]) + "…"
		}
		out.InstructionsTruncated = true
		if measure() <= limit {
			return out
		}
	}
	if measure() > limit && (out.ServerName != "" || out.ServerVersion != "") {
		origName := out.ServerName
		origVer := out.ServerVersion
		nameRunes := []rune(origName)
		verRunes := []rune(origVer)
		fitSharedRuneCap(1, max(len(nameRunes), len(verRunes)), func(capRunes int) {
			if len(nameRunes) > capRunes {
				out.ServerName = string(nameRunes[:capRunes]) + "…"
			} else {
				out.ServerName = origName
			}
			if len(verRunes) > capRunes {
				out.ServerVersion = string(verRunes[:capRunes]) + "…"
			} else {
				out.ServerVersion = origVer
			}
		}, measure, limit)
		if measure() <= limit {
			return out
		}
	}
	if measure() > limit && out.Error != "" {
		origErr := out.Error
		errRunes := []rune(origErr)
		fitSharedRuneCap(1, len(errRunes), func(capRunes int) {
			if len(errRunes) > capRunes {
				out.Error = string(errRunes[:capRunes]) + "…"
			} else {
				out.Error = origErr
			}
		}, measure, limit)
	}
	return out
}

func shrinkMCPMagpieOutput(res mcpclient.MagpieDiscoverResult) mcpMagpieDiscoverOutput {
	out := mcpMagpieDiscoverOutput{
		Found:       res.Found,
		RequiresKey: res.RequiresKey,
		BaseURL:     res.BaseURL,
		Version:     res.Version,
		MCPHub:      res.MCPHub,
		Servers:     slices.Clone(res.Servers),
		SignedIn:    slices.Clone(res.SignedIn),
		Error:       res.Error,
	}
	if res.Hub != nil {
		hubCopy := *res.Hub
		out.Hub = &hubCopy
	}
	limit := mcpclient.MaxModelOutputBytes
	measure := func() int { return mcpEncodedSize(out) }
	if measure() <= limit {
		return out
	}
	for i := range out.Servers {
		out.Servers[i].Description = truncateMCPRunes(out.Servers[i].Description, maxMCPItemDescriptionRunes)
	}
	for i := range out.SignedIn {
		out.SignedIn[i].Description = truncateMCPRunes(out.SignedIn[i].Description, maxMCPItemDescriptionRunes)
	}
	if out.Hub != nil {
		out.Hub.Description = truncateMCPRunes(out.Hub.Description, maxMCPItemDescriptionRunes)
	}
	if measure() <= limit {
		return out
	}
	for i := range out.Servers {
		out.Servers[i].Description = ""
	}
	for i := range out.SignedIn {
		out.SignedIn[i].Description = ""
	}
	if out.Hub != nil {
		out.Hub.Description = ""
	}
	if measure() <= limit {
		return out
	}
	origSignedIn := slices.Clone(out.SignedIn)
	signedInOmitted := 0
	fitSlicePrefix(origSignedIn, func(s []mcpclient.MagpieEndpoint, om int) {
		out.SignedIn = s
		signedInOmitted = om
		out.ServersOmitted = signedInOmitted
	}, measure, limit)
	if measure() <= limit {
		return out
	}
	origServers := slices.Clone(out.Servers)
	fitSlicePrefix(origServers, func(s []mcpclient.MagpieEndpoint, om int) {
		out.Servers = s
		out.ServersOmitted = signedInOmitted + om
	}, measure, limit)
	if measure() > limit && out.Error != "" {
		origErr := out.Error
		errRunes := []rune(origErr)
		fitSharedRuneCap(1, len(errRunes), func(capRunes int) {
			if len(errRunes) > capRunes {
				out.Error = string(errRunes[:capRunes]) + "…"
			} else {
				out.Error = origErr
			}
		}, measure, limit)
	}
	return out
}

func redactMagpieDiscoverResult(res mcpclient.MagpieDiscoverResult, apiKey string) mcpclient.MagpieDiscoverResult {
	if strings.TrimSpace(apiKey) == "" {
		return res
	}
	redactor := mcpclient.NewMetadataSecretRedactor(res.BaseURL, nil, apiKey)
	redactEndpoint := func(ep mcpclient.MagpieEndpoint) mcpclient.MagpieEndpoint {
		ep.Name = redactor.Redact(ep.Name)
		ep.Description = redactor.Redact(ep.Description)
		return ep
	}
	res.Version = redactor.Redact(res.Version)
	res.Error = redactor.Redact(res.Error)
	if res.Hub != nil {
		hubCopy := redactEndpoint(*res.Hub)
		res.Hub = &hubCopy
	}
	if len(res.Servers) > 0 {
		servers := slices.Clone(res.Servers)
		for i := range servers {
			servers[i] = redactEndpoint(servers[i])
		}
		res.Servers = servers
	}
	if len(res.SignedIn) > 0 {
		signedIn := slices.Clone(res.SignedIn)
		for i := range signedIn {
			signedIn[i] = redactEndpoint(signedIn[i])
		}
		res.SignedIn = signedIn
	}
	return res
}

func compactMCPAdminDetail(detail MCPServerDetail) mcpAdminDetail {
	tools := make([]mcpAdminToolSummary, 0, len(detail.Tools))
	for _, t := range detail.Tools {
		item := mcpAdminToolSummary{
			Name:          t.Name,
			Title:         t.Title,
			Description:   t.Description,
			ReadOnlyHint:  t.ReadOnlyHint,
			EffectiveMode: t.EffectiveMode,
			OverrideMode:  t.OverrideMode,
		}
		if t.EffectiveMode == model.MCPServerModeDisabled {
			notCallable := false
			item.Callable = &notCallable
		}
		tools = append(tools, item)
	}
	toolModes := detail.ToolModes
	if toolModes == nil {
		toolModes = map[string]string{}
	}
	resources := detail.Resources
	if resources == nil {
		resources = []model.MCPResourceMeta{}
	}
	templates := detail.ResourceTemplates
	if templates == nil {
		templates = []model.MCPResourceTemplateMeta{}
	}
	bots := detail.Bots
	if bots == nil {
		bots = []model.MCPBindingReference{}
	}
	automations := detail.Automations
	if automations == nil {
		automations = []model.MCPBindingReference{}
	}
	return mcpAdminDetail{
		MCPServerView:     detail.MCPServerView,
		Instructions:      detail.Instructions,
		ToolModes:         toolModes,
		Tools:             tools,
		Resources:         resources,
		ResourceTemplates: templates,
		Bots:              bots,
		Automations:       automations,
	}
}

func collectMCPManageSecrets(headers map[string]string, apiKey string) []string {
	var secrets []string
	for k, v := range headers {
		if len(v) < 3 || v == "[REDACTED]" {
			continue
		}
		if !isSensitiveKey(k) && len(v) < 8 {
			continue
		}
		secrets = append(secrets, v)
		if cred := extractAuthSchemeCredential(v); len(cred) >= 3 && cred != "[REDACTED]" {
			secrets = append(secrets, cred)
		}
	}
	if len(apiKey) >= 3 && apiKey != "[REDACTED]" {
		secrets = append(secrets, apiKey)
		if cred := extractAuthSchemeCredential(apiKey); len(cred) >= 3 && cred != "[REDACTED]" {
			secrets = append(secrets, cred)
		}
	}
	return secrets
}

func sanitizeMCPManageError(err error, headers map[string]string, apiKey string) error {
	if err == nil {
		return nil
	}
	secrets := collectMCPManageSecrets(headers, apiKey)
	desc := errors.Describe(err)
	safeMsg := RedactSensitiveText(desc.Message, secrets...)
	safeDetail := RedactSensitiveText(desc.Detail, secrets...)
	if safeMsg == desc.Message && safeDetail == desc.Detail {
		return err
	}
	return errors.Define(desc.Code, desc.Kind, safeMsg, desc.Hint).New(safeDetail)
}

func wrapMCPPreDispatchError(err error, headers map[string]string, apiKey string) error {
	if err == nil {
		return nil
	}
	err = sanitizeMCPManageError(err, headers, apiKey)
	if agenttool.IsPolicyDenial(err) {
		return err
	}
	if errors.Is(err, errors.ErrInvalidArgument) || errors.Is(err, errors.ErrNotFound) || errors.Is(err, errors.ErrConflict) || errors.Is(err, errors.ErrPermissionDenied) {
		if !agenttool.IsPreDispatchError(err) {
			err = agenttool.PreDispatchError(err)
		}
		return agenttool.Correctable(err)
	}
	return err
}

func mcpPreDispatchInvalidArg(msg string) error {
	return agenttool.Correctable(agenttool.PreDispatchError(errors.ErrInvalidArgument.New(msg)))
}

func formatMCPDeleteConflictDetail(ref string, bots, automations []model.MCPBindingReference) string {
	const maxListed = 20
	total := len(bots) + len(automations)
	parts := make([]string, 0, min(total, maxListed))
	appendRef := func(kind string, r model.MCPBindingReference) {
		if len(parts) >= maxListed {
			return
		}
		label := strings.TrimSpace(r.Name)
		if label != "" {
			parts = append(parts, fmt.Sprintf("%s %q (%s)", kind, label, r.ID))
		} else {
			parts = append(parts, fmt.Sprintf("%s %s", kind, r.ID))
		}
	}
	for _, b := range bots {
		appendRef("Bot", b)
	}
	for _, a := range automations {
		appendRef("Automation", a)
	}
	summary := strings.Join(parts, ", ")
	if total > maxListed {
		summary += fmt.Sprintf(", and %d more", total-maxListed)
	}
	return fmt.Sprintf("MCP server %q is still referenced by %s.", ref, summary)
}

func diffMCPToolModes(patch, before, after map[string]string) []mcpToolModeChange {
	if len(patch) == 0 {
		return nil
	}
	out := make([]mcpToolModeChange, 0, len(patch))
	for _, name := range slices.Sorted(maps.Keys(patch)) {
		from := before[name]
		if from == "" {
			from = model.MCPToolModeInherit
		}
		to := after[name]
		if to == "" {
			to = model.MCPToolModeInherit
		}
		if from != to {
			out = append(out, mcpToolModeChange{Name: name, From: from, To: to})
		}
	}
	return out
}

func redactMCPAdminDetail(d mcpAdminDetail, redact func(string) string) mcpAdminDetail {
	if redact == nil {
		return d
	}
	d.Name = redact(d.Name)
	d.Description = redact(d.Description)
	d.ServerName = redact(d.ServerName)
	d.ServerVersion = redact(d.ServerVersion)
	d.Instructions = redact(d.Instructions)
	d.LastError = redact(d.LastError)
	d.SyncError = redact(d.SyncError)
	if len(d.SnapshotWarnings) > 0 {
		warnings := slices.Clone(d.SnapshotWarnings)
		for i := range warnings {
			warnings[i] = redact(warnings[i])
		}
		d.SnapshotWarnings = warnings
	}
	if len(d.Tools) > 0 {
		tools := slices.Clone(d.Tools)
		for i := range tools {
			tools[i].Title = redact(tools[i].Title)
			tools[i].Description = redact(tools[i].Description)
		}
		d.Tools = tools
	}
	if len(d.Resources) > 0 {
		resources := slices.Clone(d.Resources)
		for i := range resources {
			resources[i].Name = redact(resources[i].Name)
			resources[i].Title = redact(resources[i].Title)
			resources[i].Description = redact(resources[i].Description)
		}
		d.Resources = resources
	}
	if len(d.ResourceTemplates) > 0 {
		templates := slices.Clone(d.ResourceTemplates)
		for i := range templates {
			templates[i].Name = redact(templates[i].Name)
			templates[i].Title = redact(templates[i].Title)
			templates[i].Description = redact(templates[i].Description)
		}
		d.ResourceTemplates = templates
	}
	return d
}

func mcpToolModesExceedOutputBudget(before MCPServerDetail, in mcpManageInput) bool {
	if in.ToolModes == nil || len(*in.ToolModes) == 0 {
		return false
	}
	worstCase := make([]mcpToolModeChange, 0, len(*in.ToolModes))
	for _, name := range slices.Sorted(maps.Keys(*in.ToolModes)) {
		to := (*in.ToolModes)[name]
		from := model.MCPServerModeOnDemand
		if to == model.MCPServerModeOnDemand {
			from = model.MCPServerModeDisabled
		}
		worstCase = append(worstCase, mcpToolModeChange{Name: name, From: from, To: to})
	}
	if mcpEncodedSize(worstCase) > maxMCPChangedToolModesBytes {
		return true
	}
	shell := compactMCPAdminDetail(before)
	if in.Name != nil {
		shell.Name = strings.TrimSpace(*in.Name)
	}
	if in.URL != nil {
		shell.URL = strings.TrimSpace(*in.URL)
	}
	if in.Mode != nil {
		shell.Mode = *in.Mode
	}
	shell.Description = ""
	shell.Headers = map[string]string{}
	shell.SnapshotWarnings = nil
	shell.Instructions = ""
	shell.ToolModes = map[string]string{}
	shell.Tools = []mcpAdminToolSummary{}
	shell.Resources = []model.MCPResourceMeta{}
	shell.ResourceTemplates = []model.MCPResourceTemplateMeta{}
	shell.Bots = []model.MCPBindingReference{}
	shell.Automations = []model.MCPBindingReference{}
	shell.InstructionsTruncated = true
	shell.HeadersOmitted = 999
	shell.SnapshotWarningsOmitted = 999
	shell.ToolModesOmitted = 999
	shell.ToolsOmitted = 999
	shell.ResourcesOmitted = 999
	shell.ResourceTemplatesOmitted = 999
	shell.BotsOmitted = 999
	shell.AutomationsOmitted = 999
	shell.ChangedToolModes = worstCase
	headroom := 256
	if (in.Sync != nil && *in.Sync) || in.URL != nil || in.Headers != nil || (in.Mode != nil && *in.Mode != model.MCPServerModeDisabled && before.Mode == model.MCPServerModeDisabled) || before.LastSyncedAt.IsZero() || before.LastError != "" {
		headroom = 512
	}
	return mcpEncodedSize(shell) > mcpclient.MaxModelOutputBytes-headroom
}

func validateMCPManageArgs(raw jsontext.Value) error {
	var in mcpManageInput
	if err := json.Unmarshal(raw, &in, json.RejectUnknownMembers(true)); err != nil {
		return errors.ErrInvalidArgument.New("Invalid tool arguments; check the declared field names and types")
	}
	var inputHeaders map[string]string
	if in.Headers != nil {
		inputHeaders = *in.Headers
		for k, v := range inputHeaders {
			if strings.Contains(v, "[REDACTED]") {
				return errors.ErrInvalidArgument.Newf("Header %q must not contain the [REDACTED] display placeholder; omit headers to keep existing values or pass masked values from mcp.list({server, includeAll: true}).", k)
			}
		}
		if err := model.ValidateMCPHeaders(inputHeaders); err != nil {
			return sanitizeMCPManageError(err, inputHeaders, in.APIKey)
		}
	}
	if strings.Contains(in.APIKey, "[REDACTED]") {
		return errors.ErrInvalidArgument.New("apiKey must not contain the [REDACTED] display placeholder.")
	}
	if in.Name != nil {
		if err := model.ValidateMCPName(*in.Name); err != nil {
			return sanitizeMCPManageError(err, inputHeaders, in.APIKey)
		}
	}
	if in.Description != nil {
		if err := model.ValidateMCPDescription(*in.Description); err != nil {
			return sanitizeMCPManageError(err, inputHeaders, in.APIKey)
		}
	}
	if in.URL != nil {
		if err := model.ValidateMCPURL(strings.TrimSpace(*in.URL)); err != nil {
			return sanitizeMCPManageError(err, inputHeaders, in.APIKey)
		}
	}
	if in.TimeoutSeconds != nil {
		if err := model.ValidateMCPTimeoutSeconds(*in.TimeoutSeconds); err != nil {
			return sanitizeMCPManageError(err, inputHeaders, in.APIKey)
		}
	}
	switch in.Op {
	case "create":
		if err := model.ValidateMCPSlug(in.Slug); err != nil {
			return sanitizeMCPManageError(err, inputHeaders, in.APIKey)
		}
		if in.Name == nil || in.URL == nil {
			return errors.ErrInvalidArgument.New("create requires slug, name, and url")
		}
		if in.ToolModes != nil {
			if _, err := model.ValidateMCPToolModes(*in.ToolModes); err != nil {
				return sanitizeMCPManageError(err, inputHeaders, in.APIKey)
			}
		}
		if in.Mode != nil && *in.Mode == model.MCPServerModeDisabled && in.Sync != nil && *in.Sync {
			return errors.ErrInvalidArgument.New("Cannot sync a disabled MCP server; set mode to enabled or on_demand first.")
		}
	case "update":
		if strings.TrimSpace(in.Server) == "" {
			return errors.ErrInvalidArgument.New("update requires server (slug or ID)")
		}
		if in.ToolModes != nil {
			if _, err := model.ValidateMCPToolModePatch(*in.ToolModes); err != nil {
				return sanitizeMCPManageError(err, inputHeaders, in.APIKey)
			}
		}
		if in.Mode != nil && *in.Mode == model.MCPServerModeDisabled && in.Sync != nil && *in.Sync {
			return errors.ErrInvalidArgument.New("Cannot sync a disabled MCP server; set mode to enabled or on_demand first.")
		}
	case "sync":
		if strings.TrimSpace(in.Server) == "" {
			return errors.ErrInvalidArgument.New("sync requires server (slug or ID)")
		}
	case "delete":
		if strings.TrimSpace(in.Server) == "" {
			return errors.ErrInvalidArgument.New("delete requires server (slug or ID)")
		}
	case "probe":
		if in.Server != "" && strings.TrimSpace(in.Server) == "" {
			return errors.ErrInvalidArgument.New("probe server must not be blank")
		}
		if strings.TrimSpace(in.Server) == "" && (in.URL == nil || strings.TrimSpace(*in.URL) == "") {
			return errors.ErrInvalidArgument.New("probe requires server and/or url")
		}
	case "discover_magpie":
		if trimmed := strings.TrimSpace(in.BaseURL); trimmed != "" {
			if err := model.ValidateMCPURL(trimmed); err != nil {
				return sanitizeMCPManageError(err, inputHeaders, in.APIKey)
			}
		}
	}
	return nil
}

func compactMCPProbeOutput(res mcpclient.ProbeResult, headers map[string]string) mcpProbeOutput {
	tools := make([]mcpProbeToolSummary, 0, len(res.Snapshot.Tools))
	for _, t := range res.Snapshot.Tools {
		tools = append(tools, mcpProbeToolSummary{
			Name:         t.Name,
			Title:        t.Title,
			Description:  t.Description,
			ReadOnlyHint: t.ReadOnlyHint,
		})
	}
	errMsg := res.Error
	if errMsg != "" {
		errMsg = RedactSensitiveText(errMsg, collectMCPManageSecrets(headers, "")...)
	}
	return shrinkMCPProbeOutput(mcpProbeOutput{
		OK:                    res.OK,
		ProtocolVersion:       res.Snapshot.ProtocolVersion,
		ServerName:            res.Snapshot.ServerName,
		ServerVersion:         res.Snapshot.ServerVersion,
		Instructions:          res.Snapshot.Instructions,
		ResourcesSupported:    res.Snapshot.ResourcesSupported,
		ToolCount:             len(res.Snapshot.Tools),
		Tools:                 tools,
		ResourceCount:         len(res.Snapshot.Resources),
		ResourceTemplateCount: len(res.Snapshot.ResourceTemplates),
		Warnings:              slices.Clone(res.Snapshot.Warnings),
		LatencyMs:             res.LatencyMs,
		Error:                 errMsg,
	})
}

type mcpListServerItem struct {
	ID           base.MCPServerID `json:"id"`
	Slug         string           `json:"slug"`
	Name         string           `json:"name"`
	Description  string           `json:"description,omitempty"`
	ToolCount    int              `json:"toolCount"`
	HasResources bool             `json:"hasResources,omitempty"`
	Summary      string           `json:"summary,omitempty"`
}

type mcpListServerDetail struct {
	ID           base.MCPServerID `json:"id"`
	Slug         string           `json:"slug"`
	Name         string           `json:"name"`
	Description  string           `json:"description,omitempty"`
	Instructions string           `json:"instructions,omitempty"`
	HasResources bool             `json:"hasResources,omitempty"`
	Tools        []string         `json:"tools"`
}

type mcpResourceListInput struct {
	Server string `json:"server"`
	Cursor string `json:"cursor"`
}

type mcpResourceReadInput struct {
	Server string `json:"server"`
	URI    string `json:"uri"`
}

func mcpResourceListEntry(accounts Accounts, provider MCPProvider, def agenttool.ToolDefinition, fetch func(ctx context.Context, srv *MCPScopedServer, cursor string) (any, error)) agenttool.Entry {
	return agenttool.Entry{
		Definition: def,
		Execute: func(ctx context.Context, _ agenttool.ResolvedTool, raw jsontext.Value) (string, error) {
			agenttool.PreWrite(ctx)
			a, err := authorize(ctx, accounts, def.ManagementOnly)
			if err != nil {
				return "", err
			}
			if def.ManagementOnly && !a.global {
				return "", errors.ErrPermissionDenied.New("Global management requires the morning chat entry")
			}
			var in mcpResourceListInput
			if err := json.Unmarshal(raw, &in, json.RejectUnknownMembers(true)); err != nil {
				return "", agenttool.Correctable(errors.ErrInvalidArgument.Wrap(err, "Invalid tool arguments; check the declared field names and types"))
			}
			srv, err := resolveResourceServer(ctx, a, provider, in.Server)
			if err != nil {
				if agenttool.IsCorrectable(err) {
					return "", err
				}
				return "", agenttool.Correctable(err)
			}
			res, err := fetch(ctx, srv, in.Cursor)
			if err != nil {
				if agenttool.IsPreDispatchError(err) {
					return "", err
				}
				if mcpclient.IsPreDispatch(err) {
					return "", agenttool.PreDispatchError(agenttool.Unavailable(err))
				}
				if errors.Is(err, errors.ErrConflict) {
					return "", agenttool.Correctable(agenttool.PreDispatchError(err))
				}
				return "", agenttool.Correctable(err)
			}
			agenttool.MarkWriteStarted(ctx)
			encoded, err := json.Marshal(res, base.LocalTimes)
			if err != nil {
				return "", err
			}
			if MCPCallModeFrom(ctx) == mcpclient.CallModeModel {
				out, trunc, _ := mcpclient.TruncateModelOutput(string(encoded), mcpclient.MaxModelOutputBytes)
				if trunc > 0 {
					recordMCPCallMeta(ctx, "", trunc)
				}
				return out, nil
			}
			return string(encoded), nil
		},
	}
}

// MCPEntries registers the 5 built-in MCP discovery, management, and resource tools under domain "mcp".
func MCPEntries(accounts Accounts, provider MCPProvider) []agenttool.Entry {
	admin, _ := provider.(MCPAdmin)
	resourceListDef := builtin(
		"mcp.resource_list",
		"List MCP resources",
		"List one page of static resources from an accessible MCP Server that supports resources (filtering out ui:// URIs).",
		true,
		true,
		60,
		object(`"server":{"type":"string"},"cursor":{"type":"string"}`, "server"),
		"mcp", "resources", "list",
	)
	resourceTemplatesDef := builtin(
		"mcp.resource_templates",
		"List MCP resource templates",
		"List one page of RFC 6570 resource templates from an accessible MCP Server that supports resources (filtering out ui:// templates).",
		true,
		true,
		60,
		object(`"server":{"type":"string"},"cursor":{"type":"string"}`, "server"),
		"mcp", "resources", "templates",
	)
	resourceReadDef := builtin(
		"mcp.resource_read",
		"Read MCP resource",
		"Read one resource URI from an accessible MCP Server that supports resources. Rejects ui:// URIs, replaces binary blobs with placeholders, and truncates model-facing text to 20 KiB.",
		true,
		true,
		60,
		object(`"server":{"type":"string"},"uri":{"type":"string"}`, "server", "uri"),
		"mcp", "resources", "read",
	)
	manageEntry := entry(accounts, builtin(
		"mcp.manage",
		"Manage MCP servers",
		"Manage external Streamable HTTP MCP servers (no stdio or legacy SSE). Put credentials in headers (a string map like {\"Authorization\":\"Bearer <token>\"}), never in URL paths or query parameters; [REDACTED] is a display placeholder and cannot be echoed back. op create adds a server (mode defaults to on_demand; sync defaults to true unless mode is disabled; toolModes cannot use inherit) and returns id and synced tools for bot.save/automation.save mcpBindings. op update updates server (slug or ID); toolModes key-merges overrides (\"inherit\" deletes an override, untouched overrides remain intact) and returns changedToolModes; omit headers to preserve existing values (changing url clears cached snapshot and requires re-entering headers); omitting sync auto-syncs when url/headers change, re-enabling from disabled, or snapshot is empty or errored. op sync refreshes capabilities (rejected on disabled servers). op delete removes server (returns 409 referencing Bots and Automations unless force:true after user confirmation). op probe tests connectivity statelessly (allowed on disabled servers). op discover_magpie scans a local or specified baseURL Magpie gateway.",
		false,
		true,
		35,
		mcpManageSchema,
		"mcp", "server", "configure", "add", "update", "delete", "sync", "probe", "magpie", "connect", "disable", "tool", "discover",
	), func(ctx context.Context, a Access, in mcpManageInput) (any, error) {
		if a.ExcludeExternalMCP {
			return nil, errors.ErrPermissionDenied
		}
		if err := CanManageMCP(ctx); err != nil {
			return nil, err
		}
		if isRuntimeContext(ctx) {
			return nil, mcpManageRuntimeDeny()
		}
		if admin == nil {
			return nil, agenttool.PreDispatchError(errors.ErrUnavailable.New("MCP administration service is unavailable."))
		}
		var inputHeaders map[string]string
		if in.Headers != nil {
			inputHeaders = *in.Headers
			for k, v := range inputHeaders {
				if strings.Contains(v, "[REDACTED]") {
					return nil, mcpPreDispatchInvalidArg(fmt.Sprintf("Header %q must not contain the [REDACTED] display placeholder; omit headers to keep existing values or pass masked values from mcp.list({server, includeAll: true}).", k))
				}
			}
		}
		if strings.Contains(in.APIKey, "[REDACTED]") {
			return nil, mcpPreDispatchInvalidArg("apiKey must not contain the [REDACTED] display placeholder.")
		}

		switch in.Op {
		case "create":
			if strings.TrimSpace(in.Slug) == "" || in.Name == nil || strings.TrimSpace(*in.Name) == "" || in.URL == nil || strings.TrimSpace(*in.URL) == "" {
				return nil, mcpPreDispatchInvalidArg("create requires slug, name, and url")
			}
			if in.Server != "" || in.Force != nil || in.BaseURL != "" || in.APIKey != "" {
				return nil, mcpPreDispatchInvalidArg("create does not accept server, force, baseURL, or apiKey")
			}
			var toolModes map[string]string
			if in.ToolModes != nil {
				toolModes = *in.ToolModes
				for k, v := range toolModes {
					if v == model.MCPToolModeInherit {
						return nil, mcpPreDispatchInvalidArg(fmt.Sprintf("create does not accept toolModes[%q]=\"inherit\"; omit the tool to inherit server mode.", k))
					}
				}
			}
			finalMode := model.MCPServerModeOnDemand
			if in.Mode != nil && strings.TrimSpace(*in.Mode) != "" {
				finalMode = *in.Mode
			}
			syncNow := true
			if finalMode == model.MCPServerModeDisabled {
				if in.Sync != nil && *in.Sync {
					return nil, mcpPreDispatchInvalidArg("Cannot sync a disabled MCP server; set mode to enabled or on_demand first.")
				}
				syncNow = false
			} else if in.Sync != nil {
				syncNow = *in.Sync
			}
			desc := ""
			if in.Description != nil {
				desc = *in.Description
			}
			var timeout int64
			if in.TimeoutSeconds != nil {
				timeout = *in.TimeoutSeconds
			}
			detail, err := admin.Create(ctx, MCPServerCreateInput{
				Slug:           in.Slug,
				Name:           *in.Name,
				Description:    desc,
				URL:            *in.URL,
				Mode:           finalMode,
				ToolModes:      toolModes,
				Headers:        inputHeaders,
				TimeoutSeconds: timeout,
			}, syncNow)
			if err != nil {
				return nil, wrapMCPPreDispatchError(err, inputHeaders, "")
			}
			out := compactMCPAdminDetail(detail)
			if syncNow && detail.LastError != "" {
				out.SyncError = detail.LastError
			}
			out = redactMCPAdminDetail(out, admin.ServerTextRedactor(ctx, detail.ID))
			return shrinkMCPAdminDetail(out), nil

		case "update":
			if strings.TrimSpace(in.Server) == "" {
				return nil, mcpPreDispatchInvalidArg("update requires server (slug or ID)")
			}
			if in.Slug != "" || in.Force != nil || in.BaseURL != "" || in.APIKey != "" {
				return nil, mcpPreDispatchInvalidArg("update does not accept slug, force, baseURL, or apiKey")
			}
			if in.Name == nil && in.Description == nil && in.URL == nil && in.Mode == nil && in.ToolModes == nil && in.Headers == nil && in.TimeoutSeconds == nil {
				return nil, mcpPreDispatchInvalidArg("update requires at least one field to change (name, description, url, mode, toolModes, headers, or timeoutSeconds); use op sync to refresh capabilities")
			}
			if in.Mode != nil && *in.Mode == model.MCPServerModeDisabled && in.Sync != nil && *in.Sync {
				return nil, mcpPreDispatchInvalidArg("Cannot sync a disabled MCP server; set mode to enabled or on_demand first.")
			}
			id, err := admin.ResolveServerID(ctx, in.Server)
			if err != nil {
				return nil, wrapMCPPreDispatchError(err, inputHeaders, "")
			}
			before, err := admin.Get(ctx, id)
			if err != nil {
				return nil, wrapMCPPreDispatchError(err, inputHeaders, "")
			}
			if in.Mode == nil && before.Mode == model.MCPServerModeDisabled && in.Sync != nil && *in.Sync {
				return nil, mcpPreDispatchInvalidArg("Cannot sync a disabled MCP server; set mode to enabled or on_demand first.")
			}
			if mcpToolModesExceedOutputBudget(before, in) {
				return nil, mcpPreDispatchInvalidArg("Updating too many toolModes in a single call would exceed the 20 KiB response limit; split the toolModes update into smaller batches (for example, at most 150-200 tools per call).")
			}
			res, err := admin.UpdateWithDiff(ctx, id, model.MCPServerChanges{
				Name:             in.Name,
				Description:      in.Description,
				URL:              in.URL,
				Mode:             in.Mode,
				ToolModePatch:    in.ToolModes,
				Headers:          in.Headers,
				TimeoutSeconds:   in.TimeoutSeconds,
				RejectIfDisabled: in.Sync != nil && *in.Sync,
			})
			if err != nil {
				return nil, wrapMCPPreDispatchError(err, inputHeaders, "")
			}
			detail := res.Detail
			var changedModes []mcpToolModeChange
			if in.ToolModes != nil {
				changedModes = diffMCPToolModes(*in.ToolModes, res.BeforeToolModes, res.AfterToolModes)
			}
			syncNow := false
			if res.AfterMode != model.MCPServerModeDisabled {
				if in.Sync != nil {
					syncNow = *in.Sync
				} else {
					reenabled := res.BeforeMode == model.MCPServerModeDisabled && res.AfterMode != model.MCPServerModeDisabled
					syncNow = res.URLChanged || res.HeadersChanged || reenabled || res.BeforeLastSyncedAt.IsZero() || res.BeforeLastError != ""
				}
			}
			var syncErrMsg string
			if syncNow {
				synced, didSync, syncErr := admin.SyncIfEnabled(ctx, id)
				if syncErr != nil {
					syncErrMsg = sanitizeMCPManageError(syncErr, inputHeaders, "").Error()
				} else {
					detail = synced
					if didSync && detail.LastError != "" {
						syncErrMsg = detail.LastError
					}
				}
			}
			out := compactMCPAdminDetail(detail)
			out.ChangedToolModes = changedModes
			out.SyncError = syncErrMsg
			out = redactMCPAdminDetail(out, admin.ServerTextRedactor(ctx, detail.ID))
			return shrinkMCPAdminDetail(out), nil

		case "sync":
			if strings.TrimSpace(in.Server) == "" {
				return nil, mcpPreDispatchInvalidArg("sync requires server (slug or ID)")
			}
			id, err := admin.ResolveServerID(ctx, in.Server)
			if err != nil {
				return nil, wrapMCPPreDispatchError(err, nil, "")
			}
			detail, didSync, err := admin.SyncIfEnabled(ctx, id)
			if err != nil {
				return nil, wrapMCPPreDispatchError(err, nil, "")
			}
			if !didSync {
				return nil, mcpPreDispatchInvalidArg("Cannot sync a disabled MCP server; set mode to enabled or on_demand first.")
			}
			out := redactMCPAdminDetail(compactMCPAdminDetail(detail), admin.ServerTextRedactor(ctx, detail.ID))
			return shrinkMCPAdminDetail(out), nil

		case "delete":
			if strings.TrimSpace(in.Server) == "" {
				return nil, mcpPreDispatchInvalidArg("delete requires server (slug or ID)")
			}
			id, err := admin.ResolveServerID(ctx, in.Server)
			if err != nil {
				return nil, wrapMCPPreDispatchError(err, nil, "")
			}
			before, err := admin.Get(ctx, id)
			if err != nil {
				return nil, wrapMCPPreDispatchError(err, nil, "")
			}
			force := in.Force != nil && *in.Force
			bots, automations, err := admin.Delete(ctx, id, force)
			if err != nil {
				if errors.Is(err, errors.ErrConflict) {
					if bots == nil {
						bots = []model.MCPBindingReference{}
					}
					if automations == nil {
						automations = []model.MCPBindingReference{}
					}
					conflictErr := errors.ErrConflict.New(formatMCPDeleteConflictDetail(before.Slug, bots, automations))
					return nil, agenttool.Correctable(agenttool.PreDispatchError(agenttool.WithData(conflictErr, map[string]any{
						"serverID":    id,
						"bots":        bots,
						"automations": automations,
						"reason":      "referenced",
						"hint":        "Tell the user which Bots and Automations will lose this server, and use force: true only after the user explicitly confirms.",
					})))
				}
				return nil, wrapMCPPreDispatchError(err, nil, "")
			}
			if bots == nil {
				bots = []model.MCPBindingReference{}
			}
			if automations == nil {
				automations = []model.MCPBindingReference{}
			}
			return map[string]any{
				"id":                 id,
				"slug":               before.Slug,
				"deleted":            true,
				"removedBots":        bots,
				"removedAutomations": automations,
			}, nil

		case "probe":
			if strings.TrimSpace(in.Server) == "" && (in.URL == nil || strings.TrimSpace(*in.URL) == "") {
				return nil, mcpPreDispatchInvalidArg("probe requires server and/or url")
			}
			if in.Slug != "" || in.Name != nil || in.Description != nil || in.Mode != nil || in.ToolModes != nil || in.Sync != nil || in.Force != nil || in.BaseURL != "" || in.APIKey != "" {
				return nil, mcpPreDispatchInvalidArg("probe accepts only server, url, headers, and timeoutSeconds")
			}
			var id base.MCPServerID
			if ref := strings.TrimSpace(in.Server); ref != "" {
				resolvedID, err := admin.ResolveServerID(ctx, ref)
				if err != nil {
					return nil, wrapMCPPreDispatchError(err, inputHeaders, "")
				}
				id = resolvedID
			}
			res, err := admin.Probe(ctx, MCPServerProbeInput{
				ID:             id,
				URL:            in.URL,
				Headers:        in.Headers,
				TimeoutSeconds: in.TimeoutSeconds,
			})
			if err != nil {
				return nil, wrapMCPPreDispatchError(err, inputHeaders, "")
			}
			return compactMCPProbeOutput(res, inputHeaders), nil

		case "discover_magpie":
			if in.Server != "" || in.Slug != "" || in.Name != nil || in.Description != nil || in.URL != nil || in.Mode != nil || in.ToolModes != nil || in.Headers != nil || in.TimeoutSeconds != nil || in.Sync != nil || in.Force != nil {
				return nil, mcpPreDispatchInvalidArg("discover_magpie accepts only baseURL and apiKey")
			}
			res, err := admin.DiscoverMagpie(ctx, in.BaseURL, in.APIKey)
			if err != nil {
				return nil, wrapMCPPreDispatchError(err, nil, in.APIKey)
			}
			res = redactMagpieDiscoverResult(res, in.APIKey)
			if res.Error != "" {
				res.Error = RedactSensitiveText(res.Error, collectMCPManageSecrets(nil, in.APIKey)...)
			}
			return shrinkMCPMagpieOutput(res), nil
		}
		return nil, agenttool.Correctable(agenttool.PreDispatchError(invalidOp(in.Op)))
	})
	manageEntry.ValidateArgs = validateMCPManageArgs
	return []agenttool.Entry{
		entry(accounts, builtin(
			"mcp.list",
			"List MCP servers",
			"Without server, list visible external MCP Servers with accessible tool counts and resource availability. With server (slug or ID), return that server's full instructions and currently accessible MCP tool names. Pass includeAll: true (unconstrained management Chat or Admin API only) to inspect all configured servers including disabled, unsynced, or sync-failed servers, plus masked headers, toolModes, lastError, and Bot/Automation references.",
			true,
			true,
			15,
			object(`"server":{"type":"string"},"includeAll":{"type":"boolean"}`),
			"mcp", "servers", "tools", "instructions", "resources",
		), func(ctx context.Context, a Access, in mcpListInput) (any, error) {
			if a.ExcludeExternalMCP {
				return nil, errors.ErrPermissionDenied
			}
			if provider == nil {
				return nil, errors.ErrUnavailable.New("MCP service is unavailable.")
			}
			if in.IncludeAll {
				if err := CanManageMCP(ctx); err != nil {
					return nil, err
				}
				if admin == nil {
					return nil, errors.ErrUnavailable.New("MCP administration service is unavailable.")
				}
				if ref := strings.TrimSpace(in.Server); ref != "" {
					id, err := admin.ResolveServerID(ctx, ref)
					if err != nil {
						return nil, err
					}
					detail, err := admin.Get(ctx, id)
					if err != nil {
						return nil, err
					}
					out := redactMCPAdminDetail(compactMCPAdminDetail(detail), admin.ServerTextRedactor(ctx, detail.ID))
					return shrinkMCPAdminDetail(out), nil
				}
				items, err := admin.List(ctx)
				if err != nil {
					return nil, err
				}
				return shrinkMCPAdminList(items), nil
			}
			scope, err := ResolveMCPScope(ctx, a, provider)
			if err != nil {
				return nil, err
			}
			if ref := strings.TrimSpace(in.Server); ref != "" {
				srv, ok := scope.FindServer(ref)
				if !ok {
					if admin != nil && CanManageMCP(ctx) == nil {
						if _, rErr := admin.ResolveServerID(ctx, ref); rErr == nil {
							return nil, agenttool.Correctable(errors.ErrNotFound.Newf("MCP server %q exists but is disabled or has no synced tools; call mcp.list({server: %q, includeAll: true}) to inspect its configuration and lastError.", ref, ref))
						}
					}
					return nil, errors.ErrNotFound.Newf("MCP server %q not found or not accessible.", ref)
				}
				tools := make([]string, 0, len(srv.Tools))
				for _, tm := range srv.Tools {
					fullName := "mcp." + srv.Server.Slug + "." + tm.Name
					if checkCall(ctx, fullName, false) == nil {
						tools = append(tools, fullName)
					}
				}
				if len(tools) == 0 && !srv.CanReadResources {
					return nil, agenttool.Deny("MCP server " + srv.Server.Slug + " has no accessible tools or resources under the current permission mode.")
				}
				return mcpListServerDetail{
					ID:           srv.Server.ID,
					Slug:         srv.Server.Slug,
					Name:         srv.Server.Name,
					Description:  srv.Server.Description,
					Instructions: srv.Snapshot.Instructions,
					HasResources: srv.CanReadResources,
					Tools:        tools,
				}, nil
			}
			items := make([]mcpListServerItem, 0, len(scope.Servers))
			for _, srv := range scope.Servers {
				toolCount := 0
				for _, tm := range srv.Tools {
					if checkCall(ctx, "mcp."+srv.Server.Slug+"."+tm.Name, false) == nil {
						toolCount++
					}
				}
				if toolCount == 0 && !srv.CanReadResources {
					continue
				}
				items = append(items, mcpListServerItem{
					ID:           srv.Server.ID,
					Slug:         srv.Server.Slug,
					Name:         srv.Server.Name,
					Description:  srv.Server.Description,
					ToolCount:    toolCount,
					HasResources: srv.CanReadResources,
					Summary:      mcpServerSummary(srv.Server.Description, srv.Snapshot.Instructions),
				})
			}
			resp := map[string]any{"items": items}
			if admin != nil && CanManageMCP(ctx) == nil {
				if allServers, listErr := admin.List(ctx); listErr == nil && len(allServers) > len(items) {
					hidden := len(allServers) - len(items)
					resp["hiddenServerCount"] = hidden
					resp["hint"] = fmt.Sprintf("%d configured server(s) are disabled, have no synced tools, or are unavailable under the current permission mode; call mcp.list({includeAll: true}) to inspect all servers and sync errors.", hidden)
				}
			}
			return resp, nil
		}),
		manageEntry,
		mcpResourceListEntry(accounts, provider, resourceListDef, func(ctx context.Context, srv *MCPScopedServer, cursor string) (any, error) {
			res, err := provider.ListResources(ctx, srv.Server.ID, srv.Server.ConfigVersion, cursor)
			if err != nil {
				return nil, err
			}
			if res.Resources == nil {
				res.Resources = []mcpclient.ResourceMeta{}
			}
			return res, nil
		}),
		mcpResourceListEntry(accounts, provider, resourceTemplatesDef, func(ctx context.Context, srv *MCPScopedServer, cursor string) (any, error) {
			res, err := provider.ListResourceTemplates(ctx, srv.Server.ID, srv.Server.ConfigVersion, cursor)
			if err != nil {
				return nil, err
			}
			if res.ResourceTemplates == nil {
				res.ResourceTemplates = []mcpclient.ResourceTemplateMeta{}
			}
			return res, nil
		}),
		{
			Definition: resourceReadDef,
			Execute: func(ctx context.Context, _ agenttool.ResolvedTool, raw jsontext.Value) (string, error) {
				agenttool.PreWrite(ctx)
				a, err := authorize(ctx, accounts, resourceReadDef.ManagementOnly)
				if err != nil {
					return "", err
				}
				if resourceReadDef.ManagementOnly && !a.global {
					return "", errors.ErrPermissionDenied.New("Global management requires the morning chat entry")
				}
				var in mcpResourceReadInput
				if err := json.Unmarshal(raw, &in, json.RejectUnknownMembers(true)); err != nil {
					return "", agenttool.Correctable(errors.ErrInvalidArgument.Wrap(err, "Invalid tool arguments; check the declared field names and types"))
				}
				uri := strings.TrimSpace(in.URI)
				if uri == "" {
					return "", agenttool.ArgumentFailure("uri is required")
				}
				if strings.HasPrefix(strings.ToLower(uri), "ui://") {
					return "", agenttool.ArgumentFailure("UI resources (ui://) are not supported")
				}
				srv, err := resolveResourceServer(ctx, a, provider, in.Server)
				if err != nil {
					if agenttool.IsCorrectable(err) {
						return "", err
					}
					return "", agenttool.Correctable(err)
				}
				res, err := provider.ReadResource(ctx, srv.Server.ID, srv.Server.ConfigVersion, uri, MCPCallModeFrom(ctx))
				if res.TruncatedBytes > 0 {
					recordMCPCallMeta(ctx, "", res.TruncatedBytes)
				}
				if err != nil {
					if agenttool.IsPreDispatchError(err) {
						return "", err
					}
					if mcpclient.IsPreDispatch(err) {
						return "", agenttool.PreDispatchError(agenttool.Unavailable(err))
					}
					if errors.Is(err, errors.ErrConflict) {
						return "", agenttool.PreDispatchError(agenttool.Correctable(err))
					}
					return "", agenttool.Correctable(err)
				}
				agenttool.MarkWriteStarted(ctx)
				return res.Output, nil
			},
		},
	}
}
