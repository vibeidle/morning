package task

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/rs/zerolog"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/workflow"
	execution "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

// Window-failure retry delays are used in order; exhaustion records run_failed and retains pending.
// TestOfflineBackoffRetriesTransientFailure and TestMessageFailureRetriesWithoutNewMessage inject short delays; these do not belong in conf.
var messageRetryDelays = []time.Duration{5 * time.Second, 30 * time.Second, 2 * time.Minute}

// Engine-capacity backoff initial and maximum delays: capacity exhaustion is not failure and does not consume retries.
// TestMessageEngineCapacityRetries and TestMessageClosingRunSurvivesCapacityRetry inject short delays.
var (
	messageCapacityRetry = time.Second
	messageCapacityMax   = 30 * time.Second
)

// messageFinishTimeout bounds terminal accounting after cancellation.
const messageFinishTimeout = 10 * time.Second

// Events wakes the durable log consumer after commits; the committed log, not the wake, is authoritative.
type Events interface {
	Appended() <-chan struct{}
}

type messageKey struct {
	automationID base.TaskID
	session      model.SessionRef
}

// messageTrigger is one admitted log entry for a key: a frozen message, or a Channel event's frozen invocation/event.
type messageTrigger struct {
	coalesce     string
	sequence     int64
	eventID      string
	botID        string
	botStopEpoch int64
	message      model.MessageInput
	// invocation is set only for plugin Channel events; message work keeps its invocation in message.Installed.
	invocation *model.PluginInvocation
	// event is set for script/agent Channel events.
	event   *model.EventInput
	arrived time.Time
	// firstTriggerAt preserves the earliest trigger message timestamp across debounce/coalescing windows.
	firstTriggerAt time.Time
	// latestTriggerAt and latestTriggerMsgID preserve the maximum (Time, ID) cursor across debounce/coalescing windows.
	latestTriggerAt    time.Time
	latestTriggerMsgID string
}

func triggerTime(t messageTrigger) time.Time {
	if !t.message.Time.IsZero() {
		return sqltype.NormalizeTime(t.message.Time)
	}
	return sqltype.NormalizeTime(t.arrived)
}

// isNewerCursor reports whether (aTime, aID) is strictly greater than (bTime, bID) under (Time, ID) total ordering.
func isNewerCursor(aTime time.Time, aID string, bTime time.Time, bID string) bool {
	if aTime.IsZero() {
		return false
	}
	aNorm := sqltype.NormalizeTime(aTime)
	if bTime.IsZero() {
		return true
	}
	bNorm := sqltype.NormalizeTime(bTime)
	if !aNorm.Equal(bNorm) {
		return aNorm.After(bNorm)
	}
	if aID == "" {
		return false
	}
	return bID == "" || aID > bID
}

func (t *messageTrigger) initWindowBounds() {
	at := triggerTime(*t)
	t.firstTriggerAt = minNonZeroTime(t.firstTriggerAt, at)
	if isNewerCursor(at, t.message.ID, t.latestTriggerAt, t.latestTriggerMsgID) {
		t.latestTriggerAt = at
		t.latestTriggerMsgID = t.message.ID
	}
}

func mergeCoalescedTrigger(prev, next messageTrigger) messageTrigger {
	prev.initWindowBounds()
	next.initWindowBounds()
	merged := next
	merged.firstTriggerAt = minNonZeroTime(prev.firstTriggerAt, next.firstTriggerAt)
	if isNewerCursor(prev.latestTriggerAt, prev.latestTriggerMsgID, merged.latestTriggerAt, merged.latestTriggerMsgID) {
		merged.latestTriggerAt = prev.latestTriggerAt
		merged.latestTriggerMsgID = prev.latestTriggerMsgID
	}
	return merged
}

func minNonZeroTime(times ...time.Time) time.Time {
	var earliest time.Time
	for _, t := range times {
		if t.IsZero() {
			continue
		}
		norm := sqltype.NormalizeTime(t)
		if earliest.IsZero() || norm.Before(earliest) {
			earliest = norm
		}
	}
	return earliest
}

// computeMessageWindow computes the incremental MaterialWindow for a message-triggered Run.
// If the session already has a LastProcessedAt watermark, Start uses that watermark with AfterMsgID excluding the boundary message;
// otherwise (first run) Start uses firstTriggerAt. End is always the latest trigger message time.
func computeMessageWindow(state model.AutomationSessionState, firstTriggerAt, latestTriggerAt time.Time, latestMsgID string) *model.MaterialWindow {
	end := sqltype.NormalizeTime(latestTriggerAt)
	if state.LastProcessedAt != nil {
		start := sqltype.NormalizeTime(*state.LastProcessedAt)
		endMsgID := latestMsgID
		if end.Before(start) {
			end = start
			endMsgID = state.LastProcessedMsgID
		}
		return &model.MaterialWindow{
			Start:      start,
			End:        end,
			AfterMsgID: state.LastProcessedMsgID,
			EndMsgID:   endMsgID,
		}
	}
	start := sqltype.NormalizeTime(firstTriggerAt)
	if start.IsZero() {
		start = end
	}
	if end.Before(start) {
		end = start
	}
	return &model.MaterialWindow{
		Start:    start,
		End:      end,
		EndMsgID: latestMsgID,
	}
}

func (t messageTrigger) installed() *model.PluginInvocation {
	if t.invocation != nil {
		return t.invocation
	}
	return t.message.Installed
}

// messageSlot serializes (automation, channel, session); messages arriving during execution coalesce into the latest pending.
type messageSlot struct {
	queue      []messageTrigger
	sequence   int64
	pending    *messageTrigger
	notify     chan struct{}
	cancel     chan struct{}
	cancelOnce sync.Once
	runID      base.RunID
}

func (slot *messageSlot) stop() {
	if slot == nil || slot.cancel == nil {
		return
	}
	slot.cancelOnce.Do(func() { close(slot.cancel) })
}

// CancelBotSlots aborts in-memory debounce timers and queued slots for the given Automations after a Bot disable commits.
func (s *Service) CancelBotSlots(automationIDs []base.TaskID) {
	if s == nil || len(automationIDs) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, slot := range s.messages {
		if slices.Contains(automationIDs, key.automationID) {
			slot.pending = nil
			slot.queue = nil
			slot.stop()
			delete(s.messages, key)
		}
	}
}

// ActiveRunIDsForAutomations returns currently registered in-flight Run IDs owned by any of the given Automations.
func (s *Service) ActiveRunIDsForAutomations(automationIDs []base.TaskID) []base.RunID {
	if s == nil || len(automationIDs) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var ids []base.RunID
	for id, active := range s.active {
		if slices.Contains(automationIDs, id) && active.runID != "" {
			ids = append(ids, active.runID)
		}
	}
	for key, slot := range s.messages {
		if slices.Contains(automationIDs, key.automationID) && slot.runID != "" && !slices.Contains(ids, slot.runID) {
			ids = append(ids, slot.runID)
		}
	}
	return ids
}

// ActiveRunIDsForBot returns currently registered in-flight trial Run IDs whose frozen launch identity matches botID.
func (s *Service) ActiveRunIDsForBot(botID base.BotID) []base.RunID {
	if s == nil || botID == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var ids []base.RunID
	for runID, trialBotID := range s.activeTrials {
		if trialBotID == botID {
			ids = append(ids, runID)
		}
	}
	return ids
}

// messageOutcome determines whether a window attempt continues, backs off, or exits the slot.
type messageOutcome int

const (
	// messageDone means the planner considers the window handled (external wakeup published) and pending conditionally cleared.
	messageDone messageOutcome = iota
	// messageRetry means the planner considers the trigger unhandled: retry with backoff, then record run_failed and retain pending on exhaustion.
	messageRetry
	// messageCapacity means engine capacity is full: retry after short backoff without consuming retries.
	messageCapacity
	// messageStop means configuration is disabled/deleted or context ended: stop the slot.
	messageStop
	// messageFailed is a terminal installed-function outcome, never eligible for replay.
	messageFailed
	// messageCanceled is terminal and never retried.
	messageCanceled
	// messageSettled preserves a concurrent lifecycle or coalescing result without overwriting it.
	messageSettled
)

// Listen initializes the durable watermark before accepting sources, then restores unfinished assignments.
// Message and Channel event Automations admit only from the committed log; wakes and the one-second scan reduce latency.
func (s *Service) Listen(ctx context.Context, events Events) error {
	if err := s.ReloadLabels(ctx); err != nil {
		return err
	}
	if err := s.initializeSchedules(ctx); err != nil {
		return err
	}
	if err := s.store.InitializeEventConsumer(ctx, "tasks"); err != nil {
		return err
	}
	owned, cancel := context.WithCancel(ctx)
	s.messageCancel = cancel
	if err := s.resumePending(owned); err != nil {
		cancel()
		return err
	}
	if err := s.dispatchManual(owned); err != nil {
		cancel()
		return err
	}
	appended := events.Appended()
	s.messageWG.Go(func() { s.scheduleLoop(owned) })
	s.messageWG.Go(func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			if err := s.scanEvents(owned); err != nil && owned.Err() == nil {
				s.logAdmissionError(owned, err)
			}
			select {
			case <-owned.Done():
				return
			case <-appended:
			case <-ticker.C:
			}
		}
	})
	s.messageWG.Go(func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			released := s.engine.Released()
			if err := s.dispatchManual(owned); err != nil && owned.Err() == nil {
				xlog.WithError(zerolog.Ctx(owned).Error(), err).Msg("Dispatch of queued Runs failed")
			}
			select {
			case <-owned.Done():
				return
			case <-released:
			case <-ticker.C:
			}
		}
	})
	s.messageWG.Go(func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-owned.Done():
				return
			case now := <-ticker.C:
				if err := s.store.PruneEvents(owned, now); err != nil && owned.Err() == nil {
					s.logAdmissionError(owned, err)
				}
				if _, err := s.store.PruneEventExecutions(owned, now); err != nil && owned.Err() == nil {
					s.logAdmissionError(owned, err)
				}
				if _, err := s.PruneTrialRuns(owned, now); err != nil && owned.Err() == nil {
					s.logAdmissionError(owned, err)
				}
			}
		}
	})
	return nil
}

// Close stops message admission and waits for preparation/wait goroutines; workflow closes Runs, and accounting completes when executions exit.
func (s *Service) Close() {
	s.mu.Lock()
	s.closed = true
	if s.messageCancel != nil {
		s.messageCancel()
	}
	if s.backgroundCancel != nil {
		s.backgroundCancel()
	}
	s.mu.Unlock()
	s.messageWG.Wait()
	s.backgroundWG.Wait()
}

// resumePending restores frozen, not-started or known-result work without source backfill.
func (s *Service) resumePending(ctx context.Context) error {
	recoveredIDs, err := s.store.RecoverEventExecutions(ctx)
	if err != nil {
		return err
	}
	if len(recoveredIDs) > 0 {
		s.publishOutcomeUpdated(ctx, recoveredIDs)
	}
	rows, err := s.store.PendingEventExecutions(ctx)
	if err != nil {
		return err
	}
	for _, work := range rows {
		row, err := s.store.Automation(ctx, work.AutomationID)
		if err != nil && !errors.Is(err, errors.ErrNotFound) {
			return err
		}
		trigger := "event"
		if work.Type == model.MessageCreated {
			trigger = "message"
		}
		effective := false
		var stopEpoch int64
		if err == nil {
			var effErr error
			effective, stopEpoch, effErr = s.store.AutomationEffectiveState(ctx, row)
			if effErr != nil {
				return effErr
			}
		}
		if err != nil || !effective || row.Trigger != trigger || work.BotID != string(row.BotID) || work.BotStopEpoch != stopEpoch {
			if err := s.store.FinishEventAttempt(ctx, work.Sequence, work.AutomationID, "rejected", "automation_unavailable", model.EventAttempt{}); err != nil {
				return err
			}
			if work.EventID != "" {
				s.publishOutcomeUpdated(ctx, []string{work.EventID})
			}
			continue
		}
		pending, err := frozenTrigger(work)
		if err != nil {
			return err
		}
		pending.arrived = time.Now()
		s.admit(ctx, messageKey{row.ID, model.SessionRef{ChannelID: work.ChannelID, SessionID: work.SessionID}}, pending)
	}
	return nil
}

// admit merges a trigger into its key's slot: update pending for an existing slot, otherwise create a slot and start its window loop.
// Slot count depends only on enabled rules and matched sessions; engine capacity bounds concurrency.
// While a manual execution of the same Automation is in flight, reject the message window and return false.
func (s *Service) admit(ctx context.Context, key messageKey, trigger messageTrigger) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.admitLocked(ctx, key, trigger)
}

func (s *Service) admitLocked(ctx context.Context, key messageKey, trigger messageTrigger) bool {
	if s.closed || ctx.Err() != nil {
		return false
	}
	if _, manual := s.active[key.automationID]; manual {
		return false
	}
	trigger.initWindowBounds()
	if slot := s.messages[key]; slot != nil {
		if trigger.sequence <= slot.sequence {
			return true
		}
		slot.sequence = trigger.sequence
		if trigger.coalesce == "none" {
			slot.queue = append(slot.queue, trigger)
			return true
		}
		merged := trigger
		if slot.pending != nil {
			merged = mergeCoalescedTrigger(*slot.pending, trigger)
		}
		slot.pending = &merged
		if slot.notify != nil {
			select {
			case slot.notify <- struct{}{}:
			default:
			}
		}
		return true
	}
	slot := &messageSlot{sequence: trigger.sequence, notify: make(chan struct{}, 1), cancel: make(chan struct{})}
	s.messages[key] = slot
	s.messageWG.Go(func() { s.messageLoop(ctx, key, slot, trigger) })
	return true
}

// syncCoalescedWinner propagates an updated window_start from a cross-batch out-of-order coalesce
// into an active slot (extending its earliest trigger bound), or wakes a previously removed slot
// (such as an exhausted run_failed winner) so it re-enters messageLoop with the merged window.
func (s *Service) syncCoalescedWinner(ctx context.Context, key messageKey, trigger messageTrigger) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || ctx.Err() != nil {
		return false
	}
	if _, manual := s.active[key.automationID]; manual {
		return false
	}
	trigger.initWindowBounds()
	if slot := s.messages[key]; slot != nil {
		if trigger.sequence < slot.sequence {
			return true
		}
		slot.sequence = trigger.sequence
		if trigger.coalesce == "none" {
			return true
		}
		merged := trigger
		if slot.pending != nil {
			merged = mergeCoalescedTrigger(*slot.pending, trigger)
		}
		slot.pending = &merged
		if slot.notify != nil {
			select {
			case slot.notify <- struct{}{}:
			default:
			}
		}
		return true
	}
	slot := &messageSlot{sequence: trigger.sequence, notify: make(chan struct{}, 1), cancel: make(chan struct{})}
	s.messages[key] = slot
	s.messageWG.Go(func() { s.messageLoop(ctx, key, slot, trigger) })
	return true
}

func matchesSenderSelection(uris []string, channelID base.ChannelID, senderID string) bool {
	for _, raw := range uris {
		ref, err := uri.ParseIdentityURI(raw)
		if err != nil {
			continue
		}
		if ref.ChannelID == string(channelID) && ref.SourceID == senderID {
			return true
		}
	}
	return false
}

func matchesWithTargets(row model.Automation, m *model.MessageInput, lookup model.SessionLabelLookup, targets *model.SessionTargets) (bool, string, error) {
	if !row.Enabled || row.Trigger != "message" {
		return false, "disabled_or_trigger_mismatch", nil
	}
	rules, err := row.SessionRules.Decode[[]model.SessionRules]()
	if err != nil {
		return false, "", err
	}
	if !model.MatchSessionRules(rules, m.ChannelID, m.SessionID, lookup, targets, model.SessionMatchOptions{
		EmptyPolicy: model.EmptyDeny,
		CheckSelf:   true,
		IsSelf:      m.IsSelf,
	}) {
		return false, "session_mismatch", nil
	}
	if m.SenderID == "" {
		return false, "sender_mismatch", nil
	}
	if !row.Senders.IsSQLNull() {
		selection, err := row.Senders.Decode[model.SenderSelection]()
		if err != nil {
			return false, "", err
		}
		if len(selection.Allow) > 0 || len(selection.Deny) > 0 {
			if matchesSenderSelection(selection.Deny, m.ChannelID, m.SenderID) {
				return false, "sender_mismatch", nil
			}
			if len(selection.Allow) > 0 && !matchesSenderSelection(selection.Allow, m.ChannelID, m.SenderID) {
				return false, "sender_mismatch", nil
			}
		}
	}
	filters, err := row.MessageFilters.Decode[[]model.MessageFilter]()
	if err != nil {
		return false, "", err
	}
	if len(filters) == 0 {
		return true, "", nil
	}
	directState := model.DirectStateUnresolved
	if model.NeedsDirectCheck(filters) {
		directState, _ = resolveSessionDirectState(targets, m.ChannelID, m.SessionID)
	}
	if !model.MatchesMessageMetadataFilters(filters, *m, directState) {
		if model.NeedsDirectCheck(filters) && directState == model.DirectStateUnresolved && model.MatchesMessageMetadataFilters(filters, *m, model.DirectStateDirect) {
			return false, DetailDirectStateUnresolved, nil
		}
		return false, "metadata_filter_mismatch", nil
	}
	matchedIdx, matchedPrefix := model.MatchMessageFilters(filters, *m, directState)
	if len(matchedIdx) == 0 {
		return false, "content_filter_mismatch", nil
	}
	m.MatchedTriggers = matchedIdx
	m.MatchedPrefix = matchedPrefix
	return true, "", nil
}

func (s *Service) messageBusy(id base.TaskID) bool {
	for key := range s.messages {
		if key.automationID == id {
			return true
		}
	}
	return false
}

// messageLoop runs windows serially for a key, conditionally clearing pending only on completion;
// failures use fixed backoff then record run_failed once on exhaustion; full capacity uses short backoff.
// Messages arriving during waits update only pending; the next round opens with the latest message.
// Capacity and failure retries keep the current window's trigger unless a newer message arrives.
// Exhaustion leaves persisted pending work for the next message or startup instead of retrying endlessly.
func (s *Service) messageLoop(ctx context.Context, key messageKey, slot *messageSlot, trigger messageTrigger) {
	failures := 0
	capacity := messageCapacityRetry
	retrying := false
	for {
		s.mu.Lock()
		window := trigger
		window.initWindowBounds()
		if slot.pending != nil {
			window = mergeCoalescedTrigger(window, *slot.pending)
			slot.pending = nil
		}
		if slot.notify != nil {
			select {
			case <-slot.notify:
			default:
			}
		}
		slot.runID = ""
		s.mu.Unlock()

		if !retrying && window.coalesce != "none" {
			if row, rowErr := s.store.Automation(ctx, key.automationID); rowErr == nil && row.Trigger == "message" && row.DebounceSeconds > 0 {
				debounce := time.Duration(row.DebounceSeconds) * time.Second
				if !s.waitDebounce(ctx, key, slot, &window, debounce) {
					return
				}
			}
		}
		retrying = false

		// Capture engine slot-release broadcast BEFORE starting so slot releases during startMessage never cause a missed wake.
		var released <-chan struct{}
		if s.engine != nil {
			released = s.engine.Released()
		}
		started, dbWinStart, err := s.store.EventExecutionPendingWindow(ctx, window.sequence, key.automationID)
		outcome := messageDone
		if err == nil && started {
			s.mu.Lock()
			if slot.pending != nil && slot.pending.sequence == window.sequence {
				window = mergeCoalescedTrigger(window, *slot.pending)
				slot.pending = nil
			}
			s.mu.Unlock()
			if dbWinStart != nil && !dbWinStart.IsZero() {
				window.firstTriggerAt = minNonZeroTime(window.firstTriggerAt, *dbWinStart)
			}
			if s.beforeStartMessage != nil {
				s.beforeStartMessage(ctx, key)
			}
			outcome, err = s.startMessage(ctx, key, slot, &window)
		}
		if err != nil && outcome == messageDone {
			outcome = messageRetry
		}
		if outcome == messageStop && err != nil && !errors.Is(err, ErrTargetMissing) && !errors.Is(err, model.ErrPluginAutomationSkipped) && !errors.Is(err, errors.ErrNotFound) && !errors.Is(err, errors.ErrPermissionDenied) && !errors.Is(err, errors.ErrUnauthenticated) {
			outcome = messageRetry
		}
		if started && ctx.Err() == nil && outcome != messageSettled {
			status := map[messageOutcome]string{messageDone: "succeeded", messageRetry: "retrying", messageCapacity: "queued", messageStop: "rejected", messageFailed: "failed", messageCanceled: "canceled"}[outcome]
			reason := ""
			if err != nil {
				desc := errors.Describe(err)
				reason = desc.Message
				if outcome == messageCanceled || outcome == messageFailed {
					reason = cmp.Or(desc.Detail, reason)
				}
				if errors.Is(err, ErrTargetMissing) {
					reason = "target_missing"
				}
				reason = truncateReason(reason, 512)
			}
			result := model.EventAttempt{}
			if slot.runID != "" {
				run, readErr := s.records.Run(ctx, slot.runID)
				if readErr != nil || run.Status == "running" {
					if readErr == nil {
						readErr = errors.ErrUnavailable.New("Run outcome was not recorded")
					}
					s.logAdmissionError(ctx, readErr)
					s.removeSlot(key, slot)
					return
				}
				result.RunID, result.Outcome = run.ID, run.Status
				if outcome == messageDone && run.Status == "succeeded" && window.event == nil && window.invocation == nil {
					window.initWindowBounds()
					if wmErr := s.store.AdvanceAutomationSessionWatermark(ctx, key.automationID, key.session.ChannelID, key.session.SessionID, window.latestTriggerAt, window.latestTriggerMsgID); wmErr != nil {
						xlog.WithError(zerolog.Ctx(ctx).Warn().Str("automationID", string(key.automationID)), wmErr).Msg("Message automation watermark could not be advanced")
					}
				}
			}
			if writeErr := s.store.FinishEventAttempt(ctx, window.sequence, key.automationID, status, reason, result); writeErr != nil {
				s.logAdmissionError(ctx, writeErr)
				s.removeSlot(key, slot)
				return
			}
			if window.eventID != "" {
				s.publishOutcomeUpdated(ctx, []string{window.eventID})
			}
		}
		if ctx.Err() != nil {
			s.removeSlot(key, slot)
			return
		}
		if err != nil {
			ev := xlog.WithError(zerolog.Ctx(ctx).Warn().Str("automationID", string(key.automationID)), err)
			if slot.runID != "" {
				ev.Str("runID", string(slot.runID)).Msg("Message automation run failed")
			} else {
				ev.Msg("Message automation could not start")
			}
		}
		switch outcome {
		case messageStop, messageFailed, messageCanceled, messageSettled:
			next, ok := s.nextMessage(key, slot)
			if !ok {
				return
			}
			trigger = next
			failures, capacity = 0, messageCapacityRetry
			continue
		case messageCapacity:
			wokeBySignal, ok := sleepCancelOrWake(ctx, slot.cancel, released, capacity)
			if !ok {
				s.removeSlot(key, slot)
				return
			}
			if wokeBySignal {
				capacity = messageCapacityRetry
			} else {
				capacity = min(capacity*2, messageCapacityMax)
			}
			trigger = window
			retrying = true
			continue
		case messageRetry:
			if failures < len(messageRetryDelays) {
				delay := messageRetryDelays[failures]
				failures++
				if !sleepCancel(ctx, slot.cancel, delay) {
					s.removeSlot(key, slot)
					return
				}
				trigger = window
				retrying = true
				continue
			}
			if err := s.store.FinishEventAttempt(ctx, window.sequence, key.automationID, "run_failed", "retry_exhausted", model.EventAttempt{RunID: slot.runID}); err != nil {
				s.logAdmissionError(ctx, err)
			} else if window.eventID != "" {
				s.publishOutcomeUpdated(ctx, []string{window.eventID})
			}
			if err := s.recordSkip(ctx, key, "run_failed", time.Now()); err != nil && ctx.Err() == nil {
				xlog.WithError(zerolog.Ctx(ctx).Warn().Str("automationID", string(key.automationID)), err).Msg("Failed window could not be recorded")
			}
			next, ok := s.nextMessage(key, slot)
			if !ok {
				return
			}
			trigger = next
			failures, capacity = 0, messageCapacityRetry
			continue
		}
		failures, capacity = 0, messageCapacityRetry
		next, ok := s.nextMessage(key, slot)
		if !ok {
			return
		}
		trigger = next
	}
}

// removeSlot removes the slot only if it still owns the key, avoiding deletion of a later replacement.
func (s *Service) removeSlot(key messageKey, slot *messageSlot) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.messages[key] == slot {
		delete(s.messages, key)
	}
}

// sleepCancelOrWake waits for d, returning early with wokeBySignal=true if wake closes (engine slot released),
// or returns ok=false if ctx or cancelCh closes.
func sleepCancelOrWake(ctx context.Context, cancelCh, wake <-chan struct{}, d time.Duration) (wokeBySignal bool, ok bool) {
	select {
	case <-cancelCh:
		return false, false
	default:
	}
	if wake != nil {
		select {
		case <-wake:
			return true, ctx.Err() == nil
		default:
		}
	}
	if d <= 0 {
		return false, ctx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false, false
	case <-cancelCh:
		return false, false
	case <-wake:
		return true, true
	case <-timer.C:
		return false, true
	}
}

// sleepCancel waits for d or returns false if ctx or cancelCh is closed.
func sleepCancel(ctx context.Context, cancelCh <-chan struct{}, d time.Duration) bool {
	select {
	case <-cancelCh:
		return false
	default:
	}
	if d <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-cancelCh:
		return false
	case <-timer.C:
		return true
	}
}

// executeMessage accounts on execution exit, independent of message waiters or terminal-event callbacks that shutdown may skip.
func (s *Service) executeMessage(ctx context.Context, run execution.Run, flow *workflow.Flow) (workflow.Outcome, error) {
	defer func() {
		write, cancel := context.WithTimeout(context.WithoutCancel(ctx), messageFinishTimeout)
		defer cancel()
		if ctx.Err() != nil {
			cfg, err := run.Config.Decode[model.RunConfig]()
			if err == nil && cfg.EventSequence != 0 {
				status := "canceled"
				err = s.store.FinishEventAttempt(write, cfg.EventSequence, base.TaskID(run.AutomationID), status, "canceled", model.EventAttempt{RunID: run.ID, Outcome: "canceled"})
				if err == nil && cfg.EventID != "" {
					s.publishOutcomeUpdated(write, []string{cfg.EventID})
				}
			}
			if err != nil {
				s.logAdmissionError(ctx, err)
			}
		}
	}()
	return s.execute(ctx, run, flow)
}

// recordSkip records a skip that created no Run; neither pending nor record progress advances.
func (s *Service) recordSkip(ctx context.Context, key messageKey, reason string, now time.Time) error {
	return s.store.AddAutomationSessionSkipped(ctx, key.automationID, key.session.ChannelID, key.session.SessionID, reason, now)
}

func messageInput(m model.Message) model.MessageInput {
	return model.MessageInput{ID: m.ID, ChannelID: m.ChannelID, SessionID: m.SessionID, SenderID: m.SenderID, SenderName: m.SenderName, IsSelf: m.IsSelf, IsMentionSelf: m.IsMentionSelf, Time: m.Time.Local(), Type: m.Type, Content: m.Content, Media: m.Media.Bytes(), Mentions: m.Mentions.Bytes(), SubmessageCount: int(m.SubmessageCount)}
}

// next runs under the task mutex; FIFO inputs remain separate while latest replaces only pending.
func (slot *messageSlot) next() messageTrigger {
	if len(slot.queue) > 0 {
		trigger := slot.queue[0]
		slot.queue = slot.queue[1:]
		return trigger
	}
	trigger := *slot.pending
	slot.pending = nil
	return trigger
}

func (s *Service) nextMessage(key messageKey, slot *messageSlot) (messageTrigger, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	slot.runID = ""
	if slot.pending == nil && len(slot.queue) == 0 {
		delete(s.messages, key)
		return messageTrigger{}, false
	}
	return slot.next(), true
}

// waitDebounce waits silently for quiet period d; each newer message arriving in slot resets the timer
// and merges pending into window while preserving [min firstTriggerAt, max (latestTriggerAt, latestTriggerMsgID)].
func (s *Service) waitDebounce(ctx context.Context, key messageKey, slot *messageSlot, window *messageTrigger, d time.Duration) bool {
	window.initWindowBounds()
	timer := time.NewTimer(d)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			s.removeSlot(key, slot)
			return false
		case <-slot.cancel:
			s.removeSlot(key, slot)
			return false
		case <-slot.notify:
			s.mu.Lock()
			if slot.pending != nil {
				*window = mergeCoalescedTrigger(*window, *slot.pending)
				slot.pending = nil
			}
			s.mu.Unlock()
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(d)
		case <-timer.C:
			s.mu.Lock()
			if slot.pending != nil {
				*window = mergeCoalescedTrigger(*window, *slot.pending)
				slot.pending = nil
			}
			s.mu.Unlock()
			return true
		}
	}
}

func (s *Service) startMessage(ctx context.Context, key messageKey, slot *messageSlot, trigger *messageTrigger) (messageOutcome, error) {
	row, err := s.store.Automation(ctx, key.automationID)
	if err != nil {
		return messageStop, err
	}
	if row.OwnerPlugin != "" {
		resolved, rErr := s.resolvePluginAutomation(ctx, row)
		if rErr != nil {
			if errors.Is(rErr, errors.ErrNotFound) {
				return messageStop, rErr
			}
			if errors.Is(rErr, model.ErrPluginAutomationSkipped) {
				reason := cmp.Or(errors.Describe(rErr).Detail, errors.Describe(rErr).Message)
				_ = s.store.UpdateAutomation(ctx, row.ID, map[string]any{"schedule_error": reason})
				return messageStop, rErr
			}
			return messageFailed, rErr
		}
		if !resolved.Enabled {
			return messageStop, errors.ErrUnavailable.New("Automation is disabled")
		}
		if trigger.event != nil {
			if resolved.Trigger != "event" || !matchesAnyEventPattern(resolved.Events, trigger.event.Type) {
				return messageStop, errors.ErrUnavailable.New("Automation trigger changed during reload")
			}
		} else if trigger.invocation == nil && resolved.Trigger != "message" {
			return messageStop, errors.ErrUnavailable.New("Automation trigger changed during reload")
		}
		row = resolved
	}
	action, err := actionValue(row)
	if err != nil {
		return messageFailed, err
	}
	return s.startTriggerRun(ctx, key, slot, row, action, trigger)
}

// frozenTrigger decodes an assignment's frozen input by its log type.
func frozenTrigger(work model.EventExecution) (messageTrigger, error) {
	trigger := messageTrigger{sequence: work.Sequence, eventID: work.EventID, coalesce: work.Coalesce, botID: work.BotID, botStopEpoch: work.BotStopEpoch}
	if work.WindowStart != nil && !work.WindowStart.IsZero() {
		trigger.firstTriggerAt = sqltype.NormalizeTime(*work.WindowStart)
	}
	if work.Type == model.MessageCreated {
		input, err := work.Input.Decode[model.MessageInput]()
		trigger.message = input
		return trigger, err
	}
	invocation, err := work.Input.Decode[model.PluginInvocation]()
	if err == nil && invocation.Snapshot.Name != "" {
		trigger.invocation = &invocation
		return trigger, nil
	}
	ev, evErr := work.Input.Decode[model.EventInput]()
	if evErr == nil && ev.Type != "" {
		trigger.event = &ev
		return trigger, nil
	}
	return trigger, cmp.Or(err, evErr)
}

func truncateReason(s string, maxBytes int) string {
	s = strings.TrimSpace(s)
	if len(s) <= maxBytes || maxBytes <= 0 {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}
