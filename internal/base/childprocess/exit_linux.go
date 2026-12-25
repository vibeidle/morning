package childprocess

import (
	"errors"

	"golang.org/x/sys/unix"
)

func observeExit(pid int) {
	var info unix.Siginfo
	for errors.Is(unix.Waitid(unix.P_PID, pid, &info, unix.WEXITED|unix.WNOWAIT, nil), unix.EINTR) {
	}
}
