package update

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func staleAsidePrefix(target string) string {
	return "." + filepath.Base(target) + ".old-"
}

func uniqueAsidePath(target string, pid int) string {
	dir := filepath.Dir(target)
	prefix := staleAsidePrefix(target)
	base := filepath.Join(dir, fmt.Sprintf("%s%d", prefix, pid))
	if _, err := os.Lstat(base); os.IsNotExist(err) {
		return base
	}
	for i := 1; ; i++ {
		candidate := filepath.Join(dir, fmt.Sprintf("%s%d-%d", prefix, pid, i))
		if _, err := os.Lstat(candidate); os.IsNotExist(err) {
			return candidate
		}
	}
}

func cleanupStaleAside(target string) {
	dir := filepath.Dir(target)
	prefix := staleAsidePrefix(target)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if strings.HasPrefix(entry.Name(), prefix) {
			_ = os.Remove(filepath.Join(dir, entry.Name()))
		}
	}
}
