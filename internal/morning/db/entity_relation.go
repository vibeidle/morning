package db

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func resolveFrozenRelationEndpointTx(tx *gorm.DB, rawURI string) (string, error) {
	canonical, ref, err := uri.NormalizeIdentityURI(rawURI)
	if err != nil {
		return "", errors.ErrInvalidArgument.New(err.Error())
	}
	chID := base.ChannelID(ref.ChannelID)
	if err := chID.Validate(); err != nil {
		return "", errors.ErrInvalidArgument.New("Invalid channel ID in identity URI")
	}
	var existing struct {
		IdentityURI string `gorm:"column:identity_uri"`
	}
	if err := tx.Table("identities").
		Select("identity_uri").
		Where("channel_id = ? AND source_id = ?", chID, ref.SourceID).
		Limit(1).
		Scan(&existing).Error; err != nil {
		return "", err
	}
	if existing.IdentityURI != "" {
		return existing.IdentityURI, nil
	}
	return canonical, nil
}

// CreateEntityRelation validates, normalizes direction/labels, rejects same-subject edges (including same-Person accounts),
// and persists one bidirectional entity relation row.
func (s *Store) CreateEntityRelation(ctx context.Context, in model.EntityRelationCreateInput) (model.EntityRelation, error) {
	category := strings.TrimSpace(in.Category)
	if !model.ValidRelationCategory(category) {
		return model.EntityRelation{}, errors.ErrInvalidArgument.New("Invalid relation category")
	}
	if err := model.ValidateRelationNote(in.Note); err != nil {
		return model.EntityRelation{}, err
	}
	createdBy := strings.TrimSpace(in.CreatedBy)
	if createdBy == "" {
		createdBy = model.IdentityNoteSourceHuman
	}
	if createdBy != model.IdentityNoteSourceHuman && createdBy != model.IdentityNoteSourceAI {
		return model.EntityRelation{}, errors.ErrInvalidArgument.New("Invalid createdBy value")
	}

	var forwardLabel, reverseLabel string
	if category == model.RelationCategoryCustom {
		var err error
		forwardLabel, err = model.NormalizeRelationLabel(in.ForwardLabel)
		if err != nil {
			return model.EntityRelation{}, err
		}
		reverseLabel, err = model.NormalizeRelationLabel(in.ReverseLabel)
		if err != nil {
			return model.EntityRelation{}, err
		}
	}

	var created model.EntityRelation
	err := s.writeTx(ctx, func(tx *gorm.DB) error {
		if err := lockIdentityChannelsForShareTx(tx, channelIDsFromIdentityURIs([]string{in.SourceURI, in.TargetURI})); err != nil {
			return err
		}
		srcURI, err := resolveFrozenRelationEndpointTx(tx, in.SourceURI)
		if err != nil {
			return err
		}
		tgtURI, err := resolveFrozenRelationEndpointTx(tx, in.TargetURI)
		if err != nil {
			return err
		}
		if srcURI == tgtURI {
			return errors.ErrInvalidArgument.New("Cannot create a relation between an identity and itself")
		}
		var accounts []model.PersonAccount
		if err := tx.Where("identity_uri IN ?", []string{srcURI, tgtURI}).Find(&accounts).Error; err != nil {
			return err
		}
		if len(accounts) == 2 && accounts[0].PersonID == accounts[1].PersonID {
			return errors.ErrInvalidArgument.New("Cannot create a relation between accounts belonging to the same person")
		}

		fLabel := forwardLabel
		rLabel := reverseLabel
		if model.IsSymmetricRelationCategory(category) {
			if srcURI > tgtURI {
				srcURI, tgtURI = tgtURI, srcURI
			}
			fLabel, rLabel = "", ""
		} else if category == model.RelationCategoryCustom {
			if srcURI > tgtURI {
				srcURI, tgtURI = tgtURI, srcURI
				fLabel, rLabel = rLabel, fLabel
			}
		} else {
			fLabel, rLabel = "", ""
		}

		now := sqltype.NormalizeTime(time.Now())
		row := model.EntityRelation{
			ID:           base.NewRelationID(),
			SourceURI:    srcURI,
			TargetURI:    tgtURI,
			Category:     category,
			ForwardLabel: fLabel,
			ReverseLabel: rLabel,
			Note:         in.Note,
			CreatedBy:    createdBy,
			CreatedAt:    now,
			UpdatedAt:    now,
		}
		if err := tx.Create(&row).Error; err != nil {
			if database.Classify(err) == database.Unique {
				return errors.ErrConflict.New("Entity relation already exists")
			}
			return err
		}
		created = row
		return nil
	})
	return created, err
}

// DeleteEntityRelation deletes one persisted entity relation by ID; returns ErrNotFound if absent.
func (s *Store) DeleteEntityRelation(ctx context.Context, id base.RelationID) error {
	if err := id.Validate(); err != nil {
		return err
	}
	res := s.writeDB(ctx).Where("id = ?", id).Delete(&model.EntityRelation{})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return errors.ErrNotFound
	}
	return nil
}

// EntityRelationsForURIs returns all persisted entity_relations rows touching any URI in uris,
// deduplicated by ID and ordered deterministically by updated_at DESC, id ASC.
func (s *Store) EntityRelationsForURIs(ctx context.Context, uris []string) ([]model.EntityRelation, error) {
	if len(uris) == 0 {
		return nil, nil
	}
	unique := slices.Clone(uris)
	slices.Sort(unique)
	unique = slices.Compact(unique)
	seen := make(map[base.RelationID]bool)
	var out []model.EntityRelation
	for chunk := range slices.Chunk(unique, 200) {
		var rows []model.EntityRelation
		if err := s.handle.Read().WithContext(ctx).
			Where("source_uri IN ? OR target_uri IN ?", chunk, chunk).
			Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, r := range rows {
			if !seen[r.ID] {
				seen[r.ID] = true
				out = append(out, r)
			}
		}
	}
	slices.SortFunc(out, func(a, b model.EntityRelation) int {
		if !a.UpdatedAt.Equal(b.UpdatedAt) {
			if a.UpdatedAt.After(b.UpdatedAt) {
				return -1
			}
			return 1
		}
		return cmp.Compare(string(a.ID), string(b.ID))
	})
	return out, nil
}
