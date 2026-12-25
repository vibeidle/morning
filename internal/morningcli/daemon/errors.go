package daemon

import "github.com/vibeidle/morning/pkg/errors"

// Lifecycle errors describe only local state and safe next steps, without echoing process information other than paths.
var (
	// ErrNotRunning means no daemon is available under this HOME.
	ErrNotRunning = errors.Define(
		"morningcli.daemon_not_running",
		errors.Unavailable,
		"morning daemon is not running",
		"Run morning agent-session enable through the local morning to enable the Agent session Channel.",
	)
	// ErrAlreadyRunning means another daemon holds the lock.
	ErrAlreadyRunning = errors.Define(
		"morningcli.daemon_already_running",
		errors.Conflict,
		"morning daemon is already running",
		"Run morning agent-session status to inspect it, or morning agent-session stop before starting another instance.",
	)
	// ErrProtocolMismatch means the CLI and daemon IPC versions differ.
	ErrProtocolMismatch = errors.Define(
		"morningcli.protocol_mismatch",
		errors.Unavailable,
		"morning IPC protocol mismatch",
		"Stop and restart morning so the CLI and daemon run the same protocol version.",
	)
	// ErrNotImplemented means the daemon does not provide the requested route.
	ErrNotImplemented = errors.Define(
		"morningcli.not_implemented",
		errors.Unavailable,
		"Operation is not implemented in this build",
		"Run morning --help for the commands supported by this build.",
	)
	errSocketPath = errors.Define(
		"morningcli.socket_path_too_long",
		errors.InvalidArgument,
		"The daemon socket path exceeds the platform limit",
		"Set MORNING_HOME to a shorter path; the socket stays under HOME/run/daemon.sock.",
	)
	errSocketState = errors.Define(
		"morningcli.socket_state",
		errors.Conflict,
		"The daemon socket path is not in a recoverable state",
		"Remove the reported path only after confirming no morning daemon is running.",
	)
	errStart = errors.Define(
		"morningcli.start_failed",
		errors.Unavailable,
		"morning daemon did not start",
		"Check HOME/logs/service.log and run morning agent-session status.",
	)
)
