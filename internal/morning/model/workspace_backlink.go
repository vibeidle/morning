package model

import (
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
)

// WorkspaceBacklinksInput selects one Library node, table row, or managed file for incoming backlink lookup.
type WorkspaceBacklinksInput struct {
	TargetKind  string
	TargetID    string
	TargetRowID base.WorkspaceRowID
	Limit       int
	After       string
}

// WorkspaceBacklinkItem describes one deduplicated incoming Library reference.
type WorkspaceBacklinkItem struct {
	SourceKind      string               `json:"sourceKind"`
	SourceNodeID    base.WorkspaceNodeID `json:"sourceNodeID"`
	SourcePath      string               `json:"sourcePath"`
	SourceTitle     string               `json:"sourceTitle"`
	SourceRowID     base.WorkspaceRowID  `json:"sourceRowID,omitempty"`
	SourceRowTitle  string               `json:"sourceRowTitle,omitempty"`
	SourceFieldName string               `json:"sourceFieldName,omitempty"`
	ReferenceKind   string               `json:"referenceKind"`
	Excerpt         string               `json:"excerpt"`
	UpdatedAt       time.Time            `json:"updatedAt"`
}

// WorkspaceBacklinksPage holds one stably paginated page of incoming Library references.
type WorkspaceBacklinksPage struct {
	Items     []WorkspaceBacklinkItem `json:"items"`
	Total     int                     `json:"total"`
	HasMore   bool                    `json:"hasMore"`
	NextAfter string                  `json:"nextAfter,omitempty"`
}
