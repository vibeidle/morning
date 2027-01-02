package tool

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"fmt"
	"slices"
	"strings"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/morning/model"
)

// SecretQuestionOperation is the guarded operation name for ask_user questions with type "secret",
// which mutate stored provider credentials even though ask_user itself is declared ReadOnly.
const SecretQuestionOperation = "ask_user.secret"

// IsPluginWriteTool reports whether toolID is a plugin mutation tool subject to
// interactive-chat caller-source guards and server-side privilege approval.
func IsPluginWriteTool(toolID string) bool {
	switch toolID {
	case "plugin.install", "plugin.configure", "plugin.control", "plugin.create", "plugin.edit", "plugin.fork":
		return true
	default:
		return false
	}
}

type hostApprovedPluginKey struct{}

// HostPluginApproval binds an administrator approval to exact reviewed plugin package digests and capabilities.
type HostPluginApproval struct {
	Approver string
	Targets  map[string]model.ApprovedPluginTarget
}

// Matches reports whether this approval explicitly authorized the exact package name, digest, and capabilities.
func (a HostPluginApproval) Matches(name, digest string, capsJSON jsontext.Value) bool {
	if a.Approver == "" || name == "" || digest == "" {
		return false
	}
	target, ok := a.Targets[name]
	if !ok || target.Digest != digest {
		return false
	}
	if len(bytes.TrimSpace(target.Capabilities)) == 0 {
		return true
	}
	left := slices.Clone(target.Capabilities)
	right := slices.Clone(capsJSON)
	if left.Canonicalize() == nil && right.Canonicalize() == nil {
		return bytes.Equal(left, right)
	}
	return bytes.Equal(bytes.TrimSpace(target.Capabilities), bytes.TrimSpace(capsJSON))
}

// WithHostApprovedPluginTargets marks ctx as dispatching a host-UI-approved plugin mutation card
// bound to the exact reviewed package targets (name, digest, capabilities).
func WithHostApprovedPluginTargets(ctx context.Context, subject string, targets []model.ApprovedPluginTarget) context.Context {
	if subject == "" {
		return ctx
	}
	byName := make(map[string]model.ApprovedPluginTarget, len(targets))
	for _, target := range targets {
		if target.Name != "" {
			byName[target.Name] = target
		}
	}
	return context.WithValue(ctx, hostApprovedPluginKey{}, HostPluginApproval{
		Approver: subject,
		Targets:  byName,
	})
}

// HostPluginApprovalFrom returns the structured host-UI plugin approval carried by ctx, if any.
func HostPluginApprovalFrom(ctx context.Context) (HostPluginApproval, bool) {
	approval, ok := ctx.Value(hostApprovedPluginKey{}).(HostPluginApproval)
	return approval, ok && approval.Approver != ""
}

type permissionModeKey struct{}

type permissionModeLayer struct {
	parent      *permissionModeLayer
	modeFn      func(context.Context) string
	enforceChat bool
}

func normalizePermissionModeStrict(raw string) string {
	normalized, err := model.NormalizeChatPermissionMode(raw)
	if err != nil {
		return model.ChatPermissionReadOnly
	}
	return normalized
}

func narrowPermissionMode(current, candidate string) string {
	if candidate == "" {
		return current
	}
	nc := normalizePermissionModeStrict(candidate)
	if current == "" {
		return nc
	}
	if permissionModeRank(nc) < permissionModeRank(current) {
		return nc
	}
	return current
}

// WithPermissionMode attaches a static Chat permission ceiling to ctx so child work
// (such as one-off analyze.summarize Runs) can persist and enforce the same ceiling.
// Nested calls strictly narrow and can never widen an outer ceiling.
func WithPermissionMode(ctx context.Context, mode string) context.Context {
	if mode == "" {
		return ctx
	}
	return WithPermissionModeFunc(ctx, func(context.Context) string { return mode })
}

// WithPermissionModeFunc attaches a live Chat permission mode resolver to ctx.
// Nested calls strictly narrow and can never widen an outer ceiling.
func WithPermissionModeFunc(ctx context.Context, fn func(context.Context) string) context.Context {
	if fn == nil {
		return ctx
	}
	parent, _ := ctx.Value(permissionModeKey{}).(*permissionModeLayer)
	return context.WithValue(ctx, permissionModeKey{}, &permissionModeLayer{
		parent:      parent,
		modeFn:      fn,
		enforceChat: false,
	})
}

// WithChatGovernance attaches lazy Chat permission governance (and optional non-background Bot policy)
// to ctx. Nested calls strictly narrow: a child can never widen an outer Chat or background tier.
func WithChatGovernance(ctx context.Context, modeFn func(context.Context) string, botPolicy *RunPolicy) context.Context {
	if modeFn == nil {
		modeFn = func(context.Context) string { return model.ChatPermissionReadOnly }
	}
	parent, _ := ctx.Value(permissionModeKey{}).(*permissionModeLayer)
	ctx = context.WithValue(ctx, permissionModeKey{}, &permissionModeLayer{
		parent:      parent,
		modeFn:      modeFn,
		enforceChat: true,
	})
	if botPolicy != nil {
		ctx = WithRunPolicy(ctx, *botPolicy)
	}
	return ctx
}

// WithBackgroundGovernance attaches a background RunPolicy to ctx using strict narrow-only
// chaining so nested executions can never widen an outer background or Chat permission tier.
// Enforcement occurs natively inside checkCall / CheckPolicyOperation without stacking CallGuards.
func WithBackgroundGovernance(ctx context.Context, policy RunPolicy) context.Context {
	policy.IsBackground = true
	policy.PermissionMode = policy.effectivePermissionMode()
	return WithRunPolicy(ctx, policy)
}

func resetGovernanceForApprovedDispatch(ctx context.Context) context.Context {
	ctx = context.WithValue(ctx, callGuardKey{}, nil)
	ctx = context.WithValue(ctx, pluginCallGuardKey{}, nil)
	ctx = context.WithValue(ctx, permissionModeKey{}, nil)
	ctx = context.WithValue(ctx, runPolicyKey{}, nil)
	return withoutChatApprovedExec(ctx)
}

// WithApprovedBackgroundGovernance resets any outer caller governance (such as a Chat turn invoking
// pending_action.act) and installs the approved PendingAction's own frozen background governance.
// Only human-approved dispatch entry points may call this function.
func WithApprovedBackgroundGovernance(ctx context.Context, policy *RunPolicy) context.Context {
	ctx = resetGovernanceForApprovedDispatch(ctx)
	if policy != nil {
		ctx = WithBackgroundGovernance(ctx, *policy)
	}
	return ctx
}

// WithApprovedChatGovernance resets any outer caller governance and installs the approved Chat 4A
// execution's live Chat governance and optional Bot policy.
// Only human-approved dispatch entry points may call this function.
func WithApprovedChatGovernance(ctx context.Context, modeFn func(context.Context) string, botPolicy *RunPolicy) context.Context {
	ctx = resetGovernanceForApprovedDispatch(ctx)
	return WithChatGovernance(ctx, modeFn, botPolicy)
}

// PermissionModeFrom resolves the strictest effective permission mode across all attached
// Chat ceilings, Chat governance layers, and RunPolicy frames in ctx, or "" when unconstrained.
func PermissionModeFrom(ctx context.Context) string {
	effective := ""
	if chain, ok := ctx.Value(permissionModeKey{}).(*permissionModeLayer); ok && chain != nil {
		for cur := chain; cur != nil; cur = cur.parent {
			if cur.modeFn == nil {
				continue
			}
			mode := cur.modeFn(ctx)
			if mode == "" && !cur.enforceChat {
				continue
			}
			effective = narrowPermissionMode(effective, normalizePermissionModeStrict(mode))
		}
	}
	if policy := RunPolicyFrom(ctx); policy != nil {
		for _, p := range policy.chain() {
			if p.IsBackground || p.PermissionMode != "" {
				effective = narrowPermissionMode(effective, p.effectivePermissionMode())
			}
		}
	}
	return effective
}

func checkChatGovernance(ctx context.Context, name string, readOnly bool) error {
	chain, ok := ctx.Value(permissionModeKey{}).(*permissionModeLayer)
	if !ok || chain == nil {
		return nil
	}
	hasChat := false
	effective := ""
	for cur := chain; cur != nil; cur = cur.parent {
		if !cur.enforceChat || cur.modeFn == nil {
			continue
		}
		hasChat = true
		effective = narrowPermissionMode(effective, normalizePermissionModeStrict(cur.modeFn(ctx)))
	}
	if !hasChat {
		return nil
	}
	return checkChatPermissionForMode(ctx, effective, name, readOnly)
}

func checkChatPermissionForMode(ctx context.Context, mode, name string, readOnly bool) error {
	if isChatApprovedExec(ctx, name) {
		normalized, err := model.NormalizeChatPermissionMode(mode)
		if err != nil || normalized == model.ChatPermissionReadOnly {
			return CheckChatPermission(mode, name, readOnly)
		}
		return nil
	}
	if !readOnly && isDiscoveryPhase(ctx) && isChatApprovableLeafTool(name) {
		normalized, err := model.NormalizeChatPermissionMode(mode)
		if err == nil && normalized == model.ChatPermissionStandard {
			if a, ok := ctx.Value(accessKey{}).(Access); ok && a.ChatSessionID != "" {
				if ctx.Value(runtimeKey{}) == true {
					return agenttool.Deny(fmt.Sprintf(
						"Permission mode %q blocks %q inside execute scripts; please use call to invoke this write action individually.",
						normalized, name,
					))
				}
				return nil
			}
		}
	}
	return CheckChatPermission(mode, name, readOnly)
}

type discoveryPhaseKey struct{}

func withDiscoveryPhase(ctx context.Context) context.Context {
	return context.WithValue(ctx, discoveryPhaseKey{}, true)
}

func isDiscoveryPhase(ctx context.Context) bool {
	v, _ := ctx.Value(discoveryPhaseKey{}).(bool)
	return v
}

type autoZeroPrivilegePluginApprovalKey struct{}

// WithAutoZeroPrivilegePluginApproval marks ctx as an auto-approved zero-privilege plugin authoring call
// under standard Chat permission mode so persistence can audit approved_by explicitly.
func WithAutoZeroPrivilegePluginApproval(ctx context.Context) context.Context {
	return context.WithValue(ctx, autoZeroPrivilegePluginApprovalKey{}, true)
}

// IsAutoZeroPrivilegePluginApproval reports whether ctx was auto-approved under zero-privilege authoring rules.
func IsAutoZeroPrivilegePluginApproval(ctx context.Context) bool {
	v, _ := ctx.Value(autoZeroPrivilegePluginApprovalKey{}).(bool)
	return v
}

type chatApprovedExecKey struct{}

func withChatApprovedExec(ctx context.Context, toolID string) context.Context {
	return context.WithValue(ctx, chatApprovedExecKey{}, toolID)
}

func withoutChatApprovedExec(ctx context.Context) context.Context {
	return context.WithValue(ctx, chatApprovedExecKey{}, "")
}

func isChatApprovedExec(ctx context.Context, name string) bool {
	approvedID, ok := ctx.Value(chatApprovedExecKey{}).(string)
	if !ok || approvedID == "" {
		return false
	}
	if approvedID == name {
		return true
	}
	return approvedID == "automation.save" && name == TriggerOperation
}

// isChatApprovableLeafTool reports whether a non-read-only tool can be discovered and requested via
// Chat 4A interactive approval in standard mode (excludes internal host/script ops, secret questions,
// and external MCP Server tools which are governed by two-level MCP availability instead of 4A cards).
func isChatApprovableLeafTool(name string) bool {
	if name == "" || permissionExemptOperations[name] || standardWriteAllowlist[name] || model.IsMCPServerTool(name) {
		return false
	}
	switch name {
	case SecretQuestionOperation, TriggerOperation, "run.start", "exec.start", "exec.kill", "exec.startService", "exec.stopService":
		return false
	}
	return !strings.HasPrefix(name, "file.save.")
}

// ChatPermissionGuard returns a CallGuard that evaluates live Chat permission mode on every operation.
func ChatPermissionGuard(modeFn func(context.Context) string) CallGuard {
	return func(ctx context.Context, name string, readOnly bool) error {
		mode := ""
		if modeFn != nil {
			mode = modeFn(ctx)
		}
		return checkChatPermissionForMode(ctx, mode, name, readOnly)
	}
}

// permissionExemptOperations are pure dispatch containers and pure read-only script host helpers.
// Containers (search, call, execute) never perform business writes directly; every inner target
// they dispatch re-enters CheckCall.
var permissionExemptOperations = map[string]bool{
	"search":             true,
	"call":               true,
	"execute":            true,
	"llm.generate":       true,
	"agent.run":          true,
	"text.markdownLinks": true,
	"schema.validate":    true,
	"text.fold":          true,
	"table.outputSchema": true,
	"views.post":         true,
}

// standardWriteAllowlist is the explicit default-deny allowlist of non-read-only operations
// permitted in standard mode (internal Library library, entity annotations, skills, chat
// session housekeeping, outbound drafting, local text file upload, and bounded analysis).
// Everything else (outbound sending/approving, automations, background run control, exec,
// HTTP tools, webhooks, system/model/admin config, secret questions, non-read-only Channel
// and Plugin tools) is denied by default in standard mode.
var standardWriteAllowlist = map[string]bool{
	"doc.write":                 true,
	"doc.edit":                  true,
	"doc.manage":                true,
	"table.create":              true,
	"table.upsert":              true,
	"table.delete":              true,
	"table.batch":               true,
	"table.column":              true,
	"table.view":                true,
	"identity.annotate":         true,
	"identity.relations.mutate": true,
	"person.mutate":             true,
	"skill.save":                true,
	"chat.session":              true,
	"outbox.draft":              true,
	"file.save":                 true,
	"analyze.map":               true,
	"analyze.summarize":         true,
	"automation.trial":          true,
	"kv.set":                    true,
	"kv.patch":                  true,
	"kv.delete":                 true,
	"events.emit":               true,
	"http.fetch":                true,
	"system.notify":             true,
}

// CheckChatPermission enforces Morning's 3-tier Chat permission mode (read_only / standard / full_access).
// Denials return agenttool.Deny (Correctable ErrPermissionDenied) so the model can explain the block
// or ask the user to switch permissions instead of crashing the turn.
func CheckChatPermission(mode, name string, readOnly bool) error {
	normalized, err := model.NormalizeChatPermissionMode(mode)
	if err != nil {
		normalized = model.ChatPermissionReadOnly
	}
	if normalized == model.ChatPermissionFullAccess {
		return nil
	}
	if model.IsMCPServerTool(name) {
		if normalized == model.ChatPermissionReadOnly {
			return agenttool.Deny(fmt.Sprintf(
				"Permission mode %q blocks %q. Ask the user to switch Chat permissions to Standard or Full access if they want to run it.",
				normalized, name,
			))
		}
		return nil
	}
	if permissionExemptOperations[name] {
		return nil
	}
	if readOnly {
		return nil
	}
	if normalized == model.ChatPermissionStandard && standardWriteAllowlist[name] {
		return nil
	}
	if normalized == model.ChatPermissionReadOnly && standardWriteAllowlist[name] {
		return agenttool.Deny(fmt.Sprintf(
			"Permission mode %q blocks %q. Ask the user to switch Chat permissions to Standard or Full access if they want to run it.",
			normalized, name,
		))
	}
	return agenttool.Deny(fmt.Sprintf(
		"Permission mode %q blocks %q. Ask the user to switch Chat permissions to Full access if they want to run it.",
		normalized, name,
	))
}

// BackgroundDecision classifies how a background Run handles a tool under a permission tier.
type BackgroundDecision string

const (
	BackgroundDecisionAllow   BackgroundDecision = "allow"
	BackgroundDecisionDraft   BackgroundDecision = "draft"
	BackgroundDecisionPending BackgroundDecision = "pending"
	BackgroundDecisionDeny    BackgroundDecision = "deny"
)

// BackgroundPermissionDecision is the single source of truth for background Run tool governance
// across read_only, standard (default), and full_access tiers.
func BackgroundPermissionDecision(mode, toolID string, readOnly bool) BackgroundDecision {
	normalized, err := model.NormalizeChatPermissionMode(mode)
	if err != nil {
		normalized = model.ChatPermissionReadOnly
	}
	switch toolID {
	case "ask_user", "pending_action.act", SecretQuestionOperation, "mcp.manage":
		return BackgroundDecisionDeny
	}
	if IsPluginWriteTool(toolID) {
		return BackgroundDecisionDeny
	}
	if model.IsMCPServerTool(toolID) {
		if normalized == model.ChatPermissionReadOnly {
			return BackgroundDecisionDeny
		}
		return BackgroundDecisionAllow
	}
	if permissionExemptOperations[toolID] {
		return BackgroundDecisionAllow
	}
	if readOnly {
		return BackgroundDecisionAllow
	}
	switch normalized {
	case model.ChatPermissionReadOnly:
		return BackgroundDecisionDeny
	case model.ChatPermissionFullAccess:
		return BackgroundDecisionAllow
	case model.ChatPermissionStandard:
		if standardWriteAllowlist[toolID] {
			return BackgroundDecisionAllow
		}
		if toolID == "outbox.send" {
			return BackgroundDecisionDraft
		}
		if isHostWriteOperation(toolID, false) {
			return BackgroundDecisionDeny
		}
		return BackgroundDecisionPending
	default:
		return BackgroundDecisionDeny
	}
}
