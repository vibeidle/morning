package daemon

import (
	stderrors "errors"
	"io/fs"
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"

	"github.com/vibeidle/morning/pkg/errors"
)

func detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_NO_WINDOW | windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_BREAKAWAY_FROM_JOB,
	}
}

func startDetached(build func() *exec.Cmd) (*exec.Cmd, error) {
	cmd := build()
	err := cmd.Start()
	if err == nil || !stderrors.Is(err, windows.ERROR_ACCESS_DENIED) {
		return cmd, err
	}
	retry := build()
	if retry.SysProcAttr != nil {
		retry.SysProcAttr.CreationFlags &^= windows.CREATE_BREAKAWAY_FROM_JOB
	}
	return retry, retry.Start()
}

func signalChild(cmd *exec.Cmd) {
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

func isConnRefused(err error) bool {
	return stderrors.Is(err, windows.WSAECONNREFUSED)
}

// lockAvailable probes whether the lock file can be acquired; an absent file or an immediately available lock means it has been released.
func lockAvailable(path string) bool {
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if stderrors.Is(err, fs.ErrPermission) {
		file, err = os.Open(path)
	}
	if stderrors.Is(err, fs.ErrNotExist) {
		return true
	}
	if err != nil {
		return false
	}
	defer file.Close()
	if err := windows.LockFileEx(windows.Handle(file.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, new(windows.Overlapped)); err != nil {
		return false
	}
	_ = windows.UnlockFileEx(windows.Handle(file.Fd()), 0, 1, 0, new(windows.Overlapped))
	return true
}

// acquireLock holds an exclusive non-blocking byte-range lock for the daemon's entire lifetime; the OS releases it on process exit.
func acquireLock(path string) (*os.File, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, errors.ErrInternal.Wrap(err, "Cannot open the daemon lock file")
	}
	if err := windows.LockFileEx(windows.Handle(file.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, new(windows.Overlapped)); err != nil {
		_ = file.Close()
		if stderrors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			return nil, ErrAlreadyRunning
		}
		return nil, errors.ErrInternal.Wrap(err, "Cannot lock the daemon lock file")
	}
	return file, nil
}
