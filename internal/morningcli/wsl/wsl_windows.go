//go:build windows

package wsl

import (
	"context"
	stderrors "errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"github.com/vibeidle/morning/pkg/errors"
)

const inspectScript = `u="${USER:-$(id -un 2>/dev/null)}"
h="${HOME:-}"
printf 'USER=%s\nHOME=%s\n' "$u" "$h"
check() {
  a="$1"
  p="$2"
  [ -n "$h" ] && [ -d "$p" ] && [ ! -L "$p" ] || return 0
  r=$(readlink -f "$p" 2>/dev/null || (cd "$p" 2>/dev/null && pwd -P))
  case "$r" in
    /mnt/*|/mnt|'') return 0 ;;
    /*) printf 'ROOT:%s=%s\n' "$a" "$r" ;;
  esac
}
check claude "$h/.claude"
check codex "$h/.codex"
check pi "$h/.pi/agent/sessions"
`

// IsUnavailableUNCError reports whether err is a Windows network/share error on a WSL UNC path.
// Callers must check this before os.IsNotExist because Go maps ERROR_BAD_NETPATH (53) to fs.ErrNotExist.
func IsUnavailableUNCError(p string, err error) bool {
	if err == nil || !IsUNCPath(p) {
		return false
	}
	if errno, ok := stderrors.AsType[syscall.Errno](err); ok && isUnavailableErrno(uintptr(errno)) {
		return true
	}
	if errno, ok := stderrors.AsType[windows.Errno](err); ok && isUnavailableErrno(uintptr(errno)) {
		return true
	}
	return false
}

func isUnavailableErrno(code uintptr) bool {
	switch code {
	case 53, 55, 59, 64, 67, 1231:
		return true
	default:
		return false
	}
}

// Available reports whether WSL is installed via a zero-spawn registry check,
// avoiding Windows 11 24H2 installer popups on machines without WSL.
func Available() bool {
	for _, subkey := range []string{
		`SYSTEM\CurrentControlSet\Services\WSLService`,
		`SYSTEM\CurrentControlSet\Services\LxssManager`,
	} {
		key, err := registry.OpenKey(registry.LOCAL_MACHINE, subkey, registry.QUERY_VALUE)
		if err == nil {
			_ = key.Close()
			return true
		}
	}
	return false
}

// ListRunning returns currently running non-Docker WSL distributions.
func ListRunning(ctx context.Context) ([]string, error) {
	if !Available() {
		return nil, nil
	}
	runCtx, cancel := context.WithTimeout(ctx, execTimeout)
	defer cancel()
	cmd := wslCommand(runCtx, "--list", "--running", "--quiet")
	out, err := cmd.Output()
	if err != nil {
		if noRunningMessage(out, err) {
			return nil, nil
		}
		return nil, err
	}
	return ParseRunningDistros(DecodeWSLOutput(out)), nil
}

// InspectDistro resolves the default Linux user, home directory, and validated agent UNC roots inside distro.
func InspectDistro(ctx context.Context, distro string) (DistroInfo, error) {
	if !Available() {
		return DistroInfo{}, errors.ErrUnavailable.New("WSL is not available")
	}
	runCtx, cancel := context.WithTimeout(ctx, execTimeout)
	defer cancel()
	cmd := wslCommand(runCtx, "-d", distro, "--exec", "/bin/sh", "-c", inspectScript)
	out, err := cmd.Output()
	if err != nil {
		return DistroInfo{}, err
	}
	info := parseInspectOutput(distro, DecodeWSLOutput(out))
	for agent, uncPath := range info.Roots {
		fi, statErr := os.Lstat(uncPath)
		if statErr != nil || !fi.IsDir() || fi.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			delete(info.Roots, agent)
		}
	}
	return info, nil
}

func wslCommand(ctx context.Context, args ...string) *exec.Cmd {
	sysDir, err := windows.GetSystemDirectory()
	exe := "wsl.exe"
	if err == nil && sysDir != "" {
		exe = filepath.Join(sysDir, "wsl.exe")
	}
	cmd := exec.CommandContext(ctx, exe, args...)
	if err == nil && sysDir != "" {
		cmd.Dir = sysDir
	}
	cmd.Env = append(os.Environ(), "WSL_UTF8=1")
	cmd.WaitDelay = 2 * time.Second
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	return cmd
}

func noRunningMessage(stdout []byte, err error) bool {
	combined := strings.ToLower(DecodeWSLOutput(stdout))
	if exitErr, ok := stderrors.AsType[*exec.ExitError](err); ok {
		combined += "\n" + strings.ToLower(DecodeWSLOutput(exitErr.Stderr))
	}
	return strings.Contains(combined, "no running distributions") || strings.Contains(combined, "no installed distributions")
}
