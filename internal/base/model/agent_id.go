package model

import (
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
)

// AgentSessionID is a TypeID for continually appended Agent records.
type AgentSessionID string

// NewAgentSessionID generates a UUIDv7 TypeID.
func NewAgentSessionID() AgentSessionID { return AgentSessionID(id.NewTypeID("as")) }

// Validate checks the identity format.
func (v AgentSessionID) Validate() error {
	if !id.ValidTypeID(string(v), "as") {
		return errors.ErrInvalidArgument.New("Invalid agent record ID")
	}
	return nil
}

// AgentEntryID is a TypeID for continually appended Agent records.
type AgentEntryID string

// NewAgentEntryID generates a UUIDv7 TypeID.
func NewAgentEntryID() AgentEntryID { return AgentEntryID(id.NewTypeID("ae")) }

// Validate checks the identity format.
func (v AgentEntryID) Validate() error {
	if !id.ValidTypeID(string(v), "ae") {
		return errors.ErrInvalidArgument.New("Invalid agent record ID")
	}
	return nil
}
