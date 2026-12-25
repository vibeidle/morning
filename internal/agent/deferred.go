package agent

import (
	"context"
	"encoding/json/v2"
	stderrors "errors"

	agentdb "github.com/vibeidle/morning/internal/agent/db"
	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	"github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

var errAwaitingInput = stderrors.New("waiting for user input")

func (r *recording) deferTool(ctx context.Context, row agentmodel.Entry, call llm.ToolCall, d *tool.Deferred) error {
	r.service.mu.Lock()
	defer r.service.mu.Unlock()
	if d.Principal == "" || d.SessionID == "" || !d.Input.IsValid() {
		return errors.ErrInvalidArgument
	}
	row.Status = agentmodel.DeferredStatePending
	kind := d.Kind
	if kind == "" {
		kind = agentmodel.DeferredKindQuestion
	}
	storedCall := call
	if kind == agentmodel.DeferredKindToolApproval {
		storedCall.Arguments = nil
		storedCall.Input = ""
	}
	var err error
	row.Deferred, err = sqltype.EncodeJSON(agentmodel.Deferred{
		Kind:                kind,
		Principal:           d.Principal,
		HostSessionID:       d.SessionID,
		HostMessageID:       d.MessageID,
		Call:                storedCall,
		Input:               d.Input,
		State:               agentmodel.DeferredStatePending,
		BotID:               d.BotID,
		BotStopEpoch:        d.BotStopEpoch,
		ToolID:              d.ToolID,
		ToolTitle:           d.ToolTitle,
		Op:                  d.Op,
		DescriptorDigest:    d.DescriptorDigest,
		AccountFingerprint:  d.AccountFingerprint,
		ArgsDigest:          d.ArgsDigest,
		DisableSessionAllow: d.DisableSessionAllow,
	})
	if err != nil {
		return err
	}
	r.active.accepting = false
	var ids []base.AgentEntryID
	for _, p := range r.active.pending {
		if p.notification {
			ids = append(ids, p.entry.ID)
		}
	}
	if checkpoint := r.receipt.Checkpoint; checkpoint != nil {
		next := *checkpoint
		next.Phase = agentmodel.PhaseFinished
		return r.commit(next, func(input *agentmodel.Entry) error { return r.store.DeferTool(ctx, row, ids, input) })
	}
	return r.store.DeferTool(ctx, row, ids, nil)
}

// Notify persists a host notification even while the session is paused.
// False means it was held for the next execution, true means it was steered.
func (s *Service) Notify(ctx context.Context, id base.AgentSessionID, text, messageID string) (bool, error) {
	err := s.steerMessage(ctx, id, llm.TextMessage(llm.RoleUser, text), messageID, true)
	if err == nil {
		return true, nil
	}
	if !errors.Is(err, errors.ErrConflict) {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.store.Blocking(ctx, id); err != nil {
		if errors.Is(err, errors.ErrNotFound) {
			return false, errors.ErrConflict.New("No active agent call accepts steering")
		}
		return false, err
	}
	raw, err := json.Marshal([]llm.Message{llm.TextMessage(llm.RoleUser, text)})
	if err != nil {
		return false, err
	}
	content := agentdb.NewContent(id, "json", raw)
	row := agentmodel.Entry{SessionID: id, Kind: "message", Role: "user", Source: "notification", Status: "held", HostMessageID: messageID, ContentID: content.ID}
	return false, s.store.Append(ctx, &row, content)
}
