package db

import (
	"context"
	stderrors "errors"
	"maps"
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

func mustEmptyJSONObject() sqltype.JSON {
	v, err := sqltype.ParseJSON([]byte(`{}`))
	if err != nil {
		panic(err)
	}
	return v
}

func mustEmptyJSONArray() sqltype.JSON {
	v, err := sqltype.ParseJSON([]byte(`[]`))
	if err != nil {
		panic(err)
	}
	return v
}

func hasNonEmptyMCPHeader(headers map[string]string) bool {
	for _, v := range headers {
		if v != "" {
			return true
		}
	}
	return false
}

// ListMCPServers lists all configured external MCP servers ordered by ascending ID.
func (s *Store) ListMCPServers(ctx context.Context) ([]model.MCPServer, error) {
	rows := []model.MCPServer{}
	err := s.readDB(ctx).Order("id ASC").Find(&rows).Error
	return rows, err
}

// MCPServer reads a single MCP server by ID.
func (s *Store) MCPServer(ctx context.Context, id base.MCPServerID) (model.MCPServer, error) {
	if id == "" {
		return model.MCPServer{}, errors.ErrNotFound
	}
	var row model.MCPServer
	err := s.readDB(ctx).Where("id = ?", id).First(&row).Error
	return row, lookupError(err)
}

// MCPServerBySlug reads a single MCP server by its unique slug.
func (s *Store) MCPServerBySlug(ctx context.Context, slug string) (model.MCPServer, error) {
	if slug == "" {
		return model.MCPServer{}, errors.ErrNotFound
	}
	var row model.MCPServer
	err := s.readDB(ctx).Where("slug = ?", slug).First(&row).Error
	return row, lookupError(err)
}

// CreateMCPServer validates and persists a new MCP server row, mapping duplicate slug errors to ErrConflict.
func (s *Store) CreateMCPServer(ctx context.Context, server *model.MCPServer) error {
	if server == nil {
		return errors.ErrInvalidArgument.New("MCP server is required.")
	}
	if server.ID == "" {
		server.ID = base.NewMCPServerID()
	} else if err := server.ID.Validate(); err != nil {
		return err
	}
	if err := model.ValidateMCPServer(server); err != nil {
		return err
	}
	if server.ConfigVersion <= 0 {
		server.ConfigVersion = 1
	}

	if server.ToolModesJSON.IsSQLNull() {
		server.ToolModesJSON = mustEmptyJSONObject()
	} else {
		rawModes, err := server.ToolModesJSON.Decode[map[string]string]()
		if err != nil {
			return errors.ErrInvalidArgument.Wrap(err, "Invalid MCP toolModes JSON.")
		}
		cleanModes, err := model.ValidateMCPToolModes(rawModes)
		if err != nil {
			return err
		}
		encoded, err := sqltype.EncodeJSON(cleanModes)
		if err != nil {
			return err
		}
		server.ToolModesJSON = encoded
	}

	if server.HeadersJSON.IsSQLNull() {
		server.HeadersJSON = mustEmptyJSONObject()
	} else {
		rawHeaders, err := server.HeadersJSON.Decode[map[string]string]()
		if err != nil {
			return errors.ErrInvalidArgument.Wrap(err, "Invalid MCP headers JSON.")
		}
		if rawHeaders == nil {
			rawHeaders = map[string]string{}
		}
		if err := model.ValidateMCPHeaders(rawHeaders); err != nil {
			return err
		}
		encoded, err := sqltype.EncodeJSON(rawHeaders)
		if err != nil {
			return err
		}
		server.HeadersJSON = encoded
	}

	if server.SnapshotJSON.IsSQLNull() {
		server.SnapshotJSON = mustEmptyJSONObject()
	}

	now := sqltype.NormalizeTime(time.Now())
	if server.CreatedAt.IsZero() {
		server.CreatedAt = now
	} else {
		server.CreatedAt = sqltype.NormalizeTime(server.CreatedAt)
	}
	if server.UpdatedAt.IsZero() {
		server.UpdatedAt = now
	} else {
		server.UpdatedAt = sqltype.NormalizeTime(server.UpdatedAt)
	}

	err := s.writeDB(ctx).Create(server).Error
	if database.Classify(err) == database.Unique {
		return errors.ErrConflict.New("An MCP server with this slug already exists.")
	}
	return err
}

// UpdateMCPServer partially updates an MCP server inside a single write transaction.
// Only non-nil fields in changes are mutated; ConfigVersion always increments.
// Changing URL clears SnapshotJSON, LastSyncedAt, and LastError, and rejects preserved masked or omitted non-empty headers.
func (s *Store) UpdateMCPServer(ctx context.Context, id base.MCPServerID, changes model.MCPServerChanges) (model.MCPServer, error) {
	_, updated, err := s.UpdateMCPServerWithBefore(ctx, id, changes)
	return updated, err
}

// UpdateMCPServerWithBefore performs the same row-locked update as UpdateMCPServer and returns both
// the locked pre-update row snapshot and the committed post-update row.
func (s *Store) UpdateMCPServerWithBefore(ctx context.Context, id base.MCPServerID, changes model.MCPServerChanges) (before model.MCPServer, after model.MCPServer, err error) {
	if id == "" {
		return model.MCPServer{}, model.MCPServer{}, errors.ErrNotFound
	}
	if err := model.ValidateMCPServerChanges(changes); err != nil {
		return model.MCPServer{}, model.MCPServer{}, err
	}

	err = s.writeTx(ctx, func(tx *gorm.DB) error {
		var existing model.MCPServer
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", id).First(&existing).Error; err != nil {
			return lookupError(err)
		}
		before = existing
		finalMode := existing.Mode
		if changes.Mode != nil {
			finalMode = *changes.Mode
		}
		if changes.RejectIfDisabled && finalMode == model.MCPServerModeDisabled {
			return errors.ErrInvalidArgument.New("Cannot sync a disabled MCP server; set mode to enabled or on_demand first.")
		}

		updates := map[string]any{}
		if changes.Name != nil {
			name := strings.TrimSpace(*changes.Name)
			updates["name"] = name
			existing.Name = name
		}
		if changes.Description != nil {
			updates["description"] = *changes.Description
			existing.Description = *changes.Description
		}
		if changes.Mode != nil {
			updates["mode"] = *changes.Mode
			existing.Mode = *changes.Mode
		}
		if changes.TimeoutSeconds != nil {
			updates["timeout_seconds"] = *changes.TimeoutSeconds
			existing.TimeoutSeconds = *changes.TimeoutSeconds
		}
		if changes.ToolModes != nil {
			cleanModes, err := model.ValidateMCPToolModes(*changes.ToolModes)
			if err != nil {
				return err
			}
			encoded, err := sqltype.EncodeJSON(cleanModes)
			if err != nil {
				return err
			}
			updates["tool_modes_json"] = encoded
			existing.ToolModesJSON = encoded
		} else if changes.ToolModePatch != nil {
			patch, err := model.ValidateMCPToolModePatch(*changes.ToolModePatch)
			if err != nil {
				return err
			}
			merged := existing.ToolModes()
			for k, v := range patch {
				if v == model.MCPToolModeInherit {
					delete(merged, k)
				} else {
					merged[k] = v
				}
			}
			encoded, err := sqltype.EncodeJSON(merged)
			if err != nil {
				return err
			}
			updates["tool_modes_json"] = encoded
			existing.ToolModesJSON = encoded
		}

		urlChanged := false
		if changes.URL != nil {
			newURL := strings.TrimSpace(*changes.URL)
			if newURL != existing.URL {
				urlChanged = true
				updates["url"] = newURL
				existing.URL = newURL
			}
		}

		existingHeaders := existing.Headers()
		if changes.Headers != nil {
			merged, err := model.MergeMCPHeaders(existingHeaders, *changes.Headers, urlChanged)
			if err != nil {
				return err
			}
			encoded, err := sqltype.EncodeJSON(merged)
			if err != nil {
				return err
			}
			updates["headers_json"] = encoded
			existing.HeadersJSON = encoded
		} else if urlChanged && hasNonEmptyMCPHeader(existingHeaders) {
			return errors.ErrInvalidArgument.New("Existing headers must be re-entered or cleared when changing the MCP server URL.")
		}

		if urlChanged {
			emptyObj := mustEmptyJSONObject()
			updates["snapshot_json"] = emptyObj
			updates["last_synced_at"] = time.Time{}
			updates["last_error"] = ""
			existing.SnapshotJSON = emptyObj
			existing.LastSyncedAt = time.Time{}
			existing.LastError = ""
		}

		now := sqltype.NormalizeTime(time.Now())
		existing.ConfigVersion++
		existing.UpdatedAt = now
		updates["config_version"] = existing.ConfigVersion
		updates["updated_at"] = now

		if err := tx.Model(&model.MCPServer{}).Where("id = ?", id).Updates(updates).Error; err != nil {
			return err
		}
		after = existing
		return nil
	})
	return before, after, err
}

// CommitMCPSnapshot conditionally writes a synced MCPSnapshot when config_version still matches expectedConfigVersion,
// clearing LastError. If the row is missing or config_version moved on, it returns (false, nil) without overwriting.
func (s *Store) CommitMCPSnapshot(ctx context.Context, id base.MCPServerID, expectedConfigVersion int64, snapshot model.MCPSnapshot, syncedAt time.Time) (bool, error) {
	encoded, err := sqltype.EncodeJSON(snapshot)
	if err != nil {
		return false, err
	}
	syncedAt = sqltype.NormalizeTime(syncedAt)
	if syncedAt.IsZero() {
		syncedAt = sqltype.NormalizeTime(time.Now())
	}
	res := s.writeDB(ctx).Model(&model.MCPServer{}).
		Where("id = ? AND config_version = ?", id, expectedConfigVersion).
		Updates(map[string]any{
			"snapshot_json":  encoded,
			"last_synced_at": syncedAt,
			"last_error":     "",
			"updated_at":     sqltype.NormalizeTime(time.Now()),
		})
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected > 0, nil
}

// RecordMCPSyncError conditionally records a sync failure message when config_version still matches,
// preserving any previously cached SnapshotJSON and LastSyncedAt.
func (s *Store) RecordMCPSyncError(ctx context.Context, id base.MCPServerID, expectedConfigVersion int64, errMsg string) (bool, error) {
	res := s.writeDB(ctx).Model(&model.MCPServer{}).
		Where("id = ? AND config_version = ?", id, expectedConfigVersion).
		Updates(map[string]any{
			"last_error": errMsg,
			"updated_at": sqltype.NormalizeTime(time.Now()),
		})
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected > 0, nil
}

type mcpBindingOwnerRow struct {
	ID          string       `gorm:"column:id"`
	Name        string       `gorm:"column:name"`
	MCPBindings sqltype.JSON `gorm:"column:mcp_bindings"`
}

func stripMCPServerBinding(bindings []model.MCPBinding, id base.MCPServerID) (matched *model.MCPBinding, remaining []model.MCPBinding) {
	if len(bindings) == 0 {
		return nil, []model.MCPBinding{}
	}
	remaining = make([]model.MCPBinding, 0, len(bindings))
	for i := range bindings {
		if bindings[i].ServerID == id {
			if matched == nil {
				b := bindings[i]
				matched = &b
			}
			continue
		}
		remaining = append(remaining, bindings[i])
	}
	return matched, remaining
}

func scanMCPServerReferencesTx(tx *gorm.DB, id base.MCPServerID) (bots []model.MCPBindingReference, automations []model.MCPBindingReference, botIDs []string, autoIDs []string, err error) {
	bots = []model.MCPBindingReference{}
	automations = []model.MCPBindingReference{}

	var botRows []mcpBindingOwnerRow
	if err := tx.Model(&model.Bot{}).Select("id", "name", "mcp_bindings").Order("id ASC").Find(&botRows).Error; err != nil {
		return nil, nil, nil, nil, err
	}
	for _, row := range botRows {
		matched, _ := stripMCPServerBinding(model.DecodeMCPBindings(row.MCPBindings), id)
		if matched != nil {
			bots = append(bots, model.MCPBindingReference{
				ID:       row.ID,
				Name:     row.Name,
				AllTools: matched.AllTools,
				Tools:    slices.Clone(matched.Tools),
			})
			botIDs = append(botIDs, row.ID)
		}
	}

	var autoRows []mcpBindingOwnerRow
	if err := tx.Model(&model.Automation{}).Select("id", "name", "mcp_bindings").Order("id ASC").Find(&autoRows).Error; err != nil {
		return nil, nil, nil, nil, err
	}
	for _, row := range autoRows {
		matched, _ := stripMCPServerBinding(model.DecodeMCPBindings(row.MCPBindings), id)
		if matched != nil {
			automations = append(automations, model.MCPBindingReference{
				ID:       row.ID,
				Name:     row.Name,
				AllTools: matched.AllTools,
				Tools:    slices.Clone(matched.Tools),
			})
			autoIDs = append(autoIDs, row.ID)
		}
	}

	return bots, automations, botIDs, autoIDs, nil
}

// MCPServerReferences returns all Bots and Automations currently referencing the given MCP server.
func (s *Store) MCPServerReferences(ctx context.Context, id base.MCPServerID) (bots []model.MCPBindingReference, automations []model.MCPBindingReference, err error) {
	bots, automations, _, _, err = scanMCPServerReferencesTx(s.readDB(ctx), id)
	return bots, automations, err
}

// DeleteMCPServer deletes an MCP server inside one transaction under a FOR UPDATE lock.
// When force is false and referencing Bots or Automations exist, it returns those references with ErrConflict.
// When force is true, it locks each referencing Bot and Automation row FOR UPDATE in ascending ID order,
// re-reads its latest mcp_bindings, atomically strips the server, and deletes the server row.
func (s *Store) DeleteMCPServer(ctx context.Context, id base.MCPServerID, force bool) (bots []model.MCPBindingReference, automations []model.MCPBindingReference, err error) {
	bots = []model.MCPBindingReference{}
	automations = []model.MCPBindingReference{}
	if id == "" {
		return bots, automations, errors.ErrNotFound
	}
	err = s.writeTx(ctx, func(tx *gorm.DB) error {
		var server model.MCPServer
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", id).First(&server).Error; err != nil {
			return lookupError(err)
		}

		bRefs, aRefs, botIDs, autoIDs, scanErr := scanMCPServerReferencesTx(tx, id)
		if scanErr != nil {
			return scanErr
		}
		if !force {
			bots = bRefs
			automations = aRefs
			if len(bots) > 0 || len(automations) > 0 {
				return errors.ErrConflict.Newf("MCP server %s is still referenced by %d bot(s) and %d automation(s).", id, len(bots), len(automations))
			}
		} else {
			now := sqltype.NormalizeTime(time.Now())
			for _, botID := range botIDs {
				var locked mcpBindingOwnerRow
				lockErr := tx.Model(&model.Bot{}).
					Select("id", "name", "mcp_bindings").
					Clauses(clause.Locking{Strength: "UPDATE"}).
					Where("id = ?", botID).
					First(&locked).Error
				if stderrors.Is(lockErr, gorm.ErrRecordNotFound) {
					continue
				}
				if lockErr != nil {
					return lockErr
				}
				matched, remaining := stripMCPServerBinding(model.DecodeMCPBindings(locked.MCPBindings), id)
				if matched == nil {
					continue
				}
				bots = append(bots, model.MCPBindingReference{
					ID:       locked.ID,
					Name:     locked.Name,
					AllTools: matched.AllTools,
					Tools:    slices.Clone(matched.Tools),
				})
				encoded, encErr := sqltype.EncodeJSON(remaining)
				if encErr != nil {
					return encErr
				}
				if err := tx.Model(&model.Bot{}).Where("id = ?", locked.ID).Updates(map[string]any{
					"mcp_bindings": encoded,
					"updated_at":   now,
				}).Error; err != nil {
					return err
				}
			}
			for _, autoID := range autoIDs {
				var locked mcpBindingOwnerRow
				lockErr := tx.Model(&model.Automation{}).
					Select("id", "name", "mcp_bindings").
					Clauses(clause.Locking{Strength: "UPDATE"}).
					Where("id = ?", autoID).
					First(&locked).Error
				if stderrors.Is(lockErr, gorm.ErrRecordNotFound) {
					continue
				}
				if lockErr != nil {
					return lockErr
				}
				matched, remaining := stripMCPServerBinding(model.DecodeMCPBindings(locked.MCPBindings), id)
				if matched == nil {
					continue
				}
				automations = append(automations, model.MCPBindingReference{
					ID:       locked.ID,
					Name:     locked.Name,
					AllTools: matched.AllTools,
					Tools:    slices.Clone(matched.Tools),
				})
				encoded, encErr := sqltype.EncodeJSON(remaining)
				if encErr != nil {
					return encErr
				}
				if err := tx.Model(&model.Automation{}).Where("id = ?", locked.ID).Updates(map[string]any{
					"mcp_bindings": encoded,
					"updated_at":   now,
				}).Error; err != nil {
					return err
				}
			}
		}

		res := tx.Where("id = ?", id).Delete(&model.MCPServer{})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return errors.ErrNotFound
		}
		return nil
	})
	return bots, automations, err
}

func parseAndNormalizeMCPBindingsJSON(raw sqltype.JSON) ([]model.MCPBinding, sqltype.JSON, error) {
	if raw.IsSQLNull() {
		return []model.MCPBinding{}, mustEmptyJSONArray(), nil
	}
	items, err := raw.Decode[[]model.MCPBinding]()
	if err != nil {
		return nil, sqltype.JSON{}, errors.ErrInvalidArgument.Wrap(err, "Invalid mcpBindings JSON.")
	}
	normalized, err := model.NormalizeMCPBindings(items)
	if err != nil {
		return nil, sqltype.JSON{}, err
	}
	encoded, err := sqltype.EncodeJSON(normalized)
	if err != nil {
		return nil, sqltype.JSON{}, err
	}
	return normalized, encoded, nil
}

func extractMCPBindingsField(fields map[string]any) (bindings []model.MCPBinding, encoded sqltype.JSON, present bool, err error) {
	raw, ok := fields["mcp_bindings"]
	if !ok {
		return nil, sqltype.JSON{}, false, nil
	}
	switch v := raw.(type) {
	case nil:
		return []model.MCPBinding{}, mustEmptyJSONArray(), true, nil
	case sqltype.JSON:
		b, enc, err := parseAndNormalizeMCPBindingsJSON(v)
		return b, enc, true, err
	case []model.MCPBinding:
		b, err := model.NormalizeMCPBindings(v)
		if err != nil {
			return nil, sqltype.JSON{}, true, err
		}
		enc, err := sqltype.EncodeJSON(b)
		return b, enc, true, err
	case *[]model.MCPBinding:
		if v == nil {
			return []model.MCPBinding{}, mustEmptyJSONArray(), true, nil
		}
		b, err := model.NormalizeMCPBindings(*v)
		if err != nil {
			return nil, sqltype.JSON{}, true, err
		}
		enc, err := sqltype.EncodeJSON(b)
		return b, enc, true, err
	case []byte:
		parsed, err := sqltype.ParseJSON(v)
		if err != nil {
			return nil, sqltype.JSON{}, true, err
		}
		b, enc, err := parseAndNormalizeMCPBindingsJSON(parsed)
		return b, enc, true, err
	case string:
		parsed, err := sqltype.ParseJSON([]byte(v))
		if err != nil {
			return nil, sqltype.JSON{}, true, err
		}
		b, enc, err := parseAndNormalizeMCPBindingsJSON(parsed)
		return b, enc, true, err
	default:
		return nil, sqltype.JSON{}, true, errors.ErrInvalidArgument.New("Unsupported mcp_bindings value type.")
	}
}

func cloneFieldsWithMCPBindings(fields map[string]any, encoded sqltype.JSON) map[string]any {
	out := maps.Clone(fields)
	out["mcp_bindings"] = encoded
	return out
}

// lockMCPServersForBindingsTx verifies every referenced MCP server exists and acquires FOR SHARE locks
// in ascending serverID order so concurrent DeleteMCPServer cannot race past binding commits.
func lockMCPServersForBindingsTx(tx *gorm.DB, bindings []model.MCPBinding) error {
	if len(bindings) == 0 {
		return nil
	}
	ids := make([]base.MCPServerID, 0, len(bindings))
	for _, b := range bindings {
		if err := b.ServerID.Validate(); err != nil {
			return err
		}
		ids = append(ids, b.ServerID)
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	for _, sid := range ids {
		var row model.MCPServer
		err := tx.Select("id").Clauses(clause.Locking{Strength: "SHARE"}).First(&row, "id = ?", sid).Error
		if err != nil {
			if stderrors.Is(err, gorm.ErrRecordNotFound) {
				return errors.ErrNotFound.Newf("MCP server %s not found.", sid)
			}
			return err
		}
	}
	return nil
}
