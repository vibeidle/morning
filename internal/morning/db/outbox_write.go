package db

import (
	"cmp"
	"context"
	stderrors "errors"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// MaxRetryDepth limits explicit retry chains to five additional levels per outbox record.
const MaxRetryDepth = 5

// MaxRunOutboxCandidates caps Run-authored candidates appended to a principal-protected draft.
const MaxRunOutboxCandidates = 10

// OutboxCommit is the resource snapshot after a write transaction commits; Terminal means this write first moved the resource to a terminal state.
type OutboxCommit struct {
	// Task is the committed outbox record row for responses and event payloads.
	Task model.Outbox

	// Terminal reports whether this call moved the resource from a nonterminal to a terminal state.
	Terminal bool
}

// lockOutboxTask locks the outbox record row and returns a complete snapshot; claiming, finishing, and canceling recalculate counts under the same lock order.
func lockOutboxTask(tx *gorm.DB, id string) (model.Outbox, error) {
	var task model.Outbox
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&task, "id = ?", id).Error; err != nil {
		return model.Outbox{}, lookupError(err)
	}
	return task, nil
}

// readOutbox rereads the committed outbox record row within the transaction.
func readOutbox(tx *gorm.DB, id string) (model.Outbox, error) {
	var task model.Outbox
	if err := tx.First(&task, "id = ?", id).Error; err != nil {
		return model.Outbox{}, lookupError(err)
	}
	return task, nil
}

// prepareOutbox fills outbox record and target defaults and renumbers position in request order.
func prepareOutbox(task *model.Outbox, targets []model.OutboxTarget, candidates []model.OutboxCandidate, now time.Time) error {
	for _, target := range targets {
		if target.ChannelID == "" || target.SessionID == "" {
			return errors.ErrInvalidArgument.New("target channelID and sessionID are required")
		}
	}
	if len(candidates) == 0 {
		return errors.ErrInvalidArgument.New("one or more candidates are required")
	}
	if task.ID == "" {
		task.ID = string(base.NewOutboxID())
	}
	if task.Requested == "" {
		task.Requested = model.OutboxRequestedSend
	}
	if task.Status == "" {
		task.Status = model.OutboxSendStatus(task.ScheduledAt, now)
	}
	if task.Revision <= 0 {
		task.Revision = 1
	}
	task.TotalCount = int64(len(targets))
	task.TargetScopeDigest = model.ComputeTargetScopeDigest(targets)
	if task.CreatedAt.IsZero() {
		task.CreatedAt = now
	}
	task.UpdatedAt = now
	for i := range targets {
		targets[i].OutboxID = task.ID
		targets[i].Position = int64(i)
		if targets[i].Status == "" {
			targets[i].Status = model.OutboxTargetStatusPending
		}
		if targets[i].CreatedAt.IsZero() {
			targets[i].CreatedAt = now
		}
	}
	for i := range candidates {
		candidates[i].OutboxID = task.ID
		candidates[i].Position = int64(i)
		if candidates[i].EditVersion <= 0 {
			candidates[i].EditVersion = 1
		}
		if candidates[i].ContentDigest == "" && !candidates[i].Contents.IsSQLNull() {
			digest, err := model.ComputeCandidateDigestFromJSON(candidates[i].Contents, candidates[i].Rationale, candidates[i].EditVersion)
			if err != nil {
				return errors.ErrInvalidArgument.Wrap(err, "compute candidate digest")
			}
			candidates[i].ContentDigest = digest
		}
		if candidates[i].CreatedAt.IsZero() {
			candidates[i].CreatedAt = now
		}
	}
	return nil
}

// createOutboxTx writes the outbox record, all candidates, and all target rows in the current transaction.
func createOutboxTx(tx *gorm.DB, task *model.Outbox, targets []model.OutboxTarget, candidates []model.OutboxCandidate) error {
	if err := tx.Create(task).Error; err != nil {
		return errors.Wrap(err, "create outbox task")
	}
	if err := tx.CreateInBatches(candidates, 500).Error; err != nil {
		return errors.Wrap(err, "create outbox candidates")
	}
	if len(targets) == 0 {
		return nil
	}
	if err := tx.CreateInBatches(targets, 500).Error; err != nil {
		return errors.Wrap(err, "create outbox targets")
	}
	return nil
}

// CreateOutbox writes the outbox record, candidates, and targets in one transaction.
// When a same-scope draft already has a principal working candidate, incoming draft candidates are appended to that protected draft
// without incrementing revision (or has_newer_draft is set once Run candidates reach MaxRunOutboxCandidates).
// Otherwise old drafts by the same author for the same triggering session are superseded and canceled.
func (s *Store) CreateOutbox(ctx context.Context, task *model.Outbox, targets []model.OutboxTarget, candidates []model.OutboxCandidate) ([]model.Outbox, error) {
	now := sqltype.NormalizeTime(time.Now())
	if err := prepareOutbox(task, targets, candidates, now); err != nil {
		return nil, err
	}
	for attempt := 0; ; attempt++ {
		var superseded []model.Outbox
		err := s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if task.BotID != "" && task.ExpectedBotStopEpoch != nil {
				if err := verifyBotActiveTx(tx, base.BotID(task.BotID), *task.ExpectedBotStopEpoch); err != nil {
					return err
				}
			}
			if supersedesDrafts(task) {
				protected, merged, err := appendToProtectedDraft(tx, task, candidates, now)
				if err != nil {
					return err
				}
				if merged {
					*task = protected
					return nil
				}
			}
			replaced, err := supersedeOutboxDrafts(tx, task, now)
			if err != nil {
				return err
			}
			if err := createOutboxTx(tx, task, targets, candidates); err != nil {
				return err
			}
			superseded = replaced
			return nil
		})
		if err == nil {
			return superseded, nil
		}
		if !supersedesDrafts(task) || !isDuplicateKeyError(err) {
			return nil, err
		}
		if attempt > 0 {
			return nil, errors.ErrConflict.New("A concurrent draft for the same trigger was created; retry.")
		}
	}
}

// appendToProtectedDraft checks whether a same-scope draft (including identical normalized recipient targets)
// already contains a principal working candidate. If so, it appends Run candidates up to MaxRunOutboxCandidates
// (without incrementing parent revision) or flags has_newer_draft.
func appendToProtectedDraft(tx *gorm.DB, task *model.Outbox, candidates []model.OutboxCandidate, now time.Time) (model.Outbox, bool, error) {
	query := tx.Model(&model.Outbox{}).
		Where("status = ? AND trigger_channel_id = ? AND trigger_session_id = ? AND trigger_message_id <> '' AND target_scope_digest = ?",
			model.OutboxStatusDraft, task.TriggerChannelID, task.TriggerSessionID, task.TargetScopeDigest)
	if task.AutomationID != "" {
		query = query.Where("automation_id = ?", task.AutomationID)
	} else {
		query = query.Where("automation_id = '' AND author_kind = ? AND author_id = ?", task.AuthorKind, task.AuthorID)
	}
	var ids []string
	if err := query.Order("id ASC").Pluck("id", &ids).Error; err != nil {
		return model.Outbox{}, false, errors.Wrap(err, "find protected outbox draft")
	}
	for _, id := range ids {
		existing, err := lockOutboxTask(tx, id)
		if err != nil {
			return model.Outbox{}, false, err
		}
		if existing.Status != model.OutboxStatusDraft {
			continue
		}
		var existingTargets []model.OutboxTarget
		if err := tx.Where("outbox_id = ?", existing.ID).Find(&existingTargets).Error; err != nil {
			return model.Outbox{}, false, errors.Wrap(err, "read existing outbox targets")
		}
		if model.ComputeTargetScopeDigest(existingTargets) != task.TargetScopeDigest {
			continue
		}
		var principalCount int64
		if err := tx.Model(&model.OutboxCandidate{}).
			Where("outbox_id = ? AND author_kind = ?", existing.ID, model.OutboxAuthorPrincipal).
			Count(&principalCount).Error; err != nil {
			return model.Outbox{}, false, errors.Wrap(err, "count principal candidates")
		}
		if principalCount == 0 {
			continue
		}
		var runCount int64
		if err := tx.Model(&model.OutboxCandidate{}).
			Where("outbox_id = ? AND author_kind = ?", existing.ID, model.OutboxAuthorRun).
			Count(&runCount).Error; err != nil {
			return model.Outbox{}, false, errors.Wrap(err, "count run candidates")
		}
		var maxPos *int64
		if err := tx.Model(&model.OutboxCandidate{}).
			Where("outbox_id = ?", existing.ID).
			Select("MAX(position)").
			Scan(&maxPos).Error; err != nil {
			return model.Outbox{}, false, errors.Wrap(err, "find max candidate position")
		}
		nextPos := int64(0)
		if maxPos != nil {
			nextPos = *maxPos + 1
		}
		hitCap := false
		for i := range candidates {
			if runCount >= MaxRunOutboxCandidates {
				hitCap = true
				break
			}
			row := candidates[i]
			row.OutboxID = existing.ID
			row.Position = nextPos
			row.EditVersion = 1
			row.CreatedAt = now
			if row.ContentDigest == "" {
				digest, dErr := model.ComputeCandidateDigestFromJSON(row.Contents, row.Rationale, row.EditVersion)
				if dErr != nil {
					return model.Outbox{}, false, dErr
				}
				row.ContentDigest = digest
			}
			if err := tx.Create(&row).Error; err != nil {
				return model.Outbox{}, false, errors.Wrap(err, "append run candidate to protected draft")
			}
			nextPos++
			runCount++
		}
		updates := map[string]any{"updated_at": now}
		if hitCap {
			updates["has_newer_draft"] = true
			existing.HasNewerDraft = true
		}
		if err := tx.Model(&model.Outbox{}).Where("id = ?", existing.ID).Updates(updates).Error; err != nil {
			return model.Outbox{}, false, errors.Wrap(err, "update protected draft timestamp")
		}
		existing.UpdatedAt = now
		return existing, true, nil
	}
	return model.Outbox{}, false, nil
}

// supersedesDrafts mirrors the scope of the draft unique indexes created by Migrate.
func supersedesDrafts(task *model.Outbox) bool {
	return task.Status == model.OutboxStatusDraft && task.TriggerMessageID != "" && task.TriggerSessionID != ""
}

// supersedeOutboxDrafts cancels old draft records and pending targets by the same author for the same triggering session.
func supersedeOutboxDrafts(tx *gorm.DB, task *model.Outbox, now time.Time) ([]model.Outbox, error) {
	if task.TriggerMessageID == "" || task.TriggerSessionID == "" {
		return nil, nil
	}
	query := tx.Model(&model.Outbox{}).
		Where("status = ? AND trigger_channel_id = ? AND trigger_session_id = ? AND trigger_message_id <> '' AND target_scope_digest = ?",
			model.OutboxStatusDraft, task.TriggerChannelID, task.TriggerSessionID, task.TargetScopeDigest)
	if task.AutomationID != "" {
		query = query.Where("automation_id = ?", task.AutomationID)
	} else {
		query = query.Where("automation_id = '' AND author_kind = ? AND author_id = ?", task.AuthorKind, task.AuthorID)
	}
	var ids []string
	if err := query.Order("id ASC").Pluck("id", &ids).Error; err != nil {
		return nil, errors.Wrap(err, "list superseded outbox drafts")
	}
	var superseded []model.Outbox
	for _, id := range ids {
		old, ok, err := supersedeOutboxDraft(tx, id, now)
		if err != nil {
			return nil, err
		}
		if ok {
			superseded = append(superseded, old)
		}
	}
	return superseded, nil
}

// supersedeOutboxDraft cancels one draft and its pending targets; a record no longer in draft is left unchanged.
func supersedeOutboxDraft(tx *gorm.DB, id string, now time.Time) (model.Outbox, bool, error) {
	old, err := lockOutboxTask(tx, id)
	if err != nil {
		return model.Outbox{}, false, err
	}
	if old.Status != model.OutboxStatusDraft {
		return old, false, nil
	}
	canceled := tx.Model(&model.OutboxTarget{}).
		Where("outbox_id = ? AND status = ?", id, model.OutboxTargetStatusPending).
		Updates(map[string]any{
			"status":        model.OutboxTargetStatusCanceled,
			"cancel_reason": model.OutboxCancelSuperseded,
			"finished_at":   now,
		})
	if canceled.Error != nil {
		return model.Outbox{}, false, errors.Wrap(canceled.Error, "supersede outbox targets")
	}
	if err := tx.Model(&model.Outbox{}).Where("id = ?", id).Updates(map[string]any{
		"status":         model.OutboxStatusCanceled,
		"cancel_reason":  model.OutboxCancelSuperseded,
		"canceled_count": canceled.RowsAffected,
		"revision":       gorm.Expr("revision + 1"),
		"updated_at":     now,
	}).Error; err != nil {
		return model.Outbox{}, false, errors.Wrap(err, "supersede outbox task")
	}
	old.Status = model.OutboxStatusCanceled
	old.CancelReason = model.OutboxCancelSuperseded
	old.CanceledCount = canceled.RowsAffected
	old.Revision++
	old.UpdatedAt = now
	return old, true, nil
}

// supersedeDuplicateOutboxDrafts keeps only the newest draft in each trigger scope, as CreateOutbox would have,
// so the draft unique indexes can be created over drafts left by concurrent writes before they existed.
func supersedeDuplicateOutboxDrafts(ctx context.Context, db *gorm.DB) error {
	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var rows []model.Outbox
		if err := tx.Model(&model.Outbox{}).
			Select("id", "trigger_channel_id", "trigger_session_id", "automation_id", "author_kind", "author_id", "target_scope_digest").
			Where("status = ? AND trigger_message_id <> '' AND trigger_session_id <> ''", model.OutboxStatusDraft).
			Order("created_at DESC").Order("id DESC").
			Find(&rows).Error; err != nil {
			return errors.Wrap(err, "list outbox drafts")
		}
		now := time.Now().UTC()
		kept := make(map[[6]string]bool, len(rows))
		for i := range rows {
			row := &rows[i]
			key := [6]string{row.TriggerChannelID, row.TriggerSessionID, row.AutomationID, "", "", row.TargetScopeDigest}
			if row.AutomationID == "" {
				key[3], key[4] = row.AuthorKind, row.AuthorID
			}
			if !kept[key] {
				kept[key] = true
				continue
			}
			if _, _, err := supersedeOutboxDraft(tx, row.ID, now); err != nil {
				return err
			}
		}
		return nil
	})
}

// FreezeOutboxTarget persists the frozen final contents and hook revision on a running target before network delivery.
func (s *Store) FreezeOutboxTarget(ctx context.Context, outboxID string, position int64, finalContents sqltype.JSON, hookRevision string) error {
	result := s.handle.Write().WithContext(ctx).
		Model(&model.OutboxTarget{}).
		Where("outbox_id = ? AND position = ? AND status = ?", outboxID, position, model.OutboxTargetStatusRunning).
		Updates(map[string]any{
			"final_contents": finalContents,
			"hook_revision":  hookRevision,
		})
	if result.Error != nil {
		return errors.Wrap(result.Error, "freeze outbox target")
	}
	if result.RowsAffected != 1 {
		return errors.ErrConflict.New("Outbox target is no longer running.")
	}
	return nil
}

// FinishOutboxTarget writes the target's terminal state and recalculates outbox record counts in the same transaction.
func (s *Store) FinishOutboxTarget(ctx context.Context, target model.OutboxTarget) (OutboxCommit, error) {
	switch target.Status {
	case model.OutboxTargetStatusDone, model.OutboxTargetStatusFailed, model.OutboxTargetStatusDeniedByPlugin, model.OutboxTargetStatusCanceled:
	default:
		return OutboxCommit{}, errors.ErrInvalidArgument.New("outbox target status must be terminal")
	}
	now := sqltype.NormalizeTime(time.Now())
	var commit OutboxCommit
	err := s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		before, err := lockOutboxTask(tx, target.OutboxID)
		if err != nil {
			return err
		}
		result := tx.Model(&model.OutboxTarget{}).
			Where("outbox_id = ? AND position = ? AND status = ?", target.OutboxID, target.Position, model.OutboxTargetStatusRunning).
			Updates(map[string]any{
				"status":          target.Status,
				"message_ids":     target.MessageIDs,
				"data":            target.Data,
				"error_code":      target.ErrorCode,
				"error":           target.Error,
				"outcome_unknown": target.OutcomeUnknown,
				"finished_at":     now,
			})
		if result.Error != nil {
			return errors.Wrap(result.Error, "finish outbox target")
		}
		if result.RowsAffected != 1 {
			return errors.ErrConflict.New("Outbox target is no longer running.")
		}
		if err := recalcOutbox(tx, target.OutboxID); err != nil {
			return err
		}
		commit.Task, err = readOutbox(tx, target.OutboxID)
		if err != nil {
			return err
		}
		commit.Terminal = !model.IsTerminalOutboxStatus(before.Status) && model.IsTerminalOutboxStatus(commit.Task.Status)
		return nil
	})
	return commit, err
}

// CancelOutbox cancels an outbox record and returns the actual number of targets canceled; drafts require discard, not cancel.
func (s *Store) CancelOutbox(ctx context.Context, id string) (int64, OutboxCommit, error) {
	var count int64
	var commit OutboxCommit
	err := s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		task, err := lockOutboxTask(tx, id)
		if err != nil {
			return err
		}
		if task.Status == model.OutboxStatusCanceled {
			commit.Task = task
			return nil
		}
		switch task.Status {
		case model.OutboxStatusScheduled, model.OutboxStatusPending, model.OutboxStatusRunning:
		default:
			return errors.ErrConflict.New("Only scheduled, pending, or running tasks can be canceled.")
		}

		now := time.Now().UTC()
		canceled := tx.Model(&model.OutboxTarget{}).
			Where("outbox_id = ? AND status = ?", id, model.OutboxTargetStatusPending).
			Updates(map[string]any{
				"status":        model.OutboxTargetStatusCanceled,
				"cancel_reason": model.OutboxCancelUser,
				"finished_at":   now,
			})
		if canceled.Error != nil {
			return errors.Wrap(canceled.Error, "cancel pending outbox targets")
		}
		count = canceled.RowsAffected

		if task.Status == model.OutboxStatusScheduled {
			if err := tx.Model(&model.Outbox{}).Where("id = ?", id).Updates(map[string]any{
				"status":           model.OutboxStatusCanceled,
				"cancel_requested": true,
				"cancel_reason":    model.OutboxCancelUser,
				"canceled_count":   task.TotalCount,
				"revision":         gorm.Expr("revision + 1"),
				"updated_at":       now,
			}).Error; err != nil {
				return err
			}
			commit.Task, err = readOutbox(tx, id)
			commit.Terminal = err == nil
			return err
		}

		if err := tx.Model(&model.Outbox{}).Where("id = ?", id).Updates(map[string]any{
			"status":           model.OutboxStatusCanceled,
			"cancel_requested": true,
			"cancel_reason":    model.OutboxCancelUser,
			"revision":         gorm.Expr("revision + 1"),
			"updated_at":       now,
		}).Error; err != nil {
			return err
		}
		if err := recalcOutbox(tx, id); err != nil {
			return err
		}
		commit.Task, err = readOutbox(tx, id)
		commit.Terminal = err == nil
		return err
	})
	return count, commit, err
}

// DiscardOutbox discards a draft by setting the resource and pending targets to canceled(user); requires status=draft.
func (s *Store) DiscardOutbox(ctx context.Context, id string) (OutboxCommit, error) {
	now := time.Now().UTC()
	var commit OutboxCommit
	err := s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		task, err := lockOutboxTask(tx, id)
		if err != nil {
			return err
		}
		if task.Status != model.OutboxStatusDraft {
			return errors.ErrConflict.New("Only draft tasks can be discarded.")
		}
		if err := tx.Model(&model.OutboxTarget{}).
			Where("outbox_id = ? AND status = ?", id, model.OutboxTargetStatusPending).
			Updates(map[string]any{
				"status":        model.OutboxTargetStatusCanceled,
				"cancel_reason": model.OutboxCancelUser,
				"finished_at":   now,
			}).Error; err != nil {
			return errors.Wrap(err, "discard outbox targets")
		}
		result := tx.Model(&model.Outbox{}).
			Where("id = ? AND status = ?", id, model.OutboxStatusDraft).
			Updates(map[string]any{
				"status":           model.OutboxStatusCanceled,
				"cancel_requested": true,
				"cancel_reason":    model.OutboxCancelUser,
				"canceled_count":   task.TotalCount,
				"revision":         gorm.Expr("revision + 1"),
				"updated_at":       now,
			})
		if result.Error != nil {
			return errors.Wrap(result.Error, "discard outbox task")
		}
		if result.RowsAffected != 1 {
			return errors.ErrConflict.New("Only draft tasks can be discarded.")
		}
		commit.Task, err = readOutbox(tx, id)
		commit.Terminal = err == nil
		return err
	})
	return commit, err
}

// ApproveOutbox approves a draft using optimistic revision, idempotent requestID, and candidate digest verification.
// If in.RequestID is empty (internal/legacy helper calls), revision/digest checks still run when supplied.
// It reports changed=true only when this call persisted the transition, and changed=false on idempotent receipt replays.
func (s *Store) ApproveOutbox(ctx context.Context, id string, in model.OutboxApproveInput) (model.Outbox, bool, error) {
	var task model.Outbox
	var changed bool
	payloadDigest := model.ComputeApprovePayloadDigest(in)
	err := s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		current, err := lockOutboxTask(tx, id)
		if err != nil {
			return err
		}
		if in.RequestID != "" && current.ApproveRequestID != "" && current.ApproveDecidedBy == in.Approver && current.ApproveRequestID == in.RequestID {
			if current.ApprovePayloadDigest == payloadDigest {
				if !current.ApproveReceipt.IsSQLNull() {
					if savedReceipt, decErr := current.ApproveReceipt.Decode[model.Outbox](); decErr == nil && savedReceipt.ID != "" {
						task = savedReceipt
						return nil
					}
				}
				task = current
				return nil
			}
			return errors.ErrConflict.New("Approval requestID was already used with a different payload.")
		}
		if current.Status != model.OutboxStatusDraft {
			return errors.ErrConflict.New("Only draft tasks can be approved.")
		}
		if in.ExpectedRevision > 0 && current.Revision != in.ExpectedRevision {
			return errors.ErrConflict.New("Outbox revision mismatch; refresh and retry.")
		}
		var cand model.OutboxCandidate
		if err := tx.Where("outbox_id = ? AND position = ?", id, in.CandidateIndex).First(&cand).Error; err != nil {
			if stderrors.Is(err, gorm.ErrRecordNotFound) {
				return errors.ErrInvalidArgument.New("candidateIndex is out of range")
			}
			return errors.Wrap(err, "get outbox candidate")
		}
		if in.CandidateDigest != "" && cand.ContentDigest != in.CandidateDigest {
			return errors.ErrConflict.New("Candidate digest mismatch; refresh and retry.")
		}
		var pending []int64
		if err := tx.Model(&model.OutboxTarget{}).
			Where("outbox_id = ? AND status = ?", id, model.OutboxTargetStatusPending).
			Pluck("position", &pending).Error; err != nil {
			return errors.Wrap(err, "list pending outbox targets")
		}
		excluded := map[int64]bool{}
		for _, position := range in.ExcludedTargetIDs {
			excluded[position] = true
		}
		var remaining, cancelPositions []int64
		for _, position := range pending {
			if excluded[position] {
				cancelPositions = append(cancelPositions, position)
				continue
			}
			remaining = append(remaining, position)
		}
		if len(remaining) == 0 {
			return errors.ErrInvalidArgument.New("At least one target must remain after exclusion.")
		}
		if len(remaining) > 1 {
			items, decErr := cand.Contents.Decode[[]model.OutboxContentItem]()
			if decErr != nil {
				return errors.ErrInternal.Wrap(decErr, "decode candidate contents")
			}
			if model.HasMultiTargetForbiddenFields(items) {
				return errors.ErrInvalidArgument.New("Multi-target sends cannot include replyToMessageID or mentions.")
			}
		}
		now := sqltype.NormalizeTime(time.Now())
		status := model.OutboxSendStatus(current.ScheduledAt, now)
		updates := map[string]any{
			"status":             status,
			"selected_candidate": in.CandidateIndex,
			"approved_by":        in.Approver,
			"approved_at":        now,
			"hold_reason":        "",
			"canceled_count":     len(cancelPositions),
			"revision":           current.Revision + 1,
			"updated_at":         now,
		}
		if in.RequestID != "" {
			updates["approve_decided_by"] = in.Approver
			updates["approve_request_id"] = in.RequestID
			updates["approve_payload_digest"] = payloadDigest
		}
		result := tx.Model(&model.Outbox{}).
			Where("id = ? AND status = ? AND revision = ?", id, model.OutboxStatusDraft, current.Revision).
			Updates(updates)
		if result.Error != nil {
			return errors.Wrap(result.Error, "approve outbox task")
		}
		if result.RowsAffected != 1 {
			return errors.ErrConflict.New("Outbox task is no longer a draft or revision changed.")
		}
		if len(cancelPositions) > 0 {
			if err := tx.Model(&model.OutboxTarget{}).
				Where("outbox_id = ? AND status = ? AND position IN ?", id, model.OutboxTargetStatusPending, cancelPositions).
				Updates(map[string]any{
					"status":        model.OutboxTargetStatusCanceled,
					"cancel_reason": model.OutboxCancelUser,
					"finished_at":   now,
				}).Error; err != nil {
				return errors.Wrap(err, "cancel excluded outbox targets")
			}
		}
		if status == model.OutboxStatusPending {
			if err := recalcOutbox(tx, id); err != nil {
				return err
			}
		}
		task, err = readOutbox(tx, id)
		if err != nil {
			return err
		}
		if in.RequestID != "" {
			receiptJSON, encErr := sqltype.EncodeJSON(task)
			if encErr != nil {
				return errors.Wrap(encErr, "encode approve receipt")
			}
			if err := tx.Model(&model.Outbox{}).Where("id = ?", id).Update("approve_receipt", receiptJSON).Error; err != nil {
				return errors.Wrap(err, "save approve receipt")
			}
		}
		changed = true
		return nil
	})
	return task, changed && err == nil, err
}

// UpdateOutboxCandidate performs a CAS in-place update on a principal's working candidate without incrementing outbox.revision.
func (s *Store) UpdateOutboxCandidate(ctx context.Context, outboxID string, position int64, actorID string, contents sqltype.JSON, rationale, expectedDigest string, expectedEditVersion *int64) (*model.OutboxCandidate, error) {
	if expectedDigest == "" {
		return nil, errors.ErrInvalidArgument.New("expectedCandidateDigest is required.")
	}
	var updated model.OutboxCandidate
	err := s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		task, err := lockOutboxTask(tx, outboxID)
		if err != nil {
			return err
		}
		if task.Status != model.OutboxStatusDraft {
			return errors.ErrConflict.New("Candidates can only be updated on a draft.")
		}
		var cand model.OutboxCandidate
		if err := tx.Where("outbox_id = ? AND position = ?", outboxID, position).First(&cand).Error; err != nil {
			return lookupError(err)
		}
		if cand.AuthorKind != model.OutboxAuthorPrincipal || cand.AuthorID != actorID {
			return errors.ErrConflict.New("Only the current principal's working candidate can be updated in place.")
		}
		if cand.ContentDigest != expectedDigest {
			return errors.ErrConflict.New("Candidate digest mismatch; refresh and retry.")
		}
		if expectedEditVersion != nil && cand.EditVersion != *expectedEditVersion {
			return errors.ErrConflict.New("Candidate editVersion mismatch; refresh and retry.")
		}
		nextVersion := cand.EditVersion + 1
		nextDigest, err := model.ComputeCandidateDigestFromJSON(contents, rationale, nextVersion)
		if err != nil {
			return errors.ErrInvalidArgument.Wrap(err, "compute candidate digest")
		}
		q := tx.Model(&model.OutboxCandidate{}).
			Where("outbox_id = ? AND position = ? AND author_kind = ? AND author_id = ? AND content_digest = ?",
				outboxID, position, model.OutboxAuthorPrincipal, actorID, expectedDigest)
		if expectedEditVersion != nil {
			q = q.Where("edit_version = ?", *expectedEditVersion)
		}
		res := q.Updates(map[string]any{
			"contents":       contents,
			"rationale":      rationale,
			"edit_version":   nextVersion,
			"content_digest": nextDigest,
		})
		if res.Error != nil {
			return errors.Wrap(res.Error, "update outbox candidate")
		}
		if res.RowsAffected == 0 {
			return errors.ErrConflict.New("Candidate was modified concurrently; refresh and retry.")
		}
		cand.Contents = contents
		cand.Rationale = rationale
		cand.EditVersion = nextVersion
		cand.ContentDigest = nextDigest
		updated = cand
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &updated, nil
}

// ResolveOutbox marks an uncertain or partially delivered outbox resolved and optionally creates a remaining draft.
func (s *Store) ResolveOutbox(ctx context.Context, id string, in model.OutboxResolveInput) (model.OutboxResolveResult, error) {
	if in.RequestID == "" {
		return model.OutboxResolveResult{}, errors.ErrInvalidArgument.New("requestID is required.")
	}
	if in.Action != model.OutboxResolveMarkResolved && in.Action != model.OutboxResolveCreateRemainingDraft {
		return model.OutboxResolveResult{}, errors.ErrInvalidArgument.New("action must be mark_resolved or create_remaining_draft.")
	}
	var out model.OutboxResolveResult
	now := sqltype.NormalizeTime(time.Now())
	err := s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		task, err := lockOutboxTask(tx, id)
		if err != nil {
			return err
		}
		if task.ResolveRequestID != "" && task.ResolveRequestID == in.RequestID {
			if task.ResolveAction != in.Action {
				return errors.ErrConflict.New("Resolve requestID was already used with a different action.")
			}
			out.Task = task
			if task.ResolveDraftID != "" {
				draft, readErr := readOutbox(tx, task.ResolveDraftID)
				if readErr == nil {
					out.Draft = &draft
				}
			}
			return nil
		}
		if task.ResolvedAt != nil {
			return errors.ErrConflict.New("Outbox task is already resolved.")
		}
		if task.Status != model.OutboxStatusFailed && task.Status != model.OutboxStatusPartial {
			return errors.ErrConflict.New("Only failed or partial outbox tasks can be resolved.")
		}
		var failedTargets []model.OutboxTarget
		if err := tx.Where("outbox_id = ? AND status = ?", id, model.OutboxTargetStatusFailed).
			Order("position ASC").Find(&failedTargets).Error; err != nil {
			return errors.Wrap(err, "list failed outbox targets")
		}
		if len(failedTargets) == 0 {
			return errors.ErrConflict.New("No failed targets require resolution.")
		}

		draftID := ""
		if in.Action == model.OutboxResolveCreateRemainingDraft {
			if len(in.SelectedContentIndexes) == 0 {
				return errors.ErrInvalidArgument.New("selectedContentIndexes is required for create_remaining_draft.")
			}
			if task.SelectedCandidate == nil {
				return errors.ErrConflict.New("Original outbox task has no selected candidate.")
			}
			var selectedCand model.OutboxCandidate
			if err := tx.Where("outbox_id = ? AND position = ?", id, *task.SelectedCandidate).First(&selectedCand).Error; err != nil {
				return lookupError(err)
			}
			origItems, err := selectedCand.Contents.Decode[[]model.OutboxContentItem]()
			if err != nil {
				return errors.ErrInternal.Wrap(err, "decode original candidate contents")
			}
			seen := make(map[int]bool, len(in.SelectedContentIndexes))
			chosen := make([]model.OutboxContentItem, 0, len(in.SelectedContentIndexes))
			for _, idx := range in.SelectedContentIndexes {
				if idx < 0 || idx >= len(origItems) || seen[idx] {
					return errors.ErrInvalidArgument.New("selectedContentIndexes contains an invalid or duplicate index.")
				}
				seen[idx] = true
				chosen = append(chosen, origItems[idx])
			}
			if len(failedTargets) > 1 && model.HasMultiTargetForbiddenFields(chosen) {
				return errors.ErrInvalidArgument.New("Multi-target sends cannot include replyToMessageID or mentions.")
			}
			encodedContents, err := sqltype.EncodeJSON(chosen)
			if err != nil {
				return err
			}
			digest, err := model.ComputeCandidateDigest(chosen, "", 1)
			if err != nil {
				return err
			}
			rootID := task.RootID
			if rootID == "" {
				rootID = task.ID
			}
			name := task.Name
			if name != "" {
				name += " (remaining)"
			}
			newDraft := &model.Outbox{
				ID:               string(base.NewOutboxID()),
				Name:             name,
				Requested:        model.OutboxRequestedDraft,
				AuthorKind:       model.OutboxAuthorPrincipal,
				AuthorID:         in.Actor,
				Reason:           cmp.Or(in.Note, "Remaining items after uncertain or partial delivery"),
				HoldReason:       model.OutboxHoldApprovalRequired,
				Options:          task.Options,
				Status:           model.OutboxStatusDraft,
				Priority:         task.Priority,
				Subject:          cmp.Or(in.Subject, task.Subject),
				RunID:            task.RunID,
				AutomationID:     task.AutomationID,
				BotID:            task.BotID,
				Revision:         1,
				TriggerChannelID: task.TriggerChannelID,
				TriggerSessionID: task.TriggerSessionID,
				TriggerMessageID: "",
				TriggerSnapshot:  task.TriggerSnapshot,
				RootID:           rootID,
				CreatedAt:        now,
				UpdatedAt:        now,
			}
			newTargets := make([]model.OutboxTarget, len(failedTargets))
			for i, tRow := range failedTargets {
				newTargets[i] = model.OutboxTarget{
					ChannelID:       tRow.ChannelID,
					SessionID:       tRow.SessionID,
					SubsessionID:    tRow.SubsessionID,
					AnchorMessageID: tRow.AnchorMessageID,
					Status:          model.OutboxTargetStatusPending,
				}
			}
			newCandidates := []model.OutboxCandidate{{
				Contents:      encodedContents,
				AuthorKind:    model.OutboxAuthorPrincipal,
				AuthorID:      in.Actor,
				EditVersion:   1,
				ContentDigest: digest,
			}}
			if err := prepareOutbox(newDraft, newTargets, newCandidates, now); err != nil {
				return err
			}
			if err := createOutboxTx(tx, newDraft, newTargets, newCandidates); err != nil {
				return err
			}
			draftID = newDraft.ID
			out.Draft = newDraft
		}

		res := tx.Model(&model.Outbox{}).Where("id = ? AND resolved_at IS NULL", id).Updates(map[string]any{
			"resolved_at":        now,
			"resolved_by":        in.Actor,
			"resolve_action":     in.Action,
			"resolve_note":       in.Note,
			"resolve_request_id": in.RequestID,
			"resolve_draft_id":   draftID,
			"revision":           task.Revision + 1,
			"updated_at":         now,
		})
		if res.Error != nil {
			return errors.Wrap(res.Error, "mark outbox resolved")
		}
		if res.RowsAffected != 1 {
			return errors.ErrConflict.New("Outbox task was resolved concurrently.")
		}
		out.Task, err = readOutbox(tx, id)
		return err
	})
	return out, err
}

// AddOutboxCandidate appends a candidate to a draft without incrementing outbox.revision.
// For principal authors, at most one mutable working candidate is created per (outbox, principal); repeated calls return it idempotently.
func (s *Store) AddOutboxCandidate(ctx context.Context, candidate *model.OutboxCandidate) error {
	now := sqltype.NormalizeTime(time.Now())
	return s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		task, err := lockOutboxTask(tx, candidate.OutboxID)
		if err != nil {
			return err
		}
		if task.Status != model.OutboxStatusDraft {
			return errors.ErrConflict.New("Candidates can only be added to a draft.")
		}
		if candidate.AuthorKind == model.OutboxAuthorPrincipal && candidate.AuthorID != "" {
			var existing model.OutboxCandidate
			err := tx.Where("outbox_id = ? AND author_kind = ? AND author_id = ?",
				candidate.OutboxID, model.OutboxAuthorPrincipal, candidate.AuthorID).
				Order("position ASC").First(&existing).Error
			if err == nil {
				*candidate = existing
				return nil
			}
			if !stderrors.Is(err, gorm.ErrRecordNotFound) {
				return errors.Wrap(err, "find principal working candidate")
			}
		}
		if candidate.AuthorKind == model.OutboxAuthorRun {
			var runCount int64
			if err := tx.Model(&model.OutboxCandidate{}).
				Where("outbox_id = ? AND author_kind = ?", candidate.OutboxID, model.OutboxAuthorRun).
				Count(&runCount).Error; err != nil {
				return errors.Wrap(err, "count run candidates")
			}
			if runCount >= MaxRunOutboxCandidates {
				if err := tx.Model(&model.Outbox{}).Where("id = ?", candidate.OutboxID).Updates(map[string]any{
					"has_newer_draft": true,
					"updated_at":      now,
				}).Error; err != nil {
					return errors.Wrap(err, "mark has_newer_draft at candidate cap")
				}
				var latestRun model.OutboxCandidate
				if err := tx.Where("outbox_id = ? AND author_kind = ?", candidate.OutboxID, model.OutboxAuthorRun).
					Order("position DESC").First(&latestRun).Error; err == nil {
					*candidate = latestRun
				}
				return nil
			}
		}
		var max *int64
		if err := tx.Model(&model.OutboxCandidate{}).
			Where("outbox_id = ?", candidate.OutboxID).
			Select("MAX(position)").
			Scan(&max).Error; err != nil {
			return errors.Wrap(err, "find last outbox candidate")
		}
		if max == nil {
			candidate.Position = 0
		} else {
			candidate.Position = *max + 1
		}
		if candidate.EditVersion <= 0 {
			candidate.EditVersion = 1
		}
		if candidate.ContentDigest == "" && !candidate.Contents.IsSQLNull() {
			digest, dErr := model.ComputeCandidateDigestFromJSON(candidate.Contents, candidate.Rationale, candidate.EditVersion)
			if dErr != nil {
				return errors.ErrInvalidArgument.Wrap(dErr, "compute candidate digest")
			}
			candidate.ContentDigest = digest
		}
		if candidate.CreatedAt.IsZero() {
			candidate.CreatedAt = now
		}
		if err := tx.Create(candidate).Error; err != nil {
			return errors.Wrap(err, "create outbox candidate")
		}
		return nil
	})
}

// RetryOutbox creates a unique direct successor for a terminal outbox record's failed targets; repeated calls return the existing successor.
// It reports created=true only when this call inserted a new successor, and created=false when returning an existing one.
func (s *Store) RetryOutbox(ctx context.Context, id string) (*model.Outbox, bool, error) {
	task, err := s.OutboxTask(ctx, id)
	if err != nil {
		return nil, false, err
	}
	switch task.Status {
	case model.OutboxStatusDone, model.OutboxStatusFailed, model.OutboxStatusPartial:
	default:
		return nil, false, errors.ErrInvalidArgument.New("only terminal batches can be retried")
	}

	existing, err := s.OutboxRetry(ctx, id)
	if err != nil {
		return nil, false, err
	}
	if existing != nil {
		return existing, false, nil
	}
	rootID := task.RootID
	if rootID == "" {
		rootID = task.ID
	}
	count, err := s.CountOutboxRoot(ctx, rootID)
	if err != nil {
		return nil, false, err
	}
	if count >= int64(MaxRetryDepth) {
		return nil, false, errors.ErrInvalidArgument.New("max retry depth exceeded")
	}

	failed, err := s.OutboxTargetsByStatus(ctx, id, model.OutboxTargetStatusFailed)
	if err != nil {
		return nil, false, err
	}
	if len(failed) == 0 {
		return nil, false, errors.ErrInvalidArgument.New("No failed targets to retry.")
	}
	for _, target := range failed {
		if target.OutcomeUnknown || len(target.MessageIDs) > 0 {
			return nil, false, errors.ErrConflict.New("Targets with unknown outcome or partial delivery cannot be retried; inspect and resolve instead.")
		}
	}

	now := time.Now().UTC()
	name := task.Name
	if name != "" {
		name += " (retry)"
	}
	next := &model.Outbox{
		ID: string(base.NewOutboxID()),

		Name:              name,
		Requested:         model.OutboxRequestedSend,
		AuthorKind:        task.AuthorKind,
		AuthorID:          task.AuthorID,
		Reason:            task.Reason,
		SelectedCandidate: task.SelectedCandidate,
		Options:           task.Options,
		Status:            model.OutboxStatusPending,
		Priority:          task.Priority,
		TotalCount:        int64(len(failed)),
		Subject:           task.Subject,
		RunID:             task.RunID,
		AutomationID:      task.AutomationID,
		BotID:             task.BotID,
		TriggerChannelID:  task.TriggerChannelID,
		TriggerSessionID:  task.TriggerSessionID,
		TriggerMessageID:  task.TriggerMessageID,
		RetryFromID:       &id,
		RootID:            rootID,
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	successorCandidates, err := s.OutboxCandidates(ctx, id)
	if err != nil {
		return nil, false, err
	}
	candidates := make([]model.OutboxCandidate, len(successorCandidates))
	for i, candidate := range successorCandidates {
		candidate.OutboxID = next.ID
		candidate.Position = int64(i)
		candidate.CreatedAt = now
		candidates[i] = candidate
	}
	targets := make([]model.OutboxTarget, len(failed))
	for i, target := range failed {
		targets[i] = model.OutboxTarget{
			OutboxID:        next.ID,
			Position:        int64(i),
			ChannelID:       target.ChannelID,
			SessionID:       target.SessionID,
			SubsessionID:    target.SubsessionID,
			AnchorMessageID: target.AnchorMessageID,
			Status:          model.OutboxTargetStatusPending,
		}
	}

	if _, err := s.CreateOutbox(ctx, next, targets, candidates); err != nil {
		if stderrors.Is(err, gorm.ErrDuplicatedKey) || isDuplicateKeyError(err) {
			existing, findErr := s.OutboxRetry(ctx, id)
			if findErr != nil {
				return nil, false, findErr
			}
			if existing != nil {
				return existing, false, nil
			}
			return nil, false, errors.ErrConflict.New("retry already exists")
		}
		return nil, false, err
	}
	return next, true, nil
}

// UpdateOutboxSchedule allows name or execution-time changes only for scheduled outbox records.
func (s *Store) UpdateOutboxSchedule(ctx context.Context, id string, scheduledAt *time.Time, name *string) error {
	updates := map[string]any{
		"revision":   gorm.Expr("revision + 1"),
		"updated_at": sqltype.NormalizeTime(time.Now()),
	}
	if scheduledAt != nil {
		updates["scheduled_at"] = *scheduledAt
	}
	if name != nil {
		updates["name"] = *name
	}
	result := s.handle.Write().WithContext(ctx).
		Model(&model.Outbox{}).
		Where("id = ? AND status = ?", id, model.OutboxStatusScheduled).
		Updates(updates)
	if result.Error != nil {
		return errors.Wrap(result.Error, "update outbox schedule")
	}
	if result.RowsAffected == 0 {
		return errors.ErrConflict.New("outbox task is not scheduled")
	}
	return nil
}

// recalcOutbox updates counts and aggregate terminal state from target rows in a transaction where the caller holds the outbox record lock.
// scheduled and draft outbox record targets are excluded; otherwise a draft with all pending targets would become pending and be sent;
// canceled outbox records retain their own status.
// A canceled target does not by itself move a still-pending outbox record to running.
func recalcOutbox(tx *gorm.DB, outboxID string) error {
	if outboxID == "" {
		return nil
	}
	type statusCount struct {
		Status string
		Count  int64
	}
	var counts []statusCount
	if err := tx.Model(&model.OutboxTarget{}).
		Select("status, COUNT(*) AS count").
		Where("outbox_id = ?", outboxID).
		Group("status").
		Scan(&counts).Error; err != nil {
		return errors.Wrap(err, "recalc: count outbox targets")
	}
	if len(counts) == 0 {
		return nil
	}

	var done, failed, canceled, running, total int64
	for _, c := range counts {
		total += c.Count
		switch c.Status {
		case model.OutboxTargetStatusRunning:
			running += c.Count
		case model.OutboxTargetStatusDone:
			done += c.Count
		case model.OutboxTargetStatusFailed, model.OutboxTargetStatusDeniedByPlugin:
			failed += c.Count
		case model.OutboxTargetStatusCanceled:
			canceled += c.Count
		}
	}

	terminal := done + failed + canceled
	var newStatus string
	switch {
	case terminal >= total:
		switch {
		case failed == 0 && canceled == 0:
			newStatus = model.OutboxStatusDone
		case done == 0 && canceled == 0:
			newStatus = model.OutboxStatusFailed
		case done == 0 && failed == 0:
			newStatus = model.OutboxStatusCanceled
		default:
			newStatus = model.OutboxStatusPartial
		}
	case running > 0 || done > 0 || failed > 0:
		newStatus = model.OutboxStatusRunning
	default:
		newStatus = model.OutboxStatusPending
	}

	result := tx.Exec(`
		UPDATE outbox SET
			done_count = ?,
			failed_count = ?,
			canceled_count = ?,
			status = CASE WHEN status <> ? THEN ? ELSE status END,
			revision = revision + 1,
			updated_at = ?
		WHERE id = ?
			AND status NOT IN (?, ?)
			AND (
				done_count <> ?
				OR failed_count <> ?
				OR canceled_count <> ?
				OR (status <> ? AND status <> ?)
			)`,
		done, failed, canceled,
		model.OutboxStatusCanceled, newStatus,
		time.Now().UTC(), outboxID, model.OutboxStatusScheduled, model.OutboxStatusDraft,
		done, failed, canceled,
		model.OutboxStatusCanceled, newStatus,
	)
	if result.Error != nil {
		return errors.Wrap(result.Error, "recalc outbox")
	}
	return nil
}

// isDuplicateKeyError identifies SQLite and PostgreSQL unique-key conflicts by database error classification.
func isDuplicateKeyError(err error) bool { return database.Classify(err) == database.Unique }

// DueOutboxTaskIDs queries at most limit due scheduled outbox record IDs in ascending scheduled_at order.
func (s *Store) DueOutboxTaskIDs(ctx context.Context, now time.Time, limit int) ([]string, error) {
	var ids []string
	err := s.handle.Write().WithContext(ctx).
		Model(&model.Outbox{}).
		Where("status = ? AND scheduled_at <= ?", model.OutboxStatusScheduled, now.UTC()).
		Order("scheduled_at ASC").
		Limit(limit).
		Pluck("id", &ids).Error
	if err != nil {
		return nil, errors.Wrap(err, "list due outbox tasks")
	}
	return ids, nil
}

// MaterializeOutboxTask changes scheduled outbox records to pending; all target rows were written at creation.
// Already pending or canceled outbox records return nil idempotently; absent outbox records return ErrNotFound.
func (s *Store) MaterializeOutboxTask(ctx context.Context, id string, now time.Time) error {
	now = now.UTC()
	return s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if _, err := lockOutboxTask(tx, id); err != nil {
			return err
		}
		result := tx.Model(&model.Outbox{}).
			Where("id = ? AND status = ? AND scheduled_at <= ?", id, model.OutboxStatusScheduled, now).
			Updates(map[string]any{
				"status":     model.OutboxStatusPending,
				"revision":   gorm.Expr("revision + 1"),
				"updated_at": now,
			})
		if result.Error != nil {
			return errors.Wrap(result.Error, "materialize outbox task")
		}
		return nil
	})
}
