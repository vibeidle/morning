package config

import (
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morningcli/provider"
	"github.com/vibeidle/morning/internal/morningcli/provider/agy"
	"github.com/vibeidle/morning/internal/morningcli/provider/claude"
	"github.com/vibeidle/morning/internal/morningcli/provider/codex"
	"github.com/vibeidle/morning/internal/morningcli/provider/pi"
	"github.com/vibeidle/morning/internal/morningcli/wsl"
)

func probePathExists(path string) bool {
	if path == "" || wsl.IsUNCPath(path) {
		return false
	}
	return provider.Exists(path)
}

// ProbeSource resolves one local coding agent's default or configured source path
// and reports whether it currently exists on disk without creating directories or waking stopped WSL distributions.
func ProbeSource(agent string) (string, bool) {
	switch agent {
	case base.LocalAgentClaude:
		root := claude.DefaultRoot()
		return root, probePathExists(root)
	case base.LocalAgentCodex:
		root := codex.DefaultRoot()
		return root, probePathExists(root)
	case base.LocalAgentPi:
		root := pi.DefaultRoot()
		return root, probePathExists(root)
	case base.LocalAgentAntigravity:
		root := agy.DefaultRoot()
		return root, probePathExists(root)
	default:
		return "", false
	}
}
