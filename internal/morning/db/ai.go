package db

import (
	"context"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// DetachPluginSkill atomically creates a user copy of a plugin Skill and disables the original
// plugin Skill via a Disabled=true overlay row in one write transaction.
func (s *Store) DetachPluginSkill(ctx context.Context, copyRow *model.Skill, originalID base.SkillID, now time.Time) error {
	now = sqltype.NormalizeTime(now)
	return s.writeTx(ctx, func(tx *gorm.DB) error {
		if err := identityWriteError(tx.Create(copyRow).Error); err != nil {
			return err
		}
		overlay := model.Skill{
			ID:        originalID,
			Name:      string(originalID),
			Content:   "",
			Source:    model.SkillSourcePlugin,
			Disabled:  true,
			CreatedAt: now,
			UpdatedAt: now,
		}
		return identityWriteError(tx.Clauses(clause.OnConflict{
			Columns: []clause.Column{{Name: "id"}},
			DoUpdates: clause.Assignments(map[string]any{
				"source":     model.SkillSourcePlugin,
				"disabled":   true,
				"updated_at": now,
			}),
		}).Create(&overlay).Error)
	})
}

// CreateSkill saves the semantic identity and full Skill content; database constraints handle duplicate IDs.
func (s *Store) CreateSkill(ctx context.Context, row *model.Skill) error {
	return identityWriteError(s.writeDB(ctx).Create(row).Error)
}

// Skill looks up a shared Skill by semantic ID.
func (s *Store) Skill(ctx context.Context, id base.SkillID) (model.Skill, error) {
	var r model.Skill
	err := s.readDB(ctx).Where("id = ?", id).First(&r).Error
	return r, lookupError(err)
}

// Skills paginates stably by semantic ID.
func (s *Store) Skills(ctx context.Context, page model.Page) ([]model.Skill, error) {
	limit, err := page.PageSize()
	if err != nil {
		return nil, err
	}
	return database.ReadKeyPage[model.Skill](s.readDB(ctx), "id", page.After, page.Before, limit)
}

// AllSkills returns all persisted Skill and overlay rows in ascending ID order.
func (s *Store) AllSkills(ctx context.Context) ([]model.Skill, error) {
	var rows []model.Skill
	err := s.readDB(ctx).Order("id ASC").Find(&rows).Error
	return rows, err
}

// DeleteSkillsByPrefix deletes persisted Skill overlay rows matching source and an exact ID prefix.
func (s *Store) DeleteSkillsByPrefix(ctx context.Context, source, prefix string) error {
	return deleteSkillsByPrefixTx(s.writeDB(ctx), source, prefix)
}

func deleteSkillsByPrefixTx(tx *gorm.DB, source, prefix string) error {
	if source == "" || prefix == "" {
		return nil
	}
	return tx.Where("source = ? AND substr(id, 1, ?) = ?", source, len(prefix), prefix).Delete(&model.Skill{}).Error
}

// UpdateSkill updates specified columns, preserving explicit empty strings.
func (s *Store) UpdateSkill(ctx context.Context, id base.SkillID, fields map[string]any) error {
	r := s.writeDB(ctx).Model(&model.Skill{}).Where("id = ?", id).Updates(fields)
	if err := identityWriteError(r.Error); err != nil {
		return err
	}
	if r.RowsAffected == 0 {
		return errors.ErrNotFound
	}
	return nil
}

// EnsureSkillSource normalizes an existing Skill row's source column without modifying updated_at.
func (s *Store) EnsureSkillSource(ctx context.Context, id base.SkillID, source string) error {
	return identityWriteError(s.writeDB(ctx).Model(&model.Skill{}).Where("id = ? AND source != ?", id, source).UpdateColumn("source", source).Error)
}

// DeleteSkill physically deletes a Skill without affecting content frozen in earlier Runs.
func (s *Store) DeleteSkill(ctx context.Context, id base.SkillID) error {
	r := s.writeDB(ctx).Where("id = ?", id).Delete(&model.Skill{})
	if r.Error != nil {
		return r.Error
	}
	if r.RowsAffected == 0 {
		return errors.ErrNotFound
	}
	return nil
}

// CreateTool saves a configured tool instance.
func (s *Store) CreateTool(ctx context.Context, row *model.Tool) error {
	return identityWriteError(s.writeDB(ctx).Create(row).Error)
}

// Tool looks up a configured instance; built-in tools without configuration are not stored in the table.
func (s *Store) Tool(ctx context.Context, id base.ToolID) (model.Tool, error) {
	var r model.Tool
	err := s.readDB(ctx).Where("id = ?", id).First(&r).Error
	return r, lookupError(err)
}

// Tools paginates stably by semantic ID and returns only persisted instances.
func (s *Store) Tools(ctx context.Context, page model.Page) ([]model.Tool, error) {
	limit, err := page.PageSize()
	if err != nil {
		return nil, err
	}
	return database.ReadKeyPage[model.Tool](s.readDB(ctx), "id", page.After, page.Before, limit)
}

// UpdateTool updates the specified instance columns.
func (s *Store) UpdateTool(ctx context.Context, id base.ToolID, fields map[string]any) error {
	r := s.writeDB(ctx).Model(&model.Tool{}).Where("id = ?", id).Updates(fields)
	if err := identityWriteError(r.Error); err != nil {
		return err
	}
	if r.RowsAffected == 0 {
		return errors.ErrNotFound
	}
	return nil
}

// DeleteTool physically deletes a configured instance without affecting frozen configuration in in-flight Runs.
func (s *Store) DeleteTool(ctx context.Context, id base.ToolID) error {
	r := s.writeDB(ctx).Where("id = ?", id).Delete(&model.Tool{})
	if r.Error != nil {
		return r.Error
	}
	if r.RowsAffected == 0 {
		return errors.ErrNotFound
	}
	return nil
}
