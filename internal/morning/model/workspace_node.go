package model

import (
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// WorkspaceNode stores ordinary virtual hierarchy and Markdown bytes; tables store their rows separately.
type WorkspaceNode struct {
	// ID survives moves and is never reused after deletion.
	ID base.WorkspaceNodeID `json:"id" gorm:"column:id;type:text;primaryKey;not null"`
	// ParentID is empty only for the host root.
	ParentID base.WorkspaceNodeID `json:"parentID" gorm:"column:parent_id;type:text;not null;uniqueIndex:ux_workspace_sibling,priority:1"`
	// Name is case-sensitive within its parent.
	Name string `json:"name" gorm:"column:name;type:text;not null"`
	// NameDigest bounds the physical uniqueness index for arbitrary UTF-8 names.
	NameDigest string `json:"nameDigest" gorm:"column:name_digest;type:text;not null;uniqueIndex:ux_workspace_sibling,priority:2"`
	// Kind is directory, document, table, or dashboard.
	Kind string `json:"kind" gorm:"column:kind;type:text;not null"`
	// Content is exact UTF-8 Markdown for document or DashboardSpec JSON for dashboard, empty for other kinds.
	Content string `json:"content" gorm:"column:content;type:text;not null"`
	// Revision increases on content or direct child membership changes.
	Revision int64 `json:"revision" gorm:"column:revision;type:bigint;not null"`
	// CreatedAt records host time.
	CreatedAt time.Time `json:"createdAt" gorm:"column:created_at;type:time;not null"`
	// UpdatedAt records the last change.
	UpdatedAt time.Time `json:"updatedAt" gorm:"column:updated_at;type:time;not null"`
}

// TableName fixes the physical node table.
func (WorkspaceNode) TableName() string { return "workspace_nodes" }

type WorkspaceNodeMatch struct {
	NodeID    base.WorkspaceNodeID
	ParentID  base.WorkspaceNodeID
	Path      string
	Kind      string
	Name      string
	CreatedAt time.Time
	UpdatedAt time.Time
	SizeBytes *int64
	ItemCount *int64
}

// WorkspaceNodeQuery filters and pages Library node metadata without reading document bodies.
type WorkspaceNodeQuery struct {
	Kind         string
	NameContains string
	Sort         string
	After        base.WorkspaceNodeID
	Limit        int
}

// WorkspaceBinding freezes an accepted target's identity and original path; resolution never falls back to that path.
type WorkspaceBinding struct {
	// NodeID is the accepted target identity.
	NodeID base.WorkspaceNodeID `json:"nodeID"`
	// AdmissionPath records where it was accepted.
	AdmissionPath string `json:"admissionPath"`
	// RowID optionally binds a row within the table.
	RowID base.WorkspaceRowID `json:"rowID,omitempty"`
}

// WorkspaceTarget selects a path or a previously accepted binding, never both.
type WorkspaceTarget struct {
	// Path selects a current virtual node.
	Path string `json:"path,omitempty"`
	// Ref uses stable identity and cannot retarget a recreated path.
	Ref *WorkspaceBinding `json:"ref,omitempty"`
}

// WorkspaceParameterError describes caller mistakes at node-binding admission only.
// Unknown and mixed failures retain their original semantics; runtime failures must not use this mapping.
func WorkspaceParameterError(name, kind string, err error) error {
	failure, ok := err.(*WorkspaceError)
	if !ok || (failure.Code != "invalid_field" && failure.Code != "not_found" && failure.Code != "permission_denied") {
		return err
	}
	return errors.ErrInvalidArgument.Wrap(err, "Parameter "+name+": "+failure.Message+". Use an absolute virtual path or ref to an existing writable "+kind+".")
}

// WorkspaceNodeView presents current paths and identity guards without writing storage.
type WorkspaceNodeView struct {
	// Node is the stored business value; HTTP converts it to a public DTO.
	Node WorkspaceNode
	// Path is the current virtual path.
	Path string
	// ETag guards identity and the displayed representation; omitted for documents/dashboards in directory listings.
	ETag string
	// SizeBytes is the UTF-8 byte length of stored content for document and dashboard nodes.
	SizeBytes *int64
	// ItemCount is the direct child count for directories or row count for tables.
	ItemCount *int64
	// Definition contains table metadata, never row contents.
	Links      []WorkspaceLink
	Refs       *WorkspaceRefs
	Definition *TableRead
}

// WorkspaceLink presents one managed or unresolved Markdown link without changing ordinary text.
type WorkspaceLink struct {
	// Input is the href seen at this boundary.
	Input string `json:"input"`
	// Reference is the stable canonical URI, absent for unresolved paths.
	Reference string `json:"reference,omitempty"`
	// Path is the current target path, absent when broken.
	Path string `json:"path,omitempty"`
	// State is resolved, unresolved or broken.
	State string `json:"state"`
}
