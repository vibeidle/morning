package model

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/plugin/scan"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// Atomic plugin permissions (12 items).
const (
	PluginPermLibraryRead   = "library.read"
	PluginPermLibraryWrite  = "library.write"
	PluginPermChannelsRead  = "channels.read"
	PluginPermChannelsWrite = "channels.write"
	PluginPermPeopleRead    = "people.read"
	PluginPermPeopleWrite   = "people.write"
	PluginPermEventsRead    = "events.read"
	PluginPermEventsWrite   = "events.write"
	PluginPermNotify        = "notify"
	PluginPermNet           = "net"
	PluginPermLLM           = "llm"
	PluginPermExec          = "exec"
)

// AllPluginPermissions lists the 12 canonical atomic permissions in deterministic order.
var AllPluginPermissions = []string{
	PluginPermLibraryRead,
	PluginPermLibraryWrite,
	PluginPermChannelsRead,
	PluginPermChannelsWrite,
	PluginPermPeopleRead,
	PluginPermPeopleWrite,
	PluginPermEventsRead,
	PluginPermEventsWrite,
	PluginPermNotify,
	PluginPermNet,
	PluginPermLLM,
	PluginPermExec,
}

// ValidPluginPermission reports whether perm is one of the 12 canonical plugin permissions.
func ValidPluginPermission(perm string) bool {
	return slices.Contains(AllPluginPermissions, perm)
}

// PluginPermissionSet stores normalized atomic permissions for runtime enforcement and intersection.
type PluginPermissionSet map[string]bool

// NewPluginPermissionSet creates a normalized permission set from manifest permissions.
func NewPluginPermissionSet(perms []string) PluginPermissionSet {
	if len(perms) == 0 {
		return nil
	}
	set := make(PluginPermissionSet, len(perms))
	for _, p := range perms {
		if ValidPluginPermission(p) {
			set[p] = true
		}
	}
	return set
}

// Has reports whether this set grants perm, including implied read permissions from write permissions.
func (s PluginPermissionSet) Has(perm string) bool {
	if len(s) == 0 {
		return false
	}
	if s[perm] {
		return true
	}
	switch perm {
	case PluginPermLibraryRead:
		return s[PluginPermLibraryWrite]
	case PluginPermChannelsRead:
		return s[PluginPermChannelsWrite]
	case PluginPermPeopleRead:
		return s[PluginPermPeopleWrite]
	case PluginPermEventsRead:
		return s[PluginPermEventsWrite]
	}
	return false
}

// Intersect returns the effective permission intersection of two plugin permission sets,
// preserving implied read permissions (e.g. library.write ∩ library.read = library.read).
func (s PluginPermissionSet) Intersect(other PluginPermissionSet) PluginPermissionSet {
	if len(s) == 0 || len(other) == 0 {
		return nil
	}
	out := make(PluginPermissionSet)
	for _, perm := range AllPluginPermissions {
		if s.Has(perm) && other.Has(perm) {
			out[perm] = true
		}
	}
	return out
}

// Sorted returns the canonical sorted slice of permissions present in s.
func (s PluginPermissionSet) Sorted() []string {
	if len(s) == 0 {
		return nil
	}
	out := make([]string, 0, len(s))
	for _, perm := range AllPluginPermissions {
		if s[perm] {
			out = append(out, perm)
		}
	}
	return out
}

// Risk levels derived deterministically from manifest permissions and contributions.
const (
	PluginRiskElevated    = "elevated"
	PluginRiskStandard    = "standard"
	PluginRiskSandboxed   = "sandboxed"
	PluginRiskDeclarative = "declarative"
)

const (
	PluginVisibilityAdmin = "admin"
	PluginVisibilityAll   = "all"

	PluginOriginLocal     = "local"
	PluginOriginInstalled = "installed"
	PluginOriginDev       = "dev"
	PluginOriginBuiltin   = "builtin"

	PluginAutoUpdateManual = "manual"
	PluginAutoUpdateAuto   = "auto"

	PluginExecWarningMessage = "This plugin can run arbitrary programs on this machine"

	PluginAutomationDedupPrefix = "plugin:"
	SkillMorningViewID          = base.SkillID("morning-view")
)

// PluginSkill declares a package-relative Markdown Skill shipped inside a plugin bundle.
type PluginSkill struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	File        string `json:"file"`
}

// PluginEngines declares minimum compatible host versions.
type PluginEngines struct {
	Morning string `json:"morning,omitempty"`
}

// ErrPluginAutomationSkipped signals that a plugin-managed automation skipped execution at runtime
// admission because its package requires configuration, capability approval, or a missing symbolic reference.
var ErrPluginAutomationSkipped = errors.Define(
	"automation.plugin_skipped",
	errors.Conflict,
	"Plugin automation skipped",
	"Complete plugin configuration and confirm required permissions to resume execution.",
)

// PluginAutomationDedupKey returns the canonical reserved dedupKey for a plugin-managed automation.
func PluginAutomationDedupKey(pkgName, key string) string {
	return PluginAutomationDedupPrefix + pkgName + ":" + key
}

// PluginAutomationBundle groups built-in bots and automation rules in 1:1 parity with Morning Automations.
type PluginAutomationBundle struct {
	Bots  []PluginBot            `json:"bots,omitempty"`
	Rules []PluginAutomationRule `json:"rules,omitempty"`
}

// PluginBot declares a read-only plugin-owned Bot synced atomically with package lifecycle.
type PluginBot struct {
	Key         string `json:"key"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Avatar      string `json:"avatar,omitempty"`
	Soul        string `json:"soul,omitempty"`
}

// PluginAutomationAction declares the action run by a plugin-managed automation rule.
// Kind must be "agent", "script", or "tool".
type PluginAutomationAction struct {
	Kind      string         `json:"kind"`
	Tool      string         `json:"tool,omitempty"`
	Input     jsontext.Value `json:"input,omitempty"`
	Script    string         `json:"script,omitempty"`
	Prompt    string         `json:"prompt,omitempty"`
	Reasoning string         `json:"reasoning,omitempty"`
	MaxSteps  int64          `json:"maxSteps,omitzero"`
}

// PluginAutomationSessionRule declares one session rule in a plugin automation manifest,
// allowing ChannelID to be either a concrete ChannelID string or a symbolic {"$config": "<key>"} object.
type PluginAutomationSessionRule struct {
	ChannelID  jsontext.Value `json:"channelID"`
	SessionIDs []string       `json:"sessionIDs,omitempty"`
	Labels     []string       `json:"labels,omitempty"`
	Self       string         `json:"self,omitempty"`
}

// PluginAutomationRule declares a plugin-bound automation rule synced atomically with package lifecycle.
type PluginAutomationRule struct {
	Key             string                        `json:"key"`
	Name            string                        `json:"name"`
	Bot             string                        `json:"bot,omitempty"`
	Trigger         string                        `json:"trigger"`
	Cron            string                        `json:"cron,omitempty"`
	IntervalSeconds int64                         `json:"intervalSeconds,omitzero"`
	Events          []string                      `json:"events,omitempty"`
	SessionRules    []PluginAutomationSessionRule `json:"sessionRules,omitempty"`
	MessageFilters  []MessageFilter               `json:"messageFilters,omitempty"`
	DebounceSeconds int64                         `json:"debounceSeconds,omitzero"`
	RecentMessages  int64                         `json:"recentMessages,omitzero"`
	PermissionMode  string                        `json:"permissionMode,omitempty"`
	Coalesce        string                        `json:"coalesce,omitempty"`
	Action          PluginAutomationAction        `json:"action"`
}

// AutomationTemplateSpec persists unresolved symbolic action and sessionRules declarations on automations.template_spec_json.
type AutomationTemplateSpec struct {
	Package      string                        `json:"package"`
	Key          string                        `json:"key"`
	Bot          string                        `json:"bot,omitempty"`
	Coalesce     string                        `json:"coalesce,omitempty"`
	Action       PluginAutomationAction        `json:"action"`
	SessionRules []PluginAutomationSessionRule `json:"sessionRules,omitempty"`
}

// ResolvedPluginAutomation holds concrete action and session rules resolved from symbolic references at admission time.
type ResolvedPluginAutomation struct {
	Automation          *Automation
	Action              BoundAutomationAction
	SessionRules        []SessionRules
	Coalesce            string
	Epoch               string
	Digest              string
	SanitizedConfigJSON string
}

// PluginTool declares a unified external tool using a default-exported JS/TS module.
type PluginTool struct {
	Description         string            `json:"description"`
	Script              string            `json:"script"`
	InputSchema         jsontext.Value    `json:"inputSchema"`
	OutputSchema        jsontext.Value    `json:"outputSchema,omitempty"`
	ReadOnly            bool              `json:"readOnly,omitempty"`
	AgentVisible        *bool             `json:"agentVisible,omitempty"`
	Coalesce            string            `json:"coalesce,omitempty"`
	Parameters          map[string]string `json:"parameters,omitempty"`
	ChatEntry           string            `json:"chatEntry,omitempty"`
	OutputKind          string            `json:"outputKind,omitempty"`
	PartialStatus       bool              `json:"partialStatus,omitzero"`
	RecoverWriteReceipt bool              `json:"recoverWriteReceipt,omitzero"`
	RedactInput         bool              `json:"redactInput,omitzero"`
}

// IsAgentVisible reports whether this tool is discoverable and callable by Agents (default true).
func (t PluginTool) IsAgentVisible() bool {
	return t.AgentVisible == nil || *t.AgentVisible
}

// OutputDirectories returns the parameter names annotated as outputDir.
func (t PluginTool) OutputDirectories() []string {
	var names []string
	for name, kind := range t.Parameters {
		if kind == "outputDir" {
			names = append(names, name)
		}
	}
	return names
}

// PluginUIServerHandler declares optional metadata for one named export in ui.server.
type PluginUIServerHandler struct {
	Description    string         `json:"description,omitempty"`
	ReadOnly       bool           `json:"readOnly,omitempty"`
	ViewerCallable bool           `json:"viewerCallable,omitempty"`
	InputSchema    jsontext.Value `json:"inputSchema,omitempty"`
	OutputSchema   jsontext.Value `json:"outputSchema,omitempty"`
	RedactInput    bool           `json:"redactInput,omitzero"`
}

// PluginUIServer declares the private backend entry module and optional handler metadata for a plugin UI.
// Decodes from either a string shorthand ("ui/server.ts") or an object {"entry": "...", "handlers": {...}}.
type PluginUIServer struct {
	Entry    string                           `json:"entry"`
	Handlers map[string]PluginUIServerHandler `json:"handlers,omitempty"`
}

type pluginUIServerObject struct {
	Entry    string                           `json:"entry"`
	Handlers map[string]PluginUIServerHandler `json:"handlers,omitempty"`
}

// UnmarshalJSON decodes either a string path or an object {entry, handlers?}.
func (u *PluginUIServer) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return fmt.Errorf("empty ui.server")
	}
	switch trimmed[0] {
	case '"':
		var entry string
		if err := json.Unmarshal(trimmed, &entry); err != nil {
			return err
		}
		*u = PluginUIServer{Entry: entry}
		return nil
	case '{':
		var obj pluginUIServerObject
		if err := json.Unmarshal(trimmed, &obj, json.RejectUnknownMembers(true)); err != nil {
			return err
		}
		*u = PluginUIServer(obj)
		return nil
	default:
		return fmt.Errorf("ui.server must be a string path or an object with entry")
	}
}

// MarshalJSON encodes entry-only server specs as strings and specs with handlers as objects.
func (u PluginUIServer) MarshalJSON() ([]byte, error) {
	if len(u.Handlers) == 0 {
		return json.Marshal(u.Entry)
	}
	return json.Marshal(pluginUIServerObject(u))
}

// HasAutomationBotKey reports whether m.Automation declares a Bot with the given key.
func (m PluginManifest) HasAutomationBotKey(key string) bool {
	if m.Automation == nil || key == "" {
		return false
	}
	for _, b := range m.Automation.Bots {
		if b.Key == key {
			return true
		}
	}
	return false
}

// HasAutomationRuleKey reports whether m.Automation declares an Automation rule with the given key.
func (m PluginManifest) HasAutomationRuleKey(key string) bool {
	if m.Automation == nil || key == "" {
		return false
	}
	for _, r := range m.Automation.Rules {
		if r.Key == key {
			return true
		}
	}
	return false
}

// AutomationBelongsToManifest reports whether a persisted plugin-owned Automation row matches a rule key declared in m.
func (m PluginManifest) AutomationBelongsToManifest(row Automation) bool {
	if row.TemplateSpecJSON.IsSQLNull() {
		return false
	}
	spec, err := row.TemplateSpecJSON.Decode[AutomationTemplateSpec]()
	if err != nil {
		return false
	}
	return m.HasAutomationRuleKey(spec.Key)
}

// PluginManifest describes a Morning plugin package manifest (plugin.json).
type PluginManifest struct {
	Name         string                  `json:"name"`
	Version      string                  `json:"version,omitempty"`
	Title        string                  `json:"title,omitempty"`
	Titles       map[string]string       `json:"titles,omitempty"`
	Description  string                  `json:"description"`
	Descriptions map[string]string       `json:"descriptions,omitempty"`
	Icon         *PluginIcon             `json:"icon,omitempty"`
	Author       string                  `json:"author,omitempty"`
	Homepage     string                  `json:"homepage,omitempty"`
	Repository   string                  `json:"repository,omitempty"`
	License      string                  `json:"license,omitempty"`
	Keywords     []string                `json:"keywords,omitempty"`
	Engines      *PluginEngines          `json:"engines,omitempty"`
	Visibility   string                  `json:"visibility,omitempty"`
	Docs         []string                `json:"docs,omitempty"`
	Permissions  []string                `json:"permissions,omitempty"`
	Config       jsontext.Value          `json:"config,omitempty"`
	ConfigSchema jsontext.Value          `json:"configSchema,omitempty"`
	Tools        map[string]PluginTool   `json:"tools,omitempty"`
	Skills       []PluginSkill           `json:"skills,omitempty"`
	Hooks        map[string]PluginHook   `json:"hooks,omitempty"`
	Automation   *PluginAutomationBundle `json:"automation,omitempty"`
	Templates    []string                `json:"templates,omitempty"`
	UI           *PluginUI               `json:"ui,omitempty"`
}

// PermissionSet returns the normalized runtime permission set declared by this manifest.
func (m PluginManifest) PermissionSet() PluginPermissionSet {
	return NewPluginPermissionSet(m.Permissions)
}

// HasPermission reports whether this manifest declares perm (accounting for implied read permissions).
func (m PluginManifest) HasPermission(perm string) bool {
	return m.PermissionSet().Has(perm)
}

// HasReplaces reports whether any UI page replaces a built-in host view.
func (m PluginManifest) HasReplaces() bool {
	return m.UI != nil && slices.ContainsFunc(m.UI.Pages, func(p PluginUIPage) bool { return p.Replaces != "" })
}

// HasAutomation reports whether the manifest declares any bots or automation rules.
func (m PluginManifest) HasAutomation() bool {
	return m.Automation != nil && (len(m.Automation.Bots) > 0 || len(m.Automation.Rules) > 0)
}

// HasServer reports whether the manifest declares a private ui.server module.
func (m PluginManifest) HasServer() bool {
	return m.UI != nil && m.UI.Server != nil && strings.TrimSpace(m.UI.Server.Entry) != ""
}

// HasBackendCapabilities reports whether the manifest declares any backend execution or host-replacement capability.
func (m PluginManifest) HasBackendCapabilities() bool {
	return len(m.Tools) > 0 || len(m.Hooks) > 0 || m.HasServer() || m.HasAutomation() || m.HasReplaces()
}

// HasSandboxedUI reports whether the manifest declares any HTML/TS/TSX frontend UI code (excluding declarative board-only pages).
func (m PluginManifest) HasSandboxedUI() bool {
	if m.UI == nil {
		return false
	}
	if len(m.UI.Panels) > 0 || len(m.UI.Actions) > 0 {
		return true
	}
	return slices.ContainsFunc(m.UI.Pages, func(p PluginUIPage) bool { return p.Entry != "" })
}

// HasContribution reports whether the manifest declares at least one of the 6 orthogonal contributions.
func (m PluginManifest) HasContribution() bool {
	return len(m.Tools) > 0 ||
		len(m.Skills) > 0 ||
		len(m.Hooks) > 0 ||
		m.HasAutomation() ||
		len(m.Templates) > 0 ||
		m.UI.HasUI() ||
		m.HasServer()
}

// DefaultVisibility derives the default visibility when manifest.visibility is omitted.
// Any permission or backend capability defaults to "admin"; otherwise "all".
func (m PluginManifest) DefaultVisibility() string {
	if len(m.Permissions) > 0 || m.HasBackendCapabilities() {
		return PluginVisibilityAdmin
	}
	return PluginVisibilityAll
}

// EffectiveVisibility derives the manifest-level visibility without host overrides or approval gating.
func (m PluginManifest) EffectiveVisibility() string {
	if m.DefaultVisibility() == PluginVisibilityAdmin {
		return PluginVisibilityAdmin
	}
	if m.Visibility == PluginVisibilityAdmin {
		return PluginVisibilityAdmin
	}
	return PluginVisibilityAll
}

// RequestedVisibility returns the visibility requested by the manifest (or DefaultVisibility when omitted).
func (m PluginManifest) RequestedVisibility() string {
	if m.Visibility == PluginVisibilityAdmin || m.Visibility == PluginVisibilityAll {
		return m.Visibility
	}
	return m.DefaultVisibility()
}

// RiskLevel derives the read-only risk level: elevated > standard > sandboxed > declarative.
func (m PluginManifest) RiskLevel() string {
	if m.HasPermission(PluginPermExec) || m.HasReplaces() {
		return PluginRiskElevated
	}
	if len(m.Permissions) > 0 || m.HasBackendCapabilities() {
		return PluginRiskStandard
	}
	if m.HasSandboxedUI() {
		return PluginRiskSandboxed
	}
	return PluginRiskDeclarative
}

// SortedPermissions returns the manifest's declared permissions sorted canonically.
func (m PluginManifest) SortedPermissions() []string {
	if len(m.Permissions) == 0 {
		return nil
	}
	out := slices.Clone(m.Permissions)
	slices.Sort(out)
	return slices.Compact(out)
}

// DisplayTitle returns manifest.Title falling back to manifest.Name.
func (m PluginManifest) DisplayTitle() string {
	return cmp.Or(strings.TrimSpace(m.Title), m.Name)
}

// Capabilities returns the deterministic sorted list of declared package capability badges.
func (m PluginManifest) Capabilities() []string {
	var caps []string
	if m.HasAutomation() {
		caps = append(caps, "automation")
	}
	if m.HasPermission(PluginPermExec) {
		caps = append(caps, "exec")
	}
	if len(m.Hooks) > 0 {
		caps = append(caps, "hooks")
	}
	if m.HasReplaces() {
		caps = append(caps, "replaces")
	}
	if len(m.Skills) > 0 {
		caps = append(caps, "skills")
	}
	if len(m.Templates) > 0 {
		caps = append(caps, "templates")
	}
	if len(m.Tools) > 0 {
		caps = append(caps, "tools")
	}
	if m.UI.HasViews() {
		caps = append(caps, "view")
	}
	return caps
}

// Configurable reports whether the package declares configuration defaults or a configuration schema.
func (m PluginManifest) Configurable() bool {
	return len(m.ConfigSchema) > 0 || len(m.Config) > 0
}

// ConflictingTool reports whether other declares a fully-qualified tool name colliding with this manifest.
func (m PluginManifest) ConflictingTool(other PluginManifest) string {
	if m.Name == other.Name {
		return ""
	}
	for key := range other.Tools {
		full := other.Name + "." + key
		local, ok := strings.CutPrefix(full, m.Name+".")
		if _, declared := m.Tools[local]; ok && declared {
			return full
		}
	}
	return ""
}

const (
	HookPrepare    = "agent.prepare"
	HookBefore     = "tool.before"
	HookAfter      = "tool.after"
	HookBeforeSend = "message.before_send"
)

type PluginHook struct {
	Script    string   `json:"script"`
	Order     int      `json:"order,omitempty"`
	TimeoutMs *int     `json:"timeoutMs,omitempty"`
	Tools     []string `json:"tools,omitempty"`
	OnError   string   `json:"onError,omitempty"`
}

type PluginHookSummary struct {
	Point     string
	Script    string
	Order     int
	TimeoutMs int
	Tools     []string
	OnError   string
	Calls     int64
	AvgMs     int64
	MaxMs     int64
	Failures  int
	LastError string
}

// PluginPreviewHook summarizes a declared hook point for pre-install inspection.
type PluginPreviewHook struct {
	Point   string `json:"point"`
	Order   int    `json:"order,omitempty"`
	OnError string `json:"onError,omitempty"`
}

// PluginPreviewPage summarizes a declared UI page for pre-install inspection.
type PluginPreviewPage struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Replaces string `json:"replaces,omitempty"`
}

// PluginPreviewPanel summarizes a declared UI panel for pre-install inspection.
type PluginPreviewPanel struct {
	ID           string   `json:"id"`
	Slot         string   `json:"slot"`
	Title        string   `json:"title"`
	ChannelTypes []string `json:"channelTypes,omitempty"`
}

// PluginPreviewAction summarizes a declared UI action for pre-install inspection.
type PluginPreviewAction struct {
	ID           string   `json:"id"`
	Placement    string   `json:"placement"`
	Title        string   `json:"title"`
	ChannelTypes []string `json:"channelTypes,omitempty"`
	Open         string   `json:"open,omitempty"`
	Run          string   `json:"run,omitempty"`
}

// PluginPreviewTool summarizes a declared tool for pre-install inspection.
type PluginPreviewTool struct {
	Name         string `json:"name"`
	ReadOnly     bool   `json:"readOnly"`
	AgentVisible bool   `json:"agentVisible"`
}

// PluginPreviewSource summarizes a resolved package source for pre-install inspection.
type PluginPreviewSource struct {
	Spec             string `json:"spec"`
	Revision         string `json:"revision"`
	Integrity        string `json:"integrity,omitempty"`
	Subdir           string `json:"subdir,omitempty"`
	DiscoveredSubdir string `json:"discoveredSubdir,omitempty"`
	ResolvedFrom     string `json:"resolvedFrom,omitempty"`
}

// PluginInstallConflict describes an existing database registration or occupied path colliding with a candidate package.
type PluginInstallConflict struct {
	Kind               string `json:"kind"`
	ExistingOrigin     string `json:"existingOrigin,omitempty"`
	ExistingVersion    string `json:"existingVersion,omitempty"`
	ExistingPath       string `json:"existingPath,omitempty"`
	ExistingSourceSpec string `json:"existingSourceSpec,omitempty"`
	SameSource         bool   `json:"sameSource,omitempty"`
	HasGit             bool   `json:"hasGit,omitempty"`
	IsSymlink          bool   `json:"isSymlink,omitempty"`
	ExistingError      string `json:"existingError,omitempty"`
	OverwriteBlocked   bool   `json:"overwriteBlocked,omitempty"`
}

// PluginInstallSourceOptions configures host HTTP plugin installation modes, overwrite behavior, and one-step digest approval.
type PluginInstallSourceOptions struct {
	Mode           string
	Overwrite      bool
	ApprovedDigest string
}

// PluginPreview summarizes a validated plugin package's capabilities and declarations without installing it.
type PluginPreview struct {
	Name                 string                      `json:"name"`
	Version              string                      `json:"version,omitempty"`
	Title                string                      `json:"title,omitempty"`
	Titles               map[string]string           `json:"titles,omitempty"`
	Digest               string                      `json:"digest,omitempty"`
	Engines              *PluginEngines              `json:"engines,omitempty"`
	Permissions          []string                    `json:"permissions,omitempty"`
	RiskLevel            string                      `json:"riskLevel,omitempty"`
	Visibility           string                      `json:"visibility,omitempty"`
	Description          string                      `json:"description"`
	Descriptions         map[string]string           `json:"descriptions,omitempty"`
	Icon                 *PluginIcon                 `json:"icon,omitempty"`
	Readme               string                      `json:"readme,omitempty"`
	Readmes              map[string]string           `json:"readmes,omitempty"`
	Changelog            string                      `json:"changelog,omitempty"`
	AvailableVersions    []PluginVersionEntry        `json:"availableVersions,omitempty"`
	Channels             map[string]string           `json:"channels,omitempty"`
	Capabilities         []string                    `json:"capabilities,omitempty"`
	ApprovedCapabilities *PluginApprovedCapabilities `json:"approvedCapabilities,omitempty"`
	ExecWarning          string                      `json:"execWarning,omitempty"`
	Hooks                []PluginPreviewHook         `json:"hooks,omitempty"`
	Skills               []string                    `json:"skills,omitempty"`
	Bots                 []string                    `json:"bots,omitempty"`
	Rules                []string                    `json:"rules,omitempty"`
	Pages                []PluginPreviewPage         `json:"pages,omitempty"`
	Panels               []PluginPreviewPanel        `json:"panels,omitempty"`
	Actions              []PluginPreviewAction       `json:"actions,omitempty"`
	Tools                []PluginPreviewTool         `json:"tools,omitempty"`
	Templates            []string                    `json:"templates,omitempty"`
	Source               *PluginPreviewSource        `json:"source,omitempty"`
	UIDigest             string                      `json:"uiDigest,omitempty"`
	IgnoredFileCount     int                         `json:"ignoredFileCount,omitempty"`
	Domains              []string                    `json:"domains,omitempty"`
	Findings             []scan.Finding              `json:"findings,omitempty"`
	Conflict             *PluginInstallConflict      `json:"conflict,omitempty"`
}

// PluginCollectionItemPreview summarizes one discovered plugin entry inside a multi-plugin collection repository.
type PluginCollectionItemPreview struct {
	Subdir        string            `json:"subdir"`
	Spec          string            `json:"spec"`
	Name          string            `json:"name,omitempty"`
	Version       string            `json:"version,omitempty"`
	Title         string            `json:"title,omitempty"`
	Titles        map[string]string `json:"titles,omitempty"`
	Description   string            `json:"description,omitempty"`
	Descriptions  map[string]string `json:"descriptions,omitempty"`
	Icon          *PluginIcon       `json:"icon,omitempty"`
	Permissions   []string          `json:"permissions,omitempty"`
	RiskLevel     string            `json:"riskLevel,omitempty"`
	Capabilities  []string          `json:"capabilities,omitempty"`
	Engines       *PluginEngines    `json:"engines,omitempty"`
	DuplicateName bool              `json:"duplicateName,omitempty"`
	InvalidError  string            `json:"invalidError,omitempty"`
}

// PluginCollectionPreview summarizes a multi-plugin repository discovered from a remote source.
type PluginCollectionPreview struct {
	Source    PluginPreviewSource           `json:"source"`
	Items     []PluginCollectionItemPreview `json:"items"`
	Truncated bool                          `json:"truncated,omitempty"`
}

// PluginResolveSourceResult holds either a single validated plugin preview or a discovered plugin collection preview.
type PluginResolveSourceResult struct {
	Kind       string                   `json:"kind"`
	Plugin     *PluginPreview           `json:"plugin,omitempty"`
	Collection *PluginCollectionPreview `json:"collection,omitempty"`
}

func PluginPoolPath(name string) string { return "/Plugins/" + name }

type PluginPoolBinding struct {
	Package    string             `json:"package" gorm:"column:package;type:text;not null;primaryKey"`
	PoolNodeID base.LibraryNodeID `json:"poolNodeID" gorm:"column:pool_node_id;type:text;not null"`
}

func (PluginPoolBinding) TableName() string { return "plugin_pool_bindings" }

type PluginTemplateBinding struct {
	Package     string             `json:"package"`
	PoolNodeID  base.LibraryNodeID `json:"poolNodeID"`
	Template    string             `json:"template"`
	TableNodeID base.LibraryNodeID `json:"tableNodeID"`
}

type PluginTemplateRecord struct {
	Package     string             `json:"package" gorm:"column:package;type:text;not null;primaryKey"`
	PoolNodeID  base.LibraryNodeID `json:"poolNodeID" gorm:"column:pool_node_id;type:text;not null;primaryKey"`
	Template    string             `json:"template" gorm:"column:template;type:text;not null;primaryKey"`
	TableNodeID base.LibraryNodeID `json:"tableNodeID" gorm:"column:table_node_id;type:text;not null"`
}

func (PluginTemplateRecord) TableName() string { return "plugin_template_bindings" }

// PluginIcon declares either an allowlisted Lucide icon name or a safe single-path SVG specification.
type PluginIcon struct {
	Name    string
	Path    string
	ViewBox string
	Mode    string
}

type pluginIconObject struct {
	Path    string `json:"path"`
	ViewBox string `json:"viewBox,omitempty"`
	Mode    string `json:"mode,omitempty"`
}

// UnmarshalJSON decodes either a string Lucide icon name or an object {path, viewBox?, mode?}.
func (i *PluginIcon) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return fmt.Errorf("empty icon")
	}
	switch trimmed[0] {
	case '"':
		var name string
		if err := json.Unmarshal(trimmed, &name); err != nil {
			return err
		}
		*i = PluginIcon{Name: name}
		return nil
	case '{':
		var obj pluginIconObject
		if err := json.Unmarshal(trimmed, &obj, json.RejectUnknownMembers(true)); err != nil {
			return err
		}
		*i = PluginIcon{Path: obj.Path, ViewBox: obj.ViewBox, Mode: obj.Mode}
		return nil
	default:
		return fmt.Errorf("icon must be a string or an SVG path object")
	}
}

// MarshalJSON encodes string Lucide names as strings and SVG specs as objects.
func (i PluginIcon) MarshalJSON() ([]byte, error) {
	if i.Name != "" && i.Path == "" {
		return json.Marshal(i.Name)
	}
	return json.Marshal(pluginIconObject{Path: i.Path, ViewBox: i.ViewBox, Mode: i.Mode})
}

// Normalized returns a copy with default viewBox ("0 0 24 24") and mode ("stroke") applied for SVG icons.
func (i *PluginIcon) Normalized() *PluginIcon {
	if i == nil {
		return nil
	}
	if i.Name != "" && i.Path == "" {
		return &PluginIcon{Name: i.Name}
	}
	return &PluginIcon{
		Path:    i.Path,
		ViewBox: cmp.Or(i.ViewBox, "0 0 24 24"),
		Mode:    cmp.Or(i.Mode, "stroke"),
	}
}

// PluginUI declares multi-page views, embedded panels, host actions, and optional private server backend.
type PluginUI struct {
	Pages   []PluginUIPage   `json:"pages,omitempty"`
	Panels  []PluginUIPanel  `json:"panels,omitempty"`
	Actions []PluginUIAction `json:"actions,omitempty"`
	Server  *PluginUIServer  `json:"server,omitempty"`
}

// HasViews reports whether the UI manifest declares at least one page or panel.
func (u *PluginUI) HasViews() bool {
	return u != nil && (len(u.Pages) > 0 || len(u.Panels) > 0)
}

// HasUI reports whether the UI manifest declares any page, panel, or host action.
func (u *PluginUI) HasUI() bool {
	return u != nil && (len(u.Pages) > 0 || len(u.Panels) > 0 || len(u.Actions) > 0)
}

// Entry looks up a declared page or panel by ID and returns its entry path and optional reference schema.
func (u *PluginUI) Entry(entryID string) (entry string, refSchema jsontext.Value, isPage bool, ok bool) {
	if u == nil {
		return "", nil, false, false
	}
	for _, p := range u.Pages {
		if p.ID == entryID {
			return p.Entry, p.Reference, true, true
		}
	}
	for _, p := range u.Panels {
		if p.ID == entryID {
			return p.Entry, nil, false, true
		}
	}
	return "", nil, false, false
}

// PluginUIPage declares a standalone plugin page rendered at /plugins/<pkg>/<id>.
type PluginUIPage struct {
	ID        string            `json:"id"`
	Entry     string            `json:"entry,omitempty"`
	Board     string            `json:"board,omitempty"`
	Assets    []string          `json:"assets,omitempty"`
	Title     string            `json:"title"`
	Titles    map[string]string `json:"titles,omitempty"`
	Icon      *PluginIcon       `json:"icon,omitempty"`
	KeepAlive bool              `json:"keepAlive,omitempty"`
	Replaces  string            `json:"replaces,omitempty"`
	Reference jsontext.Value    `json:"reference,omitzero"`
}

// PluginUIPanel declares an embedded plugin panel hosted in a named host slot (e.g. channel.aside).
type PluginUIPanel struct {
	ID           string            `json:"id"`
	Slot         string            `json:"slot"`
	Entry        string            `json:"entry"`
	Assets       []string          `json:"assets,omitempty"`
	Title        string            `json:"title"`
	Titles       map[string]string `json:"titles,omitempty"`
	Icon         *PluginIcon       `json:"icon,omitempty"`
	ChannelTypes []string          `json:"channelTypes,omitempty"`
	KeepAlive    bool              `json:"keepAlive,omitempty"`
}

// PluginUIAction declares a host action entry that either opens a declared page/panel or runs a ui.server handler.
type PluginUIAction struct {
	ID           string            `json:"id"`
	Placement    string            `json:"placement"`
	Title        string            `json:"title"`
	Titles       map[string]string `json:"titles,omitempty"`
	Icon         *PluginIcon       `json:"icon,omitempty"`
	ChannelTypes []string          `json:"channelTypes,omitempty"`
	Open         string            `json:"open,omitempty"`
	Run          string            `json:"run,omitempty"`
}

type PluginViewReference struct {
	PageID     string             `json:"pageID,omitempty"`
	PoolNodeID base.LibraryNodeID `json:"poolNodeID"`
	Segments   []string           `json:"segments"`
}

// PluginBundle is the complete immutable installation input; file bytes use JSON base64.
type PluginBundle struct {
	Manifest    PluginManifest    `json:"manifest"`
	ManifestRaw []byte            `json:"-"`
	Files       map[string][]byte `json:"files"`
}

const MaxPluginBundleBytes = 32 << 20

// PluginForkedFrom records read-only fork provenance for a local plugin copy.
type PluginForkedFrom struct {
	Name       string `json:"name"`
	SourceSpec string `json:"sourceSpec,omitempty"`
	Revision   string `json:"revision,omitempty"`
}

// PluginApprovedTool records one approved tool signature inside approved_capabilities_json.
type PluginApprovedTool struct {
	Name         string `json:"name"`
	ReadOnly     bool   `json:"readOnly"`
	AgentVisible bool   `json:"agentVisible"`
}

// PluginApprovedServerHandler records one approved ui.server handler signature inside approved_capabilities_json.
type PluginApprovedServerHandler struct {
	Name           string `json:"name"`
	ReadOnly       bool   `json:"readOnly"`
	ViewerCallable bool   `json:"viewerCallable,omitempty"`
}

// PluginApprovedRule records one approved automation rule signature inside approved_capabilities_json.
type PluginApprovedRule struct {
	Key            string `json:"key"`
	Trigger        string `json:"trigger"`
	ActionKind     string `json:"actionKind"`
	PermissionMode string `json:"permissionMode,omitempty"`
}

// PluginApprovedMount records one approved UI panel or action mount inside approved_capabilities_json.
type PluginApprovedMount struct {
	Kind         string   `json:"kind"`
	ID           string   `json:"id"`
	Slot         string   `json:"slot,omitempty"`
	Placement    string   `json:"placement,omitempty"`
	ChannelTypes []string `json:"channelTypes,omitempty"`
}

// PluginApprovedCapabilities is the concrete host-managed capability inventory approved by an administrator.
type PluginApprovedCapabilities struct {
	Permissions      []string                      `json:"permissions,omitempty"`
	ExecBundleDigest string                        `json:"execBundleDigest,omitempty"`
	Visibility       string                        `json:"visibility,omitempty"`
	Tools            []PluginApprovedTool          `json:"tools,omitempty"`
	ServerHandlers   []PluginApprovedServerHandler `json:"serverHandlers,omitempty"`
	Hooks            []string                      `json:"hooks,omitempty"`
	Skills           []string                      `json:"skills,omitempty"`
	Bots             []string                      `json:"bots,omitempty"`
	Rules            []PluginApprovedRule          `json:"rules,omitempty"`
	Replaces         []string                      `json:"replaces,omitempty"`
	Mounts           []PluginApprovedMount         `json:"mounts,omitempty"`
	Domains          []string                      `json:"domains,omitempty"`
}

// PluginAcceptedPanelMount records one confirmed UI panel slot mount in accepted_mounts_json.
type PluginAcceptedPanelMount struct {
	PanelID      string   `json:"panelID"`
	Slot         string   `json:"slot"`
	ChannelTypes []string `json:"channelTypes,omitempty"`
}

// PluginAcceptedActionMount records one confirmed UI action placement mount in accepted_mounts_json.
type PluginAcceptedActionMount struct {
	ActionID     string   `json:"actionID"`
	Placement    string   `json:"placement"`
	ChannelTypes []string `json:"channelTypes,omitempty"`
}

// PluginAcceptedMounts persists host-confirmed panel and action mounts.
type PluginAcceptedMounts struct {
	Panels  []PluginAcceptedPanelMount  `json:"panels,omitempty"`
	Actions []PluginAcceptedActionMount `json:"actions,omitempty"`
}

// PluginPackage persists metadata; package files belong to the installation directory.
type PluginPackage struct {
	Builtin                  bool               `json:"-" gorm:"-"`
	Name                     string             `json:"name" gorm:"column:name;type:text;primaryKey"`
	Epoch                    string             `json:"epoch" gorm:"column:epoch;type:text;not null"`
	Enabled                  bool               `json:"enabled" gorm:"column:enabled;type:boolean;not null"`
	Origin                   string             `json:"origin" gorm:"column:origin;type:text;not null;default:''"`
	ApprovedBy               string             `json:"approvedBy,omitempty" gorm:"column:approved_by;type:text;not null;default:''"`
	AutoUpdatePolicy         string             `json:"autoUpdatePolicy,omitempty" gorm:"column:auto_update_policy;type:text;not null;default:''"`
	VisibilityOverride       string             `json:"visibilityOverride,omitempty" gorm:"column:visibility_override;type:text;not null;default:''"`
	Manifest                 sqltype.JSON       `json:"manifest" gorm:"column:manifest;type:json;not null"`
	UserConfig               sqltype.JSON       `json:"-" gorm:"column:user_config;type:json"`
	ForkedFromJSON           sqltype.JSON       `json:"-" gorm:"column:forked_from_json;type:json"`
	ApprovedCapabilitiesJSON sqltype.JSON       `json:"-" gorm:"column:approved_capabilities_json;type:json"`
	AcceptedMountsJSON       sqltype.JSON       `json:"-" gorm:"column:accepted_mounts_json;type:json"`
	PinnedPagesJSON          sqltype.JSON       `json:"-" gorm:"column:pinned_pages_json;type:json"`
	SecretKeysJSON           sqltype.JSON       `json:"-" gorm:"column:secret_keys_json;type:json"`
	Digest                   string             `json:"digest" gorm:"column:digest;type:text;not null"`
	PoolNodeID               base.LibraryNodeID `json:"poolNodeID,omitempty" gorm:"column:pool_node_id;type:text;not null"`
	DevDirectory             string             `json:"devDirectory" gorm:"column:dev_directory;type:text;not null"`
	Source                   PluginSource       `json:"source,omitzero" gorm:"embedded;embeddedPrefix:source_"`
	CreatedAt                time.Time          `json:"createdAt" gorm:"column:created_at;type:time;not null"`
	UpdatedAt                time.Time          `json:"updatedAt" gorm:"column:updated_at;type:time;not null"`
}

// EffectiveOrigin resolves the authoritative host-managed origin.
func (p PluginPackage) EffectiveOrigin() string {
	if p.Builtin || p.Origin == PluginOriginBuiltin {
		return PluginOriginBuiltin
	}
	if p.Origin != "" {
		return p.Origin
	}
	if p.DevDirectory != "" {
		return PluginOriginDev
	}
	return PluginOriginInstalled
}

// IsLiveDirectory reports whether this package runs from a live mutable directory (local or dev).
func (p PluginPackage) IsLiveDirectory() bool {
	origin := p.EffectiveOrigin()
	return origin == PluginOriginLocal || origin == PluginOriginDev
}

// EffectiveAutoUpdatePolicy returns the normalized auto-update policy for this package ("" | "manual" | "auto").
func (p PluginPackage) EffectiveAutoUpdatePolicy() string {
	switch p.AutoUpdatePolicy {
	case "manual", "auto":
		return p.AutoUpdatePolicy
	default:
		return ""
	}
}

// EffectiveVisibilityOverride returns the normalized host visibility tightening override ("" | "admin").
func (p PluginPackage) EffectiveVisibilityOverride() string {
	if p.VisibilityOverride == PluginVisibilityAdmin {
		return PluginVisibilityAdmin
	}
	return ""
}

// EffectiveVisibility returns the runtime visibility tier accounting for host visibility_override and capability approval.
func (p PluginPackage) EffectiveVisibility(m PluginManifest) string {
	if p.VisibilityOverride == PluginVisibilityAdmin {
		return PluginVisibilityAdmin
	}
	if m.DefaultVisibility() == PluginVisibilityAll {
		return m.EffectiveVisibility()
	}
	if m.Visibility == PluginVisibilityAll {
		if p.Builtin {
			return PluginVisibilityAll
		}
		if p.ApprovedBy != "" && len(p.ApprovedCapabilitiesJSON.Bytes()) > 0 {
			if approved, err := p.ApprovedCapabilitiesJSON.Decode[PluginApprovedCapabilities](); err == nil && approved.Visibility == PluginVisibilityAll {
				return PluginVisibilityAll
			}
		}
	}
	return PluginVisibilityAdmin
}

// TableName fixes the installation table, which owns no business nodes or rows.
func (PluginPackage) TableName() string { return "plugin_packages" }

type PluginSource struct {
	Spec        string    `json:"spec" gorm:"column:spec;type:text;not null;default:''"`
	Revision    string    `json:"revision" gorm:"column:revision;type:text;not null;default:''"`
	Integrity   string    `json:"integrity,omitempty" gorm:"column:integrity;type:text;not null;default:''"`
	InstalledAt time.Time `json:"installedAt" gorm:"column:installed_at;type:time"`
}

type PluginUpdate struct {
	State            string `json:"state"`
	Current          string `json:"current"`
	Revision         string `json:"revision,omitempty"`
	CandidateDigest  string `json:"candidateDigest,omitempty"`
	ApprovalRequired bool   `json:"approvalRequired,omitempty"`
	DirectArchive    bool   `json:"directArchive,omitempty"`
	Message          string `json:"message,omitempty"`
}

// PluginApproveOptions configures host-UI capability approval and optional escalated source update publication.
type PluginApproveOptions struct {
	ExpectedDigest    string
	Enable            *bool
	ApplySourceUpdate bool
}

// PluginPreferencesInput configures per-plugin host preferences.
type PluginPreferencesInput struct {
	AutoUpdatePolicy   *string `json:"autoUpdatePolicy,omitempty"`
	VisibilityOverride *string `json:"visibilityOverride,omitempty"`
}

// PluginSnapshot identifies accepted work; executable declarations are reloaded at start.
type PluginSnapshot struct {
	Bindings         map[string]LibraryBinding `json:"bindings,omitempty"`
	CallerSelectors  map[string]jsontext.Value `json:"callerSelectors,omitempty"`
	Pool             LibraryBinding            `json:"pool"`
	View             *PluginViewReference      `json:"-"`
	Surface          string                    `json:"surface"`
	AcceptedAt       time.Time                 `json:"acceptedAt"`
	RequestID        string                    `json:"requestID"`
	Package          string                    `json:"package"`
	PackageVersion   string                    `json:"packageVersion,omitempty"`
	Epoch            string                    `json:"epoch"`
	BundleDigest     string                    `json:"bundleDigest,omitempty"`
	UserConfigDigest string                    `json:"userConfigDigest,omitempty"`
	Name             string                    `json:"name"`
	ServerHandler    string                    `json:"serverHandler,omitempty"`
	RuleKey          string                    `json:"ruleKey,omitempty"`
	Tool             PluginTool                `json:"tool"`
	// Code is loaded for execution only and never serialized into accepted work.
	Code      string                           `json:"-"`
	Config    jsontext.Value                   `json:"config"`
	Arguments jsontext.Value                   `json:"arguments"`
	Templates map[string]PluginTemplateBinding `json:"templates,omitempty"`
	Digest    string                           `json:"digest"`
}

// ActionBindings returns the accepted library bindings carried by this snapshot.
func (s PluginSnapshot) ActionBindings() PluginActionBindings {
	return PluginActionBindings{
		Bindings:        s.Bindings,
		CallerSelectors: s.CallerSelectors,
		Pool:            s.Pool,
	}
}

type BoundAutomationAction struct {
	Tool            string                    `json:"tool,omitempty"`
	Input           jsontext.Value            `json:"input,omitempty"`
	Kind            string                    `json:"kind"`
	Arguments       AutomationArguments       `json:"arguments,omitzero"`
	Code            string                    `json:"code,omitempty"`
	ScriptPath      string                    `json:"scriptPath,omitempty"`
	Coalesce        string                    `json:"coalesce,omitempty"`
	Prompt          string                    `json:"prompt,omitempty"`
	Model           string                    `json:"model,omitempty"`
	Reasoning       string                    `json:"reasoning,omitempty"`
	MaxSteps        int64                     `json:"maxSteps,omitempty"`
	Bindings        map[string]LibraryBinding `json:"bindings,omitempty"`
	CallerSelectors map[string]jsontext.Value `json:"callerSelectors,omitempty"`
	Pool            LibraryBinding            `json:"pool,omitzero"`
}

// Action returns the user-configured automation action fields without bound library metadata.
func (a BoundAutomationAction) Action() AutomationAction {
	return AutomationAction{
		Tool:       a.Tool,
		Input:      a.Input,
		Kind:       a.Kind,
		Arguments:  a.Arguments,
		Code:       a.Code,
		ScriptPath: a.ScriptPath,
		Coalesce:   a.Coalesce,
		Prompt:     a.Prompt,
		Model:      a.Model,
		Reasoning:  a.Reasoning,
		MaxSteps:   a.MaxSteps,
	}
}

// ActionBindings returns the accepted library bindings persisted alongside this action.
func (a BoundAutomationAction) ActionBindings() PluginActionBindings {
	return PluginActionBindings{
		Bindings:        a.Bindings,
		CallerSelectors: a.CallerSelectors,
		Pool:            a.Pool,
	}
}

type PluginActionBindings struct {
	Bindings        map[string]LibraryBinding `json:"bindings,omitempty"`
	CallerSelectors map[string]jsontext.Value `json:"callerSelectors,omitempty"`
	Pool            LibraryBinding            `json:"pool"`
}

// PluginDocument is an authorized package-store projection for content search and docs preview.
type PluginDocument struct {
	Package     string `json:"package"`
	Path        string `json:"path"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Content     string `json:"content"`
}

// PluginSummary exposes public package metadata and executable or management declarations.
type PluginSummary struct {
	Name               string
	Title              string
	Titles             map[string]string
	Icon               *PluginIcon
	Author             string
	Homepage           string
	Repository         string
	License            string
	Keywords           []string
	Engines            *PluginEngines
	Epoch              string
	Digest             string
	Description        string
	Descriptions       map[string]string
	Version            string
	Permissions        []string
	RiskLevel          string
	Visibility         string
	VisibilityOverride string
	AutoUpdatePolicy   string
	Origin             string
	DevDirectory       string
	Enabled            bool
	ApprovalRequired   bool
	ApprovedBy         string
	NeedsConfig        bool
	Builtin            bool
	Configurable       bool
	Capabilities       []string
	Documents          []string
	Tools              []PluginToolSummary
	Hooks              []PluginHookSummary
	UI                 *PluginUISummary
	Tables             []string
	TemplateBindings   []PluginTemplateBinding
	Source             *PluginSource
	Update             *PluginUpdate
	ForkedFrom         *PluginForkedFrom
	PinnedPages        []string
	AcceptedMounts     PluginAcceptedMounts
	CanUndo            bool
	ViewError          string
	LoadError          string
	DirMissing         bool
	HasGit             bool
	InUse              *PluginInUse
}

// PluginAutomationRuleSummary describes one plugin-owned automation rule in the plugin detail response.
type PluginAutomationRuleSummary struct {
	ID                            base.TaskID
	Key                           string
	Name                          string
	BotID                         base.BotID
	Trigger                       string
	Cron                          string
	EverySeconds                  int64
	Events                        []string
	ActionKind                    string
	ActionScript                  string
	ActionTool                    string
	PermissionMode                string
	Enabled                       bool
	Suspended                     bool
	InCurrentManifest             bool
	ScheduleError                 string
	EventSourceUnavailableReason  string
	EventSourceUnavailablePartial bool
}

// PluginAutomationGroup groups a plugin-owned Bot with its bound plugin automation rules.
type PluginAutomationGroup struct {
	Bot                      Bot
	Rules                    []PluginAutomationRuleSummary
	EnabledRuleCount         int
	TotalRuleCount           int
	HasScriptRules           bool
	InCurrentManifest        bool
	ReferencingUserRuleCount int
	ReferencingChatCount     int
}

// PluginSkillSummary describes one plugin-owned Skill in the plugin detail response.
type PluginSkillSummary struct {
	ID                   base.SkillID
	Name                 string
	Description          string
	File                 string
	Disabled             bool
	PluginReferenceCount int
}

// PluginDetail is the rich detail view returned by GET /api/v1/plugins/:name.
type PluginDetail struct {
	Summary          PluginSummary
	ScanFindings     []scan.Finding
	AutomationGroups []PluginAutomationGroup
	StandaloneRules  []PluginAutomationRuleSummary
	Skills           []PluginSkillSummary
}

// PluginFileEntry describes one non-ignored file inside a plugin directory.
type PluginFileEntry struct {
	Path        string `json:"path"`
	Size        int64  `json:"size"`
	Previewable bool   `json:"previewable"`
}

// PluginFileList is returned by GET /api/v1/plugins/:name/files when no path query is given.
type PluginFileList struct {
	Name  string            `json:"name"`
	Files []PluginFileEntry `json:"files"`
}

// PluginFileContent is returned by GET /api/v1/plugins/:name/files?path=<rel>.
type PluginFileContent struct {
	Name        string `json:"name"`
	Path        string `json:"path"`
	Size        int64  `json:"size"`
	Previewable bool   `json:"previewable"`
	Reason      string `json:"reason,omitempty"`
	Content     string `json:"content,omitempty"`
}

// PluginBotDetachResult is returned by POST /api/v1/bots/:botID/detach.
type PluginBotDetachResult struct {
	Bot                      Bot
	Automations              []Automation
	ReferencingUserRuleCount int
	ReferencingChatCount     int
	HasAgentRules            bool
	PluginDependencies       []string
}

// PluginAutomationDetachResult is returned by POST /api/v1/automations/:automationID/detach.
type PluginAutomationDetachResult struct {
	Automation         Automation
	PermissionMode     string
	PluginDependencies []string
}

// PluginSkillDetachResult is returned by POST /api/v1/skills/:id/detach.
type PluginSkillDetachResult struct {
	Skill              Skill
	DisabledOriginalID base.SkillID
}

// PluginApprovalResult summarizes the approved capability snapshot after host confirmation.
type PluginApprovalResult struct {
	Name             string                     `json:"name"`
	Origin           string                     `json:"origin"`
	Digest           string                     `json:"digest"`
	Enabled          bool                       `json:"enabled"`
	ApprovalRequired bool                       `json:"approvalRequired,omitempty"`
	ApprovedBy       string                     `json:"approvedBy,omitempty"`
	ExecWarning      string                     `json:"execWarning,omitempty"`
	Capabilities     PluginApprovedCapabilities `json:"capabilities"`
	Findings         []scan.Finding             `json:"findings,omitempty"`
}

// PluginConfig describes the effective masked configuration view for a configurable package.
type PluginConfig struct {
	Name            string         `json:"name"`
	Config          jsontext.Value `json:"config"`
	Defaults        jsontext.Value `json:"defaults"`
	Schema          jsontext.Value `json:"schema"`
	Overridden      bool           `json:"overridden"`
	ConfigVersion   string         `json:"configVersion,omitempty"`
	NeedsConfig     bool           `json:"needsConfig,omitempty"`
	MissingConfig   []string       `json:"missingConfig,omitempty"`
	ExternalDomains []string       `json:"externalDomains,omitempty"`
}

// PluginConfigPatch describes an incremental key-level configuration update from the host UI.
type PluginConfigPatch struct {
	Config               jsontext.Value `json:"config,omitempty"`
	Unset                []string       `json:"unset,omitempty"`
	IfMatchConfigVersion string         `json:"ifMatchConfigVersion,omitempty"`
}

// PluginUninstallOptions controls optional library data cleanup during uninstall.
type PluginUninstallOptions struct {
	DeleteData bool
}

// PluginViewConfig describes the role-filtered, secret-free configuration returned to a plugin view.
type PluginViewConfig struct {
	Name        string            `json:"name"`
	Config      jsontext.Value    `json:"config"`
	Templates   map[string]string `json:"templates,omitempty"`
	NeedsConfig bool              `json:"needsConfig"`
}

// PluginViewPackage holds the live package metadata, own template tables, and runtime permissions for X-Morning-View.
type PluginViewPackage struct {
	Row              PluginPackage
	Manifest         PluginManifest
	Permissions      PluginPermissionSet
	TemplateTableIDs map[base.LibraryNodeID]bool
}

// PluginViewCatalogItem exposes minimal UI metadata for a visible enabled plugin package.
type PluginViewCatalogItem struct {
	Name           string
	Title          string
	Titles         map[string]string
	Icon           *PluginIcon
	Description    string
	Descriptions   map[string]string
	Version        string
	Permissions    []string
	RiskLevel      string
	Visibility     string
	Origin         string
	UI             *PluginUISummary
	PinnedPages    []string
	AcceptedMounts PluginAcceptedMounts
	ViewError      string
}

// PluginViewCatalogResult wraps the visible plugin views and host sidebar ordering.
type PluginViewCatalogResult struct {
	Items        []PluginViewCatalogItem
	SidebarOrder []string
}

// PluginUISummary exposes public UI manifest metadata and whole-package snapshot digest for an installed package.
type PluginUISummary struct {
	// Digest is the lowercase hex SHA-256 of the whole-package UI snapshot; empty when the package is not loadable.
	Digest  string
	Pages   []PluginUIPageSummary
	Panels  []PluginUIPanelSummary
	Actions []PluginUIActionSummary
}

type PluginUIPageSummary struct {
	ID        string
	Title     string
	Titles    map[string]string
	Icon      *PluginIcon
	KeepAlive bool
	Replaces  string
	Board     string
}

type PluginUIPanelSummary struct {
	ID           string
	Slot         string
	Title        string
	Titles       map[string]string
	Icon         *PluginIcon
	ChannelTypes []string
	KeepAlive    bool
}

type PluginUIActionSummary struct {
	ID           string
	Placement    string
	Title        string
	Titles       map[string]string
	Icon         *PluginIcon
	ChannelTypes []string
	Open         string
	Run          string
}

// PluginChanged is the plugin.changed payload, identifying the affected package and its current state.
type PluginChanged struct {
	Name            string `json:"name"`
	Enabled         bool   `json:"enabled"`
	Digest          string `json:"digest,omitempty"`
	UIDigest        string `json:"uiDigest,omitempty"`
	SourceSessionID string `json:"sourceSessionID,omitempty"`
	CSSOnly         bool   `json:"cssOnly,omitempty"`
	Error           string `json:"error,omitempty"`
}

// PluginTableSchemaDrift reports column differences between a manifest template and an existing bound table.
type PluginTableSchemaDrift struct {
	Template      string   `json:"template"`
	TableNodeID   string   `json:"tableNodeID"`
	AddedFields   []string `json:"addedFields,omitempty"`
	RemovedFields []string `json:"removedFields,omitempty"`
	ChangedFields []string `json:"changedFields,omitempty"`
	Hint          string   `json:"hint"`
}

// PluginForkResult summarizes a newly forked local plugin package.
type PluginForkResult struct {
	Name             string           `json:"name"`
	Title            string           `json:"title,omitempty"`
	PageID           string           `json:"pageID,omitempty"`
	PageURL          string           `json:"pageURL,omitempty"`
	Origin           string           `json:"origin"`
	Digest           string           `json:"digest"`
	UIDigest         string           `json:"uiDigest,omitempty"`
	Enabled          bool             `json:"enabled"`
	ApprovalRequired bool             `json:"approvalRequired,omitempty"`
	ForkedFrom       PluginForkedFrom `json:"forkedFrom"`
	Warnings         []string         `json:"warnings,omitempty"`
	Findings         []scan.Finding   `json:"findings,omitempty"`
}

// PluginUndoResult summarizes reverting a local git-backed plugin package by one commit.
type PluginUndoResult struct {
	Name     string `json:"name"`
	Digest   string `json:"digest"`
	UIDigest string `json:"uiDigest,omitempty"`
	CanUndo  bool   `json:"canUndo"`
}

// PluginPinResult returns the persisted sidebar-pinned page IDs for a package.
type PluginPinResult struct {
	Name        string   `json:"name"`
	PinnedPages []string `json:"pinnedPages"`
}

// PluginMountsResult returns the persisted host-confirmed panel and action mounts for a package.
type PluginMountsResult struct {
	Name           string               `json:"name"`
	AcceptedMounts PluginAcceptedMounts `json:"acceptedMounts"`
}

// PluginInUse summarizes active host resources attached to a plugin package before disabling or uninstalling.
type PluginInUse struct {
	ActiveAutomations int `json:"activeAutomations"`
	ActiveBots        int `json:"activeBots,omitempty"`
	ReferencingRules  int `json:"referencingRules,omitempty"`
	ReferencingChats  int `json:"referencingChats,omitempty"`
	PinnedPages       int `json:"pinnedPages"`
	AcceptedMounts    int `json:"acceptedMounts"`
	OwnTables         int `json:"ownTables"`
}

// PluginBoardResult returns the declarative board definition and resolved widget table references for one plugin page.
type PluginBoardResult struct {
	Name            string         `json:"name"`
	PageID          string         `json:"pageID"`
	BoardPath       string         `json:"boardPath"`
	Origin          string         `json:"origin"`
	Editable        bool           `json:"editable"`
	Digest          string         `json:"digest"`
	UIDigest        string         `json:"uiDigest,omitempty"`
	Board           jsontext.Value `json:"board"`
	ResolvedBoard   jsontext.Value `json:"resolvedBoard"`
	BindingRequired bool           `json:"bindingRequired,omitempty"`
	MissingBindings []string       `json:"missingBindings,omitempty"`
}

// PluginBoardWriteInput updates a local or dev plugin page's declarative board.json guarded by ifMatchDigest.
type PluginBoardWriteInput struct {
	IfMatchDigest string         `json:"ifMatchDigest"`
	Board         jsontext.Value `json:"board"`
}

// PluginBoardWriteResult reports the updated board and package digests after writing board.json.
type PluginBoardWriteResult struct {
	Name     string         `json:"name"`
	PageID   string         `json:"pageID"`
	Digest   string         `json:"digest"`
	UIDigest string         `json:"uiDigest,omitempty"`
	Board    jsontext.Value `json:"board"`
}

// PluginBoardConvertResult summarizes compiling a local declarative board page into an editable HTML view.
type PluginBoardConvertResult struct {
	Name      string `json:"name"`
	PageID    string `json:"pageID"`
	Entry     string `json:"entry"`
	RiskLevel string `json:"riskLevel"`
	Digest    string `json:"digest"`
	UIDigest  string `json:"uiDigest,omitempty"`
}

// PluginMigrateDashboardResult summarizes migrating a legacy library dashboard node into a local board plugin.
type PluginMigrateDashboardResult struct {
	Name         string `json:"name"`
	PageID       string `json:"pageID"`
	PageURL      string `json:"pageURL"`
	SourceNodeID string `json:"sourceNodeID"`
	Digest       string `json:"digest"`
	UIDigest     string `json:"uiDigest,omitempty"`
	NeedsConfig  bool   `json:"needsConfig,omitempty"`
}

// PluginExportResult returns a sanitized, portable plugin bundle ready to share and install on another instance.
type PluginExportResult struct {
	Name                 string       `json:"name"`
	Version              string       `json:"version,omitempty"`
	Filename             string       `json:"filename"`
	Format               string       `json:"format"`
	Bundle               PluginBundle `json:"bundle"`
	ZipBase64            string       `json:"zipBase64,omitempty"`
	ArchiveBase64        string       `json:"archiveBase64,omitempty"`
	RegeneratedTemplates []string     `json:"regeneratedTemplates,omitempty"`
	Warnings             []string     `json:"warnings,omitempty"`
}

// PluginCatalogEntry describes one validated community plugin entry discovered from the catalog feed.
type PluginCatalogEntry struct {
	Name         string            `json:"name"`
	Repo         string            `json:"repo,omitempty"`
	Spec         string            `json:"spec"`
	Title        string            `json:"title,omitempty"`
	Titles       map[string]string `json:"titles,omitempty"`
	Description  string            `json:"description,omitempty"`
	Descriptions map[string]string `json:"descriptions,omitempty"`
	Icon         *PluginIcon       `json:"icon,omitempty"`
	Author       string            `json:"author,omitempty"`
	Official     bool              `json:"official,omitempty"`
	Version      string            `json:"version,omitempty"`
	Category     string            `json:"category,omitempty"`
	Keywords     []string          `json:"keywords,omitempty"`
	UpdatedAt    string            `json:"updatedAt,omitempty"`
	Engines      *PluginEngines    `json:"engines,omitempty"`
	Stars        int               `json:"stars,omitempty"`
	Changelog    string            `json:"changelog,omitempty"`
}

// PluginCatalog holds validated community plugins aggregated from the configured morning-plugin catalog feed.
type PluginCatalog struct {
	Version   int                  `json:"version"`
	Generated string               `json:"generated,omitempty"`
	Disabled  bool                 `json:"disabled,omitempty"`
	Plugins   []PluginCatalogEntry `json:"plugins"`
}

// PluginInspectSlots enumerates host UI mount slots and route replacement targets.
type PluginInspectSlots struct {
	PanelSlots       []string `json:"panelSlots"`
	ActionPlacements []string `json:"actionPlacements"`
	ReplacesTargets  []string `json:"replacesTargets"`
}

// PluginInspectTableField summarizes one column of a readable library table.
type PluginInspectTableField struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	Primary bool   `json:"primary,omitempty"`
}

// PluginInspectTable summarizes one library table readable by the caller.
type PluginInspectTable struct {
	ID     string                    `json:"id"`
	Path   string                    `json:"path"`
	Name   string                    `json:"name"`
	Fields []PluginInspectTableField `json:"fields"`
}

// PluginInspectPage summarizes one UI page declared by a visible plugin.
type PluginInspectPage struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Board bool   `json:"board,omitempty"`
}

// PluginInspectPlugin summarizes one caller-visible plugin package.
type PluginInspectPlugin struct {
	Name        string              `json:"name"`
	Title       string              `json:"title,omitempty"`
	Description string              `json:"description,omitempty"`
	Version     string              `json:"version,omitempty"`
	Origin      string              `json:"origin"`
	Permissions []string            `json:"permissions,omitempty"`
	RiskLevel   string              `json:"riskLevel"`
	Visibility  string              `json:"visibility"`
	Enabled     bool                `json:"enabled"`
	NeedsConfig bool                `json:"needsConfig,omitempty"`
	ViewError   string              `json:"viewError,omitempty"`
	Pages       []PluginInspectPage `json:"pages,omitempty"`
}

// PluginInspectResult returns the host runtime capabilities and resources visible to the caller.
type PluginInspectResult struct {
	BridgeAPIVersion     string                `json:"bridgeAPIVersion"`
	BridgePrimitives     []string              `json:"bridgePrimitives"`
	BackendPrimitives    []string              `json:"backendPrimitives,omitempty"`
	AvailablePermissions []string              `json:"availablePermissions,omitempty"`
	Slots                PluginInspectSlots    `json:"slots"`
	ThemeCSSVariables    []string              `json:"themeCSSVariables"`
	ReadableTables       []PluginInspectTable  `json:"readableTables"`
	VisiblePlugins       []PluginInspectPlugin `json:"visiblePlugins"`
}

// PluginMentionContext holds lightweight runtime metadata injected when a user @mentions a plugin in Chat.
type PluginMentionContext struct {
	Name         string   `json:"name"`
	Origin       string   `json:"origin"`
	Version      string   `json:"version,omitempty"`
	Permissions  []string `json:"permissions,omitempty"`
	RiskLevel    string   `json:"riskLevel"`
	Enabled      bool     `json:"enabled"`
	Digest       string   `json:"digest,omitempty"`
	Description  string   `json:"description,omitempty"`
	Pages        []string `json:"pages,omitempty"`
	ViewError    string   `json:"viewError,omitempty"`
	RecentErrors []string `json:"recentErrors,omitempty"`
}

// PluginToolSummary exposes an authorized tool without executable code.
type PluginToolSummary struct {
	Name         string
	Description  string
	Script       string
	InputSchema  jsontext.Value
	Parameters   map[string]string
	ReadOnly     bool
	AgentVisible bool
	RedactInput  bool
}

// PluginLogEntry records one bounded runtime, hook, or view console diagnostic for a plugin package.
type PluginLogEntry struct {
	Seq       int64     `json:"seq"`
	Timestamp time.Time `json:"timestamp"`
	Source    string    `json:"source"`
	Level     string    `json:"level"`
	Frame     string    `json:"frame,omitempty"`
	Location  string    `json:"location,omitempty"`
	Message   string    `json:"message"`
}

// PluginHTTPRecord captures sanitized metadata for one plugin morning.http.fetch request (never body or headers).
type PluginHTTPRecord struct {
	Seq            int64     `json:"seq"`
	Timestamp      time.Time `json:"timestamp"`
	Method         string    `json:"method"`
	URL            string    `json:"url"`
	Status         int       `json:"status"`
	OK             bool      `json:"ok"`
	DurationMs     int64     `json:"durationMs"`
	ResponseBytes  int64     `json:"responseBytes"`
	ResponseSHA256 string    `json:"responseSha256,omitempty"`
	ErrorCode      string    `json:"errorCode,omitempty"`
	ErrorMessage   string    `json:"errorMessage,omitempty"`
}

// PluginRuntimeEvent summarizes one recent plugin.<pkg>.* event emitted by a plugin package.
type PluginRuntimeEvent struct {
	Sequence int64          `json:"sequence"`
	Type     string         `json:"type"`
	Data     jsontext.Value `json:"data"`
	Depth    int            `json:"depth"`
	Time     time.Time      `json:"time"`
}

// PluginRuntimeKVEntry summarizes one shared KV entry for a plugin package.
type PluginRuntimeKVEntry struct {
	Key          string    `json:"key"`
	Revision     int64     `json:"revision"`
	ValuePreview string    `json:"valuePreview"`
	ValueBytes   int       `json:"valueBytes"`
	UpdatedAt    time.Time `json:"updatedAt"`
}

// PluginRuntimeOverview aggregates read-only runtime telemetry (events, HTTP calls, shared KV) for one plugin package.
type PluginRuntimeOverview struct {
	Name   string                 `json:"name"`
	Events []PluginRuntimeEvent   `json:"events"`
	HTTP   []PluginHTTPRecord     `json:"http"`
	KV     []PluginRuntimeKVEntry `json:"kv"`
}

// PluginVersionEntry describes one available version from a tracked HTTP(S) manifest, GitHub, or npm source.
type PluginVersionEntry struct {
	Version     string         `json:"version"`
	PublishedAt string         `json:"publishedAt,omitempty"`
	Engines     *PluginEngines `json:"engines,omitempty"`
	Changelog   string         `json:"changelog,omitempty"`
	Channels    []string       `json:"channels,omitempty"`
	Current     bool           `json:"current,omitempty"`
}

// PluginVersionsResult lists available versions and channels for a source-tracked plugin package.
type PluginVersionsResult struct {
	Name             string               `json:"name"`
	SourceKind       string               `json:"sourceKind"`
	SourceSpec       string               `json:"sourceSpec"`
	SupportsVersions bool                 `json:"supportsVersions"`
	DirectArchive    bool                 `json:"directArchive,omitempty"`
	CurrentVersion   string               `json:"currentVersion,omitempty"`
	CurrentRev       string               `json:"currentRevision,omitempty"`
	Tracking         string               `json:"tracking,omitempty"`
	Pinned           bool                 `json:"pinned"`
	Channels         map[string]string    `json:"channels,omitempty"`
	Versions         []PluginVersionEntry `json:"versions"`
	ProbeError       string               `json:"probeError,omitempty"`
}

// PluginSwitchVersionOptions configures previewing or switching a source-tracked plugin to a target version or channel.
type PluginSwitchVersionOptions struct {
	Target         string `json:"target"`
	DryRun         bool   `json:"dryRun,omitempty"`
	ApprovedDigest string `json:"approvedDigest,omitempty"`
}

// PluginSwitchVersionResult returns the dry-run preview or applied result of switching plugin versions.
type PluginSwitchVersionResult struct {
	Name               string         `json:"name"`
	DryRun             bool           `json:"dryRun"`
	Switched           bool           `json:"switched"`
	FromVersion        string         `json:"fromVersion,omitempty"`
	ToVersion          string         `json:"toVersion"`
	Target             string         `json:"target"`
	SourceSpec         string         `json:"sourceSpec"`
	Revision           string         `json:"revision"`
	Digest             string         `json:"digest"`
	ApprovalRequired   bool           `json:"approvalRequired"`
	AddedPermissions   []string       `json:"addedPermissions,omitempty"`
	RemovedPermissions []string       `json:"removedPermissions,omitempty"`
	RemovedAutomations []string       `json:"removedAutomations,omitempty"`
	RemovedBots        []string       `json:"removedBots,omitempty"`
	UnknownConfigKeys  []string       `json:"unknownConfigKeys,omitempty"`
	Preview            *PluginPreview `json:"preview,omitempty"`
}

// PluginInvocation is the accepted Automation action, independent of later configuration edits.
type PluginInvocation struct {
	Snapshot PluginSnapshot  `json:"snapshot"`
	Input    InvocationInput `json:"input"`
	Subject  string          `json:"subject"`
}

// MaxLocalizedReadmes caps the number of auto-recognized root README.<locale>.md files per bundle.
const MaxLocalizedReadmes = 8

var localizedReadmePattern = regexp.MustCompile(`(?i)^README\.([a-z]{2}(?:-[a-z]{2,4})?)\.md$`)

var iso6391Languages = map[string]bool{
	"aa": true, "ab": true, "ae": true, "af": true, "ak": true, "am": true, "an": true, "ar": true,
	"as": true, "av": true, "ay": true, "az": true, "ba": true, "be": true, "bg": true, "bh": true,
	"bi": true, "bm": true, "bn": true, "bo": true, "br": true, "bs": true, "ca": true, "ce": true,
	"ch": true, "co": true, "cr": true, "cs": true, "cu": true, "cv": true, "cy": true, "da": true,
	"de": true, "dv": true, "dz": true, "ee": true, "el": true, "en": true, "eo": true, "es": true,
	"et": true, "eu": true, "fa": true, "ff": true, "fi": true, "fj": true, "fo": true, "fr": true,
	"fy": true, "ga": true, "gd": true, "gl": true, "gn": true, "gu": true, "gv": true, "ha": true,
	"he": true, "hi": true, "ho": true, "hr": true, "ht": true, "hu": true, "hy": true, "hz": true,
	"ia": true, "id": true, "ie": true, "ig": true, "ii": true, "ik": true, "io": true, "is": true,
	"it": true, "iu": true, "ja": true, "jv": true, "ka": true, "kg": true, "ki": true, "kj": true,
	"kk": true, "kl": true, "km": true, "kn": true, "ko": true, "kr": true, "ks": true, "ku": true,
	"kv": true, "kw": true, "ky": true, "la": true, "lb": true, "lg": true, "li": true, "ln": true,
	"lo": true, "lt": true, "lu": true, "lv": true, "mg": true, "mh": true, "mi": true, "mk": true,
	"ml": true, "mn": true, "mr": true, "ms": true, "mt": true, "my": true, "na": true, "nb": true,
	"nd": true, "ne": true, "ng": true, "nl": true, "nn": true, "no": true, "nr": true, "nv": true,
	"ny": true, "oc": true, "oj": true, "om": true, "or": true, "os": true, "pa": true, "pi": true,
	"pl": true, "ps": true, "pt": true, "qu": true, "rm": true, "rn": true, "ro": true, "ru": true,
	"rw": true, "sa": true, "sc": true, "sd": true, "se": true, "sg": true, "si": true, "sk": true,
	"sl": true, "sm": true, "sn": true, "so": true, "sq": true, "sr": true, "ss": true, "st": true,
	"su": true, "sv": true, "sw": true, "ta": true, "te": true, "tg": true, "th": true, "ti": true,
	"tk": true, "tl": true, "tn": true, "to": true, "tr": true, "ts": true, "tt": true, "tw": true,
	"ty": true, "ug": true, "uk": true, "ur": true, "uz": true, "ve": true, "vi": true, "vo": true,
	"wa": true, "wo": true, "xh": true, "yi": true, "yo": true, "za": true, "zh": true, "zu": true,
}

// ParseLocalizedReadmeLocale extracts the locale subtag from a root README.<locale>.md filename
// when its primary language subtag is in the ISO-639-1 allowlist.
func ParseLocalizedReadmeLocale(filename string) (string, bool) {
	if strings.Contains(filename, "/") {
		return "", false
	}
	match := localizedReadmePattern.FindStringSubmatch(filename)
	if match == nil {
		return "", false
	}
	locale := match[1]
	primary, _, _ := strings.Cut(locale, "-")
	if !iso6391Languages[strings.ToLower(primary)] {
		return "", false
	}
	return locale, true
}

// LocalizedReadmePaths returns up to MaxLocalizedReadmes root README.<locale>.md paths
// in deterministic lexicographical order, keeping the first entry on case-insensitive locale collisions.
func (b PluginBundle) LocalizedReadmePaths() []string {
	if len(b.Files) == 0 {
		return nil
	}
	seenLower := make(map[string]struct{}, MaxLocalizedReadmes)
	var out []string
	for _, p := range slices.Sorted(maps.Keys(b.Files)) {
		locale, ok := ParseLocalizedReadmeLocale(p)
		if !ok {
			continue
		}
		lowerLocale := strings.ToLower(locale)
		if _, dup := seenLower[lowerLocale]; dup {
			continue
		}
		seenLower[lowerLocale] = struct{}{}
		out = append(out, p)
		if len(out) >= MaxLocalizedReadmes {
			break
		}
	}
	return out
}

// AutoDocFiles returns declared docs plus auto-recognized root README.md / CHANGELOG.md if present in bundle.
func (b PluginBundle) EffectiveDocs() []string {
	seen := make(map[string]struct{}, len(b.Manifest.Docs)+2)
	out := make([]string, 0, len(b.Manifest.Docs)+2)
	for _, p := range b.Manifest.Docs {
		if _, ok := seen[p]; !ok {
			seen[p] = struct{}{}
			out = append(out, p)
		}
	}
	for _, auto := range []string{"README.md", "CHANGELOG.md"} {
		if _, exists := b.Files[auto]; exists {
			if _, ok := seen[auto]; !ok {
				seen[auto] = struct{}{}
				out = append(out, auto)
			}
		}
	}
	return out
}

// Documents projects only manifest display text and explicitly declared or auto-recognized documentation.
func (b PluginBundle) Documents() []PluginDocument {
	out := []PluginDocument{{Package: b.Manifest.Name, Path: "plugin.json", Name: b.Manifest.Name, Description: b.Manifest.Description}}
	for _, p := range b.EffectiveDocs() {
		out = append(out, PluginDocument{Package: b.Manifest.Name, Path: p, Name: b.Manifest.Name, Description: b.Manifest.Description, Content: string(b.Files[p])})
	}
	return out
}

// DisplayDocuments returns Documents plus auto-recognized root README.<locale>.md files for UI display.
func (b PluginBundle) DisplayDocuments() []PluginDocument {
	out := b.Documents()
	seen := make(map[string]struct{}, len(out))
	for _, doc := range out {
		seen[doc.Path] = struct{}{}
	}
	for _, p := range b.LocalizedReadmePaths() {
		if _, dup := seen[p]; dup {
			continue
		}
		seen[p] = struct{}{}
		out = append(out, PluginDocument{Package: b.Manifest.Name, Path: p, Name: b.Manifest.Name, Description: b.Manifest.Description, Content: string(b.Files[p])})
	}
	return out
}

// SearchDocuments binds sanitized documents and declarative board pages to the exact authorized bundle and lifecycle.
func (b PluginBundle) SearchDocuments(epoch string) ([]SearchObject, error) {
	raw, err := sqltype.EncodeJSON([]any{epoch, b})
	if err != nil {
		return nil, err
	}
	prefix := fmt.Sprintf("plugin:%s:%x/", b.Manifest.Name, sha256.Sum256(raw.Bytes()))
	out := []SearchObject{}
	for _, doc := range b.Documents() {
		fields, err := sqltype.EncodeJSON(map[string]string{"name": doc.Name, "description": doc.Description, "body": doc.Content})
		if err != nil {
			return nil, err
		}
		out = append(out, SearchObject{Key: prefix + doc.Path, Kind: "plugin", Title: doc.Name + "/" + doc.Path, Reference: PluginDocumentReference(doc.Package, doc.Path), Fields: fields})
	}
	boards, err := b.boardSearchObjectsWithPrefix(prefix)
	if err != nil {
		return nil, err
	}
	return append(out, boards...), nil
}

// BoardSearchObjects projects declared board.json pages (title, description, widget titles) as dashboard search objects.
func (b PluginBundle) BoardSearchObjects(epoch string) ([]SearchObject, error) {
	if b.Manifest.UI == nil {
		return nil, nil
	}
	raw, err := sqltype.EncodeJSON([]any{epoch, b})
	if err != nil {
		return nil, err
	}
	prefix := fmt.Sprintf("plugin:%s:%x/", b.Manifest.Name, sha256.Sum256(raw.Bytes()))
	return b.boardSearchObjectsWithPrefix(prefix)
}

func (b PluginBundle) boardSearchObjectsWithPrefix(prefix string) ([]SearchObject, error) {
	if b.Manifest.UI == nil {
		return nil, nil
	}
	var out []SearchObject
	for _, page := range b.Manifest.UI.Pages {
		if page.Board == "" {
			continue
		}
		rawBoard := b.Files[page.Board]
		var spec struct {
			Description string `json:"description"`
			Widgets     []struct {
				Title string `json:"title"`
			} `json:"widgets"`
		}
		_ = json.Unmarshal(rawBoard, &spec)
		widgetTitles := make([]string, 0, len(spec.Widgets))
		for _, w := range spec.Widgets {
			if t := strings.TrimSpace(w.Title); t != "" {
				widgetTitles = append(widgetTitles, t)
			}
		}
		title := strings.TrimSpace(page.Title)
		if title == "" {
			title = b.Manifest.Name + "/" + page.ID
		}
		fields, err := sqltype.EncodeJSON(map[string]string{
			"name":        title,
			"description": strings.TrimSpace(spec.Description),
			"body":        strings.Join(widgetTitles, "\n"),
		})
		if err != nil {
			return nil, err
		}
		out = append(out, SearchObject{
			Key:       prefix + "board:" + page.ID,
			Kind:      "dashboard",
			Title:     title,
			Reference: PluginPageReference(b.Manifest.Name, page.ID),
			Fields:    fields,
		})
	}
	return out, nil
}

// PluginPageReference identifies a standalone plugin page route for library search navigation.
func PluginPageReference(pkg, pageID string) string {
	return "/plugins/" + url.PathEscape(pkg) + "/" + url.PathEscape(pageID)
}

// PluginDocumentReference identifies a document outside the business filesystem.
// The complete relative document path is one percent-encoded URI segment.
func PluginDocumentReference(pkg, document string) string {
	return "morning://plugins/" + url.PathEscape(pkg) + "/docs/" + url.PathEscape(document)
}

// ClonePermissionSet clones a PluginPermissionSet safely.
func ClonePermissionSet(src PluginPermissionSet) PluginPermissionSet {
	return maps.Clone(src)
}

func eventUnavailableSeverity(reason string) int {
	switch reason {
	case "not_installed":
		return 3
	case "disabled":
		return 2
	case "not_emitted":
		return 1
	default:
		return 0
	}
}

// ComputeEventSourceUnavailable inspects an automation rule's listened event types against a single
// package snapshot map and returns (reason, partial) where reason has priority:
// not_installed > disabled > not_emitted.
func ComputeEventSourceUnavailable(events []string, pkgMap map[string]PluginPackage) (string, bool) {
	if len(events) == 0 {
		return "", false
	}
	worstReason := ""
	worstSeverity := 0
	availableCount := 0
	unavailableCount := 0

	for _, ev := range events {
		rest, isPluginEvent := strings.CutPrefix(ev, "plugin.")
		if !isPluginEvent {
			availableCount++
			continue
		}
		pkgName, _, hasDot := strings.Cut(rest, ".")
		if !hasDot || pkgName == "" {
			availableCount++
			continue
		}
		row, installed := pkgMap[pkgName]
		reason := ""
		if !installed {
			reason = "not_installed"
		} else if !row.Enabled {
			reason = "disabled"
		} else {
			manifest, err := row.Manifest.Decode[PluginManifest]()
			if err != nil || !manifest.HasPermission(PluginPermEventsWrite) {
				reason = "not_emitted"
			}
		}
		if reason == "" {
			availableCount++
		} else {
			unavailableCount++
			if sev := eventUnavailableSeverity(reason); sev > worstSeverity {
				worstSeverity = sev
				worstReason = reason
			}
		}
	}
	if unavailableCount == 0 {
		return "", false
	}
	return worstReason, availableCount > 0
}
