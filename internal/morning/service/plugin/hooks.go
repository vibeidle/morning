package plugin

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/vibeidle/morning/internal/agent"
	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelclient"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/model"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	runtime "github.com/vibeidle/morning/internal/script"
	runtimemodel "github.com/vibeidle/morning/internal/script/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

const maxBeforeSendPayloadBytes = 1 << 20

type hookRuntime interface {
	RunHook(context.Context, runtime.Request, runtime.Records) (runtime.Result, error)
}

type hookStat struct {
	calls     int64
	totalMs   int64
	maxMs     int64
	failures  int
	lastError string
}

func (s *Service) hookSummaries(name string, hooks map[string]model.PluginHook) []model.PluginHookSummary {
	s.mu.Lock()
	defer s.mu.Unlock()
	var summaries []model.PluginHookSummary
	for _, point := range slices.Sorted(maps.Keys(hooks)) {
		hook := hooks[point]
		stat := s.hookStats[name][point]
		var avgMs int64
		if stat.calls > 0 {
			avgMs = stat.totalMs / stat.calls
		}
		summaries = append(summaries, model.PluginHookSummary{
			Point:     point,
			Script:    hook.Script,
			Order:     hook.Order,
			TimeoutMs: hookTimeout(hook),
			Tools:     slices.Clone(hook.Tools),
			OnError:   hook.OnError,
			Calls:     stat.calls,
			AvgMs:     avgMs,
			MaxMs:     stat.maxMs,
			Failures:  stat.failures,
			LastError: stat.lastError,
		})
	}
	return summaries
}

func hookTimeout(hook model.PluginHook) int {
	if hook.TimeoutMs != nil && *hook.TimeoutMs > 0 {
		return *hook.TimeoutMs
	}
	return defaultHookTimeoutMs
}

func checkHookReplacement(ctx context.Context, name string) error {
	if scope, ok := ctx.Value(execKey{}).(execScope); ok && runtime.InHook(ctx) && scope.name == name {
		return agenttool.Deny("An Agent hook cannot replace its own package")
	}
	return nil
}

func (s *Service) recordHookStat(name, point string, ms int64, failure string) {
	if ms < 0 {
		ms = 0
	}
	s.mu.Lock()
	if s.hookStats == nil {
		s.hookStats = make(map[string]map[string]hookStat)
	}
	if s.hookStats[name] == nil {
		s.hookStats[name] = make(map[string]hookStat)
	}
	stat := s.hookStats[name][point]
	stat.calls++
	stat.totalMs += ms
	if ms > stat.maxMs {
		stat.maxMs = ms
	}
	if failure != "" {
		stat.failures++
		stat.lastError = failure
	}
	s.hookStats[name][point] = stat
	s.mu.Unlock()
	if failure != "" {
		s.RecordLog(name, model.PluginLogEntry{
			Source:  "hook",
			Level:   "error",
			Frame:   point,
			Message: failure,
		})
	}
}

func (s *Service) AgentHooks(readOnly bool) agent.Hooks {
	return agent.Hooks{
		Prepare: func(ctx context.Context, req llm.Request) (llm.Request, error) {
			input := func() any {
				return struct {
					Instructions string        `json:"instructions"`
					Messages     []llm.Message `json:"messages"`
					Tools        []llm.Tool    `json:"tools"`
					Step         int64         `json:"step"`
				}{req.Instructions, req.Messages, req.Tools, agent.HookStep(ctx)}
			}
			err := s.runHooks(ctx, model.HookPrepare, "", readOnly, input, func(output jsontext.Value) (string, error) {
				var result struct {
					AppendInstructions string        `json:"appendInstructions"`
					AppendMessages     []llm.Message `json:"appendMessages"`
				}
				if err := decodeHookOutput(output, &result); err != nil {
					return "", err
				}
				for _, message := range result.AppendMessages {
					if message.Role != llm.RoleUser && message.Role != llm.RoleHost || len(message.Parts) == 0 {
						return "", errors.ErrInvalidArgument.New("Hook messages must be user or host text")
					}
					for _, part := range message.Parts {
						if part.Type != llm.PartText {
							return "", errors.ErrInvalidArgument.New("Hook messages must contain text parts only")
						}
					}
				}
				if result.AppendInstructions != "" {
					req.Instructions += "\n" + result.AppendInstructions
				}
				for _, message := range result.AppendMessages {
					parts := make([]llm.Part, len(message.Parts))
					for index, part := range message.Parts {
						parts[index] = llm.Part{Type: llm.PartText, Text: part.Text}
					}
					agent.AppendHookMessages(ctx, &req, []llm.Message{{Role: message.Role, Parts: parts}})
				}
				if result.AppendInstructions != "" || len(result.AppendMessages) > 0 {
					return "append", nil
				}
				return "unchanged", nil
			})
			return req, err
		},
		BeforeTool: func(ctx context.Context, tool agenttool.ResolvedTool, args jsontext.Value) (jsontext.Value, error) {
			currentArgs := slices.Clone(args)
			var selectedSchema *jsonschema.Schema
			if tool.Kind != llm.ToolCustom && len(tool.InputSchema) > 0 {
				var err error
				selectedSchema, err = agenttool.CompileSchema(tool.InputSchema)
				if err != nil {
					return nil, err
				}
			}
			boundParams := protectedWorkspaceParameters(tool)
			var origParams map[string]jsontext.Value
			if len(boundParams) > 0 && len(args) > 0 {
				_ = json.Unmarshal(args, &origParams)
			}
			err := s.runHooks(ctx, model.HookBefore, tool.ID, readOnly, func() any {
				return map[string]any{"tool": tool.ID, "args": currentArgs, "readOnly": tool.ReadOnly}
			}, func(output jsontext.Value) (string, error) {
				var result struct {
					Deny        *string         `json:"deny"`
					ReplaceArgs *jsontext.Value `json:"replaceArgs"`
				}
				if err := decodeHookOutput(output, &result); err != nil {
					return "", err
				}
				if result.Deny != nil && result.ReplaceArgs != nil {
					return "", errors.ErrInvalidArgument.New("tool.before hook cannot return both deny and replaceArgs")
				}
				if result.Deny != nil {
					if strings.TrimSpace(*result.Deny) == "" {
						return "", errors.ErrInvalidArgument.New("Deny requires a reason")
					}
					return "deny", denied(*result.Deny)
				}
				if result.ReplaceArgs != nil {
					if tool.Kind == llm.ToolCustom {
						return "", errors.ErrInvalidArgument.New("tool.before replaceArgs is only supported for JSON tools")
					}
					raw := *result.ReplaceArgs
					if len(raw) == 0 || !raw.IsValid() || raw.Kind() != '{' {
						return "", errors.ErrInvalidArgument.New("tool.before replaceArgs must be a JSON object")
					}
					if err := checkProtectedWorkspaceParams(boundParams, origParams, raw); err != nil {
						return "", err
					}
					if selectedSchema != nil {
						if err := agenttool.ValidateJSON(selectedSchema, raw); err != nil {
							return "", errors.ErrInvalidArgument.Wrap(err, "tool.before replaceArgs failed schema validation")
						}
					}
					currentArgs = slices.Clone(raw)
					return "replace", nil
				}
				return "allow", nil
			})
			return currentArgs, err
		},
		AfterTool: func(ctx context.Context, tool agenttool.ResolvedTool, result agent.ToolResult) (agent.ToolResult, error) {
			err := s.runHooks(ctx, model.HookAfter, tool.ID, readOnly, func() any {
				text := result.Text
				if len(result.Content) > 0 {
					var content strings.Builder
					for _, part := range result.Content {
						if part.Type == llm.PartText {
							content.WriteString(part.Text)
						}
					}
					text = content.String()
				}
				return map[string]string{"tool": tool.ID, "output": text}
			}, func(output jsontext.Value) (string, error) {
				var replacement struct {
					ReplaceOutput *string `json:"replaceOutput"`
				}
				if err := decodeHookOutput(output, &replacement); err != nil {
					return "", err
				}
				if replacement.ReplaceOutput == nil {
					return "unchanged", nil
				}
				result.Text = *replacement.ReplaceOutput
				if len(result.Content) > 0 {
					parts := slices.DeleteFunc(slices.Clone(result.Content), func(part llm.Part) bool { return part.Type == llm.PartText })
					result.Content = append([]llm.Part{{Type: llm.PartText, Text: result.Text}}, parts...)
				}
				return "replace", nil
			})
			return result, err
		},
	}
}

type executedHookRevision struct {
	Package  string `json:"package"`
	Epoch    string `json:"epoch"`
	Revision string `json:"revision"`
	Order    int    `json:"order"`
}

func computeHookRevision(executed []executedHookRevision) string {
	if len(executed) == 0 {
		return ""
	}
	raw, _ := json.Marshal(executed)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// BeforeSend runs ordered message.before_send plugin hooks and returns the final JSON-encoded contents, whether they were modified, the deterministic hook revision, or a structured deny error.
func (s *Service) BeforeSend(ctx context.Context, input model.BeforeSendInput) (model.BeforeSendResult, error) {
	if model.InBeforeSendHook(ctx) {
		return model.BeforeSendResult{}, errors.ErrPermissionDenied.New("message.send is unavailable inside message.before_send hooks")
	}
	hookCtx := morningtool.WithAccess(
		auth.LocalContext(model.WithBeforeSendHook(agent.WithoutHookBoundary(ctx))),
		morningtool.Access{Subject: auth.LocalAdmin, Management: true},
	)
	contentsJSON := slices.Clone(input.Contents)
	replaced := false
	var executed []executedHookRevision
	err := s.runHooksWithObserver(hookCtx, model.HookBeforeSend, "", false, func() any {
		cur := input
		cur.Contents = contentsJSON
		return cur
	}, func(output jsontext.Value) (string, error) {
		var result struct {
			Deny            *string                      `json:"deny"`
			ReplaceContents *[]channelclient.SendContent `json:"replaceContents"`
		}
		if err := decodeHookOutput(output, &result); err != nil {
			return "", err
		}
		if result.Deny != nil && result.ReplaceContents != nil {
			return "", errors.ErrInvalidArgument.New("message.before_send hook cannot return both deny and replaceContents")
		}
		if result.Deny != nil {
			if strings.TrimSpace(*result.Deny) == "" {
				return "", errors.ErrInvalidArgument.New("Deny requires a reason")
			}
			return "deny", denied(*result.Deny)
		}
		if result.ReplaceContents != nil {
			next := *result.ReplaceContents
			req := channelclient.SendReq{
				SessionID:       input.SessionID,
				SubsessionID:    input.SubsessionID,
				AnchorMessageID: input.AnchorMessageID,
				Contents:        next,
				Options:         input.Options,
			}
			if err := channelclient.ValidateSendRequest(req); err != nil {
				return "", errors.ErrInvalidArgument.Wrap(err, "message.before_send replaceContents failed validation")
			}
			encoded, err := json.Marshal(req)
			if err != nil {
				return "", errors.ErrInvalidArgument.Wrap(err, "message.before_send replaceContents encoding failed")
			}
			if len(encoded) > maxBeforeSendPayloadBytes {
				return "", errors.ErrContentTooLarge.New("message.before_send replaceContents exceeds 1 MiB limit")
			}
			nextJSON, err := json.Marshal(next)
			if err != nil {
				return "", errors.ErrInvalidArgument.Wrap(err, "message.before_send replaceContents encoding failed")
			}
			contentsJSON = nextJSON
			replaced = true
			return "replace", nil
		}
		return "allow", nil
	}, func(info executedHookRevision) {
		executed = append(executed, info)
	})
	if err != nil {
		return model.BeforeSendResult{}, err
	}
	return model.BeforeSendResult{
		Contents:     contentsJSON,
		Replaced:     replaced,
		HookRevision: computeHookRevision(executed),
	}, nil
}

func protectedWorkspaceParameters(selected agenttool.ResolvedTool) map[string]struct{} {
	if selected.DefinitionID != "plugin" {
		return nil
	}
	snapshot, err := functionSnapshot(selected)
	if err != nil {
		return nil
	}
	if len(snapshot.Tool.Parameters) == 0 && len(snapshot.Bindings) == 0 {
		return nil
	}
	protected := make(map[string]struct{}, len(snapshot.Tool.Parameters)+len(snapshot.Bindings))
	for name := range snapshot.Tool.Parameters {
		protected[name] = struct{}{}
	}
	for name := range snapshot.Bindings {
		protected[name] = struct{}{}
	}
	return protected
}

func checkProtectedWorkspaceParams(protected map[string]struct{}, orig map[string]jsontext.Value, raw jsontext.Value) error {
	if len(protected) == 0 {
		return nil
	}
	var updated map[string]jsontext.Value
	if err := json.Unmarshal(raw, &updated); err != nil {
		return errors.ErrInvalidArgument.Wrap(err, "tool.before replaceArgs must be a JSON object")
	}
	for name := range protected {
		origVal, hadOrig := orig[name]
		newVal, hasNew := updated[name]
		if hadOrig != hasNew || (hadOrig && !canonicalJSONEqual(origVal, newVal)) {
			return errors.ErrInvalidArgument.New("tool.before hook cannot modify bound workspace parameter: " + name)
		}
	}
	return nil
}

func canonicalJSONEqual(a, b jsontext.Value) bool {
	ca := slices.Clone(a)
	cb := slices.Clone(b)
	if ca.Canonicalize() != nil || cb.Canonicalize() != nil {
		return bytes.Equal(bytes.TrimSpace(a), bytes.TrimSpace(b))
	}
	return bytes.Equal(ca, cb)
}

func decodeHookOutput(raw jsontext.Value, value any) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	if err := json.Unmarshal(raw, value, json.RejectUnknownMembers(true)); err != nil {
		return errors.ErrInvalidArgument.Wrap(err, "Invalid hook result")
	}
	return nil
}

type denied string

func (d denied) Error() string { return string(d) }

type hookCandidate struct {
	name  string
	order int
	row   model.PluginPackage
}

func (s *Service) hookCandidateOrder(ctx context.Context, row model.PluginPackage, point string) (model.PluginPackage, int) {
	if row.Enabled && row.IsLiveDirectory() {
		for range 2 {
			updatedRow, order, resolved, retry := func() (model.PluginPackage, int, bool, bool) {
				admitted, err := s.admitCall(ctx, row.Name, true)
				if err != nil {
					return row, 0, false, false
				}
				defer admitted.release()
				latest, err := s.packageRow(admitted.ctx, row.Name)
				if err != nil {
					if errors.Is(admittedCause(admitted.ctx, err), errUpdated) && ctx.Err() == nil {
						return row, 0, false, true
					}
					return row, 0, false, false
				}
				if !latest.Enabled || !latest.IsLiveDirectory() {
					return latest, 0, false, false
				}
				dir := s.packageDirectory(latest)
				if s.cachedMatches(admitted.cached, latest, dir) {
					if h, ok := admitted.cached.bundle.Manifest.Hooks[point]; ok {
						return latest, h.Order, true, false
					}
					return latest, 0, true, false
				}
				live, liveErr := readManifest(dir)
				if errors.Is(context.Cause(admitted.ctx), errUpdated) && ctx.Err() == nil {
					return latest, 0, false, true
				}
				if liveErr == nil {
					if h, ok := live.Hooks[point]; ok {
						return latest, h.Order, true, false
					}
				}
				return latest, 0, false, false
			}()
			if retry {
				continue
			}
			row = updatedRow
			if resolved {
				return row, order
			}
			break
		}
	}
	if manifest, err := row.Manifest.Decode[model.PluginManifest](); err == nil {
		if h, ok := manifest.Hooks[point]; ok {
			return row, h.Order
		}
	}
	return row, 0
}

func isBeforeHookPoint(point string) bool {
	return point == model.HookBefore || point == model.HookBeforeSend
}

// runHooks honors a recorded veto or unfinished guard even if its plugin has since been removed.
func (s *Service) runHooks(ctx context.Context, point, tool string, readOnly bool, input func() any, accept func(jsontext.Value) (string, error)) error {
	return s.runHooksWithObserver(ctx, point, tool, readOnly, input, accept, nil)
}

func (s *Service) runHooksWithObserver(ctx context.Context, point, tool string, readOnly bool, input func() any, accept func(jsontext.Value) (string, error), observe func(executedHookRevision)) error {
	ctx, _, err := s.adminContext(ctx)
	if err != nil {
		if point == model.HookBeforeSend {
			return err
		}
		return ctx.Err()
	}
	rows, err := s.packages(ctx)
	if err != nil {
		if isBeforeHookPoint(point) {
			return errors.ErrUnavailable.Wrap(err, "Cannot collect tool guards")
		}
		return ctx.Err()
	}
	history := make(map[string]agentmodel.HookRecord)
	for _, record := range agent.HookHistory(ctx, point) {
		if point == model.HookBefore && (record.Decision == "running" || record.Decision == "deny") {
			if record.Decision == "deny" || record.FinishedAt.IsZero() {
				reason := cmp.Or(record.Rejection, "the previous guard invocation has no completion record")
				return agenttool.Deny("denied by " + record.Package + ": " + reason)
			}
		}
		history[record.Package] = record
	}
	current := make(map[string]model.PluginPackage, len(rows))
	for _, row := range rows {
		current[row.Name] = row
	}
	for name := range history {
		if _, exists := current[name]; !exists {
			current[name] = model.PluginPackage{Name: name}
		}
	}
	candidates := make([]hookCandidate, 0, len(current))
	for name, row := range current {
		latestRow, order := s.hookCandidateOrder(ctx, row, point)
		candidates = append(candidates, hookCandidate{
			name:  name,
			order: order,
			row:   latestRow,
		})
	}
	slices.SortFunc(candidates, func(a, b hookCandidate) int {
		return cmp.Or(cmp.Compare(a.order, b.order), strings.Compare(a.name, b.name))
	})
	for _, candidate := range candidates {
		name, row := candidate.name, candidate.row
		previous, recorded := history[name]
		if recorded {
			if point == model.HookBefore {
				if previous.Canceled {
					continue
				}
				if !row.Enabled {
					if previous.Decision == "replace" && len(previous.Output) > 0 {
						if _, err := accept(previous.Output); err != nil {
							return err
						}
					}
					continue
				}
			} else {
				if len(previous.Output) > 0 && !previous.Canceled {
					if _, err := accept(previous.Output); err != nil {
						return err
					}
				}
				continue
			}
		}
		if !row.Enabled {
			continue
		}
		manifest, err := row.Manifest.Decode[model.PluginManifest]()
		if err != nil {
			return err
		}
		if _, declared := manifest.Hooks[point]; !declared && !row.IsLiveDirectory() {
			continue
		}
		if err := s.invokeHook(ctx, point, tool, row, readOnly, input, accept, previous, observe); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func (s *Service) invokeHook(ctx context.Context, point, tool string, row model.PluginPackage, readOnly bool, input func() any, accept func(jsontext.Value) (string, error), previous agentmodel.HookRecord, observe func(executedHookRevision)) error {
	admitted, err := s.admitCall(ctx, row.Name, true)
	if err != nil {
		return err
	}
	defer admitted.release()

	current, err := s.packageRow(admitted.ctx, row.Name)
	if err != nil {
		err = admittedCause(admitted.ctx, err)
	}
	if errors.Is(err, errors.ErrNotFound) || err == nil && !current.Enabled {
		return nil
	}
	if err != nil {
		if !errors.Is(err, errUpdated) {
			return err
		}
		current = row
	}
	manifest, mErr := current.Manifest.Decode[model.PluginManifest]()
	if mErr != nil {
		return mErr
	}
	declaration, declared := manifest.Hooks[point]
	var cached *cachedBundle
	if err == nil {
		current, cached, err = s.acceptedBundleEntry(admitted.ctx, current, functionEntry{}, admitted.cached, admitted.gen)
		if err != nil {
			err = admittedCause(admitted.ctx, err)
		}
		if err == nil {
			declaration, declared = cached.bundle.Manifest.Hooks[point]
		}
	}
	if !declared || len(declaration.Tools) > 0 && !slices.Contains(declaration.Tools, tool) {
		return nil
	}
	var revision string
	if err == nil {
		revision = cached.digest
	} else {
		revision = current.Digest
	}
	if err == nil && agent.DurableHooks(ctx) {
		if previous.Package != "" && previous.Epoch == current.Epoch && previous.Revision == revision {
			if point == model.HookBefore && previous.Decision == "replace" && len(previous.Output) > 0 {
				if _, err := accept(previous.Output); err != nil {
					return err
				}
			}
			return nil
		}
	}
	started := time.Now()
	timeoutMs := min(int64(hookTimeout(declaration)), math.MaxInt64/int64(time.Millisecond))
	timed, stop := context.WithTimeout(admitted.ctx, time.Duration(timeoutMs)*time.Millisecond)
	defer stop()
	invocation := timed
	var codes map[string]string
	if err == nil {
		codes, err = s.codes(invocation, current, cached.bundle, cached.digest)
		if err != nil {
			err = admittedCause(invocation, err)
		}
	}
	journal := hookWrites{record: agentmodel.HookRecord{Package: row.Name, Epoch: current.Epoch, Revision: revision, Point: point}, save: agent.NewHookRecord(ctx), started: started}
	durable := agent.DurableHooks(ctx)
	if durable {
		s.mu.Lock()
		cause := context.Cause(admitted.ctx)
		updating := s.updating[row.Name] != nil
		if cause == nil && !updating {
			admitted.call.persistCancel = func(ctx context.Context) error {
				return journal.cancel(ctx, isBeforeHookPoint(point) && declaration.OnError != "allow")
			}
		}
		s.mu.Unlock()
		if cause != nil {
			err = cause
			if errors.Is(cause, errUpdated) {
				journal.record.Canceled = true
			}
		} else if updating {
			err = errUpdated
			journal.record.Canceled = true
		} else if startErr := journal.start(invocation); startErr != nil {
			if errors.Is(startErr, errUpdated) {
				err = errUpdated
				journal.record.Canceled = true
			} else {
				return errors.ErrInternal.Wrap(startErr, "Could not record plugin hook admission")
			}
		}
	}
	if err == nil {
		if cause := context.Cause(invocation); cause != nil {
			err = cause
		}
	}
	if err == nil {
		err = s.executeHook(invocation, current.Name, current.Epoch, declaration.Script, codes[declaration.Script], readOnly, input(), &journal)
	}
	journal.mu.Lock()
	if cause := context.Cause(invocation); cause != nil {
		err = cause
	}
	if errors.Is(err, errUpdated) {
		journal.record.Canceled = true
	}
	if journal.record.Canceled {
		err = errUpdated
	}
	if durable && journal.record.StartedAt.IsZero() {
		journal.record.StartedAt = sqltype.NormalizeTime(started)
	}
	decision := ""
	if err == nil {
		decision, err = accept(journal.output)
	}
	var rejection string
	var failure string
	explicit, isDeny := err.(denied)
	if isDeny {
		rejection = explicit.Error()
	} else if err != nil {
		failure = hookErrorText(err)
		decision = "error"
		if isBeforeHookPoint(point) && declaration.OnError != "allow" {
			decision, rejection = "deny", failure
		}
	}
	journal.record.Decision, journal.record.Ms = decision, time.Since(started).Milliseconds()
	journal.record.Rejection = rejection
	if durable && err == nil && (point != model.HookBefore || decision == "replace") {
		journal.record.Output = journal.output
	}
	if durable {
		journal.record.FinishedAt = sqltype.NormalizeTime(time.Now())
	}
	if len(journal.record.Writes) > 0 {
		journal.record.FinishedAt = sqltype.NormalizeTime(time.Now())
		journal.record.WriteStatus = "completed"
		if context.Cause(invocation) != nil || journal.record.Canceled || journal.err != nil {
			journal.record.WriteStatus = "unknown"
		} else if err != nil && !isDeny {
			journal.record.WriteStatus = "failed"
		}
	}
	finish, release := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer release()
	saveErr := errors.Join(journal.err, journal.save(finish, journal.record))
	durationMs := journal.record.Ms
	journal.mu.Unlock()
	s.recordHookStat(row.Name, point, durationMs, failure)
	if err := saveErr; err != nil {
		return errors.ErrInternal.Wrap(err, "Could not record plugin hook")
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if rejection != "" {
		if point == model.HookBeforeSend {
			return model.ErrPluginSendDenied.New("denied by " + row.Name + ": " + rejection)
		}
		return agenttool.Deny("denied by " + row.Name + ": " + rejection)
	}
	if observe != nil {
		observe(executedHookRevision{
			Package:  row.Name,
			Epoch:    current.Epoch,
			Revision: revision,
			Order:    declaration.Order,
		})
	}
	return nil
}

func (s *Service) executeHook(ctx context.Context, pkgName, epoch, script, code string, readOnly bool, input any, journal *hookWrites) error {
	runner, ok := s.runtime.(hookRuntime)
	if !ok {
		return errors.ErrUnavailable.New("Plugin hook runtime is unavailable")
	}
	ctx, access, err := s.adminContext(ctx)
	if err != nil {
		return err
	}
	access.Management = true
	ctx = morningtool.WithAccess(ctx, access)

	hookExtraCheck := func(ctx context.Context, operation string, operationReadOnly bool) error {
		switch operation {
		case morningtool.TriggerOperation:
			return agenttool.Deny("Operation is unavailable to Agent hooks")
		}
		if model.InBeforeSendHook(ctx) && operation == channelclient.ToolMessageSend {
			return agenttool.Deny("message.send is unavailable inside message.before_send hooks")
		}
		if readOnly && !operationReadOnly {
			return agenttool.Deny("Read-only Agent hook cannot write")
		}
		return context.Cause(ctx)
	}
	entered, err := s.enterPlugin(ctx, pkgName, enterPluginOptions{
		hook:          true,
		readOnly:      readOnly,
		expectedEpoch: epoch,
		extraCheck:    hookExtraCheck,
	})
	if err != nil {
		return err
	}
	defer entered.release()
	ctx = entered.ctx

	raw, err := json.Marshal(input)
	if err != nil {
		return err
	}
	environment, err := json.Marshal(map[string]jsontext.Value{"config": jsontext.Value(cmp.Or(string(entered.effectiveConfig), "{}"))})
	if err != nil {
		return err
	}
	var auditEnvironment jsontext.Value
	if len(entered.auditConfig) > 0 {
		auditEnvironment, err = json.Marshal(map[string]jsontext.Value{"config": entered.auditConfig})
		if err != nil {
			return err
		}
	}
	secretValues := entered.secretValues
	result, err := runner.RunHook(ctx, runtime.Request{Installed: true, Filename: script, Code: code, Input: raw, Environment: environment, AuditEnvironment: auditEnvironment, SecretValues: secretValues}, journal)
	journal.output = result.Output
	return err
}

func hookErrorText(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "hook timed out"
	}
	report := errors.Describe(err)
	return strings.ReplaceAll(cmp.Or(report.Detail, report.Message), "\x00", "")
}

type hookWrites struct {
	mu      sync.Mutex
	begun   bool
	aborted bool
	record  agentmodel.HookRecord
	save    func(context.Context, agentmodel.HookRecord) error
	started time.Time
	output  jsontext.Value
	err     error
}

func (w *hookWrites) start(ctx context.Context) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.aborted {
		return errUpdated
	}
	w.record.StartedAt, w.record.Decision = sqltype.NormalizeTime(w.started), "running"
	if w.save != nil {
		if err := w.save(ctx, w.record); err != nil {
			return err
		}
	}
	w.begun = true
	return nil
}

func (w *hookWrites) cancel(ctx context.Context, deny bool) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.begun {
		w.aborted = true
		w.record.Canceled = true
		return nil
	}
	if !w.record.FinishedAt.IsZero() {
		return nil
	}
	next := w.record
	next.Canceled, next.Decision = true, "error"
	if deny {
		next.Decision, next.Rejection = "deny", hookErrorText(errUpdated)
	}
	if w.save != nil {
		if err := w.save(ctx, next); err != nil {
			return err
		}
	}
	w.record = next
	return nil
}

func (w *hookWrites) Save(ctx context.Context, row runtimemodel.Record) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.record.Canceled && row.Status == "running" {
		return errUpdated
	}
	index := slices.IndexFunc(w.record.Writes, func(ref agentmodel.HookWrite) bool { return ref.CallID == row.ID })
	if index == -1 && row.Status != "running" {
		return nil
	}
	ref := agentmodel.HookWrite{CallID: row.ID, Operation: row.Name}
	var input struct {
		RequestID string `json:"requestID"`
	}
	_ = json.Unmarshal([]byte(row.Input), &input)
	ref.RequestID = input.RequestID
	if index == -1 {
		w.record.Writes = append(w.record.Writes, ref)
	} else {
		var output model.WorkspaceWriteResult
		if json.Unmarshal([]byte(row.Output), &output) == nil && output.RequestID != "" {
			ref.RequestID = output.RequestID
			for _, item := range output.Items {
				if item.RowID != "" && (item.Status == "applied" || item.Status == "unchanged") {
					ref.RowIDs = append(ref.RowIDs, item.RowID)
				}
			}
		}
		w.record.Writes[index] = ref
	}
	w.record.StartedAt = sqltype.NormalizeTime(w.started)
	w.record.WriteStatus = "unknown"
	if !w.record.Canceled {
		w.record.Decision = "running"
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	w.err = errors.Join(w.err, w.save(saveCtx, w.record))
	return w.err
}
