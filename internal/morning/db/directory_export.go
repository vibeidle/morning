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
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// ExportChannelDirectory streams strictly L1 directory records (contacts, groups, group_members)
// and origin sync coordinates for channelID from a consistent read snapshot, never touching L2 tables.
func (s *Store) ExportChannelDirectory(ctx context.Context, channelID base.ChannelID, emit func(model.DirectoryExportRecord) error) (model.DirectoryExportHeader, error) {
	if err := channelID.Validate(); err != nil {
		return model.DirectoryExportHeader{}, err
	}
	var hdr model.DirectoryExportHeader
	err := s.readSnapshot(ctx, func(tx *gorm.DB) error {
		var ch model.Channel
		if err := tx.Where("id = ?", channelID).First(&ch).Error; err != nil {
			return lookupError(err)
		}
		var local model.Morning
		if err := tx.Where("local = ?", true).First(&local).Error; err != nil {
			return lookupError(err)
		}
		var state model.ChannelSyncState
		hasState := true
		if err := tx.Where("channel_id = ?", channelID).First(&state).Error; err != nil {
			if stderrors.Is(err, gorm.ErrRecordNotFound) {
				hasState = false
			} else {
				return err
			}
		}
		var contacts []model.Contact
		if err := tx.Where("channel_id = ?", channelID).Order("id ASC").Find(&contacts).Error; err != nil {
			return err
		}
		var groups []model.Group
		if err := tx.Where("channel_id = ?", channelID).Order("id ASC").Find(&groups).Error; err != nil {
			return err
		}
		var members []model.GroupMember
		if err := tx.Where("channel_id = ?", channelID).Order("group_id ASC, contact_id ASC").Find(&members).Error; err != nil {
			return err
		}
		hasRows := len(contacts) > 0 || len(groups) > 0 || len(members) > 0
		var hasBaseline bool
		var ownerID base.MorningID
		var syncEpoch, seq int64
		if ch.DirectoryReconcileRequired {
			hasBaseline = false
		} else if ch.MorningID == local.ID {
			hasBaseline = (hasState && (state.OwnerMorningID == "" || state.OwnerMorningID == local.ID) && state.LastAppliedSeq > 0) || hasRows
			ownerID = cmp.Or(state.OwnerMorningID, local.ID)
			syncEpoch = state.SyncEpoch
			seq = state.LastAppliedSeq
			if hasBaseline {
				if syncEpoch < 1 {
					syncEpoch = 1
				}
				if seq < 1 {
					seq = 1
				}
			}
		} else {
			hasBaseline = hasState && state.OwnerMorningID == ch.MorningID && state.SyncEpoch > 0 && state.LastAppliedSeq > 0
			if hasBaseline {
				ownerID = state.OwnerMorningID
				syncEpoch = state.SyncEpoch
				seq = state.LastAppliedSeq
			}
		}
		hdr = model.DirectoryExportHeader{
			Type:           "header",
			OwnerMorningID: ownerID,
			SyncEpoch:      syncEpoch,
			Seq:            seq,
			HasBaseline:    hasBaseline,
		}
		if !hasBaseline || emit == nil {
			return nil
		}
		for i := range contacts {
			c := model.NewDirectoryExportContact(contacts[i])
			if err := emit(model.DirectoryExportRecord{Type: "contact", Contact: &c}); err != nil {
				return err
			}
		}
		for i := range groups {
			g := model.NewDirectoryExportGroup(groups[i])
			if err := emit(model.DirectoryExportRecord{Type: "group", Group: &g}); err != nil {
				return err
			}
		}
		for i := range members {
			m := model.NewDirectoryExportMember(members[i])
			if err := emit(model.DirectoryExportRecord{Type: "member", Member: &m}); err != nil {
				return err
			}
		}
		return nil
	})
	return hdr, err
}

// ChannelDirectoryCounts returns persisted L1 contact, group, and member counts for one Channel.
func (s *Store) ChannelDirectoryCounts(ctx context.Context, channelID base.ChannelID) (model.DirectoryCounts, error) {
	byID, err := s.BatchChannelDirectoryCounts(ctx, []base.ChannelID{channelID})
	if err != nil {
		return model.DirectoryCounts{}, err
	}
	return byID[channelID], nil
}

// BatchChannelDirectoryCounts returns persisted L1 contact, group, and member counts for a set of Channels in one grouped query.
func (s *Store) BatchChannelDirectoryCounts(ctx context.Context, channelIDs []base.ChannelID) (map[base.ChannelID]model.DirectoryCounts, error) {
	return batchChannelDirectoryCountsTx(s.readDB(ctx), channelIDs)
}

func batchChannelDirectoryCountsTx(tx *gorm.DB, channelIDs []base.ChannelID) (map[base.ChannelID]model.DirectoryCounts, error) {
	out := make(map[base.ChannelID]model.DirectoryCounts, len(channelIDs))
	if len(channelIDs) == 0 {
		return out, nil
	}
	type countRow struct {
		Kind      string
		ChannelID base.ChannelID
		Count     int64
	}
	var rows []countRow
	if err := tx.Raw(
		"SELECT 'c' AS kind, channel_id, COUNT(*) AS count FROM contacts WHERE channel_id IN ? GROUP BY channel_id "+
			"UNION ALL SELECT 'g' AS kind, channel_id, COUNT(*) AS count FROM groups WHERE channel_id IN ? GROUP BY channel_id "+
			"UNION ALL SELECT 'm' AS kind, channel_id, COUNT(*) AS count FROM group_members WHERE channel_id IN ? GROUP BY channel_id",
		channelIDs, channelIDs, channelIDs,
	).Scan(&rows).Error; err != nil {
		return nil, err
	}
	for _, r := range rows {
		c := out[r.ChannelID]
		switch r.Kind {
		case "c":
			c.Contacts = r.Count
		case "g":
			c.Groups = r.Count
		case "m":
			c.Members = r.Count
		}
		out[r.ChannelID] = c
	}
	return out, nil
}

// AllChannelSyncStates returns persisted sync states keyed by ChannelID.
func (s *Store) AllChannelSyncStates(ctx context.Context) (map[base.ChannelID]model.ChannelSyncState, error) {
	var rows []model.ChannelSyncState
	if err := s.readDB(ctx).Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make(map[base.ChannelID]model.ChannelSyncState, len(rows))
	for _, r := range rows {
		out[r.ChannelID] = r
	}
	return out, nil
}

// PurgeDisabledRemoteChannelDirectory clears local L1 directory cache for a disabled remote Channel,
// freezing valued L2 identities and writing a channel_disabled tombstone.
func (s *Store) PurgeDisabledRemoteChannelDirectory(ctx context.Context, channelID base.ChannelID) error {
	if err := channelID.Validate(); err != nil {
		return err
	}
	local, err := s.Morning(ctx)
	if err != nil {
		return err
	}
	now := sqltype.NormalizeTime(time.Now())
	if err := s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var ch model.Channel
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", channelID).First(&ch).Error; err != nil {
			return lookupError(err)
		}
		if ch.MorningID == local.ID {
			return errors.ErrConflict.New("Cannot purge directory cache for a local Channel.")
		}
		var en model.ChannelEnablement
		enErr := tx.Where("channel_id = ?", channelID).First(&en).Error
		if enErr != nil && !errors.Is(lookupError(enErr), errors.ErrNotFound) {
			return enErr
		}
		if en.State != model.ChannelEnablementDisabled {
			return errors.ErrConflict.New("Disable the remote Channel before purging its directory cache.")
		}
		if err := tx.Model(&model.Channel{}).Where("id = ?", ch.ID).Update("directory_purge_gen", gorm.Expr("directory_purge_gen + 1")).Error; err != nil {
			return err
		}
		var origin model.Morning
		_ = tx.Where("id = ?", ch.MorningID).First(&origin).Error
		if err := purgeChannelL1Tx(tx, ch.ID); err != nil {
			return err
		}
		return upsertChannelTombstoneTx(tx, ch, origin.Name, model.ArchiveReasonChannelDisabled, now)
	}); err != nil {
		return err
	}
	s.dirIndex.markChannelDirty(channelID, true)
	s.notifyChannelLabelsChanged(ChannelLabelChange{
		Kind:      ChannelLabelChangeChannel,
		ChannelID: channelID,
	})
	return nil
}

// ContactsByIDs batch-reads locally cached contacts for channelID by source IDs.
func (s *Store) ContactsByIDs(ctx context.Context, channelID base.ChannelID, ids []string) ([]model.Contact, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var rows []model.Contact
	err := s.readDB(ctx).Where("channel_id = ? AND id IN ?", channelID, ids).Find(&rows).Error
	return rows, err
}

// LocalGroup reads a locally cached group without triggering remote RPC.
func (s *Store) LocalGroup(ctx context.Context, channelID base.ChannelID, groupID string) (model.Group, error) {
	var row model.Group
	if err := s.readDB(ctx).Where("channel_id = ? AND id = ?", channelID, groupID).First(&row).Error; err != nil {
		return model.Group{}, lookupError(err)
	}
	return row, nil
}

// LocalContact reads a locally cached contact without triggering remote RPC.
func (s *Store) LocalContact(ctx context.Context, channelID base.ChannelID, contactID string) (model.Contact, error) {
	var row model.Contact
	if err := s.readDB(ctx).Where("channel_id = ? AND id = ?", channelID, contactID).First(&row).Error; err != nil {
		return model.Contact{}, lookupError(err)
	}
	return row, nil
}
