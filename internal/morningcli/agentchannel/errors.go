package agentchannel

import "github.com/vibeidle/morning/pkg/errors"

var (
	// errConnectionsUnsafe means HOME/connections is a link or not a directory.
	errConnectionsUnsafe = errors.Define(
		"morningcli.connections_unsafe",
		errors.Internal,
		"The Channel session directory is not safe",
		"Ensure HOME/connections is a directory without symbolic links; it is not changed automatically.",
	)
)
