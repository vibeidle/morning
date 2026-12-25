package scan

import (
	"fmt"
	"os"
	"syscall"
)

// FileIdentity uses the creation timestamp supplied by Windows file metadata.
func FileIdentity(info os.FileInfo) string {
	if stat, ok := info.Sys().(*syscall.Win32FileAttributeData); ok {
		return fmt.Sprintf("%d:%d", stat.CreationTime.HighDateTime, stat.CreationTime.LowDateTime)
	}
	return fmt.Sprintf("%d:%d", info.Size(), info.ModTime().UnixNano())
}

// Windows os.SameFile lazily resolves volume/file indexes from the stat record.
type sourceIdentity struct{ info os.FileInfo }

func sourceIdentityOf(info os.FileInfo) sourceIdentity { return sourceIdentity{info: info} }
func (a sourceIdentity) same(b sourceIdentity) bool    { return os.SameFile(a.info, b.info) }
