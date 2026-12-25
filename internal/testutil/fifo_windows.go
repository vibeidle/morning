//go:build windows

package testutil

import "testing"

// Mkfifo reports that POSIX FIFOs are unavailable on Windows.
func Mkfifo(_ *testing.T, _ string, _ uint32) bool {
	return false
}
