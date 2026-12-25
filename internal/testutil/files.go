package testutil

import (
	"os"
	"path/filepath"
	"testing"
)

// ReplaceFile replaces a closed fixture with a distinct file, including on filesystems that tunnel creation times.
func ReplaceFile(t *testing.T, path string, data []byte) {
	t.Helper()
	before, err := os.Stat(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".replacement-*")
	if err != nil {
		t.Fatal(err)
	}
	temp := file.Name()
	defer os.Remove(temp)
	if _, err := file.Write(data); err != nil {
		file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(temp, path); err != nil {
		t.Fatal(err)
	}
	replaceIdentity(t, path, before)
}

// MoveFile moves a fixture without letting Windows tunneling change its creation identity.
func MoveFile(t *testing.T, from, to string) {
	t.Helper()
	info, err := os.Stat(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(from, to); err != nil {
		t.Fatal(err)
	}
	moveIdentity(t, to, info)
}
