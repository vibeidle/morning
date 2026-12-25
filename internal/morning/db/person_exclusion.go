package db

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// readSnapshot executes fn inside a consistent read-only transaction (matching WorkspaceSnapshot).
func (s *Store) readSnapshot(ctx context.Context, fn func(tx *gorm.DB) error) error {
	return s.handle.Read().WithContext(ctx).Transaction(fn, &sql.TxOptions{
		Isolation: sql.LevelRepeatableRead,
		ReadOnly:  true,
	})
}

// lockPersonURIsTx acquires deterministic ascending PostgreSQL advisory transaction locks for person account URIs.
// On SQLite, single-writer transactions already serialize writes.
func lockPersonURIsTx(tx *gorm.DB, uris []string) error {
	if tx.Dialector.Name() != "postgres" || len(uris) == 0 {
		return nil
	}
	sorted := slices.Clone(uris)
	slices.Sort(sorted)
	sorted = slices.Compact(sorted)
	for _, u := range sorted {
		if u == "" {
			continue
		}
		if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtextextended(?, 0))", "person:"+u).Error; err != nil {
			return err
		}
	}
	return nil
}

// UpdatePerson updates displayName and/or note on an existing Person without any write lock.
func (s *Store) UpdatePerson(ctx context.Context, personID base.PersonID, in model.PersonUpdateInput) (model.Person, []model.PersonAccount, error) {
	if err := personID.Validate(); err != nil {
		return model.Person{}, nil, err
	}
	if in.DisplayName == nil && in.Note == nil {
		return model.Person{}, nil, errors.ErrInvalidArgument.New("At least one of displayName or note is required")
	}
	updates := map[string]any{}
	if in.DisplayName != nil {
		name := strings.TrimSpace(*in.DisplayName)
		if !utf8.ValidString(name) || strings.ContainsRune(name, 0) {
			return model.Person{}, nil, errors.ErrInvalidArgument.New("displayName must be valid UTF-8 without NUL bytes")
		}
		if utf8.RuneCountInString(name) > 128 {
			return model.Person{}, nil, errors.ErrInvalidArgument.New("displayName exceeds maximum length")
		}
		updates["display_name"] = name
	}
	if in.Note != nil {
		if err := model.ValidateIdentityNote(*in.Note); err != nil {
			return model.Person{}, nil, err
		}
		updates["note"] = *in.Note
	}

	var out model.Person
	var accounts []model.PersonAccount
	err := s.writeTx(ctx, func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", personID).First(&out).Error; err != nil {
			return lookupError(err)
		}
		now := sqltype.NormalizeTime(time.Now())
		updates["updated_at"] = now
		if err := tx.Model(&model.Person{}).Where("id = ?", personID).Updates(updates).Error; err != nil {
			return err
		}
		if v, ok := updates["display_name"].(string); ok {
			out.DisplayName = v
		}
		if v, ok := updates["note"].(string); ok {
			out.Note = v
		}
		out.UpdatedAt = now
		return tx.Where("person_id = ?", personID).Order("added_at ASC, identity_uri ASC").Find(&accounts).Error
	})
	if err != nil {
		return model.Person{}, nil, err
	}
	s.dirIndex.refreshGlobalPersons(ctx)
	return out, accounts, nil
}

// DismissPersonPair persistently records that two distinct contact accounts are NOT the same person.
// Returns 409 Conflict if both accounts currently belong to the same Person.
func (s *Store) DismissPersonPair(ctx context.Context, rawURIA, rawURIB, reason, dismissedBy string) (model.PersonLinkExclusion, error) {
	uriA, refA, err := uri.NormalizeIdentityURI(rawURIA)
	if err != nil {
		return model.PersonLinkExclusion{}, errors.ErrInvalidArgument.New(err.Error())
	}
	uriB, refB, err := uri.NormalizeIdentityURI(rawURIB)
	if err != nil {
		return model.PersonLinkExclusion{}, errors.ErrInvalidArgument.New(err.Error())
	}
	if refA.Kind != model.IdentityKindContact || refB.Kind != model.IdentityKindContact {
		return model.PersonLinkExclusion{}, errors.ErrInvalidArgument.New("Only contact identities can be dismissed as non-matching")
	}
	if uriA == uriB {
		return model.PersonLinkExclusion{}, errors.ErrInvalidArgument.New("Cannot dismiss an account against itself")
	}
	chA, chB := base.ChannelID(refA.ChannelID), base.ChannelID(refB.ChannelID)
	if err := chA.Validate(); err != nil {
		return model.PersonLinkExclusion{}, err
	}
	if err := chB.Validate(); err != nil {
		return model.PersonLinkExclusion{}, err
	}
	var channels []model.Channel
	if err := s.readDB(ctx).Where("id IN ?", []base.ChannelID{chA, chB}).Find(&channels).Error; err != nil {
		return model.PersonLinkExclusion{}, err
	}
	found := make(map[base.ChannelID]bool, len(channels))
	for _, ch := range channels {
		if base.IsLocalAgentChannelType(ch.ChannelType) {
			return model.PersonLinkExclusion{}, errors.ErrInvalidArgument.New("Coding agent channels cannot participate in person exclusions")
		}
		found[ch.ID] = true
	}
	if !found[chA] || !found[chB] {
		return model.PersonLinkExclusion{}, errors.ErrNotFound.New("Unknown channel ID in identity URI")
	}

	if uriA > uriB {
		uriA, uriB = uriB, uriA
	}
	trimmedReason := strings.TrimSpace(reason)
	if !utf8.ValidString(trimmedReason) || strings.ContainsRune(trimmedReason, 0) || utf8.RuneCountInString(trimmedReason) > 200 {
		return model.PersonLinkExclusion{}, errors.ErrInvalidArgument.New("Invalid exclusion reason")
	}
	actor := strings.TrimSpace(dismissedBy)
	if actor == "" {
		actor = model.IdentityNoteSourceHuman
	}

	var out model.PersonLinkExclusion
	err = s.writeTx(ctx, func(tx *gorm.DB) error {
		if err := lockPersonURIsTx(tx, []string{uriA, uriB}); err != nil {
			return err
		}
		var accounts []model.PersonAccount
		if err := tx.Where("identity_uri IN ?", []string{uriA, uriB}).Find(&accounts).Error; err != nil {
			return err
		}
		personIDs := make([]base.PersonID, 0, len(accounts))
		seenPID := make(map[base.PersonID]bool)
		for _, acc := range accounts {
			if !seenPID[acc.PersonID] {
				seenPID[acc.PersonID] = true
				personIDs = append(personIDs, acc.PersonID)
			}
		}
		slices.Sort(personIDs)
		if len(personIDs) > 0 {
			var locked []model.Person
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id IN ?", personIDs).Order("id ASC").Find(&locked).Error; err != nil {
				return err
			}
			accounts = nil
			if err := tx.Where("identity_uri IN ?", []string{uriA, uriB}).Find(&accounts).Error; err != nil {
				return err
			}
		}
		var pidA, pidB base.PersonID
		for _, acc := range accounts {
			if acc.IdentityURI == uriA {
				pidA = acc.PersonID
			}
			if acc.IdentityURI == uriB {
				pidB = acc.PersonID
			}
		}
		if pidA != "" && pidA == pidB {
			return errors.ErrConflict.New("Accounts currently belong to the same person; unlink before dismissing")
		}

		now := sqltype.NormalizeTime(time.Now())
		out = model.PersonLinkExclusion{
			URIA:        uriA,
			URIB:        uriB,
			Reason:      trimmedReason,
			DismissedBy: actor,
			CreatedAt:   now,
		}
		return tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "uri_a"}, {Name: "uri_b"}},
			DoUpdates: clause.AssignmentColumns([]string{"reason", "dismissed_by", "created_at"}),
		}).Create(&out).Error
	})
	if err != nil {
		return model.PersonLinkExclusion{}, err
	}
	s.dirIndex.refreshGlobalPersons(ctx)
	return out, nil
}

// UndoDismissPersonPair removes a persisted "not the same person" exclusion pair.
func (s *Store) UndoDismissPersonPair(ctx context.Context, rawURIA, rawURIB string) error {
	uriA, _, err := uri.NormalizeIdentityURI(rawURIA)
	if err != nil {
		return errors.ErrInvalidArgument.New(err.Error())
	}
	uriB, _, err := uri.NormalizeIdentityURI(rawURIB)
	if err != nil {
		return errors.ErrInvalidArgument.New(err.Error())
	}
	if uriA > uriB {
		uriA, uriB = uriB, uriA
	}
	err = s.writeTx(ctx, func(tx *gorm.DB) error {
		if err := lockPersonURIsTx(tx, []string{uriA, uriB}); err != nil {
			return err
		}
		return tx.Where("uri_a = ? AND uri_b = ?", uriA, uriB).Delete(&model.PersonLinkExclusion{}).Error
	})
	if err == nil {
		s.dirIndex.refreshGlobalPersons(ctx)
	}
	return err
}

// ListPersonLinkExclusions lists persisted exclusion pairs, optionally filtered to pairs involving filterURI.
func (s *Store) ListPersonLinkExclusions(ctx context.Context, filterURI string) ([]model.PersonLinkExclusion, error) {
	q := s.handle.Read().WithContext(ctx).Model(&model.PersonLinkExclusion{})
	if strings.TrimSpace(filterURI) != "" {
		canonical, _, err := uri.NormalizeIdentityURI(filterURI)
		if err != nil {
			return nil, errors.ErrInvalidArgument.New(err.Error())
		}
		q = q.Where("uri_a = ? OR uri_b = ?", canonical, canonical)
	}
	var rows []model.PersonLinkExclusion
	if err := q.Order("created_at DESC, uri_a ASC, uri_b ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	if rows == nil {
		rows = []model.PersonLinkExclusion{}
	}
	return rows, nil
}
