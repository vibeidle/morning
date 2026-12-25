package model

import base "github.com/vibeidle/morning/internal/base/model"

// WorkspaceRelation binds a structured reference to identity and restricts target deletion.
type WorkspaceRelation struct {
	// SourceID is the source node or row identity.
	SourceID string                `json:"sourceID" gorm:"column:source_id;type:text;primaryKey;not null"`
	FieldID  base.WorkspaceFieldID `json:"fieldID" gorm:"column:field_id;type:text;primaryKey;not null;index:idx_workspace_relation_field,priority:2"`
	// NodeID is the stable referenced file or table.
	NodeID base.WorkspaceNodeID `json:"nodeID" gorm:"column:node_id;type:text;primaryKey;not null;index:idx_workspace_relation_target,priority:1"`
	// RowID additionally identifies a referenced row.
	RowID         base.WorkspaceRowID  `json:"rowID" gorm:"column:row_id;type:text;primaryKey;not null;index:idx_workspace_relation_target,priority:2"`
	SourceTableID base.WorkspaceNodeID `json:"sourceTableID" gorm:"column:source_table_id;type:text;not null;index:idx_workspace_relation_field,priority:1"`
	// AdmissionPath retains the path used at acceptance.
	AdmissionPath string `json:"admissionPath" gorm:"column:admission_path;type:text;not null"`
}

// TableName fixes the shared relation table.
func (WorkspaceRelation) TableName() string { return "workspace_relations" }
