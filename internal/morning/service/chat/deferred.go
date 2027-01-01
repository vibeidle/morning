package chat

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"time"

	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

type blockingCancelPolicy int

const (
	blockingRejectDispatching blockingCancelPolicy = iota
	blockingRequestCancel
)

type blockingCancelOptions struct {
	policy            blockingCancelPolicy
	principal         string
	pendingState      string
	pendingOrigin     string
	dispatchingOrigin string
	filter            func(agentmodel.Deferred) bool
}

func (s *Service) questionSession(ctx context.Context, ref model.SessionRef) (base.AgentSessionID, error) {
	if ref.SessionID == "" {
		return "", errors.ErrNotFound
	}
	session, err := s.agents.Store().FindSession(ctx, "chat/"+string(ref.ChannelID), ref.SessionID)
	return session.ID, err
}

func (s *Service) blockingCard(ctx context.Context, ref model.SessionRef) (agentmodel.Entry, bool, error) {
	if s.agents == nil {
		return agentmodel.Entry{}, false, nil
	}
	id, err := s.questionSession(ctx, ref)
	if errors.Is(err, errors.ErrNotFound) {
		return agentmodel.Entry{}, false, nil
	}
	if err != nil {
		return agentmodel.Entry{}, false, err
	}
	row, err := s.agents.Store().Blocking(ctx, id)
	if errors.Is(err, errors.ErrNotFound) {
		return agentmodel.Entry{}, false, nil
	}
	if err != nil {
		return agentmodel.Entry{}, false, err
	}
	return row, true, nil
}

// cancelOrSupersedeBlocking handles an active (pending or dispatching) blocking card for ref under a single policy.
// It returns (found, affected, err), where found reports whether a matching blocking card existed.
func (s *Service) cancelOrSupersedeBlocking(ctx context.Context, ref model.SessionRef, opts blockingCancelOptions) (bool, bool, error) {
	row, found, err := s.blockingCard(ctx, ref)
	if err != nil || !found {
		return false, false, err
	}
	if opts.filter != nil {
		d, dErr := row.Deferred.Decode[agentmodel.Deferred]()
		if dErr != nil || !opts.filter(d) {
			return false, false, nil
		}
	}
	if row.Status == agentmodel.DeferredStateDispatching {
		if opts.policy == blockingRejectDispatching {
			return true, false, errors.ErrConflict.New("Tool action is currently executing; please wait")
		}
		updated, marked, mErr := s.agents.Store().RequestCancelDispatching(ctx, row.ID, opts.principal)
		if mErr != nil {
			return true, false, mErr
		}
		if marked && opts.dispatchingOrigin != "" {
			s.publishDeferredEvent(ctx, updated, opts.dispatchingOrigin)
		}
		return true, marked, nil
	}
	pendingState := cmp.Or(opts.pendingState, agentmodel.DeferredStateCanceled)
	settled, sErr := s.settleDeferredCard(ctx, row, opts.principal, pendingState)
	if sErr != nil {
		return true, false, sErr
	}
	if opts.pendingOrigin != "" {
		s.publishDeferredEvent(ctx, settled, opts.pendingOrigin)
	}
	return true, true, nil
}

func (s *Service) deleteDeferredSecret(ctx context.Context, d agentmodel.Deferred) {
	if s.store == nil || !d.IsToolApproval() || len(d.Input) == 0 {
		return
	}
	var in model.ChatApprovalInput
	if json.Unmarshal(d.Input, &in) == nil && in.SecretRef != "" {
		_ = s.store.DeleteApprovalSecret(ctx, in.SecretRef)
	}
}

// reconcileDeferredAccess cleans up pending deferred entries of ALL kinds (question and tool_approval)
// whose originating principal lost administrator access, and cancels pending tool_approvals whose bound Bot is disabled.
func (s *Service) reconcileDeferredAccess(ctx context.Context, agentSessionID base.AgentSessionID) ([]agentmodel.Entry, error) {
	rows, err := s.agents.Store().Questions(ctx, agentSessionID)
	if err != nil {
		return nil, err
	}
	for i, row := range rows {
		if row.Status != agentmodel.DeferredStatePending {
			continue
		}
		d, err := row.Deferred.Decode[agentmodel.Deferred]()
		if err != nil {
			return nil, err
		}
		if _, err := s.user(ctx, d.Principal); err != nil {
			if !errors.Is(err, errors.ErrUnauthenticated) && !errors.Is(err, errors.ErrPermissionDenied) && !errors.Is(err, errors.ErrNotFound) {
				return nil, err
			}
			settled, sErr := s.settleDeferredCard(ctx, row, "", agentmodel.DeferredStateCanceled)
			if sErr != nil {
				return nil, sErr
			}
			rows[i] = settled
			s.publishDeferredEvent(ctx, settled, "principal_revoked")
			continue
		}
		if d.IsToolApproval() && d.BotID != "" {
			bot, bErr := s.store.Bot(ctx, d.BotID)
			if errors.Is(bErr, errors.ErrNotFound) || (bErr == nil && (!bot.Enabled || bot.StopEpoch != d.BotStopEpoch)) {
				settled, sErr := s.settleDeferredCard(ctx, row, "", agentmodel.DeferredStateCanceled)
				if sErr != nil {
					return nil, sErr
				}
				rows[i] = settled
				s.publishDeferredEvent(ctx, settled, "bot_disabled")
			} else if bErr != nil {
				return nil, bErr
			}
		}
	}
	return rows, nil
}

func (s *Service) listDeferredByKind(ctx context.Context, sessionID, kind string) ([]agentmodel.Entry, error) {
	id, err := s.questionSession(ctx, model.SessionRef{SessionID: sessionID})
	if errors.Is(err, errors.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rows, err := s.reconcileDeferredAccess(ctx, id)
	if err != nil {
		return nil, err
	}
	out := make([]agentmodel.Entry, 0, len(rows))
	for _, row := range rows {
		d, err := row.Deferred.Decode[agentmodel.Deferred]()
		if err != nil {
			return nil, err
		}
		if d.EffectiveKind() != kind {
			continue
		}
		out = append(out, row)
	}
	return out, nil
}

func (s *Service) loadDeferredByKind(ctx context.Context, subject, sessionID string, id base.AgentEntryID, kind string) (model.ChatSession, agentmodel.Entry, agentmodel.Deferred, error) {
	sess, err := s.chatSession(ctx, subject, model.SessionRef{SessionID: sessionID})
	if err != nil {
		return model.ChatSession{}, agentmodel.Entry{}, agentmodel.Deferred{}, err
	}
	row, err := s.agents.Store().Entry(ctx, id)
	if err != nil {
		return sess, row, agentmodel.Deferred{}, err
	}
	d, err := row.Deferred.Decode[agentmodel.Deferred]()
	if err != nil {
		return sess, row, d, errors.ErrNotFound
	}
	if d.EffectiveKind() != kind {
		if kind == agentmodel.DeferredKindQuestion {
			return sess, row, d, errors.ErrInvalidArgument.New("Deferred entry is a tool approval, not a question")
		}
		return sess, row, d, errors.ErrInvalidArgument.New("Deferred entry is not a tool approval")
	}
	if d.HostSessionID != sessionID {
		return sess, row, d, errors.ErrNotFound
	}
	if d.Principal != subject {
		return sess, row, d, errors.ErrPermissionDenied
	}
	return sess, row, d, nil
}

func (s *Service) deferredPermissionMode(ctx context.Context, row agentmodel.Entry) (string, error) {
	if row.InputEntryID == "" || s.agents == nil {
		return "", nil
	}
	inputEntry, err := s.agents.Store().Entry(ctx, row.InputEntryID)
	if err != nil {
		if errors.Is(err, errors.ErrNotFound) {
			return "", nil
		}
		return "", err
	}
	if inputEntry.Execution.IsSQLNull() {
		return "", nil
	}
	receipt, err := inputEntry.Execution.Decode[agentmodel.Execution]()
	if err != nil {
		return "", err
	}
	if receipt.Checkpoint == nil || len(receipt.Checkpoint.Host) == 0 {
		return "", nil
	}
	var binding turnBinding
	if err := json.Unmarshal(receipt.Checkpoint.Host, &binding); err != nil {
		return "", nil
	}
	if binding.Config.PermissionMode == "" {
		return "", nil
	}
	return model.NormalizeChatPermissionMode(binding.Config.PermissionMode)
}

func (s *Service) resumeDeferred(ctx context.Context, subject string, row agentmodel.Entry) (agentmodel.Entry, error) {
	d, err := row.Deferred.Decode[agentmodel.Deferred]()
	if err != nil {
		return row, err
	}
	resume, err := s.agents.Store().Entry(ctx, d.ResumeEntryID)
	if err != nil {
		return row, err
	}
	if resume.Status != "ready" {
		return row, nil
	}
	session, err := s.store.ChatSession(ctx, d.HostSessionID)
	if err != nil {
		return row, err
	}
	questionMessage, err := s.store.ChatMessage(ctx, d.HostSessionID, d.HostMessageID)
	if err != nil {
		return row, err
	}
	boundPermMode, err := s.deferredPermissionMode(ctx, row)
	if err != nil {
		return row, err
	}
	prompt := "Continue from the saved question result and any held host notifications."
	if d.IsToolApproval() {
		prompt = "Continue from the saved tool approval result and any held host notifications."
	}
	input := &model.MessageInput{ID: questionMessage.ReplyTo, SessionID: d.HostSessionID, SenderID: subject, Type: base.MessageTypeText, Content: prompt, Time: sqltype.NormalizeTime(time.Now())}
	_, startErr := s.start(ctx, subject, model.SessionRef{SessionID: d.HostSessionID}, session.Name, input, nil, d.ResumeEntryID, boundPermMode)
	d.ResumeError = ""
	if startErr != nil {
		d.ResumeError = errors.Describe(startErr).Message
	}
	row.Deferred, err = sqltype.EncodeJSON(d)
	if err != nil {
		return row, err
	}
	if err := s.agents.Store().Finish(ctx, row); err != nil {
		return row, err
	}
	return row, s.projectDeferredState(ctx, row)
}

func (s *Service) settleDeferredCard(ctx context.Context, row agentmodel.Entry, principal, state string) (agentmodel.Entry, error) {
	raw, err := json.Marshal(model.QuestionResult{Status: state})
	if err != nil {
		return row, err
	}
	settled, won, err := s.agents.Store().SettleDeferred(ctx, row.ID, principal, state, raw)
	if err != nil {
		return row, err
	}
	if won {
		if d, decErr := settled.Deferred.Decode[agentmodel.Deferred](); decErr == nil {
			s.deleteDeferredSecret(ctx, d)
		}
	}
	return settled, s.projectDeferredState(ctx, settled)
}

func (s *Service) projectDeferredState(ctx context.Context, row agentmodel.Entry) error {
	d, err := row.Deferred.Decode[agentmodel.Deferred]()
	if err != nil {
		return err
	}
	m, err := s.store.ChatMessage(ctx, d.HostSessionID, d.HostMessageID)
	if err != nil {
		return err
	}
	boundary, err := s.segmentBoundary(ctx, row.InputEntryID, m.ReplyTo)
	if err != nil {
		return err
	}
	entries, err := s.runEntries(ctx, row.SessionID, row.InputEntryID, boundary)
	if err != nil {
		return err
	}
	rows, err := s.entryRows(ctx, d.HostSessionID, d.HostMessageID, entries, nil)
	if err != nil {
		return err
	}
	if err := s.store.ReplaceSubmessages(ctx, d.HostSessionID, d.HostMessageID, rows); err != nil {
		return err
	}
	changed := false
	if !m.Payload.IsSQLNull() {
		notices, cards, toolSummary := s.projectPayloadSummary(ctx, rows)
		var raw map[string]jsontext.Value
		if json.Unmarshal(m.Payload.Bytes(), &raw) == nil && raw != nil {
			if len(notices) > 0 {
				if encoded, encErr := json.Marshal(notices); encErr == nil {
					raw["notices"] = encoded
				}
			} else {
				delete(raw, "notices")
			}
			if len(cards) > 0 {
				if encoded, encErr := json.Marshal(cards); encErr == nil {
					raw["callCards"] = encoded
				}
			} else {
				delete(raw, "callCards")
			}
			if toolSummary != nil {
				if encoded, encErr := json.Marshal(toolSummary); encErr == nil {
					raw["toolSummary"] = encoded
				}
			}
			if nextPayload, encErr := sqltype.EncodeJSON(raw); encErr == nil && !bytes.Equal(nextPayload.Bytes(), m.Payload.Bytes()) {
				m.Payload = nextPayload
				changed = true
			}
		}
	}
	if m.Status == "awaiting_input" && !d.IsBlocking() {
		m.Status = model.MessageStatusSucceeded
		if d.State == agentmodel.DeferredStateCanceled {
			m.Status = model.MessageStatusCanceled
		}
		changed = true
	}
	if changed {
		_, err = s.updateMessage(ctx, m)
	}
	return err
}

func (s *Service) publishDeferredEvent(ctx context.Context, row agentmodel.Entry, origin string) {
	if s.events == nil {
		return
	}
	d, err := row.Deferred.Decode[agentmodel.Deferred]()
	if err != nil {
		return
	}
	kind := "approval"
	if d.IsQuestion() {
		kind = "question"
	}
	data, err := json.Marshal(map[string]any{
		"sessionID":       d.HostSessionID,
		"entryID":         string(row.ID),
		"kind":            kind,
		"state":           d.State,
		"decisionMode":    d.DecisionMode,
		"cancelRequested": d.CancelRequested,
		"toolID":          d.ToolID,
		"botID":           string(d.BotID),
		"origin":          origin,
	})
	if err != nil {
		return
	}
	_, _ = s.events.Publish(ctx, event.Event{
		ChatSessionID: d.HostSessionID,
		Type:          event.ChatApprovalUpdated,
		Time:          sqltype.NormalizeTime(time.Now()),
		Data:          jsontext.Value(data),
	})
}

// ActiveDeferredCards returns a strictly read-only projection of all active (pending or dispatching)
// Chat tool approval and pending question cards for /api/v1/attention.
// It never writes workflow.db (never calls reconcileDeferredAccess), skips malformed rows instead of
// failing the batch, never queries resume entries (preventing N+1 lookups), and carries sessionBotID
// fallback, question CreatedAt, and originating Subject so attention can compute caller permissions.
func (s *Service) ActiveDeferredCards(ctx context.Context) ([]model.ActiveDeferredCard, error) {
	if s.agents == nil {
		return nil, nil
	}
	rows, err := s.agents.Store().ActiveDeferredAll(ctx)
	if err != nil {
		return nil, err
	}
	cards := make([]model.ActiveDeferredCard, 0, len(rows))
	var missingBotSessionIDs []string
	for _, row := range rows {
		d, err := row.Deferred.Decode[agentmodel.Deferred]()
		if err != nil {
			continue
		}
		if d.IsToolApproval() && (d.State == agentmodel.DeferredStatePending || d.State == agentmodel.DeferredStateDispatching) {
			var in model.ChatApprovalInput
			if len(d.Input) > 0 {
				if uErr := json.Unmarshal(d.Input, &in); uErr != nil {
					continue
				}
			}
			botID := cmp.Or(d.BotID, in.BotID)
			toolID := cmp.Or(d.ToolID, in.ToolID)
			toolTitle := cmp.Or(d.ToolTitle, in.ToolTitle, toolID)
			approval := model.ChatApproval{
				ID:               row.ID,
				SessionID:        d.HostSessionID,
				MessageID:        d.HostMessageID,
				BotID:            botID,
				BotStopEpoch:     cmp.Or(d.BotStopEpoch, in.BotStopEpoch),
				ToolID:           toolID,
				ToolTitle:        toolTitle,
				Op:               cmp.Or(d.Op, in.Op),
				Args:             morningtool.RedactSensitiveJSON(in.Args),
				ArgsDigest:       cmp.Or(d.ArgsDigest, in.ArgsDigest),
				DescriptorDigest: cmp.Or(d.DescriptorDigest, in.DescriptorDigest),
				Status:           d.State,
				DecisionMode:     d.DecisionMode,
				CancelRequested:  d.CancelRequested || row.CancelRequested,
				CreatedAt:        row.CreatedAt,
			}
			if botID == "" && d.HostSessionID != "" {
				missingBotSessionIDs = append(missingBotSessionIDs, d.HostSessionID)
			}
			cards = append(cards, model.ActiveDeferredCard{
				SessionID: d.HostSessionID,
				BotID:     botID,
				Subject:   d.Principal,
				CreatedAt: row.CreatedAt,
				Approval:  &approval,
			})
			continue
		}
		if d.IsQuestion() && d.State == agentmodel.DeferredStatePending {
			var qIn model.QuestionInput
			if err := json.Unmarshal(d.Input, &qIn); err != nil {
				continue
			}
			question := model.ChatQuestion{
				ID:        row.ID,
				SessionID: d.HostSessionID,
				MessageID: d.HostMessageID,
				Questions: qIn.Questions,
				Status:    d.State,
			}
			if d.BotID == "" && d.HostSessionID != "" {
				missingBotSessionIDs = append(missingBotSessionIDs, d.HostSessionID)
			}
			cards = append(cards, model.ActiveDeferredCard{
				SessionID: d.HostSessionID,
				BotID:     d.BotID,
				Subject:   d.Principal,
				CreatedAt: row.CreatedAt,
				Question:  &question,
			})
		}
	}
	if len(missingBotSessionIDs) > 0 && s.store != nil {
		sessions, err := s.store.ChatSessionsByIDs(ctx, missingBotSessionIDs)
		if err != nil {
			return nil, err
		}
		for i := range cards {
			if cards[i].BotID != "" {
				continue
			}
			if cs, ok := sessions[cards[i].SessionID]; ok && cs.BotID != "" {
				cards[i].BotID = base.BotID(cs.BotID)
				if cards[i].Approval != nil {
					cards[i].Approval.BotID = base.BotID(cs.BotID)
				}
			}
		}
	}
	return cards, nil
}
