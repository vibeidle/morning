package route

import "github.com/vibeidle/morning/pkg/errors"

// ErrUsage means command syntax or a flag combination is unavailable; callers consistently map it to exit code 2.
var ErrUsage = errors.Define(
	"morningcli.usage",
	errors.InvalidArgument,
	"Invalid command or arguments",
	"Run morning --help for the supported syntax.",
)
