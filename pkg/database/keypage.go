package database

import (
	"slices"

	"gorm.io/gorm"
)

// KeyPageEnd is an internal last-page position that cannot collide with a valid resource key.
const KeyPageEnd = "\x00"

// ReadKeyPage reads a bidirectional keyset page using a caller-fixed column, always returning ascending order.
// Only program code may specify column; after/before are parsed resource keys, with before=KeyPageEnd selecting the last page.
func ReadKeyPage[T any](q *gorm.DB, column, after, before string, limit int) ([]T, error) {
	rows := []T{}
	if after != "" {
		q = q.Where(column+" > ?", after)
	}
	if before != "" && before != KeyPageEnd {
		q = q.Where(column+" < ?", before)
	}
	order := column + " ASC"
	if before != "" {
		order = column + " DESC"
	}
	err := q.Order(order).Limit(limit).Find(&rows).Error
	if before != "" {
		slices.Reverse(rows)
	}
	return rows, err
}
