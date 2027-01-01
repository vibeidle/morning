package task

import (
	"cmp"
	"context"
	stderrors "errors"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

func (s *Service) logAdmissionError(ctx context.Context, err error) {
	xlog.WithError(zerolog.Ctx(ctx).Warn(), err).Msg("Persisted message admission failed")
}

// admissionBatchSize caps the number of events pulled per read-only batch snapshot.
const admissionBatchSize = 200

// admissionBatchBudget caps total evaluation wall-clock time per batch before committing the completed prefix.
var admissionBatchBudget = time.Second

// admissionGetMessageTimeout bounds source message fetches during scanEvents so a hung channel never stalls admission.
var admissionGetMessageTimeout = 3 * time.Second

// admissionChannelTimeoutLimit short-circuits further source fetches for the same channel within one batch after consecutive timeouts.
const admissionChannelTimeoutLimit = 2

var errBatchBudgetExceeded = stderrors.New("admission batch budget exceeded")

type channelTimeoutState struct {
	consecutive int
	untilSeq    int64
}

type sessionDirectKey struct {
	channelID base.ChannelID
	sessionID string
}

type batchEvalCache struct {
	bots            botEffectiveCache
	channels        map[base.ChannelID]model.Channel
	hasDirectory    map[base.ChannelID]bool
	sessionDirect   map[sessionDirectKey]model.DirectState
	channelTimeouts map[base.ChannelID]channelTimeoutState
	batchTailSeq    int64
}

func newBatchEvalCache(channelTimeouts map[base.ChannelID]channelTimeoutState, batchTailSeq int64) *batchEvalCache {
	if channelTimeouts == nil {
		channelTimeouts = make(map[base.ChannelID]channelTimeoutState)
	}
	return &batchEvalCache{
		channels:        make(map[base.ChannelID]model.Channel),
		hasDirectory:    make(map[base.ChannelID]bool),
		sessionDirect:   make(map[sessionDirectKey]model.DirectState),
		channelTimeouts: channelTimeouts,
		batchTailSeq:    batchTailSeq,
	}
}

func (s *Service) cachedChannel(ctx context.Context, cache *batchEvalCache, id base.ChannelID) (model.Channel, error) {
	if ch, ok := cache.channels[id]; ok {
		return ch, nil
	}
	ch, err := s.store.Channel(ctx, string(id))
	if err != nil {
		return model.Channel{}, err
	}
	cache.channels[id] = ch
	return ch, nil
}

func (s *Service) cachedSupportsDirectory(ctx context.Context, cache *batchEvalCache, ch model.Channel) (bool, error) {
	if v, ok := cache.hasDirectory[ch.ID]; ok {
		return v, nil
	}
	v, err := s.supportsDirectory(ctx, ch)
	if err != nil {
		return false, err
	}
	cache.hasDirectory[ch.ID] = v
	return v, nil
}

// scanEvents pulls unassigned events in read-only batches of up to 200, loads enabled rules once per batch,
// enforces a 1s total batch budget and per-batch channel timeout short-circuiting, commits all outcomes in one
// AssignEventsBatch transaction, emits event.outcome_updated when hits > 0, dispatches surviving queued work,
// and synchronizes any cross-batch updated winners into online slots (or re-wakes run_failed winners).
func (s *Service) scanEvents(ctx context.Context) error {
	s.scanMu.Lock()
	defer s.scanMu.Unlock()
	var channelTimeouts map[base.ChannelID]channelTimeoutState
	prevBudgetCutoff := false
	for ctx.Err() == nil {
		events, batchStartSeq, err := s.store.NextEventsBatch(ctx, admissionBatchSize)
		if err != nil {
			return err
		}
		if len(events) == 0 {
			return nil
		}

		if !prevBudgetCutoff || channelTimeouts == nil {
			channelTimeouts = make(map[base.ChannelID]channelTimeoutState)
		}
		batchTailSeq := events[len(events)-1].Sequence

		var hasMessage, hasOther bool
		for _, ev := range events {
			if ev.Type == model.MessageCreated {
				hasMessage = true
			} else {
				hasOther = true
			}
		}
		var msgAutos, evAutos []model.Automation
		if hasMessage {
			msgAutos, err = s.store.MessageAutomations(ctx)
			if err != nil {
				return err
			}
		}
		if hasOther {
			evAutos, err = s.store.EventAutomations(ctx)
			if err != nil {
				return err
			}
		}

		cache := newBatchEvalCache(channelTimeouts, batchTailSeq)
		batchStart := time.Now()
		batchDeadline := batchStart.Add(admissionBatchBudget)
		allRows := make([]model.EventExecution, 0, len(events))
		processed := 0

		for i, ev := range events {
			if i > 0 && !time.Now().Before(batchDeadline) {
				break
			}
			var evRows []model.EventExecution
			if ev.Type == model.MessageCreated {
				evRows, err = s.assignMessageWithAutomations(ctx, ev, msgAutos, cache, batchDeadline, i > 0)
			} else {
				evRows, err = s.assignChannelEventWithAutomations(ctx, ev, evAutos, cache)
			}
			if stderrors.Is(err, errBatchBudgetExceeded) {
				break
			}
			if err != nil {
				return err
			}
			allRows = append(allRows, evRows...)
			processed = i + 1
		}
		if processed == 0 {
			return nil
		}
		prevBudgetCutoff = processed < len(events)
		batchEndSeq := events[processed-1].Sequence
		committed, coalescedOldIDs, updatedWinners, err := s.store.AssignEventsBatch(ctx, batchStartSeq, batchEndSeq, allRows)
		if err != nil {
			return err
		}
		if len(committed) > 0 || len(coalescedOldIDs) > 0 {
			eventIDs := make([]string, 0, len(committed)+len(coalescedOldIDs))
			for _, row := range committed {
				if row.EventID != "" {
					eventIDs = append(eventIDs, row.EventID)
				}
			}
			eventIDs = append(eventIDs, coalescedOldIDs...)
			s.publishOutcomeUpdated(ctx, eventIDs)
		}

		for _, work := range committed {
			if work.Status != "queued" {
				continue
			}
			trigger, err := frozenTrigger(work)
			if err != nil {
				return err
			}
			trigger.arrived = time.Now()
			key := messageKey{work.AutomationID, model.SessionRef{ChannelID: work.ChannelID, SessionID: work.SessionID}}
			if !s.admit(ctx, key, trigger) && ctx.Err() == nil {
				s.mu.Lock()
				closed := s.closed
				s.mu.Unlock()
				if closed {
					return nil
				}
				if err := s.store.FinishEventAttempt(ctx, work.Sequence, work.AutomationID, "rejected", "automation_busy", model.EventAttempt{}); err != nil {
					return err
				}
				if work.EventID != "" {
					s.publishOutcomeUpdated(ctx, []string{work.EventID})
				}
			}
		}

		for _, winner := range updatedWinners {
			trigger, err := frozenTrigger(winner)
			if err != nil {
				return err
			}
			trigger.arrived = time.Now()
			key := messageKey{winner.AutomationID, model.SessionRef{ChannelID: winner.ChannelID, SessionID: winner.SessionID}}
			s.syncCoalescedWinner(ctx, key, trigger)
		}
	}
	return ctx.Err()
}

func newAssignment(ev model.EventLog, id base.TaskID) (model.EventExecution, error) {
	attempts, err := sqltype.EncodeJSON([]model.EventAttempt{})
	return model.EventExecution{
		Sequence:     ev.Sequence,
		AutomationID: id,
		EventID:      ev.EventID,
		ChannelID:    ev.ChannelID,
		SessionID:    ev.SessionID,
		Type:         ev.Type,
		MessageID:    ev.MessageID,
		Coalesce:     "latest",
		Status:       "not_matched",
		Attempts:     attempts,
	}, err
}

func isTimeoutError(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, errors.ErrDeadlineExceeded) || errors.Is(err, errors.ErrUpstreamTimeout)
}

func (s *Service) resolveDirectForAdmission(ctx context.Context, automation model.Automation, ev model.EventLog, cache *batchEvalCache, batchDeadline time.Time, allowBudgetCutoff bool) (model.DirectState, error) {
	key := sessionDirectKey{channelID: ev.ChannelID, sessionID: ev.SessionID}
	if cached, ok := cache.sessionDirect[key]; ok {
		return cached, nil
	}
	if s.channels == nil {
		cache.sessionDirect[key] = model.DirectStateUnresolved
		return model.DirectStateUnresolved, nil
	}
	st := cache.channelTimeouts[ev.ChannelID]
	if st.untilSeq > 0 && ev.Sequence > st.untilSeq {
		st = channelTimeoutState{}
		delete(cache.channelTimeouts, ev.ChannelID)
	}
	if st.consecutive >= admissionChannelTimeoutLimit {
		cache.sessionDirect[key] = model.DirectStateUnresolved
		return model.DirectStateUnresolved, nil
	}
	remaining := time.Until(batchDeadline)
	if allowBudgetCutoff && remaining <= 0 {
		return model.DirectStateUnresolved, errBatchBudgetExceeded
	}
	callTimeout := admissionGetMessageTimeout
	budgetClipped := false
	if remaining > 0 && remaining < callTimeout {
		callTimeout = remaining
		budgetClipped = true
	} else if remaining <= 0 {
		callTimeout = min(admissionGetMessageTimeout, admissionBatchBudget)
	}
	call := model.WithToolCaller(ctx, "internal", string(automation.ID))
	readCtx, cancel := context.WithTimeout(call, callTimeout)
	sess, declared, sessErr := s.channels.GetSessionReadOnly(readCtx, ev.ChannelID, ev.SessionID)
	cancel()
	if isTimeoutError(sessErr) {
		if allowBudgetCutoff && budgetClipped && ctx.Err() == nil {
			return model.DirectStateUnresolved, errBatchBudgetExceeded
		}
		st.consecutive++
		if st.untilSeq == 0 {
			st.untilSeq = cache.batchTailSeq
		}
		cache.channelTimeouts[ev.ChannelID] = st
		cache.sessionDirect[key] = model.DirectStateUnresolved
		return model.DirectStateUnresolved, nil
	}
	if sessErr == nil {
		delete(cache.channelTimeouts, ev.ChannelID)
	}
	state := model.DirectStateUnresolved
	if sessErr == nil && declared {
		if s.sessionTargets != nil {
			state, _ = resolveSessionDirectState(s.sessionTargets, ev.ChannelID, ev.SessionID)
		} else if sess.GroupID == "" && sess.ContactID != "" {
			state = model.DirectStateDirect
		} else if sess.GroupID != "" {
			state = model.DirectStateNotDirect
		}
	}
	cache.sessionDirect[key] = state
	return state, nil
}

// assignMessageWithAutomations evaluates all enabled message Automations against ev using two-stage admission:
// Stage 1 evaluates metadata (resolving direct-chat state via GetSessionReadOnly at most once per (channel, session) per batch when needed);
// Stage 2 fetches the source message at most once per event and evaluates content filters without creating event_executions or Runs on mismatch.
func (s *Service) assignMessageWithAutomations(ctx context.Context, ev model.EventLog, automations []model.Automation, cache *batchEvalCache, batchDeadline time.Time, allowBudgetCutoff bool) ([]model.EventExecution, error) {
	if len(automations) == 0 {
		return nil, nil
	}
	baseInput := ev.MatchingInput()
	senderErr := s.identifySenderCached(ctx, &baseInput, cache)
	resolveDirect := func(callCtx context.Context, auto model.Automation, _ base.ChannelID, _ string) (model.DirectState, error) {
		return s.resolveDirectForAdmission(callCtx, auto, ev, cache, batchDeadline, allowBudgetCutoff)
	}

	var (
		fetchedMsg   bool
		cachedMsg    model.Message
		cachedMsgErr error
		rows         = make([]model.EventExecution, 0, len(automations))
	)
	for _, automation := range automations {
		evalRes, err := s.evaluateRule(ctx, automation, ev, &baseInput, senderErr, &cache.bots, false, resolveDirect)
		if err != nil {
			return nil, err
		}
		if evalRes.Reason == EvalPluginSkipped && evalRes.Detail != "" {
			_ = s.store.UpdateAutomation(ctx, automation.ID, map[string]any{"schedule_error": evalRes.Detail})
			continue
		}
		work, err := newAssignment(ev, automation.ID)
		if err != nil {
			return nil, err
		}
		if automation.BotID != "" {
			work.BotID = string(automation.BotID)
			work.BotStopEpoch = evalRes.BotStopEpoch
		}
		switch evalRes.Reason {
		case EvalSourcePermission:
			work.Status, work.Reason = "rejected", "source_permission"
		case EvalSenderUnresolved:
			work.Status, work.Reason = "rejected", "sender_unresolved"
		case EvalInvalidRules:
			work.Status, work.Reason = "rejected", "invalid_matching_rules"
		case EvalMatched:
			automation = evalRes.ResolvedRule
			resolvedCoalesce := evalRes.ResolvedCoalesce
			if !fetchedMsg {
				st := cache.channelTimeouts[ev.ChannelID]
				if st.untilSeq > 0 && ev.Sequence > st.untilSeq {
					st = channelTimeoutState{}
					delete(cache.channelTimeouts, ev.ChannelID)
				}
				if st.consecutive >= admissionChannelTimeoutLimit {
					cachedMsgErr = context.DeadlineExceeded
				} else {
					remaining := time.Until(batchDeadline)
					if allowBudgetCutoff && remaining <= 0 {
						return nil, errBatchBudgetExceeded
					}
					callTimeout := admissionGetMessageTimeout
					budgetClipped := false
					if remaining > 0 && remaining < callTimeout {
						callTimeout = remaining
						budgetClipped = true
					} else if remaining <= 0 {
						callTimeout = min(admissionGetMessageTimeout, admissionBatchBudget)
					}
					call := model.WithToolCaller(ctx, "internal", string(automation.ID))
					readCtx, cancel := context.WithTimeout(call, callTimeout)
					cachedMsg, cachedMsgErr = s.channels.GetMessage(readCtx, ev.ChannelID, ev.SessionID, ev.MessageID)
					cancel()
					if isTimeoutError(cachedMsgErr) {
						if allowBudgetCutoff && budgetClipped && ctx.Err() == nil {
							return nil, errBatchBudgetExceeded
						}
						st.consecutive++
						if st.untilSeq == 0 {
							st.untilSeq = cache.batchTailSeq
						}
						cache.channelTimeouts[ev.ChannelID] = st
					} else {
						delete(cache.channelTimeouts, ev.ChannelID)
					}
				}
				fetchedMsg = true
			}
			message, msgErr := cachedMsg, cachedMsgErr
			if msgErr != nil || message.ChannelID != ev.ChannelID || message.SessionID != ev.SessionID || message.ID != ev.MessageID || message.SenderID != ev.SenderID {
				work.Status, work.Reason = "not_admitted", "source_unreadable"
			} else {
				frozen := messageInput(message)
				frozen.SenderIdentityURI = baseInput.SenderIdentityURI
				frozen.IsSelf = baseInput.IsSelf
				frozen.IsMentionSelf = baseInput.IsMentionSelf
				filters := evalRes.Filters
				if filters == nil {
					var decErr error
					filters, decErr = automation.MessageFilters.Decode[[]model.MessageFilter]()
					if decErr != nil {
						return nil, decErr
					}
				}
				stage2Input := baseInput
				stage2Input.Content = frozen.Content
				stage2Input.Type = frozen.Type
				stage2Input.ReplyTo = frozen.ReplyTo
				stage2Input.Media = frozen.Media
				stage2Input.Payload = frozen.Payload
				matchedIdx, matchedPrefix := model.MatchMessageFilters(filters, stage2Input, evalRes.DirectState)
				if len(filters) > 0 && len(matchedIdx) == 0 {
					continue
				}
				frozen.MatchedTriggers = matchedIdx
				frozen.MatchedPrefix = matchedPrefix
				action, actionErr := actionValue(automation)
				if actionErr != nil {
					return nil, actionErr
				}
				if action.Kind == "tool" {
					accepted, acceptErr := s.acceptInstalled(ctx, automation, &frozen, nil)
					if acceptErr != nil {
						work.Status, work.Reason = "rejected", errors.Describe(acceptErr).Message
						rows = append(rows, work)
						continue
					}
					frozen.Installed = &accepted
					work.Coalesce = cmp.Or(resolvedCoalesce, accepted.Snapshot.Tool.Coalesce, "latest")
				} else if action.Kind == "script" {
					work.Coalesce = cmp.Or(resolvedCoalesce, action.Coalesce, "latest")
				} else {
					work.Coalesce = cmp.Or(resolvedCoalesce, "latest")
				}
				ws := frozen.Time
				if ws.IsZero() {
					ws = ev.Time
				}
				if ws.IsZero() {
					ws = ev.AdmittedAt
				}
				if !ws.IsZero() {
					norm := sqltype.NormalizeTime(ws)
					work.WindowStart = &norm
				}
				work.Input, err = sqltype.EncodeJSON(frozen)
				if err != nil {
					return nil, err
				}
				work.Status = "queued"
			}
		default:
			continue
		}
		if work.Status == "not_matched" {
			continue
		}
		rows = append(rows, work)
	}
	return rows, nil
}

func (s *Service) assignChannelEvent(ctx context.Context, ev model.EventLog) ([]model.EventExecution, error) {
	automations, err := s.store.EventAutomations(ctx)
	if err != nil {
		return nil, err
	}
	return s.assignChannelEventWithAutomations(ctx, ev, automations, newBatchEvalCache(nil, 0))
}

// assignChannelEventWithAutomations admits a committed non-message event to every matching event Automation.
func (s *Service) assignChannelEventWithAutomations(ctx context.Context, ev model.EventLog, automations []model.Automation, cache *batchEvalCache) ([]model.EventExecution, error) {
	if len(automations) == 0 {
		return nil, nil
	}
	rows := make([]model.EventExecution, 0, len(automations))
	for _, automation := range automations {
		evalRes, err := s.evaluateRule(ctx, automation, ev, nil, nil, &cache.bots, false, nil)
		if err != nil {
			return nil, err
		}
		if evalRes.Reason == EvalPluginSkipped && evalRes.Detail != "" {
			_ = s.store.UpdateAutomation(ctx, automation.ID, map[string]any{"schedule_error": evalRes.Detail})
			continue
		}
		work, err := newAssignment(ev, automation.ID)
		if err != nil {
			return nil, err
		}
		if automation.BotID != "" {
			work.BotID = string(automation.BotID)
			work.BotStopEpoch = evalRes.BotStopEpoch
		}
		defaultEventCoalesce := "latest"
		if ev.ChannelID == "" {
			defaultEventCoalesce = "none"
		}
		switch evalRes.Reason {
		case EvalSourcePermission:
			work.Status, work.Reason = "rejected", "source_permission"
		case EvalInvalidRules:
			work.Status, work.Reason = "rejected", "invalid_event_scope"
		case EvalMatched:
			automation = evalRes.ResolvedRule
			resolvedCoalesce := evalRes.ResolvedCoalesce
			action, actionErr := actionValue(automation)
			if actionErr != nil {
				work.Status, work.Reason = "rejected", errors.Describe(actionErr).Message
			} else if action.Kind == "tool" {
				accepted, err := s.acceptInstalled(ctx, automation, nil, eventInput(ev))
				if err != nil {
					work.Status, work.Reason = "rejected", errors.Describe(err).Message
				} else if work.Input, err = sqltype.EncodeJSON(accepted); err != nil {
					return nil, err
				} else {
					work.Coalesce = cmp.Or(resolvedCoalesce, accepted.Snapshot.Tool.Coalesce, defaultEventCoalesce)
					work.Status = "queued"
				}
			} else {
				evIn := eventInput(ev)
				if work.Input, err = sqltype.EncodeJSON(evIn); err != nil {
					return nil, err
				}
				if action.Kind == "script" {
					work.Coalesce = cmp.Or(resolvedCoalesce, action.Coalesce, defaultEventCoalesce)
				} else {
					work.Coalesce = cmp.Or(resolvedCoalesce, defaultEventCoalesce)
				}
				work.Status = "queued"
			}
		default:
			continue
		}
		if work.Status == "not_matched" {
			continue
		}
		rows = append(rows, work)
	}
	return rows, nil
}

// supportsDirectory reports whether a Channel declares directory protocol tools or has locally synced directory records.
func (s *Service) supportsDirectory(ctx context.Context, channel model.Channel) (bool, error) {
	if base.IsLocalAgentChannelType(channel.ChannelType) {
		return false, nil
	}
	if s.channels != nil {
		tools, _, _, err := s.channels.Tools(ctx, channel.ID)
		if err != nil {
			return false, err
		}
		for _, tool := range tools {
			switch tool.Name {
			case channelclient.ToolContactGet, channelclient.ToolGroupGet, channelclient.ToolSyncPull:
				return true, nil
			}
		}
	}
	return s.store.HasChannelDirectory(ctx, channel.ID)
}

func (s *Service) identifySender(ctx context.Context, message *model.MessageInput) error {
	return s.identifySenderCached(ctx, message, newBatchEvalCache(nil, 0))
}

// identifySenderCached validates the admitted source sender identity, computes IsSelf from Channel.SelfID,
// and attaches the deterministic contact identity URI for non-self senders on directory-capable channels without writing to storage.
func (s *Service) identifySenderCached(ctx context.Context, message *model.MessageInput, cache *batchEvalCache) error {
	if message.SenderID == "" {
		return errors.ErrPermissionDenied.New("Message has no resolvable sender")
	}
	if !base.ValidKey(message.SenderID) {
		return errors.ErrInvalidArgument
	}
	channel, err := s.cachedChannel(ctx, cache, message.ChannelID)
	if err != nil {
		return err
	}
	message.IsSelf = message.IsSelf || channel.SelfID != "" && message.SenderID == channel.SelfID
	if message.IsSelf {
		message.SenderIdentityURI = ""
		return nil
	}
	hasDirectory, err := s.cachedSupportsDirectory(ctx, cache, channel)
	if err != nil {
		return err
	}
	if !hasDirectory {
		message.SenderIdentityURI = ""
		return nil
	}
	message.SenderIdentityURI = uri.FormatIdentityURI(string(message.ChannelID), model.IdentityKindContact, message.SenderID)
	return nil
}
