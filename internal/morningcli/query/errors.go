package query

import "github.com/vibeidle/morning/pkg/errors"

var (
	// ErrInvalidQuery means a pagination cursor, filter, or parameter combination is invalid; callers should reject it with 400.
	ErrInvalidQuery = errors.Define(
		"morningcli.query_invalid",
		errors.InvalidArgument,
		"The local query is invalid",
		"Correct the filter, cursor or pagination parameters before retrying.",
	)
	// ErrNotFound means a session, message, subagent subsession, or block is invisible in the local index;
	// orphan subsessions and their messages do not distinguish nonexistent from undisplayable.
	ErrNotFound = errors.Define(
		"morningcli.query_not_found",
		errors.NotFound,
		"The requested record was not found",
		"Verify the resource identifier and its parent session in the current index.",
	)
	// ErrRecordTooLarge means one indexed record exceeds the protocol item limit of 3,670,016 bytes;
	// return an error rather than skipping or clipping it, and write diagnostics only to the service log.
	ErrRecordTooLarge = errors.Define(
		"morningcli.query_record_too_large",
		errors.Internal,
		"The indexed record exceeds the protocol size limit",
		"Inspect the source projection; the record is larger than 3,670,016 bytes.",
	)
)
