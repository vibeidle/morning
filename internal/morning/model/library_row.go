package model

import (
	"fmt"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// LibraryRow stores one native JSON row, without an implicit document.
type LibraryRow struct {
	// ID is host-assigned.
	ID base.LibraryRowID `json:"id" gorm:"column:id;type:text;primaryKey;not null;index:idx_library_position,priority:3"`
	// TableID owns the row.
	TableID base.LibraryNodeID `json:"tableID" gorm:"column:table_id;type:text;not null;index:idx_library_position,priority:1"`
	// Values retains missing versus null and native arrays and objects.
	Values   sqltype.JSON `json:"values" gorm:"column:values;type:json;not null"`
	Position int64        `json:"-" gorm:"column:position;type:bigint;not null;index:idx_library_position,priority:2"`
	// Revision increases only on value changes.
	Revision int64 `json:"revision" gorm:"column:revision;type:bigint;not null"`
	// CreatedAt is host-recorded creation time.
	CreatedAt time.Time `json:"createdAt" gorm:"column:created_at;type:time;not null"`
	// UpdatedAt is host-recorded last value change.
	UpdatedAt time.Time `json:"updatedAt" gorm:"column:updated_at;type:time;not null"`
	// CreatedBy is the actual initial principal.
	CreatedBy string `json:"createdBy" gorm:"column:created_by;type:text;not null"`
	// UpdatedBy is the actual latest principal.
	UpdatedBy string `json:"updatedBy" gorm:"column:updated_by;type:text;not null"`
}

// TableName fixes the shared row table.
func (LibraryRow) TableName() string { return "library_rows" }

func (r LibraryRow) ETag() string { return fmt.Sprintf("%s-%d", r.ID, r.Revision) }
