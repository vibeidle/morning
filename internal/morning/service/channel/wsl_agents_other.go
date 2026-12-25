//go:build !windows

package channel

import (
	"context"

	"github.com/vibeidle/morning/internal/morningcli/wsl"
)

type noopWSLInspector struct{}

// DefaultWSLInspector returns a no-op unavailable WSL inspector on non-Windows platforms.
func DefaultWSLInspector() WSLInspector {
	return noopWSLInspector{}
}

func (noopWSLInspector) Available() bool { return false }

func (noopWSLInspector) ListRunning(context.Context) ([]string, error) { return nil, nil }

func (noopWSLInspector) InspectDistro(ctx context.Context, distro string) (wsl.DistroInfo, error) {
	return wsl.InspectDistro(ctx, distro)
}
