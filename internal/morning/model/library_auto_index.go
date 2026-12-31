package model

import (
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
)

// LibraryAutoIndex tracks internal auto-managed partial expression indexes (libai_*)
// independently of user-declared TableDefinition.Indexes.
type LibraryAutoIndex struct {
	Name       string              `json:"name" gorm:"column:name;type:text;primaryKey;not null"`
	TableID    base.LibraryNodeID  `json:"tableID" gorm:"column:table_id;type:text;not null;index:idx_library_auto_indexes_table"`
	FieldID    base.LibraryFieldID `json:"fieldID" gorm:"column:field_id;type:text;not null"`
	Priority   int                 `json:"priority" gorm:"column:priority;type:bigint;not null"`
	LastUsedAt time.Time           `json:"lastUsedAt" gorm:"column:last_used_at;type:time;not null;index:idx_library_auto_indexes_lru"`
	CreatedAt  time.Time           `json:"createdAt" gorm:"column:created_at;type:time;not null"`
}

// TableName fixes the auto-index metadata table name.
func (LibraryAutoIndex) TableName() string { return "library_auto_indexes" }
