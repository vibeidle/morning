package db

import (
	"context"
	"encoding/json/v2"
	stderrors "errors"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// NotificationState reads one active operational alert by dedupKey.
func (s *Store) NotificationState(ctx context.Context, dedupKey string) (model.NotificationState, error) {
	var row model.NotificationState
	err := s.handle.Read().WithContext(ctx).Where("dedup_key = ?", dedupKey).First(&row).Error
	if stderrors.Is(err, gorm.ErrRecordNotFound) {
		return model.NotificationState{}, errors.ErrNotFound
	}
	return row, err
}

// ListNotificationStates lists all active operational alerts: unacknowledged first,
// acknowledged second, ordered by last_occurred_at DESC within each group.
func (s *Store) ListNotificationStates(ctx context.Context) ([]model.NotificationState, error) {
	rows := []model.NotificationState{}
	err := s.handle.Read().WithContext(ctx).
		Order("CASE WHEN acknowledged_at IS NULL THEN 0 ELSE 1 END ASC, last_occurred_at DESC, dedup_key ASC").
		Find(&rows).Error
	return rows, err
}

// CreateNotificationStateIfAbsent inserts state if dedup_key does not already exist.
// It returns the current stored row and created=true only when this call inserted the row.
func (s *Store) CreateNotificationStateIfAbsent(ctx context.Context, state model.NotificationState) (model.NotificationState, bool, error) {
	state = normalizeNotificationState(state)
	var current model.NotificationState
	var created bool
	err := s.writeTx(ctx, func(tx *gorm.DB) error {
		res := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "dedup_key"}}, DoNothing: true}).Create(&state)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected > 0 {
			created = true
			current = state
			return nil
		}
		return tx.Where("dedup_key = ?", state.DedupKey).First(&current).Error
	})
	return current, created, err
}

// UpsertNotificationState inserts or updates an active operational alert state.
func (s *Store) UpsertNotificationState(ctx context.Context, state model.NotificationState) error {
	state = normalizeNotificationState(state)
	return s.handle.Write().WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "dedup_key"}},
		UpdateAll: true,
	}).Create(&state).Error
}

func normalizeNotificationState(state model.NotificationState) model.NotificationState {
	state.FirstTriggeredAt = sqltype.NormalizeTime(state.FirstTriggeredAt)
	if state.LastOccurredAt.IsZero() {
		state.LastOccurredAt = state.FirstTriggeredAt
	} else {
		state.LastOccurredAt = sqltype.NormalizeTime(state.LastOccurredAt)
	}
	if state.OccurrenceCount <= 0 {
		state.OccurrenceCount = 1
	}
	state.UpdatedAt = sqltype.NormalizeTime(state.UpdatedAt)
	if state.LastNotifiedAt != nil {
		t := sqltype.NormalizeTime(*state.LastNotifiedAt)
		state.LastNotifiedAt = &t
	}
	if state.AcknowledgedAt != nil {
		t := sqltype.NormalizeTime(*state.AcknowledgedAt)
		state.AcknowledgedAt = &t
	}
	return state
}

// UpdateNotificationStateLastNotified updates last_notified_at and updated_at for an existing alert.
func (s *Store) UpdateNotificationStateLastNotified(ctx context.Context, dedupKey string, notifiedAt, updatedAt time.Time) error {
	nt := sqltype.NormalizeTime(notifiedAt)
	ut := sqltype.NormalizeTime(updatedAt)
	return s.handle.Write().WithContext(ctx).
		Model(&model.NotificationState{}).
		Where("dedup_key = ?", dedupKey).
		Updates(map[string]any{
			"last_notified_at": nt,
			"updated_at":       ut,
		}).Error
}

// IncrementNotificationStateSuppressed atomically adds delta to suppressed_count on an active alert
// without modifying acknowledged_at or last_notified_at.
func (s *Store) IncrementNotificationStateSuppressed(ctx context.Context, dedupKey string, delta int, occurredAt time.Time) (model.NotificationState, bool, error) {
	if delta <= 0 {
		delta = 1
	}
	ts := sqltype.NormalizeTime(occurredAt)
	var updated model.NotificationState
	var found bool
	err := s.writeTx(ctx, func(tx *gorm.DB) error {
		res := tx.Model(&model.NotificationState{}).
			Where("dedup_key = ?", dedupKey).
			Updates(map[string]any{
				"suppressed_count": gorm.Expr("suppressed_count + ?", delta),
				"last_occurred_at": gorm.Expr("CASE WHEN last_occurred_at < ? THEN ? ELSE last_occurred_at END", ts, ts),
				"updated_at":       ts,
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return nil
		}
		found = true
		return tx.Where("dedup_key = ?", dedupKey).First(&updated).Error
	})
	return updated, found, err
}

// IncrementNotificationStateOccurrence atomically increments occurrence_count and updates summary/title/last_occurred_at
// on an active alert, clearing acknowledged_at when a newer occurrence arrives while preserving first_triggered_at and last_notified_at.
func (s *Store) IncrementNotificationStateOccurrence(
	ctx context.Context,
	dedupKey string,
	delta int,
	sourceName string,
	titleFn func(totalCount int) string,
	summary string,
	occurredAt time.Time,
	updatedAt time.Time,
) (model.NotificationState, bool, error) {
	if delta <= 0 {
		delta = 1
	}
	occ := sqltype.NormalizeTime(occurredAt)
	ut := sqltype.NormalizeTime(updatedAt)
	var updated model.NotificationState
	var found bool
	err := s.writeTx(ctx, func(tx *gorm.DB) error {
		fields := map[string]any{
			"occurrence_count": gorm.Expr("occurrence_count + ?", delta),
			"summary":          summary,
			"acknowledged_at":  gorm.Expr("CASE WHEN last_occurred_at < ? THEN NULL ELSE acknowledged_at END", occ),
			"last_occurred_at": gorm.Expr("CASE WHEN last_occurred_at < ? THEN ? ELSE last_occurred_at END", occ, occ),
			"updated_at":       ut,
		}
		if sourceName != "" {
			fields["source_name"] = sourceName
		}
		res := tx.Model(&model.NotificationState{}).
			Where("dedup_key = ?", dedupKey).
			Updates(fields)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return nil
		}
		if err := tx.Where("dedup_key = ?", dedupKey).First(&updated).Error; err != nil {
			return err
		}
		if titleFn != nil {
			newTitle := titleFn(updated.OccurrenceCount)
			if newTitle != "" && newTitle != updated.Title {
				if err := tx.Model(&model.NotificationState{}).
					Where("dedup_key = ?", dedupKey).
					Update("title", newTitle).Error; err != nil {
					return err
				}
				updated.Title = newTitle
			}
		}
		found = true
		return nil
	})
	return updated, found, err
}

// UpdateNotificationStateObservation updates observed count, title, summary, and last_occurred_at
// on an active alert, clearing acknowledged_at when a newer occurrence arrives while preserving first_triggered_at and last_notified_at.
func (s *Store) UpdateNotificationStateObservation(
	ctx context.Context,
	dedupKey string,
	sourceName string,
	title string,
	summary string,
	occurrenceCount int,
	occurredAt time.Time,
	updatedAt time.Time,
) (bool, error) {
	if occurrenceCount <= 0 {
		occurrenceCount = 1
	}
	occ := sqltype.NormalizeTime(occurredAt)
	ut := sqltype.NormalizeTime(updatedAt)
	fields := map[string]any{
		"title":            title,
		"summary":          summary,
		"occurrence_count": occurrenceCount,
		"acknowledged_at":  gorm.Expr("CASE WHEN last_occurred_at < ? THEN NULL ELSE acknowledged_at END", occ),
		"last_occurred_at": gorm.Expr("CASE WHEN last_occurred_at < ? THEN ? ELSE last_occurred_at END", occ, occ),
		"updated_at":       ut,
	}
	if sourceName != "" {
		fields["source_name"] = sourceName
	}
	res := s.handle.Write().WithContext(ctx).
		Model(&model.NotificationState{}).
		Where("dedup_key = ?", dedupKey).
		Updates(fields)
	return res.RowsAffected > 0, res.Error
}

// UpdateNotificationClearWatermark atomically sets or deletes one automation's clear watermark inside
// the notifications.clear_watermarks setting using a serialized transaction and PostgreSQL advisory lock.
func (s *Store) UpdateNotificationClearWatermark(ctx context.Context, automationID string, clearedAt *time.Time) error {
	if automationID == "" {
		return nil
	}
	return s.writeTx(ctx, func(tx *gorm.DB) error {
		if tx.Dialector != nil && tx.Dialector.Name() == "postgres" {
			if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtextextended(?, 0))", "morning:notification_clear_watermarks").Error; err != nil {
				return err
			}
		}
		var setting model.Setting
		err := tx.First(&setting, "key = ?", model.SettingNotificationsClearWatermarks).Error
		notFound := stderrors.Is(err, gorm.ErrRecordNotFound)
		if err != nil && !notFound {
			return err
		}
		marks := map[string]string{}
		if !notFound && strings.TrimSpace(setting.Value) != "" {
			_ = json.Unmarshal([]byte(setting.Value), &marks)
		}
		if clearedAt == nil {
			if _, ok := marks[automationID]; !ok {
				return nil
			}
			delete(marks, automationID)
		} else {
			marks[automationID] = clearedAt.UTC().Format(time.RFC3339Nano)
		}
		raw, err := json.Marshal(marks)
		if err != nil {
			return err
		}
		now := sqltype.NormalizeTime(time.Now())
		if notFound {
			return tx.Create(&model.Setting{
				Key:         model.SettingNotificationsClearWatermarks,
				Value:       string(raw),
				Description: "Cleared automation failure alert watermarks",
				UpdatedAt:   now,
			}).Error
		}
		setting.Value = string(raw)
		setting.UpdatedAt = now
		return tx.Save(&setting).Error
	})
}

// UpdateNotificationStateAck sets or clears acknowledged_at on an active operational alert.
// When acknowledgedAt is non-nil, alert kinds listed in excludeKinds are never modified, and when
// seenOccurredAt is non-nil, non-channel_offline alerts with last_occurred_at > seenOccurredAt are
// skipped so late acknowledgements cannot hide newer failures. It returns modified=true only when updated.
func (s *Store) UpdateNotificationStateAck(
	ctx context.Context,
	dedupKey string,
	acknowledgedAt *time.Time,
	updatedAt time.Time,
	seenOccurredAt *time.Time,
	excludeKinds ...string,
) (model.NotificationState, bool, error) {
	ut := sqltype.NormalizeTime(updatedAt)
	var ackVal any
	if acknowledgedAt != nil {
		t := sqltype.NormalizeTime(*acknowledgedAt)
		ackVal = t
	}
	var updated model.NotificationState
	var modified bool
	err := s.writeTx(ctx, func(tx *gorm.DB) error {
		if err := tx.Where("dedup_key = ?", dedupKey).First(&updated).Error; err != nil {
			if stderrors.Is(err, gorm.ErrRecordNotFound) {
				return errors.ErrNotFound
			}
			return err
		}
		q := tx.Model(&model.NotificationState{}).Where("dedup_key = ?", dedupKey)
		if acknowledgedAt != nil {
			if len(excludeKinds) > 0 {
				q = q.Where("kind NOT IN ?", excludeKinds)
			}
			if seenOccurredAt != nil && !seenOccurredAt.IsZero() {
				seen := sqltype.NormalizeTime(*seenOccurredAt)
				q = q.Where("(kind = ? OR last_occurred_at <= ?)", model.NotificationKindChannelOffline, seen)
			}
		}
		res := q.Updates(map[string]any{
			"acknowledged_at": ackVal,
			"updated_at":      ut,
		})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return nil
		}
		modified = true
		var reloaded model.NotificationState
		if err := tx.Where("dedup_key = ?", dedupKey).First(&reloaded).Error; err != nil {
			return err
		}
		updated = reloaded
		return nil
	})
	return updated, modified, err
}

// AckAllNotificationStates marks all currently unacknowledged alerts as acknowledged,
// excluding any alert kinds listed in excludeKinds.
func (s *Store) AckAllNotificationStates(ctx context.Context, acknowledgedAt time.Time, excludeKinds ...string) (int64, error) {
	ts := sqltype.NormalizeTime(acknowledgedAt)
	q := s.handle.Write().WithContext(ctx).
		Model(&model.NotificationState{}).
		Where("acknowledged_at IS NULL")
	if len(excludeKinds) > 0 {
		q = q.Where("kind NOT IN ?", excludeKinds)
	}
	res := q.Updates(map[string]any{
		"acknowledged_at": ts,
		"updated_at":      ts,
	})
	return res.RowsAffected, res.Error
}

// DeleteNotificationState removes an active operational alert and returns its prior row when deleted.
func (s *Store) DeleteNotificationState(ctx context.Context, dedupKey string) (model.NotificationState, bool, error) {
	var prev model.NotificationState
	var deleted bool
	err := s.writeTx(ctx, func(tx *gorm.DB) error {
		err := tx.Where("dedup_key = ?", dedupKey).First(&prev).Error
		if stderrors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		res := tx.Where("dedup_key = ?", dedupKey).Delete(&model.NotificationState{})
		if res.Error != nil {
			return res.Error
		}
		deleted = res.RowsAffected > 0
		return nil
	})
	return prev, deleted, err
}

// CreateNotificationDelivery persists a delivery receipt and prunes older rows beyond NotificationMaxDeliveries.
func (s *Store) CreateNotificationDelivery(ctx context.Context, row model.NotificationDelivery) (model.NotificationDelivery, error) {
	if row.ID == "" {
		row.ID = base.NewNotificationDeliveryID()
	}
	row.CreatedAt = sqltype.NormalizeTime(row.CreatedAt)
	err := s.writeTx(ctx, func(tx *gorm.DB) error {
		if tx.Dialector != nil && tx.Dialector.Name() == "postgres" {
			if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtextextended(?, 0))", "morning:notification_deliveries_prune").Error; err != nil {
				return err
			}
		}
		if err := tx.Create(&row).Error; err != nil {
			return err
		}
		var cutoff []base.NotificationDeliveryID
		if err := tx.Model(&model.NotificationDelivery{}).
			Order("id DESC").
			Offset(model.NotificationMaxDeliveries-1).
			Limit(1).
			Pluck("id", &cutoff).Error; err != nil {
			return err
		}
		if len(cutoff) == 1 {
			if err := tx.Where("id < ?", cutoff[0]).Delete(&model.NotificationDelivery{}).Error; err != nil {
				return err
			}
		}
		return nil
	})
	return row, err
}

// UpdateNotificationDeliveryByOutboxID updates status and error for pending receipts bound to outboxID.
func (s *Store) UpdateNotificationDeliveryByOutboxID(ctx context.Context, outboxID, status, errMsg string) (int64, error) {
	if outboxID == "" {
		return 0, nil
	}
	res := s.handle.Write().WithContext(ctx).
		Model(&model.NotificationDelivery{}).
		Where("outbox_id = ? AND status = ?", outboxID, model.NotificationStatusPending).
		Updates(map[string]any{
			"status": status,
			"error":  errMsg,
		})
	return res.RowsAffected, res.Error
}

// UpdateNotificationDeliveryExpired marks a pending or freshly canceled notification IM receipt as im_expired.
func (s *Store) UpdateNotificationDeliveryExpired(ctx context.Context, outboxID string) (int64, error) {
	if outboxID == "" {
		return 0, nil
	}
	res := s.handle.Write().WithContext(ctx).
		Model(&model.NotificationDelivery{}).
		Where("outbox_id = ? AND (status = ? OR (status = ? AND error = ?))", outboxID, model.NotificationStatusPending, model.NotificationStatusSkipped, "outbox_canceled").
		Updates(map[string]any{
			"status": model.NotificationStatusSkipped,
			"error":  model.NotificationErrorIMExpired,
		})
	return res.RowsAffected, res.Error
}

// ListExpiredNotificationOutboxTasks returns non-terminal system:notify Outbox tasks created at or before olderThan,
// independent of the 200-row delivery receipt retention cap.
func (s *Store) ListExpiredNotificationOutboxTasks(ctx context.Context, olderThan time.Time) ([]model.Outbox, error) {
	cutoff := sqltype.NormalizeTime(olderThan)
	rows := []model.Outbox{}
	err := s.handle.Read().WithContext(ctx).
		Where("author_kind = ? AND author_id = ? AND status IN ? AND created_at <= ?",
			model.OutboxAuthorPrincipal,
			model.NotificationOutboxAuthorID,
			[]string{model.OutboxStatusDraft, model.OutboxStatusScheduled, model.OutboxStatusPending, model.OutboxStatusRunning},
			cutoff,
		).
		Order("created_at ASC, id ASC").
		Find(&rows).Error
	return rows, err
}

// ListPendingNotificationDeliveries returns all IM receipts still awaiting terminal reconciliation.
func (s *Store) ListPendingNotificationDeliveries(ctx context.Context) ([]model.NotificationDelivery, error) {
	rows := []model.NotificationDelivery{}
	err := s.handle.Read().WithContext(ctx).
		Where("status = ? AND outbox_id <> ''", model.NotificationStatusPending).
		Order("id ASC").
		Find(&rows).Error
	return rows, err
}

// ListNotificationDeliveries returns recent notification delivery receipts ordered newest-first (by UUIDv7 id DESC).
func (s *Store) ListNotificationDeliveries(ctx context.Context, beforeID base.NotificationDeliveryID, limit int) ([]model.NotificationDelivery, bool, error) {
	if limit <= 0 {
		limit = model.NotificationDefaultPageLimit
	}
	if limit > model.NotificationMaxDeliveries {
		limit = model.NotificationMaxDeliveries
	}
	q := s.handle.Read().WithContext(ctx).Model(&model.NotificationDelivery{})
	if beforeID != "" {
		q = q.Where("id < ?", beforeID)
	}
	rows := []model.NotificationDelivery{}
	if err := q.Order("id DESC").Limit(limit + 1).Find(&rows).Error; err != nil {
		return nil, false, err
	}
	hasMore := false
	if len(rows) > limit {
		hasMore = true
		rows = rows[:limit]
	}
	return rows, hasMore, nil
}

// RecentNonCanceledTerminalAutomationAssignments returns the newest terminal non-canceled, non-trial
// run_assignments for automationID ordered newest-first by sequence. When since is non-nil, only
// assignments with finished_at > since are returned.
func (s *Store) RecentNonCanceledTerminalAutomationAssignments(ctx context.Context, automationID base.TaskID, since *time.Time, limit int) ([]model.RunAssignment, error) {
	if automationID == "" || limit <= 0 {
		return nil, nil
	}
	q := s.handle.Read().WithContext(ctx).
		Omit("config", "search_text").
		Where("automation_id = ? AND run_kind <> ? AND status NOT IN ?", automationID, model.RunKindTrial, []string{"queued", "claimed", "running", "canceled"})
	if since != nil && !since.IsZero() {
		q = q.Where("finished_at > ?", sqltype.NormalizeTime(*since))
	}
	rows := []model.RunAssignment{}
	err := q.Order("sequence DESC").Limit(limit).Find(&rows).Error
	return rows, err
}

// CountConsecutiveFailedAutomationAssignments returns the exact uncapped count of trailing failed
// non-canceled, non-trial terminal run_assignments for automationID after the most recent non-failed
// terminal assignment (and strictly after since when non-nil).
func (s *Store) CountConsecutiveFailedAutomationAssignments(ctx context.Context, automationID base.TaskID, since *time.Time) (int, error) {
	if automationID == "" {
		return 0, nil
	}
	baseFilter := func() *gorm.DB {
		q := s.handle.Read().WithContext(ctx).
			Model(&model.RunAssignment{}).
			Where("automation_id = ? AND run_kind <> ? AND status NOT IN ?", automationID, model.RunKindTrial, []string{"queued", "claimed", "running", "canceled"})
		if since != nil && !since.IsZero() {
			q = q.Where("finished_at > ?", sqltype.NormalizeTime(*since))
		}
		return q
	}

	var lastNonFailed []int64
	if err := baseFilter().
		Where("status <> ?", "failed").
		Order("sequence DESC").
		Limit(1).
		Pluck("sequence", &lastNonFailed).Error; err != nil {
		return 0, err
	}

	countQ := baseFilter().Where("status = ?", "failed")
	if len(lastNonFailed) == 1 {
		countQ = countQ.Where("sequence > ?", lastNonFailed[0])
	}
	var count int64
	if err := countQ.Count(&count).Error; err != nil {
		return 0, err
	}
	return int(count), nil
}

// HasOrdinaryFailedOutboxTargets reports whether any failed/partial non-system:notify Outbox task
// still has at least one unresolved ordinary failed target (non-unknown, not failed-with-message-ids,
// and not resolved by a RetryOutbox descendant reaching done or canceled) for channelID
// (or across all channels when empty).
func (s *Store) HasOrdinaryFailedOutboxTargets(ctx context.Context, channelID string) (bool, error) {
	query := `
WITH RECURSIVE resolved_retries(id) AS (
	SELECT retry_from_id
	FROM outbox
	WHERE retry_from_id IS NOT NULL AND retry_from_id <> '' AND status IN (?, ?)
	UNION
	SELECT parent.retry_from_id
	FROM outbox parent
	JOIN resolved_retries rr ON parent.id = rr.id
	WHERE parent.retry_from_id IS NOT NULL AND parent.retry_from_id <> ''
)
SELECT outbox_targets.status, outbox_targets.outcome_unknown, outbox_targets.message_ids
FROM outbox_targets
JOIN outbox ON outbox.id = outbox_targets.outbox_id
WHERE outbox.status IN (?, ?)
  AND outbox.author_id <> ?
  AND outbox_targets.status IN (?, ?)
  AND outbox_targets.outcome_unknown = ?
  AND (outbox_targets.status <> ? OR outbox.id NOT IN (SELECT id FROM resolved_retries))`
	args := []any{
		model.OutboxStatusDone,
		model.OutboxStatusCanceled,
		model.OutboxStatusFailed,
		model.OutboxStatusPartial,
		model.NotificationOutboxAuthorID,
		model.OutboxTargetStatusFailed,
		model.OutboxTargetStatusDeniedByPlugin,
		false,
		model.OutboxTargetStatusFailed,
	}
	if channelID != "" {
		query += " AND outbox_targets.channel_id = ?"
		args = append(args, channelID)
	}
	rows := []model.OutboxTarget{}
	if err := s.handle.Read().WithContext(ctx).Raw(query, args...).Scan(&rows).Error; err != nil {
		return false, err
	}
	for _, tgt := range rows {
		if tgt.OutcomeUnknown {
			continue
		}
		if tgt.Status == model.OutboxTargetStatusFailed && len(tgt.MessageIDs) > 0 {
			continue
		}
		return true, nil
	}
	return false, nil
}

// ResolvedOutboxRetryIDs returns the subset of outboxIDs whose retry chain has reached
// a resolved terminal status (done or canceled).
func (s *Store) ResolvedOutboxRetryIDs(ctx context.Context, outboxIDs []string) (map[string]bool, error) {
	if len(outboxIDs) == 0 {
		return nil, nil
	}
	query := `
WITH RECURSIVE resolved_retries(id) AS (
	SELECT retry_from_id
	FROM outbox
	WHERE retry_from_id IS NOT NULL AND retry_from_id <> '' AND status IN (?, ?)
	UNION
	SELECT parent.retry_from_id
	FROM outbox parent
	JOIN resolved_retries rr ON parent.id = rr.id
	WHERE parent.retry_from_id IS NOT NULL AND parent.retry_from_id <> ''
)
SELECT id FROM resolved_retries WHERE id IN ?`
	var ids []string
	if err := s.handle.Read().WithContext(ctx).Raw(query, model.OutboxStatusDone, model.OutboxStatusCanceled, outboxIDs).Scan(&ids).Error; err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out, nil
}
