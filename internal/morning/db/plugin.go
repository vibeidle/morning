package db

import (
	"context"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// PluginPackage reads installed metadata without exposing an execution permission.
func (s *Store) PluginPackage(ctx context.Context, name string) (model.PluginPackage, error) {
	var row model.PluginPackage
	err := s.handle.Read().WithContext(ctx).Where("name = ?", name).First(&row).Error
	if err == gorm.ErrRecordNotFound {
		err = errors.ErrNotFound.New("Plugin is not installed")
	}
	return row, err
}

// PluginPackages returns a bounded installed catalog in semantic-name order.
func (s *Store) PluginPackages(ctx context.Context, after string, limit int) ([]model.PluginPackage, error) {
	rows := []model.PluginPackage{}
	if limit < 1 || limit > 100 {
		return rows, errors.ErrInvalidArgument
	}
	err := s.handle.Read().WithContext(ctx).Where("name > ?", after).Order("name").Limit(limit).Find(&rows).Error
	return rows, err
}

func (w *WorkspaceTx) PluginPackage(name string) (model.PluginPackage, error) {
	var row model.PluginPackage
	err := w.tx.Where("name = ?", name).First(&row).Error
	return row, lookupError(err)
}

func skippedPluginName(name string, skip []map[string]struct{}) bool {
	for _, set := range skip {
		if _, ok := set[name]; ok {
			return true
		}
	}
	return false
}

func (w *WorkspaceTx) CheckPluginNames(candidate model.PluginManifest, skip ...map[string]struct{}) error {
	var others []model.PluginPackage
	if err := w.tx.Select("name", "manifest").Where("name <> ?", candidate.Name).Find(&others).Error; err != nil {
		return err
	}
	for _, other := range others {
		if skippedPluginName(other.Name, skip) {
			continue
		}
		if !strings.HasPrefix(other.Name+".", candidate.Name+".") && !strings.HasPrefix(candidate.Name+".", other.Name+".") {
			continue
		}
		manifest, err := other.Manifest.Decode[model.PluginManifest]()
		if err != nil {
			return err
		}
		if full := candidate.ConflictingTool(manifest); full != "" {
			return errors.ErrConflict.New("Tool name already registered: " + full)
		}
	}
	return nil
}

// SavePlugin publishes a package in the same transaction as its complete templates.
// On conflict, all host-managed columns (origin, approved_by, auto_update_policy,
// visibility_override, forked_from_json, approved_capabilities_json, accepted_mounts_json,
// pinned_pages_json, secret_keys_json) and user_config are strictly preserved.
func (w *WorkspaceTx) SavePlugin(row model.PluginPackage, bundle model.PluginBundle, skip ...map[string]struct{}) error {
	if bundle.Manifest.Name != "" {
		if err := w.CheckPluginNames(bundle.Manifest, skip...); err != nil {
			return err
		}
	}
	if row.Origin == "" {
		row.Origin = row.EffectiveOrigin()
	}
	if err := w.tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "name"}}, DoUpdates: clause.AssignmentColumns([]string{"epoch", "enabled", "manifest", "digest", "pool_node_id", "dev_directory", "source_spec", "source_revision", "source_integrity", "source_installed_at", "updated_at"})}).Create(&row).Error; err != nil {
		return err
	}
	return w.IndexPlugin(row, bundle)
}

// InsertDiscoveredLocalPlugin registers a newly discovered managed directory plugin (either local
// or an installed package verified via .morning-meta.json) without racing against concurrent
// install or uninstall transitions (ON CONFLICT (name) DO NOTHING).
func (w *WorkspaceTx) InsertDiscoveredLocalPlugin(row model.PluginPackage) (bool, error) {
	if row.Origin == "" {
		row.Origin = model.PluginOriginLocal
	}
	res := w.tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "name"}}, DoNothing: true}).Create(&row)
	return res.RowsAffected > 0, res.Error
}

// RefreshDisabledPluginMetadata updates only manifest and digest for a disabled package
// without altering enabled state or capability approval records.
func (w *WorkspaceTx) RefreshDisabledPluginMetadata(name string, manifest sqltype.JSON, digest string) error {
	return w.tx.Model(&model.PluginPackage{}).Where("name = ? AND enabled = false", name).Updates(map[string]any{
		"manifest":   manifest,
		"digest":     digest,
		"updated_at": sqltype.NormalizeTime(time.Now()),
	}).Error
}

// UpdatePluginSourceRevision silently refreshes source_revision for an unchanged digest check (e.g. GitHub subdir).
func (w *WorkspaceTx) UpdatePluginSourceRevision(name, revision string) error {
	return w.tx.Model(&model.PluginPackage{}).Where("name = ?", name).Updates(map[string]any{
		"source_revision": revision,
		"updated_at":      sqltype.NormalizeTime(time.Now()),
	}).Error
}

// UpdatePluginSourceRevisionIfMatch atomically refreshes source_revision only when the stored installation snapshot still matches.
func (w *WorkspaceTx) UpdatePluginSourceRevisionIfMatch(name, expectedEpoch, expectedSpec, expectedRevision, expectedDigest, nextRevision string) (bool, error) {
	res := w.tx.Model(&model.PluginPackage{}).
		Where("name = ? AND epoch = ? AND source_spec = ? AND source_revision = ? AND digest = ?", name, expectedEpoch, expectedSpec, expectedRevision, expectedDigest).
		Updates(map[string]any{
			"source_revision": nextRevision,
			"updated_at":      sqltype.NormalizeTime(time.Now()),
		})
	return res.RowsAffected > 0, res.Error
}

// SavePluginPreferences persists per-plugin autoUpdatePolicy and visibilityOverride preferences.
func (w *WorkspaceTx) SavePluginPreferences(name string, autoUpdatePolicy, visibilityOverride *string) error {
	updates := map[string]any{
		"updated_at": sqltype.NormalizeTime(time.Now()),
	}
	if autoUpdatePolicy != nil {
		updates["auto_update_policy"] = *autoUpdatePolicy
	}
	if visibilityOverride != nil {
		updates["visibility_override"] = *visibilityOverride
	}
	res := w.tx.Model(&model.PluginPackage{}).Where("name = ?", name).Updates(updates)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return errors.ErrNotFound
	}
	return nil
}

// SavePluginConfig persists or clears administrator configuration overrides for an installed package row.
func (w *WorkspaceTx) SavePluginConfig(name string, userConfig sqltype.JSON) error {
	return w.tx.Model(&model.PluginPackage{}).Where("name = ?", name).Updates(map[string]any{
		"user_config": userConfig,
		"updated_at":  sqltype.NormalizeTime(time.Now()),
	}).Error
}

// SavePluginConfigState atomically persists administrator configuration overrides and monotonic writeOnly key history.
func (w *WorkspaceTx) SavePluginConfigState(name string, userConfig, secretKeys sqltype.JSON) error {
	return w.tx.Model(&model.PluginPackage{}).Where("name = ?", name).Updates(map[string]any{
		"user_config":      userConfig,
		"secret_keys_json": secretKeys,
		"updated_at":       sqltype.NormalizeTime(time.Now()),
	}).Error
}

// SavePluginSecretState updates user_config and secret_keys_json during monotonic writeOnly reconciliation.
func (w *WorkspaceTx) SavePluginSecretState(name string, userConfig, secretKeys sqltype.JSON) error {
	return w.SavePluginConfigState(name, userConfig, secretKeys)
}

// SavePluginSecretKeys updates only secret_keys_json without touching user_config (M1 concurrent-safe refresh).
func (w *WorkspaceTx) SavePluginSecretKeys(name string, secretKeys sqltype.JSON) error {
	return w.tx.Model(&model.PluginPackage{}).Where("name = ?", name).Updates(map[string]any{
		"secret_keys_json": secretKeys,
		"updated_at":       sqltype.NormalizeTime(time.Now()),
	}).Error
}

// SavePluginApproval persists host-confirmed capability approval metadata and updates the active lifecycle state.
func (w *WorkspaceTx) SavePluginApproval(name, approvedBy string, approvedCaps, manifest sqltype.JSON, digest, epoch string, enabled bool) error {
	updates := map[string]any{
		"approved_by":                approvedBy,
		"approved_capabilities_json": approvedCaps,
		"manifest":                   manifest,
		"digest":                     digest,
		"enabled":                    enabled,
		"updated_at":                 sqltype.NormalizeTime(time.Now()),
	}
	if epoch != "" {
		updates["epoch"] = epoch
	}
	return w.tx.Model(&model.PluginPackage{}).Where("name = ?", name).Updates(updates).Error
}

// SavePluginMounts persists host-confirmed panel and action mount approvals.
func (w *WorkspaceTx) SavePluginMounts(name string, acceptedMounts sqltype.JSON) error {
	return w.tx.Model(&model.PluginPackage{}).Where("name = ?", name).Updates(map[string]any{
		"accepted_mounts_json": acceptedMounts,
		"updated_at":           sqltype.NormalizeTime(time.Now()),
	}).Error
}

// SavePluginPinnedPages persists sidebar-pinned page IDs for a package.
func (w *WorkspaceTx) SavePluginPinnedPages(name string, pinnedPages sqltype.JSON) error {
	return w.tx.Model(&model.PluginPackage{}).Where("name = ?", name).Updates(map[string]any{
		"pinned_pages_json": pinnedPages,
		"updated_at":        sqltype.NormalizeTime(time.Now()),
	}).Error
}

// RefreshBuiltinPackage updates persisted metadata for an existing built-in row without changing its lifecycle state or host-managed columns.
func (w *WorkspaceTx) RefreshBuiltinPackage(row model.PluginPackage) error {
	return w.tx.Model(&model.PluginPackage{}).Where("name = ?", row.Name).Updates(map[string]any{
		"origin":              model.PluginOriginBuiltin,
		"manifest":            row.Manifest,
		"digest":              row.Digest,
		"pool_node_id":        row.PoolNodeID,
		"dev_directory":       "",
		"source_spec":         "",
		"source_revision":     "",
		"source_integrity":    "",
		"source_installed_at": time.Time{},
		"updated_at":          sqltype.NormalizeTime(time.Now()),
	}).Error
}

// EnsureBuiltinPackage inserts a built-in package row if absent or updates its non-lifecycle metadata if present,
// so SQL joins on plugin_packages (such as plugin-owned automation scheduling) match on first startup.
func (w *WorkspaceTx) EnsureBuiltinPackage(row model.PluginPackage) error {
	now := sqltype.NormalizeTime(time.Now())
	if row.CreatedAt.IsZero() {
		row.CreatedAt = now
	}
	row.UpdatedAt = now
	row.Origin = model.PluginOriginBuiltin
	row.DevDirectory = ""
	row.Source = model.PluginSource{}
	return w.tx.Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "name"}},
		DoUpdates: clause.Assignments(map[string]any{
			"origin":              model.PluginOriginBuiltin,
			"manifest":            row.Manifest,
			"digest":              row.Digest,
			"pool_node_id":        row.PoolNodeID,
			"dev_directory":       "",
			"source_spec":         "",
			"source_revision":     "",
			"source_integrity":    "",
			"source_installed_at": time.Time{},
			"updated_at":          now,
		}),
	}).Create(&row).Error
}

// RemovePlugin deletes code, plugin-owned automations, plugin-owned bots (detaching user references),
// plugin KV state, search documents, and plugin skill overlays.
func (w *WorkspaceTx) RemovePlugin(name string) ([]BotDisableTxResult, error) {
	if err := w.DeletePluginAutomations(name); err != nil {
		return nil, err
	}
	botStops, err := w.UninstallPluginBotsTx(name, time.Now())
	if err != nil {
		return nil, err
	}
	if err := w.tx.Where("package = ?", name).Delete(&model.PluginService{}).Error; err != nil {
		return nil, err
	}
	if err := w.tx.Where("name = ?", name).Delete(&model.PluginPackage{}).Error; err != nil {
		return nil, err
	}
	if err := w.deletePluginDocuments(name); err != nil {
		return nil, err
	}
	kvExact := "plugin:" + name
	kvPrefix := kvExact + ":"
	if err := w.tx.Where("scope = ? OR substr(scope, 1, ?) = ?", kvExact, len(kvPrefix), kvPrefix).Delete(&model.KVEntry{}).Error; err != nil {
		return nil, err
	}
	if err := deleteSkillsByPrefixTx(w.tx, model.SkillSourcePlugin, name+"."); err != nil {
		return nil, err
	}
	return botStops, nil
}

// CancelPluginWork settles admitted but not-started work before a lifecycle change commits.
func (w *WorkspaceTx) CancelPluginWork(name string) error {
	var rows []model.EventExecution
	if err := w.tx.Where("status IN ?", []string{"queued", "retrying", "deferred", "run_failed"}).Find(&rows).Error; err != nil {
		return err
	}
	for _, row := range rows {
		input, err := row.Input.Decode[model.MessageInput]()
		if err != nil {
			return err
		}
		if input.Installed == nil || input.Installed.Snapshot.Package != name {
			continue
		}
		if err := w.tx.Model(&model.EventExecution{}).Where("sequence = ? AND automation_id = ?", row.Sequence, row.AutomationID).Updates(map[string]any{"status": "canceled", "reason": "plugin_disabled"}).Error; err != nil {
			return err
		}
	}
	return nil
}

func (w *WorkspaceTx) deletePluginDocuments(name string) error {
	prefix := "plugin:" + name + ":"
	return w.DeleteSearchObjects("kind = ? AND substr(key,1,?) = ?", "plugin", len(prefix), prefix)
}

// IndexPlugin refreshes the public document projection without changing installed code.
func (w *WorkspaceTx) IndexPlugin(row model.PluginPackage, bundle model.PluginBundle) error {
	if err := w.deletePluginDocuments(row.Name); err != nil {
		return err
	}
	if !row.Enabled {
		return nil
	}
	objects, err := bundle.SearchDocuments(row.Epoch)
	if err != nil {
		return err
	}
	for _, object := range objects {
		if err := w.PutSearchObject(object); err != nil {
			return err
		}
	}
	return nil
}

// ReloadPlugin publishes validated live-directory bytes and their index without overwriting a newer installation.
func (w *WorkspaceTx) ReloadPlugin(previous model.PluginPackage, bundle model.PluginBundle, digest string, skip ...map[string]struct{}) error {
	var current model.PluginPackage
	if err := w.tx.First(&current, "name = ?", previous.Name).Error; err != nil {
		return err
	}
	if !current.Enabled || current.Epoch != previous.Epoch || current.EffectiveOrigin() != previous.EffectiveOrigin() || current.DevDirectory != previous.DevDirectory || current.Digest != previous.Digest {
		return errors.ErrConflict.New("Plugin changed during dev reload; resolve it again")
	}
	manifest, err := sqltype.EncodeJSON(bundle.Manifest)
	if err != nil {
		return err
	}
	current.Manifest = manifest
	current.Digest = digest
	current.UpdatedAt = sqltype.NormalizeTime(time.Now())
	return w.SavePlugin(current, bundle, skip...)
}

// PluginServices returns persisted managed service rows, filtered by package when pkg is non-empty.
func (s *Store) PluginServices(ctx context.Context, pkg string) ([]model.PluginService, error) {
	rows := []model.PluginService{}
	q := s.readDB(ctx)
	if pkg != "" {
		q = q.Where("package = ?", pkg)
	}
	err := q.Order("package ASC, name ASC").Find(&rows).Error
	return rows, err
}

// PluginService returns one persisted managed service row by composite key (package, name).
func (s *Store) PluginService(ctx context.Context, pkg, name string) (model.PluginService, error) {
	var row model.PluginService
	err := s.readDB(ctx).Where("package = ? AND name = ?", pkg, name).First(&row).Error
	if err == gorm.ErrRecordNotFound {
		return row, errors.ErrNotFound.New("Plugin service not found")
	}
	return row, err
}

// PluginServices returns persisted managed service rows inside an active WorkspaceTx.
func (w *WorkspaceTx) PluginServices(pkg string) ([]model.PluginService, error) {
	rows := []model.PluginService{}
	q := w.tx
	if pkg != "" {
		q = q.Where("package = ?", pkg)
	}
	err := q.Order("package ASC, name ASC").Find(&rows).Error
	return rows, err
}

// PluginService returns one persisted managed service row inside an active WorkspaceTx.
func (w *WorkspaceTx) PluginService(pkg, name string) (model.PluginService, error) {
	var row model.PluginService
	err := w.tx.Where("package = ? AND name = ?", pkg, name).First(&row).Error
	return row, lookupError(err)
}

// CountPluginServices returns the number of persisted managed services for pkg.
func (w *WorkspaceTx) CountPluginServices(pkg string) (int64, error) {
	var count int64
	err := w.tx.Model(&model.PluginService{}).Where("package = ?", pkg).Count(&count).Error
	return count, err
}

// SavePluginService inserts or updates a managed service specification by composite key (package, name).
func (w *WorkspaceTx) SavePluginService(row model.PluginService) error {
	now := sqltype.NormalizeTime(row.UpdatedAt)
	if now.IsZero() {
		now = sqltype.NormalizeTime(time.Now())
	}
	if row.CreatedAt.IsZero() {
		row.CreatedAt = now
	} else {
		row.CreatedAt = sqltype.NormalizeTime(row.CreatedAt)
	}
	row.UpdatedAt = now
	return w.tx.Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "package"}, {Name: "name"}},
		DoUpdates: clause.AssignmentColumns([]string{
			"argv_json",
			"env_json",
			"cwd",
			"desired_state",
			"approved_digest",
			"updated_at",
		}),
	}).Create(&row).Error
}

// SetPluginServiceDesiredState updates desired_state (and optionally approved_digest when non-empty) for one service.
func (w *WorkspaceTx) SetPluginServiceDesiredState(pkg, name, desiredState, approvedDigest string, now time.Time) (bool, error) {
	updates := map[string]any{
		"desired_state": desiredState,
		"updated_at":    sqltype.NormalizeTime(now),
	}
	if approvedDigest != "" {
		updates["approved_digest"] = approvedDigest
	}
	res := w.tx.Model(&model.PluginService{}).Where("package = ? AND name = ?", pkg, name).Updates(updates)
	return res.RowsAffected > 0, res.Error
}

// StopAllPluginServices marks every managed service belonging to pkg as desired_state = 'stopped'.
func (w *WorkspaceTx) StopAllPluginServices(pkg string, now time.Time) error {
	return w.tx.Model(&model.PluginService{}).Where("package = ?", pkg).Updates(map[string]any{
		"desired_state": model.PluginServiceDesiredStopped,
		"updated_at":    sqltype.NormalizeTime(now),
	}).Error
}

// RefreshRunningPluginServicesDigest atomically updates approved_digest for all desired_state = 'running' services of pkg.
func (w *WorkspaceTx) RefreshRunningPluginServicesDigest(pkg, digest string, now time.Time) error {
	return w.tx.Model(&model.PluginService{}).
		Where("package = ? AND desired_state = ?", pkg, model.PluginServiceDesiredRunning).
		Updates(map[string]any{
			"approved_digest": digest,
			"updated_at":      sqltype.NormalizeTime(now),
		}).Error
}
