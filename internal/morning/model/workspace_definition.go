package model

import (
	"fmt"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// WorkspaceDefinition stores one logical table's definition, independently of row values.
type WorkspaceDefinition struct {
	// NodeID is the table identity.
	NodeID base.WorkspaceNodeID `json:"nodeID" gorm:"column:node_id;type:text;primaryKey;not null"`
	// Definition contains only the field-ID-bound table definition.
	Definition      sqltype.JSON `json:"definition" gorm:"column:definition;type:json;not null"`
	Revision        int64        `json:"revision" gorm:"column:revision;type:bigint;not null"`
	OptionsRevision int64        `json:"optionsRevision" gorm:"column:options_revision;type:bigint;not null;default:0"`
	OrderRevision   int64        `json:"orderRevision" gorm:"column:order_revision;type:bigint;not null"`
}

// TableName fixes the definition table.
func (WorkspaceDefinition) TableName() string { return "workspace_definitions" }

func (d WorkspaceDefinition) ETag() string { return fmt.Sprintf("%s-d%d", d.NodeID, d.Revision) }

type WorkspaceTableView struct {
	ID            base.WorkspaceViewID `json:"id" gorm:"column:id;type:text;primaryKey;not null"`
	TableID       base.WorkspaceNodeID `json:"tableID" gorm:"column:table_id;type:text;not null;uniqueIndex:ux_workspace_view_name,priority:1;uniqueIndex:ux_workspace_default,where:is_default"`
	Name          string               `json:"name" gorm:"column:name;type:text;not null"`
	NameDigest    string               `json:"nameDigest" gorm:"column:name_digest;type:text;not null;uniqueIndex:ux_workspace_view_name,priority:2"`
	LayoutState   sqltype.JSON         `json:"layoutState" gorm:"column:layout_state;type:json;not null"`
	Issues        sqltype.JSON         `json:"issues" gorm:"column:issues;type:json;not null"`
	IsDefault     bool                 `json:"isDefault" gorm:"column:is_default;type:boolean;not null"`
	Revision      int64                `json:"revision" gorm:"column:revision;type:bigint;not null"`
	QueryRevision int64                `json:"queryRevision" gorm:"column:query_revision;type:bigint;not null;default:1"`
}

func (WorkspaceTableView) TableName() string { return "workspace_views" }

func (view WorkspaceTableView) ETag() string { return fmt.Sprintf("%s-v%d", view.ID, view.Revision) }

func (view WorkspaceTableView) QueryTag() string {
	rev := view.QueryRevision
	if rev <= 0 {
		rev = 1
	}
	return fmt.Sprintf("%s-q%d", view.ID, rev)
}
