// Package identity computes the local Channel accountID (username@hostname).
package identity

import (
	"context"
	"os"
	"os/exec"
	"os/user"
	"runtime"
	"strings"

	base "github.com/vibeidle/morning/internal/base/model"
)

// maxAccountIDBytes is the accountID byte limit, requiring an explicit override when exceeded.
// Hostnames may change with the network or DHCP, so read them only at each startup, without truncating or rewriting them.
const maxAccountIDBytes = 128

// Sources provides the current user and hostname; tests inject doubles and production uses System.
type Sources struct {
	// Username returns the login username, used unchanged in the identity key.
	Username func() (string, error)
	// Hostname returns the platform hostname, used unchanged in the identity key.
	Hostname func(context.Context) (string, error)
}

// System returns the production implementation reading os/user and the platform hostname.
func System() Sources {
	return Sources{
		Username: func() (string, error) {
			current, err := user.Current()
			if err != nil {
				return "", err
			}
			return normalizeUsername(runtime.GOOS, current.Username), nil
		},
		Hostname: Hostname,
	}
}

// normalizeUsername strips any Windows domain prefix so persisted account IDs remain URI-safe.
func normalizeUsername(goos, username string) string {
	if goos == "windows" {
		if idx := strings.LastIndex(username, `\`); idx >= 0 {
			return username[idx+1:]
		}
	}
	return username
}

// Resolve computes and validates accountID, using override directly when nonempty.
// An exact empty string means unset; nonempty whitespace is still rejected as an invalid override.
// Overrides handle identically named machines or overlong hostnames and obey the same length and ValidKey constraints.
func Resolve(ctx context.Context, src Sources, override *string) (string, error) {
	if override != nil && *override != "" {
		if err := validate(*override); err != nil {
			return "", err
		}
		return *override, nil
	}
	username, err := src.Username()
	if err != nil {
		return "", errAccountID.Wrap(err, "Cannot read the current username")
	}
	hostname, err := src.Hostname(ctx)
	if err != nil {
		return "", errAccountID.Wrap(err, "Cannot read the local host name")
	}
	accountID := username + "@" + hostname
	if err := validate(accountID); err != nil {
		return "", err
	}
	return accountID, nil
}

func validate(accountID string) error {
	if len(accountID) > maxAccountIDBytes {
		return errAccountID.Newf("Account ID is %d bytes; the limit is %d bytes", len(accountID), maxAccountIDBytes)
	}
	if strings.Contains(accountID, `\`) {
		return errAccountID.New("Account ID must not contain backslashes")
	}
	if !base.ValidKey(accountID) {
		return errAccountID.New("Account ID must be nonempty, valid UTF-8 and contain no NUL")
	}
	return nil
}

// Hostname returns the platform hostname. macOS uses LocalHostName, which does not change with the network;
// only trailing line endings from scutil are stripped. Linux and Windows use the full os.Hostname(), without truncation or case changes.
func Hostname(ctx context.Context) (string, error) {
	return hostnameForOS(ctx, runtime.GOOS)
}

func hostnameForOS(ctx context.Context, goos string) (string, error) {
	switch goos {
	case "darwin":
		out, err := exec.CommandContext(ctx, "scutil", "--get", "LocalHostName").Output()
		if err != nil {
			return "", errAccountID.Wrap(err, "Cannot read LocalHostName with scutil")
		}
		name := strings.TrimRight(string(out), "\r\n")
		if name == "" {
			return "", errAccountID.New("scutil returned an empty LocalHostName")
		}
		return name, nil
	case "linux", "windows":
		name, err := os.Hostname()
		if err != nil {
			return "", errAccountID.Wrap(err, "Cannot read the local host name")
		}
		if name == "" {
			return "", errAccountID.New("The local host name is empty")
		}
		return name, nil
	default:
		return "", errAccountID.Newf("Platform %q is not supported; set MORNING_AGENT_SESSION_ACCOUNT_ID explicitly", goos)
	}
}
