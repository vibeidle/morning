//go:build !windows

package update

import "os"

// ReplaceFile atomically replaces target with staged in the same directory.
func ReplaceFile(staged, target string) error {
	return os.Rename(staged, target)
}

// SyncInstalledVersion updates platform installer metadata after an external binary replacement.
func SyncInstalledVersion(string, string) {}

func updateInstalledDisplayVersion(string, string) {}
