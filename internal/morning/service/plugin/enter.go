package plugin

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"fmt"
	"strings"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/errors"
)

type pluginScopeContextKey struct{}

type activePluginScope struct {
	pkg              string
	epoch            string
	ownPerms         model.PluginPermissionSet
	effectivePerms   model.PluginPermissionSet
	outerPkg         string
	outerPerms       model.PluginPermissionSet
	slotWritable     bool
	readOnly         bool
	viewerNonAdmin   bool
	agentRule        bool
	templateTableIDs map[base.LibraryNodeID]bool
	secretValues     []string
}

func activePluginScopeFrom(ctx context.Context) *activePluginScope {
	scope, _ := ctx.Value(pluginScopeContextKey{}).(*activePluginScope)
	return scope
}

type enterPluginOptions struct {
	hook             bool
	agentRule        bool
	readOnly         bool
	viewerNonAdmin   bool
	expectedEpoch    string
	surface          string
	entry            functionEntry
	extraCheck       morningtool.CallGuard
	preserveSlotView *model.ViewScope
}

type enteredPlugin struct {
	ctx              context.Context
	release          func()
	call             *activeCall
	row              model.PluginPackage
	cached           *cachedBundle
	effectiveConfig  jsontext.Value
	auditConfig      jsontext.Value
	publicAgentCfg   jsontext.Value
	secretValues     []string
	effectivePerms   model.PluginPermissionSet
	templateTableIDs map[base.LibraryNodeID]bool
}

// EnterPlugin is the single authoritative entry point into a plugin's execution scope (SPEC 2.2B).
// It verifies enablement and capability approval, derives runtime permissions from the admitted manifest,
// installs the unified ViewScope, permission CallGuard, execScope, and config/secrets, and registers the
// in-flight call in s.active[pkg]. Callers must invoke release() when finished.
func (s *Service) EnterPlugin(ctx context.Context, pkg string) (context.Context, func(), error) {
	entered, err := s.enterPlugin(ctx, pkg, enterPluginOptions{surface: actionSurface})
	if err != nil {
		return ctx, func() {}, err
	}
	return entered.ctx, entered.release, nil
}

// EnterPluginAgent enters a plugin's execution scope for a plugin-owned agent automation rule,
// also returning the sanitized non-secret projected config JSON to append as [plugin config].
func (s *Service) EnterPluginAgent(ctx context.Context, pkg string) (context.Context, string, func(), error) {
	entered, err := s.enterPlugin(ctx, pkg, enterPluginOptions{surface: actionSurface, agentRule: true})
	if err != nil {
		return ctx, "", func() {}, err
	}
	if err := morningtool.CheckCall(entered.ctx, "llm.generate", true); err != nil {
		entered.release()
		return ctx, "", func() {}, err
	}
	cfgText := ""
	if len(entered.publicAgentCfg) > 0 && string(entered.publicAgentCfg) != "{}" {
		cfgText = string(entered.publicAgentCfg)
	}
	return entered.ctx, cfgText, entered.release, nil
}

func (s *Service) enterPlugin(ctx context.Context, pkg string, opts enterPluginOptions) (*enteredPlugin, error) {
	var outer *activePluginScope
	existingVS := opts.preserveSlotView
	if existingVS == nil {
		existingVS = model.ViewScopeFromContext(ctx)
	}
	if opts.hook {
		ctx = morningtool.WithoutPluginCallGuard(ctx)
		ctx = model.WithoutViewScope(ctx)
		ctx = context.WithValue(ctx, pluginScopeContextKey{}, nil)
		ctx = context.WithValue(ctx, execKey{}, execScope{})
		existingVS = nil
	} else {
		outer = activePluginScopeFrom(ctx)
	}

	admitted, err := s.admitCall(ctx, pkg, opts.hook)
	if err != nil {
		return nil, err
	}
	released := false
	release := func() {
		if !released {
			released = true
			admitted.release()
		}
	}

	admittedCtx := admitted.ctx
	row, cached, err := s.loadBundleEntry(admittedCtx, pkg, opts.entry, admitted.cached, admitted.gen)
	if err != nil {
		release()
		return nil, err
	}
	if opts.expectedEpoch != "" && row.Epoch != opts.expectedEpoch {
		release()
		return nil, errors.ErrUnavailable.New("Accepted plugin lifecycle is no longer active")
	}

	manifest := cached.bundle.Manifest
	ownPerms := manifest.PermissionSet()
	effectivePerms := model.ClonePermissionSet(ownPerms)
	slotWritable := !opts.readOnly
	var slotScope model.ViewSlotScope
	if existingVS != nil {
		if existingVS.Kind == model.ViewScopeKindPlugin && existingVS.ID == pkg {
			slotScope = existingVS.SlotScope
		}
		if !existingVS.SlotWritable() {
			slotWritable = false
		}
	}
	var outerPkg string
	var outerPerms model.PluginPermissionSet
	if outer != nil && outer.pkg != "" {
		if outer.pkg != pkg {
			outerPkg = outer.pkg
			outerPerms = outer.effectivePerms
		} else {
			outerPkg = outer.outerPkg
			outerPerms = outer.outerPerms
		}
		effectivePerms = outer.effectivePerms.Intersect(ownPerms)
		slotWritable = slotWritable && outer.slotWritable
	}
	if !slotWritable {
		slotScope.HasWrite = true
		slotScope.Writable = false
	}

	templateTableIDs := map[base.LibraryNodeID]bool{}
	if s.store != nil {
		if tErr := s.store.LibraryRead(admittedCtx, func(tx *db.LibraryTx) error {
			bindings, bErr := tx.PluginTemplates(pkg, "")
			if bErr != nil {
				return bErr
			}
			for _, tb := range bindings {
				if tb.TableNodeID != "" {
					templateTableIDs[tb.TableNodeID] = true
				}
			}
			return nil
		}); tErr != nil {
			release()
			return nil, admittedCause(admittedCtx, tErr)
		}
	}

	sensitive := mergedSensitiveKeys(row, manifest.ConfigSchema)
	effectiveCfg, err := effectiveConfigProjected(manifest.ConfigSchema, manifest.Config, row.UserConfig, sensitive)
	if err != nil {
		release()
		return nil, err
	}
	var auditCfg jsontext.Value
	var secretValues []string
	if len(sensitive) > 0 {
		auditCfg, err = redactConfigForAudit(effectiveCfg, sensitive)
		if err != nil {
			release()
			return nil, err
		}
		secretValues, err = sensitiveConfigValues(effectiveCfg, sensitive)
		if err != nil {
			release()
			return nil, err
		}
	}
	publicAgentCfg, err := stripSensitiveConfigKeys(effectiveCfg, sensitive)
	if err != nil {
		release()
		return nil, err
	}

	principal := auth.FromContext(admittedCtx)
	if principal == nil {
		if adminCtx, _, aErr := s.adminContext(admittedCtx); aErr == nil {
			admittedCtx = adminCtx
			principal = auth.FromContext(admittedCtx)
		}
	}

	rowCopy := row
	manifestCopy := manifest
	vs := &model.ViewScope{
		Kind:             model.ViewScopeKindPlugin,
		ID:               pkg,
		Principal:        principal,
		SlotScope:        slotScope,
		PackageRow:       &rowCopy,
		Manifest:         &manifestCopy,
		Permissions:      effectivePerms,
		TemplateTableIDs: templateTableIDs,
	}

	pScope := &activePluginScope{
		pkg:              pkg,
		epoch:            row.Epoch,
		ownPerms:         ownPerms,
		effectivePerms:   effectivePerms,
		outerPkg:         outerPkg,
		outerPerms:       outerPerms,
		slotWritable:     slotWritable,
		readOnly:         opts.readOnly || !slotWritable,
		viewerNonAdmin:   opts.viewerNonAdmin,
		agentRule:        opts.agentRule,
		templateTableIDs: templateTableIDs,
		secretValues:     secretValues,
	}

	pluginCtx := model.WithViewScope(admittedCtx, vs)
	pluginCtx = context.WithValue(pluginCtx, pluginScopeContextKey{}, pScope)
	pluginCtx = morningtool.WithPluginCallGuard(pluginCtx, s.newPluginPermissionGuard(pScope, opts.surface, opts.extraCheck))
	if !opts.hook {
		pluginCtx = morningtool.WithPluginFunctionContext(pluginCtx)
		execAllowed := !row.Builtin && effectivePerms.Has(model.PluginPermExec) && (principal == nil || principal.IsAdmin())
		pluginCtx = context.WithValue(pluginCtx, execKey{}, execScope{
			name:        row.Name,
			directory:   s.packageDirectory(row),
			digest:      cmp.Or(cached.digest, row.Digest),
			execAllowed: execAllowed,
		})
	} else {
		pluginCtx = context.WithValue(pluginCtx, execKey{}, execScope{name: row.Name})
	}

	return &enteredPlugin{
		ctx:              pluginCtx,
		release:          release,
		call:             admitted.call,
		row:              row,
		cached:           cached,
		effectiveConfig:  effectiveCfg,
		auditConfig:      auditCfg,
		publicAgentCfg:   publicAgentCfg,
		secretValues:     secretValues,
		effectivePerms:   effectivePerms,
		templateTableIDs: templateTableIDs,
	}, nil
}

func (s *Service) newPluginPermissionGuard(scope *activePluginScope, surface string, extra morningtool.CallGuard) morningtool.CallGuard {
	return func(ctx context.Context, op string, opReadOnly bool) error {
		if cause := context.Cause(ctx); cause != nil {
			return cause
		}
		if err := s.checkActiveEpoch(ctx, scope.pkg, scope.epoch, surface); err != nil {
			return err
		}
		if extra != nil {
			if err := extra(ctx, op, opReadOnly); err != nil {
				return err
			}
		}
		if scope.viewerNonAdmin && !opReadOnly {
			if !strings.HasPrefix(op, "kv.") {
				return agenttool.Deny("Non-admin viewerCallable handler cannot perform write operations")
			}
		}
		if scope.readOnly && !opReadOnly {
			return agenttool.Deny("Read-only plugin entry cannot perform write operations")
		}
		return checkPluginOperationPermission(ctx, scope, op, opReadOnly)
	}
}

func missingPermissionError(scope *activePluginScope, perm, op string) error {
	if scope.outerPkg != "" {
		outerHas := scope.outerPerms.Has(perm)
		ownHas := scope.ownPerms.Has(perm)
		switch {
		case !outerHas && !ownHas:
			return agenttool.Deny(fmt.Sprintf("Operation %q requires permission %q (missing from both calling plugin %q and target plugin %q)", op, perm, scope.outerPkg, scope.pkg))
		case !outerHas:
			return agenttool.Deny(fmt.Sprintf("Operation %q requires permission %q (missing from calling plugin %q during cross-plugin call to %q)", op, perm, scope.outerPkg, scope.pkg))
		case !ownHas:
			return agenttool.Deny(fmt.Sprintf("Operation %q requires permission %q (missing from target plugin %q)", op, perm, scope.pkg))
		}
	}
	return agenttool.Deny(fmt.Sprintf("Plugin %q requires permission %q to call %q", scope.pkg, perm, op))
}

func requirePluginPerm(scope *activePluginScope, op string, perms ...string) error {
	for _, perm := range perms {
		if !scope.effectivePerms.Has(perm) {
			return missingPermissionError(scope, perm, op)
		}
	}
	return nil
}

// checkPluginOperationPermission enforces the 12-permission matrix from SPEC 2.2A.
// All denials return agenttool.Deny(...) so scripts can try/catch without triggering State.stop.
func checkPluginOperationPermission(ctx context.Context, scope *activePluginScope, op string, opReadOnly bool) error {
	switch op {
	case "search", "call", "execute", "table.outputSchema", "views.post", "run.start":
		return nil
	}
	if strings.HasPrefix(op, "text.") || strings.HasPrefix(op, "schema.") || strings.HasPrefix(op, "kv.") {
		return nil
	}
	if strings.HasPrefix(op, scope.pkg+".") {
		return nil
	}
	if model.PluginToolName(op) {
		return nil
	}

	switch op {
	case "http.fetch":
		return requirePluginPerm(scope, op, model.PluginPermNet)
	case "events.list":
		return requirePluginPerm(scope, op, model.PluginPermEventsRead)
	case "events.emit":
		return requirePluginPerm(scope, op, model.PluginPermEventsWrite)
	case "system.notify":
		return requirePluginPerm(scope, op, model.PluginPermNotify)
	case "llm.generate", "agent.run", "bot.ask":
		if p := auth.FromContext(ctx); p != nil && !p.IsAdmin() {
			return agenttool.Deny(fmt.Sprintf("Operation %q requires administrator privileges", op))
		}
		return requirePluginPerm(scope, op, model.PluginPermLLM)
	case "exec.start", "exec.wait", "exec.kill", "exec.list", "exec.startService", "exec.stopService", "exec.listServices":
		if p := auth.FromContext(ctx); p != nil && !p.IsAdmin() {
			return agenttool.Deny(fmt.Sprintf("Operation %q requires administrator privileges", op))
		}
		return requirePluginPerm(scope, op, model.PluginPermExec)
	}

	domain, _, hasDot := strings.Cut(op, ".")
	if !hasDot {
		return agenttool.Deny(fmt.Sprintf("Plugin %q is not permitted to call %q", scope.pkg, op))
	}

	switch domain {
	case "doc", "file":
		if opReadOnly {
			return requirePluginPerm(scope, op, model.PluginPermLibraryRead)
		}
		return requirePluginPerm(scope, op, model.PluginPermLibraryWrite)
	case "table":
		if op == "table.create" {
			return requirePluginPerm(scope, op, model.PluginPermLibraryWrite)
		}
		if opReadOnly {
			if scope.effectivePerms.Has(model.PluginPermLibraryRead) || len(scope.templateTableIDs) > 0 {
				return nil
			}
			return missingPermissionError(scope, model.PluginPermLibraryRead, op)
		}
		if scope.effectivePerms.Has(model.PluginPermLibraryWrite) || len(scope.templateTableIDs) > 0 {
			return nil
		}
		return missingPermissionError(scope, model.PluginPermLibraryWrite, op)
	case "channel", "message", "inbox", "outbox":
		if opReadOnly {
			return requirePluginPerm(scope, op, model.PluginPermChannelsRead)
		}
		return requirePluginPerm(scope, op, model.PluginPermChannelsWrite)
	case "identity", "directory", "person":
		if opReadOnly {
			if err := requirePluginPerm(scope, op, model.PluginPermPeopleRead); err != nil {
				return err
			}
			if op == "identity.messages" || op == "identity.content" {
				return requirePluginPerm(scope, op, model.PluginPermChannelsRead)
			}
			return nil
		}
		return requirePluginPerm(scope, op, model.PluginPermPeopleWrite)
	case "analyze":
		if p := auth.FromContext(ctx); p != nil && !p.IsAdmin() {
			return agenttool.Deny(fmt.Sprintf("Operation %q requires administrator privileges", op))
		}
		return requirePluginPerm(scope, op, model.PluginPermLLM, model.PluginPermChannelsRead)
	default:
		return agenttool.Deny(fmt.Sprintf("Plugin %q is not permitted to access management domain %q (%q)", scope.pkg, domain, op))
	}
}
