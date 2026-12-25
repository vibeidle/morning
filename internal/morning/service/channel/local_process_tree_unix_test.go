//go:build darwin || linux

package channel

import (
	stderrors "errors"
	"syscall"
)

func processAlive(pid int) bool {
	return !stderrors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}

func forceKillPID(pid int) {
	_ = syscall.Kill(pid, syscall.SIGKILL)
}
