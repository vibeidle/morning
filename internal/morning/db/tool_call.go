package db

import (
	"context"
	stderrors "errors"
	"time"

	"gorm.io/gorm"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
)

// ToolCallBoundary returns the minimum UUIDv7 call ID for a millisecond, for primary-key range queries.
func ToolCallBoundary(at time.Time) string {
	var value [16]byte
	millis := uint64(max(0, at.UnixMilli()))
	for index := 5; index >= 0; index-- {
		value[index] = byte(millis)
		millis >>= 8
	}
	value[6], value[8] = 0x70, 0x80
	return "call_" + id.Encode128(value)
}

// InsertToolCall performs only the initial INSERT; callers decide whether a unique-key conflict rejects the request.
func (store *Store) InsertToolCall(ctx context.Context, row *model.ToolCall) error {
	err := store.handle.Write().WithContext(ctx).Create(row).Error
	if stderrors.Is(err, gorm.ErrDuplicatedKey) || isDuplicateKeyError(err) {
		return errors.ErrConflict
	}
	return err
}

// FinishToolCall replaces all non-primary-key fields, including zero values; it never adds an INSERT.
func (store *Store) FinishToolCall(ctx context.Context, row model.ToolCall) error {
	result := store.handle.Write().WithContext(ctx).Model(&model.ToolCall{}).Where("id = ?", row.ID).Select("*").Omit("id").Updates(row)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return errors.ErrNotFound
	}
	return nil
}

// InterruptToolCalls must run synchronously before this process starts new calls.
func (store *Store) InterruptToolCalls(ctx context.Context) error {
	return store.handle.Write().WithContext(ctx).Model(&model.ToolCall{}).Where("status = ?", "running").Updates(map[string]any{"status": "failed", "error_code": errors.Describe(errors.ErrUpstream).Code, "error": "Interrupted by restart; the native outcome is unknown.", "finished_at": time.Now()}).Error
}

// CleanToolCalls performs two primary-key deletions for retention days and total count, preserving still-running rows.
func (store *Store) CleanToolCalls(ctx context.Context, now time.Time, days, count int) error {
	first := store.handle.Write().WithContext(ctx).Where("id < ? AND status <> ?", ToolCallBoundary(now.AddDate(0, 0, -days)), "running").Delete(&model.ToolCall{}).Error
	second := store.handle.Write().WithContext(ctx).Exec("DELETE FROM tool_calls WHERE id <= (SELECT id FROM tool_calls ORDER BY id DESC LIMIT 1 OFFSET ?) AND status <> 'running'", count).Error
	return errors.Join(first, second)
}

// ToolCall returns one sensitive call log; the consumer authorizes access.
func (store *Store) ToolCall(ctx context.Context, key base.ToolCallID) (model.ToolCall, error) {
	var row model.ToolCall
	err := store.handle.Read().WithContext(ctx).Where("id = ?", key).First(&row).Error
	return row, lookupError(err)
}

// ToolCalls always paginates in ascending primary-key order; filtering does not remove cursor bounds.
func (store *Store) ToolCalls(ctx context.Context, filter model.ToolCallFilter, page model.Page) ([]model.ToolCall, error) {
	limit, err := page.PageSize()
	if err != nil {
		return nil, err
	}
	query := store.handle.Read().WithContext(ctx).Model(&model.ToolCall{})

	if filter.ChannelIDs != nil {
		query = query.Where("channel_id IN ?", filter.ChannelIDs)
	}
	for _, field := range []struct{ name, value string }{{"channel_id", filter.ChannelID}, {"name", filter.Name}, {"status", filter.Status}, {"caller_kind", filter.CallerKind}, {"caller_id", filter.CallerID}} {
		if field.value != "" {
			query = query.Where(field.name+" = ?", field.value)
		}
	}
	if !filter.Start.IsZero() {
		query = query.Where("id >= ?", ToolCallBoundary(filter.Start))
	}
	if !filter.End.IsZero() {
		query = query.Where("id < ?", ToolCallBoundary(filter.End))
	}
	return database.ReadKeyPage[model.ToolCall](query, "id", page.After, page.Before, limit)
}
