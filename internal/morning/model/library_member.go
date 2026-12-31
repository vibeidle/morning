package model

import base "github.com/vibeidle/morning/internal/base/model"

// LibraryMember is a rebuildable scalar-array membership access path, never authoritative data.
type LibraryMember struct {
	// TableID scopes membership to the logical table.
	TableID     base.LibraryNodeID  `json:"tableID" gorm:"column:table_id;type:text;primaryKey;not null"`
	FieldID     base.LibraryFieldID `json:"fieldID" gorm:"column:field_id;type:text;primaryKey;not null"`
	ValueDigest string              `json:"valueDigest" gorm:"column:value_digest;type:text;primaryKey;not null"`
	// RowID deduplicates repeated elements and supports outgoing cleanup.
	RowID base.LibraryRowID `json:"rowID" gorm:"column:row_id;type:text;primaryKey;not null;index:idx_library_member_row"`
}

// TableName fixes the shared membership table.
func (LibraryMember) TableName() string { return "library_members" }
