package update

import (
	"os"
	"path/filepath"
	"strings"
)

const (
	managedMarkerFile  = ".managed"
	portableMarkerFile = ".portable"
	comTargetSuffix    = "\x00morning-com-target"
)

// AssetName returns the published release binary filename for the given target platform.
func AssetName(goos, goarch string) string {
	name := "morning_" + goos + "_" + goarch
	if goos == "windows" {
		return name + ".exe"
	}
	return name
}

// ManagedMarker reports whether the installation directory contains a .managed marker file
// and returns its trimmed update instruction when present.
func ManagedMarker(exe string) (string, bool) {
	if exe == "" {
		return "", false
	}
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(exe), managedMarkerFile))
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(raw)), true
}

// IsPortable reports whether the installation directory contains a .portable marker file.
func IsPortable(exe string) bool {
	if exe == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(filepath.Dir(exe), portableMarkerFile))
	return err == nil
}

func companionPayload(launcher []byte, exeName string) []byte {
	out := make([]byte, 0, len(launcher)+len(exeName)+len(comTargetSuffix)+1)
	out = append(out, launcher...)
	if exeName != "" && !strings.EqualFold(exeName, "morning.exe") {
		out = append(out, 0)
		out = append(out, exeName...)
		out = append(out, comTargetSuffix...)
	}
	return out
}

func dirInList(dir string, roots []string) bool {
	if dir == "" {
		return false
	}
	cleanDir := filepath.Clean(dir)
	if absDir, err := filepath.Abs(cleanDir); err == nil {
		cleanDir = absDir
	}
	for _, root := range roots {
		if root == "" {
			continue
		}
		cleanRoot := filepath.Clean(root)
		if absRoot, err := filepath.Abs(cleanRoot); err == nil {
			cleanRoot = absRoot
		}
		if strings.EqualFold(cleanDir, cleanRoot) {
			return true
		}
		prefix := cleanRoot
		if !strings.HasSuffix(prefix, string(filepath.Separator)) {
			prefix += string(filepath.Separator)
		}
		if len(cleanDir) > len(prefix) && strings.EqualFold(cleanDir[:len(prefix)], prefix) {
			return true
		}
	}
	return false
}
