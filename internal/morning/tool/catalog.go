package tool

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/lexical"
	"github.com/vibeidle/morning/internal/morning/mcpclient"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// CatalogResources provides the existing installed and built-in function catalog.
type CatalogResources interface {
	Tools(context.Context, model.Page) ([]model.ToolResource, error)
	ResolveTool(context.Context, base.ToolID) (agenttool.ResolvedTool, error)
}

// Catalog shares discovery, live resolution and execution between Chat and programmatic callers.
// InstalledFunctions is a live package-store source, not a mutable tool registry.
type InstalledFunctions interface {
	SearchDocuments(context.Context) ([]model.SearchObject, error)
	CatalogDeclarations(ctx context.Context, forPrompt bool) ([]model.CatalogTool, error)
	Resolve(context.Context, string) (agenttool.ResolvedTool, error)
	ValidateCall(context.Context, agenttool.ResolvedTool, jsontext.Value) error
	Execute(context.Context, agenttool.ResolvedTool, jsontext.Value) (string, error)
}

// ChatSessionGrantQuery describes a live Chat 4A session-level approval lookup against workflow.db.
type ChatSessionGrantQuery struct {
	AgentSessionID     base.AgentSessionID
	Principal          string
	BotID              base.BotID
	BotStopEpoch       int64
	ToolID             string
	Op                 string
	DescriptorDigest   string
	AccountFingerprint string
}

// ChatSessionGrantChecker checks whether a matching approve_session Deferred grant exists in workflow.db.
type ChatSessionGrantChecker interface {
	HasSessionGrant(context.Context, ChatSessionGrantQuery) (bool, error)
}

// PluginApprovalAssessment is the server-evaluated pre-write approval classification for a plugin mutation.
type PluginApprovalAssessment struct {
	RequiresApproval       bool
	ZeroPrivilegeAuthoring bool
	DisableSessionAllow    bool
	ExecWarning            string
	Capabilities           jsontext.Value
	Findings               jsontext.Value
	InUse                  jsontext.Value
	ApprovedTargets        []model.ApprovedPluginTarget
}

// PluginApprovalAssessor evaluates a plugin tool call's resulting package on the server
// without trusting model-supplied op flags.
type PluginApprovalAssessor interface {
	AssessPluginToolApproval(ctx context.Context, toolID string, args jsontext.Value) (PluginApprovalAssessment, error)
}

// ApprovalSecretStore isolates sensitive argument field values away from approval storage payloads.
type ApprovalSecretStore interface {
	PutApprovalSecret(ctx context.Context, id string, payloadJSON string) error
	GetApprovalSecret(ctx context.Context, id string) (string, error)
	DeleteApprovalSecret(ctx context.Context, id string) error
}

// AtomicApprovalLocker is implemented by services whose mutations hold an in-process mutex or semaphore
// across morning.db writes, so atomic pending-action approval acquires it BEFORE opening the morning.db
// write transaction (enforcing global lock order: Service.mu -> morning.db WriteTx).
type AtomicApprovalLocker interface {
	WithAtomicApprovalLock(ctx context.Context, fn func(context.Context) error) error
}

// SkillAtomicApprovalLocker is implemented by services that guard Skill mutations under a dedicated mutex.
type SkillAtomicApprovalLocker interface {
	WithSkillAtomicApprovalLock(ctx context.Context, fn func(context.Context) error) error
}

func atomicOpsPredicate(ops ...string) func(jsontext.Value) bool {
	if len(ops) == 0 {
		return func(jsontext.Value) bool { return true }
	}
	return func(args jsontext.Value) bool {
		return slices.Contains(ops, ExtractToolOp(args))
	}
}

func withMorningDBAtomic(e agenttool.Entry, ops ...string) agenttool.Entry {
	e.IsAtomic = atomicOpsPredicate(ops...)
	return e
}

func withAtomicLock(e agenttool.Entry, target any, ops ...string) agenttool.Entry {
	if locker, ok := target.(AtomicApprovalLocker); ok && locker != nil {
		e.WithAtomicLock = locker.WithAtomicApprovalLock
	}
	e.IsAtomic = atomicOpsPredicate(ops...)
	return e
}

func withSkillAtomicLock(e agenttool.Entry, target any, ops ...string) agenttool.Entry {
	if locker, ok := target.(SkillAtomicApprovalLocker); ok && locker != nil {
		e.WithAtomicLock = locker.WithSkillAtomicApprovalLock
	}
	e.IsAtomic = atomicOpsPredicate(ops...)
	return e
}

// IsMorningDBAtomic reports whether toolID invoked with args is registered as a morning.db
// atomic write tool that can commit inside ApprovePendingActionAtomic.
func (c *Catalog) IsMorningDBAtomic(toolID string, args jsontext.Value) bool {
	if c == nil || c.registry == nil {
		return false
	}
	return c.registry.IsAtomic(toolID, args)
}

// WithAtomicToolLock acquires any registered service mutex/semaphore for toolID before running fn.
func (c *Catalog) WithAtomicToolLock(ctx context.Context, toolID string, fn func(context.Context) error) error {
	if c != nil && c.registry != nil {
		return c.registry.WithAtomicLock(ctx, toolID, fn)
	}
	return fn(ctx)
}

type Catalog struct {
	installed       InstalledFunctions
	accounts        Accounts
	resources       CatalogResources
	registry        *agenttool.Registry
	channels        ChannelTools
	mcp             MCPProvider
	outbox          OutboxReader
	bots            BotChecker
	pendingActions  PendingActionEnqueuer
	sessionGrants   ChatSessionGrantChecker
	secrets         ApprovalSecretStore
	pluginApproval  PluginApprovalAssessor
	preValidators   map[string]func(jsontext.Value) error
	consumedCallMu  sync.Mutex
	consumedCallIDs map[base.ToolCallID]struct{}
}

// RegisterPreValidator installs a stateless semantic argument validator for toolID that runs
// after JSON Schema validation and before approval card creation or execution.
func (c *Catalog) RegisterPreValidator(toolID string, fn func(jsontext.Value) error) {
	if c == nil || toolID == "" || fn == nil {
		return
	}
	if c.preValidators == nil {
		c.preValidators = make(map[string]func(jsontext.Value) error)
	}
	c.preValidators[toolID] = fn
}

func (c *Catalog) validatePreDispatchArgs(desc agenttool.ResolvedTool, args jsontext.Value) error {
	if c == nil {
		return nil
	}
	if fn := c.preValidators[desc.ID]; fn != nil {
		if err := fn(args); err != nil {
			return err
		}
	}
	if c.registry != nil {
		defID := cmp.Or(desc.DefinitionID, desc.ID)
		if err := c.registry.ValidateArgs(defID, args); err != nil {
			return err
		}
	}
	return nil
}

// NewCatalog uses existing registrations and Channel declarations; it owns no second registry or audit store.
func NewCatalog(accounts Accounts, resources CatalogResources, registry *agenttool.Registry, channels ChannelTools) *Catalog {
	return &Catalog{accounts: accounts, resources: resources, registry: registry, channels: channels, consumedCallIDs: map[base.ToolCallID]struct{}{}}
}

// BuiltinDefinitions returns all executable built-in tool definitions from the underlying registry.
func (c *Catalog) BuiltinDefinitions() []agenttool.ToolDefinition {
	if c == nil || c.registry == nil {
		return nil
	}
	defs := c.registry.Definitions()
	out := make([]agenttool.ToolDefinition, 0, len(defs))
	for _, d := range defs {
		if d.RequiresConfig {
			continue
		}
		out = append(out, d)
	}
	return out
}

// BuiltinAlias returns the underscore alias for a registered built-in tool ID.
func (c *Catalog) BuiltinAlias(internal string) (string, bool) {
	if c == nil || c.registry == nil {
		return "", false
	}
	return c.registry.BuiltinAlias(internal)
}

// NormalizeBuiltinName maps a built-in underscore alias to its canonical dotted internal name; exact internal names win.
func (c *Catalog) NormalizeBuiltinName(name string) string {
	if c == nil || c.registry == nil {
		return name
	}
	return c.registry.NormalizeBuiltinName(name)
}

// NormalizeCallName maps a built-in underscore alias to its canonical dotted internal name
// only when no exact-name built-in, custom HTTP tool, or installed plugin tool exists.
func (c *Catalog) NormalizeCallName(ctx context.Context, name string) string {
	if c == nil || c.registry == nil || name == "" {
		return name
	}
	if c.registry.Contains(name) {
		return name
	}
	internal, ok := c.registry.ResolveBuiltinAlias(name)
	if !ok {
		return name
	}
	if c.resources != nil && base.ToolID(name).Validate() == nil {
		if _, err := c.resources.ResolveTool(ctx, base.ToolID(name)); err == nil || !errors.Is(err, errors.ErrNotFound) {
			return name
		}
	}
	if model.PluginToolName(name) && c.installed != nil {
		if _, err := c.installed.Resolve(ctx, name); err == nil || !errors.Is(err, errors.ErrNotFound) {
			return name
		}
	}
	return internal
}

// SetInstalledFunctions injects the live source before serving calls.
func (c *Catalog) SetInstalledFunctions(source InstalledFunctions) {
	c.installed = source
	if assessor, ok := source.(PluginApprovalAssessor); ok {
		c.pluginApproval = assessor
	}
}

// SetPluginApprovalAssessor overrides the server-side pre-write approval assessor for plugin tools.
func (c *Catalog) SetPluginApprovalAssessor(assessor PluginApprovalAssessor) {
	c.pluginApproval = assessor
}

// SetOutboxReader injects the outbox lookup used by unified policy evaluation to verify ownership and targets by outboxID.
func (c *Catalog) SetOutboxReader(reader OutboxReader) { c.outbox = reader }

// SetBotChecker injects the live Bot lookup used by unified policy evaluation to verify enabled state and stop_epoch.
func (c *Catalog) SetBotChecker(checker BotChecker) {
	c.bots = checker
}

// SetPendingActionEnqueuer injects the background Run action approval queue sink.
func (c *Catalog) SetPendingActionEnqueuer(enqueuer PendingActionEnqueuer) {
	c.pendingActions = enqueuer
}

// SetChatSessionGrantChecker injects the authoritative workflow.db session grant lookup for Chat 4A.
func (c *Catalog) SetChatSessionGrantChecker(checker ChatSessionGrantChecker) {
	c.sessionGrants = checker
}

// SetApprovalSecretStore injects the controlled secret store used to isolate sensitive arguments away from Deferred payloads.
func (c *Catalog) SetApprovalSecretStore(store ApprovalSecretStore) {
	c.secrets = store
}

// SetMCP injects the external MCP provider for catalog discovery, resolution, and execution.
func (c *Catalog) SetMCP(provider MCPProvider) {
	c.mcp = provider
}

// DescriptorDigest returns the live tool descriptor digest and channel account fingerprint for a resolved tool.
func (c *Catalog) DescriptorDigest(ctx context.Context, desc agenttool.ResolvedTool) (string, string) {
	return c.DescriptorDigestForArgs(ctx, desc, nil)
}

// DescriptorDigestForArgs returns the live tool descriptor digest and channel account fingerprint,
// resolving target channel identity from args when applicable (e.g. channel.session_act, channel.manage).
func (c *Catalog) DescriptorDigestForArgs(ctx context.Context, desc agenttool.ResolvedTool, args jsontext.Value) (string, string) {
	fp := ChannelAccountFingerprintForArgs(ctx, c.channels, desc.ID, args)
	return DescriptorDigest(desc, fp), fp
}

// SearchSchema and CallSchema are the frozen first-turn discovery and dispatch declarations.
// They stay structural to keep the four-tool wire within 1,700 bytes; Search and ResolveCall own the limits.
const (
	SearchSchema = `{"type":"object","properties":{"q":{"type":"string"},"names":{"type":"array","items":{"type":"string"}},"domain":{"type":"string"},"kind":{"enum":["read","write"]},"channel":{"type":"string"}}}`
	CallSchema   = `{"type":"object","required":["name","args"],"properties":{"name":{"type":"string"},"args":{"type":"object"},"channel":{"type":"string"}}}`
)

// Entries exposes only discovery and JSON dispatch to management Agents.
func (c *Catalog) Entries() []agenttool.Entry {
	search := managementTool("search", "discovery", "Search tools", "Find tools by q (keywords) or exact names; filter by domain, kind (read|write) or channel.", true, SearchSchema)
	search.Tags = []string{"find", "discover", "lookup"}
	call := managementTool("call", "discovery", "Call tool", "Run one tool by name with args; pass channel for a Channel tool.", false, CallSchema)
	call.Tags = []string{"invoke", "run"}
	return []agenttool.Entry{
		entry(c.accounts, search, func(ctx context.Context, _ Access, in model.ToolQuery) (any, error) {
			return c.Search(ctx, in)
		}),
		{Definition: call, Execute: func(ctx context.Context, _ agenttool.ResolvedTool, raw jsontext.Value) (string, error) {
			selected, args, err := c.ResolveCall(ctx, agenttool.ResolvedTool{ID: "call"}, raw)
			if err != nil {
				return "", err
			}
			return c.Execute(ctx, selected, args)
		}},
	}
}

type catalogCall struct {
	Name    string         `json:"name"`
	Args    jsontext.Value `json:"args"`
	Channel string         `json:"channel"`
}

// viewerCallableReadBuiltins is the explicit allowlist of read-only builtin tools that enforce Layer 2 ViewScope
// and may be invoked from inside a host-verified non-admin viewerCallable plugin function.
var viewerCallableReadBuiltins = map[string]bool{
	"table.schema":            true,
	"table.query":             true,
	"table.aggregate":         true,
	"doc.search":              true,
	"doc.read":                true,
	"message.read":            true,
	"message.search":          true,
	"identity.get":            true,
	"identity.content":        true,
	"identity.messages":       true,
	"identity.relations.list": true,
}

func (c *Catalog) authorize(ctx context.Context) (Access, error) {
	return Administrator(ctx, c.accounts)
}

func (c *Catalog) authorizeRuntime(ctx context.Context) (Access, error) {
	if a, ok := ctx.Value(accessKey{}).(Access); ok && a.viewerCallable && !a.Management {
		if model.ViewScopeFromContext(ctx) == nil {
			return a, errors.ErrPermissionDenied
		}
		authed, err := authorize(ctx, c.accounts, false)
		if err != nil {
			return authed, err
		}
		if !authed.principal.IsAdmin() && !authed.principal.CanViewAllPlugins() {
			return authed, errors.ErrPermissionDenied
		}
		authed.Management = false
		authed.global = false
		authed.viewerCallable = true
		return authed, nil
	}
	return c.authorize(ctx)
}

func Administrator(ctx context.Context, accounts Accounts) (Access, error) {
	access, err := authorize(ctx, accounts, false)
	if err == nil && !access.principal.IsAdmin() {
		return access, errors.ErrPermissionDenied
	}
	return access, err
}

func allowedTarget(a Access, t agenttool.ResolvedTool) bool {
	if t.ID == "ask_user" && a.ChatSessionID == "" {
		return false
	}
	if a.ExcludeExternalMCP && strings.HasPrefix(t.ID, "mcp.") {
		return false
	}
	return !t.ManagementOnly || a.Management && a.global
}

// visible resolves the current authorized declaration set before lexical matching.
// Channel extensions exclude standard protocol tools and offline Channels: Agents reach those through morning's own tools.
func (c *Catalog) visible(ctx context.Context) ([]model.CatalogTool, error) {
	ctx = withDiscoveryPhase(ctx)
	result := []model.CatalogTool{}
	a, err := c.authorize(ctx)
	if err != nil {
		return nil, err
	}
	var mcpScope MCPScope
	if c.mcp != nil {
		mcpScope, err = ResolveMCPScope(ctx, a, c.mcp)
		if err != nil {
			return nil, err
		}
	}
	definitions := map[string]agenttool.ToolDefinition{}
	if c.registry != nil {
		for _, d := range c.registry.Definitions() {
			definitions[d.ID] = d
		}
	}
	page := model.Page{Limit: 100}
	for {
		rows, err := c.resources.Tools(ctx, page)
		if err != nil {
			return result, err
		}
		for _, row := range rows {
			t := agenttool.ResolvedTool{ID: string(row.Tool.ID), ManagementOnly: row.ManagementOnly}
			if isMCPResourceBuiltin(t.ID) && !mcpScope.HasResourceAccess {
				continue
			}
			if t.ID == "mcp.manage" && (CanManageMCP(ctx) != nil || isRuntimeContext(ctx)) {
				continue
			}
			kind := "json"
			if row.Kind == llm.ToolCustom {
				kind = "raw"
			}
			if allowedTarget(a, t) && c.CheckCall(ctx, t.ID, row.ReadOnly) == nil {
				source := "configured"
				if row.Builtin {
					source = "builtin"
				}
				d := definitions[t.ID]
				result = append(result, model.CatalogTool{Source: source, Builtin: row.Builtin, Domain: cmp.Or(row.Domain, d.Domain), Name: t.ID, Description: row.Tool.Description, Tags: d.Tags, InputKind: kind, Format: row.Format, InputSchema: row.InputSchema, ReadOnly: row.ReadOnly})
			}
		}
		if len(rows) < 100 {
			break
		}
		page.After = string(rows[len(rows)-1].Tool.ID)
	}
	installed, err := c.installedCatalog(ctx, false)
	if err != nil {
		return result, err
	}
	result = append(result, installed...)
	for _, srv := range mcpScope.Servers {
		tags := []string{srv.Server.Slug, srv.Server.Name, "mcp"}
		for _, tm := range srv.Tools {
			fullName := "mcp." + srv.Server.Slug + "." + tm.Name
			if c.CheckCall(ctx, fullName, false) != nil {
				continue
			}
			desc := strings.TrimSpace(tm.Description)
			if tm.Title != "" && !strings.Contains(desc, tm.Title) {
				desc = strings.TrimSpace(tm.Title + " " + desc)
			}
			result = append(result, model.CatalogTool{
				Source:       "mcp:" + srv.Server.Slug,
				Domain:       "mcp",
				Name:         fullName,
				Description:  desc,
				Tags:         tags,
				InputKind:    "json",
				InputSchema:  tm.InputSchema,
				ReadOnly:     false,
				OutputSchema: tm.OutputSchema,
			})
		}
	}
	extensions, err := c.channelExtensions(ctx, a, "")
	return append(result, extensions...), err
}

// channelExtensions lists the online, non-standard tools the caller may call, optionally for one Channel.
func (c *Catalog) channelExtensions(ctx context.Context, a Access, channelID base.ChannelID) ([]model.CatalogTool, error) {
	if c.channels == nil {
		return nil, nil
	}
	rows, err := c.channels.SearchTools(auth.WithPrincipal(ctx, a.principal), channelID, "")
	if err != nil {
		return nil, err
	}
	out := []model.CatalogTool{}
	for _, row := range rows {
		if channelclient.IsStandardTool(row.Name) || !row.Online || !a.principal.CanCallTool(string(row.ChannelID), row.ReadOnly) {
			continue
		}
		if c.CheckCall(ctx, channelToolID(row.ChannelID, row.Name), row.ReadOnly) == nil {
			out = append(out, model.CatalogTool{Source: string(row.ChannelID), Channel: string(row.ChannelID), Domain: "channel", Name: row.Name, Description: strings.TrimSpace(row.Title + " " + row.Description), InputKind: "json", InputSchema: row.InputSchema, ReadOnly: row.ReadOnly, OutputSchema: row.OutputSchema})
		}
	}
	return out, nil
}

// channelToolID is the internal execution identity of a Channel extension tool; callers address it as {channel, name}.
func channelToolID(channelID base.ChannelID, name string) string {
	return "channel." + string(channelID) + "." + name
}

// CapabilityMap lists, without schemas, the installed Chat entries and the online Channel extension tools visible to the caller.
func (c *Catalog) CapabilityMap(ctx context.Context) (model.CapabilityMap, error) {
	ctx = withDiscoveryPhase(ctx)
	out := model.CapabilityMap{Plugins: []model.CapabilityPlugin{}, Channels: []model.CapabilityChannel{}}
	a, err := c.authorize(ctx)
	if err != nil {
		return out, err
	}
	installed, err := c.installedCatalog(ctx, true)
	if err != nil {
		return out, err
	}
	for _, row := range installed {
		if row.ChatEntry != "" {
			out.Plugins = append(out.Plugins, model.CapabilityPlugin{Name: row.Name, Purpose: row.ChatEntry})
		}
	}
	slices.SortFunc(out.Plugins, func(left, right model.CapabilityPlugin) int { return cmp.Compare(left.Name, right.Name) })
	extensions, err := c.channelExtensions(ctx, a, "")
	if err != nil {
		return out, err
	}
	for _, row := range extensions {
		index := slices.IndexFunc(out.Channels, func(channel model.CapabilityChannel) bool { return channel.ID == row.Channel })
		if index < 0 {
			channel := model.CapabilityChannel{ID: row.Channel}
			if c.channels != nil {
				if found, err := c.channels.GetChannel(ctx, row.Channel); err == nil {
					channel.Name = cmp.Or(found.Alias, found.Name)
				}
			}
			out.Channels = append(out.Channels, channel)
			index = len(out.Channels) - 1
		}
		out.Channels[index].Tools = append(out.Channels[index].Tools, row.Name)
	}
	for index := range out.Channels {
		slices.Sort(out.Channels[index].Tools)
	}
	slices.SortFunc(out.Channels, func(left, right model.CapabilityChannel) int { return cmp.Compare(left.ID, right.ID) })
	if c.mcp != nil {
		scope, err := ResolveMCPScope(ctx, a, c.mcp)
		if err != nil {
			return out, err
		}
		for _, srv := range scope.Servers {
			toolCount := 0
			for _, tm := range srv.Tools {
				if c.CheckCall(ctx, "mcp."+srv.Server.Slug+"."+tm.Name, false) == nil {
					toolCount++
				}
			}
			if toolCount == 0 && !srv.CanReadResources {
				continue
			}
			out.MCP = append(out.MCP, model.CapabilityMCP{
				Slug:         srv.Server.Slug,
				Name:         srv.Server.Name,
				ToolCount:    toolCount,
				HasResources: srv.CanReadResources,
				Summary:      mcpServerSummary(srv.Server.Description, srv.Snapshot.Instructions),
			})
		}
	}
	return out, nil
}

func (c *Catalog) installedCatalog(ctx context.Context, forPrompt bool) ([]model.CatalogTool, error) {
	if c.installed == nil {
		return nil, nil
	}
	rows, err := c.installed.CatalogDeclarations(ctx, forPrompt)
	if err != nil {
		return nil, err
	}
	visible := rows[:0]
	for _, row := range rows {
		if err := c.CheckCall(ctx, row.Name, row.ReadOnly); err != nil {
			if forPrompt && !errors.Is(err, errors.ErrPermissionDenied) {
				return nil, err
			}
			continue
		}
		visible = append(visible, row)
	}
	return visible, nil
}

var catalogEnglishWord = regexp.MustCompile(`[a-z]{4,}`)

// catalogSearchText folds only common English plural suffixes, keeping the shared analyzer unchanged.
func catalogSearchText(text string) string {
	return catalogEnglishWord.ReplaceAllStringFunc(strings.ToLower(text), func(word string) string {
		switch {
		case len(word) > 4 && strings.HasSuffix(word, "ies"):
			return strings.TrimSuffix(word, "ies") + "y"
		case strings.HasSuffix(word, "ches"), strings.HasSuffix(word, "shes"), strings.HasSuffix(word, "xes"), strings.HasSuffix(word, "zes"), strings.HasSuffix(word, "sses"):
			return strings.TrimSuffix(word, "es")
		case strings.HasSuffix(word, "s") && !strings.HasSuffix(word, "ss") && !strings.HasSuffix(word, "us") && !strings.HasSuffix(word, "is"):
			return strings.TrimSuffix(word, "s")
		default:
			return word
		}
	})
}

// Search returns exact declarations or bounded lexical matches without granting execution authority.
// Only candidates visible to the caller contribute to keyword frequencies or consume the result limit.
func (c *Catalog) Search(ctx context.Context, in model.ToolQuery) (model.ToolSearch, error) {
	out := model.ToolSearch{Items: []model.CatalogTool{}}
	if len(in.Names) > 5 || len(in.Q) > 256 || len(strings.Fields(in.Q)) > 8 {
		return out, errors.ErrInvalidArgument.New("Use 1 to 5 names or 1 to 8 keywords of at most 256 bytes")
	}
	if len(in.Names) == 0 && strings.TrimSpace(in.Q) == "" && in.Domain == "" && in.Channel == "" {
		return out, errors.ErrInvalidArgument.New("Provide names, q, domain or channel")
	}
	if in.Kind != "" && in.Kind != "read" && in.Kind != "write" {
		return out, errors.ErrInvalidArgument.New("kind is read or write")
	}
	items, err := c.visible(ctx)
	if err != nil {
		return out, err
	}
	if in.Channel != "" {
		a, err := c.authorize(ctx)
		if err != nil {
			return out, err
		}
		channel, err := c.resolveChannel(ctx, a, in.Channel)
		if err != nil {
			return out, err
		}
		items = slices.DeleteFunc(items, func(item model.CatalogTool) bool { return item.Channel != string(channel.ID) })
	}
	unfiltered := items
	items = slices.DeleteFunc(slices.Clone(items), func(item model.CatalogTool) bool {
		return in.Domain != "" && item.Domain != in.Domain || in.Kind == "read" && !item.ReadOnly || in.Kind == "write" && item.ReadOnly
	})
	if len(in.Names) > 0 {
		for _, rawName := range in.Names {
			lookup := rawName
			if in.Channel == "" && !slices.ContainsFunc(unfiltered, func(item model.CatalogTool) bool { return item.Name == rawName }) {
				if aliasTarget := c.NormalizeBuiltinName(rawName); aliasTarget != rawName {
					lookup = aliasTarget
				}
			}
			index := slices.IndexFunc(items, func(item model.CatalogTool) bool { return item.Name == lookup })
			if index < 0 {
				out.Missing = append(out.Missing, rawName)
				continue
			}
			for _, item := range items[index:] {
				if item.Name == lookup && len(out.Items) < 5 {
					out.Items = append(out.Items, item)
				}
			}
		}
		return out, nil
	}
	matches := items
	if strings.TrimSpace(in.Q) != "" {
		matches, err = rankCatalog(in.Q, items)
		if err != nil {
			return out, err
		}
	}
	out.Truncated = len(matches) > 20
	for index, item := range matches[:min(20, len(matches))] {
		if index < 5 {
			out.Items = append(out.Items, item)
			continue
		}
		out.More = append(out.More, model.ToolSummary{Name: item.Name, Channel: item.Channel, ReadOnly: item.ReadOnly, Summary: summaryLine(item.Description)})
	}
	return out, nil
}

// summaryLine keeps the first sentence of a description within 120 characters.
func summaryLine(text string) string {
	text = strings.TrimSpace(text)
	if end := strings.IndexAny(text, ".。\n"); end >= 0 {
		text = text[:end]
	}
	if runes := []rune(text); len(runes) > 120 {
		text = string(runes[:119]) + "…"
	}
	return text
}

// rankCatalog orders entries matching any keyword by name, tag and description relevance, discounting common keywords.
func rankCatalog(query string, items []model.CatalogTool) ([]model.CatalogTool, error) {
	terms, err := lexical.Query(query)
	if err != nil {
		return nil, err
	}
	keywords := []string{}
	for _, term := range terms {
		term = " " + lexical.Encode(catalogSearchText(term)) + " "
		if !slices.Contains(keywords, term) {
			keywords = append(keywords, term)
		}
	}
	type match struct {
		item    model.CatalogTool
		weights []int
		exact   int
		count   int
		score   float64
	}
	matches := []match{}
	frequency := make([]int, len(keywords))
	for _, item := range items {
		m := match{item: item, weights: make([]int, len(keywords))}
		for _, field := range []struct {
			text   string
			weight int
		}{{item.Description, 1}, {strings.Join(item.Tags, " "), 2}, {item.Name, 4}} {
			parts, err := lexical.Fragments(catalogSearchText(field.text))
			if err != nil {
				return nil, err
			}
			for _, part := range parts {
				tokens := " " + part.Tokens + " "
				for i, term := range keywords {
					if strings.Contains(tokens, term) {
						m.weights[i] = max(m.weights[i], field.weight)
					}
				}
			}
		}
		for i, weight := range m.weights {
			if weight > 0 {
				m.count++
				frequency[i]++
			}
		}
		if m.count > 0 {
			if strings.EqualFold(strings.TrimSpace(query), item.Name) {
				m.exact = 1
			}
			matches = append(matches, m)
		}
	}
	for i := range matches {
		for term, weight := range matches[i].weights {
			if weight > 0 {
				matches[i].score += float64(weight) / float64(frequency[term])
			}
		}
	}
	slices.SortStableFunc(matches, func(a, b match) int {
		return cmp.Or(cmp.Compare(b.exact, a.exact), cmp.Compare(b.score, a.score), cmp.Compare(b.count, a.count))
	})
	out := make([]model.CatalogTool, len(matches))
	for i, m := range matches {
		out[i] = m.item
	}
	return out, nil
}

// SearchDocuments projects only declarations visible to this caller; arguments and credentials are excluded.
func (c *Catalog) SearchDocuments(ctx context.Context) ([]model.SearchObject, error) {
	items, err := c.visible(ctx)
	if err != nil {
		return nil, err
	}
	objects := make([]model.SearchObject, 0, len(items))
	for _, item := range items {
		fields, err := sqltype.EncodeJSON(map[string]string{"name": item.Name, "description": item.Description})
		if err != nil {
			return nil, err
		}
		objects = append(objects, model.SearchObject{Key: "catalog:" + item.Name, Kind: "catalog", Title: item.Name, Reference: item.Name, Fields: fields})
	}
	return objects, nil
}

// PluginSearchKeys limits indexed documents to the caller's currently authorized bundle versions.
func (c *Catalog) PluginSearchKeys(ctx context.Context) ([]string, error) {
	if c.installed == nil {
		return nil, nil
	}
	objects, err := c.installed.SearchDocuments(ctx)
	if err != nil {
		return nil, err
	}
	keys := make([]string, len(objects))
	for i, object := range objects {
		keys[i] = object.Key
	}
	slices.Sort(keys)
	return keys, nil
}

// PluginBoardSearchKeys returns indexed declarative board page keys visible to the caller's principal.
func (c *Catalog) PluginBoardSearchKeys(ctx context.Context) ([]string, error) {
	if c.installed == nil {
		return nil, nil
	}
	provider, ok := c.installed.(interface {
		SearchBoardKeys(context.Context) ([]string, error)
	})
	if !ok {
		return nil, nil
	}
	return provider.SearchBoardKeys(ctx)
}

// Resolve rechecks the caller and target declaration; names and arguments cannot supply identity or grants.
func (c *Catalog) Resolve(ctx context.Context, name string) (agenttool.ResolvedTool, error) {
	return c.resolveInner(withDiscoveryPhase(ctx), name)
}

func (c *Catalog) resolveInner(ctx context.Context, name string) (agenttool.ResolvedTool, error) {
	a, err := c.authorizeRuntime(ctx)
	if err != nil {
		return agenttool.ResolvedTool{}, err
	}
	viewerRestricted := a.viewerCallable && !a.principal.IsAdmin()
	if viewerRestricted && model.ViewScopeFromContext(ctx) == nil {
		return agenttool.ResolvedTool{}, errors.ErrPermissionDenied
	}
	if slug, rawName, ok := model.ParseMCPServerTool(name); ok {
		return c.resolveMCPTool(ctx, a, slug, rawName)
	}
	if c.registry != nil && model.BuiltinToolNamespace(name) && c.registry.Contains(name) {
		return c.resolveBuiltin(ctx, a, name)
	}
	if model.PluginToolName(name) {
		if viewerRestricted {
			return agenttool.ResolvedTool{}, errors.ErrPermissionDenied
		}
		if c.installed == nil {
			return agenttool.ResolvedTool{}, base.ErrToolNotFound
		}
		t, err := c.installed.Resolve(ctx, name)
		if err != nil {
			return t, err
		}
		return t, c.CheckCall(ctx, name, t.ReadOnly)
	}
	if after, ok := strings.CutPrefix(name, "channel."); ok {
		channelID, toolName, ok := strings.Cut(after, ".")
		if !ok || base.ChannelID(channelID).Validate() != nil || toolName == "" {
			return agenttool.ResolvedTool{}, errors.ErrInvalidArgument
		}
		return c.resolveChannelTool(ctx, a, base.ChannelID(channelID), toolName)
	}
	if name == "call" {
		return agenttool.ResolvedTool{}, errors.ErrInvalidArgument.New("call cannot call itself")
	}
	return c.resolveBuiltin(ctx, a, name)
}

// ResolveDeclaration resolves a top-level tool declaration (including "search", "call", and "execute")
// for direct model tool exposure after verifying administrator authorization.
func (c *Catalog) ResolveDeclaration(ctx context.Context, id string) (agenttool.ResolvedTool, error) {
	a, err := c.authorize(ctx)
	if err != nil {
		return agenttool.ResolvedTool{}, err
	}
	return c.resolveBuiltin(ctx, a, id)
}

func (c *Catalog) resolveBuiltin(ctx context.Context, a Access, name string) (agenttool.ResolvedTool, error) {
	t, err := c.resources.ResolveTool(ctx, base.ToolID(name))
	if err != nil {
		return t, err
	}
	if !allowedTarget(a, t) {
		return t, errors.ErrPermissionDenied
	}
	if a.viewerCallable && !a.principal.IsAdmin() {
		if !t.ReadOnly || t.ManagementOnly || !viewerCallableReadBuiltins[t.ID] {
			return t, errors.ErrPermissionDenied
		}
	}
	if name == "mcp.manage" {
		if err := CanManageMCP(ctx); err != nil {
			return t, err
		}
		if isRuntimeContext(ctx) {
			return t, mcpManageRuntimeDeny()
		}
	}
	return t, c.CheckCall(ctx, name, t.ReadOnly)
}

// ResolveTarget resolves a call target: a builtin or plugin name, or a Channel extension tool when channel is given.
func (c *Catalog) ResolveTarget(ctx context.Context, name, channel string) (agenttool.ResolvedTool, error) {
	ctx = withDiscoveryPhase(ctx)
	if channel == "" {
		if strings.HasPrefix(name, "channel.") && (c.registry == nil || !c.registry.Contains(name)) {
			return agenttool.ResolvedTool{}, agenttool.Correctable(errors.ErrInvalidArgument.New("Pass the Channel in channel and the source tool name in name"))
		}
		t, err := c.Resolve(ctx, name)
		if err != nil && errors.Is(err, errors.ErrNotFound) {
			if aliasTarget := c.NormalizeBuiltinName(name); aliasTarget != name {
				t, err = c.Resolve(ctx, aliasTarget)
			}
		}
		return t, catalogFailure(err)
	}
	if c.registry != nil && c.registry.Contains(name) && !channelclient.IsStandardTool(name) {
		t, err := c.Resolve(ctx, name)
		return t, catalogFailure(err)
	}
	var pluginErr error
	if model.PluginToolName(name) && c.installed != nil {
		t, resolveErr := c.Resolve(ctx, name)
		if resolveErr == nil {
			return t, nil
		}
		pluginErr = resolveErr
	}
	a, err := c.authorizeRuntime(ctx)
	if err != nil {
		return agenttool.ResolvedTool{}, err
	}
	row, err := c.resolveChannel(ctx, a, channel)
	if err != nil {
		if c.registry != nil && c.registry.Contains(name) {
			t, resolveErr := c.Resolve(ctx, name)
			return t, catalogFailure(resolveErr)
		}
		if pluginErr != nil && a.principal.IsAdmin() && errors.Describe(pluginErr).Kind != errors.NotFound {
			return agenttool.ResolvedTool{}, catalogFailure(pluginErr)
		}
		return agenttool.ResolvedTool{}, err
	}
	t, err := c.resolveChannelTool(ctx, a, row.ID, name)
	return t, catalogFailure(err)
}

// resolveChannel resolves an ID, alias or name; ambiguity lists the candidates for a corrected call.
func (c *Catalog) resolveChannel(ctx context.Context, a Access, ref string) (model.Channel, error) {
	resolver, ok := c.accounts.(resolvingAccounts)
	if !ok {
		if base.ChannelID(ref).Validate() != nil {
			return model.Channel{}, agenttool.Correctable(errors.ErrInvalidArgument.New("Channel references require the Channel ID"))
		}
		return model.Channel{ID: base.ChannelID(ref)}, nil
	}
	row, err := resolver.resolver.ResolveChannel(ctx, ref, a.principal)
	if err == nil {
		return row, nil
	}
	if errors.Describe(err).Kind == errors.Conflict {
		_, candidates, _ := strings.Cut(errors.Describe(err).Detail, ": ")
		return row, agenttool.Correctable(agenttool.WithData(err, map[string]any{"hint": "Several Channels match; call again with one of these Channel IDs: " + candidates}))
	}
	return row, catalogFailure(err)
}

func (c *Catalog) resolveMCPTool(ctx context.Context, a Access, slug, rawName string) (agenttool.ResolvedTool, error) {
	if c.mcp == nil {
		return agenttool.ResolvedTool{}, base.ErrToolNotFound
	}
	if a.viewerCallable || !a.principal.IsAdmin() {
		return agenttool.ResolvedTool{}, errors.ErrPermissionDenied
	}
	scope, err := ResolveMCPScope(ctx, a, c.mcp)
	if err != nil {
		return agenttool.ResolvedTool{}, err
	}
	srv, ok := scope.BySlug[slug]
	if !ok {
		return agenttool.ResolvedTool{}, base.ErrToolNotFound
	}
	tm, ok := srv.ToolByName[rawName]
	if !ok {
		return agenttool.ResolvedTool{}, base.ErrToolNotFound
	}
	fullName := "mcp." + slug + "." + rawName
	if err := c.CheckCall(ctx, fullName, false); err != nil {
		return agenttool.ResolvedTool{}, err
	}
	schema := tm.InputSchema
	if len(schema) == 0 {
		schema = jsontext.Value(`{"type":"object"}`)
	}
	return agenttool.ResolvedTool{
		ID:             fullName,
		DefinitionID:   "mcp",
		Name:           cmp.Or(tm.Title, tm.Name),
		Description:    tm.Description,
		InputSchema:    schema,
		ReadOnly:       false,
		TimeoutSeconds: MCPResolvedToolTimeoutSeconds,
	}, nil
}

func (c *Catalog) executeMCPTool(ctx context.Context, t agenttool.ResolvedTool, args jsontext.Value) (string, error) {
	if c.mcp == nil {
		return "", agenttool.PreDispatchError(catalogFailure(base.ErrToolNotFound))
	}
	a, err := c.authorizeRuntime(ctx)
	if err != nil {
		return "", err
	}
	slug, rawName, ok := model.ParseMCPServerTool(t.ID)
	if !ok {
		return "", agenttool.PreDispatchError(catalogFailure(base.ErrToolNotFound))
	}
	scope, err := ResolveMCPScope(ctx, a, c.mcp)
	if err != nil {
		return "", err
	}
	srv, ok := scope.BySlug[slug]
	if !ok {
		return "", agenttool.PreDispatchError(catalogFailure(base.ErrToolNotFound))
	}
	if _, ok := srv.ToolByName[rawName]; !ok {
		return "", agenttool.PreDispatchError(catalogFailure(base.ErrToolNotFound))
	}
	mode := MCPCallModeFrom(ctx)
	res, err := c.mcp.CallTool(ctx, srv.Server.ID, srv.Server.ConfigVersion, rawName, args, mode)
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
		if errors.Is(err, errors.ErrNotFound) || errors.Is(err, errors.ErrPermissionDenied) || errors.Is(err, errors.ErrInvalidArgument) || errors.Is(err, errors.ErrConflict) {
			return "", catalogFailure(agenttool.PreDispatchError(err))
		}
		agenttool.MarkWriteStarted(ctx)
		if mcpclient.IsUnknownOutcome(err) || res.UnknownOutcome {
			recordMCPCallMeta(ctx, "unknown", res.TruncatedBytes)
		}
		return "", err
	}
	agenttool.MarkWriteStarted(ctx)
	return res.Output, nil
}

// resolveChannelTool admits only online, non-standard extension tools the caller may call.
func (c *Catalog) resolveChannelTool(ctx context.Context, a Access, channelID base.ChannelID, toolName string) (agenttool.ResolvedTool, error) {
	if c.channels == nil {
		return agenttool.ResolvedTool{}, base.ErrToolNotFound
	}
	if channelclient.IsStandardTool(toolName) {
		if toolName == channelclient.ToolMessageSearch {
			return agenttool.ResolvedTool{}, errors.ErrInvalidArgument.New(toolName + " is a standard Channel protocol tool; use morning's built-in message.search tool instead")
		}
		return agenttool.ResolvedTool{}, errors.ErrInvalidArgument.New(toolName + " is a standard Channel protocol tool; use morning's own tools such as outbox.draft or outbox.send instead")
	}
	if !a.principal.CanReadChannel(string(channelID)) {
		return agenttool.ResolvedTool{}, errors.ErrPermissionDenied
	}
	vs := model.ViewScopeFromContext(ctx)
	if vs != nil && !vs.CanReadChannel(string(channelID)) {
		return agenttool.ResolvedTool{}, errors.ErrPermissionDenied
	}
	rows, err := c.channels.SearchTools(auth.WithPrincipal(ctx, a.principal), channelID, toolName)
	if err != nil {
		return agenttool.ResolvedTool{}, err
	}
	for _, row := range rows {
		if row.ChannelID != channelID || row.Name != toolName {
			continue
		}
		if !a.principal.CanCallTool(string(channelID), row.ReadOnly) {
			return agenttool.ResolvedTool{}, errors.ErrPermissionDenied
		}
		if vs != nil && !row.ReadOnly && !vs.CanWriteChannel(string(channelID)) {
			return agenttool.ResolvedTool{}, errors.ErrPermissionDenied
		}
		if a.viewerCallable && !a.principal.IsAdmin() && !row.ReadOnly {
			return agenttool.ResolvedTool{}, errors.ErrPermissionDenied
		}
		if !row.Online {
			return agenttool.ResolvedTool{}, agenttool.PreDispatchError(agenttool.Unavailable(errors.ErrUnavailable.New("Channel " + string(channelID) + " is offline; " + toolName + " cannot run until it reconnects")))
		}
		id := channelToolID(channelID, toolName)
		return agenttool.ResolvedTool{ID: id, DefinitionID: "channel", Name: row.Title, Description: row.Description, InputSchema: row.InputSchema, ReadOnly: row.ReadOnly, TimeoutSeconds: int64(c.channels.ToolTimeoutMax()/time.Second) + 5}, c.CheckCall(ctx, id, row.ReadOnly)
	}
	return agenttool.ResolvedTool{}, base.ErrToolNotFound
}

// catalogFailure marks known no-effect resolution failures correctable, except an offline target, which only waiting fixes.
func catalogFailure(err error) error {
	if err == nil || agenttool.IsCorrectable(err) || errors.Describe(err).Kind == errors.Unavailable {
		return err
	}
	return agenttool.Correctable(err)
}

// ResolveCall unwraps JSON dispatch before Agent hooks, audit and write accounting.
func (c *Catalog) ResolveCall(ctx context.Context, selected agenttool.ResolvedTool, args jsontext.Value) (agenttool.ResolvedTool, jsontext.Value, error) {
	if selected.ID == "call" {
		var in catalogCall
		if err := json.Unmarshal(args, &in, json.RejectUnknownMembers(true)); err != nil {
			return selected, args, agenttool.Correctable(errors.ErrInvalidArgument.Wrap(err, "Invalid call arguments"))
		}
		t, err := c.ResolveTarget(ctx, in.Name, in.Channel)
		if err != nil {
			return selected, args, err
		}
		if t.Kind == llm.ToolCustom {
			return t, in.Args, agenttool.Correctable(errors.ErrInvalidArgument.New("Raw tools cannot be called through call"))
		}
		selected, args = t, in.Args
	}
	if access, ok := ctx.Value(accessKey{}).(Access); ok && access.ChatSessionID != "" && selected.DefinitionID == "plugin" && c.installed != nil {
		if err := c.installed.ValidateCall(ctx, selected, args); err != nil {
			return selected, args, err
		}
	}
	return selected, args, nil
}

// Call is the shared JSON entry point for HTTP/CLI and direct dispatch calls; channel selects a Channel extension tool.
func (c *Catalog) Call(ctx context.Context, name, channel string, args jsontext.Value) (string, error) {
	t, err := c.ResolveTarget(ctx, name, channel)
	if err != nil {
		return "", err
	}
	t, args, err = c.ResolveCall(ctx, t, args)
	if err != nil {
		return "", err
	}
	return c.Execute(ctx, t, args)
}

// Execute reauthorizes even a previously resolved target and retains existing target execution and audit.
func (c *Catalog) Execute(ctx context.Context, selected agenttool.ResolvedTool, args jsontext.Value) (string, error) {
	return c.execute(ctx, selected, args, nil)
}

// ExecuteWithCallID executes an approved frozen tool call on behalf of the host using a one-time
// (callID, argsDigest) credential that is consumed on entry, deduplicated per callID in the catalog,
// and never propagates to nested calls.
func (c *Catalog) ExecuteWithCallID(ctx context.Context, selected agenttool.ResolvedTool, args jsontext.Value, callID base.ToolCallID, argsDigest string) (string, error) {
	if callID == "" {
		return "", errors.ErrPermissionDenied.New("Approved call credential requires a non-empty callID")
	}
	expectedDigest, _ := ctx.Value(expectedDescriptorDigestKey{}).(string)
	ctx = context.WithValue(ctx, expectedDescriptorDigestKey{}, "")
	grant := &approvedCallGrant{
		callID:                   callID,
		toolID:                   selected.ID,
		argsDigest:               argsDigest,
		expectedDescriptorDigest: expectedDigest,
		claimCatalogCallID:       true,
	}
	ctx = context.WithValue(ctx, approvedCallGrantKey{}, grant)
	ctx = RuntimeCallContext(ctx, callID)
	return c.execute(ctx, selected, args, nil)
}

func (c *Catalog) claimApprovedCallID(callID base.ToolCallID) bool {
	c.consumedCallMu.Lock()
	defer c.consumedCallMu.Unlock()
	if c.consumedCallIDs == nil {
		c.consumedCallIDs = map[base.ToolCallID]struct{}{}
	}
	if _, exists := c.consumedCallIDs[callID]; exists {
		return false
	}
	c.consumedCallIDs[callID] = struct{}{}
	return true
}

func (c *Catalog) ExecuteWithReceipt(ctx context.Context, selected agenttool.ResolvedTool, args jsontext.Value) (string, int, error) {
	var receiptBytes int
	output, err := c.execute(ctx, selected, args, &receiptBytes)
	return output, receiptBytes, err
}

type receiptBytesKey struct{}

// execute runs a resolved target. A Channel that is offline or whose connection fails is unavailable and never
// correctable, since only waiting fixes it; a Channel's own error on a read is a remote read failure.
func (c *Catalog) execute(ctx context.Context, selected agenttool.ResolvedTool, args jsontext.Value, receiptBytes *int) (string, error) {
	agenttool.PreWrite(ctx)
	ctx, decision, expectedDigest, err := c.evaluateExecute(ctx, selected, args)
	if err != nil {
		return "", err
	}
	if decision.DryRunResult != nil {
		return *decision.DryRunResult, nil
	}
	if decision.PendingActionResult != nil {
		return *decision.PendingActionResult, nil
	}
	if decision.DowngradeToDraft {
		ctx = withOutboundDowngrade(ctx, decision.HoldReason)
	}
	ctx = context.WithValue(ctx, receiptBytesKey{}, receiptBytes)
	if selected.DefinitionID == "plugin" && c.installed != nil {
		_, err := c.authorize(ctx)
		if err != nil {
			return "", err
		}
		if err := c.CheckCall(ctx, selected.ID, selected.ReadOnly); err != nil {
			return "", err
		}
		if expectedDigest != "" {
			liveResolved, rErr := c.installed.Resolve(ctx, selected.ID)
			if rErr != nil {
				return "", catalogFailure(rErr)
			}
			liveDigest, _ := c.DescriptorDigestForArgs(ctx, liveResolved, args)
			if liveDigest != expectedDigest {
				return "", agenttool.Correctable(errors.ErrConflict.New("Tool declaration or implementation changed before dispatch"))
			}
		}
		agenttool.MarkWriteStarted(ctx)
		return c.installed.Execute(withoutChatApprovedExec(ctx), selected, args)
	}
	t, err := c.resolveInner(ctx, selected.ID)
	if err != nil {
		return "", agenttool.PreDispatchError(catalogFailure(err))
	}
	if ctx.Value(runtimeKey{}) == true && !reflect.DeepEqual(selected, t) {
		return "", agenttool.PreDispatchError(agenttool.Correctable(errors.ErrConflict.New("Function configuration changed; resolve it again before execution")))
	}
	if selected.ReadOnly != t.ReadOnly || selected.Kind != t.Kind {
		return "", agenttool.PreDispatchError(agenttool.Correctable(errors.ErrConflict.New("Tool effect declaration changed; discover the target again")))
	}
	if expectedDigest != "" {
		liveDigest, _ := c.DescriptorDigestForArgs(ctx, t, args)
		if liveDigest != expectedDigest {
			return "", agenttool.PreDispatchError(agenttool.Correctable(errors.ErrConflict.New("Tool declaration or channel account changed before dispatch")))
		}
	}
	if t.Kind != llm.ToolCustom {
		schema, err := agenttool.CompileSchema(t.InputSchema)
		if err != nil {
			return "", err
		}
		if err := agenttool.ValidateJSON(schema, args); err != nil {
			return "", agenttool.PreWriteFailure(agenttool.PreDispatchError(err), t.InputSchema)
		}
		if err := c.validatePreDispatchArgs(t, args); err != nil {
			return "", agenttool.PreWriteFailure(agenttool.PreDispatchError(err), t.InputSchema)
		}
	}
	if t.DefinitionID == "mcp" {
		return c.executeMCPTool(ctx, t, args)
	}
	if t.DefinitionID != "channel" {
		a, err := c.authorizeRuntime(ctx)
		if err != nil {
			return "", err
		}
		agenttool.MarkWriteStarted(ctx)
		return c.registry.Execute(ctx, t, args, a.Management, false)
	}
	a, err := c.authorizeRuntime(ctx)
	if err != nil {
		return "", err
	}
	ctx = auth.WithPrincipal(ctx, a.principal)
	channelID, name, _ := strings.Cut(strings.TrimPrefix(t.ID, "channel."), ".")
	if vs := model.ViewScopeFromContext(ctx); vs != nil {
		if !vs.CanReadChannel(channelID) || (!t.ReadOnly && !vs.CanWriteChannel(channelID)) {
			return "", errors.ErrPermissionDenied
		}
	}
	if a.viewerCallable && !a.principal.IsAdmin() && !t.ReadOnly {
		return "", errors.ErrPermissionDenied
	}
	callCtx, cancel := context.WithTimeout(ctx, time.Duration(t.TimeoutSeconds)*time.Second)
	defer cancel()
	caller := model.ToolCallerFrom(ctx)
	agenttool.MarkWriteStarted(ctx)
	result, err := c.channels.CallTool(callCtx, model.ToolInvocation{CallID: hostCallID(ctx), ChannelID: base.ChannelID(channelID), Name: name, Arguments: args, Detach: !t.ReadOnly && ctx.Value(runtimeKey{}) != true, CallerKind: caller.Kind, CallerID: caller.ID}, nil)
	_, remote := errors.AsType[*channelclient.RemoteError](err)
	if err != nil && !remote && errors.Describe(err).Kind == errors.Unavailable {
		return string(result), agenttool.Unavailable(err)
	}
	if err != nil && t.ReadOnly {
		result = nil
		if remote {
			err = agenttool.RemoteReadFailure(err)
		} else {
			err = agenttool.Correctable(err)
		}
	}
	return string(result), err
}

// RuntimeContext authenticates a script host without changing its management or send scope.
func (c *Catalog) RuntimeContext(ctx context.Context) (context.Context, Access, error) {
	a, err := c.authorizeRuntime(ctx)
	if err == nil {
		ctx = auth.WithPrincipal(ctx, a.principal)
	}
	return context.WithValue(ctx, runtimeKey{}, true), a, err
}

// evaluateExecute is the single convergence point called as the first line of Catalog.execute (before the plugin branch).
func (c *Catalog) evaluateExecute(ctx context.Context, selected agenttool.ResolvedTool, args jsontext.Value) (context.Context, PolicyDecision, string, error) {
	approvedOnce := false
	expectedDigest := ""
	if grant, ok := ctx.Value(approvedCallGrantKey{}).(*approvedCallGrant); ok && grant != nil {
		ctx = context.WithValue(ctx, approvedCallGrantKey{}, nil)
		if !grant.used.CompareAndSwap(false, true) {
			return ctx, PolicyDecision{}, "", errors.ErrPermissionDenied.New("Approved call credential has already been consumed")
		}
		digest, err := CanonicalArgsDigest(args)
		if err != nil {
			return ctx, PolicyDecision{}, "", agenttool.Correctable(errors.ErrInvalidArgument.Wrap(err, "Invalid tool arguments"))
		}
		if grant.callID == "" || grant.toolID != selected.ID || grant.argsDigest != digest {
			return ctx, PolicyDecision{}, "", errors.ErrPermissionDenied.New("Approved call credential does not match frozen tool or arguments")
		}
		if grant.claimCatalogCallID && !c.claimApprovedCallID(grant.callID) {
			return ctx, PolicyDecision{}, "", errors.ErrPermissionDenied.New("Approved call ID has already been dispatched")
		}
		expectedDigest = grant.expectedDescriptorDigest
		approvedOnce = true
	}
	policy := RunPolicyFrom(ctx)
	a, authErr := c.authorizeRuntime(ctx)
	if authErr != nil && (policy != nil || approvedOnce) {
		return ctx, PolicyDecision{}, "", authErr
	}
	if (selected.ID == "bot.save" || selected.ID == "automation.save") && hasMCPBindingsArg(args) {
		if err := CanWriteMCPBindings(ctx); err != nil {
			return ctx, PolicyDecision{}, "", err
		}
	}
	if selected.ID == "mcp.manage" {
		if err := CanManageMCP(ctx); err != nil {
			return ctx, PolicyDecision{}, "", err
		}
		if isRuntimeContext(ctx) {
			return ctx, PolicyDecision{}, "", mcpManageRuntimeDeny()
		}
	} else if selected.ID == "mcp.list" && hasIncludeAllArg(args) {
		if err := CanManageMCP(ctx); err != nil {
			return ctx, PolicyDecision{}, "", err
		}
	}
	desc := selected
	if desc.DefinitionID == "mcp" || model.IsMCPServerTool(desc.ID) {
		desc.ReadOnly = false
	} else if desc.DefinitionID == "plugin" && c.installed != nil {
		if resolved, rErr := c.installed.Resolve(withDiscoveryPhase(ctx), desc.ID); rErr == nil {
			desc.ReadOnly = resolved.ReadOnly
			if len(desc.InputSchema) == 0 {
				desc.InputSchema = resolved.InputSchema
			}
			if len(desc.Config) == 0 {
				desc.Config = resolved.Config
			}
			if desc.Name == "" {
				desc.Name = resolved.Name
			}
		}
	} else if c.registry != nil {
		for _, def := range c.registry.Definitions() {
			if def.ID == desc.ID {
				desc.ReadOnly = def.ReadOnly
				desc.ManagementOnly = def.ManagementOnly
				if len(desc.InputSchema) == 0 {
					desc.InputSchema = def.InputSchema
				}
				if desc.Name == "" {
					desc.Name = def.Name
				}
				break
			}
		}
	}
	var decision PolicyDecision
	if policy != nil {
		deps := policyEvalDeps{
			outbox:       c.outbox,
			bots:         c.bots,
			enqueuer:     c.pendingActions,
			approvedOnce: approvedOnce,
			descriptorHash: func(rctx context.Context, d agenttool.ResolvedTool, rawArgs jsontext.Value) string {
				h, _ := c.DescriptorDigestForArgs(rctx, d, rawArgs)
				return h
			},
			resolveChannel: func(rctx context.Context, principal *auth.Principal, ref string) (base.ChannelID, error) {
				acc := a
				if principal != nil {
					acc.principal = principal
				}
				row, rErr := c.resolveChannel(rctx, acc, ref)
				return row.ID, rErr
			},
		}
		evalCtx := context.WithValue(ctx, policyEvalDepsKey{}, deps)
		var evalErr error
		decision, evalErr = Evaluate(evalCtx, policy, a.principal, desc, args)
		if evalErr != nil {
			return ctx, PolicyDecision{}, "", evalErr
		}
		if decision.DryRunResult != nil || decision.PendingActionResult != nil {
			return ctx, decision, "", nil
		}
	}

	if approvedOnce {
		ctx = withChatApprovedExec(ctx, desc.ID)
		return ctx, decision, expectedDigest, nil
	}

	if authErr == nil && a.ChatSessionID != "" && !desc.ReadOnly && isChatApprovableLeafTool(desc.ID) {
		permMode := PermissionModeFrom(ctx)
		normalized, pErr := model.NormalizeChatPermissionMode(permMode)
		standardApproval := permMode != "" && pErr == nil && normalized == model.ChatPermissionStandard
		var pluginAssess PluginApprovalAssessment
		if IsPluginWriteTool(desc.ID) && c.pluginApproval != nil && (permMode == "" || (pErr == nil && normalized != model.ChatPermissionReadOnly)) {
			if ctx.Value(runtimeKey{}) == true {
				return ctx, PolicyDecision{}, "", agenttool.Deny(fmt.Sprintf(
					"Plugin write tool %q cannot run inside execute scripts; invoke it directly via call.",
					desc.ID,
				))
			}
			var assessErr error
			pluginAssess, assessErr = c.pluginApproval.AssessPluginToolApproval(ctx, desc.ID, args)
			if assessErr != nil {
				return ctx, PolicyDecision{}, "", assessErr
			}
		}
		if standardApproval && pluginAssess.ZeroPrivilegeAuthoring && !pluginAssess.RequiresApproval {
			ctx = withChatApprovedExec(ctx, desc.ID)
			ctx = WithAutoZeroPrivilegePluginApproval(ctx)
			return ctx, decision, expectedDigest, nil
		}
		if standardApproval || pluginAssess.RequiresApproval {
			if ctx.Value(runtimeKey{}) == true {
				return ctx, PolicyDecision{}, "", agenttool.Deny(fmt.Sprintf(
					"Permission mode %q blocks %q inside execute scripts; please use call to invoke this write action individually.",
					normalized, desc.ID,
				))
			}
			if desc.Kind != llm.ToolCustom && len(desc.InputSchema) > 0 {
				schema, sErr := agenttool.CompileSchema(desc.InputSchema)
				if sErr != nil {
					return ctx, PolicyDecision{}, "", sErr
				}
				if vErr := agenttool.ValidateJSON(schema, args); vErr != nil {
					return ctx, PolicyDecision{}, "", agenttool.PreWriteFailure(agenttool.PreDispatchError(vErr), desc.InputSchema)
				}
				if vErr := c.validatePreDispatchArgs(desc, args); vErr != nil {
					return ctx, PolicyDecision{}, "", agenttool.PreWriteFailure(agenttool.PreDispatchError(vErr), desc.InputSchema)
				}
			}
			liveDescDigest, accountFP := c.DescriptorDigestForArgs(ctx, desc, args)
			op := ExtractToolOp(args)
			disableSessionAllow := pluginAssess.DisableSessionAllow || (desc.ID == "mcp.manage" && op != "sync")
			var botID base.BotID
			var botStopEpoch int64
			if policy != nil {
				for _, p := range policy.chain() {
					if p.BotID != "" {
						botID = p.BotID
						botStopEpoch = p.BotStopEpoch
					}
				}
			} else if a.BotID != "" {
				botID = a.BotID
				if c.bots != nil {
					if liveBot, bErr := c.bots.Bot(ctx, botID); bErr == nil {
						botStopEpoch = liveBot.StopEpoch
					}
				}
			}
			if !disableSessionAllow && c.sessionGrants != nil && a.ExecutionID != "" {
				granted, gErr := c.sessionGrants.HasSessionGrant(ctx, ChatSessionGrantQuery{
					AgentSessionID:     base.AgentSessionID(a.ExecutionID),
					Principal:          a.Subject,
					BotID:              botID,
					BotStopEpoch:       botStopEpoch,
					ToolID:             desc.ID,
					Op:                 op,
					DescriptorDigest:   liveDescDigest,
					AccountFingerprint: accountFP,
				})
				if gErr != nil {
					return ctx, PolicyDecision{}, "", gErr
				}
				if granted {
					ctx = withChatApprovedExec(ctx, desc.ID)
					return ctx, decision, liveDescDigest, nil
				}
			}
			argsDigest, dErr := CanonicalArgsDigest(args)
			if dErr != nil {
				return ctx, PolicyDecision{}, "", agenttool.Correctable(errors.ErrInvalidArgument.Wrap(dErr, "Invalid tool arguments"))
			}
			argsCopy := jsontext.Value(cmp.Or(string(args), "{}"))
			sanitizedArgs, secretsJSON, hasSecrets, isoErr := IsolateSensitiveArgs(argsCopy)
			if isoErr != nil {
				return ctx, PolicyDecision{}, "", agenttool.Correctable(errors.ErrInvalidArgument.Wrap(isoErr, "Invalid tool arguments"))
			}
			secretRef := ""
			if hasSecrets {
				if c.secrets == nil {
					return ctx, PolicyDecision{}, "", errors.ErrUnavailable.New("Approval secret store is not configured")
				}
				secretRef = NewApprovalSecretID()
				if pErr := c.secrets.PutApprovalSecret(ctx, secretRef, string(secretsJSON)); pErr != nil {
					return ctx, PolicyDecision{}, "", pErr
				}
			}
			inputRaw, mErr := json.Marshal(struct {
				ToolID              string                       `json:"toolID"`
				ToolTitle           string                       `json:"toolTitle"`
				Op                  string                       `json:"op,omitempty"`
				Args                jsontext.Value               `json:"args"`
				SecretRef           string                       `json:"secretRef,omitempty"`
				ArgsDigest          string                       `json:"argsDigest"`
				DescriptorDigest    string                       `json:"descriptorDigest"`
				AccountFingerprint  string                       `json:"accountFingerprint,omitempty"`
				BotID               base.BotID                   `json:"botID,omitempty"`
				BotStopEpoch        int64                        `json:"botStopEpoch,omitempty"`
				DisableSessionAllow bool                         `json:"disableSessionAllow,omitempty"`
				ExecWarning         string                       `json:"execWarning,omitempty"`
				Capabilities        jsontext.Value               `json:"capabilities,omitempty"`
				Findings            jsontext.Value               `json:"findings,omitempty"`
				InUse               jsontext.Value               `json:"inUse,omitempty"`
				ApprovedTargets     []model.ApprovedPluginTarget `json:"approvedTargets,omitempty"`
			}{
				ToolID:              desc.ID,
				ToolTitle:           cmp.Or(desc.Name, desc.ID),
				Op:                  op,
				Args:                sanitizedArgs,
				SecretRef:           secretRef,
				ArgsDigest:          argsDigest,
				DescriptorDigest:    liveDescDigest,
				AccountFingerprint:  accountFP,
				BotID:               botID,
				BotStopEpoch:        botStopEpoch,
				DisableSessionAllow: disableSessionAllow,
				ExecWarning:         pluginAssess.ExecWarning,
				Capabilities:        pluginAssess.Capabilities,
				Findings:            pluginAssess.Findings,
				InUse:               pluginAssess.InUse,
				ApprovedTargets:     pluginAssess.ApprovedTargets,
			})
			if mErr != nil {
				return ctx, PolicyDecision{}, "", mErr
			}
			return ctx, PolicyDecision{}, "", &agenttool.Deferred{
				Kind:                "tool_approval",
				Principal:           a.Subject,
				SessionID:           a.ChatSessionID,
				MessageID:           a.ChatMessageID,
				Input:               jsontext.Value(inputRaw),
				ToolID:              desc.ID,
				ToolTitle:           cmp.Or(desc.Name, desc.ID),
				Op:                  op,
				DescriptorDigest:    liveDescDigest,
				AccountFingerprint:  accountFP,
				ArgsDigest:          argsDigest,
				BotID:               botID,
				BotStopEpoch:        botStopEpoch,
				DisableSessionAllow: disableSessionAllow,
			}
		}
	}

	return ctx, decision, "", nil
}
