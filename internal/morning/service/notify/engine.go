package notify

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

const (
	outboxGlobalDomain   = "outbox:global"
	outboxGlobalDedupKey = "ops:outbox_failed:global"
	backoffFirstDelay    = 6 * time.Hour
	backoffRepeatDelay   = 24 * time.Hour
)

func channelOfflineKey(id string) string      { return "ops:channel_offline:" + id }
func automationFailureKey(id string) string   { return "ops:automation_failures:" + id }
func webhookDropKey(id base.WebhookID) string { return "ops:webhook_drop:" + string(id) }
func outboxFailedKey(channelID string) string {
	if channelID != "" {
		return "ops:outbox_failed:" + channelID
	}
	return outboxGlobalDedupKey
}

func channelDomain(id string) string         { return "channel:" + id }
func automationDomain(id string) string      { return "automation:" + id }
func webhookDomain(id base.WebhookID) string { return "webhook:" + string(id) }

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
	chName, _ := s.channelDisplay(ctx, chID)
	title := fmt.Sprintf("%s is offline", chName)
	summary := fmt.Sprintf("%s has been offline", chName)
	link := fmt.Sprintf("/channels/%s/info", chID)

	state := model.NotificationState{
		DedupKey:         channelOfflineKey(chID),
		FaultDomain:      channelDomain(chID),
		Kind:             model.NotificationKindChannelOffline,
		SourceID:         chID,
		SourceName:       chName,
		Title:            model.SanitizeNotificationText(title, model.NotificationMaxTitleRunes),
		Summary:          model.SanitizeNotificationText(summary, model.NotificationMaxSummaryRunes),
		Link:             link,
		OccurrenceCount:  1,
		SuppressedCount:  0,
		FirstTriggeredAt: since,
		LastOccurredAt:   now,
		UpdatedAt:        now,
	}
	_, created, err := s.store.CreateNotificationStateIfAbsent(ctx, state)
	if err != nil {
		xlog.WithError(zerolog.Ctx(ctx).Warn().Str("channelID", chID), err).Msg("Failed to activate channel offline alert")
		return
	}
	if !created {
		return
	}
	s.publishHealth(ctx)
	s.enqueueAlertBurst(ctx, state.DedupKey)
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
	s.resolveOutboxFailedState(ctx, outboxFailedKey(chID), s.now())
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
		s.rulesMu.Lock()
		s.deleteClearWatermark(ctx, payload.AutomationID)
		s.rulesMu.Unlock()
		s.resolveOpsState(ctx, key, true)
	case "failed":
		s.rulesMu.Lock()
		threshold := s.effectiveAlertConfig(ctx).AutomationFailures.Threshold
		changed, createdKey, err := s.evaluateAutomationFailureAlertLocked(ctx, payload.AutomationID, "", threshold, false, ev.Time)
		s.rulesMu.Unlock()
		if err != nil {
			xlog.WithError(zerolog.Ctx(ctx).Warn().Str("automationID", payload.AutomationID), err).Msg("Failed to evaluate automation failure alert")
			return
		}
		if !changed {
			return
		}
		s.publishHealth(ctx)
		if createdKey != "" {
			s.enqueueAlertBurst(ctx, createdKey)
		}
	}
}

// evaluateAutomationFailureAlertLocked evaluates one automation's consecutive failure count against threshold.
// Caller must hold s.rulesMu. When pruneBelowThreshold is true (alert config save path), any existing alert
// below threshold is silently removed without sending a recovery notice or recording a clear watermark.
func (s *Service) evaluateAutomationFailureAlertLocked(
	ctx context.Context,
	automationID string,
	automationName string,
	threshold int,
	pruneBelowThreshold bool,
	observedAt time.Time,
) (changed bool, createdKey string, err error) {
	if automationID == "" || s.store == nil {
		return false, "", nil
	}
	if threshold < model.NotificationAutomationFailureThresholdMin {
		threshold = model.NotificationAutomationFailureThresholdDefault
	}
	key := automationFailureKey(automationID)
	watermark := s.automationClearWatermark(ctx, automationID)
	consec, err := s.store.CountConsecutiveFailedAutomationAssignments(ctx, base.TaskID(automationID), watermark)
	if err != nil {
		return false, "", err
	}
	if consec < threshold {
		if !pruneBelowThreshold {
			return false, "", nil
		}
		s.removeFromAlertBurst(key)
		_, deleted, delErr := s.store.DeleteNotificationState(ctx, key)
		return deleted, "", delErr
	}

	autoName := strings.TrimSpace(automationName)
	if autoName == "" {
		autoName = automationID
		if auto, autoErr := s.store.Automation(ctx, base.TaskID(automationID)); autoErr == nil && strings.TrimSpace(auto.Name) != "" {
			autoName = strings.TrimSpace(auto.Name)
		}
	}
	now := s.now()
	occurredAt := now
	if !observedAt.IsZero() {
		occurredAt = observedAt.UTC()
	} else if pruneBelowThreshold {
		if recent, recErr := s.store.RecentNonCanceledTerminalAutomationAssignments(ctx, base.TaskID(automationID), watermark, 1); recErr == nil && len(recent) > 0 && !recent[0].FinishedAt.IsZero() {
			occurredAt = recent[0].FinishedAt.UTC()
		}
	}
	title := model.SanitizeNotificationText(fmt.Sprintf("%s failed %d times in a row", autoName, consec), model.NotificationMaxTitleRunes)
	summary := model.SanitizeNotificationText(fmt.Sprintf("%s failed %d consecutive runs", autoName, consec), model.NotificationMaxSummaryRunes)
	state := model.NotificationState{
		DedupKey:         key,
		FaultDomain:      automationDomain(automationID),
		Kind:             model.NotificationKindAutomationFailures,
		SourceID:         automationID,
		SourceName:       autoName,
		Title:            title,
		Summary:          summary,
		Link:             fmt.Sprintf("/automations/%s", automationID),
		OccurrenceCount:  consec,
		SuppressedCount:  0,
		FirstTriggeredAt: now,
		LastOccurredAt:   occurredAt,
		UpdatedAt:        now,
	}
	existing, created, err := s.store.CreateNotificationStateIfAbsent(ctx, state)
	if err != nil {
		return false, "", err
	}
	if !created {
		if existing.OccurrenceCount == consec &&
			existing.SourceName == autoName &&
			existing.Title == title &&
			existing.Summary == summary &&
			!sqltype.NormalizeTime(occurredAt).After(existing.LastOccurredAt) {
			return false, "", nil
		}
		updated, updErr := s.store.UpdateNotificationStateObservation(ctx, key, autoName, title, summary, consec, occurredAt, now)
		return updated, "", updErr
	}
	return true, state.DedupKey, nil
}

// reconcileAutomationFailuresForConfigLocked re-evaluates all effectively enabled automations
// (rule enabled and owning bot enabled, matching reconcileOpsState) against threshold. Caller must hold s.rulesMu.
func (s *Service) reconcileAutomationFailuresForConfigLocked(ctx context.Context, threshold int) {
	if s.store == nil {
		return
	}
	autos, err := s.store.ListAllAutomations(ctx)
	if err != nil {
		xlog.WithError(zerolog.Ctx(ctx).Warn(), err).Msg("Failed to list automations during alert config update")
		return
	}
	botEnabled := map[base.BotID]bool{}
	for _, auto := range autos {
		if ctx.Err() != nil {
			return
		}
		if !auto.Enabled {
			continue
		}
		if auto.BotID != "" {
			bid := base.BotID(auto.BotID)
			enabled, cached := botEnabled[bid]
			if !cached {
				enabled = true
				if bot, botErr := s.store.Bot(ctx, bid); botErr == nil && !bot.Enabled {
					enabled = false
				}
				botEnabled[bid] = enabled
			}
			if !enabled {
				continue
			}
		}
		if _, _, evalErr := s.evaluateAutomationFailureAlertLocked(ctx, string(auto.ID), auto.Name, threshold, true, time.Time{}); evalErr != nil {
			xlog.WithError(zerolog.Ctx(ctx).Warn().Str("automationID", string(auto.ID)), evalErr).Msg("Failed to re-evaluate automation failure alert on config update")
		}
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
	ordinaryFailed, singleChannelID, singleChannelName := s.inspectOrdinaryFailedOutboxTargets(ctx, payload.OutboxID)
	if ordinaryFailed <= 0 {
		return
	}
	if singleChannelID != "" && s.effectiveAlertConfig(ctx).ChannelOffline.Enabled {
		if _, suppressed, err := s.store.IncrementNotificationStateSuppressed(ctx, channelOfflineKey(singleChannelID), 1, s.now()); err == nil && suppressed {
			s.publishHealth(ctx)
			return
		}
	}
	s.enqueueOutboxFailure(payload.OutboxID, singleChannelID, singleChannelName)
}

func (s *Service) inspectOrdinaryFailedOutboxTargets(ctx context.Context, outboxID string) (int, string, string) {
	if s.store == nil {
		return 0, "", ""
	}
	failedRows, err := s.store.OutboxTargetsByStatus(ctx, outboxID, model.OutboxTargetStatusFailed)
	if err != nil {
		return 0, "", ""
	}
	deniedRows, err := s.store.OutboxTargetsByStatus(ctx, outboxID, model.OutboxTargetStatusDeniedByPlugin)
	if err == nil {
		failedRows = append(failedRows, deniedRows...)
	}
	count := 0
	uniqueChannels := map[string]struct{}{}
	onlyChannelID := ""
	for _, tgt := range failedRows {
		if tgt.OutcomeUnknown {
			continue
		}
		if tgt.Status == model.OutboxTargetStatusFailed && len(tgt.MessageIDs) > 0 {
			continue
		}
		count++
		if tgt.ChannelID != "" {
			uniqueChannels[tgt.ChannelID] = struct{}{}
			onlyChannelID = tgt.ChannelID
		}
	}
	if count == 0 {
		return 0, "", ""
	}
	if len(uniqueChannels) == 1 && onlyChannelID != "" {
		chName, _ := s.channelDisplay(ctx, onlyChannelID)
		return count, onlyChannelID, chName
	}
	return count, "", ""
}

func (s *Service) enqueueOutboxFailure(outboxID, channelID, channelName string) {
	key := outboxFailedKey(channelID)
	arrivedAt := s.now()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	if clearedAt, ok := s.outboxClearedAt[key]; ok && !arrivedAt.After(clearedAt) {
		s.mu.Unlock()
		return
	}
	batch := s.outboxBatches[key]
	if batch == nil {
		batch = &outboxFailureBatch{
			channelID:   channelID,
			channelName: channelName,
			outboxIDs:   map[string]time.Time{},
		}
		s.outboxBatches[key] = batch
	}
	if prev, ok := batch.outboxIDs[outboxID]; !ok || arrivedAt.After(prev) {
		batch.outboxIDs[outboxID] = arrivedAt
	}
	if channelName != "" {
		batch.channelName = channelName
	}
	if !s.disableTimers && s.outboxTimer == nil && s.started {
		runCtx := s.ctx
		s.outboxTimer = time.AfterFunc(s.outboxWindow, func() {
			s.FlushOutboxWindow(runCtx)
		})
	}
	s.mu.Unlock()
}

// FlushOutboxWindow flushes the 30s aggregated outbox failure windows (exported for deterministic tests).
func (s *Service) FlushOutboxWindow(ctx context.Context) {
	s.outboxFlushMu.Lock()
	defer s.outboxFlushMu.Unlock()

	s.mu.Lock()
	if s.outboxTimer != nil {
		s.outboxTimer.Stop()
		s.outboxTimer = nil
	}
	batches := s.outboxBatches
	s.outboxBatches = map[string]*outboxFailureBatch{}
	clearedSnapshot := make(map[string]time.Time, len(s.outboxClearedAt))
	maps.Copy(clearedSnapshot, s.outboxClearedAt)
	s.mu.Unlock()

	if len(batches) == 0 {
		return
	}

	now := s.now()
	alertCfg := s.effectiveAlertConfig(ctx)
	for key, batch := range batches {
		clearedAt := clearedSnapshot[key]
		candidateIDs := make([]string, 0, len(batch.outboxIDs))
		for id, ts := range batch.outboxIDs {
			if !clearedAt.IsZero() && !ts.After(clearedAt) {
				continue
			}
			candidateIDs = append(candidateIDs, id)
		}
		if len(candidateIDs) == 0 {
			continue
		}
		resolvedIDs, err := s.store.ResolvedOutboxRetryIDs(ctx, candidateIDs)
		if err != nil {
			resolvedIDs = nil
		}
		validCount := 0
		var minArrived, maxArrived time.Time
		for _, id := range candidateIDs {
			if resolvedIDs[id] {
				continue
			}
			ts := batch.outboxIDs[id]
			validCount++
			if minArrived.IsZero() || ts.Before(minArrived) {
				minArrived = ts
			}
			if maxArrived.IsZero() || ts.After(maxArrived) {
				maxArrived = ts
			}
		}
		if validCount == 0 {
			continue
		}
		if batch.channelID != "" && alertCfg.ChannelOffline.Enabled {
			if _, suppressed, err := s.store.IncrementNotificationStateSuppressed(ctx, channelOfflineKey(batch.channelID), validCount, maxArrived); err == nil && suppressed {
				s.publishHealth(ctx)
				continue
			}
		}

		domain := outboxGlobalDomain
		link := "/outbox?status=failed"
		if batch.channelID != "" {
			domain = channelDomain(batch.channelID)
			link = fmt.Sprintf("/outbox?status=failed&channelID=%s", batch.channelID)
		}

		summary := fmt.Sprintf("%d recent deliveries failed", validCount)
		if batch.channelName != "" {
			summary = fmt.Sprintf("%d recent deliveries to %s failed", validCount, batch.channelName)
		}
		sanitizedSummary := model.SanitizeNotificationText(summary, model.NotificationMaxSummaryRunes)

		initial := model.NotificationState{
			DedupKey:         key,
			FaultDomain:      domain,
			Kind:             model.NotificationKindOutboxFailed,
			SourceID:         batch.channelID,
			SourceName:       batch.channelName,
			Title:            model.SanitizeNotificationText(formatOutboxFailedTitle(validCount), model.NotificationMaxTitleRunes),
			Summary:          sanitizedSummary,
			Link:             link,
			OccurrenceCount:  validCount,
			SuppressedCount:  0,
			FirstTriggeredAt: minArrived,
			LastOccurredAt:   maxArrived,
			UpdatedAt:        now,
		}
		_, created, err := s.store.CreateNotificationStateIfAbsent(ctx, initial)
		if err != nil {
			continue
		}
		if created {
			s.publishHealth(ctx)
			s.enqueueAlertBurst(ctx, initial.DedupKey)
			continue
		}

		_, found, err := s.store.IncrementNotificationStateOccurrence(
			ctx,
			key,
			validCount,
			batch.channelName,
			func(total int) string {
				return model.SanitizeNotificationText(formatOutboxFailedTitle(total), model.NotificationMaxTitleRunes)
			},
			sanitizedSummary,
			maxArrived,
			now,
		)
		if err != nil || !found {
			continue
		}
		s.rulesMu.Lock()
		latestCfg := s.effectiveAlertConfig(ctx)
		st, getErr := s.store.NotificationState(ctx, key)
		if getErr == nil {
			canRepeat := latestCfg.RepeatReminders && st.LastNotifiedAt != nil && now.Sub(*st.LastNotifiedAt) >= backoffRepeatDelay
			shouldNotify := latestCfg.KindEnabled(model.NotificationKindOutboxFailed) &&
				st.AcknowledgedAt == nil &&
				(st.LastNotifiedAt == nil || canRepeat)
			if shouldNotify {
				s.removeFromAlertBurst(key)
				eventType := model.NotificationAlertEventReminder
				if st.LastNotifiedAt == nil {
					eventType = model.NotificationAlertEventTriggered
				}
				s.emitSingleAlert(ctx, st, eventType, now)
			}
		}
		s.rulesMu.Unlock()
		s.publishHealth(ctx)
	}
}

func formatOutboxFailedTitle(n int) string {
	if n == 1 {
		return "1 message failed to send"
	}
	return fmt.Sprintf("%d messages failed to send", n)
}

// OnWebhookDropRecorded activates or updates the webhook drop alert when a drop window is persisted.
func (s *Service) OnWebhookDropRecorded(ctx context.Context, webhookID base.WebhookID) {
	if webhookID == "" || s.store == nil {
		return
	}
	whName := string(webhookID)
	if wh, err := s.store.Webhook(ctx, webhookID); err == nil && strings.TrimSpace(wh.Name) != "" {
		whName = strings.TrimSpace(wh.Name)
	}
	droppedTotal := 0
	if drops, err := s.store.WebhookDrops(ctx, webhookID, true); err == nil {
		for _, d := range drops {
			droppedTotal += int(d.Dropped)
		}
	}
	if droppedTotal <= 0 {
		droppedTotal = 1
	}
	now := s.now()
	title := formatWebhookDropTitle(whName, droppedTotal)
	state := model.NotificationState{
		DedupKey:         webhookDropKey(webhookID),
		FaultDomain:      webhookDomain(webhookID),
		Kind:             model.NotificationKindWebhookDrop,
		SourceID:         string(webhookID),
		SourceName:       whName,
		Title:            model.SanitizeNotificationText(title, model.NotificationMaxTitleRunes),
		Summary:          model.SanitizeNotificationText("Event queue was full and some events could not be delivered", model.NotificationMaxSummaryRunes),
		Link:             fmt.Sprintf("/webhooks/%s", webhookID),
		OccurrenceCount:  droppedTotal,
		SuppressedCount:  0,
		FirstTriggeredAt: now,
		LastOccurredAt:   now,
		UpdatedAt:        now,
	}
	_, created, err := s.store.CreateNotificationStateIfAbsent(ctx, state)
	if err != nil {
		return
	}
	if !created {
		if _, err := s.store.UpdateNotificationStateObservation(ctx, state.DedupKey, whName, state.Title, state.Summary, droppedTotal, now, now); err != nil {
			return
		}
		s.publishHealth(ctx)
		return
	}
	s.publishHealth(ctx)
	s.enqueueAlertBurst(ctx, state.DedupKey)
}

func formatWebhookDropTitle(name string, n int) string {
	if n == 1 {
		return fmt.Sprintf("%s dropped 1 event", name)
	}
	return fmt.Sprintf("%s dropped %d events", name, n)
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

func (s *Service) enqueueAlertBurst(ctx context.Context, dedupKey string) {
	s.enqueueAlertBurstBatch(ctx, []string{dedupKey})
}

func (s *Service) enqueueAlertBurstBatch(ctx context.Context, dedupKeys []string) {
	if len(dedupKeys) == 0 {
		return
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	for _, dedupKey := range dedupKeys {
		if dedupKey != "" && !s.alertBurstSet[dedupKey] {
			s.alertBurstSet[dedupKey] = true
			s.alertBurstKeys = append(s.alertBurstKeys, dedupKey)
		}
	}
	if s.burstWindow <= 0 {
		s.mu.Unlock()
		s.FlushAlertBurst(ctx)
		return
	}
	if !s.disableTimers && s.burstTimer == nil && s.started {
		runCtx := s.ctx
		s.burstTimer = time.AfterFunc(s.burstWindow, func() {
			s.FlushAlertBurst(runCtx)
		})
	}
	s.mu.Unlock()
}

// FlushAlertBurst flushes the 15s burst alert window into either a single alert or one digest alert.
func (s *Service) FlushAlertBurst(ctx context.Context) {
	s.mu.Lock()
	if s.burstTimer != nil {
		s.burstTimer.Stop()
		s.burstTimer = nil
	}
	keys := s.alertBurstKeys
	s.alertBurstKeys = nil
	s.alertBurstSet = map[string]bool{}
	s.mu.Unlock()

	if len(keys) == 0 || s.store == nil {
		return
	}

	s.rulesMu.Lock()
	alertCfg := s.effectiveAlertConfig(ctx)
	active := make([]model.NotificationState, 0, len(keys))
	for _, k := range keys {
		st, err := s.store.NotificationState(ctx, k)
		if err != nil || st.AcknowledgedAt != nil || st.LastNotifiedAt != nil || !alertCfg.KindEnabled(st.Kind) {
			continue
		}
		active = append(active, st)
	}
	if len(active) == 0 {
		s.rulesMu.Unlock()
		return
	}

	now := s.now()
	if len(active) == 1 {
		s.emitSingleAlert(ctx, active[0], model.NotificationAlertEventTriggered, now)
	} else {
		s.emitDigestAlerts(ctx, active, fmt.Sprintf("%d new system alerts", len(active)), now)
	}
	s.rulesMu.Unlock()
	s.publishHealth(ctx)
}

func (s *Service) emitSingleAlert(ctx context.Context, st model.NotificationState, alertEventType string, now time.Time) {
	_, err := s.dispatch(ctx, dispatchItem{
		DedupKey:        st.DedupKey,
		Category:        model.NotificationCategoryOps,
		Kind:            st.Kind,
		AlertEventType:  alertEventType,
		FaultDomain:     st.FaultDomain,
		SourceID:        st.SourceID,
		SourceName:      st.SourceName,
		OccurrenceCount: st.OccurrenceCount,
		SuppressedCount: st.SuppressedCount,
		ItemCount:       st.OccurrenceCount,
		Title:           st.Title,
		Summary:         st.Summary,
		Link:            st.Link,
	})
	if err != nil {
		xlog.WithError(zerolog.Ctx(ctx).Warn().Str("dedupKey", st.DedupKey), err).Msg("Alert dispatch failed")
		return
	}
	_ = s.store.UpdateNotificationStateLastNotified(ctx, st.DedupKey, now, now)
}

func (s *Service) emitDigestAlerts(ctx context.Context, states []model.NotificationState, title string, now time.Time) {
	_, err := s.dispatch(ctx, dispatchItem{
		DedupKey:       "ops:digest",
		Category:       model.NotificationCategoryOps,
		Kind:           "digest",
		AlertEventType: model.NotificationAlertEventDigest,
		ItemCount:      len(states),
		Title:          title,
		Summary:        "Review active faults in Alerts",
		Link:           "/admin/alerts",
	})
	if err != nil {
		xlog.WithError(zerolog.Ctx(ctx).Warn(), err).Msg("Alert digest dispatch failed")
		return
	}
	for _, st := range states {
		_ = s.store.UpdateNotificationStateLastNotified(ctx, st.DedupKey, now, now)
	}
}

// Sweep reconciles pending IM receipts and expired IM tasks (>30m), reconciles active operational states
// against live source existence/health, and drives coalesced 6h/24h backoff reminders.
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
	candidates := make([]string, 0, len(states))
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
		if st.AcknowledgedAt != nil {
			continue
		}
		candidates = append(candidates, st.DedupKey)
	}
	if len(candidates) == 0 {
		return nil
	}

	s.rulesMu.Lock()
	alertCfg := s.effectiveAlertConfig(ctx)
	due := make([]model.NotificationState, 0, len(candidates))
	for _, key := range candidates {
		st, getErr := s.store.NotificationState(ctx, key)
		if getErr != nil || st.AcknowledgedAt != nil {
			continue
		}
		if !alertCfg.KindEnabled(st.Kind) {
			continue
		}
		if !alertCfg.RepeatReminders && st.LastNotifiedAt != nil {
			continue
		}
		lastRef := st.FirstTriggeredAt
		if st.LastNotifiedAt != nil && st.LastNotifiedAt.After(lastRef) {
			lastRef = *st.LastNotifiedAt
		}
		if shouldSendBackoff(st.FirstTriggeredAt, lastRef, now) {
			due = append(due, st)
		}
	}
	emitted := false
	if len(due) == 1 {
		s.removeFromAlertBurst(due[0].DedupKey)
		eventType := model.NotificationAlertEventReminder
		if due[0].LastNotifiedAt == nil {
			eventType = model.NotificationAlertEventTriggered
		}
		s.emitSingleAlert(ctx, due[0], eventType, now)
		emitted = true
	} else if len(due) > 1 {
		for _, st := range due {
			s.removeFromAlertBurst(st.DedupKey)
		}
		s.emitDigestAlerts(ctx, due, fmt.Sprintf("%d system alerts still active", len(due)), now)
		emitted = true
	}
	s.rulesMu.Unlock()
	if emitted {
		s.publishHealth(ctx)
	}
	return nil
}

// reconcileOpsState returns true if st was deleted (source gone/disabled or fault condition recovered).
func (s *Service) reconcileOpsState(ctx context.Context, st model.NotificationState, now time.Time) bool {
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
				s.deleteClearWatermark(ctx, st.SourceID)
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
		recent, err := s.store.RecentNonCanceledTerminalAutomationAssignments(ctx, base.TaskID(st.SourceID), nil, 1)
		if err == nil && len(recent) > 0 && recent[0].Status == "succeeded" {
			s.deleteClearWatermark(ctx, st.SourceID)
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

	case model.NotificationKindOutboxFailed:
		if st.SourceID != "" {
			if _, err := s.store.Channel(ctx, st.SourceID); err != nil && errors.Is(err, errors.ErrNotFound) {
				s.resolveOutboxFailedState(ctx, st.DedupKey, now)
				return true
			}
		}
		return s.reconcileOutboxFailedIfClear(ctx, st.DedupKey, st.SourceID, now)
	}
	return false
}

func (s *Service) resolveOutboxFailedState(ctx context.Context, dedupKey string, resolvedAt time.Time) {
	s.outboxFlushMu.Lock()
	defer s.outboxFlushMu.Unlock()
	s.pruneOutboxBatchOnClear(dedupKey, resolvedAt)
	s.resolveOpsState(ctx, dedupKey, false)
}

func (s *Service) reconcileOutboxFailedIfClear(ctx context.Context, dedupKey, channelID string, resolvedAt time.Time) bool {
	s.outboxFlushMu.Lock()
	defer s.outboxFlushMu.Unlock()
	hasFailed, err := s.store.HasOrdinaryFailedOutboxTargets(ctx, channelID)
	if err != nil || hasFailed {
		return false
	}
	s.pruneOutboxBatchOnClear(dedupKey, resolvedAt)
	s.resolveOpsState(ctx, dedupKey, false)
	return true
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
	s.removeFromAlertBurst(dedupKey)
	prev, deleted, err := s.store.DeleteNotificationState(ctx, dedupKey)
	if err != nil || !deleted {
		return
	}
	s.publishHealth(ctx)
	if !sendRecovery || (prev.LastNotifiedAt == nil && prev.SuppressedCount <= 0) {
		return
	}
	s.rulesMu.Lock()
	if !s.effectiveAlertConfig(ctx).KindEnabled(prev.Kind) {
		s.rulesMu.Unlock()
		return
	}
	summary := "Fault recovered"
	link := prev.Link
	if prev.Kind == model.NotificationKindChannelOffline && prev.SuppressedCount > 0 {
		if prev.SuppressedCount == 1 {
			summary = "1 outbox delivery failed while offline"
		} else {
			summary = fmt.Sprintf("%d outbox deliveries failed while offline", prev.SuppressedCount)
		}
		link = fmt.Sprintf("/outbox?status=failed&channelID=%s", prev.SourceID)
	}
	_, _ = s.dispatch(ctx, dispatchItem{
		DedupKey:        prev.DedupKey,
		Category:        model.NotificationCategoryOps,
		Kind:            prev.Kind,
		AlertEventType:  model.NotificationAlertEventResolved,
		FaultDomain:     prev.FaultDomain,
		SourceID:        prev.SourceID,
		SourceName:      prev.SourceName,
		OccurrenceCount: prev.OccurrenceCount,
		SuppressedCount: prev.SuppressedCount,
		ItemCount:       prev.SuppressedCount,
		Title:           model.SanitizeNotificationText(recoveryTitle(prev), model.NotificationMaxTitleRunes),
		Summary:         model.SanitizeNotificationText(summary, model.NotificationMaxSummaryRunes),
		Link:            link,
		Recovery:        true,
	})
	s.rulesMu.Unlock()
}

func recoveryTitle(prev model.NotificationState) string {
	name := cmp.Or(strings.TrimSpace(prev.SourceName), prev.SourceID)
	switch prev.Kind {
	case model.NotificationKindChannelOffline:
		return fmt.Sprintf("%s is back online", name)
	case model.NotificationKindAutomationFailures:
		return fmt.Sprintf("%s succeeded", name)
	case model.NotificationKindWebhookDrop:
		return fmt.Sprintf("%s drops cleared", name)
	default:
		return prev.Title + " (recovered)"
	}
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
		DedupKey:  "attention:batch",
		Category:  model.NotificationCategoryAttention,
		Kind:      model.NotificationKindAttention,
		ItemCount: len(stillPending),
		Title:     model.SanitizeNotificationText(title, model.NotificationMaxTitleRunes),
		Summary:   model.SanitizeNotificationText(summary, model.NotificationMaxSummaryRunes),
		Link:      "/attention",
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
