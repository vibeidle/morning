package model

import base "github.com/vibeidle/morning/internal/base/model"

type WorkspaceSubtreeDelete struct {
	NodeID       base.WorkspaceNodeID
	ExpectedPath string
	IfMatch      string
	Preview      bool
}

type WorkspaceSubtreePreview struct {
	NodeID  base.WorkspaceNodeID
	Path    string
	ETag    string
	Count   int
	Samples []WorkspaceSubtreeSample
	Blocker *WorkspaceSubtreeReference
}

type WorkspaceSubtreeSample struct {
	Name string
	Kind string
}

type WorkspaceSubtreeReference struct {
	TargetName   string               `json:"targetName"`
	TargetKind   string               `json:"targetKind"`
	SourceNodeID base.WorkspaceNodeID `json:"sourceNodeID"`
	SourcePath   string               `json:"sourcePath"`
	FieldName    string               `json:"fieldName"`
}
