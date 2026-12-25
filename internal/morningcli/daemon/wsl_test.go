package daemon

import (
	"context"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morningcli/provider/agy"
	"github.com/vibeidle/morning/internal/morningcli/provider/claude"
	"github.com/vibeidle/morning/internal/morningcli/provider/codex"
	"github.com/vibeidle/morning/internal/morningcli/scan"
	"github.com/vibeidle/morning/internal/morningcli/store"
	"github.com/vibeidle/morning/pkg/errors"
)

type stubRootProvider struct {
	agent      string
	root       string
	watchPaths []string
}

func (p stubRootProvider) Agent() string        { return p.agent }
func (p stubRootProvider) Root() string         { return p.root }
func (p stubRootProvider) WatchPaths() []string { return p.watchPaths }
func (p stubRootProvider) Discover(context.Context) (scan.DiscoveryResult, error) {
	return scan.DiscoveryResult{}, nil
}
func (p stubRootProvider) DiscoverPlaceholder(context.Context, scan.Group) *store.SessionPlaceholder {
	return nil
}
func (p stubRootProvider) ResolveFiles(context.Context, []string) ([]scan.Group, error) {
	return nil, nil
}
func (p stubRootProvider) ResolveOwner(context.Context, string) (scan.Group, bool, error) {
	return scan.Group{}, false, nil
}
func (p stubRootProvider) ParseGroup(context.Context, scan.Group, *scan.ParseContext) (scan.ParseResult, error) {
	return scan.ParseResult{Unchanged: true}, nil
}
func (p stubRootProvider) EvictGroup(string) {}

func TestValidateAndResolveWSL(t *testing.T) {
	t.Parallel()

	distro, err := validateAndResolveWSL(base.LocalAgentClaude, "Debian", []scan.Provider{
		claude.NewAt(`\\wsl.localhost\Debian\home\alice\.claude`, nil),
	})
	if err != nil || distro != "Debian" {
		t.Fatalf("matching Debian UNC = (%q, %v), want (Debian, nil)", distro, err)
	}

	if _, err := validateAndResolveWSL(base.LocalAgentClaude, "Debian", []scan.Provider{
		claude.NewAt(`/home/alice/.claude`, nil),
	}); !errors.Is(err, errors.ErrInvalidArgument) {
		t.Fatalf("non-UNC root with WSLDistro = %v, want ErrInvalidArgument", err)
	}

	if _, err := validateAndResolveWSL(base.LocalAgentCodex, "Debian", []scan.Provider{
		codex.NewAt(`\\wsl.localhost\Ubuntu\home\alice\.codex`, nil),
	}); !errors.Is(err, errors.ErrInvalidArgument) {
		t.Fatalf("mismatched WSL distro vs root = %v, want ErrInvalidArgument", err)
	}

	if _, err := validateAndResolveWSL(base.LocalAgentAntigravity, "", []scan.Provider{
		agy.NewAt([]string{`\\wsl.localhost\Debian\home\alice\.gemini\antigravity`}, nil),
	}); !errors.Is(err, errors.ErrInvalidArgument) {
		t.Fatalf("agy with UNC root = %v, want ErrInvalidArgument", err)
	}

	if _, err := validateAndResolveWSL(base.LocalAgentAntigravity, "Debian", []scan.Provider{
		stubRootProvider{agent: base.LocalAgentAntigravity, root: `/tmp/agy`},
	}); !errors.Is(err, errors.ErrInvalidArgument) {
		t.Fatalf("agy with WSLDistro = %v, want ErrInvalidArgument", err)
	}

	if _, err := validateAndResolveWSL("opencode", "Debian", []scan.Provider{
		stubRootProvider{agent: "opencode", root: `/tmp/opencode`},
	}); !errors.Is(err, errors.ErrInvalidArgument) {
		t.Fatalf("opencode with WSLDistro = %v, want ErrInvalidArgument", err)
	}

	detected, err := validateAndResolveWSL(base.LocalAgentClaude, "", []scan.Provider{
		claude.NewAt(`\\wsl.localhost\Debian\home\alice\.claude`, nil),
	})
	if err != nil || detected != "Debian" {
		t.Fatalf("auto-detected WSL distro = (%q, %v), want (Debian, nil)", detected, err)
	}
}
