//go:build !windows

package wsl

import (
	"context"

	"github.com/vibeidle/morning/pkg/errors"
)

// IsUnavailableUNCError always returns false on non-Windows platforms.
func IsUnavailableUNCError(string, error) bool { return false }

// Available always returns false on non-Windows platforms.
func Available() bool { return false }

// ListRunning returns nil on non-Windows platforms.
func ListRunning(context.Context) ([]string, error) { return nil, nil }

// InspectDistro is unsupported on non-Windows platforms.
func InspectDistro(context.Context, string) (DistroInfo, error) {
	return DistroInfo{}, errors.ErrUnavailable.New("WSL is only supported on Windows")
}
