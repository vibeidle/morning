package model

import (
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
)

// PersonPrefix identifies a cross-channel natural Person record.
const PersonPrefix id.Prefix = "per"

// PersonID is a globally unique natural Person TypeID with prefix "per_".
type PersonID string

// NewPersonID generates a UUIDv7 Person TypeID.
func NewPersonID() PersonID { return PersonID(id.NewTypeID(PersonPrefix)) }

// Validate checks the Person ID prefix and canonical UUIDv7 encoding.
func (v PersonID) Validate() error {
	if !id.ValidTypeID(string(v), PersonPrefix) {
		return errors.ErrInvalidArgument.New("Invalid person ID.")
	}
	return nil
}
