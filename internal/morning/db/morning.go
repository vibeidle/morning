package db

import (
	"context"
	"os"
	"slices"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// EnsureMorning initializes the local identity once, including concurrent first use.
// Channel name uniqueness is local to this instance; the partial-index predicate requires its validated ID as a literal.
func (s *Store) EnsureMorning(ctx context.Context) (model.Morning, error) {
	row, err := s.Morning(ctx)
	if err == nil {
		return row, nil
	}
	if !errors.Is(err, errors.ErrNotFound) {
		return row, err
	}
	hostname, err := os.Hostname()
	if err != nil {
		return row, err
	}
	row = model.Morning{ID: base.NewMorningID(), Local: true, Name: DefaultMorningName(hostname)}
	err = s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&row).Error; err != nil {
			return err
		}
		var err error
		row, err = gorm.G[model.Morning](tx).Where("local = ?", true).First(ctx)
		if err != nil {
			return err
		}
		if err := row.ID.Validate(); err != nil {
			return err
		}
		return tx.Exec("CREATE UNIQUE INDEX IF NOT EXISTS idx_channels_name ON channels(name) WHERE morning_id = '" + string(row.ID) + "'").Error
	})
	return row, err
}

// DefaultMorningName strips a trailing mDNS .local suffix from a hostname for display.
func DefaultMorningName(hostname string) string {
	trimmed := strings.TrimSpace(hostname)
	if len(trimmed) > len(".local") && strings.EqualFold(trimmed[len(trimmed)-len(".local"):], ".local") {
		trimmed = strings.TrimSpace(trimmed[:len(trimmed)-len(".local")])
	}
	if trimmed == "" {
		return hostname
	}
	return trimmed
}

// Morning reads the local instance identity.
func (s *Store) Morning(ctx context.Context) (model.Morning, error) {
	var row model.Morning
	err := s.readDB(ctx).Where("local = ?", true).First(&row).Error
	return row, lookupError(err)
}

// RenameMorning changes only the administrator-owned name.
func (s *Store) RenameMorning(ctx context.Context, name string) (model.Morning, error) {
	if err := s.writeDB(ctx).Model(&model.Morning{}).Where("local = ?", true).Update("name", name).Error; err != nil {
		return model.Morning{}, err
	}
	return s.Morning(ctx)
}

// Mornings lists all known identities, including the local instance and owner-only metadata rows.
func (s *Store) Mornings(ctx context.Context) ([]model.Morning, error) {
	return gorm.G[model.Morning](s.handle.Read()).Order("id").Find(ctx)
}

// DirectLinkMornings lists only remote instances with a direct connection relationship,
// excluding the local instance and indirect multi-hop owner metadata rows.
func (s *Store) DirectLinkMornings(ctx context.Context) ([]model.Morning, error) {
	return gorm.G[model.Morning](s.handle.Read()).Where("local = ? AND direct_link = ?", false, true).Order("id").Find(ctx)
}

// MorningByID fetches a single Morning identity row by ID.
func (s *Store) MorningByID(ctx context.Context, id base.MorningID) (model.Morning, error) {
	var row model.Morning
	err := s.readDB(ctx).Where("id = ?", id).First(&row).Error
	return row, lookupError(err)
}

// SaveRemote records only the direction whose handshake succeeded, preserving local aliases and the other direction.
func (s *Store) SaveRemote(ctx context.Context, row model.Morning, outbound bool) error {
	columns := []string{"name", "updated_at", "accessor", "direct_link"}
	if outbound {
		columns = []string{"name", "updated_at", "url", "key", "enabled", "outbound_paused", "last_error", "last_error_code", "alias", "direct_link"}
		row.OutboundPaused = false
		row.LastError = ""
		row.LastErrorCode = ""
	}
	if !outbound {
		row.Key = ""
		row.URL = ""
		row.Enabled = false
	}
	row.Local = false
	row.DirectLink = true
	if row.NewChannelPolicy == "" {
		row.NewChannelPolicy = model.NewChannelPolicyAsk
	}
	if !outbound && row.Accessor != "" {
		err := s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			var key model.APIKey
			if kErr := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", row.Accessor).First(&key).Error; kErr == nil {
				if key.Status != model.APIKeyStatusActive {
					return errors.ErrUnauthenticated.New("API key is disabled.")
				}
			} else if !errors.Is(lookupError(kErr), errors.ErrNotFound) {
				return kErr
			}
			return tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "id"}}, DoUpdates: clause.AssignmentColumns(columns), Where: clause.Where{Exprs: []clause.Expression{clause.Eq{Column: clause.Column{Table: "mornings", Name: "local"}, Value: false}}}}).Create(&row).Error
		})
		return morningWriteError(err)
	}
	err := s.handle.Write().WithContext(ctx).Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "id"}}, DoUpdates: clause.AssignmentColumns(columns), Where: clause.Where{Exprs: []clause.Expression{clause.Eq{Column: clause.Column{Table: "mornings", Name: "local"}, Value: false}}}}).Create(&row).Error
	return morningWriteError(err)
}

// RollbackInboundRemote restores an existing Morning row's inbound binding after a failed upgrade
// while preserving any concurrently committed outbound link (URL != "") and its direct_link flag.
func (s *Store) RollbackInboundRemote(ctx context.Context, prev model.Morning, expectedAccessor base.APIKeyID) error {
	return s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var current model.Morning
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ? AND local = ?", prev.ID, false).First(&current).Error; err != nil {
			if errors.Is(lookupError(err), errors.ErrNotFound) {
				return nil
			}
			return err
		}
		if current.Accessor != expectedAccessor {
			return nil
		}
		updates := map[string]any{
			"accessor":    prev.Accessor,
			"direct_link": prev.DirectLink || current.URL != "",
		}
		if current.URL == prev.URL {
			updates["name"] = prev.Name
		}
		return tx.Model(&model.Morning{}).Where("id = ? AND local = ?", prev.ID, false).Updates(updates).Error
	})
}

// SetRemotePaused persists bidirectional disconnect/reconnect state for a direct peer.
// direction may be "outbound", "inbound", or "both".
func (s *Store) SetRemotePaused(ctx context.Context, id base.MorningID, direction string, paused bool) error {
	return s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var row model.Morning
		if err := tx.Where("id = ? AND local = ?", id, false).First(&row).Error; err != nil {
			return lookupError(err)
		}
		updates := map[string]any{}
		if direction == "outbound" || direction == "both" {
			updates["outbound_paused"] = paused
			if row.URL != "" {
				updates["enabled"] = !paused
				if !paused {
					updates["last_error"] = ""
					updates["last_error_code"] = ""
				}
			}
		}
		if direction == "inbound" || direction == "both" {
			updates["inbound_paused"] = paused
		}
		if len(updates) == 0 {
			return errors.ErrInvalidArgument.New("Direction must be outbound, inbound, or both.")
		}
		return tx.Model(&model.Morning{}).Where("id = ? AND local = ?", id, false).Updates(updates).Error
	})
}

// SetRemoteNewChannelPolicy updates a direct peer's policy for newly offered channels ("ask" or "enable").
func (s *Store) SetRemoteNewChannelPolicy(ctx context.Context, id base.MorningID, policy string) error {
	if !model.ValidNewChannelPolicy(policy) {
		return errors.ErrInvalidArgument.New("New channel policy must be ask or enable.")
	}
	res := s.handle.Write().WithContext(ctx).Model(&model.Morning{}).Where("id = ? AND local = ? AND direct_link = ?", id, false, true).Update("new_channel_policy", policy)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return errors.ErrNotFound
	}
	return nil
}

// gcGhostMorningTx deletes a non-local, non-direct Morning row once zero channels reference it.
// Tombstones carry their own origin_morning_name snapshot, so tombstone presence never blocks GC.
// Caller must already hold a FOR UPDATE lock on mornings(id).
func gcGhostMorningTx(tx *gorm.DB, id base.MorningID) error {
	if id == "" {
		return nil
	}
	var row model.Morning
	if err := tx.Where("id = ?", id).First(&row).Error; err != nil {
		if errors.Is(lookupError(err), errors.ErrNotFound) {
			return nil
		}
		return err
	}
	if row.Local || row.DirectLink {
		return nil
	}
	var chCount int64
	if err := tx.Model(&model.Channel{}).Where("morning_id = ?", id).Count(&chCount).Error; err != nil {
		return err
	}
	if chCount > 0 {
		return nil
	}
	return tx.Where("id = ? AND local = ? AND direct_link = ?", id, false, false).Delete(&model.Morning{}).Error
}

// ReplaceRemoteIdentity migrates an existing outbound configuration from oldID to a reinstalled peer's newID.
// The previous row retires completely (direct_link=false, accessor cleared, no API key disabled) and is GC'd if zero channels remain.
// When an existing target row already has a non-empty alias, omitting or passing an empty explicitAlias preserves it.
func (s *Store) ReplaceRemoteIdentity(ctx context.Context, oldID base.MorningID, newRow model.Morning, explicitAlias *string) error {
	if oldID == newRow.ID {
		return errors.ErrConflict.New("Remote device identity has not changed.")
	}
	return s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		lockIDs := []base.MorningID{oldID, newRow.ID}
		slices.Sort(lockIDs)
		lockIDs = slices.Compact(lockIDs)
		var locked []model.Morning
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id IN ?", lockIDs).Order("id ASC").Find(&locked).Error; err != nil {
			return err
		}
		var old, existingTarget model.Morning
		foundOld, foundTarget := false, false
		for _, m := range locked {
			if m.ID == oldID {
				old = m
				foundOld = true
			}
			if m.ID == newRow.ID {
				existingTarget = m
				foundTarget = true
			}
		}
		if !foundOld || old.Local {
			return errors.ErrNotFound
		}
		if foundTarget {
			if existingTarget.Local {
				return errors.ErrInvalidArgument.New("Cannot replace with the local instance.")
			}
			if existingTarget.URL != "" {
				return &model.LinkDuplicateError{
					RemoteID:   existingTarget.ID,
					RemoteName: existingTarget.Name,
					Cause:      model.ErrLinkDuplicate.Wrap(errors.ErrConflict, "This instance already has an outbound URL."),
				}
			}
		}

		newRow.Local = false
		newRow.DirectLink = true
		newRow.Enabled = true
		newRow.OutboundPaused = false
		newRow.LastError = ""
		newRow.LastErrorCode = ""
		if explicitAlias != nil && *explicitAlias != "" {
			newRow.Alias = *explicitAlias
		} else if foundTarget && existingTarget.Alias != "" {
			newRow.Alias = existingTarget.Alias
		} else if newRow.Alias == "" {
			newRow.Alias = old.Alias
		}
		if newRow.SharedChannelPermissions.IsSQLNull() {
			newRow.SharedChannelPermissions = old.SharedChannelPermissions
		}
		if newRow.NewChannelPolicy == "" {
			newRow.NewChannelPolicy = old.NewChannelPolicy
		}
		if newRow.NewChannelPolicy == "" {
			newRow.NewChannelPolicy = model.NewChannelPolicyAsk
		}

		if err := tx.Where("peer_device_id = ?", oldID).Delete(&model.PeerChannelOffer{}).Error; err != nil {
			return err
		}
		if err := tx.Where("incoming_peer_device_id = ? AND status = ?", oldID, model.ClaimStatusPending).Delete(&model.ChannelOwnershipClaim{}).Error; err != nil {
			return err
		}

		if err := tx.Model(&model.Morning{}).Where("id = ? AND local = ?", oldID, false).Updates(map[string]any{
			"url":                        "",
			"key":                        "",
			"alias":                      "",
			"enabled":                    false,
			"outbound_paused":            false,
			"inbound_paused":             false,
			"last_error":                 "",
			"last_error_code":            "",
			"accessor":                   "",
			"pending_share_request":      nil,
			"shared_channel_permissions": "[]",
			"direct_link":                false,
		}).Error; err != nil {
			return err
		}

		if err := tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "id"}},
			DoUpdates: clause.AssignmentColumns([]string{"name", "updated_at", "url", "key", "enabled", "outbound_paused", "last_error", "last_error_code", "alias", "shared_channel_permissions", "new_channel_policy", "direct_link"}),
			Where:     clause.Where{Exprs: []clause.Expression{clause.Eq{Column: clause.Column{Table: "mornings", Name: "local"}, Value: false}}},
		}).Create(&newRow).Error; err != nil {
			return morningWriteError(err)
		}

		return gcGhostMorningTx(tx, oldID)
	})
}

// SeparateRemoteIdentity keeps oldID as a disconnected direct device while attaching newRow to the URL.
func (s *Store) SeparateRemoteIdentity(ctx context.Context, oldID base.MorningID, newRow model.Morning) error {
	if oldID == newRow.ID {
		return errors.ErrConflict.New("Remote device identity has not changed.")
	}
	return s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		lockIDs := []base.MorningID{oldID, newRow.ID}
		slices.Sort(lockIDs)
		lockIDs = slices.Compact(lockIDs)
		var locked []model.Morning
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id IN ?", lockIDs).Order("id ASC").Find(&locked).Error; err != nil {
			return err
		}
		var old, existingTarget model.Morning
		foundOld, foundTarget := false, false
		for _, m := range locked {
			if m.ID == oldID {
				old = m
				foundOld = true
			}
			if m.ID == newRow.ID {
				existingTarget = m
				foundTarget = true
			}
		}
		if !foundOld || old.Local {
			return errors.ErrNotFound
		}
		if foundTarget {
			if existingTarget.Local {
				return errors.ErrInvalidArgument.New("Cannot connect the local instance.")
			}
			if existingTarget.URL != "" {
				return &model.LinkDuplicateError{
					RemoteID:   existingTarget.ID,
					RemoteName: existingTarget.Name,
					Cause:      model.ErrLinkDuplicate.Wrap(errors.ErrConflict, "This instance already has an outbound URL."),
				}
			}
		}
		if err := tx.Model(&model.Morning{}).Where("id = ? AND local = ?", oldID, false).Updates(map[string]any{
			"url":             "",
			"key":             "",
			"enabled":         false,
			"outbound_paused": true,
			"last_error":      "",
			"last_error_code": "",
			"direct_link":     true,
		}).Error; err != nil {
			return err
		}

		newRow.Local = false
		newRow.DirectLink = true
		newRow.Enabled = true
		newRow.OutboundPaused = false
		newRow.LastError = ""
		newRow.LastErrorCode = ""
		if newRow.Alias == "" && foundTarget && existingTarget.Alias != "" {
			newRow.Alias = existingTarget.Alias
		}
		if newRow.NewChannelPolicy == "" {
			newRow.NewChannelPolicy = model.NewChannelPolicyAsk
		}
		if newRow.SharedChannelPermissions.IsSQLNull() {
			encoded, err := sqltype.EncodeJSON([]base.ChannelPermission{})
			if err != nil {
				return err
			}
			newRow.SharedChannelPermissions = encoded
		}
		if err := tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "id"}},
			DoUpdates: clause.AssignmentColumns([]string{"name", "updated_at", "url", "key", "enabled", "outbound_paused", "last_error", "last_error_code", "alias", "shared_channel_permissions", "new_channel_policy", "direct_link"}),
			Where:     clause.Where{Exprs: []clause.Expression{clause.Eq{Column: clause.Column{Table: "mornings", Name: "local"}, Value: false}}},
		}).Create(&newRow).Error; err != nil {
			return morningWriteError(err)
		}
		return nil
	})
}

// SetMorningAlias changes only this instance's local reference.
func (s *Store) SetMorningAlias(ctx context.Context, id base.MorningID, alias string) error {
	result := s.handle.Write().WithContext(ctx).Model(&model.Morning{}).Where("id = ?", id).Update("alias", alias)
	if result.Error != nil {
		return morningWriteError(result.Error)
	}
	if result.RowsAffected == 0 {
		return errors.ErrNotFound
	}
	return nil
}

// SetRemoteName accepts a live remote's name without modifying its local alias.
func (s *Store) SetRemoteName(ctx context.Context, id base.MorningID, name string) error {
	return s.handle.Write().WithContext(ctx).Model(&model.Morning{}).Where("id = ? AND local = ?", id, false).Update("name", name).Error
}

// SetRemoteState persists outbound failure, structured error code, and retry policy across restarts.
func (s *Store) SetRemoteState(ctx context.Context, id base.MorningID, enabled bool, failure, failureCode string) error {
	return s.handle.Write().WithContext(ctx).Model(&model.Morning{}).Where("id = ? AND local = ?", id, false).Updates(map[string]any{
		"enabled":         enabled,
		"last_error":      failure,
		"last_error_code": failureCode,
	}).Error
}

// RemoveRemote clears only outbound credentials, retaining identity, alias and inbound history.
func (s *Store) RemoveRemote(ctx context.Context, id base.MorningID) error {
	return s.handle.Write().WithContext(ctx).Model(&model.Morning{}).Where("id = ? AND local = ?", id, false).Updates(map[string]any{
		"url":                        "",
		"key":                        "",
		"enabled":                    false,
		"last_error":                 "",
		"last_error_code":            "",
		"shared_channel_permissions": "[]",
	}).Error
}

// DeleteRemote releases an inbound identity after its connection has closed.
func (s *Store) DeleteRemote(ctx context.Context, id base.MorningID) error {
	count, err := gorm.G[model.Channel](s.handle.Read()).Where("morning_id = ?", id).Count(ctx, "*")
	if err != nil {
		return err
	}
	if count > 0 {
		return errors.ErrConflict.New("Delete retained remote Channels before removing their owning instance.")
	}
	_, err = gorm.G[model.Morning](s.handle.Write()).Where("id = ? AND local = ? AND url = ?", id, false, "").Delete(ctx)
	return err
}

func morningWriteError(err error) error {
	if database.Classify(err) == database.Unique {
		return errors.ErrConflict.New("Instance alias or URL is already in use.")
	}
	return err
}

// SetRemoteShares replaces the outbound share selection without touching either credential.
func (s *Store) SetRemoteShares(ctx context.Context, id base.MorningID, grants []base.ChannelPermission) error {
	if grants == nil {
		grants = []base.ChannelPermission{}
	}
	value, err := sqltype.EncodeJSON(grants)
	if err != nil {
		return err
	}
	result := s.handle.Write().WithContext(ctx).Model(&model.Morning{}).Where("id = ? AND local = ? AND url <> ?", id, false, "").Update("shared_channel_permissions", value)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return errors.ErrNotFound
	}
	return nil
}
