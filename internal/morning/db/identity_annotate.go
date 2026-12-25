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

// LabelMutationDelta records exact committed manual/suppression label changes for zero-window in-memory updates.
type LabelMutationDelta struct {
	Added       map[string][]string // identityURI -> added manual labels (suppressions deleted)
	Removed     map[string][]string // identityURI -> removed manual labels (suppressions added)
	TouchedURIs []string
}

// AnnotateCommitResult bundles the committed details, written URIs, and exact label/directory deltas.
type AnnotateCommitResult struct {
	Result model.IdentityAnnotateResult
	Delta  LabelMutationDelta
}

// AnnotateIdentities executes a full annotate request (note, labels, pin, profile overrides) in a single transaction
// and notifies the in-memory directory index after commit.
func (s *Store) AnnotateIdentities(ctx context.Context, in model.IdentityAnnotateInput) (model.IdentityAnnotateResult, error) {
	committed, err := s.AnnotateIdentitiesRaw(ctx, in)
	if err != nil {
		return model.IdentityAnnotateResult{}, err
	}
	if len(committed.Delta.TouchedURIs) > 0 {
		touched := committed.Delta.TouchedURIs
		s.runAfterUnlock(ctx, func() {
			s.dirIndex.patchIdentities(WithoutTx(context.WithoutCancel(ctx)), touched)
		})
	}
	return committed.Result, nil
}

// AnnotateIdentitiesRaw executes the single-transaction annotate write without notifying DirectoryIndex,
// allowing the service layer to hold Labels.mu across DB commit + in-memory label patch and notify DirectoryIndex after unlock.
func (s *Store) AnnotateIdentitiesRaw(ctx context.Context, in model.IdentityAnnotateInput) (AnnotateCommitResult, error) {
	if len(in.URIs) == 0 {
		return AnnotateCommitResult{}, errors.ErrInvalidArgument.New("At least one identity URI is required")
	}
	if len(in.URIs) > model.MaxIdentityAnnotateBatch {
		return AnnotateCommitResult{}, errors.ErrInvalidArgument.Newf("At most %d identity URIs may be annotated per call", model.MaxIdentityAnnotateBatch)
	}
	if !in.HasEffectiveMutation() {
		return AnnotateCommitResult{}, errors.ErrInvalidArgument.New("At least one of note, addLabels, removeLabels, pinned, or profileOverrides is required")
	}
	scope := strings.TrimSpace(in.Scope)
	if scope == "" {
		scope = model.IdentityAnnotateScopeAccount
	}
	if scope != model.IdentityAnnotateScopeAccount && scope != model.IdentityAnnotateScopeAll {
		return AnnotateCommitResult{}, errors.ErrInvalidArgument.New("scope must be account or all")
	}
	if in.Note != nil {
		if err := model.ValidateIdentityNote(*in.Note); err != nil {
			return AnnotateCommitResult{}, err
		}
	}
	addLabels, err := model.NormalizeIdentityLabels(in.AddLabels)
	if err != nil {
		return AnnotateCommitResult{}, err
	}
	removeLabels, err := model.NormalizeIdentityLabels(in.RemoveLabels)
	if err != nil {
		return AnnotateCommitResult{}, err
	}
	hasOverrides := in.ProfileOverrides != nil && !in.ProfileOverrides.Empty()
	if hasOverrides {
		if _, err := in.ProfileOverrides.Apply(nil); err != nil {
			return AnnotateCommitResult{}, err
		}
	}

	uris := make([]string, 0, len(in.URIs))
	seen := make(map[string]bool, len(in.URIs))
	parsedRefs := make(map[string]uri.IdentityRef, len(in.URIs))
	checkedCh := make(map[base.ChannelID]bool)
	for _, raw := range in.URIs {
		canonical, ref, err := uri.NormalizeIdentityURI(raw)
		if err != nil {
			return AnnotateCommitResult{}, errors.ErrInvalidArgument.New(err.Error())
		}
		chID := base.ChannelID(ref.ChannelID)
		if err := chID.Validate(); err != nil {
			return AnnotateCommitResult{}, err
		}
		if !checkedCh[chID] {
			allowed, err := identityChannelAllowedTx(s.readDB(ctx), chID)
			if err != nil {
				return AnnotateCommitResult{}, err
			}
			if !allowed {
				return AnnotateCommitResult{}, errors.ErrNotFound
			}
			checkedCh[chID] = true
		}
		if !seen[canonical] {
			seen[canonical] = true
			uris = append(uris, canonical)
			parsedRefs[canonical] = ref
		}
	}

	source := strings.TrimSpace(in.Source)
	if source == "" {
		source = model.IdentityNoteSourceHuman
	}

	delta := LabelMutationDelta{
		Added:   make(map[string][]string),
		Removed: make(map[string][]string),
	}
	touchedSet := make(map[string]bool, len(uris)*2)
	writtenURIs := make([]string, 0, len(uris))
	writtenSeen := make(map[string]bool, len(uris))
	addWritten := func(u string) {
		if !writtenSeen[u] {
			writtenSeen[u] = true
			writtenURIs = append(writtenURIs, u)
		}
	}

	var details []model.IdentityDetails
	resolvedTargets := make([]string, 0, len(uris))
	checkedChIDs := make([]base.ChannelID, 0, len(checkedCh))
	for chID := range checkedCh {
		checkedChIDs = append(checkedChIDs, chID)
	}
	err = s.writeTx(ctx, func(tx *gorm.DB) error {
		if err := lockIdentityChannelsForShareTx(tx, checkedChIDs); err != nil {
			return err
		}
		now := sqltype.NormalizeTime(time.Now())

		frozenList, err := resolveFrozenIdentityURIsTx(tx, uris)
		if err != nil {
			return err
		}
		frozenByInput := make(map[string]string, len(uris))
		for i, rawU := range uris {
			u := rawU
			if i < len(frozenList) {
				u = frozenList[i]
			}
			ref := parsedRefs[rawU]
			var row struct {
				IdentityURI string
			}
			if scanErr := tx.Model(&model.Identity{}).Select("identity_uri").
				Where("channel_id = ? AND source_id = ?", base.ChannelID(ref.ChannelID), ref.SourceID).
				Limit(1).Scan(&row).Error; scanErr != nil {
				return scanErr
			}
			if row.IdentityURI != "" {
				u = row.IdentityURI
			}
			frozenByInput[rawU] = u
			resolvedTargets = append(resolvedTargets, u)
		}

		personMembersByTarget := make(map[string][]string, len(resolvedTargets))
		if scope == model.IdentityAnnotateScopeAll {
			if err := lockPersonURIsTx(tx, resolvedTargets); err != nil {
				return err
			}
			var paRows []model.PersonAccount
			if err := tx.Where("identity_uri IN ?", resolvedTargets).Find(&paRows).Error; err != nil {
				return err
			}
			personIDs := make([]base.PersonID, 0, len(paRows))
			seenPID := make(map[base.PersonID]bool, len(paRows))
			for _, pa := range paRows {
				if !seenPID[pa.PersonID] {
					seenPID[pa.PersonID] = true
					personIDs = append(personIDs, pa.PersonID)
				}
			}
			slices.Sort(personIDs)
			if len(personIDs) > 0 {
				var lockedPersons []model.Person
				if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
					Where("id IN ?", personIDs).
					Order("id ASC").
					Find(&lockedPersons).Error; err != nil {
					return err
				}
				lockedPIDSet := make(map[base.PersonID]bool, len(lockedPersons))
				for _, lp := range lockedPersons {
					lockedPIDSet[lp.ID] = true
				}
				var currentTargetLinks []model.PersonAccount
				if err := tx.Where("identity_uri IN ?", resolvedTargets).Find(&currentTargetLinks).Error; err != nil {
					return err
				}
				personByURI := make(map[string]base.PersonID, len(currentTargetLinks))
				activePIDs := make([]base.PersonID, 0, len(lockedPersons))
				seenActive := make(map[base.PersonID]bool, len(lockedPersons))
				for _, pa := range currentTargetLinks {
					if lockedPIDSet[pa.PersonID] {
						personByURI[pa.IdentityURI] = pa.PersonID
						if !seenActive[pa.PersonID] {
							seenActive[pa.PersonID] = true
							activePIDs = append(activePIDs, pa.PersonID)
						}
					}
				}
				if len(activePIDs) > 0 {
					var allMemberRows []model.PersonAccount
					if err := tx.Where("person_id IN ?", activePIDs).
						Order("added_at ASC, identity_uri ASC").
						Find(&allMemberRows).Error; err != nil {
						return err
					}
					membersByPID := make(map[base.PersonID][]string, len(activePIDs))
					for _, m := range allMemberRows {
						membersByPID[m.PersonID] = append(membersByPID[m.PersonID], m.IdentityURI)
					}
					for _, t := range resolvedTargets {
						if pid, ok := personByURI[t]; ok && len(membersByPID[pid]) > 0 {
							personMembersByTarget[t] = membersByPID[pid]
						}
					}
				}
			}
			if hasOverrides {
				for _, t := range resolvedTargets {
					if len(personMembersByTarget[t]) > 1 {
						return errors.ErrInvalidArgument.New("profileOverrides requires an explicit single account URI (scope=account) for multi-account persons")
					}
				}
			}
		}

		if in.Note != nil {
			for _, rawU := range uris {
				ref := parsedRefs[rawU]
				finalU, err := upsertIdentityNoteTx(ctx, tx, rawU, base.ChannelID(ref.ChannelID), ref.Kind, ref.SourceID, *in.Note, source)
				if err != nil {
					return err
				}
				frozenByInput[rawU] = finalU
				touchedSet[finalU] = true
			}
		}

		if in.Pinned != nil {
			if *in.Pinned {
				for _, rawU := range uris {
					ref := parsedRefs[rawU]
					finalU, err := ensureIdentityRowTx(ctx, tx, rawU, base.ChannelID(ref.ChannelID), ref.Kind, ref.SourceID, now)
					if err != nil {
						return err
					}
					if err := tx.Model(&model.Identity{}).Where("identity_uri = ?", finalU).Updates(map[string]any{
						"pinned_at":  &now,
						"updated_at": now,
					}).Error; err != nil {
						return err
					}
					touchedSet[finalU] = true
				}
			} else {
				unpinURIs := make([]string, 0, len(resolvedTargets)*2)
				unpinSeen := make(map[string]bool)
				for _, t := range resolvedTargets {
					targets := []string{t}
					if scope == model.IdentityAnnotateScopeAll && len(personMembersByTarget[t]) > 0 {
						targets = personMembersByTarget[t]
					}
					for _, u := range targets {
						if !unpinSeen[u] {
							unpinSeen[u] = true
							unpinURIs = append(unpinURIs, u)
							touchedSet[u] = true
						}
					}
				}
				for chunk := range slices.Chunk(unpinURIs, 500) {
					if err := tx.Model(&model.Identity{}).Where("identity_uri IN ?", chunk).Updates(map[string]any{
						"pinned_at":  nil,
						"updated_at": now,
					}).Error; err != nil {
						return err
					}
				}
			}
		}

		if hasOverrides {
			for _, rawU := range uris {
				ref := parsedRefs[rawU]
				finalU, err := ensureIdentityRowTx(ctx, tx, rawU, base.ChannelID(ref.ChannelID), ref.Kind, ref.SourceID, now)
				if err != nil {
					return err
				}
				var cur model.Identity
				if err := tx.Where("identity_uri = ?", finalU).First(&cur).Error; err != nil {
					return err
				}
				merged, err := in.ProfileOverrides.Apply(model.DecodeProfileOverrides(cur.ProfileOverrides))
				if err != nil {
					return err
				}
				encoded, err := model.EncodeProfileOverrides(merged)
				if err != nil {
					return err
				}
				if err := tx.Model(&model.Identity{}).Where("identity_uri = ?", finalU).Updates(map[string]any{
					"profile_overrides": encoded,
					"updated_at":        now,
				}).Error; err != nil {
					return err
				}
				touchedSet[finalU] = true
			}
		}

		if len(addLabels) > 0 {
			rows := make([]model.IdentityLabel, 0, len(resolvedTargets)*len(addLabels))
			for _, u := range resolvedTargets {
				addWritten(u)
				touchedSet[u] = true
				delta.Added[u] = append(delta.Added[u], addLabels...)
				for _, l := range addLabels {
					rows = append(rows, model.IdentityLabel{
						IdentityURI: u,
						Label:       l,
						Source:      source,
						CreatedAt:   now,
					})
				}
			}
			for chunk := range slices.Chunk(rows, 200) {
				if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&chunk).Error; err != nil {
					return err
				}
			}
			for chunk := range slices.Chunk(resolvedTargets, 500) {
				if err := tx.Where("identity_uri IN ? AND label IN ?", chunk, addLabels).Delete(&model.IdentityLabelSuppression{}).Error; err != nil {
					return err
				}
			}
		}

		if len(removeLabels) > 0 {
			supRows := make([]model.IdentityLabelSuppression, 0, len(resolvedTargets)*len(removeLabels))
			delURIsSet := make(map[string]bool)
			for _, t := range resolvedTargets {
				if scope == model.IdentityAnnotateScopeAll && len(personMembersByTarget[t]) > 1 {
					members := personMembersByTarget[t]
					manualByURI, err := listIdentityLabelsIn(ctx, tx, members)
					if err != nil {
						return err
					}
					chanByURI, err := listMemberChannelLabelsTx(tx, members)
					if err != nil {
						return err
					}
					for _, l := range removeLabels {
						matchedAny := false
						for _, mURI := range members {
							hasManual := slices.Contains(manualByURI[mURI], l)
							hasChan := slices.Contains(chanByURI[mURI], l)
							if hasManual || hasChan {
								matchedAny = true
								delURIsSet[mURI] = true
								touchedSet[mURI] = true
								delta.Removed[mURI] = append(delta.Removed[mURI], l)
								supRows = append(supRows, model.IdentityLabelSuppression{
									IdentityURI:  mURI,
									Label:        l,
									SuppressedBy: source,
									CreatedAt:    now,
								})
							}
						}
						if !matchedAny {
							delURIsSet[t] = true
							touchedSet[t] = true
							delta.Removed[t] = append(delta.Removed[t], l)
							supRows = append(supRows, model.IdentityLabelSuppression{
								IdentityURI:  t,
								Label:        l,
								SuppressedBy: source,
								CreatedAt:    now,
							})
						}
					}
				} else {
					delURIsSet[t] = true
					touchedSet[t] = true
					delta.Removed[t] = append(delta.Removed[t], removeLabels...)
					for _, l := range removeLabels {
						supRows = append(supRows, model.IdentityLabelSuppression{
							IdentityURI:  t,
							Label:        l,
							SuppressedBy: source,
							CreatedAt:    now,
						})
					}
				}
			}
			delURIs := make([]string, 0, len(delURIsSet))
			for u := range delURIsSet {
				delURIs = append(delURIs, u)
			}
			for chunk := range slices.Chunk(delURIs, 500) {
				if err := tx.Where("identity_uri IN ? AND label IN ?", chunk, removeLabels).Delete(&model.IdentityLabel{}).Error; err != nil {
					return err
				}
			}
			for chunk := range slices.Chunk(supRows, 200) {
				if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&chunk).Error; err != nil {
					return err
				}
			}
		}

		detailsMap, err := identityDetailsIn(ctx, tx, uris)
		if err != nil {
			return err
		}
		details = make([]model.IdentityDetails, 0, len(uris))
		for _, u := range uris {
			if det, ok := detailsMap[u]; ok {
				details = append(details, det)
			}
		}
		return nil
	})
	if err != nil {
		return AnnotateCommitResult{}, err
	}

	delta.TouchedURIs = make([]string, 0, len(touchedSet))
	for u := range touchedSet {
		delta.TouchedURIs = append(delta.TouchedURIs, u)
	}
	slices.Sort(delta.TouchedURIs)

	return AnnotateCommitResult{
		Result: model.IdentityAnnotateResult{
			Details:     details,
			WrittenURIs: writtenURIs,
		},
		Delta: delta,
	}, nil
}

func ensureIdentityRowTx(ctx context.Context, tx *gorm.DB, canonical string, chID base.ChannelID, kind, sourceID string, now time.Time) (string, error) {
	var existing model.Identity
	err := tx.Where("channel_id = ? AND source_id = ?", chID, sourceID).First(&existing).Error
	if err == nil {
		if existing.Kind != kind {
			zerolog.Ctx(ctx).Warn().
				Str("channelID", string(chID)).
				Str("sourceID", sourceID).
				Str("frozenKind", existing.Kind).
				Str("incomingKind", kind).
				Msg("Identity kind mismatch; preserving frozen kind")
		}
		return existing.IdentityURI, nil
	}
	if !errors.Is(lookupError(err), errors.ErrNotFound) {
		return "", err
	}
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
		resolvedKind = dirKind
		resolvedURI = uri.FormatIdentityURI(string(chID), dirKind, sourceID)
	}
	lastName, lastAvatar, err := lookupDirectoryProfileTx(tx, chID, resolvedKind, sourceID)
	if err != nil {
		return "", err
	}
	row := model.Identity{
		IdentityURI: resolvedURI,
		ChannelID:   chID,
		Kind:        resolvedKind,
		SourceID:    sourceID,
		LastName:    lastName,
		LastAvatar:  lastAvatar,
		FirstSeen:   now,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := tx.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "channel_id"}, {Name: "source_id"}},
		DoNothing: true,
	}).Create(&row).Error; err != nil {
		return "", err
	}
	var loaded model.Identity
	if err := tx.Where("channel_id = ? AND source_id = ?", chID, sourceID).First(&loaded).Error; err != nil {
		return "", err
	}
	return loaded.IdentityURI, nil
}

func listMemberChannelLabelsTx(tx *gorm.DB, memberURIs []string) (map[string][]string, error) {
	out := make(map[string][]string, len(memberURIs))
	for _, u := range memberURIs {
		ref, err := uri.ParseIdentityURI(u)
		if err != nil || ref.Kind != model.IdentityKindContact {
			continue
		}
		var c model.Contact
		err = tx.Select("labels").Where("channel_id = ? AND id = ?", base.ChannelID(ref.ChannelID), ref.SourceID).First(&c).Error
		if err != nil {
			if errors.Is(lookupError(err), errors.ErrNotFound) {
				continue
			}
			return nil, err
		}
		if cleaned := model.CleanChannelLabels(c.Labels); len(cleaned) > 0 {
			out[u] = cleaned
		}
	}
	return out, nil
}
