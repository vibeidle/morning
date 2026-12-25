package db

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// ResolvedAttentionKey locates one terminal morning.db item in keyset-paginated resolved history.
type ResolvedAttentionKey struct {
	Kind      string
	ID        string
	UpdatedAt time.Time
}

// DraftOutboxTasks loads draft Outbox tasks ordered newest-first for /api/v1/attention.
func (s *Store) DraftOutboxTasks(ctx context.Context, botID string, limit int) ([]model.Outbox, error) {
	q := s.handle.Read().WithContext(ctx).Model(&model.Outbox{}).Where("status = ?", model.OutboxStatusDraft)
	if botID != "" {
		q = q.Where("bot_id = ?", botID)
	}
	if limit > 0 {
		q = q.Limit(limit)
	}
	rows := []model.Outbox{}
	err := q.Order("updated_at DESC, id DESC").Find(&rows).Error
	return rows, err
}

// outboxTargetUncertainWhere returns the SQL predicate matching an outbox_targets row (aliased by table)
// whose delivery outcome is unknown or partially delivered (status='failed' with non-empty message_ids).
// Binds one parameter: model.OutboxTargetStatusFailed.
func outboxTargetUncertainWhere(table string) string {
	return "(" + table + ".outcome_unknown = true OR (" + table + ".status = ? AND " + table + ".message_ids IS NOT NULL AND TRIM(CAST(" + table + ".message_ids AS TEXT)) NOT IN ('', '[]', 'null')))"
}

// outboxUncertainTargetsExistsSQL matches an outbox row having at least one uncertain or partial-delivery target.
// Binds one parameter: model.OutboxTargetStatusFailed.
var outboxUncertainTargetsExistsSQL = "EXISTS (SELECT 1 FROM outbox_targets ot WHERE ot.outbox_id = outbox.id AND " + outboxTargetUncertainWhere("ot") + ")"

// outboxResolvedWhere excludes unresolved uncertain/partial outbox rows from bucket=resolved.
// Binds one parameter: model.OutboxTargetStatusFailed.
var outboxResolvedWhere = "(resolved_at IS NOT NULL OR NOT " + outboxUncertainTargetsExistsSQL + ")"

// outboxActionableWhere matches Outbox rows projected into /api/v1/attention:
// either a draft (bucket=outbox) or an unresolved task with at least one outcome_unknown or partial-delivery target (bucket=attention).
// Binds two parameters: model.OutboxStatusDraft, model.OutboxTargetStatusFailed.
var outboxActionableWhere = "(status = ? OR (resolved_at IS NULL AND " + outboxUncertainTargetsExistsSQL + "))"

// AttentionOutboxTasks loads unresolved Outbox tasks that have at least one target with outcome_unknown=true
// or partial delivery (status='failed' and len(message_ids) > 0).
func (s *Store) AttentionOutboxTasks(ctx context.Context, botID string, limit int) ([]model.Outbox, map[string][]model.OutboxTarget, error) {
	q := s.handle.Read().WithContext(ctx).
		Model(&model.OutboxTarget{}).
		Joins("JOIN outbox ON outbox.id = outbox_targets.outbox_id").
		Where("outbox.resolved_at IS NULL").
		Where(outboxTargetUncertainWhere("outbox_targets"), model.OutboxTargetStatusFailed)
	if botID != "" {
		q = q.Where("outbox.bot_id = ?", botID)
	}
	var targets []model.OutboxTarget
	if err := q.Order("outbox.updated_at DESC, outbox.id DESC, outbox_targets.position ASC").Find(&targets).Error; err != nil {
		return nil, nil, err
	}
	flaggedByOutbox := map[string][]model.OutboxTarget{}
	var outboxIDs []string
	for _, tgt := range targets {
		isFlagged := tgt.OutcomeUnknown
		if !isFlagged && tgt.Status == model.OutboxTargetStatusFailed && len(tgt.MessageIDs) > 0 {
			isFlagged = true
		}
		if !isFlagged {
			continue
		}
		if _, exists := flaggedByOutbox[tgt.OutboxID]; !exists {
			if limit > 0 && len(outboxIDs) >= limit {
				continue
			}
			outboxIDs = append(outboxIDs, tgt.OutboxID)
		}
		flaggedByOutbox[tgt.OutboxID] = append(flaggedByOutbox[tgt.OutboxID], tgt)
	}
	if len(outboxIDs) == 0 {
		return []model.Outbox{}, map[string][]model.OutboxTarget{}, nil
	}
	var tasks []model.Outbox
	if err := s.handle.Read().WithContext(ctx).
		Where("id IN ?", outboxIDs).
		Order("updated_at DESC, id DESC").
		Find(&tasks).Error; err != nil {
		return nil, nil, err
	}
	return tasks, flaggedByOutbox, nil
}

// AttentionAutomations returns expired once Automations needing attention.
func (s *Store) AttentionAutomations(ctx context.Context, botID string, limit int) (expiredOnce []model.Automation, err error) {
	eq := s.handle.Read().WithContext(ctx).Model(&model.Automation{}).
		Where("trigger = ? AND enabled = false AND schedule_error <> ''", "once")
	if botID != "" {
		eq = eq.Where("bot_id = ?", botID)
	}
	if limit > 0 {
		eq = eq.Limit(limit)
	}
	expiredOnce = []model.Automation{}
	if err := eq.Order("updated_at DESC, id DESC").Find(&expiredOnce).Error; err != nil {
		return nil, err
	}
	return expiredOnce, nil
}

// AutomationsByIDs batch-loads Automations by ID for attention projection hydration.
func (s *Store) AutomationsByIDs(ctx context.Context, ids []base.TaskID) (map[base.TaskID]model.Automation, error) {
	out := make(map[base.TaskID]model.Automation, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	var rows []model.Automation
	if err := s.handle.Read().WithContext(ctx).Where("id IN ?", ids).Find(&rows).Error; err != nil {
		return nil, err
	}
	for _, r := range rows {
		out[r.ID] = r
	}
	return out, nil
}

// ResolvedAttentionMorningDB keyset-paginates terminal outbox and pending_actions strictly within morning.db
// ordered by updated_at DESC, id DESC (never crossing into workflow.db).
func (s *Store) ResolvedAttentionMorningDB(
	ctx context.Context,
	botID string,
	keyword string,
	beforeUpdatedAt *time.Time,
	beforeID string,
	limit int,
) (keys []ResolvedAttentionKey, outboxByID map[string]model.Outbox, actionsByID map[base.PendingActionID]model.PendingAction, hasMore bool, err error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	outboxTerms := []string{
		model.OutboxStatusDone,
		model.OutboxStatusFailed,
		model.OutboxStatusPartial,
		model.OutboxStatusCanceled,
	}
	actionTerms := []string{
		model.PendingActionStateSucceeded,
		model.PendingActionStateFailedNoEffect,
		model.PendingActionStateRejected,
		model.PendingActionStateExpired,
		model.PendingActionStateCanceled,
		model.PendingActionStateResolved,
	}

	var obWhere []string
	var obArgs []any
	obWhere = append(obWhere, "status IN ?")
	obArgs = append(obArgs, outboxTerms)
	obWhere = append(obWhere, outboxResolvedWhere)
	obArgs = append(obArgs, model.OutboxTargetStatusFailed)
	if botID != "" {
		obWhere = append(obWhere, "bot_id = ?")
		obArgs = append(obArgs, botID)
	}
	if kw := strings.TrimSpace(keyword); kw != "" {
		pat := "%" + strings.ToLower(kw) + "%"
		obWhere = append(obWhere, "(LOWER(name) LIKE ? OR LOWER(reason) LIKE ? OR LOWER(id) LIKE ?)")
		obArgs = append(obArgs, pat, pat, pat)
	}

	var paWhere []string
	var paArgs []any
	paWhere = append(paWhere, "state IN ?")
	paArgs = append(paArgs, actionTerms)
	if botID != "" {
		paWhere = append(paWhere, "bot_id = ?")
		paArgs = append(paArgs, botID)
	}
	if kw := strings.TrimSpace(keyword); kw != "" {
		pat := "%" + strings.ToLower(kw) + "%"
		paWhere = append(paWhere, "(LOWER(tool_id) LIKE ? OR LOWER(tool_title) LIKE ? OR LOWER(id) LIKE ?)")
		paArgs = append(paArgs, pat, pat, pat)
	}

	unionSQL := "SELECT kind, id, updated_at FROM (" +
		"SELECT 'outbox' AS kind, id, updated_at FROM outbox WHERE " + strings.Join(obWhere, " AND ") +
		" UNION ALL " +
		"SELECT 'pending_action' AS kind, id, updated_at FROM pending_actions WHERE " + strings.Join(paWhere, " AND ") +
		") AS resolved_items"
	args := append(obArgs, paArgs...)
	if beforeUpdatedAt != nil && beforeID != "" {
		cursorTime := sqltype.NormalizeTime(*beforeUpdatedAt)
		unionSQL += " WHERE (updated_at < ? OR (updated_at = ? AND id < ?))"
		args = append(args, cursorTime, cursorTime, beforeID)
	}
	unionSQL += " ORDER BY updated_at DESC, id DESC LIMIT ?"
	args = append(args, limit+1)

	var rows []ResolvedAttentionKey
	if err := s.handle.Read().WithContext(ctx).Raw(unionSQL, args...).Scan(&rows).Error; err != nil {
		return nil, nil, nil, false, err
	}
	if len(rows) > limit {
		hasMore = true
		rows = rows[:limit]
	}

	outboxByID = make(map[string]model.Outbox)
	actionsByID = make(map[base.PendingActionID]model.PendingAction)
	var obIDs []string
	var paIDs []base.PendingActionID
	for _, r := range rows {
		switch r.Kind {
		case "outbox":
			obIDs = append(obIDs, r.ID)
		case "pending_action":
			paIDs = append(paIDs, base.PendingActionID(r.ID))
		}
	}
	if len(obIDs) > 0 {
		var obs []model.Outbox
		if err := s.handle.Read().WithContext(ctx).Where("id IN ?", obIDs).Find(&obs).Error; err != nil {
			return nil, nil, nil, false, err
		}
		for _, ob := range obs {
			outboxByID[ob.ID] = ob
		}
	}
	if len(paIDs) > 0 {
		var pas []model.PendingAction
		if err := s.handle.Read().WithContext(ctx).Where("id IN ?", paIDs).Find(&pas).Error; err != nil {
			return nil, nil, nil, false, err
		}
		for _, pa := range pas {
			actionsByID[pa.ID] = pa
		}
	}
	return rows, outboxByID, actionsByID, hasMore, nil
}

// ProducedAttentionCountsByRunIDs batch-counts actionable Outbox items (draft + unresolved outcome_unknown/partial)
// and pending_actions (pending + uncertain, excluding dispatching) produced by each Run ID, matching /api/v1/attention.
func (s *Store) ProducedAttentionCountsByRunIDs(ctx context.Context, runIDs []base.RunID) (map[base.RunID]int64, error) {
	out := make(map[base.RunID]int64, len(runIDs))
	if len(runIDs) == 0 {
		return out, nil
	}
	unique := make([]string, 0, len(runIDs))
	seen := make(map[string]struct{}, len(runIDs))
	for _, id := range runIDs {
		sID := string(id)
		if sID == "" {
			continue
		}
		if _, dup := seen[sID]; dup {
			continue
		}
		seen[sID] = struct{}{}
		unique = append(unique, sID)
	}
	if len(unique) == 0 {
		return out, nil
	}
	type runCount struct {
		RunID string `gorm:"column:run_id"`
		Cnt   int64  `gorm:"column:cnt"`
	}
	actionableStates := []string{
		model.PendingActionStatePending,
		model.PendingActionStateUncertain,
	}
	for chunk := range slices.Chunk(unique, 500) {
		var obCounts []runCount
		if err := s.handle.Read().WithContext(ctx).
			Model(&model.Outbox{}).
			Select("run_id, COUNT(DISTINCT id) AS cnt").
			Where("run_id IN ? AND "+outboxActionableWhere, chunk, model.OutboxStatusDraft, model.OutboxTargetStatusFailed).
			Group("run_id").
			Scan(&obCounts).Error; err != nil {
			return nil, err
		}
		for _, r := range obCounts {
			out[base.RunID(r.RunID)] += r.Cnt
		}
		var paCounts []runCount
		if err := s.handle.Read().WithContext(ctx).
			Model(&model.PendingAction{}).
			Select("run_id, COUNT(*) AS cnt").
			Where("run_id IN ? AND state IN ?", chunk, actionableStates).
			Group("run_id").
			Scan(&paCounts).Error; err != nil {
			return nil, err
		}
		for _, r := range paCounts {
			out[base.RunID(r.RunID)] += r.Cnt
		}
	}
	return out, nil
}

// ProducedAttentionForRun lists actionable Outbox items (draft + unresolved outcome_unknown/partial, deduplicated per Outbox)
// and pending_actions (pending + uncertain, excluding dispatching) created by runID, matching /api/v1/attention.
func (s *Store) ProducedAttentionForRun(ctx context.Context, runID base.RunID) ([]model.RunProducedAttention, error) {
	if runID == "" {
		return nil, nil
	}
	var outboxRows []model.Outbox
	if err := s.handle.Read().WithContext(ctx).
		Where("run_id = ? AND "+outboxActionableWhere, string(runID), model.OutboxStatusDraft, model.OutboxTargetStatusFailed).
		Order("created_at DESC, id DESC").
		Find(&outboxRows).Error; err != nil {
		return nil, err
	}
	actionableStates := []string{
		model.PendingActionStatePending,
		model.PendingActionStateUncertain,
	}
	var actionRows []model.PendingAction
	if err := s.handle.Read().WithContext(ctx).
		Where("run_id = ? AND state IN ?", runID, actionableStates).
		Order("created_at DESC, id DESC").
		Find(&actionRows).Error; err != nil {
		return nil, err
	}
	out := make([]model.RunProducedAttention, 0, len(outboxRows)+len(actionRows))
	for _, ob := range outboxRows {
		bucket := "outbox"
		if ob.Status != model.OutboxStatusDraft {
			bucket = "attention"
		}
		out = append(out, model.RunProducedAttention{
			Kind:   "outbox",
			ID:     ob.ID,
			Title:  cmp.Or(strings.TrimSpace(ob.Name), strings.TrimSpace(ob.HoldReason), ob.ID),
			Status: ob.Status,
			Bucket: bucket,
		})
	}
	for _, pa := range actionRows {
		bucket := "action"
		if pa.State == model.PendingActionStateUncertain {
			bucket = "attention"
		}
		out = append(out, model.RunProducedAttention{
			Kind:   "pending_action",
			ID:     string(pa.ID),
			Title:  cmp.Or(strings.TrimSpace(pa.ToolTitle), pa.ToolID),
			Status: pa.State,
			Bucket: bucket,
		})
	}
	return out, nil
}

// RunIDsWithProducedEffectsIn reports which of the supplied candidate Run IDs produced at least one Outbox
// record or pending_action in morning.db, without any global row cap.
func (s *Store) RunIDsWithProducedEffectsIn(ctx context.Context, runIDs []base.RunID) (map[base.RunID]bool, error) {
	out := make(map[base.RunID]bool)
	if len(runIDs) == 0 {
		return out, nil
	}
	unique := make([]string, 0, len(runIDs))
	seen := make(map[string]struct{}, len(runIDs))
	for _, id := range runIDs {
		sID := string(id)
		if sID == "" {
			continue
		}
		if _, dup := seen[sID]; dup {
			continue
		}
		seen[sID] = struct{}{}
		unique = append(unique, sID)
	}
	for chunk := range slices.Chunk(unique, 500) {
		var obIDs []string
		if err := s.handle.Read().WithContext(ctx).
			Model(&model.Outbox{}).
			Distinct("run_id").
			Where("run_id IN ?", chunk).
			Pluck("run_id", &obIDs).Error; err != nil {
			return nil, err
		}
		for _, id := range obIDs {
			out[base.RunID(id)] = true
		}
		var paIDs []string
		if err := s.handle.Read().WithContext(ctx).
			Model(&model.PendingAction{}).
			Distinct("run_id").
			Where("run_id IN ?", chunk).
			Pluck("run_id", &paIDs).Error; err != nil {
			return nil, err
		}
		for _, id := range paIDs {
			out[base.RunID(id)] = true
		}
	}
	return out, nil
}

// RunIDsWithProducedEffects returns distinct Run IDs that produced any Outbox record or pending_action,
// optionally scoped by botID and strictly before beforeRunID (newest-first, bounded by limit).
func (s *Store) RunIDsWithProducedEffects(ctx context.Context, botID string, beforeRunID base.RunID, limit int) ([]base.RunID, error) {
	if limit <= 0 || limit > 2000 {
		limit = 2000
	}
	var obWhere []string
	var obArgs []any
	obWhere = append(obWhere, "run_id <> ''")
	if botID != "" {
		obWhere = append(obWhere, "bot_id = ?")
		obArgs = append(obArgs, botID)
	}
	if beforeRunID != "" {
		obWhere = append(obWhere, "run_id < ?")
		obArgs = append(obArgs, string(beforeRunID))
	}

	var paWhere []string
	var paArgs []any
	paWhere = append(paWhere, "run_id <> ''")
	if botID != "" {
		paWhere = append(paWhere, "bot_id = ?")
		paArgs = append(paArgs, botID)
	}
	if beforeRunID != "" {
		paWhere = append(paWhere, "run_id < ?")
		paArgs = append(paArgs, string(beforeRunID))
	}

	rawSQL := "SELECT run_id FROM (" +
		"SELECT DISTINCT run_id FROM outbox WHERE " + strings.Join(obWhere, " AND ") +
		" UNION " +
		"SELECT DISTINCT run_id FROM pending_actions WHERE " + strings.Join(paWhere, " AND ") +
		") AS effect_runs ORDER BY run_id DESC LIMIT ?"
	args := append(obArgs, paArgs...)
	args = append(args, limit)

	var ids []base.RunID
	if err := s.handle.Read().WithContext(ctx).Raw(rawSQL, args...).Scan(&ids).Error; err != nil {
		return nil, err
	}
	return ids, nil
}
