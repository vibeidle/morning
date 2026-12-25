//go:build !windows

package testutil

import (
	"syscall"
	"testing"
)

// Mkfifo creates a named pipe at path on POSIX systems and returns true.
func Mkfifo(t *testing.T, path string, mode uint32) bool {
	t.Helper()
	if err := syscall.Mkfifo(path, mode); err != nil {
		t.Fatalf("mkfifo %s: %v", path, err)
	}
	return true
}
