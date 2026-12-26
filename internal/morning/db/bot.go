package db

import (
	"context"
	stderrors "errors"
	"slices"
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

// CanceledPendingAction carries identifying fields of a pending action canceled when a Bot is disabled.
type CanceledPendingAction struct {
	ID           base.PendingActionID
	AutomationID base.TaskID
	RunID        base.RunID
}

// BotDisableTxResult carries the committed DB mutation summary and post-commit cancellation targets.
type BotDisableTxResult struct {
	Bot                          model.Bot
	StopEpoch                    int64
	CanceledQueuedRuns           int64
	CanceledEvents               int64
	CanceledOutboxTargets        int64
	CanceledPendingActions       int64
	CanceledPendingActionsDetail []CanceledPendingAction
	ClaimedRunIDs                []base.RunID
	AutomationIDs                []base.TaskID
	ChatSessionIDs               []string
}

// BotEnableTxResult carries the updated Bot and expired once schedule count after re-enabling.
type BotEnableTxResult struct {
	Bot                  model.Bot
	ExpiredOnceSchedules int64
}

// CreateBot inserts a new Bot row and rejects duplicate slugs with ErrConflict.
func (s *Store) CreateBot(ctx context.Context, row *model.Bot) error {
	return s.writeTx(ctx, func(tx *gorm.DB) error {
		return createBotTx(tx, row)
	})
}

func createBotTx(tx *gorm.DB, row *model.Bot) error {
	bindings, encoded, err := parseAndNormalizeMCPBindingsJSON(row.MCPBindings)
	if err != nil {
		return err
	}
	if len(bindings) > 0 {
		if row.OwnerPlugin != "" {
			return errors.ErrInvalidArgument.New("Plugin-managed bots cannot bind MCP servers.")
		}
		if err := lockMCPServersForBindingsTx(tx, bindings); err != nil {
			return err
		}
	}
	row.MCPBindings = encoded

	err = tx.Create(row).Error
	if database.Classify(err) == database.Unique {
		return errors.ErrConflict.New("A Bot with this slug already exists.")
	}
	if err == nil {
		row.ApplyEffectiveState()
	}
	return err
}

// CreateBotTx inserts a new Bot row inside an active workspace transaction.
func (w *WorkspaceTx) CreateBotTx(row *model.Bot) error {
	return createBotTx(w.tx, row)
}

// BotSlugExistsTx reports whether a Bot with the given slug already exists inside an active workspace transaction.
func (w *WorkspaceTx) BotSlugExistsTx(slug string) (bool, error) {
	var count int64
	if err := w.tx.Model(&model.Bot{}).Where("slug = ?", slug).Count(&count).Error; err != nil {
		return false, err
	}
	return count > 0, nil
}

// PluginBots lists all Bots owned by ownerPlugin (with raw Enabled preserved in UserEnabled).
func (s *Store) PluginBots(ctx context.Context, ownerPlugin string) ([]model.Bot, error) {
	if ownerPlugin == "" {
		return []model.Bot{}, nil
	}
	var rows []model.Bot
	if err := s.readDB(ctx).Where("owner_plugin = ?", ownerPlugin).Order("owner_key ASC, id ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	for i := range rows {
		rows[i].ApplyEffectiveState()
	}
	return rows, nil
}

// PluginBotsTx reads all raw Bot rows owned by ownerPlugin inside an active workspace transaction.
func (w *WorkspaceTx) PluginBotsTx(ownerPlugin string) ([]model.Bot, error) {
	if ownerPlugin == "" {
		return []model.Bot{}, nil
	}
	var rows []model.Bot
	err := w.tx.Where("owner_plugin = ?", ownerPlugin).Order("owner_key ASC, id ASC").Find(&rows).Error
	return rows, err
}

// UpdatePluginBotTx updates supplied columns of a plugin-owned Bot inside an active workspace transaction.
func (w *WorkspaceTx) UpdatePluginBotTx(id base.BotID, fields map[string]any) error {
	writeFields := fields
	if bindings, encoded, hasBindings, err := extractMCPBindingsField(fields); err != nil {
		return err
	} else if hasBindings {
		if len(bindings) > 0 {
			return errors.ErrInvalidArgument.New("Plugin-managed bots cannot bind MCP servers.")
		}
		writeFields = cloneFieldsWithMCPBindings(fields, encoded)
	}
	return w.tx.Model(&model.Bot{}).Where("id = ?", id).Updates(writeFields).Error
}

// BotRaw reads a single Bot by ID without applying !Suspended onto Enabled (for plugin sync / detach checks).
func (w *WorkspaceTx) BotRaw(id base.BotID) (model.Bot, error) {
	var row model.Bot
	err := w.tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", id).First(&row).Error
	return row, lookupError(err)
}

// BotSlugExists reports whether a Bot with the given slug already exists in the bots table.
func (s *Store) BotSlugExists(ctx context.Context, slug string) (bool, error) {
	var count int64
	if err := s.handle.Read().WithContext(ctx).Model(&model.Bot{}).Where("slug = ?", slug).Count(&count).Error; err != nil {
		return false, err
	}
	return count > 0, nil
}

// BotAutomationCount returns the number of Automations referencing a single Bot.
func (s *Store) BotAutomationCount(ctx context.Context, id base.BotID) (int64, error) {
	var count int64
	if err := s.handle.Read().WithContext(ctx).Model(&model.Automation{}).Where("bot_id = ?", id).Count(&count).Error; err != nil {
		return 0, err
	}
	return count, nil
}

// BotAutomationCounts batch-counts Automations referencing each Bot ID via a single GROUP BY query.
func (s *Store) BotAutomationCounts(ctx context.Context, ids []base.BotID) (map[base.BotID]int64, error) {
	out := make(map[base.BotID]int64, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	unique := slices.Clone(ids)
	slices.Sort(unique)
	unique = slices.Compact(unique)
	type countRow struct {
		BotID base.BotID `gorm:"column:bot_id"`
		Cnt   int64      `gorm:"column:cnt"`
	}
	for chunk := range slices.Chunk(unique, 500) {
		var rows []countRow
		if err := s.handle.Read().WithContext(ctx).
			Model(&model.Automation{}).
			Select("bot_id, COUNT(*) AS cnt").
			Where("bot_id IN ?", chunk).
			Group("bot_id").
			Scan(&rows).Error; err != nil {
			return nil, err
		}
		for _, r := range rows {
			out[r.BotID] = r.Cnt
		}
	}
	return out, nil
}

// Bot reads a single Bot by ID with effective availability applied (Enabled = UserEnabled && !Suspended).
func (s *Store) Bot(ctx context.Context, id base.BotID) (model.Bot, error) {
	var row model.Bot
	err := s.readDB(ctx).Where("id = ?", id).First(&row).Error
	if err == nil {
		row.ApplyEffectiveState()
	}
	return row, lookupError(err)
}

// BotSoul best-effort reads a Bot's SOUL document.
// Plugin-owned Bots return bots.soul directly without falling back to Library.
// User Bots read from the shared Library; missing or non-document SOUL paths return empty string.
func (s *Store) BotSoul(ctx context.Context, bot model.Bot) string {
	if bot.OwnerPlugin != "" {
		return bot.Soul
	}
	if s == nil {
		return ""
	}
	soulPath := strings.TrimSpace(bot.SoulPath)
	if soulPath == "" && strings.TrimSpace(bot.Slug) != "" {
		soulPath = model.DefaultBotSoulPath(strings.TrimSpace(bot.Slug))
	}
	if soulPath == "" {
		return ""
	}
	var content string
	_ = s.WorkspaceRead(ctx, func(w *WorkspaceTx) error {
		node, err := w.Node(model.WorkspaceTarget{Path: soulPath})
		if err != nil || node.Kind != "document" {
			return err
		}
		content = node.Content
		return nil
	})
	return content
}

// BotBySlug reads a single Bot by its unique slug.
func (s *Store) BotBySlug(ctx context.Context, slug string) (model.Bot, error) {
	row, err := gorm.G[model.Bot](s.handle.Read()).Where("slug = ?", slug).First(ctx)
	if err == nil {
		row.ApplyEffectiveState()
	}
	return row, lookupError(err)
}

// Bots lists all Bots ordered by ascending ID, optionally filtered by effective enabled state.
func (s *Store) Bots(ctx context.Context, enabled *bool) ([]model.Bot, error) {
	q := s.handle.Read().WithContext(ctx).Model(&model.Bot{})
	if enabled != nil {
		if *enabled {
			q = q.Where("enabled = true AND suspended = false")
		} else {
			q = q.Where("enabled = false OR suspended = true")
		}
	}
	rows := []model.Bot{}
	err := q.Order("id ASC").Find(&rows).Error
	for i := range rows {
		rows[i].ApplyEffectiveState()
	}
	return rows, err
}

// BotsByIDs batch-reads Bots by ID for response hydration.
func (s *Store) BotsByIDs(ctx context.Context, ids []base.BotID) (map[base.BotID]model.Bot, error) {
	out := make(map[base.BotID]model.Bot, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	unique := slices.Clone(ids)
	slices.Sort(unique)
	unique = slices.Compact(unique)
	for chunk := range slices.Chunk(unique, 500) {
		var rows []model.Bot
		if err := s.handle.Read().WithContext(ctx).Where("id IN ?", chunk).Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, row := range rows {
			row.ApplyEffectiveState()
			out[row.ID] = row
		}
	}
	return out, nil
}

// BotReferences returns the IDs of Automations and Chat sessions currently bound to a Bot.
func (s *Store) BotReferences(ctx context.Context, id base.BotID) (model.BotReferences, error) {
	db := s.handle.Read().WithContext(ctx)
	var autoIDs []string
	if err := db.Model(&model.Automation{}).Where("bot_id = ?", id).Order("id ASC").Pluck("id", &autoIDs).Error; err != nil {
		return model.BotReferences{}, err
	}
	var sessIDs []string
	if err := db.Model(&model.ChatSession{}).Where("bot_id = ?", string(id)).Order("id ASC").Pluck("id", &sessIDs).Error; err != nil {
		return model.BotReferences{}, err
	}
	if autoIDs == nil {
		autoIDs = []string{}
	}
	if sessIDs == nil {
		sessIDs = []string{}
	}
	return model.BotReferences{
		AutomationIDs:  autoIDs,
		ChatSessionIDs: sessIDs,
	}, nil
}

// UpdateBot writes supplied columns and returns the refreshed Bot row with effective availability applied.
func (s *Store) UpdateBot(ctx context.Context, id base.BotID, fields map[string]any) (model.Bot, error) {
	bindings, encoded, hasBindings, err := extractMCPBindingsField(fields)
	if err != nil {
		return model.Bot{}, err
	}
	writeFields := fields
	if hasBindings {
		writeFields = cloneFieldsWithMCPBindings(fields, encoded)
	}
	var updated model.Bot
	err = s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if hasBindings && len(bindings) > 0 {
			var existing struct {
				ID          base.BotID `gorm:"column:id"`
				OwnerPlugin string     `gorm:"column:owner_plugin"`
			}
			if err := tx.Model(&model.Bot{}).Select("id", "owner_plugin").Where("id = ?", id).First(&existing).Error; err != nil {
				return lookupError(err)
			}
			ownerPlugin := existing.OwnerPlugin
			if v, ok := writeFields["owner_plugin"].(string); ok {
				ownerPlugin = v
			}
			if ownerPlugin != "" {
				return errors.ErrInvalidArgument.New("Plugin-managed bots cannot bind MCP servers.")
			}
			if err := lockMCPServersForBindingsTx(tx, bindings); err != nil {
				return err
			}
			res := tx.Model(&model.Bot{}).Where("id = ? AND owner_plugin = ''", id).Updates(writeFields)
			if database.Classify(res.Error) == database.Unique {
				return errors.ErrConflict.New("A Bot with this slug already exists.")
			}
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 0 {
				var check struct {
					OwnerPlugin string `gorm:"column:owner_plugin"`
				}
				if cErr := tx.Model(&model.Bot{}).Select("owner_plugin").Where("id = ?", id).First(&check).Error; cErr != nil {
					return lookupError(cErr)
				}
				return errors.ErrInvalidArgument.New("Plugin-managed bots cannot bind MCP servers.")
			}
			return lookupError(tx.First(&updated, "id = ?", id).Error)
		}

		res := tx.Model(&model.Bot{}).Where("id = ?", id).Updates(writeFields)
		if database.Classify(res.Error) == database.Unique {
			return errors.ErrConflict.New("A Bot with this slug already exists.")
		}
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return errors.ErrNotFound
		}
		return lookupError(tx.First(&updated, "id = ?", id).Error)
	})
	if err == nil {
		updated.ApplyEffectiveState()
	}
	return updated, err
}

// DeleteBot deletes an unreferenced Bot or returns BotReferenceConflictError listing referencing Automations and Chat sessions.
func (s *Store) DeleteBot(ctx context.Context, id base.BotID) error {
	return s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var bot model.Bot
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&bot, "id = ?", id).Error; err != nil {
			return lookupError(err)
		}
		var autoIDs []string
		if err := tx.Model(&model.Automation{}).Where("bot_id = ?", id).Order("id ASC").Pluck("id", &autoIDs).Error; err != nil {
			return err
		}
		var sessIDs []string
		if err := tx.Model(&model.ChatSession{}).Where("bot_id = ?", string(id)).Order("id ASC").Pluck("id", &sessIDs).Error; err != nil {
			return err
		}
		if len(autoIDs) > 0 || len(sessIDs) > 0 {
			if autoIDs == nil {
				autoIDs = []string{}
			}
			if sessIDs == nil {
				sessIDs = []string{}
			}
			return &model.BotReferenceConflictError{
				BotID: id,
				References: model.BotReferences{
					AutomationIDs:  autoIDs,
					ChatSessionIDs: sessIDs,
				},
			}
		}
		res := tx.Where("id = ?", id).Delete(&model.Bot{})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return errors.ErrNotFound
		}
		return nil
	})
}

// DisableBot atomically disables a Bot, increments stop_epoch, cancels queued runs, unstarted event executions,
// and automatic non-draft pending outbox targets in a single short morning.db write transaction.
func (s *Store) DisableBot(ctx context.Context, id base.BotID, now time.Time) (BotDisableTxResult, error) {
	var out BotDisableTxResult
	err := s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var txErr error
		out, txErr = disableBotTx(tx, id, now)
		return txErr
	})
	return out, err
}

// DisableBotTx disables a Bot and cancels its pending DB work inside an existing WorkspaceTx (used by Detach).
func (w *WorkspaceTx) DisableBotTx(id base.BotID, now time.Time) (BotDisableTxResult, error) {
	return disableBotTx(w.tx, id, now)
}

// SuspendBotTx marks a plugin-owned Bot suspended=true (never modifying user enabled) and runs the DB stop cascade.
func (w *WorkspaceTx) SuspendBotTx(id base.BotID, now time.Time) (BotDisableTxResult, error) {
	return stopBotTx(w.tx, id, false, true, now)
}

// SuspendPluginBotsTx marks every Bot owned by ownerPlugin as suspended=true and cancels pending DB work,
// returning post-commit cancellation targets without altering user-controlled enabled flags.
func (w *WorkspaceTx) SuspendPluginBotsTx(ownerPlugin string, now time.Time) ([]BotDisableTxResult, error) {
	if ownerPlugin == "" {
		return nil, nil
	}
	bots, err := w.PluginBotsTx(ownerPlugin)
	if err != nil {
		return nil, err
	}
	var out []BotDisableTxResult
	for _, b := range bots {
		res, sErr := stopBotTx(w.tx, b.ID, false, true, now)
		if sErr != nil {
			return nil, sErr
		}
		out = append(out, res)
	}
	return out, nil
}

// UninstallPluginBotsTx stops all work for every Bot owned by ownerPlugin, disables referencing user-owned
// automations with a clear reason, unbinds referencing Chat sessions (preserving their frozen personas),
// and deletes the plugin-owned Bot rows inside the caller's WorkspaceTx.
func (w *WorkspaceTx) UninstallPluginBotsTx(ownerPlugin string, now time.Time) ([]BotDisableTxResult, error) {
	if ownerPlugin == "" {
		return nil, nil
	}
	now = sqltype.NormalizeTime(now)
	bots, err := w.PluginBotsTx(ownerPlugin)
	if err != nil {
		return nil, err
	}
	var out []BotDisableTxResult
	reason := "Plugin \"" + ownerPlugin + "\" was uninstalled; bound bot removed"
	for _, b := range bots {
		res, sErr := stopBotTx(w.tx, b.ID, false, true, now)
		if sErr != nil {
			return nil, sErr
		}
		out = append(out, res)

		var userAutoIDs []base.TaskID
		if err := w.tx.Model(&model.Automation{}).Where("bot_id = ? AND owner_plugin = ''", b.ID).Order("id ASC").Pluck("id", &userAutoIDs).Error; err != nil {
			return nil, err
		}
		if len(userAutoIDs) > 0 {
			if err := w.tx.Model(&model.Automation{}).Where("id IN ?", userAutoIDs).Updates(map[string]any{
				"enabled":        false,
				"bot_id":         "",
				"next_run_at":    time.Time{},
				"schedule_error": reason,
				"updated_at":     now,
			}).Error; err != nil {
				return nil, err
			}
			for _, aid := range userAutoIDs {
				if err := cancelLane(w.tx, aid, reason); err != nil {
					return nil, err
				}
			}
		}

		if err := w.tx.Model(&model.ChatSession{}).Where("bot_id = ?", string(b.ID)).Update("bot_id", "").Error; err != nil {
			return nil, err
		}

		if err := w.tx.Where("id = ?", b.ID).Delete(&model.Bot{}).Error; err != nil {
			return nil, err
		}
	}
	return out, nil
}

func disableBotTx(tx *gorm.DB, id base.BotID, now time.Time) (BotDisableTxResult, error) {
	return stopBotTx(tx, id, true, false, now)
}

func stopBotTx(tx *gorm.DB, id base.BotID, setDisabled bool, setSuspended bool, now time.Time) (BotDisableTxResult, error) {
	now = sqltype.NormalizeTime(now)
	var out BotDisableTxResult
	var bot model.Bot
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&bot, "id = ?", id).Error; err != nil {
		return out, lookupError(err)
	}
	newEpoch := bot.StopEpoch + 1
	updates := map[string]any{
		"stop_epoch": newEpoch,
		"updated_at": now,
	}
	if setDisabled {
		updates["enabled"] = false
		bot.Enabled = false
	}
	if setSuspended {
		updates["suspended"] = true
		bot.Suspended = true
	}
	if err := tx.Model(&model.Bot{}).Where("id = ?", id).Updates(updates).Error; err != nil {
		return out, err
	}
	bot.StopEpoch = newEpoch
	bot.UpdatedAt = now
	bot.ApplyEffectiveState()
	out.Bot = bot
	out.StopEpoch = newEpoch

	var autoIDs []base.TaskID
	if err := tx.Model(&model.Automation{}).Where("bot_id = ?", id).Order("id ASC").Pluck("id", &autoIDs).Error; err != nil {
		return out, err
	}
	out.AutomationIDs = autoIDs

	queuedQ := tx.Model(&model.RunAssignment{}).Where("status = ?", "queued")
	if len(autoIDs) > 0 {
		queuedQ = queuedQ.Where("bot_id = ? OR automation_id IN ?", string(id), autoIDs)
	} else {
		queuedQ = queuedQ.Where("bot_id = ?", string(id))
	}
	queuedRes := queuedQ.Updates(assignmentEnd("canceled", "Bot disabled"))
	if queuedRes.Error != nil {
		return out, queuedRes.Error
	}
	out.CanceledQueuedRuns = queuedRes.RowsAffected

	claimedQ := tx.Model(&model.RunAssignment{}).Where("status = ?", "claimed")
	if len(autoIDs) > 0 {
		claimedQ = claimedQ.Where("bot_id = ? OR automation_id IN ?", string(id), autoIDs)
	} else {
		claimedQ = claimedQ.Where("bot_id = ?", string(id))
	}
	if err := claimedQ.Order("id ASC").Pluck("id", &out.ClaimedRunIDs).Error; err != nil {
		return out, err
	}

	evQ := tx.Model(&model.EventExecution{}).
		Where("status IN ?", []string{"queued", "deferred", "retrying", "run_failed"})
	if len(autoIDs) > 0 {
		evQ = evQ.Where("bot_id = ? OR automation_id IN ?", string(id), autoIDs)
	} else {
		evQ = evQ.Where("bot_id = ?", string(id))
	}
	evRes := evQ.Updates(map[string]any{
		"status":     "canceled",
		"reason":     "bot_disabled",
		"updated_at": now,
	})
	if evRes.Error != nil {
		return out, evRes.Error
	}
	out.CanceledEvents = evRes.RowsAffected

	outboxQ := tx.Model(&model.Outbox{}).
		Where("status IN ? AND approved_by = ''", []string{model.OutboxStatusPending, model.OutboxStatusScheduled, model.OutboxStatusRunning})
	if len(autoIDs) > 0 {
		autoStrings := make([]string, len(autoIDs))
		for i, aid := range autoIDs {
			autoStrings[i] = string(aid)
		}
		outboxQ = outboxQ.Where("bot_id = ? OR automation_id IN ?", string(id), autoStrings)
	} else {
		outboxQ = outboxQ.Where("bot_id = ?", string(id))
	}
	var outboxIDs []string
	if err := outboxQ.Order("id ASC").Pluck("id", &outboxIDs).Error; err != nil {
		return out, err
	}
	for _, oid := range outboxIDs {
		task, err := lockOutboxTask(tx, oid)
		if err != nil {
			if stderrors.Is(err, errors.ErrNotFound) {
				continue
			}
			return out, err
		}
		if task.ApprovedBy != "" || (task.Status != model.OutboxStatusPending && task.Status != model.OutboxStatusScheduled && task.Status != model.OutboxStatusRunning) {
			continue
		}
		canceled := tx.Model(&model.OutboxTarget{}).
			Where("outbox_id = ? AND status = ?", oid, model.OutboxTargetStatusPending).
			Updates(map[string]any{
				"status":        model.OutboxTargetStatusCanceled,
				"cancel_reason": model.OutboxCancelBotDisabled,
				"finished_at":   now,
			})
		if canceled.Error != nil {
			return out, canceled.Error
		}
		if canceled.RowsAffected == 0 {
			continue
		}
		out.CanceledOutboxTargets += canceled.RowsAffected
		if task.Status == model.OutboxStatusScheduled {
			if err := tx.Model(&model.Outbox{}).Where("id = ?", oid).Updates(map[string]any{
				"status":           model.OutboxStatusCanceled,
				"cancel_requested": true,
				"cancel_reason":    model.OutboxCancelBotDisabled,
				"canceled_count":   task.CanceledCount + canceled.RowsAffected,
				"revision":         gorm.Expr("revision + 1"),
				"updated_at":       now,
			}).Error; err != nil {
				return out, err
			}
			continue
		}
		if err := recalcOutbox(tx, oid); err != nil {
			return out, err
		}
	}

	paQ := tx.Model(&model.PendingAction{}).Where("state = ?", model.PendingActionStatePending)
	if len(autoIDs) > 0 {
		paQ = paQ.Where("bot_id = ? OR automation_id IN ?", id, autoIDs)
	} else {
		paQ = paQ.Where("bot_id = ?", id)
	}
	var canceledRows []struct {
		ID           base.PendingActionID `gorm:"column:id"`
		SecretRef    string               `gorm:"column:secret_ref"`
		AutomationID base.TaskID          `gorm:"column:automation_id"`
		RunID        base.RunID           `gorm:"column:run_id"`
	}
	if err := paQ.Select("id", "secret_ref", "automation_id", "run_id").Clauses(clause.Locking{Strength: "UPDATE"}).Order("id ASC").Find(&canceledRows).Error; err != nil {
		return out, err
	}
	if len(canceledRows) > 0 {
		canceledPAIDs := make([]base.PendingActionID, 0, len(canceledRows))
		canceledDetail := make([]CanceledPendingAction, 0, len(canceledRows))
		secretRefs := make([]string, 0, len(canceledRows))
		for _, r := range canceledRows {
			canceledPAIDs = append(canceledPAIDs, r.ID)
			canceledDetail = append(canceledDetail, CanceledPendingAction{
				ID:           r.ID,
				AutomationID: r.AutomationID,
				RunID:        r.RunID,
			})
			if r.SecretRef != "" {
				secretRefs = append(secretRefs, r.SecretRef)
			}
		}
		paRes := tx.Model(&model.PendingAction{}).
			Where("id IN ? AND state = ?", canceledPAIDs, model.PendingActionStatePending).
			Updates(map[string]any{
				"state":         model.PendingActionStateCanceled,
				"error_message": "Bot disabled",
				"updated_at":    now,
			})
		if paRes.Error != nil {
			return out, paRes.Error
		}
		if err := deleteApprovalSecretsTx(tx, secretRefs); err != nil {
			return out, err
		}
		out.CanceledPendingActions = paRes.RowsAffected
		out.CanceledPendingActionsDetail = canceledDetail
	}

	if err := tx.Model(&model.ChatSession{}).Where("bot_id = ?", string(id)).Order("id ASC").Pluck("id", &out.ChatSessionIDs).Error; err != nil {
		return out, err
	}
	return out, nil
}

// ActiveClaimedRunsForBot reads currently claimed Run IDs for a Bot and its Automations (used for post-commit rescan).
func (s *Store) ActiveClaimedRunsForBot(ctx context.Context, id base.BotID) ([]base.RunID, error) {
	var autoIDs []base.TaskID
	if err := s.handle.Read().WithContext(ctx).Model(&model.Automation{}).Where("bot_id = ?", id).Pluck("id", &autoIDs).Error; err != nil {
		return nil, err
	}
	q := s.handle.Read().WithContext(ctx).Model(&model.RunAssignment{}).Where("status = ?", "claimed")
	if len(autoIDs) > 0 {
		q = q.Where("bot_id = ? OR automation_id IN ?", string(id), autoIDs)
	} else {
		q = q.Where("bot_id = ?", string(id))
	}
	var ids []base.RunID
	err := q.Order("id ASC").Pluck("id", &ids).Error
	return ids, err
}

// lockBotForBindingTx verifies a Bot exists and acquires a SHARE lock inside tx so concurrent DeleteBot cannot race past binding commits.
func lockBotForBindingTx(tx *gorm.DB, id base.BotID) error {
	if id == "" {
		return nil
	}
	var bot model.Bot
	err := tx.Select("id").Clauses(clause.Locking{Strength: "SHARE"}).First(&bot, "id = ?", id).Error
	return lookupError(err)
}

// verifyBotActiveTx verifies inside tx under a SHARE lock that the referenced Bot exists, is enabled and not suspended, and matches expectedEpoch (including 0).
func verifyBotActiveTx(tx *gorm.DB, id base.BotID, expectedEpoch int64) error {
	if id == "" {
		return nil
	}
	var bot model.Bot
	err := tx.Select("id", "enabled", "suspended", "stop_epoch").Clauses(clause.Locking{Strength: "SHARE"}).First(&bot, "id = ?", id).Error
	if stderrors.Is(err, gorm.ErrRecordNotFound) {
		return errors.ErrConflict.New("Bot is unavailable")
	}
	if err != nil {
		return err
	}
	if !bot.Enabled || bot.Suspended || bot.StopEpoch != expectedEpoch {
		return errors.ErrConflict.New("Bot is disabled or stopped")
	}
	return nil
}

// EnableBot re-enables a Bot and reconciles its enabled scheduled Automations using reconcileSchedule in one transaction.
// When the Bot is already enabled, EnableBot is an idempotent no-op and does not touch any scheduled rules.
// reconcileSchedule returns expiredOnce=true when a once rule expired while disabled and was turned off.
func (s *Store) EnableBot(ctx context.Context, id base.BotID, now time.Time, reconcileSchedule func(*model.Automation, time.Time) (bool, error)) (BotEnableTxResult, error) {
	now = sqltype.NormalizeTime(now)
	var out BotEnableTxResult
	err := s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var bot model.Bot
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&bot, "id = ?", id).Error; err != nil {
			return lookupError(err)
		}
		if bot.Enabled {
			bot.ApplyEffectiveState()
			out.Bot = bot
			return nil
		}
		if err := tx.Model(&model.Bot{}).Where("id = ?", id).Updates(map[string]any{
			"enabled":    true,
			"updated_at": now,
		}).Error; err != nil {
			return err
		}
		bot.Enabled = true
		bot.UpdatedAt = now
		bot.ApplyEffectiveState()
		out.Bot = bot

		if reconcileSchedule == nil || bot.Suspended {
			return nil
		}
		var rows []model.Automation
		if err := tx.Where("bot_id = ? AND enabled = true AND suspended = false AND trigger IN ?", id, []string{"once", "interval", "cron"}).Order("id ASC").Find(&rows).Error; err != nil {
			return err
		}
		for i := range rows {
			row := &rows[i]
			origEnabled, origNext, origErr := row.Enabled, row.NextRunAt, row.ScheduleError
			expiredOnce, err := reconcileSchedule(row, now)
			if err != nil {
				return err
			}
			if expiredOnce {
				out.ExpiredOnceSchedules++
			}
			if row.Enabled != origEnabled || !row.NextRunAt.Equal(origNext) || row.ScheduleError != origErr {
				if err := tx.Model(&model.Automation{}).Where("id = ?", row.ID).Updates(map[string]any{
					"enabled":        row.Enabled,
					"next_run_at":    row.NextRunAt,
					"schedule_error": row.ScheduleError,
					"updated_at":     now,
				}).Error; err != nil {
					return err
				}
			}
		}
		return nil
	})
	return out, err
}
