package model

import (
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
)

// WorkspaceNodeID identifies a virtual folder, document, or logical table independently of its path.
type WorkspaceNodeID string

// NewWorkspaceNodeID allocates a stable node identity.
func NewWorkspaceNodeID() WorkspaceNodeID { return WorkspaceNodeID(id.NewTypeID("node")) }

// Validate checks the node identity's canonical format.
func (v WorkspaceNodeID) Validate() error {
	if !id.ValidTypeID(string(v), "node") {
		return errors.ErrInvalidArgument.New("Invalid node ID")
	}
	return nil
}

// WorkspaceRowID identifies a logical table row independently of its key values.
type WorkspaceRowID string

// NewWorkspaceRowID allocates a stable row identity.
func NewWorkspaceRowID() WorkspaceRowID { return WorkspaceRowID(id.NewTypeID("row")) }

// Validate checks the row identity's canonical format.
func (v WorkspaceRowID) Validate() error {
	if !id.ValidTypeID(string(v), "row") {
		return errors.ErrInvalidArgument.New("Invalid row ID")
	}
	return nil
}

// WorkspaceFieldID identifies a declared top-level field independently of its API key or title.
type WorkspaceFieldID string

// NewWorkspaceFieldID allocates a stable field identity.
func NewWorkspaceFieldID() WorkspaceFieldID { return WorkspaceFieldID(id.NewTypeID("field")) }

// Validate checks the field identity's canonical format.
func (v WorkspaceFieldID) Validate() error {
	if !id.ValidTypeID(string(v), "field") {
		return errors.ErrInvalidArgument.New("Invalid field ID")
	}
	return nil
}

// WorkspaceOptionID identifies an option independently of its name, color and order.
type WorkspaceOptionID string

func NewWorkspaceOptionID() WorkspaceOptionID { return WorkspaceOptionID(id.NewTypeID("opt")) }

func (v WorkspaceOptionID) Validate() error {
	if !id.ValidTypeID(string(v), "opt") {
		return errors.ErrInvalidArgument.New("Invalid option ID")
	}
	return nil
}

// WorkspaceViewID identifies a view independently of its name and layout.
type WorkspaceViewID string

func NewWorkspaceViewID() WorkspaceViewID { return WorkspaceViewID(id.NewTypeID("view")) }

func (v WorkspaceViewID) Validate() error {
	if !id.ValidTypeID(string(v), "view") {
		return errors.ErrInvalidArgument.New("Invalid view ID")
	}
	return nil
}
