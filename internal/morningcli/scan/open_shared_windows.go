package scan

import (
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// OpenSharedRead opens path with FILE_SHARE_DELETE so active writers can rename or replace the file while open.
func OpenSharedRead(path string) (*os.File, error) {
	target := sharedReadPath(path)
	ptr, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	handle, err := windows.CreateFile(
		ptr,
		windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(handle), path), nil
}

func sharedReadPath(path string) string {
	if len(path) < 248 || !filepath.IsAbs(path) || strings.HasPrefix(path, `\\?\`) {
		return path
	}
	cleaned := filepath.Clean(path)
	if strings.HasPrefix(cleaned, `\\`) {
		return `\\?\UNC\` + strings.TrimPrefix(cleaned, `\\`)
	}
	return `\\?\` + cleaned
}
