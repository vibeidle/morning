package main

import (
	stderrors "errors"
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

// lock holds the exclusive upgrade lock until the file is closed or the process exits.
func lock(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0644)
	if err != nil {
		return nil, err
	}
	if err := windows.LockFileEx(
		windows.Handle(f.Fd()),
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY,
		0,
		1,
		0,
		new(windows.Overlapped),
	); err != nil {
		f.Close()
		return nil, stderrors.New("another upgrade holds the exclusive lock")
	}
	return f, nil
}

func freeSpace(path string, required uint64) error {
	pathPtr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	var available, total, totalFree uint64
	if err := windows.GetDiskFreeSpaceEx(pathPtr, &available, &total, &totalFree); err != nil {
		return err
	}
	if available < required {
		return fmt.Errorf("insufficient disk space: %d bytes available, %d required", available, required)
	}
	return nil
}
