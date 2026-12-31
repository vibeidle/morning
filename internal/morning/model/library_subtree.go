package model

import base "github.com/vibeidle/morning/internal/base/model"

type LibrarySubtreeDelete struct {
	NodeID       base.LibraryNodeID
	ExpectedPath string
	IfMatch      string
	Preview      bool
}

type LibrarySubtreePreview struct {
	NodeID  base.LibraryNodeID
	Path    string
	ETag    string
	Count   int
	Samples []LibrarySubtreeSample
	Blocker *LibrarySubtreeReference
}

type LibrarySubtreeSample struct {
	Name string
	Kind string
}

type LibrarySubtreeReference struct {
	TargetName   string             `json:"targetName"`
	TargetKind   string             `json:"targetKind"`
	SourceNodeID base.LibraryNodeID `json:"sourceNodeID"`
	SourcePath   string             `json:"sourcePath"`
	FieldName    string             `json:"fieldName"`
}
