//go:build windows

package channel

import (
	"context"

	"github.com/vibeidle/morning/internal/morningcli/wsl"
)

type systemWSLInspector struct{}

// DefaultWSLInspector returns the production Windows WSL inspector backed by internal/morningcli/wsl.
func DefaultWSLInspector() WSLInspector {
	return systemWSLInspector{}
}

func (systemWSLInspector) Available() bool { return wsl.Available() }

func (systemWSLInspector) ListRunning(ctx context.Context) ([]string, error) {
	return wsl.ListRunning(ctx)
}

func (systemWSLInspector) InspectDistro(ctx context.Context, distro string) (wsl.DistroInfo, error) {
	return wsl.InspectDistro(ctx, distro)
}
