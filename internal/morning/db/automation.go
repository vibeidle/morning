package db

import (
	"context"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// effectiveAutomationEnabledSQL requires the Automation to be enabled and not suspended, any referenced Bot to exist,
// be enabled and not suspended, and any owning plugin package to exist and be enabled (fail-closed on dangling references).
const effectiveAutomationEnabledSQL = "automations.enabled = true AND automations.suspended = false AND (automations.bot_id = '' OR EXISTS (SELECT 1 FROM bots WHERE bots.id = automations.bot_id AND bots.enabled = true AND bots.suspended = false)) AND (automations.owner_plugin = '' OR EXISTS (SELECT 1 FROM plugin_packages WHERE plugin_packages.name = automations.owner_plugin AND plugin_packages.enabled = true))"

// isAutomationEffectivelyEnabledTx checks effectiveEnabled and returns the current Bot stop_epoch inside tx.
func isAutomationEffectivelyEnabledTx(tx *gorm.DB, row model.Automation) (bool, int64, error) {
	if !row.Enabled || row.Suspended {
		return false, 0, nil
	}
	if row.OwnerPlugin != "" {
		var pkg model.PluginPackage
		err := tx.Select("name", "enabled").First(&pkg, "name = ?", row.OwnerPlugin).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return false, 0, nil
		}
		if err != nil {
			return false, 0, err
		}
		if !pkg.Enabled {
			return false, 0, nil
		}
	}
	if row.BotID == "" {
		return true, 0, nil
	}
	var bot model.Bot
	err := tx.Select("id", "enabled", "suspended", "stop_epoch").First(&bot, "id = ?", row.BotID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, 0, nil
	}
	if err != nil {
		return false, 0, err
	}
	return bot.Enabled && !bot.Suspended, bot.StopEpoch, nil
}

// AutomationEffectiveState reports whether an Automation is effectively enabled (including its Bot) and its Bot's current stop_epoch.
func (s *Store) AutomationEffectiveState(ctx context.Context, row model.Automation) (bool, int64, error) {
	return isAutomationEffectivelyEnabledTx(s.handle.Read().WithContext(ctx), row)
}

func prepareAutomationMCPBindingsTx(tx *gorm.DB, row *model.Automation) error {
	bindings, encoded, err := parseAndNormalizeMCPBindingsJSON(row.MCPBindings)
	if err != nil {
		return err
	}
	if len(bindings) > 0 {
		if row.OwnerPlugin != "" {
			return errors.ErrInvalidArgument.New("Plugin-managed automations cannot bind MCP servers.")
		}
		if err := lockMCPServersForBindingsTx(tx, bindings); err != nil {
			return err
		}
	}
	row.MCPBindings = encoded
	return nil
}

// CreateAutomation saves new Automation configuration; the domain service handles defaults.
func (s *Store) CreateAutomation(ctx context.Context, row *model.Automation) error {
	if row.PermissionMode == "" {
		row.PermissionMode = model.ChatPermissionStandard
	}
	err := s.writeTx(ctx, func(tx *gorm.DB) error {
		if err := prepareAutomationMCPBindingsTx(tx, row); err != nil {
			return err
		}
		if row.BotID != "" {
			if err := lockBotForBindingTx(tx, row.BotID); err != nil {
				return err
			}
		}
		return tx.Create(row).Error
	})
	if database.Classify(err) == database.Unique {
		return errors.ErrConflict.New("An Automation with this dedupKey already exists")
	}
	return err
}

// Automation reads the latest configuration, not Run snapshots.
func (s *Store) Automation(ctx context.Context, id base.TaskID) (model.Automation, error) {
	var row model.Automation
	err := s.readDB(ctx).Where("id = ?", id).First(&row).Error
	return row, lookupError(err)
}

// AutomationByDedupKey reads the Automation matching a non-empty dedupKey regardless of enabled state.
func (s *Store) AutomationByDedupKey(ctx context.Context, dedupKey string) (model.Automation, error) {
	if dedupKey == "" {
		return model.Automation{}, errors.ErrNotFound
	}
	var row model.Automation
	err := s.readDB(ctx).Where("dedup_key = ?", dedupKey).First(&row).Error
	return row, lookupError(err)
}

// Automations paginates instance-wide rules by ascending TypeID.
func (s *Store) Automations(ctx context.Context, page model.Page) ([]model.Automation, error) {
	limit, err := page.PageSize()
	if err != nil {
		return nil, err
	}
	q := s.handle.Read().WithContext(ctx)
	rows, err := database.ReadKeyPage[model.Automation](q, "id", page.After, page.Before, limit)
	return rows, err
}

// UpdateAutomation writes only supplied fields, including zero values.
func (s *Store) UpdateAutomation(ctx context.Context, id base.TaskID, fields map[string]any) error {
	return s.writeTx(ctx, func(tx *gorm.DB) error {
		return updateAutomationTx(tx, id, fields)
	})
}

func updateAutomationTx(tx *gorm.DB, id base.TaskID, fields map[string]any) error {
	bindings, encoded, hasBindings, err := extractMCPBindingsField(fields)
	if err != nil {
		return err
	}
	writeFields := fields
	if hasBindings {
		writeFields = cloneFieldsWithMCPBindings(fields, encoded)
	}
	if hasBindings && len(bindings) > 0 {
		var existing struct {
			ID          base.TaskID `gorm:"column:id"`
			OwnerPlugin string      `gorm:"column:owner_plugin"`
		}
		if err := tx.Model(&model.Automation{}).Select("id", "owner_plugin").Where("id = ?", id).First(&existing).Error; err != nil {
			return lookupError(err)
		}
		ownerPlugin := existing.OwnerPlugin
		if v, ok := writeFields["owner_plugin"].(string); ok {
			ownerPlugin = v
		}
		if ownerPlugin != "" {
			return errors.ErrInvalidArgument.New("Plugin-managed automations cannot bind MCP servers.")
		}
		if err := lockMCPServersForBindingsTx(tx, bindings); err != nil {
			return err
		}
	}
	if rawBotID, ok := writeFields["bot_id"]; ok {
		var bid base.BotID
		switch v := rawBotID.(type) {
		case base.BotID:
			bid = v
		case string:
			bid = base.BotID(v)
		}
		if bid != "" {
			if err := lockBotForBindingTx(tx, bid); err != nil {
				return err
			}
		}
	}
	q := tx.Model(&model.Automation{}).Where("id = ?", id)
	if hasBindings && len(bindings) > 0 {
		q = q.Where("owner_plugin = ''")
	}
	r := q.Updates(writeFields)
	if database.Classify(r.Error) == database.Unique {
		return errors.ErrConflict.New("An Automation with this dedupKey already exists")
	}
	if r.Error != nil {
		return r.Error
	}
	if r.RowsAffected == 0 {
		if hasBindings && len(bindings) > 0 {
			var check struct {
				OwnerPlugin string `gorm:"column:owner_plugin"`
			}
			if cErr := tx.Model(&model.Automation{}).Select("owner_plugin").Where("id = ?", id).First(&check).Error; cErr != nil {
				return lookupError(cErr)
			}
			return errors.ErrInvalidArgument.New("Plugin-managed automations cannot bind MCP servers.")
		}
		return errors.ErrNotFound
	}
	if enabled, ok := writeFields["enabled"].(bool); ok && !enabled {
		return cancelLane(tx, id, "Automation disabled")
	}
	return nil
}

// DeleteAutomation deletes work configuration and session states without rewriting existing Runs or call records.
func (s *Store) DeleteAutomation(ctx context.Context, id base.TaskID) error {
	return s.writeTx(ctx, func(tx *gorm.DB) error {
		r := tx.Where("id = ?", id).Delete(&model.Automation{})
		if r.Error != nil {
			return r.Error
		}
		if r.RowsAffected == 0 {
			return errors.ErrNotFound
		}
		if err := cancelLane(tx, id, "Automation deleted"); err != nil {
			return err
		}
		return tx.Where("automation_id = ?", id).Delete(&model.AutomationSessionState{}).Error
	})
}

// AutomationsByOwnerPlugin lists all Automations owned by a plugin package in ascending ID order.
func (s *Store) AutomationsByOwnerPlugin(ctx context.Context, ownerPlugin string) ([]model.Automation, error) {
	if ownerPlugin == "" {
		return []model.Automation{}, nil
	}
	rows := []model.Automation{}
	err := s.readDB(ctx).Where("owner_plugin = ?", ownerPlugin).Order("id").Find(&rows).Error
	return rows, err
}

// PluginAutomations reads all Automations owned by ownerPlugin inside an active workspace transaction.
func (w *WorkspaceTx) PluginAutomations(ownerPlugin string) ([]model.Automation, error) {
	if ownerPlugin == "" {
		return []model.Automation{}, nil
	}
	rows := []model.Automation{}
	err := w.tx.Where("owner_plugin = ?", ownerPlugin).Order("id").Find(&rows).Error
	return rows, err
}

// BotAutomationsTx reads all Automations bound to botID inside an active workspace transaction.
func (w *WorkspaceTx) BotAutomationsTx(botID base.BotID) ([]model.Automation, error) {
	if botID == "" {
		return []model.Automation{}, nil
	}
	rows := []model.Automation{}
	err := w.tx.Where("bot_id = ?", botID).Order("id").Find(&rows).Error
	return rows, err
}

// AutomationTx reads one Automation row by ID inside an active workspace transaction.
func (w *WorkspaceTx) AutomationTx(id base.TaskID) (model.Automation, error) {
	var row model.Automation
	err := w.tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", id).First(&row).Error
	return row, lookupError(err)
}

// CreateAutomationTx inserts a user or detached Automation inside an active workspace transaction.
func (w *WorkspaceTx) CreateAutomationTx(row *model.Automation) error {
	if row.PermissionMode == "" {
		row.PermissionMode = model.ChatPermissionStandard
	}
	if err := prepareAutomationMCPBindingsTx(w.tx, row); err != nil {
		return err
	}
	if row.BotID != "" {
		if err := lockBotForBindingTx(w.tx, row.BotID); err != nil {
			return err
		}
	}
	err := w.tx.Create(row).Error
	if database.Classify(err) == database.Unique {
		return errors.ErrConflict.New("An Automation with this dedupKey already exists")
	}
	return err
}

// SuspendPluginAutomationsTx marks all Automations owned by ownerPlugin as suspended=true and cancels their lanes.
func (w *WorkspaceTx) SuspendPluginAutomationsTx(ownerPlugin string, now time.Time) error {
	if ownerPlugin == "" {
		return nil
	}
	now = sqltype.NormalizeTime(now)
	rows, err := w.PluginAutomations(ownerPlugin)
	if err != nil {
		return err
	}
	if len(rows) > 0 {
		if err := w.tx.Model(&model.Automation{}).Where("owner_plugin = ?", ownerPlugin).Updates(map[string]any{
			"suspended":  true,
			"updated_at": now,
		}).Error; err != nil {
			return err
		}
		for _, row := range rows {
			if err := cancelLane(w.tx, row.ID, "Plugin disabled"); err != nil {
				return err
			}
		}
	}
	return nil
}

// CreatePluginAutomation inserts a plugin-managed Automation inside the active workspace transaction.
func (w *WorkspaceTx) CreatePluginAutomation(row *model.Automation) error {
	if row.PermissionMode == "" {
		row.PermissionMode = model.ChatPermissionStandard
	}
	if err := prepareAutomationMCPBindingsTx(w.tx, row); err != nil {
		return err
	}
	err := w.tx.Create(row).Error
	if database.Classify(err) == database.Unique {
		return errors.ErrConflict.New("An Automation with this dedupKey already exists")
	}
	return err
}

// UpdatePluginAutomation updates supplied columns of a plugin-managed Automation inside the active workspace transaction.
func (w *WorkspaceTx) UpdatePluginAutomation(id base.TaskID, fields map[string]any) error {
	return updateAutomationTx(w.tx, id, fields)
}

// DeletePluginAutomation deletes one plugin-managed Automation, cancels its queued lane, and removes its session states.
func (w *WorkspaceTx) DeletePluginAutomation(id base.TaskID) error {
	if err := w.tx.Where("id = ?", id).Delete(&model.Automation{}).Error; err != nil {
		return err
	}
	if err := cancelLane(w.tx, id, "Plugin automation removed"); err != nil {
		return err
	}
	return w.tx.Where("automation_id = ?", id).Delete(&model.AutomationSessionState{}).Error
}

// DeletePluginAutomations cascade-deletes every Automation owned by ownerPlugin inside the active workspace transaction.
func (w *WorkspaceTx) DeletePluginAutomations(ownerPlugin string) error {
	if ownerPlugin == "" {
		return nil
	}
	rows, err := w.PluginAutomations(ownerPlugin)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if err := w.DeletePluginAutomation(row.ID); err != nil {
			return err
		}
	}
	return nil
}

// CancelPluginAutomationLanes cancels queued lane assignments for all Automations owned by ownerPlugin when the plugin is disabled.
func (w *WorkspaceTx) CancelPluginAutomationLanes(ownerPlugin string) error {
	if ownerPlugin == "" {
		return nil
	}
	rows, err := w.PluginAutomations(ownerPlugin)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if err := cancelLane(w.tx, row.ID, "Plugin disabled"); err != nil {
			return err
		}
	}
	return nil
}

// MessageAutomations reads effectively enabled message-triggered Automations, loading only configuration, not models or message content.
func (s *Store) MessageAutomations(ctx context.Context) ([]model.Automation, error) {
	return gorm.G[model.Automation](s.handle.Read()).Where("trigger = ? AND "+effectiveAutomationEnabledSQL, "message").Order("id").Find(ctx)
}

// ScheduledAutomations queries effectively enabled schedules; zero now is for startup checks and does not execute expired schedules.
func (s *Store) ScheduledAutomations(ctx context.Context, now time.Time) ([]model.Automation, error) {
	q := s.handle.Read().WithContext(ctx).Where(effectiveAutomationEnabledSQL+" AND trigger IN ?", []string{"once", "interval", "cron"})
	if !now.IsZero() {
		q = q.Where("next_run_at <= ? AND next_run_at > ?", now.UTC(), time.Time{})
	}
	rows := []model.Automation{}
	err := q.Order("next_run_at, id").Find(&rows).Error
	return rows, err
}

// EventAutomations queries effectively enabled source-event Automations without dialect-specific JSON array filtering.
func (s *Store) EventAutomations(ctx context.Context) ([]model.Automation, error) {
	return gorm.G[model.Automation](s.handle.Read()).Where("trigger = ? AND "+effectiveAutomationEnabledSQL, "event").Order("id").Find(ctx)
}

// AutomationSessionState reads the pending message, cursor, budget, and skip count for one (Automation, channel, session);
// absence returns a zero row rather than 404, which callers interpret as caught up and unused this hour.
func (s *Store) AutomationSessionState(ctx context.Context, automationID base.TaskID, channelID base.ChannelID, sessionID string) (model.AutomationSessionState, error) {
	row, err := gorm.G[model.AutomationSessionState](s.handle.Read()).
		Where("automation_id = ? AND channel_id = ? AND session_id = ?", automationID, channelID, sessionID).
		First(ctx)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return model.AutomationSessionState{AutomationID: automationID, ChannelID: channelID, SessionID: sessionID}, nil
	}
	if err != nil {
		return row, lookupError(err)
	}
	err = s.projectEventProgress(ctx, &row)
	return row, err
}

// AutomationSessionStates returns all recorded session states for an Automation in ascending (channel_id, session_id) order.
func (s *Store) AutomationSessionStates(ctx context.Context, automationID base.TaskID) ([]model.AutomationSessionState, error) {
	rows, err := gorm.G[model.AutomationSessionState](s.handle.Read()).Where("automation_id = ?", automationID).Order("channel_id, session_id").Find(ctx)
	if err != nil {
		return nil, err
	}
	for i := range rows {
		if err := s.projectEventProgress(ctx, &rows[i]); err != nil {
			return nil, err
		}
	}
	return rows, nil
}

// AutomationSessionStatesBySession reads accounting and event progress for existing Automations.
func (s *Store) AutomationSessionStatesBySession(ctx context.Context, channelID base.ChannelID, sessionID string) ([]model.AutomationSessionState, error) {
	rows, err := gorm.G[model.AutomationSessionState](s.handle.Read()).Where("channel_id = ? AND session_id = ?", channelID, sessionID).Where("EXISTS (SELECT 1 FROM automations WHERE automations.id = automation_session_states.automation_id)").Order("automation_id").Find(ctx)
	if err != nil {
		return nil, err
	}
	for i := range rows {
		if err := s.projectEventProgress(ctx, &rows[i]); err != nil {
			return nil, err
		}
	}
	return rows, nil
}

func (s *Store) projectEventProgress(ctx context.Context, state *model.AutomationSessionState) error {
	q := s.handle.Read().WithContext(ctx).Model(&model.EventExecution{}).Where("automation_id = ? AND channel_id = ? AND session_id = ?", state.AutomationID, state.ChannelID, state.SessionID)
	var pending []model.EventExecution
	if err := q.Select("message_id", "updated_at").Where("status IN ?", []string{"queued", "running", "retrying", "deferred", "run_failed"}).Order("sequence DESC").Limit(1).Find(&pending).Error; err != nil {
		return err
	}
	if len(pending) > 0 {
		state.PendingMessageID = pending[0].MessageID
		if pending[0].UpdatedAt.After(state.UpdatedAt) {
			state.UpdatedAt = pending[0].UpdatedAt
		}
	}

	return nil
}

// sessionStateColumn returns the qualified column name referencing the existing row in ON CONFLICT DO UPDATE.
// PostgreSQL treats unqualified columns in this clause as ambiguous; SQLite accepts the same qualified syntax.
func sessionStateColumn(name string) string {
	return `"` + model.AutomationSessionState{}.TableName() + `"."` + name + `"`
}

// writeAutomationSessionState shares the configuration row lock with deletion; in-flight callbacks for deleted configuration no longer save session state.
func (s *Store) writeAutomationSessionState(ctx context.Context, row model.AutomationSessionState, conflict clause.OnConflict) error {
	return s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var automation model.Automation
		err := tx.Select("id").Clauses(clause.Locking{Strength: "UPDATE"}).First(&automation, "id = ?", row.AutomationID).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		return tx.Clauses(conflict).Create(&row).Error
	})
}

// AddAutomationSessionSkipped atomically increments the skip count and records the latest reason without overwriting pending messages or cursors.
func (s *Store) AddAutomationSessionSkipped(ctx context.Context, automationID base.TaskID, channelID base.ChannelID, sessionID, reason string, at time.Time) error {
	now := sqltype.NormalizeTime(at)
	row := model.AutomationSessionState{AutomationID: automationID, ChannelID: channelID, SessionID: sessionID, SkippedCount: 1, LastSkipReason: reason, LastSkipAt: &now, UpdatedAt: now}
	return s.writeAutomationSessionState(ctx, row, clause.OnConflict{
		Columns: []clause.Column{{Name: "automation_id"}, {Name: "channel_id"}, {Name: "session_id"}},
		DoUpdates: clause.Assignments(map[string]any{
			"skipped_count":    gorm.Expr(sessionStateColumn("skipped_count") + " + 1"),
			"last_skip_reason": reason,
			"last_skip_at":     now,
			"updated_at":       now,
		}),
	})
}

func advanceAutomationSessionWatermarkTx(tx *gorm.DB, automationID base.TaskID, channelID base.ChannelID, sessionID string, processedAt time.Time, processedMsgID string, now time.Time) error {
	if processedAt.IsZero() {
		return nil
	}
	at := sqltype.NormalizeTime(processedAt)
	var existing model.AutomationSessionState
	err := tx.Where("automation_id = ? AND channel_id = ? AND session_id = ?", automationID, channelID, sessionID).First(&existing).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		row := model.AutomationSessionState{
			AutomationID:       automationID,
			ChannelID:          channelID,
			SessionID:          sessionID,
			LastProcessedAt:    &at,
			LastProcessedMsgID: processedMsgID,
			UpdatedAt:          now,
		}
		return tx.Create(&row).Error
	}
	if err != nil {
		return err
	}
	if existing.LastProcessedAt != nil {
		prev := sqltype.NormalizeTime(*existing.LastProcessedAt)
		if at.Before(prev) {
			return nil
		}
		if at.Equal(prev) {
			if processedMsgID == "" || (existing.LastProcessedMsgID != "" && processedMsgID <= existing.LastProcessedMsgID) {
				return nil
			}
		}
	}
	updates := map[string]any{
		"last_processed_at":     at,
		"last_processed_msg_id": processedMsgID,
		"pending_window_start":  nil,
		"updated_at":            now,
	}
	return tx.Model(&model.AutomationSessionState{}).
		Where("automation_id = ? AND channel_id = ? AND session_id = ?", automationID, channelID, sessionID).
		Updates(updates).Error
}

// AdvanceAutomationSessionWatermark monotonically advances the visible (LastProcessedAt, LastProcessedMsgID) watermark
// for (automationID, channelID, sessionID). Late-arriving historical synced messages older than the watermark do not
// move it backwards and are not retroactively replayed.
func (s *Store) AdvanceAutomationSessionWatermark(ctx context.Context, automationID base.TaskID, channelID base.ChannelID, sessionID string, processedAt time.Time, processedMsgID string) error {
	if processedAt.IsZero() {
		return nil
	}
	now := sqltype.NormalizeTime(time.Now())
	return s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var automation model.Automation
		err := tx.Select("id").Clauses(clause.Locking{Strength: "UPDATE"}).First(&automation, "id = ?", automationID).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		return advanceAutomationSessionWatermarkTx(tx, automationID, channelID, sessionID, processedAt, processedMsgID, now)
	})
}

// PendingWindowStartEntry pairs a source session with its earliest unfinished polling window start.
type PendingWindowStartEntry struct {
	ChannelID   base.ChannelID
	SessionID   string
	WindowStart time.Time
}

func recordAutomationSessionPendingWindowStartTx(tx *gorm.DB, automationID base.TaskID, channelID base.ChannelID, sessionID string, windowStart time.Time, now time.Time) error {
	if windowStart.IsZero() || automationID == "" || sessionID == "" {
		return nil
	}
	at := sqltype.NormalizeTime(windowStart)
	var existing model.AutomationSessionState
	err := tx.Where("automation_id = ? AND channel_id = ? AND session_id = ?", automationID, channelID, sessionID).First(&existing).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		row := model.AutomationSessionState{
			AutomationID:       automationID,
			ChannelID:          channelID,
			SessionID:          sessionID,
			PendingWindowStart: &at,
			UpdatedAt:          now,
		}
		return tx.Create(&row).Error
	}
	if err != nil {
		return err
	}
	if existing.LastProcessedAt != nil {
		return nil
	}
	if existing.PendingWindowStart != nil && !at.Before(sqltype.NormalizeTime(*existing.PendingWindowStart)) {
		return nil
	}
	return tx.Model(&model.AutomationSessionState{}).
		Where("automation_id = ? AND channel_id = ? AND session_id = ?", automationID, channelID, sessionID).
		Updates(map[string]any{
			"pending_window_start": at,
			"updated_at":           now,
		}).Error
}

// RecordAutomationSessionPendingWindowStart persists the earliest unfinished polling window start for a source
// whose initial probe errored or started without a historical watermark, keeping LastProcessedAt/LastProcessedMsgID empty.
func (s *Store) RecordAutomationSessionPendingWindowStart(ctx context.Context, automationID base.TaskID, channelID base.ChannelID, sessionID string, windowStart time.Time) error {
	return s.RecordAutomationSessionPendingWindowStarts(ctx, automationID, []PendingWindowStartEntry{{
		ChannelID:   channelID,
		SessionID:   sessionID,
		WindowStart: windowStart,
	}})
}

// RecordAutomationSessionPendingWindowStarts atomically persists one or more earliest unfinished polling window starts
// for an Automation in one transaction under the Automation row lock.
func (s *Store) RecordAutomationSessionPendingWindowStarts(ctx context.Context, automationID base.TaskID, entries []PendingWindowStartEntry) error {
	if automationID == "" || len(entries) == 0 {
		return nil
	}
	now := sqltype.NormalizeTime(time.Now())
	return s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var automation model.Automation
		err := tx.Select("id").Clauses(clause.Locking{Strength: "UPDATE"}).First(&automation, "id = ?", automationID).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if err := recordAutomationSessionPendingWindowStartTx(tx, automationID, entry.ChannelID, entry.SessionID, entry.WindowStart, now); err != nil {
				return err
			}
		}
		return nil
	})
}

// ClearAutomationSessionPendingWindowStart clears pending_window_start once a previously-errored source
// has been cleanly probed with zero new messages.
func (s *Store) ClearAutomationSessionPendingWindowStart(ctx context.Context, automationID base.TaskID, channelID base.ChannelID, sessionID string) error {
	if automationID == "" || sessionID == "" {
		return nil
	}
	now := sqltype.NormalizeTime(time.Now())
	return s.handle.Write().WithContext(ctx).Model(&model.AutomationSessionState{}).
		Where("automation_id = ? AND channel_id = ? AND session_id = ? AND pending_window_start IS NOT NULL", automationID, channelID, sessionID).
		Updates(map[string]any{
			"pending_window_start": nil,
			"updated_at":           now,
		}).Error
}

// SettleAssignmentWatermarks atomically advances all frozen source watermarks for a succeeded RunAssignment
// and marks run_assignments.watermark_settled_at = now in ONE database transaction.
// Any failure rolls back all watermark writes and keeps watermark_settled_at IS NULL for idempotent recovery.
func (s *Store) SettleAssignmentWatermarks(ctx context.Context, runID base.RunID, automationID base.TaskID, entries []model.ScanWindowEntry) (bool, error) {
	if runID == "" {
		return false, nil
	}
	now := sqltype.NormalizeTime(time.Now())
	settled := false
	err := s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		automationExists := false
		if automationID != "" {
			var automation model.Automation
			err := tx.Select("id").Clauses(clause.Locking{Strength: "UPDATE"}).First(&automation, "id = ?", automationID).Error
			if err == nil {
				automationExists = true
			} else if !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
		}
		var row model.RunAssignment
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", runID).First(&row).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil
			}
			return err
		}
		if row.WatermarkSettledAt != nil {
			return nil
		}
		if automationExists {
			for _, entry := range entries {
				if entry.SessionID == "" || entry.EndTime.IsZero() {
					continue
				}
				if err := advanceAutomationSessionWatermarkTx(tx, automationID, entry.ChannelID, entry.SessionID, entry.EndTime, entry.EndMsgID, now); err != nil {
					return err
				}
			}
		}
		res := tx.Model(&model.RunAssignment{}).
			Where("id = ? AND watermark_settled_at IS NULL", runID).
			Update("watermark_settled_at", now)
		if res.Error != nil {
			return res.Error
		}
		settled = res.RowsAffected == 1
		return nil
	})
	return settled, err
}

// UnsettledWatermarkAssignmentsAfter returns succeeded scheduled assignments whose watermarks have not yet settled.
func (s *Store) UnsettledWatermarkAssignmentsAfter(ctx context.Context, afterSeq int64, limit int) ([]model.RunAssignment, error) {
	if limit <= 0 {
		limit = 500
	}
	return gorm.G[model.RunAssignment](s.handle.Read()).
		Where("sequence > ? AND status = ? AND watermark_settled_at IS NULL AND (scan_window_json IS NOT NULL OR origin_kind = ?)", afterSeq, "succeeded", model.RunOriginSchedule).
		Order("sequence ASC").
		Limit(limit).
		Find(ctx)
}

// UnsettledWatermarkAssignmentsForAutomation returns succeeded scheduled assignments with unsettled watermarks for one Automation.
func (s *Store) UnsettledWatermarkAssignmentsForAutomation(ctx context.Context, automationID base.TaskID) ([]model.RunAssignment, error) {
	if automationID == "" {
		return nil, nil
	}
	return gorm.G[model.RunAssignment](s.handle.Read()).
		Where("automation_id = ? AND status = ? AND watermark_settled_at IS NULL AND (scan_window_json IS NOT NULL OR origin_kind = ?)", automationID, "succeeded", model.RunOriginSchedule).
		Order("sequence ASC").
		Find(ctx)
}
