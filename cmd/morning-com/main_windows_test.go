//go:build windows

package main

import (
	stderrors "errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func TestSpawnAndWaitInJobFailsClosed(t *testing.T) {
	t.Parallel()
	marker := filepath.Join(t.TempDir(), "must-not-exist")
	systemRoot := os.Getenv("SystemRoot")
	if systemRoot == "" {
		systemRoot = `C:\Windows`
	}
	cmdPath := filepath.Join(systemRoot, "System32", "cmd.exe")
	code, err := spawnAndWaitInJob(
		cmdPath,
		`/d /c echo leaked > "`+marker+`"`,
		os.Environ(),
		func(windows.Handle) (windows.Handle, error) {
			return 0, stderrors.New("synthetic job bind failure")
		},
	)
	if err == nil || code == 0 {
		t.Fatalf("expected fail-closed error on job bind failure, got code=%d err=%v", code, err)
	}
	if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
		t.Fatalf("suspended child was resumed despite job bind failure: %v", statErr)
	}
}
