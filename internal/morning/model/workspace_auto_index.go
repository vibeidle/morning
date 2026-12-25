package model

import (
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
)

// WorkspaceAutoIndex tracks internal auto-managed partial expression indexes (wsai_*)
// independently of user-declared TableDefinition.Indexes.
type WorkspaceAutoIndex struct {
	Name       string                `json:"name" gorm:"column:name;type:text;primaryKey;not null"`
	TableID    base.WorkspaceNodeID  `json:"tableID" gorm:"column:table_id;type:text;not null;index:idx_workspace_auto_indexes_table"`
	FieldID    base.WorkspaceFieldID `json:"fieldID" gorm:"column:field_id;type:text;not null"`
	Priority   int                   `json:"priority" gorm:"column:priority;type:bigint;not null"`
	LastUsedAt time.Time             `json:"lastUsedAt" gorm:"column:last_used_at;type:time;not null;index:idx_workspace_auto_indexes_lru"`
	CreatedAt  time.Time             `json:"createdAt" gorm:"column:created_at;type:time;not null"`
}

// TableName fixes the auto-index metadata table name.
func (WorkspaceAutoIndex) TableName() string { return "workspace_auto_indexes" }
