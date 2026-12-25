package chat

import (
	"context"
	"strings"

	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// UpdateSession updates session metadata and per-session model/reasoning/fast preferences without admitting input,
// settling questions, writing back to global ChatConfig, clearing provider_id, or advancing last_message_time.
func (s *Service) UpdateSession(ctx context.Context, subject, sessionID string, update model.ChatSessionUpdate) (model.ChatSession, error) {
	unlock := s.lockForMutation(ctx)
	defer unlock()
	row, err := s.chatSession(ctx, subject, model.SessionRef{SessionID: sessionID})
	if err != nil {
		return row, err
	}
	var dbUpdate model.ChatSessionUpdate
	if update.Name != nil {
		if len([]rune(*update.Name)) > 200 {
			return row, errors.ErrInvalidArgument
		}
		trimmed := strings.TrimSpace(*update.Name)
		check := row
		check.Name = trimmed
		if err := check.Session().Validate(); err != nil {
			return row, errors.ErrInvalidArgument.New("Invalid chat session name")
		}
		dbUpdate.Name = &trimmed
		row.Name = trimmed
	}
	modelToCheck := ""
	if update.ModelID != nil {
		modelToCheck = *update.ModelID
	}
	reasoningToCheck := ""
	if update.Reasoning != nil {
		reasoningToCheck = *update.Reasoning
	}
	if err := s.validateModelRef(ctx, modelToCheck, reasoningToCheck); err != nil {
		return row, err
	}
	if update.ModelID != nil {
		v := *update.ModelID
		dbUpdate.ModelID = &v
		row.ModelID = v
	}
	if update.Reasoning != nil {
		v := *update.Reasoning
		dbUpdate.Reasoning = &v
		row.Reasoning = v
	}
	if update.FastMode != nil {
		v := *update.FastMode
		dbUpdate.FastMode = &v
		row.FastMode = v
	}
	if err := s.store.UpdateChatSession(ctx, sessionID, dbUpdate); err != nil {
		return row, err
	}
	if update.Name != nil {
		s.clearAutoTitle(sessionID)
		s.publishSessionUpdated(ctx, row)
	}
	row.Running = s.isSessionRunning(sessionID)
	return row, nil
}

// DeleteSession cancels any active turn or pending question and deletes chat_sessions, chat_messages, and chat_submessages while preserving agent_sessions audit records.
func (s *Service) DeleteSession(ctx context.Context, subject, sessionID string) error {
	ref := model.SessionRef{SessionID: sessionID}
	if _, err := s.chatSession(ctx, subject, ref); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.agents != nil {
		_, _, _ = s.cancelOrSupersedeBlocking(ctx, ref, blockingCancelOptions{
			policy:            blockingRequestCancel,
			pendingState:      agentmodel.DeferredStateCanceled,
			pendingOrigin:     "chat_session_deleted",
			dispatchingOrigin: "chat_session_deleted",
		})
		if active := s.activeTurn(ref); active != nil {
			_ = s.agents.Cancel(ctx, active.handle.SessionID)
			s.untrack(active)
		}
	}
	s.clearAutoTitle(sessionID)
	return s.store.DeleteChatSession(ctx, sessionID)
}
