package agent

import (
	"context"
	"encoding/json/v2"
	"strings"

	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/trace"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func (r *recording) restore(ctx context.Context) error {
	input, err := r.store.Entry(ctx, r.call.RestartEntryID)
	if err != nil {
		return err
	}
	receipt, err := input.Execution.Decode[agentmodel.Execution]()
	if err != nil {
		return err
	}
	if input.SessionID != r.active.handle.SessionID || input.CancelRequested || receipt.Status != "running" || receipt.Checkpoint == nil {
		return errors.ErrConflict.New("Agent execution is not resumable")
	}
	r.initial, r.receipt = input, receipt
	next := *receipt.Checkpoint
	next.ResumeCount++
	if next.ModelEntryID != "" {
		r.lastModel, err = r.store.Entry(ctx, next.ModelEntryID)
		if err != nil {
			return err
		}
	}
	steers, err := r.store.UnconsumedSteers(ctx, input.ID)
	if err != nil {
		return err
	}
	for _, row := range steers {
		value, err := r.store.Content(ctx, row.ContentID)
		if err != nil {
			return err
		}
		messages, err := llm.DecodeMessages([]byte(value.Data))
		if err != nil {
			return err
		}
		if len(messages) != 1 {
			return errors.ErrInternal.New("Invalid stored steering input")
		}
		r.active.pending = append(r.active.pending, pendingSteer{message: messages[0], entry: row, notification: row.Source == "notification" || row.HostMessageID == ""})
	}
	notice := r.entry("", "restart")
	notice.Kind, notice.Status = "notice", "succeeded"
	if next.Phase == agentmodel.PhaseInFlight {
		notice.AssistantEntryID = next.ModelEntryID
	}
	return r.appendBoundary(ctx, &notice, next, nil)
}

func (r *recording) commit(next agentmodel.Checkpoint, save func(*agentmodel.Entry) error) error {
	receipt := r.receipt
	receipt.Checkpoint = &next
	input := r.initial
	var err error
	input.Execution, err = sqltype.EncodeJSON(receipt)
	if err == nil {
		err = save(&input)
	}
	if err == nil {
		r.receipt, r.initial = receipt, input
	}
	return err
}

func (r *recording) appendBoundary(ctx context.Context, row *agentmodel.Entry, next agentmodel.Checkpoint, steers []base.AgentEntryID, contents ...trace.Content) error {
	return r.commit(next, func(input *agentmodel.Entry) error {
		return r.store.AppendCheckpoint(ctx, row, input, steers, contents...)
	})
}

func (r *recording) finishBoundary(ctx context.Context, row agentmodel.Entry, next agentmodel.Checkpoint, contents ...trace.Content) error {
	return r.commit(next, func(input *agentmodel.Entry) error { return r.store.FinishCheckpoint(ctx, row, input, contents...) })
}

func (r *recording) advance(ctx context.Context, next agentmodel.Checkpoint) error {
	return r.commit(next, func(input *agentmodel.Entry) error { return r.store.SaveCheckpoint(ctx, *input) })
}

func (r *recording) storedResponse(ctx context.Context) (llm.Response, error) {
	row := r.lastModel
	items, err := r.store.EntryMessages(ctx, row)
	if err != nil {
		return llm.Response{}, err
	}
	checkpoint := r.receipt.Checkpoint
	response := llm.Response{ID: row.ProviderRequestID, Model: row.ReportedModel, Status: "completed", ToolCalls: checkpoint.Calls}
	for _, message := range items {
		if message.Role == llm.RoleAssistant {
			response.Message, response.Text = message, message.Text()
		} else if checkpoint.Feedback {
			response.HostFeedback = message.Text()
		}
	}
	return response, nil
}

func (r *recording) retryModel(ctx context.Context, emit func(llm.Event) error) (llm.Response, error) {
	next := *r.receipt.Checkpoint
	if next.Retried {
		return llm.Response{}, ErrInterrupted.New("The same model step was interrupted twice")
	}
	row := r.lastModel
	value, err := r.store.Content(ctx, row.RequestContentID)
	if err != nil {
		return llm.Response{}, err
	}
	var snapshot agentmodel.RequestSnapshot
	if err := json.Unmarshal([]byte(value.Data), &snapshot); err != nil || snapshot.Prepared == nil {
		return llm.Response{}, ErrInterrupted.New("The saved model request is unavailable")
	}
	req := *snapshot.Prepared
	req.Model = r.call.Request.Model.Model
	for index, part := range snapshot.Inputs {
		value, err := r.store.Content(ctx, part.ContentID)
		if err != nil {
			return llm.Response{}, err
		}
		var message llm.Message
		if err := json.Unmarshal([]byte(value.Data), &message); err != nil {
			return llm.Response{}, err
		}
		req.Messages = append(req.Messages, message)
		if part.Truncated {
			req.Truncated = append(req.Truncated, index)
		}
	}
	if next.ToolsLeft <= 0 && !req.DisableTools {
		req.DisableTools = true
		if !strings.Contains(req.Instructions, FinalInstructions) {
			req.Instructions += FinalInstructions
		}
		if _, err := fitInput(&req); err != nil {
			return llm.Response{}, err
		}
	}
	wire := req
	if r.service.PrepareMedia != nil {
		wire, _, err = r.service.PrepareMedia(ctx, req)
		if err != nil {
			return llm.Response{}, err
		}
	}
	next.Retried = true
	if err := r.advance(ctx, next); err != nil {
		return llm.Response{}, err
	}
	return r.completeModel(ctx, row, wire, emit, false, nil)
}

// ErrInterrupted indicates that a previous process's execution cannot continue safely.
var ErrInterrupted = errors.Define("agent.interrupted", errors.Unavailable, "Agent execution interrupted", "Start a new turn to continue.")

func (r *recording) steerIDs() ([]base.AgentEntryID, []agentmodel.Entry) {
	ids := make([]base.AgentEntryID, 0, len(r.prepared))
	var host []agentmodel.Entry
	for _, steer := range r.prepared {
		ids = append(ids, steer.entry.ID)
		if steer.entry.HostMessageID != "" {
			host = append(host, steer.entry)
		}
	}
	if len(host) > 0 && r.lastModel.ID == "" {
		host = append([]agentmodel.Entry{r.initial}, host...)
	}
	return ids, host
}
