package agentchannel

import (
	"os"

	"golang.org/x/sys/unix"
)

// open opens files/fileID one segment at a time from the HOME descriptor, rejecting symbolic links at any level.
// After opening, type checks and reads use only that descriptor to prevent path replacement between checking and reading.
func (f fileServer) open(fileID string) (*os.File, os.FileInfo, error) {
	homeFD, err := unix.Open(f.home, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, os.ErrNotExist
	}
	defer unix.Close(homeFD)
	dirFD, err := unix.Openat(homeFD, "files", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, os.ErrNotExist
	}
	defer unix.Close(dirFD)
	fd, err := unix.Openat(dirFD, fileID, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, os.ErrNotExist
	}
	file := os.NewFile(uintptr(fd), fileID)
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		_ = file.Close()
		return nil, nil, os.ErrNotExist
	}
	return file, info, nil
}
