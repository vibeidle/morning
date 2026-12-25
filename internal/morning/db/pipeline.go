package db

import (
	"context"
	"time"

	"gorm.io/gorm"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

const (
	// WebhookCallRetentionAge bounds retained delivery history and drop windows.
	WebhookCallRetentionAge = 7 * 24 * time.Hour
	// WebhookCallQuotaPerStatus caps retained succeeded and failed calls independently per webhook target.
	WebhookCallQuotaPerStatus = 500
	// WebhookCallQuotaBytes caps retained payload + response bytes per webhook target (64 MiB).
	WebhookCallQuotaBytes int64 = 64 << 20
	// webhookDropCoalesceWindow merges consecutive drops for the same unacknowledged window.
	webhookDropCoalesceWindow = 5 * time.Minute
)

// Webhooks reads configuration; forwarding consumers request only enabled records.
func (s *Store) Webhooks(ctx context.Context, enabledOnly bool) ([]model.Webhook, error) {
	q := s.readDB(ctx)
	if enabledOnly {
		q = q.Where("status = ?", "enabled")
	}
	rows := []model.Webhook{}
	err := q.Order("id").Find(&rows).Error
	return rows, err
}

// Webhook reads the latest configuration for the specified webhook.
func (s *Store) Webhook(ctx context.Context, id base.WebhookID) (model.Webhook, error) {
	var row model.Webhook
	err := s.readDB(ctx).Where("id = ?", id).First(&row).Error
	return row, lookupError(err)
}

// SaveWebhook saves validated complete configuration, including zero values in updates.
func (s *Store) SaveWebhook(ctx context.Context, row *model.Webhook, create bool) error {
	if create {
		return s.writeDB(ctx).Create(row).Error
	}
	r := s.writeDB(ctx).Model(row).Select("name", "url", "secret", "scope", "events", "status", "metadata", "updated_at").Updates(row)
	if r.Error != nil {
		return r.Error
	}
	if r.RowsAffected == 0 {
		return errors.ErrNotFound
	}
	return nil
}

// DeleteWebhook preserves calls and drop history that have already occurred.
func (s *Store) DeleteWebhook(ctx context.Context, id base.WebhookID) error {
	r := s.writeDB(ctx).Where("id = ?", id).Delete(&model.Webhook{})
	if r.Error != nil {
		return r.Error
	}
	if r.RowsAffected == 0 {
		return errors.ErrNotFound
	}
	return nil
}

// SaveWebhookCall persists a single delivery attempt directly without inline pruning.
// When row.AttemptNo <= 0, the next attempt_no for (webhook_id, event_id) is assigned
// atomically inside a serialized write transaction so concurrent redeliveries never collide.
func (s *Store) SaveWebhookCall(ctx context.Context, row *model.WebhookCall) error {
	if row.AttemptNo > 0 {
		return s.handle.Write().WithContext(ctx).Create(row).Error
	}
	s.webhookCalls.Lock()
	defer s.webhookCalls.Unlock()
	return s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var maxAttempt int64
		if err := tx.Model(&model.WebhookCall{}).
			Select("COALESCE(MAX(attempt_no), 0)").
			Where("webhook_id = ? AND event_id = ?", row.WebhookID, row.EventID).
			Scan(&maxAttempt).Error; err != nil {
			return err
		}
		row.AttemptNo = maxAttempt + 1
		return tx.Create(row).Error
	})
}

// WebhookCall reads a single delivery call belonging to webhookID.
func (s *Store) WebhookCall(ctx context.Context, webhookID base.WebhookID, callID base.WebhookCallID) (model.WebhookCall, error) {
	var row model.WebhookCall
	err := s.handle.Read().WithContext(ctx).Where("webhook_id = ? AND id = ?", webhookID, callID).First(&row).Error
	return row, lookupError(err)
}

// NextWebhookAttemptNo computes the next attempt_no for (webhookID, eventID).
func (s *Store) NextWebhookAttemptNo(ctx context.Context, webhookID base.WebhookID, eventID string) (int64, error) {
	var maxAttempt int64
	err := s.handle.Read().WithContext(ctx).
		Model(&model.WebhookCall{}).
		Select("COALESCE(MAX(attempt_no), 0)").
		Where("webhook_id = ? AND event_id = ?", webhookID, eventID).
		Scan(&maxAttempt).Error
	if err != nil {
		return 0, err
	}
	return maxAttempt + 1, nil
}

// WebhookCalls returns recent calls for the specified configuration (read-only; pruning runs on schedule).
// When status is non-empty ("succeeded" or "failed"), it filters using idx_wh_calls_wh_status_id.
func (s *Store) WebhookCalls(ctx context.Context, webhookID base.WebhookID, status string, after base.WebhookCallID, before string, limit int) ([]model.WebhookCall, error) {
	q := s.handle.Read().WithContext(ctx).Where("webhook_id = ?", webhookID)
	if status != "" {
		q = q.Where("status = ?", status)
	}
	return database.ReadKeyPage[model.WebhookCall](q, "id", string(after), before, limit)
}

// PruneWebhookCalls applies scheduled per-target retention:
// 7-day age limit, at most 500 succeeded + 500 failed calls per webhook_id, and <= 64 MiB retained payload+response bytes per webhook_id.
func (s *Store) PruneWebhookCalls(ctx context.Context) error {
	s.webhookCalls.Lock()
	defer s.webhookCalls.Unlock()
	cutoff := sqltype.NormalizeTime(time.Now().UTC().Add(-WebhookCallRetentionAge))
	return s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("started_at < ?", cutoff).Delete(&model.WebhookCall{}).Error; err != nil {
			return err
		}
		if err := tx.Where("ended_at < ?", cutoff).Delete(&model.WebhookDrop{}).Error; err != nil {
			return err
		}
		var webhookIDs []base.WebhookID
		if err := tx.Model(&model.WebhookCall{}).Distinct("webhook_id").Pluck("webhook_id", &webhookIDs).Error; err != nil {
			return err
		}
		for _, whID := range webhookIDs {
			for _, status := range []string{"succeeded", "failed"} {
				var cutoffID string
				err := tx.Model(&model.WebhookCall{}).
					Select("id").
					Where("webhook_id = ? AND status = ?", whID, status).
					Order("id DESC").
					Offset(WebhookCallQuotaPerStatus).
					Limit(1).
					Scan(&cutoffID).Error
				if err != nil {
					return err
				}
				if cutoffID != "" {
					if err := tx.Where("webhook_id = ? AND status = ? AND id <= ?", whID, status, cutoffID).Delete(&model.WebhookCall{}).Error; err != nil {
						return err
					}
				}
			}

			// Enforce per-target 64 MiB retained UTF-8 byte budget across remaining rows (at most 1000 rows per webhook).
			var sized []struct {
				ID   base.WebhookCallID `gorm:"column:id"`
				Size int64              `gorm:"column:sz"`
			}
			sizeExpr := "id, COALESCE(LENGTH(CAST(event AS BLOB)), 0) + COALESCE(LENGTH(CAST(response_body AS BLOB)), 0) AS sz"
			if tx.Dialector.Name() == "postgres" {
				sizeExpr = "id, COALESCE(OCTET_LENGTH(CAST(event AS TEXT)), 0) + COALESCE(OCTET_LENGTH(response_body), 0) AS sz"
			}
			if err := tx.Model(&model.WebhookCall{}).
				Select(sizeExpr).
				Where("webhook_id = ?", whID).
				Order("id DESC").
				Find(&sized).Error; err != nil {
				return err
			}
			var total int64
			var byteCutoffID base.WebhookCallID
			for _, row := range sized {
				total += row.Size
				if total > WebhookCallQuotaBytes {
					byteCutoffID = row.ID
					break
				}
			}
			if byteCutoffID != "" {
				if err := tx.Where("webhook_id = ? AND id <= ?", whID, byteCutoffID).Delete(&model.WebhookCall{}).Error; err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// RecordWebhookDrop records dropped events occurring at a single timestamp.
func (s *Store) RecordWebhookDrop(ctx context.Context, webhookID base.WebhookID, at time.Time, count int64) error {
	return s.RecordWebhookDropWindow(ctx, webhookID, at, at, count)
}

// RecordWebhookDropWindow records dropped events spanning [startedAt, endedAt], coalescing ONLY into an active
// unacknowledged window (acknowledged_at IS NULL) while preserving exact first/last drop timestamps.
func (s *Store) RecordWebhookDropWindow(ctx context.Context, webhookID base.WebhookID, startedAt, endedAt time.Time, count int64) error {
	if count <= 0 {
		return nil
	}
	if startedAt.IsZero() {
		startedAt = endedAt
	}
	if endedAt.IsZero() {
		endedAt = startedAt
	}
	startedAt = sqltype.NormalizeTime(startedAt.UTC())
	endedAt = sqltype.NormalizeTime(endedAt.UTC())
	if endedAt.Before(startedAt) {
		startedAt, endedAt = endedAt, startedAt
	}
	windowStart := sqltype.NormalizeTime(startedAt.Add(-webhookDropCoalesceWindow))
	return s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var latest model.WebhookDrop
		err := tx.Where("webhook_id = ? AND acknowledged_at IS NULL AND ended_at >= ?", webhookID, windowStart).
			Order("ended_at DESC").
			First(&latest).Error
		if err == nil {
			newStart := latest.StartedAt
			if startedAt.Before(newStart) {
				newStart = startedAt
			}
			newEnd := latest.EndedAt
			if endedAt.After(newEnd) {
				newEnd = endedAt
			}
			res := tx.Model(&model.WebhookDrop{}).
				Where("id = ? AND acknowledged_at IS NULL", latest.ID).
				Updates(map[string]any{
					"dropped":    gorm.Expr("dropped + ?", count),
					"started_at": newStart,
					"ended_at":   newEnd,
				})
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected > 0 {
				return nil
			}
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		row := model.WebhookDrop{
			ID:        base.NewWebhookDropID(),
			WebhookID: webhookID,
			StartedAt: startedAt,
			EndedAt:   endedAt,
			Dropped:   count,
		}
		return tx.Create(&row).Error
	})
}

// AckWebhookDrops marks all unacknowledged drop windows with ended_at <= until as acknowledged (idempotent).
func (s *Store) AckWebhookDrops(ctx context.Context, webhookID base.WebhookID, until time.Time) (int64, error) {
	now := sqltype.NormalizeTime(time.Now().UTC())
	until = sqltype.NormalizeTime(until.UTC())
	res := s.handle.Write().WithContext(ctx).
		Model(&model.WebhookDrop{}).
		Where("webhook_id = ? AND acknowledged_at IS NULL AND ended_at <= ?", webhookID, until).
		Update("acknowledged_at", now)
	return res.RowsAffected, res.Error
}

// WebhookDrops returns drop windows for webhookID ordered newest first.
func (s *Store) WebhookDrops(ctx context.Context, webhookID base.WebhookID, unackedOnly bool) ([]model.WebhookDrop, error) {
	q := s.handle.Read().WithContext(ctx).Where("webhook_id = ?", webhookID)
	if unackedOnly {
		q = q.Where("acknowledged_at IS NULL")
	}
	rows := []model.WebhookDrop{}
	err := q.Order("ended_at DESC, id DESC").Find(&rows).Error
	return rows, err
}

// WebhookSummaries computes compact 24h delivery counters and unacknowledged drop alerts for the given webhooks in 2 queries.
func (s *Store) WebhookSummaries(ctx context.Context, webhookIDs []base.WebhookID, since time.Time) (map[base.WebhookID]model.WebhookSummary, error) {
	out := make(map[base.WebhookID]model.WebhookSummary, len(webhookIDs))
	if len(webhookIDs) == 0 {
		return out, nil
	}
	since = sqltype.NormalizeTime(since.UTC())
	var counts []struct {
		WebhookID base.WebhookID `gorm:"column:webhook_id"`
		Status    string         `gorm:"column:status"`
		Cnt       int64          `gorm:"column:cnt"`
	}
	if err := s.handle.Read().WithContext(ctx).
		Model(&model.WebhookCall{}).
		Select("webhook_id, status, COUNT(*) AS cnt").
		Where("webhook_id IN ? AND started_at >= ?", webhookIDs, since).
		Group("webhook_id, status").
		Find(&counts).Error; err != nil {
		return nil, err
	}
	for _, c := range counts {
		sum := out[c.WebhookID]
		if c.Status == "succeeded" {
			if c.Cnt >= WebhookCallQuotaPerStatus {
				sum.Delivered24h = WebhookCallQuotaPerStatus
				sum.Delivered24hCapped = true
			} else {
				sum.Delivered24h = c.Cnt
			}
		} else if c.Status == "failed" {
			if c.Cnt >= WebhookCallQuotaPerStatus {
				sum.Failed24h = WebhookCallQuotaPerStatus
				sum.Failed24hCapped = true
			} else {
				sum.Failed24h = c.Cnt
			}
		}
		out[c.WebhookID] = sum
	}
	var drops []model.WebhookDrop
	if err := s.handle.Read().WithContext(ctx).
		Where("webhook_id IN ? AND acknowledged_at IS NULL", webhookIDs).
		Order("ended_at DESC, id DESC").
		Find(&drops).Error; err != nil {
		return nil, err
	}
	for _, d := range drops {
		sum := out[d.WebhookID]
		sum.UnackedDrops += d.Dropped
		t := d.EndedAt
		if sum.UnackedDropsUntil == nil || t.After(*sum.UnackedDropsUntil) {
			sum.UnackedDropsUntil = &t
		}
		sum.Drops = append(sum.Drops, d)
		out[d.WebhookID] = sum
	}
	return out, nil
}

// TotalUnackedWebhookDrops returns the sum of unacknowledged dropped webhook events across all webhooks.
func (s *Store) TotalUnackedWebhookDrops(ctx context.Context) (int64, error) {
	var total int64
	err := s.handle.Read().WithContext(ctx).
		Model(&model.WebhookDrop{}).
		Select("COALESCE(SUM(dropped), 0)").
		Where("acknowledged_at IS NULL").
		Scan(&total).Error
	return total, err
}

// ResolveSessionNames resolves display names for (channelID, sessionID) pairs from local groups, contacts,
// identities, and recent event_log snapshots, returning a map keyed by "<channelID>:<sessionID>".
func (s *Store) ResolveSessionNames(ctx context.Context, refs []model.SessionRef) (map[string]string, error) {
	out := make(map[string]string)
	if len(refs) == 0 {
		return out, nil
	}
	byChannel := make(map[base.ChannelID][]string)
	seen := make(map[string]struct{}, len(refs))
	for _, ref := range refs {
		if ref.ChannelID == "" || ref.SessionID == "" {
			continue
		}
		key := string(ref.ChannelID) + ":" + ref.SessionID
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		byChannel[ref.ChannelID] = append(byChannel[ref.ChannelID], ref.SessionID)
	}
	dbRead := s.handle.Read().WithContext(ctx)
	for chID, sessionIDs := range byChannel {
		var groups []struct {
			ID          string
			Remark      string
			DisplayName string
			Name        string
		}
		if err := dbRead.Model(&model.Group{}).
			Select("id", "remark", "display_name", "name").
			Where("channel_id = ? AND id IN ?", string(chID), sessionIDs).
			Find(&groups).Error; err != nil {
			return nil, err
		}
		for _, g := range groups {
			if name := model.SessionDisplayName(g.Remark, g.DisplayName, g.Name); name != "" {
				out[string(chID)+":"+g.ID] = name
			}
		}

		missing := make([]string, 0, len(sessionIDs))
		for _, sid := range sessionIDs {
			if _, ok := out[string(chID)+":"+sid]; !ok {
				missing = append(missing, sid)
			}
		}
		if len(missing) == 0 {
			continue
		}

		var contacts []struct {
			ID          string
			Remark      string
			DisplayName string
			Name        string
		}
		if err := dbRead.Model(&model.Contact{}).
			Select("id", "remark", "display_name", "name").
			Where("channel_id = ? AND id IN ?", string(chID), missing).
			Find(&contacts).Error; err != nil {
			return nil, err
		}
		for _, ct := range contacts {
			if name := model.SessionDisplayName(ct.Remark, ct.DisplayName, ct.Name); name != "" {
				out[string(chID)+":"+ct.ID] = name
			}
		}

		missing = missing[:0]
		for _, sid := range sessionIDs {
			if _, ok := out[string(chID)+":"+sid]; !ok {
				missing = append(missing, sid)
			}
		}
		if len(missing) == 0 {
			continue
		}

		var identities []struct {
			SourceID string
			LastName string
		}
		if err := dbRead.Model(&model.Identity{}).
			Select("source_id", "last_name").
			Where("channel_id = ? AND source_id IN ? AND last_name <> ''", string(chID), missing).
			Find(&identities).Error; err != nil {
			return nil, err
		}
		for _, idRow := range identities {
			if idRow.LastName != "" {
				out[string(chID)+":"+idRow.SourceID] = idRow.LastName
			}
		}

		missing = missing[:0]
		for _, sid := range sessionIDs {
			if _, ok := out[string(chID)+":"+sid]; !ok {
				missing = append(missing, sid)
			}
		}
		for _, sid := range missing {
			var evRow struct {
				SessionName string
			}
			err := dbRead.Model(&model.EventLog{}).
				Select("session_name").
				Where("channel_id = ? AND session_id = ? AND session_name <> ''", string(chID), sid).
				Order("sequence DESC").
				Limit(1).
				Take(&evRow).Error
			if err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					continue
				}
				return nil, err
			}
			if evRow.SessionName != "" {
				out[string(chID)+":"+sid] = evRow.SessionName
			}
		}
	}
	return out, nil
}
