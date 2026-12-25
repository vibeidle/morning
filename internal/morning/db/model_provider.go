package db

import (
	"context"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// ModelProviders returns provider configuration ordered by ID without upstream calls.
func (s *Store) ModelProviders(ctx context.Context) ([]model.ModelProvider, error) {
	rows := []model.ModelProvider{}
	err := s.readDB(ctx).Order("id").Find(&rows).Error
	return rows, err
}

// ModelProvider reads an individual provider.
func (s *Store) ModelProvider(ctx context.Context, id string) (model.ModelProvider, error) {
	var row model.ModelProvider
	err := s.readDB(ctx).Where("id = ?", id).First(&row).Error
	return row, lookupError(err)
}

// CreateModelProvider creates a provider, returning a conflict for duplicate IDs.
func (s *Store) CreateModelProvider(ctx context.Context, row *model.ModelProvider) error {
	return identityWriteError(s.writeDB(ctx).Create(row).Error)
}

// UpdateModelProvider updates a validated complete provider while preserving creation time.
func (s *Store) UpdateModelProvider(ctx context.Context, row *model.ModelProvider) error {
	r := s.writeDB(ctx).Model(row).Where("id = ?", row.ID).Select("name", "preset", "protocol", "base_url", "api_key", "compat", "disabled", "weight", "headers", "models", "source", "updated_at").Updates(row)
	if r.Error != nil {
		return r.Error
	}
	if r.RowsAffected == 0 {
		return errors.ErrNotFound
	}
	return nil
}

// DeleteModelProvider physically deletes a provider.
func (s *Store) DeleteModelProvider(ctx context.Context, id string) error {
	r := s.writeDB(ctx).Where("id = ?", id).Delete(&model.ModelProvider{})
	if r.Error != nil {
		return r.Error
	}
	if r.RowsAffected == 0 {
		return errors.ErrNotFound
	}
	return nil
}

// UpdateModelProviderClearingDefault atomically updates a validated provider and clears defaultModelID in one transaction.
func (s *Store) UpdateModelProviderClearingDefault(ctx context.Context, row *model.ModelProvider) error {
	return s.writeTx(ctx, func(tx *gorm.DB) error {
		r := tx.Model(row).Where("id = ?", row.ID).Select("name", "preset", "protocol", "base_url", "api_key", "compat", "disabled", "weight", "headers", "models", "source", "updated_at").Updates(row)
		if r.Error != nil {
			return r.Error
		}
		if r.RowsAffected == 0 {
			return errors.ErrNotFound
		}
		return clearDefaultModelSettingTx(tx)
	})
}

// DeleteModelProviderClearingDefault atomically deletes a provider and clears defaultModelID in one transaction.
func (s *Store) DeleteModelProviderClearingDefault(ctx context.Context, id string) error {
	return s.writeTx(ctx, func(tx *gorm.DB) error {
		r := tx.Where("id = ?", id).Delete(&model.ModelProvider{})
		if r.Error != nil {
			return r.Error
		}
		if r.RowsAffected == 0 {
			return errors.ErrNotFound
		}
		return clearDefaultModelSettingTx(tx)
	})
}

func clearDefaultModelSettingTx(tx *gorm.DB) error {
	row := model.Setting{
		Key:         "defaultModelID",
		Value:       "",
		Description: "Default logical model for new executions",
		UpdatedAt:   sqltype.NormalizeTime(time.Now()),
	}
	return tx.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "key"}},
		DoUpdates: clause.AssignmentColumns([]string{"value", "updated_at"}),
	}).Create(&row).Error
}
