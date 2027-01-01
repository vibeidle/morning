package notify

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"fmt"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

const (
	outboxFailedDedupKey = "ops:outbox_failed"
	backoffFirstDelay    = 6 * time.Hour
	backoffRepeatDelay   = 24 * time.Hour
	consecutiveFailMin   = 3
)

func channelOfflineKey(id string) string      { return "ops:channel_offline:" + id }
func automationFailureKey(id string) string   { return "ops:automation_failures:" + id }
func webhookDropKey(id base.WebhookID) string { return "ops:webhook_drop:" + string(id) }

func (s *Service) consumeLoop(ctx context.Context, sub *event.Subscription) {
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-sub.Events():
			if !ok {
				return
			}
			s.HandleEvent(ctx, ev)
		}
	}
}

// HandleEvent processes one domain event synchronously (exported for deterministic tests).
func (s *Service) HandleEvent(ctx context.Context, ev event.Event) {
	switch ev.Type {
	case event.ChannelOffline:
		s.handleChannelOffline(ctx, ev)
	case event.ChannelStatus:
		s.handleChannelStatus(ctx, ev)
	case event.ChannelRemoved:
		s.handleChannelRemoved(ctx, ev)
	case event.RunFinished:
		s.handleRunFinished(ctx, ev)
	case event.OutboxFinished:
		s.handleOutboxFinished(ctx, ev)
	case event.OutboxDrafted:
		s.handleOutboxDrafted(ctx, ev)
	case event.PendingActionUpdated:
		s.handlePendingActionUpdated(ctx, ev)
	case event.ChatApprovalUpdated:
		s.handleChatApprovalUpdated(ctx, ev)
	}
}

func (s *Service) handleChannelOffline(ctx context.Context, ev event.Event) {
	chID := strings.TrimSpace(ev.ChannelID)
	if chID == "" {
		return
	}
	now := s.now()
	since := now
	if len(ev.Data) > 0 {
		var payload struct {
			Since time.Time `json:"since"`
		}
		if json.Unmarshal(ev.Data, &payload) == nil && !payload.Since.IsZero() {
			since = payload.Since.UTC()
		}
	}
	chName, chType := s.channelDisplay(ctx, chID)
	title := formatChannelOfflineTitle(chType, chName)
	summary := fmt.Sprintf("%s has been offline", chName)
	link := fmt.Sprintf("/channels/%s/info", chID)

	state := model.NotificationState{
		DedupKey:         channelOfflineKey(chID),
		Kind:             model.NotificationKindChannelOffline,
		SourceID:         chID,
		Title:            model.SanitizeNotificationText(title, model.NotificationMaxTitleRunes),
		Summary:          model.SanitizeNotificationText(summary, model.NotificationMaxSummaryRunes),
		Link:             link,
		FirstTriggeredAt: since,
		UpdatedAt:        now,
	}
	_, created, err := s.store.CreateNotificationStateIfAbsent(ctx, state)
	if err != nil {
		xlog.WithError(zerolog.Ctx(ctx).Warn().Str("channelID", chID), err).Msg("Failed to activate channel offline notification state")
		return
	}
	if !created {
		return
	}
	s.notifyAndStampState(ctx, state, now)
	s.publishHealth(ctx)
}

func (s *Service) handleChannelStatus(ctx context.Context, ev event.Event) {
	chID := strings.TrimSpace(ev.ChannelID)
	if chID == "" || len(ev.Data) == 0 {
		return
	}
	var payload struct {
		Online bool `json:"online"`
	}
	if json.Unmarshal(ev.Data, &payload) != nil || !payload.Online {
		return
	}
	s.resolveOpsState(ctx, channelOfflineKey(chID), true)
}

func (s *Service) handleChannelRemoved(ctx context.Context, ev event.Event) {
	chID := strings.TrimSpace(ev.ChannelID)
	if chID == "" {
		return
	}
	s.resolveOpsState(ctx, channelOfflineKey(chID), false)
}

func (s *Service) handleRunFinished(ctx context.Context, ev event.Event) {
	if len(ev.Data) == 0 {
		return
	}
	var payload model.RunFinished
	if json.Unmarshal(ev.Data, &payload) != nil || payload.AutomationID == "" {
		return
	}
	key := automationFailureKey(payload.AutomationID)
	switch payload.Status {
	case "succeeded":
		s.resolveOpsState(ctx, key, true)
	case "failed":
		recent, err := s.store.RecentNonCanceledTerminalAutomationAssignments(ctx, base.TaskID(payload.AutomationID), consecutiveFailMin)
		if err != nil || len(recent) < consecutiveFailMin {
			return
		}
		for _, row := range recent {
			if row.Status != "failed" {
				return
			}
		}
		autoName := payload.AutomationID
		if auto, err := s.store.Automation(ctx, base.TaskID(payload.AutomationID)); err == nil && strings.TrimSpace(auto.Name) != "" {
			autoName = strings.TrimSpace(auto.Name)
		}
		now := s.now()
		state := model.NotificationState{
			DedupKey:         key,
			Kind:             model.NotificationKindAutomationFailures,
			SourceID:         payload.AutomationID,
			Title:            model.SanitizeNotificationText(fmt.Sprintf("Rule %q failed repeatedly", autoName), model.NotificationMaxTitleRunes),
			Summary:          model.SanitizeNotificationText(fmt.Sprintf("%s failed %d consecutive runs", autoName, consecutiveFailMin), model.NotificationMaxSummaryRunes),
			Link:             fmt.Sprintf("/automations/%s", payload.AutomationID),
			FirstTriggeredAt: now,
			UpdatedAt:        now,
		}
		_, created, err := s.store.CreateNotificationStateIfAbsent(ctx, state)
		if err != nil {
			xlog.WithError(zerolog.Ctx(ctx).Warn().Str("automationID", payload.AutomationID), err).Msg("Failed to activate automation failure notification state")
			return
		}
		if !created {
			return
		}
		s.notifyAndStampState(ctx, state, now)
		s.publishHealth(ctx)
	}
}

func (s *Service) handleOutboxFinished(ctx context.Context, ev event.Event) {
	if len(ev.Data) == 0 {
		return
	}
	var payload model.OutboxFinished
	if json.Unmarshal(ev.Data, &payload) != nil || payload.OutboxID == "" {
		return
	}
	if payload.AuthorID == model.NotificationOutboxAuthorID {
		s.syncIMDeliveryFromOutbox(ctx, payload.OutboxID, payload.Status)
		return
	}
	if payload.Status != model.OutboxStatusFailed && payload.Status != model.OutboxStatusPartial {
		return
	}
	ordinaryFailed, lastChannel := s.countOrdinaryFailedOutboxTargets(ctx, payload.OutboxID)
	if ordinaryFailed <= 0 {
		return
	}
	s.enqueueOutboxFailure(payload.OutboxID, ordinaryFailed, lastChannel)
}

// countOrdinaryFailedOutboxTargets counts failed targets that do NOT belong to Attention
// (neither outcome_unknown=true nor status='failed' with non-empty message_ids).
func (s *Service) countOrdinaryFailedOutboxTargets(ctx context.Context, outboxID string) (int, string) {
	if s.store == nil {
		return 0, ""
	}
	failedRows, err := s.store.OutboxTargetsByStatus(ctx, outboxID, model.OutboxTargetStatusFailed)
	if err != nil {
		return 0, ""
	}
	deniedRows, err := s.store.OutboxTargetsByStatus(ctx, outboxID, model.OutboxTargetStatusDeniedByPlugin)
	if err == nil {
		failedRows = append(failedRows, deniedRows...)
	}
	count := 0
	lastChannelID := ""
	for _, tgt := range failedRows {
		if tgt.OutcomeUnknown {
			continue
		}
		if tgt.Status == model.OutboxTargetStatusFailed && len(tgt.MessageIDs) > 0 {
			continue
		}
		count++
		if tgt.ChannelID != "" {
			lastChannelID = tgt.ChannelID
		}
	}
	lastChannel := ""
	if lastChannelID != "" {
		lastChannel, _ = s.channelDisplay(ctx, lastChannelID)
	}
	return count, lastChannel
}

func (s *Service) enqueueOutboxFailure(outboxID string, failedCount int, lastChannel string) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	if _, exists := s.outboxBatch.outboxIDs[outboxID]; !exists {
		s.outboxBatch.outboxIDs[outboxID] = struct{}{}
		s.outboxBatch.failedTargets += failedCount
	}
	if lastChannel != "" {
		s.outboxBatch.lastChannel = lastChannel
	}
	if !s.disableTimers && s.outboxTimer == nil && s.started {
		runCtx := s.ctx
		s.outboxTimer = time.AfterFunc(s.outboxWindow, func() {
			s.FlushOutboxWindow(runCtx)
		})
	}
	s.mu.Unlock()
}

// FlushOutboxWindow flushes the 30s aggregated outbox failure window (exported for deterministic tests).
func (s *Service) FlushOutboxWindow(ctx context.Context) {
	s.mu.Lock()
	if s.outboxTimer != nil {
		s.outboxTimer.Stop()
		s.outboxTimer = nil
	}
	batch := s.outboxBatch
	s.outboxBatch = outboxFailureBatch{outboxIDs: map[string]struct{}{}}
	if len(batch.outboxIDs) == 0 {
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()

	now := s.now()
	existing, err := s.store.NotificationState(ctx, outboxFailedDedupKey)
	if err != nil && !errors.Is(err, errors.ErrNotFound) {
		return
	}

	s.mu.Lock()
	if errors.Is(err, errors.ErrNotFound) {
		s.outboxKnownCnt = len(batch.outboxIDs)
	} else {
		if s.outboxKnownCnt == 0 {
			s.outboxKnownCnt = parseExistingOutboxCount(existing.Title)
		}
		s.outboxKnownCnt += len(batch.outboxIDs)
	}
	totalCount := s.outboxKnownCnt
	s.mu.Unlock()

	title := fmt.Sprintf("%d outbox deliveries failed", totalCount)
	summary := fmt.Sprintf("%d recent deliveries failed", len(batch.outboxIDs))
	if batch.lastChannel != "" {
		summary = fmt.Sprintf("%d recent deliveries to %s failed", len(batch.outboxIDs), batch.lastChannel)
	}

	if errors.Is(err, errors.ErrNotFound) {
		state := model.NotificationState{
			DedupKey:         outboxFailedDedupKey,
			Kind:             model.NotificationKindOutboxFailed,
			SourceID:         "",
			Title:            model.SanitizeNotificationText(title, model.NotificationMaxTitleRunes),
			Summary:          model.SanitizeNotificationText(summary, model.NotificationMaxSummaryRunes),
			Link:             "/outbox?status=failed",
			FirstTriggeredAt: now,
			UpdatedAt:        now,
		}
		if err := s.store.UpsertNotificationState(ctx, state); err != nil {
			return
		}
		s.notifyAndStampState(ctx, state, now)
		s.publishHealth(ctx)
		return
	}

	existing.Title = model.SanitizeNotificationText(title, model.NotificationMaxTitleRunes)
	existing.Summary = model.SanitizeNotificationText(summary, model.NotificationMaxSummaryRunes)
	existing.UpdatedAt = now
	shouldNotify := !isMuted(existing.MutedUntil, now) &&
		(existing.LastNotifiedAt == nil || now.Sub(*existing.LastNotifiedAt) >= backoffRepeatDelay)
	if err := s.store.UpsertNotificationState(ctx, existing); err != nil {
		return
	}
	if shouldNotify {
		s.notifyAndStampState(ctx, existing, now)
	}
	s.publishHealth(ctx)
}

// OnWebhookDropRecorded activates the webhook drop operational fault when a drop window is persisted.
func (s *Service) OnWebhookDropRecorded(ctx context.Context, webhookID base.WebhookID) {
	if webhookID == "" || s.store == nil {
		return
	}
	whName := string(webhookID)
	if wh, err := s.store.Webhook(ctx, webhookID); err == nil && strings.TrimSpace(wh.Name) != "" {
		whName = strings.TrimSpace(wh.Name)
	}
	now := s.now()
	state := model.NotificationState{
		DedupKey:         webhookDropKey(webhookID),
		Kind:             model.NotificationKindWebhookDrop,
		SourceID:         string(webhookID),
		Title:            model.SanitizeNotificationText(fmt.Sprintf("Webhook %q dropped events", whName), model.NotificationMaxTitleRunes),
		Summary:          model.SanitizeNotificationText("Event queue was full and some events could not be delivered", model.NotificationMaxSummaryRunes),
		Link:             fmt.Sprintf("/webhooks/%s", webhookID),
		FirstTriggeredAt: now,
		UpdatedAt:        now,
	}
	_, created, err := s.store.CreateNotificationStateIfAbsent(ctx, state)
	if err != nil || !created {
		return
	}
	s.notifyAndStampState(ctx, state, now)
	s.publishHealth(ctx)
}

// OnWebhookDropAcked clears ops:webhook_drop:<id> only once zero unacknowledged drop windows remain.
func (s *Service) OnWebhookDropAcked(ctx context.Context, webhookID base.WebhookID) {
	if webhookID == "" || s.store == nil {
		return
	}
	remaining, err := s.store.WebhookDrops(ctx, webhookID, true)
	if err != nil || len(remaining) > 0 {
		return
	}
	s.resolveOpsState(ctx, webhookDropKey(webhookID), false)
}

// Sweep reconciles pending IM receipts and expired IM tasks (>30m), reconciles active operational states
// against live source existence/health, and drives 6h/24h sustained fault backoff.
func (s *Service) Sweep(ctx context.Context) error {
	if s.store == nil {
		return nil
	}
	now := s.now()
	if err := s.reconcilePendingDeliveries(ctx, now); err != nil {
		return err
	}
	states, err := s.store.ListNotificationStates(ctx)
	if err != nil {
		return err
	}
	for _, st := range states {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if s.reconcileOpsState(ctx, st, now) {
			continue
		}
		if st.Kind == model.NotificationKindOutboxFailed {
			continue
		}
		if isMuted(st.MutedUntil, now) {
			continue
		}
		lastRef := s.effectiveLastNotified(st)
		if shouldSendBackoff(st.FirstTriggeredAt, lastRef, now) {
			s.notifyAndStampState(ctx, st, now)
		}
	}
	return nil
}

// reconcileOpsState returns true if st was deleted (source gone/disabled or fault condition recovered).
func (s *Service) reconcileOpsState(ctx context.Context, st model.NotificationState, _ time.Time) bool {
	switch st.Kind {
	case model.NotificationKindChannelOffline:
		if _, err := s.store.Channel(ctx, st.SourceID); err != nil {
			if errors.Is(err, errors.ErrNotFound) {
				s.resolveOpsState(ctx, st.DedupKey, false)
				return true
			}
			return false
		}
		if enablement, err := s.store.ChannelEnablementState(ctx, base.ChannelID(st.SourceID)); err == nil && enablement == model.ChannelEnablementDisabled {
			s.resolveOpsState(ctx, st.DedupKey, false)
			return true
		}
		s.mu.Lock()
		channels := s.channels
		s.mu.Unlock()
		if channels != nil && channels.IsOnline(base.ChannelID(st.SourceID)) {
			s.resolveOpsState(ctx, st.DedupKey, true)
			return true
		}

	case model.NotificationKindAutomationFailures:
		auto, err := s.store.Automation(ctx, base.TaskID(st.SourceID))
		if err != nil {
			if errors.Is(err, errors.ErrNotFound) {
				s.resolveOpsState(ctx, st.DedupKey, false)
				return true
			}
			return false
		}
		if !auto.Enabled {
			s.resolveOpsState(ctx, st.DedupKey, false)
			return true
		}
		if auto.BotID != "" {
			if bot, err := s.store.Bot(ctx, base.BotID(auto.BotID)); err == nil && !bot.Enabled {
				s.resolveOpsState(ctx, st.DedupKey, false)
				return true
			}
		}
		recent, err := s.store.RecentNonCanceledTerminalAutomationAssignments(ctx, base.TaskID(st.SourceID), 1)
		if err == nil && len(recent) > 0 && recent[0].Status == "succeeded" {
			s.resolveOpsState(ctx, st.DedupKey, true)
			return true
		}

	case model.NotificationKindWebhookDrop:
		wh, err := s.store.Webhook(ctx, base.WebhookID(st.SourceID))
		if err != nil {
			if errors.Is(err, errors.ErrNotFound) {
				s.resolveOpsState(ctx, st.DedupKey, false)
				return true
			}
			return false
		}
		if wh.Status != "enabled" {
			s.resolveOpsState(ctx, st.DedupKey, false)
			return true
		}
		unacked, err := s.store.WebhookDrops(ctx, base.WebhookID(st.SourceID), true)
		if err == nil && len(unacked) == 0 {
			s.resolveOpsState(ctx, st.DedupKey, true)
			return true
		}
	}
	return false
}

func (s *Service) reconcilePendingDeliveries(ctx context.Context, now time.Time) error {
	s.mu.Lock()
	obSvc := s.outbox
	s.mu.Unlock()

	handledOutbox := map[string]bool{}
	expiredTasks, err := s.store.ListExpiredNotificationOutboxTasks(ctx, now.Add(-s.imExpireDuration))
	if err != nil {
		return err
	}
	for _, task := range expiredTasks {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		handledOutbox[task.ID] = true
		s.expireNotificationOutboxTask(ctx, obSvc, task.ID)
	}

	pending, err := s.store.ListPendingNotificationDeliveries(ctx)
	if err != nil {
		return err
	}
	for _, d := range pending {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if handledOutbox[d.OutboxID] {
			continue
		}
		var task *model.Outbox
		if obSvc != nil {
			task, err = obSvc.GetTask(ctx, d.OutboxID)
		} else {
			task, err = s.store.OutboxTask(ctx, d.OutboxID)
		}
		if err != nil {
			if errors.Is(err, errors.ErrNotFound) {
				_, _ = s.store.UpdateNotificationDeliveryByOutboxID(ctx, d.OutboxID, model.NotificationStatusFailed, "outbox_not_found")
			}
			continue
		}
		if model.IsTerminalOutboxStatus(task.Status) {
			s.syncIMDeliveryFromOutbox(ctx, d.OutboxID, task.Status)
			continue
		}
		if now.Sub(d.CreatedAt) >= s.imExpireDuration {
			s.expireNotificationOutboxTask(ctx, obSvc, d.OutboxID)
		}
	}
	return nil
}

func (s *Service) expireNotificationOutboxTask(ctx context.Context, obSvc Outbox, outboxID string) {
	if obSvc == nil || outboxID == "" {
		return
	}
	_, canceledTask, err := obSvc.CancelTask(ctx, outboxID)
	if err != nil {
		live, getErr := obSvc.GetTask(ctx, outboxID)
		if getErr == nil && live != nil && model.IsTerminalOutboxStatus(live.Status) {
			if live.Status == model.OutboxStatusCanceled {
				_, _ = s.store.UpdateNotificationDeliveryExpired(ctx, outboxID)
			} else {
				s.syncIMDeliveryFromOutbox(ctx, outboxID, live.Status)
			}
			return
		}
		if errors.Is(err, errors.ErrNotFound) {
			_, _ = s.store.UpdateNotificationDeliveryByOutboxID(ctx, outboxID, model.NotificationStatusFailed, "outbox_not_found")
			return
		}
		xlog.WithError(zerolog.Ctx(ctx).Warn().Str("outboxID", outboxID), err).Msg("Failed to cancel expired notification outbox task; will retry on next sweep")
		return
	}
	if canceledTask != nil && model.IsTerminalOutboxStatus(canceledTask.Status) && canceledTask.Status != model.OutboxStatusCanceled {
		s.syncIMDeliveryFromOutbox(ctx, outboxID, canceledTask.Status)
		return
	}
	_, _ = s.store.UpdateNotificationDeliveryExpired(ctx, outboxID)
}

func (s *Service) resolveOpsState(ctx context.Context, dedupKey string, sendRecovery bool) {
	prev, deleted, err := s.store.DeleteNotificationState(ctx, dedupKey)
	if err != nil || !deleted {
		return
	}
	s.mu.Lock()
	delete(s.backoffAttempted, dedupKey)
	s.mu.Unlock()
	s.publishHealth(ctx)
	if !sendRecovery || prev.LastNotifiedAt == nil {
		return
	}
	_, _ = s.dispatch(ctx, dispatchItem{
		DedupKey: prev.DedupKey,
		Category: model.NotificationCategoryOps,
		Kind:     prev.Kind,
		Title:    model.SanitizeNotificationText(recoveryTitle(prev), model.NotificationMaxTitleRunes),
		Summary:  model.SanitizeNotificationText("Fault recovered", model.NotificationMaxSummaryRunes),
		Link:     prev.Link,
		Recovery: true,
	})
}

func recoveryTitle(prev model.NotificationState) string {
	switch prev.Kind {
	case model.NotificationKindChannelOffline:
		return strings.TrimSuffix(prev.Title, " is offline") + " is back online"
	case model.NotificationKindAutomationFailures:
		return strings.TrimSuffix(prev.Title, " failed repeatedly") + " succeeded"
	case model.NotificationKindWebhookDrop:
		return strings.TrimSuffix(prev.Title, " dropped events") + " drops cleared"
	default:
		return prev.Title + " (recovered)"
	}
}

func (s *Service) notifyAndStampState(ctx context.Context, st model.NotificationState, now time.Time) {
	dispatched, err := s.dispatch(ctx, dispatchItem{
		DedupKey: st.DedupKey,
		Category: model.NotificationCategoryOps,
		Kind:     st.Kind,
		Title:    st.Title,
		Summary:  st.Summary,
		Link:     st.Link,
	})
	if err != nil {
		xlog.WithError(zerolog.Ctx(ctx).Warn().Str("dedupKey", st.DedupKey), err).Msg("Notification dispatch failed")
		return
	}
	if dispatched > 0 {
		s.mu.Lock()
		delete(s.backoffAttempted, st.DedupKey)
		s.mu.Unlock()
		_ = s.store.UpdateNotificationStateLastNotified(ctx, st.DedupKey, now, now)
		return
	}
	s.mu.Lock()
	s.backoffAttempted[st.DedupKey] = now
	s.mu.Unlock()
}

func (s *Service) effectiveLastNotified(st model.NotificationState) time.Time {
	ref := st.FirstTriggeredAt
	if st.LastNotifiedAt != nil && st.LastNotifiedAt.After(ref) {
		ref = *st.LastNotifiedAt
	}
	s.mu.Lock()
	attempted, ok := s.backoffAttempted[st.DedupKey]
	s.mu.Unlock()
	if ok && attempted.After(ref) {
		ref = attempted
	}
	return ref
}

func shouldSendBackoff(firstTriggeredAt, lastNotifiedAt, now time.Time) bool {
	elapsed := now.Sub(firstTriggeredAt)
	if elapsed >= backoffFirstDelay && lastNotifiedAt.Sub(firstTriggeredAt) < backoffFirstDelay {
		return true
	}
	if elapsed >= backoffRepeatDelay && now.Sub(lastNotifiedAt) >= backoffRepeatDelay {
		return true
	}
	return false
}

func isMuted(mutedUntil *time.Time, now time.Time) bool {
	return mutedUntil != nil && now.Before(*mutedUntil)
}

func (s *Service) handleOutboxDrafted(_ context.Context, ev event.Event) {
	if len(ev.Data) == 0 {
		return
	}
	var payload model.OutboxDrafted
	if json.Unmarshal(ev.Data, &payload) != nil || payload.OutboxID == "" {
		return
	}
	if payload.AuthorID == model.NotificationOutboxAuthorID {
		return
	}
	s.enqueueAttention(attentionPendingItem{
		key:     "outbox:" + payload.OutboxID,
		kind:    "outbox",
		id:      payload.OutboxID,
		summary: "1 new outbox draft needs confirmation",
	})
}

func (s *Service) handlePendingActionUpdated(_ context.Context, ev event.Event) {
	if len(ev.Data) == 0 {
		return
	}
	var payload struct {
		ActionID  string `json:"actionID"`
		ID        string `json:"id"`
		State     string `json:"state"`
		ToolTitle string `json:"toolTitle"`
		ToolID    string `json:"toolID"`
	}
	if json.Unmarshal(ev.Data, &payload) != nil || payload.State != model.PendingActionStatePending {
		return
	}
	actionID := cmp.Or(strings.TrimSpace(payload.ActionID), strings.TrimSpace(payload.ID))
	if actionID == "" {
		return
	}
	label := cmp.Or(strings.TrimSpace(payload.ToolTitle), strings.TrimSpace(payload.ToolID), "Sensitive action")
	s.enqueueAttention(attentionPendingItem{
		key:     "pending_action:" + actionID,
		kind:    "pending_action",
		id:      actionID,
		summary: fmt.Sprintf("%q awaits approval", label),
	})
}

func (s *Service) handleChatApprovalUpdated(_ context.Context, ev event.Event) {
	if len(ev.Data) == 0 {
		return
	}
	var payload struct {
		EntryID string `json:"entryID"`
		Kind    string `json:"kind"`
		State   string `json:"state"`
		ToolID  string `json:"toolID"`
	}
	if json.Unmarshal(ev.Data, &payload) != nil || payload.EntryID == "" || payload.State != "pending" {
		return
	}
	if payload.Kind == "question" {
		s.enqueueAttention(attentionPendingItem{
			key:     "chat:" + payload.EntryID,
			kind:    "chat_question",
			id:      payload.EntryID,
			summary: "1 new chat question awaits a reply",
		})
		return
	}
	summary := "1 chat tool action awaits approval"
	if toolID := strings.TrimSpace(payload.ToolID); toolID != "" {
		summary = fmt.Sprintf("%q in chat awaits approval", toolID)
	}
	s.enqueueAttention(attentionPendingItem{
		key:     "chat:" + payload.EntryID,
		kind:    "chat_approval",
		id:      payload.EntryID,
		summary: summary,
	})
}

func (s *Service) enqueueAttention(item attentionPendingItem) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.attBatch[item.key] = item
	if !s.disableTimers && s.attTimer == nil && s.started {
		runCtx := s.ctx
		s.attTimer = time.AfterFunc(s.attentionWindow, func() {
			s.FlushAttentionWindow(runCtx)
		})
	}
	s.mu.Unlock()
}

// FlushAttentionWindow verifies only items received during the current 30s window and dispatches one coalesced alert.
func (s *Service) FlushAttentionWindow(ctx context.Context) {
	s.mu.Lock()
	if s.attTimer != nil {
		s.attTimer.Stop()
		s.attTimer = nil
	}
	if len(s.attBatch) == 0 {
		s.mu.Unlock()
		return
	}
	items := make([]attentionPendingItem, 0, len(s.attBatch))
	for _, it := range s.attBatch {
		items = append(items, it)
	}
	s.attBatch = map[string]attentionPendingItem{}
	deferredReader := s.deferred
	s.mu.Unlock()

	var activeChatIDs map[string]bool
	for _, it := range items {
		if it.kind == "chat_approval" || it.kind == "chat_question" {
			activeChatIDs = map[string]bool{}
			if deferredReader != nil {
				if cards, err := deferredReader.ActiveDeferredCards(ctx); err == nil {
					for _, card := range cards {
						if card.Approval != nil && card.Approval.Status == "pending" {
							activeChatIDs[string(card.Approval.ID)] = true
						}
						if card.Question != nil && card.Question.Status == "pending" {
							activeChatIDs[string(card.Question.ID)] = true
						}
					}
				}
			}
			break
		}
	}

	stillPending := make([]attentionPendingItem, 0, len(items))
	for _, it := range items {
		if ok, summary := s.verifyAttentionItemPending(ctx, it, activeChatIDs); ok {
			it.summary = summary
			stillPending = append(stillPending, it)
		}
	}
	if len(stillPending) == 0 {
		return
	}

	var title, summary string
	if len(stillPending) == 1 {
		title = "1 new item needs attention"
		summary = stillPending[0].summary
	} else {
		title = fmt.Sprintf("%d new items need attention", len(stillPending))
		summary = "Review pending approvals, drafts, or questions in Attention"
	}

	_, _ = s.dispatch(ctx, dispatchItem{
		DedupKey: "attention:batch",
		Category: model.NotificationCategoryAttention,
		Kind:     model.NotificationKindAttention,
		Title:    model.SanitizeNotificationText(title, model.NotificationMaxTitleRunes),
		Summary:  model.SanitizeNotificationText(summary, model.NotificationMaxSummaryRunes),
		Link:     "/attention",
	})
}

func (s *Service) verifyAttentionItemPending(ctx context.Context, it attentionPendingItem, activeChatIDs map[string]bool) (bool, string) {
	switch it.kind {
	case "outbox":
		if s.store == nil {
			return false, ""
		}
		ob, err := s.store.OutboxTask(ctx, it.id)
		return err == nil && ob != nil && ob.Status == model.OutboxStatusDraft, it.summary
	case "pending_action":
		if s.store == nil {
			return false, ""
		}
		pa, err := s.store.PendingAction(ctx, base.PendingActionID(it.id))
		if err != nil || pa.State != model.PendingActionStatePending {
			return false, ""
		}
		label := cmp.Or(strings.TrimSpace(pa.ToolTitle), strings.TrimSpace(pa.ToolID), "Sensitive action")
		return true, fmt.Sprintf("%q awaits approval", label)
	case "chat_approval", "chat_question":
		return activeChatIDs[it.id], it.summary
	default:
		return false, ""
	}
}

func (s *Service) channelDisplay(ctx context.Context, channelID string) (name string, chType string) {
	if s.store != nil {
		if ch, err := s.store.Channel(ctx, channelID); err == nil {
			return cmp.Or(strings.TrimSpace(ch.DisplayName), strings.TrimSpace(ch.Alias), strings.TrimSpace(ch.Name), channelID), ch.ChannelType
		}
	}
	return channelID, ""
}

func parseExistingOutboxCount(title string) int {
	var n int
	if _, err := fmt.Sscanf(title, "%d outbox deliveries failed", &n); err == nil && n > 0 {
		return n
	}
	return 1
}

func formatChannelOfflineTitle(chType, chName string) string {
	switch strings.ToLower(strings.TrimSpace(chType)) {
	case "telegram":
		return "Telegram channel is offline"
	case "slack":
		return "Slack channel is offline"
	case "feishu", "lark":
		return "Feishu channel is offline"
	case "dingtalk":
		return "DingTalk channel is offline"
	case "discord":
		return "Discord channel is offline"
	case "wechat", "wecom":
		return "WeChat channel is offline"
	default:
		if chName != "" {
			return fmt.Sprintf("%s channel is offline", chName)
		}
		return "Channel is offline"
	}
}
