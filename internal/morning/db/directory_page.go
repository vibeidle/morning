package db

import (
	"slices"

	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
)

// readDirectoryPage orders by source sort key and identity with deterministic binary collation.
func readDirectoryPage[T any](q *gorm.DB, column, after, before string, limit int) ([]T, error) {
	collation := " COLLATE BINARY"
	if q.Dialector.Name() == "postgres" {
		collation = " COLLATE \"C\""
	}
	sortCol, idCol := "sort_name"+collation, column+collation
	token, op := after, ">"
	if before != "" {
		token, op = before, "<"
	}
	if token != "" && token != database.KeyPageEnd {
		sort, id, err := model.ParseDirectoryPosition(token)
		if err != nil {
			return nil, err
		}
		q = q.Where("("+sortCol+", "+idCol+") "+op+" (?, ?)", sort, id)
		if q.Dialector.Name() == "postgres" {
			q = q.Where("left(sort_name, 256) COLLATE \"C\" "+op+"= left(?, 256) COLLATE \"C\"", sort)
		} else {
			q = q.Where(sortCol+op+"= ?", sort)
		}
	}
	direction := " ASC"
	if before != "" {
		direction = " DESC"
	}
	rows := []T{}
	if q.Dialector.Name() == "postgres" {
		q = q.Order("left(sort_name, 256) COLLATE \"C\"" + direction)
	}
	err := q.Order(sortCol + direction + ", " + idCol + direction).Limit(limit).Find(&rows).Error
	if before != "" {
		slices.Reverse(rows)
	}
	return rows, err
}
