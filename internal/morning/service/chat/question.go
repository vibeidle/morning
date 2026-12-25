package chat

import (
	"cmp"
	"context"
	"encoding/json/v2"

	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// Credentials stores secret answers directly in their target, so the plaintext never reaches agent entries or the model.
type Credentials interface {
	UpdateProvider(context.Context, string, model.ProviderUpdate) (model.ModelProvider, error)
}

// storeSecrets writes each secret answer to its target and replaces it with the stored receipt; answers follow question order.
func (s *Service) storeSecrets(ctx context.Context, in model.QuestionInput, answers []model.QuestionAnswer) error {
	for i, q := range in.Questions {
		if q.Type != "secret" {
			continue
		}
		if s.credentials == nil {
			return errors.ErrUnavailable.New("Secret storage is not configured")
		}
		key := answers[i].Text
		if _, err := s.credentials.UpdateProvider(ctx, q.Target.ProviderID, model.ProviderUpdate{APIKey: &key}); err != nil {
			return err
		}
		answers[i] = model.QuestionAnswer{QuestionID: q.ID, OptionIDs: []string{}, Secret: model.QuestionSecretStored}
	}
	return nil
}

// Questions rechecks current management access and projects durable question receipts.
func (s *Service) Questions(ctx context.Context, subject, sessionID string) ([]model.ChatQuestion, error) {
	if _, err := s.chatSession(ctx, subject, model.SessionRef{SessionID: sessionID}); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.listDeferredByKind(ctx, sessionID, agentmodel.DeferredKindQuestion)
	if err != nil {
		return nil, err
	}
	out := make([]model.ChatQuestion, 0, len(rows))
	for _, row := range rows {
		q, err := s.questionProjection(ctx, row, subject)
		if err != nil {
			return nil, err
		}
		out = append(out, q)
	}
	return out, nil
}

func (s *Service) questionProjection(ctx context.Context, row agentmodel.Entry, subject string) (model.ChatQuestion, error) {
	d, err := row.Deferred.Decode[agentmodel.Deferred]()
	if err != nil {
		return model.ChatQuestion{}, err
	}
	var in model.QuestionInput
	if err := json.Unmarshal(d.Input, &in); err != nil {
		return model.ChatQuestion{}, err
	}
	q := model.ChatQuestion{ID: row.ID, SessionID: d.HostSessionID, MessageID: d.HostMessageID, Questions: in.Questions, Status: d.State, CanAnswer: d.State == "pending" && d.Principal == subject, ResumeError: d.ResumeError}
	if len(d.Result) > 0 {
		var result model.QuestionResult
		if err := json.Unmarshal(d.Result, &result); err != nil {
			return q, err
		}
		q.Answers = result.Answers
	}
	if d.ResumeEntryID != "" {
		resume, err := s.agents.Store().Entry(ctx, d.ResumeEntryID)
		if err != nil {
			return q, err
		}
		q.CanResume = resume.Status == "ready" && d.Principal == subject
		if resume.Status == "ready" {
			q.ResumeError = cmp.Or(d.ResumeError, "Answer saved; continuation has not started")
		} else {
			q.ResumeError = ""
		}
	}
	return q, nil
}

// Answer stores the result exactly once, then attempts the separately reserved resume input.
// A pending question cannot be answered until the preceding turn finishes its final projection.
func (s *Service) Answer(ctx context.Context, subject, sessionID string, id base.AgentEntryID, answers []model.QuestionAnswer) (model.ChatQuestion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, row, d, err := s.loadDeferredByKind(ctx, subject, sessionID, id, agentmodel.DeferredKindQuestion)
	if err != nil {
		return model.ChatQuestion{}, err
	}
	if d.State != agentmodel.DeferredStatePending {
		return s.questionProjection(ctx, row, subject)
	}
	if s.agents.Active(row.SessionID) {
		return model.ChatQuestion{}, errors.ErrConflict.New("Question is still being saved; retry after the turn finishes")
	}
	var in model.QuestionInput
	if err := json.Unmarshal(d.Input, &in); err != nil {
		return model.ChatQuestion{}, err
	}
	answers, err = in.ValidateAnswers(answers)
	if err != nil {
		return model.ChatQuestion{}, err
	}
	if err := s.storeSecrets(ctx, in, answers); err != nil {
		return model.ChatQuestion{}, err
	}
	raw, err := json.Marshal(model.QuestionResult{Status: agentmodel.DeferredStateAnswered, Answers: answers})
	if err != nil {
		return model.ChatQuestion{}, err
	}
	row, won, err := s.agents.Store().SettleDeferred(ctx, id, subject, agentmodel.DeferredStateAnswered, raw)
	if err != nil {
		return model.ChatQuestion{}, err
	}
	if won {
		row, err = s.resumeDeferred(ctx, subject, row)
		if err != nil {
			return model.ChatQuestion{}, err
		}
	}
	return s.questionProjection(ctx, row, subject)
}

// ResumeQuestion retries admission with current configuration, never writing another answer.
func (s *Service) ResumeQuestion(ctx context.Context, subject, sessionID string, id base.AgentEntryID) (model.ChatQuestion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, row, d, err := s.loadDeferredByKind(ctx, subject, sessionID, id, agentmodel.DeferredKindQuestion)
	if err != nil {
		return model.ChatQuestion{}, err
	}
	if d.State != agentmodel.DeferredStateAnswered {
		return s.questionProjection(ctx, row, subject)
	}
	row, err = s.resumeDeferred(ctx, subject, row)
	if err != nil {
		return model.ChatQuestion{}, err
	}
	return s.questionProjection(ctx, row, subject)
}

// CancelQuestion settles only the explicitly selected card, never a later question in its session.
func (s *Service) CancelQuestion(ctx context.Context, subject, sessionID string, id base.AgentEntryID) (model.ChatQuestion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, row, d, err := s.loadDeferredByKind(ctx, subject, sessionID, id, agentmodel.DeferredKindQuestion)
	if err != nil {
		return model.ChatQuestion{}, err
	}
	if d.State == agentmodel.DeferredStatePending {
		row, err = s.settleDeferredCard(ctx, row, subject, agentmodel.DeferredStateCanceled)
		if err != nil {
			return model.ChatQuestion{}, err
		}
		s.publishDeferredEvent(ctx, row, "chat_question_canceled")
	}
	return s.questionProjection(ctx, row, subject)
}
