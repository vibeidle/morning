package model

import (
	"strings"

	base "github.com/vibeidle/morning/internal/base/model"
)

// WorkspaceIdentityRef indexes every Library document or table row reference to a canonical Identity URI.
// Table row references set FieldID and RowID; Markdown document references leave both empty.
type WorkspaceIdentityRef struct {
	IdentityURI string                `json:"identityURI" gorm:"column:identity_uri;type:text;primaryKey;not null"`
	NodeID      base.WorkspaceNodeID  `json:"nodeID" gorm:"column:node_id;type:text;primaryKey;not null;index:idx_workspace_identity_ref_node,priority:1;index:idx_workspace_identity_ref_node_field,priority:1"`
	FieldID     base.WorkspaceFieldID `json:"fieldID" gorm:"column:field_id;type:text;primaryKey;not null;index:idx_workspace_identity_ref_field,priority:2;index:idx_workspace_identity_ref_node_field,priority:2"`
	RowID       base.WorkspaceRowID   `json:"rowID" gorm:"column:row_id;type:text;primaryKey;not null;index:idx_workspace_identity_ref_node,priority:2"`
}

// TableName fixes the unified identity backlink index table name.
func (WorkspaceIdentityRef) TableName() string { return "workspace_identity_refs" }

// IdentityReferencePreviewField describes one visible scalar business field projected for an identity reference card.
type IdentityReferencePreviewField struct {
	Name        string `json:"name"`
	Kind        string `json:"kind"`
	Value       any    `json:"value"`
	OptionColor string `json:"optionColor,omitempty"`
}

// IdentityReference is one projected Library document or table row citing an identity.
type IdentityReference struct {
	Kind             string                          `json:"kind"`
	NodeID           base.WorkspaceNodeID            `json:"nodeID"`
	Path             string                          `json:"path"`
	Title            string                          `json:"title"`
	FieldID          base.WorkspaceFieldID           `json:"fieldID,omitempty"`
	FieldName        string                          `json:"fieldName,omitempty"`
	FieldNames       []string                        `json:"fieldNames,omitempty"`
	RowID            base.WorkspaceRowID             `json:"rowID,omitempty"`
	RowTitle         string                          `json:"rowTitle,omitempty"`
	SourceMessageURI string                          `json:"sourceMessageURI,omitempty"`
	PreviewFields    []IdentityReferencePreviewField `json:"previewFields,omitempty"`
	Reference        string                          `json:"reference"`
}

// IdentityRefPosition encodes the stable composite cursor position for one identity reference row.
func IdentityRefPosition(nodeID base.WorkspaceNodeID, fieldID base.WorkspaceFieldID, rowID base.WorkspaceRowID) string {
	return string(nodeID) + "/" + string(fieldID) + "/" + string(rowID)
}

// ParseIdentityRefPosition decodes a composite identity reference cursor key into (nodeID, fieldID, rowID).
func ParseIdentityRefPosition(raw string) (base.WorkspaceNodeID, base.WorkspaceFieldID, base.WorkspaceRowID, bool) {
	parts := strings.Split(raw, "/")
	if len(parts) != 3 {
		return "", "", "", false
	}
	nodeID := base.WorkspaceNodeID(parts[0])
	fieldID := base.WorkspaceFieldID(parts[1])
	rowID := base.WorkspaceRowID(parts[2])
	if nodeID.Validate() != nil {
		return "", "", "", false
	}
	if (fieldID == "") != (rowID == "") {
		return "", "", "", false
	}
	if fieldID != "" && (fieldID.Validate() != nil || rowID.Validate() != nil) {
		return "", "", "", false
	}
	return nodeID, fieldID, rowID, true
}

// ValidIdentityRefPosition reports whether raw is a syntactically valid identity reference cursor key.
func ValidIdentityRefPosition(raw string) bool {
	_, _, _, ok := ParseIdentityRefPosition(raw)
	return ok
}
