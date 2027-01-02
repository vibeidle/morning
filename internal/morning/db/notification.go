package db

import (
	"context"
	stderrors "errors"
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

// IncrementNotificationStateSuppressed atomically adds delta to suppressed_count on an active alert.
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
				"last_occurred_at": ts,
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

// UpdateNotificationStateAck sets or clears acknowledged_at on an active operational alert.
func (s *Store) UpdateNotificationStateAck(ctx context.Context, dedupKey string, acknowledgedAt *time.Time, updatedAt time.Time) (model.NotificationState, error) {
	ut := sqltype.NormalizeTime(updatedAt)
	var ackVal any
	if acknowledgedAt != nil {
		t := sqltype.NormalizeTime(*acknowledgedAt)
		ackVal = t
	}
	var updated model.NotificationState
	err := s.writeTx(ctx, func(tx *gorm.DB) error {
		res := tx.Model(&model.NotificationState{}).
			Where("dedup_key = ?", dedupKey).
			Updates(map[string]any{
				"acknowledged_at": ackVal,
				"updated_at":      ut,
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return errors.ErrNotFound
		}
		return tx.Where("dedup_key = ?", dedupKey).First(&updated).Error
	})
	return updated, err
}

// AckAllNotificationStates marks all currently unacknowledged alerts as acknowledged.
func (s *Store) AckAllNotificationStates(ctx context.Context, acknowledgedAt time.Time) (int64, error) {
	ts := sqltype.NormalizeTime(acknowledgedAt)
	res := s.handle.Write().WithContext(ctx).
		Model(&model.NotificationState{}).
		Where("acknowledged_at IS NULL").
		Updates(map[string]any{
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

// HasOrdinaryFailedOutboxTargets reports whether any failed/partial non-system:notify Outbox task
// still has at least one ordinary failed target (non-unknown, and not failed-with-message-ids)
// for channelID (or across all channels when channelID is empty).
func (s *Store) HasOrdinaryFailedOutboxTargets(ctx context.Context, channelID string) (bool, error) {
	q := s.handle.Read().WithContext(ctx).
		Model(&model.OutboxTarget{}).
		Joins("JOIN outbox ON outbox.id = outbox_targets.outbox_id").
		Where("outbox.status IN ? AND outbox.author_id <> ?", []string{model.OutboxStatusFailed, model.OutboxStatusPartial}, model.NotificationOutboxAuthorID).
		Where("outbox_targets.status IN ? AND outbox_targets.outcome_unknown = ?", []string{model.OutboxTargetStatusFailed, model.OutboxTargetStatusDeniedByPlugin}, false)
	if channelID != "" {
		q = q.Where("outbox_targets.channel_id = ?", channelID)
	}
	rows := []model.OutboxTarget{}
	if err := q.Select("outbox_targets.status, outbox_targets.outcome_unknown, outbox_targets.message_ids").Find(&rows).Error; err != nil {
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
