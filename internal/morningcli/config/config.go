// Package config loads morning startup configuration from HOME/.env and the process environment without writing files back.
package config

import (
	"crypto/sha256"
	"encoding/hex"
	stderrors "errors"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/joho/godotenv"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morningcli/wsl"
	"github.com/vibeidle/morning/pkg/confm"
	"github.com/vibeidle/morning/pkg/errors"
)

// Config holds only daemon startup inputs; credentials enter daemon memory and are not written to any data file.
type Config struct {
	// Agent identifies the local coding agent kind: claude, codex, pi, or agy.
	Agent string
	// Root is the shared morning configuration directory.
	Root string
	// Home is the resolved and validated collector data directory path (<Root>/agents/<Agent>).
	Home string
	// Server is the normalized morning origin, limited to scheme://host[:port].
	Server string
	// APIKey authorizes remote registration and business access and never enters a database.
	APIKey string
	// AccountID is the MORNING_AGENT_SESSION_ACCOUNT_ID override; nil means unset.
	AccountID *string
	// WSLDistro identifies the WSL distribution when collecting from a WSL UNC root; empty for native hosts.
	WSLDistro string
}

// ResolveRoot resolves MORNING_HOME or ~/.morning, creating it with 0755 permissions as needed.
// No .env is read and no configuration is written back.
func ResolveRoot() (string, error) {
	absolute, err := confm.ResolveHomeDir("MORNING", "morning")
	if err != nil {
		return "", errHome.Wrap(err, "Cannot resolve morning home")
	}
	if _, err := os.Stat(absolute); err != nil {
		if !stderrors.Is(err, fs.ErrNotExist) {
			return "", errHome.Wrap(err, "Cannot inspect the home directory")
		}
		if err := os.MkdirAll(absolute, 0o755); err != nil {
			return "", errHome.Wrap(err, "Cannot create the home directory")
		}
	}
	return filepath.EvalSymlinks(absolute)
}

// ResolveHostBaseURL resolves the Morning console HTTP base URL from environment overrides or the default loopback address.
func ResolveHostBaseURL() string {
	if raw := strings.TrimSpace(os.Getenv("MORNING_HOST_URL")); raw != "" {
		return strings.TrimRight(raw, "/")
	}
	if addr := strings.TrimSpace(os.Getenv("MORNING_HTTP_ADDR")); addr != "" {
		if strings.HasPrefix(addr, "http://") || strings.HasPrefix(addr, "https://") {
			return strings.TrimRight(addr, "/")
		}
		return "http://" + strings.TrimRight(addr, "/")
	}
	return "http://127.0.0.1:5031"
}

// ResolveBrowserPath returns the explicit Chromium executable configured via MORNING_BROWSER, if any.
func ResolveBrowserPath() string {
	return strings.TrimSpace(os.Getenv("MORNING_BROWSER"))
}

// RemoteAPIKey returns MORNING_API_KEY from the process environment for explicit --url remote CLI calls.
func RemoteAPIKey() string {
	return strings.TrimSpace(os.Getenv("MORNING_API_KEY"))
}

// WindowsProgramDirs returns the standard Windows application directories from process environment variables.
func WindowsProgramDirs() []string {
	out := make([]string, 0, 3)
	for _, key := range []string{"LOCALAPPDATA", "PROGRAMFILES", "PROGRAMFILES(X86)"} {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// ResolveRootReadOnly resolves MORNING_HOME or ~/.morning without creating directories.
func ResolveRootReadOnly() (string, error) {
	root, err := confm.ResolveHomeDir("MORNING", "morning")
	if err != nil {
		return "", errHome.Wrap(err, "Cannot resolve morning home")
	}
	if info, err := os.Stat(root); err == nil {
		if !info.IsDir() {
			return "", errHome.New("Home path is not a directory")
		}
		return filepath.EvalSymlinks(root)
	}
	return root, nil
}

func maxSocketPathBytes() int {
	if runtime.GOOS == "darwin" {
		return 103
	}
	return 107
}

func agentHomeDir(root, agent, distro string, maxSocketBytes int) (string, error) {
	if distro == "" {
		return filepath.Join(root, "agents", agent), nil
	}
	sanitized := wsl.SanitizeDistro(distro)
	if sanitized == "" {
		return "", errors.ErrInvalidArgument.New("MORNING_AGENT_SESSION_WSL_DISTRO is invalid.")
	}
	candidate := filepath.Join(root, "agents", agent+"@"+sanitized)
	if len(filepath.Join(candidate, "run", "daemon.sock")) <= maxSocketBytes {
		return candidate, nil
	}
	sum := sha256.Sum256([]byte(agent + "@" + distro))
	return filepath.Join(root, "agents", "w", hex.EncodeToString(sum[:4])), nil
}

// ResolveAgentHome resolves <MORNING_HOME>/agents/<agent> (or the per-distro WSL collector home) without creating state, validating it if it exists.
func ResolveAgentHome(agent string) (string, error) {
	if _, ok := base.LookupLocalAgent(agent); !ok {
		return "", errors.ErrInvalidArgument.New("Agent must be claude, codex, pi, or agy.")
	}
	root, err := confm.ResolveHomeDir("MORNING", "morning")
	if err != nil {
		return "", errHome.Wrap(err, "Cannot resolve morning home")
	}
	if info, err := os.Stat(root); err == nil {
		if !info.IsDir() {
			return "", errHome.New("Home path is not a directory")
		}
		if real, evalErr := filepath.EvalSymlinks(root); evalErr == nil {
			root = real
		}
	}
	var distro string
	if os.Getenv("MORNING_CHANNEL_SUPERVISED") == "1" {
		distro = strings.TrimSpace(os.Getenv("MORNING_AGENT_SESSION_WSL_DISTRO"))
	} else {
		values, err := readEnv(root)
		if err != nil {
			return "", err
		}
		distro = strings.TrimSpace(values["MORNING_AGENT_SESSION_WSL_DISTRO"])
	}
	home, err := agentHomeDir(root, agent, distro, maxSocketPathBytes())
	if err != nil {
		return "", err
	}
	if _, err := os.Lstat(home); stderrors.Is(err, fs.ErrNotExist) {
		return home, nil
	}
	return ValidateHome(home)
}

// ValidateHome checks an existing directory's real path and directory type.
// The daemon checks again at startup so directly constructed configuration cannot bypass ResolveRoot or ResolveAgentHome.
func ValidateHome(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", errHome.New("Home directory is empty")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", errHome.Wrap(err, "Cannot resolve an absolute home path")
	}
	real, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", errHome.Wrap(err, "Cannot resolve the home directory symlinks")
	}
	info, err := os.Stat(real)
	if err != nil {
		return "", errHome.Wrap(err, "Cannot inspect the home directory")
	}
	if !info.IsDir() {
		return "", errHome.New("Home path is not a directory")
	}
	return real, nil
}

// Load resolves the shared configuration directory before reading its .env file and the process environment.
// If present, .env must be a regular file. Standalone collectors require MORNING_AGENT_SESSION_SERVER;
// supervised children use the injected address and identity without remote credentials. Load never persists credentials.
func Load(agent string) (*Config, error) {
	if _, ok := base.LookupLocalAgent(agent); !ok {
		return nil, errors.ErrInvalidArgument.New("Agent must be claude, codex, pi, or agy.")
	}
	root, err := ResolveRoot()
	if err != nil {
		return nil, err
	}
	root, err = ValidateHome(root)
	if err != nil {
		return nil, err
	}
	values, err := readEnv(root)
	if err != nil {
		return nil, err
	}
	supervised := os.Getenv("MORNING_CHANNEL_SUPERVISED") == "1"
	var distro string
	if supervised {
		distro = strings.TrimSpace(os.Getenv("MORNING_AGENT_SESSION_WSL_DISTRO"))
	} else {
		distro = strings.TrimSpace(values["MORNING_AGENT_SESSION_WSL_DISTRO"])
	}
	home, err := agentHomeDir(root, agent, distro, maxSocketPathBytes())
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(home, 0o755); err != nil {
		return nil, errHome.Wrap(err, "Cannot create the Agent session directory")
	}
	home, err = ValidateHome(home)
	if err != nil {
		return nil, err
	}
	cfg := &Config{Agent: agent, Root: root, Home: home, WSLDistro: distro}
	if supervised {
		account := os.Getenv("MORNING_CHANNEL_ACCOUNT_ID")
		cfg.Server, cfg.AccountID = os.Getenv("MORNING_CHANNEL_ADDRESS"), &account
		return cfg, nil
	}
	server, ok := values["MORNING_AGENT_SESSION_SERVER"]
	if !ok || strings.TrimSpace(server) == "" {
		return nil, errServer.New("MORNING_AGENT_SESSION_SERVER is required")
	}
	normalized, err := ValidateOrigin(server)
	if err != nil {
		return nil, err
	}
	cfg.Server = normalized
	cfg.APIKey = values["MORNING_AGENT_SESSION_API_KEY"]
	if accountID := values["MORNING_AGENT_SESSION_ACCOUNT_ID"]; accountID != "" {
		cfg.AccountID = &accountID
	}
	return cfg, nil
}

// readEnv returns a merged snapshot of .env and the process environment; process values take precedence, including explicit empty values.
// Dotenv parse errors can quote credential lines, so they are neither returned nor wrapped.
func readEnv(home string) (map[string]string, error) {
	values := make(map[string]string)
	path := filepath.Join(home, ".env")
	info, err := os.Lstat(path)
	switch {
	case err == nil:
		if !info.Mode().IsRegular() {
			return nil, errEnvFile.New("HOME/.env must be a regular file, not a symlink or special file")
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, errEnvFile.Wrap(err, "Cannot read HOME/.env")
		}
		parsed, err := godotenv.UnmarshalBytes(data)
		if err != nil {
			return nil, errEnvFile.New("Cannot parse HOME/.env; fix its dotenv syntax")
		}
		maps.Copy(values, parsed)
	case stderrors.Is(err, fs.ErrNotExist):
	default:
		return nil, errEnvFile.Wrap(err, "Cannot inspect HOME/.env")
	}
	for _, entry := range os.Environ() {
		key, value, found := strings.Cut(entry, "=")
		if found {
			values[key] = value
		}
	}
	return values, nil
}

// ValidateOrigin validates and normalizes a morning origin.
// Only scheme+host[:port] is accepted, with http or https; MORNING_AGENT_SESSION_API_KEY travels in plaintext over http,
// so use it only on trusted networks or through a TLS reverse proxy.
func ValidateOrigin(raw string) (string, error) {
	if raw == "" {
		return "", errServer.New("Origin is empty")
	}
	if strings.TrimSpace(raw) != raw || strings.ContainsFunc(raw, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return "", errServer.New("Origin contains whitespace or control characters")
	}
	if path, socket := strings.CutPrefix(raw, "unix://"); socket && filepath.IsAbs(path) && path != "/" && !strings.ContainsAny(path, "?#") {
		return raw, nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", errServer.New("Origin must be scheme://host[:port]")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", errServer.New("Origin scheme must be http or https")
	}
	if u.Opaque != "" || u.User != nil || u.Host == "" || u.Hostname() == "" {
		return "", errServer.New("Origin must not contain credentials and must have a host")
	}
	if u.Path != "" {
		return "", errServer.New("Origin must not contain a path")
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(raw, "#") {
		return "", errServer.New("Origin must not contain a query or fragment")
	}
	if port := u.Port(); port != "" {
		number, err := strconv.Atoi(port)
		if err != nil || number < 1 || number > 65535 {
			return "", errServer.New("Origin port must be a number from 1 to 65535")
		}
	}
	return u.Scheme + "://" + u.Host, nil
}

// AccountOverride reads the first-enable identity input without creating a collector directory.
func AccountOverride(root string) (*string, error) {
	values, err := readEnv(root)
	if err != nil {
		return nil, err
	}
	if account := values["MORNING_AGENT_SESSION_ACCOUNT_ID"]; account != "" {
		return &account, nil
	}
	return nil, nil
}
