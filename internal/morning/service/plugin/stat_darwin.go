//go:build darwin

package plugin

import (
	"os"
	"syscall"
)

// FileStatMeta extracts inode and ctime nanoseconds from platform file metadata.
func FileStatMeta(info os.FileInfo) (ctimeNs int64, inode uint64, ok bool) {
	if stat, good := info.Sys().(*syscall.Stat_t); good {
		return stat.Ctimespec.Nano(), uint64(stat.Ino), true
	}
	return 0, 0, false
}
