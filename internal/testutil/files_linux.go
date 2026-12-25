package testutil

import (
	"os"
	"testing"
)

// DenyRead makes a synthetic file or directory unreadable until restore or test cleanup.
func DenyRead(t *testing.T, path string) func() {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	restore := func() {
		t.Helper()
		if err := os.Chmod(path, info.Mode().Perm()); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(restore)
	return restore
}

// DenyWrite makes a synthetic directory read-only until restore or test cleanup.
func DenyWrite(t *testing.T, dir string) func() {
	t.Helper()
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	restore := func() {
		t.Helper()
		if err := os.Chmod(dir, info.Mode().Perm()); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(restore)
	return restore
}

func replaceIdentity(*testing.T, string, os.FileInfo) {}

// DefaultPermissions returns the mode reported for an ordinary writable fixture on this platform.
func DefaultPermissions(mode os.FileMode) os.FileMode { return mode }

func moveIdentity(*testing.T, string, os.FileInfo) {}
