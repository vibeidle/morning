package db

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	stderrors "errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
)

// UpsertPeerChannelOffers persists a full or incremental (PATCH) catalog offer snapshot from peerID.
// Existing rows retain first_seen_at and seen; withdrawn offers are marked with revoked_at instead of hard-deleted.
func (s *Store) UpsertPeerChannelOffers(ctx context.Context, peerID base.MorningID, offers []model.PeerChannelOffer, full bool, changedIDs []base.ChannelID) error {
	if err := peerID.Validate(); err != nil {
		return err
	}
	now := time.Now().UTC()
	return s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var existing []model.PeerChannelOffer
		if err := tx.Where("peer_device_id = ?", peerID).Find(&existing).Error; err != nil {
			return err
		}
		existingMap := make(map[base.ChannelID]model.PeerChannelOffer, len(existing))
		for _, row := range existing {
			existingMap[row.ChannelID] = row
		}
		var enablementRows []model.ChannelEnablement
		if err := tx.Find(&enablementRows).Error; err != nil {
			return err
		}
		enablementMap := make(map[base.ChannelID]string, len(enablementRows))
		for _, row := range enablementRows {
			enablementMap[row.ChannelID] = row.State
		}

		seenIncoming := make(map[base.ChannelID]bool, len(offers))
		for _, offer := range offers {
			if offer.ChannelID.Validate() != nil || offer.OriginMorningID.Validate() != nil {
				continue
			}
			offer.PeerDeviceID = peerID
			seenIncoming[offer.ChannelID] = true
			if offer.LastSeenAt.IsZero() {
				offer.LastSeenAt = now
			}
			if prev, ok := existingMap[offer.ChannelID]; ok {
				offer.FirstSeenAt = prev.FirstSeenAt
				offer.Seen = prev.Seen
				offer.RevokedAt = nil
				if offer.Visited == nil {
					offer.Visited = sqltype.StringList{}
				}
				if err := tx.Model(&model.PeerChannelOffer{}).
					Where("peer_device_id = ? AND channel_id = ?", peerID, offer.ChannelID).
					Updates(map[string]any{
						"origin_morning_id":   offer.OriginMorningID,
						"origin_morning_name": offer.OriginMorningName,
						"type":                offer.ChannelType,
						"name":                offer.Name,
						"display_name":        offer.DisplayName,
						"avatar_url":          offer.AvatarURL,
						"icon_json":           offer.IconJSON,
						"self_id":             offer.SelfID,
						"account_id":          offer.AccountID,
						"payload":             offer.Payload,
						"has_owner_backup":    offer.HasOwnerBackup,
						"permission":          offer.Permission,
						"online":              offer.Online,
						"owner_offline":       offer.OwnerOffline,
						"hops":                offer.Hops,
						"visited":             offer.Visited,
						"last_seen_at":        offer.LastSeenAt,
						"revoked_at":          nil,
					}).Error; err != nil {
					return err
				}
			} else {
				if offer.Visited == nil {
					offer.Visited = sqltype.StringList{}
				}
				if offer.FirstSeenAt.IsZero() {
					offer.FirstSeenAt = now
				}
				if state := enablementMap[offer.ChannelID]; state != "" && state != model.ChannelEnablementUndecided {
					offer.Seen = true
				}
				offer.RevokedAt = nil
				if err := tx.Create(&offer).Error; err != nil {
					return err
				}
			}
		}

		if full {
			for chID, prev := range existingMap {
				if !seenIncoming[chID] && prev.RevokedAt == nil {
					if err := tx.Model(&model.PeerChannelOffer{}).
						Where("peer_device_id = ? AND channel_id = ?", peerID, chID).
						Update("revoked_at", now).Error; err != nil {
						return err
					}
				}
			}
		} else {
			for _, chID := range changedIDs {
				if !seenIncoming[chID] {
					if prev, ok := existingMap[chID]; ok && prev.RevokedAt == nil {
						if err := tx.Model(&model.PeerChannelOffer{}).
							Where("peer_device_id = ? AND channel_id = ?", peerID, chID).
							Update("revoked_at", now).Error; err != nil {
							return err
						}
					}
				}
			}
		}
		return nil
	})
}

// MarkPeerChannelOffersSeen marks specific (or all, when channelIDs is empty) active offers from peerID as seen.
func (s *Store) MarkPeerChannelOffersSeen(ctx context.Context, peerID base.MorningID, channelIDs []base.ChannelID) error {
	q := s.writeDB(ctx).Model(&model.PeerChannelOffer{}).Where("peer_device_id = ? AND revoked_at IS NULL", peerID)
	if len(channelIDs) > 0 {
		q = q.Where("channel_id IN ?", channelIDs)
	}
	return q.Update("seen", true).Error
}

// PeerChannelOffers returns persisted offers for one peer, optionally including revoked rows.
func (s *Store) PeerChannelOffers(ctx context.Context, peerID base.MorningID, includeRevoked bool) ([]model.PeerChannelOffer, error) {
	q := s.readDB(ctx).Where("peer_device_id = ?", peerID)
	if !includeRevoked {
		q = q.Where("revoked_at IS NULL")
	}
	var rows []model.PeerChannelOffer
	err := q.Order("channel_id ASC").Find(&rows).Error
	return rows, err
}

// AllActivePeerChannelOffers returns all non-revoked offers across all peers.
func (s *Store) AllActivePeerChannelOffers(ctx context.Context) ([]model.PeerChannelOffer, error) {
	var rows []model.PeerChannelOffer
	err := s.readDB(ctx).Where("revoked_at IS NULL").Order("peer_device_id ASC, channel_id ASC").Find(&rows).Error
	return rows, err
}

// ActiveOffersForChannel returns all non-revoked peer offers carrying channelID.
func (s *Store) ActiveOffersForChannel(ctx context.Context, channelID base.ChannelID) ([]model.PeerChannelOffer, error) {
	var rows []model.PeerChannelOffer
	err := s.readDB(ctx).Where("channel_id = ? AND revoked_at IS NULL", channelID).Order("peer_device_id ASC").Find(&rows).Error
	return rows, err
}

// PeerChannelOffersForChannels returns all persisted offers (both active and revoked) for the given Channel IDs.
func (s *Store) PeerChannelOffersForChannels(ctx context.Context, channelIDs []base.ChannelID) ([]model.PeerChannelOffer, error) {
	if len(channelIDs) == 0 {
		return nil, nil
	}
	var rows []model.PeerChannelOffer
	err := s.readDB(ctx).Where("channel_id IN ?", channelIDs).Order("peer_device_id ASC, channel_id ASC").Find(&rows).Error
	return rows, err
}

// ChannelEnablementState returns the persisted tri-state enablement for a Channel, defaulting to undecided.
func (s *Store) ChannelEnablementState(ctx context.Context, channelID base.ChannelID) (string, error) {
	var row model.ChannelEnablement
	err := s.readDB(ctx).Where("channel_id = ?", channelID).First(&row).Error
	if errors.Is(lookupError(err), errors.ErrNotFound) {
		return model.ChannelEnablementUndecided, nil
	}
	if err != nil {
		return "", err
	}
	return row.State, nil
}

// AllChannelEnablements returns a map of channelID -> enablement state.
func (s *Store) AllChannelEnablements(ctx context.Context) (map[base.ChannelID]string, error) {
	var rows []model.ChannelEnablement
	if err := s.readDB(ctx).Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make(map[base.ChannelID]string, len(rows))
	for _, r := range rows {
		out[r.ChannelID] = r.State
	}
	return out, nil
}

// SetChannelEnablement persists an explicit tri-state enablement choice for channelID.
func (s *Store) SetChannelEnablement(ctx context.Context, channelID base.ChannelID, state string) error {
	if err := channelID.Validate(); err != nil {
		return err
	}
	if !model.ValidChannelEnablementState(state) {
		return errors.ErrInvalidArgument.New("Invalid channel enablement state.")
	}
	row := model.ChannelEnablement{
		ChannelID: channelID,
		State:     state,
		UpdatedAt: sqltype.NormalizeTime(time.Now()),
	}
	return s.writeDB(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "channel_id"}},
		DoUpdates: clause.AssignmentColumns([]string{"state", "updated_at"}),
	}).Create(&row).Error
}

// AutoEnableUndecidedChannel transitions an undecided (or absent) Channel to enabled without overriding disabled.
func (s *Store) AutoEnableUndecidedChannel(ctx context.Context, channelID base.ChannelID) (bool, error) {
	if err := channelID.Validate(); err != nil {
		return false, err
	}
	changed := false
	err := s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var row model.ChannelEnablement
		err := tx.Where("channel_id = ?", channelID).First(&row).Error
		now := sqltype.NormalizeTime(time.Now())
		if errors.Is(lookupError(err), errors.ErrNotFound) {
			changed = true
			if err := tx.Create(&model.ChannelEnablement{
				ChannelID: channelID,
				State:     model.ChannelEnablementEnabled,
				UpdatedAt: now,
			}).Error; err != nil {
				return err
			}
			return tx.Model(&model.PeerChannelOffer{}).
				Where("channel_id = ? AND revoked_at IS NULL", channelID).
				Update("seen", true).Error
		}
		if err != nil {
			return err
		}
		if row.State != model.ChannelEnablementUndecided {
			return nil
		}
		changed = true
		if err := tx.Model(&model.ChannelEnablement{}).Where("channel_id = ?", channelID).Updates(map[string]any{
			"state":      model.ChannelEnablementEnabled,
			"updated_at": now,
		}).Error; err != nil {
			return err
		}
		return tx.Model(&model.PeerChannelOffer{}).
			Where("channel_id = ? AND revoked_at IS NULL", channelID).
			Update("seen", true).Error
	})
	return changed, err
}

// IsChannelEnabled reports whether a Channel is visible/active locally.
// Local Channels are always enabled; remote Channels require explicit state == "enabled".
func (s *Store) IsChannelEnabled(ctx context.Context, ch model.Channel) (bool, error) {
	var ok int
	err := s.readDB(ctx).Raw(
		"SELECT CASE WHEN EXISTS(SELECT 1 FROM mornings WHERE id = ? AND local = ?) OR EXISTS(SELECT 1 FROM channel_enablements WHERE channel_id = ? AND state = ?) THEN 1 ELSE 0 END",
		ch.MorningID, true, ch.ID, model.ChannelEnablementEnabled,
	).Scan(&ok).Error
	if err != nil {
		return false, err
	}
	return ok == 1, nil
}

// EnabledChannelIDSet returns the set of all locally-owned and enabled remote ChannelIDs.
func (s *Store) EnabledChannelIDSet(ctx context.Context) (map[base.ChannelID]bool, error) {
	var ids []base.ChannelID
	err := s.readDB(ctx).Raw(
		"SELECT c.id FROM channels c LEFT JOIN mornings m ON m.id = c.morning_id LEFT JOIN channel_enablements e ON e.channel_id = c.id WHERE m.local = ? OR e.state = ?",
		true, model.ChannelEnablementEnabled,
	).Scan(&ids).Error
	if err != nil {
		return nil, err
	}
	out := make(map[base.ChannelID]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out, nil
}

// SaveRemoteChannelsV2 processes incoming remote Channel advertisements with per-channel conflict isolation.
// Valid channels are committed even when sibling channels in the same batch conflict.
// Conflicting channels produce persistent ChannelOwnershipClaim rows and never overwrite confirmed ownership.
func (s *Store) SaveRemoteChannelsV2(
	ctx context.Context,
	peerDeviceID base.MorningID,
	items []model.RemoteChannel,
	isCurrentOnline func(base.ChannelID) bool,
) (model.SaveRemoteChannelsResult, error) {
	result := model.SaveRemoteChannelsResult{
		Statuses: make(map[base.ChannelID]string, len(items)),
	}
	if len(items) == 0 {
		return result, nil
	}
	local, err := s.EnsureMorning(ctx)
	if err != nil {
		return model.SaveRemoteChannelsResult{}, err
	}
	var dirtyIDs []base.ChannelID
	now := time.Now().UTC()

	err = s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var peerRow model.Morning
		autoEnablePeer := false
		if peerDeviceID != "" {
			if pErr := tx.Where("id = ?", peerDeviceID).First(&peerRow).Error; pErr == nil && peerRow.NewChannelPolicy == model.NewChannelPolicyEnable {
				autoEnablePeer = true
			}
		}
		maybeAutoEnable := func(chID base.ChannelID) error {
			if !autoEnablePeer {
				return nil
			}
			var en model.ChannelEnablement
			eErr := tx.Where("channel_id = ?", chID).First(&en).Error
			if errors.Is(lookupError(eErr), errors.ErrNotFound) {
				result.AutoEnabled = true
				if err := tx.Create(&model.ChannelEnablement{ChannelID: chID, State: model.ChannelEnablementEnabled, UpdatedAt: now}).Error; err != nil {
					return err
				}
				return tx.Model(&model.PeerChannelOffer{}).
					Where("peer_device_id = ? AND channel_id = ? AND revoked_at IS NULL", peerDeviceID, chID).
					Update("seen", true).Error
			}
			if eErr != nil {
				return eErr
			}
			if en.State == model.ChannelEnablementUndecided {
				result.AutoEnabled = true
				if err := tx.Model(&model.ChannelEnablement{}).Where("channel_id = ?", chID).Updates(map[string]any{"state": model.ChannelEnablementEnabled, "updated_at": now}).Error; err != nil {
					return err
				}
				return tx.Model(&model.PeerChannelOffer{}).
					Where("peer_device_id = ? AND channel_id = ? AND revoked_at IS NULL", peerDeviceID, chID).
					Update("seen", true).Error
			}
			return nil
		}
		validItems := make([]model.RemoteChannel, 0, len(items))
		ownerNames := make(map[base.MorningID]string)
		for _, item := range items {
			row := item.Channel
			owner := row.MorningID
			if owner.Validate() != nil || row.ID.Validate() != nil || !model.ValidReferenceName(item.MorningName) || owner == local.ID {
				result.Statuses[row.ID] = model.LinkChannelStatusRefused
				result.Refused = append(result.Refused, row.ID)
				continue
			}
			validItems = append(validItems, item)
			ownerNames[owner] = item.MorningName
		}

		sortedOwners := make([]base.MorningID, 0, len(ownerNames))
		for owner := range ownerNames {
			sortedOwners = append(sortedOwners, owner)
		}
		slices.Sort(sortedOwners)
		for _, owner := range sortedOwners {
			identity := model.Morning{ID: owner, Name: ownerNames[owner], DirectLink: false}
			if err := tx.Clauses(clause.OnConflict{
				Columns:   []clause.Column{{Name: "id"}},
				DoUpdates: clause.AssignmentColumns([]string{"name", "updated_at"}),
				Where: clause.Where{Exprs: []clause.Expression{
					clause.Eq{Column: clause.Column{Table: "mornings", Name: "local"}, Value: false},
					clause.Eq{Column: clause.Column{Table: "mornings", Name: "direct_link"}, Value: false},
				}},
			}).Create(&identity).Error; err != nil {
				return err
			}
		}
		for chunk := range slices.Chunk(sortedOwners, 500) {
			var lockedMornings []model.Morning
			if err := tx.Select("id").Clauses(clause.Locking{Strength: "UPDATE"}).Where("id IN ?", chunk).Order("id ASC").Find(&lockedMornings).Error; err != nil {
				return err
			}
		}

		slices.SortStableFunc(validItems, func(a, b model.RemoteChannel) int {
			return cmp.Compare(a.Channel.ID, b.Channel.ID)
		})

		for _, item := range validItems {
			row := item.Channel
			owner := row.MorningID

			var existing model.Channel
			findErr := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", row.ID).First(&existing).Error
			if errors.Is(lookupError(findErr), errors.ErrNotFound) {
				row.Alias, row.Comment, row.Finger, row.Accessor = "", "", "", ""
				row.MessageBackupEnabled = false
				row.HasOwnerBackup = item.HasOwnerBackup
				if err := tx.Create(&row).Error; err != nil {
					return err
				}
				if err := maybeAutoEnable(row.ID); err != nil {
					return err
				}
				result.Statuses[row.ID] = model.LinkChannelStatusAccepted
				result.Accepted = append(result.Accepted, row.ID)
				dirtyIDs = append(dirtyIDs, row.ID)
				continue
			}
			if findErr != nil {
				return findErr
			}

			if existing.MorningID == owner {
				if existing.ChannelType != row.ChannelType {
					claim, _, err := upsertOwnershipClaimTx(tx, existing, owner, item, peerDeviceID, model.ClaimKindTypeMismatch, false, false, now)
					if err != nil {
						return err
					}
					result.Claims = append(result.Claims, claim)
					result.Statuses[row.ID] = model.LinkChannelStatusRefused
					result.Refused = append(result.Refused, row.ID)
					continue
				}
				payloadChanged := !bytes.Equal(bytes.TrimSpace(existing.Payload.Bytes()), bytes.TrimSpace(row.Payload.Bytes()))
				iconChanged := !bytes.Equal(bytes.TrimSpace(existing.IconJSON.Bytes()), bytes.TrimSpace(row.IconJSON.Bytes()))
				rowChanged := payloadChanged || iconChanged ||
					existing.Name != row.Name ||
					existing.DisplayName != row.DisplayName ||
					existing.AvatarURL != row.AvatarURL ||
					existing.SelfID != row.SelfID ||
					existing.AccountID != row.AccountID ||
					existing.HasOwnerBackup != item.HasOwnerBackup
				if err := tx.Model(&model.Channel{}).Where("id = ?", row.ID).Updates(map[string]any{
					"name":             row.Name,
					"display_name":     row.DisplayName,
					"avatar_url":       row.AvatarURL,
					"icon_json":        row.IconJSON,
					"self_id":          row.SelfID,
					"account_id":       row.AccountID,
					"payload":          row.Payload,
					"has_owner_backup": item.HasOwnerBackup,
					"updated_at":       now,
				}).Error; err != nil {
					return err
				}
				if rowChanged {
					dirtyIDs = append(dirtyIDs, row.ID)
				}
				if payloadChanged || iconChanged {
					result.PayloadChanged = append(result.PayloadChanged, row.ID)
				}
				if err := maybeAutoEnable(row.ID); err != nil {
					return err
				}
				result.Statuses[row.ID] = model.LinkChannelStatusAccepted
				result.Accepted = append(result.Accepted, row.ID)
				continue
			}

			currentOnline := isCurrentOnline != nil && isCurrentOnline(row.ID)
			kind, unverifiable, status := classifyOwnershipConflict(existing, row.ChannelType, row.SelfID, currentOnline, false)
			claim, isPending, err := upsertOwnershipClaimTx(tx, existing, owner, item, peerDeviceID, kind, unverifiable, currentOnline, now)
			if err != nil {
				return err
			}
			result.Claims = append(result.Claims, claim)
			if !isPending {
				status = model.LinkChannelStatusRefused
			}
			result.Statuses[row.ID] = status
			if status == model.LinkChannelStatusPending {
				result.Pending = append(result.Pending, row.ID)
			} else {
				result.Refused = append(result.Refused, row.ID)
			}
		}
		return nil
	})
	if err != nil {
		return model.SaveRemoteChannelsResult{}, err
	}
	for _, chID := range dirtyIDs {
		s.dirIndex.markChannelDirty(chID, true)
	}
	return result, nil
}

// classifyOwnershipConflict classifies an ownership conflict using channelType and self_id (never account_id).
func classifyOwnershipConflict(existing model.Channel, incomingType, incomingSelfID string, currentOnline, movingToLocal bool) (kind string, selfIDUnverifiable bool, linkStatus string) {
	if existing.ChannelType != incomingType {
		return model.ClaimKindTypeMismatch, false, model.LinkChannelStatusRefused
	}
	if existing.SelfID != "" && incomingSelfID != "" && existing.SelfID != incomingSelfID {
		return model.ClaimKindAccountMismatch, false, model.LinkChannelStatusRefused
	}
	unverifiable := existing.SelfID == "" || incomingSelfID == ""
	if movingToLocal {
		return model.ClaimKindMovedToLocal, unverifiable, model.LinkChannelStatusPending
	}
	if currentOnline {
		return model.ClaimKindBothOnline, unverifiable, model.LinkChannelStatusPending
	}
	return model.ClaimKindReplacement, unverifiable, model.LinkChannelStatusPending
}

func claimCandidateDigest(
	kind string,
	currentMorningID base.MorningID,
	currentOnline bool,
	incomingOwner base.MorningID,
	item model.RemoteChannel,
	unverifiable bool,
) string {
	var b strings.Builder
	b.WriteString(kind)
	b.WriteByte('|')
	b.WriteString(string(currentMorningID))
	b.WriteByte('|')
	if currentOnline {
		b.WriteByte('1')
	} else {
		b.WriteByte('0')
	}
	b.WriteByte('|')
	b.WriteString(string(incomingOwner))
	b.WriteByte('|')
	b.WriteString(item.MorningName)
	b.WriteByte('|')
	b.WriteString(item.Channel.ChannelType)
	b.WriteByte('|')
	b.WriteString(item.Channel.SelfID)
	b.WriteByte('|')
	b.WriteString(item.Channel.AccountID)
	b.WriteByte('|')
	b.WriteString(item.Channel.Name)
	b.WriteByte('|')
	b.WriteString(item.Channel.DisplayName)
	b.WriteByte('|')
	b.WriteString(item.Channel.AvatarURL)
	b.WriteByte('|')
	if item.HasOwnerBackup {
		b.WriteByte('1')
	} else {
		b.WriteByte('0')
	}
	b.WriteByte('|')
	if item.Online {
		b.WriteByte('1')
	} else {
		b.WriteByte('0')
	}
	b.WriteByte('|')
	if unverifiable {
		b.WriteByte('1')
	} else {
		b.WriteByte('0')
	}
	if iconBytes := canonicalClaimIconBytes(item.Channel.IconJSON); len(iconBytes) > 0 {
		b.WriteByte('|')
		b.Write(iconBytes)
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

func canonicalClaimIconBytes(raw sqltype.JSON) []byte {
	if raw.IsSQLNull() {
		return nil
	}
	if icon, err := model.DecodeChannelIcon(raw); err == nil && icon != nil {
		if encoded, err := model.EncodeChannelIcon(icon); err == nil {
			return encoded.Bytes()
		}
	}
	trimmed := bytes.TrimSpace(raw.Bytes())
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	return trimmed
}

func upsertOwnershipClaimTx(
	tx *gorm.DB,
	existing model.Channel,
	incomingOwner base.MorningID,
	item model.RemoteChannel,
	peerDeviceID base.MorningID,
	kind string,
	unverifiable bool,
	currentOnline bool,
	now time.Time,
) (model.ChannelOwnershipClaim, bool, error) {
	var curMorning model.Morning
	_ = tx.Where("id = ?", existing.MorningID).First(&curMorning).Error
	digest := claimCandidateDigest(kind, existing.MorningID, currentOnline, incomingOwner, item, unverifiable)

	var existingClaim model.ChannelOwnershipClaim
	claimQuery := tx.Where("channel_id = ? AND incoming_morning_id = ?", existing.ID, incomingOwner)
	if incomingOwner == peerDeviceID && existing.MorningID == incomingOwner {
		claimQuery = claimQuery.Where("incoming_type = ? AND incoming_account_id = ?", item.Channel.ChannelType, item.Channel.AccountID)
	}
	err := claimQuery.
		Order("first_reported_at DESC, id DESC").
		First(&existingClaim).Error
	if err == nil {
		if existingClaim.Status == model.ClaimStatusPending {
			if existingClaim.CandidateDigest == digest {
				updates := map[string]any{
					"current_morning_name":    curMorning.Name,
					"incoming_peer_device_id": peerDeviceID,
					"incoming_finger":         item.Channel.Finger,
					"last_reported_at":        now,
				}
				if err := tx.Model(&model.ChannelOwnershipClaim{}).Where("id = ?", existingClaim.ID).Updates(updates).Error; err != nil {
					return model.ChannelOwnershipClaim{}, false, err
				}
				if err := tx.Where("id = ?", existingClaim.ID).First(&existingClaim).Error; err != nil {
					return model.ChannelOwnershipClaim{}, false, err
				}
				return existingClaim, true, nil
			}
			updates := map[string]any{
				"kind":                      kind,
				"current_morning_id":        existing.MorningID,
				"current_morning_name":      curMorning.Name,
				"current_type":              existing.ChannelType,
				"current_self_id":           existing.SelfID,
				"current_account_id":        existing.AccountID,
				"current_online":            currentOnline,
				"incoming_morning_name":     item.MorningName,
				"incoming_peer_device_id":   peerDeviceID,
				"incoming_type":             item.Channel.ChannelType,
				"incoming_self_id":          item.Channel.SelfID,
				"incoming_account_id":       item.Channel.AccountID,
				"incoming_finger":           item.Channel.Finger,
				"incoming_name":             item.Channel.Name,
				"incoming_display_name":     item.Channel.DisplayName,
				"incoming_avatar_url":       item.Channel.AvatarURL,
				"incoming_icon_json":        item.Channel.IconJSON,
				"incoming_payload":          item.Channel.Payload,
				"incoming_has_owner_backup": item.HasOwnerBackup,
				"incoming_online":           item.Online,
				"self_id_unverifiable":      unverifiable,
				"candidate_digest":          digest,
				"revision":                  existingClaim.Revision + 1,
				"last_reported_at":          now,
			}
			if err := tx.Model(&model.ChannelOwnershipClaim{}).Where("id = ?", existingClaim.ID).Updates(updates).Error; err != nil {
				return model.ChannelOwnershipClaim{}, false, err
			}
			if err := tx.Where("id = ?", existingClaim.ID).First(&existingClaim).Error; err != nil {
				return model.ChannelOwnershipClaim{}, false, err
			}
			return existingClaim, true, nil
		}
		if (existingClaim.Resolution == model.ClaimActionKeep || existingClaim.Resolution == model.ClaimActionIgnore) && existingClaim.CandidateDigest == digest {
			if err := tx.Model(&model.ChannelOwnershipClaim{}).Where("id = ?", existingClaim.ID).Updates(map[string]any{
				"incoming_peer_device_id": peerDeviceID,
				"last_reported_at":        now,
			}).Error; err != nil {
				return model.ChannelOwnershipClaim{}, false, err
			}
			if err := tx.Where("id = ?", existingClaim.ID).First(&existingClaim).Error; err != nil {
				return model.ChannelOwnershipClaim{}, false, err
			}
			return existingClaim, false, nil
		}
	} else if !errors.Is(lookupError(err), errors.ErrNotFound) {
		return model.ChannelOwnershipClaim{}, false, err
	}

	claim := model.ChannelOwnershipClaim{
		ID:                     id.NewTypeID("claim"),
		ChannelID:              existing.ID,
		Kind:                   kind,
		Status:                 model.ClaimStatusPending,
		CurrentMorningID:       existing.MorningID,
		CurrentMorningName:     curMorning.Name,
		CurrentChannelType:     existing.ChannelType,
		CurrentSelfID:          existing.SelfID,
		CurrentAccountID:       existing.AccountID,
		CurrentOnline:          currentOnline,
		IncomingMorningID:      incomingOwner,
		IncomingMorningName:    item.MorningName,
		IncomingPeerDeviceID:   peerDeviceID,
		IncomingChannelType:    item.Channel.ChannelType,
		IncomingSelfID:         item.Channel.SelfID,
		IncomingAccountID:      item.Channel.AccountID,
		IncomingFinger:         item.Channel.Finger,
		IncomingName:           item.Channel.Name,
		IncomingDisplayName:    item.Channel.DisplayName,
		IncomingAvatarURL:      item.Channel.AvatarURL,
		IncomingIconJSON:       item.Channel.IconJSON,
		IncomingPayload:        item.Channel.Payload,
		IncomingHasOwnerBackup: item.HasOwnerBackup,
		IncomingOnline:         item.Online,
		SelfIDUnverifiable:     unverifiable,
		CandidateDigest:        digest,
		Revision:               1,
		FirstReportedAt:        now,
		LastReportedAt:         now,
	}
	if err := tx.Create(&claim).Error; err != nil {
		return model.ChannelOwnershipClaim{}, false, err
	}
	return claim, true, nil
}

// ListOwnershipClaims lists ownership claims filtered by status (empty returns all).
func (s *Store) ListOwnershipClaims(ctx context.Context, status string) ([]model.ChannelOwnershipClaim, error) {
	q := s.readDB(ctx).Model(&model.ChannelOwnershipClaim{})
	if status != "" {
		q = q.Where("status = ?", status)
	}
	var rows []model.ChannelOwnershipClaim
	err := q.Order("first_reported_at DESC, id ASC").Find(&rows).Error
	return rows, err
}

// OwnershipClaim fetches one claim by ID.
func (s *Store) OwnershipClaim(ctx context.Context, claimID string) (model.ChannelOwnershipClaim, error) {
	var row model.ChannelOwnershipClaim
	err := s.readDB(ctx).Where("id = ?", claimID).First(&row).Error
	return row, lookupError(err)
}

// ResolveOwnershipClaim resolves a pending claim with optimistic revision locking.
// take_over atomically switches channels.morning_id and resets sync state for L1 reconciliation.
func (s *Store) ResolveOwnershipClaim(ctx context.Context, claimID, action string, revision int64) (model.ChannelOwnershipClaim, error) {
	if !model.ValidClaimAction(action) {
		return model.ChannelOwnershipClaim{}, errors.ErrInvalidArgument.New("Action must be take_over, keep, ignore, or assign_new_id.")
	}
	var updated model.ChannelOwnershipClaim
	var takenChannelID base.ChannelID
	var assignedChannelID base.ChannelID
	now := time.Now().UTC()

	err := s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var claim model.ChannelOwnershipClaim
		if err := tx.Where("id = ?", claimID).First(&claim).Error; err != nil {
			return lookupError(err)
		}
		if claim.Status != model.ClaimStatusPending {
			return errors.ErrConflict.New("Ownership claim is already resolved.")
		}
		if revision > 0 && claim.Revision != revision {
			return errors.ErrConflict.New("Ownership claim revision mismatch; refresh and retry.")
		}
		if action == model.ClaimActionTakeOver && !model.ClaimAllowsTakeOver(claim.Kind) {
			return errors.ErrConflict.New("Ownership takeover is prohibited for " + claim.Kind + " conflicts.")
		}

		newStatus := model.ClaimStatusResolved
		if action == model.ClaimActionIgnore {
			newStatus = model.ClaimStatusIgnored
		}

		if action == model.ClaimActionTakeOver {
			local, err := gorm.G[model.Morning](tx).Where("local = ?", true).First(ctx)
			if err != nil {
				return lookupError(err)
			}
			if claim.IncomingMorningID != local.ID {
				identity := model.Morning{ID: claim.IncomingMorningID, Name: cmp.Or(claim.IncomingMorningName, string(claim.IncomingMorningID))}
				if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&identity).Error; err != nil {
					return err
				}
			}
			updates := map[string]any{
				"morning_id":                   claim.IncomingMorningID,
				"account_id":                   claim.IncomingAccountID,
				"self_id":                      claim.IncomingSelfID,
				"display_name":                 claim.IncomingDisplayName,
				"avatar_url":                   claim.IncomingAvatarURL,
				"icon_json":                    claim.IncomingIconJSON,
				"payload":                      claim.IncomingPayload,
				"has_owner_backup":             claim.IncomingHasOwnerBackup,
				"directory_reconcile_required": true,
				"updated_at":                   now,
			}
			if claim.IncomingName != "" && claim.IncomingMorningID != local.ID {
				updates["name"] = claim.IncomingName
			}
			if err := tx.Model(&model.Channel{}).Where("id = ?", claim.ChannelID).Updates(updates).Error; err != nil {
				return err
			}
			if err := tx.Where("channel_id = ?", claim.ChannelID).Delete(&model.ChannelSyncState{}).Error; err != nil {
				return err
			}
			takenChannelID = claim.ChannelID
		} else if action == model.ClaimActionAssignNewID {
			local, err := gorm.G[model.Morning](tx).Where("local = ?", true).First(ctx)
			if err != nil {
				return lookupError(err)
			}
			if claim.IncomingMorningID != local.ID {
				return errors.ErrConflict.New("Assigning a new Channel ID is only supported for local registration conflicts.")
			}
			var lockedMorning model.Morning
			if err := tx.Select("id").Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", local.ID).First(&lockedMorning).Error; err != nil {
				return err
			}
			oldSuffixLen := len(strings.TrimPrefix(string(claim.ChannelID), "ch_"))
			minLen := min(max(oldSuffixLen+1, base.ChannelIDDefaultLength+1), base.ChannelIDMaxLength)
			newID, err := allocateUnusedLocalChannelIDTx(ctx, tx, minLen)
			if err != nil {
				return err
			}
			name, err := allocateLocalChannelNameTx(tx, local.ID, cmp.Or(claim.IncomingAccountID, claim.IncomingName, string(newID)))
			if err != nil {
				return err
			}
			row := model.Channel{
				ID:                newID,
				MorningID:         local.ID,
				ReassignedFromIDs: appendReassignedFromIDs(nil, claim.ChannelID),
				ChannelType:       claim.IncomingChannelType,
				AccountID:         claim.IncomingAccountID,
				SelfID:            claim.IncomingSelfID,
				Finger:            claim.IncomingFinger,
				Name:              name,
				DisplayName:       claim.IncomingDisplayName,
				AvatarURL:         claim.IncomingAvatarURL,
				IconJSON:          claim.IncomingIconJSON,
				Payload:           claim.IncomingPayload,
			}
			if err := tx.Create(&row).Error; err != nil {
				return err
			}
			assignedChannelID = newID
		}

		claimUpdates := map[string]any{
			"status":      newStatus,
			"resolution":  action,
			"revision":    claim.Revision + 1,
			"resolved_at": now,
		}
		if assignedChannelID != "" {
			claimUpdates["assigned_channel_id"] = assignedChannelID
		}
		res := tx.Model(&model.ChannelOwnershipClaim{}).
			Where("id = ? AND revision = ? AND status = ?", claim.ID, claim.Revision, model.ClaimStatusPending).
			Updates(claimUpdates)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return errors.ErrConflict.New("Ownership claim changed concurrently.")
		}
		return tx.Where("id = ?", claim.ID).First(&updated).Error
	})
	if err != nil {
		return model.ChannelOwnershipClaim{}, err
	}
	if takenChannelID != "" {
		s.dirIndex.markChannelDirty(takenChannelID, true)
	}
	if assignedChannelID != "" {
		s.dirIndex.markChannelDirty(assignedChannelID, true)
	}
	return updated, nil
}

// ChannelTombstone fetches one tombstone by channelID.
func (s *Store) ChannelTombstone(ctx context.Context, channelID base.ChannelID) (model.ChannelTombstone, error) {
	var row model.ChannelTombstone
	err := s.readDB(ctx).Where("channel_id = ?", channelID).First(&row).Error
	return row, lookupError(err)
}

// AllChannelTombstones lists all retained channel tombstones.
func (s *Store) AllChannelTombstones(ctx context.Context) ([]model.ChannelTombstone, error) {
	var rows []model.ChannelTombstone
	err := s.readDB(ctx).Order("removed_at DESC, channel_id ASC").Find(&rows).Error
	return rows, err
}

func upsertChannelTombstoneTx(tx *gorm.DB, ch model.Channel, originName, reason string, now time.Time) error {
	row := model.ChannelTombstone{
		ChannelID:         ch.ID,
		ChannelType:       ch.ChannelType,
		Name:              ch.Name,
		OriginMorningID:   ch.MorningID,
		OriginMorningName: originName,
		RemovedAt:         now,
		ArchiveReason:     reason,
	}
	return tx.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "channel_id"}},
		DoUpdates: clause.AssignmentColumns([]string{"type", "name", "origin_morning_id", "origin_morning_name", "removed_at", "archive_reason"}),
	}).Create(&row).Error
}

// freezeChannelIdentitiesTx snapshots latest L1 names/avatars onto existing L2 identities before purging L1 tables.
func freezeChannelIdentitiesTx(tx *gorm.DB, channelID base.ChannelID) error {
	if err := tx.Exec(`
		UPDATE identities
		SET last_name = COALESCE((SELECT NULLIF(c.remark, '') FROM contacts c WHERE c.channel_id = identities.channel_id AND c.id = identities.source_id),
		                         (SELECT NULLIF(c.display_name, '') FROM contacts c WHERE c.channel_id = identities.channel_id AND c.id = identities.source_id),
		                         (SELECT NULLIF(c.name, '') FROM contacts c WHERE c.channel_id = identities.channel_id AND c.id = identities.source_id),
		                         last_name),
		    last_avatar = COALESCE((SELECT NULLIF(c.avatar_url, '') FROM contacts c WHERE c.channel_id = identities.channel_id AND c.id = identities.source_id), last_avatar)
		WHERE channel_id = ? AND kind = 'contact'`, channelID).Error; err != nil {
		return err
	}
	return tx.Exec(`
		UPDATE identities
		SET last_name = COALESCE((SELECT NULLIF(g.remark, '') FROM groups g WHERE g.channel_id = identities.channel_id AND g.id = identities.source_id),
		                         (SELECT NULLIF(g.display_name, '') FROM groups g WHERE g.channel_id = identities.channel_id AND g.id = identities.source_id),
		                         (SELECT NULLIF(g.name, '') FROM groups g WHERE g.channel_id = identities.channel_id AND g.id = identities.source_id),
		                         last_name),
		    last_avatar = COALESCE((SELECT NULLIF(g.avatar_url, '') FROM groups g WHERE g.channel_id = identities.channel_id AND g.id = identities.source_id), last_avatar)
		WHERE channel_id = ? AND kind = 'group'`, channelID).Error
}

func purgeChannelL1Tx(tx *gorm.DB, channelID base.ChannelID) error {
	if err := freezeChannelIdentitiesTx(tx, channelID); err != nil {
		return err
	}
	if err := tx.Where("channel_id = ?", channelID).Delete(&model.GroupMember{}).Error; err != nil {
		return err
	}
	if err := tx.Where("channel_id = ?", channelID).Delete(&model.Group{}).Error; err != nil {
		return err
	}
	if err := tx.Where("channel_id = ?", channelID).Delete(&model.Contact{}).Error; err != nil {
		return err
	}
	return tx.Where("channel_id = ?", channelID).Delete(&model.ChannelSyncState{}).Error
}

func purgeChannelL2DeepTx(tx *gorm.DB, channelID base.ChannelID) error {
	if err := tx.Exec("DELETE FROM identity_labels WHERE identity_uri IN (SELECT identity_uri FROM identities WHERE channel_id = ?)", channelID).Error; err != nil {
		return err
	}
	if err := tx.Exec("DELETE FROM identity_label_suppressions WHERE identity_uri IN (SELECT identity_uri FROM identities WHERE channel_id = ?)", channelID).Error; err != nil {
		return err
	}
	if err := tx.Exec("DELETE FROM person_accounts WHERE identity_uri IN (SELECT identity_uri FROM identities WHERE channel_id = ?)", channelID).Error; err != nil {
		return err
	}
	if err := tx.Exec("DELETE FROM person_link_exclusions WHERE uri_a IN (SELECT identity_uri FROM identities WHERE channel_id = ?) OR uri_b IN (SELECT identity_uri FROM identities WHERE channel_id = ?)", channelID, channelID).Error; err != nil {
		return err
	}
	if err := tx.Exec("DELETE FROM entity_relations WHERE source_uri IN (SELECT identity_uri FROM identities WHERE channel_id = ?) OR target_uri IN (SELECT identity_uri FROM identities WHERE channel_id = ?)", channelID, channelID).Error; err != nil {
		return err
	}
	return tx.Where("channel_id = ?", channelID).Delete(&model.Identity{}).Error
}

// PurgeChannelDirectoryCache freezes L2 snapshots, clears L1 cache, and writes a tombstone with archiveReason.
func (s *Store) PurgeChannelDirectoryCache(ctx context.Context, channelID base.ChannelID, archiveReason string) error {
	now := time.Now().UTC()
	if err := s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var ch model.Channel
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", channelID).First(&ch).Error; err != nil {
			return lookupError(err)
		}
		if err := tx.Model(&model.Channel{}).Where("id = ?", ch.ID).Update("directory_purge_gen", gorm.Expr("directory_purge_gen + 1")).Error; err != nil {
			return err
		}
		var origin model.Morning
		_ = tx.Where("id = ?", ch.MorningID).First(&origin).Error
		if err := purgeChannelL1Tx(tx, channelID); err != nil {
			return err
		}
		return upsertChannelTombstoneTx(tx, ch, origin.Name, archiveReason, now)
	}); err != nil {
		return err
	}
	s.dirIndex.markChannelDirty(channelID, true)
	return nil
}

// ChannelImpactCounts counts explicit automation, webhook, and pending outbox references for the given Channels.
func (s *Store) ChannelImpactCounts(ctx context.Context, channelIDs []base.ChannelID) (model.ChannelImpactCounts, error) {
	return channelImpactCountsTx(s.readDB(ctx), channelIDs)
}

func channelImpactCountsTx(tx *gorm.DB, channelIDs []base.ChannelID) (model.ChannelImpactCounts, error) {
	counts, _, _, _, err := channelImpactDetailsTx(tx, channelIDs, false)
	return counts, err
}

const maxAffectedItemsPreview = 50

func channelImpactDetailsTx(tx *gorm.DB, channelIDs []base.ChannelID, withItems bool) (model.ChannelImpactCounts, []model.AffectedItem, []model.AffectedItem, []model.AffectedItem, error) {
	if len(channelIDs) == 0 {
		return model.ChannelImpactCounts{}, nil, nil, nil, nil
	}
	targetSet := make(map[base.ChannelID]bool, len(channelIDs))
	for _, id := range channelIDs {
		targetSet[id] = true
	}

	var counts model.ChannelImpactCounts
	var affectedAutomations, affectedWebhooks, affectedOutbox []model.AffectedItem

	var automations []model.Automation
	if err := tx.Select("id, name, trigger, session_rules").Order("id ASC").Find(&automations).Error; err != nil {
		return counts, nil, nil, nil, err
	}
	for _, a := range automations {
		rules, err := a.SessionRules.Decode[[]model.SessionRules]()
		if err != nil {
			continue
		}
		for _, r := range rules {
			if targetSet[r.ChannelID] {
				counts.Automations++
				counts.AutomationIDs = append(counts.AutomationIDs, string(a.ID))
				if withItems && len(affectedAutomations) < maxAffectedItemsPreview {
					affectedAutomations = append(affectedAutomations, model.AffectedItem{
						ID:      string(a.ID),
						Name:    cmp.Or(a.Name, string(a.ID)),
						Summary: a.Trigger,
					})
				}
				break
			}
		}
	}

	var webhooks []model.Webhook
	if err := tx.Select("id, name, url, status, scope").Order("id ASC").Find(&webhooks).Error; err != nil {
		return counts, nil, nil, nil, err
	}
	for _, w := range webhooks {
		scope, err := w.Scope.Decode[model.WebhookScope]()
		if err != nil {
			continue
		}
		for _, r := range scope.Channels {
			if targetSet[r.ChannelID] {
				counts.Webhooks++
				counts.WebhookIDs = append(counts.WebhookIDs, string(w.ID))
				if withItems && len(affectedWebhooks) < maxAffectedItemsPreview {
					affectedWebhooks = append(affectedWebhooks, model.AffectedItem{
						ID:      string(w.ID),
						Name:    cmp.Or(w.Name, w.URL, string(w.ID)),
						Summary: w.Status,
					})
				}
				break
			}
		}
	}

	type outboxImpactRow struct {
		OutboxID  string `gorm:"column:outbox_id"`
		Name      string `gorm:"column:name"`
		Status    string `gorm:"column:status"`
		ChannelID string `gorm:"column:channel_id"`
		SessionID string `gorm:"column:session_id"`
	}
	var pendingRows []outboxImpactRow
	if err := tx.Table("outbox_targets AS t").
		Select("o.id AS outbox_id, o.name AS name, o.status AS status, t.channel_id AS channel_id, t.session_id AS session_id").
		Joins("JOIN outbox AS o ON o.id = t.outbox_id").
		Where("t.channel_id IN ? AND (t.status IN ? OR o.status IN ?)",
			channelIDs,
			[]string{model.OutboxTargetStatusPending, model.OutboxTargetStatusRunning},
			[]string{model.OutboxStatusDraft, model.OutboxStatusScheduled, model.OutboxStatusPending, model.OutboxStatusRunning},
		).
		Order("o.id ASC, t.channel_id ASC, t.session_id ASC").
		Find(&pendingRows).Error; err != nil {
		return counts, nil, nil, nil, err
	}
	counts.PendingOutbox = len(pendingRows)
	seenOutboxIDs := make(map[string]bool, len(pendingRows))
	for _, row := range pendingRows {
		targetKey := row.OutboxID + ":" + row.ChannelID + ":" + row.SessionID
		counts.PendingOutboxIDs = append(counts.PendingOutboxIDs, targetKey)
		if withItems && len(affectedOutbox) < maxAffectedItemsPreview && !seenOutboxIDs[targetKey] {
			seenOutboxIDs[targetKey] = true
			affectedOutbox = append(affectedOutbox, model.AffectedItem{
				ID:      row.OutboxID,
				Name:    cmp.Or(row.Name, row.OutboxID),
				Summary: cmp.Or(row.SessionID, row.Status),
			})
		}
	}
	return counts, affectedAutomations, affectedWebhooks, affectedOutbox, nil
}

func computeRemovalPreviewTx(
	tx *gorm.DB,
	peerID base.MorningID,
	isPeerOnline func(base.MorningID) bool,
	protected map[base.ChannelID]bool,
) (model.RemoteRemovalPreview, []base.ChannelID, error) {
	var peer model.Morning
	if err := tx.Where("id = ?", peerID).First(&peer).Error; err != nil {
		return model.RemoteRemovalPreview{}, nil, lookupError(err)
	}
	if peer.Local {
		return model.RemoteRemovalPreview{}, nil, errors.ErrInvalidArgument.New("The local instance cannot be removed.")
	}
	var allMornings []model.Morning
	if err := tx.Order("created_at ASC, id ASC").Find(&allMornings).Error; err != nil {
		return model.RemoteRemovalPreview{}, nil, err
	}
	morningNames := make(map[base.MorningID]string, len(allMornings))
	directPeers := make(map[base.MorningID]bool, len(allMornings))
	for _, m := range allMornings {
		morningNames[m.ID] = m.Name
		if !m.Local && m.DirectLink {
			directPeers[m.ID] = true
		}
	}

	var peerOffers []model.PeerChannelOffer
	if err := tx.Where("peer_device_id = ? AND revoked_at IS NULL", peerID).Order("channel_id ASC").Find(&peerOffers).Error; err != nil {
		return model.RemoteRemovalPreview{}, nil, err
	}
	var allOffers []model.PeerChannelOffer
	if err := tx.Where("revoked_at IS NULL").Order("peer_device_id ASC, channel_id ASC").Find(&allOffers).Error; err != nil {
		return model.RemoteRemovalPreview{}, nil, err
	}
	otherOfferers := make(map[base.ChannelID][]model.PeerChannelOffer)
	for _, o := range allOffers {
		if o.PeerDeviceID != peerID && directPeers[o.PeerDeviceID] {
			otherOfferers[o.ChannelID] = append(otherOfferers[o.ChannelID], o)
		}
	}

	var ownedChannels []model.Channel
	if err := tx.Where("morning_id = ?", peerID).Find(&ownedChannels).Error; err != nil {
		return model.RemoteRemovalPreview{}, nil, err
	}
	candidateMap := make(map[base.ChannelID]model.RemovalChannelPreview)
	for _, o := range peerOffers {
		candidateMap[o.ChannelID] = model.RemovalChannelPreview{
			ChannelID:         o.ChannelID,
			Name:              o.Name,
			ChannelType:       o.ChannelType,
			OriginMorningID:   o.OriginMorningID,
			OriginMorningName: cmp.Or(o.OriginMorningName, morningNames[o.OriginMorningID]),
		}
	}
	for _, ch := range ownedChannels {
		if _, ok := candidateMap[ch.ID]; !ok {
			candidateMap[ch.ID] = model.RemovalChannelPreview{
				ChannelID:         ch.ID,
				Name:              ch.Name,
				ChannelType:       ch.ChannelType,
				OriginMorningID:   ch.MorningID,
				OriginMorningName: morningNames[ch.MorningID],
			}
		}
	}

	preview := model.RemoteRemovalPreview{
		DeviceID:          peer.ID,
		DeviceName:        peer.Name,
		ExclusiveChannels: []model.RemovalChannelPreview{},
		MultiPathChannels: []model.RemovalChannelPreview{},
	}
	var exclusiveIDs []base.ChannelID
	sortedIDs := make([]base.ChannelID, 0, len(candidateMap))
	for chID := range candidateMap {
		sortedIDs = append(sortedIDs, chID)
	}
	slices.Sort(sortedIDs)

	var revBuilder strings.Builder
	revBuilder.WriteString(string(peer.ID))
	revBuilder.WriteByte('|')
	revBuilder.WriteString(string(peer.Accessor))

	for _, chID := range sortedIDs {
		item := candidateMap[chID]
		others := otherOfferers[chID]
		if len(others) == 0 && !protected[chID] {
			preview.ExclusiveChannels = append(preview.ExclusiveChannels, item)
			exclusiveIDs = append(exclusiveIDs, chID)
			revBuilder.WriteString("|E:")
			revBuilder.WriteString(string(chID))
		} else {
			allOffline := !protected[chID]
			seenPeer := map[base.MorningID]bool{}
			for _, other := range others {
				if !seenPeer[other.PeerDeviceID] {
					seenPeer[other.PeerDeviceID] = true
					item.OtherPeers = append(item.OtherPeers, model.MorningSummary{
						ID:   other.PeerDeviceID,
						Name: morningNames[other.PeerDeviceID],
					})
				}
				peerUp := isPeerOnline == nil || isPeerOnline(other.PeerDeviceID)
				if peerUp && other.Online && !other.OwnerOffline {
					allOffline = false
				}
			}
			item.OtherPathsOffline = allOffline
			preview.MultiPathChannels = append(preview.MultiPathChannels, item)
			revBuilder.WriteString("|M:")
			revBuilder.WriteString(string(chID))
		}
	}

	if len(exclusiveIDs) > 0 {
		var contacts, groups, members int64
		if err := tx.Model(&model.Contact{}).Where("channel_id IN ?", exclusiveIDs).Count(&contacts).Error; err != nil {
			return model.RemoteRemovalPreview{}, nil, err
		}
		if err := tx.Model(&model.Group{}).Where("channel_id IN ?", exclusiveIDs).Count(&groups).Error; err != nil {
			return model.RemoteRemovalPreview{}, nil, err
		}
		if err := tx.Model(&model.GroupMember{}).Where("channel_id IN ?", exclusiveIDs).Count(&members).Error; err != nil {
			return model.RemoteRemovalPreview{}, nil, err
		}
		preview.DirectoryCacheCount = contacts + groups + members

		var labels []model.IdentityLabel
		if err := tx.Table("identity_labels AS il").
			Select("il.identity_uri, il.label").
			Joins("JOIN identities AS i ON i.identity_uri = il.identity_uri").
			Where("i.channel_id IN ?", exclusiveIDs).
			Order("il.identity_uri ASC, il.label ASC").
			Find(&labels).Error; err != nil {
			return model.RemoteRemovalPreview{}, nil, err
		}
		for _, lb := range labels {
			fmt.Fprintf(&revBuilder, "|L:%s:%s", lb.IdentityURI, lb.Label)
		}
		var links []model.PersonAccount
		if err := tx.Table("person_accounts AS pa").
			Select("pa.person_id, pa.identity_uri").
			Joins("JOIN identities AS i ON i.identity_uri = pa.identity_uri").
			Where("i.channel_id IN ?", exclusiveIDs).
			Order("pa.person_id ASC, pa.identity_uri ASC").
			Find(&links).Error; err != nil {
			return model.RemoteRemovalPreview{}, nil, err
		}
		for _, pa := range links {
			fmt.Fprintf(&revBuilder, "|P:%s:%s", pa.PersonID, pa.IdentityURI)
		}
		var rels []model.EntityRelation
		if err := tx.Table("entity_relations AS er").
			Select("er.id, er.source_uri, er.target_uri, er.category").
			Where("EXISTS (SELECT 1 FROM identities AS i WHERE i.channel_id IN ? AND (i.identity_uri = er.source_uri OR i.identity_uri = er.target_uri))", exclusiveIDs).
			Order("er.id ASC").
			Find(&rels).Error; err != nil {
			return model.RemoteRemovalPreview{}, nil, err
		}
		for _, rel := range rels {
			fmt.Fprintf(&revBuilder, "|R:%s:%s:%s:%s", rel.ID, rel.SourceURI, rel.TargetURI, rel.Category)
		}

		var valuedIdentities []model.Identity
		if err := tx.Where("channel_id IN ?", exclusiveIDs).
			Where(
				"TRIM(note) <> '' OR pinned_at IS NOT NULL OR " +
					"(profile_overrides IS NOT NULL AND TRIM(CAST(profile_overrides AS TEXT)) NOT IN ('', 'null', '{}')) OR " +
					"EXISTS (SELECT 1 FROM identity_labels AS il WHERE il.identity_uri = identities.identity_uri) OR " +
					"EXISTS (SELECT 1 FROM person_accounts AS pa WHERE pa.identity_uri = identities.identity_uri) OR " +
					"EXISTS (SELECT 1 FROM entity_relations AS er WHERE er.source_uri = identities.identity_uri OR er.target_uri = identities.identity_uri) OR " +
					"EXISTS (SELECT 1 FROM content_refs AS cr WHERE cr.target_uri = identities.identity_uri)",
			).
			Order("identity_uri ASC").
			Find(&valuedIdentities).Error; err != nil {
			return model.RemoteRemovalPreview{}, nil, err
		}
		for _, ident := range valuedIdentities {
			ovBytes := bytes.TrimSpace(ident.ProfileOverrides.Bytes())
			fmt.Fprintf(&revBuilder, "|I:%s:%s:%v:%s:%d",
				ident.IdentityURI,
				ident.Note,
				ident.PinnedAt != nil,
				string(ovBytes),
				ident.UpdatedAt.UTC().UnixNano(),
			)
		}
		preview.ArchivedEntitiesCount = int64(len(valuedIdentities))

		impact, affAuto, affWeb, affOut, err := channelImpactDetailsTx(tx, exclusiveIDs, true)
		if err != nil {
			return model.RemoteRemovalPreview{}, nil, err
		}
		preview.Impact = impact
		preview.AffectedAutomations = affAuto
		preview.AffectedWebhooks = affWeb
		preview.AffectedOutbox = affOut
		fmt.Fprintf(&revBuilder, "|IMP:%d:%d:%d", impact.Automations, impact.Webhooks, impact.PendingOutbox)
		sortedAutoIDs := slices.Clone(impact.AutomationIDs)
		slices.Sort(sortedAutoIDs)
		for _, id := range sortedAutoIDs {
			revBuilder.WriteString("|A:")
			revBuilder.WriteString(id)
		}
		sortedWebIDs := slices.Clone(impact.WebhookIDs)
		slices.Sort(sortedWebIDs)
		for _, id := range sortedWebIDs {
			revBuilder.WriteString("|W:")
			revBuilder.WriteString(id)
		}
		sortedOutboxIDs := slices.Clone(impact.PendingOutboxIDs)
		slices.Sort(sortedOutboxIDs)
		for _, id := range sortedOutboxIDs {
			revBuilder.WriteString("|O:")
			revBuilder.WriteString(id)
		}
	}

	if peer.Accessor != "" {
		var key model.APIKey
		if err := tx.Where("id = ?", peer.Accessor).First(&key).Error; err == nil {
			otherDevs := []model.MorningSummary{}
			for _, m := range allMornings {
				if !m.Local && m.DirectLink && m.ID != peer.ID && m.Accessor == key.ID {
					otherDevs = append(otherDevs, model.MorningSummary{ID: m.ID, Name: m.Name})
				}
			}
			slices.SortFunc(otherDevs, func(a, b model.MorningSummary) int {
				return cmp.Compare(a.ID, b.ID)
			})
			preview.APIKey = &model.RemovalAPIKeyPreview{
				ID:           key.ID,
				Name:         key.Name,
				Admin:        key.Admin,
				ReadOnly:     key.ReadOnly,
				Dedicated:    !key.Admin && !key.ReadOnly && len(otherDevs) == 0,
				OtherDevices: otherDevs,
			}
			fmt.Fprintf(&revBuilder, "|KEY:%s:%t:%t:%t", key.ID, key.Admin, key.ReadOnly, preview.APIKey.Dedicated)
			for _, dev := range otherDevs {
				revBuilder.WriteString("|KDEV:")
				revBuilder.WriteString(string(dev.ID))
			}
		} else {
			revBuilder.WriteString("|KEY_MISSING")
		}
	}

	sum := sha256.Sum256([]byte(revBuilder.String()))
	preview.Revision = hex.EncodeToString(sum[:8])
	return preview, exclusiveIDs, nil
}

// RemoteRemovalPreview calculates exclusive/multi-path channels, cache/archive counts, impact, API key info, and a revision token.
// protected carries channels with an active in-memory live route via another peer so preview matches RemoveRemoteDevice.
func (s *Store) RemoteRemovalPreview(ctx context.Context, peerID base.MorningID, isPeerOnline func(base.MorningID) bool, protected map[base.ChannelID]bool) (model.RemoteRemovalPreview, error) {
	var preview model.RemoteRemovalPreview
	err := s.readSnapshot(ctx, func(tx *gorm.DB) error {
		var pErr error
		preview, _, pErr = computeRemovalPreviewTx(tx, peerID, isPeerOnline, protected)
		return pErr
	})
	return preview, err
}

func perChannelImpactCountsTx(tx *gorm.DB, channelIDs []base.ChannelID) (map[base.ChannelID]model.ChannelImpactCounts, error) {
	out := make(map[base.ChannelID]model.ChannelImpactCounts, len(channelIDs))
	if len(channelIDs) == 0 {
		return out, nil
	}
	targetSet := make(map[base.ChannelID]bool, len(channelIDs))
	for _, id := range channelIDs {
		targetSet[id] = true
	}

	var automations []model.Automation
	if err := tx.Select("id, session_rules").Order("id ASC").Find(&automations).Error; err != nil {
		return nil, err
	}
	for _, a := range automations {
		rules, err := a.SessionRules.Decode[[]model.SessionRules]()
		if err != nil {
			continue
		}
		seen := make(map[base.ChannelID]bool)
		for _, r := range rules {
			if targetSet[r.ChannelID] && !seen[r.ChannelID] {
				seen[r.ChannelID] = true
				c := out[r.ChannelID]
				c.Automations++
				out[r.ChannelID] = c
			}
		}
	}

	var webhooks []model.Webhook
	if err := tx.Select("id, scope").Order("id ASC").Find(&webhooks).Error; err != nil {
		return nil, err
	}
	for _, w := range webhooks {
		scope, err := w.Scope.Decode[model.WebhookScope]()
		if err != nil {
			continue
		}
		seen := make(map[base.ChannelID]bool)
		for _, r := range scope.Channels {
			if targetSet[r.ChannelID] && !seen[r.ChannelID] {
				seen[r.ChannelID] = true
				c := out[r.ChannelID]
				c.Webhooks++
				out[r.ChannelID] = c
			}
		}
	}

	type outboxCountRow struct {
		ChannelID base.ChannelID `gorm:"column:channel_id"`
		Count     int            `gorm:"column:count"`
	}
	var outboxRows []outboxCountRow
	if err := tx.Table("outbox_targets AS t").
		Select("t.channel_id AS channel_id, COUNT(*) AS count").
		Joins("JOIN outbox AS o ON o.id = t.outbox_id").
		Where("t.channel_id IN ? AND (t.status IN ? OR o.status IN ?)",
			channelIDs,
			[]string{model.OutboxTargetStatusPending, model.OutboxTargetStatusRunning},
			[]string{model.OutboxStatusDraft, model.OutboxStatusScheduled, model.OutboxStatusPending, model.OutboxStatusRunning},
		).
		Group("t.channel_id").
		Scan(&outboxRows).Error; err != nil {
		return nil, err
	}
	for _, r := range outboxRows {
		c := out[r.ChannelID]
		c.PendingOutbox = r.Count
		out[r.ChannelID] = c
	}
	return out, nil
}

// RemoteReplacePreviewChannels computes all materialized exclusive old Channels (including disabled and undecided)
// for a replace-preview response, with per-channel L1 counts, archived L2 entity counts, and reference impacts.
func (s *Store) RemoteReplacePreviewChannels(ctx context.Context, peerID base.MorningID, protected map[base.ChannelID]bool) ([]model.RemoteIdentityCleanableChannel, error) {
	var out []model.RemoteIdentityCleanableChannel
	err := s.readSnapshot(ctx, func(tx *gorm.DB) error {
		var local model.Morning
		if err := tx.Where("local = ?", true).First(&local).Error; err != nil {
			return lookupError(err)
		}
		_, exclusiveIDs, err := computeRemovalPreviewTx(tx, peerID, nil, protected)
		if err != nil {
			return err
		}
		if len(exclusiveIDs) == 0 {
			out = []model.RemoteIdentityCleanableChannel{}
			return nil
		}

		var channels []model.Channel
		if err := tx.Where("id IN ? AND morning_id <> ?", exclusiveIDs, local.ID).Order("id ASC").Find(&channels).Error; err != nil {
			return err
		}
		if len(channels) == 0 {
			out = []model.RemoteIdentityCleanableChannel{}
			return nil
		}
		chIDs := make([]base.ChannelID, 0, len(channels))
		for _, ch := range channels {
			chIDs = append(chIDs, ch.ID)
		}

		var enableRows []model.ChannelEnablement
		if err := tx.Where("channel_id IN ?", chIDs).Find(&enableRows).Error; err != nil {
			return err
		}
		enableByID := make(map[base.ChannelID]string, len(enableRows))
		for _, r := range enableRows {
			enableByID[r.ChannelID] = r.State
		}

		dirCounts, err := batchChannelDirectoryCountsTx(tx, chIDs)
		if err != nil {
			return err
		}

		type archivedRow struct {
			ChannelID base.ChannelID `gorm:"column:channel_id"`
			Count     int64          `gorm:"column:count"`
		}
		var archivedRows []archivedRow
		if err := tx.Table("identities").
			Select("channel_id, COUNT(*) AS count").
			Where("channel_id IN ?", chIDs).
			Where(
				"TRIM(note) <> '' OR pinned_at IS NOT NULL OR " +
					"(profile_overrides IS NOT NULL AND TRIM(CAST(profile_overrides AS TEXT)) NOT IN ('', 'null', '{}')) OR " +
					"EXISTS (SELECT 1 FROM identity_labels AS il WHERE il.identity_uri = identities.identity_uri) OR " +
					"EXISTS (SELECT 1 FROM person_accounts AS pa WHERE pa.identity_uri = identities.identity_uri) OR " +
					"EXISTS (SELECT 1 FROM entity_relations AS er WHERE er.source_uri = identities.identity_uri OR er.target_uri = identities.identity_uri) OR " +
					"EXISTS (SELECT 1 FROM content_refs AS cr WHERE cr.target_uri = identities.identity_uri)",
			).
			Group("channel_id").
			Scan(&archivedRows).Error; err != nil {
			return err
		}
		archivedByID := make(map[base.ChannelID]int64, len(archivedRows))
		for _, r := range archivedRows {
			archivedByID[r.ChannelID] = r.Count
		}

		impactByID, err := perChannelImpactCountsTx(tx, chIDs)
		if err != nil {
			return err
		}

		out = make([]model.RemoteIdentityCleanableChannel, 0, len(channels))
		for _, ch := range channels {
			enablement := cmp.Or(enableByID[ch.ID], model.ChannelEnablementUndecided)
			dc := dirCounts[ch.ID]
			imp := impactByID[ch.ID]
			out = append(out, model.RemoteIdentityCleanableChannel{
				ChannelID:              ch.ID,
				Name:                   ch.Name,
				DisplayName:            ch.DisplayName,
				ChannelType:            ch.ChannelType,
				SelfID:                 ch.SelfID,
				OwnedByPrevious:        ch.MorningID == peerID,
				Enablement:             enablement,
				CleanableReason:        model.CleanableReasonUnmatched,
				DefaultChecked:         false,
				ContactsCount:          dc.Contacts,
				GroupsCount:            dc.Groups,
				MembersCount:           dc.Members,
				ArchivedCount:          archivedByID[ch.ID],
				HasLocalAliasOrComment: ch.Alias != "" || ch.Comment != "",
				AutomationsCount:       int64(imp.Automations),
				WebhooksCount:          int64(imp.Webhooks),
				PendingOutboxCount:     int64(imp.PendingOutbox),
			})
		}
		return nil
	})
	return out, err
}

var errRetryRemoveLock = stderrors.New("retry remove remote device lock")

// RemoveRemoteDevice atomically removes a direct remote device, its exclusive channels (writing tombstones),
// its offers, optionally disables its inbound API key, and GCs ghost morning rows once zero channels remain.
// Follows global lock order: api_keys (ID ASC) -> mornings (ID ASC) -> channels (ID ASC).
func (s *Store) RemoveRemoteDevice(ctx context.Context, peerID base.MorningID, opts model.RemoteRemovalOptions) error {
	if opts.Mode == "" {
		opts.Mode = model.RemoveModeStandard
	}
	if opts.Mode != model.RemoveModeStandard && opts.Mode != model.RemoveModeDeep {
		return errors.ErrInvalidArgument.New("Removal mode must be standard or deep.")
	}

	var deletedChannels []base.ChannelID
	now := time.Now().UTC()

	for attempt := range 5 {
		deletedChannels = nil
		var prePeer model.Morning
		if preErr := s.handle.Read().WithContext(ctx).Select("id, local, accessor").Where("id = ?", peerID).First(&prePeer).Error; preErr != nil {
			return lookupError(preErr)
		}
		if prePeer.Local {
			return errors.ErrInvalidArgument.New("The local instance cannot be removed.")
		}
		expectedAccessor := prePeer.Accessor

		txErr := s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if expectedAccessor != "" {
				var lockedKey model.APIKey
				kErr := tx.Select("id").Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", expectedAccessor).First(&lockedKey).Error
				if kErr != nil && !errors.Is(lookupError(kErr), errors.ErrNotFound) {
					return kErr
				}
			}

			morningQ := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Order("id ASC")
			if expectedAccessor != "" {
				morningQ = morningQ.Where("id = ? OR accessor = ?", peerID, expectedAccessor)
			} else {
				morningQ = morningQ.Where("id = ?", peerID)
			}
			var lockedMornings []model.Morning
			if err := morningQ.Find(&lockedMornings).Error; err != nil {
				return err
			}
			var peer model.Morning
			foundPeer := false
			for _, m := range lockedMornings {
				if m.ID == peerID {
					peer = m
					foundPeer = true
					break
				}
			}
			if !foundPeer {
				return errors.ErrNotFound
			}
			if peer.Local {
				return errors.ErrInvalidArgument.New("The local instance cannot be removed.")
			}
			if peer.Accessor != expectedAccessor {
				return errRetryRemoveLock
			}

			var local model.Morning
			if err := tx.Where("local = ?", true).First(&local).Error; err != nil {
				return lookupError(err)
			}

			var peerOfferIDs []base.ChannelID
			if err := tx.Model(&model.PeerChannelOffer{}).Where("peer_device_id = ? AND revoked_at IS NULL", peerID).Pluck("channel_id", &peerOfferIDs).Error; err != nil {
				return err
			}
			var ownedChIDs []base.ChannelID
			if err := tx.Model(&model.Channel{}).Where("morning_id = ?", peerID).Pluck("id", &ownedChIDs).Error; err != nil {
				return err
			}
			lockIDs := append(peerOfferIDs, ownedChIDs...)
			slices.Sort(lockIDs)
			lockIDs = slices.Compact(lockIDs)
			for chunk := range slices.Chunk(lockIDs, 500) {
				var lockedChs []model.Channel
				if err := tx.Select("id").Clauses(clause.Locking{Strength: "UPDATE"}).Where("id IN ?", chunk).Order("id ASC").Find(&lockedChs).Error; err != nil {
					return err
				}
			}

			preview, exclusiveIDs, err := computeRemovalPreviewTx(tx, peerID, nil, opts.ProtectedChannels)
			if err != nil {
				return err
			}
			if opts.Revision != "" && preview.Revision != opts.Revision {
				return errors.ErrConflict.New("Removal preview is stale; refresh and retry.")
			}

			for _, chID := range exclusiveIDs {
				var ch model.Channel
				findErr := tx.Where("id = ?", chID).First(&ch).Error
				if errors.Is(lookupError(findErr), errors.ErrNotFound) {
					continue
				}
				if findErr != nil {
					return findErr
				}
				if ch.MorningID == local.ID {
					continue
				}
				var origin model.Morning
				_ = tx.Where("id = ?", ch.MorningID).First(&origin).Error
				if err := purgeChannelL1Tx(tx, ch.ID); err != nil {
					return err
				}
				if opts.Mode == model.RemoveModeDeep {
					if err := purgeChannelL2DeepTx(tx, ch.ID); err != nil {
						return err
					}
				}
				if err := upsertChannelTombstoneTx(tx, ch, origin.Name, model.ArchiveReasonChannelRemoved, now); err != nil {
					return err
				}
				if err := tx.Where("id = ?", ch.ID).Delete(&model.Channel{}).Error; err != nil {
					return err
				}
				if err := deleteSkillsByPrefixTx(tx, model.SkillSourceChannel, "channel."+string(ch.ID)+"."); err != nil {
					return err
				}
				if err := tx.Where("channel_id = ?", ch.ID).Delete(&model.ChannelEnablement{}).Error; err != nil {
					return err
				}
				deletedChannels = append(deletedChannels, ch.ID)
			}

			if err := tx.Where("peer_device_id = ?", peerID).Delete(&model.PeerChannelOffer{}).Error; err != nil {
				return err
			}
			if err := tx.Where("incoming_peer_device_id = ? AND status = ?", peerID, model.ClaimStatusPending).Delete(&model.ChannelOwnershipClaim{}).Error; err != nil {
				return err
			}

			if opts.DisableAPIKey && peer.Accessor != "" {
				if err := tx.Model(&model.APIKey{}).Where("id = ? AND read_only = ?", peer.Accessor, false).Update("status", model.APIKeyStatusDisabled).Error; err != nil {
					return err
				}
			}

			if err := tx.Model(&model.Morning{}).Where("id = ? AND local = ?", peerID, false).Updates(map[string]any{
				"direct_link":                false,
				"url":                        "",
				"key":                        "",
				"enabled":                    false,
				"outbound_paused":            false,
				"inbound_paused":             false,
				"last_error":                 "",
				"last_error_code":            "",
				"accessor":                   "",
				"shared_channel_permissions": "[]",
				"new_channel_policy":         model.NewChannelPolicyAsk,
				"pending_share_request":      nil,
			}).Error; err != nil {
				return err
			}
			return gcGhostMorningTx(tx, peerID)
		})
		if stderrors.Is(txErr, errRetryRemoveLock) {
			if attempt == 4 {
				return errors.ErrConflict.New("Remote device state changed concurrently; retry.")
			}
			continue
		}
		if txErr != nil {
			return txErr
		}
		break
	}
	for _, chID := range deletedChannels {
		s.dirIndex.markChannelDirty(chID, true)
		s.notifyChannelLabelsChanged(ChannelLabelChange{
			Kind:      ChannelLabelChangeDeleteChannel,
			ChannelID: chID,
		})
	}
	return nil
}

// APIKeyAssociations loads linked remote devices and registered local channels for a batch of API key IDs.
func (s *Store) APIKeyAssociations(ctx context.Context, keyIDs []base.APIKeyID) (map[base.APIKeyID][]model.APIKeyLinkedDevice, map[base.APIKeyID][]model.APIKeyRegisteredChannel, error) {
	devices := make(map[base.APIKeyID][]model.APIKeyLinkedDevice, len(keyIDs))
	channels := make(map[base.APIKeyID][]model.APIKeyRegisteredChannel, len(keyIDs))
	if len(keyIDs) == 0 {
		return devices, channels, nil
	}
	var mornings []model.Morning
	if err := s.readDB(ctx).Where("local = ? AND direct_link = ? AND accessor IN ?", false, true, keyIDs).Order("name ASC, id ASC").Find(&mornings).Error; err != nil {
		return nil, nil, err
	}
	for _, m := range mornings {
		devices[m.Accessor] = append(devices[m.Accessor], model.APIKeyLinkedDevice{ID: m.ID, Name: m.Name})
	}
	var chs []model.Channel
	if err := s.readDB(ctx).Where("accessor IN ?", keyIDs).Order("name ASC, id ASC").Find(&chs).Error; err != nil {
		return nil, nil, err
	}
	for _, ch := range chs {
		channels[ch.Accessor] = append(channels[ch.Accessor], model.APIKeyRegisteredChannel{ID: ch.ID, Name: ch.Name, ChannelType: ch.ChannelType})
	}
	return devices, channels, nil
}

// ChannelAccessSummary lists all direct remote devices and active API keys that can access channelID.
func (s *Store) ChannelAccessSummary(ctx context.Context, channelID base.ChannelID) ([]model.ChannelAccessEntry, error) {
	ch, err := s.Channel(ctx, string(channelID))
	if err != nil {
		return nil, err
	}
	local, err := s.Morning(ctx)
	if err != nil {
		return nil, err
	}
	isLocal := ch.MorningID == local.ID

	var entries []model.ChannelAccessEntry
	directPeers, err := s.DirectLinkMornings(ctx)
	if err != nil {
		return nil, err
	}
	if isLocal {
		for _, peer := range directPeers {
			if peer.URL == "" {
				continue
			}
			grants, err := peer.SharedChannelPermissions.Decode[[]base.ChannelPermission]()
			if err != nil {
				continue
			}
			for _, g := range grants {
				if g.ChannelID == string(channelID) {
					perm := "read_write"
					if g.ReadOnly {
						perm = "read_only"
					}
					entries = append(entries, model.ChannelAccessEntry{
						Kind:       "remote_device",
						ID:         string(peer.ID),
						Name:       peer.Name,
						Permission: perm,
						Via:        "outbound_share",
					})
				}
			}
		}
	}

	// Check active API keys and map inbound devices that use them.
	var keys []model.APIKey
	if err := s.readDB(ctx).Where("status = ?", model.APIKeyStatusActive).Order("id ASC").Find(&keys).Error; err != nil {
		return nil, err
	}
	peersByKey := make(map[base.APIKeyID][]model.Morning)
	for _, peer := range directPeers {
		if peer.Accessor != "" {
			peersByKey[peer.Accessor] = append(peersByKey[peer.Accessor], peer)
		}
	}
	for _, k := range keys {
		perm := ""
		if k.Admin {
			perm = "read_write"
		} else if k.AllChannels {
			if k.AllChannelsReadOnly {
				perm = "read_only"
			} else {
				perm = "read_write"
			}
		} else {
			grants, err := k.ChannelPermissions.Decode[[]base.ChannelPermission]()
			if err == nil {
				for _, g := range grants {
					if g.ChannelID == string(channelID) {
						if g.ReadOnly {
							perm = "read_only"
						} else {
							perm = "read_write"
						}
						break
					}
				}
			}
		}
		if perm == "" {
			continue
		}
		entries = append(entries, model.ChannelAccessEntry{
			Kind:        "api_key",
			ID:          string(k.ID),
			Name:        cmp.Or(k.Name, string(k.ID)),
			Permission:  perm,
			KeyID:       string(k.ID),
			KeyName:     k.Name,
			AllChannels: k.AllChannels,
			Admin:       k.Admin,
		})
		for _, peer := range peersByKey[k.ID] {
			entries = append(entries, model.ChannelAccessEntry{
				Kind:        "remote_device",
				ID:          string(peer.ID),
				Name:        peer.Name,
				Permission:  perm,
				Via:         "inbound_key",
				KeyID:       string(k.ID),
				KeyName:     k.Name,
				AllChannels: k.AllChannels,
				Admin:       k.Admin,
			})
		}
	}
	if entries == nil {
		entries = []model.ChannelAccessEntry{}
	}
	return entries, nil
}

// SetPendingShareRequest persists or clears an unapproved inbound share summary on peerID.
func (s *Store) SetPendingShareRequest(ctx context.Context, peerID base.MorningID, req *model.PendingShareRequest) error {
	if err := peerID.Validate(); err != nil {
		return err
	}
	if req == nil {
		return s.writeDB(ctx).Model(&model.Morning{}).Where("id = ? AND local = ? AND pending_share_request IS NOT NULL", peerID, false).Update("pending_share_request", nil).Error
	}
	encoded, err := sqltype.EncodeJSON(req)
	if err != nil {
		return err
	}
	return s.writeDB(ctx).Model(&model.Morning{}).Where("id = ? AND local = ?", peerID, false).Update("pending_share_request", encoded).Error
}

// allocateLocalChannelNameTx finds an unused local channel name starting from baseName.
func allocateLocalChannelNameTx(tx *gorm.DB, localID base.MorningID, accountID string) (string, error) {
	baseName := strings.ReplaceAll(accountID, "/", "-")
	for suffix := 1; ; suffix++ {
		candidate := baseName
		if suffix > 1 {
			candidate = fmt.Sprintf("%s-%d", baseName, suffix)
		}
		var n int64
		if err := tx.Model(&model.Channel{}).Where("morning_id = ? AND name = ?", localID, candidate).Count(&n).Error; err != nil {
			return "", err
		}
		if n == 0 {
			return candidate, nil
		}
	}
}
