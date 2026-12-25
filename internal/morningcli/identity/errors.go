package identity

import "github.com/vibeidle/morning/pkg/errors"

// errAccountID means no valid accountID could be obtained; its hint points only to an explicit override without exposing the value read.
var errAccountID = errors.Define(
	"morningcli.invalid_account_id",
	errors.InvalidArgument,
	"Cannot determine a valid morning-cli account ID",
	"Set MORNING_AGENT_SESSION_ACCOUNT_ID to an explicit username@host value of at most 128 bytes.",
)
