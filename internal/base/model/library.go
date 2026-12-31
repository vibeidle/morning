package model

import (
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
)

// LibraryNodeID identifies a virtual folder, document, or logical table independently of its path.
type LibraryNodeID string

// NewLibraryNodeID allocates a stable node identity.
func NewLibraryNodeID() LibraryNodeID { return LibraryNodeID(id.NewTypeID("node")) }

// Validate checks the node identity's canonical format.
func (v LibraryNodeID) Validate() error {
	if !id.ValidTypeID(string(v), "node") {
		return errors.ErrInvalidArgument.New("Invalid node ID")
	}
	return nil
}

// LibraryRowID identifies a logical table row independently of its key values.
type LibraryRowID string

// NewLibraryRowID allocates a stable row identity.
func NewLibraryRowID() LibraryRowID { return LibraryRowID(id.NewTypeID("row")) }

// Validate checks the row identity's canonical format.
func (v LibraryRowID) Validate() error {
	if !id.ValidTypeID(string(v), "row") {
		return errors.ErrInvalidArgument.New("Invalid row ID")
	}
	return nil
}

// LibraryFieldID identifies a declared top-level field independently of its API key or title.
type LibraryFieldID string

// NewLibraryFieldID allocates a stable field identity.
func NewLibraryFieldID() LibraryFieldID { return LibraryFieldID(id.NewTypeID("field")) }

// Validate checks the field identity's canonical format.
func (v LibraryFieldID) Validate() error {
	if !id.ValidTypeID(string(v), "field") {
		return errors.ErrInvalidArgument.New("Invalid field ID")
	}
	return nil
}

// LibraryOptionID identifies an option independently of its name, color and order.
type LibraryOptionID string

func NewLibraryOptionID() LibraryOptionID { return LibraryOptionID(id.NewTypeID("opt")) }

func (v LibraryOptionID) Validate() error {
	if !id.ValidTypeID(string(v), "opt") {
		return errors.ErrInvalidArgument.New("Invalid option ID")
	}
	return nil
}

// LibraryViewID identifies a view independently of its name and layout.
type LibraryViewID string

func NewLibraryViewID() LibraryViewID { return LibraryViewID(id.NewTypeID("view")) }

func (v LibraryViewID) Validate() error {
	if !id.ValidTypeID(string(v), "view") {
		return errors.ErrInvalidArgument.New("Invalid view ID")
	}
	return nil
}
