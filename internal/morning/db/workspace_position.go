package db

import (
	"math"

	"gorm.io/gorm"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
)

// RowPositions reserves a gap under the caller's write lock. Renumbering never touches row identity, revision or audit time.
func (w *WorkspaceTx) RowPositions(table base.WorkspaceNodeID, anchor base.WorkspaceRowID, before bool, count int) ([]int64, error) {
	const gap int64 = 1 << 20
	neighbor := func(where string, args []any, order string) (*int64, error) {
		var positions []int64
		err := w.tx.Model(&model.WorkspaceRow{}).Where("table_id = ?", table).Where(where, args...).Order(order).Limit(1).Pluck("position", &positions).Error
		if err != nil || len(positions) == 0 {
			return nil, err
		}
		return &positions[0], nil
	}
	for range 2 {
		var left, right *int64
		var err error
		if anchor == "" {
			left, err = neighbor("", nil, "position DESC,id DESC")
		} else {
			row, found, e := w.Row(table, anchor)
			if e != nil {
				return nil, e
			}
			if !found {
				return nil, model.WorkspaceFailure("not_found", "Position anchor is missing from this table")
			}
			if before {
				right = &row.Position
				left, err = neighbor("position < ?", []any{row.Position}, "position DESC,id DESC")
			} else {
				left = &row.Position
				right, err = neighbor("position > ?", []any{row.Position}, "position,id")
			}
		}
		if err != nil {
			return nil, err
		}
		step, first := gap, gap
		switch {
		case left != nil && right != nil:
			step = int64((uint64(*right) - uint64(*left)) / uint64(count+1))
			first = *left + step
		case left != nil:
			if *left > math.MaxInt64-gap*int64(count) {
				step = 0
			}
			first = *left + step
		case right != nil:
			if *right < math.MinInt64+gap*int64(count) {
				step = 0
			}
			first = *right - step*int64(count)
		}
		if step > 0 {
			positions := make([]int64, count)
			for index := range positions {
				positions[index] = first + int64(index)*step
			}
			return positions, nil
		}
		if err := w.tx.Exec(`WITH ordered AS (SELECT id, ROW_NUMBER() OVER (ORDER BY position,id) * ? AS pos FROM workspace_rows WHERE table_id = ?) UPDATE workspace_rows SET position = ordered.pos FROM ordered WHERE workspace_rows.id = ordered.id`, gap, table).Error; err != nil {
			return nil, err
		}
		if err := w.tx.Model(&model.WorkspaceDefinition{}).Where("node_id = ?", table).UpdateColumn("order_revision", gorm.Expr("order_revision + 1")).Error; err != nil {
			return nil, err
		}
	}
	return nil, model.WorkspaceFailure("limit_exceeded", "No representable manual positions remain")
}
