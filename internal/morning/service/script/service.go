// Package script adapts trusted scripts to the live catalog and recorded Agent service.
package script

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	stderrors "errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vibeidle/morning/internal/agent"
	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/model"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	runtime "github.com/vibeidle/morning/internal/script"
	runtimemodel "github.com/vibeidle/morning/internal/script/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

type Catalog interface {
	RuntimeContext(context.Context) (context.Context, morningtool.Access, error)
	Resolve(context.Context, string) (agenttool.ResolvedTool, error)
	ResolveCall(context.Context, agenttool.ResolvedTool, jsontext.Value) (agenttool.ResolvedTool, jsontext.Value, error)
	ExecuteWithReceipt(context.Context, agenttool.ResolvedTool, jsontext.Value) (string, int, error)
	ResolveTarget(context.Context, string, string) (agenttool.ResolvedTool, error)
	Search(context.Context, model.ToolQuery) (model.ToolSearch, error)
}
type Models interface {
	SelectModel(context.Context, string, llm.Requirements) (llm.ResolvedModel, error)
}
type Records interface {
	runtime.Records
	Receipt(context.Context, string, string) ([]runtimemodel.Record, error)
}
type ExecResolver interface {
	ResolveExec(context.Context, string, jsontext.Value) (runtime.Operation, error)
}

type ViewPostResolver interface {
	ResolveViewPost(context.Context, string, jsontext.Value) (runtime.Operation, error)
}

type HTTPFetchResolver interface {
	ResolveHTTPFetch(context.Context, string, jsontext.Value) (runtime.Operation, error)
}

type KVResolver interface {
	ResolveKV(context.Context, string, jsontext.Value) (runtime.Operation, error)
}

type EventsResolver interface {
	ResolveEvents(context.Context, string, jsontext.Value) (runtime.Operation, error)
}

type NotificationSender interface {
	SendCustom(context.Context, string, model.NotificationSendInput) (model.NotificationSendResult, error)
}

type PluginCallerResolver interface {
	PluginCallerPackage(context.Context) string
}

type RunStarter interface {
	StartRun(context.Context, jsontext.Value) (jsontext.Value, error)
}

type Service struct {
	engine    *runtime.Engine
	catalog   Catalog
	models    Models
	model     agent.Model
	agents    *agent.Service
	records   Records
	exec      ExecResolver
	viewPost  ViewPostResolver
	httpFetch HTTPFetchResolver
	kv        KVResolver
	events    EventsResolver
	notifier  NotificationSender
	runs      RunStarter
	tables    tableReader
	hooks     func(bool) agent.Hooks
}

func New(c Catalog, m Models, client agent.Model, a *agent.Service, records Records) *Service {
	return &Service{engine: runtime.New(), catalog: c, models: m, model: client, agents: a, records: records}
}

func (s *Service) SetExecResolver(resolver ExecResolver) { s.exec = resolver }

func (s *Service) SetViewPostResolver(resolver ViewPostResolver) { s.viewPost = resolver }

func (s *Service) SetHTTPFetchResolver(resolver HTTPFetchResolver) { s.httpFetch = resolver }

func (s *Service) SetKVResolver(resolver KVResolver) { s.kv = resolver }

func (s *Service) SetEventsResolver(resolver EventsResolver) { s.events = resolver }

func (s *Service) SetNotifier(notifier NotificationSender) { s.notifier = notifier }

func (s *Service) SetTables(tables tableReader) { s.tables = tables }

func (s *Service) SetRunStarter(starter RunStarter) { s.runs = starter }

type installedRunKey struct{}

type runOwnedRunKey struct{}

type ephemeralExecuteKey struct{}

var ephemeralExecuteBlockedTools = map[string]bool{
	"analyze.map":    true,
	"analyze.reduce": true,
}

func errEphemeralExecuteBlockedTool(name string) string {
	return fmt.Sprintf("%s cannot be called inside execute (240s deadline); call %s directly via call", name, name)
}

func isEphemeralExecute(ctx context.Context) bool {
	v, _ := ctx.Value(ephemeralExecuteKey{}).(bool)
	return v
}

type conversationsKey struct{}

type conversation struct {
	key   string
	input modelInput
}

func (s *Service) SetAgentHooks(hooks func(bool) agent.Hooks) { s.hooks = hooks }

func (s *Service) RunHook(ctx context.Context, req runtime.Request, writes runtime.Records) (runtime.Result, error) {
	return s.engine.RunHook(ctx, req, s, writes)
}

// RedactInput implements runtime.InputRedactor for built-in catalog tool arguments on all script receipt write paths.
func (s *Service) RedactInput(name string, raw jsontext.Value) jsontext.Value {
	if name != "execute" && !model.BuiltinToolNamespace(name) {
		return nil
	}
	trimmed := jsontext.Value(strings.TrimSpace(string(raw)))
	if len(trimmed) == 0 {
		return raw
	}
	if trimmed.IsValid() {
		return morningtool.RedactSensitiveJSON(trimmed)
	}
	return jsontext.Value(`"[REDACTED]"`)
}

// requestSchema stays structural for the frozen first-turn wire; runtime.Request decoding and Engine.Run own the limits.
const requestSchema = `{"type":"object","required":["code"],"properties":{"code":{"type":"string"},"input":{}}}`

// Entries registers execute in the existing catalog; system.audit reads its receipts through ScriptReceipt.
func (s *Service) Entries() []agenttool.Entry {
	return []agenttool.Entry{
		{Definition: agenttool.ToolDefinition{Domain: "discovery", ID: "execute", Name: "Execute script", Description: "Run a JS/TS module whose default export maps input to JSON. Use morning.call(name, args, {channel}) for tools, morning.llm.generate and morning.agent.run for models. No filesystem, network or ask_user.", TimeoutSeconds: 240, InputSchema: jsontext.Value(requestSchema)}, Execute: func(ctx context.Context, _ agenttool.ResolvedTool, args jsontext.Value) (string, error) {
			var req runtime.Request
			if err := json.Unmarshal(args, &req, json.RejectUnknownMembers(true)); err != nil {
				return "", agenttool.Correctable(errors.ErrInvalidArgument.New("Invalid script request"))
			}
			result, err := s.Run(ctx, req)
			raw, encodeErr := json.Marshal(result)
			if encodeErr != nil {
				return string(raw), errors.Join(err, encodeErr)
			}
			return string(raw), err
		}},
	}
}

// ScriptReceipt reads the complete original script receipt and nested calls belonging to the current principal.
func (s *Service) ScriptReceipt(ctx context.Context, receiptID string) (jsontext.Value, error) {
	ctx, access, err := s.catalog.RuntimeContext(ctx)
	if err != nil {
		return nil, err
	}
	if !auth.FromContext(ctx).IsAdmin() {
		return nil, errors.ErrPermissionDenied
	}
	rows, err := s.records.Receipt(ctx, receiptID, owner(access.Subject))
	if err != nil {
		return nil, err
	}
	for index := range rows {
		row := &rows[index]
		if row.Definition == "" || row.Name != "installed_function" && row.ID != row.RootID {
			continue
		}
		var definition struct {
			Targets jsontext.Value `json:"targets"`
		}
		if err := json.Unmarshal([]byte(row.Definition), &definition); err != nil {
			return nil, err
		}
		row.Targets = definition.Targets
	}
	return json.Marshal(rows)
}

func owner(subject string) string {
	return "principal:" + subject
}

// Run does not certify effects after cancellation, an identity failure, or an internal error such as an audit failure.
func (s *Service) Run(ctx context.Context, req runtime.Request) (runtime.Result, error) {
	if req.Installed {
		ctx = context.WithValue(ctx, installedRunKey{}, true)
	}
	if req.RunOwned {
		ctx = context.WithValue(ctx, runOwnedRunKey{}, true)
	}
	ctx = context.WithValue(ctx, ephemeralExecuteKey{}, !req.Installed && !req.RunOwned)
	if req.Installed || req.RunOwned {
		ctx = context.WithValue(ctx, conversationsKey{}, new(sync.Map))
	}
	ctx, a, err := s.catalog.RuntimeContext(ctx)
	if err != nil {
		return runtime.Result{}, err
	}
	if entry := agent.EntryIDFrom(ctx); entry != "" && model.RequestOriginFrom(ctx).EntryID == "" {
		ctx = model.WithRequestOrigin(ctx, string(entry), agent.ToolCallIDFrom(ctx))
	}
	result, err := s.engine.Run(ctx, req, owner(a.Subject), s, s.records, runtime.DefaultLimits())
	if ctx.Err() == nil && (err == nil || agenttool.IsPolicyDenial(err) || errors.Describe(err).Kind != errors.Internal && errors.Describe(err).Kind != errors.PermissionDenied && errors.Describe(err).Kind != errors.Unauthenticated) {
		agenttool.ReportEffects(ctx, result.WriteAttempted)
	}
	return result, err
}

// NormalizeCallName resolves a built-in underscore alias to its canonical internal name
// when no Channel is selected and no exact-name tool shadows the alias.
func (s *Service) NormalizeCallName(ctx context.Context, name string) string {
	if runtime.CallChannel(ctx) != "" {
		return name
	}
	if normalizer, ok := s.catalog.(interface {
		NormalizeCallName(context.Context, string) string
	}); ok {
		return normalizer.NormalizeCallName(ctx, name)
	}
	if normalizer, ok := s.catalog.(interface{ NormalizeBuiltinName(string) string }); ok {
		return normalizer.NormalizeBuiltinName(name)
	}
	return name
}

// Resolve rechecks current identity for every host call, including model requests and nested scripts.
// An Agent's dotted catalog tools are never declared to the provider; it reaches exactly the listed ones through a scoped call.
func (s *Service) Resolve(ctx context.Context, name string, args jsontext.Value) (runtime.Operation, error) {
	ctx, a, err := s.catalog.RuntimeContext(ctx)
	if err != nil {
		return runtime.Operation{}, err
	}
	if name == "ask_user" || name == "call" {
		return runtime.Operation{}, errors.ErrPermissionDenied.New("Runtime calls must select a concrete capability; ask_user is unavailable")
	}
	if channel := runtime.CallChannel(ctx); channel != "" && name != "execute" {
		target, err := s.catalog.ResolveTarget(ctx, name, channel)
		if err != nil {
			return runtime.Operation{}, err
		}
		return s.catalogOperation(ctx, target, args)
	}
	if runtime.InHook(ctx) {
		if name == "agent.run" {
			return runtime.Operation{}, errors.ErrPermissionDenied.New("Agent hooks cannot start an Agent")
		}
		if name == "exec.start" || name == "exec.kill" || name == "exec.startService" || name == "exec.stopService" {
			return runtime.Operation{}, errors.ErrPermissionDenied.New("Agent hooks cannot start or kill subprocesses")
		}
		if name == "system.notify" {
			return runtime.Operation{}, agenttool.Deny("Hooks cannot call morning.notify.send")
		}
	}
	if checker, ok := s.catalog.(interface {
		CheckCall(context.Context, string, bool) error
	}); ok && (name == "execute" || name == "search" || name == "llm.generate" || name == "agent.run" || name == "text.markdownLinks" || name == "schema.validate" || name == "text.fold" || name == "table.outputSchema") {
		if err := checker.CheckCall(ctx, name, true); err != nil {
			return runtime.Operation{}, err
		}
	}
	op := runtime.Operation{ReadOnly: true}
	if name != "execute" && name != "search" && !model.HostToolName(name) {
		target, err := s.catalog.ResolveTarget(ctx, name, "")
		if err != nil {
			if target.ID != "" {
				op.CanonicalName = target.ID
			}
			return op, err
		}
		if target.ID == "ask_user" || target.ID == "call" {
			return runtime.Operation{CanonicalName: target.ID}, errors.ErrPermissionDenied.New("Runtime calls must select a concrete capability; ask_user is unavailable")
		}
		if ephemeralExecuteBlockedTools[target.ID] && isEphemeralExecute(ctx) {
			return runtime.Operation{CanonicalName: target.ID}, agenttool.Correctable(errors.ErrInvalidArgument.New(errEphemeralExecuteBlockedTool(target.ID)))
		}
		op, err = s.catalogOperation(ctx, target, args)
		op.CanonicalName = target.ID
		return op, err
	}
	switch name {
	case "table.outputSchema":
		if !auth.FromContext(ctx).IsAdmin() {
			return op, errors.ErrPermissionDenied
		}
		return s.outputSchemaOperation(args)
	case "run.start":
		if !auth.FromContext(ctx).IsAdmin() {
			return op, errors.ErrPermissionDenied
		}
		installed, _ := ctx.Value(installedRunKey{}).(bool)
		if runtime.InHook(ctx) || !installed || s.runs == nil {
			return op, errors.ErrPermissionDenied.New("run.start requires a writable installed function")
		}
		if err := morningtool.CheckPolicyOperation(ctx, "run.start", false); err != nil {
			return op, err
		}
		return runtime.Operation{Invoke: func(ctx context.Context, _ *runtime.State, _ string) (jsontext.Value, error) {
			return s.runs.StartRun(ctx, args)
		}}, nil
	case "exec.start", "exec.wait", "exec.kill", "exec.list", "exec.startService", "exec.stopService", "exec.listServices":
		if !auth.FromContext(ctx).IsAdmin() {
			return op, errors.ErrPermissionDenied
		}
		if s.exec == nil {
			return op, errors.ErrPermissionDenied.New("Exec requires an installed plugin function")
		}
		if checker, ok := s.catalog.(interface {
			CheckCall(context.Context, string, bool) error
		}); ok {
			readOnly := name != "exec.start" && name != "exec.kill" && name != "exec.startService" && name != "exec.stopService"
			if err := checker.CheckCall(ctx, name, readOnly); err != nil {
				return op, err
			}
		}
		return s.exec.ResolveExec(ctx, name, args)
	case "views.post":
		if !auth.FromContext(ctx).IsAdmin() {
			return op, errors.ErrPermissionDenied
		}
		resolver := s.viewPost
		if resolver == nil {
			resolver, _ = s.exec.(ViewPostResolver)
		}
		if resolver == nil {
			return op, errors.ErrPermissionDenied.New("views.post requires an installed plugin function or hook")
		}
		return resolver.ResolveViewPost(ctx, name, args)
	case "http.fetch":
		installed, _ := ctx.Value(installedRunKey{}).(bool)
		if !installed && !runtime.InHook(ctx) {
			return op, errors.ErrPermissionDenied.New("http.fetch requires an installed plugin function or hook")
		}
		resolver := s.httpFetch
		if resolver == nil {
			resolver, _ = s.exec.(HTTPFetchResolver)
		}
		if resolver == nil {
			return op, errors.ErrPermissionDenied.New("http.fetch requires an installed plugin function or hook")
		}
		return resolver.ResolveHTTPFetch(ctx, name, args)
	case "kv.get", "kv.list", "kv.set", "kv.patch", "kv.delete":
		installed, _ := ctx.Value(installedRunKey{}).(bool)
		if !installed && !runtime.InHook(ctx) {
			return op, errors.ErrPermissionDenied.New("kv operations require an installed plugin function or hook")
		}
		resolver := s.kv
		if resolver == nil {
			resolver, _ = s.exec.(KVResolver)
		}
		if resolver == nil {
			return op, errors.ErrPermissionDenied.New("kv operations require an installed plugin function or hook")
		}
		return resolver.ResolveKV(ctx, name, args)
	case "events.emit", "events.list":
		installed, _ := ctx.Value(installedRunKey{}).(bool)
		if !installed && !runtime.InHook(ctx) {
			return op, errors.ErrPermissionDenied.New("events operations require an installed plugin function or hook")
		}
		resolver := s.events
		if resolver == nil {
			resolver, _ = s.exec.(EventsResolver)
		}
		if resolver == nil {
			return op, errors.ErrPermissionDenied.New("events operations require an installed plugin function or hook")
		}
		return resolver.ResolveEvents(ctx, name, args)
	case "system.notify":
		if runtime.InHook(ctx) {
			return op, agenttool.Deny("Hooks cannot call morning.notify.send")
		}
		if s.notifier == nil {
			return op, errors.ErrUnavailable.New("Notification service is unavailable")
		}
		var callerPkg string
		if resolver, ok := s.exec.(PluginCallerResolver); ok {
			callerPkg = resolver.PluginCallerPackage(ctx)
		}
		var callerID string
		if callerPkg != "" {
			if checker, ok := s.catalog.(interface {
				CheckCall(context.Context, string, bool) error
			}); ok {
				if err := checker.CheckCall(ctx, "system.notify", false); err != nil {
					return op, err
				}
			}
			callerID = "plugin." + callerPkg
		} else {
			runOwned, _ := ctx.Value(runOwnedRunKey{}).(bool)
			if isEphemeralExecute(ctx) || !runOwned || a.AutomationID == "" || !auth.FromContext(ctx).IsAdmin() {
				return op, agenttool.Deny("morning.notify.send requires a plugin with notify permission or an admin automation script")
			}
			if checker, ok := s.catalog.(interface {
				CheckCall(context.Context, string, bool) error
			}); ok {
				if err := checker.CheckCall(ctx, "system.notify", false); err != nil {
					return op, err
				}
			}
			callerID = "automation." + string(a.AutomationID)
		}
		var in model.NotificationSendInput
		if err := json.Unmarshal(args, &in, json.RejectUnknownMembers(true)); err != nil {
			return op, agenttool.Correctable(errors.ErrInvalidArgument.New("Invalid morning.notify.send arguments"))
		}
		return runtime.Operation{
			ReadOnly: false,
			Invoke: func(ctx context.Context, _ *runtime.State, _ string) (jsontext.Value, error) {
				res, err := s.notifier.SendCustom(ctx, callerID, in)
				if err != nil {
					return nil, err
				}
				return json.Marshal(res)
			},
		}, nil
	case "schema.validate", "text.fold":
		return s.dataOperation(name, args)
	case "text.markdownLinks":
		return markdownLinks(args)
	case "execute":
		if !auth.FromContext(ctx).IsAdmin() {
			return op, errors.ErrPermissionDenied
		}
		op.Script = true
		var req runtime.Request
		if err := json.Unmarshal(args, &req, json.RejectUnknownMembers(true)); err != nil {
			return op, agenttool.Correctable(errors.ErrInvalidArgument)
		}
		op.Definition = jsontext.Value(requestSchema)
		op.Invoke = func(ctx context.Context, state *runtime.State, parent string) (jsontext.Value, error) {
			ctx = context.WithValue(ctx, installedRunKey{}, false)
			ctx = context.WithValue(ctx, ephemeralExecuteKey{}, true)
			return s.engine.Evaluate(ctx, state, parent, req)
		}
	case "search":
		if !auth.FromContext(ctx).IsAdmin() {
			return op, errors.ErrPermissionDenied
		}
		var in model.ToolQuery
		if err := json.Unmarshal(args, &in, json.RejectUnknownMembers(true)); err != nil {
			return op, agenttool.Correctable(errors.ErrInvalidArgument)
		}
		op.Invoke = func(ctx context.Context, _ *runtime.State, _ string) (jsontext.Value, error) {
			v, err := s.catalog.Search(ctx, in)
			if err != nil {
				return nil, err
			}
			return json.Marshal(v)
		}
	case "llm.generate", "agent.run":
		if !auth.FromContext(ctx).IsAdmin() {
			return op, errors.ErrPermissionDenied
		}
		var in modelInput
		if err := json.Unmarshal(args, &in, json.RejectUnknownMembers(true)); err != nil {
			return op, agenttool.Correctable(errors.ErrInvalidArgument.New("Invalid model input; Agent session IDs and caller identity are host-owned"))
		}
		var conversationKey string
		var originalMedia []llm.MediaRef
		conversations, _ := ctx.Value(conversationsKey{}).(*sync.Map)
		if in.ContinueFrom != "" || in.Correction != "" {
			var fields map[string]jsontext.Value
			if err := json.Unmarshal(args, &fields); err != nil {
				return op, err
			}
			delete(fields, "parallel")
			if name != "llm.generate" || !runtime.InWorker(ctx) || conversations == nil || len(fields) != 2 || in.ContinueFrom == "" || in.Correction == "" {
				return op, agenttool.Correctable(errors.ErrInvalidArgument.New("Continuation requires continueFrom and correction"))
			}
			saved, ok := conversations.Load(in.ContinueFrom)
			if !ok {
				return op, agenttool.Correctable(errors.ErrInvalidArgument.New("Unknown completed generation in this worker"))
			}
			original := saved.(conversation)
			correction := in.Correction
			in = original.input
			originalMedia, in.Media = in.Media, nil
			in.Prompt = correction
			conversationKey = original.key
		}
		if (!in.Prepare && in.Prompt == "" && !(in.Decision && len(in.State) > 0)) || in.MaxSteps < 0 || in.MaxSteps > 256 || in.Prepare && name != "llm.generate" || name == "agent.run" && (in.Decision || in.ReturnErrors) {
			return op, agenttool.Correctable(errors.ErrInvalidArgument)
		}
		if name == "llm.generate" && (len(in.Tools) > 0 || in.MaxSteps > 1) {
			return op, agenttool.Correctable(errors.ErrInvalidArgument)
		}
		if name == "agent.run" && in.MaxSteps == 0 {
			return op, agenttool.Correctable(errors.ErrInvalidArgument.New("Agent maxSteps must be 1 through 256"))
		}
		selected := []agenttool.ResolvedTool{}
		var callable []agenttool.ResolvedTool
		for _, id := range in.Tools {
			if id == "ask_user" || id == "call" || id == "execute" || id == "search" {
				return op, errors.ErrPermissionDenied.New("Agent tools must be concrete background capabilities")
			}
			t, err := s.catalog.ResolveTarget(ctx, id, "")
			if err != nil {
				return op, err
			}
			if t.ID == "ask_user" || t.ID == "call" || t.ID == "execute" || t.ID == "search" {
				return op, errors.ErrPermissionDenied.New("Agent tools must be concrete background capabilities")
			}
			if ephemeralExecuteBlockedTools[t.ID] && isEphemeralExecute(ctx) {
				return op, agenttool.Correctable(errors.ErrInvalidArgument.New(errEphemeralExecuteBlockedTool(t.ID)))
			}
			if base.ToolID(t.ID).Validate() != nil {
				if slices.ContainsFunc(callable, func(c agenttool.ResolvedTool) bool { return c.ID == t.ID }) {
					return op, agenttool.Correctable(errors.ErrInvalidArgument.New("Duplicate tool ID"))
				}
				callable = append(callable, t)
				continue
			}
			selected = append(selected, t)
		}
		if len(callable) > 0 {
			selected = append(selected, scopedCall(callable))
		}
		kind := llm.KindLLM
		if in.Decision {
			kind = ""
		}
		resolved, err := s.models.SelectModel(ctx, in.Model, llm.Requirements{Kind: kind, Tools: len(selected) > 0})
		if err != nil {
			if in.ReturnErrors && recoverableModelFailure(ctx, err) {
				failure := errors.Describe(err).Message
				op.Invoke = func(context.Context, *runtime.State, string) (jsontext.Value, error) {
					return json.Marshal(map[string]any{"error": failure, "retryable": false})
				}
				return op, nil
			}
			return op, err
		}
		modelRaw, err := json.Marshal(resolved, json.Deterministic(true))
		if err != nil {
			return op, err
		}
		modelSum := sha256.Sum256(modelRaw)
		modelDigest := hex.EncodeToString(modelSum[:])
		if in.IfModelDigest != "" && in.IfModelDigest != modelDigest {
			return op, agenttool.Correctable(errors.ErrConflict.New("Model configuration changed; prepare a new invocation"))
		}
		if in.Prepare {
			if len(in.Configuration) > 0 {
				normalized, err := sqltype.ParseJSON(in.Configuration)
				if err != nil {
					return op, agenttool.Correctable(err)
				}
				in.Configuration = normalized.Bytes()
			}
			configuration, err := json.Marshal(struct {
				Model         string
				Configuration jsontext.Value
			}{modelDigest, in.Configuration}, json.Deterministic(true))
			if err != nil {
				return op, err
			}
			sum := sha256.Sum256(configuration)
			op.Definition = modelRaw
			op.Invoke = func(context.Context, *runtime.State, string) (jsontext.Value, error) {
				return json.Marshal(map[string]any{"modelDigest": modelDigest, "configDigest": hex.EncodeToString(sum[:]), "inputLimit": resolved.Info.AnalysisInputLimit(), "outputLimit": resolved.OutputLimit(), "estimatedTokens": llm.EstimateTokens(in.Prompt + in.Instructions + string(in.Schema))})
			}
			return op, nil
		}
		for _, media := range append(originalMedia[:len(originalMedia):len(originalMedia)], in.Media...) {
			if media.ChannelID == "" || !auth.FromContext(ctx).CanReadChannel(string(media.ChannelID)) {
				return op, errors.ErrPermissionDenied.New("Source media requires current Channel read authority")
			}
		}
		if in.Decision {
			state, err := json.Marshal(in.State)
			if err != nil {
				return op, err
			}
			in.Prompt = string(state)
		}
		req := agent.Request{MaxSteps: max(1, in.MaxSteps), Management: a.Management, Tools: selected, Model: llm.Request{Model: resolved, Messages: []llm.Message{llm.UserMessage(in.Prompt, in.Media)}, Instructions: in.Instructions, OutputSchema: in.Schema}}
		frozen, err := json.Marshal(struct {
			Model    llm.ResolvedModel        `json:"model"`
			Tools    []agenttool.ResolvedTool `json:"tools"`
			Schema   jsontext.Value           `json:"schema,omitempty"`
			MaxSteps int64                    `json:"maxSteps"`
		}{resolved, selected, in.Schema, req.MaxSteps})
		if err != nil {
			return op, err
		}
		op.Definition = frozen
		op.Invoke = func(ctx context.Context, state *runtime.State, parent string) (jsontext.Value, error) {
			bridge := &agentHost{service: s, state: state, parent: parent, returnErrors: in.ReturnErrors, continued: conversationKey != "", callable: callable}
			if in.Decision {
				bridge.decision = in.State
			}
			if runtime.InHook(ctx) {
				if err := state.AdmitModel(); err != nil {
					return nil, err
				}
				request := req.Model
				request.DisableTools = true
				if err := request.CheckInputBudget(); err != nil {
					return nil, err
				}
				response, err := bridge.Generate(ctx, request, nil)
				if err == nil && len(response.ToolCalls) > 0 {
					err = errors.ErrPermissionDenied.New("Hook model calls cannot use tools")
				}
				if err == nil && len(request.OutputSchema) > 0 {
					schema, schemaErr := agenttool.CompileSchema(request.OutputSchema)
					if schemaErr != nil {
						return nil, schemaErr
					}
					output, outputErr := response.StructuredOutput()
					if outputErr != nil {
						return nil, outputErr
					}
					err = agenttool.ValidateJSON(schema, output)
				}
				if err != nil {
					return nil, err
				}
				return json.Marshal(map[string]any{"text": response.Text, "steps": 1, "usage": response.Usage})
			}
			if name == "agent.run" && s.hooks != nil {
				req.Hooks = s.hooks(req.ReadOnly)
			}
			refs := []agent.Reference{{Ref: "scriptCall", ID: parent}}
			call := agent.Call{Request: req, Model: bridge, Tools: bridge, RunID: model.LibraryExecutionFrom(ctx).RunID, References: refs}
			rework := name == "llm.generate" && !in.Decision && runtime.InWorker(ctx) && conversations != nil
			if rework {
				if conversationKey == "" {
					conversationKey = parent
				}
				call.Scope, call.Key = "script", conversationKey
			}
			result, err := s.agents.Run(ctx, call)
			var callID string
			invalidOutput := errors.Is(err, agenttool.ErrSchemaMismatch) || errors.Is(err, llm.ErrOutputSchema) || errors.Is(err, llm.ErrStructuredOutputStalled)
			invalidResponse := invalidOutput && len(result.Response.Message.Parts) != 0 && len(result.Response.ToolCalls) == 0 && !result.WriteAttempted && ctx.Err() == nil
			if rework && (err == nil || in.ReturnErrors && invalidResponse) {
				callID = parent
				in.Prompt = ""
				if originalMedia != nil {
					in.Media = originalMedia
				}
				in.Configuration = nil
				in.IfModelDigest = modelDigest
				conversations.Store(callID, conversation{conversationKey, in})
			}
			result.Limitations = append(result.Limitations, bridge.limitations...)
			failure := ""
			failureKind := ""
			if err != nil {
				failureKind = "window_error"
				if errors.Is(err, runtime.ErrContinuationInputLimit) {
					failureKind = "budget"
				}
				if errors.Is(err, llm.ErrTransient) || errors.Describe(err).Kind == errors.Unavailable || errors.Describe(err).Kind == errors.UpstreamTimeout {
					failureKind = "transient"
				}
				if invalidOutput {
					failureKind = "invalid_output"
				}
			}
			retryable := err != nil && (errors.Is(err, llm.ErrTransient) || errors.Describe(err).Kind == errors.UpstreamTimeout || errors.Describe(err).Kind == errors.Unavailable)
			if err != nil && in.ReturnErrors && recoverableModelFailure(ctx, err) {
				report := errors.Describe(err)
				failure, err = report.Message, nil
				if invalidResponse && report.Detail != "" {
					failure = report.Detail
				}
			}
			totalUsage := result.Usage
			if totalUsage == nil {
				totalUsage = result.Response.Usage
			}
			raw, encodeErr := json.Marshal(struct {
				CallID      string              `json:"callID,omitempty"`
				Text        string              `json:"text"`
				Steps       int64               `json:"steps"`
				Usage       *llm.Usage          `json:"usage,omitempty"`
				Limitations []string            `json:"limitations,omitempty"`
				UnreadMedia []llm.MediaTransfer `json:"unreadMedia,omitempty"`
				Error       string              `json:"error,omitempty"`
				Retryable   bool                `json:"retryable,omitzero"`
				FailureKind string              `json:"failureKind,omitempty"`
			}{callID, result.Response.Text, result.Steps, totalUsage, result.Limitations, bridge.unreadMedia, failure, retryable, failureKind})
			if encodeErr == nil && !result.WriteAttempted && ctx.Err() == nil && onlyModelTimeout(err) {
				return raw, agenttool.Correctable(err)
			}
			return raw, errors.Join(err, encodeErr)
		}
	default:
		return op, errors.ErrNotFound.New("Unknown host operation: " + name)
	}
	return op, nil
}

func (s *Service) catalogOperation(ctx context.Context, t agenttool.ResolvedTool, args jsontext.Value) (runtime.Operation, error) {
	var auditInput jsontext.Value
	if t.DefinitionID == "plugin" {
		var snapshot model.PluginSnapshot
		if json.Unmarshal(t.Config, &snapshot) == nil && snapshot.Tool.RedactInput {
			auditInput = jsontext.Value(`"[REDACTED]"`)
		}
	}
	t, args, err := s.catalog.ResolveCall(ctx, t, args)
	if err != nil {
		return runtime.Operation{AuditInput: auditInput}, err
	}
	frozen, err := json.Marshal(t)
	if err != nil {
		return runtime.Operation{AuditInput: auditInput}, err
	}
	return runtime.Operation{Definition: frozen, AuditInput: auditInput, ReadOnly: t.ReadOnly, Script: t.DefinitionID == "plugin", InvokeWithReceipt: func(ctx context.Context, state *runtime.State, id string) (jsontext.Value, int, error) {
		current, _, err := s.catalog.RuntimeContext(ctx)
		if err != nil {
			return nil, 0, err
		}
		if origin := model.RequestOriginFrom(current); !t.ReadOnly && origin.EntryID != "" {
			current = model.WithDefaultRequestID(current, model.DeriveRequestID(origin, state.NextWriteSequence()))
		}
		ctx = morningtool.RuntimeCallContext(current, base.ToolCallID(id))
		raw, receiptBytes, err := s.catalog.ExecuteWithReceipt(ctx, t, args)
		if raw == "" {
			return nil, 0, err
		}
		if jsontext.Value(raw).IsValid() {
			return jsontext.Value(raw), receiptBytes, err
		}
		value, encodeErr := json.Marshal(raw)
		if encodeErr != nil {
			return value, 0, errors.Join(err, encodeErr)
		}
		return value, 0, err
	}}, nil
}

type modelInput struct {
	Parallel     bool   `json:"parallel,omitzero"`
	ContinueFrom string `json:"continueFrom,omitempty"`
	Correction   string `json:"correction,omitempty"`
	// Decision selects the recorded score operation on the same model boundary.
	Decision bool `json:"decision,omitzero"`
	// State holds decision material; it grants no authority.
	State map[string]string `json:"state,omitempty"`
	// ReturnErrors exposes known no-effect model failures for bounded method recovery.
	ReturnErrors bool `json:"returnErrors,omitzero"`
	// Media contains source attachments resolved by the existing model media transport.
	Media []llm.MediaRef `json:"media,omitempty"`
	// Prepare resolves effective model parameters without calling a provider.
	Prepare bool `json:"prepare,omitempty"`
	// Configuration is method-selected data to fingerprint alongside the effective model.
	Configuration jsontext.Value `json:"configuration,omitempty"`
	// IfModelDigest rejects generation under a different model configuration.
	IfModelDigest string         `json:"ifModelDigest,omitempty"`
	Model         string         `json:"model"`
	Prompt        string         `json:"prompt"`
	Instructions  string         `json:"instructions"`
	Schema        jsontext.Value `json:"schema"`
	Tools         []string       `json:"tools"`
	MaxSteps      int64          `json:"maxSteps"`
}

// agentHost routes every inner model/tool request through the same State budget and audit tree.
type agentHost struct {
	service      *Service
	state        *runtime.State
	parent       string
	limitations  []string
	unreadMedia  []llm.MediaTransfer
	decision     map[string]string
	returnErrors bool
	continued    bool
	// callable lists the dotted catalog tools agent.run granted; call reaches only these.
	callable []agenttool.ResolvedTool
}

// scopedCall declares a call dispatcher limited to the dotted tools agent.run listed, carrying their compact schemas
// since a nested Agent has no search; ResolveCall always replaces it with the granted target before execution.
func scopedCall(callable []agenttool.ResolvedTool) agenttool.ResolvedTool {
	dispatcher := agenttool.ResolvedTool{ID: "call", Name: "Call granted tool", TimeoutSeconds: 1, InputSchema: jsontext.Value(`{"type":"object","required":["name","args"],"additionalProperties":false,"properties":{"name":{"type":"string"},"args":{"type":"object"}}}`)}
	var b strings.Builder
	b.WriteString("Call one of these tools as {name, args}; no other name is available.")
	readOnly := true
	for _, t := range callable {
		fmt.Fprintf(&b, "\n- %s: %s Input schema: %s", t.ID, t.Description, t.InputSchema)
		readOnly = readOnly && t.ReadOnly
		dispatcher.TimeoutSeconds = max(dispatcher.TimeoutSeconds, t.TimeoutSeconds)
	}
	dispatcher.Description, dispatcher.ReadOnly = b.String(), readOnly
	return dispatcher
}

// ResolveCall selects the granted target of a nested call before hooks, recording and effect accounting.
func (h *agentHost) ResolveCall(ctx context.Context, selected agenttool.ResolvedTool, args jsontext.Value) (agenttool.ResolvedTool, jsontext.Value, error) {
	if selected.ID != "call" {
		return selected, args, nil
	}
	var in struct {
		Name string         `json:"name"`
		Args jsontext.Value `json:"args"`
	}
	if err := json.Unmarshal(args, &in, json.RejectUnknownMembers(true)); err != nil {
		return selected, args, agenttool.Correctable(errors.ErrInvalidArgument.Wrap(err, "Invalid call arguments"))
	}
	names := make([]string, 0, len(h.callable))
	for _, t := range h.callable {
		if t.ID == in.Name {
			return h.service.catalog.ResolveCall(ctx, selected, args)
		}
		names = append(names, t.ID)
	}
	if normalizer, ok := h.service.catalog.(interface{ NormalizeBuiltinName(string) string }); ok {
		if aliasTarget := normalizer.NormalizeBuiltinName(in.Name); aliasTarget != in.Name {
			for _, t := range h.callable {
				if t.ID == aliasTarget {
					return h.service.catalog.ResolveCall(ctx, selected, args)
				}
			}
		}
	}
	return selected, args, agenttool.Correctable(errors.ErrInvalidArgument.New("This Agent may call only: " + strings.Join(names, ", ")))
}

var errModelTimeout = stderrors.New("model request exceeded its 600-second deadline")

func onlyModelTimeout(err error) bool {
	for err != nil {
		switch cause := err.(type) {
		case interface{ Unwrap() []error }:
			children := cause.Unwrap()
			if len(children) != 1 {
				return false
			}
			err = children[0]
		default:
			return agenttool.IsCorrectable(err) && errors.Is(err, errModelTimeout)
		}
	}
	return false
}

func (h *agentHost) Execute(ctx context.Context, t agenttool.ResolvedTool, args jsontext.Value) (string, error) {
	ctx = morningtool.WithModelToolCallMode(ctx)
	op, err := h.service.catalogOperation(ctx, t, args)
	if err != nil {
		return "", err
	}
	op.AgentTool = true
	value, err := h.state.Perform(ctx, h.parent, t.ID, args, op)
	if err == nil && (model.IsMCPServerTool(t.ID) || t.ID == "mcp.resource_read" || t.ID == "mcp.resource_list" || t.ID == "mcp.resource_templates") && value.Kind() == '"' {
		var text string
		if json.Unmarshal(value, &text) == nil {
			return text, nil
		}
	}
	return string(value), err
}

// Generate resolves the private model operation through the per-call Agent host; JavaScript cannot call it directly.
func (h *agentHost) Generate(ctx context.Context, req llm.Request, emit func(llm.Event) error) (llm.Response, error) {
	raw, err := json.Marshal(req)
	if err != nil {
		return llm.Response{}, err
	}
	var response llm.Response
	_, err = h.state.Perform(ctx, h.parent, "llm.request", raw, runtime.Operation{ReadOnly: true, ModelContinuation: h.continued, Invoke: func(ctx context.Context, _ *runtime.State, _ string) (jsontext.Value, error) {
		current, _, err := h.service.catalog.RuntimeContext(ctx)
		if err != nil {
			return nil, err
		}
		if !auth.FromContext(current).IsAdmin() {
			return nil, errors.ErrPermissionDenied
		}
		if h.state.RunOwned() {
			var cancel context.CancelFunc
			current, cancel = context.WithTimeoutCause(current, 600*time.Second, errModelTimeout)
			defer cancel()
		}
		for _, media := range req.Media {
			if media.Transport == "unread" {
				h.unreadMedia = append(h.unreadMedia, media)
				h.limitations = append(h.limitations, "Attachment unread: "+media.Reason)
			}
		}
		if h.decision != nil {
			decisions, ok := h.service.models.(interface {
				DecideResolved(context.Context, llm.ResolvedModel, string, map[string]string) (llm.Decision, error)
			})
			if !ok {
				return nil, agenttool.Correctable(errors.ErrUnavailable.New("Decision model capability is unavailable"))
			}
			decision, dErr := decisions.DecideResolved(current, req.Model, req.Instructions, h.decision)
			if dErr != nil {
				err = dErr
			} else {
				text, encodeErr := json.Marshal(map[string]any{"score": decision.Score, "kind": decision.Kind})
				if encodeErr != nil {
					err = encodeErr
				} else {
					response = llm.Response{Status: "completed", Text: string(text), Message: llm.TextMessage(llm.RoleAssistant, string(text)), Usage: decision.Usage}
				}
			}
		} else {
			response, err = h.service.model.Generate(current, req, emit)
		}
		if collector := model.RunCollectorFrom(current); collector != nil && response.Usage != nil {
			collector.AddUsage(response.Usage)
		}
		if errors.Is(context.Cause(current), errModelTimeout) {
			return nil, agenttool.Correctable(errors.ErrUpstreamTimeout.Wrap(errModelTimeout, "Model request exceeded its 600-second deadline"))
		}
		if err != nil && h.returnErrors && recoverableModelFailure(current, err) {
			err = agenttool.Correctable(err)
		}
		value, encodeErr := json.Marshal(response)
		if encodeErr != nil {
			return value, errors.Join(err, encodeErr)
		}
		return value, err
	}})
	return response, err
}

func recoverableModelFailure(ctx context.Context, err error) bool {
	if ctx.Err() != nil {
		return false
	}
	switch errors.Describe(err).Kind {
	case errors.Upstream, errors.UpstreamTimeout, errors.Unavailable, errors.InvalidArgument, errors.ResourceExhausted:
		return true
	default:
		return false
	}
}

// Close joins runtime work before the assembly closes Agent and receipt storage.
func (s *Service) Close() { s.engine.Close() }
