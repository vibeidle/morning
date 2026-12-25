package chat

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	stderrors "errors"
	"strings"
	"time"

	agentdb "github.com/vibeidle/morning/internal/agent/db"
	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/errors"
)

// HasSessionGrant checks workflow.db (via idx_entries_session_grants) for a committed approve_session
// decision matching the caller principal, tool, op, descriptor digest, and channel account fingerprint.
func (s *Service) HasSessionGrant(ctx context.Context, q morningtool.ChatSessionGrantQuery) (bool, error) {
	if s.agents == nil || q.AgentSessionID == "" || q.Principal == "" || q.ToolID == "" {
		return false, nil
	}
	rows, err := s.agents.Store().SessionGrants(ctx, q.AgentSessionID)
	if err != nil {
		return false, err
	}
	for _, row := range rows {
		d, err := row.Deferred.Decode[agentmodel.Deferred]()
		if err != nil {
			continue
		}
		if !d.IsToolApproval() || d.State != agentmodel.DeferredStateAnswered {
			continue
		}
		if d.DecisionMode != agentmodel.DeferredDecisionApproveSession {
			continue
		}
		if d.Principal != q.Principal || d.DecidedBy != q.Principal {
			continue
		}
		if d.BotID != q.BotID || d.BotStopEpoch != q.BotStopEpoch {
			continue
		}
		if d.ToolID != q.ToolID || d.Op != q.Op {
			continue
		}
		if d.DescriptorDigest != q.DescriptorDigest || d.AccountFingerprint != q.AccountFingerprint {
			continue
		}
		return true, nil
	}
	return false, nil
}

// Approvals lists durable Chat 4A tool approval cards for a session (strictly Kind == "tool_approval").
func (s *Service) Approvals(ctx context.Context, subject, sessionID string) ([]model.ChatApproval, error) {
	if _, err := s.chatSession(ctx, subject, model.SessionRef{SessionID: sessionID}); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.listDeferredByKind(ctx, sessionID, agentmodel.DeferredKindToolApproval)
	if err != nil {
		return nil, err
	}
	out := make([]model.ChatApproval, 0, len(rows))
	for _, row := range rows {
		card, err := s.approvalProjection(ctx, row, subject)
		if err != nil {
			return nil, err
		}
		out = append(out, card)
	}
	return out, nil
}

func (s *Service) approvalProjection(ctx context.Context, row agentmodel.Entry, subject string) (model.ChatApproval, error) {
	d, err := row.Deferred.Decode[agentmodel.Deferred]()
	if err != nil {
		return model.ChatApproval{}, err
	}
	var in model.ChatApprovalInput
	if len(d.Input) > 0 {
		_ = json.Unmarshal(d.Input, &in)
	}
	card := model.ChatApproval{
		ID:                  row.ID,
		SessionID:           d.HostSessionID,
		MessageID:           d.HostMessageID,
		BotID:               cmp.Or(d.BotID, in.BotID),
		BotStopEpoch:        cmp.Or(d.BotStopEpoch, in.BotStopEpoch),
		ToolID:              cmp.Or(d.ToolID, in.ToolID),
		ToolTitle:           cmp.Or(d.ToolTitle, in.ToolTitle, d.ToolID),
		Op:                  cmp.Or(d.Op, in.Op),
		Args:                morningtool.RedactSensitiveJSON(in.Args),
		ArgsDigest:          cmp.Or(d.ArgsDigest, in.ArgsDigest),
		DescriptorDigest:    cmp.Or(d.DescriptorDigest, in.DescriptorDigest),
		DisableSessionAllow: d.DisableSessionAllow || in.DisableSessionAllow,
		ExecWarning:         in.ExecWarning,
		Capabilities:        in.Capabilities,
		Findings:            in.Findings,
		InUse:               in.InUse,
		Status:              d.State,
		DecisionMode:        d.DecisionMode,
		CancelRequested:     d.CancelRequested || row.CancelRequested,
		CanDecide:           d.State == agentmodel.DeferredStatePending && d.Principal == subject,
		ResumeError:         d.ResumeError,
		CreatedAt:           row.CreatedAt,
	}
	if len(d.Result) > 0 {
		card.Result = morningtool.RedactSensitiveJSON(d.Result)
	}
	if d.ResumeEntryID != "" {
		resume, err := s.agents.Store().Entry(ctx, d.ResumeEntryID)
		if err != nil {
			return card, err
		}
		card.CanResume = resume.Status == "ready" && d.Principal == subject
		if resume.Status == "ready" {
			card.ResumeError = cmp.Or(d.ResumeError, "Approval saved; continuation has not started")
		} else {
			card.ResumeError = ""
		}
	}
	return card, nil
}

// DecideApproval approves (once or for the session) or rejects a Chat 4A tool approval card.
func (s *Service) DecideApproval(ctx context.Context, subject, sessionID string, entryID base.AgentEntryID, in model.ChatApprovalDecisionInput) (model.ChatApproval, error) {
	in.Decision = strings.TrimSpace(in.Decision)
	in.RequestID = strings.TrimSpace(in.RequestID)
	in.RejectReason = strings.TrimSpace(in.RejectReason)
	if in.RequestID == "" || len(in.RequestID) > 128 {
		return model.ChatApproval{}, errors.ErrInvalidArgument.New("requestID is required and must be at most 128 characters")
	}
	switch in.Decision {
	case agentmodel.DeferredDecisionApproveOnce, agentmodel.DeferredDecisionApproveSession, agentmodel.DeferredDecisionReject:
	default:
		return model.ChatApproval{}, errors.ErrInvalidArgument.New("decision must be approve_once, approve_session, or reject")
	}
	payloadDigest := approvalPayloadDigest(in)

	s.mu.Lock()
	sess, row, d, err := s.loadDeferredByKind(ctx, subject, sessionID, entryID, agentmodel.DeferredKindToolApproval)
	if err != nil {
		s.mu.Unlock()
		return model.ChatApproval{}, err
	}
	if d.DecidedBy == subject && d.DecisionRequestID == in.RequestID && in.RequestID != "" {
		if d.DecisionPayloadDigest == payloadDigest {
			card, pErr := s.approvalProjection(ctx, row, subject)
			s.mu.Unlock()
			return card, pErr
		}
		s.mu.Unlock()
		return model.ChatApproval{}, errors.ErrConflict.New("Approval requestID was already used with a different payload")
	}
	if d.State != agentmodel.DeferredStatePending {
		s.mu.Unlock()
		return model.ChatApproval{}, errors.ErrConflict.New("Tool approval is already " + d.State)
	}
	if s.agents.Active(row.SessionID) {
		s.mu.Unlock()
		return model.ChatApproval{}, errors.ErrConflict.New("Tool approval is still being saved; retry after the turn finishes")
	}

	if in.Decision == agentmodel.DeferredDecisionReject {
		rejectPayload, mErr := json.Marshal(map[string]any{
			"status": "rejected",
			"reason": cmp.Or(in.RejectReason, "Rejected by administrator"),
		})
		if mErr != nil {
			s.mu.Unlock()
			return model.ChatApproval{}, mErr
		}
		settled, won, rErr := s.agents.Store().RejectDeferredApproval(ctx, agentdb.RejectDeferredApprovalInput{
			EntryID:       entryID,
			Principal:     subject,
			DecidedBy:     subject,
			RequestID:     in.RequestID,
			PayloadDigest: payloadDigest,
			Result:        jsontext.Value(rejectPayload),
		})
		if rErr != nil {
			s.mu.Unlock()
			return model.ChatApproval{}, rErr
		}
		if won {
			s.deleteDeferredSecret(ctx, d)
			settled, rErr = s.resumeDeferred(ctx, subject, settled)
			if rErr != nil {
				s.mu.Unlock()
				return model.ChatApproval{}, rErr
			}
			s.publishDeferredEvent(ctx, settled, "chat_approval_reject")
		}
		card, pErr := s.approvalProjection(ctx, settled, subject)
		s.mu.Unlock()
		return card, pErr
	}

	boundPermMode, permErr := s.deferredPermissionMode(ctx, row)
	if permErr != nil {
		s.mu.Unlock()
		return model.ChatApproval{}, permErr
	}
	effectivePermMode := boundPermMode
	if effectivePermMode == "" {
		cfg, cfgErr := s.Config(ctx)
		if cfgErr != nil {
			s.mu.Unlock()
			return model.ChatApproval{}, cfgErr
		}
		effectivePermMode = cfg.PermissionMode
	}
	if effectivePermMode == model.ChatPermissionReadOnly {
		s.mu.Unlock()
		return model.ChatApproval{}, errors.ErrPermissionDenied.New("Chat permission mode is read_only; tool approvals cannot execute")
	}
	if s.catalog == nil {
		s.mu.Unlock()
		return model.ChatApproval{}, errors.ErrUnavailable.New("Tool catalog is unavailable")
	}
	var sessionBot *model.Bot
	if base.BotID(sess.BotID) != d.BotID {
		s.mu.Unlock()
		return model.ChatApproval{}, errors.ErrConflict.New("Chat session Bot binding changed since approval was requested")
	}
	if d.BotID != "" {
		bot, bErr := s.store.Bot(ctx, d.BotID)
		if bErr != nil {
			s.mu.Unlock()
			return model.ChatApproval{}, errors.ErrConflict.Wrap(bErr, "Bot is unavailable")
		}
		if !bot.Enabled || bot.StopEpoch != d.BotStopEpoch {
			s.mu.Unlock()
			return model.ChatApproval{}, errors.ErrConflict.New("Bot is disabled or stopped")
		}
		sessionBot = &bot
	}

	var approvalIn model.ChatApprovalInput
	if len(d.Input) > 0 {
		if uErr := json.Unmarshal(d.Input, &approvalIn); uErr != nil {
			s.mu.Unlock()
			return model.ChatApproval{}, errors.ErrInternal.Wrap(uErr, "Stored approval payload is invalid")
		}
	}
	if in.Decision == agentmodel.DeferredDecisionApproveSession && (d.DisableSessionAllow || approvalIn.DisableSessionAllow) {
		s.mu.Unlock()
		return model.ChatApproval{}, errors.ErrInvalidArgument.New("Session-wide approval is disabled for privileged plugin changes; use approve_once or reject")
	}
	frozenArgs, knownSecrets, secErr := s.catalog.HydrateApprovalArgs(ctx, approvalIn.Args, approvalIn.SecretRef)
	if secErr != nil {
		s.mu.Unlock()
		if approvalIn.SecretRef != "" && errors.Is(secErr, errors.ErrNotFound) {
			return model.ChatApproval{}, errors.ErrInternal.Wrap(secErr, "Stored approval secret is unavailable")
		}
		return model.ChatApproval{}, secErr
	}
	argsDigest := cmp.Or(d.ArgsDigest, approvalIn.ArgsDigest)
	if argsDigest == "" {
		argsDigest, _ = morningtool.CanonicalArgsDigest(frozenArgs)
	}

	execCtx := s.approvalExecContext(ctx, subject, sess, d, sessionBot, boundPermMode)
	if morningtool.IsPluginWriteTool(d.ToolID) {
		execCtx = morningtool.WithHostApprovedPluginTargets(execCtx, subject, approvalIn.ApprovedTargets)
	}
	selected, resErr := s.catalog.Resolve(execCtx, d.ToolID)
	if resErr != nil {
		s.mu.Unlock()
		return model.ChatApproval{}, resErr
	}
	liveDescDigest, liveAccountFP := s.catalog.DescriptorDigestForArgs(execCtx, selected, frozenArgs)
	if d.DescriptorDigest != "" && liveDescDigest != d.DescriptorDigest {
		s.mu.Unlock()
		return model.ChatApproval{}, errors.ErrConflict.New("Tool declaration changed since approval was requested")
	}
	if d.AccountFingerprint != liveAccountFP {
		s.mu.Unlock()
		return model.ChatApproval{}, errors.ErrConflict.New("Channel account fingerprint changed since approval was requested")
	}

	callID := base.NewToolCallID()
	claimed, won, cErr := s.agents.Store().ClaimDeferredDispatch(ctx, agentdb.ClaimDeferredDispatchInput{
		EntryID:              entryID,
		Principal:            subject,
		DecidedBy:            subject,
		RequestID:            in.RequestID,
		PayloadDigest:        payloadDigest,
		DecisionMode:         in.Decision,
		CallID:               callID,
		LiveDescriptorDigest: liveDescDigest,
	})
	if cErr != nil {
		s.mu.Unlock()
		return model.ChatApproval{}, cErr
	}
	if !won {
		card, pErr := s.approvalProjection(ctx, claimed, subject)
		s.mu.Unlock()
		return card, pErr
	}
	_ = s.projectDeferredState(ctx, claimed)
	s.publishDeferredEvent(ctx, claimed, "chat_approval_dispatching")
	s.mu.Unlock()

	execRes := s.catalog.ExecuteApproved(execCtx, morningtool.ApprovedRequest{
		Selected:                 selected,
		Args:                     frozenArgs,
		CallID:                   callID,
		ArgsDigest:               argsDigest,
		ExpectedDescriptorDigest: cmp.Or(d.DescriptorDigest, liveDescDigest),
		KnownSecrets:             knownSecrets,
		IncludeStatus:            true,
	})
	resultJSON := execRes.ChatReceiptJSON()

	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()

	s.mu.Lock()
	defer s.mu.Unlock()
	settled, settledWon, sErr := s.agents.Store().SettleDispatched(finishCtx, entryID, callID, resultJSON)
	if sErr != nil {
		return model.ChatApproval{}, sErr
	}
	if approvalIn.SecretRef != "" {
		_ = s.store.DeleteApprovalSecret(finishCtx, approvalIn.SecretRef)
	}
	if settledWon {
		sd, decErr := settled.Deferred.Decode[agentmodel.Deferred]()
		if decErr == nil && sd.ResumeEntryID != "" {
			if resumed, rErr := s.resumeDeferred(finishCtx, subject, settled); rErr == nil {
				settled = resumed
			}
		} else {
			_ = s.projectDeferredState(finishCtx, settled)
		}
		s.publishDeferredEvent(finishCtx, settled, "chat_approval_settled")
	}
	return s.approvalProjection(finishCtx, settled, subject)
}

// ResumeApproval retries continuation of an answered Chat 4A tool approval without re-executing the tool.
func (s *Service) ResumeApproval(ctx context.Context, subject, sessionID string, entryID base.AgentEntryID) (model.ChatApproval, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, row, d, err := s.loadDeferredByKind(ctx, subject, sessionID, entryID, agentmodel.DeferredKindToolApproval)
	if err != nil {
		return model.ChatApproval{}, err
	}
	if d.State != agentmodel.DeferredStateAnswered || d.ResumeEntryID == "" {
		return s.approvalProjection(ctx, row, subject)
	}
	row, err = s.resumeDeferred(ctx, subject, row)
	if err != nil {
		return model.ChatApproval{}, err
	}
	return s.approvalProjection(ctx, row, subject)
}

func (s *Service) approvalExecContext(ctx context.Context, subject string, sess model.ChatSession, d agentmodel.Deferred, sessionBot *model.Bot, boundPermMode string) context.Context {
	ref := model.SessionRef{SessionID: sess.ID}
	permFn := func(c context.Context) string {
		if boundPermMode != "" {
			return boundPermMode
		}
		cfg, err := s.Config(c)
		if err != nil {
			return model.ChatPermissionReadOnly
		}
		return cfg.PermissionMode
	}
	var botPolicy *morningtool.RunPolicy
	if sessionBot != nil {
		p := morningtool.RunPolicyFromGovernance(model.RunGovernance{
			BotID:        sessionBot.ID,
			BotStopEpoch: sessionBot.StopEpoch,
			HasBot:       true,
			IsBackground: false,
		}, "", "", nil)
		botPolicy = &p
	}
	execCtx := morningtool.WithApprovedChatGovernance(ctx, permFn, botPolicy)
	return morningtool.WithAccess(execCtx, morningtool.Access{
		ChatSessionID: sess.ID,
		ChatMessageID: d.HostMessageID,
		ExecutionID:   string(d.CallID),
		Subject:       subject,
		BotID:         d.BotID,
		Management:    true,
		Sessions:      []model.SessionRef{ref},
		ReplyTo:       ref,
	})
}

// RecoverDispatchingApprovals reconciles workflow.db Deferred entries left in dispatching after restart
// by performing a cross-DB read-only lookup on morning.db tool_calls(id = call_id).
// Only status == 'succeeded' settles with a success receipt (with 64KiB truncation fallback);
// all other cases settle with {status:"uncertain"} without ever re-executing.
func (s *Service) RecoverDispatchingApprovals(ctx context.Context) (int, error) {
	if s.agents == nil {
		return 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.agents.Store().DispatchingDeferredAll(ctx)
	if err != nil {
		return 0, err
	}
	repaired := 0
	for _, row := range rows {
		d, err := row.Deferred.Decode[agentmodel.Deferred]()
		if err != nil {
			continue
		}
		if d.BotID != "" {
			bot, bErr := s.store.Bot(ctx, d.BotID)
			if errors.Is(bErr, errors.ErrNotFound) || (bErr == nil && (!bot.Enabled || bot.StopEpoch != d.BotStopEpoch)) {
				_, _, _ = s.agents.Store().RequestCancelDispatching(ctx, row.ID, "")
			}
		}
		var resultJSON jsontext.Value
		if d.CallID != "" {
			tc, tcErr := s.store.ToolCall(ctx, d.CallID)
			if tcErr == nil && tc.Status == "succeeded" {
				_, resultJSON = db.RecoverToolCallResult(d.CallID, tc)
			} else if tcErr != nil && !stderrors.Is(tcErr, errors.ErrNotFound) {
				return repaired, tcErr
			}
		}
		if len(resultJSON) == 0 {
			raw, _ := json.Marshal(map[string]any{
				"status":  "uncertain",
				"message": "Tool execution was interrupted during restart; remote effect is unknown. Do not assume success or retry blindly.",
			})
			resultJSON = jsontext.Value(raw)
		}
		resultJSON = morningtool.RedactSensitiveJSON(resultJSON)
		settled, won, sErr := s.agents.Store().SettleDispatched(ctx, row.ID, d.CallID, resultJSON)
		if sErr != nil {
			return repaired, sErr
		}
		if won {
			s.deleteDeferredSecret(ctx, d)
			repaired++
			sd, decErr := settled.Deferred.Decode[agentmodel.Deferred]()
			if decErr == nil && sd.ResumeEntryID != "" {
				if _, rErr := s.resumeDeferred(ctx, d.Principal, settled); rErr != nil {
					_ = s.projectDeferredState(ctx, settled)
				}
			} else {
				_ = s.projectDeferredState(ctx, settled)
			}
			s.publishDeferredEvent(ctx, settled, "startup_recovery")
		}
	}

	activeRows, err := s.agents.Store().ActiveDeferredAll(ctx)
	if err != nil {
		return repaired, err
	}
	for _, row := range activeRows {
		if row.Status != agentmodel.DeferredStatePending {
			continue
		}
		d, err := row.Deferred.Decode[agentmodel.Deferred]()
		if err != nil || !d.IsToolApproval() || d.BotID == "" {
			continue
		}
		bot, bErr := s.store.Bot(ctx, d.BotID)
		if errors.Is(bErr, errors.ErrNotFound) || (bErr == nil && (!bot.Enabled || bot.StopEpoch != d.BotStopEpoch)) {
			if settled, sErr := s.settleDeferredCard(ctx, row, "", agentmodel.DeferredStateCanceled); sErr == nil {
				s.publishDeferredEvent(ctx, settled, "startup_recovery")
				repaired++
			}
		}
	}
	return repaired, nil
}

// CancelBotApprovals cancels pending tool_approval Deferred cards and marks dispatching ones cancel_requested
// for Chat sessions bound to a disabled Bot after the morning.db Bot disable transaction commits.
func (s *Service) CancelBotApprovals(ctx context.Context, botID base.BotID, sessionIDs []string) (int64, error) {
	if s.agents == nil || len(sessionIDs) == 0 {
		return 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var count int64
	for _, sessID := range sessionIDs {
		_, affected, err := s.cancelOrSupersedeBlocking(ctx, model.SessionRef{SessionID: sessID}, blockingCancelOptions{
			policy:            blockingRequestCancel,
			pendingState:      agentmodel.DeferredStateCanceled,
			pendingOrigin:     "bot_disable",
			dispatchingOrigin: "bot_disable",
			filter: func(d agentmodel.Deferred) bool {
				return d.IsToolApproval() && (d.BotID == "" || botID == "" || d.BotID == botID)
			},
		})
		if err != nil {
			return count, err
		}
		if affected {
			count++
		}
	}
	return count, nil
}

func approvalPayloadDigest(in model.ChatApprovalDecisionInput) string {
	raw, _ := json.Marshal(struct {
		Decision     string `json:"decision"`
		RejectReason string `json:"rejectReason,omitempty"`
	}{
		Decision:     in.Decision,
		RejectReason: in.RejectReason,
	})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
