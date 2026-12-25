package morning

import (
	"slices"
	"testing"

	"github.com/vibeidle/morning/pkg/errors"
)

func TestBuildLocalCommandsNativeAndWSL(t *testing.T) {
	t.Parallel()

	nativeCfg, err := buildLocalNativeCommand("/data/morning", "claude", "alice@workstation")
	if err != nil {
		t.Fatalf("buildLocalNativeCommand: %v", err)
	}
	if nativeCfg.Info.ChannelType != "claude-code" || nativeCfg.Info.AccountID != "alice@workstation" {
		t.Fatalf("native info = %+v", nativeCfg.Info)
	}
	for _, want := range []string{
		"MORNING_HOME=/data/morning",
		"MORNING_AGENT_SESSION_ACCOUNT_ID=alice@workstation",
		"MORNING_AGENT_SESSION_WSL_DISTRO=",
	} {
		if !slices.Contains(nativeCfg.Env, want) {
			t.Fatalf("native Env %v missing %q", nativeCfg.Env, want)
		}
	}

	for _, tc := range []struct {
		agent       string
		channelType string
		title       string
		rootEnv     string
		uncRoot     string
	}{
		{"claude", "claude-code", "Claude Code (WSL: Debian)", "CLAUDE_CONFIG_DIR", `\\wsl.localhost\Debian\home\alice\.claude`},
		{"codex", "codex", "Codex (WSL: Debian)", "CODEX_HOME", `\\wsl.localhost\Debian\home\alice\.codex`},
		{"pi", "pi", "Pi (WSL: Debian)", "PI_CODING_AGENT_SESSION_DIR", `\\wsl.localhost\Debian\home\alice\.pi\agent\sessions`},
	} {
		cfg, err := buildLocalWSLCommand("/data/morning", tc.agent, "Debian", "alice@Debian.workstation", tc.uncRoot)
		if err != nil {
			t.Fatalf("buildLocalWSLCommand(%s): %v", tc.agent, err)
		}
		if cfg.Info.ChannelType != tc.channelType || cfg.Info.AccountID != "alice@Debian.workstation" || cfg.Info.DisplayName != tc.title {
			t.Fatalf("wsl %s info = %+v", tc.agent, cfg.Info)
		}
		for _, want := range []string{
			"MORNING_HOME=/data/morning",
			"MORNING_AGENT_SESSION_ACCOUNT_ID=alice@Debian.workstation",
			"MORNING_AGENT_SESSION_WSL_DISTRO=Debian",
			tc.rootEnv + "=" + tc.uncRoot,
		} {
			if !slices.Contains(cfg.Env, want) {
				t.Fatalf("wsl %s Env %v missing %q", tc.agent, cfg.Env, want)
			}
		}
	}

	for _, agent := range []string{"opencode", "agy"} {
		if _, err := buildLocalWSLCommand("/data/morning", agent, "Debian", "alice@Debian.workstation", `\\wsl.localhost\Debian\home\alice\.local\share\`+agent); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("buildLocalWSLCommand(%s) = %v, want ErrInvalidArgument", agent, err)
		}
	}
}
