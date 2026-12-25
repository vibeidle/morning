package db

import (
	"cmp"
	"context"
	stderrors "errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// interruptedOutboxError is a safe explanation retained on restart; it does not infer the native result.
const interruptedOutboxError = "Previous execution was interrupted; native outcome is unknown. Inspect before retrying."

// OutboxTask reads an outbox record by ID without loading targets.
func (s *Store) OutboxTask(ctx context.Context, id string) (*model.Outbox, error) {
	var task model.Outbox
	if err := s.handle.Write().WithContext(ctx).First(&task, "id = ?", id).Error; err != nil {
		return nil, lookupError(err)
	}
	return &task, nil
}

// OutboxTaskWithTargets reads an outbox record, all candidates, and all targets in ascending position order.
func (s *Store) OutboxTaskWithTargets(ctx context.Context, id string) (model.OutboxDetail, error) {
	task, err := s.OutboxTask(ctx, id)
	if err != nil {
		return model.OutboxDetail{}, err
	}
	candidates, err := s.OutboxCandidates(ctx, id)
	if err != nil {
		return model.OutboxDetail{}, err
	}
	targets, err := s.outboxTargets(ctx, id)
	if err != nil {
		return model.OutboxDetail{}, err
	}
	return model.OutboxDetail{Task: *task, Candidates: candidates, Targets: targets}, nil
}

// OutboxCandidates reads all candidates for an outbox record in ascending position order.
func (s *Store) OutboxCandidates(ctx context.Context, outboxID string) ([]model.OutboxCandidate, error) {
	rows := []model.OutboxCandidate{}
	if err := s.handle.Read().WithContext(ctx).
		Where("outbox_id = ?", outboxID).
		Order("position ASC").
		Find(&rows).Error; err != nil {
		return nil, errors.Wrap(err, "list outbox candidates")
	}
	return rows, nil
}

// OutboxCandidate reads a candidate by position, returning nil when absent.
func (s *Store) OutboxCandidate(ctx context.Context, outboxID string, position int64) (*model.OutboxCandidate, error) {
	var row model.OutboxCandidate
	err := s.handle.Read().WithContext(ctx).
		Where("outbox_id = ? AND position = ?", outboxID, position).
		First(&row).Error
	if err != nil {
		if stderrors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, errors.Wrap(err, "get outbox candidate")
	}
	return &row, nil
}

// FirstOutboxTarget returns the lowest-position target for event routing, or nil when no targets exist.
func (s *Store) FirstOutboxTarget(ctx context.Context, outboxID string) (*model.OutboxTarget, error) {
	var row model.OutboxTarget
	err := s.handle.Read().WithContext(ctx).
		Where("outbox_id = ?", outboxID).
		Order("position ASC").
		First(&row).Error
	if err != nil {
		if stderrors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, errors.Wrap(err, "get first outbox target")
	}
	return &row, nil
}

// outboxTargets reads all outbox record targets in ascending position order.
func (s *Store) outboxTargets(ctx context.Context, outboxID string) ([]model.OutboxTarget, error) {
	targets := []model.OutboxTarget{}
	if err := s.handle.Write().WithContext(ctx).
		Where("outbox_id = ?", outboxID).
		Order("position ASC").
		Find(&targets).Error; err != nil {
		return nil, errors.Wrap(err, "list outbox targets")
	}
	return targets, nil
}

// OutboxTargetsByStatus reads outbox record targets by status in ascending position order.
func (s *Store) OutboxTargetsByStatus(ctx context.Context, outboxID string, status string) ([]model.OutboxTarget, error) {
	targets := []model.OutboxTarget{}
	if err := s.handle.Write().WithContext(ctx).
		Where("outbox_id = ? AND status = ?", outboxID, status).
		Order("position ASC").
		Find(&targets).Error; err != nil {
		return nil, errors.Wrap(err, "list outbox targets by status")
	}
	return targets, nil
}

// ListOutbox returns a page of matching Outbox records and the total under the same filters.
func (s *Store) ListOutbox(ctx context.Context, filter model.OutboxFilter) ([]model.Outbox, int64, error) {
	var total int64
	db := s.handle.Write().WithContext(ctx).Model(&model.Outbox{})
	if len(filter.Statuses) > 0 {
		db = db.Where("status IN ?", filter.Statuses)
	}
	switch {
	case filter.ChannelID != "" && filter.SessionID != "":
		db = db.Where("EXISTS (SELECT 1 FROM outbox_targets t WHERE t.outbox_id = outbox.id AND t.channel_id = ? AND t.session_id = ?)", filter.ChannelID, filter.SessionID)
	case filter.ChannelID != "":
		db = db.Where("EXISTS (SELECT 1 FROM outbox_targets t WHERE t.outbox_id = outbox.id AND t.channel_id = ?)", filter.ChannelID)
	case filter.SessionID != "":
		db = db.Where("EXISTS (SELECT 1 FROM outbox_targets t WHERE t.outbox_id = outbox.id AND t.session_id = ?)", filter.SessionID)
	}
	if filter.Subject != "" {
		db = db.Where("principal_id = ?", filter.Subject)
	}
	if filter.AuthorKind != "" {
		db = db.Where("author_kind = ?", filter.AuthorKind)
	}
	if filter.RunID != "" {
		db = db.Where("run_id = ?", filter.RunID)
	}
	if filter.AutomationID != "" {
		db = db.Where("automation_id = ?", filter.AutomationID)
	}
	if filter.BotID != "" {
		db = db.Where("bot_id = ?", filter.BotID)
	}
	if filter.TriggerSessionID != "" {
		db = db.Where("trigger_session_id = ?", filter.TriggerSessionID)
	}
	if filter.Requested != "" {
		db = db.Where("requested = ?", filter.Requested)
	}
	if q := strings.TrimSpace(filter.Q); q != "" {
		if s.handle.Backend() == database.PostgreSQL {
			pat := escapeOutboxLike(q)
			db = db.Where(
				`(outbox.name ILIKE ? ESCAPE '\' OR outbox.reason ILIKE ? ESCAPE '\' OR outbox.id ILIKE ? ESCAPE '\' OR EXISTS (SELECT 1 FROM outbox_targets t WHERE t.outbox_id = outbox.id AND t.session_id ILIKE ? ESCAPE '\') OR EXISTS (SELECT 1 FROM bots b WHERE b.id = outbox.bot_id AND b.name ILIKE ? ESCAPE '\'))`,
				pat, pat, pat, pat, pat,
			)
		} else {
			pat := escapeOutboxLike(strings.ToLower(q))
			db = db.Where(
				`(unicode_lower(outbox.name) LIKE ? ESCAPE '\' OR unicode_lower(outbox.reason) LIKE ? ESCAPE '\' OR unicode_lower(outbox.id) LIKE ? ESCAPE '\' OR EXISTS (SELECT 1 FROM outbox_targets t WHERE t.outbox_id = outbox.id AND unicode_lower(t.session_id) LIKE ? ESCAPE '\') OR EXISTS (SELECT 1 FROM bots b WHERE b.id = outbox.bot_id AND unicode_lower(b.name) LIKE ? ESCAPE '\'))`,
				pat, pat, pat, pat, pat,
			)
		}
	}
	limit, err := filter.Page.PageSize()
	if err != nil {
		return nil, 0, err
	}
	if err := db.Count(&total).Error; err != nil {
		return nil, 0, errors.Wrap(err, "count matching outbox records")
	}
	list, err := database.ReadKeyPage[model.Outbox](db, "id", filter.Page.After, filter.Page.Before, limit)
	return list, total, err
}

// ListOutboxTargets paginates outbox record targets with status filtering in ascending position order.
func (s *Store) ListOutboxTargets(ctx context.Context, outboxID string, status string, page model.Page) ([]model.OutboxTarget, int64, error) {
	limit, err := page.PageSize()
	if err != nil {
		return nil, 0, err
	}
	db := s.handle.Write().WithContext(ctx).Model(&model.OutboxTarget{}).Where("outbox_id = ?", outboxID)
	if status != "" {
		db = db.Where("status = ?", status)
	}
	var total int64
	if err := db.Count(&total).Error; err != nil {
		return nil, 0, errors.Wrap(err, "count outbox targets")
	}
	if page.After != "" {
		position, err := strconv.ParseInt(page.After, 10, 64)
		if err != nil {
			return nil, 0, errors.ErrInvalidArgument.New("Invalid outbox target position.")
		}
		db = db.Where("position > ?", position)
	}
	if page.Before != "" && page.Before != database.KeyPageEnd {
		position, err := strconv.ParseInt(page.Before, 10, 64)
		if err != nil {
			return nil, 0, errors.ErrInvalidArgument.New("Invalid outbox target position.")
		}
		db = db.Where("position < ?", position)
	}
	order := "position ASC"
	if page.Before != "" {
		order = "position DESC"
	}
	targets := []model.OutboxTarget{}
	if err := db.Order(order).Limit(limit).Find(&targets).Error; err != nil {
		return nil, 0, errors.Wrap(err, "list outbox targets page")
	}
	if page.Before != "" {
		slices.Reverse(targets)
	}
	return targets, total, nil
}

// ClaimOutboxNext atomically claims the Channel's highest-priority pending target, ensuring only one in-flight target per Channel.
func (s *Store) ClaimOutboxNext(ctx context.Context, channelID string) (*model.OutboxTarget, error) {
	now := sqltype.NormalizeTime(time.Now())
	callID := string(base.NewToolCallID())

	if s.handle.Backend() == database.PostgreSQL {
		var target model.OutboxTarget
		err := s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&model.Channel{}, "id = ?", channelID).Error; err != nil {
				return err
			}
			if err := admitDueOutboxes(tx, channelID); err != nil {
				return err
			}
			var running int64
			if err := tx.Model(&model.OutboxTarget{}).
				Where("channel_id = ? AND status = ?", channelID, model.OutboxTargetStatusRunning).
				Count(&running).Error; err != nil {
				return err
			}
			if running > 0 {
				return nil
			}
			if err := tx.Raw(`
				SELECT t.* FROM outbox_targets t
				JOIN outbox o ON o.id = t.outbox_id
				WHERE t.channel_id = ? AND t.status = ?
					AND o.status IN (?, ?) AND o.cancel_requested = false
				ORDER BY o.priority DESC, o.created_at ASC, o.id ASC, t.position ASC
				LIMIT 1`,
				channelID, model.OutboxTargetStatusPending,
				model.OutboxStatusPending, model.OutboxStatusRunning,
			).Scan(&target).Error; err != nil {
				return err
			}
			if target.OutboxID == "" {
				return nil
			}
			if _, err := lockOutboxTask(tx, target.OutboxID); err != nil {
				return err
			}
			changed := tx.Exec(
				`UPDATE outbox_targets SET status = ?, started_at = ?, call_id = ? WHERE outbox_id = ? AND position = ? AND status = ?`,
				model.OutboxTargetStatusRunning, now, callID, target.OutboxID, target.Position, model.OutboxTargetStatusPending,
			)
			if changed.Error != nil {
				return changed.Error
			}
			if changed.RowsAffected == 0 {
				target = model.OutboxTarget{}
				return nil
			}
			if err := recalcOutbox(tx, target.OutboxID); err != nil {
				return err
			}
			target.Status = model.OutboxTargetStatusRunning
			target.StartedAt = &now
			target.CallID = callID
			return nil
		})
		if err != nil {
			return nil, errors.Wrap(err, "claim next outbox (pg)")
		}
		if target.OutboxID == "" {
			return nil, nil
		}
		return &target, nil
	}

	// SQLite uses one conditional UPDATE + RETURNING statement; a single writer needs no explicit lock.
	var target model.OutboxTarget
	err := s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := admitDueOutboxes(tx, channelID); err != nil {
			return err
		}
		if err := tx.Raw(`
			UPDATE outbox_targets SET status = ?, started_at = ?, call_id = ?
			WHERE (outbox_id, position) = (
				SELECT t.outbox_id, t.position FROM outbox_targets t
				JOIN outbox o ON o.id = t.outbox_id
				WHERE t.channel_id = ? AND t.status = ?
					AND o.status IN (?, ?) AND o.cancel_requested = false
					AND NOT EXISTS (SELECT 1 FROM outbox_targets active WHERE active.channel_id = ? AND active.status = ?)
				ORDER BY o.priority DESC, o.created_at ASC, o.id ASC, t.position ASC
				LIMIT 1
			)
			RETURNING *`,
			model.OutboxTargetStatusRunning, now, callID,
			channelID, model.OutboxTargetStatusPending,
			model.OutboxStatusPending, model.OutboxStatusRunning,
			channelID, model.OutboxTargetStatusRunning,
		).Scan(&target).Error; err != nil {
			return err
		}
		if target.OutboxID == "" {
			return nil
		}
		return recalcOutbox(tx, target.OutboxID)
	})
	if err != nil {
		return nil, errors.Wrap(err, "claim next outbox (sqlite)")
	}
	if target.OutboxID == "" {
		return nil, nil
	}
	return &target, nil
}

// admitDueOutboxes moves this Channel's scheduled tasks whose time has come to pending inside the claim transaction,
// so claiming compares scheduled_at with the current time instead of waiting for the scheduler's next scan.
func admitDueOutboxes(tx *gorm.DB, channelID string) error {
	now := time.Now().UTC()
	err := tx.Model(&model.Outbox{}).
		Where("status = ? AND scheduled_at <= ? AND id IN (?)", model.OutboxStatusScheduled, now,
			tx.Model(&model.OutboxTarget{}).Select("outbox_id").Where("channel_id = ? AND status = ?", channelID, model.OutboxTargetStatusPending)).
		Updates(map[string]any{"status": model.OutboxStatusPending, "revision": gorm.Expr("revision + 1"), "updated_at": now}).Error
	return errors.Wrap(err, "admit due outbox tasks")
}

// PendingOutboxChannels returns Channels with claimable targets, using the same conditions as claiming.
func (s *Store) PendingOutboxChannels(ctx context.Context) ([]string, error) {
	var channelIDs []string
	err := s.handle.Read().WithContext(ctx).
		Model(&model.OutboxTarget{}).
		Distinct("outbox_targets.channel_id").
		Joins("JOIN outbox ON outbox.id = outbox_targets.outbox_id").
		Where("outbox_targets.status = ? AND (outbox.status IN ? OR outbox.status = ? AND outbox.scheduled_at <= ?) AND outbox.cancel_requested = ?",
			model.OutboxTargetStatusPending,
			[]string{model.OutboxStatusPending, model.OutboxStatusRunning},
			model.OutboxStatusScheduled, time.Now().UTC(),
			false,
		).
		Order("outbox_targets.channel_id").
		Pluck("outbox_targets.channel_id", &channelIDs).Error
	if err != nil {
		return nil, errors.Wrap(err, "list pending channels")
	}
	return channelIDs, nil
}

// CountOutboxRoot counts existing successors in a retry chain.
func (s *Store) CountOutboxRoot(ctx context.Context, rootID string) (int64, error) {
	var count int64
	err := s.handle.Write().WithContext(ctx).
		Model(&model.Outbox{}).
		Where("root_id = ?", rootID).
		Count(&count).Error
	if err != nil {
		return 0, errors.Wrap(err, "count outbox by root_id")
	}
	return count, nil
}

// OutboxRetry finds the direct retry successor, returning nil when absent.
func (s *Store) OutboxRetry(ctx context.Context, retryFromID string) (*model.Outbox, error) {
	var task model.Outbox
	err := s.handle.Write().WithContext(ctx).
		Where("retry_from_id = ?", retryFromID).
		First(&task).Error
	if err != nil {
		if stderrors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, errors.Wrap(err, "find outbox by retry_from_id")
	}
	return &task, nil
}

// OutboxTargetsByOutboxIDs batch-reads all targets for the given outbox IDs in ascending position order.
func (s *Store) OutboxTargetsByOutboxIDs(ctx context.Context, outboxIDs []string) (map[string][]model.OutboxTarget, error) {
	out := make(map[string][]model.OutboxTarget, len(outboxIDs))
	if len(outboxIDs) == 0 {
		return out, nil
	}
	unique := slices.Clone(outboxIDs)
	slices.Sort(unique)
	unique = slices.Compact(unique)
	for chunk := range slices.Chunk(unique, 500) {
		var rows []model.OutboxTarget
		if err := s.handle.Read().WithContext(ctx).
			Where("outbox_id IN ?", chunk).
			Order("outbox_id ASC, position ASC").
			Find(&rows).Error; err != nil {
			return nil, errors.Wrap(err, "batch list outbox targets")
		}
		for _, row := range rows {
			out[row.OutboxID] = append(out[row.OutboxID], row)
		}
	}
	return out, nil
}

// OutboxCandidatesByOutboxIDs batch-reads all candidates for the given outbox IDs in ascending position order.
func (s *Store) OutboxCandidatesByOutboxIDs(ctx context.Context, outboxIDs []string) (map[string][]model.OutboxCandidate, error) {
	out := make(map[string][]model.OutboxCandidate, len(outboxIDs))
	if len(outboxIDs) == 0 {
		return out, nil
	}
	unique := slices.Clone(outboxIDs)
	slices.Sort(unique)
	unique = slices.Compact(unique)
	for chunk := range slices.Chunk(unique, 500) {
		var rows []model.OutboxCandidate
		if err := s.handle.Read().WithContext(ctx).
			Where("outbox_id IN ?", chunk).
			Order("outbox_id ASC, position ASC").
			Find(&rows).Error; err != nil {
			return nil, errors.Wrap(err, "batch list outbox candidates")
		}
		for _, row := range rows {
			out[row.OutboxID] = append(out[row.OutboxID], row)
		}
	}
	return out, nil
}

// ChannelsByIDs batch-reads Channel metadata by ID for outbox target hydration.
func (s *Store) ChannelsByIDs(ctx context.Context, ids []base.ChannelID) (map[base.ChannelID]model.Channel, error) {
	out := make(map[base.ChannelID]model.Channel, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	unique := slices.Clone(ids)
	slices.Sort(unique)
	unique = slices.Compact(unique)
	for chunk := range slices.Chunk(unique, 500) {
		var rows []model.Channel
		if err := s.handle.Read().WithContext(ctx).Where("id IN ?", chunk).Find(&rows).Error; err != nil {
			return nil, errors.Wrap(err, "batch list channels")
		}
		for _, row := range rows {
			out[row.ID] = row
		}
	}
	return out, nil
}

// ResolveOutboxSessionDisplays batch-resolves display names and types ("group" or "direct") for target sessions from synced groups and contacts.
func (s *Store) ResolveOutboxSessionDisplays(ctx context.Context, refs []model.SessionRef) (map[model.SessionRef]model.OutboxSessionDisplay, error) {
	out := make(map[model.SessionRef]model.OutboxSessionDisplay, len(refs))
	if len(refs) == 0 {
		return out, nil
	}
	byChannel := make(map[base.ChannelID][]string)
	for _, ref := range refs {
		if ref.ChannelID == "" || ref.SessionID == "" {
			continue
		}
		byChannel[ref.ChannelID] = append(byChannel[ref.ChannelID], ref.SessionID)
	}
	for chID, sessIDs := range byChannel {
		slices.Sort(sessIDs)
		sessIDs = slices.Compact(sessIDs)
		for chunk := range slices.Chunk(sessIDs, 500) {
			var groups []model.Group
			if err := s.handle.Read().WithContext(ctx).
				Select("channel_id", "id", "display_name", "remark", "name").
				Where("channel_id = ? AND id IN ?", chID, chunk).
				Find(&groups).Error; err != nil {
				return nil, errors.Wrap(err, "hydrate outbox group sessions")
			}
			for _, g := range groups {
				out[model.SessionRef{ChannelID: g.ChannelID, SessionID: g.ID}] = model.OutboxSessionDisplay{
					Name: cmp.Or(g.DisplayName, g.Remark, g.Name),
					Type: "group",
				}
			}
			var contacts []model.Contact
			if err := s.handle.Read().WithContext(ctx).
				Select("channel_id", "id", "display_name", "remark", "name").
				Where("channel_id = ? AND id IN ?", chID, chunk).
				Find(&contacts).Error; err != nil {
				return nil, errors.Wrap(err, "hydrate outbox contact sessions")
			}
			for _, c := range contacts {
				key := model.SessionRef{ChannelID: c.ChannelID, SessionID: c.ID}
				if _, exists := out[key]; !exists {
					out[key] = model.OutboxSessionDisplay{
						Name: cmp.Or(c.DisplayName, c.Remark, c.Name),
						Type: "direct",
					}
				}
			}
		}
	}
	return out, nil
}

// InterruptOutbox marks running targets with unknown pre-restart results as failed with outcome_unknown=true,
// and recalculates outbox records other than scheduled or draft.
func (s *Store) InterruptOutbox(ctx context.Context) error {
	return s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		now := sqltype.NormalizeTime(time.Now())
		if err := tx.Model(&model.OutboxTarget{}).
			Where("status = ?", model.OutboxTargetStatusRunning).
			Updates(map[string]any{
				"status":          model.OutboxTargetStatusFailed,
				"outcome_unknown": true,
				"error":           interruptedOutboxError,
				"finished_at":     now,
			}).Error; err != nil {
			return err
		}
		var ids []string
		if err := tx.Model(&model.Outbox{}).
			Where("status NOT IN ?", []string{model.OutboxStatusScheduled, model.OutboxStatusDraft}).
			Pluck("id", &ids).Error; err != nil {
			return err
		}
		for _, id := range ids {
			if err := recalcOutbox(tx, id); err != nil {
				return err
			}
		}
		return nil
	})
}

func escapeOutboxLike(q string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(q) + "%"
}
