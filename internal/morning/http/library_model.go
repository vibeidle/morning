package http

import (
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
)

// LibraryBindingDTO describes the library HTTP contract.
type LibraryBindingDTO struct {
	// NodeID is the accepted target identity.
	NodeID string `json:"nodeID"`
	// AdmissionPath records where it was accepted.
	AdmissionPath string `json:"admissionPath"`
	// RowID optionally binds a row within the table.
	RowID string `json:"rowID,omitempty"`
}

// LibraryTargetReq describes the library HTTP contract.
type LibraryTargetReq struct {
	// Path selects a current virtual node.
	Path string `json:"path,omitempty"`
	// Ref uses stable identity and cannot retarget a recreated path.
	Ref *LibraryBindingDTO `json:"ref,omitempty"`
}

// LibraryFileWriteReq describes the library HTTP contract.
type LibraryFileWriteReq struct {
	// RequestID identifies the whole save.
	RequestID string `json:"requestID"`
	// Path selects the destination when Ref is absent.
	Path string `json:"path,omitempty"`
	// Ref binds an accepted existing identity.
	Ref *LibraryBindingDTO `json:"ref,omitempty"`
	// Content is complete UTF-8 Markdown or DashboardSpec JSON.
	Content string `json:"content"`
	// Kind optionally selects document (default) or dashboard.
	Kind string `json:"kind,omitempty" enums:"document,dashboard"`
	// IfMatch is required for an existing document or dashboard.
	IfMatch string `json:"ifMatch,omitempty"`
	// IfNoneMatch must be * for creation.
	IfNoneMatch string `json:"ifNoneMatch,omitempty"`
}

// LibraryMoveReq describes the library HTTP contract.
type LibraryMoveReq struct {
	// RequestID identifies the move.
	RequestID string `json:"requestID"`
	// Path selects the current node when Ref is absent.
	Path string `json:"path,omitempty"`
	// Ref binds an accepted identity.
	Ref *LibraryBindingDTO `json:"ref,omitempty"`
	// IfMatch guards the current node.
	IfMatch string `json:"ifMatch"`
	// Destination must be absent beneath an existing directory.
	Destination string `json:"destination"`
	// ExpectedPath is the canonical absolute source path shown at confirmation. Requires ref and destinationParentID.
	ExpectedPath *string `json:"expectedPath,omitempty"`
	// DestinationParentID is the selected existing directory at dirname(destination), not a directory version.
	DestinationParentID *string `json:"destinationParentID,omitempty"`
}

func libraryinLibraryTarget(v LibraryTargetReq) model.LibraryTarget {
	out := model.LibraryTarget{Path: v.Path}
	if v.Ref != nil {
		out.Ref = new(libraryinLibraryBinding(*v.Ref))
	}
	return out
}

func libraryinLibraryBinding(v LibraryBindingDTO) model.LibraryBinding {
	out := model.LibraryBinding{}
	out.NodeID = base.LibraryNodeID(v.NodeID)
	out.AdmissionPath = v.AdmissionPath
	out.RowID = base.LibraryRowID(v.RowID)
	return out
}

func libraryinLibraryFileWrite(v LibraryFileWriteReq) model.LibraryFileWrite {
	out := model.LibraryFileWrite{}
	out.RequestID = v.RequestID
	out.Path = v.Path
	if v.Ref != nil {
		value := libraryinLibraryBinding(*v.Ref)
		out.Ref = &value
	}
	out.Content = v.Content
	out.Kind = v.Kind
	out.IfMatch = v.IfMatch
	out.IfNoneMatch = v.IfNoneMatch
	return out
}

func libraryinLibraryMove(v LibraryMoveReq) model.LibraryMove {
	out := model.LibraryMove{}
	out.RequestID = v.RequestID
	out.Path = v.Path
	if v.Ref != nil {
		value := libraryinLibraryBinding(*v.Ref)
		out.Ref = &value
	}
	out.IfMatch = v.IfMatch
	out.Destination = v.Destination
	out.ExpectedPath = v.ExpectedPath
	if v.DestinationParentID != nil {
		out.DestinationParentID = new(base.LibraryNodeID(*v.DestinationParentID))
	}
	return out
}
