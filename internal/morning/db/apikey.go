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

// APIKeyByKey reads a credential by its raw key without caching user or credential status.
func (s *Store) APIKeyByKey(ctx context.Context, key string) (*model.APIKey, error) {
	var row model.APIKey
	if err := s.readDB(ctx).First(&row, "key = ?", key).Error; err != nil {
		return nil, lookupError(err)
	}
	return &row, nil
}

// APIKey reads a credential by ID, independently of list page size.
func (s *Store) APIKey(ctx context.Context, id base.APIKeyID) (*model.APIKey, error) {
	return readAPIKey(s.readDB(ctx), id)
}

func (w *WorkspaceTx) APIKey(ctx context.Context, id base.APIKeyID) (*model.APIKey, error) {
	return readAPIKey(w.tx.WithContext(ctx).Clauses(clause.Locking{Strength: "SHARE"}), id)
}

func readAPIKey(tx *gorm.DB, id base.APIKeyID) (*model.APIKey, error) {
	var row model.APIKey
	if err := tx.First(&row, "id = ?", id).Error; err != nil {
		return nil, lookupError(err)
	}
	return &row, nil
}

// APIKeys filters and paginates by the supplied fields; without filters, it returns instance-wide credentials.
func (s *Store) APIKeys(ctx context.Context, page model.Page, filters map[string]any) ([]*model.APIKey, int64, error) {
	q := s.readDB(ctx).Model(&model.APIKey{})
	for field, value := range filters {
		q = q.Where(map[string]any{field: value})
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	limit, err := page.PageSize()
	if err != nil {
		return nil, 0, err
	}
	rows, err := database.ReadKeyPage[*model.APIKey](q, "id", page.After, page.Before, limit)
	return rows, total, err
}

// CreateAPIKey saves an instance credential.
func (s *Store) CreateAPIKey(ctx context.Context, key *model.APIKey) error {
	return identityWriteError(s.writeDB(ctx).Create(key).Error)
}

// UpdateAPIKeyFields updates only undeleted credentials without using Save to revive old rows.
func (s *Store) UpdateAPIKeyFields(ctx context.Context, id base.APIKeyID, fields map[string]any) error {
	r := s.writeDB(ctx).Model(&model.APIKey{}).Where("id = ?", id).Updates(fields)
	if r.Error != nil {
		return identityWriteError(r.Error)
	}
	if r.RowsAffected == 0 {
		return errors.ErrNotFound
	}
	return nil
}

// DeleteAPIKey physically deletes a credential.
func (s *Store) DeleteAPIKey(ctx context.Context, id base.APIKeyID) error {
	result := s.writeDB(ctx).Where("id = ?", id).Delete(&model.APIKey{})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return errors.ErrNotFound
	}
	return nil
}

// BatchUpdateLastUsedAt refreshes atomically without moving a newer usage time backward.
func (s *Store) BatchUpdateLastUsedAt(ctx context.Context, values map[base.APIKeyID]time.Time) error {
	return s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for id, at := range values {
			if err := tx.Model(&model.APIKey{}).Where("id = ? AND (last_used_at IS NULL OR last_used_at < ?)", id, at).UpdateColumn("last_used_at", at).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// InitializeAPIKey atomically records first startup, retaining the marker after key deletion.
// An environment credential suppresses the generated default on this and future starts.
func (s *Store) InitializeAPIKey(ctx context.Context, key *model.APIKey) (base.APIKeyID, error) {
	var id base.APIKeyID
	err := s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var marker model.Setting
		err := tx.First(&marker, "key = ?", "initialAPIKeyID").Error
		if err == nil {
			id = base.APIKeyID(marker.Value)
			return nil
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if key != nil {
			if err := tx.Create(key).Error; err != nil {
				return identityWriteError(err)
			}
			id = key.ID
		}
		return tx.Create(&model.Setting{Key: "initialAPIKeyID", Value: string(id), UpdatedAt: sqltype.NormalizeTime(time.Now())}).Error
	})
	return id, err
}
