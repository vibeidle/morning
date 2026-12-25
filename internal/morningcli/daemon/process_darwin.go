package daemon

import (
	stderrors "errors"
	"io/fs"
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/vibeidle/morning/pkg/errors"
)

func detach(cmd *exec.Cmd)      { cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }
func signalChild(cmd *exec.Cmd) { _ = cmd.Process.Signal(syscall.SIGTERM) }

func startDetached(build func() *exec.Cmd) (*exec.Cmd, error) {
	cmd := build()
	return cmd, cmd.Start()
}

func isConnRefused(err error) bool {
	return stderrors.Is(err, syscall.ECONNREFUSED)
}

// lockAvailable probes whether the lock file can be acquired; an absent file or an immediately available lock means it has been released.
func lockAvailable(path string) bool {
	file, err := os.Open(path)
	if stderrors.Is(err, fs.ErrNotExist) {
		return true
	}
	if err != nil {
		return false
	}
	defer file.Close()
	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return false
	}
	_ = unix.Flock(int(file.Fd()), unix.LOCK_UN)
	return true
}

// acquireLock holds flock for the daemon's entire lifetime; the kernel releases it on process exit.
func acquireLock(path string) (*os.File, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, errors.ErrInternal.Wrap(err, "Cannot open the daemon lock file")
	}
	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = file.Close()
		if stderrors.Is(err, unix.EWOULDBLOCK) || stderrors.Is(err, unix.EAGAIN) {
			return nil, ErrAlreadyRunning
		}
		return nil, errors.ErrInternal.Wrap(err, "Cannot lock the daemon lock file")
	}
	return file, nil
}
