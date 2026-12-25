//go:build windows

package update

import (
	"cmp"
	"context"
	stderrors "errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"github.com/vibeidle/morning/internal/desktop/locales"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/version"
)

var (
	installUser32                 = windows.NewLazySystemDLL("user32.dll")
	installShell32                = windows.NewLazySystemDLL("shell32.dll")
	procInstallMessageBoxW        = installUser32.NewProc("MessageBoxW")
	procGetProcessWindowStation   = installUser32.NewProc("GetProcessWindowStation")
	procGetUserObjectInformationW = installUser32.NewProc("GetUserObjectInformationW")
	procSHChangeNotify            = installShell32.NewProc("SHChangeNotify")
)

const (
	defaultUninstallKeyPath = `Software\Microsoft\Windows\CurrentVersion\Uninstall\com.vibeidle.morning`
	defaultAppStateKeyPath  = `Software\vibeidle\morning`
	defaultEnvKeyPath       = `Environment`
	startMenuShortcutName   = "morning.lnk"

	mbOK              = 0x00000000
	mbYesNo           = 0x00000004
	mbIconInformation = 0x00000040
	mbIconQuestion    = 0x00000020
	mbSetForeground   = 0x00010000
	idYes             = 6
	uoiFlags          = 1
	wsfVisible        = 0x0001
	shcneAssocChanged = 0x08000000
	shcnfIDList       = 0x0000
)

type userObjectFlags struct {
	inherit  int32
	reserved int32
	flags    uint32
}

// InstallEnv supplies injectable Windows integration boundaries for isolated tests.
type InstallEnv struct {
	RegistryRoot         registry.Key
	UninstallKeyPath     string
	AppStateKeyPath      string
	EnvKeyPath           string
	DefaultDir           func() (string, error)
	RestrictedDirs       func() []string
	TempDirs             func() []string
	StartMenuDir         func() (string, error)
	BroadcastEnv         func()
	NotifyShell          func()
	CreateShortcut       func(lnkPath, targetExe string) error
	Confirm              func(title, message string) bool
	PromptInstall        func(req InstallPrompt) InstallPromptResult
	RunWithProgress      func(instruction, initialMessage string, work func(report func(percent int, message string)) error) error
	Notify               func(title, message string)
	LaunchDetached       func(exe string) error
	IsInteractiveDesktop func() bool
	ReadExeVersion       func(path string) string
	ScheduleSelfDelete   func(files []string, emptyDir string) error
	UILocale             func() string
}

func (e *InstallEnv) withDefaults() InstallEnv {
	var out InstallEnv
	if e != nil {
		out = *e
	}
	if out.RegistryRoot == 0 {
		out.RegistryRoot = registry.CURRENT_USER
	}
	out.UninstallKeyPath = cmp.Or(out.UninstallKeyPath, defaultUninstallKeyPath)
	out.AppStateKeyPath = cmp.Or(out.AppStateKeyPath, defaultAppStateKeyPath)
	out.EnvKeyPath = cmp.Or(out.EnvKeyPath, defaultEnvKeyPath)
	if out.DefaultDir == nil {
		out.DefaultDir = defaultInstallDir
	}
	if out.RestrictedDirs == nil {
		out.RestrictedDirs = knownRestrictedDirs
	}
	if out.TempDirs == nil {
		out.TempDirs = func() []string { return []string{os.TempDir()} }
	}
	if out.StartMenuDir == nil {
		out.StartMenuDir = defaultStartMenuProgramsDir
	}
	if out.BroadcastEnv == nil {
		out.BroadcastEnv = broadcastEnvironmentChange
	}
	if out.NotifyShell == nil {
		out.NotifyShell = notifyShellIconChange
	}
	if out.CreateShortcut == nil {
		out.CreateShortcut = createStartMenuShortcut
	}
	if out.Confirm == nil {
		out.Confirm = showYesNoDialog
	}
	if out.PromptInstall == nil {
		if e != nil && e.Confirm != nil {
			confirm := e.Confirm
			out.PromptInstall = func(req InstallPrompt) InstallPromptResult {
				if confirm("morning", req.TargetDir) {
					return InstallPromptResult{Action: InstallActionInstall}
				}
				if req.Mode == InstallPromptUpgrade {
					return InstallPromptResult{Action: InstallActionOpenInstalled}
				}
				return InstallPromptResult{Action: InstallActionRunHere}
			}
		} else {
			out.PromptInstall = showInstallPromptDialog
		}
	}
	if out.RunWithProgress == nil {
		out.RunWithProgress = runTaskDialogProgress
	}
	if out.Notify == nil {
		out.Notify = showInfoDialog
	}
	if out.LaunchDetached == nil {
		out.LaunchDetached = launchDetachedExe
	}
	if out.IsInteractiveDesktop == nil {
		out.IsInteractiveDesktop = isInteractiveWindowsDesktop
	}
	if out.ReadExeVersion == nil {
		out.ReadExeVersion = readExecutableVersion
	}
	if out.ScheduleSelfDelete == nil {
		out.ScheduleSelfDelete = scheduleSelfDelete
	}
	if out.UILocale == nil {
		out.UILocale = windowsUILocale
	}
	return out
}

func defaultInstallDir() (string, error) {
	localAppData, err := windows.KnownFolderPath(windows.FOLDERID_LocalAppData, windows.KF_FLAG_CREATE)
	if err != nil {
		return "", err
	}
	return filepath.Join(localAppData, "Programs", "morning"), nil
}

func defaultStartMenuProgramsDir() (string, error) {
	return windows.KnownFolderPath(windows.FOLDERID_Programs, windows.KF_FLAG_CREATE)
}

func notifyShellIconChange() {
	_, _, _ = procSHChangeNotify.Call(shcneAssocChanged, shcnfIDList, 0, 0)
}

func isInteractiveWindowsDesktop() bool {
	station, _, _ := procGetProcessWindowStation.Call()
	if station == 0 {
		return false
	}
	var info userObjectFlags
	var needed uint32
	ok, _, _ := procGetUserObjectInformationW.Call(
		station,
		uoiFlags,
		uintptr(unsafe.Pointer(&info)),
		unsafe.Sizeof(info),
		uintptr(unsafe.Pointer(&needed)),
	)
	return ok != 0 && info.flags&wsfVisible != 0
}

func showYesNoDialog(title, message string) bool {
	titlePtr, err := windows.UTF16PtrFromString(title)
	if err != nil {
		return false
	}
	msgPtr, err := windows.UTF16PtrFromString(message)
	if err != nil {
		return false
	}
	ret, _, _ := procInstallMessageBoxW.Call(
		0,
		uintptr(unsafe.Pointer(msgPtr)),
		uintptr(unsafe.Pointer(titlePtr)),
		mbYesNo|mbIconQuestion|mbSetForeground,
	)
	return ret == idYes
}

func showInfoDialog(title, message string) {
	titlePtr, err := windows.UTF16PtrFromString(title)
	if err != nil {
		return
	}
	msgPtr, err := windows.UTF16PtrFromString(message)
	if err != nil {
		return
	}
	_, _, _ = procInstallMessageBoxW.Call(
		0,
		uintptr(unsafe.Pointer(msgPtr)),
		uintptr(unsafe.Pointer(titlePtr)),
		mbOK|mbIconInformation|mbSetForeground,
	)
}

func launchDetachedExe(exe string) error {
	cmd := exec.Command(exe)
	cmd.Dir = filepath.Dir(exe)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP,
	}
	return cmd.Start()
}

func copyToTempFile(src, dir, pattern string, onProgress func(copied, total int64)) (string, error) {
	in, err := os.Open(src)
	if err != nil {
		return "", err
	}
	defer in.Close()
	var total int64
	if info, statErr := in.Stat(); statErr == nil {
		total = info.Size()
	}
	tmp, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return "", err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	buf := make([]byte, 256*1024)
	var copied int64
	for {
		n, readErr := in.Read(buf)
		if n > 0 {
			if _, writeErr := tmp.Write(buf[:n]); writeErr != nil {
				_ = tmp.Close()
				return "", writeErr
			}
			copied += int64(n)
			if onProgress != nil {
				onProgress(copied, total)
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			_ = tmp.Close()
			return "", readErr
		}
	}
	if err := tmp.Chmod(0755); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	cleanup = false
	return tmpPath, nil
}

func replaceFileDetailed(staged, target string) (bool, error) {
	cleanupStaleAside(target)
	aside := ""
	if _, err := os.Lstat(target); err == nil {
		aside = uniqueAsidePath(target, os.Getpid())
		if err := renameWithRetry(target, aside); err != nil {
			return false, fmt.Errorf("move current %s aside: %w", target, err)
		}
	} else if !stderrors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if err := renameWithRetry(staged, target); err != nil {
		if aside != "" {
			_ = renameWithRetry(aside, target)
		}
		return false, fmt.Errorf("move staged file into %s: %w", target, err)
	}
	replacedWhileRunning := false
	if aside != "" {
		if err := os.Remove(aside); err != nil && !stderrors.Is(err, os.ErrNotExist) {
			replacedWhileRunning = true
		}
	}
	return replacedWhileRunning, nil
}

// Install installs morning.exe, morning.com, user PATH entry, Start Menu shortcut,
// and Windows Installed Apps registration into the chosen directory.
func Install(_ context.Context, opts InstallOptions) (InstallResult, error) {
	env := opts.Env.withDefaults()
	srcExe := opts.SourceExe
	if srcExe == "" {
		var err error
		srcExe, err = os.Executable()
		if err != nil {
			return InstallResult{}, err
		}
	}
	srcExe, err := filepath.Abs(srcExe)
	if err != nil {
		return InstallResult{}, err
	}
	dir := strings.TrimSpace(opts.Dir)
	if dir == "" {
		dir, err = env.DefaultDir()
		if err != nil {
			return InstallResult{}, err
		}
	}
	dir, err = filepath.Abs(filepath.Clean(dir))
	if err != nil {
		return InstallResult{}, err
	}
	if dirInList(dir, env.RestrictedDirs()) {
		return InstallResult{}, errors.ErrInvalidArgument.New("Cannot install morning inside Downloads or Desktop; choose another directory.")
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return InstallResult{}, errors.ErrUnavailable.New(fmt.Sprintf("Cannot create install directory %s: %v", dir, err))
	}
	reportProgress := func(percent int, stage InstallStage) {
		if opts.OnProgress != nil {
			opts.OnProgress(percent, stage)
		}
	}
	reportProgress(2, InstallStageCopy)
	dstExe := filepath.Join(dir, "morning.exe")
	replacedWhileRunning := false
	if !sameNormalizedPath(srcExe, dstExe) {
		staged, err := copyToTempFile(srcExe, dir, ".morning-install-*", func(copied, total int64) {
			if total <= 0 {
				return
			}
			pct := 2 + int(copied*70/total)
			reportProgress(min(pct, 72), InstallStageCopy)
		})
		if err != nil {
			return InstallResult{}, errors.ErrUnavailable.New(fmt.Sprintf("Cannot write to install directory %s: %v", dir, err))
		}
		replacedWhileRunning, err = replaceFileDetailed(staged, dstExe)
		if err != nil {
			_ = os.Remove(staged)
			return InstallResult{}, err
		}
	}
	reportProgress(78, InstallStageConfigure)
	if err := ensureCompanionWithLauncher(dstExe, embeddedComLauncher, env.RestrictedDirs()); err != nil {
		return InstallResult{}, err
	}
	startMenuDir, err := env.StartMenuDir()
	if err != nil {
		return InstallResult{}, err
	}
	lnkPath := filepath.Join(startMenuDir, startMenuShortcutName)
	if err := env.CreateShortcut(lnkPath, dstExe); err != nil {
		return InstallResult{}, err
	}
	reportProgress(88, InstallStageRegister)
	ver := cmp.Or(strings.TrimSpace(opts.Version), version.Current())
	if err := writeUninstallRegistration(env.RegistryRoot, env.UninstallKeyPath, dir, dstExe, ver); err != nil {
		return InstallResult{}, err
	}
	existingLoc := readRegistryString(env.RegistryRoot, env.AppStateKeyPath, "InstallLocation")
	existingPathAdded, hasExistingPathAdded := readRegistryDWord(env.RegistryRoot, env.AppStateKeyPath, "PathAdded")
	pathAdded, err := addUserPathDir(env.RegistryRoot, env.EnvKeyPath, dir, env.BroadcastEnv)
	if err != nil {
		return InstallResult{}, err
	}
	storedPathAdded := uint32(0)
	if sameNormalizedDir(existingLoc, dir) && hasExistingPathAdded {
		if existingPathAdded == 1 || pathAdded {
			storedPathAdded = 1
		}
	} else if pathAdded {
		storedPathAdded = 1
	}
	if err := writeAppStateInstallLocation(env.RegistryRoot, env.AppStateKeyPath, dir, storedPathAdded); err != nil {
		if pathAdded {
			_ = removeUserPathDir(env.RegistryRoot, env.EnvKeyPath, dir, env.BroadcastEnv)
		}
		return InstallResult{}, err
	}
	env.NotifyShell()
	reportProgress(95, InstallStageRegister)
	return InstallResult{
		InstallDir:           dir,
		Executable:           dstExe,
		ReplacedWhileRunning: replacedWhileRunning,
	}, nil
}

func writeUninstallRegistration(root registry.Key, keyPath, dir, exe, ver string) error {
	key, _, err := registry.CreateKey(root, keyPath, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	for name, val := range map[string]string{
		"DisplayName":     "morning",
		"DisplayIcon":     exe + ",0",
		"DisplayVersion":  ver,
		"Publisher":       "vibeidle",
		"InstallLocation": dir,
		"UninstallString": fmt.Sprintf(`"%s" uninstall`, exe),
	} {
		if err := key.SetStringValue(name, val); err != nil {
			return err
		}
	}
	if err := key.SetDWordValue("NoModify", 1); err != nil {
		return err
	}
	return key.SetDWordValue("NoRepair", 1)
}

func writeAppStateInstallLocation(root registry.Key, keyPath, dir string, pathAdded uint32) error {
	key, _, err := registry.CreateKey(root, keyPath, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	_ = key.DeleteValue("DeclinedInstall")
	if err := key.SetDWordValue("PathAdded", pathAdded); err != nil {
		return err
	}
	return key.SetStringValue("InstallLocation", dir)
}

func readRegistryDWord(root registry.Key, keyPath, name string) (uint32, bool) {
	key, err := registry.OpenKey(root, keyPath, registry.QUERY_VALUE)
	if err != nil {
		return 0, false
	}
	defer key.Close()
	val, _, err := key.GetIntegerValue(name)
	if err != nil {
		return 0, false
	}
	return uint32(val), true
}

func readRegistryString(root registry.Key, keyPath, name string) string {
	key, err := registry.OpenKey(root, keyPath, registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer key.Close()
	val, _, err := key.GetStringValue(name)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(val)
}

func writeDeclinedInstall(root registry.Key, keyPath, exe string) {
	key, _, err := registry.CreateKey(root, keyPath, registry.SET_VALUE)
	if err != nil {
		return
	}
	defer key.Close()
	_ = key.SetStringValue("DeclinedInstall", exe)
}

func sameNormalizedPath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	cleanA := filepath.Clean(a)
	cleanB := filepath.Clean(b)
	if absA, err := filepath.Abs(cleanA); err == nil {
		cleanA = absA
	}
	if absB, err := filepath.Abs(cleanB); err == nil {
		cleanB = absB
	}
	return strings.EqualFold(cleanA, cleanB)
}

func sameNormalizedDir(a, b string) bool {
	return sameNormalizedPath(a, b)
}

func settlePlatform(ctx context.Context, args []string, envState settleEnvState) (bool, error) {
	exe, err := os.Executable()
	if err != nil {
		return false, nil
	}
	return settleWithEnv(ctx, args, exe, version.Current(), envState, nil)
}

func settleWithEnv(ctx context.Context, args []string, exe, currentVersion string, envState settleEnvState, installEnv *InstallEnv) (bool, error) {
	env := installEnv.withDefaults()
	candidateDirs := append(append([]string{}, env.RestrictedDirs()...), env.TempDirs()...)
	if !shouldConsiderSettle(args, exe, envState, env.IsInteractiveDesktop(), candidateDirs) {
		return false, nil
	}
	exe, err := filepath.Abs(exe)
	if err != nil {
		return false, nil
	}
	defaultDir, err := env.DefaultDir()
	if err != nil {
		return false, nil
	}
	existingDir := readRegistryString(env.RegistryRoot, env.AppStateKeyPath, "InstallLocation")
	if existingDir == "" {
		existingDir = defaultDir
	}
	existingExe := filepath.Join(existingDir, "morning.exe")
	if sameNormalizedPath(exe, existingExe) {
		return false, nil
	}
	msgs := locales.In(env.UILocale())
	stageMessage := func(stage InstallStage) string {
		switch stage {
		case InstallStageConfigure:
			return msgs.WinInstallStepConfigure()
		case InstallStageRegister:
			return msgs.WinInstallStepRegister()
		case InstallStageLaunch:
			return msgs.WinInstallStepLaunch()
		default:
			return msgs.WinInstallStepCopy()
		}
	}
	runInstallAndLaunch := func(targetDir string, upgrade, deleteSource bool) error {
		title := msgs.WinInstallProgressTitle()
		if upgrade {
			title = msgs.WinUpgradeProgressTitle()
		}
		var res InstallResult
		err := env.RunWithProgress(title, msgs.WinInstallStepCopy(), func(report func(percent int, message string)) error {
			var installErr error
			res, installErr = Install(ctx, InstallOptions{
				SourceExe: exe,
				Dir:       targetDir,
				Version:   currentVersion,
				OnProgress: func(percent int, stage InstallStage) {
					report(percent, stageMessage(stage))
				},
				Env: &env,
			})
			if installErr != nil {
				return installErr
			}
			if !res.ReplacedWhileRunning {
				report(98, msgs.WinInstallStepLaunch())
				if launchErr := env.LaunchDetached(res.Executable); launchErr != nil {
					return launchErr
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		if res.ReplacedWhileRunning {
			env.Notify("morning", msgs.WinUpgradeRestartNotice())
		}
		if deleteSource && !sameNormalizedPath(exe, res.Executable) {
			_ = env.ScheduleSelfDelete([]string{exe}, "")
		}
		return nil
	}

	if _, err := os.Stat(existingExe); err == nil {
		hasUninstallReg := sameNormalizedDir(readRegistryString(env.RegistryRoot, env.UninstallKeyPath, "InstallLocation"), existingDir)
		installedVer := strings.TrimSpace(env.ReadExeVersion(existingExe))
		if installedVer == "" && hasUninstallReg {
			installedVer = readRegistryString(env.RegistryRoot, env.UninstallKeyPath, "DisplayVersion")
		}
		verCmp, verComparable := compareSettleVersion(currentVersion, installedVer)
		if verComparable && verCmp < 0 {
			if err := env.LaunchDetached(existingExe); err != nil {
				return false, err
			}
			return true, nil
		}
		shouldPromptUpgrade := installedVer == "" || (verComparable && verCmp > 0) || (!verComparable && !strings.EqualFold(strings.TrimSpace(currentVersion), installedVer))
		if shouldPromptUpgrade {
			choice := env.PromptInstall(InstallPrompt{
				Mode:             InstallPromptUpgrade,
				TargetDir:        existingDir,
				InstalledVersion: installedVer,
				CurrentVersion:   currentVersion,
				SourceExe:        exe,
			})
			switch choice.Action {
			case InstallActionCancel:
				return true, nil
			case InstallActionOpenInstalled:
				if err := env.LaunchDetached(existingExe); err != nil {
					return false, err
				}
				return true, nil
			default:
				if err := runInstallAndLaunch(existingDir, true, choice.DeleteSource); err != nil {
					return false, err
				}
				return true, nil
			}
		}
		if !hasUninstallReg {
			if err := runInstallAndLaunch(existingDir, false, false); err != nil {
				return false, err
			}
			return true, nil
		}
		if err := env.LaunchDetached(existingExe); err != nil {
			return false, err
		}
		return true, nil
	}
	declined := readRegistryString(env.RegistryRoot, env.AppStateKeyPath, "DeclinedInstall")
	if declined != "" && sameNormalizedPath(declined, exe) {
		return false, nil
	}
	choice := env.PromptInstall(InstallPrompt{
		Mode:           InstallPromptFresh,
		TargetDir:      defaultDir,
		CurrentVersion: currentVersion,
		SourceExe:      exe,
	})
	switch choice.Action {
	case InstallActionCancel:
		return true, nil
	case InstallActionRunHere:
		writeDeclinedInstall(env.RegistryRoot, env.AppStateKeyPath, exe)
		return false, nil
	default:
		if err := runInstallAndLaunch(defaultDir, false, choice.DeleteSource); err != nil {
			return false, err
		}
		return true, nil
	}
}

// Uninstall removes Windows shortcuts, registry entries, PATH entry, morning.com,
// and schedules self-removal of the running executable while preserving MORNING_HOME data.
func Uninstall(_ context.Context, opts UninstallOptions) (UninstallResult, error) {
	env := opts.Env.withDefaults()
	appStateLoc := readRegistryString(env.RegistryRoot, env.AppStateKeyPath, "InstallLocation")
	uninstallLoc := readRegistryString(env.RegistryRoot, env.UninstallKeyPath, "InstallLocation")
	pathAdded, hasPathAdded := readRegistryDWord(env.RegistryRoot, env.AppStateKeyPath, "PathAdded")

	installDir := strings.TrimSpace(opts.InstallDir)
	explicitDir := installDir != ""
	if !explicitDir {
		installDir = cmp.Or(appStateLoc, uninstallLoc)
	}
	if installDir == "" {
		return UninstallResult{}, errors.ErrNotFound.New("morning is not installed in a managed directory")
	}
	installDir, err := filepath.Abs(filepath.Clean(installDir))
	if err != nil {
		return UninstallResult{}, err
	}
	if !explicitDir {
		exe := strings.TrimSpace(opts.ExePath)
		if exe == "" {
			exe, err = os.Executable()
			if err != nil {
				return UninstallResult{}, err
			}
		}
		exe, err = filepath.Abs(exe)
		if err != nil {
			return UninstallResult{}, err
		}
		if !sameNormalizedDir(filepath.Dir(exe), installDir) {
			return UninstallResult{}, errors.ErrInvalidArgument.New("This portable copy is not the installed morning binary; run uninstall from the installed morning instead.")
		}
	}

	shouldRemovePath := sameNormalizedDir(appStateLoc, installDir) && hasPathAdded && pathAdded == 1

	if startMenuDir, err := env.StartMenuDir(); err == nil && startMenuDir != "" {
		_ = os.Remove(filepath.Join(startMenuDir, startMenuShortcutName))
	}
	if shouldRemovePath {
		if err := removeUserPathDir(env.RegistryRoot, env.EnvKeyPath, installDir, env.BroadcastEnv); err != nil {
			return UninstallResult{}, err
		}
	}

	var pendingDeletes []string
	for _, base := range []string{"morning.com", "morning.exe"} {
		target := filepath.Join(installDir, base)
		if _, err := os.Lstat(target); err != nil {
			continue
		}
		if err := os.Remove(target); err != nil {
			moved, moveErr := moveRunningFileForCleanup(target, base)
			if moveErr != nil {
				return UninstallResult{}, fmt.Errorf("move running %s for cleanup: %w", base, moveErr)
			}
			pendingDeletes = append(pendingDeletes, moved)
		}
	}
	cleanupAllOldAsideFiles(installDir)
	_ = os.Remove(installDir)

	res := UninstallResult{
		InstallDir:     installDir,
		HomeDir:        opts.HomeDir,
		PendingDeletes: pendingDeletes,
	}
	if len(pendingDeletes) > 0 {
		finalize := func() error {
			return env.ScheduleSelfDelete(pendingDeletes, installDir)
		}
		if opts.DeferSelfDelete {
			res.finalizeSelfDelete = finalize
		} else if err := finalize(); err != nil {
			return UninstallResult{}, fmt.Errorf("schedule self-delete: %w", err)
		}
	}
	_ = registry.DeleteKey(env.RegistryRoot, env.UninstallKeyPath)
	_ = registry.DeleteKey(env.RegistryRoot, env.AppStateKeyPath)
	if parent := filepath.Dir(env.AppStateKeyPath); parent != "." && parent != "" {
		_ = deleteRegistryKeyIfEmpty(env.RegistryRoot, parent)
	}
	return res, nil
}

func moveRunningFileForCleanup(target, base string) (string, error) {
	tempDest := filepath.Join(os.TempDir(), fmt.Sprintf("morning-uninstall-%d-%s", os.Getpid(), base))
	if err := renameWithRetry(target, tempDest); err == nil {
		return tempDest, nil
	}
	aside := uniqueAsidePath(target, os.Getpid())
	if err := renameWithRetry(target, aside); err != nil {
		return "", err
	}
	return aside, nil
}

func deleteRegistryKeyIfEmpty(root registry.Key, keyPath string) error {
	key, err := registry.OpenKey(root, keyPath, registry.ENUMERATE_SUB_KEYS|registry.QUERY_VALUE)
	if err != nil {
		return err
	}
	info, statErr := key.Stat()
	_ = key.Close()
	if statErr != nil || info.SubKeyCount > 0 || info.ValueCount > 0 {
		return nil
	}
	return registry.DeleteKey(root, keyPath)
}

func cleanupAllOldAsideFiles(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if isMorningBackupAside(entry.Name()) {
			_ = os.Remove(filepath.Join(dir, entry.Name()))
		}
	}
}

func scheduleSelfDelete(files []string, emptyDir string) error {
	cmd := exec.Command("cmd.exe")
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CmdLine:       buildSelfDeleteCmdLine(files, emptyDir),
		CreationFlags: windows.CREATE_NO_WINDOW | windows.CREATE_NEW_PROCESS_GROUP,
	}
	return cmd.Start()
}
