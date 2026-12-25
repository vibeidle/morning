package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/morningcli/wsl"
	"github.com/vibeidle/morning/internal/testutil"
	"github.com/vibeidle/morning/pkg/errors"
)

// shortHome isolates configuration without opening a control socket.
func shortHome(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "mc")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// clearEnv removes and restores process environment keys; tests cannot run in parallel.
func clearEnv(t *testing.T, key string) {
	t.Helper()
	value, ok := os.LookupEnv(key)
	if err := os.Unsetenv(key); err != nil {
		t.Fatalf("Unsetenv(%s): %v", key, err)
	}
	t.Cleanup(func() {
		if ok {
			_ = os.Setenv(key, value)
			return
		}
		_ = os.Unsetenv(key)
	})
}

func TestValidateOrigin(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		raw     string
		want    string
		wantErr bool
	}{
		{name: "loopback http", raw: "http://127.0.0.1:8080", want: "http://127.0.0.1:8080"},
		{name: "localhost", raw: "http://localhost:3000", want: "http://localhost:3000"},
		{name: "ipv6 loopback", raw: "http://[::1]:8080", want: "http://[::1]:8080"},
		{name: "remote https", raw: "https://example.com", want: "https://example.com"},
		{name: "remote https port", raw: "https://example.com:443", want: "https://example.com:443"},
		{name: "remote http", raw: "http://example.com", want: "http://example.com"},
		{name: "private host http", raw: "http://morning:8080", want: "http://morning:8080"},
		{name: "private ip http", raw: "http://192.168.1.10:8080", want: "http://192.168.1.10:8080"},
		{name: "min port", raw: "http://127.0.0.1:1", want: "http://127.0.0.1:1"},
		{name: "max port", raw: "http://192.168.1.10:65535", want: "http://192.168.1.10:65535"},
		{name: "empty", raw: ""},
		{name: "missing scheme", raw: "example.com:8080"},
		{name: "unsupported scheme", raw: "ftp://127.0.0.1"},
		{name: "userinfo", raw: "http://user:pass@127.0.0.1"},
		{name: "path", raw: "http://127.0.0.1/path"},
		{name: "https path", raw: "https://example.com/path"},
		{name: "trailing slash", raw: "http://127.0.0.1/"},
		{name: "query", raw: "http://127.0.0.1:8080/?a=1"},
		{name: "fragment", raw: "http://127.0.0.1:8080/#x"},
		{name: "invalid port", raw: "http://127.0.0.1:abc"},
		{name: "port zero", raw: "http://127.0.0.1:0"},
		{name: "port too large", raw: "http://127.0.0.1:65536"},
		{name: "port out of range", raw: "http://127.0.0.1:70000"},
		{name: "no host", raw: "http:///nohost"},
		{name: "leading space", raw: " http://127.0.0.1"},
		{name: "control character", raw: "http://127.0.0.1\x1b"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ValidateOrigin(tt.raw)
			if tt.wantErr || tt.want == "" {
				if err == nil {
					t.Fatalf("ValidateOrigin(%q) = %q, want error", tt.raw, got)
				}
				if !errors.Is(err, errServer) {
					t.Fatalf("ValidateOrigin(%q) error = %v, want errServer", tt.raw, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("ValidateOrigin(%q) error = %v", tt.raw, err)
			}
			if got != tt.want {
				t.Fatalf("ValidateOrigin(%q) = %q, want %q", tt.raw, got, tt.want)
			}
		})
	}
}

// TestLoadAcceptsPlainHTTPRemoteServer covers configuration loading: plaintext http for a non-loopback host
// loads successfully, preserving the origin without rewriting it to https.
// It runs serially because it sets MORNING_HOME.
func TestLoadAcceptsPlainHTTPRemoteServer(t *testing.T) {
	home := shortHome(t)
	t.Setenv("MORNING_HOME", home)
	for _, key := range []string{"MORNING_AGENT_SESSION_SERVER", "MORNING_AGENT_SESSION_API_KEY"} {
		clearEnv(t, key)
	}
	t.Setenv("MORNING_AGENT_SESSION_ACCOUNT_ID", "user@host")
	t.Setenv("MORNING_AGENT_SESSION_SERVER", "http://morning:8080")
	cfg, err := Load("claude")
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Server != "http://morning:8080" || cfg.Agent != "claude" {
		t.Fatalf("Load() = %+v, want claude and http://morning:8080", cfg)
	}
}

// TestLoadFromEnvFile runs serially because it sets MORNING_HOME.
func TestLoadFromEnvFile(t *testing.T) {
	home := shortHome(t)
	t.Setenv("MORNING_HOME", home)
	for _, key := range []string{"MORNING_AGENT_SESSION_SERVER", "MORNING_AGENT_SESSION_API_KEY", "MORNING_AGENT_SESSION_ACCOUNT_ID"} {
		clearEnv(t, key)
	}
	content := strings.Join([]string{
		"MORNING_AGENT_SESSION_SERVER=http://127.0.0.1:18080",
		"MORNING_AGENT_SESSION_API_KEY=api-secret",
		"MORNING_AGENT_SESSION_ACCOUNT_ID=",
		"",
	}, "\n")
	if err := os.WriteFile(filepath.Join(home, ".env"), []byte(content), 0o600); err != nil {
		t.Fatalf("write .env: %v", err)
	}
	cfg, err := Load("claude")
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	expectedHome, err := filepath.EvalSymlinks(filepath.Join(home, "agents", "claude"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Home != expectedHome {
		t.Fatalf("collector home = %q, want %q", cfg.Home, expectedHome)
	}
	if cfg.Server != "http://127.0.0.1:18080" || cfg.APIKey != "api-secret" {
		t.Fatalf("Load() = %+v, want values from .env", cfg)
	}
	if cfg.AccountID != nil {
		t.Fatalf("Load() AccountID = %v, want nil for an empty .env value", cfg.AccountID)
	}
}

// TestLoadAccountIDOverride runs serially because it sets MORNING_HOME.
func TestLoadAccountIDOverride(t *testing.T) {
	home := shortHome(t)
	t.Setenv("MORNING_HOME", home)
	if err := os.WriteFile(filepath.Join(home, ".env"), []byte("MORNING_AGENT_SESSION_SERVER=http://127.0.0.1:1111\nMORNING_AGENT_SESSION_ACCOUNT_ID=file@host\n"), 0o600); err != nil {
		t.Fatalf("write .env: %v", err)
	}

	t.Setenv("MORNING_AGENT_SESSION_ACCOUNT_ID", "")
	cfg, err := Load("claude")
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.AccountID != nil {
		t.Fatalf("AccountID = %v, want nil when the environment clears the file value", cfg.AccountID)
	}

	t.Setenv("MORNING_AGENT_SESSION_ACCOUNT_ID", "   ")
	cfg, err = Load("claude")
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.AccountID == nil || *cfg.AccountID != "   " {
		t.Fatalf("AccountID = %v, want the blank override preserved for validation", cfg.AccountID)
	}

	t.Setenv("MORNING_AGENT_SESSION_ACCOUNT_ID", "explicit@host")
	cfg, err = Load("claude")
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.AccountID == nil || *cfg.AccountID != "explicit@host" {
		t.Fatalf("AccountID = %v, want the explicit override", cfg.AccountID)
	}
}

// TestLoadAcceptsWorldReadableEnvFile runs serially because it sets MORNING_HOME.
// It sets the file mode after creation so a restrictive umask cannot hide the world-readable case.
func TestLoadAcceptsWorldReadableEnvFile(t *testing.T) {
	home := shortHome(t)
	t.Setenv("MORNING_HOME", home)
	clearEnv(t, "MORNING_AGENT_SESSION_SERVER")
	path := filepath.Join(home, ".env")
	if err := os.WriteFile(path, []byte("MORNING_AGENT_SESSION_SERVER=http://127.0.0.1:8080\n"), 0o644); err != nil {
		t.Fatalf("write .env: %v", err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatalf("chmod .env: %v", err)
	}
	if cfg, err := Load("claude"); err != nil || cfg.Server != "http://127.0.0.1:8080" {
		t.Fatalf("Load() = %+v, %v", cfg, err)
	}
}

// TestLoadProcessEnvOverridesFile runs serially because it sets MORNING_HOME.
func TestLoadProcessEnvOverridesFile(t *testing.T) {
	home := shortHome(t)
	t.Setenv("MORNING_HOME", home)
	clearEnv(t, "MORNING_AGENT_SESSION_ACCOUNT_ID")
	if err := os.WriteFile(filepath.Join(home, ".env"), []byte("MORNING_AGENT_SESSION_SERVER=http://127.0.0.1:1111\n"), 0o600); err != nil {
		t.Fatalf("write .env: %v", err)
	}
	t.Setenv("MORNING_AGENT_SESSION_SERVER", "http://127.0.0.1:2222")
	cfg, err := Load("claude")
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Server != "http://127.0.0.1:2222" {
		t.Fatalf("Load() Server = %q, want environment override", cfg.Server)
	}
	if cfg.AccountID != nil {
		t.Fatalf("Load() AccountID = %v, want nil when unset", cfg.AccountID)
	}
}

// TestLoadRequiresServer runs serially because it sets MORNING_HOME.
func TestLoadRequiresServer(t *testing.T) {
	home := shortHome(t)
	t.Setenv("MORNING_HOME", home)
	clearEnv(t, "MORNING_AGENT_SESSION_SERVER")
	_, err := Load("claude")
	if err == nil {
		t.Fatal("Load() succeeded without MORNING_AGENT_SESSION_SERVER")
	}
	report := errors.Describe(err)
	if report == nil || !strings.Contains(report.Detail+report.Hint, "MORNING_AGENT_SESSION_SERVER") {
		t.Fatalf("Load() error = %+v, want MORNING_AGENT_SESSION_SERVER guidance", report)
	}
}

// TestLoadCreatesDefaultDirectory runs serially because it sets MORNING_HOME.
func TestLoadCreatesDefaultDirectory(t *testing.T) {
	root := shortHome(t)
	home := filepath.Join(root, "a", "b")
	t.Setenv("MORNING_HOME", home)
	t.Setenv("MORNING_AGENT_SESSION_SERVER", "http://127.0.0.1:18081")
	cfg, err := Load("claude")
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	info, err := os.Stat(cfg.Home)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if info.Mode().Perm() != testutil.DefaultPermissions(0o755) {
		t.Fatalf("home permissions = %04o, want 0755", info.Mode().Perm())
	}
}

// TestResolveHomeAcceptsPermissions runs serially because it sets MORNING_HOME.
func TestResolveHomeAcceptsPermissions(t *testing.T) {
	home := shortHome(t)
	if err := os.MkdirAll(filepath.Join(home, "agents", "claude"), 0o777); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	t.Setenv("MORNING_HOME", home)
	if err := os.Chmod(filepath.Join(home, "agents", "claude"), 0o777); err != nil {
		t.Fatal(err)
	}
	want, err := filepath.EvalSymlinks(filepath.Join(home, "agents", "claude"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := ResolveAgentHome("claude"); err != nil || got != want {
		t.Fatalf("ResolveAgentHome() = %q, %v", got, err)
	}
}

// TestResolveHomeRejectsNonDirectory runs serially because it sets MORNING_HOME.
func TestResolveHomeRejectsNonDirectory(t *testing.T) {
	root := shortHome(t)
	path := filepath.Join(root, "file")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	t.Setenv("MORNING_HOME", path)
	if _, err := ResolveAgentHome("claude"); err == nil || !errors.Is(err, errHome) {
		t.Fatalf("ResolveAgentHome() error = %v, want errHome", err)
	}
}

// TestResolveHomeRejectsEmptyExplicitValue runs serially because it sets MORNING_HOME.
func TestResolveHomeRejectsEmptyExplicitValue(t *testing.T) {
	t.Setenv("MORNING_HOME", "")
	if _, err := ResolveAgentHome("claude"); err == nil || !errors.Is(err, errHome) {
		t.Fatalf("ResolveAgentHome() error = %v, want errHome", err)
	}
}

// TestLoadAcceptsSharedConfigurationDirectory runs serially because it sets MORNING_HOME.
func TestLoadAcceptsSharedConfigurationDirectory(t *testing.T) {
	root := shortHome(t)
	t.Setenv("MORNING_HOME", root)
	t.Setenv("MORNING_AGENT_SESSION_SERVER", "http://127.0.0.1:18081")
	if err := os.MkdirAll(filepath.Join(root, "agents", "claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".env"), []byte("MORNING_AGENT_SESSION_SERVER=http://127.0.0.1:18080\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0o777); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load("claude")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server != "http://127.0.0.1:18081" {
		t.Fatalf("environment override: got %q", cfg.Server)
	}
	clearEnv(t, "MORNING_AGENT_SESSION_SERVER")
	cfg, err = Load("claude")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server != "http://127.0.0.1:18080" {
		t.Fatalf("shared configuration: got %q", cfg.Server)
	}
}

// TestLoadWSLDistroHome verifies WSL collector home isolation for standalone, .env, and supervised launches.
func TestLoadWSLDistroHome(t *testing.T) {
	root := shortHome(t)
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("MORNING_HOME", root)
	t.Setenv("MORNING_AGENT_SESSION_SERVER", "http://127.0.0.1:18081")
	t.Setenv("MORNING_AGENT_SESSION_WSL_DISTRO", "Debian")
	clearEnv(t, "MORNING_CHANNEL_SUPERVISED")

	cfg, err := Load("claude")
	if err != nil {
		t.Fatalf("Load() standalone WSL error = %v", err)
	}
	wantHome, err := agentHomeDir(realRoot, "claude", "Debian", maxSocketPathBytes())
	if err != nil {
		t.Fatal(err)
	}
	if cfg.WSLDistro != "Debian" || cfg.Home != wantHome {
		t.Fatalf("standalone WSL cfg = %+v, want distro=Debian home=%q", cfg, wantHome)
	}
	resolved, err := ResolveAgentHome("claude")
	if err != nil || resolved != cfg.Home {
		t.Fatalf("ResolveAgentHome(env) = (%q, %v), want %q", resolved, err, cfg.Home)
	}
	if _, err := os.Stat(filepath.Join(root, "agents", "claude")); !os.IsNotExist(err) {
		t.Fatalf("WSL Load created native agent directory unexpectedly: err=%v", err)
	}

	clearEnv(t, "MORNING_AGENT_SESSION_WSL_DISTRO")
	if err := os.WriteFile(filepath.Join(root, ".env"), []byte("MORNING_AGENT_SESSION_SERVER=http://127.0.0.1:18081\nMORNING_AGENT_SESSION_WSL_DISTRO=Ubuntu-24.04\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	resolvedFromEnvFile, err := ResolveAgentHome("claude")
	if err != nil {
		t.Fatalf("ResolveAgentHome(.env) error = %v", err)
	}
	cfgFromEnvFile, err := Load("claude")
	if err != nil {
		t.Fatalf("Load(.env) error = %v", err)
	}
	if resolvedFromEnvFile != cfgFromEnvFile.Home || cfgFromEnvFile.WSLDistro != "Ubuntu-24.04" {
		t.Fatalf(".env standalone mismatch: ResolveAgentHome=%q Load=%+v", resolvedFromEnvFile, cfgFromEnvFile)
	}

	t.Setenv("MORNING_CHANNEL_SUPERVISED", "1")
	t.Setenv("MORNING_CHANNEL_ADDRESS", "unix:///tmp/channel.sock")
	t.Setenv("MORNING_CHANNEL_ACCOUNT_ID", "alice@workstation")
	t.Setenv("MORNING_AGENT_SESSION_WSL_DISTRO", "")
	nativeSupervised, err := Load("claude")
	if err != nil {
		t.Fatalf("Load() native supervised with .env WSL distro error = %v", err)
	}
	wantNativeHome, err := filepath.EvalSymlinks(filepath.Join(root, "agents", "claude"))
	if err != nil {
		t.Fatal(err)
	}
	if nativeSupervised.WSLDistro != "" || nativeSupervised.Home != wantNativeHome {
		t.Fatalf("native supervised inherited .env WSL distro: %+v, want native home %q", nativeSupervised, wantNativeHome)
	}

	t.Setenv("MORNING_CHANNEL_ACCOUNT_ID", "alice@Debian.host")
	t.Setenv("MORNING_AGENT_SESSION_WSL_DISTRO", "Debian")
	cfg, err = Load("claude")
	if err != nil {
		t.Fatalf("Load() supervised WSL error = %v", err)
	}
	if cfg.WSLDistro != "Debian" || cfg.Home != wantHome || cfg.AccountID == nil || *cfg.AccountID != "alice@Debian.host" {
		t.Fatalf("supervised WSL cfg = %+v", cfg)
	}

	t.Setenv("MORNING_AGENT_SESSION_WSL_DISTRO", "...")
	if _, err := Load("claude"); !errors.Is(err, errors.ErrInvalidArgument) {
		t.Fatalf("invalid WSL distro error = %v, want ErrInvalidArgument", err)
	}
}

// TestWSLHomeSocketPathLimitFallback verifies long MORNING_HOME + WSL distro names fall back to a compact deterministic directory under the AF_UNIX sun_path limit.
func TestWSLHomeSocketPathLimitFallback(t *testing.T) {
	winRoot := `C:\Users\Alice\Documents\Developer\Projects\Personal\MorningData\config`
	winHome, err := agentHomeDir(winRoot, "claude", "Ubuntu-24.04", 107)
	if err != nil {
		t.Fatalf("agentHomeDir(windows long path): %v", err)
	}
	winSocket := winHome + `\run\daemon.sock`
	if len(winSocket) > 107 {
		t.Fatalf("windows fallback socket path = %q (%d bytes), want <= 107", winSocket, len(winSocket))
	}

	baseRoot := shortHome(t)
	realBase, err := filepath.EvalSymlinks(baseRoot)
	if err != nil {
		t.Fatal(err)
	}
	fallbackTailLen := len(filepath.Join("agents", "w", "01234567", "run", "daemon.sock")) + 1
	targetRootLen := maxSocketPathBytes() - fallbackTailLen
	longRoot := baseRoot
	if padLen := targetRootLen - len(realBase) - 1; padLen > 0 {
		longRoot = filepath.Join(baseRoot, strings.Repeat("a", padLen))
		if err := os.MkdirAll(longRoot, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("MORNING_HOME", longRoot)
	t.Setenv("MORNING_AGENT_SESSION_SERVER", "http://127.0.0.1:18081")
	t.Setenv("MORNING_AGENT_SESSION_WSL_DISTRO", "Ubuntu-24.04-LongDistroName")
	clearEnv(t, "MORNING_CHANNEL_SUPERVISED")

	resolved, err := ResolveAgentHome("claude")
	if err != nil {
		t.Fatalf("ResolveAgentHome(long): %v", err)
	}
	cfg, err := Load("claude")
	if err != nil {
		t.Fatalf("Load(long): %v", err)
	}
	if resolved != cfg.Home {
		t.Fatalf("ResolveAgentHome = %q != Load.Home = %q", resolved, cfg.Home)
	}
	sockPath := filepath.Join(cfg.Home, "run", "daemon.sock")
	if len(sockPath) > maxSocketPathBytes() {
		t.Fatalf("fallback socket path = %q (%d bytes), want <= %d", sockPath, len(sockPath), maxSocketPathBytes())
	}
}

// TestProbeSourceSkipsWSLUNCPaths ensures ProbeSource never calls os.Stat on WSL UNC paths.
func TestProbeSourceSkipsWSLUNCPaths(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", `\\wsl.localhost\StoppedDistro\home\alice\.claude`)
	t.Setenv("CODEX_HOME", `\\wsl.localhost\StoppedDistro\home\alice\.codex`)
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", `\\wsl.localhost\StoppedDistro\home\alice\.pi\agent\sessions`)
	t.Setenv("MORNING_ANTIGRAVITY_ROOTS", `\\wsl.localhost\StoppedDistro\home\alice\.gemini\antigravity`)

	for _, agent := range []string{"claude", "codex", "pi", "agy"} {
		path, available := ProbeSource(agent)
		if available {
			t.Fatalf("ProbeSource(%q) = (%q, true), want available=false for WSL UNC path", agent, path)
		}
		if !wsl.IsUNCPath(path) {
			t.Fatalf("ProbeSource(%q) path = %q, want WSL UNC path", agent, path)
		}
	}
}
