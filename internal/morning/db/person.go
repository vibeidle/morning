package db

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// LinkPersonAccounts links two or more canonical non-coding-agent contact identity URIs into a single Person.
// If exactly one existing Person owns some of the accounts, the remaining accounts are merged into that Person.
// Cross-merging accounts that already belong to two or more distinct Persons is rejected with ErrInvalidArgument.
func (s *Store) LinkPersonAccounts(ctx context.Context, rawURIs []string, displayName string) (model.Person, []model.PersonAccount, error) {
	if len(rawURIs) < 2 {
		return model.Person{}, nil, errors.ErrInvalidArgument.New("At least two contact identity URIs are required to link a person")
	}

	seen := make(map[string]bool, len(rawURIs))
	canonicalURIs := make([]string, 0, len(rawURIs))
	chSet := make(map[base.ChannelID]bool, len(rawURIs))
	type parsedAccount struct {
		uri       string
		channelID base.ChannelID
		sourceID  string
	}
	parsed := make([]parsedAccount, 0, len(rawURIs))

	for _, raw := range rawURIs {
		canonical, ref, err := uri.NormalizeIdentityURI(raw)
		if err != nil {
			return model.Person{}, nil, errors.ErrInvalidArgument.New(err.Error())
		}
		if ref.Kind != model.IdentityKindContact {
			return model.Person{}, nil, errors.ErrInvalidArgument.New("Only contact identities can be linked into a person")
		}
		chID := base.ChannelID(ref.ChannelID)
		if err := chID.Validate(); err != nil {
			return model.Person{}, nil, errors.ErrInvalidArgument.New("Invalid channel ID in identity URI")
		}
		if seen[canonical] {
			continue
		}
		seen[canonical] = true
		canonicalURIs = append(canonicalURIs, canonical)
		chSet[chID] = true
		parsed = append(parsed, parsedAccount{
			uri:       canonical,
			channelID: chID,
			sourceID:  ref.SourceID,
		})
	}
	if len(canonicalURIs) < 2 {
		return model.Person{}, nil, errors.ErrInvalidArgument.New("At least two distinct contact identity URIs are required")
	}

	var channels []model.Channel
	chIDs := slices.Collect(maps.Keys(chSet))
	if err := s.readDB(ctx).Where("id IN ?", chIDs).Find(&channels).Error; err != nil {
		return model.Person{}, nil, err
	}
	validCh := make(map[base.ChannelID]bool, len(channels))
	for _, ch := range channels {
		if base.IsLocalAgentChannelType(ch.ChannelType) {
			return model.Person{}, nil, errors.ErrInvalidArgument.New("Coding agent channels cannot be linked into a person")
		}
		validCh[ch.ID] = true
	}
	for _, chID := range chIDs {
		if !validCh[chID] {
			return model.Person{}, nil, errors.ErrInvalidArgument.Newf("Unknown channel ID: %s", chID)
		}
	}

	trimmedName := strings.TrimSpace(displayName)
	var outPerson model.Person
	var outAccounts []model.PersonAccount

	err := s.writeTx(ctx, func(tx *gorm.DB) error {
		if err := lockIdentityChannelsForShareTx(tx, chIDs); err != nil {
			return err
		}
		if err := lockPersonURIsTx(tx, canonicalURIs); err != nil {
			return err
		}
		now := sqltype.NormalizeTime(time.Now())

		var existingAccounts []model.PersonAccount
		if err := tx.Where("identity_uri IN ?", canonicalURIs).Find(&existingAccounts).Error; err != nil {
			return err
		}
		existingByURI := make(map[string]base.PersonID, len(existingAccounts))
		personIDSet := make(map[base.PersonID]bool)
		for _, acc := range existingAccounts {
			existingByURI[acc.IdentityURI] = acc.PersonID
			personIDSet[acc.PersonID] = true
		}
		if len(personIDSet) > 1 {
			return errors.ErrInvalidArgument.New("Accounts already belong to different persons; unlink first before merging")
		}

		var personID base.PersonID
		if len(personIDSet) == 1 {
			for pid := range personIDSet {
				personID = pid
			}
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", personID).First(&outPerson).Error; err != nil {
				if errors.Is(lookupError(err), errors.ErrNotFound) {
					return errors.ErrConflict.New("Target person was modified concurrently; please retry")
				}
				return err
			}
			var recheckedAccounts []model.PersonAccount
			if err := tx.Where("identity_uri IN ?", canonicalURIs).Find(&recheckedAccounts).Error; err != nil {
				return err
			}
			existingByURI = make(map[string]base.PersonID, len(recheckedAccounts))
			recheckedPersonIDs := make(map[base.PersonID]bool)
			for _, acc := range recheckedAccounts {
				existingByURI[acc.IdentityURI] = acc.PersonID
				recheckedPersonIDs[acc.PersonID] = true
			}
			if len(recheckedPersonIDs) > 1 {
				return errors.ErrInvalidArgument.New("Accounts already belong to different persons; unlink first before merging")
			}
			if len(recheckedPersonIDs) != 1 || !recheckedPersonIDs[personID] {
				return errors.ErrConflict.New("Person accounts changed concurrently; please retry")
			}
			updates := map[string]any{"updated_at": now}
			if trimmedName != "" && trimmedName != outPerson.DisplayName {
				updates["display_name"] = trimmedName
				outPerson.DisplayName = trimmedName
			}
			outPerson.UpdatedAt = now
			if err := tx.Model(&model.Person{}).Where("id = ?", personID).Updates(updates).Error; err != nil {
				return err
			}
		} else {
			personID = base.NewPersonID()
			resolvedName := trimmedName
			if resolvedName == "" {
				for _, p := range parsed {
					name, _, err := lookupDirectoryProfileTx(tx, p.channelID, model.IdentityKindContact, p.sourceID)
					if err != nil {
						return err
					}
					if strings.TrimSpace(name) != "" {
						resolvedName = strings.TrimSpace(name)
						break
					}
				}
				if resolvedName == "" {
					resolvedName = parsed[0].sourceID
				}
			}
			outPerson = model.Person{
				ID:          personID,
				DisplayName: resolvedName,
				Note:        "",
				CreatedAt:   now,
				UpdatedAt:   now,
			}
			if err := tx.Create(&outPerson).Error; err != nil {
				if database.Classify(err) == database.Unique {
					return errors.ErrConflict.New("Person record changed concurrently; please retry")
				}
				return err
			}
		}

		toInsert := make([]model.PersonAccount, 0, len(canonicalURIs))
		for _, u := range canonicalURIs {
			if _, ok := existingByURI[u]; ok {
				continue
			}
			toInsert = append(toInsert, model.PersonAccount{
				PersonID:    personID,
				IdentityURI: u,
				AddedAt:     now,
			})
		}
		if len(toInsert) > 0 {
			if err := tx.Create(&toInsert).Error; err != nil {
				if database.Classify(err) == database.Unique {
					return errors.ErrConflict.New("One or more accounts were linked concurrently; please retry")
				}
				return err
			}
		}

		if err := tx.Where("person_id = ?", personID).
			Order("added_at ASC, identity_uri ASC").
			Find(&outAccounts).Error; err != nil {
			return err
		}
		if len(outAccounts) >= 2 {
			memberURIs := make([]string, len(outAccounts))
			for i, acc := range outAccounts {
				memberURIs[i] = acc.IdentityURI
			}
			if err := tx.Where("uri_a IN ? AND uri_b IN ?", memberURIs, memberURIs).Delete(&model.PersonLinkExclusion{}).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return model.Person{}, nil, err
	}
	s.dirIndex.refreshGlobalPersons(ctx)
	return outPerson, outAccounts, nil
}

// UnlinkPersonAccount detaches rawURI from its Person.
// If fewer than 2 accounts remain on that Person, the remaining singleton account link and the Person row are deleted cleanly.
func (s *Store) UnlinkPersonAccount(ctx context.Context, rawURI string) (bool, error) {
	canonical, _, err := uri.NormalizeIdentityURI(rawURI)
	if err != nil {
		return false, errors.ErrInvalidArgument.New(err.Error())
	}

	var deletedPerson bool
	err = s.writeTx(ctx, func(tx *gorm.DB) error {
		if err := lockPersonURIsTx(tx, []string{canonical}); err != nil {
			return err
		}
		var acc model.PersonAccount
		if err := tx.Where("identity_uri = ?", canonical).First(&acc).Error; err != nil {
			return lookupError(err)
		}
		var person model.Person
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", acc.PersonID).First(&person).Error; err != nil {
			return lookupError(err)
		}
		delRes := tx.Delete(&model.PersonAccount{}, "identity_uri = ? AND person_id = ?", canonical, acc.PersonID)
		if delRes.Error != nil {
			return delRes.Error
		}
		if delRes.RowsAffected == 0 {
			return errors.ErrNotFound
		}
		var remaining int64
		if err := tx.Model(&model.PersonAccount{}).Where("person_id = ?", acc.PersonID).Count(&remaining).Error; err != nil {
			return err
		}
		if remaining < 2 {
			if err := tx.Delete(&model.PersonAccount{}, "person_id = ?", acc.PersonID).Error; err != nil {
				return err
			}
			if err := tx.Delete(&model.Person{}, "id = ?", acc.PersonID).Error; err != nil {
				return err
			}
			deletedPerson = true
			return nil
		}
		return tx.Model(&model.Person{}).
			Where("id = ?", acc.PersonID).
			Update("updated_at", sqltype.NormalizeTime(time.Now())).Error
	})
	if err == nil {
		s.dirIndex.refreshGlobalPersons(ctx)
	}
	return deletedPerson, err
}

// PersonByIdentityURI returns the Person and all linked accounts for rawURI, or (nil, nil, nil) if unlinked.
func (s *Store) PersonByIdentityURI(ctx context.Context, rawURI string) (*model.Person, []model.PersonAccount, error) {
	canonical, _, err := uri.NormalizeIdentityURI(rawURI)
	if err != nil {
		return nil, nil, errors.ErrInvalidArgument.New(err.Error())
	}
	var link model.PersonAccount
	err = s.handle.Read().WithContext(ctx).Where("identity_uri = ?", canonical).First(&link).Error
	if err != nil {
		if errors.Is(lookupError(err), errors.ErrNotFound) {
			return nil, nil, nil
		}
		return nil, nil, err
	}
	var person model.Person
	if err := s.handle.Read().WithContext(ctx).Where("id = ?", link.PersonID).First(&person).Error; err != nil {
		if errors.Is(lookupError(err), errors.ErrNotFound) {
			return nil, nil, nil
		}
		return nil, nil, err
	}
	var accounts []model.PersonAccount
	if err := s.handle.Read().WithContext(ctx).
		Where("person_id = ?", person.ID).
		Order("added_at ASC, identity_uri ASC").
		Find(&accounts).Error; err != nil {
		return nil, nil, err
	}
	return &person, accounts, nil
}

// PersonsByIdentityURIs batch-resolves persons and their full account sets for a list of canonical identity URIs.
func (s *Store) PersonsByIdentityURIs(ctx context.Context, rawURIs []string) (map[string]model.Person, map[base.PersonID][]model.PersonAccount, error) {
	personByURI := map[string]model.Person{}
	accountsByPerson := map[base.PersonID][]model.PersonAccount{}
	if len(rawURIs) == 0 {
		return personByURI, accountsByPerson, nil
	}
	canonicalSet := make(map[string]bool, len(rawURIs))
	for _, raw := range rawURIs {
		if canonical, _, err := uri.NormalizeIdentityURI(raw); err == nil {
			canonicalSet[canonical] = true
		}
	}
	if len(canonicalSet) == 0 {
		return personByURI, accountsByPerson, nil
	}

	var matchedLinks []model.PersonAccount
	uris := slices.Collect(maps.Keys(canonicalSet))
	for chunk := range slices.Chunk(uris, 500) {
		var rows []model.PersonAccount
		if err := s.handle.Read().WithContext(ctx).Where("identity_uri IN ?", chunk).Find(&rows).Error; err != nil {
			return nil, nil, err
		}
		matchedLinks = append(matchedLinks, rows...)
	}
	if len(matchedLinks) == 0 {
		return personByURI, accountsByPerson, nil
	}

	personIDSet := map[base.PersonID]bool{}
	for _, l := range matchedLinks {
		personIDSet[l.PersonID] = true
	}
	personIDs := slices.Collect(maps.Keys(personIDSet))

	var persons []model.Person
	if err := s.handle.Read().WithContext(ctx).Where("id IN ?", personIDs).Find(&persons).Error; err != nil {
		return nil, nil, err
	}
	personMap := make(map[base.PersonID]model.Person, len(persons))
	for _, p := range persons {
		personMap[p.ID] = p
	}
	for _, l := range matchedLinks {
		if p, ok := personMap[l.PersonID]; ok {
			personByURI[l.IdentityURI] = p
		}
	}

	var allAccounts []model.PersonAccount
	if err := s.handle.Read().WithContext(ctx).
		Where("person_id IN ?", personIDs).
		Order("person_id ASC, added_at ASC, identity_uri ASC").
		Find(&allAccounts).Error; err != nil {
		return nil, nil, err
	}
	for _, acc := range allAccounts {
		accountsByPerson[acc.PersonID] = append(accountsByPerson[acc.PersonID], acc)
	}
	return personByURI, accountsByPerson, nil
}

// PersonAccountViews enriches PersonAccount rows with live contact/identity display names, avatars, and channel types.
func (s *Store) PersonAccountViews(ctx context.Context, accounts []model.PersonAccount) ([]model.PersonAccountView, error) {
	if len(accounts) == 0 {
		return []model.PersonAccountView{}, nil
	}
	keys := make([]accountProjectionKey, 0, len(accounts))
	validAccounts := make([]model.PersonAccount, 0, len(accounts))
	for _, acc := range accounts {
		canonical, ref, err := uri.NormalizeIdentityURI(acc.IdentityURI)
		if err != nil {
			continue
		}
		keys = append(keys, accountProjectionKey{
			Canonical: canonical,
			ChannelID: base.ChannelID(ref.ChannelID),
			Kind:      ref.Kind,
			SourceID:  ref.SourceID,
		})
		validAccounts = append(validAccounts, acc)
	}
	if len(keys) == 0 {
		return []model.PersonAccountView{}, nil
	}

	var projected []accountProjection
	err := s.readSnapshot(ctx, func(tx *gorm.DB) error {
		var loadErr error
		projected, loadErr = loadAccountProjectionsIn(ctx, tx, keys, accountProjectionLoadOpts{
			IncludeNoteOnly: true,
			NeedChannels:    true,
		})
		return loadErr
	})
	if err != nil {
		return nil, err
	}

	out := make([]model.PersonAccountView, 0, len(projected))
	for i, p := range projected {
		out = append(out, p.toPersonAccountView(validAccounts[i].IdentityURI, validAccounts[i].AddedAt))
	}
	return out, nil
}

// PersonMergeSuggestions computes deterministic cross-channel merge candidates from the in-memory DirectoryIndex,
// excluding already-linked pairs and persisted person_link_exclusions.
func (s *Store) PersonMergeSuggestions(ctx context.Context) ([]model.PersonMergeSuggestion, error) {
	return s.SuggestPersonMergesFiltered(ctx, "", 200)
}
