package daemon

import "golang.org/x/sys/unix"

func lowerPriority() error {
	priority, err := unix.Getpriority(unix.PRIO_PROCESS, 0)
	if err != nil {
		return err
	}
	if priority >= 19 {
		return unix.EPERM
	}
	return unix.Setpriority(unix.PRIO_PROCESS, 0, min(priority+5, 19))
}
