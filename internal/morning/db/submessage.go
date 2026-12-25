package db

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"slices"

	"gorm.io/gorm"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// SaveSubmessage replaces an on-demand block and updates the parent message's block count; existing rows with the same ID or position are replaced.
// Projection is idempotent by (message, position), so no history is retained. Delete-before-insert within the transaction requires callers to serialize writes per message.
func (s *Store) SaveSubmessage(ctx context.Context, row model.Submessage) error {
	return s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("session_id = ? AND message_id = ? AND (id = ? OR position = ?)", row.SessionID, row.MessageID, row.ID, row.Position).Delete(&model.Submessage{}).Error; err != nil {
			return err
		}
		if err := tx.Create(&row).Error; err != nil {
			return err
		}
		return syncSubmessageCount(tx, row.SessionID, row.MessageID)
	})
}

// ReplaceSubmessages rebuilds all blocks of a message; projections can be recomputed from entries for execution finalization and startup reconciliation.
func (s *Store) ReplaceSubmessages(ctx context.Context, sessionID, messageID string, rows []model.Submessage) error {
	return s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("session_id = ? AND message_id = ?", sessionID, messageID).Delete(&model.Submessage{}).Error; err != nil {
			return err
		}
		if len(rows) > 0 {
			if err := tx.CreateInBatches(&rows, 500).Error; err != nil {
				return err
			}
		}
		return syncSubmessageCount(tx, sessionID, messageID)
	})
}

// ReplaceSubmessagesStep replaces all blocks of a step with one entry's final projection, preserving other steps.
func (s *Store) ReplaceSubmessagesStep(ctx context.Context, sessionID, messageID, step string, rows []model.Submessage) error {
	return s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("session_id = ? AND message_id = ? AND step = ?", sessionID, messageID, step).Delete(&model.Submessage{}).Error; err != nil {
			return err
		}
		if len(rows) > 0 {
			if err := tx.CreateInBatches(&rows, 500).Error; err != nil {
				return err
			}
		}
		return syncSubmessageCount(tx, sessionID, messageID)
	})
}

// Submessage reads a row by block ID within a message.
func (s *Store) Submessage(ctx context.Context, sessionID, messageID, id string) (model.Submessage, error) {
	row, err := gorm.G[model.Submessage](s.handle.Read()).Where("session_id = ? AND message_id = ? AND id = ?", sessionID, messageID, id).First(ctx)
	return row, lookupError(err)
}

// syncSubmessageCount replaces the parent message's submessage_count with the actual block count.
func syncSubmessageCount(tx *gorm.DB, sessionID, messageID string) error {
	result := tx.Model(&model.ChatMessage{}).Where("session_id = ? AND id = ?", sessionID, messageID).
		Update("submessage_count", gorm.Expr("(SELECT COUNT(*) FROM chat_submessages WHERE session_id = ? AND message_id = ?)", sessionID, messageID))
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return errors.ErrNotFound
	}
	return nil
}

// DeleteMessageSubmessages deletes all on-demand blocks of a message; callers own the transaction and parent message deletion.
func deleteChatMessageSubmessages(tx *gorm.DB, sessionID, messageID string) error {
	return tx.Where("session_id = ? AND message_id = ?", sessionID, messageID).Delete(&model.Submessage{}).Error
}

// SubmessageCount returns the number of on-demand blocks in a message.
func (s *Store) SubmessageCount(ctx context.Context, sessionID, messageID string) (int64, error) {
	var count int64
	err := s.handle.Read().WithContext(ctx).Model(&model.Submessage{}).Where("session_id = ? AND message_id = ?", sessionID, messageID).Count(&count).Error
	return count, err
}

// SubmessageSteps returns steps (entry IDs) seen in a message so startup reconciliation can locate execution records.
func (s *Store) SubmessageSteps(ctx context.Context, sessionID, messageID string) ([]string, error) {
	steps := []string{}
	err := s.handle.Read().WithContext(ctx).Model(&model.Submessage{}).
		Where("session_id = ? AND message_id = ? AND step <> ''", sessionID, messageID).
		Distinct().Order("step").Pluck("step", &steps).Error
	return steps, err
}

// Submessages reads by ascending position; before=END reads backward from the end, then reverses the result.
// The cursor stores version, session, message, and position; only position is compared.
func (s *Store) Submessages(ctx context.Context, q model.SubmessageQuery) (model.SubmessagePage, error) {
	page := model.SubmessagePage{Items: []model.Submessage{}}
	limit := cmp.Or(q.Limit, 100)
	if q.After == "END" || limit < 1 || limit > 500 || q.After != "" && q.Before != "" || !base.ValidKey(q.SessionID) || !base.ValidKey(q.MessageID) {
		return page, errors.ErrInvalidArgument
	}
	token := cmp.Or(q.Before, q.After)
	var anchor submessageCursor
	if token != "" && token != "END" {
		raw, err := base64.RawURLEncoding.DecodeString(token)
		if err != nil || json.Unmarshal(raw, &anchor) != nil || anchor.Version != 1 || anchor.SessionID != q.SessionID || anchor.MessageID != q.MessageID || anchor.Position < 0 {
			return page, errors.ErrInvalidArgument.New("Invalid submessage cursor")
		}
	}
	query := s.handle.Read().WithContext(ctx).Where("session_id = ? AND message_id = ?", q.SessionID, q.MessageID)
	reverse := q.Before != ""
	order := "position ASC"
	if reverse {
		order = "position DESC"
	}
	position, active := anchor.Position, token != "" && token != "END"
	op := ">"
	if reverse {
		op = "<"
	}
	used := 2
	for len(page.Items) < limit {
		size := min(20, limit-len(page.Items))
		batch := make([]model.Submessage, 0, size)
		read := query.Session(&gorm.Session{})
		if active {
			read = read.Where("position "+op+" ?", position)
		}
		if err := read.Order(order).Limit(size).Find(&batch).Error; err != nil {
			return page, err
		}
		if len(batch) == 0 {
			break
		}
		stopped := false
		for _, row := range batch {
			cost := row.Size()
			if len(page.Items) > 0 {
				cost++
			}
			if len(page.Items) > 0 && used+cost > model.MaxPageBytes {
				stopped = true
				break
			}
			used += cost
			page.Items = append(page.Items, row)
			position, active = row.Position, true
			if len(page.Items) >= limit {
				break
			}
		}
		if stopped || len(page.Items) >= limit || len(batch) < size {
			break
		}
	}
	if reverse {
		slices.Reverse(page.Items)
	}
	first, last := anchor.Position, anchor.Position
	hasAnchor := token != "" && token != "END"
	if len(page.Items) > 0 {
		first, last = page.Items[0].Position, page.Items[len(page.Items)-1].Position
	}
	exists := func(op string, position int64) (bool, error) {
		var count int64
		err := query.Session(&gorm.Session{}).Model(&model.Submessage{}).Where("position "+op+" ?", position).Count(&count).Error
		return count > 0, err
	}
	if len(page.Items) > 0 || hasAnchor {
		var err error
		if page.Pagination.HasMoreBefore, err = exists("<", first); err != nil {
			return page, err
		}
		if page.Pagination.HasMoreAfter, err = exists(">", last); err != nil {
			return page, err
		}
	}
	encode := func(position int64) string {
		raw, _ := json.Marshal(submessageCursor{Version: 1, SessionID: q.SessionID, MessageID: q.MessageID, Position: position})
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	if page.Pagination.HasMoreBefore {
		page.Pagination.BeforeCursor = encode(first)
	}
	if page.Pagination.HasMoreAfter {
		page.Pagination.AfterCursor = encode(last)
	}
	return page, nil
}

type submessageCursor struct {
	Version   int    `json:"v"`
	SessionID string `json:"s"`
	MessageID string `json:"m"`
	Position  int64  `json:"position"`
}
