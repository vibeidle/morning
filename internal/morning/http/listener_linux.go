package http

import (
	"syscall"

	"golang.org/x/sys/unix"
)

// Both generations must opt in before binding wildcard and loopback on the same port.
func reuseListenerPort(conn syscall.RawConn, enabled bool) error {
	value := 0
	if enabled {
		value = 1
	}
	var optionErr error
	err := conn.Control(func(fd uintptr) { optionErr = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_REUSEPORT, value) })
	if err != nil {
		return err
	}
	return optionErr
}
