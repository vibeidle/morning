package db

import (
	"context"

	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// Storages returns storage configuration ordered by ID.
func (s *Store) Storages(ctx context.Context) ([]model.Storage, error) {
	return gorm.G[model.Storage](s.handle.Read()).Order("id").Find(ctx)
}

// Storage reads one storage configuration.
func (s *Store) Storage(ctx context.Context, id string) (model.Storage, error) {
	row, err := gorm.G[model.Storage](s.handle.Read()).Where("id = ?", id).First(ctx)
	return row, lookupError(err)
}

// CreateStorage creates storage configuration, returning a conflict for duplicate IDs.
func (s *Store) CreateStorage(ctx context.Context, row *model.Storage) error {
	return identityWriteError(s.handle.Write().WithContext(ctx).Create(row).Error)
}

// UpdateStorage replaces complete storage configuration, including zero values, while preserving creation time.
func (s *Store) UpdateStorage(ctx context.Context, row *model.Storage) error {
	r := s.handle.Write().WithContext(ctx).Model(row).Where("id = ?", row.ID).Select("type", "name", "public_domain", "config", "source", "config_hash", "updated_at").Updates(row)
	if r.Error != nil {
		return r.Error
	}
	if r.RowsAffected == 0 {
		return errors.ErrNotFound
	}
	return nil
}

// DeleteStorage physically deletes storage configuration; remaining file references return a conflict without deletion.
func (s *Store) DeleteStorage(ctx context.Context, id string) error {
	return s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var files int64
		if err := tx.Model(&model.FileStorage{}).Where("storage_id = ?", id).Count(&files).Error; err != nil {
			return err
		}
		if files > 0 {
			return errors.ErrConflict.New("Storage is referenced by files.")
		}
		r := tx.Where("id = ?", id).Delete(&model.Storage{})
		if r.Error != nil {
			return r.Error
		}
		if r.RowsAffected == 0 {
			return errors.ErrNotFound
		}
		return nil
	})
}

// StorageUsages counts referenced files and total bytes by storage; unreferenced storages are omitted.
func (s *Store) StorageUsages(ctx context.Context) ([]model.StorageUsage, error) {
	var rows []model.StorageUsage
	err := s.handle.Read().WithContext(ctx).
		Table("file_storages").
		Select("file_storages.storage_id, COUNT(DISTINCT file_storages.file_id) AS files, COALESCE(SUM(files.size), 0) AS bytes").
		Joins("LEFT JOIN files ON files.id = file_storages.file_id").
		Group("file_storages.storage_id").
		Scan(&rows).Error
	return rows, err
}

// StorageFileCount returns the number of files referencing the specified storage through file_storages.
func (s *Store) StorageFileCount(ctx context.Context, id string) (int64, error) {
	var n int64
	err := s.handle.Read().WithContext(ctx).Model(&model.FileStorage{}).Where("storage_id = ?", id).Count(&n).Error
	return n, err
}
