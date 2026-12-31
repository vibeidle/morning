package model

import (
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
)

// LibraryBacklinksInput selects one Library node, table row, or managed file for incoming backlink lookup.
type LibraryBacklinksInput struct {
	TargetKind  string
	TargetID    string
	TargetRowID base.LibraryRowID
	Limit       int
	After       string
}

// LibraryBacklinkItem describes one deduplicated incoming Library reference.
type LibraryBacklinkItem struct {
	SourceKind      string             `json:"sourceKind"`
	SourceNodeID    base.LibraryNodeID `json:"sourceNodeID"`
	SourcePath      string             `json:"sourcePath"`
	SourceTitle     string             `json:"sourceTitle"`
	SourceRowID     base.LibraryRowID  `json:"sourceRowID,omitempty"`
	SourceRowTitle  string             `json:"sourceRowTitle,omitempty"`
	SourceFieldName string             `json:"sourceFieldName,omitempty"`
	ReferenceKind   string             `json:"referenceKind"`
	Excerpt         string             `json:"excerpt"`
	UpdatedAt       time.Time          `json:"updatedAt"`
}

// LibraryBacklinksPage holds one stably paginated page of incoming Library references.
type LibraryBacklinksPage struct {
	Items     []LibraryBacklinkItem `json:"items"`
	Total     int                   `json:"total"`
	HasMore   bool                  `json:"hasMore"`
	NextAfter string                `json:"nextAfter,omitempty"`
}
