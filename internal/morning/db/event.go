package db

import (
	"cmp"
	"context"
	"database/sql"
	"slices"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
)

// EventRetentionCount caps retained reference rows across the instance.
const EventRetentionCount int64 = 100000

// EventQueueLimit caps not-started FIFO inputs per serial key.
const EventQueueLimit int64 = 256

// eventStateTx locks the single-row event_state table (first in global lock order: event_state -> bots -> automations -> event_executions).
func (s *Store) eventStateTx(ctx context.Context, fn func(*gorm.DB, model.EventState) error) error {
	s.eventWrites.Lock()
	defer s.eventWrites.Unlock()
	return s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&model.EventState{ID: 1}).Error; err != nil {
			return err
		}
		if err := tx.Model(&model.EventState{}).Where("id = ?", 1).UpdateColumn("tail_seq", gorm.Expr("tail_seq")).Error; err != nil {
			return err
		}
		var state model.EventState
		if err := tx.First(&state, "id = ?", 1).Error; err != nil {
			return err
		}
		return fn(tx, state)
	})
}

// AppendEventBatch commits a slice of durable Channel events in a single transaction without inline pruning.
// Sequence numbers are allocated atomically via UPDATE event_state SET tail_seq = tail_seq + ? WHERE id = 1 RETURNING tail_seq.
func (s *Store) AppendEventBatch(ctx context.Context, rows []*model.EventLog) error {
	if len(rows) == 0 {
		return nil
	}
	s.eventWrites.Lock()
	defer s.eventWrites.Unlock()
	return s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var newTail int64
		res := tx.Raw("UPDATE event_state SET tail_seq = tail_seq + ? WHERE id = 1 RETURNING tail_seq", len(rows)).Scan(&newTail)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&model.EventState{ID: 1}).Error; err != nil {
				return err
			}
			res = tx.Raw("UPDATE event_state SET tail_seq = tail_seq + ? WHERE id = 1 RETURNING tail_seq", len(rows)).Scan(&newTail)
			if res.Error != nil {
				return res.Error
			}
		}
		now := sqltype.NormalizeTime(time.Now())
		startSeq := newTail - int64(len(rows)) + 1
		for i, row := range rows {
			row.Sequence = startSeq + int64(i)
			if row.EventID == "" {
				row.EventID = id.NewTypeID("evt")
			}
			if row.Type == "" {
				row.Type = model.MessageCreated
			}
			row.AdmittedAt = now
		}
		return tx.CreateInBatches(&rows, 500).Error
	})
}

// AppendEvent commits a single durable event via AppendEventBatch.
func (s *Store) AppendEvent(ctx context.Context, value *model.EventLog) error {
	return s.AppendEventBatch(ctx, []*model.EventLog{value})
}

func pruneEvents(tx *gorm.DB, before time.Time, through int64) error {
	var expired int64
	if err := tx.Model(&model.EventLog{}).Select("COALESCE(MAX(+sequence), 0)").Where("admitted_at < ?", before).Scan(&expired).Error; err != nil {
		return err
	}
	through = max(through, expired)
	if through <= 0 {
		return nil
	}
	if err := tx.Where("sequence <= ?", through).Delete(&model.EventLog{}).Error; err != nil {
		return err
	}
	return tx.Model(&model.EventState{}).Where("id = ? AND floor_seq < ?", 1, through).Update("floor_seq", through).Error
}

// PruneEvents applies retention cleanup on a background schedule (never inline during append).
func (s *Store) PruneEvents(ctx context.Context, now time.Time) error {
	return s.eventStateTx(ctx, func(tx *gorm.DB, state model.EventState) error {
		return pruneEvents(tx, now.Add(-7*24*time.Hour), max(0, state.TailSeq-EventRetentionCount))
	})
}

var terminalEventExecutionStatuses = []string{
	"succeeded",
	"failed",
	"canceled",
	"rejected",
	"not_admitted",
	"coalesced",
	"interrupted",
	"not_matched",
}

// PruneEventExecutions deletes only terminal event_executions rows at or below the event retention floor.
// Pending, running, deferred, retrying, and run_failed rows are never deleted.
func (s *Store) PruneEventExecutions(ctx context.Context, _ time.Time) (int64, error) {
	var removed int64
	err := s.eventStateTx(ctx, func(tx *gorm.DB, state model.EventState) error {
		if state.FloorSeq <= 0 {
			return nil
		}
		res := tx.Where("sequence <= ? AND status IN ?", state.FloorSeq, terminalEventExecutionStatuses).Delete(&model.EventExecution{})
		removed = res.RowsAffected
		return res.Error
	})
	return removed, err
}

// EventDiagnosticState returns the current event retention floor and consumer scan watermark.
func (s *Store) EventDiagnosticState(ctx context.Context, _ string) (floor int64, consumerSeq int64, err error) {
	var state model.EventState
	if err := s.handle.Read().WithContext(ctx).First(&state, "id = ?", 1).Error; err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, 0, err
	}
	return state.FloorSeq, state.ConsumerSeq, nil
}

// InitializeEventConsumer ensures the single-row event_state exists idempotently.
func (s *Store) InitializeEventConsumer(ctx context.Context, _ string) error {
	return s.eventStateTx(ctx, func(_ *gorm.DB, _ model.EventState) error {
		return nil
	})
}

// NextEventsBatch performs a read-only snapshot fetch of up to limit unassigned events.
// Both event_state and event_log are read inside a single read-only snapshot transaction
// (REPEATABLE READ READ ONLY on PostgreSQL, deferred read snapshot on SQLite WAL) so concurrent
// PruneEvents can never slip between the two queries and silently drop an unrecorded gap.
// When idle (no new events and no retention gap), it executes ZERO write transactions.
// Only when floor_seq > consumer_seq does it enter a write transaction to record an explicit event_gap and advance consumer_seq.
func (s *Store) NextEventsBatch(ctx context.Context, limit int) ([]model.EventLog, int64, error) {
	if limit <= 0 {
		limit = 200
	}
	var txOpts []*sql.TxOptions
	if s.handle.Backend() == database.PostgreSQL {
		txOpts = []*sql.TxOptions{{Isolation: sql.LevelRepeatableRead, ReadOnly: true}}
	}
	for range 2 {
		var (
			state   model.EventState
			rows    []model.EventLog
			missing bool
			needGap bool
		)
		err := s.handle.Read().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := tx.First(&state, "id = ?", 1).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					missing = true
					return nil
				}
				return err
			}
			if state.FloorSeq > state.ConsumerSeq {
				needGap = true
				return nil
			}
			if state.TailSeq <= state.ConsumerSeq {
				return nil
			}
			return tx.Where("sequence > ? AND sequence <= ?", state.ConsumerSeq, state.TailSeq).
				Order("sequence ASC").
				Limit(limit).
				Find(&rows).Error
		}, txOpts...)
		if err != nil {
			return nil, 0, err
		}
		if missing {
			return nil, 0, nil
		}
		if needGap {
			if err := s.eventStateTx(ctx, func(tx *gorm.DB, locked model.EventState) error {
				if locked.FloorSeq > locked.ConsumerSeq {
					if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&model.EventGap{
						Consumer: "tasks",
						After:    locked.ConsumerSeq,
						Through:  locked.FloorSeq,
					}).Error; err != nil {
						return err
					}
					if err := tx.Model(&model.EventState{}).Where("id = ?", 1).Update("consumer_seq", locked.FloorSeq).Error; err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				return nil, 0, err
			}
			continue
		}
		return rows, state.ConsumerSeq, nil
	}
	return nil, 0, nil
}

// NextEvent returns the next unassigned reference using NextEventsBatch.
func (s *Store) NextEvent(ctx context.Context, _ string) (*model.EventLog, error) {
	rows, _, err := s.NextEventsBatch(ctx, 1)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return &rows[0], nil
}

type execSerialKey struct {
	automationID base.TaskID
	channelID    base.ChannelID
	sessionID    string
}

func executionEventTime(row model.EventExecution) time.Time {
	if row.Type == model.MessageCreated && !row.Input.IsSQLNull() {
		if in, err := row.Input.Decode[model.MessageInput](); err == nil && !in.Time.IsZero() {
			return sqltype.NormalizeTime(in.Time)
		}
	}
	if row.WindowStart != nil && !row.WindowStart.IsZero() {
		return sqltype.NormalizeTime(*row.WindowStart)
	}
	return time.Time{}
}

func minNonZeroExecTime(a, b time.Time) time.Time {
	if a.IsZero() {
		return b
	}
	if b.IsZero() {
		return a
	}
	if b.Before(a) {
		return b
	}
	return a
}

// compareEventCursor orders (aTime, aID) vs (bTime, bID): returns +1 if a > b, -1 if a < b, 0 if equal.
func compareEventCursor(aTime time.Time, aID string, bTime time.Time, bID string) int {
	aZero, bZero := aTime.IsZero(), bTime.IsZero()
	if aZero && bZero {
		return cmp.Compare(aID, bID)
	}
	if aZero {
		return -1
	}
	if bZero {
		return 1
	}
	aNorm, bNorm := sqltype.NormalizeTime(aTime), sqltype.NormalizeTime(bTime)
	if !aNorm.Equal(bNorm) {
		if aNorm.After(bNorm) {
			return 1
		}
		return -1
	}
	return cmp.Compare(aID, bID)
}

// AssignEventsBatch atomically validates, coalesces, and commits all outcomes for [batchStartSeq+1 .. batchEndSeq]
// and advances event_state.consumer_seq to batchEndSeq in a single transaction.
// Enforces the global lock order: event_state -> bots (SHARE, sorted) -> automations (UPDATE, sorted) -> event_executions.
// Returns the committed rows, previously-pending EventIDs coalesced across batches, and any existing winning rows
// whose window_start was extended or that won over incoming rows (so online slots can sync or re-wake).
func (s *Store) AssignEventsBatch(ctx context.Context, batchStartSeq, batchEndSeq int64, rows []model.EventExecution) ([]model.EventExecution, []string, []model.EventExecution, error) {
	if batchEndSeq < batchStartSeq {
		return nil, nil, nil, errors.ErrInvalidArgument
	}
	out := slices.Clone(rows)
	var coalescedOldEventIDs []string
	var updatedWinners []model.EventExecution
	stale := false
	err := s.eventStateTx(ctx, func(tx *gorm.DB, state model.EventState) error {
		if batchEndSeq <= state.ConsumerSeq {
			stale = true
			return nil
		}
		if state.ConsumerSeq != batchStartSeq {
			return errors.ErrConflict
		}
		if batchEndSeq > state.TailSeq {
			return errors.ErrConflict
		}
		if len(out) == 0 {
			return tx.Model(&model.EventState{}).Where("id = ?", 1).Update("consumer_seq", batchEndSeq).Error
		}
		now := sqltype.NormalizeTime(time.Now())

		// Collect unique automation IDs and bot IDs for queued rows so we lock in canonical global order.
		var autoIDs []base.TaskID
		var botIDs []base.BotID
		for i := range out {
			row := &out[i]
			if row.Sequence <= batchStartSeq || row.Sequence > batchEndSeq {
				return errors.ErrInvalidArgument
			}
			row.UpdatedAt = now
			if row.Status == "queued" {
				autoIDs = append(autoIDs, row.AutomationID)
				if row.BotID != "" {
					botIDs = append(botIDs, base.BotID(row.BotID))
				}
			}
		}
		slices.Sort(autoIDs)
		autoIDs = slices.Compact(autoIDs)

		if len(autoIDs) > 0 {
			var hints []model.Automation
			if err := tx.Select("id", "bot_id").Where("id IN ?", autoIDs).Find(&hints).Error; err != nil {
				return err
			}
			for _, h := range hints {
				if h.BotID != "" {
					botIDs = append(botIDs, h.BotID)
				}
			}
		}
		slices.Sort(botIDs)
		botIDs = slices.Compact(botIDs)

		botMap := make(map[base.BotID]model.Bot, len(botIDs))
		if len(botIDs) > 0 {
			var lockedBots []model.Bot
			if err := tx.Select("id", "enabled", "suspended", "stop_epoch").
				Clauses(clause.Locking{Strength: "SHARE"}).
				Where("id IN ?", botIDs).
				Order("id ASC").
				Find(&lockedBots).Error; err != nil {
				return err
			}
			for _, b := range lockedBots {
				botMap[b.ID] = b
			}
		}

		autoMap := make(map[base.TaskID]model.Automation, len(autoIDs))
		var ownerPlugins []string
		if len(autoIDs) > 0 {
			var lockedAutos []model.Automation
			if err := tx.Select("id", "enabled", "suspended", "bot_id", "owner_plugin").
				Clauses(clause.Locking{Strength: "UPDATE"}).
				Where("id IN ?", autoIDs).
				Order("id ASC").
				Find(&lockedAutos).Error; err != nil {
				return err
			}
			for _, a := range lockedAutos {
				autoMap[a.ID] = a
				if a.OwnerPlugin != "" {
					ownerPlugins = append(ownerPlugins, a.OwnerPlugin)
				}
			}
		}
		slices.Sort(ownerPlugins)
		ownerPlugins = slices.Compact(ownerPlugins)
		pluginEnabled := make(map[string]bool, len(ownerPlugins))
		if len(ownerPlugins) > 0 {
			var pkgs []model.PluginPackage
			if err := tx.Select("name", "enabled").Where("name IN ?", ownerPlugins).Find(&pkgs).Error; err != nil {
				return err
			}
			for _, p := range pkgs {
				pluginEnabled[p.Name] = p.Enabled
			}
		}

		sessionStates := make(map[execSerialKey]bool)
		latestQueuedIdx := make(map[execSerialKey]int)
		coalescedIndices := make(map[execSerialKey][]int)
		minWindowStart := make(map[execSerialKey]time.Time)
		rowTimes := make([]time.Time, len(out))
		fifoCounts := make(map[execSerialKey]int64)
		fifoLoaded := make(map[execSerialKey]bool)

		for i := range out {
			row := &out[i]
			if row.Status != "queued" {
				continue
			}
			owner, exists := autoMap[row.AutomationID]
			if !exists || !owner.Enabled || owner.Suspended {
				row.Status, row.Reason = "rejected", "automation_unavailable"
				continue
			}
			if owner.OwnerPlugin != "" && !pluginEnabled[owner.OwnerPlugin] {
				row.Status, row.Reason = "rejected", "automation_unavailable"
				continue
			}
			if owner.BotID != "" {
				b, botExists := botMap[owner.BotID]
				if !botExists || !b.Enabled || b.Suspended || row.BotID != string(owner.BotID) || row.BotStopEpoch != b.StopEpoch {
					row.Status, row.Reason = "rejected", "automation_unavailable"
					continue
				}
			} else if row.BotID != "" {
				row.Status, row.Reason = "rejected", "automation_unavailable"
				continue
			}

			key := execSerialKey{automationID: row.AutomationID, channelID: row.ChannelID, sessionID: row.SessionID}
			sessionStates[key] = true

			if row.Coalesce == "none" {
				if !fifoLoaded[key] {
					var count int64
					if err := tx.Model(&model.EventExecution{}).
						Where("automation_id = ? AND channel_id = ? AND session_id = ? AND status IN ?", row.AutomationID, row.ChannelID, row.SessionID, []string{"queued", "deferred", "retrying", "run_failed"}).
						Count(&count).Error; err != nil {
						return err
					}
					fifoCounts[key] = count
					fifoLoaded[key] = true
				}
				if fifoCounts[key] >= EventQueueLimit {
					row.Status, row.Reason = "rejected", "queue_full"
					continue
				}
				fifoCounts[key]++
			} else {
				rowTime := executionEventTime(*row)
				rowTimes[i] = rowTime
				wsCandidate := rowTime
				if row.WindowStart != nil && !row.WindowStart.IsZero() {
					wsCandidate = minNonZeroExecTime(wsCandidate, sqltype.NormalizeTime(*row.WindowStart))
				}
				minWindowStart[key] = minNonZeroExecTime(minWindowStart[key], wsCandidate)

				if prevIdx, hasPrev := latestQueuedIdx[key]; hasPrev {
					if row.Type == model.MessageCreated && compareEventCursor(rowTime, row.MessageID, rowTimes[prevIdx], out[prevIdx].MessageID) < 0 {
						row.Status = "coalesced"
						coalescedIndices[key] = append(coalescedIndices[key], i)
					} else {
						out[prevIdx].Status = "coalesced"
						coalescedIndices[key] = append(coalescedIndices[key], prevIdx)
						latestQueuedIdx[key] = i
					}
				} else {
					latestQueuedIdx[key] = i
				}
			}
		}

		if len(sessionStates) > 0 {
			states := make([]model.AutomationSessionState, 0, len(sessionStates))
			for key := range sessionStates {
				states = append(states, model.AutomationSessionState{
					AutomationID: key.automationID,
					ChannelID:    key.channelID,
					SessionID:    key.sessionID,
					UpdatedAt:    now,
				})
			}
			if err := tx.Clauses(clause.OnConflict{DoNothing: true}).CreateInBatches(&states, 500).Error; err != nil {
				return err
			}
		}

		for key, idx := range latestQueuedIdx {
			var existing []model.EventExecution
			if err := tx.Where("automation_id = ? AND channel_id = ? AND session_id = ? AND status IN ?", key.automationID, key.channelID, key.sessionID, []string{"queued", "deferred", "retrying", "run_failed"}).
				Order("sequence ASC").
				Find(&existing).Error; err != nil {
				return err
			}

			winStart := minWindowStart[key]
			var bestExisting *model.EventExecution
			for i := range existing {
				ex := &existing[i]
				exTime := executionEventTime(*ex)
				if ex.WindowStart != nil && !ex.WindowStart.IsZero() {
					winStart = minNonZeroExecTime(winStart, sqltype.NormalizeTime(*ex.WindowStart))
				}
				winStart = minNonZeroExecTime(winStart, exTime)
				if out[idx].Type == model.MessageCreated && ex.Type == model.MessageCreated {
					if bestExisting == nil || compareEventCursor(exTime, ex.MessageID, executionEventTime(*bestExisting), bestExisting.MessageID) >= 0 {
						bestExisting = ex
					}
				}
			}

			if bestExisting != nil && compareEventCursor(executionEventTime(*bestExisting), bestExisting.MessageID, rowTimes[idx], out[idx].MessageID) > 0 {
				winnerSeq := bestExisting.Sequence
				out[idx].Status = "coalesced"
				out[idx].CoalescedToSeq = winnerSeq
				for _, cIdx := range coalescedIndices[key] {
					out[cIdx].CoalescedToSeq = winnerSeq
				}
				if !winStart.IsZero() && (bestExisting.WindowStart == nil || winStart.Before(sqltype.NormalizeTime(*bestExisting.WindowStart))) {
					if err := tx.Model(&model.EventExecution{}).
						Where("sequence = ? AND automation_id = ?", bestExisting.Sequence, bestExisting.AutomationID).
						Updates(map[string]any{"window_start": winStart, "updated_at": now}).Error; err != nil {
						return err
					}
					ws := winStart
					bestExisting.WindowStart = &ws
					bestExisting.UpdatedAt = now
				}
				updatedWinners = append(updatedWinners, *bestExisting)
				for _, ex := range existing {
					if ex.Sequence == winnerSeq {
						continue
					}
					if ex.EventID != "" {
						coalescedOldEventIDs = append(coalescedOldEventIDs, ex.EventID)
					}
				}
				if len(existing) > 1 {
					if err := tx.Model(&model.EventExecution{}).
						Where("automation_id = ? AND channel_id = ? AND session_id = ? AND sequence <> ? AND status IN ?", key.automationID, key.channelID, key.sessionID, winnerSeq, []string{"queued", "deferred", "retrying", "run_failed"}).
						Updates(map[string]any{
							"status":           "coalesced",
							"coalesced_to_seq": winnerSeq,
							"updated_at":       now,
						}).Error; err != nil {
						return err
					}
				}
				continue
			}

			winnerSeq := out[idx].Sequence
			if !winStart.IsZero() {
				ws := winStart
				out[idx].WindowStart = &ws
			}
			for _, cIdx := range coalescedIndices[key] {
				out[cIdx].CoalescedToSeq = winnerSeq
			}
			if len(existing) > 0 {
				for _, ex := range existing {
					if ex.EventID != "" {
						coalescedOldEventIDs = append(coalescedOldEventIDs, ex.EventID)
					}
				}
				if err := tx.Model(&model.EventExecution{}).
					Where("automation_id = ? AND channel_id = ? AND session_id = ? AND status IN ?", key.automationID, key.channelID, key.sessionID, []string{"queued", "deferred", "retrying", "run_failed"}).
					Updates(map[string]any{
						"status":           "coalesced",
						"coalesced_to_seq": winnerSeq,
						"updated_at":       now,
					}).Error; err != nil {
					return err
				}
			}
		}

		if err := tx.CreateInBatches(&out, 500).Error; err != nil {
			return err
		}
		return tx.Model(&model.EventState{}).Where("id = ?", 1).Update("consumer_seq", batchEndSeq).Error
	})
	if err != nil {
		return nil, nil, nil, err
	}
	if stale {
		return nil, nil, nil, nil
	}
	return out, coalescedOldEventIDs, updatedWinners, nil
}

// AssignEvent commits outcomes for a single sequence and mutates rows in place with final decisions.
func (s *Store) AssignEvent(ctx context.Context, _ string, seq int64, rows []model.EventExecution) error {
	_, startSeq, err := s.EventDiagnosticState(ctx, "tasks")
	if err != nil {
		return err
	}
	if seq <= startSeq {
		return nil
	}
	updated, _, _, err := s.AssignEventsBatch(ctx, startSeq, seq, rows)
	if err != nil {
		return err
	}
	copy(rows, updated)
	return nil
}

func (s *Store) CountEventAdmissions(ctx context.Context, channelID base.ChannelID) (int64, error) {
	return gorm.G[model.EventLog](s.handle.Read()).Where("channel_id = ?", channelID).Count(ctx, "*")
}

// RecoverEventExecutions marks any running executions as interrupted/unknown_outcome and returns their distinct EventIDs.
func (s *Store) RecoverEventExecutions(ctx context.Context) ([]string, error) {
	var eventIDs []string
	err := s.eventStateTx(ctx, func(tx *gorm.DB, _ model.EventState) error {
		if err := tx.Model(&model.EventExecution{}).
			Where("status = ? AND event_id <> ''", "running").
			Distinct("event_id").
			Pluck("event_id", &eventIDs).Error; err != nil {
			return err
		}
		return tx.Model(&model.EventExecution{}).
			Where("status = ?", "running").
			Updates(map[string]any{"status": "interrupted", "reason": "unknown_outcome", "updated_at": sqltype.NormalizeTime(time.Now())}).Error
	})
	return eventIDs, err
}

// PendingEventExecutions includes known failures and decisions eligible on restart, preserving retry behavior.
func (s *Store) PendingEventExecutions(ctx context.Context) ([]model.EventExecution, error) {
	return gorm.G[model.EventExecution](s.handle.Read()).Where("status IN ?", []string{"queued", "deferred", "retrying", "run_failed"}).Order("sequence, automation_id").Find(ctx)
}

// StartEventAttempt durably records intent before any invocation. Coalesced work cannot start.
func (s *Store) StartEventAttempt(ctx context.Context, seq int64, id base.TaskID) (bool, error) {
	err := s.eventStateTx(ctx, func(tx *gorm.DB, _ model.EventState) error {
		_, err := startEventAttempt(tx, seq, id, "")
		return err
	})
	if errors.Is(err, ErrAttemptUnavailable) {
		return false, nil
	}
	return err == nil, err
}

var ErrAttemptUnavailable = errors.Define("event.attempt_unavailable", errors.Conflict, "Message attempt is no longer ready", "Read the current event outcome.")

func startEventAttempt(tx *gorm.DB, seq int64, id base.TaskID, runID base.RunID) (*time.Time, error) {
	var row model.EventExecution
	if err := tx.First(&row, "sequence = ? AND automation_id = ?", seq, id).Error; err != nil {
		return nil, err
	}
	switch row.Status {
	case "queued", "deferred", "retrying", "run_failed":
	default:
		return nil, ErrAttemptUnavailable
	}
	var busy int64
	key := tx.Model(&model.EventExecution{}).Where("automation_id = ? AND channel_id = ? AND session_id = ?", row.AutomationID, row.ChannelID, row.SessionID)
	if err := key.Where("status = ?", "running").Count(&busy).Error; err != nil {
		return nil, err
	}
	if busy > 0 {
		return nil, ErrAttemptUnavailable
	}
	if row.Coalesce == "none" {
		if err := tx.Model(&model.EventExecution{}).Where("automation_id = ? AND channel_id = ? AND session_id = ? AND sequence < ?", row.AutomationID, row.ChannelID, row.SessionID, row.Sequence).Where("status IN ?", []string{"queued", "deferred", "retrying", "run_failed"}).Count(&busy).Error; err != nil {
			return nil, err
		}
		if busy > 0 {
			return nil, ErrAttemptUnavailable
		}
	}
	attempts, err := row.Attempts.Decode[[]model.EventAttempt]()
	if err != nil {
		return nil, err
	}
	attempts = append(attempts, model.EventAttempt{RunID: runID, StartedAt: sqltype.NormalizeTime(time.Now())})
	raw, err := sqltype.EncodeJSON(attempts)
	if err != nil {
		return nil, err
	}
	res := tx.Model(&model.EventExecution{}).
		Where("sequence = ? AND automation_id = ? AND status IN ?", seq, id, []string{"queued", "deferred", "retrying", "run_failed"}).
		Updates(map[string]any{"status": "running", "attempts": raw, "updated_at": sqltype.NormalizeTime(time.Now())})
	if res.Error != nil {
		return nil, res.Error
	}
	if res.RowsAffected == 0 {
		return nil, ErrAttemptUnavailable
	}
	return row.WindowStart, nil
}

// FinishEventAttempt records a known result; terminal and pending newer events are never overwritten.
func (s *Store) FinishEventAttempt(ctx context.Context, seq int64, id base.TaskID, status, reason string, result model.EventAttempt) error {
	return s.eventStateTx(ctx, func(tx *gorm.DB, _ model.EventState) error {
		var row model.EventExecution
		if err := tx.First(&row, "sequence = ? AND automation_id = ?", seq, id).Error; err != nil {
			return err
		}
		if slices.Contains(terminalEventExecutionStatuses, row.Status) {
			return nil
		}
		attempts, err := row.Attempts.Decode[[]model.EventAttempt]()
		if err != nil {
			return err
		}
		now := sqltype.NormalizeTime(time.Now())
		if len(attempts) > 0 && attempts[len(attempts)-1].FinishedAt.IsZero() {
			a := &attempts[len(attempts)-1]
			a.FinishedAt = now
			a.Outcome = cmp.Or(result.Outcome, status)
			if status == "retrying" && result.Outcome == "" {
				a.Outcome = "run_failed"
			}
			a.RunID = cmp.Or(result.RunID, a.RunID)
		}
		updates := map[string]any{"status": status, "reason": reason, "updated_at": now}
		if row.Coalesce != "none" && (status == "retrying" || status == "run_failed" || status == "deferred" || status == "queued") {
			var newerSeq int64
			if err := tx.Model(&model.EventExecution{}).
				Select("COALESCE(MAX(sequence), 0)").
				Where("automation_id = ? AND channel_id = ? AND session_id = ? AND sequence > ? AND status IN ?", row.AutomationID, row.ChannelID, row.SessionID, row.Sequence, []string{"queued", "running", "deferred", "retrying", "run_failed", "succeeded"}).
				Scan(&newerSeq).Error; err != nil {
				return err
			}
			if newerSeq > 0 {
				updates["status"] = "coalesced"
				updates["coalesced_to_seq"] = newerSeq
			}
		}
		raw, err := sqltype.EncodeJSON(attempts)
		if err != nil {
			return err
		}
		updates["attempts"] = raw
		return tx.Model(&model.EventExecution{}).
			Where("sequence = ? AND automation_id = ? AND status NOT IN ?", seq, id, terminalEventExecutionStatuses).
			Updates(updates).Error
	})
}

// ListEventAdmissions pages retained references by commit sequence.
func (s *Store) ListEventAdmissions(ctx context.Context, channelID base.ChannelID, page model.Page) ([]model.EventLog, error) {
	limit, err := page.PageSize()
	if err != nil {
		return nil, err
	}
	return database.ReadKeyPage[model.EventLog](s.handle.Read().WithContext(ctx).Where("channel_id = ?", channelID), "sequence", page.After, page.Before, limit)
}

// EventExecutionResults remains readable after log retention removes the reference.
func (s *Store) EventExecutionResults(ctx context.Context, channelID base.ChannelID, seq int64) ([]model.EventExecution, error) {
	return gorm.G[model.EventExecution](s.handle.Read()).Where("channel_id = ? AND sequence = ?", channelID, seq).Order("automation_id").Find(ctx)
}

// ListEventGaps pages the durable consumer gap receipts.
func (s *Store) ListEventGaps(ctx context.Context, page model.Page) ([]model.EventGap, error) {
	limit, err := page.PageSize()
	if err != nil {
		return nil, err
	}
	return database.ReadKeyPage[model.EventGap](s.handle.Read().WithContext(ctx).Where("consumer = ?", "tasks"), "through", page.After, page.Before, limit)
}

// EventExecutionPending rechecks that a prepared input has not been superseded before work starts.
func (s *Store) EventExecutionPending(ctx context.Context, seq int64, id base.TaskID) (bool, error) {
	pending, _, err := s.EventExecutionPendingWindow(ctx, seq, id)
	return pending, err
}

// EventExecutionPendingWindow rechecks that a prepared input is still pending and returns its latest persisted window_start.
func (s *Store) EventExecutionPendingWindow(ctx context.Context, seq int64, id base.TaskID) (bool, *time.Time, error) {
	row, err := gorm.G[model.EventExecution](s.handle.Read()).
		Select("status", "window_start").
		Where("sequence = ? AND automation_id = ?", seq, id).
		First(ctx)
	if err != nil {
		return false, nil, lookupError(err)
	}
	switch row.Status {
	case "queued", "deferred", "retrying", "run_failed":
		return true, row.WindowStart, nil
	}
	return false, nil, nil
}

// PluginEventListOptions filters event_log for morning.events.list cursor queries (excluding message.created).
type PluginEventListOptions struct {
	Types           []string
	ChannelID       base.ChannelID
	OnlyChannelless bool
	AfterSeq        int64
	Limit           int
}

// ListEventsForPlugin queries event_log ordered by ascending sequence, excluding message.created.
func (s *Store) ListEventsForPlugin(ctx context.Context, opts PluginEventListOptions) ([]model.EventLog, error) {
	rows := []model.EventLog{}
	q := s.handle.Read().WithContext(ctx).Where("type <> ?", model.MessageCreated)
	if opts.AfterSeq > 0 {
		q = q.Where("sequence > ?", opts.AfterSeq)
	}
	if len(opts.Types) > 0 {
		q = q.Where("type IN ?", opts.Types)
	}
	if opts.ChannelID != "" {
		q = q.Where("channel_id = ?", opts.ChannelID)
	} else if opts.OnlyChannelless {
		q = q.Where("channel_id = ''")
	}
	q = q.Order("sequence ASC")
	if opts.Limit > 0 {
		q = q.Limit(opts.Limit)
	}
	err := q.Find(&rows).Error
	return rows, err
}

// ListRecentPluginEvents returns recent plugin.<pkg>.* events in descending sequence order for admin diagnostics.
func (s *Store) ListRecentPluginEvents(ctx context.Context, pkg string, limit int) ([]model.EventLog, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	prefix := "plugin." + pkg + "."
	rows := []model.EventLog{}
	q := s.handle.Read().WithContext(ctx).
		Where("substr(type, 1, ?) = ?", len(prefix), prefix).
		Order("sequence DESC").
		Limit(limit)
	err := q.Find(&rows).Error
	return rows, err
}
