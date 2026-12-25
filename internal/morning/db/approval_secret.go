package db

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func newApprovalSecretRef() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return "asec_" + hex.EncodeToString(b[:])
}

// PutApprovalSecret stores an isolated approval secret payload in morning.db.
func (s *Store) PutApprovalSecret(ctx context.Context, id string, payloadJSON string) error {
	return putApprovalSecretTx(s.writeDB(ctx), id, payloadJSON, time.Now())
}

// GetApprovalSecret retrieves an isolated approval secret payload by reference ID.
func (s *Store) GetApprovalSecret(ctx context.Context, id string) (string, error) {
	var row model.ApprovalSecret
	if err := s.readDB(ctx).Where("id = ?", id).First(&row).Error; err != nil {
		return "", lookupError(err)
	}
	return row.PayloadJSON, nil
}

// DeleteApprovalSecret removes an isolated approval secret payload once no longer needed.
func (s *Store) DeleteApprovalSecret(ctx context.Context, id string) error {
	if id == "" {
		return nil
	}
	return deleteApprovalSecretTx(s.writeDB(ctx), id)
}

func putApprovalSecretTx(tx *gorm.DB, id string, payloadJSON string, now time.Time) error {
	if id == "" {
		return nil
	}
	row := model.ApprovalSecret{
		ID:          id,
		PayloadJSON: payloadJSON,
		CreatedAt:   sqltype.NormalizeTime(now),
	}
	return tx.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "id"}},
		DoUpdates: clause.AssignmentColumns([]string{"payload_json"}),
	}).Create(&row).Error
}

func deleteApprovalSecretTx(tx *gorm.DB, id string) error {
	if id == "" {
		return nil
	}
	return tx.Where("id = ?", id).Delete(&model.ApprovalSecret{}).Error
}

func deleteApprovalSecretsTx(tx *gorm.DB, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	return tx.Where("id IN ?", ids).Delete(&model.ApprovalSecret{}).Error
}

func cloneApprovalSecretTx(tx *gorm.DB, oldID string, now time.Time) (string, error) {
	if oldID == "" {
		return "", nil
	}
	var existing model.ApprovalSecret
	if err := tx.Where("id = ?", oldID).First(&existing).Error; err != nil {
		return "", lookupError(err)
	}
	newID := newApprovalSecretRef()
	if err := putApprovalSecretTx(tx, newID, existing.PayloadJSON, now); err != nil {
		return "", err
	}
	return newID, nil
}
