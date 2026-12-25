package daemon

import (
	"os"

	"golang.org/x/sys/unix"
)

// lowerPriority applies nice to an isolated process group so it covers every Linux thread but not the parent.
// The raw getpriority result is 20 minus the nice value that setpriority expects.
func lowerPriority() error {
	pid := os.Getpid()
	priority, err := unix.Getpriority(unix.PRIO_PROCESS, pid)
	if err != nil {
		return err
	}
	if 20-priority >= 19 {
		return unix.EPERM
	}
	if unix.Getpgrp() != pid {
		if err := unix.Setpgid(0, 0); err != nil {
			return err
		}
	}
	return unix.Setpriority(unix.PRIO_PGRP, pid, min(20-priority+5, 19))
}
