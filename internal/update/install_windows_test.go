//go:build windows

package update

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	stderrors "errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"golang.org/x/sys/windows/registry"
)

func isolatedInstallEnv(t *testing.T) (InstallEnv, string) {
	t.Helper()
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		t.Fatal(err)
	}
	prefix := `Software\vibeidle\morning-test-` + hex.EncodeToString(buf[:])
	t.Cleanup(func() {
		_ = registry.DeleteKey(registry.CURRENT_USER, prefix+`\Uninstall`)
		_ = registry.DeleteKey(registry.CURRENT_USER, prefix+`\AppState`)
		_ = registry.DeleteKey(registry.CURRENT_USER, prefix+`\Environment`)
		_ = registry.DeleteKey(registry.CURRENT_USER, prefix)
	})
	root := t.TempDir()
	installDir := filepath.Join(root, "Programs", "morning")
	startMenuDir := filepath.Join(root, "StartMenu")
	downloadsDir := filepath.Join(root, "Downloads")
	if err := os.MkdirAll(downloadsDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(startMenuDir, 0755); err != nil {
		t.Fatal(err)
	}
	env := InstallEnv{
		RegistryRoot:         registry.CURRENT_USER,
		UninstallKeyPath:     prefix + `\Uninstall`,
		AppStateKeyPath:      prefix + `\AppState`,
		EnvKeyPath:           prefix + `\Environment`,
		DefaultDir:           func() (string, error) { return installDir, nil },
		RestrictedDirs:       func() []string { return []string{downloadsDir} },
		TempDirs:             func() []string { return []string{filepath.Join(root, "Temp")} },
		StartMenuDir:         func() (string, error) { return startMenuDir, nil },
		BroadcastEnv:         func() {},
		NotifyShell:          func() {},
		CreateShortcut:       func(lnk, target string) error { return os.WriteFile(lnk, []byte(target), 0644) },
		Confirm:              func(string, string) bool { return true },
		RunWithProgress:      func(_, _ string, work func(func(int, string)) error) error { return work(func(int, string) {}) },
		Notify:               func(string, string) {},
		LaunchDetached:       func(string) error { return nil },
		IsInteractiveDesktop: func() bool { return true },
		ReadExeVersion:       func(string) string { return "" },
		ScheduleSelfDelete:   func([]string, string) error { return nil },
		UILocale:             func() string { return "en" },
	}
	return env, downloadsDir
}

func TestWindowsInstallSettleAndUninstall(t *testing.T) {
	t.Parallel()
	env, downloadsDir := isolatedInstallEnv(t)
	srcExe := filepath.Join(downloadsDir, "morning_windows_amd64.exe")
	if err := os.WriteFile(srcExe, []byte("v1.0.0-bytes"), 0755); err != nil {
		t.Fatal(err)
	}

	if _, err := Install(t.Context(), InstallOptions{SourceExe: srcExe, Dir: downloadsDir, Version: "v1.0.0", Env: &env}); err == nil {
		t.Fatal("Install inside Downloads must be rejected")
	}

	res, err := Install(t.Context(), InstallOptions{SourceExe: srcExe, Version: "v1.0.0", Env: &env})
	if err != nil {
		t.Fatalf("Install failed: %v", err)
	}
	if _, err := os.Stat(res.Executable); err != nil {
		t.Fatalf("installed exe missing: %v", err)
	}
	wantUninstall := fmt.Sprintf(`"%s" uninstall`, res.Executable)
	if got := readRegistryString(env.RegistryRoot, env.UninstallKeyPath, "UninstallString"); got != wantUninstall {
		t.Fatalf("UninstallString = %q, want %q", got, wantUninstall)
	}
	if got := readRegistryString(env.RegistryRoot, env.UninstallKeyPath, "DisplayVersion"); got != "v1.0.0" {
		t.Fatalf("DisplayVersion = %q, want v1.0.0", got)
	}
	if err := updateUninstallDisplayVersion(env.RegistryRoot, env.UninstallKeyPath, res.Executable, "v1.1.0"); err != nil {
		t.Fatalf("updateUninstallDisplayVersion: %v", err)
	}
	if got := readRegistryString(env.RegistryRoot, env.UninstallKeyPath, "DisplayVersion"); got != "v1.1.0" {
		t.Fatalf("updated DisplayVersion = %q, want v1.1.0", got)
	}

	var launched []string
	env.LaunchDetached = func(exe string) error {
		launched = append(launched, exe)
		return nil
	}
	handled, err := settleWithEnv(t.Context(), nil, srcExe, "v1.0.0", settleEnvState{}, &env)
	if err != nil || !handled || len(launched) != 1 || !sameNormalizedPath(launched[0], res.Executable) {
		t.Fatalf("settle same/older version = (%v, %v, %v)", handled, err, launched)
	}

	newerExe := filepath.Join(downloadsDir, "morning_windows_amd64_v2.exe")
	if err := os.WriteFile(newerExe, []byte("v2.0.0-bytes"), 0755); err != nil {
		t.Fatal(err)
	}
	handled, err = settleWithEnv(t.Context(), nil, newerExe, "v2.0.0", settleEnvState{}, &env)
	if err != nil || !handled {
		t.Fatalf("settle newer version = (%v, %v)", handled, err)
	}
	if got := readRegistryString(env.RegistryRoot, env.UninstallKeyPath, "DisplayVersion"); got != "v2.0.0" {
		t.Fatalf("DisplayVersion after settle upgrade = %q, want v2.0.0", got)
	}

	homeDir := t.TempDir()
	ures, err := Uninstall(t.Context(), UninstallOptions{InstallDir: res.InstallDir, ExePath: res.Executable, HomeDir: homeDir, Env: &env})
	if err != nil {
		t.Fatalf("Uninstall failed: %v", err)
	}
	if ures.HomeDir != homeDir {
		t.Fatalf("Uninstall HomeDir = %q, want %q", ures.HomeDir, homeDir)
	}
	if got := readRegistryString(env.RegistryRoot, env.EnvKeyPath, "Path"); strings.Contains(strings.ToLower(got), strings.ToLower(res.InstallDir)) {
		t.Fatalf("PATH still contains installDir after uninstall: %q", got)
	}
}

func TestWindowsUninstallPreservesSharedDirForeignBackupsAndPreexistingPath(t *testing.T) {
	t.Parallel()
	env, downloadsDir := isolatedInstallEnv(t)
	sharedDir := filepath.Join(t.TempDir(), "Tools")
	if err := os.MkdirAll(sharedDir, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := addUserPathDir(env.RegistryRoot, env.EnvKeyPath, sharedDir, nil); err != nil {
		t.Fatalf("seed preexisting PATH: %v", err)
	}
	srcExe := filepath.Join(downloadsDir, "morning_windows_amd64.exe")
	if err := os.WriteFile(srcExe, []byte("v1.0.0"), 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(t.Context(), InstallOptions{SourceExe: srcExe, Dir: sharedDir, Version: "v1.0.0", Env: &env}); err != nil {
		t.Fatalf("first install into shared dir: %v", err)
	}
	if _, err := Install(t.Context(), InstallOptions{SourceExe: srcExe, Dir: sharedDir, Version: "v1.0.1", Env: &env}); err != nil {
		t.Fatalf("reinstall into shared dir: %v", err)
	}
	foreignBackup := filepath.Join(sharedDir, ".editor.exe.old-42")
	morningBackup := filepath.Join(sharedDir, ".morning.exe.old-99")
	if err := os.WriteFile(foreignBackup, []byte("foreign"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(morningBackup, []byte("morning-old"), 0644); err != nil {
		t.Fatal(err)
	}

	if _, err := Uninstall(t.Context(), UninstallOptions{ExePath: filepath.Join(sharedDir, "morning.exe"), HomeDir: t.TempDir(), Env: &env}); err != nil {
		t.Fatalf("uninstall from shared dir: %v", err)
	}
	if _, err := os.Stat(morningBackup); !os.IsNotExist(err) {
		t.Fatalf("morning backup %s was not removed: %v", morningBackup, err)
	}
	if _, err := os.Stat(foreignBackup); err != nil {
		t.Fatalf("foreign backup %s must be preserved: %v", foreignBackup, err)
	}
	if got := readRegistryString(env.RegistryRoot, env.EnvKeyPath, "Path"); !strings.Contains(strings.ToLower(got), strings.ToLower(sharedDir)) {
		t.Fatalf("pre-existing sharedDir PATH entry was removed: %q", got)
	}
}

func TestWindowsUninstallRefusesUnregisteredPortableCopy(t *testing.T) {
	t.Parallel()
	env, downloadsDir := isolatedInstallEnv(t)
	portableExe := filepath.Join(downloadsDir, "morning.exe")
	keepFile := filepath.Join(downloadsDir, "notes.txt")
	if err := os.WriteFile(portableExe, []byte("portable"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keepFile, []byte("keep"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := addUserPathDir(env.RegistryRoot, env.EnvKeyPath, downloadsDir, nil); err != nil {
		t.Fatal(err)
	}

	if _, err := Uninstall(t.Context(), UninstallOptions{ExePath: portableExe, Env: &env}); err == nil {
		t.Fatal("unregistered portable uninstall must fail")
	}
	if _, err := os.Stat(portableExe); err != nil {
		t.Fatalf("unregistered exe was removed: %v", err)
	}
	if _, err := os.Stat(keepFile); err != nil {
		t.Fatalf("sibling file was removed: %v", err)
	}
	if got := readRegistryString(env.RegistryRoot, env.EnvKeyPath, "Path"); !strings.Contains(strings.ToLower(got), strings.ToLower(downloadsDir)) {
		t.Fatalf("unregistered uninstall modified PATH: %q", got)
	}

	installedDir := filepath.Join(t.TempDir(), "Installed")
	res, err := Install(t.Context(), InstallOptions{SourceExe: portableExe, Dir: installedDir, Version: "v1.0.0", Env: &env})
	if err != nil {
		t.Fatalf("install A: %v", err)
	}
	portableDir := filepath.Join(t.TempDir(), "Portable")
	if err := os.MkdirAll(portableDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(portableDir, ".portable"), nil, 0644); err != nil {
		t.Fatal(err)
	}
	portableCopy := filepath.Join(portableDir, "morning.exe")
	if err := os.WriteFile(portableCopy, []byte("portable-b"), 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := Uninstall(t.Context(), UninstallOptions{ExePath: portableCopy, Env: &env}); err == nil {
		t.Fatal("portable copy uninstall must not remove another registered installation")
	}
	if _, err := os.Stat(res.Executable); err != nil {
		t.Fatalf("registered installation A was removed by portable copy: %v", err)
	}
	if _, err := os.Stat(portableCopy); err != nil {
		t.Fatalf("portable copy B was removed: %v", err)
	}
	if got := readRegistryString(env.RegistryRoot, env.AppStateKeyPath, "InstallLocation"); !sameNormalizedDir(got, installedDir) {
		t.Fatalf("registered InstallLocation was altered: %q", got)
	}
	if got := readRegistryString(env.RegistryRoot, env.EnvKeyPath, "Path"); !strings.Contains(strings.ToLower(got), strings.ToLower(installedDir)) {
		t.Fatalf("registered installation PATH entry was removed by portable copy: %q", got)
	}
}

func TestWindowsInstallShortcutFailureRetryPreservesPathOwnership(t *testing.T) {
	t.Parallel()
	env, downloadsDir := isolatedInstallEnv(t)
	srcExe := filepath.Join(downloadsDir, "morning_windows_amd64.exe")
	if err := os.WriteFile(srcExe, []byte("v1.0.0"), 0755); err != nil {
		t.Fatal(err)
	}
	failOnce := true
	realCreate := env.CreateShortcut
	env.CreateShortcut = func(lnk, target string) error {
		if failOnce {
			failOnce = false
			return stderrors.New("simulated shortcut failure")
		}
		return realCreate(lnk, target)
	}
	if _, err := Install(t.Context(), InstallOptions{SourceExe: srcExe, Version: "v1.0.0", Env: &env}); err == nil {
		t.Fatal("first install with shortcut failure must fail")
	}
	res, err := Install(t.Context(), InstallOptions{SourceExe: srcExe, Version: "v1.0.0", Env: &env})
	if err != nil {
		t.Fatalf("retry install failed: %v", err)
	}
	if got := readRegistryString(env.RegistryRoot, env.EnvKeyPath, "Path"); !strings.Contains(strings.ToLower(got), strings.ToLower(res.InstallDir)) {
		t.Fatalf("retry install did not add installDir to PATH: %q", got)
	}
	if _, err := Uninstall(t.Context(), UninstallOptions{ExePath: res.Executable, Env: &env}); err != nil {
		t.Fatalf("uninstall after retry failed: %v", err)
	}
	if got := readRegistryString(env.RegistryRoot, env.EnvKeyPath, "Path"); strings.Contains(strings.ToLower(got), strings.ToLower(res.InstallDir)) {
		t.Fatalf("PATH still contains installDir after retry+uninstall: %q", got)
	}
}

func TestWindowsSettleDiskVersionAndPartialInstallRepair(t *testing.T) {
	t.Parallel()
	env, downloadsDir := isolatedInstallEnv(t)
	installDir, err := env.DefaultDir()
	if err != nil {
		t.Fatal(err)
	}
	srcV10 := filepath.Join(downloadsDir, "morning_windows_amd64_v10.exe")
	srcV11 := filepath.Join(downloadsDir, "morning_windows_amd64_v11.exe")
	if err := os.WriteFile(srcV10, []byte("v1.0.0"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(srcV11, []byte("v1.1.0"), 0755); err != nil {
		t.Fatal(err)
	}
	res, err := Install(t.Context(), InstallOptions{SourceExe: srcV10, Version: "v1.0.0", Env: &env})
	if err != nil {
		t.Fatal(err)
	}

	var launched []string
	env.LaunchDetached = func(exe string) error {
		launched = append(launched, exe)
		return nil
	}
	env.ReadExeVersion = func(string) string { return "v1.2.0" }
	handled, err := settleWithEnv(t.Context(), nil, srcV11, "v1.1.0", settleEnvState{}, &env)
	if err != nil || !handled || len(launched) != 1 || !sameNormalizedPath(launched[0], res.Executable) {
		t.Fatalf("settle with newer on-disk exe = (%v, %v, %v)", handled, err, launched)
	}
	diskBytes, err := os.ReadFile(res.Executable)
	if err != nil || string(diskBytes) != "v1.0.0" {
		t.Fatalf("settle overwrote newer on-disk exe: %q %v", diskBytes, err)
	}

	_ = registry.DeleteKey(env.RegistryRoot, env.UninstallKeyPath)
	env.ReadExeVersion = func(string) string { return "v1.1.0" }
	handled, err = settleWithEnv(t.Context(), nil, srcV11, "v1.1.0", settleEnvState{}, &env)
	if err != nil || !handled {
		t.Fatalf("settle partial install repair = (%v, %v)", handled, err)
	}
	if got := readRegistryString(env.RegistryRoot, env.UninstallKeyPath, "InstallLocation"); !sameNormalizedDir(got, installDir) {
		t.Fatalf("partial install was not repaired; Uninstall InstallLocation = %q, want %q", got, installDir)
	}
}

func TestWindowsUninstallHoldProcess(t *testing.T) {
	if os.Getenv("MORNING_TEST_HOLD_PROCESS") != "1" {
		return
	}
	var buf [1]byte
	_, _ = os.Stdin.Read(buf[:])
}

func startRunningExeCopy(t *testing.T, exePath string) func() {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exePath, raw, 0755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exePath, "-test.run=^TestWindowsUninstallHoldProcess$")
	cmd.Env = append(os.Environ(), "MORNING_TEST_HOLD_PROCESS=1")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		t.Fatal(err)
	}
	stop := sync.OnceFunc(func() {
		_ = stdin.Close()
		_ = cmd.Wait()
	})
	t.Cleanup(stop)
	return stop
}

func TestWindowsUninstallDeferAndErrorPropagation(t *testing.T) {
	t.Parallel()
	env, downloadsDir := isolatedInstallEnv(t)
	srcExe := filepath.Join(downloadsDir, "morning_windows_amd64.exe")
	if err := os.WriteFile(srcExe, []byte("v1.0.0"), 0755); err != nil {
		t.Fatal(err)
	}
	res, err := Install(t.Context(), InstallOptions{SourceExe: srcExe, Version: "v1.0.0", Env: &env})
	if err != nil {
		t.Fatal(err)
	}
	stopChild := startRunningExeCopy(t, res.Executable)

	scheduled := 0
	env.ScheduleSelfDelete = func([]string, string) error {
		scheduled++
		return nil
	}
	ures, err := Uninstall(t.Context(), UninstallOptions{
		InstallDir:      res.InstallDir,
		DeferSelfDelete: true,
		Env:             &env,
	})
	if err != nil {
		t.Fatalf("deferred uninstall failed: %v", err)
	}
	if scheduled != 0 {
		t.Fatalf("deferred uninstall scheduled immediately (%d times)", scheduled)
	}
	if len(ures.PendingDeletes) == 0 {
		t.Fatal("expected pending delete for running morning.exe")
	}
	if err := ures.SchedulePendingDeletes(); err != nil {
		t.Fatalf("SchedulePendingDeletes failed: %v", err)
	}
	if scheduled != 1 {
		t.Fatalf("SchedulePendingDeletes ran %d times, want 1", scheduled)
	}
	stopChild()
	for _, f := range ures.PendingDeletes {
		_ = os.Remove(f)
	}

	env2, downloadsDir2 := isolatedInstallEnv(t)
	srcExe2 := filepath.Join(downloadsDir2, "morning_windows_amd64.exe")
	if err := os.WriteFile(srcExe2, []byte("v1.0.0"), 0755); err != nil {
		t.Fatal(err)
	}
	res2, err := Install(t.Context(), InstallOptions{SourceExe: srcExe2, Version: "v1.0.0", Env: &env2})
	if err != nil {
		t.Fatal(err)
	}
	stopChild2 := startRunningExeCopy(t, res2.Executable)
	var moved2 []string
	env2.ScheduleSelfDelete = func(files []string, _ string) error {
		moved2 = append(moved2, files...)
		return stderrors.New("synthetic cmd.exe spawn failure")
	}
	if _, err := Uninstall(t.Context(), UninstallOptions{InstallDir: res2.InstallDir, Env: &env2}); err == nil {
		t.Fatal("non-deferred Uninstall must propagate ScheduleSelfDelete error")
	}
	stopChild2()
	for _, f := range moved2 {
		_ = os.Remove(f)
	}
}

func TestEncodeTaskDialogConfigPackedLayout(t *testing.T) {
	t.Parallel()
	enc, err := encodeTaskDialogConfig(taskDialogParams{
		flags:           tdfAllowDialogCancellation | tdfUseHiconMain,
		commonButtons:   tdcbCancelButton,
		windowTitle:     "morning",
		mainIcon:        0x1234,
		mainInstruction: "Install morning",
		content:         "Body text",
		buttons: []taskDialogButton{
			{id: idInstallPromptPrimary, text: "Install"},
			{id: idInstallPromptSecondary, text: "Run from here"},
		},
		defaultButton:    idInstallPromptPrimary,
		verificationText: "Delete this file",
		callback:         0x5678,
	})
	if err != nil {
		t.Fatalf("encodeTaskDialogConfig failed: %v", err)
	}
	if got := binary.LittleEndian.Uint32(enc.buf[0:4]); got != taskDialogConfigSize {
		t.Fatalf("cbSize = %d, want %d", got, taskDialogConfigSize)
	}
	if got := binary.LittleEndian.Uint32(enc.buf[20:24]); got != tdfAllowDialogCancellation|tdfUseHiconMain {
		t.Fatalf("dwFlags = 0x%x", got)
	}
	if got := binary.LittleEndian.Uint32(enc.buf[24:28]); got != tdcbCancelButton {
		t.Fatalf("dwCommonButtons = 0x%x", got)
	}
	if got := binary.LittleEndian.Uint64(enc.buf[36:44]); got != 0x1234 {
		t.Fatalf("hMainIcon = 0x%x, want 0x1234", got)
	}
	if got := binary.LittleEndian.Uint32(enc.buf[60:64]); got != 2 {
		t.Fatalf("cButtons = %d, want 2", got)
	}
	if got := int32(binary.LittleEndian.Uint32(enc.buf[72:76])); got != idInstallPromptPrimary {
		t.Fatalf("nDefaultButton = %d, want %d", got, idInstallPromptPrimary)
	}
	if got := binary.LittleEndian.Uint64(enc.buf[92:100]); got == 0 {
		t.Fatal("pszVerificationText pointer must be set")
	}
	if got := binary.LittleEndian.Uint64(enc.buf[140:148]); got != 0x5678 {
		t.Fatalf("pfCallback = 0x%x, want 0x5678", got)
	}
	if len(enc.btnBytes) != 2*taskDialogButtonSize {
		t.Fatalf("len(btnBytes) = %d, want %d", len(enc.btnBytes), 2*taskDialogButtonSize)
	}
	if got := int32(binary.LittleEndian.Uint32(enc.btnBytes[0:4])); got != idInstallPromptPrimary {
		t.Fatalf("btn[0].id = %d", got)
	}
	if got := int32(binary.LittleEndian.Uint32(enc.btnBytes[taskDialogButtonSize : taskDialogButtonSize+4])); got != idInstallPromptSecondary {
		t.Fatalf("btn[1].id = %d", got)
	}
}

func TestWindowsSettlePromptActionsProgressAndDeleteSource(t *testing.T) {
	t.Parallel()
	env, downloadsDir := isolatedInstallEnv(t)
	srcV1 := filepath.Join(downloadsDir, "morning_windows_amd64.exe")
	if err := os.WriteFile(srcV1, make([]byte, 512*1024), 0755); err != nil {
		t.Fatal(err)
	}

	env.PromptInstall = func(req InstallPrompt) InstallPromptResult {
		if req.Mode != InstallPromptFresh {
			t.Fatalf("expected InstallPromptFresh, got %v", req.Mode)
		}
		return InstallPromptResult{Action: InstallActionCancel}
	}
	handled, err := settleWithEnv(t.Context(), nil, srcV1, "v1.0.0", settleEnvState{}, &env)
	if err != nil || !handled {
		t.Fatalf("cancel fresh install = (%v, %v), want (true, nil)", handled, err)
	}
	if declined := readRegistryString(env.RegistryRoot, env.AppStateKeyPath, "DeclinedInstall"); declined != "" {
		t.Fatalf("cancel must not record DeclinedInstall, got %q", declined)
	}

	var deletedFiles []string
	var deletedDir string
	env.ScheduleSelfDelete = func(files []string, emptyDir string) error {
		deletedFiles = append(deletedFiles, files...)
		deletedDir = emptyDir
		return nil
	}
	var progressPoints []int
	env.RunWithProgress = func(_, _ string, work func(func(int, string)) error) error {
		return work(func(percent int, _ string) {
			progressPoints = append(progressPoints, percent)
		})
	}
	var launched []string
	env.LaunchDetached = func(exe string) error {
		launched = append(launched, exe)
		return nil
	}
	env.PromptInstall = func(req InstallPrompt) InstallPromptResult {
		return InstallPromptResult{Action: InstallActionInstall, DeleteSource: true}
	}
	handled, err = settleWithEnv(t.Context(), nil, srcV1, "v1.0.0", settleEnvState{}, &env)
	if err != nil || !handled {
		t.Fatalf("fresh install with delete = (%v, %v)", handled, err)
	}
	if len(progressPoints) < 4 || progressPoints[len(progressPoints)-1] != 98 {
		t.Fatalf("unexpected progress sequence: %v", progressPoints)
	}
	if len(deletedFiles) != 1 || !sameNormalizedPath(deletedFiles[0], srcV1) || deletedDir != "" {
		t.Fatalf("ScheduleSelfDelete got files=%v emptyDir=%q, want [%s] and empty dir", deletedFiles, deletedDir, srcV1)
	}

	srcV2 := filepath.Join(downloadsDir, "morning_windows_amd64_v2.exe")
	if err := os.WriteFile(srcV2, []byte("v2.0.0-bytes"), 0755); err != nil {
		t.Fatal(err)
	}
	env.ReadExeVersion = func(string) string { return "v1.0.0" }
	deletedFiles = nil
	launched = nil
	env.PromptInstall = func(req InstallPrompt) InstallPromptResult {
		if req.Mode != InstallPromptUpgrade || req.InstalledVersion != "v1.0.0" || req.CurrentVersion != "v2.0.0" {
			t.Fatalf("unexpected upgrade prompt: %+v", req)
		}
		return InstallPromptResult{Action: InstallActionOpenInstalled}
	}
	handled, err = settleWithEnv(t.Context(), nil, srcV2, "v2.0.0", settleEnvState{}, &env)
	if err != nil || !handled || len(launched) != 1 || len(deletedFiles) != 0 {
		t.Fatalf("upgrade open-installed = (%v, %v, launched=%v, deleted=%v)", handled, err, launched, deletedFiles)
	}
	if got := readRegistryString(env.RegistryRoot, env.UninstallKeyPath, "DisplayVersion"); got != "v1.0.0" {
		t.Fatalf("open-installed must not overwrite version, got %q", got)
	}

	env.PromptInstall = func(req InstallPrompt) InstallPromptResult {
		return InstallPromptResult{Action: InstallActionInstall, DeleteSource: true}
	}
	env.LaunchDetached = func(string) error { return stderrors.New("launch failed") }
	handled, err = settleWithEnv(t.Context(), nil, srcV2, "v2.0.0", settleEnvState{}, &env)
	if err == nil || handled {
		t.Fatalf("failed launch must return error, got (%v, %v)", handled, err)
	}
	if len(deletedFiles) != 0 {
		t.Fatalf("failed install/launch must not delete source file: %v", deletedFiles)
	}

	env.LaunchDetached = func(exe string) error {
		launched = append(launched, exe)
		return nil
	}
	handled, err = settleWithEnv(t.Context(), nil, srcV2, "v2.0.0", settleEnvState{}, &env)
	if err != nil || !handled {
		t.Fatalf("upgrade with delete = (%v, %v)", handled, err)
	}
	if len(deletedFiles) != 1 || !sameNormalizedPath(deletedFiles[0], srcV2) || deletedDir != "" {
		t.Fatalf("upgrade ScheduleSelfDelete got files=%v emptyDir=%q", deletedFiles, deletedDir)
	}
	if got := readRegistryString(env.RegistryRoot, env.UninstallKeyPath, "DisplayVersion"); got != "v2.0.0" {
		t.Fatalf("DisplayVersion after upgrade = %q, want v2.0.0", got)
	}

	srcV21Pre := filepath.Join(downloadsDir, "morning_windows_amd64_v21.exe")
	if err := os.WriteFile(srcV21Pre, []byte("v2.1.0-win-bytes"), 0755); err != nil {
		t.Fatal(err)
	}
	env.ReadExeVersion = func(string) string { return "v2.0.0-win" }
	prompted := false
	env.PromptInstall = func(req InstallPrompt) InstallPromptResult {
		prompted = true
		if req.Mode != InstallPromptUpgrade || req.InstalledVersion != "v2.0.0-win" || req.CurrentVersion != "v2.1.0-win" {
			t.Fatalf("unexpected prerelease upgrade prompt: %+v", req)
		}
		return InstallPromptResult{Action: InstallActionInstall}
	}
	handled, err = settleWithEnv(t.Context(), nil, srcV21Pre, "v2.1.0-win", settleEnvState{}, &env)
	if err != nil || !handled || !prompted {
		t.Fatalf("prerelease upgrade settle = (%v, %v, prompted=%v)", handled, err, prompted)
	}
	if got := readRegistryString(env.RegistryRoot, env.UninstallKeyPath, "DisplayVersion"); got != "v2.1.0-win" {
		t.Fatalf("DisplayVersion after prerelease upgrade = %q, want v2.1.0-win", got)
	}

	installDir, err := env.DefaultDir()
	if err != nil {
		t.Fatal(err)
	}
	stopRunning := startRunningExeCopy(t, filepath.Join(installDir, "morning.exe"))
	srcV22 := filepath.Join(downloadsDir, "morning_windows_amd64_v22.exe")
	if err := os.WriteFile(srcV22, []byte("v2.2.0-bytes"), 0755); err != nil {
		t.Fatal(err)
	}
	env.ReadExeVersion = func(string) string { return "v2.1.0-win" }
	var order []string
	env.Notify = func(string, string) { order = append(order, "notify") }
	env.ScheduleSelfDelete = func([]string, string) error {
		order = append(order, "delete")
		return nil
	}
	env.PromptInstall = func(InstallPrompt) InstallPromptResult {
		return InstallPromptResult{Action: InstallActionInstall, DeleteSource: true}
	}
	handled, err = settleWithEnv(t.Context(), nil, srcV22, "v2.2.0", settleEnvState{}, &env)
	stopRunning()
	if err != nil || !handled {
		t.Fatalf("running upgrade settle = (%v, %v)", handled, err)
	}
	if len(order) != 2 || order[0] != "notify" || order[1] != "delete" {
		t.Fatalf("expected notify before ScheduleSelfDelete when replacing running app, got %v", order)
	}
}
