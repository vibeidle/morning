package http

import (
	"syscall"

	"golang.org/x/sys/windows"

	"github.com/vibeidle/morning/pkg/errors"
)

var (
	platformAddrInUseErr        error = windows.WSAEADDRINUSE
	platformListenPermissionErr error = windows.WSAEACCES
)

func isAddrInUse(err error) bool {
	return errors.Is(err, windows.WSAEADDRINUSE) || errors.Is(err, syscall.EADDRINUSE)
}

func isListenPermissionDenied(err error) bool {
	return errors.Is(err, windows.WSAEACCES) || errors.Is(err, syscall.EACCES)
}

func reuseListenerPort(conn syscall.RawConn, enabled bool) error {
	value := 0
	if enabled {
		value = 1
	}
	var optionErr error
	err := conn.Control(func(fd uintptr) {
		optionErr = windows.SetsockoptInt(windows.Handle(fd), windows.SOL_SOCKET, windows.SO_REUSEADDR, value)
	})
	if err != nil {
		return err
	}
	return optionErr
}
