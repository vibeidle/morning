package model

import base "github.com/vibeidle/morning/internal/base/model"

// LibraryRelation binds a structured reference to identity and restricts target deletion.
type LibraryRelation struct {
	// SourceID is the source node or row identity.
	SourceID string              `json:"sourceID" gorm:"column:source_id;type:text;primaryKey;not null"`
	FieldID  base.LibraryFieldID `json:"fieldID" gorm:"column:field_id;type:text;primaryKey;not null;index:idx_library_relation_field,priority:2"`
	// NodeID is the stable referenced file or table.
	NodeID base.LibraryNodeID `json:"nodeID" gorm:"column:node_id;type:text;primaryKey;not null;index:idx_library_relation_target,priority:1"`
	// RowID additionally identifies a referenced row.
	RowID         base.LibraryRowID  `json:"rowID" gorm:"column:row_id;type:text;primaryKey;not null;index:idx_library_relation_target,priority:2"`
	SourceTableID base.LibraryNodeID `json:"sourceTableID" gorm:"column:source_table_id;type:text;not null;index:idx_library_relation_field,priority:1"`
	// AdmissionPath retains the path used at acceptance.
	AdmissionPath string `json:"admissionPath" gorm:"column:admission_path;type:text;not null"`
}

// TableName fixes the shared relation table.
func (LibraryRelation) TableName() string { return "library_relations" }
