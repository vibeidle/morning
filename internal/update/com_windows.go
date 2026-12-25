//go:build windows

package update

import (
	"path/filepath"

	"golang.org/x/sys/windows"
)

// EnsureCompanion cleans up leftover update backups and writes or updates the sibling morning.com launcher next to exe.
func EnsureCompanion(exe string) error {
	if exe != "" {
		cleanupAllOldAsideFiles(filepath.Dir(exe))
	}
	return ensureCompanionWithLauncher(exe, embeddedComLauncher, knownRestrictedDirs())
}

func knownRestrictedDirs() []string {
	var dirs []string
	for _, id := range []*windows.KNOWNFOLDERID{windows.FOLDERID_Downloads, windows.FOLDERID_Desktop} {
		if path, err := windows.KnownFolderPath(id, 0); err == nil && path != "" {
			dirs = append(dirs, path)
		}
	}
	return dirs
}
