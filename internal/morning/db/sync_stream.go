package db

import (
	"bufio"
	"cmp"
	"context"
	stderrors "errors"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// SyncChange is an internal commit entry already validated at the source boundary; only the entity matching Kind takes effect.
// Named value fields keep the database layer independent of SDK input specifications.
type SyncChange struct {
	CompleteMembers bool              `json:"completeMembers"`
	Kind            string            `json:"kind"`
	ID              string            `json:"id"`
	GroupID         string            `json:"groupID"`
	Deleted         bool              `json:"deleted"`
	Contact         model.Contact     `json:"contact,omitzero"`
	Group           model.Group       `json:"group,omitzero"`
	Member          model.GroupMember `json:"member,omitzero"`
}

// SyncCommit contains commit metadata from a fully validated stream.
type SyncCommit struct {
	Full             bool
	PreviousSeq      int64
	Seq              int64
	Scopes           []string
	Count            int64
	Remote           bool
	OwnerMorningID   base.MorningID
	SyncEpoch        int64
	ExpectedPurgeGen int64
	CheckPurgeGen    bool
}

// SyncState returns the shared sync baseline; absence means Seq is zero.
func (s *Store) SyncState(ctx context.Context, id base.ChannelID) (model.ChannelSyncState, error) {
	state, err := gorm.G[model.ChannelSyncState](s.handle.Read()).Where("channel_id = ?", id).First(ctx)
	if stderrors.Is(err, gorm.ErrRecordNotFound) {
		return model.ChannelSyncState{ChannelID: id}, nil
	}
	return state, err
}

// ApplySyncStream consumes only validated local iterators; the entire round's data, deletions, and checkpoint commit in one transaction.
func (s *Store) ApplySyncStream(ctx context.Context, id base.ChannelID, commit SyncCommit, next func() (SyncChange, error)) error {
	scopes, err := validateSyncCommit(id, commit)
	if err != nil {
		return err
	}
	if commit.Full {
		prepared, err := s.PrepareSync(ctx, id, commit.Scopes, func(add func(SyncChange) error) (int64, error) {
			var count int64
			for {
				change, err := next()
				if stderrors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					return 0, err
				}
				if err := add(change); err != nil {
					return 0, err
				}
				count++
			}
			if count != commit.Count {
				return 0, errors.ErrInvalidArgument.New("Sync count mismatch.")
			}
			return commit.Seq, nil
		})
		if err != nil {
			return err
		}
		defer prepared.Close()
		if commit.Remote {
			prepared.SetRemoteOrigin(commit.OwnerMorningID, commit.SyncEpoch)
		}
		return prepared.Apply(ctx)
	}
	_, _, err = s.applySyncStream(ctx, id, commit, scopes, next, "")
	return err
}

// validateSyncCommit checks Seq, the full-snapshot flag, and scope, returning the scope set.
func validateSyncCommit(id base.ChannelID, commit SyncCommit) (map[string]bool, error) {
	if err := id.Validate(); err != nil {
		return nil, err
	}
	if commit.Count < 0 || commit.Seq == commit.PreviousSeq && commit.Count != 0 || commit.Seq < 1 || commit.PreviousSeq < 0 || commit.Seq < commit.PreviousSeq || commit.Full != (commit.PreviousSeq == 0) || len(commit.Scopes) == 0 {
		return nil, errors.ErrInvalidArgument
	}
	if !commit.Full && commit.Seq-commit.PreviousSeq != 1 {
		return nil, errors.ErrInvalidArgument.New("Incremental sync sequence must be consecutive.")
	}
	scopes := map[string]bool{}
	for _, scope := range commit.Scopes {
		if !slices.Contains([]string{"contacts", "groups", "members"}, scope) || scopes[scope] {
			return nil, errors.ErrInvalidArgument
		}
		scopes[scope] = true
	}
	if scopes["members"] && !scopes["groups"] {
		return nil, errors.ErrInvalidArgument
	}
	return scopes, nil
}

// applySyncStream replaces data, applies deletions, and advances the sync checkpoint in one transaction.
// A full snapshot under the current registration's sync gate can establish a lower sequence after a source rebuild.
// Its keys are validated and sorted before the transaction; incremental changes are bounded upstream to 1 MiB.
// Without member scope, a group snapshot still removes members of absent groups but preserves those of remaining groups.
func (s *Store) applySyncStream(ctx context.Context, id base.ChannelID, commit SyncCommit, scopes map[string]bool, next func() (SyncChange, error), incomingPath string) (prunedContacts int, prunedGroups int, err error) {
	contactsAffected := commit.Full || scopes["contacts"]
	err = s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		ch, err := gorm.G[model.Channel](tx, clause.Locking{Strength: "UPDATE"}).Where("id = ?", id).First(ctx)
		if err != nil {
			lErr := lookupError(err)
			if commit.Remote && errors.Is(lErr, errors.ErrNotFound) {
				return model.ErrDirectorySyncAborted
			}
			return lErr
		}
		if commit.Remote {
			if commit.OwnerMorningID.Validate() != nil || ch.MorningID != commit.OwnerMorningID {
				return model.ErrDirectorySyncAborted
			}
			var en model.ChannelEnablement
			if enErr := tx.Where("channel_id = ?", id).First(&en).Error; enErr != nil {
				if stderrors.Is(enErr, gorm.ErrRecordNotFound) {
					return model.ErrDirectorySyncAborted
				}
				return enErr
			}
			if en.State != model.ChannelEnablementEnabled {
				return model.ErrDirectorySyncAborted
			}
			if commit.CheckPurgeGen && ch.DirectoryPurgeGen != commit.ExpectedPurgeGen {
				return model.ErrDirectorySyncAborted
			}
		} else {
			var local model.Morning
			if lErr := tx.Where("local = ?", true).First(&local).Error; lErr != nil {
				return lookupError(lErr)
			}
			if ch.MorningID != local.ID {
				return model.ErrDirectorySyncAborted
			}
		}
		var state model.ChannelSyncState
		if err := tx.Where("channel_id = ?", id).First(&state).Error; err != nil && !stderrors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if !commit.Full && (state.LastAppliedSeq != commit.PreviousSeq || !slices.Equal([]string(state.Scopes), commit.Scopes)) {
			return errors.ErrConflict.New("Sync baseline changed.")
		}
		if commit.Remote && commit.Full {
			if commit.OwnerMorningID.Validate() != nil || commit.SyncEpoch < 1 {
				return errors.ErrInvalidArgument.New("Remote sync requires valid ownerMorningID and positive syncEpoch.")
			}
			if state.OwnerMorningID != "" && state.OwnerMorningID == commit.OwnerMorningID {
				if commit.SyncEpoch < state.SyncEpoch || (commit.SyncEpoch == state.SyncEpoch && commit.Seq < state.LastAppliedSeq) {
					return model.ErrDirectoryStaleSnapshot
				}
			}
		}
		var contacts []model.Contact
		var groups []model.Group
		var members []model.GroupMember
		deleted := map[string][]string{}
		var touchedContacts []string
		var touchedGroups []string
		touchedMembers := false
		contactChangedWhere := clause.Where{Exprs: []clause.Expression{gorm.Expr(
			"excluded.display_name <> contacts.display_name OR excluded.sort_name <> contacts.sort_name OR " +
				"excluded.name <> contacts.name OR excluded.remark <> contacts.remark OR excluded.avatar_url <> contacts.avatar_url OR " +
				"excluded.company <> contacts.company OR excluded.department <> contacts.department OR excluded.job <> contacts.job OR " +
				"excluded.signature <> contacts.signature OR excluded.country <> contacts.country OR excluded.province <> contacts.province OR " +
				"excluded.city <> contacts.city OR excluded.is_contact <> contacts.is_contact OR " +
				"COALESCE(CAST(excluded.phones AS TEXT), '') <> COALESCE(CAST(contacts.phones AS TEXT), '') OR " +
				"COALESCE(CAST(excluded.emails AS TEXT), '') <> COALESCE(CAST(contacts.emails AS TEXT), '') OR " +
				"COALESCE(CAST(excluded.labels AS TEXT), '') <> COALESCE(CAST(contacts.labels AS TEXT), '') OR " +
				"COALESCE(CAST(excluded.payload AS TEXT), '') <> COALESCE(CAST(contacts.payload AS TEXT), '')",
		)}}
		groupChangedWhere := clause.Where{Exprs: []clause.Expression{gorm.Expr(
			"excluded.display_name <> groups.display_name OR excluded.sort_name <> groups.sort_name OR " +
				"excluded.name <> groups.name OR excluded.remark <> groups.remark OR excluded.avatar_url <> groups.avatar_url OR " +
				"excluded.announcement <> groups.announcement OR excluded.owner_id <> groups.owner_id OR " +
				"COALESCE(CAST(excluded.payload AS TEXT), '') <> COALESCE(CAST(groups.payload AS TEXT), '')",
		)}}
		memberChangedWhere := clause.Where{Exprs: []clause.Expression{gorm.Expr(
			"excluded.display_name <> group_members.display_name OR excluded.sort_name <> group_members.sort_name OR " +
				"excluded.name <> group_members.name OR excluded.remark <> group_members.remark OR excluded.nick_name <> group_members.nick_name OR " +
				"COALESCE(CAST(excluded.payload AS TEXT), '') <> COALESCE(CAST(group_members.payload AS TEXT), '')",
		)}}
		flush := func() error {
			for _, entry := range []struct {
				value any
				count int
				keys  []clause.Column
				where clause.Where
			}{
				{&contacts, len(contacts), []clause.Column{{Name: "channel_id"}, {Name: "id"}}, contactChangedWhere},
				{&groups, len(groups), []clause.Column{{Name: "channel_id"}, {Name: "id"}}, groupChangedWhere},
				{&members, len(members), []clause.Column{{Name: "channel_id"}, {Name: "group_id"}, {Name: "contact_id"}}, memberChangedWhere},
			} {
				if entry.count > 0 {
					if err := tx.Clauses(clause.OnConflict{Columns: entry.keys, UpdateAll: true, Where: entry.where}).CreateInBatches(entry.value, 100).Error; err != nil {
						return err
					}
				}
			}
			for scope, ids := range deleted {
				switch scope {
				case "contacts":
					if err := tx.Where("channel_id = ? AND id IN ?", id, ids).Delete(&model.Contact{}).Error; err != nil {
						return err
					}
				case "groups":
					if err := tx.Where("channel_id = ? AND id IN ?", id, ids).Delete(&model.Group{}).Error; err != nil {
						return err
					}
					if err := tx.Where("channel_id = ? AND group_id IN ?", id, ids).Delete(&model.GroupMember{}).Error; err != nil {
						return err
					}
				default:
					if err := tx.Where("channel_id = ? AND group_id = ? AND contact_id IN ?", id, scope[8:], ids).Delete(&model.GroupMember{}).Error; err != nil {
						return err
					}
				}
			}
			contacts = nil
			groups = nil
			members = nil
			clear(deleted)
			return nil
		}
		var count int64
		seen := map[[3]string]bool{}
		for {
			change, err := next()
			if stderrors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return err
			}
			if !commit.Full {
				key := [3]string{change.Kind, change.GroupID, change.ID}
				if err := validateSyncChange(id, scopes, change); err != nil {
					return err
				}
				if seen[key] {
					return errors.ErrInvalidArgument.New("Duplicate sync key.")
				}
				seen[key] = true
			}
			count++
			if count > 1000000 {
				return errors.ErrResourceExhausted
			}
			if change.Deleted {
				if commit.Full {
					return errors.ErrInvalidArgument
				}
				scope := change.Kind
				if scope == "members" {
					scope = "members:" + change.GroupID
				}
				deleted[scope] = append(deleted[scope], change.ID)
			} else {
				switch change.Kind {
				case "contacts":
					v := change.Contact
					contacts = append(contacts, v)
					if !commit.Full {
						touchedContacts = append(touchedContacts, v.ID)
					}
				case "groups":
					v := change.Group
					if change.CompleteMembers && !commit.Full {
						touchedMembers = true
						if err := tx.Where("channel_id = ? AND group_id = ?", id, change.ID).Delete(&model.GroupMember{}).Error; err != nil {
							return err
						}
					}
					groups = append(groups, v)
					if !commit.Full {
						touchedGroups = append(touchedGroups, v.ID)
					}
				case "members":
					v := change.Member
					members = append(members, v)
					touchedMembers = true
				}
			}
			if count%100 == 0 {
				if err := flush(); err != nil {
					return err
				}
			}
		}
		if count != commit.Count {
			return errors.ErrInvalidArgument.New("Sync count mismatch.")
		}
		if err := flush(); err != nil {
			return err
		}
		if commit.Full {
			var pc, pg int
			pc, pg, err = pruneSync(ctx, tx, id, scopes, incomingPath)
			if err != nil {
				return err
			}
			prunedContacts, prunedGroups = pc, pg
		}
		if scopes["groups"] {
			if err := tx.Where("channel_id = ? AND group_id NOT IN (?)", id, tx.Model(&model.Group{}).Select("id").Where("channel_id = ?", id)).Delete(&model.GroupMember{}).Error; err != nil {
				return err
			}
		}
		if commit.Full {
			if err := syncDirectoryIdentitiesTx(tx, id, nil, nil, true); err != nil {
				return err
			}
		} else {
			if err := syncDirectoryIdentitiesTx(tx, id, touchedContacts, touchedGroups, touchedMembers); err != nil {
				return err
			}
		}
		if len(touchedContacts) > 0 || len(deleted["contacts"]) > 0 {
			contactsAffected = true
		}
		ownerMorningID := commit.OwnerMorningID
		syncEpoch := commit.SyncEpoch
		if !commit.Remote {
			var local model.Morning
			if lErr := tx.Where("local = ?", true).First(&local).Error; lErr == nil {
				ownerMorningID = local.ID
			}
			if commit.Full {
				syncEpoch = max(state.SyncEpoch, 0) + 1
			} else {
				ownerMorningID = cmp.Or(state.OwnerMorningID, ownerMorningID)
				syncEpoch = max(state.SyncEpoch, 1)
			}
		}
		if err := tx.Where("channel_id = ?", id).Delete(&model.ChannelTombstone{}).Error; err != nil {
			return err
		}
		if commit.Full && ch.DirectoryReconcileRequired {
			if err := tx.Model(&model.Channel{}).Where("id = ?", id).Update("directory_reconcile_required", false).Error; err != nil {
				return err
			}
		}
		state = model.ChannelSyncState{
			ChannelID:      id,
			OwnerMorningID: ownerMorningID,
			SyncEpoch:      syncEpoch,
			LastAppliedSeq: commit.Seq,
			Scopes:         commit.Scopes,
			SyncedAt:       sqltype.NormalizeTime(time.Now()),
		}
		return tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "channel_id"}}, UpdateAll: true}).Create(&state).Error
	})
	if err != nil {
		return 0, 0, err
	}
	s.dirIndex.markChannelDirty(id, true)
	if contactsAffected {
		s.notifyChannelLabelsChanged(ChannelLabelChange{
			Kind:      ChannelLabelChangeChannel,
			ChannelID: id,
		})
	}
	return prunedContacts, prunedGroups, nil
}

// ResetSync discards the previous connection's sync baseline while preserving data and the last successful replacement information.
// Run it before enabling calls on the new connection; a restarted source process may restart Seq numbering.
func (s *Store) ResetSync(ctx context.Context, id base.ChannelID) error {
	return s.handle.Write().WithContext(ctx).Model(&model.ChannelSyncState{}).Where("channel_id = ?", id).Update("last_applied_seq", 0).Error
}

// pruneSync merges source and database keys in byte order and batch-deletes only absent entries,
// returning the number of deleted contacts and groups (excluding group members).
func pruneSync(ctx context.Context, tx *gorm.DB, id base.ChannelID, scopes map[string]bool, incomingPath string) (prunedContacts int, prunedGroups int, err error) {
	sorter := newNDJSONExternalSorter(ctx, "morning-sync-existing-", syncSortChunkBytes)
	defer sorter.Abort()
	for _, scope := range []string{"contacts", "groups", "members"} {
		if !scopes[scope] {
			continue
		}
		table, columns := scope, "id, '' AS group_id"
		if scope == "members" {
			table, columns = "group_members", "contact_id, group_id"
		}
		if err := func() error {
			rows, err := tx.Table(table).Select(columns).Where("channel_id = ?", id).Rows()
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var key, group string
				if err := rows.Scan(&key, &group); err != nil {
					return err
				}
				encoded := strings.Join([]string{scope, group, key}, "\x00")
				if err := sorter.Add(encoded, struct {
					ID string `json:"id"`
				}{encoded}); err != nil {
					return err
				}
			}
			return rows.Err()
		}(); err != nil {
			return 0, 0, err
		}
	}
	path, err := sorter.Finish()
	if err != nil {
		return 0, 0, err
	}
	defer os.Remove(path)
	existing, err := os.Open(path)
	if err != nil {
		return 0, 0, err
	}
	defer existing.Close()
	incoming, err := os.Open(incomingPath)
	if err != nil {
		return 0, 0, err
	}
	defer incoming.Close()
	left, right := bufio.NewReader(existing), bufio.NewReader(incoming)
	l, err := readNDJSONRunRecord(left)
	if err != nil {
		return 0, 0, err
	}
	r, err := readNDJSONRunRecord(right)
	if err != nil {
		return 0, 0, err
	}
	missing := map[[2]string][]string{}
	count := 0
	flush := func() error {
		for scope, keys := range missing {
			table, column := scope[0], "id"
			if table == "members" {
				table, column = "group_members", "contact_id"
			}
			q := tx.Table(table).Where("channel_id = ? AND "+column+" IN ?", id, keys)
			if scope[0] == "members" {
				q = q.Where("group_id = ?", scope[1])
			}
			res := q.Delete(map[string]any{})
			if res.Error != nil {
				return res.Error
			}
			switch scope[0] {
			case "contacts":
				prunedContacts += int(res.RowsAffected)
			case "groups":
				prunedGroups += int(res.RowsAffected)
			}
		}
		clear(missing)
		count = 0
		return nil
	}
	for l.ok || r.ok {
		if err := ctx.Err(); err != nil {
			return 0, 0, err
		}
		if l.ok && (!r.ok || l.key < r.key) {
			parts := strings.SplitN(l.key, "\x00", 3)
			key := [2]string{parts[0], parts[1]}
			missing[key] = append(missing[key], parts[2])
			count++
			l, err = readNDJSONRunRecord(left)
		} else {
			if l.ok && l.key == r.key {
				l, err = readNDJSONRunRecord(left)
				if err != nil {
					return 0, 0, err
				}
			}
			r, err = readNDJSONRunRecord(right)
		}
		if err != nil {
			return 0, 0, err
		}
		if count == 100 {
			if err := flush(); err != nil {
				return 0, 0, err
			}
		}
	}
	if err := flush(); err != nil {
		return 0, 0, err
	}
	return prunedContacts, prunedGroups, nil
}
