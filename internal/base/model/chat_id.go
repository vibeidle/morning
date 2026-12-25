package model

import (
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
)

// BuiltinSessionID is the UUIDv7 TypeID for a built-in session; external source IDs do not use this type.
type BuiltinSessionID string

// NewBuiltinSessionID generates a built-in session identity.
func NewBuiltinSessionID() BuiltinSessionID { return BuiltinSessionID(id.NewTypeID("session")) }

// Validate checks the server's built-in session identity.
func (v BuiltinSessionID) Validate() error {
	if !id.ValidTypeID(string(v), "session") {
		return errors.ErrInvalidArgument.New("Invalid builtin identity")
	}
	return nil
}

// BuiltinMessageID is the UUIDv7 TypeID for a built-in message; external source IDs do not use this type.
type BuiltinMessageID string

// NewBuiltinMessageID generates a built-in message identity.
func NewBuiltinMessageID() BuiltinMessageID { return BuiltinMessageID(id.NewTypeID("msg")) }

// Validate checks the server's built-in message identity.
func (v BuiltinMessageID) Validate() error {
	if !id.ValidTypeID(string(v), "msg") {
		return errors.ErrInvalidArgument.New("Invalid builtin identity")
	}
	return nil
}
