package db

import (
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

// identityWriteError converts unique-constraint violations to public resource conflicts.
func identityWriteError(err error) error {
	if database.Classify(err) == database.Unique {
		return errors.ErrConflict.New("The credential already exists.")
	}
	return err
}
