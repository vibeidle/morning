package http

import (
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
)

// WorkspaceBindingDTO describes the workspace HTTP contract.
type WorkspaceBindingDTO struct {
	// NodeID is the accepted target identity.
	NodeID string `json:"nodeID"`
	// AdmissionPath records where it was accepted.
	AdmissionPath string `json:"admissionPath"`
	// RowID optionally binds a row within the table.
	RowID string `json:"rowID,omitempty"`
}

// WorkspaceTargetReq describes the workspace HTTP contract.
type WorkspaceTargetReq struct {
	// Path selects a current virtual node.
	Path string `json:"path,omitempty"`
	// Ref uses stable identity and cannot retarget a recreated path.
	Ref *WorkspaceBindingDTO `json:"ref,omitempty"`
}

// WorkspaceFileWriteReq describes the workspace HTTP contract.
type WorkspaceFileWriteReq struct {
	// RequestID identifies the whole save.
	RequestID string `json:"requestID"`
	// Path selects the destination when Ref is absent.
	Path string `json:"path,omitempty"`
	// Ref binds an accepted existing identity.
	Ref *WorkspaceBindingDTO `json:"ref,omitempty"`
	// Content is complete UTF-8 Markdown or DashboardSpec JSON.
	Content string `json:"content"`
	// Kind optionally selects document (default) or dashboard.
	Kind string `json:"kind,omitempty" enums:"document,dashboard"`
	// IfMatch is required for an existing document or dashboard.
	IfMatch string `json:"ifMatch,omitempty"`
	// IfNoneMatch must be * for creation.
	IfNoneMatch string `json:"ifNoneMatch,omitempty"`
}

// WorkspaceMoveReq describes the workspace HTTP contract.
type WorkspaceMoveReq struct {
	// RequestID identifies the move.
	RequestID string `json:"requestID"`
	// Path selects the current node when Ref is absent.
	Path string `json:"path,omitempty"`
	// Ref binds an accepted identity.
	Ref *WorkspaceBindingDTO `json:"ref,omitempty"`
	// IfMatch guards the current node.
	IfMatch string `json:"ifMatch"`
	// Destination must be absent beneath an existing directory.
	Destination string `json:"destination"`
	// ExpectedPath is the canonical absolute source path shown at confirmation. Requires ref and destinationParentID.
	ExpectedPath *string `json:"expectedPath,omitempty"`
	// DestinationParentID is the selected existing directory at dirname(destination), not a directory version.
	DestinationParentID *string `json:"destinationParentID,omitempty"`
}

func workspaceinWorkspaceTarget(v WorkspaceTargetReq) model.WorkspaceTarget {
	out := model.WorkspaceTarget{Path: v.Path}
	if v.Ref != nil {
		out.Ref = new(workspaceinWorkspaceBinding(*v.Ref))
	}
	return out
}

func workspaceinWorkspaceBinding(v WorkspaceBindingDTO) model.WorkspaceBinding {
	out := model.WorkspaceBinding{}
	out.NodeID = base.WorkspaceNodeID(v.NodeID)
	out.AdmissionPath = v.AdmissionPath
	out.RowID = base.WorkspaceRowID(v.RowID)
	return out
}

func workspaceinWorkspaceFileWrite(v WorkspaceFileWriteReq) model.WorkspaceFileWrite {
	out := model.WorkspaceFileWrite{}
	out.RequestID = v.RequestID
	out.Path = v.Path
	if v.Ref != nil {
		value := workspaceinWorkspaceBinding(*v.Ref)
		out.Ref = &value
	}
	out.Content = v.Content
	out.Kind = v.Kind
	out.IfMatch = v.IfMatch
	out.IfNoneMatch = v.IfNoneMatch
	return out
}

func workspaceinWorkspaceMove(v WorkspaceMoveReq) model.WorkspaceMove {
	out := model.WorkspaceMove{}
	out.RequestID = v.RequestID
	out.Path = v.Path
	if v.Ref != nil {
		value := workspaceinWorkspaceBinding(*v.Ref)
		out.Ref = &value
	}
	out.IfMatch = v.IfMatch
	out.Destination = v.Destination
	out.ExpectedPath = v.ExpectedPath
	if v.DestinationParentID != nil {
		out.DestinationParentID = new(base.WorkspaceNodeID(*v.DestinationParentID))
	}
	return out
}
