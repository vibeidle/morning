package agent

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	stderrors "errors"
	"strings"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"

	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	"github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// callTool separates an execution outcome from recording failures before deciding whether the loop may continue.
// Only a complete no-effect tool outcome can clear this call's provisional write mark. Failures in recording or AfterTool end the turn.
// Retrying a failed record write neither repeats the tool nor recovers the turn.
func (r *Runner) callTool(ctx context.Context, result *Result, hooks Hooks, call llm.ToolCall, selected tool.ResolvedTool, schema *jsonschema.Schema, stopped error, advanceStopped bool) (ToolResult, error) {
	executionCall := call
	var row agentmodel.Entry
	var storedRaw []byte
	reusing := false
	if r.recording != nil && stopped == nil {
		if checkpoint := r.recording.receipt.Checkpoint; checkpoint != nil && checkpoint.ToolEntryID != "" {
			var err error
			row, err = r.recording.store.Entry(ctx, checkpoint.ToolEntryID)
			if err != nil {
				return ToolResult{}, err
			}
			reusing = true
			if row.ContentID != "" {
				value, err := r.recording.store.Content(ctx, row.ContentID)
				if err != nil {
					return ToolResult{}, err
				}
				storedRaw = []byte(value.Data)
			}
			value, err := r.recording.store.Content(ctx, row.RequestContentID)
			if err != nil {
				return ToolResult{}, err
			}
			var saved recordedTool
			if err := json.Unmarshal([]byte(value.Data), &saved); err != nil {
				return ToolResult{}, err
			}
			selected, executionCall.Arguments = saved.Tool, saved.Arguments
			if row.Status == "running" && row.ContentID == "" {
				return r.unknownTool(ctx, hooks, row, call)
			}
			if selected.ID != "" && selected.Kind != llm.ToolCustom {
				schema, err = tool.CompileSchema(selected.InputSchema)
				if err != nil {
					return ToolResult{}, err
				}
			}
		}
	}
	var resolutionErr error
	if stopped == nil && selected.ID != "" && !reusing {
		if resolver, ok := r.tools.(CallResolver); ok {
			if err := validateCall(call, selected, schema); err != nil {
				resolutionErr = tool.Correctable(err)
			} else {
				var args jsontext.Value
				selected, args, resolutionErr = resolver.ResolveCall(ctx, selected, call.CallArguments())
				if call.Kind != llm.ToolCustom {
					executionCall.Arguments = args
				}
				if resolutionErr == nil && selected.Kind != llm.ToolCustom {
					schema, resolutionErr = tool.CompileSchema(selected.InputSchema)
				}
			}
		}
	}
	boundary := &hookBoundary{}
	if r.recording != nil {
		if !reusing {
			recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			var err error
			row, err = r.recording.startTool(recordCtx, executionCall, selected, stopped != nil, resolutionErr == nil)
			cancel()
			if err != nil {
				return failedToolResult(ToolResult{}, err, false, false), err
			}
		}
		ctx = context.WithValue(ctx, entryContextKey{}, row.ID)
		var err error
		boundary, err = r.recording.hookBoundary(row)
		if err != nil {
			return failedToolResult(ToolResult{}, err, false, false), err
		}
	}
	ctx = context.WithValue(ctx, hookBoundaryKey{}, boundary)
	ctx = context.WithValue(ctx, toolCallContextKey{}, call.ID)
	ctx = context.WithValue(ctx, toolMetadataKey{}, toolMetadata{name: selected.ID, row: &row})
	previousWriteAttempted := result.WriteAttempted
	ctx, effects := tool.TrackEffects(ctx)
	var raw ToolResult
	var execStart time.Time
	callErr := stopped
	if callErr == nil {
		callErr = resolutionErr
	}
	if len(storedRaw) > 0 {
		items, err := llm.DecodeMessages(storedRaw)
		if err != nil || len(items) != 1 {
			return ToolResult{}, ErrInterrupted.New("The saved raw tool result is unavailable")
		}
		raw = ToolResult{Content: items[0].Parts, Text: items[0].Text(), IsError: items[0].IsError}
		result.WriteAttempted = result.WriteAttempted || !selected.ReadOnly
	} else if callErr == nil {
		execStart = now()
		raw, callErr = r.invokeTool(ctx, result, hooks, &executionCall, selected, schema, &row)
	}
	if boundary.durable && errors.Is(context.Cause(ctx), errStopping) {
		return ToolResult{}, context.Cause(ctx)
	}
	if deferred, ok := stderrors.AsType[*tool.Deferred](callErr); ok && ctx.Err() == nil && r.recording != nil {
		result.WriteAttempted = result.WriteAttempted || boundary.write
		if err := r.recording.deferTool(ctx, row, call, deferred); err != nil {
			return ToolResult{}, err
		}
		result.AwaitingInput = true
		if hooks.ToolResult != nil {
			hooks.ToolResult(ctx, ToolProjection{AssistantEntryID: row.AssistantEntryID, ProviderCallID: call.ID, Status: "pending"})
		}
		return ToolResult{}, nil
	}
	var rawData []byte
	var rawMarshalErr error
	if r.recording != nil {
		var err error
		rawData, err = json.Marshal([]llm.Message{toolMessage(call, raw)})
		if err != nil {
			rawMarshalErr = err
			callErr = errors.Join(callErr, err)
		}
	}
	var recordErr error
	afterToolFailed := false
	output := raw
	rawText := toolResultText(raw)
	if callErr == nil && hooks.AfterTool != nil {
		if r.recording != nil && row.ContentID == "" {
			recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			recordErr = r.recording.saveRawTool(recordCtx, &row, rawData)
			cancel()
		}
		if recordErr == nil {
			output, callErr = hooks.AfterTool(ctx, selected, raw)
			if callErr != nil {
				afterToolFailed = true
			}
		}
	}
	if boundary.durable && errors.Is(context.Cause(ctx), errStopping) {
		return ToolResult{}, context.Cause(ctx)
	}
	outcome := toolOutcomeFatal
	if stopped == nil && callErr != nil {
		outcome = classifyToolError(ctx, callErr, recordErr, rawMarshalErr, afterToolFailed, selected, boundary, effects)
	}
	if callErr != nil {
		output = failedToolResult(raw, callErr, stopped != nil, outcome == toolOutcomeWriteAttempted)
	}
	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	status, message := terminal(callErr)
	if callErr != nil {
		if stopped == nil && outcome != toolOutcomeFatal {
			status = "failed"
		}
		message = toolFailureText(callErr, stopped != nil)
	}
	row.Status, row.Error = status, message
	var fatal error
	if stopped == nil && callErr != nil && outcome == toolOutcomeFatal {
		fatal = callErr
	}
	advance := stopped == nil || advanceStopped
	exhaustTools := stopped != nil && advanceStopped
	if r.recording != nil && recordErr == nil {
		recordErr = r.recording.finishTool(finishCtx, row, call, rawData, output, advance, exhaustTools, fatal)
	}
	if recordErr != nil {
		status, message = terminal(recordErr)
		message = "Tool result could not be recorded: " + message
		output = failedToolResult(output, recordErr, false, false)
		row.Status, row.Error = status, message
		if r.recording != nil {
			recordErr = errors.Join(recordErr, r.recording.finishTool(finishCtx, row, call, rawData, output, advance, exhaustTools, recordErr))
		}
	}
	if hooks.ToolResult != nil {
		started := row.StartedAt
		if started.IsZero() {
			started = execStart
		}
		hooks.ToolResult(finishCtx, ToolProjection{ToolID: selected.ID, Arguments: executionCall.CallArguments(), Metadata: row.Metadata.Bytes(), AssistantEntryID: row.AssistantEntryID, ProviderCallID: call.ID, Status: status, Error: message, Output: toolResultText(output), RawOutput: rawText, DurationMs: toolDurationMs(started, now())})
	}
	if outcome == toolOutcomeWriteAttempted {
		result.WriteAttempted = true
	} else if effects.Complete && recordErr == nil && ctx.Err() == nil {
		result.WriteAttempted = previousWriteAttempted || effects.WriteAttempted
	}
	if outcome == toolOutcomeCleanRecoverable && recordErr == nil && ctx.Err() == nil {
		result.WriteAttempted = previousWriteAttempted
	}
	result.WriteAttempted = result.WriteAttempted || boundary.write
	if outcome == toolOutcomeWriteAttempted || outcome == toolOutcomeCleanRecoverable || stopped != nil {
		callErr = nil
	}
	return output, errors.Join(callErr, recordErr)
}

type toolErrorOutcome int

const (
	toolOutcomeFatal toolErrorOutcome = iota
	toolOutcomeWriteAttempted
	toolOutcomeCleanRecoverable
)

func classifyToolError(ctx context.Context, callErr, recordErr, rawMarshalErr error, afterToolFailed bool, selected tool.ResolvedTool, boundary *hookBoundary, effects *tool.EffectReport) toolErrorOutcome {
	if ctx.Err() != nil || recordErr != nil || rawMarshalErr != nil || afterToolFailed {
		return toolOutcomeFatal
	}
	kind := errors.Describe(callErr).Kind
	if kind == errors.Internal && !tool.IsPanicError(callErr) {
		return toolOutcomeFatal
	}
	if !tool.IsCorrectable(callErr) && (kind == errors.Unauthenticated || kind == errors.PermissionDenied) {
		return toolOutcomeFatal
	}
	if boundary.write || effects.WriteAttempted || (!selected.ReadOnly && !tool.IsCorrectable(callErr) && !tool.IsPreDispatchError(callErr)) {
		return toolOutcomeWriteAttempted
	}
	if tool.IsCorrectable(callErr) || tool.IsPreDispatchError(callErr) || tool.IsPanicError(callErr) || (selected.ReadOnly && kind == errors.DeadlineExceeded) {
		return toolOutcomeCleanRecoverable
	}
	switch kind {
	case errors.InvalidArgument, errors.BadRequest, errors.NotFound, errors.Conflict,
		errors.Upstream, errors.Unavailable, errors.UpstreamTimeout, errors.ResourceExhausted, errors.ContentTooLarge:
		return toolOutcomeCleanRecoverable
	}
	return toolOutcomeFatal
}

func (r *Runner) unknownTool(ctx context.Context, hooks Hooks, row agentmodel.Entry, call llm.ToolCall) (ToolResult, error) {
	const message = "This tool has no completed execution record; do not assume success or retry automatically."
	output := ToolResult{Text: message, IsError: true}
	row.Status, row.Error = "unknown", message
	raw, err := json.Marshal([]llm.Message{toolMessage(call, output)})
	if err != nil {
		return ToolResult{}, err
	}
	if err := r.recording.finishTool(ctx, row, call, raw, output, true, false, nil); err != nil {
		return ToolResult{}, err
	}
	if hooks.ToolResult != nil {
		hooks.ToolResult(ctx, ToolProjection{AssistantEntryID: row.AssistantEntryID, ProviderCallID: call.ID, Status: row.Status, Error: message, Output: message})
	}
	return output, nil
}

func validToolTimeout(selected tool.ResolvedTool) bool {
	if selected.TimeoutSeconds != 0 {
		return selected.TimeoutSeconds > 0
	}
	return selected.DefinitionID == "plugin" && selected.Kind != llm.ToolCustom && strings.Contains(selected.ID, ".")
}

func toolDurationMs(started, finished time.Time) int64 {
	if started.IsZero() || finished.IsZero() || finished.Before(started) {
		return 0
	}
	if d := finished.Sub(started); d > 0 {
		return max(d.Milliseconds(), 1)
	}
	return 0
}

type toolCheckpointKey struct{}

type toolMetadataKey struct{}
type toolMetadata struct {
	name string
	row  *agentmodel.Entry
}

func RecordToolMetadata(ctx context.Context, name string, value any) error {
	owner, ok := ctx.Value(toolMetadataKey{}).(toolMetadata)
	if !ok || owner.name != name {
		return nil
	}
	metadata, err := sqltype.EncodeJSON(value)
	if err == nil {
		owner.row.Metadata = metadata
	}
	return err
}

type toolCheckpoint struct {
	name string
	save func(context.Context, string) error
}

func CheckpointToolOutput(ctx context.Context, name, output string) error {
	checkpoint, ok := ctx.Value(toolCheckpointKey{}).(toolCheckpoint)
	if !ok || checkpoint.name != name {
		return nil
	}
	return checkpoint.save(ctx, output)
}

func (r *Runner) invokeTool(ctx context.Context, result *Result, hooks Hooks, call *llm.ToolCall, selected tool.ResolvedTool, schema *jsonschema.Schema, row *agentmodel.Entry) (ToolResult, error) {
	if err := ctx.Err(); err != nil {
		return ToolResult{}, err
	}
	if selected.ID == "" {
		return ToolResult{}, tool.Correctable(errors.ErrNotFound.New("Tool is not selected; choose a tool from the supplied tool definitions"))
	}
	if !validToolTimeout(selected) {
		return ToolResult{}, errors.ErrInvalidArgument.New("Tool timeout must be positive unless an installed function inherits the caller's deadline")
	}
	if err := validateCall(*call, selected, schema); err != nil {
		if !selected.ReadOnly {
			err = tool.PreWriteFailure(err, selected.InputSchema)
		}
		if !tool.IsCorrectable(err) {
			err = tool.Correctable(err)
		}
		return ToolResult{}, err
	}
	args := call.CallArguments()
	if r.tools == nil {
		return ToolResult{}, errors.ErrUnavailable.New("Tool executor is unavailable")
	}
	if hooks.BeforeTool != nil {
		rewritten, err := hooks.BeforeTool(ctx, selected, args)
		if err != nil {
			if tool.IsCorrectable(err) {
				return ToolResult{}, err
			}
			return ToolResult{}, errors.Join(err)
		}
		if len(rewritten) > 0 && !bytes.Equal(rewritten, args) {
			if selected.Kind == llm.ToolCustom {
				return ToolResult{}, errors.ErrInvalidArgument.New("tool.before cannot replace arguments for custom tools")
			}
			updatedCall := *call
			updatedCall.Arguments = rewritten
			if err := validateCall(updatedCall, selected, schema); err != nil {
				return ToolResult{}, errors.ErrInvalidArgument.Wrap(err, "tool.before replaceArgs failed schema validation")
			}
			args = rewritten
			call.Arguments = rewritten
		}
	}
	if err := ctx.Err(); err != nil {
		return ToolResult{}, err
	}
	if r.recording != nil && r.recording.receipt.Checkpoint != nil {
		if err := r.recording.store.StartGuardedTool(ctx, EntryIDFrom(ctx)); err != nil {
			return ToolResult{}, err
		}
		row.Status = "running"
		row.StartedAt = now()
		ctx = context.WithValue(ctx, toolCheckpointKey{}, toolCheckpoint{selected.ID, func(ctx context.Context, output string) error {
			raw, err := json.Marshal([]llm.Message{toolMessage(*call, ToolResult{Text: output})})
			if err != nil {
				return err
			}
			return r.recording.saveRawTool(ctx, row, raw)
		}})
	}
	callCtx := ctx
	if selected.TimeoutSeconds > 0 {
		var cancel context.CancelFunc
		callCtx, cancel = context.WithTimeout(ctx, time.Duration(selected.TimeoutSeconds)*time.Second)
		defer cancel()
	}
	result.WriteAttempted = result.WriteAttempted || !selected.ReadOnly
	output, err := executeTool(callCtx, r.tools, selected, args)
	if cause := callCtx.Err(); cause != nil {
		if !errors.Is(err, cause) || errors.Describe(err).Kind != errors.Describe(cause).Kind {
			err = errors.Join(cause, err)
		}
	}
	return output, err
}

func toolFailureText(err error, skipped bool) string {
	_, detail := terminal(err)
	if errors.Is(err, errAwaitingInput) {
		detail = "Waiting for user input"
	}
	detail = strings.TrimSpace(detail)
	if !strings.HasSuffix(detail, ".") && !strings.HasSuffix(detail, "!") && !strings.HasSuffix(detail, "?") {
		detail += "."
	}
	note := "Tool failed: " + detail
	if skipped {
		return "Tool not executed because the turn ended: " + detail
	}
	var errorCode, reason, hint, expected string
	var retryable bool
	if tagged, ok := errors.AsType[interface {
		error
		Data() map[string]any
	}](err); ok {
		if data := tagged.Data(); len(data) > 0 {
			if value, ok := data["errorCode"].(string); ok {
				errorCode = strings.TrimSpace(value)
			}
			if value, ok := data["reason"].(string); ok {
				reason = strings.TrimSpace(value)
			}
			if value, ok := data["hint"].(string); ok {
				hint = strings.TrimSpace(value)
			}
			if value, ok := data["expectedInput"].(string); ok {
				expected = strings.TrimSpace(value)
			}
			retryable, _ = data["retryable"].(bool)
		}
	}
	if errorCode != "" {
		note += " Error code: " + errorCode + "."
	}
	if reason != "" {
		note += " Reason: " + reason + "."
	}
	if hint != "" {
		note += " Hint: " + hint
	}
	if expected != "" {
		note += " Expected input: " + expected + "."
	}
	if retryable {
		note += " The target is temporarily unavailable; the same call may succeed later, so tell the user instead of changing arguments."
		return note
	}
	if tool.IsCorrectable(err) {
		if reason == "action_required" || hint != "" {
			note += " Explain the required action to the user based on this hint and do not retry automatically with the same arguments."
		} else if expected != "" || tool.IsPreDispatchError(err) {
			note += " The tool was not executed and no side effects occurred; fix the arguments and retry."
		} else {
			note += " Check the arguments and available resources before making a corrected call."
		}
	} else {
		note += " Do not infer that actions already taken were rolled back, and do not retry automatically."
	}
	return note
}

const writeAttemptedWarning = "Note: this tool failed after execution started and side effects may have occurred; verify current state before retrying or explain the failure to the user.\n"

func failedToolResult(raw ToolResult, err error, skipped, writeAttempted bool) ToolResult {
	note := toolFailureText(err, skipped)
	raw.IsError = true
	if len(raw.Content) > 0 {
		content := make([]llm.Part, 0, len(raw.Content)+2)
		if writeAttempted {
			content = append(content, llm.Part{Type: llm.PartText, Text: writeAttemptedWarning})
		}
		content = append(content, raw.Content...)
		content = append(content, llm.Part{Type: llm.PartText, Text: note})
		raw.Content = content
	} else if raw.Text != "" {
		if writeAttempted {
			raw.Text = writeAttemptedWarning + raw.Text + "\n" + note
		} else {
			raw.Text += "\n" + note
		}
	} else {
		if writeAttempted {
			raw.Text = writeAttemptedWarning + note
		} else {
			raw.Text = note
		}
	}
	return raw
}

func (r *Runner) endBatch(ctx context.Context, req Request, result *Result, calls []llm.ToolCall, selected map[string]tool.ResolvedTool, cause error) error {
	err := cause
	if r.recording != nil && r.recording.receipt.Checkpoint != nil && len(calls) != 0 && !errors.Is(cause, errAwaitingInput) {
		next := *r.recording.receipt.Checkpoint
		next.Phase = agentmodel.PhaseFinished
		next.Outcome, next.Failure = terminal(cause)
		writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		saveErr := r.recording.advance(writeCtx, next)
		cancel()
		err = errors.Join(err, saveErr)
	}
	for _, call := range calls {
		output, recordErr := r.callTool(ctx, result, req.Hooks, call, selected[call.Name], nil, cause, false)
		result.Messages = append(result.Messages, toolMessage(call, output))
		if recordErr != nil {
			err = errors.Join(err, recordErr)
		}
	}
	return err
}

// skipOverflowBatch records unexecuted calls from an over-budget batch without marking PhaseFinished,
// advancing NextTool per call and transitioning to PhaseModel with ToolsLeft=0 on the last call.
func (r *Runner) skipOverflowBatch(ctx context.Context, req Request, result *Result, calls []llm.ToolCall, selected map[string]tool.ResolvedTool, cause error) error {
	if len(calls) == 0 {
		if r.recording != nil && r.recording.receipt.Checkpoint != nil {
			next := *r.recording.receipt.Checkpoint
			next.Phase, next.Calls, next.NextTool, next.ToolEntryID, next.ToolsLeft = agentmodel.PhaseModel, nil, 0, "", 0
			return r.recording.advance(ctx, next)
		}
		return nil
	}
	for i, call := range calls {
		if err := ctx.Err(); err != nil {
			if r.recording != nil && r.recording.receipt.Checkpoint != nil && errors.Is(context.Cause(ctx), errStopping) {
				return err
			}
			return r.endBatch(ctx, req, result, calls[i:], selected, err)
		}
		output, recordErr := r.callTool(ctx, result, req.Hooks, call, selected[call.Name], nil, cause, true)
		result.Messages = append(result.Messages, toolMessage(call, output))
		if recordErr != nil {
			if r.recording != nil && r.recording.receipt.Checkpoint != nil && errors.Is(context.Cause(ctx), errStopping) {
				return recordErr
			}
			return r.endBatch(ctx, req, result, calls[i+1:], selected, recordErr)
		}
	}
	return nil
}

func validateCall(call llm.ToolCall, selected tool.ResolvedTool, schema *jsonschema.Schema) error {
	if (selected.Kind == llm.ToolCustom) != (call.Kind == llm.ToolCustom) {
		return errors.ErrInvalidArgument.New("Tool call kind does not match its declaration")
	}
	if call.Kind != llm.ToolCustom {
		return tool.ValidateJSON(schema, call.Arguments)
	}
	return nil
}
