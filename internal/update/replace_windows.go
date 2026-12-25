//go:build windows

package update

import (
	stderrors "errors"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	replaceRetryWindow = 5 * time.Second
	replaceRetryDelay  = 100 * time.Millisecond
)

// ReplaceFile replaces target with staged on Windows using a unique rename-aside path
// so a running executable can be updated safely without requiring reboot or elevation.
func ReplaceFile(staged, target string) error {
	_, err := replaceFileDetailed(staged, target)
	return err
}

// SyncInstalledVersion updates the Windows Uninstall DisplayVersion when target matches the registered install directory.
func SyncInstalledVersion(exe, version string) {
	updateInstalledDisplayVersion(exe, version)
}

func renameWithRetry(src, dst string) error {
	deadline := time.Now().Add(replaceRetryWindow)
	for {
		err := os.Rename(src, dst)
		if err == nil || !isRetryableSharingError(err) || time.Now().After(deadline) {
			return err
		}
		time.Sleep(replaceRetryDelay)
	}
}

func isRetryableSharingError(err error) bool {
	return stderrors.Is(err, windows.ERROR_SHARING_VIOLATION) || stderrors.Is(err, windows.ERROR_LOCK_VIOLATION)
}

func updateInstalledDisplayVersion(exe, version string) {
	_ = updateUninstallDisplayVersion(registry.CURRENT_USER, defaultUninstallKeyPath, exe, version)
}

func updateUninstallDisplayVersion(root registry.Key, subkey, exe, version string) error {
	if exe == "" || version == "" {
		return nil
	}
	key, err := registry.OpenKey(root, subkey, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	location, _, err := key.GetStringValue("InstallLocation")
	if err != nil {
		return err
	}
	if !sameNormalizedDir(location, filepath.Dir(exe)) {
		return nil
	}
	return key.SetStringValue("DisplayVersion", version)
}
