package db

import (
	"context"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// KVEntry reads one entry; a missing key returns ErrNotFound.
func (s *Store) KVEntry(ctx context.Context, scope, key string) (model.KVEntry, error) {
	var row model.KVEntry
	err := s.handle.Read().WithContext(ctx).Where(&model.KVEntry{Scope: scope, Key: key}).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return row, errors.ErrNotFound
	}
	return row, err
}

// KVEntries lists a scope ordered by key, returning at most limit entries.
func (s *Store) KVEntries(ctx context.Context, scope string, limit int) ([]model.KVEntry, error) {
	return s.KVEntriesPage(ctx, scope, model.KVListOptions{Limit: limit})
}

// KVEntriesPage lists a scope ordered by key with optional exact prefix filtering and key cursor pagination.
func (s *Store) KVEntriesPage(ctx context.Context, scope string, opts model.KVListOptions) ([]model.KVEntry, error) {
	rows := []model.KVEntry{}
	q := s.handle.Read().WithContext(ctx).Where(&model.KVEntry{Scope: scope})
	if opts.Prefix != "" {
		if q.Dialector != nil && q.Dialector.Name() == "postgres" {
			q = q.Where(`starts_with("key", ?)`, opts.Prefix)
		} else {
			q = q.Where(`"key" >= ? AND substr("key", 1, ?) = ?`, opts.Prefix, utf8.RuneCountInString(opts.Prefix), opts.Prefix)
		}
	}
	if opts.Cursor != "" {
		q = q.Where(`"key" > ?`, opts.Cursor)
	}
	q = q.Order(clause.OrderByColumn{Column: clause.Column{Name: "key"}})
	if opts.Limit > 0 {
		q = q.Limit(opts.Limit)
	}
	err := q.Find(&rows).Error
	return rows, err
}

func lockKVScope(tx *gorm.DB, scope string) error {
	if tx.Dialector != nil && tx.Dialector.Name() == "postgres" {
		return tx.Exec("SELECT pg_advisory_xact_lock(hashtextextended(?, 0))", "kv_scope:"+scope).Error
	}
	return nil
}

func scopeKVBytes(tx *gorm.DB, scope string) (int64, error) {
	var total int64
	query := `SELECT COALESCE(SUM(LENGTH(CAST("key" AS BLOB)) + LENGTH(CAST("value" AS BLOB))), 0) FROM kv_store WHERE scope = ?`
	if tx.Dialector != nil && tx.Dialector.Name() == "postgres" {
		query = `SELECT COALESCE(SUM(OCTET_LENGTH("key") + OCTET_LENGTH("value")), 0) FROM kv_store WHERE scope = ?`
	}
	if err := tx.Raw(query, scope).Scan(&total).Error; err != nil {
		return 0, err
	}
	return total, nil
}

// PutKV writes value with optimistic concurrency. expected 0 creates the key only when absent; expected n > 0 replaces
// only revision n. A failed condition returns ErrConflict with the current entry, or a zero entry when the key is absent.
func (s *Store) PutKV(ctx context.Context, scope, key, value string, expected int64, now time.Time) (model.KVEntry, error) {
	return s.PutKVWithQuota(ctx, scope, key, value, expected, 0, now)
}

// PutKVWithQuota writes value with optimistic concurrency while enforcing maxScopeBytes when positive.
func (s *Store) PutKVWithQuota(ctx context.Context, scope, key, value string, expected int64, maxScopeBytes int64, now time.Time) (model.KVEntry, error) {
	row := model.KVEntry{Scope: scope, Key: key, Value: value, Revision: expected + 1, UpdatedAt: now}
	var current model.KVEntry
	err := s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if maxScopeBytes > 0 {
			if err := lockKVScope(tx, scope); err != nil {
				return err
			}
			var existing model.KVEntry
			takeErr := tx.Where(&model.KVEntry{Scope: scope, Key: key}).Take(&existing).Error
			if takeErr != nil && !errors.Is(takeErr, gorm.ErrRecordNotFound) {
				return takeErr
			}
			exists := takeErr == nil
			if (expected == 0 && exists) || (expected > 0 && (!exists || existing.Revision != expected)) {
				if exists {
					current = existing
				}
				return errors.ErrConflict.New("The key's revision does not match the expected revision.")
			}
			total, sumErr := scopeKVBytes(tx, scope)
			if sumErr != nil {
				return sumErr
			}
			var oldBytes int64
			if exists {
				oldBytes = int64(len(existing.Key) + len(existing.Value))
			}
			newBytes := int64(len(key) + len(value))
			if total-oldBytes+newBytes > maxScopeBytes {
				return errors.ErrResourceExhausted.New("Scope KV byte quota exceeded.")
			}
		}
		var affected int64
		if expected == 0 {
			result := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&row)
			if result.Error != nil {
				return result.Error
			}
			affected = result.RowsAffected
		} else {
			result := tx.Model(&model.KVEntry{}).Where(&model.KVEntry{Scope: scope, Key: key, Revision: expected}).Updates(map[string]any{"value": value, "revision": expected + 1, "updated_at": now})
			if result.Error != nil {
				return result.Error
			}
			affected = result.RowsAffected
		}
		if affected == 1 {
			return nil
		}
		err := tx.Where(&model.KVEntry{Scope: scope, Key: key}).Take(&current).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		return errors.ErrConflict.New("The key's revision does not match the expected revision.")
	})
	if errors.Is(err, errors.ErrConflict) {
		return current, err
	}
	return row, err
}

// PutKVOverwriteWithQuota unconditionally creates or overwrites key (incrementing revision) while enforcing maxScopeBytes when positive.
func (s *Store) PutKVOverwriteWithQuota(ctx context.Context, scope, key, value string, maxScopeBytes int64, now time.Time) (model.KVEntry, error) {
	var saved model.KVEntry
	err := s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockKVScope(tx, scope); err != nil {
			return err
		}
		var existing model.KVEntry
		takeErr := tx.Where(&model.KVEntry{Scope: scope, Key: key}).Take(&existing).Error
		if takeErr != nil && !errors.Is(takeErr, gorm.ErrRecordNotFound) {
			return takeErr
		}
		exists := takeErr == nil
		if maxScopeBytes > 0 {
			total, sumErr := scopeKVBytes(tx, scope)
			if sumErr != nil {
				return sumErr
			}
			var oldBytes int64
			if exists {
				oldBytes = int64(len(existing.Key) + len(existing.Value))
			}
			newBytes := int64(len(key) + len(value))
			if total-oldBytes+newBytes > maxScopeBytes {
				return errors.ErrResourceExhausted.New("Scope KV byte quota exceeded.")
			}
		}
		if !exists {
			row := model.KVEntry{Scope: scope, Key: key, Value: value, Revision: 1, UpdatedAt: now}
			if err := tx.Create(&row).Error; err != nil {
				return err
			}
			saved = row
			return nil
		}
		nextRev := existing.Revision + 1
		if err := tx.Model(&model.KVEntry{}).
			Where(&model.KVEntry{Scope: scope, Key: key, Revision: existing.Revision}).
			Updates(map[string]any{"value": value, "revision": nextRev, "updated_at": now}).Error; err != nil {
			return err
		}
		saved = model.KVEntry{Scope: scope, Key: key, Value: value, Revision: nextRev, UpdatedAt: now}
		return nil
	})
	return saved, err
}

// PatchKV executes a batch of independent CAS set/delete operations in a single database transaction.
// Individual key conflicts, missing keys, or quota errors fail only that item without rolling back other items.
func (s *Store) PatchKV(ctx context.Context, scope string, ops []model.KVPatchOp, maxScopeBytes int64, now time.Time) ([]model.KVPatchItemResult, error) {
	results := make([]model.KVPatchItemResult, len(ops))
	err := s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var scopeBytes int64
		if maxScopeBytes > 0 {
			if err := lockKVScope(tx, scope); err != nil {
				return err
			}
			var sumErr error
			scopeBytes, sumErr = scopeKVBytes(tx, scope)
			if sumErr != nil {
				return sumErr
			}
		}
		for i, op := range ops {
			var existing model.KVEntry
			takeErr := tx.Where(&model.KVEntry{Scope: scope, Key: op.Key}).Take(&existing).Error
			if takeErr != nil && !errors.Is(takeErr, gorm.ErrRecordNotFound) {
				return takeErr
			}
			exists := takeErr == nil
			if op.Op == "delete" {
				if !exists {
					results[i] = model.KVPatchItemResult{Key: op.Key, OK: false, Error: "Key not found."}
					continue
				}
				if op.ExpectedRevision > 0 && existing.Revision != op.ExpectedRevision {
					cur := existing
					results[i] = model.KVPatchItemResult{
						Key:      op.Key,
						OK:       false,
						Conflict: true,
						Current:  &cur,
						Error:    "The key's revision does not match the expected revision.",
					}
					continue
				}
				delRes := tx.Where(&model.KVEntry{Scope: scope, Key: op.Key, Revision: existing.Revision}).Delete(&model.KVEntry{})
				if delRes.Error != nil {
					return delRes.Error
				}
				if delRes.RowsAffected != 1 {
					cur := existing
					results[i] = model.KVPatchItemResult{
						Key:      op.Key,
						OK:       false,
						Conflict: true,
						Current:  &cur,
						Error:    "The key's revision does not match the expected revision.",
					}
					continue
				}
				if maxScopeBytes > 0 {
					scopeBytes -= int64(len(existing.Key) + len(existing.Value))
				}
				results[i] = model.KVPatchItemResult{Key: op.Key, OK: true, Version: existing.Revision}
				continue
			}

			if (op.ExpectedRevision == 0 && exists) || (op.ExpectedRevision > 0 && (!exists || existing.Revision != op.ExpectedRevision)) {
				res := model.KVPatchItemResult{
					Key:      op.Key,
					OK:       false,
					Conflict: true,
					Error:    "The key's revision does not match the expected revision.",
				}
				if exists {
					cur := existing
					res.Current = &cur
				}
				results[i] = res
				continue
			}
			var oldBytes int64
			if exists {
				oldBytes = int64(len(existing.Key) + len(existing.Value))
			}
			newBytes := int64(len(op.Key) + len(op.Value))
			if maxScopeBytes > 0 && scopeBytes-oldBytes+newBytes > maxScopeBytes {
				results[i] = model.KVPatchItemResult{Key: op.Key, OK: false, Error: "Scope KV byte quota exceeded."}
				continue
			}
			nextRev := op.ExpectedRevision + 1
			var affected int64
			if op.ExpectedRevision == 0 {
				row := model.KVEntry{Scope: scope, Key: op.Key, Value: op.Value, Revision: 1, UpdatedAt: now}
				res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&row)
				if res.Error != nil {
					return res.Error
				}
				affected = res.RowsAffected
			} else {
				res := tx.Model(&model.KVEntry{}).
					Where(&model.KVEntry{Scope: scope, Key: op.Key, Revision: op.ExpectedRevision}).
					Updates(map[string]any{"value": op.Value, "revision": nextRev, "updated_at": now})
				if res.Error != nil {
					return res.Error
				}
				affected = res.RowsAffected
			}
			if affected != 1 {
				var cur model.KVEntry
				curErr := tx.Where(&model.KVEntry{Scope: scope, Key: op.Key}).Take(&cur).Error
				if curErr != nil && !errors.Is(curErr, gorm.ErrRecordNotFound) {
					return curErr
				}
				item := model.KVPatchItemResult{
					Key:      op.Key,
					OK:       false,
					Conflict: true,
					Error:    "The key's revision does not match the expected revision.",
				}
				if curErr == nil {
					item.Current = &cur
				}
				results[i] = item
				continue
			}
			if maxScopeBytes > 0 {
				scopeBytes = scopeBytes - oldBytes + newBytes
			}
			results[i] = model.KVPatchItemResult{Key: op.Key, OK: true, Version: nextRev}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return results, nil
}

// DeleteKV removes a key. expected n > 0 deletes only revision n and returns ErrConflict with the current entry otherwise;
// a missing key returns ErrNotFound. On success it returns the deleted entry.
func (s *Store) DeleteKV(ctx context.Context, scope, key string, expected int64) (model.KVEntry, error) {
	var current model.KVEntry
	err := s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		err := tx.Where(&model.KVEntry{Scope: scope, Key: key}).Take(&current).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return errors.ErrNotFound
		}
		if err != nil {
			return err
		}
		if expected > 0 && current.Revision != expected {
			return errors.ErrConflict.New("The key's revision does not match the expected revision.")
		}
		condition := &model.KVEntry{Scope: scope, Key: key, Revision: current.Revision}
		result := tx.Where(condition).Delete(&model.KVEntry{})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return errors.ErrConflict.New("The key's revision does not match the expected revision.")
		}
		return nil
	})
	return current, err
}

const internalMigrationKVScope = "internal:migration"

func (s *Store) migrationDone(ctx context.Context, key string) (bool, error) {
	entry, err := s.KVEntry(ctx, internalMigrationKVScope, key)
	if errors.Is(err, errors.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return entry.Value == "1", nil
}

func (s *Store) markMigrationDone(ctx context.Context, key string) error {
	now := time.Now().UTC()
	row := model.KVEntry{
		Scope:     internalMigrationKVScope,
		Key:       key,
		Value:     "1",
		Revision:  1,
		UpdatedAt: now,
	}
	return s.handle.Write().WithContext(ctx).
		Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "scope"}, {Name: "key"}},
			DoUpdates: clause.Assignments(map[string]any{"value": "1", "updated_at": now}),
		}).
		Create(&row).Error
}

// DeleteMigrationMarker removes a one-time internal migration guard from kv_store.
func (s *Store) DeleteMigrationMarker(ctx context.Context, key string) error {
	return s.handle.Write().WithContext(ctx).
		Where(&model.KVEntry{Scope: internalMigrationKVScope, Key: key}).
		Delete(&model.KVEntry{}).Error
}
