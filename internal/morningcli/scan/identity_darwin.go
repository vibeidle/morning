package scan

import (
	"fmt"
	"os"
	"syscall"
)

// FileIdentity returns device number plus inode, falling back to size and modification time when unavailable to still detect obvious replacements.
func FileIdentity(info os.FileInfo) string {
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		return fmt.Sprintf("%d:%d", stat.Dev, stat.Ino)
	}
	return fmt.Sprintf("%d:%d", info.Size(), info.ModTime().UnixNano())
}

// sourceIdentity matches os.SameFile without retaining the full stat record.
type sourceIdentity struct {
	device, inode uint64
	valid         bool
}

func sourceIdentityOf(info os.FileInfo) sourceIdentity {
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		return sourceIdentity{device: uint64(stat.Dev), inode: uint64(stat.Ino), valid: true}
	}
	return sourceIdentity{}
}

func (a sourceIdentity) same(b sourceIdentity) bool {
	return a.valid && b.valid && a.device == b.device && a.inode == b.inode
}
