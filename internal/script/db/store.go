// Package db persists script receipts in the execution database.
package db

import (
	"context"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/vibeidle/morning/internal/script/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

type Store struct{ handle *database.Handle }

func New(h *database.Handle) *Store                { return &Store{handle: h} }
func (s *Store) Migrate(ctx context.Context) error { return s.handle.AutoMigrate(ctx, &model.Record{}) }
func (s *Store) Save(ctx context.Context, r model.Record) error {
	return s.handle.Write().WithContext(ctx).Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "id"}}, UpdateAll: true}).Create(&r).Error
}

// Receipt checks ownership before returning the root and all nested calls.
func (s *Store) Receipt(ctx context.Context, id, owner string) ([]model.Record, error) {
	row, err := gorm.G[model.Record](s.handle.Read()).Where("id = ? AND owner = ?", id, owner).First(ctx)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, errors.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return gorm.G[model.Record](s.handle.Read()).Where("root_id = ? AND owner = ?", row.RootID, owner).Order("started_at,id").Find(ctx)
}

// RecordsByRoot returns all script call records sharing rootID in chronological order.
func (s *Store) RecordsByRoot(ctx context.Context, rootID string) ([]model.Record, error) {
	if rootID == "" {
		return nil, nil
	}
	return gorm.G[model.Record](s.handle.Read()).Where("root_id = ?", rootID).Order("started_at,id").Find(ctx)
}

// InterruptRunning preserves unknown outcomes after a process interruption; it never reruns calls.
func (s *Store) InterruptRunning(ctx context.Context) error {
	return s.handle.Write().WithContext(ctx).Model(&model.Record{}).Where("status = ?", "running").Updates(map[string]any{"status": "interrupted", "error": "Execution interrupted; inspect original receipt before any retry"}).Error
}
