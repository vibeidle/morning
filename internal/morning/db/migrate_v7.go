package db

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

const settingV7WorkspaceToLibraryMigrated = "v7_workspace_to_library_migrated"

var (
	v7LegacyAutoIndexPattern = regexp.MustCompile(`^wsai_[a-z0-9_]+$`)

	v7LegacyIndexes = []string{
		"idx_workspace_rows_knowledge_key",
		"ux_workspace_sibling",
		"ux_workspace_view_name",
		"ux_workspace_default",
		"idx_workspace_position",
		"idx_workspace_member_row",
		"idx_workspace_relation_field",
		"idx_workspace_relation_target",
		"idx_workspace_identity_ref_node",
		"idx_workspace_identity_ref_field",
		"idx_workspace_identity_ref_node_field",
		"idx_workspace_receipts_expiry",
		"idx_workspace_auto_indexes_table",
		"idx_workspace_auto_indexes_lru",
	}

	v7TableRenames = [][2]string{
		{"workspace_nodes", "library_nodes"},
		{"workspace_definitions", "library_definitions"},
		{"workspace_views", "library_views"},
		{"workspace_rows", "library_rows"},
		{"workspace_members", "library_members"},
		{"workspace_relations", "library_relations"},
		{"workspace_identity_refs", "library_identity_refs"},
		{"workspace_receipts", "library_receipts"},
		{"workspace_auto_indexes", "library_auto_indexes"},
	}
)

func pgCurrentSchema(wdb *gorm.DB) (string, error) {
	var schemaName string
	if err := wdb.Raw(`SELECT COALESCE(current_schema(), '')`).Scan(&schemaName).Error; err != nil {
		return "", err
	}
	if schemaName == "" {
		return "", fmt.Errorf("postgres current_schema() is empty")
	}
	return schemaName, nil
}

func v7QualifyIdent(schemaName, ident string) string {
	if schemaName == "" {
		return ident
	}
	return pgx.Identifier{schemaName, ident}.Sanitize()
}

func v7HasTable(wdb *gorm.DB, schemaName, table string) (bool, error) {
	if schemaName == "" {
		return wdb.Migrator().HasTable(table), nil
	}
	var count int64
	err := wdb.Raw(`
		SELECT COUNT(*)
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = ?
		  AND c.relname = ?
		  AND c.relkind IN ('r', 'p')
	`, schemaName, table).Scan(&count).Error
	return count > 0, err
}

func v7HasColumn(wdb *gorm.DB, schemaName, table, column string) (bool, error) {
	if schemaName == "" {
		return wdb.Migrator().HasColumn(table, column), nil
	}
	var count int64
	err := wdb.Raw(`
		SELECT COUNT(*)
		FROM pg_attribute a
		JOIN pg_class c ON c.oid = a.attrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = ?
		  AND c.relname = ?
		  AND c.relkind IN ('r', 'p')
		  AND a.attname = ?
		  AND a.attnum > 0
		  AND NOT a.attisdropped
	`, schemaName, table, column).Scan(&count).Error
	return count > 0, err
}

// preMigrateV7 performs idempotent schema v6 -> v7 renames before AutoMigrate creates library_*
// tables or apikeys.library_read, preserving all existing data and PostgreSQL PK constraint parity.
func (s *Store) preMigrateV7(ctx context.Context) error {
	wdb := s.handle.Write().WithContext(ctx)
	isPG := s.handle.Backend() == database.PostgreSQL
	schemaName := ""
	if isPG {
		var err error
		schemaName, err = pgCurrentSchema(wdb)
		if err != nil {
			return err
		}
	}

	hasAPIKeys, err := v7HasTable(wdb, schemaName, "apikeys")
	if err != nil {
		return err
	}
	if hasAPIKeys {
		hasOldCol, err := v7HasColumn(wdb, schemaName, "apikeys", "workspace_read")
		if err != nil {
			return err
		}
		hasNewCol, err := v7HasColumn(wdb, schemaName, "apikeys", "library_read")
		if err != nil {
			return err
		}
		if hasOldCol && !hasNewCol {
			if err := wdb.Exec(fmt.Sprintf("ALTER TABLE %s RENAME COLUMN workspace_read TO library_read", v7QualifyIdent(schemaName, "apikeys"))).Error; err != nil {
				return err
			}
		}
	}

	if err := wdb.Exec("DROP TABLE IF EXISTS " + v7QualifyIdent(schemaName, "workspace_row_tombstones")).Error; err != nil {
		return err
	}
	if err := wdb.Exec("DROP TABLE IF EXISTS " + v7QualifyIdent(schemaName, "workspace_row_channels")).Error; err != nil {
		return err
	}
	for _, idx := range v7LegacyIndexes {
		if err := wdb.Exec("DROP INDEX IF EXISTS " + v7QualifyIdent(schemaName, idx)).Error; err != nil {
			return err
		}
	}

	if err := s.dropLegacyWorkspaceAutoIndexes(ctx, schemaName); err != nil {
		return err
	}

	for _, pair := range v7TableRenames {
		oldTable, newTable := pair[0], pair[1]
		hasOld, err := v7HasTable(wdb, schemaName, oldTable)
		if err != nil {
			return err
		}
		hasNew, err := v7HasTable(wdb, schemaName, newTable)
		if err != nil {
			return err
		}
		if hasOld && !hasNew {
			targetName := newTable
			if isPG {
				targetName = pgx.Identifier{newTable}.Sanitize()
			}
			if err := wdb.Exec(fmt.Sprintf("ALTER TABLE %s RENAME TO %s", v7QualifyIdent(schemaName, oldTable), targetName)).Error; err != nil {
				return err
			}
			hasNew = true
		}
		if isPG && hasNew {
			oldPK := oldTable + "_pkey"
			newPK := newTable + "_pkey"
			var pkNames []string
			if err := wdb.Raw(`
				SELECT con.conname
				FROM pg_constraint con
				JOIN pg_class c ON c.oid = con.conrelid
				JOIN pg_namespace n ON n.oid = c.relnamespace
				WHERE n.nspname = ?
				  AND c.relname = ?
				  AND con.contype = 'p'
			`, schemaName, newTable).Scan(&pkNames).Error; err != nil {
				return err
			}
			hasOldPK := false
			hasNewPK := false
			for _, name := range pkNames {
				if name == oldPK {
					hasOldPK = true
				}
				if name == newPK {
					hasNewPK = true
				}
			}
			if hasOldPK && !hasNewPK {
				if err := wdb.Exec(fmt.Sprintf("ALTER TABLE %s RENAME CONSTRAINT %s TO %s",
					v7QualifyIdent(schemaName, newTable),
					pgx.Identifier{oldPK}.Sanitize(),
					pgx.Identifier{newPK}.Sanitize(),
				)).Error; err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (s *Store) dropLegacyWorkspaceAutoIndexes(ctx context.Context, schemaName string) error {
	wdb := s.handle.Write().WithContext(ctx)
	var names []string
	if schemaName != "" {
		if err := wdb.Raw(`SELECT indexname FROM pg_indexes WHERE schemaname = ? AND indexname LIKE 'wsai_%'`, schemaName).Scan(&names).Error; err != nil {
			return err
		}
	} else {
		if err := wdb.Raw(`SELECT name FROM sqlite_schema WHERE type = 'index' AND name LIKE 'wsai_%'`).Scan(&names).Error; err != nil {
			return err
		}
	}
	for _, name := range names {
		if !v7LegacyAutoIndexPattern.MatchString(name) {
			continue
		}
		if err := wdb.Exec("DROP INDEX IF EXISTS " + v7QualifyIdent(schemaName, name)).Error; err != nil {
			return err
		}
	}
	for _, tbl := range []string{"workspace_auto_indexes", "library_auto_indexes"} {
		hasTbl, err := v7HasTable(wdb, schemaName, tbl)
		if err != nil {
			return err
		}
		if hasTbl {
			if err := wdb.Exec("DELETE FROM " + v7QualifyIdent(schemaName, tbl) + " WHERE name LIKE 'wsai_%'").Error; err != nil {
				return err
			}
		}
	}
	return nil
}

// postMigrateV7 runs one-time kv_store-guarded v7 data migrations after AutoMigrate:
//   - renames kv_store key people_groups_workspace_refs_v1 -> people_groups_library_refs_v1
//   - rewrites workspace:// -> library:// in bots, automations, and library_nodes documents
//   - migrates plugin settings replacementOrder["workspace"] -> "library" (merging & deduplicating)
//   - normalizes plugin_packages visibility_override "workspace" -> "" and migrates approved_capabilities_json.visibility "workspace" -> "all"
func (s *Store) postMigrateV7(ctx context.Context) error {
	done, err := s.migrationDone(ctx, settingV7WorkspaceToLibraryMigrated)
	if err != nil {
		return err
	}
	if done {
		return nil
	}
	now := sqltype.NormalizeTime(time.Now())
	return s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var oldRefCount, newRefCount int64
		if err := tx.Model(&model.KVEntry{}).
			Where("scope = ? AND key = ?", internalMigrationKVScope, "people_groups_workspace_refs_v1").
			Count(&oldRefCount).Error; err != nil {
			return err
		}
		if oldRefCount > 0 {
			if err := tx.Model(&model.KVEntry{}).
				Where("scope = ? AND key = ?", internalMigrationKVScope, settingLibraryRefsV1).
				Count(&newRefCount).Error; err != nil {
				return err
			}
			if newRefCount == 0 {
				if err := tx.Model(&model.KVEntry{}).
					Where("scope = ? AND key = ?", internalMigrationKVScope, "people_groups_workspace_refs_v1").
					Update("key", settingLibraryRefsV1).Error; err != nil {
					return err
				}
			} else {
				if err := tx.Where("scope = ? AND key = ?", internalMigrationKVScope, "people_groups_workspace_refs_v1").
					Delete(&model.KVEntry{}).Error; err != nil {
					return err
				}
			}
		}

		if err := tx.Exec(`UPDATE bots SET soul = REPLACE(soul, 'workspace://', 'library://') WHERE soul LIKE '%workspace://%'`).Error; err != nil {
			return err
		}
		if err := tx.Exec(`UPDATE bots SET description = REPLACE(description, 'workspace://', 'library://') WHERE description LIKE '%workspace://%'`).Error; err != nil {
			return err
		}

		var autoRows []struct {
			ID               base.TaskID  `gorm:"column:id"`
			Action           sqltype.JSON `gorm:"column:action"`
			TemplateSpecJSON sqltype.JSON `gorm:"column:template_spec_json"`
		}
		if err := tx.Table("automations").
			Select("id, action, template_spec_json").
			Where("CAST(action AS text) LIKE '%workspace://%' OR (template_spec_json IS NOT NULL AND CAST(template_spec_json AS text) LIKE '%workspace://%')").
			Scan(&autoRows).Error; err != nil {
			return err
		}
		for _, row := range autoRows {
			updates := map[string]any{}
			if raw := string(row.Action.Bytes()); strings.Contains(raw, "workspace://") {
				replaced := strings.ReplaceAll(raw, "workspace://", "library://")
				parsed, err := sqltype.ParseJSON([]byte(replaced))
				if err != nil {
					return err
				}
				updates["action"] = parsed
			}
			if !row.TemplateSpecJSON.IsSQLNull() {
				if raw := string(row.TemplateSpecJSON.Bytes()); strings.Contains(raw, "workspace://") {
					replaced := strings.ReplaceAll(raw, "workspace://", "library://")
					parsed, err := sqltype.ParseJSON([]byte(replaced))
					if err != nil {
						return err
					}
					updates["template_spec_json"] = parsed
				}
			}
			if len(updates) > 0 {
				if err := tx.Model(&model.Automation{}).Where("id = ?", row.ID).UpdateColumns(updates).Error; err != nil {
					return err
				}
			}
		}

		var afterID base.LibraryNodeID
		libTx := &LibraryTx{tx: tx}
		for {
			var docNodes []model.LibraryNode
			q := tx.Where("kind = ? AND content LIKE ?", "document", "%workspace://%").
				Order("id ASC").
				Limit(100)
			if afterID != "" {
				q = q.Where("id > ?", afterID)
			}
			if err := q.Find(&docNodes).Error; err != nil {
				return err
			}
			if len(docNodes) == 0 {
				break
			}
			for _, node := range docNodes {
				afterID = node.ID
				updated := strings.ReplaceAll(node.Content, "workspace://", "library://")
				if updated == node.Content {
					continue
				}
				if err := tx.Model(&model.LibraryNode{}).Where("id = ?", node.ID).UpdateColumn("content", updated).Error; err != nil {
					return err
				}
				node.Content = updated
				if err := libTx.IndexDocument(node); err != nil {
					return err
				}
			}
		}

		if err := migratePluginReplacementOrderTx(tx, now); err != nil {
			return err
		}

		if err := migratePluginVisibilityTx(tx, now); err != nil {
			return err
		}

		marker := model.KVEntry{
			Scope:     internalMigrationKVScope,
			Key:       settingV7WorkspaceToLibraryMigrated,
			Value:     "1",
			Revision:  1,
			UpdatedAt: now,
		}
		return tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "scope"}, {Name: "key"}},
			DoUpdates: clause.Assignments(map[string]any{"value": "1", "updated_at": now}),
		}).Create(&marker).Error
	})
}

func migratePluginReplacementOrderTx(tx *gorm.DB, now time.Time) error {
	var rows []model.Setting
	if err := tx.Where("key IN ?", []string{model.SettingPluginSettings, "plugins"}).Find(&rows).Error; err != nil {
		return err
	}
	for _, row := range rows {
		trimmed := strings.TrimSpace(row.Value)
		if trimmed == "" {
			continue
		}
		var doc map[string]jsontext.Value
		if err := json.Unmarshal([]byte(trimmed), &doc); err != nil || doc == nil {
			continue
		}
		rawOrder, ok := doc["replacementOrder"]
		if !ok || len(rawOrder) == 0 {
			continue
		}
		var order map[string][]string
		if err := json.Unmarshal(rawOrder, &order); err != nil || order == nil {
			continue
		}
		wsList, hasWS := order["workspace"]
		if !hasWS {
			continue
		}
		existingLib := order["library"]
		seen := make(map[string]bool, len(existingLib)+len(wsList))
		merged := make([]string, 0, len(existingLib)+len(wsList))
		for _, item := range existingLib {
			if !seen[item] {
				seen[item] = true
				merged = append(merged, item)
			}
		}
		for _, item := range wsList {
			if !seen[item] {
				seen[item] = true
				merged = append(merged, item)
			}
		}
		order["library"] = merged
		delete(order, "workspace")
		encodedOrder, err := json.Marshal(order, json.Deterministic(true))
		if err != nil {
			return err
		}
		doc["replacementOrder"] = encodedOrder
		encodedDoc, err := json.Marshal(doc, json.Deterministic(true))
		if err != nil {
			return err
		}
		if err := tx.Model(&model.Setting{}).Where("key = ?", row.Key).Updates(map[string]any{
			"value":      string(encodedDoc),
			"updated_at": now,
		}).Error; err != nil {
			return err
		}
	}
	return nil
}

func migratePluginVisibilityTx(tx *gorm.DB, now time.Time) error {
	if err := tx.Model(&model.PluginPackage{}).
		Where("visibility_override = ?", "workspace").
		Updates(map[string]any{
			"visibility_override": "",
			"updated_at":          now,
		}).Error; err != nil {
		return err
	}
	var pkgRows []struct {
		Name                     string       `gorm:"column:name"`
		ApprovedCapabilitiesJSON sqltype.JSON `gorm:"column:approved_capabilities_json"`
	}
	if err := tx.Table("plugin_packages").
		Select("name, approved_capabilities_json").
		Where("approved_capabilities_json IS NOT NULL AND CAST(approved_capabilities_json AS text) LIKE '%workspace%'").
		Scan(&pkgRows).Error; err != nil {
		return err
	}
	for _, row := range pkgRows {
		if row.ApprovedCapabilitiesJSON.IsSQLNull() {
			continue
		}
		var doc map[string]jsontext.Value
		if err := json.Unmarshal(row.ApprovedCapabilitiesJSON.Bytes(), &doc); err != nil || doc == nil {
			continue
		}
		rawVis, ok := doc["visibility"]
		if !ok || len(rawVis) == 0 {
			continue
		}
		var vis string
		if err := json.Unmarshal(rawVis, &vis); err != nil || vis != "workspace" {
			continue
		}
		encodedVis, err := json.Marshal(model.PluginVisibilityAll)
		if err != nil {
			return err
		}
		doc["visibility"] = encodedVis
		encodedDoc, err := json.Marshal(doc, json.Deterministic(true))
		if err != nil {
			return err
		}
		parsed, err := sqltype.ParseJSON(encodedDoc)
		if err != nil {
			return err
		}
		if err := tx.Model(&model.PluginPackage{}).
			Where("name = ?", row.Name).
			Updates(map[string]any{
				"approved_capabilities_json": parsed,
				"updated_at":                 now,
			}).Error; err != nil {
			return err
		}
	}
	return nil
}
