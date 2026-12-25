package model

import base "github.com/vibeidle/morning/internal/base/model"

// WorkspaceMember is a rebuildable scalar-array membership access path, never authoritative data.
type WorkspaceMember struct {
	// TableID scopes membership to the logical table.
	TableID     base.WorkspaceNodeID  `json:"tableID" gorm:"column:table_id;type:text;primaryKey;not null"`
	FieldID     base.WorkspaceFieldID `json:"fieldID" gorm:"column:field_id;type:text;primaryKey;not null"`
	ValueDigest string                `json:"valueDigest" gorm:"column:value_digest;type:text;primaryKey;not null"`
	// RowID deduplicates repeated elements and supports outgoing cleanup.
	RowID base.WorkspaceRowID `json:"rowID" gorm:"column:row_id;type:text;primaryKey;not null;index:idx_workspace_member_row"`
}

// TableName fixes the shared membership table.
func (WorkspaceMember) TableName() string { return "workspace_members" }
