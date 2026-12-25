package childprocess

import (
	"errors"

	"golang.org/x/sys/unix"
)

func observeExit(pid int) {
	queue, err := unix.Kqueue()
	if err != nil {
		return
	}
	defer unix.Close(queue)
	unix.CloseOnExec(queue)
	change := []unix.Kevent_t{{Ident: uint64(pid), Filter: unix.EVFILT_PROC, Flags: unix.EV_ADD | unix.EV_ONESHOT, Fflags: unix.NOTE_EXIT}}
	for {
		if _, err := unix.Kevent(queue, change, nil, nil); !errors.Is(err, unix.EINTR) {
			if err != nil {
				return
			}
			break
		}
	}
	var event [1]unix.Kevent_t
	for {
		if _, err := unix.Kevent(queue, nil, event[:], nil); !errors.Is(err, unix.EINTR) {
			return
		}
	}
}
