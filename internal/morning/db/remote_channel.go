package db

import (
	"context"
	stderrors "errors"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

// SaveRemoteChannels atomically applies owner metadata, preserving local edits and first ownership.
// Advertisements cannot replace a directly linked owner's handshake name or credentials.
func (s *Store) SaveRemoteChannels(ctx context.Context, items []model.RemoteChannel) error {
	local, err := s.Morning(ctx)
	if err != nil {
		return err
	}
	err = s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, item := range items {
			row := item.Channel
			owner := row.MorningID
			if owner == local.ID {
				return errors.ErrConflict.New("A remote advertisement cannot claim the local instance.")
			}
			if owner.Validate() != nil || !model.ValidReferenceName(item.MorningName) {
				return errors.ErrInvalidArgument.New("Invalid Channel owner.")
			}
			identity := model.Morning{ID: owner, Name: item.MorningName, DirectLink: false}
			if err := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "id"}}, DoUpdates: clause.AssignmentColumns([]string{"name", "updated_at"}), Where: clause.Where{Exprs: []clause.Expression{
				clause.Eq{Column: clause.Column{Table: "mornings", Name: "local"}, Value: false},
				clause.Eq{Column: clause.Column{Table: "mornings", Name: "direct_link"}, Value: false},
			}}}).Create(&identity).Error; err != nil {
				return err
			}
			row.Alias, row.Comment, row.Finger, row.Accessor = "", "", "", ""
			row.MessageBackupEnabled = false
			row.HasOwnerBackup = item.HasOwnerBackup
			result := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "id"}}, DoUpdates: clause.AssignmentColumns([]string{"name", "display_name", "avatar_url", "icon_json", "self_id", "account_id", "payload", "has_owner_backup", "updated_at"}), Where: clause.Where{Exprs: []clause.Expression{clause.Eq{Column: clause.Column{Table: "channels", Name: "morning_id"}, Value: owner}, clause.Eq{Column: clause.Column{Table: "channels", Name: "type"}, Value: row.ChannelType}}}}).Create(&row)
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected != 1 {
				return errors.ErrConflict.New("Remote Channel claim conflicts with existing ownership: " + string(row.ID))
			}
		}
		return nil
	})
	if database.Classify(err) == database.Unique {
		return errors.ErrConflict.New("Remote Channel account conflicts with existing identity.")
	}
	if err != nil {
		return err
	}
	for _, item := range items {
		s.dirIndex.markChannelDirty(item.Channel.ID, true)
	}
	return nil
}

// DeleteRemoteChannel removes only an already-authorized remote identity, never a local Channel.
// It freezes L2 identity snapshots, purges L1 cache, writes a tombstone, removes enablement/skills/revoked offers/claims, and GCs ghost owner rows.
func (s *Store) DeleteRemoteChannel(ctx context.Context, id base.ChannelID) error {
	return s.DeleteRemoteChannelWithOptions(ctx, id, model.DeleteRemoteChannelOptions{})
}

var errRetryDeleteChannelLock = stderrors.New("retry delete channel lock")

// DeleteRemoteChannelWithOptions atomically deletes a remote Channel under strict mornings -> channels FOR UPDATE lock order.
// When opts.RequireDetached is true, deletion fails with 409 Conflict unless the Channel has no active direct-peer offers
// and is either owned by a non-direct peer or has a revoked direct-peer offer.
func (s *Store) DeleteRemoteChannelWithOptions(ctx context.Context, id base.ChannelID, opts model.DeleteRemoteChannelOptions) error {
	if err := id.Validate(); err != nil {
		return err
	}
	local, err := s.Morning(ctx)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	deleted := false

	for attempt := range 5 {
		var peek model.Channel
		peekErr := s.handle.Read().WithContext(ctx).Select("id, morning_id").Where("id = ?", id).First(&peek).Error
		if errors.Is(lookupError(peekErr), errors.ErrNotFound) {
			return nil
		}
		if peekErr != nil {
			return peekErr
		}
		if peek.MorningID == local.ID {
			return errors.ErrInvalidArgument.New("Only offline remote Channels can be deleted.")
		}
		expectedOwner := peek.MorningID

		txErr := s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			var origin model.Morning
			originErr := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", expectedOwner).First(&origin).Error
			originLocked := originErr == nil
			if originErr != nil && !errors.Is(lookupError(originErr), errors.ErrNotFound) {
				return originErr
			}

			var ch model.Channel
			findErr := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", id).First(&ch).Error
			if errors.Is(lookupError(findErr), errors.ErrNotFound) {
				return nil
			}
			if findErr != nil {
				return findErr
			}
			if ch.MorningID == local.ID {
				return errors.ErrInvalidArgument.New("Only offline remote Channels can be deleted.")
			}
			if ch.MorningID != expectedOwner || (!originLocked && attempt < 4) {
				return errRetryDeleteChannelLock
			}

			if opts.RequireDetached {
				var activeDirectCount int64
				if err := tx.Table("peer_channel_offers AS o").
					Joins("JOIN mornings AS m ON m.id = o.peer_device_id").
					Where("o.channel_id = ? AND o.revoked_at IS NULL AND m.local = ? AND m.direct_link = ?", id, false, true).
					Count(&activeDirectCount).Error; err != nil {
					return err
				}
				if activeDirectCount > 0 {
					return errors.ErrConflict.New("Remote Channel is still offered by a direct device.")
				}
				var revokedDirectCount int64
				if err := tx.Table("peer_channel_offers AS o").
					Joins("JOIN mornings AS m ON m.id = o.peer_device_id").
					Where("o.channel_id = ? AND o.revoked_at IS NOT NULL AND m.local = ? AND m.direct_link = ?", id, false, true).
					Count(&revokedDirectCount).Error; err != nil {
					return err
				}
				ownerIsDirect := origin.ID == ch.MorningID && !origin.Local && origin.DirectLink
				if revokedDirectCount == 0 && ownerIsDirect {
					return errors.ErrConflict.New("Remote Channel is not detached.")
				}
			}

			if err := purgeChannelL1Tx(tx, ch.ID); err != nil {
				return err
			}
			if opts.DeleteEntities {
				if err := purgeChannelL2DeepTx(tx, ch.ID); err != nil {
					return err
				}
			}
			if err := upsertChannelTombstoneTx(tx, ch, origin.Name, model.ArchiveReasonChannelRemoved, now); err != nil {
				return err
			}
			if err := tx.Where("id = ? AND morning_id <> ?", id, local.ID).Delete(&model.Channel{}).Error; err != nil {
				return err
			}
			if err := tx.Where("channel_id = ?", id).Delete(&model.ChannelEnablement{}).Error; err != nil {
				return err
			}
			if err := deleteSkillsByPrefixTx(tx, model.SkillSourceChannel, "channel."+string(id)+"."); err != nil {
				return err
			}
			if err := tx.Where(
				"channel_id = ? AND (revoked_at IS NOT NULL OR peer_device_id NOT IN (SELECT id FROM mornings WHERE local = ? AND direct_link = ?))",
				id, false, true,
			).Delete(&model.PeerChannelOffer{}).Error; err != nil {
				return err
			}
			if err := tx.Where("channel_id = ? AND status = ?", id, model.ClaimStatusPending).Delete(&model.ChannelOwnershipClaim{}).Error; err != nil {
				return err
			}
			if originLocked {
				if err := gcGhostMorningTx(tx, ch.MorningID); err != nil {
					return err
				}
			}
			deleted = true
			return nil
		})
		if stderrors.Is(txErr, errRetryDeleteChannelLock) {
			if attempt == 4 {
				return errors.ErrConflict.New("Channel ownership changed concurrently; retry.")
			}
			continue
		}
		if txErr != nil {
			return txErr
		}
		break
	}
	if deleted {
		s.dirIndex.markChannelDirty(id, true)
		s.notifyChannelLabelsChanged(ChannelLabelChange{
			Kind:      ChannelLabelChangeDeleteChannel,
			ChannelID: id,
		})
	}
	return nil
}

// DeleteLocalChannelWithOptions atomically deletes an offline local Channel under mornings -> channels FOR UPDATE lock order.
// It clears L1 cache (freezing L2 snapshots when DeleteEntities is false), optionally deep-purges L2 identities/relations/labels,
// writes a channel_removed tombstone, and deletes channel, enablement, channel skills, and pending claim rows.
func (s *Store) DeleteLocalChannelWithOptions(ctx context.Context, id base.ChannelID, opts model.DeleteRemoteChannelOptions) error {
	if err := id.Validate(); err != nil {
		return err
	}
	local, err := s.Morning(ctx)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	deleted := false

	txErr := s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var origin model.Morning
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", local.ID).First(&origin).Error; err != nil {
			return lookupError(err)
		}
		var ch model.Channel
		findErr := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", id).First(&ch).Error
		if errors.Is(lookupError(findErr), errors.ErrNotFound) {
			return nil
		}
		if findErr != nil {
			return findErr
		}
		if ch.MorningID != local.ID {
			return errors.ErrInvalidArgument.New("Channel is not owned by this instance.")
		}
		if err := purgeChannelL1Tx(tx, ch.ID); err != nil {
			return err
		}
		if opts.DeleteEntities {
			if err := purgeChannelL2DeepTx(tx, ch.ID); err != nil {
				return err
			}
		}
		if err := upsertChannelTombstoneTx(tx, ch, origin.Name, model.ArchiveReasonChannelRemoved, now); err != nil {
			return err
		}
		if err := tx.Where("id = ? AND morning_id = ?", id, local.ID).Delete(&model.Channel{}).Error; err != nil {
			return err
		}
		if err := tx.Where("channel_id = ?", id).Delete(&model.ChannelEnablement{}).Error; err != nil {
			return err
		}
		if err := deleteSkillsByPrefixTx(tx, model.SkillSourceChannel, "channel."+string(id)+"."); err != nil {
			return err
		}
		if err := tx.Where("channel_id = ? AND status = ?", id, model.ClaimStatusPending).Delete(&model.ChannelOwnershipClaim{}).Error; err != nil {
			return err
		}
		deleted = true
		return nil
	})
	if txErr != nil {
		return txErr
	}
	if deleted {
		s.dirIndex.markChannelDirty(id, true)
		s.notifyChannelLabelsChanged(ChannelLabelChange{
			Kind:      ChannelLabelChangeDeleteChannel,
			ChannelID: id,
		})
	}
	return nil
}

// ChannelDeletePreview computes persisted directory, identity, remote-offer, and impact counts for deleting a Channel.
func (s *Store) ChannelDeletePreview(ctx context.Context, id base.ChannelID) (model.ChannelDeletePreview, error) {
	if err := id.Validate(); err != nil {
		return model.ChannelDeletePreview{}, err
	}
	local, err := s.Morning(ctx)
	if err != nil {
		return model.ChannelDeletePreview{}, err
	}
	tx := s.readDB(ctx)
	var ch model.Channel
	if err := tx.Where("id = ?", id).First(&ch).Error; err != nil {
		return model.ChannelDeletePreview{}, lookupError(err)
	}
	preview := model.ChannelDeletePreview{
		Remote: ch.MorningID != local.ID,
	}
	if err := tx.Model(&model.Contact{}).Where("channel_id = ?", id).Count(&preview.ContactsCount).Error; err != nil {
		return model.ChannelDeletePreview{}, err
	}
	if err := tx.Model(&model.Group{}).Where("channel_id = ?", id).Count(&preview.GroupsCount).Error; err != nil {
		return model.ChannelDeletePreview{}, err
	}
	if err := tx.Model(&model.Identity{}).Where("channel_id = ?", id).Count(&preview.IdentitiesCount).Error; err != nil {
		return model.ChannelDeletePreview{}, err
	}
	impact, affAuto, affWeb, affOut, err := channelImpactDetailsTx(tx, []base.ChannelID{id}, true)
	if err != nil {
		return model.ChannelDeletePreview{}, err
	}
	preview.Impact = impact
	preview.AffectedAutomations = affAuto
	preview.AffectedWebhooks = affWeb
	preview.AffectedOutbox = affOut

	if preview.Remote {
		var activeDirectCount int64
		if err := tx.Table("peer_channel_offers AS o").
			Joins("JOIN mornings AS m ON m.id = o.peer_device_id").
			Where("o.channel_id = ? AND o.revoked_at IS NULL AND m.local = ? AND m.direct_link = ?", id, false, true).
			Count(&activeDirectCount).Error; err != nil {
			return model.ChannelDeletePreview{}, err
		}
		preview.HasActiveRemoteOffer = activeDirectCount > 0
		if !preview.HasActiveRemoteOffer {
			var revokedDirectCount int64
			if err := tx.Table("peer_channel_offers AS o").
				Joins("JOIN mornings AS m ON m.id = o.peer_device_id").
				Where("o.channel_id = ? AND o.revoked_at IS NOT NULL AND m.local = ? AND m.direct_link = ?", id, false, true).
				Count(&revokedDirectCount).Error; err != nil {
				return model.ChannelDeletePreview{}, err
			}
			if revokedDirectCount > 0 {
				preview.DetachedReason = model.ChannelDetachedWithdrawn
			} else {
				var origin model.Morning
				originErr := tx.Where("id = ?", ch.MorningID).First(&origin).Error
				if originErr != nil || origin.Local || !origin.DirectLink {
					preview.DetachedReason = model.ChannelDetachedSourceRemoved
				}
			}
		}
	}
	return preview, nil
}
