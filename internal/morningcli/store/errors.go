package store

import "github.com/vibeidle/morning/pkg/errors"

var (
	// ErrUnknownBlobVersion means a stored binary BLOB uses an unrecognized format version and requires a silent index rebuild.
	ErrUnknownBlobVersion = errors.Define("morningcli.unknown_blob_version", errors.Internal, "The local index uses an unrecognized binary blob version", "Rebuild HOME/db/sessions.db automatically on next open.")
	// errCorrupt means the non-rebuildable metadata database cannot continue reads or writes; stop writing rather than reallocating IDs.
	errCorrupt = errors.Define("morningcli.store_corrupt", errors.Internal, "The local agent metadata database cannot be read", "Restore or remove HOME/db/meta.db explicitly; the daemon will not rewrite identities.")
	// errInvalidIdentity means a native identity or scope fails allocation prerequisites.
	errInvalidIdentity = errors.Define("morningcli.invalid_identity", errors.InvalidArgument, "The native identity is invalid", "Provide a nonempty kind, agent, native key and visible-ID scope.")
	// errProjection means a projection row fails local primary-key or scope requirements.
	errProjection = errors.Define("morningcli.invalid_projection", errors.InvalidArgument, "The index projection is invalid", "Correct the projected owner, identity or generation before retrying.")
)
