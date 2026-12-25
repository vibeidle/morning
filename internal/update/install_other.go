//go:build !windows

package update

import (
	"context"

	"github.com/vibeidle/morning/pkg/errors"
)

// InstallEnv is a placeholder on non-Windows platforms.
type InstallEnv struct{}

// Install is only supported on Windows.
func Install(context.Context, InstallOptions) (InstallResult, error) {
	return InstallResult{}, errors.ErrUnavailable.New("Windows installation is only supported on Windows.")
}

func settlePlatform(context.Context, []string, settleEnvState) (bool, error) {
	return false, nil
}

// Uninstall is only supported on Windows.
func Uninstall(context.Context, UninstallOptions) (UninstallResult, error) {
	return UninstallResult{}, errors.ErrUnavailable.New("Windows uninstall is only supported on Windows.")
}
