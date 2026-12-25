//go:build !darwin && !linux

package plugin

import "os"

// FileStatMeta reports that ctime/inode metadata is unavailable on this platform.
func FileStatMeta(os.FileInfo) (ctimeNs int64, inode uint64, ok bool) {
	return 0, 0, false
}
