package plugin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"maps"
	"os"
	stdruntime "runtime"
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
	runtime "github.com/vibeidle/morning/internal/script"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// cancelPackageWork invalidates views, cancels non-hook calls, and initiates stopping running jobs and managed services for pkg.
func (s *Service) cancelPackageWork(pkg string, cause error) []<-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, call := range s.active[pkg] {
		if !call.hook {
			call.cancel(cause)
		}
	}
	done := s.stopJobs(pkg)
	_, svcDone := s.stopPackageServicesLocked(pkg, false)
	return append(done, svcDone...)
}

// Accept validates arguments and binds declared workspace parameters before an execution is queued.
func (s *Service) Accept(ctx context.Context, name string, args jsontext.Value) (model.PluginSnapshot, error) {
	return s.accept(ctx, name, args, catalogSurface)
}

func (s *Service) AcceptAction(ctx context.Context, name string, args jsontext.Value, saved ...model.PluginActionBindings) (model.PluginSnapshot, error) {
	return s.accept(ctx, name, args, actionSurface, saved...)
}

func (s *Service) accept(ctx context.Context, name string, args jsontext.Value, surface string, saved ...model.PluginActionBindings) (model.PluginSnapshot, error) {
	selected, bundle, err := s.resolveBundle(ctx, name, surface)
	if err != nil {
		return model.PluginSnapshot{}, err
	}
	var snapshot model.PluginSnapshot
	if err := json.Unmarshal(selected.Config, &snapshot); err != nil {
		return snapshot, err
	}
	requiresPool := len(bundle.Manifest.Templates) > 0 || snapshot.Pool.NodeID != ""
	if surface == actionSurface {
		if len(saved) > 0 {
			pool := snapshot.Pool
			snapshot.Bindings = saved[0].Bindings
			snapshot.CallerSelectors = saved[0].CallerSelectors
			snapshot.Pool = saved[0].Pool
			if snapshot.Pool.NodeID == "" {
				snapshot.Pool = pool
			}
		}
		return s.prepareBinding(ctx, snapshot, args, admitSavedAction, nil, requiresPool)
	}
	return s.bind(ctx, snapshot, args, requiresPool)
}

func (s *Service) BindAction(ctx context.Context, name string, args jsontext.Value, previous ...*model.BoundAutomationAction) (model.PluginSnapshot, error) {
	selected, bundle, err := s.resolveBundle(ctx, name, actionSurface)
	if err != nil {
		return model.PluginSnapshot{}, err
	}
	snapshot, err := functionSnapshot(selected)
	if err != nil {
		return snapshot, err
	}
	var prior *model.BoundAutomationAction
	if len(previous) > 0 {
		prior = previous[0]
	}
	requiresPool := len(bundle.Manifest.Templates) > 0 || snapshot.Pool.NodeID != ""
	return s.prepareBinding(ctx, snapshot, args, saveActionInput, prior, requiresPool)
}

func (s *Service) bind(ctx context.Context, snapshot model.PluginSnapshot, args jsontext.Value, requiresPool bool) (model.PluginSnapshot, error) {
	return s.prepareBinding(ctx, snapshot, args, bindCallInput, nil, requiresPool)
}

type bindingMode uint8

const (
	bindCallInput bindingMode = iota
	saveActionInput
	admitSavedAction
)

func (s *Service) runtimeAccessContext(ctx context.Context, surface string) (context.Context, morningtool.Access, bool, error) {
	if surface == viewSurface {
		if p := auth.FromContext(ctx); p != nil && !p.IsAdmin() {
			if !p.CanViewWorkspacePlugins() {
				return ctx, morningtool.Access{}, false, errors.ErrPermissionDenied
			}
			return ctx, morningtool.Access{Subject: p.Subject}, true, nil
		}
	}
	ctx, access, err := s.adminContext(ctx)
	return ctx, access, false, err
}

func (s *Service) prepareBinding(ctx context.Context, snapshot model.PluginSnapshot, args jsontext.Value, mode bindingMode, previous *model.BoundAutomationAction, requiresPool bool) (model.PluginSnapshot, error) {
	ctx, access, _, err := s.runtimeAccessContext(ctx, snapshot.Surface)
	if err != nil {
		return snapshot, err
	}
	if len(args) == 0 {
		args = jsontext.Value(`{}`)
	}
	var values map[string]jsontext.Value
	if err := json.Unmarshal(args, &values); err != nil || values == nil {
		return snapshot, agenttool.Correctable(errors.ErrInvalidArgument.New("Tool arguments must be an object"))
	}
	edit, err := retainActionInput(&snapshot, values, previous)
	if err != nil {
		return snapshot, err
	}
	directories := snapshot.Tool.OutputDirectories()
	hostDirectories := access.ChatSessionID != "" && len(directories) > 0
	if hostDirectories {
		for _, name := range directories {
			if _, provided := values[name]; provided {
				return snapshot, agenttool.Correctable(errors.ErrInvalidArgument.Newf("Omit parameter %s: Chat supplies the output directory", name))
			}
		}
	}
	needPool := requiresPool || hostDirectories || snapshot.Pool.NodeID != ""
	err = s.store.WorkspaceSnapshot(ctx, func(w *db.WorkspaceTx) error {
		if needPool {
			if snapshot.Pool.NodeID == "" {
				return ErrTargetMissing
			}
			node, err := w.Node(model.WorkspaceTarget{Ref: &snapshot.Pool})
			if err != nil {
				return missingTarget(err)
			}
			if node.Kind != "directory" {
				return errors.ErrInvalidArgument.New("Package pool must be a directory")
			}
			path, err := w.Path(node)
			if err != nil {
				return err
			}
			snapshot.Pool = model.WorkspaceBinding{NodeID: node.ID, AdmissionPath: path}
			snapshot.Templates, err = installedTemplates(w, snapshot.Package, node.ID)
			if err != nil {
				return err
			}
			if hostDirectories {
				ref, err := json.Marshal(model.WorkspaceTarget{Ref: &snapshot.Pool})
				if err != nil {
					return err
				}
				for _, name := range directories {
					values[name] = ref
				}
			}
		} else {
			snapshot.Pool = model.WorkspaceBinding{}
			snapshot.Templates = nil
		}
		caller := maps.Clone(values)
		maps.Copy(caller, snapshot.CallerSelectors)
		if err := bindTargets(w, &snapshot, values, mode == admitSavedAction, edit); err != nil {
			return err
		}
		if err := validateInputs(snapshot.Tool, caller); err != nil {
			return agenttool.Correctable(err)
		}
		maps.DeleteFunc(caller, func(name string, raw jsontext.Value) bool { return bytes.Equal(raw, values[name]) })
		snapshot.CallerSelectors = caller
		args, err = json.Marshal(values, json.Deterministic(true))
		return err
	})
	if err != nil {
		return snapshot, err
	}
	return s.finishSnapshot(ctx, snapshot, args)
}

func bindTargets(w *db.WorkspaceTx, snapshot *model.PluginSnapshot, values map[string]jsontext.Value, savedAction bool, edit actionInputEdit) error {
	previousBindings := snapshot.Bindings
	snapshot.Bindings = map[string]model.WorkspaceBinding{}
	for name, kind := range snapshot.Tool.Parameters {
		if retained, ok := edit.targets[name]; ok {
			snapshot.Bindings[name] = retained
			continue
		}
		raw, ok := values[name]
		if !ok {
			continue
		}
		want := map[string]string{"file": "document", "table": "table", "outputDir": "directory"}[kind]
		invalid := func(err error) error {
			if _, ok := err.(*model.WorkspaceError); ok {
				return agenttool.Correctable(model.WorkspaceParameterError(name, want, err))
			}
			return err
		}
		var target model.WorkspaceTarget
		if err := json.Unmarshal(raw, &target, json.RejectUnknownMembers(true)); err != nil {
			return invalid(model.WorkspaceFailure("invalid_field", "Specify exactly one path or ref"))
		}
		if target.Ref != nil && target.Ref.RowID != "" {
			return invalid(model.WorkspaceFailure("invalid_field", "Bind a node, not a row"))
		}
		node, err := w.Node(target)
		if err != nil {
			if target.Ref != nil && (savedAction || previousBindings[name].NodeID == target.Ref.NodeID) {
				err = missingTarget(err)
			}
			return invalid(err)
		}
		if node.Kind != want {
			return invalid(model.WorkspaceFailure("invalid_field", "Target has the wrong node kind"))
		}
		path, err := w.Path(node)
		if err != nil {
			return err
		}
		if err := db.CheckWorkspaceWritable(path); err != nil && kind != "file" {
			return invalid(err)
		}
		snapshot.Bindings[name] = model.WorkspaceBinding{NodeID: node.ID, AdmissionPath: path}
		if previous, ok := previousBindings[name]; ok && previous.NodeID == node.ID {
			snapshot.Bindings[name] = previous
		}
		binding := snapshot.Bindings[name]
		values[name], err = json.Marshal(model.WorkspaceTarget{Ref: &binding})
		if err != nil {
			return err
		}
	}
	if snapshot.Pool.NodeID != "" && snapshot.Templates == nil {
		var err error
		snapshot.Templates, err = templateMap(w, snapshot.Package, snapshot.Pool.NodeID)
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) finishSnapshot(ctx context.Context, snapshot model.PluginSnapshot, args jsontext.Value) (model.PluginSnapshot, error) {
	snapshot.RequestID = uuid.NewV7().String()
	snapshot.AcceptedAt = sqltype.NormalizeTime(time.Now())
	snapshot.Arguments = slices.Clone(args)
	return digestSnapshot(snapshot)
}

func digestSnapshot(snapshot model.PluginSnapshot) (model.PluginSnapshot, error) {
	encoded, err := json.Marshal(struct {
		Tool          model.PluginTool
		ServerHandler string
		RuleKey       string
		Code          string
		Config        jsontext.Value
		Arguments     jsontext.Value
		Bindings      map[string]model.WorkspaceBinding
	}{snapshot.Tool, snapshot.ServerHandler, snapshot.RuleKey, snapshot.Code, snapshot.Config, snapshot.Arguments, snapshot.Bindings}, json.Deterministic(true))
	if err != nil {
		return snapshot, err
	}
	sum := sha256.Sum256(encoded)
	snapshot.Digest = hex.EncodeToString(sum[:])
	return snapshot, nil
}

func functionSnapshot(selected agenttool.ResolvedTool) (model.PluginSnapshot, error) {
	var snapshot model.PluginSnapshot
	if selected.DefinitionID != "plugin" || json.Unmarshal(selected.Config, &snapshot) != nil || snapshot.Name != selected.ID {
		return snapshot, errors.ErrInvalidArgument
	}
	return snapshot, nil
}

// ValidateCall validates caller arguments and parameter bindings before plugin execution.
func (s *Service) ValidateCall(ctx context.Context, selected agenttool.ResolvedTool, args jsontext.Value) error {
	ctx, access, err := s.adminContext(ctx)
	if err != nil {
		return err
	}
	snapshot, err := functionSnapshot(selected)
	if err != nil {
		return err
	}
	row, manifest, err := s.currentState(ctx, snapshot)
	if err != nil {
		return err
	}
	if access.RequestKey != "" || agent.EntryIDFrom(ctx) != "" {
		_, receipt, err := s.requestContext(ctx, access, selected.ID, args)
		if receipt != nil || err != nil {
			return err
		}
	}
	_, err = s.bind(ctx, snapshot, args, packageRequiresPool(row, manifest))
	return err
}

// isAgentRestrictedToolCaller reports whether ctx represents an Agent or cross-plugin caller
// that must not see or invoke tools declared with agentVisible=false (SPEC 3.1).
// Same-package scripts, direct admin HTTP POST /api/v1/call, Automation, and run.start return false.
func isAgentRestrictedToolCaller(ctx context.Context, access morningtool.Access, pkg string) bool {
	if scope := activePluginScopeFrom(ctx); scope != nil && !scope.agentRule {
		return scope.pkg != pkg
	}
	if access.ChatSessionID != "" || agent.EntryIDFrom(ctx) != "" {
		return true
	}
	kind := model.ToolCallerFrom(ctx).Kind
	return kind == "agent_run" || kind == "agent_entry"
}

func callableForCaller(ctx context.Context, access morningtool.Access, m model.PluginManifest, name, surface string) bool {
	if !callable(m, name, surface) {
		return false
	}
	if surface == catalogSurface {
		if t, ok := m.Tools[name]; ok && !t.IsAgentVisible() && isAgentRestrictedToolCaller(ctx, access, m.Name) {
			return false
		}
	}
	return true
}

// Execute uses the host-selected identity and arguments, with live administrator authority and lifecycle.
func (s *Service) Execute(ctx context.Context, selected agenttool.ResolvedTool, args jsontext.Value) (string, error) {
	ctx, access, err := s.adminContext(ctx)
	if err != nil {
		return "", err
	}
	snapshot, err := functionSnapshot(selected)
	if err != nil {
		return "", err
	}
	if snapshot.Surface != catalogSurface || snapshot.RuleKey != "" || snapshot.ServerHandler != "" || (!snapshot.Tool.IsAgentVisible() && isAgentRestrictedToolCaller(ctx, access, snapshot.Package)) {
		return "", agenttool.Correctable(errors.ErrNotFound.New("Installed tool not found"))
	}
	row, manifest, err := s.currentState(ctx, snapshot)
	if err != nil {
		return "", err
	}
	outerChat := access.ChatSessionID != "" && ctx.Value(requestIdentityKey{}) == nil
	ctx, receipt, err := s.requestContext(ctx, access, selected.ID, args)
	if receipt != nil || err != nil {
		return string(receipt), err
	}
	snapshot, err = s.bind(ctx, snapshot, args, packageRequiresPool(row, manifest))
	if err != nil {
		return "", err
	}
	result, err := s.Run(ctx, snapshot, nil)
	if result.ReceiptID != "" && model.ToolCallerFrom(ctx).Kind == "agent_run" {
		if metaErr := agent.RecordToolMetadata(ctx, selected.ID, model.ExecutionFacts{ScriptReceiptID: result.ReceiptID, Targets: snapshot.ExecutionTargets(nil)}); metaErr != nil {
			return string(result.Output), errors.Join(err, metaErr)
		}
	}
	if identity, ok := ctx.Value(requestIdentityKey{}).(*requestIdentity); outerChat && ok && identity.admitted && err == nil {
		err = agent.CheckpointToolOutput(ctx, selected.ID, string(result.Output))
	}
	return string(result.Output), err
}

// Run shares runtime budgets, audit and write accounting with every enclosing script.
func (s *Service) Run(ctx context.Context, snapshot model.PluginSnapshot, invocation *model.InvocationInput) (runtime.Result, error) {
	return s.RunAccepted(ctx, &snapshot, invocation)
}

func (s *Service) RunAccepted(ctx context.Context, accepted *model.PluginSnapshot, invocation *model.InvocationInput) (runtime.Result, error) {
	snapshot := *accepted
	acceptedReadOnly := snapshot.Tool.ReadOnly
	existingViewScope := model.ViewScopeFromContext(ctx)
	ctx, access, viewerNonAdmin, err := s.runtimeAccessContext(ctx, snapshot.Surface)
	if err != nil {
		return runtime.Result{}, err
	}

	origCtx := ctx
	entered, err := s.enterPlugin(ctx, snapshot.Package, enterPluginOptions{
		readOnly:         acceptedReadOnly,
		viewerNonAdmin:   viewerNonAdmin,
		expectedEpoch:    snapshot.Epoch,
		surface:          snapshot.Surface,
		entry:            functionEntry{snapshot.Name, snapshot.Surface},
		preserveSlotView: existingViewScope,
	})
	if err != nil {
		return runtime.Result{}, err
	}
	defer entered.release()

	ctx = entered.ctx
	row := entered.row
	cached := entered.cached
	b := cached.bundle

	t, err := acceptedToolForCached(b.Manifest, cached, snapshot)
	if err != nil {
		return runtime.Result{}, err
	}
	if snapshot.Surface == catalogSurface && snapshot.ServerHandler == "" && snapshot.RuleKey == "" && !t.IsAgentVisible() && isAgentRestrictedToolCaller(origCtx, access, snapshot.Package) {
		return runtime.Result{}, errors.ErrNotFound.New("Installed tool is no longer callable")
	}
	if viewerNonAdmin {
		if row.EffectiveVisibility(b.Manifest) != model.PluginVisibilityWorkspace {
			return runtime.Result{}, errors.ErrPermissionDenied
		}
		if snapshot.ServerHandler == "" {
			return runtime.Result{}, errors.ErrPermissionDenied
		}
		h, ok := cached.serverHandlers[snapshot.ServerHandler]
		if !ok || !h.ViewerCallable {
			return runtime.Result{}, errors.ErrPermissionDenied
		}
	}
	if t.ReadOnly && !acceptedReadOnly {
		if scope := activePluginScopeFrom(ctx); scope != nil {
			scope.readOnly = true
		}
	}

	snapshot.Config = entered.effectiveConfig
	if snapshot.ServerHandler == "" {
		if err := s.current(ctx, snapshot); err != nil {
			return runtime.Result{}, admittedCause(ctx, err)
		}
	}
	err = s.store.WorkspaceSnapshot(ctx, func(tx *db.WorkspaceTx) error {
		return checkBindings(tx, &snapshot, t, packageRequiresPool(row, b.Manifest))
	})
	if err == nil {
		var caller map[string]jsontext.Value
		err = json.Unmarshal(snapshot.Arguments, &caller)
		if err == nil {
			maps.Copy(caller, snapshot.CallerSelectors)
			err = validateInputs(t, caller)
		}
	}
	if err != nil {
		return runtime.Result{}, admittedCause(ctx, err)
	}
	codes, err := s.codes(ctx, row, b, cached.digest)
	if err != nil {
		return runtime.Result{}, admittedCause(ctx, err)
	}
	snapshot.Code = codes[t.Script]
	accepted.Tool = t
	snapshot.Tool = t
	snapshot, err = digestSnapshot(snapshot)
	if err != nil {
		return runtime.Result{}, missingTarget(err)
	}

	if viewerNonAdmin {
		ctx = morningtool.WithViewerCallableAccess(ctx, access)
	} else {
		access.Management = true
		ctx = morningtool.WithAccess(ctx, access)
	}

	ctx = context.WithValue(ctx, packageKey{}, snapshot)
	runID := base.RunID(access.ExecutionID)
	if runID.Validate() != nil {
		runID = ""
	}
	ctx = model.WithWorkspaceExecution(ctx, model.WorkspaceExecution{RunID: runID})

	var values map[string]jsontext.Value
	if err := json.Unmarshal(snapshot.Arguments, &values); err != nil {
		return runtime.Result{}, err
	}
	paths := map[string]string{}
	err = s.store.WorkspaceRead(ctx, func(w *db.WorkspaceTx) error {
		for name, binding := range snapshot.Bindings {
			node, err := w.Node(model.WorkspaceTarget{Ref: &binding})
			if err != nil {
				return missingTarget(err)
			}
			path, err := w.Path(node)
			if err != nil {
				return err
			}
			paths[name] = path
			raw, err := json.Marshal(model.WorkspaceTarget{Ref: &binding})
			if err != nil {
				return err
			}
			values[name] = raw
		}
		return nil
	})
	if err != nil {
		return runtime.Result{}, admittedCause(ctx, err)
	}
	input, err := json.Marshal(values, json.Deterministic(true))
	if err != nil {
		return runtime.Result{}, err
	}
	code, err := json.Marshal(struct {
		Code   string
		Config jsontext.Value
	}{snapshot.Code, snapshot.Config}, json.Deterministic(true))
	if err != nil {
		return runtime.Result{}, err
	}
	codeSum := sha256.Sum256(code)
	type runtimeEnvironment struct {
		Function   string                                 `json:"function"`
		CodeDigest string                                 `json:"codeDigest"`
		AcceptedAt time.Time                              `json:"acceptedAt"`
		RunID      base.RunID                             `json:"runID,omitempty"`
		RequestID  string                                 `json:"requestID"`
		Config     jsontext.Value                         `json:"config"`
		Invocation *model.InvocationInput                 `json:"invocation,omitempty"`
		Paths      map[string]string                      `json:"paths"`
		Pool       model.WorkspaceBinding                 `json:"pool"`
		Templates  map[string]model.PluginTemplateBinding `json:"templates"`
		View       *model.PluginViewReference             `json:"view,omitzero"`
		OS         string                                 `json:"os,omitempty"`
		Arch       string                                 `json:"arch,omitempty"`
		HomeDir    string                                 `json:"homeDir,omitempty"`
	}
	var homeDir string
	if !viewerNonAdmin && !row.Builtin && entered.effectivePerms.Has(model.PluginPermExec) {
		if dir, homeErr := os.UserHomeDir(); homeErr == nil {
			homeDir = dir
		}
	}
	envPayload := runtimeEnvironment{
		Function:   snapshot.Name,
		CodeDigest: hex.EncodeToString(codeSum[:]),
		AcceptedAt: snapshot.AcceptedAt,
		RunID:      runID,
		RequestID:  snapshot.RequestID,
		Config:     snapshot.Config,
		Invocation: invocation,
		Paths:      paths,
		Pool:       snapshot.Pool,
		Templates:  snapshot.Templates,
		View:       snapshot.View,
		OS:         stdruntime.GOOS,
		Arch:       stdruntime.GOARCH,
		HomeDir:    homeDir,
	}
	environment, err := json.Marshal(envPayload)
	if err != nil {
		return runtime.Result{}, err
	}
	var auditEnvironment jsontext.Value
	if len(entered.auditConfig) > 0 || envPayload.HomeDir != "" {
		auditPayload := envPayload
		if len(entered.auditConfig) > 0 {
			auditPayload.Config = entered.auditConfig
		}
		auditPayload.HomeDir = ""
		auditEnvironment, err = json.Marshal(auditPayload)
		if err != nil {
			return runtime.Result{}, err
		}
	}
	req := runtime.Request{
		Installed:        true,
		RunOwned:         access.ParentRunID != "",
		RedactInput:      snapshot.Tool.RedactInput,
		Filename:         snapshot.Tool.Script,
		Export:           snapshot.ServerHandler,
		Code:             snapshot.Code,
		Input:            input,
		EffectiveDigest:  snapshot.Digest,
		Environment:      environment,
		AuditEnvironment: auditEnvironment,
		SecretValues:     entered.secretValues,
	}
	if targets := snapshot.ExecutionTargets(invocation); len(targets) != 0 {
		req.Targets, err = json.Marshal(targets)
		if err != nil {
			return runtime.Result{}, err
		}
	}
	result, err := s.runtime.Run(ctx, req)
	if cause := context.Cause(ctx); cause != nil && !errors.Is(err, cause) {
		if err == nil || err == ctx.Err() {
			err = cause
		} else {
			err = errors.Join(cause, err)
		}
	}
	if err != nil && t.RecoverWriteReceipt && (len(result.Output) == 0 || result.Output.Kind() == 'n') {
		if current, _, authErr := s.adminContext(ctx); authErr == nil {
			if receipt, readErr := s.workspace.Receipt(current, snapshot.RequestID); readErr == nil {
				var encodeErr error
				result.Output, encodeErr = json.Marshal(receipt)
				if encodeErr != nil {
					err = errors.Join(err, encodeErr)
				}
			}
		}
	}
	localName := strings.TrimPrefix(snapshot.Name, snapshot.Package+".")
	if err == nil && len(bytes.TrimSpace(snapshot.Tool.OutputSchema)) > 0 {
		schema, compileErr := agenttool.CompileSchema(snapshot.Tool.OutputSchema)
		if compileErr != nil {
			s.RecordLog(snapshot.Package, model.PluginLogEntry{
				Source:   "tool",
				Level:    "error",
				Frame:    localName,
				Location: snapshot.Tool.Script,
				Message:  errors.Describe(compileErr).Text(),
			})
			return result, compileErr
		}
		err = agenttool.ValidateJSON(schema, result.Output)
	}
	if err != nil {
		s.RecordLog(snapshot.Package, model.PluginLogEntry{
			Source:   "tool",
			Level:    "error",
			Frame:    localName,
			Location: snapshot.Tool.Script,
			Message:  errors.Describe(err).Text(),
		})
	}
	return result, err
}
