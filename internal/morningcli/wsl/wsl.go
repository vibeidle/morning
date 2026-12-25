// Package wsl provides Windows Subsystem for Linux UNC path parsing, distribution inspection, and liveness gating.
package wsl

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"path"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/errors"
)

const (
	defaultGateTTL = 5 * time.Second
	execTimeout    = 5 * time.Second
)

// DistroInfo describes a running WSL distribution and its validated agent root UNC paths.
type DistroInfo struct {
	Name  string
	User  string
	Home  string
	Roots map[string]string
}

// SupportedAgent reports whether passive WSL collection over 9P is supported for agent.
func SupportedAgent(agent string) bool {
	switch agent {
	case base.LocalAgentClaude, base.LocalAgentCodex, base.LocalAgentPi:
		return true
	default:
		return false
	}
}

// AgentRootEnvKey returns the collector root override environment variable for a WSL-supported agent.
func AgentRootEnvKey(agent string) (string, bool) {
	switch agent {
	case base.LocalAgentClaude:
		return "CLAUDE_CONFIG_DIR", true
	case base.LocalAgentCodex:
		return "CODEX_HOME", true
	case base.LocalAgentPi:
		return "PI_CODING_AGENT_SESSION_DIR", true
	default:
		return "", false
	}
}

// IsUNCPath reports whether p targets a WSL UNC share (\\wsl.localhost\... or \\wsl$\...).
func IsUNCPath(p string) bool {
	_, ok := DistroFromUNCPath(p)
	return ok
}

// DistroFromUNCPath extracts the WSL distribution name from a WSL UNC path.
func DistroFromUNCPath(p string) (string, bool) {
	var rest string
	if len(p) < 2 {
		return "", false
	}
	var sep byte
	switch {
	case p[0] == '\\' && p[1] == '\\':
		sep = '\\'
	case p[0] == '/' && p[1] == '/':
		sep = '/'
	default:
		return "", false
	}
	lower := strings.ToLower(p[2:])
	switch {
	case strings.HasPrefix(lower, "wsl.localhost"+string(sep)):
		rest = p[2+len("wsl.localhost")+1:]
	case strings.HasPrefix(lower, "wsl$"+string(sep)):
		rest = p[2+len("wsl$")+1:]
	default:
		return "", false
	}
	distro, _, _ := strings.Cut(rest, string(sep))
	if sep == '\\' {
		distro, _, _ = strings.Cut(distro, "/")
	} else {
		distro, _, _ = strings.Cut(distro, `\`)
	}
	if distro == "" || distro == "." || distro == ".." {
		return "", false
	}
	return distro, true
}

// SanitizeDistro normalizes a WSL distribution name for directory and account ID safety.
// Already-safe names are returned unchanged; any modified name receives a deterministic short hash suffix to prevent collisions.
func SanitizeDistro(distro string) string {
	if strings.Trim(distro, ".- \t\r\n") == "" {
		return ""
	}
	if isCleanDistroName(distro) {
		return distro
	}
	var b strings.Builder
	b.Grow(len(distro))
	for i := range len(distro) {
		c := distro[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '.' {
			b.WriteByte(c)
		} else {
			b.WriteByte('-')
		}
	}
	cleaned := strings.Trim(b.String(), "-.")
	for strings.Contains(cleaned, "..") {
		cleaned = strings.ReplaceAll(cleaned, "..", "-")
	}
	cleaned = strings.Trim(cleaned, "-.")
	if cleaned == "" {
		cleaned = "wsl"
	}
	sum := sha256.Sum256([]byte(distro))
	return cleaned + "_" + hex.EncodeToString(sum[:4])
}

func isCleanDistroName(distro string) bool {
	if distro == "" || strings.Contains(distro, "..") {
		return false
	}
	first, last := distro[0], distro[len(distro)-1]
	if first == '-' || first == '.' || last == '-' || last == '.' {
		return false
	}
	for i := range len(distro) {
		c := distro[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '.') {
			return false
		}
	}
	return true
}

// LinuxPathToUNC converts a validated POSIX path inside distro to a \\wsl.localhost\<distro>\... UNC path.
// Paths under /mnt are rejected to prevent indexing Windows drives through WSL 9P.
func LinuxPathToUNC(distro, linuxPath string) (string, bool) {
	if distro == "" || strings.ContainsAny(distro, `/\`) || !strings.HasPrefix(linuxPath, "/") {
		return "", false
	}
	cleaned := path.Clean(linuxPath)
	if !strings.HasPrefix(cleaned, "/") || cleaned == "/mnt" || strings.HasPrefix(cleaned, "/mnt/") {
		return "", false
	}
	if cleaned == "/" {
		return `\\wsl.localhost\` + distro, true
	}
	return `\\wsl.localhost\` + distro + strings.ReplaceAll(cleaned, "/", `\`), true
}

// DecodeWSLOutput decodes wsl.exe stdout from UTF-16LE (when BOM or NUL bytes are present) or UTF-8,
// stripping BOM markers and normalizing CRLF line endings to LF.
func DecodeWSLOutput(raw []byte) string {
	var text string
	switch {
	case len(raw) >= 2 && raw[0] == 0xFF && raw[1] == 0xFE:
		text = decodeUTF16LE(raw[2:])
	case bytes.IndexByte(raw, 0) >= 0:
		text = decodeUTF16LE(raw)
	default:
		text = string(bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF}))
	}
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	return text
}

func decodeUTF16LE(raw []byte) string {
	n := len(raw) / 2
	if n == 0 {
		return ""
	}
	units := make([]uint16, n)
	for i := range n {
		units[i] = binary.LittleEndian.Uint16(raw[i*2 : i*2+2])
	}
	return string(utf16.Decode(units))
}

// ParseRunningDistros parses wsl.exe --list --running --quiet output, skipping blanks,
// Docker Desktop helper distributions, and duplicates while preserving order.
func ParseRunningDistros(output string) []string {
	lines := strings.Split(output, "\n")
	seen := make(map[string]bool, len(lines))
	result := make([]string, 0, len(lines))
	for _, line := range lines {
		name := strings.TrimSpace(line)
		if name == "" || strings.EqualFold(name, "docker-desktop") || strings.EqualFold(name, "docker-desktop-data") {
			continue
		}
		key := strings.ToLower(name)
		if seen[key] {
			continue
		}
		seen[key] = true
		result = append(result, name)
	}
	return result
}

func parseInspectOutput(distro, output string) DistroInfo {
	info := DistroInfo{
		Name:  distro,
		Roots: make(map[string]string),
	}
	for line := range strings.SplitSeq(output, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		switch {
		case strings.HasPrefix(line, "USER="):
			info.User = strings.TrimSpace(strings.TrimPrefix(line, "USER="))
		case strings.HasPrefix(line, "HOME="):
			info.Home = strings.TrimSpace(strings.TrimPrefix(line, "HOME="))
		case strings.HasPrefix(line, "ROOT:"):
			rest := strings.TrimPrefix(line, "ROOT:")
			agent, linuxPath, ok := strings.Cut(rest, "=")
			if !ok || !SupportedAgent(agent) {
				continue
			}
			if unc, valid := LinuxPathToUNC(distro, strings.TrimSpace(linuxPath)); valid {
				info.Roots[agent] = unc
			}
		}
	}
	return info
}

// RunningGate returns a thread-safe cached gate checking whether distro is currently running.
func RunningGate(distro string, listRunning func(context.Context) ([]string, error), ttl time.Duration) func(context.Context) error {
	return runningGateWithNow(distro, listRunning, ttl, time.Now)
}

func runningGateWithNow(distro string, listRunning func(context.Context) ([]string, error), ttl time.Duration, now func() time.Time) func(context.Context) error {
	if ttl <= 0 {
		ttl = defaultGateTTL
	}
	if now == nil {
		now = time.Now
	}
	var (
		mu        sync.Mutex
		checkedAt time.Time
		cached    bool
		isRunning bool
	)
	return func(ctx context.Context) error {
		mu.Lock()
		defer mu.Unlock()
		current := now()
		if cached && current.Sub(checkedAt) < ttl {
			if isRunning {
				return nil
			}
			return errors.ErrUnavailable.New(fmt.Sprintf("WSL distribution %s is not running", distro))
		}
		if listRunning == nil {
			return errors.ErrUnavailable.New(fmt.Sprintf("WSL distribution %s is not running", distro))
		}
		running, err := listRunning(ctx)
		if err != nil {
			return errors.ErrUnavailable.Wrap(err, fmt.Sprintf("Cannot verify whether WSL distribution %s is running", distro))
		}
		found := false
		for _, name := range running {
			if strings.EqualFold(name, distro) {
				found = true
				break
			}
		}
		checkedAt = now()
		cached = true
		isRunning = found
		if found {
			return nil
		}
		return errors.ErrUnavailable.New(fmt.Sprintf("WSL distribution %s is not running", distro))
	}
}
