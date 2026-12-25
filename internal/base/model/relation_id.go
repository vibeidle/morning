package model

import (
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
)

// RelationPrefix identifies a bidirectional entity relation record.
const RelationPrefix id.Prefix = "rel"

// RelationID is a globally unique entity relation TypeID with prefix "rel_".
type RelationID string

// NewRelationID generates a UUIDv7 Relation TypeID.
func NewRelationID() RelationID { return RelationID(id.NewTypeID(RelationPrefix)) }

// Validate checks the Relation ID prefix and canonical UUIDv7 encoding.
func (v RelationID) Validate() error {
	if !id.ValidTypeID(string(v), RelationPrefix) {
		return errors.ErrInvalidArgument.New("Invalid relation ID.")
	}
	return nil
}
