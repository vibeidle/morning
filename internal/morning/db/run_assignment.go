package db

import (
	"context"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	workflowdb "github.com/vibeidle/morning/internal/workflow/db"
	execution "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

type BindDestinations func(context.Context, *WorkspaceTx, *model.RunConfig) error

// ImmediateTx exposes atomic state mutations that must commit or roll back with an immediate Run claim.
type ImmediateTx struct{ tx *gorm.DB }

// ImmediateHook runs inside the AdmitImmediate database transaction before commit.
type ImmediateHook func(context.Context, *ImmediateTx) error

// ConsumeOnceSchedule disables a due once automation inside the Run admission transaction.
func (t *ImmediateTx) ConsumeOnceSchedule(id base.TaskID, cutoff time.Time) error {
	var current model.Automation
	if err := lookupError(t.tx.First(&current, "id = ?", id).Error); err != nil {
		return err
	}
	effective, _, err := isAutomationEffectivelyEnabledTx(t.tx, current)
	if err != nil {
		return err
	}
	if current.Trigger != "once" || !effective || current.NextRunAt.IsZero() || current.NextRunAt.After(cutoff) {
		return errors.ErrConflict.New("Once schedule is no longer due")
	}
	return updateAutomationTx(t.tx, id, map[string]any{"enabled": false, "next_run_at": time.Time{}, "schedule_error": "", "once_consumed_at": sqltype.NormalizeTime(cutoff)})
}

func (s *Store) AdmitRun(ctx context.Context, lane base.TaskID, origin string, config sqltype.JSON) (model.RunAssignment, error) {
	return s.AdmitAssignment(ctx, model.RunAssignment{ID: base.NewRunID(), AutomationID: lane, Lane: string(lane), OriginKind: origin, Config: config}, nil)
}

func lockAssignmentLane(tx *gorm.DB, lane string) error {
	if id := base.TaskID(lane); id.Validate() == nil {
		var rule model.Automation
		return lookupError(tx.Select("id").Clauses(clause.Locking{Strength: "UPDATE"}).First(&rule, "id = ?", id).Error)
	}
	if tx.Dialector.Name() == "postgres" {
		return tx.Exec("SELECT pg_advisory_xact_lock(hashtextextended(?, 0))", lane).Error
	}
	return nil
}

func assignmentByRequest(tx *gorm.DB, subject, key, digest string) (model.RunAssignment, error) {
	var row model.RunAssignment
	err := tx.Where("subject = ? AND request_key = ?", subject, key).First(&row).Error
	if err == nil && row.InputDigest != digest {
		return row, errors.ErrConflict.New("This request key was accepted with different input")
	}
	return row, lookupError(err)
}

func (s *Store) AssignmentByRequest(ctx context.Context, subject, key, digest string) (model.RunAssignment, error) {
	return assignmentByRequest(s.handle.Read().WithContext(ctx), subject, key, digest)
}

func (s *Store) AdmitAssignment(ctx context.Context, row model.RunAssignment, bind BindDestinations) (model.RunAssignment, error) {
	row.Status, row.AdmittedAt = "queued", sqltype.NormalizeTime(time.Now())
	return s.insertAssignment(ctx, row, bind, false, false, nil)
}

// AdmitExclusiveAssignment serializes on row.Lane inside the DB transaction and rejects admission with ErrConflict
// if any queued, claimed, or running assignment already occupies that lane.
func (s *Store) AdmitExclusiveAssignment(ctx context.Context, row model.RunAssignment, bind BindDestinations) (model.RunAssignment, error) {
	row.Status, row.AdmittedAt = "queued", sqltype.NormalizeTime(time.Now())
	return s.insertAssignment(ctx, row, bind, false, true, nil)
}

func (s *Store) AdmitImmediate(ctx context.Context, row model.RunAssignment, bind BindDestinations, hooks ...ImmediateHook) (model.RunAssignment, error) {
	row.Status, row.AdmittedAt = "claimed", sqltype.NormalizeTime(time.Now())
	row.ClaimedAt = row.AdmittedAt
	return s.insertAssignment(ctx, row, bind, true, false, hooks)
}

func (s *Store) insertAssignment(ctx context.Context, row model.RunAssignment, bind BindDestinations, immediate, exclusive bool, hooks []ImmediateHook) (model.RunAssignment, error) {
	admit := func(tx *gorm.DB) error {
		var cfg model.RunConfig
		var err error
		decoded := false
		if bind != nil || immediate || row.RequestKey != "" || row.OriginKind == model.RunOriginChat {
			cfg, err = row.Config.Decode[model.RunConfig]()
			if err != nil {
				return err
			}
			decoded = true
		} else if !row.Config.IsSQLNull() {
			if parsed, decodeErr := row.Config.Decode[model.RunConfig](); decodeErr == nil {
				cfg = parsed
				decoded = true
			}
		}
		if immediate && cfg.EventSequence != 0 {
			if err := tx.Model(&model.EventState{}).Where("id = ?", 1).UpdateColumn("tail_seq", gorm.Expr("tail_seq")).Error; err != nil {
				return err
			}
		}
		if row.BotID != "" {
			if err := verifyBotActiveTx(tx, base.BotID(row.BotID), row.BotStopEpoch); err != nil {
				return err
			}
		}
		if err := lockAssignmentLane(tx, row.Lane); err != nil {
			return err
		}
		if row.AutomationID != "" {
			var owner model.Automation
			if ownerErr := tx.Select("id", "bot_id").First(&owner, "id = ?", row.AutomationID).Error; ownerErr == nil {
				if owner.BotID != "" && string(owner.BotID) != row.BotID {
					return errors.ErrConflict.New("Bot binding changed or unavailable")
				}
			}
		}
		if exclusive {
			var active int64
			if err := tx.Model(&model.RunAssignment{}).Where("lane = ? AND status IN ?", row.Lane, []string{"queued", "claimed", "running"}).Count(&active).Error; err != nil {
				return err
			}
			if active > 0 {
				return errors.ErrConflict.New("Agent session already has an active run")
			}
		}
		if row.RequestKey != "" {
			stored, err := assignmentByRequest(tx, row.Subject, row.RequestKey, row.InputDigest)
			if err == nil {
				row = stored
				return nil
			}
			if !errors.Is(err, errors.ErrNotFound) {
				return err
			}
			if cfg.Plugin == nil || bind == nil {
				return errors.ErrInvalidArgument.New("Missing accepted function")
			}
		}
		if immediate && cfg.EventSequence != 0 {
			persistedWindowStart, err := startEventAttempt(tx, cfg.EventSequence, row.AutomationID, row.ID)
			if err != nil {
				return err
			}
			if persistedWindowStart != nil && !persistedWindowStart.IsZero() && cfg.Invocation != nil && cfg.Invocation.MaterialWindow != nil && cfg.Invocation.MaterialWindow.AfterMsgID == "" {
				ws := sqltype.NormalizeTime(*persistedWindowStart)
				if cfg.Invocation.MaterialWindow.Start.IsZero() || ws.Before(cfg.Invocation.MaterialWindow.Start) {
					cfg.Invocation.MaterialWindow.Start = ws
					if cfg.Invocation.MaterialWindow.End.Before(ws) {
						cfg.Invocation.MaterialWindow.End = ws
					}
					if len(cfg.Invocation.Sources) > 0 && cfg.Invocation.Sources[0].Window != nil {
						cp := *cfg.Invocation.MaterialWindow
						cfg.Invocation.Sources[0].Window = &cp
					}
					row.Config, err = sqltype.EncodeJSON(cfg)
					if err != nil {
						return err
					}
				}
			}
		}
		if bind != nil {
			if err := bind(ctx, &WorkspaceTx{tx: tx}, &cfg); err != nil {
				return err
			}
			row.Config, err = sqltype.EncodeJSON(cfg)
			if err != nil {
				return err
			}
		}
		if row.PriorityClass == "" {
			row.PriorityClass = model.PriorityForeground
		}
		if row.Title == "" && decoded {
			row.Title = model.RunTitleFromConfig(string(row.AutomationID), row.OriginKind, cfg)
		}
		if row.RunKind == "" {
			row.RunKind = model.ClassifyRunKind(row.RunKind, row.BotID, string(row.AutomationID), cfg)
		}
		if row.SearchText == "" {
			row.SearchText = buildInitialAssignmentSearchTextTx(tx, row, cfg, decoded)
		} else {
			row.SearchText = model.AssembleRunSearchText(row.SearchText)
		}
		if immediate {
			if err := tx.Create(&row).Error; err != nil {
				return err
			}
			if decoded {
				if err := upsertRunContentRefsTx(tx, row.ID, cfg, row.AdmittedAt); err != nil {
					return err
				}
			}
			for _, hook := range hooks {
				if hook == nil {
					continue
				}
				if err := hook(ctx, &ImmediateTx{tx: tx}); err != nil {
					return err
				}
			}
			return nil
		}
		waiting := tx.Model(&model.RunAssignment{}).Where("lane = ? AND status = ?", row.Lane, "queued")
		var count int64
		if err := waiting.Count(&count).Error; err != nil {
			return err
		}
		if count >= EventQueueLimit {
			var oldest model.RunAssignment
			evictErr := tx.Model(&model.RunAssignment{}).
				Where("lane = ? AND status = ? AND origin_kind <> ?", row.Lane, "queued", model.RunOriginSchedule).
				Select("sequence").
				Order("sequence").
				First(&oldest).Error
			if errors.Is(evictErr, gorm.ErrRecordNotFound) {
				return errors.ErrUnavailable.New("Automation queue is full with committed scheduled runs")
			}
			if evictErr != nil {
				return evictErr
			}
			if err := tx.Model(&oldest).Where("status = ?", "queued").Updates(assignmentEnd("evicted", "queue full")).Error; err != nil {
				return err
			}
		}
		if err := tx.Create(&row).Error; err != nil {
			return err
		}
		if decoded {
			if err := upsertRunContentRefsTx(tx, row.ID, cfg, row.AdmittedAt); err != nil {
				return err
			}
		}
		if row.OriginKind != model.RunOriginChat {
			return nil
		}
		if origin := cfg.ChatWakeOrigin(); cfg.OneOff == nil && origin.SessionID != "" {
			return tx.Create(&model.ChatRunDelivery{SessionID: origin.SessionID, RunID: row.ID, Status: "pending"}).Error
		}
		return nil
	}
	var err error
	if row.RequestKey == "" && bind == nil && !immediate {
		err = s.handle.Write().WithContext(ctx).Transaction(admit)
	} else {
		err = s.WorkspaceWrite(ctx, func(workspace *WorkspaceTx) error {
			return admit(workspace.tx)
		})
	}
	return row, err
}

func assignmentEnd(status, reason string) map[string]any {
	now := sqltype.NormalizeTime(time.Now())
	return map[string]any{"status": status, "reason": reason, "summary": workflowdb.ExtractRunSummary(status, reason, nil), "finished_at": now}
}

// QueuedLanes returns queued lanes ordered with foreground strictly ahead of background, preserving FIFO within each class.
func (s *Store) QueuedLanes(ctx context.Context) ([]string, error) {
	var lanes []string
	err := s.handle.Read().WithContext(ctx).
		Model(&model.RunAssignment{}).
		Where("status = ?", "queued").
		Group("lane").
		Order("MIN(CASE WHEN priority_class = 'background' THEN 1 ELSE 0 END), MIN(sequence)").
		Pluck("lane", &lanes).Error
	return lanes, err
}

const queuedPriorityOrder = "CASE WHEN priority_class = 'background' THEN 1 ELSE 0 END, sequence"

// NextQueuedAssignment returns the head queued assignment metadata (without config) for a lane, or ErrNotFound.
// Foreground assignments strictly precede background assignments within the same lane, matching ClaimRun.
func (s *Store) NextQueuedAssignment(ctx context.Context, lane string) (model.RunAssignment, error) {
	var row model.RunAssignment
	err := s.handle.Read().WithContext(ctx).
		Omit("config").
		Where("lane = ? AND status = ?", lane, "queued").
		Order(queuedPriorityOrder).
		First(&row).Error
	return row, lookupError(err)
}

// HasQueuedForeground reports whether any foreground run_assignment is still queued.
func (s *Store) HasQueuedForeground(ctx context.Context) (bool, error) {
	var count int64
	err := s.handle.Read().WithContext(ctx).
		Model(&model.RunAssignment{}).
		Where("status = ? AND priority_class <> ?", "queued", model.PriorityBackground).
		Count(&count).Error
	return count > 0, err
}

// EnqueueScheduledRun atomically advances next_run_at for a due cron/interval Automation, persists any
// pending_window_start entries for sources without historical watermarks, AND inserts a unique
// durable run_assignment in the same morning.db transaction. When the lane queue reaches EventQueueLimit,
// it applies backpressure without advancing next_run_at or evicting committed queued work (enqueued=false).
func (s *Store) EnqueueScheduledRun(ctx context.Context, id base.TaskID, expectedDueAt, nextRunAt time.Time, expectedStopEpoch int64, row model.RunAssignment, bind BindDestinations, pendingWindows ...PendingWindowStartEntry) (model.RunAssignment, bool, error) {
	row.Status = "queued"
	row.AdmittedAt = sqltype.NormalizeTime(time.Now())
	if row.PriorityClass == "" {
		row.PriorityClass = model.PriorityBackground
	}
	enqueued := false
	err := s.WorkspaceWrite(ctx, func(workspace *WorkspaceTx) error {
		tx := workspace.tx
		if row.BotID != "" {
			// Acquire Bot SHARE lock before Automation UPDATE lock to preserve global lock order (bots -> automations -> run_assignments).
			var lockedBot model.Bot
			if err := tx.Select("id").Clauses(clause.Locking{Strength: "SHARE"}).First(&lockedBot, "id = ?", row.BotID).Error; err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
		}
		var current model.Automation
		if err := lookupError(tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&current, "id = ?", id).Error); err != nil {
			return err
		}
		effective, currentEpoch, effErr := isAutomationEffectivelyEnabledTx(tx, current)
		if effErr != nil {
			return effErr
		}
		if !effective || (current.Trigger != "cron" && current.Trigger != "interval") {
			return nil
		}
		if current.NextRunAt.IsZero() || !sqltype.NormalizeTime(current.NextRunAt).Equal(sqltype.NormalizeTime(expectedDueAt)) {
			return nil
		}
		if current.BotID != "" && (row.BotID != string(current.BotID) || currentEpoch != expectedStopEpoch) {
			return nil
		}
		if row.RequestKey != "" {
			stored, reqErr := assignmentByRequest(tx, row.Subject, row.RequestKey, row.InputDigest)
			if reqErr == nil {
				row = stored
				enqueued = true
				return nil
			}
			if !errors.Is(reqErr, errors.ErrNotFound) {
				return reqErr
			}
		}
		waiting := tx.Model(&model.RunAssignment{}).Where("lane = ? AND status = ?", row.Lane, "queued")
		var count int64
		if err := waiting.Count(&count).Error; err != nil {
			return err
		}
		if count >= EventQueueLimit {
			return nil
		}
		if !row.DeferredScan && row.OriginKind == model.RunOriginSchedule {
			var activeCount int64
			if err := tx.Model(&model.RunAssignment{}).Where("lane = ? AND status IN ?", row.Lane, []string{"queued", "claimed"}).Count(&activeCount).Error; err != nil {
				return err
			}
			if activeCount > 0 {
				row.DeferredScan = true
				row.ScanWindowJSON = sqltype.JSON{}
			}
		}
		if err := updateAutomationTx(tx, id, map[string]any{"next_run_at": sqltype.NormalizeTime(nextRunAt), "schedule_error": ""}); err != nil {
			return err
		}
		for _, entry := range pendingWindows {
			if err := recordAutomationSessionPendingWindowStartTx(tx, id, entry.ChannelID, entry.SessionID, entry.WindowStart, row.AdmittedAt); err != nil {
				return err
			}
		}
		var cfg model.RunConfig
		decoded := false
		if !row.Config.IsSQLNull() {
			parsed, decErr := row.Config.Decode[model.RunConfig]()
			if decErr != nil {
				return decErr
			}
			cfg = parsed
			decoded = true
		}
		if bind != nil && decoded {
			if err := bind(ctx, workspace, &cfg); err != nil {
				return err
			}
			var encErr error
			row.Config, encErr = sqltype.EncodeJSON(cfg)
			if encErr != nil {
				return encErr
			}
		}
		if row.Title == "" && decoded {
			row.Title = model.RunTitleFromConfig(string(row.AutomationID), row.OriginKind, cfg)
		}
		if row.RunKind == "" {
			row.RunKind = model.ClassifyRunKind(row.RunKind, row.BotID, string(row.AutomationID), cfg)
		}
		if row.SearchText == "" {
			row.SearchText = buildInitialAssignmentSearchTextTx(tx, row, cfg, decoded)
		} else {
			row.SearchText = model.AssembleRunSearchText(row.SearchText)
		}
		if err := tx.Create(&row).Error; err != nil {
			return err
		}
		if decoded {
			if err := upsertRunContentRefsTx(tx, row.ID, cfg, row.AdmittedAt); err != nil {
				return err
			}
		}
		enqueued = true
		return nil
	})
	return row, enqueued, err
}

// HasActiveLaneAssignment reports whether any queued or claimed assignment currently occupies lane.
func (s *Store) HasActiveLaneAssignment(ctx context.Context, lane string) (bool, error) {
	var count int64
	err := s.handle.Read().WithContext(ctx).
		Model(&model.RunAssignment{}).
		Where("lane = ? AND status IN ?", lane, []string{"queued", "claimed"}).
		Count(&count).Error
	return count > 0, err
}

// DeleteDeferredEmptyAssignment atomically removes an unstarted deferred-scan placeholder assignment
// once its post-watermark probe confirms zero new messages with zero errors.
func (s *Store) DeleteDeferredEmptyAssignment(ctx context.Context, id base.RunID) (bool, error) {
	if id == "" {
		return false, nil
	}
	deleted := false
	err := s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var row model.RunAssignment
		if err := tx.Select("id", "lane", "status", "deferred_scan").Where("id = ?", id).First(&row).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil
			}
			return err
		}
		if row.Status != "queued" || !row.DeferredScan {
			return nil
		}
		if err := lockAssignmentLane(tx, row.Lane); err != nil {
			return err
		}
		res := tx.Where("id = ? AND status = ? AND deferred_scan = ?", id, "queued", true).Delete(&model.RunAssignment{})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 1 {
			if err := tx.Where("kind = ? AND source_id = ?", model.ContentRefKindRun, string(id)).Delete(&model.ContentRef{}).Error; err != nil {
				return err
			}
			deleted = true
		}
		return nil
	})
	return deleted, err
}

// CancelDeferredAssignment transitions an unstarted deferred-scan queued assignment to canceled.
func (s *Store) CancelDeferredAssignment(ctx context.Context, id base.RunID, reason string) (bool, error) {
	if id == "" {
		return false, nil
	}
	canceled := false
	err := s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var row model.RunAssignment
		if err := tx.Select("id", "lane", "status", "deferred_scan").Where("id = ?", id).First(&row).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil
			}
			return err
		}
		if row.Status != "queued" || !row.DeferredScan {
			return nil
		}
		if err := lockAssignmentLane(tx, row.Lane); err != nil {
			return err
		}
		updates := assignmentEnd("canceled", reason)
		updates["deferred_scan"] = false
		res := tx.Model(&model.RunAssignment{}).Where("id = ? AND status = ? AND deferred_scan = ?", id, "queued", true).Updates(updates)
		if res.Error != nil {
			return res.Error
		}
		canceled = res.RowsAffected == 1
		return nil
	})
	return canceled, err
}

// MaterializeDeferredAssignment atomically freezes config and scan_window_json onto a queued deferred-scan
// assignment after its incremental probe confirms new messages against the latest committed watermarks,
// and persists any pending_window_start entries in the same transaction.
func (s *Store) MaterializeDeferredAssignment(ctx context.Context, id base.RunID, cfgRaw, scanWindowRaw sqltype.JSON, bind BindDestinations, pendingWindows ...PendingWindowStartEntry) (bool, error) {
	if id == "" {
		return false, nil
	}
	materialized := false
	err := s.WorkspaceWrite(ctx, func(workspace *WorkspaceTx) error {
		tx := workspace.tx
		var meta model.RunAssignment
		if err := tx.Select("id", "lane", "bot_id", "automation_id", "origin_kind", "status", "deferred_scan", "admitted_at").Where("id = ?", id).First(&meta).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil
			}
			return err
		}
		if meta.Status != "queued" || !meta.DeferredScan {
			return nil
		}
		if meta.BotID != "" {
			var b model.Bot
			if err := tx.Select("id").Clauses(clause.Locking{Strength: "SHARE"}).First(&b, "id = ?", meta.BotID).Error; err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
		}
		if err := lockAssignmentLane(tx, meta.Lane); err != nil {
			return err
		}
		var current model.RunAssignment
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", id).First(&current).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil
			}
			return err
		}
		if current.Status != "queued" || !current.DeferredScan {
			return nil
		}
		cfg, err := cfgRaw.Decode[model.RunConfig]()
		if err != nil {
			return err
		}
		if bind != nil {
			if err := bind(ctx, workspace, &cfg); err != nil {
				return err
			}
			cfgRaw, err = sqltype.EncodeJSON(cfg)
			if err != nil {
				return err
			}
		}
		current.Config = cfgRaw
		current.ScanWindowJSON = scanWindowRaw
		current.DeferredScan = false
		current.Title = model.RunTitleFromConfig(string(current.AutomationID), current.OriginKind, cfg)
		current.RunKind = model.ClassifyRunKind(current.RunKind, current.BotID, string(current.AutomationID), cfg)
		current.SearchText = buildInitialAssignmentSearchTextTx(tx, current, cfg, true)
		res := tx.Model(&model.RunAssignment{}).
			Where("id = ? AND status = ? AND deferred_scan = ?", id, "queued", true).
			Updates(map[string]any{
				"config":           current.Config,
				"scan_window_json": current.ScanWindowJSON,
				"deferred_scan":    false,
				"title":            current.Title,
				"run_kind":         current.RunKind,
				"search_text":      current.SearchText,
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 1 {
			if err := upsertRunContentRefsTx(tx, current.ID, cfg, current.AdmittedAt); err != nil {
				return err
			}
			now := sqltype.NormalizeTime(time.Now())
			for _, entry := range pendingWindows {
				if err := recordAutomationSessionPendingWindowStartTx(tx, current.AutomationID, entry.ChannelID, entry.SessionID, entry.WindowStart, now); err != nil {
					return err
				}
			}
			materialized = true
		}
		return nil
	})
	return materialized, err
}

// SkipEmptyScheduledCycle atomically advances next_run_at for a due cron/interval Automation when all polled sources
// confirmed zero new messages with zero probe errors, creating zero run_assignment rows.
func (s *Store) SkipEmptyScheduledCycle(ctx context.Context, id base.TaskID, botID base.BotID, expectedDueAt, nextRunAt time.Time, expectedStopEpoch int64) (bool, error) {
	return s.SkipScheduledCycle(ctx, id, botID, expectedDueAt, nextRunAt, expectedStopEpoch, "")
}

// SkipScheduledCycle atomically advances next_run_at for a due cron/interval Automation and records scheduleError
// without creating a RunAssignment, ensuring skipped cycles are never replayed later.
func (s *Store) SkipScheduledCycle(ctx context.Context, id base.TaskID, botID base.BotID, expectedDueAt, nextRunAt time.Time, expectedStopEpoch int64, scheduleError string) (bool, error) {
	advanced := false
	err := s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if botID != "" {
			var lockedBot model.Bot
			if err := tx.Select("id").Clauses(clause.Locking{Strength: "SHARE"}).First(&lockedBot, "id = ?", botID).Error; err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
		}
		var current model.Automation
		if err := lookupError(tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&current, "id = ?", id).Error); err != nil {
			return err
		}
		effective, currentEpoch, effErr := isAutomationEffectivelyEnabledTx(tx, current)
		if effErr != nil {
			return effErr
		}
		if !effective || (current.Trigger != "cron" && current.Trigger != "interval") {
			return nil
		}
		if current.NextRunAt.IsZero() || !sqltype.NormalizeTime(current.NextRunAt).Equal(sqltype.NormalizeTime(expectedDueAt)) {
			return nil
		}
		if current.BotID != "" && (botID != current.BotID || currentEpoch != expectedStopEpoch) {
			return nil
		}
		if err := updateAutomationTx(tx, id, map[string]any{"next_run_at": sqltype.NormalizeTime(nextRunAt), "schedule_error": scheduleError}); err != nil {
			return err
		}
		advanced = true
		return nil
	})
	return advanced, err
}

func (s *Store) ClaimRun(ctx context.Context, lane string) (model.RunAssignment, error) {
	var row model.RunAssignment
	var rejectedErr error
	err := s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Lock candidate Bot rows FOR SHARE before locking the lane Automation row to maintain global lock order (bots -> automations -> run_assignments).
		var botIDs []string
		if err := tx.Model(&model.RunAssignment{}).Where("lane = ? AND status = ? AND bot_id <> ''", lane, "queued").Distinct("bot_id").Pluck("bot_id", &botIDs).Error; err != nil {
			return err
		}
		if id := base.TaskID(lane); id.Validate() == nil {
			var owner model.Automation
			if err := tx.Select("bot_id").First(&owner, "id = ?", id).Error; err == nil && owner.BotID != "" {
				if !slices.Contains(botIDs, string(owner.BotID)) {
					botIDs = append(botIDs, string(owner.BotID))
				}
			}
		}
		slices.Sort(botIDs)
		for _, bid := range botIDs {
			var b model.Bot
			if err := tx.Select("id").Clauses(clause.Locking{Strength: "SHARE"}).First(&b, "id = ?", bid).Error; err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
		}
		if err := lockAssignmentLane(tx, lane); err != nil {
			return err
		}
		if err := tx.Where("lane = ? AND status = ?", lane, "queued").Where("NOT EXISTS (SELECT 1 FROM run_assignments WHERE lane = ? AND status = ?)", lane, "claimed").Order(queuedPriorityOrder).First(&row).Error; err != nil {
			return lookupError(err)
		}
		botInvalid := false
		if row.AutomationID != "" {
			var owner model.Automation
			if err := tx.Select("id", "bot_id").First(&owner, "id = ?", row.AutomationID).Error; err == nil {
				if owner.BotID != "" && string(owner.BotID) != row.BotID {
					botInvalid = true
				}
			}
		}
		if !botInvalid && row.BotID != "" {
			if err := verifyBotActiveTx(tx, base.BotID(row.BotID), row.BotStopEpoch); err != nil {
				if !errors.Is(err, errors.ErrConflict) {
					return err
				}
				botInvalid = true
			}
		}
		if botInvalid {
			if err := tx.Model(&row).Where("status = ?", "queued").Updates(assignmentEnd("canceled", "Bot is disabled or stopped")).Error; err != nil {
				return err
			}
			rejectedErr = errors.ErrConflict.New("Bot is disabled or stopped")
			return nil
		}
		row.Status = "claimed"
		row.ClaimedAt = sqltype.NormalizeTime(time.Now())
		update := tx.Model(&row).Where("status = ?", "queued").Updates(map[string]any{
			"status":     row.Status,
			"claimed_at": row.ClaimedAt,
		})
		if update.Error != nil {
			return update.Error
		}
		if update.RowsAffected != 1 {
			return errors.ErrNotFound
		}
		return nil
	})
	if err != nil {
		return model.RunAssignment{}, err
	}
	if rejectedErr != nil {
		return model.RunAssignment{}, rejectedErr
	}
	return row, nil
}

func (s *Store) ClaimedRuns(ctx context.Context) ([]model.RunAssignment, error) {
	return gorm.G[model.RunAssignment](s.handle.Read()).Omit("config").Where("status = ?", "claimed").Find(ctx)
}

func (s *Store) Assignment(ctx context.Context, id base.RunID) (model.RunAssignment, error) {
	row, err := gorm.G[model.RunAssignment](s.handle.Read()).Where("id = ?", id).First(ctx)
	return row, lookupError(err)
}

func (s *Store) SettleAssignment(ctx context.Context, id base.RunID, status, reason string, finished time.Time, receipt base.TraceContentID, recorded bool) error {
	return s.handle.Write().WithContext(ctx).Model(&model.RunAssignment{}).Where("id = ? AND status = ?", id, "claimed").Updates(map[string]any{"status": status, "reason": reason, "summary": workflowdb.ExtractRunSummary(status, reason, nil), "finished_at": finished, "result_content_id": receipt, "recorded": recorded}).Error
}

func (s *Store) CancelQueuedRun(ctx context.Context, id base.RunID) (bool, error) {
	var canceled bool
	err := s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		waiting := tx.Model(&model.RunAssignment{}).Where("id = ? AND status = ?", id, "queued")
		var lane string
		locked := waiting.Pluck("lane", &lane)
		if locked.Error != nil || locked.RowsAffected == 0 {
			return locked.Error
		}
		if err := lockAssignmentLane(tx, lane); err != nil {
			return err
		}
		updated := tx.Model(&model.RunAssignment{}).Where("id = ? AND status = ?", id, "queued").Updates(assignmentEnd("canceled", "Canceled by the user"))
		canceled = updated.RowsAffected == 1
		return updated.Error
	})
	return canceled && err == nil, err
}

func cancelLane(tx *gorm.DB, id base.TaskID, reason string) error {
	return tx.Model(&model.RunAssignment{}).Where("automation_id = ? AND status = ?", id, "queued").Updates(assignmentEnd("canceled", reason)).Error
}

func escapeRunLikePattern(q string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(q) + "%"
}

func buildInitialAssignmentSearchTextTx(tx *gorm.DB, row model.RunAssignment, cfg model.RunConfig, decoded bool) string {
	parts := make([]string, 0, 8)
	parts = append(parts, row.Title)
	if decoded {
		parts = append(parts, cfg.Name)
		if cfg.Plugin != nil {
			parts = append(parts, cfg.Plugin.Name)
		}
	}
	if row.BotID != "" {
		var bot struct {
			Name string
			Slug string
		}
		if err := tx.Model(&model.Bot{}).Select("name", "slug").Where("id = ?", row.BotID).First(&bot).Error; err == nil {
			parts = append(parts, bot.Name, bot.Slug)
		}
	}
	if decoded {
		approxBytes := 0
		for _, p := range parts {
			approxBytes += len(p) + 1
		}
		addSessionName := func(channelID base.ChannelID, sessionID string) {
			if channelID == "" || sessionID == "" {
				return
			}
			var grp struct {
				Remark      string
				DisplayName string
				Name        string
			}
			if err := tx.Model(&model.Group{}).Select("remark", "display_name", "name").Where("channel_id = ? AND id = ?", string(channelID), sessionID).First(&grp).Error; err == nil {
				if name := model.SessionDisplayName(grp.Remark, grp.DisplayName, grp.Name); name != "" {
					parts = append(parts, name)
					approxBytes += len(name) + 1
					return
				}
			}
			var ct struct {
				Remark      string
				DisplayName string
				Name        string
			}
			if err := tx.Model(&model.Contact{}).Select("remark", "display_name", "name").Where("channel_id = ? AND id = ?", string(channelID), sessionID).First(&ct).Error; err == nil {
				if name := model.SessionDisplayName(ct.Remark, ct.DisplayName, ct.Name); name != "" {
					parts = append(parts, name)
					approxBytes += len(name) + 1
				}
			}
		}
		if cfg.Origin.ChannelID != "" && cfg.Origin.SessionID != "" {
			addSessionName(cfg.Origin.ChannelID, cfg.Origin.SessionID)
		}
		for _, ref := range cfg.Sessions {
			if approxBytes >= model.MaxRunSearchTextBytes {
				break
			}
			addSessionName(ref.ChannelID, ref.SessionID)
		}
	}
	return model.AssembleRunSearchText(parts...)
}

func applyAssignmentFilter(query *gorm.DB, filter execution.RunFilter) (*gorm.DB, error) {
	if filter.BotID != "" {
		query = query.Where("bot_id = ?", filter.BotID)
	} else if filter.HasBotOnly {
		query = query.Where("bot_id <> ?", "")
	}
	if filter.AutomationID != "" {
		query = query.Where("automation_id = ?", filter.AutomationID)
	}
	if len(filter.AutomationIDs) > 0 {
		query = query.Where("automation_id IN ?", filter.AutomationIDs)
	}
	if len(filter.OriginKinds) > 0 {
		query = query.Where("origin_kind IN ?", filter.OriginKinds)
	}
	switch filter.Source {
	case "":
	case "automation":
		query = query.Where("automation_id <> ?", "")
	case "chat":
		query = query.Where("origin_kind = ?", model.RunOriginChat)
	case "direct":
		query = query.Where("origin_kind = ? AND automation_id = ?", model.RunOriginAPI, "")
	default:
		return nil, errors.ErrInvalidArgument.New("Invalid run source filter")
	}
	if len(filter.RunKinds) > 0 {
		query = query.Where("run_kind IN ?", filter.RunKinds)
	} else if len(filter.ExcludeRunKinds) > 0 {
		query = query.Where("run_kind NOT IN ?", filter.ExcludeRunKinds)
	}
	if q := strings.TrimSpace(filter.Query); q != "" {
		if query.Dialector != nil && query.Dialector.Name() == "postgres" {
			pat := escapeRunLikePattern(q)
			query = query.Where(`(search_text ILIKE ? ESCAPE '\' OR title ILIKE ? ESCAPE '\' OR summary ILIKE ? ESCAPE '\' OR reason ILIKE ? ESCAPE '\')`, pat, pat, pat, pat)
		} else {
			pat := escapeRunLikePattern(strings.ToLower(q))
			query = query.Where(`(LOWER(search_text) LIKE ? ESCAPE '\' OR LOWER(title) LIKE ? ESCAPE '\' OR LOWER(summary) LIKE ? ESCAPE '\' OR LOWER(reason) LIKE ? ESCAPE '\')`, pat, pat, pat, pat)
		}
	}
	return query, nil
}

func (s *Store) UnrecordedAssignments(ctx context.Context, filter execution.RunFilter, after, before string, limit int) ([]model.RunAssignment, error) {
	query := s.handle.Read().WithContext(ctx).Omit("config").Where("recorded = ? AND status <> ?", false, "claimed")
	var err error
	query, err = applyAssignmentFilter(query, filter)
	if err != nil {
		return nil, err
	}
	if filter.HasPrimaryReportOnly {
		if len(filter.PrimaryReportRunKinds) == 0 {
			return []model.RunAssignment{}, nil
		}
		query = query.Where("run_kind IN ?", filter.PrimaryReportRunKinds)
	}
	if len(filter.Statuses) > 0 {
		query = query.Where("status IN ?", filter.Statuses)
	}
	return database.ReadKeyPage[model.RunAssignment](query, "id", after, before, limit)
}

// ClaimedAssignments returns claimed assignments matching filter within optional ascending keypage bounds.
func (s *Store) ClaimedAssignments(ctx context.Context, filter execution.RunFilter, after, before string) ([]model.RunAssignment, error) {
	if len(filter.Statuses) > 0 && !slices.Contains(filter.Statuses, "claimed") {
		return []model.RunAssignment{}, nil
	}
	if filter.HasPrimaryReportOnly && len(filter.PrimaryReportRunKinds) == 0 {
		return []model.RunAssignment{}, nil
	}
	query := s.handle.Read().WithContext(ctx).Omit("config").Where("status = ?", "claimed")
	var err error
	query, err = applyAssignmentFilter(query, filter)
	if err != nil {
		return nil, err
	}
	if filter.HasPrimaryReportOnly {
		query = query.Where("run_kind IN ?", filter.PrimaryReportRunKinds)
	}
	if after != "" {
		query = query.Where("id > ?", after)
	}
	if before != "" && before != database.KeyPageEnd {
		query = query.Where("id < ?", before)
	}
	rows := []model.RunAssignment{}
	err = query.Order("id ASC").Find(&rows).Error
	return rows, err
}

// QueuedAssignments returns queued and claimed assignments ordered newest-first (id DESC) matching filter.
// When limit <= 0, all matching rows are returned without pre-dedup truncation.
func (s *Store) QueuedAssignments(ctx context.Context, filter execution.RunFilter, limit int) ([]model.RunAssignment, error) {
	statuses := []string{"queued", "claimed"}
	if len(filter.Statuses) > 0 {
		filtered := make([]string, 0, 2)
		for _, st := range statuses {
			if slices.Contains(filter.Statuses, st) {
				filtered = append(filtered, st)
			}
		}
		if len(filtered) == 0 {
			return []model.RunAssignment{}, nil
		}
		statuses = filtered
	}
	if filter.HasPrimaryReportOnly && len(filter.PrimaryReportRunKinds) == 0 {
		return []model.RunAssignment{}, nil
	}
	query := s.handle.Read().WithContext(ctx).Omit("config").Where("status IN ?", statuses)
	var err error
	query, err = applyAssignmentFilter(query, filter)
	if err != nil {
		return nil, err
	}
	if filter.HasPrimaryReportOnly {
		query = query.Where("run_kind IN ?", filter.PrimaryReportRunKinds)
	}
	query = query.Order("id DESC")
	if limit > 0 {
		query = query.Limit(limit)
	}
	rows := []model.RunAssignment{}
	err = query.Find(&rows).Error
	return rows, err
}

// UnrecordedTerminalAssignments returns unrecorded terminal assignments (canceled, failed, interrupted) ordered newest-first (id DESC).
// When limit <= 0, all matching rows are returned without pre-dedup truncation.
func (s *Store) UnrecordedTerminalAssignments(ctx context.Context, filter execution.RunFilter, limit int) ([]model.RunAssignment, error) {
	statuses := []string{"canceled", "failed", "interrupted"}
	if len(filter.Statuses) > 0 {
		filtered := make([]string, 0, 3)
		for _, st := range statuses {
			if slices.Contains(filter.Statuses, st) {
				filtered = append(filtered, st)
			}
		}
		if len(filtered) == 0 {
			return []model.RunAssignment{}, nil
		}
		statuses = filtered
	}
	query := s.handle.Read().WithContext(ctx).Omit("config").
		Where("recorded = ? AND status IN ?", false, statuses)
	var err error
	query, err = applyAssignmentFilter(query, filter)
	if err != nil {
		return nil, err
	}
	query = query.Order("id DESC")
	if limit > 0 {
		query = query.Limit(limit)
	}
	rows := []model.RunAssignment{}
	err = query.Find(&rows).Error
	return rows, err
}

// HasAssignmentForAgentSession reports whether any row in run_assignments still references sessionID via lane or frozen config.
func (s *Store) HasAssignmentForAgentSession(ctx context.Context, sessionID base.AgentSessionID) (bool, error) {
	if sessionID == "" {
		return false, nil
	}
	lane := "agent-session:" + string(sessionID)
	var count int64
	err := s.handle.Read().WithContext(ctx).
		Model(&model.RunAssignment{}).
		Where("lane = ? OR config ->> 'agentLoopSessionID' = ?", lane, string(sessionID)).
		Limit(1).
		Count(&count).Error
	return count > 0, err
}

func (s *Store) DeleteAssignment(ctx context.Context, id base.RunID) (bool, error) {
	var deleted bool
	err := s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		r := tx.Where("id = ? AND status NOT IN ?", id, []string{"queued", "claimed"}).Delete(&model.RunAssignment{})
		deleted = r.RowsAffected == 1
		if r.Error != nil || !deleted {
			return r.Error
		}
		return tx.Where("run_id = ?", id).Delete(&model.ChatRunDelivery{}).Error
	})
	return deleted, err
}

// DeleteUnrecordedAssignment atomically removes a terminal unrecorded assignment, its chat deliveries,
// and its content_refs rows in a single business database transaction.
func (s *Store) DeleteUnrecordedAssignment(ctx context.Context, id base.RunID) (bool, error) {
	var deleted bool
	err := s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		r := tx.Where("id = ? AND recorded = ? AND status NOT IN ?", id, false, []string{"queued", "claimed"}).Delete(&model.RunAssignment{})
		deleted = r.RowsAffected == 1
		if r.Error != nil || !deleted {
			return r.Error
		}
		if err := tx.Where("run_id = ?", id).Delete(&model.ChatRunDelivery{}).Error; err != nil {
			return err
		}
		return tx.Where("kind = ? AND source_id = ?", model.ContentRefKindRun, string(id)).Delete(&model.ContentRef{}).Error
	})
	return deleted, err
}

// AssignmentsByIDs batch-reads lightweight assignment rows (omitting config) for the requested Run IDs.
func (s *Store) AssignmentsByIDs(ctx context.Context, ids []base.RunID) (map[base.RunID]model.RunAssignment, error) {
	out := make(map[base.RunID]model.RunAssignment, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	unique := slices.Clone(ids)
	slices.Sort(unique)
	unique = slices.Compact(unique)
	for chunk := range slices.Chunk(unique, 500) {
		var rows []model.RunAssignment
		if err := s.handle.Read().WithContext(ctx).Omit("config").Where("id IN ?", chunk).Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, r := range rows {
			out[r.ID] = r
		}
	}
	return out, nil
}

// UnrecordedAssignmentsWithConfigBatch returns up to limit unrecorded assignments strictly after id in ascending ID order with full config.
func (s *Store) UnrecordedAssignmentsWithConfigBatch(ctx context.Context, after base.RunID, limit int) ([]model.RunAssignment, error) {
	if limit <= 0 {
		limit = 200
	}
	q := s.handle.Read().WithContext(ctx).Where("recorded = ?", false).Order("id ASC").Limit(limit)
	if after != "" {
		q = q.Where("id > ?", after)
	}
	var rows []model.RunAssignment
	err := q.Find(&rows).Error
	return rows, err
}

func (s *Store) PendingChatRuns(ctx context.Context, after base.RunID, limit int) ([]base.RunID, error) {
	var ids []base.RunID
	err := s.handle.Read().WithContext(ctx).Model(&model.ChatRunDelivery{}).Joins("JOIN run_assignments ON run_assignments.id = chat_run_deliveries.run_id").Where("chat_run_deliveries.status = ? AND run_assignments.status NOT IN ? AND run_id > ?", "pending", []string{"queued", "claimed"}, after).Order("run_id").Limit(limit).Pluck("run_id", &ids).Error
	return ids, err
}

func (s *Store) ChatRunDelivery(ctx context.Context, session string, id base.RunID) (model.ChatRunDelivery, error) {
	row, err := gorm.G[model.ChatRunDelivery](s.handle.Read()).Where("session_id = ? AND run_id = ?", session, id).First(ctx)
	return row, lookupError(err)
}

func (s *Store) ReserveChatDelivery(ctx context.Context, session string, id base.RunID) error {
	return s.handle.Write().WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(&model.ChatRunDelivery{SessionID: session, RunID: id, Status: "pending"}).Error
}

func (s *Store) ReclaimUnconsumedChatDeliveries(ctx context.Context) error {
	tx := s.handle.Write().WithContext(ctx)
	notices := tx.Model(&model.ChatMessage{}).Select("session_id, 'run_' || substr(id, 5)").Where("sender_id = ? AND status = ?", "system", model.MessageStatusUnconsumed)
	return tx.Model(&model.ChatRunDelivery{}).Where("status = ? AND (session_id, run_id) IN (?)", "accepted", notices).Update("status", "pending").Error
}

func (s *Store) FinishChatDelivery(ctx context.Context, row model.ChatRunDelivery, status string) error {
	return s.handle.Write().WithContext(ctx).Model(&row).Where("status = ?", "pending").Update("status", status).Error
}
