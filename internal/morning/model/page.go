package model

import "github.com/vibeidle/morning/pkg/errors"

// KeyPageEnd mirrors database.KeyPageEnd ("\x00"), the internal last-page sentinel that cannot collide with a valid resource key.
const KeyPageEnd = "\x00"

// Page continues pagination by stable business keys, not opaque source message cursors.
type Page struct {
	// After is the previous page's last business key; empty starts from the beginning.
	After string

	// Before is the exclusive upper bound; database.KeyPageEnd reads from the last page, and it cannot be combined with After.
	Before string

	// Limit is the page size; zero uses 100, and the maximum is 500.
	Limit int
}

// PageSize returns the effective page size without modifying query parameters.
func (p Page) PageSize() (int, error) {
	if p.After != "" && p.Before != "" {
		return 0, errors.ErrInvalidArgument.New("after and before are mutually exclusive")
	}
	if p.Limit < 0 || p.Limit > 500 {
		return 0, errors.ErrInvalidArgument.New("Limit must be between 1 and 500.")
	}
	if p.Limit == 0 {
		return 100, nil
	}
	return p.Limit, nil
}
