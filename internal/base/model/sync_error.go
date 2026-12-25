package model

import "github.com/vibeidle/morning/pkg/errors"

// ErrSyncInvalid indicates an invalid sync baseline or integrity failure that requires a full sync to recover.
var ErrSyncInvalid = errors.Define("channel.sync_invalid", errors.Conflict, "Sync baseline is invalid", "Read a new full sync.")
