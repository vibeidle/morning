package config

import "github.com/vibeidle/morning/pkg/errors"

// Configuration errors describe only constraints and safe corrections, without echoing .env contents or credentials.
var (
	errHome = errors.Define(
		"morningcli.invalid_home",
		errors.InvalidArgument,
		"Invalid morning home directory",
		"Use a directory that the process can access; set MORNING_HOME to a short path if needed.",
	)
	errEnvFile = errors.Define(
		"morningcli.invalid_env_file",
		errors.InvalidArgument,
		"Cannot use HOME/.env",
		"Keep HOME/.env as a readable regular file with valid dotenv syntax.",
	)
	errServer = errors.Define(
		"morningcli.invalid_server",
		errors.InvalidArgument,
		"Invalid MORNING_AGENT_SESSION_SERVER origin",
		"Set MORNING_AGENT_SESSION_SERVER to scheme://host[:port] without credentials, path, query or fragment. Plain http sends MORNING_AGENT_SESSION_API_KEY in clear text; use it only on a trusted network or behind a TLS reverse proxy.",
	)
)
