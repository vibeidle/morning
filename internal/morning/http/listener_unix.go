//go:build unix

package http

import (
	"syscall"

	"github.com/vibeidle/morning/pkg/errors"
)

var (
	platformAddrInUseErr        error = syscall.EADDRINUSE
	platformListenPermissionErr error = syscall.EACCES
)

func isAddrInUse(err error) bool {
	return errors.Is(err, syscall.EADDRINUSE)
}

func isListenPermissionDenied(err error) bool {
	return errors.Is(err, syscall.EACCES)
}
