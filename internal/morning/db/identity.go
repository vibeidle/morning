package db

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/rs/zerolog"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// HasChannelDirectory reports whether the channel has any locally synced contact or group directory rows.
func (s *Store) HasChannelDirectory(ctx context.Context, channelID base.ChannelID) (bool, error) {
	var n int64
	if err := s.handle.Read().WithContext(ctx).Model(&model.Contact{}).Where("channel_id = ?", channelID).Limit(1).Count(&n).Error; err != nil {
		return false, err
	}
	if n > 0 {
		return true, nil
	}
	if err := s.handle.Read().WithContext(ctx).Model(&model.Group{}).Where("channel_id = ?", channelID).Limit(1).Count(&n).Error; err != nil {
		return false, err
	}
	return n > 0, nil
}

// Identity returns merged live directory metadata and any persisted identity observation for rawURI without writing.
func (s *Store) Identity(ctx context.Context, rawURI string) (model.IdentityDetails, error) {
	return s.IdentityForViewer(ctx, rawURI, true, nil)
}

// IdentityForViewer returns merged directory metadata for rawURI without writing; when includeNoteOnly is false,
// persisted identity rows whose sole fact is an administrator note (or a person link with fewer than 2 viewer-readable
// member accounts) are ignored so non-admins cannot observe them.
func (s *Store) IdentityForViewer(ctx context.Context, rawURI string, includeNoteOnly bool, canReadChannel func(string) bool) (model.IdentityDetails, error) {
	canonical, ref, err := uri.NormalizeIdentityURI(rawURI)
	if err != nil {
		return model.IdentityDetails{}, errors.ErrInvalidArgument.New(err.Error())
	}
	chID := base.ChannelID(ref.ChannelID)
	if err := chID.Validate(); err != nil {
		return model.IdentityDetails{}, err
	}

	var projected []accountProjection
	err = s.readSnapshot(ctx, func(tx *gorm.DB) error {
		var loadErr error
		projected, loadErr = loadAccountProjectionsIn(ctx, tx, []accountProjectionKey{{
			Canonical: canonical,
			ChannelID: chID,
			Kind:      ref.Kind,
			SourceID:  ref.SourceID,
		}}, accountProjectionLoadOpts{
			IncludeNoteOnly: includeNoteOnly,
			CanReadChannel:  canReadChannel,
			NeedChannels:    true,
		})
		return loadErr
	})
	if err != nil {
		return model.IdentityDetails{}, err
	}
	if len(projected) == 0 {
		return model.IdentityDetails{}, errors.ErrNotFound
	}
	p := projected[0]
	if !p.HasIdentity && !p.HasChannel {
		return model.IdentityDetails{}, errors.ErrNotFound
	}
	return p.toIdentityDetails(), nil
}

// IdentityDetailsByURIs batch-loads live-preferred directory metadata merged with persisted identity rows and unified labels.
func (s *Store) IdentityDetailsByURIs(ctx context.Context, rawURIs []string) (map[string]model.IdentityDetails, error) {
	return identityDetailsInMode(ctx, s.handle.Read(), rawURIs, true, nil)
}

// IdentityDetailsByURIsForViewer batch-loads directory metadata while optionally excluding note-only orphan identity rows.
func (s *Store) IdentityDetailsByURIsForViewer(ctx context.Context, rawURIs []string, includeNoteOnly bool, canReadChannel func(string) bool) (map[string]model.IdentityDetails, error) {
	return identityDetailsInMode(ctx, s.handle.Read(), rawURIs, includeNoteOnly, canReadChannel)
}

// PatchDirectoryIdentities refreshes specific identity URIs in the in-memory directory index after a committed write.
func (s *Store) PatchDirectoryIdentities(ctx context.Context, uris []string) {
	if s != nil && s.dirIndex != nil && len(uris) > 0 {
		s.dirIndex.patchIdentities(ctx, uris)
	}
}

// UpsertIdentityNote creates or updates the identity observation row with a note and noteSource ("human" or "ai"),
// preserving any frozen kind/identity_uri for (channel_id, source_id). No write lock blocks AI or human updates.
func (s *Store) UpsertIdentityNote(ctx context.Context, rawURI, note, noteSource string) (model.IdentityDetails, error) {
	canonical, ref, err := uri.NormalizeIdentityURI(rawURI)
	if err != nil {
		return model.IdentityDetails{}, errors.ErrInvalidArgument.New(err.Error())
	}
	chID := base.ChannelID(ref.ChannelID)
	if err := chID.Validate(); err != nil {
		return model.IdentityDetails{}, err
	}
	if err := model.ValidateIdentityNote(note); err != nil {
		return model.IdentityDetails{}, err
	}

	var finalURI string
	err = s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockIdentityChannelsForShareTx(tx, []base.ChannelID{chID}); err != nil {
			return err
		}
		u, err := upsertIdentityNoteTx(ctx, tx, canonical, chID, ref.Kind, ref.SourceID, note, noteSource)
		if err != nil {
			return err
		}
		finalURI = u
		return nil
	})
	if err != nil {
		return model.IdentityDetails{}, err
	}
	s.dirIndex.patchIdentities(ctx, []string{finalURI})
	return s.Identity(ctx, finalURI)
}

func lockIdentityChannelsForShareTx(tx *gorm.DB, channelIDs []base.ChannelID) error {
	if len(channelIDs) == 0 {
		return nil
	}
	sorted := make([]base.ChannelID, 0, len(channelIDs))
	for _, id := range channelIDs {
		if id != "" {
			sorted = append(sorted, id)
		}
	}
	if len(sorted) == 0 {
		return nil
	}
	slices.Sort(sorted)
	sorted = slices.Compact(sorted)
	for chunk := range slices.Chunk(sorted, 500) {
		var locked []model.Channel
		if err := tx.Select("id").Clauses(clause.Locking{Strength: "SHARE"}).Where("id IN ?", chunk).Order("id ASC").Find(&locked).Error; err != nil {
			return err
		}
	}
	return nil
}

func channelIDsFromIdentityURIs(uris []string) []base.ChannelID {
	out := make([]base.ChannelID, 0, len(uris))
	for _, u := range uris {
		if _, ref, err := uri.NormalizeIdentityURI(u); err == nil {
			chID := base.ChannelID(ref.ChannelID)
			if chID.Validate() == nil {
				out = append(out, chID)
			}
		}
	}
	return out
}

func upsertIdentityNoteTx(ctx context.Context, tx *gorm.DB, canonical string, chID base.ChannelID, kind, sourceID, note, noteSource string) (string, error) {
	now := sqltype.NormalizeTime(time.Now())
	var existing model.Identity
	err := tx.Where("channel_id = ? AND source_id = ?", chID, sourceID).First(&existing).Error
	if err != nil && !errors.Is(lookupError(err), errors.ErrNotFound) {
		return "", err
	}
	if err != nil {
		allowed, chErr := identityChannelAllowedTx(tx, chID)
		if chErr != nil {
			return "", chErr
		}
		if !allowed {
			return "", errors.ErrNotFound
		}
		resolvedKind := kind
		resolvedURI := canonical
		if dirKind, found, dirErr := lookupDirectoryKindTx(tx, chID, sourceID); dirErr != nil {
			return "", dirErr
		} else if found && dirKind != kind {
			zerolog.Ctx(ctx).Warn().
				Str("channelID", string(chID)).
				Str("sourceID", sourceID).
				Str("directoryKind", dirKind).
				Str("incomingKind", kind).
				Msg("Identity kind mismatch against directory; using directory kind")
			resolvedKind = dirKind
			resolvedURI = uri.FormatIdentityURI(string(chID), dirKind, sourceID)
		}
		lastName, lastAvatar, err := lookupDirectoryProfileTx(tx, chID, resolvedKind, sourceID)
		if err != nil {
			return "", err
		}
		noteAt := now
		var noteAtPtr *time.Time
		src := noteSource
		if note != "" {
			noteAtPtr = &noteAt
		} else {
			src = ""
		}
		actDay, invScore := model.ComputeIdentityActivity(note, 0, nil, nil, noteAtPtr)
		row := model.Identity{
			IdentityURI:      resolvedURI,
			ChannelID:        chID,
			Kind:             resolvedKind,
			SourceID:         sourceID,
			LastName:         lastName,
			LastAvatar:       lastAvatar,
			FirstSeen:        now,
			ActivityDay:      actDay,
			InvActivityScore: invScore,
			RefCount:         0,
			Note:             note,
			NoteSource:       src,
			NoteUpdatedAt:    noteAtPtr,
			CreatedAt:        now,
			UpdatedAt:        now,
		}
		if err := tx.Create(&row).Error; err != nil {
			return "", err
		}
		return row.IdentityURI, nil
	}

	if existing.Kind != kind {
		zerolog.Ctx(ctx).Warn().
			Str("channelID", string(chID)).
			Str("sourceID", sourceID).
			Str("frozenKind", existing.Kind).
			Str("incomingKind", kind).
			Msg("Identity kind mismatch; preserving frozen kind")
	}
	noteAt := now
	var noteAtPtr *time.Time
	src := noteSource
	if note != "" {
		noteAtPtr = &noteAt
	} else {
		src = ""
	}
	actDay, invScore := model.ComputeIdentityActivity(note, existing.RefCount, existing.LastDirectSessionAt, existing.LastGroupMsgAt, noteAtPtr)
	updates := map[string]any{
		"note":               note,
		"note_source":        src,
		"note_updated_at":    noteAtPtr,
		"activity_day":       actDay,
		"inv_activity_score": invScore,
		"updated_at":         now,
	}
	if err := tx.Model(&model.Identity{}).Where("identity_uri = ?", existing.IdentityURI).Updates(updates).Error; err != nil {
		return "", err
	}
	return existing.IdentityURI, nil
}

// RecordIdentityActivity batch-upserts session and group-speaker activity timestamps for a Channel.
// Existing kind, identity_uri, note, and ref_count are preserved; timestamps advance monotonically.
func (s *Store) RecordIdentityActivity(ctx context.Context, channelID base.ChannelID, items []model.IdentityActivity) error {
	return s.recordIdentityActivity(ctx, channelID, items, true)
}

// UpdateExistingIdentityActivity updates activity timestamps and display metadata for already-persisted
// identities matching (channel_id, kind, source_id), without inserting new identity rows.
func (s *Store) UpdateExistingIdentityActivity(ctx context.Context, channelID base.ChannelID, items []model.IdentityActivity) error {
	return s.recordIdentityActivity(ctx, channelID, items, false)
}

func (s *Store) recordIdentityActivity(ctx context.Context, channelID base.ChannelID, items []model.IdentityActivity, insertMissing bool) error {
	if len(items) == 0 {
		return nil
	}
	if err := channelID.Validate(); err != nil {
		return err
	}
	type activityKey struct {
		kind     string
		sourceID string
	}
	type merged struct {
		kind            string
		sourceID        string
		lastName        string
		lastAvatar      string
		directSessionAt *time.Time
		groupMsgAt      *time.Time
	}
	byKey := make(map[activityKey]*merged, len(items))
	keys := make([]activityKey, 0, len(items))
	seenSources := make(map[string]bool, len(items))
	sources := make([]string, 0, len(items))
	for _, it := range items {
		if it.SourceID == "" || (it.Kind != model.IdentityKindContact && it.Kind != model.IdentityKindGroup) {
			continue
		}
		k := activityKey{sourceID: it.SourceID}
		if !insertMissing {
			k.kind = it.Kind
		}
		m, ok := byKey[k]
		if !ok {
			m = &merged{kind: it.Kind, sourceID: it.SourceID}
			byKey[k] = m
			keys = append(keys, k)
		}
		if !seenSources[it.SourceID] {
			seenSources[it.SourceID] = true
			sources = append(sources, it.SourceID)
		}
		if it.LastName != "" {
			m.lastName = it.LastName
		}
		if it.LastAvatar != "" {
			m.lastAvatar = it.LastAvatar
		}
		if it.DirectSessionAt != nil && !it.DirectSessionAt.IsZero() {
			t := sqltype.NormalizeTime(*it.DirectSessionAt)
			if m.directSessionAt == nil || t.After(*m.directSessionAt) {
				m.directSessionAt = &t
			}
		}
		if it.GroupMsgAt != nil && !it.GroupMsgAt.IsZero() {
			t := sqltype.NormalizeTime(*it.GroupMsgAt)
			if m.groupMsgAt == nil || t.After(*m.groupMsgAt) {
				m.groupMsgAt = &t
			}
		}
	}
	if len(keys) == 0 {
		return nil
	}

	var touchedURIs []string
	err := s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		now := sqltype.NormalizeTime(time.Now())
		existingBySource := make(map[string]model.Identity, len(sources))
		for start := 0; start < len(sources); start += 500 {
			end := min(start+500, len(sources))
			var existing []model.Identity
			if err := tx.Where("channel_id = ? AND source_id IN ?", channelID, sources[start:end]).Find(&existing).Error; err != nil {
				return err
			}
			for _, row := range existing {
				existingBySource[row.SourceID] = row
			}
		}

		toInsert := make([]model.Identity, 0)
		for _, k := range keys {
			m := byKey[k]
			ex, exists := existingBySource[m.sourceID]
			if !exists {
				if !insertMissing {
					continue
				}
				actDay, invScore := model.ComputeIdentityActivity("", 0, m.directSessionAt, m.groupMsgAt, nil)
				idURI := uri.FormatIdentityURI(string(channelID), m.kind, m.sourceID)
				toInsert = append(toInsert, model.Identity{
					IdentityURI:         idURI,
					ChannelID:           channelID,
					Kind:                m.kind,
					SourceID:            m.sourceID,
					LastName:            m.lastName,
					LastAvatar:          m.lastAvatar,
					FirstSeen:           now,
					LastDirectSessionAt: m.directSessionAt,
					LastGroupMsgAt:      m.groupMsgAt,
					ActivityDay:         actDay,
					InvActivityScore:    invScore,
					CreatedAt:           now,
					UpdatedAt:           now,
				})
				touchedURIs = append(touchedURIs, idURI)
				continue
			}
			if !insertMissing && ex.Kind != m.kind {
				continue
			}

			nextDirect := maxTimePtr(ex.LastDirectSessionAt, m.directSessionAt)
			nextGroup := maxTimePtr(ex.LastGroupMsgAt, m.groupMsgAt)
			nextName := ex.LastName
			if m.lastName != "" {
				nextName = m.lastName
			}
			nextAvatar := ex.LastAvatar
			if m.lastAvatar != "" {
				nextAvatar = m.lastAvatar
			}
			actDay, invScore := model.ComputeIdentityActivity(ex.Note, ex.RefCount, nextDirect, nextGroup, ex.NoteUpdatedAt)
			changed := !sameTimePtr(ex.LastDirectSessionAt, nextDirect) ||
				!sameTimePtr(ex.LastGroupMsgAt, nextGroup) ||
				nextName != ex.LastName ||
				nextAvatar != ex.LastAvatar ||
				actDay != ex.ActivityDay ||
				invScore != ex.InvActivityScore
			if !changed {
				continue
			}
			if err := tx.Model(&model.Identity{}).Where("identity_uri = ?", ex.IdentityURI).Updates(map[string]any{
				"last_name":              nextName,
				"last_avatar":            nextAvatar,
				"last_direct_session_at": nextDirect,
				"last_group_msg_at":      nextGroup,
				"activity_day":           actDay,
				"inv_activity_score":     invScore,
				"updated_at":             now,
			}).Error; err != nil {
				return err
			}
			touchedURIs = append(touchedURIs, ex.IdentityURI)
		}

		if insertMissing && len(toInsert) > 0 {
			if err := tx.Clauses(clause.OnConflict{
				Columns:   []clause.Column{{Name: "channel_id"}, {Name: "source_id"}},
				DoNothing: true,
			}).CreateInBatches(toInsert, 100).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil && len(touchedURIs) > 0 {
		s.dirIndex.patchIdentities(ctx, touchedURIs)
	}
	return err
}

func maxTimePtr(a, b *time.Time) *time.Time {
	if a == nil || a.IsZero() {
		if b == nil || b.IsZero() {
			return nil
		}
		t := sqltype.NormalizeTime(*b)
		return &t
	}
	if b == nil || b.IsZero() {
		t := sqltype.NormalizeTime(*a)
		return &t
	}
	if b.After(*a) {
		t := sqltype.NormalizeTime(*b)
		return &t
	}
	t := sqltype.NormalizeTime(*a)
	return &t
}

func sameTimePtr(a, b *time.Time) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.Equal(*b)
}

func pickDisplayName(parts ...string) string {
	for _, p := range parts {
		if strings.TrimSpace(p) != "" {
			return p
		}
	}
	return ""
}

// upsertDirectoryIdentityBatchTx preserves frozen kind/identity_uri, note, ref_count, and activity timestamps while refreshing non-empty last_name/last_avatar.
func upsertDirectoryIdentityBatchTx(tx *gorm.DB, rows []model.Identity) error {
	if len(rows) == 0 {
		return nil
	}
	return tx.Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "channel_id"}, {Name: "source_id"}},
		DoUpdates: clause.Assignments(map[string]any{
			"last_name":   gorm.Expr("CASE WHEN excluded.last_name <> '' THEN excluded.last_name ELSE identities.last_name END"),
			"last_avatar": gorm.Expr("CASE WHEN excluded.last_avatar <> '' THEN excluded.last_avatar ELSE identities.last_avatar END"),
			"updated_at":  gorm.Expr("CASE WHEN (excluded.last_name <> '' AND excluded.last_name <> identities.last_name) OR (excluded.last_avatar <> '' AND excluded.last_avatar <> identities.last_avatar) THEN excluded.updated_at ELSE identities.updated_at END"),
		}),
	}).CreateInBatches(rows, 100).Error
}

// upsertContactIdentityTx refreshes a single contact's identity observation after SaveContact.
func upsertContactIdentityTx(tx *gorm.DB, c model.Contact) error {
	now := sqltype.NormalizeTime(time.Now())
	row := model.Identity{
		IdentityURI: uri.FormatIdentityURI(string(c.ChannelID), model.IdentityKindContact, c.ID),
		ChannelID:   c.ChannelID,
		Kind:        model.IdentityKindContact,
		SourceID:    c.ID,
		LastName:    pickDisplayName(c.DisplayName, c.Remark, c.Name),
		LastAvatar:  c.AvatarURL,
		FirstSeen:   now,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	return upsertDirectoryIdentityBatchTx(tx, []model.Identity{row})
}

// upsertGroupIdentityTx refreshes a single group's identity observation and existing member snapshots after SaveGroup.
func upsertGroupIdentityTx(tx *gorm.DB, g model.Group) error {
	now := sqltype.NormalizeTime(time.Now())
	row := model.Identity{
		IdentityURI: uri.FormatIdentityURI(string(g.ChannelID), model.IdentityKindGroup, g.ID),
		ChannelID:   g.ChannelID,
		Kind:        model.IdentityKindGroup,
		SourceID:    g.ID,
		LastName:    pickDisplayName(g.DisplayName, g.Remark, g.Name),
		LastAvatar:  g.AvatarURL,
		FirstSeen:   now,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := upsertDirectoryIdentityBatchTx(tx, []model.Identity{row}); err != nil {
		return err
	}
	return refreshGroupMemberIdentityNamesTx(tx, g.ChannelID)
}

// syncDirectoryIdentitiesTx performs incremental UPSERTs of missing or changed contacts and groups into identities
// at the end of a directory sync, preserving notes and never deleting orphaned identities.
func syncDirectoryIdentitiesTx(tx *gorm.DB, channelID base.ChannelID, contactIDs, groupIDs []string, refreshMembers bool) error {
	now := sqltype.NormalizeTime(time.Now())
	fullSync := contactIDs == nil && groupIDs == nil

	if fullSync || len(contactIDs) > 0 {
		var contacts []struct {
			ID          string
			DisplayName string
			Remark      string
			Name        string
			AvatarURL   string
		}
		q := tx.Table("contacts AS c").
			Select("c.id, c.display_name, c.remark, c.name, c.avatar_url").
			Joins("LEFT JOIN identities AS i ON i.channel_id = c.channel_id AND i.source_id = c.id").
			Where("c.channel_id = ?", channelID).
			Where(
				"i.identity_uri IS NULL OR " +
					"(COALESCE(NULLIF(c.display_name, ''), NULLIF(c.remark, ''), NULLIF(c.name, '')) <> '' AND " +
					"COALESCE(NULLIF(c.display_name, ''), NULLIF(c.remark, ''), NULLIF(c.name, '')) <> i.last_name) OR " +
					"(c.avatar_url <> '' AND c.avatar_url <> i.last_avatar)",
			)
		if !fullSync {
			q = q.Where("c.id IN ?", contactIDs)
		}
		if err := q.Find(&contacts).Error; err != nil {
			return err
		}
		if len(contacts) > 0 {
			batch := make([]model.Identity, 0, len(contacts))
			for _, c := range contacts {
				batch = append(batch, model.Identity{
					IdentityURI: uri.FormatIdentityURI(string(channelID), model.IdentityKindContact, c.ID),
					ChannelID:   channelID,
					Kind:        model.IdentityKindContact,
					SourceID:    c.ID,
					LastName:    pickDisplayName(c.DisplayName, c.Remark, c.Name),
					LastAvatar:  c.AvatarURL,
					FirstSeen:   now,
					CreatedAt:   now,
					UpdatedAt:   now,
				})
			}
			if err := upsertDirectoryIdentityBatchTx(tx, batch); err != nil {
				return err
			}
		}
	}

	if fullSync || len(groupIDs) > 0 {
		var groups []struct {
			ID          string
			DisplayName string
			Remark      string
			Name        string
			AvatarURL   string
		}
		q := tx.Table("groups AS g").
			Select("g.id, g.display_name, g.remark, g.name, g.avatar_url").
			Joins("LEFT JOIN identities AS i ON i.channel_id = g.channel_id AND i.source_id = g.id").
			Where("g.channel_id = ?", channelID).
			Where(
				"i.identity_uri IS NULL OR " +
					"(COALESCE(NULLIF(g.display_name, ''), NULLIF(g.remark, ''), NULLIF(g.name, '')) <> '' AND " +
					"COALESCE(NULLIF(g.display_name, ''), NULLIF(g.remark, ''), NULLIF(g.name, '')) <> i.last_name) OR " +
					"(g.avatar_url <> '' AND g.avatar_url <> i.last_avatar)",
			)
		if !fullSync {
			q = q.Where("g.id IN ?", groupIDs)
		}
		if err := q.Find(&groups).Error; err != nil {
			return err
		}
		if len(groups) > 0 {
			batch := make([]model.Identity, 0, len(groups))
			for _, g := range groups {
				batch = append(batch, model.Identity{
					IdentityURI: uri.FormatIdentityURI(string(channelID), model.IdentityKindGroup, g.ID),
					ChannelID:   channelID,
					Kind:        model.IdentityKindGroup,
					SourceID:    g.ID,
					LastName:    pickDisplayName(g.DisplayName, g.Remark, g.Name),
					LastAvatar:  g.AvatarURL,
					FirstSeen:   now,
					CreatedAt:   now,
					UpdatedAt:   now,
				})
			}
			if err := upsertDirectoryIdentityBatchTx(tx, batch); err != nil {
				return err
			}
		}
	}

	if fullSync {
		if err := logDirectoryKindConflictsTx(tx, channelID); err != nil {
			return err
		}
	}
	if fullSync || refreshMembers {
		return refreshGroupMemberIdentityNamesTx(tx, channelID)
	}
	return nil
}

func logDirectoryKindConflictsTx(tx *gorm.DB, channelID base.ChannelID) error {
	var contactConflicts int64
	if err := tx.Table("identities AS i").
		Where("i.channel_id = ? AND i.kind <> 'contact' AND EXISTS (SELECT 1 FROM contacts AS c WHERE c.channel_id = i.channel_id AND c.id = i.source_id)", channelID).
		Count(&contactConflicts).Error; err != nil {
		return err
	}
	var groupConflicts int64
	if err := tx.Table("identities AS i").
		Where("i.channel_id = ? AND i.kind <> 'group' AND EXISTS (SELECT 1 FROM groups AS g WHERE g.channel_id = i.channel_id AND g.id = i.source_id)", channelID).
		Count(&groupConflicts).Error; err != nil {
		return err
	}
	if contactConflicts > 0 || groupConflicts > 0 {
		zerolog.Ctx(tx.Statement.Context).Warn().
			Str("channelID", string(channelID)).
			Int64("contactConflicts", contactConflicts).
			Int64("groupConflicts", groupConflicts).
			Msg("Directory sync detected frozen identity kind mismatches")
	}
	return nil
}

// IdentityChannelAllowed reports whether channelID exists and is eligible for identity records.
func (s *Store) IdentityChannelAllowed(ctx context.Context, channelID base.ChannelID) (bool, error) {
	return identityChannelAllowedTx(s.handle.Read().WithContext(ctx), channelID)
}

func identityChannelAllowedTx(tx *gorm.DB, channelID base.ChannelID) (bool, error) {
	if channelID.Validate() != nil {
		return false, nil
	}
	var ch model.Channel
	err := tx.Select("id, type").Where("id = ?", channelID).Take(&ch).Error
	if errors.Is(lookupError(err), errors.ErrNotFound) {
		var tomb model.ChannelTombstone
		tErr := tx.Select("channel_id, type").Where("channel_id = ?", channelID).Take(&tomb).Error
		if errors.Is(lookupError(tErr), errors.ErrNotFound) {
			return false, nil
		}
		if tErr != nil {
			return false, tErr
		}
		return !base.IsLocalAgentChannelType(tomb.ChannelType), nil
	}
	if err != nil {
		return false, err
	}
	return !base.IsLocalAgentChannelType(ch.ChannelType), nil
}

func lookupDirectoryKindTx(tx *gorm.DB, channelID base.ChannelID, sourceID string) (string, bool, error) {
	var n int64
	if err := tx.Table("contacts").Where("channel_id = ? AND id = ?", channelID, sourceID).Limit(1).Count(&n).Error; err != nil {
		return "", false, err
	}
	if n > 0 {
		return model.IdentityKindContact, true, nil
	}
	if err := tx.Table("groups").Where("channel_id = ? AND id = ?", channelID, sourceID).Limit(1).Count(&n).Error; err != nil {
		return "", false, err
	}
	if n > 0 {
		return model.IdentityKindGroup, true, nil
	}
	if err := tx.Table("group_members").Where("channel_id = ? AND contact_id = ?", channelID, sourceID).Limit(1).Count(&n).Error; err != nil {
		return "", false, err
	}
	if n > 0 {
		return model.IdentityKindContact, true, nil
	}
	return "", false, nil
}

// refreshGroupMemberIdentityNamesTx updates identities.last_name for existing non-contact group-member identities in one SQL UPDATE.
func refreshGroupMemberIdentityNamesTx(tx *gorm.DB, channelID base.ChannelID) error {
	const query = `
UPDATE identities
SET last_name = src.new_name
FROM (
	SELECT i.identity_uri,
		COALESCE(
			(SELECT COALESCE(NULLIF(gm.display_name, ''), NULLIF(gm.remark, ''), NULLIF(gm.name, ''), NULLIF(gm.nick_name, ''))
			 FROM group_members AS gm
			 WHERE gm.channel_id = i.channel_id AND gm.contact_id = i.source_id
			   AND (gm.display_name <> '' OR gm.remark <> '' OR gm.name <> '' OR gm.nick_name <> '')
			 ORDER BY gm.group_id ASC
			 LIMIT 1),
			''
		) AS new_name
	FROM identities AS i
	WHERE i.channel_id = ?
	  AND i.kind = 'contact'
	  AND NOT EXISTS (SELECT 1 FROM contacts AS c WHERE c.channel_id = i.channel_id AND c.id = i.source_id)
) AS src
WHERE identities.identity_uri = src.identity_uri
  AND src.new_name <> ''
  AND identities.last_name <> src.new_name`
	return tx.Exec(query, channelID).Error
}

func lookupDirectoryProfileTx(tx *gorm.DB, channelID base.ChannelID, kind, sourceID string) (string, string, error) {
	var row struct {
		Name      string
		AvatarURL string
	}
	if kind == model.IdentityKindGroup {
		err := tx.Table("groups").
			Select("COALESCE(NULLIF(display_name, ''), NULLIF(remark, ''), NULLIF(name, ''), '') AS name, COALESCE(avatar_url, '') AS avatar_url").
			Where("channel_id = ? AND id = ?", channelID, sourceID).
			Limit(1).Scan(&row).Error
		return row.Name, row.AvatarURL, err
	}
	if err := tx.Table("contacts").
		Select("COALESCE(NULLIF(display_name, ''), NULLIF(remark, ''), NULLIF(name, ''), '') AS name, COALESCE(avatar_url, '') AS avatar_url").
		Where("channel_id = ? AND id = ?", channelID, sourceID).
		Limit(1).Scan(&row).Error; err != nil || row.Name != "" || row.AvatarURL != "" {
		return row.Name, row.AvatarURL, err
	}
	err := tx.Table("group_members").
		Select("COALESCE(NULLIF(display_name, ''), NULLIF(remark, ''), NULLIF(name, ''), NULLIF(nick_name, ''), '') AS name").
		Where("channel_id = ? AND contact_id = ? AND (display_name <> '' OR remark <> '' OR name <> '' OR nick_name <> '')", channelID, sourceID).
		Order("group_id ASC").
		Limit(1).Scan(&row.Name).Error
	return row.Name, row.AvatarURL, err
}

func visibleLinkedPersonURIsIn(ctx context.Context, handle *gorm.DB, uris []string, canReadChannel func(string) bool) (map[string]bool, error) {
	out := make(map[string]bool)
	if len(uris) == 0 || canReadChannel == nil {
		return out, nil
	}
	var links []model.PersonAccount
	for chunk := range slices.Chunk(uris, 500) {
		var batch []model.PersonAccount
		if err := handle.WithContext(ctx).Model(&model.PersonAccount{}).Where("identity_uri IN ?", chunk).Find(&batch).Error; err != nil {
			return nil, err
		}
		links = append(links, batch...)
	}
	if len(links) == 0 {
		return out, nil
	}
	personByURI := make(map[string]base.PersonID, len(links))
	personIDSet := make(map[base.PersonID]bool, len(links))
	personIDs := make([]base.PersonID, 0, len(links))
	for _, l := range links {
		personByURI[l.IdentityURI] = l.PersonID
		if !personIDSet[l.PersonID] {
			personIDSet[l.PersonID] = true
			personIDs = append(personIDs, l.PersonID)
		}
	}
	visibleCount := make(map[base.PersonID]int, len(personIDs))
	for chunk := range slices.Chunk(personIDs, 500) {
		var members []model.PersonAccount
		if err := handle.WithContext(ctx).Model(&model.PersonAccount{}).Where("person_id IN ?", chunk).Find(&members).Error; err != nil {
			return nil, err
		}
		for _, m := range members {
			_, ref, err := uri.NormalizeIdentityURI(m.IdentityURI)
			if err != nil {
				continue
			}
			if canReadChannel(ref.ChannelID) {
				visibleCount[m.PersonID]++
			}
		}
	}
	for u, pid := range personByURI {
		if visibleCount[pid] < 2 {
			continue
		}
		if _, ref, err := uri.NormalizeIdentityURI(u); err == nil && canReadChannel(ref.ChannelID) {
			out[u] = true
		}
	}
	return out, nil
}

// identityDetailsIn loads live-preferred directory metadata merged with persisted identity rows in bulk.
// It never writes to the database and returns valid details even when an identity has no persisted row yet.
func identityDetailsIn(ctx context.Context, handle *gorm.DB, rawURIs []string) (map[string]model.IdentityDetails, error) {
	return identityDetailsInMode(ctx, handle, rawURIs, true, nil)
}

func identityDetailsInMode(ctx context.Context, handle *gorm.DB, rawURIs []string, includeNoteOnly bool, canReadChannel func(string) bool) (map[string]model.IdentityDetails, error) {
	out := make(map[string]model.IdentityDetails, len(rawURIs))
	if len(rawURIs) == 0 {
		return out, nil
	}

	keys := make([]accountProjectionKey, 0, len(rawURIs))
	seen := make(map[string]bool, len(rawURIs))
	for _, raw := range rawURIs {
		canonical, ref, err := uri.NormalizeIdentityURI(raw)
		if err != nil || seen[canonical] {
			continue
		}
		seen[canonical] = true
		keys = append(keys, accountProjectionKey{
			Canonical: canonical,
			ChannelID: base.ChannelID(ref.ChannelID),
			Kind:      ref.Kind,
			SourceID:  ref.SourceID,
		})
	}
	if len(keys) == 0 {
		return out, nil
	}

	projected, err := loadAccountProjectionsIn(ctx, handle, keys, accountProjectionLoadOpts{
		IncludeNoteOnly: includeNoteOnly,
		CanReadChannel:  canReadChannel,
	})
	if err != nil {
		return nil, err
	}
	for i, p := range projected {
		detail := p.toIdentityDetails()
		out[keys[i].Canonical] = detail
		if detail.IdentityURI != keys[i].Canonical {
			out[detail.IdentityURI] = detail
		}
	}
	return out, nil
}

func identitySummary(isGroup bool, company, department, job, contactRemark, contactName, announcement string) string {
	if isGroup {
		trimmed := strings.TrimSpace(announcement)
		if trimmed == "" {
			return ""
		}
		if idx := strings.IndexAny(trimmed, "\r\n"); idx >= 0 {
			return trimmed[:idx]
		}
		return trimmed
	}
	parts := make([]string, 0, 3)
	for _, p := range []string{company, department, job} {
		if p != "" {
			parts = append(parts, p)
		}
	}
	if len(parts) > 0 {
		return strings.Join(parts, " · ")
	}
	if contactRemark != "" && contactName != "" && contactRemark != contactName {
		return contactName
	}
	return ""
}
