package plugin

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"maps"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"uuid"

	"github.com/vibeidle/morning/internal/agent"
	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/internal/plugin/scan"
	runtime "github.com/vibeidle/morning/internal/script"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

var uiLocalRefPattern = regexp.MustCompile(`(?i)(?:href|src)\s*=\s*(?:"([^"]+)"|'([^']+)')|@import\s+(?:url\(\s*)?(?:"([^"]+)"|'([^']+)')`)

// ErrApprovalRequired signals that a plugin package's capabilities exceed its approved_capabilities_json
// and must be confirmed by an administrator in the Morning host UI before activation.
var ErrApprovalRequired = errors.Define(
	"plugin.approval_required",
	errors.PermissionDenied,
	"Plugin capability change requires administrator approval",
	"Confirm the package capabilities in the Morning host UI before running it.",
)

// SetAutoApprove configures startup-only automatic capability approval for headless servers and integration tests.
// This setting is never exposed via runtime /system-settings endpoints.
func (s *Service) SetAutoApprove(enabled bool) {
	s.mu.Lock()
	s.autoApprove = enabled
	s.mu.Unlock()
}

func (s *Service) autoApproveEnabled() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.autoApprove
}

// IsIgnoredPackagePath delegates to the shared deterministic package ignore rules.
func IsIgnoredPackagePath(relPath string) bool {
	return scan.IsIgnoredPackagePath(relPath)
}

func scanBundle(b model.PluginBundle) scan.Result {
	summary := scan.ManifestSummary{
		Permissions:    b.Manifest.SortedPermissions(),
		RiskLevel:      b.Manifest.RiskLevel(),
		Visibility:     b.Manifest.RequestedVisibility(),
		Tools:          len(b.Manifest.Tools),
		HasServerEntry: b.Manifest.HasServer(),
	}
	for point := range b.Manifest.Hooks {
		summary.Hooks = append(summary.Hooks, point)
	}
	for _, sk := range b.Manifest.Skills {
		summary.Skills = append(summary.Skills, sk.ID)
	}
	if b.Manifest.Automation != nil {
		for _, bot := range b.Manifest.Automation.Bots {
			summary.Bots = append(summary.Bots, bot.Key)
		}
		for _, rule := range b.Manifest.Automation.Rules {
			summary.Rules = append(summary.Rules, rule.Key)
		}
	}
	if b.Manifest.UI != nil {
		for _, page := range b.Manifest.UI.Pages {
			if page.Replaces != "" {
				summary.Replaces = append(summary.Replaces, page.Replaces)
			}
		}
	}
	manifestRaw := b.ManifestRaw
	if len(manifestRaw) == 0 {
		if encoded, err := json.Marshal(b.Manifest, jsontext.WithIndent("  ")); err == nil {
			manifestRaw = encoded
		}
	}
	return scan.Scan(scan.Input{
		Files:       b.Files,
		Manifest:    summary,
		ManifestRaw: manifestRaw,
	})
}

func resolveServerHandlersForApproval(b model.PluginBundle, provided map[string]model.PluginUIServerHandler) map[string]model.PluginUIServerHandler {
	if provided != nil || !b.Manifest.HasServer() {
		return provided
	}
	if res, err := bundleBackend(context.Background(), b); err == nil {
		return res.serverHandlers
	}
	return b.Manifest.UI.Server.Handlers
}

// ExtractCapabilities projects the complete, deterministic capability inventory for approval comparison (SPEC 5.1).
func ExtractCapabilities(b model.PluginBundle, digest string, scanRes scan.Result, serverHandlers map[string]model.PluginUIServerHandler) model.PluginApprovedCapabilities {
	m := b.Manifest
	caps := model.PluginApprovedCapabilities{
		Permissions: m.SortedPermissions(),
		Visibility:  m.RequestedVisibility(),
		Domains:     slices.Clone(scanRes.Domains),
	}
	if m.HasPermission(model.PluginPermExec) {
		if digest == "" {
			digest = bundleDigest(b)
		}
		caps.ExecBundleDigest = digest
	}
	if len(m.Hooks) > 0 {
		caps.Hooks = slices.Sorted(maps.Keys(m.Hooks))
	}
	if len(m.Skills) > 0 {
		caps.Skills = make([]string, 0, len(m.Skills))
		for _, sk := range m.Skills {
			caps.Skills = append(caps.Skills, sk.ID)
		}
		slices.Sort(caps.Skills)
	}
	if m.Automation != nil {
		if len(m.Automation.Bots) > 0 {
			caps.Bots = make([]string, 0, len(m.Automation.Bots))
			for _, bot := range m.Automation.Bots {
				caps.Bots = append(caps.Bots, bot.Key)
			}
			slices.Sort(caps.Bots)
		}
		if len(m.Automation.Rules) > 0 {
			caps.Rules = make([]model.PluginApprovedRule, 0, len(m.Automation.Rules))
			for _, r := range m.Automation.Rules {
				caps.Rules = append(caps.Rules, model.PluginApprovedRule{
					Key:            r.Key,
					Trigger:        r.Trigger,
					ActionKind:     r.Action.Kind,
					PermissionMode: cmp.Or(r.PermissionMode, model.ChatPermissionStandard),
				})
			}
			slices.SortFunc(caps.Rules, func(a, b model.PluginApprovedRule) int {
				return cmp.Compare(a.Key, b.Key)
			})
		}
	}
	if m.UI != nil {
		for _, page := range m.UI.Pages {
			if page.Replaces != "" {
				caps.Replaces = append(caps.Replaces, page.Replaces)
			}
		}
		slices.Sort(caps.Replaces)
		for _, panel := range m.UI.Panels {
			chTypes := slices.Clone(panel.ChannelTypes)
			slices.Sort(chTypes)
			caps.Mounts = append(caps.Mounts, model.PluginApprovedMount{
				Kind:         "panel",
				ID:           panel.ID,
				Slot:         panel.Slot,
				ChannelTypes: chTypes,
			})
		}
		for _, action := range m.UI.Actions {
			chTypes := slices.Clone(action.ChannelTypes)
			slices.Sort(chTypes)
			caps.Mounts = append(caps.Mounts, model.PluginApprovedMount{
				Kind:         "action",
				ID:           action.ID,
				Placement:    action.Placement,
				ChannelTypes: chTypes,
			})
		}
		slices.SortFunc(caps.Mounts, func(a, b model.PluginApprovedMount) int {
			return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.ID, b.ID))
		})
	}
	if len(m.Tools) > 0 {
		for _, name := range slices.Sorted(maps.Keys(m.Tools)) {
			t := m.Tools[name]
			caps.Tools = append(caps.Tools, model.PluginApprovedTool{
				Name:         name,
				ReadOnly:     t.ReadOnly,
				AgentVisible: t.IsAgentVisible(),
			})
		}
	}
	handlers := resolveServerHandlersForApproval(b, serverHandlers)
	if len(handlers) > 0 {
		for _, name := range slices.Sorted(maps.Keys(handlers)) {
			h := handlers[name]
			caps.ServerHandlers = append(caps.ServerHandlers, model.PluginApprovedServerHandler{
				Name:           name,
				ReadOnly:       h.ReadOnly,
				ViewerCallable: h.ViewerCallable,
			})
		}
	}
	return caps
}

// RequiresCapabilityApproval reports whether a package declares backend, permission, or external capabilities
// that require explicit administrator confirmation when auto-approve is disabled.
func RequiresCapabilityApproval(caps model.PluginApprovedCapabilities) bool {
	return len(caps.Permissions) > 0 ||
		caps.ExecBundleDigest != "" ||
		len(caps.Hooks) > 0 ||
		len(caps.Skills) > 0 ||
		len(caps.Bots) > 0 ||
		len(caps.Rules) > 0 ||
		len(caps.Replaces) > 0 ||
		len(caps.Tools) > 0 ||
		len(caps.ServerHandlers) > 0 ||
		len(caps.Domains) > 0
}

func sliceHasNewElement(candidate, approved []string) bool {
	if len(candidate) == 0 {
		return false
	}
	allowed := make(map[string]struct{}, len(approved))
	for _, item := range approved {
		allowed[item] = struct{}{}
	}
	for _, item := range candidate {
		if _, ok := allowed[item]; !ok {
			return true
		}
	}
	return false
}

func mountChannelTypesExceed(candidate, approved []string) bool {
	if len(approved) == 0 {
		return false
	}
	if len(candidate) == 0 {
		return true
	}
	return sliceHasNewElement(candidate, approved)
}

func permissionModeRank(mode string) int {
	switch mode {
	case "read_only", "plan":
		return 0
	case "", model.ChatPermissionStandard:
		return 1
	case model.ChatPermissionFullAccess:
		return 2
	default:
		return 2
	}
}

func isPinnedGitHubTagSpec(raw string) bool {
	spec, err := parseSource(raw)
	return err == nil && spec.kind == "github" && spec.pinnedTag
}

func pinnedGitHubTagDigestChanged(old model.PluginPackage, targetSpec, newDigest string) bool {
	if old.ApprovedBy == "" || newDigest == "" || newDigest == old.Digest {
		return false
	}
	return isPinnedGitHubTagSpec(targetSpec) || isPinnedGitHubTagSpec(old.Source.Spec)
}

// CapabilitiesExceed reports whether candidate adds or escalates any capability beyond approved (SPEC 5.1).
// Reducing or removing capabilities never returns true.
// neverApproved must be true when row.ApprovedBy == "" (sentinel for unapproved packages).
func CapabilitiesExceed(candidate, approved model.PluginApprovedCapabilities, neverApproved bool) bool {
	if neverApproved {
		return RequiresCapabilityApproval(candidate)
	}
	approvedPerms := model.NewPluginPermissionSet(approved.Permissions)
	for _, perm := range candidate.Permissions {
		if !approvedPerms.Has(perm) {
			return true
		}
	}
	if candidate.ExecBundleDigest != "" {
		if approved.ExecBundleDigest == "" || candidate.ExecBundleDigest != approved.ExecBundleDigest {
			return true
		}
	}
	if candidate.Visibility == model.PluginVisibilityWorkspace && approved.Visibility != model.PluginVisibilityWorkspace {
		return true
	}
	if sliceHasNewElement(candidate.Hooks, approved.Hooks) ||
		sliceHasNewElement(candidate.Skills, approved.Skills) ||
		sliceHasNewElement(candidate.Bots, approved.Bots) ||
		sliceHasNewElement(candidate.Replaces, approved.Replaces) ||
		sliceHasNewElement(candidate.Domains, approved.Domains) {
		return true
	}
	if len(candidate.Mounts) > 0 {
		approvedMounts := make(map[string]model.PluginApprovedMount, len(approved.Mounts))
		for _, m := range approved.Mounts {
			approvedMounts[m.Kind+"\x00"+m.ID] = m
		}
		for _, cm := range candidate.Mounts {
			am, ok := approvedMounts[cm.Kind+"\x00"+cm.ID]
			if !ok || cm.Slot != am.Slot || cm.Placement != am.Placement || mountChannelTypesExceed(cm.ChannelTypes, am.ChannelTypes) {
				return true
			}
		}
	}
	if len(candidate.Tools) > 0 {
		approvedTools := make(map[string]model.PluginApprovedTool, len(approved.Tools))
		for _, t := range approved.Tools {
			approvedTools[t.Name] = t
		}
		for _, ct := range candidate.Tools {
			at, ok := approvedTools[ct.Name]
			if !ok {
				return true
			}
			if !ct.ReadOnly && at.ReadOnly {
				return true
			}
			if ct.AgentVisible && !at.AgentVisible {
				return true
			}
		}
	}
	if len(candidate.ServerHandlers) > 0 {
		approvedHandlers := make(map[string]model.PluginApprovedServerHandler, len(approved.ServerHandlers))
		for _, h := range approved.ServerHandlers {
			approvedHandlers[h.Name] = h
		}
		for _, ch := range candidate.ServerHandlers {
			ah, ok := approvedHandlers[ch.Name]
			if !ok {
				return true
			}
			if !ch.ReadOnly && ah.ReadOnly {
				return true
			}
			if ch.ViewerCallable && !ah.ViewerCallable {
				return true
			}
		}
	}
	if len(candidate.Rules) > 0 {
		approvedRules := make(map[string]model.PluginApprovedRule, len(approved.Rules))
		for _, r := range approved.Rules {
			approvedRules[r.Key] = r
		}
		for _, cr := range candidate.Rules {
			ar, ok := approvedRules[cr.Key]
			if !ok {
				return true
			}
			if cr.Trigger != ar.Trigger || cr.ActionKind != ar.ActionKind {
				return true
			}
			if permissionModeRank(cr.PermissionMode) > permissionModeRank(ar.PermissionMode) {
				return true
			}
		}
	}
	return false
}

func decodeApprovedCapabilities(raw sqltype.JSON) model.PluginApprovedCapabilities {
	if len(raw.Bytes()) == 0 {
		return model.PluginApprovedCapabilities{}
	}
	caps, err := raw.Decode[model.PluginApprovedCapabilities]()
	if err != nil {
		return model.PluginApprovedCapabilities{}
	}
	return caps
}

func (s *Service) checkCapabilitiesApproved(row model.PluginPackage, b model.PluginBundle, digest string, serverHandlers map[string]model.PluginUIServerHandler) error {
	if row.Builtin || s.autoApproveEnabled() {
		return nil
	}
	scanRes := scanBundle(b)
	candidate := ExtractCapabilities(b, digest, scanRes, serverHandlers)
	approved := decodeApprovedCapabilities(row.ApprovedCapabilitiesJSON)
	if CapabilitiesExceed(candidate, approved, row.ApprovedBy == "") {
		return ErrApprovalRequired
	}
	return nil
}

func collectUIEntryRefs(b model.PluginBundle, entryPath string, backendDeps map[string]bool, out map[string]bool) {
	if entryPath == "" || backendDeps[entryPath] || out[entryPath] {
		return
	}
	out[entryPath] = true
	data, ok := b.Files[entryPath]
	if !ok {
		return
	}
	ext := strings.ToLower(path.Ext(entryPath))
	switch ext {
	case ".js", ".jsx", ".ts", ".tsx", ".mjs", ".cjs":
		for dep := range uiScriptDependencyFiles(b, entryPath) {
			if backendDeps[dep] || out[dep] {
				continue
			}
			depExt := strings.ToLower(path.Ext(dep))
			if depExt == ".html" || depExt == ".css" {
				collectUIEntryRefs(b, dep, backendDeps, out)
			} else {
				out[dep] = true
			}
		}
		return
	case ".html", ".css":
	default:
		return
	}
	dir := path.Dir(entryPath)
	text := string(data)
	for _, match := range uiLocalRefPattern.FindAllStringSubmatch(text, -1) {
		rawRef := ""
		for i := 1; i < len(match); i++ {
			if match[i] != "" {
				rawRef = match[i]
				break
			}
		}
		if rawRef == "" || strings.Contains(rawRef, "://") || strings.HasPrefix(rawRef, "/") || strings.HasPrefix(rawRef, "data:") || strings.HasPrefix(rawRef, "#") {
			continue
		}
		if q := strings.IndexAny(rawRef, "?#"); q >= 0 {
			rawRef = rawRef[:q]
		}
		if rawRef == "" {
			continue
		}
		resolved := path.Clean(path.Join(dir, rawRef))
		if validPath(resolved) && !backendDeps[resolved] {
			if _, exists := b.Files[resolved]; exists {
				collectUIEntryRefs(b, resolved, backendDeps, out)
			}
		}
	}
}

func uiOnlyFilesSet(b model.PluginBundle, backendDeps map[string]bool) map[string]bool {
	uiFiles := map[string]bool{}
	if b.Manifest.UI == nil {
		return uiFiles
	}
	for _, p := range b.Manifest.UI.Pages {
		if target := cmp.Or(p.Entry, p.Board); target != "" && !backendDeps[target] {
			collectUIEntryRefs(b, target, backendDeps, uiFiles)
		}
		for _, asset := range p.Assets {
			if !backendDeps[asset] {
				collectUIEntryRefs(b, asset, backendDeps, uiFiles)
			}
		}
	}
	for _, p := range b.Manifest.UI.Panels {
		if p.Entry != "" && !backendDeps[p.Entry] {
			collectUIEntryRefs(b, p.Entry, backendDeps, uiFiles)
		}
		for _, asset := range p.Assets {
			if !backendDeps[asset] {
				collectUIEntryRefs(b, asset, backendDeps, uiFiles)
			}
		}
	}
	return uiFiles
}

func nonUIManifestSignature(m model.PluginManifest) ([]byte, error) {
	stripped := m
	if stripped.UI != nil {
		stripped.UI = &model.PluginUI{Server: stripped.UI.Server}
	}
	stripped.Title = ""
	stripped.Description = ""
	stripped.Version = ""
	return json.Marshal(stripped, json.Deterministic(true))
}

func isLowRiskManifest(m model.PluginManifest) bool {
	risk := m.RiskLevel()
	return risk == model.PluginRiskDeclarative || risk == model.PluginRiskSandboxed
}

// AssessBundleChange classifies whether transitioning from oldRow/oldBundle to newBundle requires
// pre-write administrator confirmation (with session-wide approval forcibly disabled).
func AssessBundleChange(oldRow *model.PluginPackage, oldBundle *model.PluginBundle, newBundle model.PluginBundle) (morningtool.PluginApprovalAssessment, error) {
	scanRes := scanBundle(newBundle)
	newDigest := bundleDigest(newBundle)
	newCaps := ExtractCapabilities(newBundle, newDigest, scanRes, nil)
	capsJSON, err := json.Marshal(newCaps, json.Deterministic(true))
	if err != nil {
		return morningtool.PluginApprovalAssessment{}, err
	}
	var findingsJSON jsontext.Value
	if len(scanRes.Findings) > 0 {
		rawFindings, err := json.Marshal(scanRes.Findings, json.Deterministic(true))
		if err != nil {
			return morningtool.PluginApprovalAssessment{}, err
		}
		findingsJSON = jsontext.Value(rawFindings)
	}
	assessment := morningtool.PluginApprovalAssessment{
		Capabilities: jsontext.Value(capsJSON),
		Findings:     findingsJSON,
		ApprovedTargets: []model.ApprovedPluginTarget{{
			Name:         newBundle.Manifest.Name,
			Digest:       newDigest,
			Capabilities: jsontext.Value(capsJSON),
		}},
	}
	if newBundle.Manifest.HasPermission(model.PluginPermExec) {
		assessment.ExecWarning = model.PluginExecWarningMessage
	}

	var approved model.PluginApprovedCapabilities
	neverApproved := true
	if oldRow != nil {
		approved = decodeApprovedCapabilities(oldRow.ApprovedCapabilitiesJSON)
		neverApproved = oldRow.ApprovedBy == ""
	}

	if newBundle.Manifest.HasPermission(model.PluginPermExec) || (oldBundle != nil && oldBundle.Manifest.HasPermission(model.PluginPermExec)) {
		if oldBundle == nil || bundleDigest(*oldBundle) != newDigest {
			assessment.RequiresApproval = true
			assessment.DisableSessionAllow = true
			if assessment.ExecWarning == "" {
				assessment.ExecWarning = model.PluginExecWarningMessage
			}
			return assessment, nil
		}
	}

	if CapabilitiesExceed(newCaps, approved, neverApproved) {
		assessment.RequiresApproval = true
		assessment.DisableSessionAllow = true
		return assessment, nil
	}

	if !isLowRiskManifest(newBundle.Manifest) && oldBundle == nil {
		assessment.RequiresApproval = true
		assessment.DisableSessionAllow = true
		return assessment, nil
	}

	requireUIOnlyCheck := oldBundle != nil && (!isLowRiskManifest(newBundle.Manifest) ||
		(oldRow != nil && oldRow.EffectiveOrigin() == model.PluginOriginLocal))
	if requireUIOnlyCheck {
		oldSig, oldSigErr := nonUIManifestSignature(oldBundle.Manifest)
		newSig, newSigErr := nonUIManifestSignature(newBundle.Manifest)
		if oldSigErr != nil || newSigErr != nil || !bytes.Equal(oldSig, newSig) {
			assessment.RequiresApproval = true
			assessment.DisableSessionAllow = true
			return assessment, nil
		}
		oldDeps, oldDepErr := backendDependencyFiles(context.Background(), *oldBundle)
		newDeps, newDepErr := backendDependencyFiles(context.Background(), newBundle)
		if oldDepErr != nil || newDepErr != nil {
			assessment.RequiresApproval = true
			assessment.DisableSessionAllow = true
			return assessment, nil
		}
		combinedDeps := make(map[string]bool, len(oldDeps)+len(newDeps))
		for k := range oldDeps {
			combinedDeps[k] = true
		}
		for k := range newDeps {
			combinedDeps[k] = true
		}
		uiFiles := uiOnlyFilesSet(newBundle, combinedDeps)
		for k := range uiOnlyFilesSet(*oldBundle, combinedDeps) {
			uiFiles[k] = true
		}
		changed := map[string]bool{}
		for p, data := range newBundle.Files {
			if prev, ok := oldBundle.Files[p]; !ok || !bytes.Equal(prev, data) {
				changed[p] = true
			}
		}
		for p := range oldBundle.Files {
			if _, ok := newBundle.Files[p]; !ok {
				changed[p] = true
			}
		}
		for p := range changed {
			if combinedDeps[p] || !uiFiles[p] {
				assessment.RequiresApproval = true
				assessment.DisableSessionAllow = true
				return assessment, nil
			}
		}
	}

	return assessment, nil
}

func isZeroPrivilegeAuthoring(oldRow *model.PluginPackage, oldBundle *model.PluginBundle, candidate model.PluginBundle, assess morningtool.PluginApprovalAssessment) bool {
	if assess.RequiresApproval {
		return false
	}
	if !isLowRiskManifest(candidate.Manifest) {
		return false
	}
	if oldBundle != nil && !isLowRiskManifest(oldBundle.Manifest) {
		return false
	}
	if candidate.Manifest.EffectiveVisibility() != model.PluginVisibilityAdmin {
		return false
	}
	if oldRow != nil && oldRow.EffectiveOrigin() != model.PluginOriginLocal {
		return false
	}
	scanRes := scanBundle(candidate)
	if len(scanRes.Findings) > 0 || len(scanRes.Domains) > 0 {
		return false
	}
	return true
}

// AssessPluginToolApproval evaluates the resulting package for a plugin write tool call on the server
// so privileged changes always require confirmation (even in full_access mode) with session-wide approval disabled.
func (s *Service) AssessPluginToolApproval(ctx context.Context, toolID string, args jsontext.Value) (morningtool.PluginApprovalAssessment, error) {
	if !morningtool.IsPluginWriteTool(toolID) {
		return morningtool.PluginApprovalAssessment{}, nil
	}
	switch toolID {
	case "plugin.create":
		var createIn PluginCreateInput
		if len(args) > 0 {
			if err := json.Unmarshal(args, &createIn); err != nil {
				return morningtool.PluginApprovalAssessment{}, nil
			}
		}
		candidate, _, err := s.buildCreateCandidate(ctx, createIn)
		if err != nil {
			return morningtool.PluginApprovalAssessment{}, agenttool.Correctable(err)
		}
		if err := Validate(candidate); err != nil {
			return morningtool.PluginApprovalAssessment{}, agenttool.Correctable(err)
		}
		if err := validateBoardFiles(candidate); err != nil {
			return morningtool.PluginApprovalAssessment{}, agenttool.Correctable(err)
		}
		assess, err := AssessBundleChange(nil, nil, candidate)
		if err != nil {
			return morningtool.PluginApprovalAssessment{}, err
		}
		assess.ZeroPrivilegeAuthoring = isZeroPrivilegeAuthoring(nil, nil, candidate, assess)
		return assess, nil
	case "plugin.edit":
		var editIn PluginEditInput
		if len(args) > 0 {
			if err := json.Unmarshal(args, &editIn); err != nil {
				return morningtool.PluginApprovalAssessment{}, nil
			}
		}
		if editIn.Name == "" {
			return morningtool.PluginApprovalAssessment{}, nil
		}
		existing, err := s.packageRow(ctx, editIn.Name)
		if err != nil {
			return morningtool.PluginApprovalAssessment{}, nil
		}
		if existing.EffectiveOrigin() != model.PluginOriginLocal {
			return morningtool.PluginApprovalAssessment{}, errors.ErrPermissionDenied.Newf("Plugin %q has origin %q and cannot be edited directly; call plugin.fork first", existing.Name, existing.EffectiveOrigin())
		}
		oldBundle, diskDigest, err := s.readBundleWithDigest(existing)
		if err != nil {
			return morningtool.PluginApprovalAssessment{}, err
		}
		if editIn.IfMatchDigest != "" && editIn.IfMatchDigest != diskDigest {
			return morningtool.PluginApprovalAssessment{}, errors.ErrConflict.Newf("Plugin %q changed on disk (current digest: %s); call plugin.read and retry", existing.Name, diskDigest)
		}
		candidate, _, err := applyEditOpsInMemory(oldBundle, editIn.Ops)
		if err != nil {
			return morningtool.PluginApprovalAssessment{}, agenttool.Correctable(err)
		}
		if err := Validate(candidate); err != nil {
			return morningtool.PluginApprovalAssessment{}, agenttool.Correctable(err)
		}
		if err := validateBoardFiles(candidate); err != nil {
			return morningtool.PluginApprovalAssessment{}, agenttool.Correctable(err)
		}
		assess, err := AssessBundleChange(&existing, &oldBundle, candidate)
		if err != nil {
			return morningtool.PluginApprovalAssessment{}, err
		}
		assess.ZeroPrivilegeAuthoring = isZeroPrivilegeAuthoring(&existing, &oldBundle, candidate, assess)
		return assess, nil
	case "plugin.fork":
		var forkIn struct {
			Source  string `json:"source"`
			NewName string `json:"newName"`
		}
		if len(args) > 0 {
			if err := json.Unmarshal(args, &forkIn); err != nil {
				return morningtool.PluginApprovalAssessment{}, nil
			}
		}
		if forkIn.Source == "" || forkIn.NewName == "" {
			return morningtool.PluginApprovalAssessment{}, nil
		}
		srcRow, err := s.packageRow(ctx, forkIn.Source)
		if err != nil {
			return morningtool.PluginApprovalAssessment{}, nil
		}
		srcBundle, err := s.readBundleRaw(srcRow)
		if err != nil {
			return morningtool.PluginApprovalAssessment{}, err
		}
		candidate, _ := buildForkCandidate(srcRow, srcBundle, forkIn.NewName)
		if err := Validate(candidate); err != nil {
			return morningtool.PluginApprovalAssessment{}, agenttool.Correctable(err)
		}
		if err := validateBoardFiles(candidate); err != nil {
			return morningtool.PluginApprovalAssessment{}, agenttool.Correctable(err)
		}
		return AssessBundleChange(nil, nil, candidate)
	}
	var in pluginToolInput
	if len(args) > 0 {
		if err := json.Unmarshal(args, &in); err != nil {
			return morningtool.PluginApprovalAssessment{}, nil
		}
	}
	switch toolID {
	case "plugin.install":
		switch in.Op {
		case "validate":
			return morningtool.PluginApprovalAssessment{}, nil
		case "install":
			var candidate model.PluginBundle
			if in.Bundle != nil {
				candidate = *in.Bundle
			} else if in.Source != nil {
				resolved, _, err := s.sources.resolve(ctx, *in.Source)
				if err != nil {
					return morningtool.PluginApprovalAssessment{}, agenttool.Correctable(err)
				}
				candidate = resolved
			} else {
				return morningtool.PluginApprovalAssessment{}, nil
			}
			if err := Validate(candidate); err != nil {
				return morningtool.PluginApprovalAssessment{}, agenttool.Correctable(err)
			}
			if err := validateBoardFiles(candidate); err != nil {
				return morningtool.PluginApprovalAssessment{}, agenttool.Correctable(err)
			}
			var oldRow *model.PluginPackage
			var oldBundle *model.PluginBundle
			if existing, err := s.packageRow(ctx, candidate.Manifest.Name); err == nil {
				if existing.EffectiveOrigin() == model.PluginOriginInstalled {
					candSpec := ""
					if in.Source != nil {
						candSpec = *in.Source
					}
					if !sameCanonicalSource(existing.Source.Spec, candSpec) {
						return morningtool.PluginApprovalAssessment{}, errCrossSourceConflict
					}
				}
				oldRow = &existing
				if b, readErr := s.readBundleRaw(existing); readErr == nil {
					oldBundle = &b
				}
			}
			assess, err := AssessBundleChange(oldRow, oldBundle, candidate)
			if err != nil {
				return morningtool.PluginApprovalAssessment{}, err
			}
			if oldRow != nil && in.Source != nil && pinnedGitHubTagDigestChanged(*oldRow, *in.Source, bundleDigest(candidate)) {
				assess.RequiresApproval = true
				assess.DisableSessionAllow = true
			}
			return assess, nil
		case "dev":
			if in.Directory == "" {
				return morningtool.PluginApprovalAssessment{}, nil
			}
			absDir, err := filepath.Abs(in.Directory)
			if err != nil {
				return morningtool.PluginApprovalAssessment{}, agenttool.Correctable(err)
			}
			candidate, err := ReadDirectory(absDir)
			if err != nil {
				return morningtool.PluginApprovalAssessment{}, agenttool.Correctable(err)
			}
			if err := validateBoardFiles(candidate); err != nil {
				return morningtool.PluginApprovalAssessment{}, agenttool.Correctable(err)
			}
			var oldRow *model.PluginPackage
			var oldBundle *model.PluginBundle
			if existing, err := s.packageRow(ctx, candidate.Manifest.Name); err == nil {
				oldRow = &existing
				if b, readErr := s.readBundleRaw(existing); readErr == nil {
					oldBundle = &b
				}
			}
			return AssessBundleChange(oldRow, oldBundle, candidate)
		case "update":
			type batchPackageReview struct {
				Name         string         `json:"name"`
				Digest       string         `json:"digest"`
				ExecWarning  string         `json:"execWarning,omitempty"`
				Capabilities jsontext.Value `json:"capabilities"`
			}
			var allTargets []model.ApprovedPluginTarget
			var reviewPkgs []batchPackageReview
			var mergedFindings []scan.Finding
			var singleAssess morningtool.PluginApprovalAssessment
			anyRequiresApproval := false
			anyDisableSession := false
			execWarning := ""
			for _, name := range in.Names {
				existing, err := s.packageRow(ctx, name)
				if err != nil || existing.Source.Spec == "" {
					continue
				}
				candidate, _, err := s.sources.resolveWithOptionsSingle(ctx, existing.Source.Spec, resolveOptions{
					expectedName:           existing.Name,
					disallowBranchFallback: isReleaseSemverTag(existing.Source.Revision),
				})
				if err != nil {
					return morningtool.PluginApprovalAssessment{}, agenttool.Correctable(err)
				}
				if candidate.Manifest.Name != existing.Name {
					return morningtool.PluginApprovalAssessment{}, agenttool.Correctable(errSourceChanged)
				}
				if err := Validate(candidate); err != nil {
					return morningtool.PluginApprovalAssessment{}, agenttool.Correctable(err)
				}
				if err := validateBoardFiles(candidate); err != nil {
					return morningtool.PluginApprovalAssessment{}, agenttool.Correctable(err)
				}
				var oldBundle *model.PluginBundle
				if b, readErr := s.readBundleRaw(existing); readErr == nil {
					oldBundle = &b
				}
				assess, err := AssessBundleChange(&existing, oldBundle, candidate)
				if err != nil {
					return morningtool.PluginApprovalAssessment{}, err
				}
				allTargets = append(allTargets, assess.ApprovedTargets...)
				if assess.RequiresApproval {
					anyRequiresApproval = true
					if assess.DisableSessionAllow {
						anyDisableSession = true
					}
					if assess.ExecWarning != "" {
						execWarning = assess.ExecWarning
					}
					singleAssess = assess
					candDigest := ""
					if len(assess.ApprovedTargets) > 0 {
						candDigest = assess.ApprovedTargets[0].Digest
					}
					reviewPkgs = append(reviewPkgs, batchPackageReview{
						Name:         existing.Name,
						Digest:       candDigest,
						ExecWarning:  assess.ExecWarning,
						Capabilities: assess.Capabilities,
					})
					if len(assess.Findings) > 0 {
						var pkgFindings []scan.Finding
						if json.Unmarshal(assess.Findings, &pkgFindings) == nil {
							for _, f := range pkgFindings {
								if len(in.Names) > 1 {
									if f.File != "" {
										f.File = existing.Name + ":" + f.File
									}
									for i := range f.Locations {
										if f.Locations[i].File != "" {
											f.Locations[i].File = existing.Name + ":" + f.Locations[i].File
										}
									}
								}
								mergedFindings = append(mergedFindings, f)
							}
						}
					}
				}
			}
			if !anyRequiresApproval {
				return morningtool.PluginApprovalAssessment{
					ApprovedTargets: allTargets,
				}, nil
			}
			if len(in.Names) == 1 && len(reviewPkgs) == 1 {
				singleAssess.ApprovedTargets = allTargets
				return singleAssess, nil
			}
			batchCaps, err := json.Marshal(struct {
				Packages []batchPackageReview `json:"packages"`
			}{Packages: reviewPkgs}, json.Deterministic(true))
			if err != nil {
				return morningtool.PluginApprovalAssessment{}, err
			}
			var findingsRaw jsontext.Value
			if len(mergedFindings) > 0 {
				enc, err := json.Marshal(mergedFindings, json.Deterministic(true))
				if err != nil {
					return morningtool.PluginApprovalAssessment{}, err
				}
				findingsRaw = jsontext.Value(enc)
			}
			return morningtool.PluginApprovalAssessment{
				RequiresApproval:    true,
				DisableSessionAllow: anyDisableSession,
				ExecWarning:         execWarning,
				Capabilities:        jsontext.Value(batchCaps),
				Findings:            findingsRaw,
				ApprovedTargets:     allTargets,
			}, nil
		}
	case "plugin.configure":
		return morningtool.PluginApprovalAssessment{}, nil
	case "plugin.control":
		if in.Op == "enable" && in.Name != "" {
			if existing, err := s.packageRow(ctx, in.Name); err == nil {
				if candidate, readErr := s.readBundleRaw(existing); readErr == nil {
					return AssessBundleChange(&existing, nil, candidate)
				}
			}
		}
		if (in.Op == "disable" || in.Op == "uninstall") && in.Name != "" {
			if usage, err := s.InUse(ctx, in.Name); err == nil {
				encoded, encErr := json.Marshal(usage, json.Deterministic(true))
				if encErr != nil {
					return morningtool.PluginApprovalAssessment{}, encErr
				}
				hasActive := usage.ActiveAutomations > 0 || usage.ActiveBots > 0 || usage.ReferencingRules > 0 || usage.ReferencingChats > 0 || usage.PinnedPages > 0 || usage.AcceptedMounts > 0 || usage.OwnTables > 0
				return morningtool.PluginApprovalAssessment{
					RequiresApproval:    hasActive,
					DisableSessionAllow: hasActive,
					InUse:               jsontext.Value(encoded),
				}, nil
			}
		}
		return morningtool.PluginApprovalAssessment{}, nil
	}
	return morningtool.PluginApprovalAssessment{}, nil
}

func isAgentOriginatedCall(ctx context.Context, access morningtool.Access) bool {
	if access.ChatSessionID != "" || access.ChatMessageID != "" ||
		access.RunID != "" || access.ParentRunID != "" || access.AutomationID != "" {
		return true
	}
	if morningtool.RunPolicyFrom(ctx) != nil || runtime.InHook(ctx) || morningtool.InPluginFunction(ctx) {
		return true
	}
	if agent.EntryIDFrom(ctx) != "" {
		return true
	}
	caller := model.ToolCallerFrom(ctx)
	return caller.Kind == "script_call"
}

// checkPluginWriteCaller enforces the caller-source split guard (M7):
// Direct CLI/HTTP admin calls pass through; Agent-originated calls must come from an
// interactive management Chat turn (not background Runs, hooks, plugin functions, or Bot-scoped policies).
func checkPluginWriteCaller(ctx context.Context, access morningtool.Access) error {
	if !isAgentOriginatedCall(ctx, access) {
		return nil
	}
	if access.ChatSessionID == "" || access.ChatMessageID == "" ||
		runtime.InHook(ctx) || morningtool.InPluginFunction(ctx) ||
		morningtool.RunPolicyFrom(ctx) != nil ||
		access.RunID != "" || access.ParentRunID != "" {
		return agenttool.Deny("Plugin write tools are only permitted from interactive administrator Chat turns, not background runs, hooks, or plugin functions")
	}
	return nil
}

// readBundleRaw reads the package's current files from disk without enforcing approval checks,
// used during pre-write assessment and host UI approval.
func (s *Service) readBundleRaw(row model.PluginPackage) (model.PluginBundle, error) {
	b, _, err := s.readBundleWithDigest(row)
	return b, err
}

// Approve confirms a package's current capabilities in the host UI, persisting approved_by and
// approved_capabilities_json and optionally enabling the package.
func (s *Service) Approve(ctx context.Context, name, expectedDigest string, enable bool) (model.PluginApprovalResult, error) {
	return s.ApproveWithOptions(ctx, name, model.PluginApproveOptions{
		ExpectedDigest: expectedDigest,
		Enable:         &enable,
	})
}

// ApproveWithOptions confirms either the currently installed/live package or an escalated candidate
// from its tracked source (pinned by expectedDigest or applySourceUpdate=true), publishing the
// approved candidate atomically when updating from source.
func (s *Service) ApproveWithOptions(ctx context.Context, name string, opts model.PluginApproveOptions) (model.PluginApprovalResult, error) {
	ctx, err := s.manager(ctx)
	if err != nil {
		return model.PluginApprovalResult{}, err
	}
	principal := auth.FromContext(ctx)
	approver := auth.LocalAdmin
	if principal != nil && principal.Subject != "" {
		approver = principal.Subject
	}
	if existing, lookupErr := s.packageRow(ctx, name); lookupErr == nil && existing.Source.Spec != "" {
		_, diskDigest, diskErr := s.readBundleWithDigest(existing)
		shouldUpdateSource := opts.ApplySourceUpdate || (opts.ExpectedDigest != "" && (diskErr != nil || opts.ExpectedDigest != diskDigest))
		if shouldUpdateSource {
			return s.approveSourceUpdate(ctx, existing, approver, opts)
		}
	}
	enable := true
	if opts.Enable != nil {
		enable = *opts.Enable
	}
	var published *model.PluginChanged
	var publishedVis string
	var publishedAt time.Time
	defer func() {
		if published != nil {
			s.publishChanged(ctx, *published, publishedVis, publishedAt)
		}
	}()
	s.transitions.Lock()
	defer s.transitions.Unlock()
	if err := s.recoverPackages(ctx); err != nil {
		return model.PluginApprovalResult{}, err
	}
	active, reserved, _, err := s.builtins()
	if err != nil {
		return model.PluginApprovalResult{}, err
	}
	row, err := s.packageRow(ctx, name)
	if err != nil {
		return model.PluginApprovalResult{}, err
	}
	b, digest, err := s.readBundleWithDigest(row)
	if err != nil {
		return model.PluginApprovalResult{}, err
	}
	if b.Manifest.Name != row.Name {
		return model.PluginApprovalResult{}, errors.ErrConflict.New("Directory manifest name does not match plugin name: " + row.Name)
	}
	if opts.ExpectedDigest != "" && opts.ExpectedDigest != digest {
		return model.PluginApprovalResult{}, errors.ErrConflict.New("Plugin content changed since review; inspect again before approving")
	}
	if err := s.validatePackage(ctx, b, row.PoolNodeID); err != nil {
		return model.PluginApprovalResult{}, err
	}
	if !row.Builtin {
		if err := checkBuiltinFunctionConflicts(b.Manifest, active); err != nil {
			return model.PluginApprovalResult{}, err
		}
	}
	var handlers map[string]model.PluginUIServerHandler
	if b.Manifest.HasServer() {
		res, bErr := bundleBackend(ctx, b)
		if bErr != nil {
			return model.PluginApprovalResult{}, bErr
		}
		handlers = res.serverHandlers
	}
	scanRes := scanBundle(b)
	caps := ExtractCapabilities(b, digest, scanRes, handlers)
	capsJSON, err := sqltype.EncodeJSON(caps)
	if err != nil {
		return model.PluginApprovalResult{}, err
	}
	manifestJSON, err := sqltype.EncodeJSON(b.Manifest)
	if err != nil {
		return model.PluginApprovalResult{}, err
	}
	now := sqltype.NormalizeTime(time.Now())
	nextEpoch := row.Epoch
	if enable && !row.Enabled {
		nextEpoch = uuid.NewV7().String()
	}
	wasEnabled := row.Enabled
	row.Enabled = enable
	row.Epoch = nextEpoch
	row.Manifest = manifestJSON
	row.Digest = digest
	row.ApprovedBy = approver
	row.ApprovedCapabilitiesJSON = capsJSON
	row.UpdatedAt = now

	releasePkg, err := s.acquirePackageLock(ctx, row.Name)
	if err != nil {
		return model.PluginApprovalResult{}, err
	}
	defer releasePkg()

	if enable && !row.Builtin && row.PoolNodeID == "" {
		if err := s.savePackageWithSideEffects(ctx, row, b, true, true, false); err != nil {
			return model.PluginApprovalResult{}, err
		}
	} else {
		var stopped []<-chan struct{}
		if !enable && wasEnabled {
			stopped = s.cancelPackageWork(row.Name, errors.ErrUnavailable.New("Plugin was disabled or uninstalled"))
		}
		var botStops []db.BotDisableTxResult
		writeTx := func(tx *db.WorkspaceTx) error {
			persisted, pErr := tx.PluginPackage(row.Name)
			if pErr != nil {
				return pErr
			}
			var prevSchema jsontext.Value
			if prevManifest, decErr := persisted.Manifest.Decode[model.PluginManifest](); decErr == nil {
				prevSchema = prevManifest.ConfigSchema
			}
			nextUserConfig, nextSecretKeys, secretsChanged, recErr := reconcileSecretKeys(prevSchema, b.Manifest.ConfigSchema, persisted.UserConfig, persisted.SecretKeysJSON)
			if recErr != nil {
				return recErr
			}
			if !enable {
				if err := tx.StopAllPluginServices(row.Name, now); err != nil {
					return err
				}
				if err := tx.CancelPluginWork(row.Name); err != nil {
					return err
				}
				if err := tx.CancelPluginAutomationLanes(row.Name); err != nil {
					return err
				}
				if err := tx.SuspendPluginAutomationsTx(row.Name, now); err != nil {
					return err
				}
				var suspStops []db.BotDisableTxResult
				suspStops, err = tx.SuspendPluginBotsTx(row.Name, now)
				if err != nil {
					return err
				}
				botStops = append(botStops, suspStops...)
			}
			if err := tx.SavePlugin(row, b, reserved); err != nil {
				return err
			}
			if err := tx.SavePluginApproval(row.Name, approver, capsJSON, manifestJSON, digest, nextEpoch, enable); err != nil {
				return err
			}
			if enable && b.Manifest.HasPermission(model.PluginPermExec) {
				if err := tx.RefreshRunningPluginServicesDigest(row.Name, digest, now); err != nil {
					return err
				}
			} else if !b.Manifest.HasPermission(model.PluginPermExec) {
				if err := tx.StopAllPluginServices(row.Name, now); err != nil {
					return err
				}
			}
			if secretsChanged {
				if err := tx.SavePluginSecretState(row.Name, nextUserConfig, nextSecretKeys); err != nil {
					return err
				}
			}
			var syncStops []db.BotDisableTxResult
			syncStops, err = syncPluginAutomationBundleTx(tx, row.Name, b, now, enable, enable && !wasEnabled)
			botStops = append(botStops, syncStops...)
			return err
		}
		if enable && len(b.Manifest.Templates) > 0 {
			err = s.publishTemplates(ctx, b, row.PoolNodeID, false, func(tx *db.WorkspaceTx, pool base.WorkspaceNodeID) error {
				row.PoolNodeID = pool
				return writeTx(tx)
			})
		} else {
			err = s.store.WorkspaceWrite(ctx, writeTx)
		}
		if err != nil {
			return model.PluginApprovalResult{}, err
		}
		for _, done := range stopped {
			<-done
		}
		s.finishBotStopCascade(ctx, botStops)
	}

	s.evictBundle(row.Name)
	if !enable || !b.Manifest.HasPermission(model.PluginPermExec) {
		s.mu.Lock()
		_, svcDones := s.stopPackageServicesLocked(row.Name, false)
		s.markPackageServicesDesiredStoppedLocked(row.Name)
		s.mu.Unlock()
		for _, done := range svcDones {
			<-done
		}
	} else {
		s.resumeManagedServicesForPackage(ctx, row.Name)
	}
	published = &model.PluginChanged{Name: row.Name, Enabled: row.Enabled, Digest: row.Digest}
	publishedVis = row.EffectiveVisibility(b.Manifest)
	publishedAt = now
	result := model.PluginApprovalResult{
		Name:         row.Name,
		Origin:       row.EffectiveOrigin(),
		Digest:       row.Digest,
		Enabled:      row.Enabled,
		ApprovedBy:   approver,
		Capabilities: caps,
		Findings:     scanRes.Findings,
	}
	if b.Manifest.HasPermission(model.PluginPermExec) {
		result.ExecWarning = model.PluginExecWarningMessage
	}
	return result, nil
}

func (s *Service) approveSourceUpdate(ctx context.Context, existing model.PluginPackage, approver string, opts model.PluginApproveOptions) (model.PluginApprovalResult, error) {
	bundle, source, err := s.sources.resolveWithOptionsSingle(ctx, existing.Source.Spec, resolveOptions{
		expectedName:           existing.Name,
		disallowBranchFallback: isReleaseSemverTag(existing.Source.Revision),
		allowSourceFallback:    opts.ExpectedDigest != "",
	})
	if err != nil {
		return model.PluginApprovalResult{}, err
	}
	if bundle.Manifest.Name != existing.Name {
		return model.PluginApprovalResult{}, errSourceChanged
	}
	candDigest := bundleDigest(bundle)
	if opts.ExpectedDigest != "" && opts.ExpectedDigest != candDigest {
		return model.PluginApprovalResult{}, errors.ErrConflict.New("Plugin source content changed since review; inspect again before approving")
	}
	scanRes := scanBundle(bundle)
	caps := ExtractCapabilities(bundle, candDigest, scanRes, nil)
	capsBytes, err := json.Marshal(caps, json.Deterministic(true))
	if err != nil {
		return model.PluginApprovalResult{}, err
	}
	approvedCtx := morningtool.WithHostApprovedPluginTargets(ctx, approver, []model.ApprovedPluginTarget{{
		Name:         existing.Name,
		Digest:       candDigest,
		Capabilities: jsontext.Value(capsBytes),
	}})
	if _, err := s.install(approvedCtx, bundle, "", source, &existing); err != nil {
		return model.PluginApprovalResult{}, err
	}
	s.checkMu.Lock()
	delete(s.checks, existing.Name)
	s.checkMu.Unlock()
	if opts.Enable != nil {
		if err := s.SetEnabled(approvedCtx, existing.Name, *opts.Enable); err != nil {
			return model.PluginApprovalResult{}, err
		}
	}
	updated, err := s.packageRow(ctx, existing.Name)
	if err != nil {
		return model.PluginApprovalResult{}, err
	}
	result := model.PluginApprovalResult{
		Name:         updated.Name,
		Origin:       updated.EffectiveOrigin(),
		Digest:       updated.Digest,
		Enabled:      updated.Enabled,
		ApprovedBy:   approver,
		Capabilities: caps,
		Findings:     scanRes.Findings,
	}
	if bundle.Manifest.HasPermission(model.PluginPermExec) {
		result.ExecWarning = model.PluginExecWarningMessage
	}
	return result, nil
}
