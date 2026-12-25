package update

import (
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var downloadedReleaseNamePattern = regexp.MustCompile(`(?i)^morning[-_]windows[-_]amd64.*\.exe$`)

// InstallStage identifies the coarse step reported during Windows installation.
type InstallStage string

const (
	InstallStageCopy      InstallStage = "copy"
	InstallStageConfigure InstallStage = "configure"
	InstallStageRegister  InstallStage = "register"
	InstallStageLaunch    InstallStage = "launch"
)

// InstallPromptMode describes whether Settle is asking for a fresh install or an upgrade.
type InstallPromptMode int

const (
	InstallPromptFresh InstallPromptMode = iota
	InstallPromptUpgrade
)

// InstallAction represents the user's choice in the Windows Settle dialog.
type InstallAction int

const (
	InstallActionCancel InstallAction = iota
	InstallActionInstall
	InstallActionRunHere
	InstallActionOpenInstalled
)

// InstallPrompt carries the details rendered in the Windows Settle confirmation dialog.
type InstallPrompt struct {
	Mode             InstallPromptMode
	TargetDir        string
	InstalledVersion string
	CurrentVersion   string
	SourceExe        string
}

// InstallPromptResult records the user's choice and optional source cleanup flag.
type InstallPromptResult struct {
	Action       InstallAction
	DeleteSource bool
}

// InstallOptions controls the Windows self-installation routine.
type InstallOptions struct {
	SourceExe  string
	Dir        string
	Version    string
	OnProgress func(percent int, stage InstallStage)
	Env        *InstallEnv
}

// InstallResult describes the completed Windows installation.
type InstallResult struct {
	InstallDir           string
	Executable           string
	ReplacedWhileRunning bool
}

// UninstallOptions controls the Windows uninstall routine.
type UninstallOptions struct {
	InstallDir      string
	ExePath         string
	HomeDir         string
	DeferSelfDelete bool
	Env             *InstallEnv
}

// UninstallResult describes what morning uninstall removed and preserved.
type UninstallResult struct {
	InstallDir         string
	HomeDir            string
	PendingDeletes     []string
	finalizeSelfDelete func() error
}

// SchedulePendingDeletes launches deferred self-deletion for running binaries that were moved aside during uninstall.
func (r UninstallResult) SchedulePendingDeletes() error {
	if r.finalizeSelfDelete == nil {
		return nil
	}
	return r.finalizeSelfDelete()
}

func isDownloadedReleaseName(base string) bool {
	return downloadedReleaseNamePattern.MatchString(base)
}

func isMorningBackupAside(name string) bool {
	lower := strings.ToLower(name)
	return strings.HasPrefix(lower, ".morning.exe.old-") || strings.HasPrefix(lower, ".morning.com.old-")
}

func buildSelfDeleteCmdLine(files []string, emptyDir string) string {
	var body []string
	body = append(body, "ping -n 2 127.0.0.1 >nul")
	for _, f := range files {
		body = append(body, fmt.Sprintf(`del /f /q "%s" 2>nul`, f))
	}
	if emptyDir != "" {
		body = append(body, fmt.Sprintf(`rmdir "%s" 2>nul`, emptyDir))
	}
	var cond strings.Builder
	for _, f := range files {
		fmt.Fprintf(&cond, `if not exist "%s" `, f)
	}
	cond.WriteString("exit 0")
	body = append(body, cond.String())
	return fmt.Sprintf(`cmd.exe /d /c for /L %%i in (1,1,20) do (%s)`, strings.Join(body, " & "))
}

func shouldConsiderSettle(args []string, exe string, env settleEnvState, interactive bool, candidateDirs []string) bool {
	if len(args) > 0 || exe == "" {
		return false
	}
	if IsPortable(exe) {
		return false
	}
	if _, managed := ManagedMarker(exe); managed {
		return false
	}
	if env.ci != "" || env.noInstall == "1" || env.sshConnection != "" || env.sshTTY != "" {
		return false
	}
	if !interactive {
		return false
	}
	if dirInList(filepath.Dir(exe), candidateDirs) {
		return true
	}
	return isDownloadedReleaseName(filepath.Base(exe))
}

type settleSemver struct {
	core [3]uint64
	pre  []string
}

func parseSettleSemver(raw string) (settleSemver, bool) {
	var out settleSemver
	s := strings.TrimSpace(strings.TrimPrefix(raw, "v"))
	if s == "" {
		return out, false
	}
	if idx := strings.IndexByte(s, '+'); idx >= 0 {
		s = s[:idx]
	}
	corePart := s
	if idx := strings.IndexByte(s, '-'); idx >= 0 {
		corePart = s[:idx]
		prePart := s[idx+1:]
		if prePart == "" {
			return out, false
		}
		out.pre = strings.Split(prePart, ".")
		if slices.Contains(out.pre, "") {
			return out, false
		}
	}
	core, ok := releaseVersion("v" + corePart)
	if !ok {
		return out, false
	}
	out.core = core
	return out, true
}

func comparePrereleaseID(a, b string) int {
	aNum, aErr := strconv.ParseUint(a, 10, 64)
	bNum, bErr := strconv.ParseUint(b, 10, 64)
	switch {
	case aErr == nil && bErr == nil:
		if aNum < bNum {
			return -1
		}
		if aNum > bNum {
			return 1
		}
		return 0
	case aErr == nil:
		return -1
	case bErr == nil:
		return 1
	default:
		return strings.Compare(a, b)
	}
}

func compareSettleVersion(candidate, installed string) (int, bool) {
	a, aOK := parseSettleSemver(candidate)
	b, bOK := parseSettleSemver(installed)
	if !aOK || !bOK {
		return 0, false
	}
	for i := range a.core {
		if a.core[i] < b.core[i] {
			return -1, true
		}
		if a.core[i] > b.core[i] {
			return 1, true
		}
	}
	if len(a.pre) == 0 && len(b.pre) == 0 {
		return 0, true
	}
	if len(a.pre) == 0 {
		return 1, true
	}
	if len(b.pre) == 0 {
		return -1, true
	}
	limit := min(len(a.pre), len(b.pre))
	for i := range limit {
		if cmp := comparePrereleaseID(a.pre[i], b.pre[i]); cmp != 0 {
			return cmp, true
		}
	}
	if len(a.pre) < len(b.pre) {
		return -1, true
	}
	if len(a.pre) > len(b.pre) {
		return 1, true
	}
	return 0, true
}
