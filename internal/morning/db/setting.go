package db

import (
	"context"
	stderrors "errors"
	"maps"
	"slices"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// Setting reads a setting without filtering by IsDisabled.
func (s *Store) Setting(ctx context.Context, key string) (*model.Setting, error) {
	var setting model.Setting
	if err := s.readDB(ctx).First(&setting, "key = ?", key).Error; err != nil {
		return nil, errors.Wrap(lookupError(err), "get setting")
	}
	return &setting, nil
}

// SettingValue reads a setting's string value.
func (s *Store) SettingValue(ctx context.Context, key string) (string, error) {
	setting, err := s.Setting(ctx, key)
	if err != nil {
		return "", err
	}
	return setting.Value, nil
}

// SetSetting creates or updates a setting; an empty description preserves the existing one, and updates do not change the disabled flag.
func (s *Store) SetSetting(ctx context.Context, key, value, description string) error {
	return s.writeTx(ctx, func(tx *gorm.DB) error {
		var setting model.Setting
		err := tx.First(&setting, "key = ?", key).Error

		if stderrors.Is(err, gorm.ErrRecordNotFound) {
			setting = model.Setting{
				Key:         key,
				Value:       value,
				Description: description,
				UpdatedAt:   sqltype.NormalizeTime(time.Now()),
			}
			if err := tx.Create(&setting).Error; err != nil {
				return err
			}
			return nil
		}
		if err != nil {
			return errors.Wrap(err, "set setting")
		}

		setting.Value = value
		if description != "" {
			setting.Description = description
		}
		setting.UpdatedAt = sqltype.NormalizeTime(time.Now())
		return tx.Save(&setting).Error
	})
}

// DeleteSetting hard-deletes a setting and succeeds even if it is absent.
func (s *Store) DeleteSetting(ctx context.Context, key string) error {
	return s.writeTx(ctx, func(tx *gorm.DB) error {
		if err := tx.Where("key = ?", key).Delete(&model.Setting{}).Error; err != nil {
			return err
		}
		return (&WorkspaceTx{tx: tx}).DeleteSearchObjects("key = ?", "setting:"+key)
	})
}

// Settings reads all settings without filtering by IsDisabled or specifying an order.
func (s *Store) Settings(ctx context.Context) ([]*model.Setting, error) {
	var settings []*model.Setting
	if err := s.readDB(ctx).Find(&settings).Error; err != nil {
		return nil, errors.Wrap(err, "list settings")
	}
	return settings, nil
}

// SettingValues directly reads current persisted values of specified settings, bypassing process caches.
func (s *Store) SettingValues(ctx context.Context, keys []string) (map[string]string, error) {
	var rows []model.Setting
	if err := s.readDB(ctx).Where("key IN ?", keys).Find(&rows).Error; err != nil {
		return nil, err
	}
	values := make(map[string]string, len(rows))
	for _, row := range rows {
		values[row.Key] = row.Value
	}
	return values, nil
}

// SaveSettings saves settings in one transaction; initialize only fills missing values and never overwrites existing ones.
func (s *Store) SaveSettings(ctx context.Context, values map[string]string, initialize bool) error {
	if len(values) == 0 {
		return nil
	}
	return s.writeTx(ctx, func(tx *gorm.DB) error {
		conflict := clause.OnConflict{Columns: []clause.Column{{Name: "key"}}, DoNothing: initialize}
		if !initialize {
			conflict.DoUpdates = clause.AssignmentColumns([]string{"value", "updated_at"})
		}
		for _, key := range slices.Sorted(maps.Keys(values)) {
			row := model.Setting{Key: key, Value: values[key], UpdatedAt: sqltype.NormalizeTime(time.Now())}
			if err := tx.Clauses(conflict).Create(&row).Error; err != nil {
				return err
			}
		}
		return nil
	})
}
