package agent

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"strings"
	"time"

	agentdb "github.com/vibeidle/morning/internal/agent/db"
	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	"github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/trace"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

type recording struct {
	service        *Service
	active         *activeCall
	call           Call
	store          *agentdb.Store
	initial        agentmodel.Entry
	receipt        agentmodel.Execution
	lastModel      agentmodel.Entry
	lastCompaction agentmodel.Entry
	refs           []base.TraceContentID
	inputs         [][]byte
	prepared       []pendingSteer
}

func (r *recording) entry(role, source string) agentmodel.Entry {
	return agentmodel.Entry{ID: base.NewAgentEntryID(), SessionID: r.active.handle.SessionID, InputEntryID: r.active.handle.InputEntryID, Kind: "message", Role: role, Source: source, RunID: r.call.RunID, StepRunID: r.call.StepRunID}
}
func (r *recording) content(data []byte) trace.Content {
	return agentdb.NewContent(r.active.handle.SessionID, "json", data)
}

// start records frozen configuration separately from messages and media. Tool definitions are rebuilt from the saved tools and hooks stay in memory.
func (r *recording) start(ctx context.Context) error {
	if r.call.RestartEntryID != "" {
		return r.restore(ctx)
	}
	cfg := r.call.Request
	raw, err := json.Marshal(struct {
		References        []Reference         `json:"references,omitempty"`
		Model             llm.ResolvedModel   `json:"model"`
		Instructions      string              `json:"instructions"`
		CacheKey          string              `json:"cacheKey,omitempty"`
		OutputSchema      jsontext.Value      `json:"outputSchema,omitempty"`
		Strict            bool                `json:"strict"`
		TextToolAmbiguous bool                `json:"textToolAmbiguous,omitempty"`
		TextTool          string              `json:"textTool,omitempty"`
		DisableTools      bool                `json:"disableTools"`
		Tools             []tool.ResolvedTool `json:"tools"`
		Management        bool                `json:"management"`
		ReadOnly          bool                `json:"readOnly"`
		MaxSteps          int64               `json:"maxSteps"`
		TimeoutSeconds    int64               `json:"timeoutSeconds"`
	}{r.call.References, cfg.Model.Model, cfg.Model.Instructions, cfg.Model.CacheKey, cfg.Model.OutputSchema, cfg.Model.Strict, cfg.Model.TextToolAmbiguous, cfg.Model.TextTool, cfg.Model.DisableTools, cfg.Tools, cfg.Management, cfg.ReadOnly, cfg.MaxSteps, cfg.TimeoutSeconds})
	if err != nil {
		return err
	}
	r.receipt = agentmodel.Execution{Config: raw, Status: "running", StartedAt: now(), OutputEntryIDs: []base.AgentEntryID{}, Limitations: []string{}}
	r.initial = r.entry("user", "input")
	r.initial.HostMessageID = r.call.HostMessageID
	r.initial.ID = r.active.handle.InputEntryID
	if r.call.CheckpointHost != nil {
		checkpoint := &agentmodel.Checkpoint{Host: r.call.CheckpointHost, Phase: agentmodel.PhaseModel, StepsLeft: cfg.MaxSteps, ToolsLeft: MaxToolCalls}
		if cfg.TimeoutSeconds > 0 {
			checkpoint.Deadline = r.receipt.StartedAt.Add(time.Duration(cfg.TimeoutSeconds) * time.Second)
		}
		r.receipt.Checkpoint = checkpoint
		r.initial.Status = "running"
	}
	r.initial.Execution, err = sqltype.EncodeJSON(r.receipt)
	if err != nil {
		return err
	}
	data, err := json.Marshal(r.call.Request.Model.Messages)
	if err != nil {
		return err
	}
	content := r.content(data)
	r.initial.ContentID = content.ID
	if r.call.ResumeEntryID != "" {
		return r.store.ClaimResume(ctx, &r.initial, content.ID, data)
	}
	if r.call.ProjectInput != nil {
		staged := r.initial
		staged.Status, staged.Execution = "abandoned", sqltype.JSON{}
		if err := r.store.Append(ctx, &staged, content); err != nil {
			return err
		}
		if err := r.call.ProjectInput(r.active.handle); err != nil {
			return err
		}
		r.initial.Seq, r.initial.CreatedAt = staged.Seq, staged.CreatedAt
		return r.store.AcceptProjectedInput(ctx, r.initial)
	}
	return r.store.Append(ctx, &r.initial, content)
}

func (r *recording) run(ctx context.Context, call Call) (Result, error) {
	defer func() { r.service.mu.Lock(); r.active.accepting = false; r.service.mu.Unlock() }()
	req := call.Request
	if checkpoint := r.receipt.Checkpoint; checkpoint != nil {
		req.TimeoutSeconds = 0
		if !checkpoint.Deadline.IsZero() {
			var cancel context.CancelFunc
			ctx, cancel = context.WithDeadline(ctx, checkpoint.Deadline)
			defer cancel()
		}
	}
	// Load from storage once; the initial input has already been appended exactly once.
	var pending []string
	if checkpoint := r.receipt.Checkpoint; checkpoint != nil {
		for _, toolCall := range checkpoint.Calls {
			pending = append(pending, toolCall.ID)
		}
	}
	input, _, err := r.store.Messages(ctx, r.initial.SessionID, pending...)
	if err != nil {
		return Result{}, err
	}
	req.Model.Messages = input
	original := req.Hooks
	req.Hooks.Prepare = func(ctx context.Context, request llm.Request) (llm.Request, error) {
		request = r.prepareSteers(request)
		var err error
		request, err = r.compact(ctx, request)
		if err != nil {
			return request, err
		}
		if original.Prepare != nil {
			request, err = original.Prepare(ctx, request)
			if err != nil {
				return request, err
			}
		}

		return r.prepareSteers(request), nil
	}
	req.Hooks.Continue = func(ctx context.Context) (bool, error) {
		more := false
		if original.Continue != nil {
			var err error
			more, err = original.Continue(ctx)
			if err != nil {
				return false, err
			}
		}
		r.service.mu.Lock()
		defer r.service.mu.Unlock()
		if len(r.active.pending) > 0 || more {
			return true, nil
		}
		r.active.accepting = false
		return false, nil
	}
	runner := New(r, call.Tools)
	runner.recording = r
	boundary, err := r.hookBoundary(r.initial)
	if err != nil {
		return Result{}, err
	}
	ctx = context.WithValue(ctx, hookBoundaryKey{}, boundary)
	return runner.Run(ctx, req, call.Emit)
}

// finish preserves the durable outcomes of accepted supplementary inputs even when preparation fails.
func (r *recording) finish(result Result, callErr error) error {
	r.service.mu.Lock()
	r.active.accepting = false
	r.active.pending = nil
	r.service.mu.Unlock()
	r.receipt.Status, r.receipt.Error = terminal(callErr)
	if result.AwaitingInput && callErr == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, err := r.store.Blocking(ctx, r.initial.SessionID)
		cancel()
		if err == nil {
			r.receipt.Status = "awaiting_input"
		} else if !errors.Is(err, errors.ErrNotFound) {
			return err
		}
	}
	r.receipt.FinishedAt = now()
	if r.receipt.Checkpoint != nil {
		r.receipt.Checkpoint.Phase = agentmodel.PhaseFinished
		r.initial.Status = r.receipt.Status
	}
	r.receipt.Limitations = result.Limitations
	if r.lastModel.ID != "" {
		r.receipt.OutputEntryIDs = []base.AgentEntryID{r.lastModel.ID}
	}
	var err error
	r.initial.Execution, err = sqltype.EncodeJSON(r.receipt)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return r.store.Finish(ctx, r.initial)
}

// prepareSteers takes only this boundary's inputs; durable entries remain excluded until a model request is ready.
func (r *recording) prepareSteers(request llm.Request) llm.Request {
	r.service.mu.Lock()
	pending := r.active.pending
	r.active.pending = nil
	r.service.mu.Unlock()
	for _, p := range pending {
		request.Messages = append(request.Messages, p.message)
	}
	r.prepared = append(r.prepared, pending...)
	return request
}

// Generate records the actual request while retaining stable media references in storage.
func (r *recording) Generate(ctx context.Context, req llm.Request, emit func(llm.Event) error) (llm.Response, error) {
	return r.generate(ctx, req, emit, false)
}
func (r *recording) generate(ctx context.Context, req llm.Request, emit func(llm.Event) error, compaction bool) (llm.Response, error) {
	row := r.entry("assistant", "model")
	if compaction {
		row.Kind = "compaction"
		row.Role = ""
	}
	row.ModelID = req.Model.ModelID
	row.ProviderID = req.Model.ProviderID
	row.ForwardID = req.Model.ForwardID
	row.Status = "running"
	row.StartedAt = now()
	wire := req
	var err error
	if r.service.PrepareMedia != nil {
		wire, req, err = r.service.PrepareMedia(ctx, req)
		if err != nil {
			return llm.Response{}, err
		}
	}
	params, err := llm.RequestParameters(req)
	if err != nil {
		return llm.Response{}, err
	}
	estimate, err := wire.EstimateInput()
	if err != nil {
		return llm.Response{}, err
	}
	snapshot := agentmodel.RequestSnapshot{InputEstimate: estimate, Media: req.Media, Parameters: params, Inputs: []agentmodel.RequestPart{}}
	durable := r.receipt.Checkpoint != nil && !compaction
	if durable {
		prepared := req
		prepared.Model, prepared.Messages, prepared.Truncated, prepared.Media = llm.ResolvedModel{}, nil, nil, nil
		snapshot.Prepared = &prepared
	}
	var contents []trace.Content
	refs := make([]base.TraceContentID, len(req.Messages))
	inputs := make([][]byte, len(req.Messages))
	for i, m := range req.Messages {
		item, err := json.Marshal(m)
		if err != nil {
			return llm.Response{}, err
		}
		inputs[i] = item
		if i < len(r.inputs) && bytes.Equal(item, r.inputs[i]) {
			refs[i] = r.refs[i]
		} else {
			content := r.content(item)
			contents = append(contents, content)
			refs[i] = content.ID
		}
		snapshot.Inputs = append(snapshot.Inputs, agentmodel.RequestPart{ContentID: refs[i], Truncated: slices.Contains(req.Truncated, i)})
	}
	data, err := json.Marshal(snapshot)
	if err != nil {
		return llm.Response{}, err
	}
	request := r.content(data)
	row.RequestContentID = request.ID
	contents = append(contents, request)
	if durable {
		if err := wire.CheckInputBudget(); err != nil {
			return llm.Response{}, err
		}
		next := *r.receipt.Checkpoint
		next.Phase, next.ModelEntryID, next.Retried = agentmodel.PhaseInFlight, row.ID, false
		next.StepsLeft--
		ids, host := r.steerIDs()
		if err := r.appendBoundary(ctx, &row, next, ids, contents...); err != nil {
			return llm.Response{}, err
		}
		r.inputs, r.refs, r.prepared = inputs, refs, nil
		if len(host) > 0 && r.call.OnSteerConsumed != nil {
			if err := r.call.OnSteerConsumed(context.WithValue(ctx, entryContextKey{}, row.ID), host); err != nil {
				return llm.Response{}, err
			}
		}
		return r.completeModel(ctx, row, wire, emit, false, nil)
	}
	if err := r.store.Append(ctx, &row, contents...); err != nil {
		return llm.Response{}, err
	}
	r.inputs, r.refs = inputs, refs

	if err == nil {
		err = wire.CheckInputBudget()
		if err == nil && !compaction && len(r.prepared) > 0 {
			ids, host := r.steerIDs()
			err = r.store.ConsumeSteers(ctx, ids, row.ID)
			if err == nil && len(host) > 0 && r.call.OnSteerConsumed != nil {
				err = r.call.OnSteerConsumed(context.WithValue(ctx, entryContextKey{}, row.ID), host)
			}
			if err == nil {
				r.prepared = nil
			}
		}
		if err == nil && !compaction {
			err = r.store.ConsumeDeferred(ctx, row.SessionID, row.ID)
		}
	}
	return r.completeModel(ctx, row, wire, emit, compaction, err)
}

func (r *recording) completeModel(ctx context.Context, row agentmodel.Entry, wire llm.Request, emit func(llm.Event) error, compaction bool, err error) (llm.Response, error) {
	var response llm.Response
	if err == nil {
		modelCtx := context.WithValue(ctx, entryContextKey{}, row.ID)
		if compaction {
			modelCtx = context.WithValue(modelCtx, compactionContextKey{}, true)
		}
		response, err = r.call.Model.Generate(modelCtx, wire, emit)
	}
	if r.receipt.Checkpoint != nil && errors.Is(context.Cause(ctx), errStopping) {
		return llm.Response{}, context.Cause(ctx)
	}
	if err == nil {
		err = ctx.Err()
	}
	row.FinishedAt = now()
	row.ReportedModel = response.Model
	row.ProviderRequestID = response.ID
	if response.Usage != nil {
		var e error
		row.Usage, e = sqltype.EncodeJSON(*response.Usage)
		err = errors.Join(err, e)
	}
	if len(response.Metadata) > 0 {
		row.Metadata, err = mergeJSON(response.Metadata, err)
	}
	output := []llm.Message{}
	if len(response.Message.Parts) > 0 {
		output = append(output, response.Message)
	}
	if response.HostFeedback != "" {
		output = append(output, llm.TextMessage(llm.RoleHost, response.HostFeedback))
	}
	data, encodeErr := json.Marshal(output)
	err = errors.Join(err, encodeErr)
	content := r.content(data)
	row.ContentID = content.ID
	if compaction {
		content = agentdb.NewContent(row.SessionID, "text", []byte(response.Text))
		row.ContentID = content.ID
	}
	if compaction && err == nil && (strings.TrimSpace(response.Text) == "" || response.Status != "completed") {
		err = errors.ErrUpstream.New("Compaction did not produce a complete summary")
	}
	row.Status, row.Error = terminal(err)
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if r.receipt.Checkpoint != nil && !compaction {
		next := *r.receipt.Checkpoint
		next.Phase, next.Calls, next.NextTool, next.ToolEntryID = agentmodel.PhaseResponse, response.ToolCalls, 0, ""
		next.Feedback = response.HostFeedback != ""
		if err != nil {
			next.Phase, next.Failure, next.Outcome = agentmodel.PhaseFinished, row.Error, row.Status
		}
		err = errors.Join(err, r.finishBoundary(finish, row, next, content))
	} else {
		err = errors.Join(err, r.store.Finish(finish, row, content))
	}
	if compaction {
		r.lastCompaction = row
	} else {
		r.lastModel = row
	}
	return response, err
}

func mergeJSON(raw jsontext.Value, err error) (sqltype.JSON, error) {
	v, e := sqltype.ParseJSON(raw)
	return v, errors.Join(err, e)
}

// startTool records every requested call by provider identity, including validation failures and unexecuted siblings.
type recordedTool struct {
	Tool      tool.ResolvedTool `json:"tool"`
	Kind      string            `json:"kind,omitempty"`
	Input     string            `json:"input,omitempty"`
	Transport string            `json:"transport,omitempty"`
	Arguments jsontext.Value    `json:"arguments,omitzero"`
}

func (r *recording) startTool(ctx context.Context, call llm.ToolCall, t tool.ResolvedTool, skipped, resolved bool) (agentmodel.Entry, error) {
	row := r.entry("tool", "tool")
	row.AssistantEntryID, row.ProviderCallID, row.ToolID = r.lastModel.ID, call.ID, cmp.Or(t.ID, call.Name)
	row.Status = "running"
	if !skipped && resolved && r.receipt.Checkpoint != nil {
		row.Status = "guarding"
	} else if !skipped {
		row.StartedAt = now()
	}
	raw, err := json.Marshal(recordedTool{t, call.Kind, call.Input, call.Transport, call.Arguments})
	if err != nil {
		return row, err
	}
	request := r.content(raw)
	row.RequestContentID = request.ID
	if checkpoint := r.receipt.Checkpoint; checkpoint != nil && !skipped {
		next := *checkpoint
		next.ToolEntryID = row.ID
		err = r.appendBoundary(ctx, &row, next, nil, request)
	} else {
		err = r.store.Append(ctx, &row, request)
	}
	return row, err
}

func (r *recording) saveRawTool(ctx context.Context, row *agentmodel.Entry, raw []byte) error {
	content := r.content(raw)
	updated := *row
	updated.ContentID = content.ID
	if err := r.store.Finish(ctx, updated, content); err != nil {
		return errors.ErrInternal.Wrap(err, "Raw tool result could not be recorded")
	}
	*row = updated
	return nil
}

func (r *recording) finishTool(ctx context.Context, row agentmodel.Entry, call llm.ToolCall, raw []byte, output ToolResult, advance, exhaustTools bool, fatal error) error {
	row.FinishedAt = now()
	data, err := json.Marshal([]llm.Message{toolMessage(call, output)})
	if err != nil {
		return err
	}
	var contents []trace.Content
	if row.ContentID == "" {
		content := r.content(raw)
		row.ContentID = content.ID
		contents = append(contents, content)
	}
	if !bytes.Equal(raw, data) {
		transformed := r.content(data)
		row.ModelContentID = transformed.ID
		contents = append(contents, transformed)
	}
	if checkpoint := r.receipt.Checkpoint; checkpoint != nil && advance {
		next := *checkpoint
		next.ToolEntryID = ""
		next.NextTool++
		if fatal != nil {
			next.Failure = row.Error
		}
		if next.NextTool == len(next.Calls) && next.Failure == "" {
			next.Phase, next.Calls, next.NextTool = agentmodel.PhaseModel, nil, 0
			if exhaustTools {
				next.ToolsLeft = 0
			}
		}
		return r.finishBoundary(ctx, row, next, contents...)
	}
	return r.store.Finish(ctx, row, contents...)
}

// toolResultText returns the tool result text seen by the model; media does not enter block content.
func toolResultText(result ToolResult) string {
	if len(result.Content) == 0 {
		return result.Text
	}
	var text strings.Builder
	for _, part := range result.Content {
		if part.Type == llm.PartText {
			text.WriteString(part.Text)
		}
	}
	return text.String()
}
